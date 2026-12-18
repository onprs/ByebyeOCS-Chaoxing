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
	platform := testPlatformWithStudy(t, server, server.URL+"/study")
	course := chaoxing.PlatformCourseRef{ExternalCourseID: "101", ExternalClassID: "202", CPI: "303"}
	snapshot, err := platform.DiscoverCourse(context.Background(), encodeTestSession(t), course)
	if err != nil {
		t.Fatal(err)
	}
	items := snapshot.Chapters[0].Attachments
	if len(items) != 3 || items[1].Kind != "document" || items[1].ObjectID != "job-read" || items[2].CardIndex != 2 {
		t.Fatalf("后续卡片或无objectId的阅读任务遗漏: %+v", items)
	}
	check, err := platform.CheckTask(context.Background(), encodeTestSession(t), chaoxing.PlatformTaskRef{
		Course: course, ChapterExternalID: "5001", CardIndex: 2, ObjectID: "work-quiz", TaskPointID: "work-quiz",
	})
	if err != nil || !check.Passed || check.Status != chaoxing.CheckConfirmed {
		t.Fatalf("独立核验没有读取目标卡片: %+v / %v", check, err)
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
	snapshot, err := testPlatform(t, server).DiscoverCourse(context.Background(), encodeTestSession(t), catalogTestRef)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"900": 1, "100": 1, "700": 1, "50": 1, "800": 1}
	mu.Lock()
	defer mu.Unlock()
	if len(snapshot.Chapters) != 7 || !reflect.DeepEqual(requested, want) || snapshot.Chapters[3].ParentExternalID != "100" {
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
	platform := testPlatform(t, server)
	for _, hinted := range []bool{false, true} {
		var snapshot chaoxing.PlatformCourseSnapshot
		var err error
		if hinted {
			snapshot, err = platform.DiscoverCourseWithHint(context.Background(), encodeTestSession(t), catalogTestRef, chaoxing.CourseStructureHint{
				ModifiedAt: 5, Indexes: map[string][]int{"701": {0}},
			})
		} else {
			snapshot, err = platform.DiscoverCourse(context.Background(), encodeTestSession(t), catalogTestRef)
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
	platform := testPlatformWithStudy(t, server, server.URL+"/study")
	ref := chaoxing.PlatformCourseRef{ExternalCourseID: "101", ExternalClassID: "202", CPI: "303", CycleKey: "current"}
	session := encodeTestSession(t)

	first, err := platform.DiscoverCourse(context.Background(), session, ref)
	if err != nil {
		t.Fatal(err)
	}
	if first.PlatformModifiedAt != 123 {
		t.Fatalf("首次发现没有记录结构指纹：%d", first.PlatformModifiedAt)
	}
	if studyCalls.Load() != 2 || cardCalls.Load() != 2 {
		t.Fatalf("首次发现请求数不符：study=%d cards=%d", studyCalls.Load(), cardCalls.Load())
	}

	hint := chaoxing.CourseStructureHint{
		ModifiedAt: first.PlatformModifiedAt,
		Indexes:    map[string][]int{"5001": {0}, "5002": {0}},
	}
	second, err := platform.DiscoverCourseWithHint(context.Background(), session, ref, hint)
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

	// 平台时间戳变化：必须退回完整发现，重新枚举页码。
	modified.Store(456)
	third, err := platform.DiscoverCourseWithHint(context.Background(), session, ref, hint)
	if err != nil {
		t.Fatal(err)
	}
	if third.PlatformModifiedAt != 456 {
		t.Fatalf("指纹变化后没有更新修改时间：%d", third.PlatformModifiedAt)
	}
	if studyCalls.Load() != 4 {
		t.Fatalf("指纹变化后没有重新枚举页码：%d", studyCalls.Load())
	}

	// 出现新章节（指纹缺键）：退回完整发现。
	modified.Store(456)
	missing := chaoxing.CourseStructureHint{ModifiedAt: 456, Indexes: map[string][]int{"5001": {0}}}
	if _, err := platform.DiscoverCourseWithHint(context.Background(), session, ref, missing); err != nil {
		t.Fatal(err)
	}
	if studyCalls.Load() != 6 {
		t.Fatalf("新章节没有触发完整发现：%d", studyCalls.Load())
	}

	// 已知但无附件的章节用空列表表示，不应被当成新章节。
	modified.Store(456)
	emptyChapter := chaoxing.CourseStructureHint{
		ModifiedAt: 456,
		Indexes:    map[string][]int{"5001": {0}, "5002": {}},
	}
	before := studyCalls.Load()
	if _, err := platform.DiscoverCourseWithHint(context.Background(), session, ref, emptyChapter); err != nil {
		t.Fatal(err)
	}
	if studyCalls.Load() != before {
		t.Fatalf("空章节被误判为新章节：%d", studyCalls.Load()-before)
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
	platform := testPlatform(t, server)
	courses, err := platform.ListCourses(context.Background(), encodeTestSession(t))
	if err != nil || len(courses) != 3 {
		t.Fatalf("课程读取失败：%+v %v", courses, err)
	}
	for _, course := range courses {
		if !course.CoverKnown {
			t.Fatal("已识别课程容器没有记录封面读取事实")
		}
		switch course.ExternalCourseID {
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
	platform := testPlatform(t, server)
	ctx, release, err := platform.BeginSession(context.Background(), encodeTestSession(t))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cover, err := platform.FetchCourseCover(ctx, server.URL+"/cover.png")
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
	newPlatform := func() *chaoxing.Platform {
		platform := testPlatformWithStudy(t, server, server.URL+"/study")
		platform.SetResourceCache(store)
		return platform
	}
	platform := newPlatform()
	ref := chaoxing.PlatformCourseRef{ExternalCourseID: "101", ExternalClassID: "202", CPI: "303", CycleKey: "current"}
	read := func(p *chaoxing.Platform, ref chaoxing.PlatformCourseRef) chaoxing.PlatformAttachment {
		t.Helper()
		snapshot, err := p.DiscoverCourse(context.Background(), encodeTestSession(t), ref)
		if err != nil || len(snapshot.Chapters) != 1 || len(snapshot.Chapters[0].Attachments) != 1 {
			t.Fatalf("读取失败：%#v %v", snapshot, err)
		}
		if snapshot.Chapters[0].Title != "章节标题" {
			t.Fatal("章节标题丢失")
		}
		return snapshot.Chapters[0].Attachments[0]
	}
	first := read(platform, ref)
	ref.CPI = "304"
	second := read(platform, ref)
	// 重建适配器代表进程重启，仍通过持久缓存省去章节目录请求。
	third := read(newPlatform(), ref)
	if !first.Passed || first.PlayedSeconds != 30 || second.Passed || third.Passed || second.PlayedSeconds != 0 {
		t.Fatalf("个人进度被共享：%+v %+v %+v", first, second, third)
	}
	if studyCalls.Load() != 1 || catalogCalls.Load() != 3 || cardCalls.Load() != 3 {
		t.Fatalf("共享缓存未减少结构请求或跳过了个人读取：study=%d catalog=%d cards=%d", studyCalls.Load(), catalogCalls.Load(), cardCalls.Load())
	}
	ref.ExternalClassID = "205"
	read(platform, ref)
	if studyCalls.Load() != 2 {
		t.Fatal("不同班级误用目录缓存")
	}
	ref.CPI = "999"
	if _, err := platform.DiscoverCourse(context.Background(), encodeTestSession(t), ref); err == nil {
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
	platform := testPlatform(t, server)
	snapshot, err := platform.DiscoverCourse(context.Background(), encodeTestSession(t), chaoxing.PlatformCourseRef{
		ExternalCourseID: "101", ExternalClassID: "202", CPI: "303",
	})
	if err != nil || len(snapshot.Chapters) != 10 {
		t.Fatalf("并发读取失败：%+v %v", snapshot, err)
	}
	if peak.Load() <= 1 || peak.Load() > 4 {
		t.Fatalf("并发超出边界或仍为串行：%d", peak.Load())
	}
	for index, chapter := range snapshot.Chapters {
		if chapter.ExternalID != strconv.Itoa(5001+index) || chapter.SortOrder != index {
			t.Fatal("并发读取改变了章节顺序")
		}
	}
}
