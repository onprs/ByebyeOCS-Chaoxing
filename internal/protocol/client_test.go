package protocol

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
)

func testSession() Session {
	return Session{
		Cookies:   []Cookie{{Name: "UID", Value: "opaque", Domain: "127.0.0.1", Path: "/", Secure: true}},
		UserAgent: "test-agent", Authorized: true,
	}
}

func encodeTestSession(t *testing.T) []byte {
	t.Helper()
	raw, err := encodeSession(testSession())
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func testPlatformServer(t *testing.T) *httptest.Server {
	t.Helper()
	cards := `var mArg = {"attachments":[
		{"objectId":"v1","jobid":"9001","type":"video","isPassed":false,"attDuration":100,"playTime":5000},
		{"objectId":"v2","jobid":"","type":"video","isPassed":false,"attDuration":60},
		{"objectId":"d1","jobid":"","type":"document","isPassed":true},
		{"jobid":"9003","type":"video"}
	]};`
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/courselist":
			if r.Method != http.MethodPost {
				t.Errorf("课程列表应使用 POST")
			}
			if err := r.ParseForm(); err != nil || r.Form.Get("courseType") != "1" {
				t.Errorf("课程列表表单错误")
			}
			io.WriteString(w, `<a href="https://mooc1.chaoxing.com/visit/stucoursemiddle?courseid=101&clazzid=202&cpi=303">x</a>
				<span class="course-name-x" title="测试课程"></span>`)
		case "/catalog":
			io.WriteString(w, `<script>toOld('101','5001','202')</script>
				<div id="cur5001" class="catalog_points_yi">1</div>`)
		case "/cards":
			if r.URL.Query().Get("knowledgeid") != "5001" {
				t.Errorf("任务卡片章节参数错误")
			}
			io.WriteString(w, cards)
		default:
			http.NotFound(w, r)
		}
	}))
}

func testAdapter(t *testing.T, server *httptest.Server) *Platform {
	t.Helper()
	options := Options{ReadOnlyEnabled: true, Endpoints: Endpoints{
		CourseList: server.URL + "/courselist", Catalog: server.URL + "/catalog", Cards: server.URL + "/cards",
	}}
	options.AllowedHosts = []string{"127.0.0.1"}
	options.allowPrivateNetworks = true
	options.MinRequestInterval = 50 * time.Millisecond
	options.newClient = func(jar http.CookieJar) *http.Client {
		return &http.Client{Jar: jar, Transport: server.Client().Transport}
	}
	platform, err := NewPlatform(options)
	if err != nil {
		t.Fatal(err)
	}
	return platform
}

func TestParseCardsAndTaskPointRules(t *testing.T) {
	page := []byte(`<html><script>var mArg = {"attachments":[
		{"objectId":"v1","jobid":"9001","type":"video","isPassed":false,"attDuration":100,"playTime":5000},
		{"objectId":"v2","jobid":"","type":"video","isPassed":false,"attDuration":60},
		{"objectId":"d1","jobid":"9002","type":"document","isPassed":true}
	]};</script></html>`)
	config, err := parseCards(page)
	if err != nil {
		t.Fatal(err)
	}
	attachments, ok := config["attachments"].([]any)
	if !ok || len(attachments) != 3 {
		t.Fatal("附件结构解析失败")
	}
	for _, raw := range attachments {
		item := mapValue(raw)
		taskPoint := text(item["jobid"]) != ""
		if text(item["objectId"]) == "v2" && taskPoint {
			t.Fatal("没有任务点编号的视频被识别为任务点")
		}
	}
}

func TestParseCardsStringPayload(t *testing.T) {
	page := []byte(`<script>window.mArg = "{\"attachments\":[{\"objectId\":\"v1\",\"jobid\":\"1\"}]}";</script>`)
	config, err := parseCards(page)
	if err != nil {
		t.Fatal(err)
	}
	if len(config["attachments"].([]any)) != 1 {
		t.Fatal("字符串形式 mArg 未解析")
	}
}

func TestPublicAddressValidation(t *testing.T) {
	for _, raw := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "::1", "fc00::1", "100.64.0.1", "0.0.0.0"} {
		address, err := netip.ParseAddr(raw)
		if err != nil {
			t.Fatal(err)
		}
		if isPublicAddress(address) {
			t.Fatalf("内网或保留地址未被拒绝: %s", raw)
		}
	}
	address, _ := netip.ParseAddr("47.96.1.1")
	if !isPublicAddress(address) {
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

func TestAllowedURLRestrictions(t *testing.T) {
	platform, err := NewPlatform(Options{})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]bool{
		"https://mooc1.chaoxing.com/mooc-ans/knowledge/cards": true,
		"https://chaoxing.com/":                               true,
		"http://mooc1.chaoxing.com/":                          false,
		"https://evil.example/":                               false,
		"https://chaoxing.com.evil.example/":                  false,
		"https://mooc1.chaoxing.com:8443/":                    false,
		"https://user:pass@mooc1.chaoxing.com/":               false,
	}
	for raw, want := range cases {
		target, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := platform.factory.allowedURL(target); got != want {
			t.Fatalf("%s 允许结果错误: %v", raw, got)
		}
	}
}

func TestJSONPathLookup(t *testing.T) {
	var document any
	_ = json.Unmarshal([]byte(`{"data":{"items":[{"uid":"a"}],"name":"n"}}`), &document)
	if value, ok := lookupJSONPath(document, "data.items[0].uid"); !ok || value != "a" {
		t.Fatal("嵌套数组路径解析失败")
	}
	if _, ok := lookupJSONPath(document, "data.items[1].uid"); ok {
		t.Fatal("越界数组被接受")
	}
	if _, ok := lookupJSONPath(document, "data..name"); ok {
		t.Fatal("空段路径被接受")
	}
}

type testRuntimePacing struct {
	mu       sync.Mutex
	chapter  int
	interval time.Duration
	floor    time.Duration
}

func (p *testRuntimePacing) Set(chapter int, interval, floor time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.chapter, p.interval, p.floor = chapter, interval, floor
}

func (p *testRuntimePacing) ChapterConcurrency() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.chapter
}

func (p *testRuntimePacing) RequestInterval() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.interval
}

func (p *testRuntimePacing) RequestIntervalFloor() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.floor
}

func TestPlatformAppliesConfiguredRequestPacingAndChapterConcurrency(t *testing.T) {
	settings := &testRuntimePacing{chapter: 8, interval: 150 * time.Millisecond}
	platform, err := NewPlatform(Options{ReadOnlyEnabled: true, RequestInterval: 150 * time.Millisecond, DiscoverConcurrency: 8, Runtime: settings})
	if err != nil {
		t.Fatal(err)
	}
	if platform.options.MinRequestInterval != 150*time.Millisecond || platform.chapterConcurrency() != 8 || platform.requestInterval() != 150*time.Millisecond {
		t.Fatalf("平台请求节奏或章节并发未生效：interval=%s chapter=%d", platform.requestInterval(), platform.chapterConcurrency())
	}
	settings.Set(12, 100*time.Millisecond, 50*time.Millisecond)
	if platform.chapterConcurrency() != 12 || platform.requestInterval() != 100*time.Millisecond || platform.requestIntervalFloor() != 50*time.Millisecond {
		t.Fatal("平台运行参数没有实时更新")
	}
}

// 课程列表用 not-open-tip 标记已结束课程；解析必须保留该状态。
func TestParseCourseMetadataDetectsClosedCourse(t *testing.T) {
	platform := testAdapter(t, testPlatformServer(t))
	page := `<html><body>
		<div class="course">
			<a class="not-open-tip">课程已结束</a>
			<a href="https://mooc1.chaoxing.com/visit/stucoursemiddle?courseid=101&clazzid=202&cpi=303">x</a>
			<span class="course-name" title="已结束课程"></span>
		</div>
		<div class="course">
			<a href="https://mooc1.chaoxing.com/visit/stucoursemiddle?courseid=102&clazzid=203&cpi=304">x</a>
			<span class="course-name" title="进行中课程"></span>
		</div>
	</body></html>`
	metadata := platform.parseCourseMetadata(htmlx.Parse([]byte(page)))
	if item, ok := metadata["101/202/303"]; !ok || !item.Closed {
		t.Fatalf("已结束课程未标记: %+v", metadata["101/202/303"])
	}
	if item, ok := metadata["102/203/304"]; !ok || item.Closed {
		t.Fatalf("进行中课程被误标: %+v", metadata["102/203/304"])
	}
}

// 自适应节奏：初始等于配置值，连续成功后逼近下限，被限流后按倍数退让。
func TestRateLimiterAdaptsWithinBounds(t *testing.T) {
	limiter := &rateLimiter{}
	configured := 200 * time.Millisecond
	floor, ceiling := intervalBounds(configured, 0)
	if floor != 100*time.Millisecond || ceiling != 800*time.Millisecond {
		t.Fatalf("边界不符：%s/%s", floor, ceiling)
	}
	if got := limiter.currentInterval(configured, 0); got != configured {
		t.Fatalf("初始间隔应等于配置值：%s", got)
	}
	for index := 0; index < 50; index++ {
		limiter.onSuccess(configured, 0)
	}
	accelerated := limiter.currentInterval(configured, 0)
	if accelerated >= configured || accelerated < floor {
		t.Fatalf("连续成功后应加速且不低于下限：%s", accelerated)
	}
	for index := 0; index < 2000; index++ {
		limiter.onSuccess(configured, 0)
	}
	if slowest := limiter.currentInterval(configured, 0); slowest != floor {
		t.Fatalf("持续成功应停在下限：%s", slowest)
	}
	limiter.onThrottle(configured, 0)
	retreated := limiter.currentInterval(configured, 0)
	if retreated <= accelerated {
		t.Fatalf("限流后应退让：%s", retreated)
	}
	for index := 0; index < 20; index++ {
		limiter.onThrottle(configured, 0)
	}
	if capped := limiter.currentInterval(configured, 0); capped != ceiling {
		t.Fatalf("退让应停在上限：%s", capped)
	}
}

// 配置变化后重置为新的配置值，避免沿用旧的自适应结果。
func TestRateLimiterResetsOnConfigChange(t *testing.T) {
	limiter := &rateLimiter{}
	limiter.currentInterval(300*time.Millisecond, 0)
	for index := 0; index < 50; index++ {
		limiter.onSuccess(300*time.Millisecond, 0)
	}
	if got := limiter.currentInterval(150*time.Millisecond, 0); got != 150*time.Millisecond {
		t.Fatalf("配置变化未重置：%s", got)
	}
}

// 等待保持顺序与可取消。
func TestRateLimiterWaitHonorsContext(t *testing.T) {
	limiter := &rateLimiter{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := limiter.wait(ctx, time.Second, 0); err == nil {
		t.Fatal("取消的上下文应返回错误")
	}
	start := time.Now()
	if err := limiter.wait(context.Background(), 20*time.Millisecond, 0); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("首次等待不应阻塞过久")
	}
}

// 显式下限允许降到更低，但不得低于 10 毫秒；未配置时保持历史下限。
func TestRateLimiterExplicitFloor(t *testing.T) {
	limiter := &rateLimiter{}
	configured := 150 * time.Millisecond
	for index := 0; index < 5000; index++ {
		limiter.onSuccess(configured, 30*time.Millisecond)
	}
	if got := limiter.currentInterval(configured, 30*time.Millisecond); got != 30*time.Millisecond {
		t.Fatalf("显式下限未生效：%s", got)
	}
	for index := 0; index < 5000; index++ {
		limiter.onSuccess(configured, 0)
	}
	if got := limiter.currentInterval(configured, 0); got != 75*time.Millisecond {
		t.Fatalf("未配置下限时应为间隔一半：%s", got)
	}
	floor, _ := intervalBounds(150*time.Millisecond, 5*time.Millisecond)
	if floor != 10*time.Millisecond {
		t.Fatalf("下限不能低于 10 毫秒：%s", floor)
	}
}

func TestPlatformSessionClientNeverReusesAnotherSubjectsJar(t *testing.T) {
	server := testPlatformServer(t)
	defer server.Close()
	platform := testAdapter(t, server)
	first := testSession()
	ctx, cleanup, err := platform.withSessionClient(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	client, closeFirst, err := platform.requestClient(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFirst()
	second := testSession()
	second.Cookies = append([]Cookie(nil), first.Cookies...)
	second.Cookies[0].Value = "another-fixture-subject"
	other, closeOther, err := platform.requestClient(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOther()
	if client == other || client.Jar == other.Jar {
		t.Fatal("复用了不同账号的HTTP会话")
	}
	target, _ := url.Parse(server.URL)
	for _, cookie := range other.Jar.Cookies(target) {
		if cookie.Name == "UID" && cookie.Value != "another-fixture-subject" {
			t.Fatal("新账号Cookie被旧账号覆盖")
		}
	}
	again, closeAgain, err := platform.requestClient(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	defer closeAgain()
	if again != client {
		t.Fatal("同一次操作没有复用原账号会话")
	}
}

func TestOptionalChineseProfileFieldsKeepValidUTF8(t *testing.T) {
	document := map[string]any{"school": strings.Repeat("大学", 100)}
	value := probeOptionalString(document, "school", 128)
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) != 128 {
		t.Fatal("长中文学校名称截断为非法UTF8")
	}
}
