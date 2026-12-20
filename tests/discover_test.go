package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
	"github.com/onprs/ByebyeOCS-Chaoxing/chaoxingtest"
)

type cachedLayout struct {
	indexes []int
	expires time.Time
}

type testResourceStore struct {
	mu      sync.Mutex
	entries map[string]cachedLayout
}

func (s *testResourceStore) LoadCardIndexes(_ context.Context, key string) ([]int, time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[key]
	return append([]int(nil), entry.indexes...), entry.expires, ok
}

func (s *testResourceStore) StoreCardIndexes(_ context.Context, key string, indexes []int, expires time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = map[string]cachedLayout{}
	}
	s.entries[key] = cachedLayout{indexes: append([]int(nil), indexes...), expires: expires}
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

func TestDiscoverAllCardsAndVerifyTheMatchingCard(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/study":
			fmt.Fprint(w, `<ul id="prev_tab"><li cardid="one"></li><li cardid="two"></li><li cardid="three"></li></ul>`)
		case "/catalog":
			fmt.Fprint(w, `<script>toOld('101','5001','202')</script><div id="cur5001"><span class="catalog_points_yi">3</span></div>`)
		case "/cards":
			var item map[string]any
			switch r.URL.Query().Get("num") {
			case "0":
				item = map[string]any{"type": "video", "objectId": "video", "jobid": "job-video", "isPassed": false}
			case "1":
				item = map[string]any{"type": "read", "jobid": "job-read", "isPassed": false}
			case "2":
				item = map[string]any{"type": "workid", "jobid": "work-quiz", "isPassed": true}
			default:
				t.Error("请求了目录以外的卡片")
			}
			data, _ := json.Marshal(map[string]any{"attachments": []any{item}})
			fmt.Fprintf(w, "<script>mArg=%s;</script>", data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := testClientWithStudy(t, server, server.URL+"/study")
	course := chaoxing.CourseRef{CourseID: "101", ClassID: "202", CPI: "303"}
	snapshot, err := client.DiscoverCourse(context.Background(), testSession(), course)
	if err != nil {
		t.Fatal(err)
	}
	items := snapshot.Chapters[0].Attachments
	if len(items) != 3 || items[1].Kind != "document" || items[1].ObjectID != "job-read" || items[2].CardIndex != 2 {
		t.Fatalf("后续卡片或无objectId的阅读任务遗漏: %+v", items)
	}
	checkRes, err := client.CheckTask(context.Background(), testSession(), chaoxing.TaskRef{
		Course: course, ChapterID: "5001", CardIndex: 2, ObjectID: "work-quiz", TaskPointID: "work-quiz",
	})
	if err != nil || !checkRes.Check.Passed || checkRes.Check.Status != chaoxing.CheckConfirmed {
		t.Fatalf("独立核验没有读取目标卡片: %+v / %v", checkRes, err)
	}
}

func TestDiscoverCatalogGroupsNeverRequestCards(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("..", "testdata", "course_catalog.html"))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	requested := map[string]int{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/catalog" {
			w.Write(page)
			return
		}
		mu.Lock()
		requested[r.URL.Query().Get("knowledgeid")]++
		mu.Unlock()
		io.WriteString(w, `mArg={"attachments":[]};`)
	}))
	defer server.Close()
	snapshot, err := testClient(t, server).DiscoverCourse(context.Background(), testSession(), catalogTestRef)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"900": 1, "100": 1, "700": 1, "50": 1, "800": 1}
	mu.Lock()
	defer mu.Unlock()
	if len(snapshot.Chapters) != 7 || !reflect.DeepEqual(requested, want) || snapshot.Chapters[3].ParentChapterID != "100" {
		t.Fatalf("分组被读取为任务或并发读取改变层级：%v / %+v", requested, snapshot.Chapters)
	}
}

func TestDiscoverClosedChaptersNeverRequestHiddenCards(t *testing.T) {
	const closedFixture = `<input id="courseId" value="101"><input id="clazzId" value="202"><input id="cpi" value="303">
<div class="chapter_item" id="cur701"><div class="catalog_name"><span class="catalog_sbar">1.1</span>开放小节</div><a onclick="toOld('101','701','202')">进入</a></div>
<div class="chapter_item" id="cur702"><div class="catalog_name"><span class="catalog_sbar">1.2</span>关闭小节</div><div class="catalog_state icon-bukaifang"><span>已关闭</span></div></div>`
	var mu sync.Mutex
	requested := []string{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/catalog" {
			io.WriteString(w, closedFixture)
			return
		}
		knowledge := r.URL.Query().Get("knowledgeid")
		mu.Lock()
		requested = append(requested, knowledge)
		mu.Unlock()
		io.WriteString(w, `mArg={"defaults":{"lastmodifytime":5},"attachments":[]};`)
	}))
	defer server.Close()
	client := testClient(t, server)
	for _, hinted := range []bool{false, true} {
		var snapshot chaoxing.CourseSnapshot
		var err error
		if hinted {
			snapshot, err = client.DiscoverCourseWithHint(context.Background(), testSession(), catalogTestRef, chaoxing.CourseStructureHint{
				ModifiedAt: 5, Indexes: map[string][]int{"701": {0}},
			})
		} else {
			snapshot, err = client.DiscoverCourse(context.Background(), testSession(), catalogTestRef)
		}
		if err != nil || len(snapshot.Chapters) != 2 || !snapshot.Chapters[1].Closed || len(snapshot.Chapters[1].Attachments) != 0 {
			t.Fatalf("关闭章节发现失败：%+v/%v", snapshot, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requested) != 2 || requested[0] != "701" || requested[1] != "701" {
		t.Fatalf("读取了隐藏卡片：%v", requested)
	}
}

// 结构指纹一致时跳过逐章页码枚举；指纹不一致或出现新章节时退回完整发现。
func TestDiscoverCourseWithStructureHint(t *testing.T) {
	var studyCalls, catalogCalls, cardCalls atomic.Int32
	modified := atomic.Int64{}
	modified.Store(123)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/catalog":
			catalogCalls.Add(1)
			fmt.Fprintf(w, `<div id="cur5001" title="第一章" onclick="toOld('101','5001','202')"></div>`)
			fmt.Fprintf(w, `<div id="cur5002" title="第二章" onclick="toOld('101','5002','202')"></div>`)
		case "/study":
			studyCalls.Add(1)
			io.WriteString(w, `<input id="cardcount" value="0">`)
		case "/cards":
			cardCalls.Add(1)
			fmt.Fprintf(w, `var mArg={"defaults":{"lastmodifytime":%d},"attachments":[{"objectId":"v1","jobid":"9001","type":"video","isPassed":false,"playTime":0}]};`, modified.Load())
		}
	}))
	defer server.Close()
	client := testClientWithStudy(t, server, server.URL+"/study")
	ref := chaoxing.CourseRef{CourseID: "101", ClassID: "202", CPI: "303", CycleKey: "current"}
	session := testSession()

	first, err := client.DiscoverCourse(context.Background(), session, ref)
	if err != nil {
		t.Fatal(err)
	}
	if first.PlatformModifiedAt != 123 {
		t.Fatalf("首次发现没有记录结构指纹：%d", first.PlatformModifiedAt)
	}
	if studyCalls.Load() != 2 || cardCalls.Load() != 2 {
		t.Fatalf("首次发现请求数不符：study=%d cards=%d", studyCalls.Load(), cardCalls.Load())
	}

	hint := first.StructureHint()
	if hint.ModifiedAt != 123 || !reflect.DeepEqual(hint.Indexes, map[string][]int{"5001": {0}, "5002": {0}}) {
		t.Fatalf("StructureHint 导出不准确：%+v", hint)
	}
	second, err := client.DiscoverCourseWithHint(context.Background(), session, ref, hint)
	if err != nil {
		t.Fatal(err)
	}
	if second.PlatformModifiedAt != 123 || len(second.Chapters) != 2 {
		t.Fatalf("指纹命中结果不符：%+v", second)
	}
	if studyCalls.Load() != 2 {
		t.Fatalf("指纹命中仍然请求了页码目录：%d", studyCalls.Load())
	}
	if cardCalls.Load() != 4 {
		t.Fatalf("指纹命中没有按已知页码读取卡片：%d", cardCalls.Load())
	}

	// 平台时间戳变化：必须退回完整发现，重新枚举页码，但不得重复拉取目录或重复拉取已探测的最新首张卡片。
	modified.Store(456)
	catalogBeforeChange := catalogCalls.Load()
	cardsBeforeChange := cardCalls.Load()
	third, err := client.DiscoverCourseWithHint(context.Background(), session, ref, hint)
	if err != nil {
		t.Fatal(err)
	}
	if third.PlatformModifiedAt != 456 {
		t.Fatalf("指纹变化后没有更新修改时间：%d", third.PlatformModifiedAt)
	}
	if studyCalls.Load() != 4 {
		t.Fatalf("指纹变化后没有重新枚举页码：%d", studyCalls.Load())
	}
	if catalogCalls.Load()-catalogBeforeChange != 1 {
		t.Fatalf("指纹变化回退不应重复请求目录：delta=%d", catalogCalls.Load()-catalogBeforeChange)
	}
	if cardCalls.Load()-cardsBeforeChange != 2 {
		t.Fatalf("指纹变化回退未复用探测卡片，导致重复请求卡片：delta=%d", cardCalls.Load()-cardsBeforeChange)
	}

	// 出现新章节（指纹缺键）：复用已拉目录并退回完整发现。
	modified.Store(456)
	catalogBeforeMissing := catalogCalls.Load()
	missing := chaoxing.CourseStructureHint{ModifiedAt: 456, Indexes: map[string][]int{"5001": {0}}}
	if _, err := client.DiscoverCourseWithHint(context.Background(), session, ref, missing); err != nil {
		t.Fatal(err)
	}
	if studyCalls.Load() != 6 {
		t.Fatalf("新章节没有触发完整发现：%d", studyCalls.Load())
	}
	if catalogCalls.Load()-catalogBeforeMissing != 1 {
		t.Fatalf("新章节回退不应重复请求目录：delta=%d", catalogCalls.Load()-catalogBeforeMissing)
	}

	// 已知但无附件的章节用空列表表示，不应被当成新章节。
	modified.Store(456)
	emptyChapter := chaoxing.CourseStructureHint{
		ModifiedAt: 456,
		Indexes:    map[string][]int{"5001": {0}, "5002": {}},
	}
	before := studyCalls.Load()
	if _, err := client.DiscoverCourseWithHint(context.Background(), session, ref, emptyChapter); err != nil {
		t.Fatal(err)
	}
	if studyCalls.Load() != before {
		t.Fatalf("空章节被误判为新章节：%d", studyCalls.Load()-before)
	}

	// 新客户端仅通过 Hint 命中成功后，应顺带回填资源缓存，使后续普通 DiscoverCourse 同样跳过 /study。
	freshClient := testClientWithStudy(t, server, server.URL+"/study")
	studyBeforeSeed := studyCalls.Load()
	if _, err := freshClient.DiscoverCourseWithHint(context.Background(), session, ref, third.StructureHint()); err != nil {
		t.Fatal(err)
	}
	if _, err := freshClient.DiscoverCourse(context.Background(), session, ref); err != nil {
		t.Fatal(err)
	}
	if studyCalls.Load() != studyBeforeSeed {
		t.Fatalf("Hint 命中后未回填卡片页码缓存：studyDelta=%d", studyCalls.Load()-studyBeforeSeed)
	}
}

func TestCourseCoverMetadataUsesCourseContainer(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<div class="course-list">
<div class="course"><div class="course-cover"><a href="/stucoursemiddle?courseid=101&amp;clazzid=201&amp;cpi=301"><img src="/covers/first.png"></a></div>
<a href="/stucoursemiddle?courseid=101&amp;clazzid=201&amp;cpi=301"><span class="course-name" title="第一门课"></span></a><p class="color3" title="测试教师"></p></div>
<div class="course"><div class="course-cover"><a href="/stucoursemiddle?courseid=102&amp;clazzid=202&amp;cpi=302"></a></div>
<a href="/stucoursemiddle?courseid=102&amp;clazzid=202&amp;cpi=302"><span class="course-name" title="第二门课"></span></a></div>
<div class="course"><div class="course-cover"><a href="/stucoursemiddle?courseid=103&amp;clazzid=203&amp;cpi=303"><img src="/placeholder.png" data-original="/covers/third.png"></a></div>
<a href="/stucoursemiddle?courseid=103&amp;clazzid=203&amp;cpi=303"><span class="course-name" title="第三门课"></span></a></div></div>`)
	}))
	defer server.Close()
	client := testClient(t, server)
	res, err := client.ListCourses(context.Background(), testSession())
	if err != nil || len(res.Courses) != 3 {
		t.Fatalf("课程读取失败：%+v %v", res.Courses, err)
	}
	for _, course := range res.Courses {
		if !course.CoverKnown {
			t.Fatal("已识别课程容器没有记录封面读取事实")
		}
		switch course.CourseID {
		case "101":
			if course.CoverURL != server.URL+"/covers/first.png" || course.Title != "第一门课" || course.Teacher != "测试教师" {
				t.Fatal("第一门课程名称、教师或封面关联错误")
			}
		case "102":
			if course.CoverURL != "" || course.Title != "第二门课" {
				t.Fatal("缺图课程错误复用了其他课程封面")
			}
		case "103":
			if course.CoverURL != server.URL+"/covers/third.png" || course.Title != "第三门课" {
				t.Fatal("延迟加载封面没有优先读取真实地址")
			}
		}
	}
}

func TestCoverFetchDoesNotForwardSessionAndReturnsSmallJPEG(t *testing.T) {
	payload := coverPNG(t, 1400, 700)
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("封面请求携带了学习或业务会话")
		}
		if !strings.Contains(r.Header.Get("User-Agent"), "Mozilla/5.0") || !strings.Contains(r.Header.Get("User-Agent"), "Chrome/") {
			t.Error("图片CDN会拒绝非浏览器标识，封面请求必须使用标准浏览器的User-Agent")
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	client := testClient(t, server)
	cover, err := client.FetchCourseCover(context.Background(), server.URL+"/cover.png")
	if err != nil {
		t.Fatal(err)
	}
	config, err := jpeg.DecodeConfig(bytes.NewReader(cover.Bytes))
	if err != nil || config.Width != 768 || config.Height != 384 || len(cover.Bytes) > 256<<10 || requests.Load() != 1 {
		t.Fatalf("封面压缩或缩图失败：%+v %d %v", config, len(cover.Bytes), err)
	}
}

func TestSharedCardLayoutKeepsUserProgressFresh(t *testing.T) {
	var studyCalls, catalogCalls, cardCalls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/catalog":
			catalogCalls.Add(1)
			if r.URL.Query().Get("cpi") == "999" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprintf(w, `<div id="cur5001" title="章节标题" onclick="toOld('101','5001','%s')"></div>`, r.URL.Query().Get("clazzid"))
		case "/study":
			studyCalls.Add(1)
			io.WriteString(w, `<input id="cardcount" value="0">`)
		case "/cards":
			cardCalls.Add(1)
			passed := r.URL.Query().Get("cpi") == "303"
			played := 0
			if passed {
				played = 30000
			}
			fmt.Fprintf(w, `var mArg={"attachments":[{"objectId":"v1","jobid":"9001","type":"video","isPassed":%t,"playTime":%d}]};`, passed, played)
		}
	}))
	defer server.Close()
	store := &testResourceStore{}
	newClient := func() *chaoxing.Client {
		client := testClientWithStudy(t, server, server.URL+"/study")
		client.SetResourceCache(store)
		return client
	}
	client := newClient()
	ref := chaoxing.CourseRef{CourseID: "101", ClassID: "202", CPI: "303", CycleKey: "current"}
	read := func(c *chaoxing.Client, ref chaoxing.CourseRef) chaoxing.Attachment {
		t.Helper()
		snapshot, err := c.DiscoverCourse(context.Background(), testSession(), ref)
		if err != nil || len(snapshot.Chapters) != 1 || len(snapshot.Chapters[0].Attachments) != 1 {
			t.Fatalf("读取失败：%#v %v", snapshot, err)
		}
		if snapshot.Chapters[0].Title != "章节标题" {
			t.Fatal("章节标题丢失")
		}
		return snapshot.Chapters[0].Attachments[0]
	}
	first := read(client, ref)
	ref.CPI = "304"
	second := read(client, ref)
	// 重建客户端代表进程重启，仍通过持久缓存省去章节目录请求。
	third := read(newClient(), ref)
	if !first.Passed || first.PlayedSeconds != 30 || second.Passed || third.Passed || second.PlayedSeconds != 0 {
		t.Fatalf("个人进度被共享：%+v %+v %+v", first, second, third)
	}
	if studyCalls.Load() != 1 || catalogCalls.Load() != 3 || cardCalls.Load() != 3 {
		t.Fatalf("共享缓存未减少结构请求或跳过了个人读取：study=%d catalog=%d cards=%d", studyCalls.Load(), catalogCalls.Load(), cardCalls.Load())
	}
	ref.ClassID = "205"
	read(client, ref)
	if studyCalls.Load() != 2 {
		t.Fatal("不同班级误用目录缓存")
	}
	ref.CPI = "999"
	if _, err := client.DiscoverCourse(context.Background(), testSession(), ref); err == nil {
		t.Fatal("缓存绕过了当前用户的课程访问校验")
	}
}

func TestDiscoveryBoundsConcurrencyAndKeepsOrder(t *testing.T) {
	var active, peak atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/catalog" {
			for index := range 10 {
				fmt.Fprintf(w, `toOld('101','%d','202');`, 5001+index)
			}
			return
		}
		current := active.Add(1)
		defer active.Add(-1)
		for {
			previous := peak.Load()
			if current <= previous || peak.CompareAndSwap(previous, current) {
				break
			}
		}
		time.Sleep(180 * time.Millisecond)
		io.WriteString(w, `var mArg={"attachments":[]};`)
	}))
	defer server.Close()
	client, err := chaoxingtest.NewClient(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{"127.0.0.1"}},
		Pacing:       chaoxing.PacingConfig{ChapterConcurrency: 4, RequestIntervalMs: 50, RequestBurst: 1},
		Endpoints: chaoxing.Endpoints{
			CourseList: server.URL + "/courselist",
			Catalog:    server.URL + "/catalog",
			Cards:      server.URL + "/cards",
		},
	}, server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	snapshot, err := client.DiscoverCourse(context.Background(), testSession(), chaoxing.CourseRef{
		CourseID: "101", ClassID: "202", CPI: "303",
	})
	if err != nil || len(snapshot.Chapters) != 10 {
		t.Fatalf("并发读取失败：%+v %v", snapshot, err)
	}
	if peak.Load() <= 1 || peak.Load() > 4 {
		t.Fatalf("并发超出边界或仍为串行：%d", peak.Load())
	}
	for index, chapter := range snapshot.Chapters {
		if chapter.ChapterID != strconv.Itoa(5001+index) || chapter.SortOrder != index {
			t.Fatal("并发读取改变了章节顺序")
		}
	}
}

func TestDiscoverMultiCardChapterRunsConcurrentlyAndPreservesOrder(t *testing.T) {
	var active, peak atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/catalog":
			io.WriteString(w, `<div id="cur5001" title="多卡片章" onclick="toOld('101','5001','202')"></div>`)
		case "/study":
			io.WriteString(w, `<input id="cardcount" value="5">`)
		case "/cards":
			cur := active.Add(1)
			defer active.Add(-1)
			for {
				prev := peak.Load()
				if cur <= prev || peak.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(120 * time.Millisecond)
			num := r.URL.Query().Get("num")
			fmt.Fprintf(w, `var mArg={"attachments":[{"objectId":"obj-%s","jobid":"job-%s","type":"video","isPassed":false}]};`, num, num)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := chaoxingtest.NewClient(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{"127.0.0.1"}},
		Pacing: chaoxing.PacingConfig{
			ChapterConcurrency: 6,
			RequestIntervalMs:  5,
			RequestBurst:       6,
		},
		Endpoints: chaoxing.Endpoints{
			Catalog: server.URL + "/catalog",
			Study:   server.URL + "/study",
			Cards:   server.URL + "/cards",
		},
	}, server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	start := time.Now()
	snapshot, err := client.DiscoverCourse(context.Background(), testSession(), catalogTestRef)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("多卡片章节发现失败: %v", err)
	}
	if peak.Load() < 3 {
		t.Fatalf("单章节多卡片未并发拉取: peak=%d elapsed=%v", peak.Load(), elapsed)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("多卡片并发耗时异常（应远低于串行 720ms）: %v", elapsed)
	}
	chapter := snapshot.Chapters[0]
	if !reflect.DeepEqual(chapter.CardIndexes, []int{0, 1, 2, 3, 4, 5}) {
		t.Fatalf("CardIndexes 未准确记录: %+v", chapter.CardIndexes)
	}
	if len(chapter.Attachments) != 6 {
		t.Fatalf("多卡片附件数量异常: %d", len(chapter.Attachments))
	}
	for i, att := range chapter.Attachments {
		if att.CardIndex != i || att.SortOrder != i || att.ObjectID != fmt.Sprintf("obj-%d", i) {
			t.Fatalf("多卡片并发破坏了顺序: idx=%d att=%+v", i, att)
		}
	}
}

func TestDiscoverTransientAndShortRateLimitAutoRetry(t *testing.T) {
	var transientHits, rateLimitHits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/catalog":
			io.WriteString(w, `<div id="cur5001" title="瞬态章" onclick="toOld('101','5001','202')"></div><div id="cur5002" title="限流章" onclick="toOld('101','5002','202')"></div>`)
		case "/cards":
			switch r.URL.Query().Get("knowledgeid") {
			case "5001":
				if transientHits.Add(1) == 1 {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				io.WriteString(w, `var mArg={"attachments":[{"objectId":"v1","jobid":"j1","type":"video","isPassed":true}]};`)
			case "5002":
				if rateLimitHits.Add(1) == 1 {
					w.Header().Set("Retry-After", "1")
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				io.WriteString(w, `var mArg={"attachments":[{"objectId":"v2","jobid":"j2","type":"video","isPassed":false}]};`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	var waited []time.Duration
	var waitMu sync.Mutex
	client, err := chaoxingtest.NewClient(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{"127.0.0.1"}},
		Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 10, RequestBurst: 4},
		Endpoints: chaoxing.Endpoints{
			Catalog: server.URL + "/catalog",
			Cards:   server.URL + "/cards",
		},
		Wait: func(ctx context.Context, d time.Duration) error {
			waitMu.Lock()
			waited = append(waited, d)
			waitMu.Unlock()
			return ctx.Err()
		},
	}, server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	snapshot, err := client.DiscoverCourse(context.Background(), testSession(), catalogTestRef)
	if err != nil {
		t.Fatalf("瞬态/短限流重试后应完整恢复: %v", err)
	}
	if len(snapshot.Chapters) != 2 || len(snapshot.Chapters[0].Attachments) != 1 || len(snapshot.Chapters[1].Attachments) != 1 {
		t.Fatalf("重试恢复结果不完整: %+v", snapshot)
	}
	if transientHits.Load() != 2 || rateLimitHits.Load() != 2 {
		t.Fatalf("重试次数不符合预期: transient=%d rateLimit=%d", transientHits.Load(), rateLimitHits.Load())
	}
	waitMu.Lock()
	defer waitMu.Unlock()
	if len(waited) != 2 {
		t.Fatalf("应分别触发瞬态退避与短限流退避: %v", waited)
	}
}

func TestCoverFetchDoesNotBlockCourseDiscoveryRateLimit(t *testing.T) {
	payload := coverPNG(t, 400, 200)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	client, err := chaoxingtest.NewClient(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{"127.0.0.1"}},
		Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 250, RequestBurst: 1},
	}, server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	start := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, fetchErr := client.FetchCourseCover(context.Background(), server.URL+"/cover.png")
			errs <- fetchErr
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("封面拉取失败: %v", err)
		}
	}
	if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
		t.Fatalf("封面拉取仍被主站 250ms 串行限流器阻塞: %v", elapsed)
	}
	if stats := client.Stats(); stats.RequestCount != 0 {
		t.Fatalf("封面拉取不应占用或污染主站 API 限流计数: %+v", stats)
	}
}

func TestDiscoverCourseAndCheckTaskWithJobControlAndCatalogCompleted(t *testing.T) {
	var catalogCalls, workCalls atomic.Int32
	workSubmitted := atomic.Bool{}
	workSubmitted.Store(true)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/courselist":
			io.WriteString(w, `<div class="course-list">
				<div class="course">
					<a href="/visit/stucoursemiddle?courseid=101&amp;clazzid=202&amp;cpi=303"><span class="course-name" title="课程甲"></span></a>
					<p class="color3" title="null">null</p>
					<p class="color3">开课时间：2026-09-01</p>
				</div>
				<div class="course">
					<a href="/visit/stucoursemiddle?courseid=102&amp;clazzid=203&amp;cpi=304"><span class="course-name" title="课程乙"></span></a>
					<p class="color3" title="张老师">张老师</p>
				</div>
			</div>`)
		case "/catalog":
			catalogCalls.Add(1)
			io.WriteString(w, `<input id="courseId" value="101"><input id="clazzId" value="202"><input id="cpi" value="303">
			<div class="catalog_level"><ul>
				<li>
					<div class="chapter_item" id="cur5001" onclick="toOld('101','5001','202')">
						<div class="catalog_name"><span class="catalog_sbar">1.1</span>混合状态章</div>
						<span class="catalog_points_yi">3</span>
					</div>
				</li>
				<li>
					<div class="chapter_item" id="cur5002" onclick="toOld('101','5002','202')">
						<div class="catalog_name"><span class="catalog_sbar">1.2</span>目录已完成多任务点章</div>
						<div class="catalog_task">
							<div class="catalog_state icon_yiwanc catalog_tishi56">
								<span class="bntHoverTips">已完成<i></i></span>
							</div>
						</div>
					</div>
				</li>
			</ul></div>`)
		case "/cards":
			switch r.URL.Query().Get("knowledgeid") {
			case "5001":
				io.WriteString(w, `<script>var mArg = {
					"control": true,
					"ut": "s",
					"defaults": {"lastmodifytime": 777, "knowledgeid": "5001", "cpi": "303", "ktoken": "ktoken1"},
					"attachments": [
						{"type":"document","jobid":"doc-done-1","property":{"objectid":"obj-doc-done","jobid":"doc-done-1","name":"已完成文档.docx"}},
						{"type":"document","job":true,"jobid":"doc-pending-1","property":{"objectid":"obj-doc-pending","jobid":"doc-pending-1","name":"待完成文档.pdf"}},
						{"type":"video","job":true,"objectId":"obj-vid-unstarted","jobid":"vid-pending-1"},
						{"type":"workid","jobid":"work-done-1","property":{"jobid":"work-done-1","title":"已完成测验"}},
						{"type":"workid","job":true,"jobid":"work-pending-1","enc":"workenc","property":{"jobid":"work-pending-1","title":"待批阅测验"}},
						{"type":"document","objectId":"obj-plain","property":{"name":"普通参考资料.pdf"}}
					]
				};</script>`)
			case "5002":
				io.WriteString(w, `<script>var mArg = {
					"defaults": {"lastmodifytime": 777, "knowledgeid": "5002", "cpi": "303"},
					"attachments": [
						{"type":"document","jobid":"doc-cat-1","property":{"objectid":"obj-cat-doc1","name":"目录推导文档1"}},
						{"type":"workid","jobid":"work-cat-2","property":{"title":"目录推导测验2"}},
						{"type":"document","objectId":"obj-cat-plain","property":{"name":"普通资料不推导"}}
					]
				};</script>`)
			default:
				http.NotFound(w, r)
			}
		case "/work":
			workCalls.Add(1)
			if workSubmitted.Load() {
				io.WriteString(w, `<html><body><div class="TiMu singleQuesId" data="110001"><div class="Zy_TItle">1. 测验题</div></div><div>本次成绩 95 分 我的答案 A 正确答案 A</div></body></html>`)
			} else {
				io.WriteString(w, `<html><body><form id="form1"><input name="workAnswerId" value="1"><div class="TiMu singleQuesId" data="110001"><div class="Zy_TItle">1. 测验题</div><input type="radio" name="answer110001" value="A"></div></form></body></html>`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := chaoxingtest.NewClient(t, chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{"127.0.0.1"}},
		Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 20, RequestBurst: 6},
		Endpoints: chaoxing.Endpoints{
			CourseList: server.URL + "/courselist",
			Catalog:    server.URL + "/catalog",
			Cards:      server.URL + "/cards",
			Work:       server.URL + "/work",
		},
	}, server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	session := testSession()

	// 1. 验证课程列表字面量 null 教师名清洗。
	listRes, err := client.ListCourses(context.Background(), session)
	if err != nil || len(listRes.Courses) != 2 {
		t.Fatalf("ListCourses 失败: %+v / %v", listRes, err)
	}
	if listRes.Courses[0].Teacher != "" || listRes.Courses[1].Teacher != "张老师" {
		t.Fatalf("课程教师名清洗不符合预期: %+v", listRes.Courses)
	}

	// 2. 验证 DiscoverCourse 与 DiscoverCourseWithHint 的完成态识别与目录推导。
	verifySnapshot := func(label string, snap chaoxing.CourseSnapshot) {
		t.Helper()
		if len(snap.Chapters) != 2 {
			t.Fatalf("%s 章节数量错误: %+v", label, snap.Chapters)
		}
		ch1ByObj := map[string]chaoxing.Attachment{}
		for _, att := range snap.Chapters[0].Attachments {
			ch1ByObj[att.ObjectID] = att
		}
		assertAtt := func(m map[string]chaoxing.Attachment, obj string, wantPassed, wantKnown bool) {
			t.Helper()
			got, ok := m[obj]
			if !ok {
				t.Fatalf("%s 缺少附件 %s", label, obj)
			}
			if got.Passed != wantPassed || got.PassedKnown != wantKnown {
				t.Fatalf("%s 附件 %s 完成态错误: got=(passed=%t, known=%t) want=(passed=%t, known=%t)",
					label, obj, got.Passed, got.PassedKnown, wantPassed, wantKnown)
			}
		}
		assertAtt(ch1ByObj, "obj-doc-done", true, true)
		assertAtt(ch1ByObj, "obj-doc-pending", false, true)
		assertAtt(ch1ByObj, "obj-vid-unstarted", false, true)
		assertAtt(ch1ByObj, "work-done-1", true, true)
		assertAtt(ch1ByObj, "work-pending-1", false, false)
		assertAtt(ch1ByObj, "obj-plain", false, false)

		ch2ByObj := map[string]chaoxing.Attachment{}
		for _, att := range snap.Chapters[1].Attachments {
			ch2ByObj[att.ObjectID] = att
		}
		assertAtt(ch2ByObj, "obj-cat-doc1", true, true)
		assertAtt(ch2ByObj, "work-cat-2", true, true)
		assertAtt(ch2ByObj, "obj-cat-plain", false, false)
	}

	snap, err := client.DiscoverCourse(context.Background(), session, catalogTestRef)
	if err != nil {
		t.Fatal(err)
	}
	verifySnapshot("DiscoverCourse", snap)

	hintedSnap, err := client.DiscoverCourseWithHint(context.Background(), session, catalogTestRef, snap.StructureHint())
	if err != nil {
		t.Fatal(err)
	}
	verifySnapshot("DiscoverCourseWithHint", hintedSnap)

	// 3. 验证 CheckTask：已完成文档、未完成文档、待批阅/未提交测验（触发 checkWorkSubmitted）、目录 icon_yiwanc 推导。
	docDoneCheck, err := client.CheckTask(context.Background(), session, chaoxing.TaskRef{
		Course: catalogTestRef, ChapterID: "5001", CardIndex: 0, ObjectID: "obj-doc-done", TaskPointID: "doc-done-1",
	})
	if err != nil || docDoneCheck.Check.Status != chaoxing.CheckConfirmed || !docDoneCheck.Check.Passed {
		t.Fatalf("已完成文档 CheckTask 应确认完成: %+v / %v", docDoneCheck, err)
	}

	docPendingCheck, err := client.CheckTask(context.Background(), session, chaoxing.TaskRef{
		Course: catalogTestRef, ChapterID: "5001", CardIndex: 0, ObjectID: "obj-doc-pending", TaskPointID: "doc-pending-1",
	})
	if err != nil || docPendingCheck.Check.Status != chaoxing.CheckUnconfirmed || docPendingCheck.Check.Passed {
		t.Fatalf("未完成文档 CheckTask 应返回未确认: %+v / %v", docPendingCheck, err)
	}

	catalogBeforeQuiz := catalogCalls.Load()
	quizSubmittedCheck, err := client.CheckTask(context.Background(), session, chaoxing.TaskRef{
		Course: catalogTestRef, ChapterID: "5001", CardIndex: 0, ObjectID: "work-pending-1", TaskPointID: "work-pending-1",
	})
	if err != nil || quizSubmittedCheck.Check.Status != chaoxing.CheckConfirmed || !quizSubmittedCheck.Check.Passed || quizSubmittedCheck.Check.Source != "chaoxing.work" {
		t.Fatalf("待批阅测验（已提交）应触发 checkWorkSubmitted 并确认完成: %+v / %v", quizSubmittedCheck, err)
	}
	if workCalls.Load() != 1 || catalogCalls.Load() != catalogBeforeQuiz {
		t.Fatalf("测验 CheckTask 应仅走 checkWorkSubmitted 而不多余拉取目录: work=%d catalogDelta=%d",
			workCalls.Load(), catalogCalls.Load()-catalogBeforeQuiz)
	}

	workSubmitted.Store(false)
	quizUnsubmitCheck, err := client.CheckTask(context.Background(), session, chaoxing.TaskRef{
		Course: catalogTestRef, ChapterID: "5001", CardIndex: 0, ObjectID: "work-pending-1", TaskPointID: "work-pending-1",
	})
	if err != nil || quizUnsubmitCheck.Check.Status != chaoxing.CheckUnconfirmed || quizUnsubmitCheck.Check.Passed || quizUnsubmitCheck.Check.Source != "chaoxing.work" {
		t.Fatalf("未提交测验 CheckTask 应返回未确认: %+v / %v", quizUnsubmitCheck, err)
	}
	if workCalls.Load() != 2 {
		t.Fatalf("未提交测验未触发 checkWorkSubmitted: work=%d", workCalls.Load())
	}

	catCompletedDocCheck, err := client.CheckTask(context.Background(), session, chaoxing.TaskRef{
		Course: catalogTestRef, ChapterID: "5002", CardIndex: 0, ObjectID: "obj-cat-doc1", TaskPointID: "doc-cat-1",
	})
	if err != nil || catCompletedDocCheck.Check.Status != chaoxing.CheckConfirmed || !catCompletedDocCheck.Check.Passed {
		t.Fatalf("无 control 的文档任务点应经由目录 icon_yiwanc 确认完成: %+v / %v", catCompletedDocCheck, err)
	}

	// 省略 TaskPointID 的测验核验应自动回填任务点标识并命中 checkWorkSubmitted。
	workSubmitted.Store(true)
	quizOmitTaskIDCheck, err := client.CheckTask(context.Background(), session, chaoxing.TaskRef{
		Course: catalogTestRef, ChapterID: "5001", CardIndex: 0, ObjectID: "work-pending-1",
	})
	if err != nil || quizOmitTaskIDCheck.Check.Status != chaoxing.CheckConfirmed || !quizOmitTaskIDCheck.Check.Passed || quizOmitTaskIDCheck.Check.Source != "chaoxing.work" {
		t.Fatalf("省略 TaskPointID 的测验核验应自动回填并确认已提交: %+v / %v", quizOmitTaskIDCheck, err)
	}
}

func TestDiscoverAndCheckTaskCatalogConflictAndSingleQuizGuard(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/catalog":
			io.WriteString(w, `<input id="courseId" value="101"><input id="clazzId" value="202"><input id="cpi" value="303">
			<div class="catalog_level"><ul>
				<li>
					<div class="chapter_item" id="cur6001" onclick="toOld('101','6001','202')">
						<div class="catalog_name"><span class="catalog_sbar">1.1</span>目录完成但卡片含未完成项</div>
						<div class="catalog_state icon_yiwanc"><span>已完成</span></div>
					</div>
				</li>
				<li>
					<div class="chapter_item" id="cur6002" onclick="toOld('101','6002','202')">
						<div class="catalog_name"><span class="catalog_sbar">1.2</span>单测验待批阅章</div>
						<span class="catalog_points_yi">1</span>
					</div>
				</li>
				<li>
					<div class="chapter_item" id="cur6003" onclick="toOld('101','6003','202')">
						<div class="catalog_name"><span class="catalog_sbar">1.3</span>单文档无control待完成章</div>
						<span class="catalog_points_yi">1</span>
					</div>
				</li>
				<li>
					<div class="chapter_item" id="cur6004" onclick="toOld('101','6004','202')">
						<div class="catalog_name"><span class="catalog_sbar">1.4</span>计数超出任务点数的章</div>
						<span class="catalog_points_yi">3</span>
					</div>
				</li>
			</ul></div>`)
		case "/cards":
			switch r.URL.Query().Get("knowledgeid") {
			case "6001":
				// 卡片中存在明确未完成视频，同时存在无 control 的未知文档与 job:true 测验；目录却返回 icon_yiwanc。
				io.WriteString(w, `<script>var mArg = {
					"defaults": {"knowledgeid": "6001", "cpi": "303"},
					"attachments": [
						{"type":"video","objectId":"v-unpassed","jobid":"job-v1","isPassed":false},
						{"type":"document","jobid":"job-doc-unknown","property":{"objectid":"obj-doc-unknown"}},
						{"type":"workid","job":true,"jobid":"work-6001"}
					]
				};</script>`)
			case "6002":
				io.WriteString(w, `<script>var mArg = {
					"control": true,
					"ut": "s",
					"defaults": {"knowledgeid": "6002", "cpi": "303"},
					"attachments": [
						{"type":"workid","job":true,"jobid":"work-single","property":{"title":"单测验章"}}
					]
				};</script>`)
			case "6003":
				io.WriteString(w, `<script>var mArg = {
					"defaults": {"knowledgeid": "6003", "cpi": "303"},
					"attachments": [
						{"type":"document","jobid":"doc-single","property":{"objectid":"obj-doc-single"}}
					]
				};</script>`)
			case "6004":
				io.WriteString(w, `<script>var mArg = {
					"defaults": {"knowledgeid": "6004", "cpi": "303"},
					"attachments": [
						{"type":"document","jobid":"doc-mismatch","property":{"objectid":"obj-doc-mismatch"}}
					]
				};</script>`)
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := testClient(t, server)
	session := testSession()

	snap, err := client.DiscoverCourse(context.Background(), session, catalogTestRef)
	if err != nil || len(snap.Chapters) != 4 {
		t.Fatalf("DiscoverCourse 失败: %+v / %v", snap, err)
	}

	// 6001：目录 Pending=0 与卡片明确未完成冲突，绝不可把未知文档或测验误标为已完成。
	for _, att := range snap.Chapters[0].Attachments {
		switch att.ObjectID {
		case "v-unpassed":
			if !att.PassedKnown || att.Passed {
				t.Fatalf("6001 明确未完成视频状态错误: %+v", att)
			}
		case "obj-doc-unknown", "work-6001":
			if att.PassedKnown || att.Passed {
				t.Fatalf("6001 目录与卡片冲突时不应误判 %s 为已完成: %+v", att.ObjectID, att)
			}
		}
	}

	// 6002：单测验章在 Pending=1 时保留 PassedKnown=false，避免把待批阅测验误覆写为确认未完成。
	if got := snap.Chapters[1].Attachments[0]; got.PassedKnown || got.Passed {
		t.Fatalf("6002 单测验章不应凭目录待完成数覆写 PassedKnown: %+v", got)
	}

	// 6003：单文档无 control 且目录 Pending=1，应推导为确认未完成。
	if got := snap.Chapters[2].Attachments[0]; !got.PassedKnown || got.Passed {
		t.Fatalf("6003 单文档无 control 应推导为确认未完成: %+v", got)
	}

	// 6004：目录 Pending=3 超出卡片任务点总数 1，保持未知。
	if got := snap.Chapters[3].Attachments[0]; got.PassedKnown || got.Passed {
		t.Fatalf("6004 目录计数大于任务点数时不应强行推导: %+v", got)
	}

	// CheckTask 对 6001 的未知文档也不应因矛盾的目录 icon_yiwanc 返回 CheckConfirmed。
	conflictCheck, err := client.CheckTask(context.Background(), session, chaoxing.TaskRef{
		Course: catalogTestRef, ChapterID: "6001", CardIndex: 0, ObjectID: "obj-doc-unknown", TaskPointID: "job-doc-unknown",
	})
	if err != nil || conflictCheck.Check.Status != chaoxing.CheckUnknown || conflictCheck.Check.Passed {
		t.Fatalf("目录与卡片存在未完成冲突时 CheckTask 应返回未知而非确认完成: %+v / %v", conflictCheck, err)
	}
}
