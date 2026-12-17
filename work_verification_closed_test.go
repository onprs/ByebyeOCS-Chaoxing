package chaoxing

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSubmittedCheckPreservesClosedWorkFailure(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cards":
			io.WriteString(w, `<script>var mArg={"defaults":{"knowledgeid":"301","cpi":"303","ktoken":"token"},"attachments":[{"type":"workid","jobid":"work-1"}]};</script>`)
		case "/work":
			io.WriteString(w, `<html><body><input type="hidden" name="ktoken" value="token"><div class="singleQuesId" data="1"><div class="Zy_TItle">只读问题</div><ul class="Zy_ulTop"><li>A. 内容</li></ul></div></body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	platform := testAdapter(t, server)
	platform.options.endpoints.Work = server.URL + "/work"
	ref := PlatformTaskRef{Course: PlatformCourseRef{ExternalCourseID: "101", ExternalClassID: "202", CPI: "303"}, ChapterExternalID: "301", ObjectID: "work-1", TaskPointID: "work-1"}
	submitted, _, err := platform.checkWorkSubmitted(context.Background(), testSession(), ref)
	var failure *Failure
	if submitted || !errors.As(err, &failure) || failure.Class != FailurePlatformClosed {
		t.Fatalf("关闭事实被吞掉: submitted=%t err=%v", submitted, err)
	}
}

func TestSubmittedCheckRecognizesGradedPageWithoutRightAnswers(t *testing.T) {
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
				</div>
				<div class="TiMu singleQuesId" data="4">
					<div class="Zy_TItle">2、第二道只读题</div>
					<div class="newAnswerBx"><div class="myAnswer"><span class="answerFont">我的答案：</span><div class="answerCon"></div></div>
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
			platform := testAdapter(t, server)
			platform.options.endpoints.Work = server.URL + "/work"
			ref := PlatformTaskRef{
				Course:            PlatformCourseRef{ExternalCourseID: "101", ExternalClassID: "202", CPI: "303"},
				ChapterExternalID: "301", ObjectID: "work-1", TaskPointID: "work-1",
			}
			submitted, reason, err := platform.checkWorkSubmitted(context.Background(), testSession(), ref)
			if tc.submitted {
				if !submitted || err != nil || reason == "" {
					t.Fatalf("应识别为已提交: submitted=%t reason=%q err=%v", submitted, reason, err)
				}
				return
			}
			var failure *Failure
			if submitted || !errors.As(err, &failure) || failure.Class != tc.wantErr {
				t.Fatalf("预期失败 %s，实际 submitted=%t reason=%q err=%v", tc.wantErr, submitted, reason, err)
			}
		})
	}
}
