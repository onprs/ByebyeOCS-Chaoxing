package chaoxing

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

var deniedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"),
}

var fakeIPPrefix = netip.MustParsePrefix("198.18.0.0/15")

func isAllowedAddress(address netip.Addr, allowFakeIP bool) bool {
	if isPublicAddress(address) {
		return true
	}
	return allowFakeIP && fakeIPPrefix.Contains(address.Unmap())
}

func isPublicAddress(address netip.Addr) bool {
	address = address.Unmap()
	if !address.IsValid() || !address.IsGlobalUnicast() || address.IsPrivate() ||
		address.IsLoopback() || address.IsLinkLocalUnicast() || address.IsUnspecified() || address.IsMulticast() {
		return false
	}
	for _, prefix := range deniedPrefixes {
		if prefix.Contains(address) {
			return false
		}
	}
	return true
}

type redirectMode int

const (
	redirectStandard redirectMode = iota
	redirectSameOrigin
	redirectProfileHTTPSUpgrade
	redirectDisallow
	redirectTrustedAudio
)

// NewNetHTTPTransport 将标准库 *http.Client 适配为 protocol.HTTPTransport。
// 适合 Go 调用方复用自定义传输层或本地 httptest.NewTLSServer 客户端。
func NewNetHTTPTransport(client *http.Client) protocol.HTTPTransport {
	return &netHTTPTransport{client: client}
}

type netHTTPTransport struct {
	client *http.Client
}

func (t *netHTTPTransport) Do(ctx context.Context, req protocol.HTTPRequest) (protocol.HTTPResponse, error) {
	if t == nil || t.client == nil {
		return protocol.HTTPResponse{}, errors.New("底层 HTTP 客户端未初始化")
	}
	var bodyReader io.Reader
	if len(req.Body) > 0 {
		bodyReader = bytes.NewReader(req.Body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, req.URL, bodyReader)
	if err != nil {
		return protocol.HTTPResponse{}, err
	}
	for key, values := range req.Headers {
		for _, v := range values {
			httpReq.Header.Add(key, v)
		}
	}
	clientCopy := *t.client
	clientCopy.Jar = nil
	if req.TimeoutMs > 0 {
		clientCopy.Timeout = time.Duration(req.TimeoutMs) * time.Millisecond
	}
	clientCopy.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := clientCopy.Do(httpReq)
	if err != nil {
		return protocol.HTTPResponse{}, err
	}
	defer resp.Body.Close()
	// 单次读体按请求声明的 MaxResponseBytes+1 截断（最大不超过音频硬上限），供上层精确识别超限错误。
	const hardReadLimit = protocol.MaxWorkAudioBytes + 1
	readLimit := int64(hardReadLimit)
	if req.MaxResponseBytes > 0 && req.MaxResponseBytes+1 < readLimit {
		readLimit = req.MaxResponseBytes + 1
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, readLimit))
	if err != nil {
		return protocol.HTTPResponse{}, err
	}
	headers := make(map[string][]string, len(resp.Header))
	for k, vals := range resp.Header {
		headers[k] = append([]string(nil), vals...)
	}
	finalURL := req.URL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return protocol.HTTPResponse{
		StatusCode: resp.StatusCode,
		FinalURL:   finalURL,
		Headers:    headers,
		Body:       data,
	}, nil
}

func newHardenedHTTPTransport(netOpts protocol.NetworkOptions, allowTrustedAudio bool) (*netHTTPTransport, error) {
	tlsCfg, err := buildTLSConfig(netOpts.ExtraRootCAPEMs)
	if err != nil {
		return nil, err
	}
	var explicitProxyFunc func(*http.Request) (*url.URL, error)
	if strings.TrimSpace(netOpts.ProxyURL) != "" {
		parsedProxy, parseErr := url.Parse(strings.TrimSpace(netOpts.ProxyURL))
		if parseErr != nil || (parsedProxy.Scheme != "http" && parsedProxy.Scheme != "https" && parsedProxy.Scheme != "socks5" && parsedProxy.Scheme != "socks5h") || parsedProxy.Host == "" {
			return nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "代理地址配置无效")
		}
		explicitProxyFunc = http.ProxyURL(parsedProxy)
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	resolver := net.DefaultResolver
	if len(netOpts.DNSServers) > 0 {
		servers := append([]string(nil), netOpts.DNSServers...)
		resolver = &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				var lastErr error
				for _, addr := range servers {
					conn, dialErr := dialer.DialContext(ctx, network, addr)
					if dialErr == nil {
						return conn, nil
					}
					lastErr = dialErr
				}
				if lastErr == nil {
					lastErr = errors.New("未配置可用 DNS 服务器")
				}
				return nil, lastErr
			},
		}
	}
	allowedHosts := append([]string(nil), netOpts.AllowedHosts...)
	allowPrivate := netOpts.AllowPrivateNetworks
	allowFakeIP := netOpts.AllowFakeIP

	directDial := func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, splitErr := net.SplitHostPort(address)
		if splitErr != nil {
			return nil, errors.New("上游地址无效")
		}
		if !hostInAllowlist(host, allowedHosts) && !(allowTrustedAudio && protocol.IsTrustedWorkAudioHost(host)) {
			return nil, errors.New("上游主机不在允许范围")
		}
		addresses, lookupErr := resolver.LookupNetIP(ctx, "ip", host)
		if lookupErr != nil || len(addresses) == 0 {
			return nil, errors.New("无法解析上游主机")
		}
		for _, addr := range addresses {
			if !allowPrivate && !isAllowedAddress(addr, allowFakeIP) {
				continue
			}
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
			if dialErr == nil {
				return conn, nil
			}
		}
		return nil, errors.New("上游目标地址不可用")
	}

	buildBaseTransport := func(proxyFn func(*http.Request) (*url.URL, error), dialFn func(context.Context, string, string) (net.Conn, error)) *http.Transport {
		return &http.Transport{
			Proxy:                 proxyFn,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          8,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
			TLSClientConfig:       tlsCfg.Clone(),
			DialContext:           dialFn,
		}
	}

	var rt http.RoundTripper
	switch {
	case explicitProxyFunc != nil:
		rt = buildBaseTransport(explicitProxyFunc, dialer.DialContext)
	case netOpts.UseSystemProxy:
		// 仅当系统环境代理实际命中（未命中 NO_PROXY 且存在代理配置）时走代理通道；
		// 退回直连的请求必须完整执行域名白名单、自定义 DNS 与私网/Fake-IP 拦截。
		rt = &proxyRouterTransport{
			proxyFunc: http.ProxyFromEnvironment,
			proxied:   buildBaseTransport(http.ProxyFromEnvironment, dialer.DialContext),
			direct:    buildBaseTransport(nil, directDial),
		}
	default:
		rt = buildBaseTransport(nil, directDial)
	}
	return &netHTTPTransport{
		client: &http.Client{
			Transport: rt,
			Timeout:   time.Duration(netOpts.TimeoutMs) * time.Millisecond,
		},
	}, nil
}

type proxyRouterTransport struct {
	proxyFunc func(*http.Request) (*url.URL, error)
	proxied   *http.Transport
	direct    *http.Transport
}

func (p *proxyRouterTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxyURL, err := p.proxyFunc(req)
	if err != nil {
		return nil, err
	}
	if proxyURL != nil {
		return p.proxied.RoundTrip(req)
	}
	return p.direct.RoundTrip(req)
}

func (p *proxyRouterTransport) CloseIdleConnections() {
	if p.proxied != nil {
		p.proxied.CloseIdleConnections()
	}
	if p.direct != nil {
		p.direct.CloseIdleConnections()
	}
}

func (t *netHTTPTransport) closeIdle() {
	if t != nil && t.client != nil {
		t.client.CloseIdleConnections()
	}
}

func hostInAllowlist(host string, allowedHosts []string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	for _, allowed := range allowedHosts {
		if host == allowed || strings.HasSuffix(host, "."+allowed) {
			return true
		}
	}
	return false
}

func sameOrigin(left, right *url.URL) bool {
	return left != nil && right != nil && strings.EqualFold(left.Scheme, right.Scheme) &&
		strings.EqualFold(left.Host, right.Host)
}

// recordingJar 在标准 CookieJar 之上记录全部初始与轮换 Cookie，使任意跨语言调用均可无损回传 UpdatedSession。
type recordingJar struct {
	inner http.CookieJar
	mu    sync.Mutex
	items map[string]protocol.Cookie
	order []string
}

func newRecordingJar() (*recordingJar, error) {
	inner, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &recordingJar{inner: inner, items: map[string]protocol.Cookie{}}, nil
}

func newRecordingJarFromSession(session protocol.Session) (*recordingJar, error) {
	jar, err := newRecordingJar()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, entry := range session.Cookies {
		if entry.Expires > 0 && time.Unix(int64(entry.Expires), 0).Before(now) {
			continue
		}
		domain := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(entry.Domain)), ".")
		hostURL := domain
		if addr, ipErr := netip.ParseAddr(domain); ipErr == nil && addr.Is6() {
			hostURL = "[" + domain + "]"
		}
		target, parseErr := url.Parse("https://" + hostURL)
		if parseErr != nil {
			return nil, protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeSessionInvalid, "平台 Cookie 域名无效")
		}
		path := entry.Path
		if path == "" {
			path = "/"
		}
		cookie := &http.Cookie{
			Name:     entry.Name,
			Value:    entry.Value,
			Domain:   entry.Domain,
			Path:     path,
			Secure:   entry.Secure,
			HttpOnly: entry.HTTPOnly,
		}
		if entry.Expires > 0 {
			cookie.Expires = time.Unix(int64(entry.Expires), 0)
		}
		jar.inner.SetCookies(target, []*http.Cookie{cookie})
		key := entry.Name + "|" + domain + "|" + path
		if _, exists := jar.items[key]; !exists {
			jar.order = append(jar.order, key)
		}
		stored := entry
		stored.Domain = strings.ToLower(strings.TrimSpace(entry.Domain))
		stored.Path = path
		jar.items[key] = stored
	}
	return jar, nil
}

// cookieDomainMatches 依据 RFC 6265 校验 Set-Cookie 声明的 Domain 是否对当前请求主机合法。
func cookieDomainMatches(requestHost, cookieDomain string) (string, bool) {
	reqHost := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(requestHost)), ".")
	if reqHost == "" {
		return "", false
	}
	raw := strings.TrimSpace(cookieDomain)
	if raw == "" {
		return reqHost, true
	}
	trimmed := strings.TrimPrefix(strings.ToLower(raw), ".")
	trimmed = strings.TrimSuffix(trimmed, ".")
	if trimmed == "" || strings.ContainsAny(trimmed, "/:@ \t\r\n") {
		return "", false
	}
	if _, ipErr := netip.ParseAddr(reqHost); ipErr == nil {
		if reqHost != trimmed {
			return "", false
		}
		return reqHost, true
	}
	if reqHost == trimmed {
		return trimmed, true
	}
	// 拒绝单段顶级域（如 Domain=com）污染会话。
	if !strings.Contains(trimmed, ".") {
		return "", false
	}
	if strings.HasSuffix(reqHost, "."+trimmed) {
		return trimmed, true
	}
	return "", false
}

func (r *recordingJar) SetCookies(target *url.URL, cookies []*http.Cookie) {
	if target == nil || len(cookies) == 0 {
		return
	}
	r.inner.SetCookies(target, cookies)
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	reqHost := target.Hostname()
	for _, cookie := range cookies {
		normalizedDomain, ok := cookieDomainMatches(reqHost, cookie.Domain)
		if !ok {
			continue
		}
		path := cookie.Path
		if path == "" {
			path = "/"
		}
		key := cookie.Name + "|" + normalizedDomain + "|" + path
		if cookie.MaxAge < 0 || (!cookie.Expires.IsZero() && cookie.Expires.Before(now)) {
			delete(r.items, key)
			continue
		}
		if _, exists := r.items[key]; !exists {
			r.order = append(r.order, key)
		}
		var expires float64
		if !cookie.Expires.IsZero() {
			expires = float64(cookie.Expires.Unix())
		} else if cookie.MaxAge > 0 {
			expires = float64(now.Add(time.Duration(cookie.MaxAge) * time.Second).Unix())
		}
		r.items[key] = protocol.Cookie{
			Name:     cookie.Name,
			Value:    cookie.Value,
			Domain:   normalizedDomain,
			Path:     path,
			Secure:   cookie.Secure,
			HTTPOnly: cookie.HttpOnly,
			Expires:  expires,
		}
	}
}

func (r *recordingJar) Cookies(target *url.URL) []*http.Cookie {
	return r.inner.Cookies(target)
}

func (r *recordingJar) exportCookies() []protocol.Cookie {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := make([]protocol.Cookie, 0, len(r.order))
	for _, key := range r.order {
		cookie, exists := r.items[key]
		if !exists || !protocol.ValidCookie(cookie) {
			continue
		}
		result = append(result, cookie)
	}
	return result
}

func (r *recordingJar) exportSession(userAgent string, authorized bool) protocol.Session {
	return protocol.Session{
		Cookies:    r.exportCookies(),
		UserAgent:  userAgent,
		Authorized: authorized,
	}
}

// rateLimiter 实现进程内自适应上游节流与退避。
type rateLimiter struct {
	once sync.Once
	gate chan struct{}
	next time.Time

	stateMu    sync.Mutex
	configured time.Duration
	current    time.Duration
	streak     int64
	throttled  int64
	total      int64
}

func (r *rateLimiter) wait(ctx context.Context, interval, floor time.Duration) error {
	r.once.Do(func() { r.gate = make(chan struct{}, 1) })
	select {
	case r.gate <- struct{}{}:
		defer func() { <-r.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	interval = r.currentInterval(interval, floor)
	if delay := time.Until(r.next); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.next = time.Now().Add(interval)
	r.stateMu.Lock()
	r.total++
	r.stateMu.Unlock()
	return nil
}

func intervalBounds(configured, configuredFloor time.Duration) (time.Duration, time.Duration) {
	floor := configuredFloor
	if floor <= 0 {
		floor = configured / 2
		if floor < 60*time.Millisecond {
			floor = 60 * time.Millisecond
		}
	}
	if floor < 10*time.Millisecond {
		floor = 10 * time.Millisecond
	}
	if floor > configured {
		floor = configured
	}
	ceiling := configured * 4
	if ceiling > 1500*time.Millisecond {
		ceiling = 1500 * time.Millisecond
	}
	if ceiling < configured {
		ceiling = configured
	}
	return floor, ceiling
}

func (r *rateLimiter) currentInterval(configured, floor time.Duration) time.Duration {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if r.configured != configured || r.current <= 0 {
		r.configured = configured
		r.current = configured
		r.streak = 0
	}
	return r.current
}

func (r *rateLimiter) onSuccess(configured, configuredFloor time.Duration) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if r.configured != configured || r.current <= 0 {
		r.configured = configured
		r.current = configured
		r.streak = 0
	}
	r.streak++
	if r.streak < 50 {
		return
	}
	r.streak = 0
	floor, _ := intervalBounds(configured, configuredFloor)
	next := r.current - r.current/10
	if next < floor {
		next = floor
	}
	r.current = next
}

func (r *rateLimiter) onThrottle(configured, configuredFloor time.Duration) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if r.configured != configured || r.current <= 0 {
		r.configured = configured
		r.current = configured
	}
	_, ceiling := intervalBounds(configured, configuredFloor)
	next := r.current * 2
	if next > ceiling {
		next = ceiling
	}
	r.current = next
	r.streak = 0
	r.throttled++
}

func (r *rateLimiter) observe(configured, floor time.Duration) (interval time.Duration, throttles int64, total int64) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if r.configured != configured || r.current <= 0 {
		r.configured = configured
		r.current = configured
		r.streak = 0
	}
	return r.current, r.throttled, r.total
}

func requestFailure(err error, detail string) *protocol.Error {
	var protoErr *protocol.Error
	if errors.As(err, &protoErr) && protoErr != nil {
		return protoErr
	}
	if errors.Is(err, context.Canceled) {
		return protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "请求已停止")
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamTimeout, "平台请求超时，等待自动恢复")
	}
	return protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamInterrupted, detail)
}

func platformRetryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil && seconds > 0 && seconds < int64((365*24*time.Hour)/time.Second) {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 30 * time.Second
}

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func headerGet(headers map[string][]string, name string) string {
	for k, vals := range headers {
		if strings.EqualFold(k, name) && len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

func parseResponseCookies(headers map[string][]string) []*http.Cookie {
	if len(headers) == 0 {
		return nil
	}
	h := http.Header{}
	for k, vals := range headers {
		if strings.EqualFold(k, "Set-Cookie") {
			h["Set-Cookie"] = append(h["Set-Cookie"], vals...)
		}
	}
	if len(h["Set-Cookie"]) == 0 {
		return nil
	}
	return (&http.Response{Header: h}).Cookies()
}

func formatCookieHeader(cookies []*http.Cookie) string {
	if len(cookies) == 0 {
		return ""
	}
	parts := make([]string, 0, len(cookies))
	for _, c := range cookies {
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}
