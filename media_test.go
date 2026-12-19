package chaoxing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

type mediaTestClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *mediaTestClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.at }
func (c *mediaTestClock) advance(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}
func (c *mediaTestClock) wait(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.advance(d)
	return nil
}

type mediaFixture struct {
	server      *httptest.Server
	client      *Client
	session     Session
	request     MediaRunRequest
	clock       *mediaTestClock
	mu          sync.Mutex
	reports     []url.Values
	requests    int
	mutate      func(map[string]any, map[string]any)
	status      int
	failurePath string
	failureBody string
	neverPass   bool
}

func newMediaFixture(t *testing.T) *mediaFixture {
	t.Helper()
	f := &mediaFixture{clock: &mediaTestClock{at: time.Unix(1700000000, 0)}}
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
			defaults := map[string]any{
				"courseid":           "100",
				"clazzId":            "200",
				"cpi":                "300",
				"userid":             "500",
				"fid":                "114",
				"reportTimeInterval": 30,
				"reportUrl":          f.server.URL + "/multimedia/log/a/300",
			}
			task := map[string]any{
				"type":           "video",
				"objectId":       "video-object",
				"jobid":          "video-job",
				"playTime":       30000,
				"isPassed":       false,
				"attDuration":    90,
				"attDurationEnc": "fixture-duration-claim",
				"otherInfo":      "node-rt_d-ds0&courseId=100",
			}
			if f.mutate != nil {
				f.mutate(defaults, task)
			}
			body, _ := json.Marshal(map[string]any{"defaults": defaults, "attachments": []any{task}})
			module := "video"
			if protocol.AttachmentKind(task) == "audio" {
				module = "audio"
			}
			http.SetCookie(w, &http.Cookie{Name: "card_rot", Value: "v1", Path: "/", Secure: true})
			fmt.Fprintf(w, `<iframe src="/ananas/modules/%s/index.html"></iframe><script>mArg = %s;</script>`, module, body)
		case "/ananas/modules/video/index.html", "/ananas/modules/audio/index.html":
			fmt.Fprint(w, "<html><body>协议测试文档</body></html>")
		case "/ananas/status/video-object":
			fmt.Fprint(w, `{"status":"success","duration":90,"dtoken":"fixture-request-token"}`)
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
	f.session = Session{
		Authorized: true,
		UserAgent:  "ByebyeOCS-Protocol-Fixture",
		Cookies:    []Cookie{{Name: "fixture_session", Value: "fixture-authorized-session", Domain: target.Hostname(), Path: "/", Secure: true}},
	}
	f.request = MediaRunRequest{
		Task: TaskRef{
			Course:      CourseRef{CourseID: "100", ClassID: "200", CPI: "300"},
			ChapterID:   "400",
			ObjectID:    "video-object",
			TaskPointID: "video-job",
		},
		MediaDurationSeconds: 90,
	}
	var err error
	f.client, err = NewClient(ClientOptions{
		Capabilities: CapabilitiesConfig{AllowExecute: true},
		Network:      NetworkOptions{AllowedHosts: []string{target.Hostname()}, AllowPrivateNetworks: true},
		Pacing:       PacingConfig{RequestIntervalMs: 50},
		Execution:    ExecutionConfig{Concurrency: 2, ConfirmGraceSec: 60},
		Endpoints:    Endpoints{Cards: f.server.URL + "/cards", Catalog: f.server.URL + "/catalog", CourseList: f.server.URL + "/courses"},
		Transport:    NewNetHTTPTransport(f.server.Client()),
		Now:          f.clock.now,
		Wait:         f.clock.wait,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.client.Close)
	return f
}

func TestRunMediaNormalProtocolAndEvents(t *testing.T) {
	f := newMediaFixture(t)
	var fractions []float64
	result, err := f.client.RunMedia(context.Background(), f.session, f.request, func(_ context.Context, ev MediaEvent) error {
		if ev.Observation.Fraction == nil || ev.Observation.Source != "chaoxing-http" {
			t.Fatal("观察事件缺少进度与来源")
		}
		fractions = append(fractions, *ev.Observation.Fraction)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Completed || result.Media.Available || result.Observation.Source != "chaoxing-http" || *result.Observation.PositionSeconds != 90 {
		t.Fatalf("执行结果不符: %+v", result)
	}
	if len(fractions) < 2 || fractions[0] >= fractions[len(fractions)-1] || fractions[len(fractions)-1] != 1 {
		t.Fatalf("执行事件进度异常: %v", fractions)
	}
	var positions, events []string
	for _, query := range f.reports {
		positions = append(positions, query.Get("playingTime"))
		events = append(events, query.Get("isdrag"))
		if query.Get("duration") != "90" || query.Get("clipTime") != "0_90" || query.Get("otherInfo") != "node-rt_d-ds0" || query.Get("rt") != "0.9" {
			t.Fatalf("平台原始字段未保持: %v", query)
		}
		if query.Has("courseEngineInfo") {
			t.Fatal("未知课程引擎状态被伪造为默认值")
		}
	}
	if !reflect.DeepEqual(positions, []string{"30", "60", "90", "90"}) || !reflect.DeepEqual(events, []string{"3", "0", "0", "4"}) {
		t.Fatalf("上报序列异常: %v / %v", positions, events)
	}
	if f.reports[0].Get("enc") != "bdf2142f22d715b2a3abf787b6e3fdbf" {
		t.Fatal("普通协议签名与固定向量不符")
	}
	if f.reports[1].Get("_t") != "1700000030000" {
		t.Fatal("请求时间未使用时钟语义")
	}
}

// 验证移动端/外部队列核心能力：PrepareMedia -> JSON 序列化持久化断点 -> StepMedia 分步推进至完成。
func TestStepwiseMediaSerializableCheckpointResume(t *testing.T) {
	f := newMediaFixture(t)
	plan, err := f.client.PrepareMedia(context.Background(), f.session, MediaPrepareRequest{
		Task:                 f.request.Task,
		MediaDurationSeconds: 90,
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.DurationSec != 90 || plan.InitialPositionSec != 30 || plan.ReportIntervalSec != 30 {
		t.Fatalf("准备计划异常: %+v", plan)
	}
	// 模拟 Android DataStore / 数据库将断点计划与更新后会话持久化再反序列化恢复。
	rawPlan, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	var restored MediaPlan
	if err := json.Unmarshal(rawPlan, &restored); err != nil {
		t.Fatal(err)
	}
	if len(restored.UpdatedSession.Cookies) < 2 {
		t.Fatalf("PrepareMedia 未导出轮换后的 Cookie: %+v", restored.UpdatedSession)
	}

	step1, err := f.client.StepMedia(context.Background(), restored.UpdatedSession, MediaStepRequest{Plan: restored, Event: 3})
	if err != nil || step1.Passed || step1.NextReportAfterMs != 30_000 {
		t.Fatalf("首步上报异常: %+v / %v", step1, err)
	}
	f.clock.advance(30 * time.Second)
	step2, err := f.client.StepMedia(context.Background(), step1.UpdatedSession, MediaStepRequest{Plan: step1.Plan, Event: 0})
	if err != nil || step2.Passed || step2.Plan.CurrentPositionSec != 60 {
		t.Fatalf("第二步上报异常: %+v / %v", step2, err)
	}
	f.clock.advance(30 * time.Second)
	step3, err := f.client.StepMedia(context.Background(), step2.UpdatedSession, MediaStepRequest{Plan: step2.Plan, Event: 0})
	if err != nil || !step3.Passed || !step3.Completed || step3.NextReportAfterMs != 0 {
		t.Fatalf("完成步上报异常: %+v / %v", step3, err)
	}
}

func TestRunMediaUnstartedFaceListAudioAndFailures(t *testing.T) {
	// 未开始视频无 playTime 且含抓拍时间点列表。
	f := newMediaFixture(t)
	f.mutate = func(d, a map[string]any) {
		delete(a, "playTime")
		a["randomFaceCaptureTimeList"] = []any{float64(38)}
	}
	res, err := f.client.RunMedia(context.Background(), f.session, f.request, nil)
	if err != nil || !res.Completed || *res.Observation.PositionSeconds != 90 {
		t.Fatalf("未开始任务执行失败: %+v / %v", res, err)
	}

	// 音频任务使用 Audio 协议。
	for _, platformType := range []string{"audio", "video"} {
		t.Run("audio_"+platformType, func(t *testing.T) {
			af := newMediaFixture(t)
			af.request.TaskKind = "audio"
			af.request.Task.CardIndex = 2
			af.mutate = func(d, a map[string]any) {
				a["type"] = platformType
				a["property"] = map[string]any{"type": ".mp3"}
			}
			ar, err := af.client.RunMedia(context.Background(), af.session, af.request, nil)
			if err != nil || !ar.Completed || len(af.reports) != 4 {
				t.Fatalf("音频执行异常: %+v / %v", ar, err)
			}
			for _, q := range af.reports {
				if q.Get("dtype") != "Audio" {
					t.Fatal("音频未使用 Audio 协议")
				}
			}
		})
	}

	// 永不通过时受预算上限约束且不发送结束事件。
	uf := newMediaFixture(t)
	uf.neverPass = true
	ur, err := uf.client.RunMedia(context.Background(), uf.session, uf.request, nil)
	var protoErr *Error
	if !errors.As(err, &protoErr) || protoErr.Class != FailureCapabilityMissing || protoErr.Code != protocol.CodeMediaBudgetExceeded || ur.Completed {
		t.Fatalf("未确认预算中止异常: %+v / %v", ur, err)
	}
	for _, q := range uf.reports {
		if q.Get("isdrag") == "4" {
			t.Fatal("未确认时提前发送结束请求")
		}
	}

	// 平台失败状态分类且不泄露上游响应。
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
			ff := newMediaFixture(t)
			ff.status = item.status
			ff.failureBody = item.body
			ff.failurePath = "/multimedia/log/a/300/fixture-request-token"
			_, err := ff.client.RunMedia(context.Background(), ff.session, ff.request, nil)
			var pe *Error
			if !errors.As(err, &pe) || pe.Class != item.want {
				t.Fatalf("错误分类不符: %v", err)
			}
			if strings.Contains(err.Error(), "private-response") || strings.Contains(err.Error(), "fixture-request-token") {
				t.Fatal("错误暴露上游内容或令牌")
			}
			if item.status == 429 && pe.RetryAfterDuration() != 2*time.Minute {
				t.Fatalf("限流退避时间丢失: %d", pe.RetryAfterMs)
			}
		})
	}
}

func TestRunMediaConcurrencySlotsAndCancellation(t *testing.T) {
	f := newMediaFixture(t)
	ready := make(chan struct{}, 2)
	f.client.wait = func(ctx context.Context, _ time.Duration) error {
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
			res, err := f.client.RunMedia(ctx, f.session, f.request, nil)
			if err == nil || !res.StopAcknowledged {
				t.Error("并发任务未安全取消")
			}
		}()
	}
	for range 2 {
		select {
		case <-ready:
		case <-time.After(3 * time.Second):
			t.Fatal("不同任务无法并发进入执行器")
		}
	}
	_, err := f.client.RunMedia(context.Background(), f.session, f.request, nil)
	var pe *Error
	if !errors.As(err, &pe) || pe.Class != FailureRateLimited {
		t.Fatalf("执行并发上限未生效: %v", err)
	}
	cancel()
	group.Wait()
}

func TestRunMediaUnsafeContextsRejected(t *testing.T) {
	for _, item := range []struct {
		name   string
		mutate func(map[string]any, map[string]any)
	}{
		{"课程不符", func(d, a map[string]any) { d["courseid"] = "999" }},
		{"任务不符", func(d, a map[string]any) { a["jobid"] = "wrong-job" }},
		{"无任务点附件", func(d, a map[string]any) { delete(a, "jobid") }},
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
			f := newMediaFixture(t)
			f.mutate = item.mutate
			res, err := f.client.RunMedia(context.Background(), f.session, f.request, nil)
			if err == nil || res.Completed || len(f.reports) != 0 {
				t.Fatalf("不安全上下文触发执行: %+v / %v", res, err)
			}
		})
	}
}

func TestStepMediaBudgetEnforcementAndPlanValidation(t *testing.T) {
	f := newMediaFixture(t)
	f.neverPass = true
	plan, err := f.client.PrepareMedia(context.Background(), f.session, MediaPrepareRequest{
		Task:                 f.request.Task,
		TaskKind:             "video",
		MediaDurationSeconds: 90,
	})
	if err != nil {
		t.Fatalf("PrepareMedia 失败: %v", err)
	}

	// 1. 恢复断点篡改 ReportURL 路径 -> 必须被拒绝。
	badURLPlan := plan
	badURLPlan.ReportURL = f.server.URL + "/evil/report"
	var protoErr *Error
	if _, err := f.client.StepMedia(context.Background(), plan.UpdatedSession, MediaStepRequest{Plan: badURLPlan, Event: 0}); !errors.As(err, &protoErr) || protoErr.Code != protocol.CodeUpstreamBlockedURL {
		t.Fatalf("非法 ReportURL 路径未被拦截: %v", err)
	}

	// 2. 恢复断点篡改 DurationSec 超出 MaxDurationSec -> 必须被拒绝。
	badDurPlan := plan
	badDurPlan.DurationSec = int(f.client.execution.MaxDurationSec) + 100
	if _, err := f.client.StepMedia(context.Background(), plan.UpdatedSession, MediaStepRequest{Plan: badDurPlan, Event: 0}); !errors.As(err, &protoErr) || protoErr.Code != protocol.CodeMediaUnsupported {
		t.Fatalf("超限 DurationSec 未被拦截: %v", err)
	}

	// 3. 推进时钟越过 DeadlineAt 后调用 StepMedia -> 直接返回 CodeMediaBudgetExceeded 且不发请求。
	f.clock.advance(plan.DeadlineAt.Sub(f.clock.now()) + time.Second)
	beforeReports := len(f.reports)
	_, err = f.client.StepMedia(context.Background(), plan.UpdatedSession, MediaStepRequest{Plan: plan, Event: 0})
	if !errors.As(err, &protoErr) || protoErr.Class != FailureCapabilityMissing || protoErr.Code != protocol.CodeMediaBudgetExceeded {
		t.Fatalf("超出预算截止时间未返回 CodeMediaBudgetExceeded: %v", err)
	}
	if len(f.reports) != beforeReports {
		t.Fatal("预算耗尽后不应继续发送上报请求")
	}
}

func TestPrepareMediaDetectsCaptchaAndLoginOnCards(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want FailureClass
	}{
		{"卡片返回验证码", "captcha: verify required", FailureVerificationNeeded},
		{"卡片返回登录页", `<html><form action="https://passport2.chaoxing.com/login">fanyalogin</form></html>`, FailureIdentityInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMediaFixture(t)
			f.status = http.StatusOK
			f.failurePath = "/cards"
			f.failureBody = tc.body
			_, err := f.client.PrepareMedia(context.Background(), f.session, MediaPrepareRequest{
				Task:     f.request.Task,
				TaskKind: "video",
			})
			var protoErr *Error
			if !errors.As(err, &protoErr) || protoErr.Class != tc.want {
				t.Fatalf("卡片异常分类错误: got=%v want=%s", err, tc.want)
			}
		})
	}
}
