package tests

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
	"github.com/onprs/ByebyeOCS-Chaoxing/chaoxingtest"
)

const (
	workCourseID    = "101"
	workClassID     = "202"
	workCPI         = "303"
	workChapterID   = "5001"
	workJobSuffix   = "62df20e345ff464d9bbe4ea021025cc5"
	workJobID       = "work-" + workJobSuffix
	workObjectID    = workJobID
	workAnswerID    = "90001"
	workPaperHash   = "cd8c29480d9c16f5a675e8c2c459245c"
	workRelationID  = "11020928"
	workSubmitToken = "5219a574b7571639ea6b9770bbc23da2"
	maxWorkImageRaw = 2 << 20
)

var catalogTestRef = chaoxing.PlatformCourseRef{
	ExternalCourseID: "101",
	ExternalClassID:  "202",
	CPI:              "303",
}

func testSession() chaoxing.Session {
	return chaoxing.Session{
		Cookies:   []chaoxing.Cookie{{Name: "UID", Value: "opaque", Domain: "127.0.0.1", Path: "/", Secure: true}},
		UserAgent: "test-agent", Authorized: true,
	}
}

func encodeTestSession(tb testing.TB) []byte {
	tb.Helper()
	return chaoxingtest.EncodeSession(tb, testSession())
}

func tlsClientFactory(server *httptest.Server, timeout time.Duration) chaoxingtest.ClientFactory {
	return func(jar http.CookieJar) *http.Client {
		return &http.Client{
			Jar:       jar,
			Transport: server.Client().Transport,
			Timeout:   timeout,
		}
	}
}

func testPlatformServer(t *testing.T) *httptest.Server {
	t.Helper()
	cards := `var mArg = {"attachments":[
		{"objectId":"v1","jobid":"9001","type":"video","isPassed":false,"attDuration":100,"playTime":5000},
		{"objectId":"v2","jobid":"","type":"video","isPassed":false,"attDuration":60},
		{"objectId":"d1","jobid":"","type":"document","isPassed":true},
		{"jobid":"9003","type":"video"}
	]};`
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/courselist":
			if r.Method != http.MethodPost {
				t.Errorf("课程列表应使用 POST")
			}
			if err := r.ParseForm(); err != nil || r.Form.Get("courseType") != "1" {
				t.Errorf("课程列表表单错误")
			}
			io.WriteString(w, `<a href="https://mooc1.chaoxing.com/visit/stucoursemiddle?courseid=101&clazzid=202&cpi=303">x</a>
				<span class="course-name-x" title="测试课程"></span>`)
		case "/catalog":
			io.WriteString(w, `<script>toOld('101','5001','202')</script>
				<div id="cur5001" class="catalog_points_yi">1</div>`)
		case "/cards":
			if r.URL.Query().Get("knowledgeid") != "5001" {
				t.Errorf("任务卡片章节参数错误")
			}
			io.WriteString(w, cards)
		default:
			http.NotFound(w, r)
		}
	}))
}

func testPlatform(tb testing.TB, server *httptest.Server) *chaoxing.Platform {
	tb.Helper()
	return testPlatformWithStudy(tb, server, "")
}

func testPlatformWithStudy(tb testing.TB, server *httptest.Server, studyURL string) *chaoxing.Platform {
	tb.Helper()
	options := chaoxing.Options{
		ReadOnlyEnabled: true,
		RequestInterval: 50 * time.Millisecond,
		Endpoints: chaoxing.Endpoints{
			CourseList: server.URL + "/courselist",
			Catalog:    server.URL + "/catalog",
			Cards:      server.URL + "/cards",
			Study:      studyURL,
		},
	}
	options.AllowedHosts = []string{"127.0.0.1"}
	platform, err := chaoxingtest.NewPlatform(tb, options, tlsClientFactory(server, 0))
	if err != nil {
		tb.Fatal(err)
	}
	return platform
}

type workFixture struct {
	t              *testing.T
	server         *httptest.Server
	mu             sync.Mutex
	pageHTML       string
	getStatus      int
	submitStatus   int
	submitLocation string
	submitBody     string
	submitDelay    time.Duration
	clientTimeout  time.Duration
	postCount      int
	workGetCount   int
	cardGetCount   int
	cardNum        string
	quizCookie     string
	submitCookie   string
	rejectedSubmit int
	rejectedImage  int
	requireScope   bool
	scopeCookie    string
	scopeIssued    int
	rejectedScope  int
	imageGetCount  int
	lastForm       url.Values
	image1         []byte
	image2         []byte
}

func newWorkFixture(t *testing.T) *workFixture {
	t.Helper()
	fixture := &workFixture{
		t:             t,
		pageHTML:      workPageHTML(),
		submitBody:    `{"status":true,"msg":"success!"}`,
		clientTimeout: 2 * time.Second,
	}
	fixture.image1 = workTestPNG(t, 2, 2)
	fixture.image2 = workTestPNG(t, 3, 2)
	fixture.server = httptest.NewTLSServer(http.HandlerFunc(fixture.handle))
	t.Cleanup(fixture.server.Close)
	return fixture
}

func cloneFormValues(values url.Values) url.Values {
	if values == nil {
		return nil
	}
	copied := make(url.Values, len(values))
	for key, items := range values {
		copied[key] = append([]string(nil), items...)
	}
	return copied
}

func (f *workFixture) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/cards":
		f.mu.Lock()
		f.cardGetCount++
		f.cardNum = r.URL.Query().Get("num")
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `var mArg = {"attachments":[
			{"jobid":"`+workJobID+`","type":"workid","isPassed":false,"enc":"cardenc","property":{"workid":"ca62b882b279427b9d24876daba4e2ba","name":"章节测验"}}
		],"defaults":{"ktoken":"ktoken1","knowledgeid":"`+workChapterID+`","cpi":"`+workCPI+`"}};`)
	case "/work":
		f.mu.Lock()
		f.workGetCount++
		status := f.getStatus
		csrf := f.workGetCount
		f.quizCookie = strconv.Itoa(csrf)
		cookie := f.quizCookie
		scope := ""
		if f.requireScope && f.scopeCookie == "" {
			// 会话 Cookie 只在第一次读取时下发，之后不再重发：只有共享 Cookie 容器才能带到提交。
			f.scopeCookie = "scope-" + strconv.Itoa(f.workGetCount)
			f.scopeIssued = f.workGetCount
			scope = f.scopeCookie
		}
		page := strings.ReplaceAll(f.pageHTML, "__CSRF__", strconv.Itoa(csrf))
		f.mu.Unlock()
		// 平台在读取试卷时轮换会话 Cookie，后续图片与最终提交都必须携带新值。
		http.SetCookie(w, &http.Cookie{Name: "quiz", Value: cookie, Path: "/"})
		if scope != "" {
			http.SetCookie(w, &http.Cookie{Name: "scope", Value: scope, Path: "/"})
		}
		if status != 0 {
			http.Error(w, "platform error", status)
			return
		}
		if r.URL.Query().Get("workId") != workJobSuffix || r.URL.Query().Get("jobid") != workJobID ||
			r.URL.Query().Get("knowledgeid") != workChapterID || r.URL.Query().Get("ktoken") != "ktoken1" ||
			r.URL.Query().Get("cpi") != workCPI || r.URL.Query().Get("clazzId") != workClassID ||
			r.URL.Query().Get("courseid") != workCourseID || r.URL.Query().Get("enc") != "cardenc" {
			f.t.Errorf("测验读取参数错误: %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, page)
	case "/submit":
		if err := r.ParseForm(); err != nil {
			f.t.Errorf("提交表单无法解析: %v", err)
		}
		cookie, _ := r.Cookie("quiz")
		f.mu.Lock()
		f.postCount++
		f.lastForm = cloneFormValues(r.PostForm)
		status := f.submitStatus
		body := f.submitBody
		delay := f.submitDelay
		location := f.submitLocation
		f.submitCookie = ""
		if cookie != nil {
			f.submitCookie = cookie.Value
		}
		rejected := f.submitCookie != f.quizCookie
		current := f.quizCookie
		if rejected {
			f.rejectedSubmit++
		}
		scopeCookie, _ := r.Cookie("scope")
		if f.requireScope && (scopeCookie == nil || scopeCookie.Value != f.scopeCookie) {
			f.rejectedScope++
			rejected = true
		}
		f.mu.Unlock()
		if rejected {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, "missing rotated cookie "+current)
			return
		}
		if delay > 0 {
			time.Sleep(delay)
		}
		if status != 0 {
			if location != "" {
				w.Header().Set("Location", location)
			}
			w.WriteHeader(status)
			io.WriteString(w, "submit error")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	case "/img/1.png", "/img/2.png", "/img/large.png":
		cookie, _ := r.Cookie("quiz")
		f.mu.Lock()
		if cookie == nil || cookie.Value != f.quizCookie {
			f.rejectedImage++
			f.mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, "missing rotated cookie")
			return
		}
		f.imageGetCount++
		var img []byte
		switch r.URL.Path {
		case "/img/1.png":
			img = f.image1
		case "/img/2.png":
			img = f.image2
		default:
			img = bytes.Repeat([]byte{0x89}, maxWorkImageRaw+1)
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "image/png")
		w.Write(img)
	default:
		http.NotFound(w, r)
	}
}

func (f *workFixture) platform(t *testing.T) *chaoxing.Platform {
	t.Helper()
	options := chaoxing.Options{
		ReadOnlyEnabled: true,
		RequestInterval: 50 * time.Millisecond,
		Endpoints: chaoxing.Endpoints{
			CourseList: f.server.URL + "/courselist",
			Catalog:    f.server.URL + "/catalog",
			Cards:      f.server.URL + "/cards",
			Work:       f.server.URL + "/work",
			WorkSubmit: f.server.URL + "/submit",
		},
	}
	options.AllowedHosts = []string{"127.0.0.1"}
	options.Timeout = 2 * time.Second
	platform, err := chaoxingtest.NewPlatform(t, options, tlsClientFactory(f.server, f.clientTimeout))
	if err != nil {
		t.Fatal(err)
	}
	return platform
}

func workTestPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func workPageHTML() string {
	return `<html><head><title>章节测验</title></head><body>
<h1>章节测验</h1>
<form id="form1" action="/mooc-ans/work/addStudentWorkNew" method="post">
<input type="hidden" name="courseId" value="` + workCourseID + `">
<input type="hidden" name="classId" value="` + workClassID + `">
<input type="hidden" name="api" value="1">
<input type="hidden" id="workAnswerId" name="workAnswerId" value="` + workAnswerID + `">
<input type="hidden" id="totalQuestionNum" name="totalQuestionNum" value="` + workPaperHash + `">
<input type="hidden" id="fullScore" name="fullScore" value="100.0">
<input type="hidden" name="knowledgeid" value="` + workChapterID + `">
<input type="hidden" name="oldSchoolId" value="">
<input type="hidden" id="oldWorkId" name="oldWorkId" value="` + workJobSuffix + `">
<input type="hidden" name="jobid" value="` + workJobID + `">
<input type="hidden" id="workRelationId" name="workRelationId" value="` + workRelationID + `">
<input type="hidden" name="enc" value="">
<input type="hidden" id="enc_work" name="enc_work" value="` + workSubmitToken + `">
<input type="hidden" name="userId" value="7001">
<input type="hidden" name="pyFlag" value="1">
<input type="hidden" name="rd" value="__CSRF__">
<input type="hidden" name="_edt" value="__CSRF__">
<input type="hidden" name="tiankongsize110004" value="2">

<div class="questionLi singleQuesId" data="110001" id="question110001">
  <div class="TiMu" data="0">
    <input type="hidden" name="answertype110001" value="0">
    <div class="Zy_TItle"><div class="clearfix"><i class="fl">1</i><div class="fl"><span class="newZy_TItle">[单选题]</span>单选题题干<img src="/img/1.png"></div></div></div>
    <ul class="stem_answer clearfix">
      <li class="clearfix"><input type="radio" name="answer110001" value="A"><span class="num_option" data="A">A</span><a class="fl after">甲</a></li>
      <li class="clearfix"><input type="radio" name="answer110001" value="B"><span class="num_option" data="B">B</span><div class="answer_p">乙</div></li>
    </ul>
  </div>
</div>

<div class="questionLi singleQuesId" data="110002" id="question110002">
  <div class="TiMu" data="1">
    <div class="Zy_TItle"><div class="clearfix"><i class="fl">2</i><div class="fl"><span class="newZy_TItle">[多选题]</span>多选题题干</div></div></div>
    <div class="stem_answer">
      <div class="answerBg"><span class="num_option_dx" data="A">A</span><div class="answer_p">甲</div></div>
      <div class="answerBg"><span class="num_option_dx" data="B">B</span><div class="answer_p">乙</div></div>
      <div class="answerBg"><span class="num_option_dx" data="C">C</span><div class="answer_p">丙<img src="/img/2.png"></div></div>
    </div>
  </div>
</div>

<div class="questionLi singleQuesId" data="110003" id="question110003">
  <div class="TiMu" data="3">
    <div class="Zy_TItle"><div class="clearfix"><i class="fl">3</i><div class="fl"><span class="newZy_TItle">[判断题]</span>判断题题干</div></div></div>
    <ul class="stem_answer clearfix">
      <li class="clearfix"><input type="radio" name="answer110003" value="true"><span class="after">正确</span></li>
      <li class="clearfix"><input type="radio" name="answer110003" value="false"><span class="after">错误</span></li>
    </ul>
  </div>
</div>

<div class="questionLi singleQuesId" data="110004" id="question110004">
  <div class="TiMu" data="2">
    <div class="Zy_TItle"><div class="clearfix"><i class="fl">4</i><div class="fl"><span class="newZy_TItle">[填空题]</span>填空题题干</div></div></div>
    <div class="stem_answer">
      <div class="Answer"><input type="text" name="answer1100041" value=""></div>
      <div class="Answer"><input type="text" name="answer1100042" value=""></div>
    </div>
  </div>
</div>

<div class="questionLi singleQuesId" data="110005" id="question110005">
  <div class="TiMu" data="4">
    <div class="Zy_TItle"><div class="clearfix"><i class="fl">5</i><div class="fl"><span class="newZy_TItle">[简答题]</span>简答题题干</div></div></div>
    <textarea name="answer110005"></textarea>
  </div>
</div>
</form>
</body></html>`
}

func workTaskRef() chaoxing.PlatformTaskRef {
	return chaoxing.PlatformTaskRef{
		Course: chaoxing.PlatformCourseRef{
			ExternalCourseID: workCourseID,
			ExternalClassID:  workClassID,
			CPI:              workCPI,
			CycleKey:         "current",
		},
		ChapterExternalID: workChapterID,
		ObjectID:          workObjectID,
		TaskPointID:       workJobID,
	}
}

func workAnswers() []chaoxing.WorkAnswer {
	return []chaoxing.WorkAnswer{
		{QuestionID: "110001", Values: []string{"A"}},
		{QuestionID: "110002", Values: []string{"C", "A"}},
		{QuestionID: "110003", Values: []string{"true"}},
		{QuestionID: "110004", Values: []string{"第一空", "第二空"}},
		{QuestionID: "110005", Values: []string{"简答原文第一行\n简答原文第二行"}},
	}
}

func requireWorkFailure(t *testing.T, err error, class chaoxing.FailureClass) *chaoxing.Failure {
	t.Helper()
	if err == nil {
		t.Fatalf("期望失败 %s，实际成功", class)
	}
	var failure *chaoxing.Failure
	if !errors.As(err, &failure) {
		t.Fatalf("错误不是可分类的 Failure: %v", err)
	}
	if failure.Class != class {
		t.Fatalf("失败分类为 %s，期望 %s: %v", failure.Class, class, err)
	}
	return failure
}
