package chaoxing

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
)

// 夹具保留真实平台字体子集，文本只由已收录字形组成，用于校验解码与属性还原。
func TestSecretFontDecodesTextAndAriaLabels(t *testing.T) {
	payload, err := os.ReadFile("testdata/secretfont-page.html")
	if err != nil {
		t.Fatal(err)
	}
	decoder, err := newSecretFontDecoder(payload)
	if err != nil {
		t.Fatal(err)
	}
	root := parseHTMLDocument(payload)
	if err := rewriteSecretText(root, decoder); err != nil {
		t.Fatal(err)
	}
	visible := htmlNodeText(root)
	if !strings.Contains(visible, "指的性目含") {
		t.Fatalf("题干没有解码: %s", visible)
	}
	var aria string
	root.walk(func(node *htmlNode) bool {
		if node.hasClass("font-cxsecret") && node.attr("aria-label") != "" {
			aria = node.attr("aria-label")
			return false
		}
		return true
	})
	if aria != "A 指的性目含" {
		t.Fatalf("选项属性没有解码: %q", aria)
	}
}

// 索引里没有的字形必须整体失败，不能生成可疑题干。
func TestSecretFontRejectsUnknownGlyph(t *testing.T) {
	payload := []byte(`<html><head><style id="cxSecretStyle">@font-face{src:url('data:application/font-ttf;base64,AAEAAAAMAIAAAwBAQkFTRRuOGNgAAGVEAAAA5E9TLzKUGwCtAAABSAAAAGBWT1JHUavDeAAAZigAAAN0Y21hcKhDeaMAAAKEAAAB+GdseWZkJWTVAAAGMAAATrhoZWFkBmbCYQAAAMwAAAA2aGhlYQzu/tUAAAEEAAAAJGhtdHgNsQq2AAABqAAAANpsb2NhAA80uAAABHwAAAG0bWF4cACWASsAAAEoAAAAIG5hbWWAs0JrAABU6AAAEDlwb3N0/4YAMgAAZSQAAAAgAAEAAAABAAACDa/ZXw889QADA+gAAAAAz87zegAAAADP+IsO/Bj76AtwBxAAAAADAAIAAQAAAAAAAQAAA3D/iAH0A+j8GPtjC3AAAQAAAAAAAAAAAAAAAAAAAAEAAQAAAGwBKwApAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEA9wBXgAFAAgCigJYAAAASwKKAlgAAAFeADIBRQAAAgsEAAAAAAAAACAAAAMq3zwQAAAAFgAAAABBREJFAYAAAf//A3D/iAH0BDEBLmAGAQcAAAAAAh8C3QAAACAABgPoAGQAOwA+ACkAZQA6ADIAOgBsABYAJQAeABoAJQAiAB0ANAA3ACsAQwAwACsAMQAkAFwAHgBOACUAJgAnADkAJwAjACsAOQBIACQAKAApACIARgAkACwAUgA4ACUAKQA6ACUAKQAqACUAIAArAC0AVQApACcALAAoACUAHAAjACMAJQAnAC0AKAAsACsAOgAlAFwAowAyACIAKQAbACkAJwA0ACgAKgArAF0APwAYACkAJgAwADcAMAArAC0AMAApACwAMgAsACgAMgAnACsAUgAiACQAOAAlAAAAAAABAAMAAQAAAAwABAHsAAAATABAAAUADFA9UNBVRVVJVVJVVFVWVV1VYlVrVXdVe1WBVYNViFWXVZlVm1WmVapVrVW2VbpVvFXHVg1WFlbAXVRmdW4nb8Z8x4PIivSSnJYjAAEAAFBQUVBVRFVHVUtVVFVWVVhVYFVoVW5VeVV9VYNVhVWLVZlVm1WeVahVrFWvVbhVvFXHVg1WFlbAXVRmdW4nb8Z8x4PIivSSnJYj//8AAFA9UNBVRFVHVUtVVFVWVVhVYFVoVW5VeVV9VYNVhVWLVZlVm1WeVahVrFWvVbhVvFXHVg1WFlbAXVRmdW4nb8Z8x4PIivSSnJYj'));}</style></head><body><p>\ue000</p></body></html>`)
	if _, err := newSecretFontDecoder(payload); err == nil {
		t.Fatal("无效字体验证失败")
	}
}

// 未作答页面含有“重做”“查看正确答案”“已完成”等模板文字，不能被判定为已提交。
func TestWorkPageConfirmedSubmittedMarkers(t *testing.T) {
	for _, page := range []string{
		"做作业 提交 重做 作业详情 剩余次数",
		"查看正确答案 重做 作业详情 本页已完成",
		"我的答案入口 剩余作答次数 已完成章节",
		"章节已完成 未提交",
	} {
		if workPageConfirmedSubmitted(page) {
			t.Fatalf("未作答页面被判定为已提交: %s", page)
		}
		if workPageAppearsSubmitted(page) {
			t.Fatalf("未作答页面被判定为已提交: %s", page)
		}
	}
	submitted := "查看已批阅作业 本次成绩 100 分 我的答案 A 正确答案 A 已完成"
	if !workPageConfirmedSubmitted(submitted) {
		t.Fatal("已提交页面未识别")
	}
	if workPageConfirmedSubmitted("本次成绩 85 分") {
		t.Fatal("只有成绩模板不能判定为已提交")
	}
	if !workPageConfirmedSubmitted("本次成绩 85 分 我的答案 A 正确答案 B") {
		t.Fatal("带答案的成绩页未识别")
	}
	if !workPageConfirmedSubmitted("查看已批阅作业 已完成 第1次作答 本次成绩 100 分 我的答案： ABCD 20.0 分") {
		t.Fatal("不公布正确答案但含我的答案与本次成绩的已批阅页未识别")
	}
	if !workPageConfirmedSubmitted("我的答案 A 正确答案 A") {
		t.Fatal("批阅试卷未识别")
	}
	// 只有标签没有具体值时仍属于未作答模板，不能判为已提交。
	if workPageConfirmedSubmitted("我的答案 正确答案 查看已批阅作业") {
		t.Fatal("无结果值的标签被判定为已提交")
	}
	if workPageConfirmedSubmitted("本次成绩 100 分 我的答案： 未作答") {
		t.Fatal("我的答案无具体取值时不应判为已提交")
	}
	if workPageConfirmedSubmitted("本次成绩 0 分 我的答案： 未作答 0.0 分 第2题") {
		t.Fatal("未作答后紧跟分值或题号时不应误判为已提交")
	}
	if workPageConfirmedSubmitted("本次成绩 0 分 我的答案： 0.0分") {
		t.Fatal("空我的答案后紧跟题目分值时不应误判为已提交")
	}
	if workPageConfirmedSubmitted("本次成绩 0 分 我的答案： 正确答案： A") {
		t.Fatal("空我的答案后紧跟正确答案标签时不应误判为已提交")
	}
}

// 平台不同课程使用过 cxSecretStyle 变体或没有 id 的样式块；
// 内联字体仍必须能解码，外部字体地址仍然拒绝。
func TestSecretFontStyleBlockVariants(t *testing.T) {
	base, err := os.ReadFile("testdata/secretfont-page.html")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		old    string
		repl   string
		wantOK bool
	}{
		{"后缀变体", `id="cxSecretStyle"`, `id="cxSecretStyle2"`, true},
		{"无 id 样式块", `id="cxSecretStyle"`, ``, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := strings.Replace(string(base), tc.old, tc.repl, 1)
			decoder, err := newSecretFontDecoder([]byte(page))
			if tc.wantOK && err != nil {
				t.Fatalf("内联字体未被识别: %v", err)
			}
			if tc.wantOK {
				root := parseHTMLDocument([]byte(page))
				if err := rewriteSecretText(root, decoder); err != nil {
					t.Fatalf("变体样式块解码失败: %v", err)
				}
			}
		})
	}

	external := []byte(`<html><head><style type="text/css">@font-face{font-family:x;src:url('https://example.test/font.ttf')}</style></head><body><p class="font-cxsecret">x</p></body></html>`)
	if _, err := newSecretFontDecoder(external); err == nil {
		t.Fatal("外部字体地址不应被当作内联字体")
	}
}

// 字体位于外部样式表时，必须从同域样式与字体文件恢复解码，而不是直接转人工。
func TestSecretFontLoadsExternalStylesheetFont(t *testing.T) {
	page, err := os.ReadFile("testdata/secretfont-page.html")
	if err != nil {
		t.Fatal(err)
	}
	text := string(page)
	start := strings.Index(strings.ToLower(text), "<style id=\"cxsecretstyle\"")
	if start < 0 {
		t.Fatal("夹具缺少内联字体样式")
	}
	end := strings.Index(text[start:], "</style>")
	if end < 0 {
		t.Fatal("夹具样式块未闭合")
	}
	style := text[start : start+end+len("</style>")]
	encoded := secretFontBase64.FindStringSubmatch(style)
	if len(encoded) != 2 {
		t.Fatal("夹具缺少内联字体数据")
	}
	font, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(encoded[1])), ""))
	if err != nil {
		t.Fatal(err)
	}
	css := `@font-face{font-family:cx;src:url('/font.ttf') format('truetype')}`
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/font.css":
			io.WriteString(w, css)
		case "/font.ttf":
			w.Write(font)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	platform := testAdapter(t, server)
	pageURL, err := url.Parse(server.URL + "/work")
	if err != nil {
		t.Fatal(err)
	}
	stripped := text[:start] + `<link rel="stylesheet" href="/font.css">` + text[start+end+len("</style>"):]
	restored, hasFont := platform.ensureSecretFont(context.Background(), []byte(stripped), pageURL)
	if !hasFont {
		t.Fatal("外部样式字体没有被识别")
	}
	if secretFontStyleBlock(restored) == nil {
		t.Fatal("外部样式字体没有被内联")
	}
	decoder, err := newSecretFontDecoder(restored)
	if err != nil {
		t.Fatalf("恢复后的字体无法解码: %v", err)
	}
	root := parseHTMLDocument(restored)
	if err := rewriteSecretText(root, decoder); err != nil {
		t.Fatalf("恢复后的页面无法解码: %v", err)
	}
	if !strings.Contains(htmlNodeText(root), "指的性目含") {
		t.Fatal("恢复后的页面题干不正确")
	}
}

func TestSecretFontLoadsImportedCSSAndRetriesFontSources(t *testing.T) {
	font := testSecretReferenceFont(t, map[rune]rune{0xe101: '龘'})
	var mu sync.Mutex
	requests := map[string]int{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Error("静态字体请求携带了会话")
		}
		mu.Lock()
		requests[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/css/main.css":
			io.WriteString(w, `@import "./nested.css" screen;`)
		case "/css/nested.css":
			io.WriteString(w, `@import url("main.css");@font-face{font-family:cxsecret;src:url('../fonts/unsupported.woff2') format('woff2'),url('../fonts/quiz.ttf') format('truetype')}`)
		case "/fonts/unsupported.woff2":
			io.WriteString(w, "wOF2-unavailable-font")
		case "/fonts/quiz.ttf":
			w.Write(font)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	platform := testAdapter(t, server)
	base, _ := url.Parse(server.URL + "/work")
	// 无效的早期内联样式不能遮住后来从 @import 恢复的可用字体。
	payload := []byte(`<html><head><style id="cxSecretStyle">@font-face{src:url('data:font/woff2;base64,d09GMgAAAAAAAAAAAA==')}</style><link rel="stylesheet" href="/css/main.css"></head><body><p class="font-cxsecret">&#xe101;</p></body></html>`)
	restored, hasFont := platform.ensureSecretFont(context.Background(), payload, base)
	if !hasFont {
		t.Fatal("未恢复导入样式中的字体")
	}
	decoder, err := newSecretFontDecoder(restored)
	if err != nil {
		t.Fatal(err)
	}
	root := parseHTMLDocument(restored)
	if err := rewriteSecretText(root, decoder); err != nil {
		t.Fatal(err)
	}
	if got := htmlNodeText(root); got != "龘" {
		t.Fatalf("未恢复题面: %q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, path := range []string{"/css/main.css", "/css/nested.css", "/fonts/unsupported.woff2", "/fonts/quiz.ttf"} {
		if requests[path] != 1 {
			t.Errorf("资源未读取或发生循环请求: %s=%d", path, requests[path])
		}
	}
}

func TestSecretFontRejectsUnrelatedInterfaceFont(t *testing.T) {
	interfaceFont := testSecretReferenceFont(t, map[rune]rune{'崤': '崤', ' ': ' '})
	questionFont := testSecretReferenceFont(t, map[rune]rune{'崤': '龘'})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fonts.css":
			fmt.Fprint(w, `@font-face{font-family:interface;src:url('/interface.ttf')}@font-face{font-family:question;src:url('/question.ttf')}`)
		case "/interface.ttf":
			w.Write(interfaceFont)
		case "/question.ttf":
			w.Write(questionFont)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	platform := testAdapter(t, server)
	base, _ := url.Parse(server.URL + "/work")
	payload := []byte(`<html><head><link rel="stylesheet" href="/fonts.css"></head><body><p class="font-cxsecret"> 崤 </p></body></html>`)
	restored, hasFont := platform.ensureSecretFont(context.Background(), payload, base)
	if !hasFont {
		t.Fatal("未找到题面字体")
	}
	decoder, err := newSecretFontDecoder(restored)
	if err != nil {
		t.Fatal(err)
	}
	root := parseHTMLDocument(restored)
	if err := rewriteSecretText(root, decoder); err != nil {
		t.Fatal(err)
	}
	if got := htmlNodeText(root); got != "龘" {
		t.Fatalf("误用了界面字体: %q", got)
	}
}

// 特征表用同一字体生成后必须能稳定还原字形，保证兜底路径可回归。
func TestSecretFeatureTableRoundTrip(t *testing.T) {
	payload, err := os.ReadFile("testdata/secretfont-page.html")
	if err != nil {
		t.Fatal(err)
	}
	fontBytes, err := secretFontBytes(payload)
	if err != nil {
		t.Fatal(err)
	}
	font, err := parseSecretFont(fontBytes)
	if err != nil {
		t.Fatal(err)
	}
	chars := make([]rune, 0, 5)
	for code := range font.cmap {
		chars = append(chars, code)
		if len(chars) == 5 {
			break
		}
	}
	tableBytes, err := BuildSecretFeatureTable(fontBytes, chars)
	if err != nil {
		t.Fatal(err)
	}
	table, err := parseSecretFeatureTable(tableBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, char := range chars {
		gid, found := font.cmap[char]
		if !found {
			t.Fatalf("字体缺少 %c", char)
		}
		feature, ok := secretGlyphFeature(font, gid)
		if !ok {
			t.Fatalf("字形 %c 没有特征", char)
		}
		result := table.match(feature, secretFeatureMargin)
		if !result.found || result.glyph != char {
			t.Fatalf("兜底匹配错误: 期望 %c 实际 %c/%v", char, result.glyph, result.found)
		}
	}
}

// 旧签名索引缺失时由原版轮廓接管；没有可信参考时不能猜字。
func TestSecretFontDecoderFallsBackToReference(t *testing.T) {
	payload, err := os.ReadFile("testdata/secretfont-page.html")
	if err != nil {
		t.Fatal(err)
	}
	decoder, err := newSecretFontDecoder(payload)
	if err != nil {
		t.Fatal(err)
	}
	decoder.index = map[string]rune{}
	code := rune('崤')
	got, status := decoder.resolve(code)
	if status != glyphResolved || got != '指' {
		t.Fatalf("没有由原版轮廓还原: %c/%v", got, status)
	}
	decoder.cache = map[rune]rune{}
	decoder.reference = nil
	if _, status := decoder.resolve(code); status == glyphResolved {
		t.Fatal("没有可信参考时不应命中")
	}
	if _, err := decoder.decodeText(string(code)); err == nil {
		t.Fatal("无法解码时必须返回错误")
	}
}

func TestSecretFontReferenceOverridesIncorrectLegacyLabels(t *testing.T) {
	mappings := map[rune]rune{0xe101: '光', 0xe102: '格', 0xe103: '借'}
	font := testSecretReferenceFont(t, mappings)
	decoder, err := newSecretFontDecoder(inlineSecretFontPayload(nil, font))
	if err != nil {
		t.Fatal(err)
	}
	decoder.index = map[string]rune{}
	wrong := map[rune]rune{'光': '凫', '格': '质', '借': '惜'}
	for code, value := range mappings {
		signature, err := decoder.font.signature(decoder.font.cmap[code])
		if err != nil {
			t.Fatal(err)
		}
		decoder.index[signature] = wrong[value]
		got, status := decoder.resolve(code)
		if status != glyphResolved || got != value {
			t.Fatalf("旧标签覆盖了原版轮廓: %c/%v", got, status)
		}
	}
}

func TestSecretFontInvalidLocaIsNotWhitespace(t *testing.T) {
	font := testSecretReferenceFont(t, map[rune]rune{0xe101: '龘'})
	decoder, err := newSecretFontDecoder(inlineSecretFontPayload(nil, font))
	if err != nil {
		t.Fatal(err)
	}
	gid := decoder.font.cmap[0xe101]
	invalid := uint32(len(decoder.font.glyf) + 8)
	decoder.font.loca[gid] = invalid
	decoder.font.loca[gid+1] = invalid
	if _, status := decoder.resolve(0xe101); status == glyphEmpty || status == glyphResolved {
		t.Fatal("损坏字形被当成空白或已解码")
	}
	if _, err := decoder.decodeText("\ue101"); err == nil {
		t.Fatal("使用损坏轮廓必须失败")
	}
}

func TestSecretFontCmap12RejectsInvalidUnicodeAndZeroGlyph(t *testing.T) {
	for _, group := range [][3]uint32{{0xfffffff0, 0xffffffff, 1}, {0xd800, 0xd801, 1}, {0xe100, 0xe100, 0}} {
		data := make([]byte, 28)
		binary.BigEndian.PutUint16(data, 12)
		binary.BigEndian.PutUint32(data[4:], 28)
		binary.BigEndian.PutUint32(data[12:], 1)
		for index, value := range group {
			binary.BigEndian.PutUint32(data[16+4*index:], value)
		}
		mapping := map[rune]uint16{}
		if err := parseSecretFontCmap12(data, 0, mapping); err != nil {
			t.Fatal(err)
		}
		if len(mapping) != 0 {
			t.Fatalf("非法 Unicode 或 .notdef 被接受: %+v", mapping)
		}
	}
}

func TestSecretFontTriesSupportedSourceAfterUnsupportedFormat(t *testing.T) {
	font := testSecretReferenceFont(t, map[rune]rune{0xe101: '龘'})
	payload := inlineSecretFontPayload(nil, font)
	payload = bytes.Replace(payload, []byte("src:url("), []byte("src:url('data:font/woff2;base64,d09GMgAAAAAAAAAAAA=='),url("), 1)
	decoder, err := newSecretFontDecoder(payload)
	if err != nil {
		t.Fatal(err)
	}
	decoder.index = map[string]rune{}
	if got, err := decoder.decodeText("\ue101"); err != nil || got != "龘" {
		t.Fatalf("未回退到可解析字体源: %q/%v", got, err)
	}
}

func TestSecretFontReferenceDecodesUnseenGlyphsAndPermutedCodes(t *testing.T) {
	// 这些字不来自已抓取课程；字体由原版轮廓生成，码点每次置换。
	for _, mappings := range []map[rune]rune{
		{0xe101: '龘', 0xe102: '䨻', 0x5d24: '𠮷'},
		{0xe101: '𠮷', 0xe102: '龘', 0x5d24: '䨻'},
	} {
		font := testSecretReferenceFont(t, mappings)
		decoder, err := newSecretFontDecoder(inlineSecretFontPayload([]byte(`<p class="font-cxsecret"></p>`), font))
		if err != nil {
			t.Fatal(err)
		}
		decoder.index = map[string]rune{}
		for code, want := range mappings {
			got, err := decoder.decodeText(string(code))
			if err != nil || got != string(want) {
				t.Fatalf("%U: 得到 %q/%v，期望 %c", code, got, err, want)
			}
		}
	}
}

func TestSecretFontReferenceNormalizesStandardAliases(t *testing.T) {
	for input, want := range map[rune]rune{'⻔': '门', '⺠': '民', '⻓': '长', '㆔': '三', '⼀': '一'} {
		if got := normalizeSecretReferenceRune(input); got != want {
			t.Errorf("%c -> %c，期望 %c", input, got, want)
		}
	}
	for _, code := range []rune{'Ａ', 'A', '一', '—', 'O', '0'} {
		if got := normalizeSecretReferenceRune(code); got != code {
			t.Errorf("不应归并不同符号 %c -> %c", code, got)
		}
	}
}

func TestSecretFontReferenceRejectsDifferentBoundaries(t *testing.T) {
	outline := secretOutline{{{0, 0}, {400, 0}, {400, 400}, {0, 400}}}
	rotated := secretOutline{{{400, 400}, {400, 0}, {0, 0}, {0, 400}}}
	if !secretOutlinesNear(outline, rotated) {
		t.Fatal("起点和方向改变不应影响同一轮廓")
	}
	withNotch := secretOutline{{{0, 0}, {400, 0}, {400, 400}, {0, 400}, {0, 240}, {100, 200}, {0, 160}}}
	if secretOutlinesNear(outline, withNotch) {
		t.Fatal("包围盒相同但笔画不同的字形不能命中")
	}
	if secretOutlinesNear(outline, secretOutline{outline[0], outline[0]}) {
		t.Fatal("重复轮廓不能复用同一条笔画")
	}
}

func TestSecretFontReferenceRejectsDistinctUnicodeAliases(t *testing.T) {
	ref := secretReference()
	if ref == nil {
		t.Fatal("缺少内置轮廓库")
	}
	var entry secretReferenceEntry
	for _, candidate := range ref.entries {
		if candidate.code == '龘' {
			entry = candidate
			break
		}
	}
	if entry.gid == 0 {
		t.Fatal("缺少罕用字参考")
	}
	copyEntry := entry
	copyEntry.code = 'A'
	key := secretReferenceKey{entry.contours, secretReferenceBoundsKey(entry.bounds)}
	table := &secretFontReference{font: ref.font, entries: []secretReferenceEntry{entry, copyEntry}, buckets: map[secretReferenceKey][]int{key: {0, 1}}}
	result := table.match(ref.font, entry.gid)
	if result.found || !result.ambiguous {
		t.Fatal("两个不同字符共用轮廓时必须保留歧义")
	}
}

func TestSecretFontReferenceConcurrentDecoding(t *testing.T) {
	payload, err := os.ReadFile("testdata/secretfont-page.html")
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			decoder, err := newSecretFontDecoder(payload)
			if err != nil {
				t.Error(err)
				return
			}
			decoder.index = map[string]rune{}
			got, err := decoder.decodeText("崤崥崦崧崨")
			if err != nil || got != "指的性目含" {
				t.Errorf("并发解码不一致: %q/%v", got, err)
			}
		})
	}
	group.Wait()
}

func TestSecretFontReferenceCacheIsBounded(t *testing.T) {
	ref := secretReference()
	if ref == nil {
		t.Fatal("缺少参考库")
	}
	table := &secretFontReference{font: ref.font, entries: ref.entries, buckets: ref.buckets}
	table.cache.values = map[string]secretReferenceMatch{}
	for index := range maxSecretReferenceCache {
		key := fmt.Sprint(index)
		table.cache.keys = append(table.cache.keys, key)
		table.cache.values[key] = secretReferenceMatch{}
	}
	gid, err := ref.font.GlyphIndex(nil, '龘')
	if err != nil || gid == 0 {
		t.Fatal("参考字体缺少罕用字")
	}
	result := table.matchCached(ref.font, uint16(gid), "新签名")
	if !result.found || result.glyph != '龘' {
		t.Fatal("缓存替换没有正常解码")
	}
	if len(table.cache.values) != maxSecretReferenceCache || len(table.cache.keys) != maxSecretReferenceCache {
		t.Fatal("共享缓存超过容量")
	}
	if _, ok := table.cache.values["0"]; ok {
		t.Fatal("没有淘汰旧缓存")
	}
}

func TestSecretFontReferenceIgnoresUnusedInvalidGlyph(t *testing.T) {
	font := testSecretReferenceFont(t, map[rune]rune{0xe101: '龘'})
	cmap := testSecretFontTable(font, "cmap")
	// 额外组指向不存在的 GID；实际题面没有使用该码点。
	binary.BigEndian.PutUint32(cmap[12+12:], 2)
	binary.BigEndian.PutUint32(cmap[12+4:], 40)
	cmap = append(cmap, make([]byte, 12)...)
	binary.BigEndian.PutUint32(cmap[40:], 0xe102)
	binary.BigEndian.PutUint32(cmap[44:], 0xe102)
	binary.BigEndian.PutUint32(cmap[48:], 65535)
	font = testReplaceSecretFontTable(font, "cmap", cmap)
	decoder, err := newSecretFontDecoder(inlineSecretFontPayload(nil, font))
	if err != nil {
		t.Fatal(err)
	}
	decoder.index = map[string]rune{}
	if got, err := decoder.decodeText("\ue101"); err != nil || got != "龘" {
		t.Fatalf("未使用字形阻断题面: %q/%v", got, err)
	}
	if _, err := decoder.decodeText("\ue102"); err == nil {
		t.Fatal("实际使用的损坏字形必须失败")
	}
	if _, err := decoder.decodeText("\ue103"); err == nil {
		t.Fatal("字体未覆盖的私用码点必须失败")
	}
}

func TestSecretFontRewritePreservesPlainTextOutsideFontScope(t *testing.T) {
	payload, err := os.ReadFile("testdata/secretfont-page.html")
	if err != nil {
		t.Fatal(err)
	}
	payload = bytes.Replace(payload, []byte("</body>"), []byte(`<p id="plain">崤</p><script>\ue999</script></body>`), 1)
	decoder, err := newSecretFontDecoder(payload)
	if err != nil {
		t.Fatal(err)
	}
	root := parseHTMLDocument(payload)
	if err := rewriteSecretText(root, decoder); err != nil {
		t.Fatal(err)
	}
	plain := root.first(func(node *htmlNode) bool { return node.attr("id") == "plain" })
	if plain == nil || htmlNodeText(plain) != "崤" {
		t.Fatal("无关明文被字体映射改写")
	}
}

func TestSecretFontInlineWOFFAndUnicodeCmap(t *testing.T) {
	font := testSecretReferenceFont(t, map[rune]rune{0xe101: '龘'})
	cmap := testSecretFontTable(font, "cmap")
	binary.BigEndian.PutUint16(cmap[4:], 0)
	binary.BigEndian.PutUint16(cmap[6:], 4)
	font = testReplaceSecretFontTable(font, "cmap", cmap)
	woff := testSecretFontWOFF(font)
	decoder, err := newSecretFontDecoder(inlineSecretFontPayload(nil, woff))
	if err != nil {
		t.Fatal(err)
	}
	decoder.index = map[string]rune{}
	if got, err := decoder.decodeText("\ue101"); err != nil || got != "龘" {
		t.Fatalf("内联 WOFF/Unicode cmap 解码失败: %q/%v", got, err)
	}
}

func TestSecretFontReferenceArtifactIsValidAndReproducible(t *testing.T) {
	ref := secretReference()
	if ref == nil || len(ref.entries) < 40000 {
		t.Fatal("完整字符参考未载入")
	}
	if len(ref.data) > 24<<20 {
		t.Fatalf("参考数据超出内存预算: %d", len(ref.data))
	}
	fontLength := int(binary.LittleEndian.Uint32(ref.data[4:8]))
	sourceFont := ref.data[12 : 12+fontLength]
	result, err := BuildSecretFontReference(sourceFont)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, err := parseSecretFontReference(result)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rebuilt.data, ref.data) {
		t.Fatal("相同原版字体生成的参考载荷不一致")
	}
	again, err := BuildSecretFontReference(sourceFont)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, result) {
		t.Fatal("同一环境下重复构建的压缩参考库不一致")
	}
	broken := bytes.Clone(secretReferenceData)
	broken[len(broken)-5] ^= 1
	if _, err := parseSecretFontReference(broken); err == nil {
		t.Fatal("损坏参考库未被拒绝")
	}
}

// 用参考字体中的罕用字轮廓构造小型 TrueType 字体，重新分配随机码点。
// 夹具无需系统字体，不增加额外字体文件，也不复用被测解码结果作为标签。
func testSecretReferenceFont(t *testing.T, mappings map[rune]rune) []byte {
	t.Helper()
	ref := secretReference()
	if ref == nil {
		t.Fatal("缺少原版字体参考")
	}
	codes := make([]rune, 0, len(mappings))
	for code := range mappings {
		codes = append(codes, code)
	}
	sort.Slice(codes, func(i, j int) bool { return codes[i] < codes[j] })
	n := len(codes) + 1
	head, hhea, maxp := make([]byte, 54), make([]byte, 36), make([]byte, 32)
	binary.BigEndian.PutUint32(head, 0x00010000)
	binary.BigEndian.PutUint32(head[12:], 0x5f0f3cf5)
	binary.BigEndian.PutUint16(head[18:], 4000)
	binary.BigEndian.PutUint16(head[50:], 1)
	binary.BigEndian.PutUint32(hhea, 0x00010000)
	binary.BigEndian.PutUint16(hhea[34:], uint16(n))
	binary.BigEndian.PutUint32(maxp, 0x00010000)
	binary.BigEndian.PutUint16(maxp[4:], uint16(n))
	loca, hmtx := make([]byte, (n+1)*4), make([]byte, n*4)
	for i := range n {
		binary.BigEndian.PutUint16(hmtx[i*4:], 4000)
	}
	cmap := make([]byte, 28+len(codes)*12)
	binary.BigEndian.PutUint16(cmap[2:], 1)
	binary.BigEndian.PutUint16(cmap[4:], 3)
	binary.BigEndian.PutUint16(cmap[6:], 10)
	binary.BigEndian.PutUint32(cmap[8:], 12)
	binary.BigEndian.PutUint16(cmap[12:], 12)
	binary.BigEndian.PutUint32(cmap[16:], uint32(len(cmap)-12))
	binary.BigEndian.PutUint32(cmap[24:], uint32(len(codes)))
	var glyf bytes.Buffer
	for index, code := range codes {
		gid, err := ref.font.GlyphIndex(nil, mappings[code])
		if err != nil || gid == 0 {
			t.Fatalf("原版字体缺少 %U", mappings[code])
		}
		outline, err := secretReferenceOutline(ref.font, uint16(gid))
		if err != nil {
			t.Fatal(err)
		}
		bbox := secretOutlineBox(outline)
		binary.Write(&glyf, binary.BigEndian, int16(len(outline)))
		for _, value := range []int16{bbox.minX, -bbox.maxY, bbox.maxX, -bbox.minY} {
			binary.Write(&glyf, binary.BigEndian, value)
		}
		var points []secretOutlinePoint
		for _, contour := range outline {
			points = append(points, contour...)
			binary.Write(&glyf, binary.BigEndian, uint16(len(points)-1))
		}
		binary.Write(&glyf, binary.BigEndian, uint16(0))
		for range points {
			glyf.WriteByte(1)
		}
		last := int16(0)
		for _, p := range points {
			binary.Write(&glyf, binary.BigEndian, p.x-last)
			last = p.x
		}
		last = 0
		for _, p := range points {
			y := -p.y
			binary.Write(&glyf, binary.BigEndian, y-last)
			last = y
		}
		binary.BigEndian.PutUint32(loca[(index+2)*4:], uint32(glyf.Len()))
		at := 28 + index*12
		binary.BigEndian.PutUint32(cmap[at:], uint32(code))
		binary.BigEndian.PutUint32(cmap[at+4:], uint32(code))
		binary.BigEndian.PutUint32(cmap[at+8:], uint32(index+1))
	}
	post := make([]byte, 32)
	binary.BigEndian.PutUint32(post, 0x00030000)
	name := make([]byte, 6)
	binary.BigEndian.PutUint16(name[4:], 6)
	return testBuildSecretSFNT(map[string][]byte{"head": head, "hhea": hhea, "maxp": maxp, "loca": loca, "hmtx": hmtx, "glyf": glyf.Bytes(), "cmap": cmap, "post": post, "name": name})
}

func testBuildSecretSFNT(tables map[string][]byte) []byte {
	tags := make([]string, 0, len(tables))
	for tag := range tables {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	data := make([]byte, 12+16*len(tags))
	binary.BigEndian.PutUint32(data, 0x00010000)
	binary.BigEndian.PutUint16(data[4:], uint16(len(tags)))
	for index, tag := range tags {
		position := 12 + index*16
		copy(data[position:], tag)
		binary.BigEndian.PutUint32(data[position+8:], uint32(len(data)))
		binary.BigEndian.PutUint32(data[position+12:], uint32(len(tables[tag])))
		data = append(data, tables[tag]...)
		for len(data)%4 != 0 {
			data = append(data, 0)
		}
	}
	return data
}

func testSecretFontTable(data []byte, tag string) []byte {
	for index := range int(binary.BigEndian.Uint16(data[4:6])) {
		position := 12 + index*16
		if string(data[position:position+4]) == tag {
			start := int(binary.BigEndian.Uint32(data[position+8:]))
			length := int(binary.BigEndian.Uint32(data[position+12:]))
			return bytes.Clone(data[start : start+length])
		}
	}
	return nil
}

func testReplaceSecretFontTable(data []byte, tag string, value []byte) []byte {
	tables := map[string][]byte{}
	for index := range int(binary.BigEndian.Uint16(data[4:6])) {
		position := 12 + index*16
		key := string(data[position : position+4])
		tables[key] = testSecretFontTable(data, key)
	}
	tables[tag] = value
	return testBuildSecretSFNT(tables)
}

func testSecretFontWOFF(data []byte) []byte {
	n := int(binary.BigEndian.Uint16(data[4:6]))
	result := make([]byte, 44+20*n)
	copy(result, "wOFF")
	copy(result[4:], data[:4])
	binary.BigEndian.PutUint16(result[12:], uint16(n))
	binary.BigEndian.PutUint32(result[16:], uint32(len(data)))
	for index := range n {
		position := 12 + 16*index
		tag := string(data[position : position+4])
		table := testSecretFontTable(data, tag)
		at := 44 + 20*index
		copy(result[at:], tag)
		binary.BigEndian.PutUint32(result[at+4:], uint32(len(result)))
		binary.BigEndian.PutUint32(result[at+8:], uint32(len(table)))
		binary.BigEndian.PutUint32(result[at+12:], uint32(len(table)))
		result = append(result, table...)
		for len(result)%4 != 0 {
			result = append(result, 0)
		}
	}
	binary.BigEndian.PutUint32(result[8:], uint32(len(result)))
	return result
}

func BenchmarkSecretFontReferenceWarmDecode(b *testing.B) {
	payload, err := os.ReadFile("testdata/secretfont-page.html")
	if err != nil {
		b.Fatal(err)
	}
	decoder, err := newSecretFontDecoder(payload)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := decoder.decodeText("崤崥崦崧崨"); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		decoder.cache = map[rune]rune{}
		if got, err := decoder.decodeText("崤崥崦崧崨"); err != nil || !strings.HasPrefix(got, "指") {
			b.Fatal(err)
		}
	}
}
