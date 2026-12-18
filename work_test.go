package chaoxing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func workPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func requireWorkFailure(t *testing.T, err error, class FailureClass) *Failure {
	t.Helper()
	if err == nil {
		t.Fatalf("期望失败 %s，实际成功", class)
	}
	var failure *Failure
	if !errors.As(err, &failure) {
		t.Fatalf("错误不是可分类的 Failure: %v", err)
	}
	if failure.Class != class {
		t.Fatalf("失败分类为 %s，期望 %s: %v", failure.Class, class, err)
	}
	return failure
}

func TestWorkImageReferenceStripsURLFragment(t *testing.T) {
	ref, err := workImageReference("https://p.ananas.chaoxing.com/star3/origin/222740d620686eeb328944cc0fa4612e.png#FromChaoxingStudy")
	if err != nil {
		t.Fatalf("带锚点的题图地址应被规范化接受: %v", err)
	}
	if strings.Contains(ref.URL, "#") {
		t.Fatalf("规范化题图地址不应保留锚点: %s", ref.URL)
	}
	plainRef, err := workImageReference("https://p.ananas.chaoxing.com/star3/origin/222740d620686eeb328944cc0fa4612e.png")
	if err != nil {
		t.Fatalf("普通题图地址解析失败: %v", err)
	}
	if ref.ID != plainRef.ID || ref.URL != plainRef.URL {
		t.Fatalf("去锚点后应与原地址保持同一标识: got=%+v want=%+v", ref, plainRef)
	}
}

func TestCompletionSingleIndexedBlank(t *testing.T) {
	root := parseHTMLDocument([]byte(`<html><body><form id="form1">
		<input type="hidden" name="tiankongsize110004" value="1">
		<div class="singleQuesId" data="110004"><div class="TiMu" data="2">
		<div class="Zy_TItle">填空题</div><input type="text" name="answer1100041">
		</div></div></form></body></html>`))
	_, values, err := extractWorkForm(root)
	if err != nil || values == nil {
		t.Fatalf("表单解析失败: %v", err)
	}
	form, _, _ := extractWorkForm(root)
	questions := collectQuestionNodes(root)
	if len(questions) != 1 {
		t.Fatalf("题目数量错误: %d", len(questions))
	}
	plan, err := parseWorkBlanks(questions[0], form, "110004", "completion")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Count != 1 || plan.Style != "indexed" {
		t.Fatalf("单空编号字段未按编号表单识别: %+v", plan)
	}
}

func TestHTMLTextNodeOrder(t *testing.T) {
	root := parseHTMLDocument([]byte(`<html><body><div class="Zy_TItle">甲<b>乙</b>丙</div>
		<ul><li><input type="radio" name="answer1" value="A">甲<b>乙</b>丙</li></ul></body></html>`))
	titleNode := root.firstByClass("Zy_TItle")
	if titleNode == nil || htmlNodeText(titleNode) != "甲乙丙" {
		t.Fatalf("题干文本节点顺序错误: %q", htmlNodeText(titleNode))
	}
	optionNode := root.first(func(node *htmlNode) bool { return node.tag == "li" })
	if optionNode == nil {
		t.Fatal("选项节点缺失")
	}
	option, err := parseWorkOption(optionNode)
	if err != nil {
		t.Fatal(err)
	}
	if option.Text != "甲乙丙" || option.Value != "A" {
		t.Fatalf("选项文本节点顺序错误: %+v", option)
	}
}

func TestValidateWorkImageDimensions(t *testing.T) {
	payload := workPNG(t, maxWorkImageSide+1, 1)
	_, err := validateWorkImage(payload, int64(maxWorkImageBytes), "image")
	requireWorkFailure(t, err, FailureCapabilityMissing)
}

func TestWorkImageRawSize(t *testing.T) {
	image := WorkImage{Base64: base64.StdEncoding.EncodeToString(make([]byte, 1234))}
	if size := workImageRawSize(image); size != 1234 {
		t.Fatalf("图片原始体积计算错误: %d", size)
	}
	if workImageBudgetExceeded(maxWorkImageTotalBytes-2, 2) {
		t.Fatal("图片累计体积边界判断错误")
	}
	if !workImageBudgetExceeded(maxWorkImageTotalBytes-1, 2) {
		t.Fatal("图片累计体积超限未被拒绝")
	}
}

func TestReadCardsRecognizesQuiz(t *testing.T) {
	const jobID = "work-62df20e345ff464d9bbe4ea021025cc5"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cards" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `var mArg = {"attachments":[
			{"jobid":"`+jobID+`","type":"workid","isPassed":false,"enc":"cardenc","property":{"workid":"ca62b882b279427b9d24876daba4e2ba","name":"章节测验"}}
		],"defaults":{"ktoken":"ktoken1","knowledgeid":"5001","cpi":"303"}};`)
	}))
	defer server.Close()
	platform := testAdapter(t, server)
	attachments, _, err := platform.readCards(context.Background(), testSession(),
		PlatformCourseRef{ExternalCourseID: "101", ExternalClassID: "202", CPI: "303"}, "5001", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(attachments) != 1 || attachments[0].Kind != "quiz" || attachments[0].TaskPointID != jobID ||
		attachments[0].ObjectID != jobID {
		t.Fatalf("测验任务未识别为 quiz 或缺少对象标识回退: %+v", attachments)
	}
}

func TestNormalizeAttachmentKindQuiz(t *testing.T) {
	for _, value := range []string{"workid", "work", "WORKID", "quiz"} {
		if kind := normalizeAttachmentKind(value); kind != "quiz" {
			t.Fatalf("%s 未映射为 quiz: %s", value, kind)
		}
	}
	if kind := normalizeAttachmentKind("video"); kind != "video" {
		t.Fatalf("视频类型被改变: %s", kind)
	}
}

// 保证测试夹具生成的图片与提交内容哈希稳定，避免误用外部资源。
func TestWorkImageReferenceDoesNotExposeSource(t *testing.T) {
	ref, err := workImageReference("https://p.ananas.chaoxing.com/star3/origin/example.png")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("https://p.ananas.chaoxing.com/star3/origin/example.png"))
	if ref.ID != hex.EncodeToString(sum[:8]) || fmt.Sprint(ref.URL) == "" {
		t.Fatalf("图片引用错误: %+v", ref)
	}
}

// 同一空位控件的 name 与 id 属于不同命名空间时只能计为一个空位。
func TestWorkBlankCountUsesSubmitFieldNames(t *testing.T) {
	root := parseHTMLDocument([]byte(`<html><body><form id="form1">
		<input type="hidden" name="tiankongsize110004" value="1">
		<div class="singleQuesId" data="110004"><div class="TiMu" data="2">
		<div class="Zy_TItle">填空题</div>
		<input type="text" name="answer110004" id="answerEditor1100041">
		</div></div></form></body></html>`))
	form, _, err := extractWorkForm(root)
	if err != nil || form == nil {
		t.Fatalf("表单解析失败: %v", err)
	}
	questions := collectQuestionNodes(root)
	if len(questions) != 1 {
		t.Fatalf("题目数量错误: %d", len(questions))
	}
	plan, err := parseWorkBlanks(questions[0], form, "110004", "completion")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Count != 1 || plan.Style != "single" || len(plan.Fields) != 1 || plan.Fields[0] != "answer110004" {
		t.Fatalf("空位识别错误: %+v", plan)
	}
}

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
