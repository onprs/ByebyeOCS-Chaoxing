package tests

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
	"github.com/onprs/ByebyeOCS-Chaoxing/chaoxingtest"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

func TestWorkAnswerLabelAndTextMustAgree(t *testing.T) {
	options := []chaoxing.WorkOption{
		{Label: "A", Value: "wire-voltage", Text: "电压"},
		{Label: "B", Value: "wire-current", Text: "电流"},
	}
	for _, raw := range []string{"A. 电压", "a：电压", "A、电压", "A) 电压", "A 电压", "电压", "A"} {
		answer, err := chaoxing.MapWorkAnswer(chaoxing.WorkQuestion{ID: "choice", Type: "single", Options: options}, raw)
		if err != nil || len(answer.Values) != 1 || answer.Values[0] != "wire-voltage" {
			t.Fatalf("完整答案被拒绝：%q/%+v/%v", raw, answer, err)
		}
	}
	for _, raw := range []string{"B. 电压", "A. 电流", "W", "WHO"} {
		if _, err := chaoxing.MapWorkAnswer(chaoxing.WorkQuestion{ID: "choice", Type: "single", Options: options}, raw); err == nil {
			t.Fatalf("冲突或不完整答案被猜测：%q", raw)
		}
	}
	shuffled := []chaoxing.WorkOption{
		{Label: "A", Value: "B", Text: "B 非线性区"},
		{Label: "B", Value: "A", Text: "A 线性区"},
		{Label: "C", Value: "C", Text: "C 放大区"},
	}
	answer, err := chaoxing.MapWorkAnswer(chaoxing.WorkQuestion{ID: "shuffled", Type: "single", Options: shuffled}, "A. 非线性区")
	if err != nil || answer.Values[0] != "B" {
		t.Fatalf("重排选项未保持平台值：%+v/%v", answer, err)
	}
	judgement := []chaoxing.WorkOption{
		{Label: "A", Value: "true", Text: "正确"},
		{Label: "B", Value: "false", Text: "错误"},
	}
	answer, err = chaoxing.MapWorkAnswer(chaoxing.WorkQuestion{ID: "judgement", Type: "judgement", Options: judgement}, "B. 错")
	if err != nil || answer.Values[0] != "false" {
		t.Fatalf("带标签判断答案未识别：%+v/%v", answer, err)
	}
}

func TestMapWorkAnswersUsePlatformValues(t *testing.T) {
	options := []chaoxing.WorkOption{
		{Label: "A", Value: "option-11", Text: "第一项"},
		{Label: "B", Value: "option-22", Text: "第二项"},
		{Label: "C", Value: "option-33", Text: "第三项"},
	}
	cases := []struct {
		name, kind, raw string
		blanks          int
		options         []chaoxing.WorkOption
		want            []string
	}{
		{"单选标签", "single", "B", 0, options, []string{"option-22"}},
		{"完整选项", "single", "第二项", 0, options, []string{"option-22"}},
		{"标准前缀", "single", "答案：b", 0, options, []string{"option-22"}},
		{"多选按平台排序", "multiple", "C#A", 0, options, []string{"option-11", "option-33"}},
		{"紧凑多选", "multiple", "CA", 0, options, []string{"option-11", "option-33"}},
		{"多选去重", "multiple", "C#A#C", 0, options, []string{"option-11", "option-33"}},
		{"判断标准值", "judgement", "对", 0, nil, []string{"true"}},
		{"判断反向选项", "judgement", "错误", 0, []chaoxing.WorkOption{{Label: "A", Value: "a", Text: "错误"}, {Label: "B", Value: "b", Text: "正确"}}, []string{"a"}},
		{"判断标签", "judgement", "B", 0, []chaoxing.WorkOption{{Label: "A", Value: "true", Text: "正确"}, {Label: "B", Value: "false", Text: "错误"}}, []string{"false"}},
		{"填空顺序", "completion", "甲#乙", 2, nil, []string{"甲", "乙"}},
		{"单空保留字符", "completion", "C#", 1, nil, []string{"C#"}},
		{"简答保留完整内容", "shortanswer", "A 与 B 的关系如下：\n第一行。", 0, nil, []string{"A 与 B 的关系如下：\n第一行。"}},
		{"单选带标签与文本", "single", "C. 第三项", 0, options, []string{"option-33"}},
		{"单选带全角括号指数", "single", "A（2^n）", 0, []chaoxing.WorkOption{{Label: "A", Value: "A", Text: "2n"}, {Label: "B", Value: "B", Text: "B"}, {Label: "C", Value: "C", Text: "n"}, {Label: "D", Value: "D", Text: "D"}}, []string{"A"}},
		{"多空分号与括号说明", "completion", "交流电压；直流电压；直流电流（毫安）；电阻", 4, nil, []string{"交流电压", "直流电压", "直流电流（毫安）", "电阻"}},
		{"多空顿号分隔", "completion", "基极、发射极、集电极", 3, nil, []string{"基极", "发射极", "集电极"}},
		{"多空逗号分隔", "completion", "TTL，CMOS", 2, nil, []string{"TTL", "CMOS"}},
		{"双空连词分隔", "completion", "铁芯和绕组", 2, nil, []string{"铁芯", "绕组"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := chaoxing.MapWorkAnswer(chaoxing.WorkQuestion{ID: "question-1", Type: tc.kind, Options: tc.options, Blanks: tc.blanks}, tc.raw)
			if err != nil || got.QuestionID != "question-1" || !reflect.DeepEqual(got.Values, tc.want) {
				t.Fatalf("答案映射不正确: %+v, %v", got, err)
			}
		})
	}
}

func TestMapWorkAnswersRejectAmbiguityAndMissingAnswers(t *testing.T) {
	options := []chaoxing.WorkOption{
		{Label: "A", Value: "1", Text: "相同文本"},
		{Label: "B", Value: "2", Text: "相同文本"},
	}
	cases := []struct {
		name, kind, answer string
		blanks             int
	}{
		{"空答案", "single", "", 0},
		{"模糊文本", "single", "相同", 0},
		{"重复选项文本", "single", "相同文本", 0},
		{"单选多个标签", "single", "A#B", 0},
		{"多选部分无效", "multiple", "A#D", 0},
		{"含糊判断", "judgement", "大概正确", 0},
		{"填空缺项", "completion", "甲", 2},
		{"填空空值", "completion", "甲#", 2},
		{"未知空数", "completion", "甲", 0},
		{"未知题型", "matching", "A", 0},
		{"控制字符", "shortanswer", "正文\x00后续", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := chaoxing.MapWorkAnswer(chaoxing.WorkQuestion{ID: "question-1", Type: tc.kind, Options: options, Blanks: tc.blanks}, tc.answer)
			var failure *chaoxing.Error
			if !errors.As(err, &failure) {
				t.Fatalf("错误答案没有分类停止: %v", err)
			}
		})
	}
}

func TestMapWorkAnswersStripCompletionStemPrefixes(t *testing.T) {
	cases := []struct {
		name   string
		title  string
		blanks int
		raw    string
		want   []string
	}{
		{
			name:   "剥离不靠近不接触前缀",
			title:  "34 【填空题】 安全用电的原则是：不靠近 ，不接触 。",
			blanks: 2,
			raw:    "不靠近高压带电体，不接触低压带电体",
			want:   []string{"高压带电体", "低压带电体"},
		},
		{
			name:   "剥离图形编号前缀与句末句号",
			title:  "1 【填空题】 用示波器观察NPN管共射单级放大器输出电压得到下图所示三种削波失真的波形，请分别写出失真的类型，其中图（a）为 ，图（b）为 ，图（c）为 。 （5.0分）",
			blanks: 3,
			raw:    "图（a）为截止失真；图（b）为饱和失真；图（c）为双向失真（饱和与截止失真同时出现）。",
			want:   []string{"截止失真", "饱和失真", "双向失真（饱和与截止失真同时出现）"},
		},
		{
			name:   "剥离等式前缀",
			title:  "1 【填空题】 写出以下逻辑图的表达式，（a）Y= ，（b）Y= 。",
			blanks: 2,
			raw:    `（a）Y=\overline{A+B+1}=0；（b）Y=\overline{A\cdot B\cdot 0}=1`,
			want:   []string{`\overline{A+B+1}=0`, `\overline{A\cdot B\cdot 0}=1`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := chaoxing.MapWorkAnswer(chaoxing.WorkQuestion{
				ID:     "q-stem",
				Type:   "completion",
				Title:  tc.title,
				Blanks: tc.blanks,
			}, tc.raw)
			if err != nil || !reflect.DeepEqual(got.Values, tc.want) {
				t.Fatalf("题干前缀剥离结果异常: got=%+v err=%v want=%v", got, err, tc.want)
			}
		})
	}
}

func TestWorkClosedBannerOverridesRemainingAnswerControls(t *testing.T) {
	for _, test := range []struct {
		name, notice string
		closed       bool
	}{
		{"截止保留表单", "<span>（已截止，不能作答）</span>", true},
		{"关闭状态", "<p>该测验已关闭</p>", true},
		{"直接状态块", "<div>测验已截止</div>", true},
		{"隐藏状态祖先", "<div><div hidden><span>已截止，不能作答</span></div></div>", false},
		{"隐藏模板", "<div hidden><span>已截止，不能作答</span></div>", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newWorkFixture(t)
			f.pageHTML = strings.Replace(f.pageHTML, "</body>", test.notice+"</body>", 1)
			_, err := f.client(t).ReadWork(context.Background(), testSession(), chaoxing.WorkReadRequest{Task: workTaskRef()})
			var failure *chaoxing.Error
			if test.closed {
				if !errors.As(err, &failure) || failure.Class != chaoxing.FailurePlatformClosed {
					t.Fatalf("关闭状态未阻止取答案：%v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
	f := newWorkFixture(t)
	f.pageHTML = strings.ReplaceAll(f.pageHTML, "题干", "解释已截止不能作答的案例")
	if _, err := f.client(t).ReadWork(context.Background(), testSession(), chaoxing.WorkReadRequest{Task: workTaskRef()}); err != nil {
		t.Fatalf("题目文字误判关闭：%v", err)
	}
}

func TestWorkQuestionTextDoesNotActAsPlatformChallenge(t *testing.T) {
	fixture := newWorkFixture(t)
	fixture.pageHTML = strings.ReplaceAll(fixture.pageHTML, "题干", "解释验证码、登录失效与访问权限的关系")
	fixture.pageHTML = strings.Replace(fixture.pageHTML, "</body>", `<p>请说明验证码的用途。</p><div style="display: none"><input name="captcha" type="text"></div></body>`, 1)
	res, err := fixture.client(t).ReadWork(context.Background(), testSession(), chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil || len(res.Sheet.Questions) != 5 || res.Sheet.Submitted {
		t.Fatal("普通题目文字或隐藏控件被误判为平台验证", err)
	}
}

func TestWorkVisibleChallengeAndErrorControlsStop(t *testing.T) {
	for _, scenario := range []struct {
		name, control string
		class         chaoxing.FailureClass
	}{
		{"验证输入", `<input name="verifyCode" type="text">`, chaoxing.FailureVerificationNeeded},
		{"验证码组件", `<div id="captchaContainer"></div>`, chaoxing.FailureVerificationNeeded},
		{"权限通知", `<div role="alert">没有权限访问该作业</div>`, chaoxing.FailureForbidden},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fixture := newWorkFixture(t)
			fixture.pageHTML = strings.Replace(fixture.pageHTML, "</body>", scenario.control+"</body>", 1)
			_, err := fixture.client(t).ReadWork(context.Background(), testSession(), chaoxing.WorkReadRequest{Task: workTaskRef()})
			requireWorkFailure(t, err, scenario.class)
			if fixture.postCount != 0 {
				t.Fatal("平台验证期间仍提交答案")
			}
		})
	}
}

func TestWorkSubmissionRiskFieldsTakePriorityOverSuccessFlag(t *testing.T) {
	for _, scenario := range []struct {
		body  string
		class chaoxing.FailureClass
	}{
		{`{"status":true,"needCaptcha":true}`, chaoxing.FailureVerificationNeeded},
		{`{"status":true,"code":403}`, chaoxing.FailureForbidden},
	} {
		t.Run(string(scenario.class), func(t *testing.T) {
			fixture := newWorkFixture(t)
			fixture.submitBody = scenario.body
			client := fixture.client(t)
			session := testSession()
			readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
				Task:        workTaskRef(),
				Fingerprint: readRes.Sheet.Fingerprint,
				Answers:     workAnswers(),
			})
			requireWorkFailure(t, err, scenario.class)
			if fixture.postCount != 1 {
				t.Fatal("风险响应触发重复 POST", fixture.postCount)
			}
		})
	}
}

func TestReadAndSubmitCompositeListeningAndReadingWork(t *testing.T) {
	const audioOID = "33e58446df0add64195937ec80c9976f"
	fakeMP3 := append([]byte("ID3\x04\x00\x00\x00\x00\x00\x10"), make([]byte, 32)...)

	var mu sync.Mutex
	var statusHits, audioHits int
	var submittedForm url.Values

	var serverURL string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cards":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `var mArg = {"attachments":[
				{"jobid":"`+workJobID+`","type":"workid","isPassed":false,"enc":"cardenc","property":{"workid":"`+workJobSuffix+`","name":"U5 单元测试"}}
			],"defaults":{"ktoken":"ktoken1","knowledgeid":"`+workChapterID+`","cpi":"`+workCPI+`"}};`)
		case "/work":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, compositeListeningAndReadingHTML())
		case "/ananas/status/" + audioOID:
			mu.Lock()
			statusHits++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"status":"success","duration":147,"http":"`+serverURL+`/audio/unit5.mp3"}`)
		case "/audio/unit5.mp3":
			mu.Lock()
			audioHits++
			mu.Unlock()
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Write(fakeMP3)
		case "/submit":
			if err := r.ParseForm(); err != nil {
				t.Errorf("解析提交表单失败: %v", err)
			}
			mu.Lock()
			submittedForm = cloneFormValues(r.PostForm)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"status":true,"msg":"success!"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	httpClient := &http.Client{Transport: srv.Client().Transport, Timeout: 3 * time.Second}
	client, err := chaoxingtest.NewClientWithHTTPClient(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true, AllowSubmitWork: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{"127.0.0.1"}, TimeoutMs: 3000},
		Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 50},
		Endpoints: chaoxing.Endpoints{
			CourseList: srv.URL + "/courselist",
			Catalog:    srv.URL + "/catalog",
			Cards:      srv.URL + "/cards",
			Work:       srv.URL + "/work",
			WorkSubmit: srv.URL + "/submit",
		},
	}, httpClient)
	if err != nil {
		t.Fatalf("创建客户端实例失败: %v", err)
	}
	defer client.Close()

	session := testSession()
	ref := chaoxing.TaskRef{
		Course:      chaoxing.CourseRef{CourseID: workCourseID, ClassID: workClassID, CPI: workCPI},
		ChapterID:   workChapterID,
		CardIndex:   0,
		ObjectID:    workObjectID,
		TaskPointID: workJobID,
	}

	readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: ref})
	if err != nil {
		t.Fatalf("读取复合听力与阅读试卷失败: %v", err)
	}
	sheet := readRes.Sheet
	if len(sheet.Questions) != 4 {
		t.Fatalf("应拆分为 4 道小题（2 道听力 + 2 道阅读填空/判断），实际: %d", len(sheet.Questions))
	}
	for i := 0; i < 2; i++ {
		if len(sheet.Questions[i].Audios) != 1 || sheet.Questions[i].Audios[0].MIMEType != "audio/mpeg" {
			t.Fatalf("听力小题 %d 缺少继承音频: %+v", i, sheet.Questions[i].Audios)
		}
	}
	if len(sheet.Questions[2].Audios) != 0 || sheet.Questions[2].Type != "completion" || sheet.Questions[2].Blanks != 1 {
		t.Fatalf("阅读填空小题解析异常: %+v", sheet.Questions[2])
	}
	if sheet.Questions[3].Type != "judgement" {
		t.Fatalf("阅读判断小题解析异常: %+v", sheet.Questions[3])
	}
	mu.Lock()
	if statusHits != 1 || audioHits != 1 {
		mu.Unlock()
		t.Fatalf("共享父级音频在单次读卷中应只拉取 1 次，实际 status=%d audio=%d", statusHits, audioHits)
	}
	mu.Unlock()

	answers := []chaoxing.WorkAnswer{
		{QuestionID: "404764380child-uuid-1", Values: []string{"B"}},
		{QuestionID: "404764380child-uuid-2", Values: []string{"C"}},
		{QuestionID: "404764360child-uuid-3", Values: []string{"minor"}},
		{QuestionID: "404764360child-uuid-4", Values: []string{"false"}},
	}
	subRes, err := client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        ref,
		Fingerprint: sheet.Fingerprint,
		Answers:     answers,
	})
	if err != nil || !subRes.Submission.Accepted {
		t.Fatalf("提交复合试卷失败: sub=%+v err=%v", subRes, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if got := submittedForm.Get("answerwqbid"); got != "404764380,404764360," {
		t.Fatalf("answerwqbid 应仅按顺序包含父题编号: got=%q", got)
	}
	if got := submittedForm.Get("answertype404764380"); got != "19" {
		t.Fatalf("听力父题题型错误: got=%q", got)
	}
	wantListeningJSON := `[{"child-uuid-1":{"type":0,"answer":"B"},"child-uuid-2":{"type":0,"answer":"C"}}]`
	if got := submittedForm.Get("answer404764380"); got != wantListeningJSON {
		t.Fatalf("听力父题聚合 JSON 不匹配:\ngot:  %s\nwant: %s", got, wantListeningJSON)
	}
	wantReadingJSON := `[{"child-uuid-3":{"type":2,"answer":[{"content":"minor","name":"1"}]},"child-uuid-4":{"type":3,"answer":false}}]`
	if got := submittedForm.Get("answer404764360"); got != wantReadingJSON {
		t.Fatalf("阅读父题聚合 JSON 不匹配:\ngot:  %s\nwant: %s", got, wantReadingJSON)
	}
	if got := submittedForm.Get("answerEditor404764360child-uuid-31"); got != "minor" {
		t.Fatalf("阅读填空子控件字段未同步写入: got=%q", got)
	}
}

func compositeListeningAndReadingHTML() string {
	return `<html><head><title>做作业</title></head><body>
<div class="LimitTimesWin" style="display:none"><p class="LimitTimesTip">此附件仅支持打开 <span>2</span> 次，你已打开 <span>1</span> 次，不能再次打开</p></div>
<p class="timeLimitTip">限时 45 分钟，允许重做 1 次</p>
<form id="form1" action="addStudentWorkNewWeb" method="post">
  <input type="hidden" name="courseId" value="` + workCourseID + `">
  <input type="hidden" name="classId" value="` + workClassID + `">
  <input type="hidden" name="workAnswerId" value="` + workAnswerID + `">
  <input type="hidden" name="totalQuestionNum" value="` + workPaperHash + `">
  <input type="hidden" name="fullScore" value="100.0">
  <input type="hidden" name="knowledgeid" value="` + workChapterID + `">
  <input type="hidden" name="oldWorkId" value="` + workJobSuffix + `">
  <input type="hidden" name="jobid" value="` + workJobID + `">
  <input type="hidden" name="workRelationId" value="` + workRelationID + `">
  <input type="hidden" name="enc_work" value="` + workSubmitToken + `">
  <input type="hidden" name="pyFlag" value="1">

  <div class="singleQuesId" id="question404764380" data="404764380">
    <div class="TiMu newTiMu" data="19">
      <div class="Zy_TItle clearfix">
        <span class="newZy_TItle">【听力题】</span>
        <p>Listen to the news report and answer Questions 1-2.</p>
        <p><iframe data="33e58446df0add64195937ec80c9976f" src="/ananas/common-modules/audioplay/audioplay.html?objectid=33e58446df0add64195937ec80c9976f&playtimeslimit=1" class="ans-insertaudio-module" module="_insertaudio"></iframe></p>
      </div>
      <div class="readComprehensionQues" data="404764380">
        <div class="readCompreHensionItem">
          <input type="hidden" name="readCompreHension-childType" value="0" />
          <input type="hidden" name="readCompreHension-childId" value="child-uuid-1" />
          <div class="clear"><i class="index">(1) [单选题]</i><div class="clearfix"><p>Question 1 stem.</p></div></div>
          <input type="hidden" id="answer404764380child-uuid-1" name="answer404764380child-uuid-1" value="" data="404764380" />
          <ul class="Cy_ulTop choice Zy_ulTop readingItem404764380" itemId="child-uuid-1" data="404764380child-uuid-1" qtype="0">
            <li><label class="fl before"><span data="A" class="num_option">A</span></label><a class="fl after"><p>Option A1</p></a></li>
            <li><label class="fl before"><span data="B" class="num_option">B</span></label><a class="fl after"><p>Option B1</p></a></li>
          </ul>
        </div>
        <div class="readCompreHensionItem">
          <input type="hidden" name="readCompreHension-childType" value="0" />
          <input type="hidden" name="readCompreHension-childId" value="child-uuid-2" />
          <div class="clear"><i class="index">(2) [单选题]</i><div class="clearfix"><p>Question 2 stem.</p></div></div>
          <input type="hidden" id="answer404764380child-uuid-2" name="answer404764380child-uuid-2" value="" data="404764380" />
          <ul class="Cy_ulTop choice Zy_ulTop readingItem404764380" itemId="child-uuid-2" data="404764380child-uuid-2" qtype="0">
            <li><label class="fl before"><span data="A" class="num_option">A</span></label><a class="fl after"><p>Option A2</p></a></li>
            <li><label class="fl before"><span data="C" class="num_option">C</span></label><a class="fl after"><p>Option C2</p></a></li>
          </ul>
        </div>
      </div>
      <input type="hidden" id="answer404764380" name="answer404764380" value="" />
      <input type="hidden" id="answertype404764380" name="answertype404764380" value="19" />
    </div>
  </div>

  <div class="singleQuesId" id="question404764360" data="404764360">
    <div class="TiMu newTiMu" data="15">
      <div class="Zy_TItle clearfix">
        <span class="newZy_TItle">【阅读理解】</span>
        <p>Complete the sentences: addiction, minor, safeguard</p>
      </div>
      <div class="readComprehensionQues" data="404764360">
        <div class="readCompreHensionItem">
          <input type="hidden" name="readCompreHension-childType" value="2" />
          <input type="hidden" name="readCompreHension-childId" value="child-uuid-3" />
          <div class="clear"><i class="index">(1) [填空题]</i><div class="clearfix"><p>It is not allowed to sell alcohol to a(n)____.</p></div></div>
          <input type="hidden" id="blankNum404764360child-uuid-3" value="1" />
          <ul class="Zy_ulTk readingItem404764360" itemId="child-uuid-3" data="404764360child-uuid-3" qtype="2">
            <li><textarea id="answerEditor404764360child-uuid-31" name="answerEditor404764360child-uuid-31"></textarea></li>
          </ul>
        </div>
        <div class="readCompreHensionItem">
          <input type="hidden" name="readCompreHension-childType" value="3" />
          <input type="hidden" name="readCompreHension-childId" value="child-uuid-4" />
          <div class="clear"><i class="index">(2) [判断题]</i><div class="clearfix"><p>Minors can buy alcohol freely.</p></div></div>
          <input type="hidden" id="answer404764360child-uuid-4" name="answer404764360child-uuid-4" value="" data="404764360" />
          <ul class="Cy_ulTop choice Zy_ulTop readingItem404764360" itemId="child-uuid-4" data="404764360child-uuid-4" qtype="3">
            <li><label class="fl before"><span data="true" class="num_option">A</span></label><a class="fl after"><p>对</p></a></li>
            <li><label class="fl before"><span data="false" class="num_option">B</span></label><a class="fl after"><p>错</p></a></li>
          </ul>
        </div>
      </div>
      <input type="hidden" id="answer404764360" name="answer404764360" value="" />
      <input type="hidden" id="answertype404764360" name="answertype404764360" value="15" />
    </div>
  </div>
  <input type="hidden" name="answerwqbid" id="answerwqbid" value="" />
</form>
</body></html>`
}

func TestWorkReadAndSubmitProtocol(t *testing.T) {
	fixture := newWorkFixture(t)
	client := fixture.client(t)
	session := testSession()
	readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	sheet := readRes.Sheet
	if sheet.Submitted || sheet.Fingerprint == "" || len(sheet.Questions) != 5 {
		t.Fatalf("试卷结构错误: %+v", sheet)
	}
	types := []string{"single", "multiple", "judgement", "completion", "shortanswer"}
	for index, question := range sheet.Questions {
		if question.Type != types[index] {
			t.Fatalf("题目 %d 类型错误: %s", index, question.Type)
		}
	}
	if len(sheet.Questions[0].Options) != 2 || sheet.Questions[0].Options[0].Value != "A" ||
		sheet.Questions[0].Options[0].Text != "甲" {
		t.Fatalf("单选题选项错误: %+v", sheet.Questions[0].Options)
	}
	if len(sheet.Questions[1].Options) != 3 || sheet.Questions[1].Options[2].Value != "C" {
		t.Fatalf("多选题选项错误: %+v", sheet.Questions[1].Options)
	}
	if len(sheet.Questions[2].Options) != 2 || sheet.Questions[2].Options[0].Value != "true" {
		t.Fatalf("判断题选项错误: %+v", sheet.Questions[2].Options)
	}
	if sheet.Questions[3].Blanks != 2 {
		t.Fatalf("填空题空位数量错误: %+v", sheet.Questions[3])
	}
	if len(sheet.Questions[0].Images) != 1 || sheet.Questions[0].Images[0].MIMEType != "image/png" ||
		len(sheet.Questions[1].Images) != 1 {
		t.Fatalf("题目图片错误: %+v", sheet.Questions)
	}
	decoded, err := base64.StdEncoding.DecodeString(sheet.Questions[0].Images[0].Base64)
	if err != nil || !bytes.Equal(decoded, fixture.image1) {
		t.Fatalf("题目图片内容不一致")
	}

	secondRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	if secondRes.Sheet.Fingerprint != sheet.Fingerprint {
		t.Fatalf("动态 CSRF 改变了试卷指纹: %s != %s", secondRes.Sheet.Fingerprint, sheet.Fingerprint)
	}

	subRes, err := client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: sheet.Fingerprint,
		Answers:     workAnswers(),
	})
	if err != nil {
		t.Fatal(err)
	}
	submission := subRes.Submission
	if !submission.Accepted || submission.AlreadySubmitted {
		t.Fatalf("提交结果错误: %+v", submission)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.postCount != 1 {
		t.Fatalf("最终提交次数为 %d，期望 1", fixture.postCount)
	}
	form := fixture.lastForm
	if form.Get("pyFlag") != "" {
		t.Fatalf("最终提交不是非暂存: %q", form.Get("pyFlag"))
	}
	if form.Get("answerwqbid") != "110001,110002,110003,110004,110005," {
		t.Fatalf("answerwqbid 错误: %q", form.Get("answerwqbid"))
	}
	if form.Get("answer110001") != "A" || form.Get("answertype110001") != "0" {
		t.Fatalf("单选题提交字段错误: %v", form)
	}
	if form.Get("answer110002") != "AC" || form.Get("answertype110002") != "1" {
		t.Fatalf("多选题提交字段错误: %v", form)
	}
	if strings.Join(form["answercheck110002"], ",") != "A,C" {
		t.Fatalf("多选 answercheck 错误: %v", form["answercheck110002"])
	}
	if form.Get("answer110003") != "true" || form.Get("answertype110003") != "3" {
		t.Fatalf("判断题提交字段错误: %v", form)
	}
	if form.Get("tiankongsize110004") != "2" || form.Get("answer1100041") != "第一空" ||
		form.Get("answer1100042") != "第二空" || form.Get("answertype110004") != "2" {
		t.Fatalf("填空题提交字段错误: %v", form)
	}
	if form.Get("answer110005") != "简答原文第一行\n简答原文第二行" || form.Get("answertype110005") != "4" {
		t.Fatalf("简答题提交字段错误: %v", form)
	}
	if form.Get("totalQuestionNum") != workPaperHash || form.Get("workAnswerId") != workAnswerID ||
		form.Get("oldWorkId") != workJobSuffix || form.Get("enc_work") != workSubmitToken ||
		form.Get("courseId") != workCourseID || form.Get("classId") != workClassID {
		t.Fatalf("当前表单令牌未保留: %v", form)
	}
	latestCSRF := strconv.Itoa(fixture.workGetCount)
	if form.Get("_edt") != latestCSRF || form.Get("rd") != latestCSRF {
		t.Fatalf("未使用提交前重新读取的表单时间戳: %v", form)
	}
}

func TestWorkSubmitRejectsChangedAttempt(t *testing.T) {
	fixture := newWorkFixture(t)
	client := fixture.client(t)
	session := testSession()
	readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	fixture.pageHTML = strings.Replace(fixture.pageHTML, `name="workAnswerId" value="90001"`, `name="workAnswerId" value="90002"`, 1)
	fixture.mu.Unlock()
	_, err = client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: readRes.Sheet.Fingerprint,
		Answers:     workAnswers(),
	})
	requireWorkFailure(t, err, chaoxing.FailurePermanent)
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.postCount != 0 {
		t.Fatalf("作答机会变化后仍发送提交: %d", fixture.postCount)
	}
}

func TestWorkBeforePostCallback(t *testing.T) {
	t.Run("拒绝时不发送", func(t *testing.T) {
		fixture := newWorkFixture(t)
		client := fixture.client(t)
		session := testSession()
		readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
		if err != nil {
			t.Fatal(err)
		}
		fixture.mu.Lock()
		initialWorkGets := fixture.workGetCount
		initialImageGets := fixture.imageGetCount
		fixture.mu.Unlock()
		calls := 0
		var callbackWorkGets, callbackImageGets, callbackPostCount int
		beforePost := func(context.Context) error {
			calls++
			fixture.mu.Lock()
			callbackWorkGets = fixture.workGetCount
			callbackImageGets = fixture.imageGetCount
			callbackPostCount = fixture.postCount
			fixture.mu.Unlock()
			return chaoxing.Fail(chaoxing.FailureStopped, protocol.CodeStopped, "协调器状态检查拒绝提交")
		}
		_, err = client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
			Task:        workTaskRef(),
			Fingerprint: readRes.Sheet.Fingerprint,
			Answers:     workAnswers(),
			BeforePost:  beforePost,
		})
		requireWorkFailure(t, err, chaoxing.FailureStopped)
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		if calls != 1 || callbackPostCount != 0 || fixture.postCount != 0 {
			t.Fatalf("回调拒绝后仍发送 POST: calls=%d callbackPost=%d post=%d", calls, callbackPostCount, fixture.postCount)
		}
		if callbackWorkGets <= initialWorkGets || callbackImageGets <= initialImageGets {
			t.Fatalf("回调不在重新取题和图片之后: work %d->%d image %d->%d",
				initialWorkGets, callbackWorkGets, initialImageGets, callbackImageGets)
		}
	})

	t.Run("允许时只调用一次", func(t *testing.T) {
		fixture := newWorkFixture(t)
		client := fixture.client(t)
		session := testSession()
		readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		subRes, err := client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
			Task:        workTaskRef(),
			Fingerprint: readRes.Sheet.Fingerprint,
			Answers:     workAnswers(),
			BeforePost:  func(context.Context) error { calls++; return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		if !subRes.Submission.Accepted || calls != 1 {
			t.Fatalf("回调次数或提交结果错误: %+v calls=%d", subRes.Submission, calls)
		}
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		if fixture.postCount != 1 {
			t.Fatalf("提交次数错误: %d", fixture.postCount)
		}
	})

	t.Run("图片变化不调用回调", func(t *testing.T) {
		fixture := newWorkFixture(t)
		client := fixture.client(t)
		session := testSession()
		readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
		if err != nil {
			t.Fatal(err)
		}
		fixture.mu.Lock()
		fixture.image1 = workTestPNG(t, 4, 4)
		fixture.mu.Unlock()
		calls := 0
		_, err = client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
			Task:        workTaskRef(),
			Fingerprint: readRes.Sheet.Fingerprint,
			Answers:     workAnswers(),
			BeforePost:  func(context.Context) error { calls++; return nil },
		})
		requireWorkFailure(t, err, chaoxing.FailurePermanent)
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		if calls != 0 || fixture.postCount != 0 {
			t.Fatalf("图片变化后调用了回调或发送 POST: calls=%d post=%d", calls, fixture.postCount)
		}
	})
}

func TestWorkSubmitRejectsChangedPaper(t *testing.T) {
	fixture := newWorkFixture(t)
	client := fixture.client(t)
	session := testSession()
	readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	fixture.pageHTML = strings.Replace(fixture.pageHTML, "<div class=\"answer_p\">甲</div>",
		"<div class=\"answer_p\">新甲</div>", 1)
	fixture.mu.Unlock()
	_, err = client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: readRes.Sheet.Fingerprint,
		Answers:     workAnswers(),
	})
	requireWorkFailure(t, err, chaoxing.FailurePermanent)
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.postCount != 0 {
		t.Fatalf("试卷变化后仍发送提交: %d", fixture.postCount)
	}
}

func TestWorkSubmitRejectsInvalidAnswers(t *testing.T) {
	cases := []struct {
		name    string
		answers []chaoxing.WorkAnswer
	}{
		{name: "数量不足", answers: workAnswers()[:3]},
		{name: "题目编号不存在", answers: replaceWorkAnswer(workAnswers(), "110001", "999999", []string{"A"})},
		{name: "选项值非法", answers: replaceWorkAnswer(workAnswers(), "110001", "110001", []string{"Z"})},
		{name: "多选重复", answers: replaceWorkAnswer(workAnswers(), "110002", "110002", []string{"A", "A"})},
		{name: "填空数量不一致", answers: replaceWorkAnswer(workAnswers(), "110004", "110004", []string{"只有一空"})},
		{name: "简答多值", answers: replaceWorkAnswer(workAnswers(), "110005", "110005", []string{"第一份", "第二份"})},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newWorkFixture(t)
			client := fixture.client(t)
			session := testSession()
			readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
				Task:        workTaskRef(),
				Fingerprint: readRes.Sheet.Fingerprint,
				Answers:     testCase.answers,
			})
			requireWorkFailure(t, err, chaoxing.FailurePermanent)
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.postCount != 0 {
				t.Fatalf("非法答案仍发送提交: %d", fixture.postCount)
			}
		})
	}
}

func replaceWorkAnswer(answers []chaoxing.WorkAnswer, oldID, newID string, values []string) []chaoxing.WorkAnswer {
	result := append([]chaoxing.WorkAnswer(nil), answers...)
	for index := range result {
		if result[index].QuestionID == oldID {
			result[index] = chaoxing.WorkAnswer{QuestionID: newID, Values: values}
		}
	}
	return result
}

func TestWorkAlreadySubmittedDoesNotPost(t *testing.T) {
	fixture := newWorkFixture(t)
	fixture.pageHTML = `<html><body><div class="TiMu singleQuesId" data="110001"><div class="Zy_TItle">1. 题目</div></div>
		<div>本次成绩 100 分</div><div>我的答案 A</div><div>正确答案 A</div></body></html>`
	client := fixture.client(t)
	session := testSession()
	readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	sheet := readRes.Sheet
	if !sheet.Submitted || sheet.Fingerprint == "" {
		t.Fatalf("已提交页面未识别: %+v", sheet)
	}
	subRes, err := client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: sheet.Fingerprint,
		Answers:     []chaoxing.WorkAnswer{{QuestionID: "110001", Values: []string{"A"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !subRes.Submission.AlreadySubmitted || subRes.Submission.Accepted {
		t.Fatalf("已提交结果错误: %+v", subRes.Submission)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.postCount != 0 {
		t.Fatalf("已提交页面仍发送提交: %d", fixture.postCount)
	}
}

func TestWorkPageFailures(t *testing.T) {
	cases := []struct {
		name   string
		page   string
		status int
		class  chaoxing.FailureClass
	}{
		{name: "验证码", page: `<html><body><h1>请输入验证码</h1></body></html>`, class: chaoxing.FailureVerificationNeeded},
		{name: "教师未创建", page: `<html><body>教师未创建完成该测验</body></html>`, class: chaoxing.FailureCapabilityMissing},
		{name: "权限拒绝", page: `<html><body>无效的权限</body></html>`, class: chaoxing.FailureForbidden},
		{name: "身份失效", page: `<html><body><form action="https://passport2.chaoxing.com/login"></form>fanyalogin</body></html>`, class: chaoxing.FailureIdentityInvalid},
		{name: "GET 403", status: http.StatusForbidden, class: chaoxing.FailureForbidden},
		{name: "GET 429", status: http.StatusTooManyRequests, class: chaoxing.FailureRateLimited},
		{name: "题型代码未识别", page: strings.Replace(workPageHTML(), `<div class="TiMu" data="0">`, `<div class="TiMu" data="9">`, 1), class: chaoxing.FailureCapabilityMissing},
		{name: "题型与标签不一致", page: strings.Replace(workPageHTML(), `<div class="TiMu" data="0">`, `<div class="TiMu" data="5">`, 1), class: chaoxing.FailureCapabilityMissing},
		{name: "字体加密", page: `<html><head><style id="cxSecretStyle">@font-face{font-family:x}</style></head><body>题目</body></html>`, class: chaoxing.FailureCapabilityMissing},
		{name: "PUA 字符", page: strings.Replace(workPageHTML(), `单选题题干<img`, "\ue001单选题题干<img", 1), class: chaoxing.FailureCapabilityMissing},
		{name: "缺少题目编号", page: strings.Replace(workPageHTML(), `<div class="questionLi singleQuesId" data="110001"`, `<div class="questionLi singleQuesId"`, 1), class: chaoxing.FailureCapabilityMissing},
		{name: "编号不一致", page: strings.Replace(workPageHTML(), `name="answertype110001" value="0"`, `name="answertype999999" value="0"`, 1), class: chaoxing.FailureCapabilityMissing},
		{name: "表单章节不一致", page: strings.Replace(workPageHTML(), `name="knowledgeid" value="5001"`, `name="knowledgeid" value="5002"`, 1), class: chaoxing.FailureInvalidTask},
		{name: "表单缺少令牌", page: strings.Replace(workPageHTML(), `id="workRelationId" name="workRelationId" value="11020928"`, `id="workRelationId" name="workRelationId" value=""`, 1), class: chaoxing.FailureCapabilityMissing},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newWorkFixture(t)
			if testCase.page != "" {
				fixture.pageHTML = testCase.page
			}
			fixture.getStatus = testCase.status
			client := fixture.client(t)
			_, err := client.ReadWork(context.Background(), testSession(), chaoxing.WorkReadRequest{Task: workTaskRef()})
			requireWorkFailure(t, err, testCase.class)
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.postCount != 0 {
				t.Fatalf("读取失败时仍发送提交: %d", fixture.postCount)
			}
		})
	}
}

func TestWorkSubmitResponseClassification(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		location   string
		body       string
		delay      time.Duration
		timeout    time.Duration
		class      chaoxing.FailureClass
		accepted   bool
		already    bool
		failureNil bool
	}{
		{name: "成功", body: `{"status":true,"msg":"success!"}`, accepted: true, failureNil: true},
		{name: "验证码", body: `{"status":false,"msg":"验证码错误"}`, class: chaoxing.FailureVerificationNeeded},
		{name: "身份失效", status: http.StatusUnauthorized, class: chaoxing.FailureIdentityInvalid},
		{name: "403", status: http.StatusForbidden, class: chaoxing.FailureForbidden},
		{name: "429", status: http.StatusTooManyRequests, class: chaoxing.FailureRateLimited},
		{name: "风险码 403", body: `{"status":false,"code":403,"msg":""}`, class: chaoxing.FailureForbidden},
		{name: "风险码 429", body: `{"status":false,"code":429,"msg":""}`, class: chaoxing.FailureRateLimited},
		{name: "验证字段", body: `{"status":false,"needCaptcha":true,"msg":""}`, class: chaoxing.FailureVerificationNeeded},
		{name: "未知 JSON", body: `{"status":false,"msg":"答案校验失败"}`, class: chaoxing.FailurePermanent},
		{name: "已提交", body: `{"status":false,"msg":"该作业已提交"}`, already: true, failureNil: true},
		{name: "未知响应", body: `<html><body>unknown</body></html>`, class: chaoxing.FailureSubmissionUnknown},
		{name: "未知状态", status: http.StatusInternalServerError, class: chaoxing.FailureSubmissionUnknown},
		{name: "登录重定向", status: http.StatusFound, location: "/passport2/login", class: chaoxing.FailureSubmissionUnknown},
		{name: "未知重定向", status: http.StatusFound, location: "/moved", class: chaoxing.FailureSubmissionUnknown},
		{name: "空响应", body: ``, class: chaoxing.FailureSubmissionUnknown},
		{name: "缺少状态", body: `{"msg":"success"}`, class: chaoxing.FailureSubmissionUnknown},
		{name: "响应丢失", body: `{"status":true,"msg":"success!"}`, delay: 300 * time.Millisecond,
			timeout: 100 * time.Millisecond, class: chaoxing.FailureSubmissionUnknown},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newWorkFixture(t)
			if testCase.timeout > 0 {
				fixture.clientTimeout = testCase.timeout
			}
			client := fixture.client(t)
			session := testSession()
			readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
			if err != nil {
				t.Fatal(err)
			}
			fixture.mu.Lock()
			fixture.submitStatus = testCase.status
			fixture.submitLocation = testCase.location
			fixture.submitBody = testCase.body
			fixture.submitDelay = testCase.delay
			fixture.mu.Unlock()
			subRes, err := client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
				Task:        workTaskRef(),
				Fingerprint: readRes.Sheet.Fingerprint,
				Answers:     workAnswers(),
			})
			if testCase.failureNil {
				if err != nil {
					t.Fatalf("提交不应失败: %v", err)
				}
				if subRes.Submission.Accepted != testCase.accepted || subRes.Submission.AlreadySubmitted != testCase.already {
					t.Fatalf("提交结果错误: %+v", subRes.Submission)
				}
			} else {
				requireWorkFailure(t, err, testCase.class)
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.postCount != 1 {
				t.Fatalf("最终提交次数为 %d，期望 1", fixture.postCount)
			}
		})
	}
}

func TestWorkImageLimits(t *testing.T) {
	fixture := newWorkFixture(t)
	fixture.pageHTML = strings.Replace(fixture.pageHTML, "/img/1.png", "/img/large.png", 1)
	client := fixture.client(t)
	_, err := client.ReadWork(context.Background(), testSession(), chaoxing.WorkReadRequest{Task: workTaskRef()})
	requireWorkFailure(t, err, chaoxing.FailureCapabilityMissing)

	fixture2 := newWorkFixture(t)
	fixture2.pageHTML = strings.Replace(fixture2.pageHTML, "/img/1.png", "https://evil.example/x.png", 1)
	client2 := fixture2.client(t)
	_, err = client2.ReadWork(context.Background(), testSession(), chaoxing.WorkReadRequest{Task: workTaskRef()})
	requireWorkFailure(t, err, chaoxing.FailureCapabilityMissing)
}

func TestWorkImageContentFingerprint(t *testing.T) {
	fixture := newWorkFixture(t)
	client := fixture.client(t)
	session := testSession()
	readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	fixture.image1 = workTestPNG(t, 4, 4)
	fixture.mu.Unlock()
	_, err = client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: readRes.Sheet.Fingerprint,
		Answers:     workAnswers(),
	})
	requireWorkFailure(t, err, chaoxing.FailurePermanent)
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.postCount != 0 {
		t.Fatalf("图片内容变化后仍发送提交: %d", fixture.postCount)
	}
}

func TestWorkSignedImageURLKeepsFingerprint(t *testing.T) {
	fixture := newWorkFixture(t)
	fixture.pageHTML = strings.ReplaceAll(fixture.pageHTML, "/img/1.png", "/img/1.png?token=__CSRF__")
	client := fixture.client(t)
	session := testSession()
	first, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	second, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	if first.Sheet.Fingerprint != second.Sheet.Fingerprint {
		t.Fatalf("短期图片地址变化改变了内容指纹: %s != %s", first.Sheet.Fingerprint, second.Sheet.Fingerprint)
	}
}

// workSingleChoiceHTML 组合一个最小可作答页面，答案控件可按需标记为 disabled。
func workSingleChoiceHTML(inputSuffix, tail string) string {
	return `<html><head><title>章节测验</title></head><body>
<form id="form1" action="/mooc-ans/work/addStudentWorkNew" method="post">
<input type="hidden" name="courseId" value="` + workCourseID + `">
<input type="hidden" name="classId" value="` + workClassID + `">
<input type="hidden" name="api" value="1">
<input type="hidden" name="workAnswerId" value="` + workAnswerID + `">
<input type="hidden" name="totalQuestionNum" value="` + workPaperHash + `">
<input type="hidden" name="fullScore" value="100.0">
<input type="hidden" name="knowledgeid" value="` + workChapterID + `">
<input type="hidden" name="oldWorkId" value="` + workJobSuffix + `">
<input type="hidden" name="jobid" value="` + workJobID + `">
<input type="hidden" name="workRelationId" value="` + workRelationID + `">
<input type="hidden" name="enc_work" value="` + workSubmitToken + `">
<input type="hidden" name="userId" value="7001">
<input type="hidden" name="pyFlag" value="1">
<div class="questionLi singleQuesId" data="110001" id="question110001">
  <div class="TiMu" data="0">
    <div class="Zy_TItle"><div class="clearfix"><span class="newZy_TItle">[单选题]</span>单选题题干</div></div>
    <ul class="stem_answer clearfix">
      <li class="clearfix"><input type="radio" name="answer110001" value="A"` + inputSuffix + `><a class="fl after">甲</a></li>
      <li class="clearfix"><input type="radio" name="answer110001" value="B"` + inputSuffix + `><a class="fl after">乙</a></li>
    </ul>
  </div>
</div>
</form>` + tail + `</body></html>`
}

// 结果页仍保留完整表单，答案控件带布尔 disabled 属性；不能按可作答页面重复提交。
func TestWorkDisabledAnswerControlsAreAlreadySubmitted(t *testing.T) {
	markers := `<div>本次成绩 100 分</div><div>我的答案 A</div><div>正确答案 A</div>`
	fixture := newWorkFixture(t)
	fixture.pageHTML = workSingleChoiceHTML("", markers)
	client := fixture.client(t)
	session := testSession()
	answerable, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	if answerable.Sheet.Submitted || len(answerable.Sheet.Questions) != 1 {
		t.Fatalf("可作答页面被误判: %+v", answerable.Sheet)
	}

	disabled := newWorkFixture(t)
	disabled.pageHTML = workSingleChoiceHTML(` disabled`, markers)
	disabledClient := disabled.client(t)
	readRes, err := disabledClient.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	sheet := readRes.Sheet
	if !sheet.Submitted || len(sheet.Questions) != 0 {
		t.Fatalf("disabled 结果页被当作可作答: %+v", sheet)
	}
	subRes, err := disabledClient.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: sheet.Fingerprint,
		Answers:     []chaoxing.WorkAnswer{{QuestionID: "110001", Values: []string{"A"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !subRes.Submission.AlreadySubmitted || subRes.Submission.Accepted {
		t.Fatalf("disabled 结果页提交结果错误: %+v", subRes.Submission)
	}
	disabled.mu.Lock()
	defer disabled.mu.Unlock()
	if disabled.postCount != 0 {
		t.Fatalf("disabled 结果页仍发送最终提交: %d", disabled.postCount)
	}
}

// 已提交结果页即使表单令牌完整也不存在可编辑控件，必须停止作答而不是猜测重交。
func TestWorkDisabledControlsWithoutResultMarkersStop(t *testing.T) {
	fixture := newWorkFixture(t)
	fixture.pageHTML = workSingleChoiceHTML(` disabled readonly`, `<div>作业说明</div>`)
	_, err := fixture.client(t).ReadWork(context.Background(), testSession(), chaoxing.WorkReadRequest{Task: workTaskRef()})
	requireWorkFailure(t, err, chaoxing.FailureCapabilityMissing)
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.postCount != 0 {
		t.Fatalf("不可作答页面仍发送提交: %d", fixture.postCount)
	}
}

// 没有题目文字时，页面上的验证控件仍必须按平台验证停止。
func TestWorkVerificationControlWithoutQuestionText(t *testing.T) {
	fixture := newWorkFixture(t)
	fixture.pageHTML = `<html><body><div id="captchaContainer"><input name="verifyCode" type="text"></div>
	<p>请按提示完成校验后继续。</p></body></html>`
	_, err := fixture.client(t).ReadWork(context.Background(), testSession(), chaoxing.WorkReadRequest{Task: workTaskRef()})
	requireWorkFailure(t, err, chaoxing.FailureVerificationNeeded)
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.postCount != 0 {
		t.Fatalf("验证页面仍发送提交: %d", fixture.postCount)
	}
}

// 平台富文本空位的真实字段名是 answerEditor{id}{n}，提交必须写入页面已有字段。
func TestWorkCompletionUsesPageBlankFields(t *testing.T) {
	fixture := newWorkFixture(t)
	fixture.pageHTML = strings.ReplaceAll(fixture.pageHTML,
		`<div class="Answer"><input type="text" name="answer1100041" value=""></div>`,
		`<div class="Answer"><textarea id="answerEditor1100041" name="answerEditor1100041"></textarea></div>`)
	fixture.pageHTML = strings.ReplaceAll(fixture.pageHTML,
		`<div class="Answer"><input type="text" name="answer1100042" value=""></div>`,
		`<div class="Answer"><textarea id="answerEditor1100042" name="answerEditor1100042"></textarea></div>`)
	fixture.pageHTML = strings.Replace(fixture.pageHTML,
		`<input type="hidden" name="tiankongsize110004" value="2">`, ``, 1)
	client := fixture.client(t)
	session := testSession()
	readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	if readRes.Sheet.Questions[3].Blanks != 2 {
		t.Fatalf("富文本空位数量错误: %+v", readRes.Sheet.Questions[3])
	}
	subRes, err := client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: readRes.Sheet.Fingerprint,
		Answers:     workAnswers(),
	})
	if err != nil || !subRes.Submission.Accepted {
		t.Fatalf("提交结果错误: %+v %v", subRes, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	form := fixture.lastForm
	if form.Get("answerEditor1100041") != "第一空" || form.Get("answerEditor1100042") != "第二空" {
		t.Fatalf("富文本空位未写入页面字段: %v", form)
	}
	for _, invented := range []string{"answer1100041", "answer1100042", "tiankongsize110004"} {
		if _, exists := form[invented]; exists {
			t.Fatalf("提交包含页面没有的字段 %s: %v", invented, form)
		}
	}
}

// 章节测验所在卡片按任务记录页码读取，不能用固定的 num=0 掩盖同章后续卡片。
func TestWorkReadsTaskCardIndex(t *testing.T) {
	fixture := newWorkFixture(t)
	client := fixture.client(t)
	session := testSession()
	task := workTaskRef()
	task.CardIndex = 2
	if _, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: task}); err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	got := fixture.cardNum
	fixture.mu.Unlock()
	if got != "2" {
		t.Fatalf("测验卡片页码错误: %q", got)
	}

	defaultFixture := newWorkFixture(t)
	if _, err := defaultFixture.client(t).ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()}); err != nil {
		t.Fatal(err)
	}
	defaultFixture.mu.Lock()
	defer defaultFixture.mu.Unlock()
	if defaultFixture.cardNum != "0" {
		t.Fatalf("默认卡片页码错误: %q", defaultFixture.cardNum)
	}
}

// 无效卡片页码在读取卡片前停止。
func TestWorkRejectsInvalidCardIndex(t *testing.T) {
	fixture := newWorkFixture(t)
	task := workTaskRef()
	task.CardIndex = -1
	_, err := fixture.client(t).ReadWork(context.Background(), testSession(), chaoxing.WorkReadRequest{Task: task})
	requireWorkFailure(t, err, chaoxing.FailureInvalidTask)
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.cardGetCount != 0 {
		t.Fatalf("无效页码仍读取卡片: %d", fixture.cardGetCount)
	}
}

// 多个空位共用未编号字段名时按页面顺序重复提交同一字段，不编号不存在的字段。
func TestWorkCompletionRepeatedBlankFieldSubmitsBothValues(t *testing.T) {
	fixture := newWorkFixture(t)
	fixture.pageHTML = strings.ReplaceAll(fixture.pageHTML,
		`<div class="Answer"><input type="text" name="answer1100041" value=""></div>`,
		`<div class="Answer"><input type="text" name="answer110004" class="blankInp2" value=""></div>`)
	fixture.pageHTML = strings.ReplaceAll(fixture.pageHTML,
		`<div class="Answer"><input type="text" name="answer1100042" value=""></div>`,
		`<div class="Answer"><input type="text" name="answer110004" class="blankInp2" value=""></div>`)
	client := fixture.client(t)
	session := testSession()
	readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	if readRes.Sheet.Questions[3].Blanks != 2 {
		t.Fatalf("重复字段空位数量错误: %+v", readRes.Sheet.Questions[3])
	}
	subRes, err := client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: readRes.Sheet.Fingerprint,
		Answers:     workAnswers(),
	})
	if err != nil || !subRes.Submission.Accepted {
		t.Fatalf("提交结果错误: %+v %v", subRes, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	values := fixture.lastForm["answer110004"]
	if len(values) != 2 || values[0] != "第一空" || values[1] != "第二空" {
		t.Fatalf("重复空位字段提交错误: %v", fixture.lastForm)
	}
	if _, exists := fixture.lastForm["answer1100041"]; exists {
		t.Fatalf("提交包含页面没有的编号字段: %v", fixture.lastForm)
	}
}

// 表单外的同名容器只属于页面辅助内容，不能进入本次试卷。
func TestWorkIgnoresQuestionContainersOutsideForm(t *testing.T) {
	decoy := `<div class="questionLi singleQuesId" data="110099"><div class="TiMu" data="0">
		<div class="Zy_TItle">题目导航摘要</div></div></div>`
	fixture := newWorkFixture(t)
	fixture.pageHTML = workSingleChoiceHTML("", decoy)
	readRes, err := fixture.client(t).ReadWork(context.Background(), testSession(), chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	if len(readRes.Sheet.Questions) != 1 || readRes.Sheet.Questions[0].ID != "110001" {
		t.Fatalf("表单外容器进入试卷: %+v", readRes.Sheet.Questions)
	}
}

// 页面上的暂存答案属于草稿，最终提交必须只包含本次答案。
func TestWorkSubmitDropsSavedDraftAnswers(t *testing.T) {
	fixture := newWorkFixture(t)
	fixture.pageHTML = strings.Replace(fixture.pageHTML, `<li class="clearfix"><input type="radio" name="answer110001" value="B">`,
		`<input type="hidden" name="answer110001" value="B"><li class="clearfix"><input type="radio" name="answer110001" value="B" checked>`, 1)
	client := fixture.client(t)
	session := testSession()
	readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: readRes.Sheet.Fingerprint,
		Answers:     workAnswers(),
	}); err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if values := fixture.lastForm["answer110001"]; len(values) != 1 || values[0] != "A" {
		t.Fatalf("暂存答案进入最终提交: %v", fixture.lastForm)
	}
}

// workPageWithQuestions 组合带完整提交令牌的表单，题目由调用方提供。
func workPageWithQuestions(questions string) string {
	return `<html><head><title>章节测验</title></head><body>
<form id="form1" action="/mooc-ans/work/addStudentWorkNew" method="post">
<input type="hidden" name="courseId" value="` + workCourseID + `">
<input type="hidden" name="classId" value="` + workClassID + `">
<input type="hidden" name="api" value="1">
<input type="hidden" name="workAnswerId" value="` + workAnswerID + `">
<input type="hidden" name="totalQuestionNum" value="` + workPaperHash + `">
<input type="hidden" name="fullScore" value="100.0">
<input type="hidden" name="knowledgeid" value="` + workChapterID + `">
<input type="hidden" name="oldWorkId" value="` + workJobSuffix + `">
<input type="hidden" name="jobid" value="` + workJobID + `">
<input type="hidden" name="workRelationId" value="` + workRelationID + `">
<input type="hidden" name="enc_work" value="` + workSubmitToken + `">
<input type="hidden" name="pyFlag" value="1">
` + questions + `
</form></body></html>`
}

// workSubjectiveQuestion 生成一个主观题容器，字段由调用方按页面真实结构给出。
func workSubjectiveQuestion(id, code, label, field string) string {
	return `<div class="questionLi singleQuesId" data="` + id + `" id="question` + id + `">
  <div class="TiMu" data="` + code + `">
    <div class="Zy_TItle"><div class="clearfix"><span class="newZy_TItle">` + label + `</span>主观题题干</div></div>
    ` + field + `
  </div>
</div>`
}

// 简答、名词解释、论述、计算按文字主观题处理，但题型码仍保留平台原值。
func TestWorkSubjectiveTypeCodesKeepPlatformAnswerType(t *testing.T) {
	fixture := newWorkFixture(t)
	fixture.pageHTML = workPageWithQuestions(
		workSubjectiveQuestion("100004", "4", "[简答题]", `<textarea name="answer100004"></textarea>`) +
			workSubjectiveQuestion("100005", "5", "[名词解释]", `<textarea id="answerEditor100005" name="answerEditor100005"></textarea>`) +
			workSubjectiveQuestion("100006", "6", "[论述题]", `<textarea name="answer100006"></textarea>`) +
			workSubjectiveQuestion("100007", "7", "[计算题]", `<textarea name="answer100007"></textarea>`))
	client := fixture.client(t)
	session := testSession()
	readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	sheet := readRes.Sheet
	if len(sheet.Questions) != 4 {
		t.Fatalf("主观题数量错误: %+v", sheet.Questions)
	}
	for _, question := range sheet.Questions {
		if question.Type != "shortanswer" {
			t.Fatalf("题型映射错误: %+v", question)
		}
		if len(question.Options) != 0 || question.Blanks != 0 {
			t.Fatalf("主观题结构错误: %+v", question)
		}
	}
	answers := []chaoxing.WorkAnswer{
		{QuestionID: "100004", Values: []string{"简答原文"}},
		{QuestionID: "100005", Values: []string{"名词解释原文"}},
		{QuestionID: "100006", Values: []string{"论述原文"}},
		{QuestionID: "100007", Values: []string{"计算过程"}},
	}
	subRes, err := client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: sheet.Fingerprint,
		Answers:     answers,
	})
	if err != nil || !subRes.Submission.Accepted {
		t.Fatalf("提交结果错误: %+v %v", subRes, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	form := fixture.lastForm
	for id, code := range map[string]string{"100004": "4", "100005": "5", "100006": "6", "100007": "7"} {
		if got := form.Get("answertype" + id); got != code {
			t.Fatalf("题型码 %s 未按平台原值提交: %q", id, got)
		}
	}
	if form.Get("answer100004") != "简答原文" || form.Get("answerEditor100005") != "名词解释原文" ||
		form.Get("answer100006") != "论述原文" || form.Get("answer100007") != "计算过程" {
		t.Fatalf("主观题答案未写入页面字段: %v", form)
	}
	if _, exists := form["answer100005"]; exists {
		t.Fatalf("提交伪造了页面没有的字段: %v", form)
	}
	if form.Get("answerwqbid") != "100004,100005,100006,100007," {
		t.Fatalf("answerwqbid 错误: %q", form.Get("answerwqbid"))
	}
}

// workSingleChoiceQuestionHTML 生成一个可作答的单选题，用于让页面整体保持可作答表单。
func workSingleChoiceQuestionHTML() string {
	return `<div class="questionLi singleQuesId" data="110001" id="question110001">
  <div class="TiMu" data="0">
    <div class="Zy_TItle"><div class="clearfix"><span class="newZy_TItle">[单选题]</span>单选题题干</div></div>
    <ul class="stem_answer clearfix">
      <li class="clearfix"><input type="radio" name="answer110001" value="A"><a class="fl after">甲</a></li>
      <li class="clearfix"><input type="radio" name="answer110001" value="B"><a class="fl after">乙</a></li>
    </ul>
  </div>
</div>`
}

// 主观题没有可写入文本字段、含上传结构或字段冲突时停止，不强行按文字题提交。
func TestWorkSubjectiveRequiresRealTextField(t *testing.T) {
	cases := []struct {
		name    string
		page    string
		keyword string
	}{
		{name: "没有字段", page: workPageWithQuestions(
			workSingleChoiceQuestionHTML() + workSubjectiveQuestion("100005", "5", "[名词解释]", "")), keyword: "文本字段"},
		{name: "必填上传", page: workPageWithQuestions(
			workSingleChoiceQuestionHTML() + workSubjectiveQuestion("100005", "5", "[名词解释]",
				`<input type="file" name="attachment" required><textarea name="answer100005"></textarea>`)), keyword: "上传"},
		{name: "只有上传", page: workPageWithQuestions(
			workSingleChoiceQuestionHTML() + workSubjectiveQuestion("100007", "7", "[计算题]",
				`<input type="file" name="attachment">`)), keyword: "文本字段"},
		{name: "禁用字段", page: workPageWithQuestions(
			workSingleChoiceQuestionHTML() + workSubjectiveQuestion("100006", "6", "[论述题]",
				`<textarea name="answer100006" disabled></textarea>`)), keyword: "不可写"},
		{name: "只读字段", page: workPageWithQuestions(
			workSingleChoiceQuestionHTML() + workSubjectiveQuestion("100007", "7", "[计算题]",
				`<textarea name="answer100007" readonly></textarea>`)), keyword: "不可写"},
		{name: "禁用 fieldset", page: workPageWithQuestions(
			workSingleChoiceQuestionHTML() + `<fieldset disabled>` +
				workSubjectiveQuestion("100004", "4", "[简答题]", `<textarea name="answer100004"></textarea>`) + `</fieldset>`),
			keyword: "不可写"},
		{name: "字段冲突", page: workPageWithQuestions(
			workSingleChoiceQuestionHTML() + workSubjectiveQuestion("100006", "6", "[论述题]",
				`<textarea name="answer100006"></textarea><textarea name="answerEditor100006"></textarea>`)), keyword: "字段"},
		{name: "标签不一致", page: workPageWithQuestions(
			workSingleChoiceQuestionHTML() + workSubjectiveQuestion("100005", "5", "[单选题]",
				`<textarea name="answer100005"></textarea>`)), keyword: "标签"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newWorkFixture(t)
			fixture.pageHTML = testCase.page
			_, err := fixture.client(t).ReadWork(context.Background(), testSession(), chaoxing.WorkReadRequest{Task: workTaskRef()})
			failure := requireWorkFailure(t, err, chaoxing.FailureCapabilityMissing)
			if failure.Message == "" || !strings.Contains(failure.Message, testCase.keyword) {
				t.Fatalf("失败原因不是结构判定: %v", err)
			}
			if strings.Contains(failure.Message, "暂不支持") {
				t.Fatalf("主观题仍被当作不支持的题型: %v", err)
			}
		})
	}
}

// 简答题的真实字段可能是富文本编辑器字段，提交只能写页面已有字段。
func TestWorkShortanswerUsesEditorField(t *testing.T) {
	fixture := newWorkFixture(t)
	fixture.pageHTML = workPageWithQuestions(
		workSubjectiveQuestion("110005", "4", "[简答题]", `<textarea id="answerEditor110005" name="answerEditor110005"></textarea>`))
	client := fixture.client(t)
	session := testSession()
	readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	subRes, err := client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: readRes.Sheet.Fingerprint,
		Answers:     []chaoxing.WorkAnswer{{QuestionID: "110005", Values: []string{"编辑器中立答案"}}},
	})
	if err != nil || !subRes.Submission.Accepted {
		t.Fatalf("提交结果错误: %+v %v", subRes, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.lastForm.Get("answerEditor110005") != "编辑器中立答案" {
		t.Fatalf("未写入编辑器字段: %v", fixture.lastForm)
	}
	if _, exists := fixture.lastForm["answer110005"]; exists {
		t.Fatalf("提交伪造了页面没有的字段: %v", fixture.lastForm)
	}
}

// 可选附件控件不阻止文字作答，必填上传与不可写字段才停止。
func TestWorkSubjectiveOptionalUploadAllowsTextAnswer(t *testing.T) {
	cases := []struct {
		name, code, label, field string
	}{
		{"简答", "4", "[简答题]", `<input type="file" name="attachment"><textarea name="answer100004"></textarea>`},
		{"名词解释", "5", "[名词解释]", `<input type="file" name="attachment"><textarea id="answerEditor100005" name="answerEditor100005"></textarea>`},
		{"论述", "6", "[论述题]", `<input type="file" name="attachment"><textarea name="answer100006"></textarea>`},
		{"计算", "7", "[计算题]", `<input type="file" name="attachment"><textarea name="answer100007"></textarea>`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			id := map[string]string{"4": "100004", "5": "100005", "6": "100006", "7": "100007"}[testCase.code]
			fixture := newWorkFixture(t)
			fixture.pageHTML = workPageWithQuestions(
				workSubjectiveQuestion(id, testCase.code, testCase.label, testCase.field))
			client := fixture.client(t)
			session := testSession()
			readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
			if err != nil {
				t.Fatal(err)
			}
			sheet := readRes.Sheet
			if len(sheet.Questions) != 1 || sheet.Questions[0].Type != "shortanswer" {
				t.Fatalf("可选附件主观题读取错误: %+v", sheet.Questions)
			}
			subRes, err := client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
				Task:        workTaskRef(),
				Fingerprint: sheet.Fingerprint,
				Answers:     []chaoxing.WorkAnswer{{QuestionID: id, Values: []string{"文字答案"}}},
			})
			if err != nil || !subRes.Submission.Accepted {
				t.Fatalf("提交结果错误: %+v %v", subRes, err)
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			field := "answer" + id
			if testCase.code == "5" {
				field = "answerEditor" + id
			}
			if fixture.lastForm.Get(field) != "文字答案" {
				t.Fatalf("文字答案未写入真实字段: %v", fixture.lastForm)
			}
			if _, exists := fixture.lastForm["attachment"]; exists {
				t.Fatalf("提交包含附件控件: %v", fixture.lastForm)
			}
			if got := fixture.lastForm.Get("answertype" + id); got != testCase.code {
				t.Fatalf("题型码未保留平台原值: %q", got)
			}
		})
	}
}

// 平台在读取试卷时轮换 Cookie：同一次读取的图片与最终提交都必须带新 Cookie。
func TestWorkSessionCookieSurvivesReadAndSubmit(t *testing.T) {
	cases := []struct {
		name string
		page func() string
	}{
		{name: "含图片", page: func() string { return workPageHTML() }},
		{name: "无图片直接提交", page: func() string {
			page := strings.ReplaceAll(workPageHTML(), `<img src="/img/1.png">`, "")
			return strings.ReplaceAll(page, `<img src="/img/2.png">`, "")
		}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newWorkFixture(t)
			fixture.pageHTML = testCase.page()
			client := fixture.client(t)
			session := testSession()
			readRes, err := client.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
			if err != nil {
				t.Fatal(err)
			}
			if len(readRes.Sheet.Questions) != 5 || readRes.Sheet.Fingerprint == "" {
				t.Fatalf("试卷读取错误: %+v", readRes.Sheet)
			}
			subRes, err := client.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
				Task:        workTaskRef(),
				Fingerprint: readRes.Sheet.Fingerprint,
				Answers:     workAnswers(),
			})
			if err != nil || !subRes.Submission.Accepted {
				t.Fatalf("提交结果错误: %+v %v", subRes, err)
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.rejectedImage != 0 || fixture.rejectedSubmit != 0 {
				t.Fatalf("请求缺少轮换后的 Cookie: image=%d submit=%d", fixture.rejectedImage, fixture.rejectedSubmit)
			}
			if fixture.postCount != 1 || fixture.submitCookie == "" || fixture.submitCookie != fixture.quizCookie {
				t.Fatalf("最终提交未携带本次读取的 Cookie: submit=%q current=%q", fixture.submitCookie, fixture.quizCookie)
			}
		})
	}
}

// 显式 SessionScope 与无状态 UpdatedSession 接力（含两阶段提交）均可跨调用保持轮换 Cookie；
// 不传递新会话且不使用共享作用域时两次调用相互隔离。
func TestWorkSessionScopeAndStatelessUpdatedSessionHandoff(t *testing.T) {
	session := testSession()

	// 1. 隔离调用不传递 UpdatedSession：按预期被拒绝。
	isolated := newWorkFixture(t)
	isolated.requireScope = true
	isolatedClient := isolated.client(t)
	readRes, err := isolatedClient.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := isolatedClient.SubmitWork(context.Background(), session, chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: readRes.Sheet.Fingerprint,
		Answers:     workAnswers(),
	}); err == nil {
		t.Fatal("没有共享作用域且未传递 UpdatedSession 时提交不应成功")
	}
	isolated.mu.Lock()
	isolatedRejected := isolated.rejectedScope
	isolatedPostCount := isolated.postCount
	isolated.mu.Unlock()
	if isolatedRejected != 1 || isolatedPostCount != 1 {
		t.Fatalf("隔离调用未按预期拒绝: scope=%d post=%d", isolatedRejected, isolatedPostCount)
	}

	// 2. 显式 SessionScope：同一作用域内自动维持 Cookie 连续性。
	scoped := newWorkFixture(t)
	scoped.requireScope = true
	scopedClient := scoped.client(t)
	scope, err := scopedClient.NewSessionScope(session)
	if err != nil {
		t.Fatal(err)
	}
	defer scope.Close()
	scopedRead, err := scope.ReadWork(context.Background(), chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	scopedSub, err := scope.SubmitWork(context.Background(), chaoxing.WorkSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: scopedRead.Sheet.Fingerprint,
		Answers:     workAnswers(),
	})
	if err != nil || !scopedSub.Submission.Accepted {
		t.Fatalf("共享作用域提交结果错误: %+v %v", scopedSub, err)
	}
	scoped.mu.Lock()
	if scoped.rejectedScope != 0 || scoped.rejectedSubmit != 0 || scoped.postCount != 1 || scoped.scopeIssued != 1 || scoped.submitCookie != scoped.quizCookie {
		scoped.mu.Unlock()
		t.Fatalf("共享作用域 Cookie 状态异常: scope=%d submit=%d post=%d issued=%d (%q != %q)",
			scoped.rejectedScope, scoped.rejectedSubmit, scoped.postCount, scoped.scopeIssued, scoped.submitCookie, scoped.quizCookie)
	}
	scoped.mu.Unlock()

	// 3. 无状态 UpdatedSession + 两阶段 PrepareWorkSubmission -> CommitWorkSubmission 接力。
	stateless := newWorkFixture(t)
	stateless.requireScope = true
	statelessClient := stateless.client(t)
	r1, err := statelessClient.ReadWork(context.Background(), session, chaoxing.WorkReadRequest{Task: workTaskRef()})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := statelessClient.PrepareWorkSubmission(context.Background(), r1.UpdatedSession, chaoxing.WorkPrepareSubmitRequest{
		Task:        workTaskRef(),
		Fingerprint: r1.Sheet.Fingerprint,
		Answers:     workAnswers(),
	})
	if err != nil || plan.AlreadySubmitted {
		t.Fatalf("两阶段 PrepareWorkSubmission 失败: %+v %v", plan, err)
	}
	commitRes, err := statelessClient.CommitWorkSubmission(context.Background(), plan.UpdatedSession, chaoxing.WorkCommitSubmitRequest{
		Plan: plan,
	})
	if err != nil || !commitRes.Submission.Accepted {
		t.Fatalf("两阶段 CommitWorkSubmission 失败: %+v %v", commitRes, err)
	}
	stateless.mu.Lock()
	defer stateless.mu.Unlock()
	if stateless.rejectedScope != 0 || stateless.rejectedSubmit != 0 || stateless.postCount != 1 {
		t.Fatalf("无状态两阶段接力被拒绝: scope=%d submit=%d post=%d",
			stateless.rejectedScope, stateless.rejectedSubmit, stateless.postCount)
	}
}
