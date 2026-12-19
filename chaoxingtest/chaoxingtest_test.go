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

func TestNewClientConnectsIsolatedTLSServer(t *testing.T) {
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
		case "/courselist":
			fmt.Fprint(w, `<a href="https://mooc1.chaoxing.com/visit/stucoursemiddle?courseid=101&clazzid=202&cpi=303">课程</a><span class="course-name" title="隔离测试课程"></span>`)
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

	client, err := NewClient(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{
			AllowLogin:   true,
			AllowRead:    true,
			AllowExecute: true,
		},
		Pacing: chaoxing.PacingConfig{RequestIntervalMs: 50},
		Endpoints: chaoxing.Endpoints{
			Login:          server.URL + "/login",
			AccountProfile: server.URL + "/account",
			SchoolOrg:      server.URL + "/org",
			CourseList:     server.URL + "/courselist",
			Cards:          server.URL + "/cards",
		},
	}, server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	subject, err := client.LoginAndVerify(context.Background(), chaoxing.Credentials{
		Account:  "user",
		Password: "secret",
	}, chaoxing.SubjectProbeRequest{
		Mode:      "profile",
		Namespace: "chaoxing-uid-v1",
	})
	if err != nil || subject.Subject != "123456789" || subject.DisplayName != "学生甲" || subject.School != "测试学校" {
		t.Fatalf("隔离测试登录核验失败: %+v / %v", subject, err)
	}

	probeRes, err := client.ProbeSubject(context.Background(), subject.Session, chaoxing.SubjectProbeRequest{
		Mode:         "json",
		Namespace:    "chaoxing-json-v1",
		JSONEndpoint: server.URL + "/json-probe",
		JSONSpec: &chaoxing.JSONProbeSpec{
			SubjectPath:   "data.uid",
			ExpiresAtPath: "data.expires_at",
		},
	})
	if err != nil || probeRes.Evidence.Subject != "json-uid-1" || probeRes.Evidence.Namespace != "chaoxing-json-v1" {
		t.Fatalf("隔离测试 JSON 探针失败: %+v / %v", probeRes, err)
	}

	listRes, err := client.ListCourses(context.Background(), subject.Session)
	if err != nil || len(listRes.Courses) != 1 || listRes.Courses[0].Title != "隔离测试课程" {
		t.Fatalf("隔离测试平台读取失败: %+v / %v", listRes, err)
	}

	docRes, err := client.ExecuteDocument(context.Background(), listRes.UpdatedSession, chaoxing.TaskRef{
		CardIndex:   0,
		ChapterID:   "400",
		ObjectID:    "doc-1",
		TaskPointID: "job-1",
		Course:      chaoxing.CourseRef{CourseID: "101", ClassID: "202", CPI: "303"},
	})
	if err != nil || !docRes.Completed || docRes.Media.Available ||
		docRes.PlatformCompletion == nil || !docRes.PlatformCompletion.Passed {
		t.Fatalf("隔离测试执行器执行失败: %+v / %v", docRes, err)
	}
}
