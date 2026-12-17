package chaoxingtest

import (
	"context"
	"fmt"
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
