package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type executionClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *executionClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.at }
func (c *executionClock) wait(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
	return nil
}

type httpExecutionFixture struct {
	server      *httptest.Server
	executor    *HTTPExecutor
	request     ExecutionRequest
	clock       *executionClock
	mu          sync.Mutex
	reports     []url.Values
	requests    int
	mutate      func(map[string]any, map[string]any)
	status      int
	failurePath string
	failureBody string
	timeline    string
	neverPass   bool
}

func newHTTPExecutionFixture(t *testing.T) *httpExecutionFixture {
	t.Helper()
	f := &httpExecutionFixture{clock: &executionClock{at: time.Unix(1700000000, 0)}}
	f.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests++
		if cookie, err := request.Cookie("fixture_session"); err != nil || cookie.Value != "fixture-authorized-session" {
			w.WriteHeader(401)
			return
		}
		if f.status != 0 && (f.failurePath == "" || f.failurePath == request.URL.Path) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(f.status)
			fmt.Fprint(w, f.failureBody)
			return
		}
		switch request.URL.Path {
		case "/cards":
			defaults := map[string]any{"courseid": "100", "clazzId": "200", "cpi": "300", "userid": "500", "fid": "114", "reportTimeInterval": 30, "reportUrl": f.server.URL + "/multimedia/log/a/300", "initdataUrl": f.server.URL + "/timeline"}
			task := map[string]any{"type": "video", "objectId": "video-object", "jobid": "video-job", "playTime": 30000, "isPassed": false, "attDuration": 90, "attDurationEnc": "fixture-duration-claim", "otherInfo": "node-rt_d-ds0&courseId=100"}
			if f.mutate != nil {
				f.mutate(defaults, task)
			}
			body, _ := json.Marshal(map[string]any{"defaults": defaults, "attachments": []any{task}})
			module := "video"
			if attachmentKind(task) == "audio" {
				module = "audio"
			}
			fmt.Fprintf(w, `<iframe src="/ananas/modules/%s/index.html"></iframe><script>mArg = %s;</script>`, module, body)
		case "/ananas/modules/video/index.html", "/ananas/modules/audio/index.html":
			fmt.Fprint(w, "<html><body>协议测试文档</body></html>")
		case "/ananas/status/video-object":
			fmt.Fprint(w, `{"status":"success","duration":90,"dtoken":"fixture-request-token"}`)
		case "/timeline":
			fmt.Fprint(w, f.timeline)
		case "/multimedia/log/a/300/fixture-request-token":
			module := "video"
			if request.URL.Query().Get("dtype") == "Audio" {
				module = "audio"
			}
			if request.Header.Get("Referer") != f.server.URL+"/ananas/modules/"+module+"/index.html" {
				t.Error("原生请求没有正常来源上下文")
			}
			query := request.URL.Query()
			for key, values := range query {
				if len(values) != 1 {
					t.Errorf("请求键 %s 重复", key)
				}
			}
			f.reports = append(f.reports, query)
			position, _ := strconv.Atoi(query.Get("playingTime"))
			_ = json.NewEncoder(w).Encode(map[string]any{"isPassed": !f.neverPass && position >= 90, "captcha": false})
		default:
			t.Errorf("出现未声明的请求路径 %s", request.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.server.Close)
	target, _ := url.Parse(f.server.URL)
	raw, _ := json.Marshal(Session{Authorized: true, UserAgent: "ByebyeOCS-Protocol-Fixture", Cookies: []Cookie{{Name: "fixture_session", Value: "fixture-authorized-session", Domain: target.Hostname(), Path: "/", Secure: true}}})
	f.request = ExecutionRequest{Session: raw, Task: PlatformTaskRef{Course: PlatformCourseRef{ExternalCourseID: "100", ExternalClassID: "200", CPI: "300"}, ChapterExternalID: "400", ObjectID: "video-object", TaskPointID: "video-job"}, MediaDurationSeconds: 90}
	var err error
	f.executor, err = NewHTTPExecutor(HTTPExecutorOptions{Enabled: true, Authorized: true, Concurrency: 2, ConfirmGrace: time.Minute, now: f.clock.now, wait: f.clock.wait, Endpoints: Endpoints{Cards: f.server.URL + "/cards", Catalog: f.server.URL + "/catalog", CourseList: f.server.URL + "/courses"}, httpOptions: httpOptions{AllowedHosts: []string{target.Hostname()}, allowPrivateNetworks: true, MinRequestInterval: 50 * time.Millisecond, newClient: func(jar http.CookieJar) *http.Client {
		client := f.server.Client()
		copy := *client
		copy.Jar = jar
		return &copy
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestHTTPExecutorNormalProtocolAndEvidence(t *testing.T) {
	f := newHTTPExecutionFixture(t)
	result, err := f.executor.Execute(context.Background(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Completed || result.Media.Available || result.Observation.Source != "chaoxing-http" || *result.Observation.PositionSeconds != 90 {
		t.Fatalf("执行结果或证据不符: %+v", result)
	}
	var positions, events []string
	for _, query := range f.reports {
		positions = append(positions, query.Get("playingTime"))
		events = append(events, query.Get("isdrag"))
		if query.Get("duration") != "90" || query.Get("clipTime") != "0_90" || query.Get("otherInfo") != "node-rt_d-ds0" || query.Get("rt") != "0.9" || query.Get("attDurationEnc") != "fixture-duration-claim" || query.Get("courseId") != "100" {
			t.Fatalf("平台原始字段未保持: %v", query)
		}
		if query.Has("courseEngineInfo") {
			t.Fatal("未知课程引擎状态被伪造为默认值")
		}
		if len(query.Get("enc")) != 32 {
			t.Fatal("签名缺失")
		}
	}
	if !reflect.DeepEqual(positions, []string{"30", "60", "90", "90"}) || !reflect.DeepEqual(events, []string{"3", "0", "0", "4"}) {
		t.Fatalf("没有按保存位置和普通节奏执行: %v/%v", positions, events)
	}
	if f.reports[0].Get("enc") != "bdf2142f22d715b2a3abf787b6e3fdbf" {
		t.Fatal("普通协议签名与固定向量不符")
	}
	if f.reports[1].Get("_t") != "1700000030000" {
		t.Fatal("请求时间没有使用真实时钟语义")
	}
	if f.executor.Capabilities().ProducesMediaEvidence || !f.executor.Capabilities().SafeLeaseRecovery {
		t.Fatal("执行器能力声明不符")
	}
}

func TestHTTPExecutorAcceptsFaceScheduledUnstartedTask(t *testing.T) {
	// 真实卡片：未开始过的视频没有 playTime，且随课程开启抓拍时下发抓拍时间点。
	f := newHTTPExecutionFixture(t)
	f.mutate = func(d, a map[string]any) {
		delete(a, "playTime")
		a["randomFaceCaptureTimeList"] = []any{float64(38)}
	}
	result, err := f.executor.Execute(context.Background(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Completed || *result.Observation.PositionSeconds != 90 {
		t.Fatalf("未开始的任务没有正常执行: %+v", result)
	}
	var positions []string
	for _, query := range f.reports {
		positions = append(positions, query.Get("playingTime"))
		if query.Get("videoFaceCaptureEnc") != "" {
			t.Fatal("缺少平台抓拍凭证时伪造了字段")
		}
	}
	if !reflect.DeepEqual(positions, []string{"0", "30", "60", "90", "90"}) {
		t.Fatalf("没有从零起步执行: %v", positions)
	}
}

func TestHTTPExecutorUnconfirmedDoesNotSucceed(t *testing.T) {
	f := newHTTPExecutionFixture(t)
	f.neverPass = true
	result, err := f.executor.Execute(context.Background(), f.request)
	var failure *Failure
	if !errors.As(err, &failure) || failure.Class != FailureCapabilityMissing || result.Completed || result.Media.Available {
		t.Fatalf("未确认请求被报为完成: %+v/%v", result, err)
	}
	if len(f.reports) > 6 {
		t.Fatal("平台未确认时出现无界请求")
	}
	for _, query := range f.reports {
		if query.Get("isdrag") == "4" {
			t.Fatal("未确认时提前发送结束请求")
		}
	}
}

func TestHTTPExecutorStopsOnPlatformFailures(t *testing.T) {
	for _, item := range []struct {
		name   string
		status int
		body   string
		want   FailureClass
	}{
		{"身份失效", 401, "private-response", FailureIdentityInvalid},
		{"拒绝访问", 403, "private-response", FailureForbidden},
		{"限流", 429, "private-response", FailureRateLimited},
		{"验证码", 200, "captcha: private-response", FailureVerificationNeeded},
		{"明确要求验证", 200, `{"captcha":true}`, FailureVerificationNeeded},
		{"拒绝请求与通过字段冲突", 200, `{"status":false,"isPassed":true}`, FailureCapabilityMissing},
		{"未知响应", 200, "private-response", FailureCapabilityMissing},
	} {
		t.Run(item.name, func(t *testing.T) {
			f := newHTTPExecutionFixture(t)
			f.status = item.status
			f.failureBody = item.body
			f.failurePath = "/multimedia/log/a/300/fixture-request-token"
			_, err := f.executor.Execute(context.Background(), f.request)
			var failure *Failure
			if !errors.As(err, &failure) || failure.Class != item.want {
				t.Fatalf("错误分类不符: %v", err)
			}
			if strings.Contains(err.Error(), "private-response") || strings.Contains(err.Error(), "fixture-request-token") {
				t.Fatal("错误暴露上游内容或令牌")
			}
			if item.status == 429 && failure.RetryAfter != 2*time.Minute {
				t.Fatal("限流等待信息丢失")
			}
			if len(f.reports) != 0 || f.requests != 4 {
				t.Fatalf("出错后出现重复请求: %d", f.requests)
			}
		})
	}
}

func TestHTTPExecutorRejectsUnsafeTaskContexts(t *testing.T) {
	for _, item := range []struct {
		name   string
		mutate func(map[string]any, map[string]any)
	}{
		{"课程不符", func(d, a map[string]any) { d["courseid"] = "999" }},
		{"任务不符", func(d, a map[string]any) { a["jobid"] = "wrong-job" }},
		{"无任务点附件", func(d, a map[string]any) { delete(a, "jobid") }},
		{"保存位置类型错误（缺省按零起步）", func(d, a map[string]any) { a["playTime"] = "unknown" }},
		{"保存位置类型错误", func(d, a map[string]any) { a["playTime"] = false }},
		{"位置超长", func(d, a map[string]any) { a["playTime"] = 91000 }},
		{"请求间隔过短", func(d, a map[string]any) { d["reportTimeInterval"] = 1 }},
		{"未知比例", func(d, a map[string]any) { a["otherInfo"] = "node-rt_4" }},
		{"课程参数注入", func(d, a map[string]any) { a["otherInfo"] = "node-rt_d&courseId=100&playingTime=90" }},
		{"跨域请求入口", func(d, a map[string]any) { d["reportUrl"] = "https://metadata.example.invalid/multimedia/log/a/300" }},
		{"错误协议路径", func(d, a map[string]any) { d["reportUrl"] = "https://mooc1.chaoxing.com/other/300" }},
		{"未知引擎上下文", func(d, a map[string]any) { d["courseEngineInfo"] = "unknown" }},
	} {
		t.Run(item.name, func(t *testing.T) {
			f := newHTTPExecutionFixture(t)
			f.mutate = item.mutate
			result, err := f.executor.Execute(context.Background(), f.request)
			if err == nil || result.Completed || len(f.reports) != 0 {
				t.Fatalf("不安全上下文触发执行: %+v/%v", result, err)
			}
		})
	}
}

func TestHTTPExecutorSeparatesPlayerInteractions(t *testing.T) {
	for _, body := range []string{`[{"type":"question"}]`, `{"objects":[{"style":"InteractiveQuiz","datas":[{}]}]}`, `{"unexpected":true}`} {
		f := newHTTPExecutionFixture(t)
		f.timeline = body
		f.mutate = func(d, a map[string]any) { a["mid"] = "fixture-mid" }
		result, err := f.executor.Execute(context.Background(), f.request)
		if err != nil || !result.Completed || len(f.reports) == 0 {
			t.Fatalf("前端嵌题被误判成人脸阻断：%+v/%v", result, err)
		}
	}
	f := newHTTPExecutionFixture(t)
	f.timeline = `{"data":[]}`
	f.mutate = func(d, a map[string]any) { a["mid"] = "fixture-mid"; d["courseEngineInfo"] = true }
	if _, err := f.executor.Execute(context.Background(), f.request); err != nil {
		t.Fatal(err)
	}
	if f.reports[0].Get("courseEngineInfo") != "true" {
		t.Fatal("显式平台引擎上下文丢失")
	}
}

func TestHTTPExecutorConcurrentSlotsAndCancellation(t *testing.T) {
	f := newHTTPExecutionFixture(t)
	ready := make(chan struct{}, 2)
	f.executor.options.wait = func(ctx context.Context, _ time.Duration) error {
		ready <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var group sync.WaitGroup
	for range 2 {
		group.Add(1)
		go func() {
			defer group.Done()
			result, err := f.executor.Execute(ctx, f.request)
			if err == nil || !result.StopAcknowledged {
				t.Error("并发请求未安全取消")
			}
		}()
	}
	for range 2 {
		select {
		case <-ready:
		case <-time.After(3 * time.Second):
			t.Fatal("不同任务无法并发进入原生执行器")
		}
	}
	_, err := f.executor.Execute(context.Background(), f.request)
	var failure *Failure
	if !errors.As(err, &failure) || failure.Class != FailureRateLimited {
		t.Fatal("原生执行并发上限未生效")
	}
	cancel()
	group.Wait()
}

func TestHTTPExecutorAuthorizationCancellationAndLimits(t *testing.T) {
	f := newHTTPExecutionFixture(t)
	f.executor.options.Authorized = false
	if _, err := f.executor.Execute(context.Background(), f.request); err == nil || f.requests != 0 {
		t.Fatal("未授权仍发送请求")
	}
	f.executor.options.Authorized = true
	f.request.StopRequested = true
	result, err := f.executor.Execute(context.Background(), f.request)
	if err == nil || !result.StopAcknowledged || f.requests != 0 {
		t.Fatal("停止请求未在网络操作前生效")
	}
	f.request.StopRequested = false
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.executor.options.wait = func(ctx context.Context, d time.Duration) error { cancel(); return ctx.Err() }
	result, err = f.executor.Execute(ctx, f.request)
	if err == nil || !result.StopAcknowledged || result.Completed || len(f.reports) != 1 {
		t.Fatal("执行取消后仍请求平台或误报完成")
	}
	for _, options := range []HTTPExecutorOptions{{Concurrency: 257}, {MaxDuration: 25 * time.Hour}, {ConfirmGrace: time.Hour}} {
		if _, err := NewHTTPExecutor(options); err == nil {
			t.Fatal("无界执行预算被接受")
		}
	}
}

func TestHTTPExecutorReportsProgressDuringExecution(t *testing.T) {
	f := newHTTPExecutionFixture(t)
	var values []float64
	f.request.ReportObservation = func(_ context.Context, observation Observation) error {
		if observation.Fraction == nil || observation.Source != "chaoxing-http" {
			t.Fatal("观察缺少进度与来源")
		}
		values = append(values, *observation.Fraction)
		return nil
	}
	result, err := f.executor.Execute(context.Background(), f.request)
	if err != nil || !result.Completed || len(values) < 2 || values[0] >= values[len(values)-1] || values[len(values)-1] != 1 || result.Media.Available {
		t.Fatalf("执行中观察没有回传：%v/%+v/%v", values, result, err)
	}
}

// 资源检查显式运行普通60秒请求序列，仅连接本测试创建的TLS协议夹具。
func TestHTTPExecutorResourceScenario(t *testing.T) {
	if os.Getenv("BYEBYEOCS_RUN_RESOURCE_TEST") != "1" {
		t.Skip("资源检查需要显式启用，并在受限控制组中运行")
	}
	fixture := newHTTPExecutionFixture(t)
	fixture.executor.options.now = time.Now
	fixture.executor.options.wait = waitHTTPExecution
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	started := time.Now()
	result, err := fixture.executor.Execute(ctx, fixture.request)
	if err != nil || !result.Completed || result.Media.Available {
		t.Fatalf("原生请求资源场景未完成: %v", err)
	}
	if time.Since(started) < time.Minute || len(fixture.reports) != 4 {
		t.Fatal("资源检查未使用真实等待时间和完整普通请求序列")
	}
}

func TestAudioUsesAudioProtocolAtNormalElapsedTime(t *testing.T) {
	for _, platformType := range []string{"audio", "video"} {
		t.Run(platformType, func(t *testing.T) {
			f := newHTTPExecutionFixture(t)
			f.request.TaskKind = "audio"
			f.request.Task.CardIndex = 2
			f.mutate = func(defaults, task map[string]any) {
				task["type"] = platformType
				task["property"] = map[string]any{"type": ".mp3"}
			}
			result, err := f.executor.Execute(context.Background(), f.request)
			if err != nil || !result.Completed || result.Media.Available {
				t.Fatalf("音频执行或证据错误: %+v / %v", result, err)
			}
			if len(f.reports) != 4 || f.reports[0].Get("playingTime") != "30" || f.reports[1].Get("playingTime") != "60" {
				t.Fatal("音频没有按保存位置与实际经过时间执行")
			}
			for _, query := range f.reports {
				if query.Get("dtype") != "Audio" {
					t.Fatal("音频仍使用Video协议")
				}
			}
		})
	}
}

func TestMediaTitleContainingVerificationWordsDoesNotBlockExecution(t *testing.T) {
	f := newHTTPExecutionFixture(t)
	f.mutate = func(defaults, task map[string]any) {
		task["name"] = "请输入验证码与登录权限的案例分析"
	}
	result, err := f.executor.Execute(context.Background(), f.request)
	if err != nil || !result.Completed {
		t.Fatalf("课程标题被误判成平台验证要求: %+v / %v", result, err)
	}
}

func TestUnsupportedTaskDoesNotIssueRequests(t *testing.T) {
	f := newHTTPExecutionFixture(t)
	f.request.TaskKind = "other"
	_, err := f.executor.Execute(context.Background(), f.request)
	var failure *Failure
	if !errors.As(err, &failure) || failure.Class != FailureCapabilityMissing || f.requests != 0 {
		t.Fatalf("未支持类型发出了执行请求: %v / %d", err, f.requests)
	}
}
