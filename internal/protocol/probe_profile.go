package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// ProfileProbeOptions 配置账户资料页探针。学习通网页没有同时提供稳定主体与
// 会话到期的 JSON 资料端点；账户管理页由服务端渲染稳定 uid，学校信息由
// cacheUserOrg 返回 JSON。到期时间使用保守 TTL，不读取 Cookie 自述 uid。
type ProfileProbeOptions struct {
	Enabled     bool
	AccountURL  string
	SchoolURL   string
	Namespace   string
	EvidenceRef string
	TTL         time.Duration

	AllowedHosts       []string
	MinRequestInterval time.Duration
	Runtime            RuntimePacing
	Timeout            time.Duration
	MaxResponseBytes   int64
	AllowFakeIP        bool

	// 仅隔离测试使用，不导出给生产接线。
	allowPrivateNetworks bool
	newClient            func(jar http.CookieJar) *http.Client
}

type ProfileSubjectProbe struct {
	options ProfileProbeOptions
	account *url.URL
	school  *url.URL
	factory clientFactory
}

var (
	profileUIDPattern  = regexp.MustCompile(`(?s)id=["']uid["'][^>]*>\s*([0-9]{3,64})\s*<`)
	profileNamePattern = regexp.MustCompile(`(?s)id=["']messageName["'][^>]*value=["']([^"']{0,128})["']`)
)

func NewProfileSubjectProbe(options ProfileProbeOptions) (*ProfileSubjectProbe, error) {
	if !options.Enabled {
		return &ProfileSubjectProbe{options: options}, nil
	}
	if strings.TrimSpace(options.Namespace) == "" || strings.TrimSpace(options.EvidenceRef) == "" {
		return nil, errors.New("账户资料探针必须配置命名空间与证据引用")
	}
	if options.TTL == 0 {
		options.TTL = 24 * time.Hour
	}
	if options.TTL < time.Hour || options.TTL > 7*24*time.Hour {
		return nil, errors.New("账户资料探针会话时长必须在 1 小时至 7 天之间")
	}
	account, err := profileEndpoint(options.AccountURL)
	if err != nil {
		return nil, errors.New("账户资料探针地址必须是固定 HTTPS 地址")
	}
	var school *url.URL
	if strings.TrimSpace(options.SchoolURL) != "" {
		school, err = profileEndpoint(options.SchoolURL)
		if err != nil {
			return nil, errors.New("学校查询地址必须是固定 HTTPS 地址")
		}
	}
	httpOptions := httpOptions{
		AllowedHosts: options.AllowedHosts, MinRequestInterval: options.MinRequestInterval,
		Timeout: options.Timeout, MaxResponseBytes: options.MaxResponseBytes,
		AllowFakeIP:          options.AllowFakeIP,
		allowPrivateNetworks: options.allowPrivateNetworks, newClient: options.newClient,
	}
	if err := normalizeOptions(&httpOptions); err != nil {
		return nil, err
	}
	factory := clientFactory{options: httpOptions, limiter: &rateLimiter{}}
	if !factory.allowedURL(account) || (school != nil && !factory.allowedURL(school)) {
		return nil, errors.New("账户资料探针地址不在允许域名或端口范围")
	}
	options.AllowedHosts = httpOptions.AllowedHosts
	options.MinRequestInterval = httpOptions.MinRequestInterval
	options.Timeout = httpOptions.Timeout
	options.MaxResponseBytes = httpOptions.MaxResponseBytes
	return &ProfileSubjectProbe{options: options, account: account, school: school, factory: factory}, nil
}

func profileEndpoint(raw string) (*url.URL, error) {
	endpoint, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || endpoint.Scheme != "https" || endpoint.User != nil || endpoint.Fragment != "" {
		return nil, errors.New("invalid endpoint")
	}
	return endpoint, nil
}

func (p *ProfileSubjectProbe) requestInterval() time.Duration {
	if p.options.Runtime != nil {
		if value := p.options.Runtime.RequestInterval(); value > 0 {
			return value
		}
	}
	return p.options.MinRequestInterval
}

func (p *ProfileSubjectProbe) Probe(ctx context.Context, session Session) (SubjectEvidence, error) {
	if !p.options.Enabled {
		return SubjectEvidence{}, Fail(FailureCapabilityMissing, "账户资料探针未启用")
	}
	if p.account == nil {
		return SubjectEvidence{}, Fail(FailureCapabilityMissing, "账户资料探针未配置地址")
	}
	jar, err := sessionJar(session)
	if err != nil {
		return SubjectEvidence{}, Fail(FailureIdentityInvalid, "平台会话无法建立 Cookie 容器")
	}
	client := p.factory.client(jar)
	defer client.CloseIdleConnections()
	page, err := p.fetch(ctx, client, p.account, session.UserAgent, "text/html")
	if err != nil {
		return SubjectEvidence{}, err
	}
	uid := profileUIDPattern.FindSubmatch(page)
	if len(uid) != 2 {
		return SubjectEvidence{}, Fail(FailureCapabilityMissing, "账户资料页缺少稳定主体字段")
	}
	subject := strings.TrimSpace(string(uid[1]))
	displayName := ""
	if match := profileNamePattern.FindSubmatch(page); len(match) == 2 {
		displayName = truncateRunes(strings.TrimSpace(html.UnescapeString(string(match[1]))), 128)
	}
	school := ""
	if p.school != nil {
		if schoolName, err := p.schoolName(ctx, client, jar, session.UserAgent); err == nil {
			school = schoolName
		}
	}
	return SubjectEvidence{
		Namespace: p.options.Namespace, Subject: subject, DisplayName: displayName,
		School: school, ExpiresAt: time.Now().Add(p.options.TTL).UTC(),
	}, nil
}

func (p *ProfileSubjectProbe) schoolName(ctx context.Context, client *http.Client, jar http.CookieJar, userAgent string) (string, error) {
	var body []byte
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		body, err = p.fetch(ctx, client, p.school, userAgent, "application/json")
		if err == nil {
			break
		}
		var failure *Failure
		if !errors.As(err, &failure) || failure.Class != FailureTransient {
			return "", err
		}
	}
	if err != nil {
		return "", err
	}
	var document struct {
		Site []struct {
			FID        any    `json:"fid"`
			SchoolName string `json:"schoolname"`
		} `json:"site"`
	}
	if err := json.Unmarshal(body, &document); err != nil || len(document.Site) == 0 {
		return "", errors.New("学校信息结构无效")
	}
	current := ""
	for _, cookie := range jar.Cookies(p.school) {
		if cookie.Name == "fid" {
			current = cookie.Value
			break
		}
	}
	for _, site := range document.Site {
		if current != "" && strings.TrimSpace(fmt.Sprint(site.FID)) == current {
			return truncateRunes(strings.TrimSpace(html.UnescapeString(site.SchoolName)), 190), nil
		}
	}
	return truncateRunes(strings.TrimSpace(html.UnescapeString(document.Site[0].SchoolName)), 190), nil
}

func (p *ProfileSubjectProbe) fetch(ctx context.Context, client *http.Client, endpoint *url.URL, userAgent, accept string) ([]byte, error) {
	base := *endpoint
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 2 {
			return errors.New("账户资料查询重定向次数过多")
		}
		if sameOrigin(req.URL, &base) {
			return nil
		}
		// 学习通会先 302 到 HTTP 并附带 ws 查询参数；不跟随明文降级，
		// 调用方会把同一目标改回 HTTPS 并保留该查询参数后重试。
		if req.URL.Scheme == "http" && strings.EqualFold(req.URL.Host, base.Host) {
			return http.ErrUseLastResponse
		}
		return errors.New("账户资料查询禁止跨域重定向")
	}
	var lastStatus int
	target := *endpoint
	for attempt := 0; attempt < 2; attempt++ {
		if err := p.factory.limiter.wait(ctx, p.requestInterval(), p.requestIntervalFloor()); err != nil {
			return nil, Fail(FailureTransient, "账户资料查询等待被取消")
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return nil, Fail(FailurePermanent, "无法建立账户资料查询")
		}
		request.Header.Set("User-Agent", userAgent)
		request.Header.Set("Accept", accept)
		response, err := client.Do(request)
		if err != nil {
			return nil, Fail(FailureTransient, "账户资料查询未完成")
		}
		lastStatus = response.StatusCode
		if response.StatusCode == http.StatusFound || response.StatusCode == http.StatusMovedPermanently || response.StatusCode == http.StatusTemporaryRedirect || response.StatusCode == http.StatusPermanentRedirect {
			location, _ := url.Parse(response.Header.Get("Location"))
			response.Body.Close()
			if attempt == 0 && location != nil && location.Scheme == "http" && strings.EqualFold(location.Host, base.Host) {
				// 302 的 ws 查询参数是完成资料查询所需条件。只把同一主机的
				// 目标改回 HTTPS 后重试，绝不向明文地址发送平台 Cookie。
				target.Scheme = "https"
				if location.Path != "" {
					target.Path, target.RawPath = location.Path, location.RawPath
				}
				target.RawQuery = location.RawQuery
				continue
			}
			return nil, Fail(FailureTransient, "账户资料查询重定向未完成")
		}
		payload, err := p.readBody(response)
		if err != nil {
			return nil, err
		}
		return payload, nil
	}
	return nil, Fail(FailureTransient, fmt.Sprintf("账户资料查询未完成(%d)", lastStatus))
}

func (p *ProfileSubjectProbe) readBody(response *http.Response) ([]byte, error) {
	defer response.Body.Close()
	switch {
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		return nil, Fail(FailureIdentityInvalid, "账户资料查询被平台拒绝")
	case response.StatusCode == http.StatusTooManyRequests:
		return nil, Fail(FailureRateLimited, "账户资料查询被限流")
	case response.StatusCode != http.StatusOK:
		return nil, Fail(FailureTransient, "账户资料查询未成功")
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, p.options.MaxResponseBytes+1))
	if err != nil || int64(len(payload)) > p.options.MaxResponseBytes {
		return nil, Fail(FailureCapabilityMissing, "账户资料响应超出允许体积")
	}
	return payload, nil
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

var _ SubjectProbe = (*ProfileSubjectProbe)(nil)

// requestIntervalFloor 读取自适应下限；探针只按配置间隔发送，未配置时返回 0。
func (p *ProfileSubjectProbe) requestIntervalFloor() time.Duration {
	if p.options.Runtime != nil {
		if value := p.options.Runtime.RequestIntervalFloor(); value > 0 {
			return value
		}
	}
	return 0
}
