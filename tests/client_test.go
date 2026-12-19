package tests

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
	"github.com/onprs/ByebyeOCS-Chaoxing/chaoxingtest"
)

func newJSONProbeRequest(endpoint string) chaoxing.SubjectProbeRequest {
	return chaoxing.SubjectProbeRequest{
		Mode:                "json",
		Namespace:           "verified-namespace",
		EvidenceRef:         "local-evidence-1",
		RequireEvidenceGate: true,
		JSONEndpoint:        endpoint,
		JSONMethod:          http.MethodGet,
		JSONSpec: &chaoxing.JSONProbeSpec{
			Namespace:       "verified-namespace",
			SubjectPath:     "data.uid",
			ExpiresAtPath:   "data.expires_at",
			DisplayNamePath: "data.name",
			SchoolPath:      "data.school",
		},
	}
}

func newProfileProbeRequest(account, school string) chaoxing.SubjectProbeRequest {
	return chaoxing.SubjectProbeRequest{
		Mode:                "profile",
		Namespace:           "chaoxing-uid-v1",
		EvidenceRef:         "local-evidence-1",
		RequireEvidenceGate: true,
		AccountURL:          account,
		SchoolURL:           school,
		TTLSec:              int64((24 * time.Hour) / time.Second),
	}
}

func profileSession() chaoxing.Session {
	return chaoxing.Session{
		Cookies: []chaoxing.Cookie{
			{Name: "fid", Value: "42", Domain: "127.0.0.1", Path: "/", Secure: true},
			{Name: "UID", Value: "opaque", Domain: "127.0.0.1", Path: "/", Secure: true},
		},
		UserAgent:  "test-agent",
		Authorized: true,
	}
}

func newProbeClient(t *testing.T, server *httptest.Server) *chaoxing.Client {
	t.Helper()
	client, err := chaoxingtest.NewClient(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{"127.0.0.1"}, TimeoutMs: 5000, MaxResponseBytes: 64 * 1024},
		Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 50},
	}, server)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func TestDiscoverCourseAndCheckTask(t *testing.T) {
	server := testPlatformServer(t)
	defer server.Close()
	client := testClient(t, server)
	session := testSession()
	listRes, err := client.ListCourses(context.Background(), session)
	if err != nil {
		t.Fatal(err)
	}
	courses := listRes.Courses
	if len(courses) != 1 || courses[0].Title != "测试课程" || courses[0].CPI != "303" {
		t.Fatalf("课程列表解析错误: %+v", courses)
	}
	snapshot, err := client.DiscoverCourse(context.Background(), session, chaoxing.CourseRef{
		CourseID: "101", ClassID: "202", CPI: "303", CycleKey: "current",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Chapters) != 1 || len(snapshot.Chapters[0].Attachments) != 4 {
		t.Fatalf("快照结构错误: %+v", snapshot)
	}
	if snapshot.SkippedAttachments != 0 || snapshot.Chapters[0].Attachments[3].TaskPointID != "9003" {
		t.Fatal("有稳定任务点编号的附件被遗漏")
	}
	var resource, taskPoint *chaoxing.Attachment
	for index := range snapshot.Chapters[0].Attachments {
		item := &snapshot.Chapters[0].Attachments[index]
		switch item.ObjectID {
		case "v2":
			resource = item
		case "v1":
			taskPoint = item
		}
	}
	if resource == nil || taskPoint == nil {
		t.Fatal("附件缺失")
	}
	if taskPoint.TaskPointID != "9001" || taskPoint.PlayedSeconds != 5 || !taskPoint.PassedKnown || taskPoint.Passed {
		t.Fatalf("任务点字段错误: %+v", taskPoint)
	}
	if resource.TaskPointID != "" {
		t.Fatal("普通视频资料被赋予任务点编号")
	}
	checkRes, err := client.CheckTask(context.Background(), session, chaoxing.TaskRef{
		Course:    chaoxing.CourseRef{CourseID: "101", ClassID: "202", CPI: "303"},
		ChapterID: "5001", ObjectID: "v1", TaskPointID: "9001",
	})
	if err != nil {
		t.Fatal(err)
	}
	check := checkRes.Check
	if check.Status != chaoxing.CheckUnconfirmed || check.Passed || check.PlayTimeSeconds == nil ||
		*check.PlayTimeSeconds != 5 {
		t.Fatalf("平台核对结果错误: %+v", check)
	}
	unknownRes, err := client.CheckTask(context.Background(), session, chaoxing.TaskRef{
		Course:    chaoxing.CourseRef{CourseID: "101", ClassID: "202", CPI: "303"},
		ChapterID: "5001", ObjectID: "missing",
	})
	if err != nil || unknownRes.Check.Status != chaoxing.CheckUnknown {
		t.Fatalf("缺失任务应返回未知: %+v %v", unknownRes, err)
	}
}

func TestReadOnlyDisabled(t *testing.T) {
	client, err := chaoxing.NewClient(chaoxing.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.ListCourses(context.Background(), testSession()); err == nil {
		t.Fatal("默认关闭的只读适配仍可访问")
	}
	if client.Capabilities().AllowRead {
		t.Fatal("能力开关与配置不一致")
	}
}

func TestLoginAndVerifyRequiresEvidenceGate(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "UID", Value: "cookie-opaque", Path: "/", Secure: true, HttpOnly: true})
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":true}`)
	}))
	defer server.Close()
	client, err := chaoxingtest.NewClient(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowLogin: true, AllowRead: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{"127.0.0.1"}},
		Endpoints:    chaoxing.Endpoints{Login: server.URL + "/login"},
	}, server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, err = client.LoginAndVerify(context.Background(),
		chaoxing.Credentials{School: "1", Account: "user", Password: "pass"},
		chaoxing.SubjectProbeRequest{RequireEvidenceGate: true},
	)
	var failure *chaoxing.Error
	if !errors.As(err, &failure) || failure.Class != chaoxing.FailureCapabilityMissing {
		t.Fatalf("缺少命名空间证据时未拒绝: %v", err)
	}
}

func TestLoginAndVerifyReturnsProbedSubject(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			if r.Method != http.MethodPost {
				t.Errorf("登录应使用 POST")
			}
			http.SetCookie(w, &http.Cookie{Name: "UID", Value: "cookie-opaque", Path: "/", Secure: true, HttpOnly: true})
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"status":true}`)
		case "/probe":
			if ck, err := r.Cookie("UID"); err != nil || ck.Value != "cookie-opaque" {
				t.Errorf("可信探针未取得平台会话")
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"data":{"uid":"stable-subject-1","name":"学生","school":"学校","expires_at":"`+
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := chaoxingtest.NewClient(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowLogin: true, AllowRead: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{"127.0.0.1"}},
		Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 50},
		Endpoints:    chaoxing.Endpoints{Login: server.URL + "/login"},
	}, server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	probeReq := newJSONProbeRequest(server.URL + "/probe")
	probeReq.ExpectedNamespace = "verified-namespace"
	subject, err := client.LoginAndVerify(context.Background(),
		chaoxing.Credentials{School: "1", Account: "user-name", Password: "secret"}, probeReq)
	if err != nil {
		t.Fatal(err)
	}
	if subject.Subject != "stable-subject-1" || subject.Subject == "user-name" {
		t.Fatal("验证主体不应来自用户名")
	}
	rawSession, err := chaoxing.EncodeSession(subject.Session)
	if err != nil {
		t.Fatalf("返回的会话材料无法编码: %v", err)
	}
	if _, err := chaoxing.DecodeSession(rawSession); err != nil {
		t.Fatal("返回的会话材料不可解码", err)
	}

	probeReq.ExpectedNamespace = "other"
	if _, err := client.LoginAndVerify(context.Background(),
		chaoxing.Credentials{School: "1", Account: "user", Password: "pass"}, probeReq); err == nil {
		t.Fatal("命名空间不一致仍通过验证")
	}
}

func TestSessionRejectsUnauthorized(t *testing.T) {
	raw, err := json.Marshal(chaoxing.Session{
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "x", Domain: "example.com"}},
		UserAgent:  "ua",
		Authorized: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chaoxing.DecodeSession(raw); err == nil {
		t.Fatal("未授权会话被接受")
	}
	if _, err := chaoxing.DecodeSession([]byte(strings.Repeat("x", 100))); err == nil {
		t.Fatal("损坏的会话被接受")
	}
}

func TestRateLimiterSerializesConcurrentCallers(t *testing.T) {
	var mu sync.Mutex
	arrivals := make([]time.Time, 0, 6)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		arrivals = append(arrivals, time.Now())
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<a href="stucoursemiddle?courseid=101&clazzid=202&cpi=303">x</a>
			<span class="course-name-x" title="测试课程"></span>`)
	}))
	defer server.Close()
	client, err := chaoxingtest.NewClient(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{"127.0.0.1"}},
		Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 60, RequestBurst: 1},
		Endpoints:    chaoxing.Endpoints{CourseList: server.URL + "/courselist"},
	}, server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	session := testSession()
	start := make(chan struct{})
	errs := make(chan error, 6)
	var wait sync.WaitGroup
	for range 6 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, err := client.ListCourses(context.Background(), session)
			errs <- err
		}()
	}
	close(start)
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(arrivals) != 6 {
		t.Fatalf("并发请求数量错误: %d", len(arrivals))
	}
	sort.Slice(arrivals, func(i, j int) bool { return arrivals[i].Before(arrivals[j]) })
	for index := 1; index < len(arrivals); index++ {
		if gap := arrivals[index].Sub(arrivals[index-1]); gap < 45*time.Millisecond {
			t.Fatalf("并发请求未被限速串行: 第 %d 个间隔 %v", index, gap)
		}
	}
}

func TestJSONProbeExtractsConfiguredPaths(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") == "" {
			t.Errorf("可信会话查询未携带平台会话")
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		io.WriteString(w, `{"data":{"uid":"stable-uid-1","name":"学生","school":"学校",
			"expires_at":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}}`)
	}))
	defer server.Close()
	client := newProbeClient(t, server)
	res, err := client.ProbeSubject(context.Background(), testSession(), newJSONProbeRequest(server.URL+"/profile"))
	if err != nil {
		t.Fatal(err)
	}
	evidence := res.Evidence
	if evidence.Subject != "stable-uid-1" || evidence.Namespace != "verified-namespace" ||
		evidence.DisplayName != "学生" || evidence.School != "学校" || !evidence.ExpiresAt.After(time.Now()) {
		t.Fatalf("探针结果错误: %+v", evidence)
	}
}

func TestJSONProbeRejectsInvalidRecords(t *testing.T) {
	cases := map[string]string{
		"缺失主体":   `{"data":{"expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}}`,
		"会话已过期":  `{"data":{"uid":"x","expires_at":"2020-01-01T00:00:00Z"}}`,
		"主体类型错误": `{"data":{"uid":true,"expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, payload)
			}))
			defer server.Close()
			client := newProbeClient(t, server)
			if _, err := client.ProbeSubject(context.Background(), testSession(), newJSONProbeRequest(server.URL+"/profile")); err == nil {
				t.Fatal("无效可信会话记录被接受")
			}
		})
	}
}

func TestJSONProbeRejectsCrossOriginRedirect(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":{"uid":"x","expires_at":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}}`)
	}))
	defer target.Close()
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/profile", http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	client := newProbeClient(t, source)
	if _, err := client.ProbeSubject(context.Background(), testSession(), newJSONProbeRequest(source.URL+"/profile")); err == nil {
		t.Fatal("跨域重定向未被拒绝")
	}
}

func TestJSONProbeDisabledAndNumericExpiry(t *testing.T) {
	disabled, err := chaoxing.NewClient(chaoxing.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer disabled.Close()
	if _, err := disabled.ProbeSubject(context.Background(), testSession(), chaoxing.SubjectProbeRequest{Mode: "json"}); err == nil {
		t.Fatal("默认关闭的探针仍可访问")
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":{"uid":"numeric-subject","expires_at":`+
			strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)+`}}`)
	}))
	defer server.Close()
	client := newProbeClient(t, server)
	req := newJSONProbeRequest(server.URL + "/profile")
	req.JSONSpec.ExpiresAtFormat = "unix"
	res, err := client.ProbeSubject(context.Background(), testSession(), req)
	if err != nil || res.Evidence.Subject != "numeric-subject" {
		t.Fatalf("数字到期时间解析失败: %+v %v", res, err)
	}
}

func TestHTTPStatusClassification(t *testing.T) {
	cases := map[int]chaoxing.FailureClass{
		http.StatusForbidden:       chaoxing.FailureForbidden,
		http.StatusTooManyRequests: chaoxing.FailureRateLimited,
		http.StatusBadGateway:      chaoxing.FailureTransient,
	}
	for status, want := range cases {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
			}))
			defer server.Close()
			client := testClient(t, server)
			_, err := client.ListCourses(context.Background(), testSession())
			var failure *chaoxing.Error
			if !errors.As(err, &failure) || failure.Class != want {
				t.Fatalf("HTTP %d 分类错误: %v", status, err)
			}
		})
	}
}

func TestProfileProbeExtractsServerRenderedIdentity(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") == "" {
			t.Errorf("资料查询未携带平台会话")
		}
		switch r.URL.Path {
		case "/account":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<html><body><span id="messageName" value="学生甲">学生甲</span><p class="fl" id="uid">123456789</p></body></html>`)
		case "/org":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `{"site":[{"fid":7,"schoolname":"另一学校"},{"fid":42,"schoolname":"测试学校"}],"count":{"42":1}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := newProbeClient(t, server)
	res, err := client.ProbeSubject(context.Background(), profileSession(), newProfileProbeRequest(server.URL+"/account", server.URL+"/org"))
	if err != nil {
		t.Fatal(err)
	}
	evidence := res.Evidence
	if evidence.Subject != "123456789" || evidence.DisplayName != "学生甲" || evidence.School != "测试学校" {
		t.Fatalf("资料探针结果错误: %+v", evidence)
	}
	if evidence.Namespace != "chaoxing-uid-v1" || !evidence.ExpiresAt.After(time.Now().Add(23*time.Hour)) {
		t.Fatalf("资料探针命名空间或到期错误: %+v", evidence)
	}
}

func TestProfileProbeKeepsLoginWhenSchoolUnavailable(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/account" {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<p id="uid">123456789</p>`)
			return
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client := newProbeClient(t, server)
	res, err := client.ProbeSubject(context.Background(), profileSession(), newProfileProbeRequest(server.URL+"/account", server.URL+"/org"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Evidence.School != "" || res.Evidence.Subject != "123456789" {
		t.Fatalf("学校不可用时应保留主体: %+v", res.Evidence)
	}
}

func TestProfileProbeRejectsMissingOrInvalidIdentity(t *testing.T) {
	cases := map[string]string{
		"缺少主体":  `<html><body>无资料</body></html>`,
		"主体非数字": `<p id="uid">abc</p>`,
	}
	for name, page := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				io.WriteString(w, page)
			}))
			defer server.Close()
			client := newProbeClient(t, server)
			if _, err := client.ProbeSubject(context.Background(), profileSession(), newProfileProbeRequest(server.URL+"/account", "")); err == nil {
				t.Fatal("缺少稳定主体时仍被接受")
			}
		})
	}
}

func TestProfileProbeRejectsUnsafeConfiguration(t *testing.T) {
	client, err := chaoxing.NewClient(chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	tooLongTTL := newProfileProbeRequest("https://passport2.chaoxing.com/mooc/accountManage", "")
	tooLongTTL.TTLSec = int64((8 * 24 * time.Hour) / time.Second)
	if _, err := client.ProbeSubject(context.Background(), profileSession(), tooLongTTL); err == nil {
		t.Fatal("超出上限的 TTL 被接受")
	}
	httpURL := newProfileProbeRequest("http://passport2.chaoxing.com/mooc/accountManage", "")
	if _, err := client.ProbeSubject(context.Background(), profileSession(), httpURL); err == nil {
		t.Fatal("非 HTTPS 资料地址被接受")
	}
	disabled, err := chaoxing.NewClient(chaoxing.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer disabled.Close()
	if _, err := disabled.ProbeSubject(context.Background(), profileSession(), chaoxing.SubjectProbeRequest{}); err == nil || !strings.Contains(err.Error(), "未启用") {
		t.Fatal("默认关闭的资料探针仍可访问")
	}
}

func TestProfileProbeRetriesHTTPSAfterPlaintextDowngrade(t *testing.T) {
	attempts := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/account" {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<p id="uid">123456789</p>`)
			return
		}
		attempts++
		if cookie, err := r.Cookie("ws"); err != nil || cookie.Value != "1" {
			http.SetCookie(w, &http.Cookie{Name: "ws", Value: "1", Path: "/", Secure: true})
			w.Header().Set("Location", "http://"+r.Host+r.URL.Path)
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `{"site":[{"fid":42,"schoolname":"测试学校"}]}`)
	}))
	defer server.Close()
	client := newProbeClient(t, server)
	res, err := client.ProbeSubject(context.Background(), profileSession(), newProfileProbeRequest(server.URL+"/account", server.URL+"/org"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Evidence.School != "测试学校" || attempts < 2 {
		t.Fatalf("明文降级后未重试 HTTPS: %+v attempts=%d", res.Evidence, attempts)
	}
}

func TestProfileProbeFollowsDowngradeQueryOverHTTPS(t *testing.T) {
	attempts := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/account" {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<p id="uid">123456789</p>`)
			return
		}
		attempts++
		if r.URL.Query().Get("ws") != "1" {
			w.Header().Set("Location", "http://"+r.Host+r.URL.Path+"?ws=1")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `{"site":[{"fid":42,"schoolname":"测试学校"}]}`)
	}))
	defer server.Close()
	client := newProbeClient(t, server)
	res, err := client.ProbeSubject(context.Background(), profileSession(), newProfileProbeRequest(server.URL+"/account", server.URL+"/org"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Evidence.School != "测试学校" || attempts < 2 {
		t.Fatalf("明文降级后的 ws 查询参数没有在 HTTPS 上重试: %+v attempts=%d", res.Evidence, attempts)
	}
}

func TestCourseListAcceptsHTMLLinksAndStableNames(t *testing.T) {
	for _, item := range []struct{ name, page string }{
		{"HTML转义和参数顺序", `<section>
			<span title='课程甲' class='course-name'></span><a href='/visit/stucoursemiddle?cpi=303&amp;courseid=101&amp;clazzid=202'>进入</a>
			<span class='course-name' title='课程乙'></span><a href='/visit/stucoursemiddle?clazzid=205&amp;courseid=104&amp;cpi=306&amp;v=2'>进入</a>
		</section>`},
		{"封面和名称重复链接", `<section>
			<a href='/visit/stucoursemiddle?courseid=101&clazzid=202&cpi=303'>封面</a>
			<a href='/visit/stucoursemiddle?courseid=101&clazzid=202&cpi=303'>进入</a><span class="course-name" title="课程甲"></span>
			<a href='/visit/stucoursemiddle?courseid=104&clazzid=205&cpi=306'>进入</a><span class="course-name" title="课程乙"></span>
		</section>`},
	} {
		t.Run(item.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, item.page)
			}))
			defer server.Close()
			res, err := testClient(t, server).ListCourses(context.Background(), testSession())
			if err != nil || len(res.Courses) != 2 {
				t.Fatalf("合法课程页未识别完整列表：%#v/%v", res.Courses, err)
			}
			courses := res.Courses
			if courses[0].CourseID != "101" || courses[0].ClassID != "202" || courses[0].CPI != "303" || courses[0].Title != "课程甲" || courses[1].CourseID != "104" || courses[1].Title != "课程乙" {
				t.Fatalf("课程身份或名称串位：%#v", courses)
			}
		})
	}
}
