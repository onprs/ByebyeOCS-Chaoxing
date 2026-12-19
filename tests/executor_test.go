package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
	"github.com/onprs/ByebyeOCS-Chaoxing/chaoxingtest"
)

func TestDocumentAndReadingRequireIndependentTaskConfirmation(t *testing.T) {
	for _, kind := range []string{"document", "read"} {
		for _, confirm := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/confirm=%v", kind, confirm), func(t *testing.T) {
				var mu sync.Mutex
				passed, calls := false, 0
				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					switch request.URL.Path {
					case "/cards":
						if request.URL.Query().Get("num") != "2" {
							t.Error("未使用任务实际所在卡片")
						}
						data, _ := json.Marshal(map[string]any{
							"defaults":    map[string]any{"courseid": "101", "clazzId": "202", "cpi": "303", "knowledgeid": "5001"},
							"attachments": []any{map[string]any{"type": kind, "jobid": "document-job", "jtoken": "fixture-document-token", "otherInfo": "nodeId_5001-cpi_303", "isPassed": passed}},
						})
						fmt.Fprintf(w, "mArg=%s;", data)
					case "/ananas/job/document", "/ananas/job/readv2":
						want := "/ananas/job/document"
						if kind == "read" {
							want = "/ananas/job/readv2"
						}
						query := request.URL.Query()
						if request.URL.Path != want || query.Get("jobid") != "document-job" || query.Get("knowledgeid") != "5001" || query.Get("jtoken") != "fixture-document-token" || query.Get("courseid") != "101" || query.Get("clazzid") != "202" {
							t.Error("文档/阅读端点或任务上下文错误")
						}
						calls++
						passed = confirm
						fmt.Fprint(w, `{"status":true,"msg":"请求已受理"}`)
					default:
						http.NotFound(w, request)
					}
				}))
				defer server.Close()
				target, _ := url.Parse(server.URL)
				client, err := chaoxingtest.NewClient(t, chaoxing.ClientOptions{
					Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true, AllowExecute: true},
					Network:      chaoxing.NetworkOptions{AllowedHosts: []string{target.Hostname()}},
					Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 50},
					Endpoints: chaoxing.Endpoints{
						Cards:      server.URL + "/cards",
						Catalog:    server.URL + "/catalog",
						CourseList: server.URL + "/courses",
					},
				}, server)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()

				session := testSession()
				task := chaoxing.TaskRef{
					CardIndex:   2,
					Course:      chaoxing.CourseRef{CourseID: "101", ClassID: "202", CPI: "303"},
					ChapterID:   "5001",
					TaskPointID: "document-job",
					ObjectID:    "document-job",
				}
				before, err := client.CheckTask(context.Background(), session, task)
				if err != nil || before.Check.Passed {
					t.Fatal("执行前核验错误")
				}
				result, err := client.RunMedia(context.Background(), session, chaoxing.MediaRunRequest{
					TaskKind: "document",
					Task:     task,
				}, nil)
				if err != nil || !result.Completed || result.Media.Available {
					t.Fatalf("请求没有正常结束: %+v / %v", result, err)
				}
				after, err := client.CheckTask(context.Background(), result.UpdatedSession, task)
				if err != nil || after.Check.Passed != confirm || calls != 2 || result.PlatformCompletion != nil {
					t.Fatalf("请求受理替代了平台确认: %+v / %v / %d", after, err, calls)
				}
			})
		}
	}
}
