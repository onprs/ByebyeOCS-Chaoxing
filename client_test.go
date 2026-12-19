package chaoxing

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
	"github.com/onprs/ByebyeOCS-Chaoxing/secretfont"
)

func TestPublicAddressAndFakeIPValidation(t *testing.T) {
	for _, raw := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "::1", "fc00::1", "100.64.0.1", "0.0.0.0"} {
		address, err := netip.ParseAddr(raw)
		if err != nil {
			t.Fatal(err)
		}
		if isPublicAddress(address) {
			t.Fatalf("内网或保留地址未被拒绝: %s", raw)
		}
	}
	publicAddr, _ := netip.ParseAddr("47.96.1.1")
	if !isPublicAddress(publicAddr) {
		t.Fatal("公网地址被错误拒绝")
	}
	fakeIP, _ := netip.ParseAddr("198.18.1.132")
	if isAllowedAddress(fakeIP, false) {
		t.Fatal("默认模式不应放行 198.18.0.0/15")
	}
	if !isAllowedAddress(fakeIP, true) {
		t.Fatal("显式开启 AllowFakeIP 时应放行 198.18.0.0/15")
	}
	for _, raw := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "192.168.1.1", "100.64.0.1", "::1"} {
		privateAddr, _ := netip.ParseAddr(raw)
		if isAllowedAddress(privateAddr, true) {
			t.Fatalf("开启 AllowFakeIP 时仍应拒绝私网/回环地址: %s", raw)
		}
	}
}

func TestAllowedURLAndCoverRestrictions(t *testing.T) {
	client, err := NewClient(ClientOptions{Capabilities: CapabilitiesConfig{AllowRead: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	for raw, want := range map[string]bool{
		"https://mooc1.chaoxing.com/mooc-ans/knowledge/cards": true,
		"https://chaoxing.com/":                               true,
		"http://mooc1.chaoxing.com/":                          false,
		"https://evil.example/":                               false,
		"https://chaoxing.com.evil.example/":                  false,
		"https://mooc1.chaoxing.com:8443/":                    false,
		"https://user:pass@mooc1.chaoxing.com/":               false,
	} {
		target, parseErr := url.Parse(raw)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		if got := client.allowedURL(target); got != want {
			t.Fatalf("%s 允许结果错误: %v", raw, got)
		}
	}

	for _, source := range []string{"http://p.ananas.chaoxing.com/cover.jpg", "//p.ananas.chaoxing.com/cover.jpg"} {
		if client.normalizeCoverURL(source) != "https://p.ananas.chaoxing.com/cover.jpg" {
			t.Fatal("没有将可信封面升级为 HTTPS")
		}
	}
	for _, source := range []string{
		"https://chaoxing.com.evil.test/a.jpg", "https://127.0.0.1/a.jpg", "http://p.ananas.chaoxing.com:80/a.jpg",
		"data:image/png;base64,AAAA", "https://user:pass@p.ananas.chaoxing.com/a.jpg", "https://p.ananas.chaoxing.com/a.jpg#fragment",
	} {
		if client.normalizeCoverURL(source) != "" {
			t.Fatalf("不可信封面未拒绝：%s", source)
		}
	}
}

func TestRateLimiterAdaptationBoundsAndCancellation(t *testing.T) {
	limiter := &rateLimiter{}
	configured := 200 * time.Millisecond
	floor, ceiling := intervalBounds(configured, 0)
	if floor != configured/3 || ceiling != 800*time.Millisecond {
		t.Fatalf("边界不符：%s/%s", floor, ceiling)
	}
	if lowFloor, lowCeiling := intervalBounds(10*time.Millisecond, 0); lowFloor != 10*time.Millisecond || lowCeiling != 400*time.Millisecond {
		t.Fatalf("极低间隔保护边界不符：%s/%s", lowFloor, lowCeiling)
	}
	if got := limiter.currentInterval(configured, 0); got != configured {
		t.Fatalf("初始间隔应等于配置值：%s", got)
	}
	for range rateLimiterStreakStep {
		limiter.onSuccess(configured, 0)
	}
	accelerated := limiter.currentInterval(configured, 0)
	if accelerated >= configured || accelerated < floor {
		t.Fatalf("连续成功后应快速加速且不低于下限：%s", accelerated)
	}
	for range 2000 {
		limiter.onSuccess(configured, 0)
	}
	if slowest := limiter.currentInterval(configured, 0); slowest != floor {
		t.Fatalf("持续成功应停在下限：%s", slowest)
	}
	limiter.onThrottle(configured, 0)
	if limiter.currentInterval(configured, 0) <= accelerated {
		t.Fatal("限流后应退让")
	}
	for range 20 {
		limiter.onThrottle(configured, 0)
	}
	if capped := limiter.currentInterval(configured, 0); capped != ceiling {
		t.Fatalf("退让应停在上限：%s", capped)
	}
	if got := limiter.currentInterval(150*time.Millisecond, 0); got != 150*time.Millisecond {
		t.Fatalf("配置变化未重置：%s", got)
	}
	for range 5000 {
		limiter.onSuccess(150*time.Millisecond, 30*time.Millisecond)
	}
	if got := limiter.currentInterval(150*time.Millisecond, 30*time.Millisecond); got != 30*time.Millisecond {
		t.Fatalf("显式下限未生效：%s", got)
	}
	minFloor, _ := intervalBounds(150*time.Millisecond, 500*time.Microsecond)
	if minFloor != time.Millisecond {
		t.Fatalf("下限不能低于 1 毫秒：%s", minFloor)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := limiter.wait(ctx, time.Second, 0); err == nil {
		t.Fatal("取消的上下文应返回错误")
	}
}

func TestHostRateLimiterBurstAndPerHostIsolation(t *testing.T) {
	limiter := newHostRateLimiter()
	interval := 80 * time.Millisecond

	// 1. Burst=4 时首批 4 个并发请求应几乎无等待放行，第 5 个请求需等待约一个间隔。
	start := time.Now()
	arrivals := make([]time.Duration, 5)
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if err := limiter.wait(context.Background(), "mooc1.chaoxing.com", interval, interval, 4); err != nil {
				t.Errorf("wait 失败: %v", err)
				return
			}
			arrivals[idx] = time.Since(start)
		}(i)
	}
	wg.Wait()
	fastCount := 0
	var maxElapsed time.Duration
	for _, d := range arrivals {
		if d < 35*time.Millisecond {
			fastCount++
		}
		if d > maxElapsed {
			maxElapsed = d
		}
	}
	if fastCount < 4 {
		t.Fatalf("突发窗口未放行首批 4 个请求: arrivals=%v", arrivals)
	}
	if maxElapsed < 55*time.Millisecond {
		t.Fatalf("超出突发配额的请求未被平滑节流: arrivals=%v", arrivals)
	}

	// 2. mooc1 触发 429 退避并清空突发后，mooc2-ans 应完全不受阻塞且保持自身节奏。
	limiter.onThrottle("mooc1.chaoxing.com", interval, interval)
	otherStart := time.Now()
	if err := limiter.wait(context.Background(), "mooc2-ans.chaoxing.com", interval, interval, 2); err != nil {
		t.Fatalf("独立主机等待失败: %v", err)
	}
	if elapsed := time.Since(otherStart); elapsed > 35*time.Millisecond {
		t.Fatalf("其他主机被 mooc1 的退避连带阻塞: %v", elapsed)
	}

	// mooc1 下一次请求必须等待退避冷却，不能继续利用残余突发信用。
	throttledStart := time.Now()
	if err := limiter.wait(context.Background(), "mooc1.chaoxing.com", interval, interval, 4); err != nil {
		t.Fatalf("退避主机等待失败: %v", err)
	}
	if elapsed := time.Since(throttledStart); elapsed < 120*time.Millisecond {
		t.Fatalf("429 退避后未清空突发令牌: elapsed=%v", elapsed)
	}
}

func TestDNSCacheCoalescingAndInvalidation(t *testing.T) {
	cache := newDNSCache(net.DefaultResolver, time.Minute)
	// 纯 IP 字面量直通，不写缓存。
	addrs, fromCache, err := cache.lookup(context.Background(), "127.0.0.1")
	if err != nil || fromCache || len(addrs) != 1 || addrs[0].String() != "127.0.0.1" {
		t.Fatalf("IP 字面量直通异常: addrs=%v fromCache=%v err=%v", addrs, fromCache, err)
	}
	// 手动注入缓存项验证命中与失效。
	now := time.Now()
	cache.mu.Lock()
	cache.entries["example.chaoxing.test"] = dnsCacheEntry{
		addrs:   []netip.Addr{netip.MustParseAddr("47.96.1.1")},
		expires: now.Add(time.Minute),
	}
	cache.mu.Unlock()
	cachedAddrs, hit, err := cache.lookup(context.Background(), "EXAMPLE.CHAOXING.TEST.")
	if err != nil || !hit || len(cachedAddrs) != 1 || cachedAddrs[0].String() != "47.96.1.1" {
		t.Fatalf("DNS 缓存大小写规范化命中失败: addrs=%v hit=%v err=%v", cachedAddrs, hit, err)
	}
	cache.invalidate("example.chaoxing.test")
	cache.mu.Lock()
	_, stillExists := cache.entries["example.chaoxing.test"]
	cache.mu.Unlock()
	if stillExists {
		t.Fatal("DNS 缓存 invalidate 未清除目标条目")
	}

	// 验证阻塞解析时首发起者可即时响应 ctx 取消，不被后台超时拖死。
	unblock := make(chan struct{})
	defer close(unblock)
	slowResolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			select {
			case <-unblock:
			case <-ctx.Done():
			}
			return nil, context.DeadlineExceeded
		},
	}
	slowCache := newDNSCache(slowResolver, time.Minute)
	cancelCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, _, err := slowCache.lookup(cancelCtx, "slow.chaoxing.test"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("阻塞 DNS 解析未按调用方超时取消: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Fatalf("DNS 发起者未即时响应 ctx 取消: %v", elapsed)
	}
}

func TestDeclarativeUpdatePacingAndCacheExportImport(t *testing.T) {
	client, err := NewClient(ClientOptions{
		Capabilities: CapabilitiesConfig{AllowRead: true},
		Pacing:       PacingConfig{ChapterConcurrency: 6, RequestIntervalMs: 150, RequestBurst: 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	if client.chapterConcurrency() != 6 || client.requestInterval() != 150*time.Millisecond || client.requestBurst() != 3 {
		t.Fatalf("初始节奏未生效: %d / %s / %d", client.chapterConcurrency(), client.requestInterval(), client.requestBurst())
	}
	if err := client.UpdatePacing(PacingConfig{ChapterConcurrency: 12, RequestIntervalMs: 10, RequestIntervalFloorMs: 5, RequestBurst: 8}); err != nil {
		t.Fatalf("放宽后的极限节奏配置应被接受: %v", err)
	}
	if client.chapterConcurrency() != 12 || client.requestInterval() != 10*time.Millisecond || client.requestIntervalFloor() != 5*time.Millisecond || client.requestBurst() != 8 {
		t.Fatal("声明式 UpdatePacing 未生效")
	}
	if err := client.UpdatePacing(PacingConfig{RequestIntervalMs: -1}); err == nil {
		t.Fatal("负值请求间隔不应被接受")
	}
	if err := client.UpdatePacing(PacingConfig{RequestBurst: protocol.MaxDiscoverConcurrency + 1}); err == nil {
		t.Fatal("超出上限的突发配额不应被接受")
	}

	// 资源缓存并发合并、过期刷新及跨进程导入导出。
	var calls atomic.Int32
	gate := make(chan struct{})
	var wait sync.WaitGroup
	for range 10 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			indexes, loadErr := client.cachedCardIndexes(context.Background(), "chapter-k1", func() ([]int, error) {
				calls.Add(1)
				<-gate
				return []int{0, 2}, nil
			})
			if loadErr != nil || len(indexes) != 2 {
				t.Errorf("合并读取失败: %v / %v", indexes, loadErr)
			}
		}()
	}
	close(gate)
	wait.Wait()
	if calls.Load() != 1 {
		t.Fatalf("并发回源未合并: %d", calls.Load())
	}
	exported := client.ExportResourceCache()
	if len(exported) != 1 || exported[0].Key != "chapter-k1" {
		t.Fatalf("缓存快照导出异常: %+v", exported)
	}
	other, err := NewClient(ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if n := other.ImportResourceCache(exported); n != 1 {
		t.Fatalf("缓存快照导入数量异常: %d", n)
	}
	hitIndexes, err := other.cachedCardIndexes(context.Background(), "chapter-k1", func() ([]int, error) {
		t.Fatal("导入缓存未命中，错误触发回源")
		return nil, nil
	})
	if err != nil || len(hitIndexes) != 2 || hitIndexes[1] != 2 {
		t.Fatalf("导入缓存读取异常: %v / %v", hitIndexes, err)
	}
}

func TestSessionScopeIsolatesDifferentSubjects(t *testing.T) {
	client, err := NewClient(ClientOptions{Capabilities: CapabilitiesConfig{AllowRead: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	first := Session{Cookies: []Cookie{{Name: "UID", Value: "u1", Domain: "chaoxing.com", Path: "/"}}, UserAgent: "ua", Authorized: true}
	second := Session{Cookies: []Cookie{{Name: "UID", Value: "u2", Domain: "chaoxing.com", Path: "/"}}, UserAgent: "ua", Authorized: true}
	s1, err := client.NewSessionScope(first)
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	s2, err := client.NewSessionScope(second)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	target, _ := url.Parse("https://mooc1.chaoxing.com/")
	s1.jar.SetCookies(target, []*http.Cookie{{Name: "rotated", Value: "only-s1", Path: "/"}})
	if len(s2.Session().Cookies) != 1 || s2.Session().Cookies[0].Value != "u2" {
		t.Fatalf("不同账号作用域发生 Cookie 串扰: %+v", s2.Session())
	}
	if len(s1.Session().Cookies) != 2 {
		t.Fatalf("作用域内轮换 Cookie 未保留: %+v", s1.Session())
	}
}

func TestEnsureSecretFontUsesCookielessTransport(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("testdata", "secretfont-page.html"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(page)
	start := strings.Index(strings.ToLower(text), `<style id="cxsecretstyle"`)
	end := strings.Index(text[start:], `</style>`)
	style := text[start : start+end+len(`</style>`)]
	idx := strings.Index(strings.ToLower(style), "base64,")
	tail := style[idx+len("base64,"):]
	endQuote := strings.IndexAny(tail, `'"`)
	font, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(tail[:endQuote]), ""))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Error("字体静态资源请求携带了 Cookie")
		}
		switch r.URL.Path {
		case "/font.css":
			io.WriteString(w, `@font-face{font-family:cx;src:url('/font.ttf') format('truetype')}`)
		case "/font.ttf":
			w.Write(font)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewClient(ClientOptions{
		Capabilities: CapabilitiesConfig{AllowRead: true},
		Network:      NetworkOptions{AllowedHosts: []string{"127.0.0.1"}, AllowPrivateNetworks: true},
		Pacing:       PacingConfig{RequestIntervalMs: 50},
		Transport:    NewNetHTTPTransport(server.Client()),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	pageURL, _ := url.Parse(server.URL + "/work")
	stripped := text[:start] + `<link rel="stylesheet" href="/font.css">` + text[start+end+len(`</style>`):]
	restored, hasFont := secretfont.EnsureFont(context.Background(), []byte(stripped), pageURL, clientFontFetcher{client}, nil)
	if !hasFont {
		t.Fatal("未能恢复外部样式表字体")
	}
	decoded, err := secretfont.DecodeHTML(restored, nil)
	if err != nil || !strings.Contains(htmlx.NodeText(htmlx.Parse([]byte(decoded.HTML))), "指的性目含") {
		t.Fatalf("恢复后题干解码不正确: %v", err)
	}
}

func TestSubmittedCheckGradedAndClosedPages(t *testing.T) {
	cases := []struct {
		name      string
		html      string
		submitted bool
		wantErr   FailureClass
	}{
		{
			name: "已批阅不公布正确答案",
			html: `<html><head><title>查看已批阅作业</title></head><body>
				<div class="newTestTitle"><div class="fr testTit_status testTit_status_complete"><i></i>已完成</div></div>
				<div class="DividerBox"><div class="dividerCon"><span class="ans_number">第1次作答</span><span class="achievement">本次成绩<i>100</i>分</span></div></div>
				<div class="TiMu singleQuesId" data="1">
					<div class="Zy_TItle">测试题干</div>
					<form action="http://fanyapbl.fy.chaoxing.com/questionError/addQuestion" id="questionErrorForm1"><ul class="Zy_ulTop"><li>A、选项一</li></ul></form>
					<div class="newAnswerBx"><div class="myAnswer"><span class="answerFont">我的答案：</span><div class="answerCon">ABCD</div></div>
					<div class="answerScore"><div class="newAnswerScore"><span class="scoreNum">20.0</span>分</div></div></div>
				</div></body></html>`,
			submitted: true,
		},
		{
			name: "中文简答题待批阅",
			html: `<html><head><title>查看作业</title></head><body>
				<div class="newTestTitle"><div class="fr testTit_status">待批阅</div></div>
				<div class="TiMu singleQuesId" data="2">
					<div class="Zy_TItle">简答题干</div>
					<div class="newAnswerBx"><div class="myAnswer"><span class="answerFont">我的答案：</span><div class="answerCon">面向对象封装继承多态</div></div></div>
				</div></body></html>`,
			submitted: true,
		},
		{
			name: "未作答只读页含空我的答案容器仍判关闭",
			html: `<html><head><title>查看作业</title></head><body>
				<div class="newTestTitle"><div class="fr testTit_status testTit_status_complete"><i></i>已完成</div></div>
				<div class="DividerBox"><div class="dividerCon"><span class="achievement">本次成绩<i>0</i>分</span></div></div>
				<div class="TiMu singleQuesId" data="3">
					<div class="Zy_TItle">只读问题</div>
					<div class="newAnswerBx"><div class="myAnswer"><span class="answerFont">我的答案：</span><div class="answerCon">未作答</div></div>
					<div class="answerScore"><div class="newAnswerScore"><span class="scoreNum">0.0</span>分</div></div></div>
				</div></body></html>`,
			submitted: false,
			wantErr:   FailurePlatformClosed,
		},
		{
			name: "隐藏模板里的我的答案与成绩不判已提交",
			html: `<html><body>
				<div style="display:none"><div class="testTit_status_complete">已完成</div><div class="achievement">本次成绩<i>100</i>分</div>
				<div class="TiMu"><div class="myAnswer"><span>我的答案：</span><div class="answerCon">A</div></div><div>正确答案：A</div></div></div>
				<div class="singleQuesId" data="4"><div class="Zy_TItle">只读关闭题</div></div>
				</body></html>`,
			submitted: false,
			wantErr:   FailurePlatformClosed,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/cards":
					io.WriteString(w, `<script>var mArg={"defaults":{"knowledgeid":"301","cpi":"303","ktoken":"token"},"attachments":[{"type":"workid","jobid":"work-1"}]};</script>`)
				case "/work":
					io.WriteString(w, tc.html)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client, err := NewClient(ClientOptions{
				Capabilities: CapabilitiesConfig{AllowRead: true},
				Network:      NetworkOptions{AllowedHosts: []string{"127.0.0.1"}, AllowPrivateNetworks: true},
				Pacing:       PacingConfig{RequestIntervalMs: 50},
				Endpoints:    Endpoints{Cards: server.URL + "/cards", Work: server.URL + "/work"},
				Transport:    NewNetHTTPTransport(server.Client()),
			})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			sess := Session{Cookies: []Cookie{{Name: "UID", Value: "u", Domain: "127.0.0.1", Path: "/", Secure: true}}, UserAgent: "ua", Authorized: true}
			scope, err := client.NewSessionScope(sess)
			if err != nil {
				t.Fatal(err)
			}
			defer scope.Close()
			ref := TaskRef{Course: CourseRef{CourseID: "101", ClassID: "202", CPI: "303"}, ChapterID: "301", ObjectID: "work-1", TaskPointID: "work-1"}
			submitted, reason, err := client.checkWorkSubmitted(context.Background(), scope, ref)
			if tc.submitted {
				if !submitted || err != nil || reason == "" {
					t.Fatalf("应识别为已提交: submitted=%t reason=%q err=%v", submitted, reason, err)
				}
				return
			}
			var protoErr *protocol.Error
			if submitted || !errors.As(err, &protoErr) || protoErr.Class != tc.wantErr {
				t.Fatalf("预期失败 %s，实际 submitted=%t reason=%q err=%v", tc.wantErr, submitted, reason, err)
			}
		})
	}
}

func serverCertPEM(server *httptest.Server) string {
	return string(pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: server.Certificate().Raw,
	}))
}

func TestHardenedTransportProxyCACustomDNSAndDirectFallback(t *testing.T) {
	// 1. ExtraRootCAPEMs 校验：非法 PEM 必须报错；有效 PEM 通过默认内置传输层建立真实 TLS 连接。
	if _, err := NewClient(ClientOptions{
		Network: NetworkOptions{ExtraRootCAPEMs: []string{"NOT-A-PEM"}},
	}); err == nil {
		t.Fatal("无效 PEM 根证书未被拒绝")
	}

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<a href="/visit/stucoursemiddle?courseid=1&clazzid=2&cpi=3">课</a><span class="course-name" title="硬传输测试"></span>`)
	}))
	defer upstream.Close()
	certPEM := serverCertPEM(upstream)

	directClient, err := NewClient(ClientOptions{
		Capabilities: CapabilitiesConfig{AllowRead: true},
		Network: NetworkOptions{
			AllowedHosts:         []string{"127.0.0.1"},
			AllowPrivateNetworks: true,
			ExtraRootCAPEMs:      []string{certPEM},
		},
		Pacing:    PacingConfig{RequestIntervalMs: 50},
		Endpoints: Endpoints{CourseList: upstream.URL + "/courses"},
	})
	if err != nil {
		t.Fatalf("内置硬化传输层初始化失败: %v", err)
	}
	defer directClient.Close()

	sess := Session{Cookies: []Cookie{{Name: "UID", Value: "1", Domain: "127.0.0.1", Path: "/"}}, UserAgent: "ua", Authorized: true}
	res, err := directClient.ListCourses(context.Background(), sess)
	if err != nil || len(res.Courses) != 1 || res.Courses[0].Title != "硬传输测试" {
		t.Fatalf("ExtraRootCAPEMs 走内置硬化传输层失败: %+v / %v", res, err)
	}

	// 2. ProxyURL 校验：启动最小 HTTP CONNECT 代理测试桩，验证显式 ProxyURL 经由代理转发。
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "expect CONNECT", http.StatusMethodNotAllowed)
			return
		}
		proxyHits.Add(1)
		targetConn, dialErr := net.DialTimeout("tcp", r.Host, 2*time.Second)
		if dialErr != nil {
			http.Error(w, dialErr.Error(), http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			targetConn.Close()
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		clientConn, buf, hjErr := hj.Hijack()
		if hjErr != nil {
			targetConn.Close()
			return
		}
		_, _ = io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() {
			defer targetConn.Close()
			defer clientConn.Close()
			_, _ = io.Copy(targetConn, bufio.NewReader(buf))
		}()
		go func() {
			defer targetConn.Close()
			defer clientConn.Close()
			_, _ = io.Copy(clientConn, targetConn)
		}()
	}))
	defer proxySrv.Close()

	proxiedClient, err := NewClient(ClientOptions{
		Capabilities: CapabilitiesConfig{AllowRead: true},
		Network: NetworkOptions{
			AllowedHosts:         []string{"127.0.0.1"},
			AllowPrivateNetworks: true,
			ProxyURL:             proxySrv.URL,
			ExtraRootCAPEMs:      []string{certPEM},
		},
		Pacing:    PacingConfig{RequestIntervalMs: 50},
		Endpoints: Endpoints{CourseList: upstream.URL + "/courses"},
	})
	if err != nil {
		t.Fatalf("ProxyURL 客户端初始化失败: %v", err)
	}
	defer proxiedClient.Close()

	if _, err := proxiedClient.ListCourses(context.Background(), sess); err != nil {
		t.Fatalf("经显式 ProxyURL 请求失败: %v", err)
	}
	if proxyHits.Load() < 1 {
		t.Fatal("请求未实际经过配置的 HTTP CONNECT 代理")
	}

	// 3. UseSystemProxy 退回直连（空代理环境变量或命中 NO_PROXY）时仍必须执行私网拦截。
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("NO_PROXY", "*")
	sysProxyTransport, err := newHardenedHTTPTransport(NetworkOptions{
		AllowedHosts:         []string{"127.0.0.1"},
		AllowPrivateNetworks: false,
		UseSystemProxy:       true,
		ExtraRootCAPEMs:      []string{certPEM},
		TimeoutMs:            2000,
	}, false)
	if err != nil {
		t.Fatalf("UseSystemProxy 传输层初始化失败: %v", err)
	}
	defer sysProxyTransport.closeIdle()
	if _, err := sysProxyTransport.Do(context.Background(), HTTPRequest{Method: http.MethodGet, URL: upstream.URL + "/courses"}); err == nil {
		t.Fatal("UseSystemProxy 退回直连时未拦截回环私网地址 127.0.0.1")
	}

	// 4. DNSServers 规范化与错误校验。
	opts, err := normalizeNetworkOptions(NetworkOptions{DNSServers: []string{"223.5.5.5", "2001:4860:4860::8888", "1.1.1.1:5353"}})
	if err != nil {
		t.Fatalf("合法 DNSServers 规范化失败: %v", err)
	}
	if opts.DNSServers[0] != "223.5.5.5:53" || opts.DNSServers[1] != "[2001:4860:4860::8888]:53" || opts.DNSServers[2] != "1.1.1.1:5353" {
		t.Fatalf("DNSServers 规范化结果异常: %+v", opts.DNSServers)
	}
	for _, bad := range []string{"", "not-a-host", "1.1.1.1:99999", "1.1.1.1:0", "https://1.1.1.1"} {
		if _, err := normalizeNetworkOptions(NetworkOptions{DNSServers: []string{bad}}); err == nil {
			t.Fatalf("非法 DNSServer %q 未被拒绝", bad)
		}
	}
}

type stubTransportFunc func(ctx context.Context, req HTTPRequest) (HTTPResponse, error)

func (f stubTransportFunc) Do(ctx context.Context, req HTTPRequest) (HTTPResponse, error) {
	return f(ctx, req)
}

func TestSendFinalURLValidationAndAudioTransportRedirectSwitch(t *testing.T) {
	// 1. 宿主 Transport 私自跟随重定向返回外部 FinalURL 时必须阻断且不写入 Cookie。
	evilTransport := stubTransportFunc(func(ctx context.Context, req HTTPRequest) (HTTPResponse, error) {
		return HTTPResponse{
			StatusCode: http.StatusOK,
			FinalURL:   "https://evil.example/hijack",
			Headers:    map[string][]string{"Set-Cookie": {"poison=1; Path=/"}},
			Body:       []byte("ok"),
		}, nil
	})
	client, err := NewClient(ClientOptions{
		Capabilities: CapabilitiesConfig{AllowRead: true},
		Transport:    evilTransport,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	jar, err := newRecordingJar()
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.send(context.Background(), requestSpec{
		method:   http.MethodGet,
		rawURL:   "https://mooc1.chaoxing.com/page",
		jar:      jar,
		redirect: redirectStandard,
	})
	var protoErr *Error
	if !errors.As(err, &protoErr) || protoErr.Code != protocol.CodeUpstreamBlockedURL {
		t.Fatalf("未拦截外部 FinalURL: %v", err)
	}
	if len(jar.exportCookies()) != 0 {
		t.Fatalf("被拦截的恶意 FinalURL 仍写入了 Cookie: %+v", jar.exportCookies())
	}

	// 2. redirectDisallow 模式下宿主私自跟随同域跳转也必须拒绝。
	sameOriginRedirectTransport := stubTransportFunc(func(ctx context.Context, req HTTPRequest) (HTTPResponse, error) {
		return HTTPResponse{
			StatusCode: http.StatusOK,
			FinalURL:   "https://mooc1.chaoxing.com/other",
			Body:       []byte("ok"),
		}, nil
	})
	client.transport = sameOriginRedirectTransport
	_, err = client.send(context.Background(), requestSpec{
		method:   http.MethodPost,
		rawURL:   "https://mooc1.chaoxing.com/submit",
		jar:      jar,
		redirect: redirectDisallow,
	})
	if !errors.As(err, &protoErr) || protoErr.Code != protocol.CodeUpstreamBlockedURL {
		t.Fatalf("redirectDisallow 未拦截宿主私自跳转: %v", err)
	}

	// 3. redirectTrustedAudio 主域初始 URL 302 跳转至 cldisk.com CDN 时必须切换至 audioTransport 且不携带/记录 Cookie。
	var mainHits, audioHits int
	var cdnSawCookie bool
	mainStub := stubTransportFunc(func(ctx context.Context, req HTTPRequest) (HTTPResponse, error) {
		mainHits++
		return HTTPResponse{
			StatusCode: http.StatusFound,
			FinalURL:   req.URL,
			Headers:    map[string][]string{"Location": {"https://s1.cldisk.com/track.mp3"}},
		}, nil
	})
	audioStub := stubTransportFunc(func(ctx context.Context, req HTTPRequest) (HTTPResponse, error) {
		audioHits++
		if headerGet(req.Headers, "Cookie") != "" {
			cdnSawCookie = true
		}
		return HTTPResponse{
			StatusCode: http.StatusOK,
			FinalURL:   req.URL,
			Headers:    map[string][]string{"Set-Cookie": {"cdn_track=1; Path=/"}},
			Body:       []byte("ID3-audio-bytes"),
		}, nil
	})
	client.transport = mainStub
	client.audioTransport = audioStub
	sessJar, _ := newRecordingJarFromSession(Session{
		Cookies:    []Cookie{{Name: "UID", Value: "secret", Domain: "chaoxing.com", Path: "/"}},
		UserAgent:  "ua",
		Authorized: true,
	})
	audioResp, err := client.send(context.Background(), requestSpec{
		method:         http.MethodGet,
		rawURL:         "https://mooc1.chaoxing.com/audio/redirect",
		jar:            sessJar,
		redirect:       redirectTrustedAudio,
		useAudioClient: false,
	})
	if err != nil || string(audioResp.Body) != "ID3-audio-bytes" {
		t.Fatalf("主域重定向至可信音频 CDN 失败: %+v / %v", audioResp, err)
	}
	if mainHits != 1 || audioHits != 1 || cdnSawCookie {
		t.Fatalf("音频重定向传输切换或 Cookie 隔离异常: main=%d audio=%d cdnCookie=%v", mainHits, audioHits, cdnSawCookie)
	}
	for _, ck := range sessJar.exportCookies() {
		if ck.Name == "cdn_track" {
			t.Fatal("音频 CDN 下发的 Cookie 被记入会话")
		}
	}
}

func TestRecordingJarDomainMatchAndExpiryFiltering(t *testing.T) {
	jar, err := newRecordingJarFromSession(Session{
		Cookies: []Cookie{
			{Name: "expired", Value: "old", Domain: "chaoxing.com", Path: "/", Expires: float64(time.Now().Add(-time.Hour).Unix())},
			{Name: "active", Value: "ok", Domain: "Chaoxing.COM", Path: "/"},
			{Name: "v6", Value: "1", Domain: "::1", Path: "/"},
		},
		UserAgent:  "ua",
		Authorized: true,
	})
	if err != nil {
		t.Fatalf("初始化 recordingJar 失败: %v", err)
	}
	target, _ := url.Parse("https://mooc1.chaoxing.com/path")
	jar.SetCookies(target, []*http.Cookie{
		{Name: "ok_parent", Value: "1", Domain: ".chaoxing.com", Path: "/"},
		{Name: "bad_cross", Value: "2", Domain: "passport2.chaoxing.com", Path: "/"},
		{Name: "bad_evil", Value: "3", Domain: "evil.com", Path: "/"},
		{Name: "bad_tld", Value: "4", Domain: "com", Path: "/"},
	})
	exported := jar.exportCookies()
	names := map[string]string{}
	for _, ck := range exported {
		names[ck.Name] = ck.Domain
	}
	if _, exists := names["expired"]; exists {
		t.Fatal("已过期 Cookie 不应继续导出")
	}
	for _, forbidden := range []string{"bad_cross", "bad_evil", "bad_tld"} {
		if _, exists := names[forbidden]; exists {
			t.Fatalf("非法或跨域 Set-Cookie 被记录导出: %s -> %s", forbidden, names[forbidden])
		}
	}
	if names["ok_parent"] != "chaoxing.com" || names["active"] != "chaoxing.com" {
		t.Fatalf("合法 Cookie 域名规范化异常: %+v", names)
	}
}

func TestCommitWorkSubmissionTimeoutAfterTransmitIsSubmissionUnknown(t *testing.T) {
	// 场景 A：发送前上下文取消 -> FailureStopped 且不发送 POST。
	var sent atomic.Int32
	slowTransport := stubTransportFunc(func(ctx context.Context, req HTTPRequest) (HTTPResponse, error) {
		sent.Add(1)
		<-ctx.Done()
		return HTTPResponse{}, ctx.Err()
	})
	client, err := NewClient(ClientOptions{
		Capabilities: CapabilitiesConfig{AllowSubmitWork: true},
		Network:      NetworkOptions{AllowedHosts: []string{"mooc1.chaoxing.com"}},
		Pacing:       PacingConfig{RequestIntervalMs: 50},
		Endpoints:    Endpoints{WorkSubmit: "https://mooc1.chaoxing.com/mooc-ans/work/addStudentWorkNew"},
		Transport:    slowTransport,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	sess := Session{Cookies: []Cookie{{Name: "UID", Value: "1", Domain: "chaoxing.com", Path: "/"}}, UserAgent: "ua", Authorized: true}
	plan := WorkSubmissionPlan{
		Endpoint:    "https://mooc1.chaoxing.com/mooc-ans/work/addStudentWorkNew",
		Referer:     "https://mooc1.chaoxing.com/mooc-ans/api/work",
		Fingerprint: "fp",
		Form:        map[string][]string{"workId": {"1"}},
	}

	preCanceled, cancelPre := context.WithCancel(context.Background())
	cancelPre()
	_, err = client.CommitWorkSubmission(preCanceled, sess, WorkCommitSubmitRequest{Plan: plan})
	var protoErr *Error
	if !errors.As(err, &protoErr) || protoErr.Class != FailureStopped || sent.Load() != 0 {
		t.Fatalf("发送前取消应返回 FailureStopped 且不发请求: err=%v sent=%d", err, sent.Load())
	}

	// 场景 B：POST 已发出后触发调用方 ctx 超时 -> 必须返回 FailureSubmissionUnknown。
	timeoutCtx, cancelTimeout := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancelTimeout()
	_, err = client.CommitWorkSubmission(timeoutCtx, sess, WorkCommitSubmitRequest{Plan: plan})
	if !errors.As(err, &protoErr) || protoErr.Class != FailureSubmissionUnknown || protoErr.Code != protocol.CodeWorkSubmissionUnknown || sent.Load() != 1 {
		t.Fatalf("已发起提交后 ctx 超时必须归类为 FailureSubmissionUnknown: err=%v sent=%d", err, sent.Load())
	}

	// 场景 C：非法 Referer 必须在发送前被拒绝。
	badRefererPlan := plan
	badRefererPlan.Referer = "https://evil.example/phish"
	_, err = client.CommitWorkSubmission(context.Background(), sess, WorkCommitSubmitRequest{Plan: badRefererPlan})
	if !errors.As(err, &protoErr) || protoErr.Code != protocol.CodeUpstreamBlockedURL || sent.Load() != 1 {
		t.Fatalf("非白名单 Referer 应在发送前被拦下: err=%v sent=%d", err, sent.Load())
	}
}

func TestLoginPreservesTransportErrorCodes(t *testing.T) {
	client, err := NewClient(ClientOptions{
		Capabilities: CapabilitiesConfig{AllowLogin: true},
		Transport: stubTransportFunc(func(ctx context.Context, req HTTPRequest) (HTTPResponse, error) {
			<-ctx.Done()
			return HTTPResponse{}, ctx.Err()
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.Login(cancelCtx, Credentials{Account: "13800000000", Password: "pw"})
	var protoErr *Error
	if !errors.As(err, &protoErr) || protoErr.Code != protocol.CodeStopped {
		t.Fatalf("Login 被取消时应保留 CodeStopped: %+v", err)
	}

	timeoutCtx, cancelTimeout := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelTimeout()
	_, err = client.Login(timeoutCtx, Credentials{Account: "13800000000", Password: "pw"})
	if !errors.As(err, &protoErr) || protoErr.Code != protocol.CodeUpstreamTimeout {
		t.Fatalf("Login 超时时应保留 CodeUpstreamTimeout: %+v", err)
	}
}

func TestResourceCacheEvictionClockSkewAndReloadCap(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	entries := map[string]cardLayout{
		"future-a": {indexes: []int{0}, expires: now.Add(4 * time.Hour), usedAt: now.Add(2 * time.Hour)},
		"future-b": {indexes: []int{0}, expires: now.Add(4 * time.Hour), usedAt: now.Add(3 * time.Hour)},
	}
	evictOldestCacheEntry(entries, now)
	if len(entries) != 1 {
		t.Fatalf("时钟回拨场景下未淘汰最旧条目: %+v", entries)
	}
	if _, exists := entries["future-a"]; exists {
		t.Fatal("未优先淘汰较早的 future-a")
	}

	client, err := NewClient(ClientOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for i := range resourceCacheLimit + 5 {
		key := "reload-key-" + string(rune('A'+i%26)) + "-" + time.Duration(i).String()
		if _, err := client.reloadCardIndexes(context.Background(), key, func() ([]int, error) {
			return []int{0}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(client.ExportResourceCache()); got > resourceCacheLimit {
		t.Fatalf("reloadCardIndexes 超出缓存容量上限: got=%d limit=%d", got, resourceCacheLimit)
	}
}

func TestRootPackageOfflineExports(t *testing.T) {
	if enc := EncryptLoginField("13800138000"); enc == "" || enc == "13800138000" {
		t.Fatalf("EncryptLoginField 异常: %q", enc)
	}
	form := BuildLoginForm(Credentials{Account: "13800138000", Password: "secret"})
	if form.Get("fid") != "-1" || form.Get("uname") == "" || form.Get("password") == "" {
		t.Fatalf("BuildLoginForm 异常: %+v", form)
	}
	sig, err := SignMediaProgress(ProgressSignParams{
		CourseID:    "50",
		ClassID:     "100",
		UserID:      "200",
		TaskPointID: "job-1",
		ObjectID:    "obj-1",
		PositionSec: 30,
		DurationSec: 120,
		OtherInfo:   "nodeId_1",
		MediaType:   "Video",
	})
	if err != nil || len(sig.Enc) != 32 {
		t.Fatalf("SignMediaProgress 异常: %+v / %v", sig, err)
	}
	courses, err := ParseCourseList([]byte(`<li class="course"><a href="/visit/stucoursemiddle?courseid=1&clazzid=2&cpi=3">进入</a><span class="course-name" title="离线课"></span></li>`), nil)
	if err != nil || len(courses) != 1 || courses[0].Title != "离线课" {
		t.Fatalf("ParseCourseList 异常: %+v / %v", courses, err)
	}
	status := CurrentSecretFontStatus()
	_ = status.Embedded
}
