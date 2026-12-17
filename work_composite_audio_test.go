package chaoxing

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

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
			submittedForm = cloneWorkValues(r.PostForm)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"status":true,"msg":"success!"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	opts := Options{
		ReadOnlyEnabled: true,
		Endpoints: Endpoints{
			CourseList: srv.URL + "/courselist",
			Catalog:    srv.URL + "/catalog",
			Cards:      srv.URL + "/cards",
			Work:       srv.URL + "/work",
			WorkSubmit: srv.URL + "/submit",
		},
	}
	opts.AllowedHosts = []string{"127.0.0.1"}
	opts.allowPrivateNetworks = true
	opts.MinRequestInterval = 50 * time.Millisecond
	opts.Timeout = 3 * time.Second
	opts.newClient = func(jar http.CookieJar) *http.Client {
		return &http.Client{Jar: jar, Transport: srv.Client().Transport, Timeout: 3 * time.Second}
	}
	platform, err := NewPlatform(opts)
	if err != nil {
		t.Fatalf("创建平台实例失败: %v", err)
	}

	sessionBytes := encodeTestSession(t)
	ref := PlatformTaskRef{
		Course:            PlatformCourseRef{ExternalCourseID: workCourseID, ExternalClassID: workClassID, CPI: workCPI},
		ChapterExternalID: workChapterID,
		CardIndex:         0,
		ObjectID:          workObjectID,
		TaskPointID:       workJobID,
	}

	sheet, err := platform.ReadWork(context.Background(), sessionBytes, ref)
	if err != nil {
		t.Fatalf("读取复合听力与阅读试卷失败: %v", err)
	}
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

	answers := []WorkAnswer{
		{QuestionID: "404764380child-uuid-1", Values: []string{"B"}},
		{QuestionID: "404764380child-uuid-2", Values: []string{"C"}},
		{QuestionID: "404764360child-uuid-3", Values: []string{"minor"}},
		{QuestionID: "404764360child-uuid-4", Values: []string{"false"}},
	}
	sub, err := platform.SubmitWork(context.Background(), sessionBytes, ref, sheet.Fingerprint, answers, nil)
	if err != nil || !sub.Accepted {
		t.Fatalf("提交复合试卷失败: sub=%+v err=%v", sub, err)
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
