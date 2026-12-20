package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image"
	"image/color"
	stddraw "image/draw"
	"image/jpeg"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	xhtml "golang.org/x/net/html"
)

var (
	courseLinkPattern = regexp.MustCompile(`stucoursemiddle\?[^\s"'<>]+`)
	cardsPattern      = regexp.MustCompile(`\bmArg\s*=\s*`)
	knowledgePattern  = regexp.MustCompile(`toOld\(\s*['"](\d+)['"]\s*,\s*['"](\d+)['"]\s*,\s*['"](\d+)['"]`)
)

const (
	maxCoverSourceBytes = 2 << 20
	maxCoverBytes       = 256 << 10
	maxCoverPixels      = 4_000_000
	maxCoverSourceSide  = 4096
	maxCoverSide        = 768
)

// TextValue 将 JSON 动态值安全转换为字符串。
func TextValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case json.Number:
		return typed.String()
	case bool:
		return strconv.FormatBool(typed)
	}
	return ""
}

// NumberValue 将 JSON 动态值转换为浮点数，无法解析时返回 0。
func NumberValue(value any) float64 {
	parsed, _ := strconv.ParseFloat(TextValue(value), 64)
	return parsed
}

// MapValue 将任意值安全窄化为字符串键值映射。
func MapValue(value any) map[string]any {
	if item, ok := value.(map[string]any); ok {
		return item
	}
	return map[string]any{}
}

// FirstText 返回首个非空去空白的字符串表示。
func FirstText(values ...any) string {
	for _, value := range values {
		if value == nil {
			continue
		}
		if s := strings.TrimSpace(TextValue(value)); s != "" {
			return s
		}
	}
	return ""
}

func nonNegative(value float64) float64 {
	if value < 0 {
		return 0
	}
	return value
}

func isDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// CardsURL 按基准卡片入口构造指定章节与页码的卡片查询 URL。
func CardsURL(baseCardsEndpoint string, course CourseRef, chapterID string, cardIndex int) string {
	parsed, err := url.Parse(baseCardsEndpoint)
	if err != nil {
		return ""
	}
	query := parsed.Query()
	query.Set("clazzid", course.ClassID)
	query.Set("courseid", course.CourseID)
	query.Set("knowledgeid", chapterID)
	query.Set("num", strconv.Itoa(cardIndex))
	query.Set("ut", "s")
	query.Set("cpi", course.CPI)
	query.Set("v", "20190915")
	query.Set("mooc2", "1")
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// ParseCourseList 从课程列表 HTML 片段中离线提取全部课程条目与元数据。
// normalizeCoverURL 为可选封面 URL 规范化/安全校验函数，为空时保留规范化后的原绝对 HTTPS 地址。
func ParseCourseList(payload []byte, normalizeCoverURL func(string) string) ([]Course, error) {
	links := courseLinkPattern.FindAll(payload, -1)
	if len(links) == 0 {
		return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程列表结构未识别")
	}
	names := []string{}
	root := htmlx.Parse(payload)
	root.Walk(func(node *htmlx.Node) bool {
		for _, class := range strings.Fields(node.Attr("class")) {
			if strings.HasPrefix(class, "course-name") {
				name := strings.TrimSpace(node.Attr("title"))
				if name == "" {
					name = htmlx.NodeText(node)
				}
				names = append(names, name)
				return false
			}
		}
		return true
	})
	seen := map[string]bool{}
	courses := make([]Course, 0, len(links))
	for _, link := range links {
		parsed, err := url.Parse(html.UnescapeString(string(link)))
		if err != nil {
			return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程入口无法解析")
		}
		query := parsed.Query()
		courseID, classID, cpi := query.Get("courseid"), query.Get("clazzid"), query.Get("cpi")
		for _, field := range []string{"courseid", "clazzid", "cpi"} {
			if len(query[field]) != 1 || !isDigits(query.Get(field)) || len(query.Get(field)) > 128 {
				return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程入口身份不完整，未保存不完整列表")
			}
		}
		key := courseID + "/" + classID + "/" + cpi
		if seen[key] {
			continue
		}
		seen[key] = true
		courses = append(courses, Course{CourseID: courseID, ClassID: classID, CPI: cpi})
	}
	if len(names) == len(courses) {
		for index := range courses {
			courses[index].Title = names[index]
		}
	}
	if normalizeCoverURL == nil {
		normalizeCoverURL = defaultOfflineCoverURL
	}
	metadata := parseCourseMetadata(root, normalizeCoverURL)
	for index := range courses {
		course := &courses[index]
		if item, known := metadata[course.CourseID+"/"+course.ClassID+"/"+course.CPI]; known {
			if item.Title != "" {
				course.Title = item.Title
			}
			if item.Teacher != "" {
				course.Teacher = item.Teacher
			}
			course.CoverURL, course.CoverKnown = item.CoverURL, true
			if item.Closed {
				course.PlatformState = "closed"
			} else {
				course.PlatformState = "active"
			}
		}
	}
	return courses, nil
}

func defaultOfflineCoverURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return ""
	}
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	target, err := url.Parse(raw)
	if err != nil || !target.IsAbs() || target.User != nil || target.Fragment != "" {
		return ""
	}
	host := strings.ToLower(target.Hostname())
	if target.Scheme == "http" && target.Port() == "" && (host == "chaoxing.com" || strings.HasSuffix(host, ".chaoxing.com")) {
		target.Scheme = "https"
	}
	if target.Scheme != "https" || len(target.String()) > 2048 {
		return ""
	}
	return target.String()
}

type courseListMetadata struct {
	Title    string
	Teacher  string
	CoverURL string
	Closed   bool
}

func cleanCourseTeacher(raw string) string {
	text := htmlx.CleanText(raw)
	if strings.EqualFold(text, "null") || strings.EqualFold(text, "undefined") {
		return ""
	}
	return text
}

func parseCourseMetadata(root *htmlx.Node, normalizeCoverURL func(string) string) map[string]courseListMetadata {
	metadata := map[string]courseListMetadata{}
	root.Walk(func(row *htmlx.Node) bool {
		if !row.HasClass("course") {
			return true
		}
		keys := map[string]bool{}
		item := courseListMetadata{}
		teacherSeen := false
		row.Walk(func(node *htmlx.Node) bool {
			if link := courseLinkPattern.FindString(node.Attr("href")); link != "" {
				if target, err := url.Parse(html.UnescapeString(link)); err == nil {
					query := target.Query()
					if isDigits(query.Get("courseid")) && isDigits(query.Get("clazzid")) && isDigits(query.Get("cpi")) {
						keys[query.Get("courseid")+"/"+query.Get("clazzid")+"/"+query.Get("cpi")] = true
					}
				}
			}
			if node.HasClass("not-open-tip") {
				item.Closed = true
			}
			for _, class := range strings.Fields(node.Attr("class")) {
				if strings.HasPrefix(class, "course-name") && item.Title == "" {
					item.Title = strings.TrimSpace(node.Attr("title"))
					if item.Title == "" {
						item.Title = strings.TrimSpace(htmlx.NodeText(node))
					}
				}
				if node.Tag == "p" && class == "color3" && !teacherSeen {
					_, hasTitle := node.Attrs["title"]
					rawTitle := htmlx.CleanText(node.Attr("title"))
					rawText := htmlx.NodeText(node)
					if hasTitle || rawTitle != "" || rawText != "" {
						teacherSeen = true
						item.Teacher = cleanCourseTeacher(rawTitle)
						if item.Teacher == "" {
							item.Teacher = cleanCourseTeacher(rawText)
						}
					}
				}
			}
			if node.HasClass("course-cover") {
				node.Walk(func(img *htmlx.Node) bool {
					if img.Tag == "img" && item.CoverURL == "" {
						for _, attr := range []string{"data-original", "data-src", "src"} {
							if source := normalizeCoverURL(img.Attr(attr)); source != "" {
								item.CoverURL = source
								break
							}
						}
					}
					return true
				})
			}
			return true
		})
		if len(keys) == 1 {
			for key := range keys {
				if previous, exists := metadata[key]; exists && previous != item {
					item.CoverURL = ""
				}
				metadata[key] = item
			}
		}
		return false
	})
	return metadata
}

// ParseCourseCatalog 离线解析课程目录页 HTML，保留平台 DOM 前序树形关系与待完成计数。
func ParseCourseCatalog(payload []byte, course CourseRef, maxChapters int) (CourseCatalog, error) {
	if maxChapters <= 0 {
		maxChapters = 300
	}
	result := CourseCatalog{Chapters: []Chapter{}, Pending: map[string]int{}}
	root := htmlx.Parse(payload)
	var matches [][]string
	contextInvalid := false
	contextKnown := map[string]bool{}
	expected := map[string]string{"courseId": course.CourseID, "clazzId": course.ClassID, "cpi": course.CPI}
	root.Walk(func(node *htmlx.Node) bool {
		if value, exists := expected[node.Attr("id")]; exists && node.Tag == "input" {
			contextKnown[node.Attr("id")] = true
			if node.Attr("value") != value {
				contextInvalid = true
			}
		}
		source := node.Attr("onclick")
		if node.Tag == "#text" {
			source = node.Text
		}
		matches = append(matches, knowledgePattern.FindAllStringSubmatch(source, -1)...)
		return true
	})
	if contextInvalid {
		return CourseCatalog{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程目录身份上下文与请求不一致")
	}
	linked := make(map[string]bool, len(matches))
	for _, match := range matches {
		if match[1] != course.CourseID || match[3] != course.ClassID {
			return CourseCatalog{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程目录上下文与请求不一致")
		}
		linked[match[2]] = true
	}
	seen := make(map[string]bool, len(linked))
	var parseErr error
	add := func(row *htmlx.Node, parent string, group bool) string {
		id := strings.TrimPrefix(row.Attr("id"), "cur")
		closed := catalogRowClosed(row)
		number, title := catalogRowText(row)
		if group {
			if number == "" || title == "" {
				parseErr = Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程目录章标题不完整")
				return ""
			}
			id = fmt.Sprintf("catalog-group:%x", sha256.Sum256([]byte(number+"\x00"+title)))
		} else if !strings.HasPrefix(row.Attr("id"), "cur") || !isDigits(id) ||
			(!linked[id] && !(closed && contextKnown["courseId"] && contextKnown["clazzId"] && contextKnown["cpi"])) {
			parseErr = Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程目录小节缺少可核对的平台标识")
			return ""
		}
		if seen[id] || len(id) > 128 || len(result.Chapters) >= maxChapters {
			parseErr = Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程章节标识重复或数量超出同步上限")
			return ""
		}
		if !group {
			row.Walk(func(node *htmlx.Node) bool {
				if node != row && strings.HasPrefix(node.Attr("id"), "cur") {
					return false
				}
				source := node.Attr("onclick")
				if node.Tag == "#text" {
					source = node.Text
				}
				for _, match := range knowledgePattern.FindAllStringSubmatch(source, -1) {
					if match[2] != id {
						parseErr = Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程目录节点与入口标识不一致")
						return false
					}
				}
				return true
			})
			if parseErr != nil {
				return ""
			}
			if value, known := catalogPendingCount(row); known && !closed {
				result.Pending[id] = value
			}
		}
		seen[id] = true
		result.Chapters = append(result.Chapters, Chapter{
			ChapterID: id, ParentChapterID: parent, Number: number, Title: title,
			IsGroup: group, Closed: closed, SortOrder: len(result.Chapters),
		})
		return id
	}
	var walk func(*htmlx.Node, string)
	walk = func(node *htmlx.Node, parent string) {
		if parseErr != nil || node.Tag == "script" || node.Tag == "style" || node.Tag == "template" {
			return
		}
		if node.Tag == "li" || node.HasClass("chapter_unit") {
			var row *htmlx.Node
			for _, child := range node.Children {
				if child.HasClass("chapter_item") {
					if row != nil {
						parseErr = Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程目录容器包含冲突节点")
						return
					}
					row = child
				}
			}
			if row != nil {
				parent = add(row, parent, node.HasClass("chapter_unit") && row.Attr("id") == "")
				for _, child := range node.Children {
					if child != row {
						walk(child, parent)
					}
				}
				return
			}
		}
		if strings.HasPrefix(node.Attr("id"), "cur") && isDigits(strings.TrimPrefix(node.Attr("id"), "cur")) {
			parent = add(node, parent, false)
		}
		for _, child := range node.Children {
			walk(child, parent)
		}
	}
	walk(root, "")
	if parseErr != nil {
		return CourseCatalog{}, parseErr
	}
	if len(result.Chapters) == 0 && len(linked) > 0 {
		for _, match := range matches {
			if seen[match[2]] {
				continue
			}
			if len(result.Chapters) >= maxChapters {
				return CourseCatalog{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程章节数量超出同步上限")
			}
			seen[match[2]] = true
			result.Chapters = append(result.Chapters, Chapter{ChapterID: match[2], SortOrder: len(result.Chapters)})
		}
	}
	for id := range linked {
		if !seen[id] {
			return CourseCatalog{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程目录结构不完整，未保存部分章节")
		}
	}
	if len(result.Chapters) == 0 && !emptyCourseCatalog(root, course) {
		return CourseCatalog{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程目录结构未识别")
	}
	return result, nil
}

func catalogRowClosed(row *htmlx.Node) bool {
	closed := false
	row.Walk(func(node *htmlx.Node) bool {
		if node != row && strings.HasPrefix(node.Attr("id"), "cur") {
			return false
		}
		if node.HasClass("catalog_state") && node.HasClass("icon-bukaifang") &&
			strings.Contains(htmlx.NodeText(node), "已关闭") {
			closed = true
		}
		return true
	})
	return closed
}

func catalogRowText(row *htmlx.Node) (number, title string) {
	if item := row.FirstByClass("catalog_sbar", "catalog_num"); item != nil {
		number = htmlx.NodeText(item)
	}
	title = htmlx.CleanText(row.Attr("title"))
	if title != "" {
		return number, title
	}
	name := row.FirstByClass("catalog_name")
	var content strings.Builder
	var collect func(*htmlx.Node)
	collect = func(node *htmlx.Node) {
		if node.HasClass("catalog_sbar") || node.Tag == "script" || node.Tag == "style" {
			return
		}
		content.WriteString(node.Text)
		for _, child := range node.Children {
			collect(child)
		}
	}
	if name != nil {
		collect(name)
	}
	return number, htmlx.CleanText(content.String())
}

func emptyCourseCatalog(root *htmlx.Node, course CourseRef) bool {
	expected := map[string]string{"courseId": course.CourseID, "clazzId": course.ClassID, "cpi": course.CPI}
	seen, empty, invalid := map[string]bool{}, false, false
	root.Walk(func(node *htmlx.Node) bool {
		if value, ok := expected[node.Attr("id")]; ok && node.Tag == "input" {
			if value == "" || value != node.Attr("value") || seen[node.Attr("id")] {
				invalid = true
			}
			seen[node.Attr("id")] = true
		}
		if node.HasClass("nodata") && htmlx.NodeText(node) == "暂无章节内容" {
			empty = true
		}
		return true
	})
	return empty && !invalid && len(seen) == len(expected)
}

func catalogPendingCount(row *htmlx.Node) (int, bool) {
	value, known, invalid := 0, false, false
	record := func(count int) {
		if known && value != count {
			invalid = true
			return
		}
		value, known = count, true
	}
	row.Walk(func(node *htmlx.Node) bool {
		if node != row {
			if strings.HasPrefix(node.Attr("id"), "cur") && isDigits(strings.TrimPrefix(node.Attr("id"), "cur")) {
				return false
			}
			if isHiddenWorkNode(node) {
				return false
			}
		}
		if node.HasClass("catalog_points_yi") {
			count, err := strconv.Atoi(htmlx.NodeText(node))
			if err != nil || count < 0 {
				invalid = true
			} else {
				record(count)
			}
		}
		if node.HasClass("catalog_state") && node.HasClass("icon_yiwanc") {
			record(0)
		}
		return true
	})
	return value, known && !invalid
}

// ParseChapterCardIndexes 从章节 studyAjax 页面中离线解析有效卡片页码列表。
func ParseChapterCardIndexes(payload []byte, course CourseRef, chapterID string) ([]int, error) {
	root, err := xhtml.Parse(bytes.NewReader(payload))
	if err != nil {
		return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "章节卡片目录无法读取")
	}
	indexes := map[int]bool{}
	count, countKnown, invalid := 0, false, false
	tabCount := 0
	var walk func(*xhtml.Node, bool)
	walk = func(node *xhtml.Node, inTabs bool) {
		if node.Type == xhtml.ElementNode {
			inTabs = inTabs || xhtmlAttr(node, "id") == "prev_tab" || strings.Contains(" "+xhtmlAttr(node, "class")+" ", " prev_ul ")
			if inTabs && node.Data == "li" && xhtmlAttr(node, "cardid") != "" {
				indexes[tabCount] = true
				tabCount++
			}
			if node.Data == "input" && xhtmlAttr(node, "id") == "cardcount" {
				value, convErr := strconv.Atoi(xhtmlAttr(node, "value"))
				if convErr != nil || value < 0 || value >= MaxChapterCards || countKnown && count != value {
					invalid = true
				} else {
					count, countKnown = value, true
				}
			}
			if node.Data == "iframe" {
				source, parseErr := url.Parse(xhtmlAttr(node, "src"))
				if parseErr == nil && strings.HasSuffix(source.Path, "/knowledge/cards") {
					query := source.Query()
					for key, expected := range map[string]string{
						"knowledgeid": chapterID,
						"courseid":    course.CourseID,
						"clazzid":     course.ClassID,
						"cpi":         course.CPI,
					} {
						if value := query.Get(key); value != "" && value != expected {
							invalid = true
						}
					}
					index, convErr := strconv.Atoi(query.Get("num"))
					if convErr != nil || index < 0 || index >= MaxChapterCards {
						invalid = true
					} else {
						indexes[index] = true
					}
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child, inTabs)
		}
	}
	walk(root, false)
	if invalid || tabCount > MaxChapterCards {
		return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "章节卡片数量或归属不符合支持范围")
	}
	if tabCount == 0 && countKnown {
		for index := 0; index <= count; index++ {
			indexes[index] = true
		}
	}
	if len(indexes) == 0 {
		return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "章节页面缺少可核对的任务卡片目录")
	}
	result := make([]int, 0, len(indexes))
	for index := range indexes {
		result = append(result, index)
	}
	sort.Ints(result)
	return result, nil
}

func xhtmlAttr(node *xhtml.Node, name string) string {
	for _, attr := range node.Attr {
		if attr.Key == name {
			return attr.Val
		}
	}
	return ""
}

// CardPage 表示单张章节卡片 HTML 解析得到的附件与元信息。
type CardPage struct {
	CardIndex   int            `json:"card_index"`
	Attachments []Attachment   `json:"attachments"`
	Skipped     int            `json:"skipped"`
	ModifiedAt  int64          `json:"modified_at"`
	Empty       bool           `json:"empty"`
	Defaults    map[string]any `json:"defaults,omitempty"`
}

// ParseCardPage 离线解析单张章节卡片页面 HTML。
func ParseCardPage(payload []byte, cardIndex int) (CardPage, error) {
	config, err := ParseCardsConfig(payload)
	if err != nil {
		if emptyCardConfig(payload) {
			return CardPage{CardIndex: cardIndex, Attachments: []Attachment{}, Empty: true}, nil
		}
		return CardPage{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "任务卡片结构未识别")
	}
	defaults := MapValue(config["defaults"])
	modifiedAt := int64(0)
	if value, ok := defaults["lastmodifytime"]; ok {
		modifiedAt = int64(nonNegative(NumberValue(value)))
	}
	control, _ := config["control"].(bool)
	ut := strings.TrimSpace(TextValue(config["ut"]))
	studentControl := control && (ut == "" || strings.EqualFold(ut, "s"))
	rawAttachments, ok := config["attachments"].([]any)
	if !ok {
		return CardPage{CardIndex: cardIndex, ModifiedAt: modifiedAt, Defaults: defaults}, nil
	}
	skipped := 0
	attachments := make([]Attachment, 0, len(rawAttachments))
	for index, raw := range rawAttachments {
		item := MapValue(raw)
		taskPoint := strings.TrimSpace(TextValue(item["jobid"]))
		kind := AttachmentKind(item)
		objectID := AttachmentObjectID(item, kind, taskPoint)
		if objectID == "" {
			skipped++
			continue
		}
		passed := false
		passedKnown := false
		if value, exists := item["isPassed"]; exists {
			if boolean, ok := value.(bool); ok {
				passed, passedKnown = boolean, true
			}
		}
		if !passedKnown && taskPoint != "" {
			if value, hasJob := item["job"]; hasJob {
				if active, ok := value.(bool); ok {
					if active {
						if kind != "quiz" {
							passed, passedKnown = false, true
						}
					} else {
						passed, passedKnown = true, true
					}
				}
			} else if studentControl {
				passed, passedKnown = true, true
			}
		}
		title := FirstText(item["name"], item["title"])
		if title == "" {
			title = FirstText(MapValue(item["property"])["name"], MapValue(item["property"])["title"])
		}
		attachments = append(attachments, Attachment{
			CardIndex:       cardIndex,
			ObjectID:        objectID,
			TaskPointID:     taskPoint,
			Kind:            kind,
			Title:           strings.TrimSpace(html.UnescapeString(title)),
			DurationSeconds: nonNegative(NumberValue(item["attDuration"])),
			PlayedSeconds:   nonNegative(NumberValue(item["playTime"]) / 1000),
			Passed:          passed,
			PassedKnown:     passedKnown,
			SortOrder:       index,
		})
	}
	return CardPage{
		CardIndex:   cardIndex,
		Attachments: attachments,
		Skipped:     skipped,
		ModifiedAt:  modifiedAt,
		Defaults:    defaults,
	}, nil
}

// ParseCardsConfig 从卡片页面源码中提取 mArg JSON 对象。
func ParseCardsConfig(payload []byte) (map[string]any, error) {
	for _, index := range cardsPattern.FindAllIndex(payload, -1) {
		decoder := json.NewDecoder(bytes.NewReader(payload[index[1]:]))
		var value any
		if decoder.Decode(&value) != nil {
			continue
		}
		if encoded, ok := value.(string); ok {
			if json.Unmarshal([]byte(encoded), &value) != nil {
				continue
			}
		}
		config := MapValue(value)
		if _, ok := config["attachments"].([]any); ok {
			return config, nil
		}
	}
	return nil, errors.New("任务卡片无法识别")
}

// CardsModifiedAt 读取卡片页面中平台下发的课程级修改时间戳；缺失时返回 0。
func CardsModifiedAt(payload []byte) int64 {
	config, err := ParseCardsConfig(payload)
	if err != nil {
		return 0
	}
	defaults := MapValue(config["defaults"])
	value, ok := defaults["lastmodifytime"]
	if !ok {
		return 0
	}
	return int64(nonNegative(NumberValue(value)))
}

func emptyCardConfig(payload []byte) bool {
	matches := cardsPattern.FindAllIndex(payload, -1)
	if len(matches) == 0 {
		return false
	}
	for index, match := range matches {
		tail := bytes.TrimSpace(payload[match[1]:])
		var value any
		if json.NewDecoder(bytes.NewReader(tail)).Decode(&value) != nil {
			if index > 0 && bytes.HasPrefix(tail, []byte("$mArg;")) {
				continue
			}
			return false
		}
		switch typed := value.(type) {
		case nil:
		case string:
			if typed != "" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// AttachmentObjectID 保留平台对象标识；没有 objectId 的有效任务点回退使用稳定 jobid。
func AttachmentObjectID(item map[string]any, kind, taskPoint string) string {
	objectID := FirstText(item["objectId"], item["objectid"], MapValue(item["property"])["objectid"])
	if objectID == "" && taskPoint != "" {
		return taskPoint
	}
	return objectID
}

// AttachmentKind 将平台附件类型归类为公开任务分类（video/audio/document/quiz/other）。
func AttachmentKind(item map[string]any) string {
	kind := NormalizeAttachmentKind(TextValue(item["type"]))
	if kind == "video" {
		switch strings.ToLower(TextValue(MapValue(item["property"])["type"])) {
		case ".mp3", ".wav", ".m4a", ".aac", ".ogg", ".flac", ".wma", ".amr":
			return "audio"
		}
	}
	return kind
}

// NormalizeAttachmentKind 规范化平台原始附件类型名。
func NormalizeAttachmentKind(raw string) string {
	kind := strings.ToLower(strings.TrimSpace(raw))
	switch kind {
	case "workid", "work", "quiz":
		return "quiz"
	case "video", "audio":
		return kind
	case "document", "read", "ppt", "pdf", "pptx":
		return "document"
	default:
		return "other"
	}
}

// NormalizeCourseCover 离线校验封面图片格式/尺寸，缩放至上限内并重编码为无元数据静态 JPEG。
func NormalizeCourseCover(payload []byte) (CourseCoverImage, error) {
	invalid := Fail(FailureCapabilityMissing, CodeMediaUnsupported, "课程封面格式或尺寸未支持")
	if len(payload) == 0 || len(payload) > maxCoverSourceBytes {
		return CourseCoverImage{}, invalid
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(payload))
	if err != nil || config.Width <= 0 || config.Height <= 0 ||
		config.Width > maxCoverSourceSide || config.Height > maxCoverSourceSide ||
		int64(config.Width)*int64(config.Height) > maxCoverPixels {
		return CourseCoverImage{}, invalid
	}
	switch format {
	case "jpeg", "png", "gif", "webp":
	default:
		return CourseCoverImage{}, invalid
	}
	source, _, err := image.Decode(bytes.NewReader(payload))
	if err != nil {
		return CourseCoverImage{}, invalid
	}
	width, height := config.Width, config.Height
	if longest := max(width, height); longest > maxCoverSide {
		width, height = max(1, width*maxCoverSide/longest), max(1, height*maxCoverSide/longest)
	}
	target := image.NewRGBA(image.Rect(0, 0, width, height))
	stddraw.Draw(target, target.Bounds(), image.NewUniform(color.White), image.Point{}, stddraw.Src)
	draw.CatmullRom.Scale(target, target.Bounds(), source, source.Bounds(), stddraw.Over, nil)
	for _, quality := range []int{82, 68, 50} {
		var output bytes.Buffer
		if err := jpeg.Encode(&output, target, &jpeg.Options{Quality: quality}); err != nil {
			return CourseCoverImage{}, invalid
		}
		if output.Len() <= maxCoverBytes {
			return CourseCoverImage{MIMEType: "image/jpeg", Bytes: output.Bytes()}, nil
		}
	}
	return CourseCoverImage{}, invalid
}
