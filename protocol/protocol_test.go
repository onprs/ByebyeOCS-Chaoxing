package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
)

var catalogTestRef = CourseRef{CourseID: "101", ClassID: "202", CPI: "303"}

const closedChapterCatalogFixture = `<input id="courseId" value="101"><input id="clazzId" value="202"><input id="cpi" value="303">
<div class="chapter_item" id="cur701"><div class="catalog_name"><span class="catalog_sbar">1.1</span>开放小节</div><a onclick="toOld('101','701','202')">进入</a></div>
<div class="chapter_item" id="cur702"><div class="catalog_name"><span class="catalog_sbar">1.2</span>关闭小节</div><div class="catalog_state icon-bukaifang"><span>已关闭</span></div></div>`

func catalogFixture(t testing.TB) []byte {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join("..", "testdata", "course_catalog.html"))
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func coverPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetNRGBA(x, y, color.NRGBA{R: 40, G: 140, B: 100, A: 180})
		}
	}
	var output bytes.Buffer
	if err := png.Encode(&output, img); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func TestSessionEncodeDecodeAndValidation(t *testing.T) {
	sess := Session{
		Cookies:    []Cookie{{Name: "UID", Value: "opaque", Domain: "chaoxing.com", Path: "/", Secure: true, HTTPOnly: true}},
		UserAgent:  "test-agent",
		Authorized: true,
	}
	raw, err := EncodeSession(sess)
	if err != nil {
		t.Fatalf("编码合法会话失败: %v", err)
	}
	decoded, err := DecodeSession(raw)
	if err != nil || !reflect.DeepEqual(decoded, sess) {
		t.Fatalf("解码会话不一致: %+v / %v", decoded, err)
	}
	unauth := sess.Clone()
	unauth.Authorized = false
	if _, err := EncodeSession(unauth); err == nil {
		t.Fatal("未授权会话不应通过编码校验")
	}
	unauthRaw, _ := json.Marshal(unauth)
	if _, err := DecodeSession(unauthRaw); err == nil {
		t.Fatal("未授权会话不应通过解码校验")
	}
	if _, err := DecodeSession([]byte(`{"cookies":[],"user_agent":"ua","authorized_by_user":true,"unknown":1}`)); err == nil {
		t.Fatal("含未知字段的会话不应被接受")
	}
}

func TestErrorUniformityAndSentinelMatch(t *testing.T) {
	err := ParseLoginResponse([]byte(`{"status":false,"msg2":"密码错误"}`))
	if !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("凭据拒绝未匹配 ErrInvalidCredentials: %v", err)
	}
	var protoErr *Error
	if !errors.As(err, &protoErr) || protoErr.Code != CodeInvalidCredentials || protoErr.Class != FailureIdentityInvalid {
		t.Fatalf("凭据拒绝错误未规整为结构化 Error: %+v", protoErr)
	}
}

func TestSignMediaProgressFixedVector(t *testing.T) {
	res, err := SignMediaProgress(ProgressSignParams{
		CourseID:       "100",
		ClassID:        "200",
		UserID:         "500",
		TaskPointID:    "video-job",
		ObjectID:       "video-object",
		PositionSec:    30,
		DurationSec:    90,
		Event:          3,
		OtherInfo:      "node-rt_d-ds0",
		RT:             "0.9",
		MediaType:      "Video",
		TimestampMs:    1700000000000,
		AttDuration:    "90",
		AttDurationEnc: "fixture-duration-claim",
		ReportURL:      "https://mooc1.chaoxing.com/multimedia/log/a/300/tok",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Enc != "bdf2142f22d715b2a3abf787b6e3fdbf" {
		t.Fatalf("普通协议签名与固定向量不符: %s", res.Enc)
	}
	if !strings.Contains(res.URL, "enc=bdf2142f22d715b2a3abf787b6e3fdbf") {
		t.Fatalf("上报 URL 缺少签名: %s", res.URL)
	}
}

func TestParseCardsAndTaskPointRules(t *testing.T) {
	page := []byte(`<html><script>var mArg = {"attachments":[
		{"objectId":"v1","jobid":"9001","type":"video","isPassed":false,"attDuration":100,"playTime":5000},
		{"objectId":"v2","jobid":"","type":"video","isPassed":false,"attDuration":60},
		{"objectId":"d1","jobid":"9002","type":"document","isPassed":true}
	]};</script></html>`)
	cardPage, err := ParseCardPage(page, 0)
	if err != nil || len(cardPage.Attachments) != 3 {
		t.Fatalf("附件结构解析失败: %+v / %v", cardPage, err)
	}
	for _, item := range cardPage.Attachments {
		if item.ObjectID == "v2" && item.TaskPointID != "" {
			t.Fatal("没有任务点编号的视频被识别为任务点")
		}
	}
}

func TestParseCardsStringPayloadAndEmptyCards(t *testing.T) {
	page := []byte(`<script>window.mArg = "{\"attachments\":[{\"objectId\":\"v1\",\"jobid\":\"1\"}]}";</script>`)
	config, err := ParseCardsConfig(page)
	if err != nil || len(config["attachments"].([]any)) != 1 {
		t.Fatalf("字符串形式 mArg 未解析: %v", err)
	}
	for _, empty := range []string{
		`mArg={"attachments":[]};`,
		`<script>mArg = "";</script>`,
		`<script>(function(){mArg="";try{mArg=$mArg;}catch(e){}uParse(".ans-cc",null,mArg);})();</script>`,
	} {
		cp, err := ParseCardPage([]byte(empty), 0)
		if err != nil || len(cp.Attachments) != 0 || cp.Skipped != 0 {
			t.Fatalf("空章节卡片应视为无任务点: %s -> %+v / %v", empty, cp, err)
		}
	}
	for _, broken := range []string{
		`<html>登录已失效</html>`,
		`mArg={broken}`,
		`mArg="";mArg={broken}`,
		`mArg=$mArg;`,
		`mArg="";mArg=$mArg;mArg={broken}`,
		`mArg={"unexpected":true};`,
		`<html>mArg 读取失败</html>`,
	} {
		if _, err := ParseCardPage([]byte(broken), 0); err == nil {
			t.Fatalf("损坏的配置被当成空章节：%s", broken)
		}
	}
}

func TestUnknownTaskPointsStayVisible(t *testing.T) {
	cp, err := ParseCardPage([]byte(`mArg={"attachments":[{"type":"live","jobid":"live-job"},{"type":"video","objectId":"file","property":{"type":".mp3"},"jobid":"audio-job"},{"type":"document","objectId":"ordinary"}]};`), 0)
	if err != nil || cp.Skipped != 0 || len(cp.Attachments) != 3 ||
		cp.Attachments[0].Kind != "other" || cp.Attachments[0].ObjectID != "live-job" ||
		cp.Attachments[1].Kind != "audio" || cp.Attachments[2].TaskPointID != "" {
		t.Fatalf("类型或任务点识别错误: %+v / %v", cp, err)
	}
	for _, value := range []string{"workid", "work", "WORKID", "quiz"} {
		if kind := NormalizeAttachmentKind(value); kind != "quiz" {
			t.Fatalf("%s 未映射为 quiz: %s", value, kind)
		}
	}
}

func TestChapterCardDirectoryAndBounds(t *testing.T) {
	course := CourseRef{CourseID: "101", ClassID: "202", CPI: "303"}
	for _, tc := range []struct {
		name string
		page string
		want []int
	}{
		{"标签列出全部卡片", `<ul id="prev_tab"><li cardid="first"></li><li cardid="second"></li><li cardid="third"></li></ul><iframe src="/knowledge/cards?num=0&knowledgeid=5001"></iframe>`, []int{0, 1, 2}},
		{"末页编号", `<input id="cardcount" value="2"><iframe src="/knowledge/cards?num=0"></iframe>`, []int{0, 1, 2}},
		{"单卡片", `<input id="cardcount" value="0">`, []int{0}},
		{"未知目录", `<html>内容未加载</html>`, nil},
		{"超出上限", `<input id="cardcount" value="40">`, nil},
		{"目录归属不符", `<iframe src="/knowledge/cards?num=1&knowledgeid=9999"></iframe>`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseChapterCardIndexes([]byte(tc.page), course, "5001")
			if tc.want == nil {
				if err == nil {
					t.Fatal("未知或冲突目录被当成完整目录")
				}
			} else if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("页码不符: %v / %v", got, err)
			}
		})
	}
}

func TestCatalogHierarchyClosedAndErrors(t *testing.T) {
	catalog, err := ParseCourseCatalog(catalogFixture(t), catalogTestRef, 300)
	if err != nil || len(catalog.Chapters) != 7 {
		t.Fatalf("目录解析失败: %+v / %v", catalog, err)
	}
	chapters := catalog.Chapters
	if !chapters[0].IsGroup || chapters[0].Title != "课程导学" || chapters[0].Number != "1" || !chapters[5].IsGroup || chapters[5].Title != "专题学习" {
		t.Fatalf("平台章标题没有保留：%+v", chapters)
	}
	wantIDs := []string{chapters[0].ChapterID, "900", "100", "700", "50", chapters[5].ChapterID, "800"}
	wantParents := []string{"", chapters[0].ChapterID, "900", "100", chapters[0].ChapterID, "", chapters[5].ChapterID}
	for index, chapter := range chapters {
		if chapter.ChapterID != wantIDs[index] || chapter.ParentChapterID != wantParents[index] || chapter.SortOrder != index {
			t.Fatalf("平台目录顺序或父子关系错位：%d / %+v", index, chapter)
		}
	}
	if chapters[2].Number != "1.1.1" || chapters[2].Title != "学习目标 & 要求" || catalog.Pending["900"] != 2 || catalog.Pending["100"] != 0 {
		t.Fatalf("编号、标题或个人进度串位：%+v / %v", chapters[2], catalog.Pending)
	}

	payload := `<input id="cpi" value="303"><div id="cur900" onclick="toOld(&quot;101&quot;,&quot;900&quot;,&quot;202&quot;)" title="学习小节"></div>`
	escapedCat, err := ParseCourseCatalog([]byte(payload), catalogTestRef, 300)
	if err != nil || len(escapedCat.Chapters) != 1 || escapedCat.Chapters[0].ChapterID != "900" {
		t.Fatalf("HTML 属性引号未正确解码: %+v / %v", escapedCat, err)
	}
	if _, err := ParseCourseCatalog([]byte(strings.Replace(payload, `value="303"`, `value="304"`, 1)), catalogTestRef, 300); err == nil {
		t.Fatal("目录中的个人身份上下文不匹配仍被读取")
	}

	closedCat, err := ParseCourseCatalog([]byte(closedChapterCatalogFixture), catalogTestRef, 300)
	if err != nil || len(closedCat.Chapters) != 2 || !closedCat.Chapters[1].Closed || closedCat.Chapters[1].ChapterID != "702" {
		t.Fatalf("关闭目录读取失败: %+v / %v", closedCat, err)
	}
	if _, known := closedCat.Pending["702"]; known {
		t.Fatal("关闭章节被当成已完成")
	}

	rawCatalog := string(catalogFixture(t))
	for name, page := range map[string]string{
		"课程归属不一致":  strings.Replace(rawCatalog, "toOld('101', '900'", "toOld('102', '900'", 1),
		"节点和入口不一致": strings.Replace(rawCatalog, `id="cur900"`, `id="cur901"`, 1),
		"重复小节":     rawCatalog + `<div id="cur900" title="重复"></div>`,
		"目录漏项":     rawCatalog + `<script>toOld('101','999','202')</script>`,
		"分组缺少标题":   strings.Replace(rawCatalog, `<span title="课程导学">课程导学</span>`, `<span></span>`, 1),
		"不明响应":     `<html><p>请重新登录</p></html>`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseCourseCatalog([]byte(page), catalogTestRef, 300); err == nil {
				t.Fatal("异常目录被保存为完整课程")
			}
		})
	}
	if _, err := ParseCourseCatalog([]byte(rawCatalog), catalogTestRef, 6); err == nil {
		t.Fatal("超过上限后截断了完整目录")
	}

	emptyPage := `<input id="courseId" value="101"><input id="clazzId" value="202"><input id="cpi" value="303"><div class="nodata"><p>暂无章节内容</p></div>`
	if cat, err := ParseCourseCatalog([]byte(emptyPage), catalogTestRef, 300); err != nil || len(cat.Chapters) != 0 {
		t.Fatalf("已核对课程的空目录未识别: %+v / %v", cat, err)
	}
}

func TestParseCourseListClosedMetadata(t *testing.T) {
	page := `<html><body>
		<div class="course">
			<a class="not-open-tip">课程已结束</a>
			<a href="https://mooc1.chaoxing.com/visit/stucoursemiddle?courseid=101&clazzid=202&cpi=303">x</a>
			<span class="course-name" title="已结束课程"></span>
		</div>
		<div class="course">
			<a href="https://mooc1.chaoxing.com/visit/stucoursemiddle?courseid=102&clazzid=203&cpi=304">x</a>
			<span class="course-name" title="进行中课程"></span>
		</div>
	</body></html>`
	courses, err := ParseCourseList([]byte(page), nil)
	if err != nil || len(courses) != 2 {
		t.Fatalf("课程列表解析失败: %+v / %v", courses, err)
	}
	if courses[0].PlatformState != "closed" || courses[1].PlatformState != "active" {
		t.Fatalf("课程结束状态解析错误: %+v", courses)
	}
}

func TestJSONPathAndUTF8Truncation(t *testing.T) {
	var document any
	_ = json.Unmarshal([]byte(`{"data":{"items":[{"uid":"a"}],"name":"n"}}`), &document)
	if value, ok := LookupJSONPath(document, "data.items[0].uid"); !ok || value != "a" {
		t.Fatal("嵌套数组路径解析失败")
	}
	if _, ok := LookupJSONPath(document, "data.items[1].uid"); ok {
		t.Fatal("越界数组被接受")
	}
	if _, ok := LookupJSONPath(document, "data..name"); ok {
		t.Fatal("空段路径被接受")
	}
	value := probeOptionalString(map[string]any{"school": strings.Repeat("大学", 100)}, "school", 128)
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) != 128 {
		t.Fatal("长中文学校名称截断为非法 UTF-8")
	}
}

func TestNormalizeCourseCoverRejectsMalformedAndOversized(t *testing.T) {
	for _, payload := range [][]byte{
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		[]byte(`<html>平台登录页</html>`),
		[]byte("broken"),
		bytes.Repeat([]byte{'x'}, maxCoverSourceBytes+1),
		coverPNG(t, 4100, 1),
		coverPNG(t, 2100, 2100),
	} {
		if _, err := NormalizeCourseCover(payload); err == nil {
			t.Fatal("不支持或超限图片被当作有效封面")
		}
	}
	okImg, err := NormalizeCourseCover(coverPNG(t, 1200, 600))
	if err != nil || okImg.MIMEType != "image/jpeg" || len(okImg.Bytes) == 0 {
		t.Fatalf("合法封面重编码失败: %+v / %v", okImg.MIMEType, err)
	}
}

func TestWorkOfflineHelpersAndSubmittedMarkers(t *testing.T) {
	ref, err := workImageReference("https://p.ananas.chaoxing.com/star3/origin/222740d620686eeb328944cc0fa4612e.png#FromChaoxingStudy")
	if err != nil || strings.Contains(ref.URL, "#") {
		t.Fatalf("带锚点题图规范化失败: %+v / %v", ref, err)
	}
	plain, err := workImageReference("https://p.ananas.chaoxing.com/star3/origin/222740d620686eeb328944cc0fa4612e.png")
	if err != nil || ref.ID != plain.ID {
		t.Fatalf("去锚点后标识不一致: %+v vs %+v", ref, plain)
	}
	sum := sha256.Sum256([]byte("https://p.ananas.chaoxing.com/star3/origin/example.png"))
	exRef, err := workImageReference("https://p.ananas.chaoxing.com/star3/origin/example.png")
	if err != nil || exRef.ID != hex.EncodeToString(sum[:8]) || fmt.Sprint(exRef.URL) == "" {
		t.Fatalf("图片引用错误: %+v / %v", exRef, err)
	}

	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, MaxWorkImageSide+1, 1)))
	if _, err := ValidateWorkImage(buf.Bytes(), MaxWorkImageBytes, "img"); err == nil {
		t.Fatal("超尺寸题目图片未被拒绝")
	}
	img := WorkImage{Base64: base64.StdEncoding.EncodeToString(make([]byte, 1234))}
	if WorkImageRawSize(img) != 1234 {
		t.Fatal("题目图片原始体积估算错误")
	}

	// 单空编号与未编号空位识别。
	root := htmlx.Parse([]byte(`<html><body><form id="form1">
		<input type="hidden" name="tiankongsize110004" value="1">
		<div class="singleQuesId" data="110004"><div class="TiMu" data="2">
		<div class="Zy_TItle">填空题</div>
		<input type="text" name="answer110004" id="answerEditor1100041">
		</div></div></form></body></html>`))
	form, _, _ := extractWorkForm(root)
	plan, err := parseWorkBlanks(collectQuestionNodes(root)[0], form, "110004", "completion")
	if err != nil || plan.Count != 1 || plan.Style != "single" || plan.Fields[0] != "answer110004" {
		t.Fatalf("空位识别错误: %+v / %v", plan, err)
	}

	// 已提交标记区分未作答模板。
	for _, unsubmitted := range []string{
		"做作业 提交 重做 作业详情 剩余次数",
		"查看正确答案 重做 作业详情 本页已完成",
		"本次成绩 85 分",
		"我的答案 正确答案 查看已批阅作业",
		"本次成绩 100 分 我的答案： 未作答",
		"本次成绩 0 分 我的答案： 未作答 0.0 分 第2题",
		"本次成绩 0 分 我的答案： 0.0分",
		"本次成绩 0 分 我的答案： 正确答案： A",
	} {
		if workSubmittedReason(unsubmitted) != "" {
			t.Fatalf("未作答页面误判已提交: %s", unsubmitted)
		}
	}
	for _, submitted := range []string{
		"查看已批阅作业 本次成绩 100 分 我的答案 A 正确答案 A 已完成",
		"本次成绩 85 分 我的答案 A 正确答案 B",
		"查看已批阅作业 已完成 第1次作答 本次成绩 100 分 我的答案： ABCD 20.0 分",
		"我的答案 A 正确答案 A",
	} {
		if workSubmittedReason(submitted) == "" {
			t.Fatalf("已提交页面未识别: %s", submitted)
		}
	}
}

func TestCourseSnapshotStructureHint(t *testing.T) {
	snap := CourseSnapshot{
		PlatformModifiedAt: 987654321,
		Chapters: []Chapter{
			{ChapterID: "group-1", IsGroup: true},
			{ChapterID: "closed-1", Closed: true},
			{ChapterID: "5001", CardIndexes: []int{0, 1, 2}, Attachments: []Attachment{{CardIndex: 0, ObjectID: "v1"}}},
			{ChapterID: "5002", CardIndexes: nil, Attachments: []Attachment{{CardIndex: 2, ObjectID: "v2"}, {CardIndex: 0, ObjectID: "v0"}, {CardIndex: 2, ObjectID: "v2b"}}},
			{ChapterID: "5003"},
		},
	}
	hint := snap.StructureHint()
	if hint.ModifiedAt != 987654321 {
		t.Fatalf("ModifiedAt 不匹配: %d", hint.ModifiedAt)
	}
	want := map[string][]int{
		"5001": {0, 1, 2},
		"5002": {0, 2},
		"5003": {},
	}
	if !reflect.DeepEqual(hint.Indexes, want) {
		t.Fatalf("StructureHint 结果不匹配: got=%+v want=%+v", hint.Indexes, want)
	}
	// 确认返回切片独立拷贝，修改 hint 不会污染原快照。
	hint.Indexes["5001"][0] = 99
	if snap.Chapters[2].CardIndexes[0] != 0 {
		t.Fatal("StructureHint 未隔离 CardIndexes 底层切片")
	}
}

func BenchmarkParseCourseCatalog(b *testing.B) {
	payload, err := os.ReadFile(filepath.Join("..", "testdata", "course_catalog.html"))
	if err != nil {
		b.Fatal(err)
	}
	course := CourseRef{CourseID: "101", ClassID: "202", CPI: "303"}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := ParseCourseCatalog(payload, course, 300); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseChapterCardIndexes(b *testing.B) {
	payload := []byte(`<div id="prev_tab"><ul class="prev_ul"><li cardid="1">卡0</li><li cardid="2">卡1</li><li cardid="3">卡2</li></ul></div><input id="cardcount" value="2">`)
	course := CourseRef{CourseID: "101", ClassID: "202", CPI: "303"}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := ParseChapterCardIndexes(payload, course, "5001"); err != nil {
			b.Fatal(err)
		}
	}
}
