package protocol

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
)

var catalogTestRef = PlatformCourseRef{ExternalCourseID: "101", ExternalClassID: "202", CPI: "303"}

const closedChapterCatalogFixture = `<input id="courseId" value="101"><input id="clazzId" value="202"><input id="cpi" value="303">
<div class="chapter_item" id="cur701"><div class="catalog_name"><span class="catalog_sbar">1.1</span>开放小节</div><a onclick="toOld('101','701','202')">进入</a></div>
<div class="chapter_item" id="cur702"><div class="catalog_name"><span class="catalog_sbar">1.2</span>关闭小节</div><div class="catalog_state icon-bukaifang"><span>已关闭</span></div></div>`

func catalogFixture(t testing.TB) []byte {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join("..", "..", "testdata", "course_catalog.html"))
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

func TestChapterCardDirectoryAndBounds(t *testing.T) {
	course := PlatformCourseRef{ExternalCourseID: "101", ExternalClassID: "202", CPI: "303"}
	for _, test := range []struct {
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
		t.Run(test.name, func(t *testing.T) {
			got, err := chapterCardIndexes([]byte(test.page), course, "5001")
			if test.want == nil {
				if err == nil {
					t.Fatal("未知或冲突目录被当成完整目录")
				}
			} else if err != nil || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("页码不符: %v / %v", got, err)
			}
		})
	}
}

func TestEmptyCardsAndUnknownTaskPointsStayVisible(t *testing.T) {
	items, skipped, err := parseAttachments([]byte(`mArg={"attachments":[]};`))
	if err != nil || skipped != 0 || len(items) != 0 {
		t.Fatalf("空卡片阻止同步: %v / %d", err, skipped)
	}
	items, skipped, err = parseAttachments([]byte(`mArg={"attachments":[{"type":"live","jobid":"live-job"},{"type":"video","objectId":"file","property":{"type":".mp3"},"jobid":"audio-job"},{"type":"document","objectId":"ordinary"}]};`))
	if err != nil || skipped != 0 || len(items) != 3 || items[0].Kind != "other" || items[0].ObjectID != "live-job" || items[1].Kind != "audio" || items[2].TaskPointID != "" {
		t.Fatalf("类型或任务点识别错误: %+v / %v", items, err)
	}
}

func TestChapterPendingNeverUsesTheNextChapterCount(t *testing.T) {
	page := []byte(`<div id="cur5001"><span>本章没有完成字段</span></div><div id="cur5002"><span class="catalog_points_yi">0</span></div>`)
	pending := chapterPendingCounts(page, []string{"5001", "5002"})
	if _, exists := pending["5001"]; exists || pending["5002"] != 0 {
		t.Fatalf("把下一章节的0分配给当前章节: %v", pending)
	}
}

func TestCatalogLimitDoesNotSilentlyDropChapters(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<script>toOld('101','5001','202');toOld('101','5002','202');</script>`)
	}))
	defer server.Close()
	platform := testAdapter(t, server)
	platform.options.MaxChapters = 1
	_, _, err := platform.catalog(context.Background(), testSession(), PlatformCourseRef{ExternalCourseID: "101", ExternalClassID: "202", CPI: "303"})
	if err == nil {
		t.Fatal("超出上限时保存了被截断的完整目录")
	}
}

func TestEmptyChapterCardsAreNotCapabilityFailure(t *testing.T) {
	for _, page := range []string{
		`<script>mArg = "";</script>`,
		`<script>(function(){mArg="";try{mArg=$mArg;}catch(e){}uParse(".ans-cc",null,mArg);})();</script>`,
	} {
		attachments, skipped, err := parseAttachments([]byte(page))
		if err != nil || len(attachments) != 0 || skipped != 0 {
			t.Fatalf("空章节卡片应视为无任务点: %v %d %d", err, len(attachments), skipped)
		}
	}
	if _, _, err := parseAttachments([]byte(`<html>登录已失效</html>`)); err == nil {
		t.Fatal("没有卡片配置的页面仍应失败")
	}
}

func TestCatalogPreservesPlatformHierarchyAndOrder(t *testing.T) {
	catalog, err := parseCourseCatalog(catalogFixture(t), catalogTestRef, 300)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Chapters) != 7 {
		t.Fatalf("目录节点缺失：%d", len(catalog.Chapters))
	}
	chapters := catalog.Chapters
	if !chapters[0].IsGroup || chapters[0].Title != "课程导学" || chapters[0].Number != "1" || !chapters[5].IsGroup || chapters[5].Title != "专题学习" {
		t.Fatalf("平台章标题没有保留：%+v", chapters)
	}
	wantIDs := []string{chapters[0].ExternalID, "900", "100", "700", "50", chapters[5].ExternalID, "800"}
	wantParents := []string{"", chapters[0].ExternalID, "900", "100", chapters[0].ExternalID, "", chapters[5].ExternalID}
	for index, chapter := range chapters {
		if chapter.ExternalID != wantIDs[index] || chapter.ParentExternalID != wantParents[index] || chapter.SortOrder != index {
			t.Fatalf("平台目录顺序或父子关系错位：%d / %+v", index, chapter)
		}
	}
	if chapters[2].Number != "1.1.1" || chapters[2].Title != "学习目标 & 要求" || catalog.Pending["900"] != 2 || catalog.Pending["100"] != 0 {
		t.Fatalf("编号、标题或个人进度串位：%+v / %v", chapters[2], catalog.Pending)
	}
}

func TestCatalogAcceptsEscapedCallbackQuotesAndChecksCPI(t *testing.T) {
	payload := `<input id="cpi" value="303"><div id="cur900" onclick="toOld(&quot;101&quot;,&quot;900&quot;,&quot;202&quot;)" title="学习小节"></div>`
	catalog, err := parseCourseCatalog([]byte(payload), catalogTestRef, 300)
	if err != nil || len(catalog.Chapters) != 1 || catalog.Chapters[0].ExternalID != "900" {
		t.Fatalf("HTML 属性引号没有被正确解码：%+v / %v", catalog, err)
	}
	if _, err := parseCourseCatalog([]byte(strings.Replace(payload, `value="303"`, `value="304"`, 1)), catalogTestRef, 300); err == nil {
		t.Fatal("目录中的个人身份上下文不匹配仍被读取")
	}
}

func TestCatalogRejectsPartialOrConflictingStructure(t *testing.T) {
	payload := string(catalogFixture(t))
	for name, page := range map[string]string{
		"课程归属不一致":  strings.Replace(payload, "toOld('101', '900'", "toOld('102', '900'", 1),
		"节点和入口不一致": strings.Replace(payload, `id="cur900"`, `id="cur901"`, 1),
		"重复小节":     payload + `<div id="cur900" title="重复"></div>`,
		"目录漏项":     payload + `<script>toOld('101','999','202')</script>`,
		"分组缺少标题":   strings.Replace(payload, `<span title="课程导学">课程导学</span>`, `<span></span>`, 1),
		"不明响应":     `<html><p>请重新登录</p></html>`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseCourseCatalog([]byte(page), catalogTestRef, 300); err == nil {
				t.Fatal("异常目录被保存为完整课程")
			}
		})
	}
	if _, err := parseCourseCatalog([]byte(payload), catalogTestRef, 6); err == nil {
		t.Fatal("超过上限后截断了完整目录")
	}
}

func TestCatalogPendingRejectsConflictingOrNestedCounts(t *testing.T) {
	row := htmlx.Parse([]byte(`<div id="cur1"><span class="catalog_points_yi">2</span><div id="cur2"><span class="catalog_points_yi">0</span></div></div>`)).First(func(node *htmlx.Node) bool { return node.Attr("id") == "cur1" })
	if count, known := catalogPendingCount(row); !known || count != 2 {
		t.Fatal("子章节的计数污染了当前章节")
	}
	row = htmlx.Parse([]byte(`<div><span class="catalog_points_yi">0</span><span class="catalog_points_yi">1</span></div>`))
	if _, known := catalogPendingCount(row); known {
		t.Fatal("冲突计数被当成平台完成事实")
	}
}

// TestSavedCatalogPages 用显式提供的本地页面检查真实布局，不读取账号或发起平台请求。
func TestSavedCatalogPages(t *testing.T) {
	directory := os.Getenv("BYEBYEOCS_CATALOG_FIXTURE_DIR")
	if directory == "" {
		t.Skip("未提供本地目录页面")
	}
	paths, err := filepath.Glob(filepath.Join(directory, "*.html"))
	if err != nil || len(paths) == 0 {
		t.Fatal("本地目录页面不存在")
	}
	total, groups, maxDepth := 0, 0, 0
	for index, path := range paths {
		payload, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("本地目录页面无法读取")
		}
		root := htmlx.Parse(payload)
		values := map[string]string{}
		root.Walk(func(node *htmlx.Node) bool {
			if node.Tag == "input" {
				values[node.Attr("id")] = node.Attr("value")
			}
			return true
		})
		ref := PlatformCourseRef{ExternalCourseID: values["courseId"], ExternalClassID: values["clazzId"], CPI: values["cpi"]}
		catalog, err := parseCourseCatalog(payload, ref, 300)
		if err != nil {
			t.Fatalf("页面 %d 目录读取失败：%v", index, err)
		}
		depths := map[string]int{"": 0}
		for _, chapter := range catalog.Chapters {
			parentDepth, exists := depths[chapter.ParentExternalID]
			if !exists {
				t.Fatalf("页面 %d 目录父节点未先出现", index)
			}
			depths[chapter.ExternalID] = parentDepth + 1
			maxDepth = max(maxDepth, parentDepth+1)
			if chapter.IsGroup {
				groups++
			}
		}
		total += len(catalog.Chapters)
	}
	t.Logf("已读取 %d 个本地页面，%d 个目录节点，%d 个分组，最大 %d 层", len(paths), total, groups, maxDepth)
}

func BenchmarkParseCourseCatalog(b *testing.B) {
	var page strings.Builder
	for group := range 16 {
		fmt.Fprintf(&page, `<div class="chapter_unit"><div class="chapter_item"><div class="catalog_num">%d</div><div class="catalog_name">专题</div></div><div class="catalog_level"><ul>`, group+1)
		for chapter := range 16 {
			id := 1000 + group*16 + chapter
			fmt.Fprintf(&page, `<li><div class="chapter_item" id="cur%d" onclick="toOld('101','%d','202')" title="学习小节"><div class="catalog_name"><span class="catalog_sbar">%d.%d</span>学习小节</div><span class="catalog_points_yi">1</span></div></li>`, id, id, group+1, chapter+1)
		}
		page.WriteString(`</ul></div></div>`)
	}
	payload := []byte(page.String())
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for range b.N {
		if _, err := parseCourseCatalog(payload, catalogTestRef, 300); err != nil {
			b.Fatal(err)
		}
	}
}

func TestCatalogSupportsExplicitlyClosedChaptersWithoutLinks(t *testing.T) {
	catalog, err := parseCourseCatalog([]byte(closedChapterCatalogFixture), catalogTestRef, 300)
	if err != nil || len(catalog.Chapters) != 2 {
		t.Fatalf("关闭目录读取失败：%+v/%v", catalog, err)
	}
	closed := catalog.Chapters[1]
	if closed.ExternalID != "702" || !closed.Closed || closed.IsGroup || closed.Number != "1.2" || closed.Title != "关闭小节" {
		t.Fatalf("关闭小节身份或状态丢失：%+v", closed)
	}
	if _, known := catalog.Pending["702"]; known {
		t.Fatal("关闭被当成已完成")
	}
	for name, page := range map[string]string{
		"关闭节点入口冲突": strings.Replace(closedChapterCatalogFixture, `<div class="catalog_state icon-bukaifang">`, `<a onclick="toOld('101','701','202')">错误入口</a><div class="catalog_state icon-bukaifang">`, 1),
		"缺少关闭证据":   strings.Replace(closedChapterCatalogFixture, "icon-bukaifang", "", 1),
		"缺少关闭取值":   strings.Replace(closedChapterCatalogFixture, "已关闭", "状态未知", 1),
		"缺少课程上下文":  strings.Replace(closedChapterCatalogFixture, `<input id="courseId" value="101">`, "", 1),
		"课程上下文冲突":  strings.Replace(closedChapterCatalogFixture, `id="clazzId" value="202"`, `id="clazzId" value="999"`, 1),
		"身份上下文缺失":  strings.Replace(closedChapterCatalogFixture, `<input id="cpi" value="303">`, "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseCourseCatalog([]byte(page), catalogTestRef, 300); err == nil {
				t.Fatal("缺少可信依据仍接受无入口小节")
			}
		})
	}
}

func TestCourseCoverNormalizesTrustedURLs(t *testing.T) {
	platform, _ := NewPlatform(Options{ReadOnlyEnabled: true})
	for _, source := range []string{"http://p.ananas.chaoxing.com/cover.jpg", "//p.ananas.chaoxing.com/cover.jpg"} {
		if platform.normalizeCoverURL(source) != "https://p.ananas.chaoxing.com/cover.jpg" {
			t.Fatal("没有将可信封面升级为HTTPS")
		}
	}
	for _, source := range []string{
		"https://chaoxing.com.evil.test/a.jpg", "https://127.0.0.1/a.jpg", "http://p.ananas.chaoxing.com:80/a.jpg",
		"data:image/png;base64,AAAA", "https://user:pass@p.ananas.chaoxing.com/a.jpg", "https://p.ananas.chaoxing.com/a.jpg#fragment",
	} {
		if platform.normalizeCoverURL(source) != "" {
			t.Fatalf("不可信封面未拒绝：%s", source)
		}
	}
}

func TestCoverRejectsMalformedAndOversizedImages(t *testing.T) {
	for _, payload := range [][]byte{
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		[]byte(`<html>平台登录页</html>`), []byte("broken"), bytes.Repeat([]byte{'x'}, maxCoverSourceBytes+1),
		coverPNG(t, 4100, 1), coverPNG(t, 2100, 2100),
	} {
		if _, err := normalizeCourseCover(payload); err == nil {
			t.Fatal("不支持或超限图片被当作有效封面")
		}
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, strings.Repeat("x", 100))
	}))
	defer server.Close()
	if _, err := testAdapter(t, server).FetchCourseCover(context.Background(), server.URL+"/denied"); err == nil {
		t.Fatal("被拒绝的图片请求未失败")
	}
}

func TestResourceCacheExpiryAndConcurrentMiss(t *testing.T) {
	platform, _ := NewPlatform(Options{})
	var calls atomic.Int32
	gate := make(chan struct{})
	var wait sync.WaitGroup
	for range 12 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			indexes, err := platform.cachedCardIndexes(context.Background(), "key", func() ([]int, error) {
				calls.Add(1)
				<-gate
				return []int{0, 2}, nil
			})
			if err != nil || len(indexes) != 2 {
				t.Errorf("合并读取失败：%v %v", indexes, err)
			}
		}()
	}
	close(gate)
	wait.Wait()
	if calls.Load() != 1 {
		t.Fatalf("并发回源未合并：%d", calls.Load())
	}
	platform.resourceCache.mu.Lock()
	entry := platform.resourceCache.entries["key"]
	entry.expires = time.Now().Add(-time.Second)
	platform.resourceCache.entries["key"] = entry
	platform.resourceCache.mu.Unlock()
	indexes, err := platform.cachedCardIndexes(context.Background(), "key", func() ([]int, error) {
		calls.Add(1)
		return []int{0, 1, 2}, nil
	})
	if err != nil || calls.Load() != 2 || len(indexes) != 3 {
		t.Fatal("到期后没有刷新目录")
	}
	// 返回数组不能修改缓存内存。
	indexes[0] = 31
	indexes, _ = platform.cachedCardIndexes(context.Background(), "key", nil)
	if indexes[0] != 0 {
		t.Fatal("调用者修改了共享缓存")
	}
}

func TestEmptyCatalogRequiresMatchingContext(t *testing.T) {
	ref := PlatformCourseRef{ExternalCourseID: "101", ExternalClassID: "202", CPI: "303"}
	page := `<input id="courseId" value="101"><input id="clazzId" value="202"><input id="cpi" value="303"><div class="nodata"><p>暂无章节内容</p></div>`
	if !emptyCourseCatalog(htmlx.Parse([]byte(page)), ref) {
		t.Fatal("已核对课程的空目录没有识别")
	}
	ref.CPI = "304"
	if emptyCourseCatalog(htmlx.Parse([]byte(page)), ref) || emptyCourseCatalog(htmlx.Parse([]byte(`<div class="nodata">暂无章节内容</div>`)), ref) {
		t.Fatal("缺少或不匹配的课程上下文被当成空目录")
	}
	for _, payload := range []string{`mArg={broken}`, `mArg="";mArg={broken}`, `mArg=$mArg;`, `mArg="";mArg=$mArg;mArg={broken}`, `mArg={"unexpected":true};`, `<html>mArg 读取失败</html>`} {
		if _, _, err := parseAttachments([]byte(payload)); err == nil {
			t.Fatalf("损坏的配置被当成空章节：%s", payload)
		}
	}
}
