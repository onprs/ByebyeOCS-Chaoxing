package chaoxingtest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
)

func TestNewPlatformConnectsIsolatedTLSServer(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/courselist" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `<a href="https://mooc1.chaoxing.com/visit/stucoursemiddle?courseid=101&clazzid=202&cpi=303">课程</a><span class="course-name" title="隔离测试课程"></span>`)
	}))
	defer server.Close()

	opts := chaoxing.Options{
		ReadOnlyEnabled: true,
		RequestInterval: 50 * time.Millisecond,
		Endpoints:       chaoxing.Endpoints{CourseList: server.URL + "/courselist"},
	}
	opts.AllowedHosts = []string{"127.0.0.1"}

	platform, err := NewPlatform(t, opts, func(jar http.CookieJar) *http.Client {
		return &http.Client{Jar: jar, Transport: server.Client().Transport}
	})
	if err != nil {
		t.Fatal(err)
	}
	session := EncodeSession(t, chaoxing.Session{
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "opaque", Domain: "127.0.0.1", Path: "/", Secure: true}},
		UserAgent:  "test-agent",
		Authorized: true,
	})
	courses, err := platform.ListCourses(context.Background(), session)
	if err != nil || len(courses) != 1 || courses[0].Title != "隔离测试课程" {
		t.Fatalf("隔离测试平台读取失败: %+v / %v", courses, err)
	}
}

func TestNewHTTPExecutorConnectsIsolatedTLSServer(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cards":
			fmt.Fprint(w, `mArg={"defaults":{"courseid":"101","clazzId":"202","cpi":"303","knowledgeid":"400"},"attachments":[{"type":"document","objectId":"doc-1","jobid":"job-1","jtoken":"token-1"}]};`)
		case "/ananas/job/document":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"status":true,"msg":"考核点已经完成"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	opts := chaoxing.HTTPExecutorOptions{
		Enabled:         true,
		Authorized:      true,
		RequestInterval: 50 * time.Millisecond,
		Endpoints:       chaoxing.Endpoints{Cards: server.URL + "/cards"},
	}
	opts.AllowedHosts = []string{"127.0.0.1"}

	executor, err := NewHTTPExecutor(t, opts, func(jar http.CookieJar) *http.Client {
		return &http.Client{Jar: jar, Transport: server.Client().Transport}
	})
	if err != nil {
		t.Fatal(err)
	}
	session := EncodeSession(t, chaoxing.Session{
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "opaque", Domain: "127.0.0.1", Path: "/", Secure: true}},
		UserAgent:  "test-agent",
		Authorized: true,
	})
	result, err := executor.Execute(context.Background(), chaoxing.ExecutionRequest{
		Session:  session,
		TaskKind: "document",
		Task: chaoxing.PlatformTaskRef{
			CardIndex:         0,
			ChapterExternalID: "400",
			ObjectID:          "doc-1",
			TaskPointID:       "job-1",
			Course: chaoxing.PlatformCourseRef{
				ExternalCourseID: "101",
				ExternalClassID:  "202",
				CPI:              "303",
			},
		},
	})
	if err != nil || !result.Completed || result.Media.Available ||
		result.PlatformCompletion == nil || !result.PlatformCompletion.Passed {
		t.Fatalf("隔离测试执行器执行失败: %+v / %v", result, err)
	}
}

func TestNewVerifierAndProbesConnectIsolatedTLSServer(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			http.SetCookie(w, &http.Cookie{Name: "fid", Value: "42", Path: "/", Secure: true})
			http.SetCookie(w, &http.Cookie{Name: "UID", Value: "opaque", Path: "/", Secure: true, HttpOnly: true})
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"status":true}`)
		case "/account":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<html><body><span id="messageName" value="学生甲">学生甲</span><p id="uid">123456789</p></body></html>`)
		case "/org":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			io.WriteString(w, `{"site":[{"fid":42,"schoolname":"测试学校"}]}`)
		case "/json-probe":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			io.WriteString(w, `{"data":{"uid":"json-uid-1","expires_at":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	clientFactory := func(jar http.CookieJar) *http.Client {
		return &http.Client{Jar: jar, Transport: server.Client().Transport}
	}

	profileProbe, err := NewProfileSubjectProbe(t, chaoxing.ProfileProbeOptions{
		Enabled:            true,
		AccountURL:         server.URL + "/account",
		SchoolURL:          server.URL + "/org",
		Namespace:          "chaoxing-uid-v1",
		EvidenceRef:        "fixture-evidence",
		TTL:                24 * time.Hour,
		AllowedHosts:       []string{"127.0.0.1"},
		MinRequestInterval: 50 * time.Millisecond,
	}, clientFactory)
	if err != nil {
		t.Fatal(err)
	}

	verifierOpts := chaoxing.VerifierOptions{
		Enabled:            true,
		LoginEnabled:       true,
		ReadOnlyAuthorized: true,
		Namespace:          "chaoxing-uid-v1",
		EvidenceRef:        "fixture-evidence",
		SubjectProbe:       profileProbe,
		Endpoints:          chaoxing.Endpoints{Login: server.URL + "/login"},
	}
	verifierOpts.AllowedHosts = []string{"127.0.0.1"}
	verifierOpts.MinRequestInterval = 50 * time.Millisecond

	verifier, err := NewVerifier(t, verifierOpts, clientFactory)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := verifier.Verify(context.Background(), chaoxing.Credentials{
		Account:  "user",
		Password: "secret",
	})
	if err != nil || subject.Subject != "123456789" || subject.DisplayName != "学生甲" || subject.School != "测试学校" {
		t.Fatalf("隔离测试登录核验失败: %+v / %v", subject, err)
	}

	jsonProbe, err := NewJSONSubjectProbe(t, chaoxing.JSONProbeOptions{
		Enabled:            true,
		Endpoint:           server.URL + "/json-probe",
		Namespace:          "chaoxing-json-v1",
		EvidenceRef:        "fixture-evidence",
		SubjectPath:        "data.uid",
		ExpiresAtPath:      "data.expires_at",
		AllowedHosts:       []string{"127.0.0.1"},
		MinRequestInterval: 50 * time.Millisecond,
	}, clientFactory)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := jsonProbe.Probe(context.Background(), chaoxing.Session{
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "opaque", Domain: "127.0.0.1", Path: "/", Secure: true}},
		UserAgent:  "test-agent",
		Authorized: true,
	})
	if err != nil || evidence.Subject != "json-uid-1" || evidence.Namespace != "chaoxing-json-v1" {
		t.Fatalf("隔离测试 JSON 探针失败: %+v / %v", evidence, err)
	}
}
