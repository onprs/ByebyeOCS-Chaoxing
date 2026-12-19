package bridge_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
	"github.com/onprs/ByebyeOCS-Chaoxing/bridge"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json marshal failed: %v", err)
	}
	return raw
}

// mockHostTransport 模拟 Android OkHttp / Python httpx 等外部宿主仅实现单跳 HTTP JSON 转发。
type mockHostTransport struct {
	client *http.Client
	calls  atomic.Int64
}

func newMockHostTransport(server *httptest.Server) *mockHostTransport {
	base := server.Client()
	return &mockHostTransport{
		client: &http.Client{
			Transport: base.Transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (m *mockHostTransport) DoJSON(reqJSON []byte) ([]byte, error) {
	m.calls.Add(1)
	var req protocol.HTTPRequest
	if err := json.Unmarshal(reqJSON, &req); err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequest(req.Method, req.URL, bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	for k, vals := range req.Headers {
		for _, v := range vals {
			httpReq.Header.Add(k, v)
		}
	}
	resp, err := m.client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	out := protocol.HTTPResponse{
		StatusCode: resp.StatusCode,
		FinalURL:   resp.Request.URL.String(),
		Headers:    resp.Header.Clone(),
		Body:       body,
	}
	return json.Marshal(out)
}

// mockHostCache 模拟外部持久化缓存（如 Android Room / SQLite）。
type mockHostCache struct {
	mu     sync.Mutex
	items  map[string][]byte
	loads  int
	stores int
}

func newMockHostCache() *mockHostCache {
	return &mockHostCache{items: map[string][]byte{}}
}

func (c *mockHostCache) LoadCardIndexesJSON(key string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loads++
	v, ok := c.items[key]
	if !ok {
		return nil, nil
	}
	return bytes.Clone(v), nil
}

func (c *mockHostCache) StoreCardIndexesJSON(key string, entryJSON []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stores++
	c.items[key] = bytes.Clone(entryJSON)
	return nil
}

type recordingEventSink struct {
	mu     sync.Mutex
	events []bridge.JobEvent
}

func (s *recordingEventSink) OnEvent(eventJSON []byte) {
	var ev bridge.JobEvent
	if json.Unmarshal(eventJSON, &ev) == nil {
		s.mu.Lock()
		s.events = append(s.events, ev)
		s.mu.Unlock()
	}
}

func (s *recordingEventSink) snapshot() []bridge.JobEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]bridge.JobEvent, len(s.events))
	copy(out, s.events)
	return out
}

func TestBridgeSchemaMatchesImplementation(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "schema", "bridge-v1.schema.json"))
	if err != nil {
		t.Fatalf("读取 schema 失败: %v", err)
	}
	var doc struct {
		Defs map[string]struct {
			Enum []string `json:"enum"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析 schema 失败: %v", err)
	}

	assertSetEqual := func(name string, got, want []string) {
		t.Helper()
		a := append([]string(nil), got...)
		b := append([]string(nil), want...)
		sort.Strings(a)
		sort.Strings(b)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("%s 与实现不同步:\nschema=%v\ncode  =%v", name, a, b)
		}
	}

	assertSetEqual("MethodName", doc.Defs["MethodName"].Enum, bridge.SupportedMethods())
	assertSetEqual("JobMethodName", doc.Defs["JobMethodName"].Enum, bridge.SupportedJobMethods())

	wantClasses := []string{
		string(protocol.FailureTransient),
		string(protocol.FailureRateLimited),
		string(protocol.FailureVerificationNeeded),
		string(protocol.FailureIdentityInvalid),
		string(protocol.FailureForbidden),
		string(protocol.FailureCapabilityMissing),
		string(protocol.FailureInvalidTask),
		string(protocol.FailurePermanent),
		string(protocol.FailureAnswerUnavailable),
		string(protocol.FailureSubmissionUnknown),
		string(protocol.FailureStopped),
		string(protocol.FailureCancelled),
		string(protocol.FailurePlatformClosed),
	}
	assertSetEqual("FailureClass", doc.Defs["FailureClass"].Enum, wantClasses)

	wantCodes := []string{
		protocol.CodeCapabilityDisabled,
		protocol.CodeInvalidConfig,
		protocol.CodeInvalidCredentials,
		protocol.CodeTwoFactorRequired,
		protocol.CodeVerificationRequired,
		protocol.CodeSessionInvalid,
		protocol.CodeSessionExpired,
		protocol.CodeProbeFailed,
		protocol.CodeProbeNamespaceMismatch,
		protocol.CodeUpstreamRateLimited,
		protocol.CodeUpstreamForbidden,
		protocol.CodeUpstreamUnauthorized,
		protocol.CodeUpstreamUnavailable,
		protocol.CodeUpstreamTimeout,
		protocol.CodeUpstreamInterrupted,
		protocol.CodeUpstreamBlockedURL,
		protocol.CodeUpstreamResponseLimit,
		protocol.CodeParseUnrecognized,
		protocol.CodeInvalidTask,
		protocol.CodeTaskConflict,
		protocol.CodeMediaBudgetExceeded,
		protocol.CodeMediaUnsupported,
		protocol.CodeWorkClosed,
		protocol.CodeWorkFingerprintChanged,
		protocol.CodeWorkAnswerUnavailable,
		protocol.CodeWorkSubmissionUnknown,
		protocol.CodeWorkRejected,
		protocol.CodeSecretFontDecodeFailed,
		protocol.CodeSecretFontRefMissing,
		protocol.CodeStopped,
		protocol.CodeCancelled,
		protocol.CodeBridgeInvalidRequest,
		protocol.CodeBridgeUnknownMethod,
		protocol.CodeBridgeHandleNotFound,
		protocol.CodeInternal,
	}
	assertSetEqual("ErrorCode", doc.Defs["ErrorCode"].Enum, wantCodes)

	var fullDoc struct {
		Defs map[string]any `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &fullDoc); err != nil {
		t.Fatalf("解析完整 schema 失败: %v", err)
	}

	// 1. 校验每个 $ref 均指向已存在的 $defs 定义，防止断链。
	var checkRefs func(node any)
	checkRefs = func(node any) {
		switch v := node.(type) {
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				if !strings.HasPrefix(ref, "#/$defs/") {
					t.Errorf("不支持的外部或相对 $ref: %s", ref)
				} else {
					target := strings.TrimPrefix(ref, "#/$defs/")
					if _, exists := fullDoc.Defs[target]; !exists {
						t.Errorf("悬空 $ref 目标不存在: %s", ref)
					}
				}
			}
			for _, child := range v {
				checkRefs(child)
			}
		case []any:
			for _, item := range v {
				checkRefs(item)
			}
		}
	}
	checkRefs(fullDoc.Defs)

	// 2. 校验 MethodSchemas 覆盖全部 37 个同步方法且均含 params 与 result。
	methodSchemas, _ := fullDoc.Defs["MethodSchemas"].(map[string]any)
	methodProps, _ := methodSchemas["properties"].(map[string]any)
	schemaMethods := make([]string, 0, len(methodProps))
	for name, entry := range methodProps {
		schemaMethods = append(schemaMethods, name)
		spec, _ := entry.(map[string]any)
		props, _ := spec["properties"].(map[string]any)
		if props["params"] == nil || props["result"] == nil {
			t.Errorf("MethodSchemas[%s] 缺少 params 或 result 定义", name)
		}
	}
	assertSetEqual("MethodSchemas", schemaMethods, bridge.SupportedMethods())

	// 3. 校验 JobMethodSchemas 覆盖全部后台任务方法且均含 params、start_result 与 completed_payload。
	jobSchemas, _ := fullDoc.Defs["JobMethodSchemas"].(map[string]any)
	jobProps, _ := jobSchemas["properties"].(map[string]any)
	schemaJobs := make([]string, 0, len(jobProps))
	for name, entry := range jobProps {
		schemaJobs = append(schemaJobs, name)
		spec, _ := entry.(map[string]any)
		props, _ := spec["properties"].(map[string]any)
		if props["params"] == nil || props["start_result"] == nil || props["completed_payload"] == nil {
			t.Errorf("JobMethodSchemas[%s] 缺少 params / start_result / completed_payload 定义", name)
		}
	}
	assertSetEqual("JobMethodSchemas", schemaJobs, bridge.SupportedJobMethods())
}

func TestBridgeRegistryAndHostTransportEndToEnd(t *testing.T) {
	var cardListHits atomic.Int64
	var documentHits atomic.Int64

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fanyalogin":
			http.SetCookie(w, &http.Cookie{Name: "UID", Value: "1001", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "_uid", Value: "1001", Path: "/"})
			io.WriteString(w, `{"status":true}`)
		case "/profile":
			http.SetCookie(w, &http.Cookie{Name: "rot", Value: "v2", Path: "/"})
			io.WriteString(w, `<html><span id="uid">1001</span><input id="messageName" value="桥接同学"/></html>`)
		case "/courses":
			io.WriteString(w, `<li class="course" courseId="11" clazzId="22"><a href="https://mooc1.chaoxing.com/visit/stucoursemiddle?courseid=11&clazzid=22&cpi=33">桥接课程</a><p class="line2">李老师</p></li>`)
		case "/catalog":
			io.WriteString(w, `<div class="chapter_item" onclick="toOld('11','44','22')"><span class="catalog_name">第一章</span><input class="knowledgeJobCount" value="1"></div>`)
		case "/study":
			cardListHits.Add(1)
			io.WriteString(w, `<div id="prev_tab"><ul class="prev_ul"><li cardid="1">卡0</li></ul></div>`)
		case "/cards":
			io.WriteString(w, `<script>mArg = {"defaults":{"userid":"1001","cpi":"33","clazzId":"22","courseid":"11","knowledgeid":"44","lastModifyTime":1700000001000,"reportUrl":"https://`+r.Host+`/report"},"attachments":[{"type":"document","jobid":"jdoc1","objectId":"objdoc1","isPassed":false,"property":{"jobid":"jdoc1","objectid":"objdoc1","name":"课件.pdf"},"jtoken":"tok123"}]};</script>`)
		case "/ananas/job/document":
			documentHits.Add(1)
			io.WriteString(w, `{"status":true,"msg":"考核点已完成"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	parsedURL, _ := url.Parse(server.URL)
	transport := newMockHostTransport(server)
	cache := newMockHostCache()

	cfg := chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{
			AllowLogin:      true,
			AllowRead:       true,
			AllowExecute:    true,
			AllowSubmitWork: true,
		},
		Network: chaoxing.NetworkOptions{
			AllowedHosts:         []string{parsedURL.Hostname()},
			AllowPrivateNetworks: true,
		},
		Pacing: chaoxing.PacingConfig{
			ChapterConcurrency:     2,
			RequestIntervalMs:      50,
			RequestIntervalFloorMs: 1,
		},
		Endpoints: chaoxing.Endpoints{
			Login:          server.URL + "/fanyalogin",
			CourseList:     server.URL + "/courses",
			Catalog:        server.URL + "/catalog",
			Cards:          server.URL + "/cards",
			Study:          server.URL + "/study",
			AccountProfile: server.URL + "/profile",
		},
	}

	reg := bridge.NewRegistry()
	handle, envRaw := reg.CreateEngine(mustJSON(t, cfg), bridge.HostHooks{
		Transport: transport,
		Cache:     cache,
	})
	if handle <= 0 {
		t.Fatalf("CreateEngine 失败: %s", string(envRaw))
	}
	defer reg.CloseEngine(handle)

	// 1. meta.info / capabilities / stats / update_pacing
	var meta struct {
		SchemaVersion string   `json:"schema_version"`
		Provider      string   `json:"provider"`
		Methods       []string `json:"methods"`
		JobMethods    []string `json:"job_methods"`
	}
	if data, err := bridge.UnmarshalEnvelope[struct {
		SchemaVersion string   `json:"schema_version"`
		Provider      string   `json:"provider"`
		Methods       []string `json:"methods"`
		JobMethods    []string `json:"job_methods"`
	}](reg.Invoke(handle, "", "meta.info", nil)); err != nil {
		t.Fatalf("meta.info 失败: %v", err)
	} else {
		meta = data
	}
	if meta.SchemaVersion != bridge.SchemaVersion || meta.Provider != chaoxing.ProviderName {
		t.Fatalf("meta.info 不符合预期: %+v", meta)
	}

	if _, err := bridge.UnmarshalEnvelope[chaoxing.ClientStats](reg.Invoke(handle, "", "engine.update_pacing", mustJSON(t, chaoxing.PacingConfig{
		RequestIntervalMs: 15,
		RequestBurst:      6,
	}))); err != nil {
		t.Fatalf("engine.update_pacing 失败: %v", err)
	}

	// 2. auth.login_and_verify -> 校验登录 + 探针 + 宿主 Transport 调用与 Cookie 轮换
	verified, err := bridge.UnmarshalEnvelope[chaoxing.VerifiedSubject](reg.Invoke(handle, "c-login", "auth.login_and_verify", mustJSON(t, map[string]any{
		"credentials": chaoxing.Credentials{Account: "13800138000", Password: "secret"},
		"probe":       chaoxing.SubjectProbeRequest{},
	})))
	if err != nil {
		t.Fatalf("auth.login_and_verify 失败: %v", err)
	}
	if verified.Subject != "1001" || verified.DisplayName != "桥接同学" {
		t.Fatalf("核验主体不匹配: %+v", verified)
	}
	hasRotated := false
	for _, ck := range verified.Session.Cookies {
		if ck.Name == "rot" && ck.Value == "v2" {
			hasRotated = true
		}
	}
	if !hasRotated {
		t.Fatalf("未回传轮换后的 Cookie: %+v", verified.Session.Cookies)
	}
	if transport.calls.Load() < 2 {
		t.Fatalf("HostTransport 未被调用: %d", transport.calls.Load())
	}

	// 3. session.encode / session.decode 往返
	encodedRes, err := bridge.UnmarshalEnvelope[struct {
		RawJSON string `json:"raw_json"`
	}](reg.Invoke(handle, "", "session.encode", mustJSON(t, map[string]any{"session": verified.Session})))
	if err != nil || encodedRes.RawJSON == "" {
		t.Fatalf("session.encode 失败: %v", err)
	}
	decodedSession, err := bridge.UnmarshalEnvelope[chaoxing.Session](reg.Invoke(handle, "", "session.decode", mustJSON(t, map[string]any{"raw_json": encodedRes.RawJSON})))
	if err != nil || len(decodedSession.Cookies) == 0 {
		t.Fatalf("session.decode 失败: %v", err)
	}

	// 4. course.list -> course.discover（第二次应命中 HostCache，不再请求 /study）
	coursesRes, err := bridge.UnmarshalEnvelope[chaoxing.CourseListResult](reg.Invoke(handle, "", "course.list", mustJSON(t, map[string]any{
		"session": decodedSession,
	})))
	if err != nil || len(coursesRes.Courses) != 1 {
		t.Fatalf("course.list 失败: %v, len=%d", err, len(coursesRes.Courses))
	}
	courseRef := chaoxing.CourseRef{
		CourseID: coursesRes.Courses[0].CourseID,
		ClassID:  coursesRes.Courses[0].ClassID,
		CPI:      coursesRes.Courses[0].CPI,
	}
	snap1, err := bridge.UnmarshalEnvelope[chaoxing.CourseSnapshot](reg.Invoke(handle, "", "course.discover", mustJSON(t, map[string]any{
		"session": coursesRes.UpdatedSession,
		"course":  courseRef,
	})))
	if err != nil || len(snap1.Chapters) != 1 || len(snap1.Chapters[0].Attachments) != 1 || !reflect.DeepEqual(snap1.Chapters[0].CardIndexes, []int{0}) {
		t.Fatalf("首次 course.discover 失败: %v, snap=%+v", err, snap1)
	}
	if cardListHits.Load() != 1 {
		t.Fatalf("预期首次发现访问 /study 一次，实际 %d", cardListHits.Load())
	}
	if _, err := bridge.UnmarshalEnvelope[chaoxing.CourseSnapshot](reg.Invoke(handle, "", "course.discover", mustJSON(t, map[string]any{
		"session": snap1.UpdatedSession,
		"course":  courseRef,
	}))); err != nil {
		t.Fatalf("二次 course.discover 失败: %v", err)
	}
	if cardListHits.Load() != 1 {
		t.Fatalf("HostCache 未生效，/study 被重复访问 %d 次", cardListHits.Load())
	}

	// 5. task.check & document.execute
	att := snap1.Chapters[0].Attachments[0]
	taskRef := chaoxing.TaskRef{
		CardIndex:   att.CardIndex,
		Course:      courseRef,
		ChapterID:   snap1.Chapters[0].ChapterID,
		ObjectID:    att.ObjectID,
		TaskPointID: att.TaskPointID,
	}
	checkRes, err := bridge.UnmarshalEnvelope[chaoxing.TaskCheckResult](reg.Invoke(handle, "", "task.check", mustJSON(t, map[string]any{
		"session": snap1.UpdatedSession,
		"task":    taskRef,
	})))
	if err != nil || checkRes.Check.Status != chaoxing.CheckUnconfirmed {
		t.Fatalf("task.check 异常: %v, %+v", err, checkRes)
	}
	docRes, err := bridge.UnmarshalEnvelope[chaoxing.DocumentExecuteResult](reg.Invoke(handle, "", "document.execute", mustJSON(t, map[string]any{
		"session": checkRes.UpdatedSession,
		"task":    taskRef,
	})))
	if err != nil || !docRes.Completed || documentHits.Load() != 1 {
		t.Fatalf("document.execute 失败: %v, %+v, hits=%d", err, docRes, documentHits.Load())
	}

	// 6. 验证 Go 安全层仍在 HostTransport 之上拦截非法外部封面主机（不会触发 HostTransport）
	callsBeforeCover := transport.calls.Load()
	_, coverErr := bridge.UnmarshalEnvelope[map[string]any](reg.Invoke(handle, "", "course.cover", mustJSON(t, map[string]any{
		"url": "https://evil.example/cover.png",
	})))
	if coverErr == nil || coverErr.Code != protocol.CodeMediaUnsupported {
		t.Fatalf("非白名单主机未被安全层拦截: %+v", coverErr)
	}
	if transport.calls.Load() != callsBeforeCover {
		t.Fatalf("被拦截的封面请求不应进入 HostTransport")
	}

	// 7. 句柄与方法错误码检查
	if _, err := bridge.UnmarshalEnvelope[any](reg.Invoke(999999, "", "meta.info", nil)); err == nil || err.Code != protocol.CodeBridgeHandleNotFound {
		t.Fatalf("未知句柄应返回 CodeBridgeHandleNotFound: %+v", err)
	}
	if _, err := bridge.UnmarshalEnvelope[any](reg.Invoke(handle, "", "unknown.method", nil)); err == nil || err.Code != protocol.CodeBridgeUnknownMethod {
		t.Fatalf("未知方法应返回 CodeBridgeUnknownMethod: %+v", err)
	}
	if _, err := bridge.UnmarshalEnvelope[any](reg.Invoke(handle, "", "auth.login", []byte("{invalid"))); err == nil || err.Code != protocol.CodeBridgeInvalidRequest {
		t.Fatalf("无效 JSON 应返回 CodeBridgeInvalidRequest: %+v", err)
	}

	// 8. 关闭引擎后返回 CodeStopped
	if _, err := bridge.UnmarshalEnvelope[any](reg.CloseEngine(handle)); err != nil {
		t.Fatalf("CloseEngine 失败: %v", err)
	}
	if _, err := bridge.UnmarshalEnvelope[any](reg.Invoke(handle, "", "meta.info", nil)); err == nil || err.Code != protocol.CodeBridgeHandleNotFound {
		t.Fatalf("关闭后的句柄应已被移除: %+v", err)
	}
}

func TestBridgeStatelessWorkTwoPhaseAndCookieRotation(t *testing.T) {
	var gotRotatedCookie string
	var gotSubmittedAnswer string

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cards":
			http.SetCookie(w, &http.Cookie{Name: "worktok", Value: "step1", Path: "/"})
			io.WriteString(w, `<script>mArg = {"defaults":{"userid":"1001","cpi":"33","clazzId":"22","courseid":"11","knowledgeid":"44","ktoken":"ktok555"},"attachments":[{"type":"workid","jobid":"work-62df20e345ff464d9bbe4ea021025cc5","objectId":"work-62df20e345ff464d9bbe4ea021025cc5","property":{"workid":"62df20e345ff464d9bbe4ea021025cc5","jobid":"work-62df20e345ff464d9bbe4ea021025cc5"},"enc":"enc-555"}]};</script>`)
		case "/work":
			http.SetCookie(w, &http.Cookie{Name: "worktok", Value: "step2", Path: "/"})
			io.WriteString(w, `<html><body><form id="form1" action="/work/submit" method="post">
				<input type="hidden" name="courseId" value="11">
				<input type="hidden" name="classId" value="22">
				<input type="hidden" name="knowledgeid" value="44">
				<input type="hidden" name="api" value="1">
				<input type="hidden" name="workAnswerId" value="90001">
				<input type="hidden" name="totalQuestionNum" value="hash1">
				<input type="hidden" name="fullScore" value="100.0">
				<input type="hidden" name="oldWorkId" value="62df20e345ff464d9bbe4ea021025cc5">
				<input type="hidden" name="jobid" value="work-62df20e345ff464d9bbe4ea021025cc5">
				<input type="hidden" name="workRelationId" value="11020928">
				<input type="hidden" name="enc_work" value="5219a574b7571639ea6b9770bbc23da2">
				<input type="hidden" name="userId" value="1001">
				<input type="hidden" name="pyFlag" value="1">
				<div class="questionLi singleQuesId" data="901" id="question901">
					<div class="TiMu" data="0">
						<input type="hidden" name="answertype901" value="0">
						<div class="Zy_TItle"><div class="clearfix"><i class="fl">1</i><div class="fl"><span class="newZy_TItle">[单选题]</span>桥接单选题？</div></div></div>
						<ul class="stem_answer clearfix">
							<li class="clearfix"><input type="radio" name="answer901" value="A"><span class="num_option" data="A">A</span><div class="answer_p">选项甲</div></li>
							<li class="clearfix"><input type="radio" name="answer901" value="B"><span class="num_option" data="B">B</span><div class="answer_p">选项乙</div></li>
						</ul>
					</div>
				</div>
			</form></body></html>`)
		case "/work/submit":
			if ck, err := r.Cookie("worktok"); err == nil {
				gotRotatedCookie = ck.Value
			}
			_ = r.ParseForm()
			gotSubmittedAnswer = r.FormValue("answer901")
			io.WriteString(w, `{"status":true,"msg":"提交成功"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	parsedURL, _ := url.Parse(server.URL)
	eng, err := bridge.NewEngine(mustJSON(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true, AllowSubmitWork: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{parsedURL.Hostname()}, AllowPrivateNetworks: true},
		Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 50, RequestIntervalFloorMs: 1},
		Endpoints: chaoxing.Endpoints{
			Cards:      server.URL + "/cards",
			Work:       server.URL + "/work",
			WorkSubmit: server.URL + "/work/submit",
		},
	}), bridge.HostHooks{Transport: newMockHostTransport(server)})
	if err != nil {
		t.Fatalf("NewEngine 失败: %v", err)
	}
	defer eng.Close()

	session := chaoxing.Session{
		Authorized: true,
		UserAgent:  chaoxing.DefaultUserAgent,
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "1001", Domain: parsedURL.Hostname(), Path: "/"}},
	}
	task := chaoxing.TaskRef{
		Course:      chaoxing.CourseRef{CourseID: "11", ClassID: "22", CPI: "33"},
		ChapterID:   "44",
		ObjectID:    "work-62df20e345ff464d9bbe4ea021025cc5",
		TaskPointID: "work-62df20e345ff464d9bbe4ea021025cc5",
	}

	// 1. work.read
	readRes, protoErr := bridge.UnmarshalEnvelope[chaoxing.WorkReadResult](eng.Invoke("", "work.read", mustJSON(t, map[string]any{
		"session": session,
		"task":    task,
	})))
	if protoErr != nil || len(readRes.Sheet.Questions) != 1 {
		t.Fatalf("work.read 失败: %v, %+v", protoErr, readRes)
	}

	// 2. work.map_answer（纯离线映射答案）
	mapped, protoErr := bridge.UnmarshalEnvelope[chaoxing.WorkAnswer](eng.Invoke("", "work.map_answer", mustJSON(t, map[string]any{
		"question": readRes.Sheet.Questions[0],
		"raw":      "选项乙",
	})))
	if protoErr != nil || len(mapped.Values) != 1 || mapped.Values[0] != "B" {
		t.Fatalf("work.map_answer 失败: %v, %+v", protoErr, mapped)
	}

	// 3. work.prepare_submit（生成可跨进程/跨语言持久化的提交计划）
	plan, protoErr := bridge.UnmarshalEnvelope[chaoxing.WorkSubmissionPlan](eng.Invoke("", "work.prepare_submit", mustJSON(t, map[string]any{
		"session":     readRes.UpdatedSession,
		"task":        task,
		"fingerprint": readRes.Sheet.Fingerprint,
		"answers":     []chaoxing.WorkAnswer{mapped},
	})))
	if protoErr != nil || plan.AlreadySubmitted || len(plan.Form) == 0 {
		t.Fatalf("work.prepare_submit 失败: %v, %+v", protoErr, plan)
	}

	// 模拟宿主经过序列化落盘后再恢复提交
	planBytes := mustJSON(t, plan)
	var restoredPlan chaoxing.WorkSubmissionPlan
	if err := json.Unmarshal(planBytes, &restoredPlan); err != nil {
		t.Fatal(err)
	}

	// 4. work.commit_submit
	submitRes, protoErr := bridge.UnmarshalEnvelope[chaoxing.WorkSubmitResult](eng.Invoke("", "work.commit_submit", mustJSON(t, map[string]any{
		"session": restoredPlan.UpdatedSession,
		"plan":    restoredPlan,
	})))
	if protoErr != nil || !submitRes.Submission.Accepted {
		t.Fatalf("work.commit_submit 失败: %v, %+v", protoErr, submitRes)
	}
	if gotSubmittedAnswer != "B" {
		t.Fatalf("提交答案不匹配: got=%q want=B", gotSubmittedAnswer)
	}
	if gotRotatedCookie != "step2" {
		t.Fatalf("无状态多步传递未保留轮换 Cookie: got=%q want=step2", gotRotatedCookie)
	}
}

func TestBridgeStepwiseMediaAndManagedJobs(t *testing.T) {
	var reportCount atomic.Int64
	blockSlowJob := make(chan struct{})

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cards":
			io.WriteString(w, `<html><body><iframe module="insertvideo" src="/ananas/modules/video/index.html"></iframe><script>mArg = {"defaults":{"userid":"1001","fid":"123","cpi":"33","clazzId":"22","courseid":"11","knowledgeid":"44","reportUrl":"https://`+r.Host+`/multimedia/log/a/33","reportTimeInterval":60},"attachments":[{"type":"video","jobid":"vid-1","objectId":"obj-vid","otherInfo":"nodeId_44-cpi_33-rt_d","property":{"jobid":"vid-1","objectid":"obj-vid","rt":"0.9"}}]};</script></body></html>`)
		case "/ananas/modules/video/index.html":
			io.WriteString(w, `<html>player</html>`)
		case "/ananas/status/obj-vid":
			io.WriteString(w, `{"status":"success","dtoken":"dtok123","duration":120}`)
		case "/multimedia/log/a/33/dtok123":
			n := reportCount.Add(1)
			if r.URL.Query().Get("playingTime") == "120" || n >= 2 {
				io.WriteString(w, `{"isPassed":true}`)
				return
			}
			io.WriteString(w, `{"isPassed":false}`)
		case "/slow-catalog":
			select {
			case <-blockSlowJob:
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, `<div class="chapter_item" onclick="toOld('11','44','22')"><span class="catalog_name">慢章节</span></div>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	parsedURL, _ := url.Parse(server.URL)
	fakeNow := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return fakeNow
	}
	waitFn := func(ctx context.Context, d time.Duration) error {
		nowMu.Lock()
		fakeNow = fakeNow.Add(d)
		nowMu.Unlock()
		return ctx.Err()
	}

	sink := &recordingEventSink{}
	eng, err := bridge.NewEngine(mustJSON(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true, AllowExecute: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{parsedURL.Hostname()}, AllowPrivateNetworks: true},
		Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 50, RequestIntervalFloorMs: 1},
		Endpoints: chaoxing.Endpoints{
			Cards:   server.URL + "/cards",
			Catalog: server.URL + "/slow-catalog",
		},
	}), bridge.HostHooks{
		Transport: newMockHostTransport(server),
		EventSink: sink,
		Now:       nowFn,
		Wait:      waitFn,
	})
	if err != nil {
		t.Fatalf("NewEngine 失败: %v", err)
	}
	defer eng.Close()

	session := chaoxing.Session{
		Authorized: true,
		UserAgent:  chaoxing.DefaultUserAgent,
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "1001", Domain: parsedURL.Hostname(), Path: "/"}},
	}
	task := chaoxing.TaskRef{
		Course:      chaoxing.CourseRef{CourseID: "11", ClassID: "22", CPI: "33"},
		ChapterID:   "44",
		ObjectID:    "obj-vid",
		TaskPointID: "vid-1",
	}

	// 1. 分步音视频执行（media.prepare -> JSON 断点持久化 -> media.step）
	plan, protoErr := bridge.UnmarshalEnvelope[chaoxing.MediaPlan](eng.Invoke("", "media.prepare", mustJSON(t, map[string]any{
		"session":   session,
		"task":      task,
		"task_kind": "video",
	})))
	if protoErr != nil || plan.DurationSec != 120 {
		t.Fatalf("media.prepare 失败: %v, %+v", protoErr, plan)
	}
	posStart := 0
	step1, protoErr := bridge.UnmarshalEnvelope[chaoxing.MediaStepResult](eng.Invoke("", "media.step", mustJSON(t, map[string]any{
		"session":      plan.UpdatedSession,
		"plan":         plan,
		"position_sec": posStart,
		"event":        3,
	})))
	if protoErr != nil || step1.Completed {
		t.Fatalf("首次 media.step 失败: %v, %+v", protoErr, step1)
	}
	posEnd := 120
	step2, protoErr := bridge.UnmarshalEnvelope[chaoxing.MediaStepResult](eng.Invoke("", "media.step", mustJSON(t, map[string]any{
		"session":      step1.UpdatedSession,
		"plan":         step1.Plan,
		"position_sec": posEnd,
		"event":        4,
	})))
	if protoErr != nil || !step2.Completed || !step2.Passed {
		t.Fatalf("终态 media.step 失败: %v, %+v", protoErr, step2)
	}

	// 2. 托管异步任务 job.media.run：同时验证 EventSink 推流与 PollEvents 拉取
	reportCount.Store(0)
	startRes, protoErr := bridge.UnmarshalEnvelope[bridge.JobStartResult](eng.StartJob("job.media.run", mustJSON(t, map[string]any{
		"session":   session,
		"task":      task,
		"task_kind": "video",
	})))
	if protoErr != nil || startRes.JobID == "" {
		t.Fatalf("StartJob(job.media.run) 失败: %v", protoErr)
	}

	var allEvents []bridge.JobEvent
	var seq int64
	for range 20 {
		pollRes, pErr := bridge.UnmarshalEnvelope[bridge.JobPollResult](eng.PollEvents(startRes.JobID, seq, 2000))
		if pErr != nil {
			t.Fatalf("PollEvents 失败: %v", pErr)
		}
		allEvents = append(allEvents, pollRes.Events...)
		seq = pollRes.LastSeq
		if pollRes.Done {
			if pollRes.Status != "completed" {
				t.Fatalf("job.media.run 终态异常: %+v", pollRes)
			}
			break
		}
	}
	if len(allEvents) < 2 || allEvents[0].Type != "started" || allEvents[len(allEvents)-1].Type != "completed" {
		t.Fatalf("PollEvents 事件序列异常: %+v", allEvents)
	}
	if len(sink.snapshot()) < len(allEvents) {
		t.Fatalf("EventSink 未收到完整推送事件: sink=%d poll=%d", len(sink.snapshot()), len(allEvents))
	}

	// 3. 取消后台阻塞任务 job.course.discover
	slowStart, protoErr := bridge.UnmarshalEnvelope[bridge.JobStartResult](eng.StartJob("job.course.discover", mustJSON(t, map[string]any{
		"session": session,
		"course":  task.Course,
	})))
	if protoErr != nil {
		t.Fatalf("StartJob(job.course.discover) 失败: %v", protoErr)
	}
	cancelRes, protoErr := bridge.UnmarshalEnvelope[struct {
		Cancelled bool `json:"cancelled"`
	}](eng.Cancel(slowStart.JobID))
	if protoErr != nil || !cancelRes.Cancelled {
		t.Fatalf("Cancel(jobID) 失败: %v, %+v", protoErr, cancelRes)
	}
	close(blockSlowJob)
	deadline := time.Now().Add(3 * time.Second)
	cancelledSeen := false
	var slowSeq int64
	for time.Now().Before(deadline) {
		pollRes, pErr := bridge.UnmarshalEnvelope[bridge.JobPollResult](eng.PollEvents(slowStart.JobID, slowSeq, 500))
		if pErr != nil {
			t.Fatalf("PollEvents(slow) 失败: %v", pErr)
		}
		slowSeq = pollRes.LastSeq
		if pollRes.Done && pollRes.Status == "cancelled" {
			cancelledSeen = true
			break
		}
	}
	if !cancelledSeen {
		t.Fatal("取消后台任务后未收到 cancelled 终态事件")
	}

	// 4. 关闭后不再接受新任务或新命令
	eng.Close()
	if _, err := bridge.UnmarshalEnvelope[any](eng.Invoke("", "meta.info", nil)); err == nil || err.Code != protocol.CodeStopped {
		t.Fatalf("已关闭引擎 Invoke 应返回 CodeStopped: %+v", err)
	}
	if _, err := bridge.UnmarshalEnvelope[any](eng.StartJob("job.media.run", nil)); err == nil || err.Code != protocol.CodeStopped {
		t.Fatalf("已关闭引擎 StartJob 应返回 CodeStopped: %+v", err)
	}
}

func TestBridgeOfflinePrimitivesAndSecretFontLifecycle(t *testing.T) {
	eng, err := bridge.NewEngine(nil, bridge.HostHooks{})
	if err != nil {
		t.Fatalf("NewEngine 失败: %v", err)
	}
	defer eng.Close()

	// 1. 加密登录参数 & 媒体签名
	encRes, protoErr := bridge.UnmarshalEnvelope[struct {
		FID      string `json:"fid"`
		Uname    string `json:"uname"`
		Password string `json:"password"`
	}](eng.Invoke("", "offline.encrypt_login", mustJSON(t, chaoxing.Credentials{
		Account:  "13800138000",
		Password: "pw",
	})))
	if protoErr != nil || encRes.FID != "-1" || encRes.Uname == "13800138000" || encRes.Password == "pw" {
		t.Fatalf("offline.encrypt_login 结果异常: %v, %+v", protoErr, encRes)
	}

	signRes, protoErr := bridge.UnmarshalEnvelope[protocol.ProgressSignResult](eng.Invoke("", "offline.sign_progress", mustJSON(t, protocol.ProgressSignParams{
		CourseID:    "11",
		ClassID:     "22",
		UserID:      "1001",
		TaskPointID: "vid-1",
		ObjectID:    "obj-1",
		PositionSec: 30,
		DurationSec: 120,
		Event:       0,
		OtherInfo:   "nodeId_44-cpi_33",
		RT:          "0.9",
		MediaType:   "Video",
		TimestampMs: 1700000000000,
	})))
	if protoErr != nil || len(signRes.Enc) != 32 || len(signRes.Query["clipTime"]) == 0 || signRes.Query["clipTime"][0] != "0_120" {
		t.Fatalf("offline.sign_progress 结果异常: %v, %+v", protoErr, signRes)
	}

	// 2. 离线页面解析族
	listRes, protoErr := bridge.UnmarshalEnvelope[struct {
		Courses []chaoxing.Course `json:"courses"`
	}](eng.Invoke("", "offline.parse.course_list", mustJSON(t, map[string]any{
		"html": `<li class="course" courseId="1" clazzId="2"><a href="https://mooc1.chaoxing.com/visit/stucoursemiddle?courseid=1&clazzid=2&cpi=3">离线课</a></li>`,
	})))
	if protoErr != nil || len(listRes.Courses) != 1 {
		t.Fatalf("offline.parse.course_list 失败: %v, %+v", protoErr, listRes)
	}

	catRes, protoErr := bridge.UnmarshalEnvelope[chaoxing.CourseCatalog](eng.Invoke("", "offline.parse.catalog", mustJSON(t, map[string]any{
		"html":   `<div class="chapter_item" onclick="toOld('1','10','2')"><span class="catalog_name">第1节</span></div>`,
		"course": chaoxing.CourseRef{CourseID: "1", ClassID: "2", CPI: "3"},
	})))
	if protoErr != nil || len(catRes.Chapters) != 1 {
		t.Fatalf("offline.parse.catalog 失败: %v, %+v", protoErr, catRes)
	}

	idxRes, protoErr := bridge.UnmarshalEnvelope[struct {
		Indexes []int `json:"indexes"`
	}](eng.Invoke("", "offline.parse.card_indexes", mustJSON(t, map[string]any{
		"html":       `<div id="prev_tab"><ul class="prev_ul"><li cardid="1">卡0</li><li cardid="2">卡1</li></ul></div>`,
		"course":     chaoxing.CourseRef{CourseID: "1", ClassID: "2", CPI: "3"},
		"chapter_id": "10",
	})))
	if protoErr != nil || len(idxRes.Indexes) != 2 {
		t.Fatalf("offline.parse.card_indexes 失败: %v, %+v", protoErr, idxRes)
	}

	cardsRes, protoErr := bridge.UnmarshalEnvelope[protocol.CardPage](eng.Invoke("", "offline.parse.cards", mustJSON(t, map[string]any{
		"html":       `<script>mArg = {"defaults":{"lastModifyTime":1700000000000},"attachments":[{"type":"video","jobid":"j1","objectId":"o1"}]};</script>`,
		"card_index": 0,
	})))
	if protoErr != nil || len(cardsRes.Attachments) != 1 {
		t.Fatalf("offline.parse.cards 失败: %v, %+v", protoErr, cardsRes)
	}

	// 3. 离线封面规范化
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			img.Set(x, y, color.RGBA{R: 20, G: 120, B: 200, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	covRes, protoErr := bridge.UnmarshalEnvelope[struct {
		MIMEType string `json:"mime_type"`
		Base64   string `json:"base64"`
	}](eng.Invoke("", "offline.normalize_cover", mustJSON(t, map[string]any{
		"image_base64": base64.StdEncoding.EncodeToString(pngBuf.Bytes()),
	})))
	if protoErr != nil || covRes.MIMEType != "image/jpeg" || covRes.Base64 == "" {
		t.Fatalf("offline.normalize_cover 失败: %v, %+v", protoErr, covRes)
	}

	// 4. 离线 secretfont 生命周期（load_ref -> status -> decode_html / decode_font / signatures -> release_ref）
	refPath := filepath.Join("..", "internal", "secretfont", "secretfont_reference.bin.gz")
	loadRes, protoErr := bridge.UnmarshalEnvelope[struct {
		EntryCount int `json:"entry_count"`
		ByteSize   int `json:"byte_size"`
	}](eng.Invoke("", "offline.secretfont.load_ref", mustJSON(t, map[string]any{
		"path":  refPath,
		"scope": "engine",
	})))
	if protoErr != nil || loadRes.EntryCount < 40000 {
		t.Fatalf("offline.secretfont.load_ref 失败: %v, %+v", protoErr, loadRes)
	}

	statusRes, protoErr := bridge.UnmarshalEnvelope[struct {
		EngineLoaded     bool `json:"engine_loaded"`
		EngineEntryCount int  `json:"engine_entry_count"`
	}](eng.Invoke("", "offline.secretfont.status", nil))
	if protoErr != nil || !statusRes.EngineLoaded || statusRes.EngineEntryCount != loadRes.EntryCount {
		t.Fatalf("offline.secretfont.status 异常: %v, %+v", protoErr, statusRes)
	}

	fixtureHTML, err := os.ReadFile(filepath.Join("..", "testdata", "secretfont-page.html"))
	if err != nil {
		t.Fatal(err)
	}
	decHTMLRes, protoErr := bridge.UnmarshalEnvelope[struct {
		HTML          string `json:"html"`
		ResolvedCount int    `json:"resolved_count"`
	}](eng.Invoke("", "offline.secretfont.decode_html", mustJSON(t, map[string]any{
		"html_base64": base64.StdEncoding.EncodeToString(fixtureHTML),
	})))
	if protoErr != nil || !strings.Contains(decHTMLRes.HTML, "指的性目含") || decHTMLRes.ResolvedCount == 0 {
		t.Fatalf("offline.secretfont.decode_html 失败: %v, resolved=%d", protoErr, decHTMLRes.ResolvedCount)
	}

	// 从夹具提取内联 TTF 检验 decode_font 与 signatures
	reFont := regexp.MustCompile(`base64,([A-Za-z0-9+/=\s]+)`)
	m := reFont.FindSubmatch(fixtureHTML)
	if len(m) != 2 {
		t.Fatal("测试夹具未找到 base64 字体")
	}
	fontBase64 := strings.Join(strings.Fields(string(m[1])), "")
	decFontRes, protoErr := bridge.UnmarshalEnvelope[struct {
		Text string `json:"text"`
	}](eng.Invoke("", "offline.secretfont.decode_font", mustJSON(t, map[string]any{
		"font_base64": fontBase64,
		"text":        "崤崥崦崧崨",
	})))
	if protoErr != nil || decFontRes.Text != "指的性目含" {
		t.Fatalf("offline.secretfont.decode_font 失败: %v, %+v", protoErr, decFontRes)
	}

	sigsRes, protoErr := bridge.UnmarshalEnvelope[struct {
		Signatures map[string]string `json:"signatures"`
	}](eng.Invoke("", "offline.secretfont.signatures", mustJSON(t, map[string]any{
		"html": string(fixtureHTML),
	})))
	if protoErr != nil || len(sigsRes.Signatures) == 0 {
		t.Fatalf("offline.secretfont.signatures 失败: %v", protoErr)
	}

	// 离线测验 HTML 解析
	workRes, protoErr := bridge.UnmarshalEnvelope[protocol.ParsedWorkPage](eng.Invoke("", "offline.parse.work", mustJSON(t, map[string]any{
		"html": fmt.Sprintf(`<html><body><form id="form1" action="/submit" method="post">
			<input type="hidden" name="courseId" value="1">
			<input type="hidden" name="classId" value="2">
			<input type="hidden" name="knowledgeid" value="3">
			<input type="hidden" name="api" value="1">
			<input type="hidden" name="workAnswerId" value="10">
			<input type="hidden" name="totalQuestionNum" value="h1">
			<input type="hidden" name="fullScore" value="100.0">
			<input type="hidden" name="workRelationId" value="20">
			<input type="hidden" name="enc_work" value="enc123">
			<input type="hidden" name="oldWorkId" value="1">
			<input type="hidden" name="jobid" value="j1">
			<input type="hidden" name="userId" value="1001">
			<input type="hidden" name="pyFlag" value="1">
			<div class="questionLi singleQuesId" data="1" id="question1">
				<div class="TiMu" data="0">
					<input type="hidden" name="answertype1" value="0">
					<div class="Zy_TItle"><div class="clearfix"><i class="fl">1</i><div class="fl"><span class="newZy_TItle">[单选题]</span>离线题目</div></div></div>
					<ul class="stem_answer clearfix">
						<li class="clearfix"><input type="radio" name="answer1" value="A"><span class="num_option" data="A">A</span><div class="answer_p">答案一</div></li>
						<li class="clearfix"><input type="radio" name="answer1" value="B"><span class="num_option" data="B">B</span><div class="answer_p">答案二</div></li>
					</ul>
				</div>
			</div>
		</form></body></html>`),
		"base_url":         "https://mooc1.chaoxing.com/work",
		"job":              chaoxing.WorkJob{WorkID: "1", JobID: "j1"},
		"skip_form_verify": true,
	})))
	if protoErr != nil || len(workRes.Sheet.Questions) != 1 || !strings.Contains(workRes.Sheet.Questions[0].Title, "离线题目") {
		t.Fatalf("offline.parse.work 失败: %v, %+v", protoErr, workRes)
	}

	// 释放参考库并校验状态清零
	if _, protoErr := bridge.UnmarshalEnvelope[any](eng.Invoke("", "offline.secretfont.release_ref", mustJSON(t, map[string]any{"scope": "engine"}))); protoErr != nil {
		t.Fatalf("offline.secretfont.release_ref 失败: %v", protoErr)
	}
	afterRelease, protoErr := bridge.UnmarshalEnvelope[struct {
		EngineLoaded bool `json:"engine_loaded"`
	}](eng.Invoke("", "offline.secretfont.status", nil))
	if protoErr != nil || afterRelease.EngineLoaded {
		t.Fatalf("释放后 engine_loaded 应为 false: %v, %+v", protoErr, afterRelease)
	}

	// 5. 缓存导入导出往返
	entries := []chaoxing.ResourceCacheEntry{{
		Key:       "1:2:3:10",
		Indexes:   []int{0, 1},
		ExpiresAt: time.Now().Add(time.Hour).UTC(),
	}}
	impRes, protoErr := bridge.UnmarshalEnvelope[struct {
		Imported int `json:"imported"`
	}](eng.Invoke("", "cache.import", mustJSON(t, map[string]any{"entries": entries})))
	if protoErr != nil || impRes.Imported != 1 {
		t.Fatalf("cache.import 失败: %v, %+v", protoErr, impRes)
	}
	expRes, protoErr := bridge.UnmarshalEnvelope[struct {
		Entries []chaoxing.ResourceCacheEntry `json:"entries"`
	}](eng.Invoke("", "cache.export", nil))
	if protoErr != nil || len(expRes.Entries) != 1 || expRes.Entries[0].Key != "1:2:3:10" {
		t.Fatalf("cache.export 失败: %v, %+v", protoErr, expRes)
	}
}

type funcHostTransport func(reqJSON []byte) ([]byte, error)

func (f funcHostTransport) DoJSON(reqJSON []byte) ([]byte, error) { return f(reqJSON) }

func TestBridgeEngineConcurrentCloseDuplicateCallIDAndStrictJSON(t *testing.T) {
	// 1. 严格未知字段校验：拼错字段名必须在 NewEngine 与 Invoke 阶段即报错。
	if _, err := bridge.NewEngine([]byte(`{"capabilities":{"allowRead":true}}`), bridge.HostHooks{}); err == nil {
		t.Fatal("NewEngine 应拒绝未知 camelCase 字段 allowRead")
	}

	block := make(chan struct{})
	started := make(chan struct{}, 4)
	eng, err := bridge.NewEngine(mustJSON(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{"chaoxing.com"}},
		Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 50},
	}), bridge.HostHooks{
		Transport: funcHostTransport(func(reqJSON []byte) ([]byte, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-block
			return mustJSON(t, protocol.HTTPResponse{StatusCode: http.StatusOK, Body: []byte("ok")}), nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, protoErr := bridge.UnmarshalEnvelope[any](eng.Invoke("", "engine.update_pacing", []byte(`{"requestIntervalMs":100}`))); protoErr == nil || protoErr.Code != protocol.CodeBridgeInvalidRequest {
		t.Fatalf("Invoke 应拒绝未知字段 requestIntervalMs: %+v", protoErr)
	}

	// 2. 并发复用相同活跃 call_id 时拒绝后者，不覆盖/误删先行调用的取消句柄。
	sess := chaoxing.Session{
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "1", Domain: "chaoxing.com", Path: "/"}},
		UserAgent:  chaoxing.DefaultUserAgent,
		Authorized: true,
	}
	var firstDone sync.WaitGroup
	firstDone.Add(1)
	go func() {
		defer firstDone.Done()
		_ = eng.Invoke("dup-call", "course.list", mustJSON(t, map[string]any{"session": sess}))
	}()
	<-started
	_, dupErr := bridge.UnmarshalEnvelope[any](eng.Invoke("dup-call", "meta.info", nil))
	if dupErr == nil || dupErr.Code != protocol.CodeBridgeInvalidRequest {
		t.Fatalf("重复活跃 call_id 应返回 CodeBridgeInvalidRequest: %+v", dupErr)
	}
	close(block)
	firstDone.Wait()
	eng.Close()

	// 3. 高并发 Invoke / StartJob 与 Close() 竞态压测（在 -race 下验证无 WaitGroup panic 与泄漏）。
	for round := range 5 {
		raceEng, rErr := bridge.NewEngine(mustJSON(t, chaoxing.ClientOptions{
			Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
			Network:      chaoxing.NetworkOptions{AllowedHosts: []string{"chaoxing.com"}},
			Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 50},
		}), bridge.HostHooks{
			Transport: funcHostTransport(func(reqJSON []byte) ([]byte, error) {
				return mustJSON(t, protocol.HTTPResponse{StatusCode: http.StatusOK, Body: []byte("<html></html>")}), nil
			}),
		})
		if rErr != nil {
			t.Fatalf("round %d NewEngine 失败: %v", round, rErr)
		}
		var wg sync.WaitGroup
		for i := range 16 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				_ = raceEng.Invoke(fmt.Sprintf("call-%d", idx), "meta.info", nil)
				_ = raceEng.StartJob("job.course.discover", mustJSON(t, map[string]any{
					"session": sess,
					"course":  chaoxing.CourseRef{CourseID: "1", ClassID: "2", CPI: "3"},
				}))
			}(i)
		}
		go raceEng.Close()
		wg.Wait()
		raceEng.Close()
	}
}

func TestBridgeHostTransportOversizeAndSecretFontPathSync(t *testing.T) {
	// 1. 通过 EngineConfig.secret_font_reference_path 加载参考库后，offline.secretfont.* 应立即可见并解码。
	refPath := filepath.Join("..", "internal", "secretfont", "secretfont_reference.bin.gz")
	eng, err := bridge.NewEngine(mustJSON(t, chaoxing.ClientOptions{
		Capabilities:            chaoxing.CapabilitiesConfig{AllowRead: true},
		Network:                 chaoxing.NetworkOptions{AllowedHosts: []string{"chaoxing.com"}, MaxResponseBytes: 1024},
		SecretFontReferencePath: refPath,
	}), bridge.HostHooks{
		Transport: funcHostTransport(func(reqJSON []byte) ([]byte, error) {
			// 验证 max_response_bytes 已随 HTTPRequest 透传给宿主传输层。
			var req protocol.HTTPRequest
			if err := json.Unmarshal(reqJSON, &req); err != nil {
				return nil, err
			}
			if req.MaxResponseBytes != 1024 {
				return nil, fmt.Errorf("未透传 max_response_bytes: got=%d want=1024", req.MaxResponseBytes)
			}
			// 刻意返回远超上限的 JSON，测试 hostTransportAdapter 反序列化前拦截。
			return bytes.Repeat([]byte("A"), 512*1024), nil
		}),
	})
	if err != nil {
		t.Fatalf("带 secret_font_reference_path 创建引擎失败: %v", err)
	}
	defer eng.Close()

	st, protoErr := bridge.UnmarshalEnvelope[struct {
		EngineLoaded     bool `json:"engine_loaded"`
		EngineEntryCount int  `json:"engine_entry_count"`
	}](eng.Invoke("", "offline.secretfont.status", nil))
	if protoErr != nil || !st.EngineLoaded || st.EngineEntryCount < 40000 {
		t.Fatalf("EngineConfig.secret_font_reference_path 未同步到 Engine.sfRef: %+v / %v", st, protoErr)
	}

	fixtureHTML, err := os.ReadFile(filepath.Join("..", "testdata", "secretfont-page.html"))
	if err != nil {
		t.Fatal(err)
	}
	decRes, protoErr := bridge.UnmarshalEnvelope[struct {
		HTML string `json:"html"`
	}](eng.Invoke("", "offline.secretfont.decode_html", mustJSON(t, map[string]any{
		"html_base64": base64.StdEncoding.EncodeToString(fixtureHTML),
	})))
	if protoErr != nil || !strings.Contains(decRes.HTML, "指的性目含") {
		t.Fatalf("通过配置路径加载参考库后离线解码失败: %v", protoErr)
	}

	// 2. 验证宿主传输层超大响应体返回 CodeUpstreamResponseLimit。
	sess := chaoxing.Session{
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "1", Domain: "chaoxing.com", Path: "/"}},
		UserAgent:  chaoxing.DefaultUserAgent,
		Authorized: true,
	}
	_, oversizeErr := bridge.UnmarshalEnvelope[any](eng.Invoke("", "course.list", mustJSON(t, map[string]any{"session": sess})))
	if oversizeErr == nil || oversizeErr.Code != protocol.CodeUpstreamResponseLimit {
		t.Fatalf("宿主超大 JSON 响应未返回 CodeUpstreamResponseLimit: %+v", oversizeErr)
	}
}

func buildSyntheticSingleGlyphTTF(code rune) []byte {
	head, hhea, maxp := make([]byte, 54), make([]byte, 36), make([]byte, 32)
	binary.BigEndian.PutUint32(head, 0x00010000)
	binary.BigEndian.PutUint32(head[12:], 0x5f0f3cf5)
	binary.BigEndian.PutUint16(head[18:], 1000)
	binary.BigEndian.PutUint16(head[50:], 1)
	binary.BigEndian.PutUint32(hhea, 0x00010000)
	binary.BigEndian.PutUint16(hhea[34:], 2)
	binary.BigEndian.PutUint32(maxp, 0x00010000)
	binary.BigEndian.PutUint16(maxp[4:], 2)

	loca, hmtx := make([]byte, 12), make([]byte, 8)
	binary.BigEndian.PutUint16(hmtx[0:], 1000)
	binary.BigEndian.PutUint16(hmtx[4:], 1000)

	// 单一不规则四边形轮廓（不在任何 40KB 内置签名索引中）
	var glyf bytes.Buffer
	_ = binary.Write(&glyf, binary.BigEndian, int16(1))
	for _, v := range []int16{10, 10, 413, 379} {
		_ = binary.Write(&glyf, binary.BigEndian, v)
	}
	_ = binary.Write(&glyf, binary.BigEndian, uint16(3)) // endPtsOfContours[0] = 3
	_ = binary.Write(&glyf, binary.BigEndian, uint16(0)) // instructionLength = 0
	glyf.Write([]byte{1, 1, 1, 1})                       // 4 个 on-curve 顶点
	for _, dx := range []int16{10, 403, 0, -403} {
		_ = binary.Write(&glyf, binary.BigEndian, dx)
	}
	for _, dy := range []int16{10, 0, 369, 0} {
		_ = binary.Write(&glyf, binary.BigEndian, dy)
	}
	binary.BigEndian.PutUint32(loca[8:], uint32(glyf.Len()))

	cmap := make([]byte, 40)
	binary.BigEndian.PutUint16(cmap[2:], 1)
	binary.BigEndian.PutUint16(cmap[4:], 3)
	binary.BigEndian.PutUint16(cmap[6:], 10)
	binary.BigEndian.PutUint32(cmap[8:], 12)
	binary.BigEndian.PutUint16(cmap[12:], 12)
	binary.BigEndian.PutUint32(cmap[16:], 28)
	binary.BigEndian.PutUint32(cmap[24:], 1)
	binary.BigEndian.PutUint32(cmap[28:], uint32(code))
	binary.BigEndian.PutUint32(cmap[32:], uint32(code))
	binary.BigEndian.PutUint32(cmap[36:], 1)

	post := make([]byte, 32)
	binary.BigEndian.PutUint32(post, 0x00030000)
	name := make([]byte, 6)
	binary.BigEndian.PutUint16(name[4:], 6)

	tables := map[string][]byte{
		"cmap": cmap, "glyf": glyf.Bytes(), "head": head, "hhea": hhea,
		"hmtx": hmtx, "loca": loca, "maxp": maxp, "name": name, "post": post,
	}
	tags := make([]string, 0, len(tables))
	for tag := range tables {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	out := make([]byte, 12+16*len(tags))
	binary.BigEndian.PutUint32(out, 0x00010000)
	binary.BigEndian.PutUint16(out[4:], uint16(len(tags)))
	for i, tag := range tags {
		pos := 12 + i*16
		copy(out[pos:], tag)
		binary.BigEndian.PutUint32(out[pos+8:], uint32(len(out)))
		binary.BigEndian.PutUint32(out[pos+12:], uint32(len(tables[tag])))
		out = append(out, tables[tag]...)
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
	}
	return out
}

func TestBridgeExternalSecretFontMissingReturnsRefMissing(t *testing.T) {
	eng, err := bridge.NewEngine(nil, bridge.HostHooks{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	st, protoErr := bridge.UnmarshalEnvelope[struct {
		Embedded bool `json:"embedded"`
	}](eng.Invoke("", "offline.secretfont.status", nil))
	if protoErr != nil {
		t.Fatalf("status 失败: %v", protoErr)
	}
	if st.Embedded {
		t.Skip("仅在 -tags secretfont_external 模式下验证未加载参考库返回 secretfont.reference_missing")
	}
	_, _ = bridge.UnmarshalEnvelope[any](eng.Invoke("", "offline.secretfont.release_ref", mustJSON(t, map[string]any{"scope": "all"})))

	ttf := buildSyntheticSingleGlyphTTF(0xe101)
	htmlPayload := fmt.Sprintf(`<html><head><style id="cxSecretStyle">@font-face{font-family:cx;src:url('data:application/font-ttf;base64,%s')}</style></head><body><p class="font-cxsecret">&#xe101;</p></body></html>`,
		base64.StdEncoding.EncodeToString(ttf))

	_, decErr := bridge.UnmarshalEnvelope[any](eng.Invoke("", "offline.secretfont.decode_html", mustJSON(t, map[string]any{
		"html": htmlPayload,
	})))
	if decErr == nil || decErr.Code != protocol.CodeSecretFontRefMissing {
		t.Fatalf("外置未加载参考库时应确定性返回 secretfont.reference_missing，实际: %+v", decErr)
	}
}
