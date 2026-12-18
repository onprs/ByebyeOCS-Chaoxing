package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
	"golang.org/x/sync/errgroup"
)

var (
	courseLinkPattern = regexp.MustCompile(`stucoursemiddle\?[^\s"'<>]+`)
	cardsPattern      = regexp.MustCompile(`\bmArg\s*=\s*`)
)

func text(value any) string {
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

func number(value any) float64 {
	parsed, _ := strconv.ParseFloat(text(value), 64)
	return parsed
}

func mapValue(value any) map[string]any {
	if item, ok := value.(map[string]any); ok {
		return item
	}
	return map[string]any{}
}

func (p *Platform) do(ctx context.Context, session Session, method, rawURL string, form url.Values, role string) ([]byte, error) {
	target, err := url.Parse(rawURL)
	if err != nil || !p.factory.allowedURL(target) {
		return nil, Fail(FailureCapabilityMissing, "上游地址不在允许范围")
	}
	client, cleanup, err := p.requestClient(ctx, session)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	if err := p.factory.limiter.wait(ctx, p.requestInterval(), p.requestIntervalFloor()); err != nil {
		return nil, requestFailure(err, "平台请求等待中断")
	}
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader(form.Encode())
	} else if len(form) > 0 {
		target.RawQuery = mergeQuery(target.Query(), form).Encode()
	}
	request, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, Fail(FailurePermanent, "无法建立上游请求")
	}
	request.Header.Set("User-Agent", session.UserAgent)
	request.Header.Set("Accept", "text/html,application/json;q=0.9,*/*;q=0.8")
	request.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	referer := "https://" + target.Hostname() + "/"
	request.Header.Set("Referer", referer)
	if role == "course_list" || role == "course_cards" {
		request.Header.Set("X-Requested-With", "XMLHttpRequest")
	}
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
		request.Header.Set("Origin", "https://"+target.Hostname())
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, requestFailure(err, "平台连接暂时中断，等待自动恢复")
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized {
		return nil, Fail(FailureIdentityInvalid, "平台身份已失效，需要重新验证")
	}
	if response.StatusCode == http.StatusForbidden {
		return nil, Fail(FailureForbidden, "平台拒绝访问，可能需要重新验证身份")
	}
	if response.StatusCode == http.StatusTooManyRequests {
		p.factory.limiter.onThrottle(p.requestInterval(), p.requestIntervalFloor())
		return nil, &Failure{Class: FailureRateLimited, RetryAfter: platformRetryAfter(response.Header.Get("Retry-After"), time.Now()), Detail: "平台限流，等待冷却后恢复"}
	}
	if response.StatusCode != http.StatusOK {
		return nil, &Failure{Class: FailureTransient, Code: "upstream_unavailable", Detail: "平台暂时不可用，等待自动恢复"}
	}
	p.factory.limiter.onSuccess(p.requestInterval(), p.requestIntervalFloor())
	limited := io.LimitReader(response.Body, p.options.MaxResponseBytes+1)
	payload, err := io.ReadAll(limited)
	if err != nil {
		return nil, requestFailure(err, "平台响应读取中断，等待自动恢复")
	}
	if int64(len(payload)) > p.options.MaxResponseBytes {
		return nil, Fail(FailureCapabilityMissing, "上游响应超出允许体积")
	}
	return payload, nil
}

func mergeQuery(base, extra url.Values) url.Values {
	result := url.Values{}
	for key, values := range base {
		result[key] = append([]string(nil), values...)
	}
	for key, values := range extra {
		result[key] = append([]string(nil), values...)
	}
	return result
}

func (p *Platform) ListCourses(ctx context.Context, sessionBytes []byte) ([]PlatformCourse, error) {
	if !p.options.ReadOnlyEnabled {
		return nil, Fail(FailureCapabilityMissing, "学习通只读适配未启用")
	}
	session, err := decodeSession(sessionBytes)
	if err != nil {
		return nil, Fail(FailureIdentityInvalid, "平台会话格式无效")
	}
	form := url.Values{"courseType": {"1"}, "courseFolderId": {"0"}, "query": {""}, "superstarClass": {"0"}}
	payload, err := p.do(ctx, session, http.MethodPost, p.options.endpoints.CourseList, form, "course_list")
	if err != nil {
		return nil, err
	}
	page := string(payload)
	links := courseLinkPattern.FindAllString(page, -1)
	if len(links) == 0 {
		return nil, Fail(FailureCapabilityMissing, "课程列表结构未识别")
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
	courses := make([]PlatformCourse, 0, len(links))
	for _, link := range links {
		parsed, err := url.Parse(html.UnescapeString(link))
		if err != nil {
			return nil, Fail(FailureCapabilityMissing, "课程入口无法解析")
		}
		query := parsed.Query()
		courseID, classID, cpi := query.Get("courseid"), query.Get("clazzid"), query.Get("cpi")
		for _, field := range []string{"courseid", "clazzid", "cpi"} {
			if len(query[field]) != 1 || !isDigits(query.Get(field)) || len(query.Get(field)) > 128 {
				return nil, Fail(FailureCapabilityMissing, "课程入口身份不完整，未保存不完整列表")
			}
		}
		key := courseID + "/" + classID + "/" + cpi
		if seen[key] {
			continue
		}
		seen[key] = true
		courses = append(courses, PlatformCourse{ExternalCourseID: courseID, ExternalClassID: classID, CPI: cpi})
	}
	// 名称与去重后的课程对应；封面重复链接不再推进名称索引，数量不符时保留空名称。
	if len(names) == len(courses) {
		for index := range courses {
			courses[index].Title = names[index]
		}
	}
	metadata := p.parseCourseMetadata(root)
	for index := range courses {
		course := &courses[index]
		if item, known := metadata[course.ExternalCourseID+"/"+course.ExternalClassID+"/"+course.CPI]; known {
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

func (p *Platform) cardsURL(course PlatformCourseRef, knowledge string) string {
	return p.cardsURLAtIndex(course, knowledge, 0)
}

func (p *Platform) cardsURLAtIndex(course PlatformCourseRef, knowledge string, index int) string {
	parsed, _ := url.Parse(p.options.endpoints.Cards)
	query := parsed.Query()
	query.Set("clazzid", course.ExternalClassID)
	query.Set("courseid", course.ExternalCourseID)
	query.Set("knowledgeid", knowledge)
	query.Set("num", strconv.Itoa(index))
	query.Set("ut", "s")
	query.Set("cpi", course.CPI)
	query.Set("v", "20190915")
	query.Set("mooc2", "1")
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func (p *Platform) readCards(ctx context.Context, session Session, course PlatformCourseRef,
	knowledge string, refreshIndexes bool) ([]PlatformAttachment, int, error) {
	attachments, skipped, _, err := p.readCardsMeta(ctx, session, course, knowledge, nil, refreshIndexes)
	return attachments, skipped, err
}

// readCardsMeta 读取章节全部卡片，并把首次看到的平台课程级修改时间写回 observed。
func (p *Platform) readCardsMeta(ctx context.Context, session Session, course PlatformCourseRef,
	knowledge string, observed *atomic.Int64, refreshIndexes bool) ([]PlatformAttachment, int, int64, error) {
	indexes, err := p.chapterCardIndexes(ctx, session, course, knowledge, refreshIndexes)
	if err != nil {
		return nil, 0, 0, err
	}
	return p.readCardsByIndexes(ctx, session, course, knowledge, indexes, observed)
}

// readCardsByIndexes 按给定页码读取章节卡片；observed 记录首次看到的修改时间。
func (p *Platform) readCardsByIndexes(ctx context.Context, session Session, course PlatformCourseRef,
	knowledge string, indexes []int, observed *atomic.Int64) ([]PlatformAttachment, int, int64, error) {
	modifiedAt := int64(0)
	var result []PlatformAttachment
	skipped := 0
	seen := map[string]PlatformAttachment{}
	for _, cardIndex := range indexes {
		attachments, count, modified, err := p.readCardsAtIndexMeta(ctx, session, course, knowledge, cardIndex)
		if modified > 0 {
			if modifiedAt == 0 {
				modifiedAt = modified
			}
			if observed != nil && observed.Load() == 0 {
				observed.CompareAndSwap(0, modified)
			}
		}
		if err != nil {
			return nil, 0, 0, err
		}
		skipped += count
		for _, attachment := range attachments {
			key := attachment.TaskPointID
			if key == "" {
				key = "resource/" + strconv.Itoa(cardIndex) + "/" + attachment.ObjectID
			}
			if previous, exists := seen[key]; exists {
				if previous.ObjectID != attachment.ObjectID || previous.Kind != attachment.Kind || previous.PassedKnown != attachment.PassedKnown || previous.Passed != attachment.Passed {
					return nil, 0, 0, Fail(FailureCapabilityMissing, "章节卡片含相互冲突的任务点标识")
				}
				continue
			}
			seen[key] = attachment
			attachment.SortOrder = len(result)
			result = append(result, attachment)
		}
	}
	return result, skipped, modifiedAt, nil
}

func parseAttachments(payload []byte) ([]PlatformAttachment, int, error) {
	config, err := parseCards(payload)
	if err != nil {
		// 没有任务点的章节会返回空的 mArg 初始化；这是空章节而不是结构损坏。
		if emptyCardConfig(payload) {
			return nil, 0, nil
		}
		return nil, 0, Fail(FailureCapabilityMissing, "任务卡片结构未识别")
	}
	rawAttachments, ok := config["attachments"].([]any)
	if !ok {
		return nil, 0, nil
	}
	skipped := 0
	attachments := make([]PlatformAttachment, 0, len(rawAttachments))
	for index, raw := range rawAttachments {
		item := mapValue(raw)
		taskPoint := text(item["jobid"])
		kind := attachmentKind(item)
		objectID := attachmentObjectID(item, kind, taskPoint)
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
		title := firstText(item["name"], item["title"])
		if title == "" {
			title = firstText(mapValue(item["property"])["name"], mapValue(item["property"])["title"])
		}
		attachments = append(attachments, PlatformAttachment{
			ObjectID: objectID, TaskPointID: taskPoint, Kind: kind, Title: strings.TrimSpace(html.UnescapeString(title)),
			DurationSeconds: nonNegative(number(item["attDuration"])),
			PlayedSeconds:   nonNegative(number(item["playTime"]) / 1000),
			Passed:          passed, PassedKnown: passedKnown, SortOrder: index,
		})
	}
	return attachments, skipped, nil
}

// attachmentObjectID 保留平台对象标识；没有对象编号的有效任务点使用稳定jobid，
// 执行器仍须按任务类型核对真正需要的原始资源字段。
func attachmentObjectID(item map[string]any, kind, taskPoint string) string {
	objectID := firstText(item["objectId"], item["objectid"], mapValue(item["property"])["objectid"])
	if objectID == "" && taskPoint != "" {
		return taskPoint
	}
	return objectID
}

// normalizeAttachmentKind 保留公开任务分类，未知平台类型进入other供查看与处理。
func normalizeAttachmentKind(raw string) string {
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

func nonNegative(value float64) float64 {
	if value < 0 {
		return 0
	}
	return value
}

func firstText(values ...any) string {
	for _, value := range values {
		if text := strings.TrimSpace(textValue(value)); text != "" {
			return text
		}
	}
	return ""
}

func textValue(value any) string {
	if value == nil {
		return ""
	}
	return text(value)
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
			// 平台空卡片模板保留未展开的$mArg，try/catch后继续使用前面的空初始化。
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

func parseCards(payload []byte) (map[string]any, error) {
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
		config := mapValue(value)
		if _, ok := config["attachments"].([]any); ok {
			return config, nil
		}
	}
	return nil, errors.New("任务卡片无法识别")
}

// errStructureChanged 表示结构指纹与平台现状不一致，需要退回完整发现。
var errStructureChanged = errors.New("课程结构指纹已变化")

func (p *Platform) DiscoverCourse(ctx context.Context, sessionBytes []byte, course PlatformCourseRef) (PlatformCourseSnapshot, error) {
	return p.discoverCourse(ctx, sessionBytes, course, nil, false)
}

// DiscoverCourseWithHint 用上一版结构指纹跳过逐章页码枚举；指纹不符时自动完整发现。
func (p *Platform) DiscoverCourseWithHint(ctx context.Context, sessionBytes []byte,
	course PlatformCourseRef, hint CourseStructureHint) (PlatformCourseSnapshot, error) {
	if hint.ModifiedAt <= 0 || len(hint.Indexes) == 0 {
		return p.DiscoverCourse(ctx, sessionBytes, course)
	}
	snapshot, err := p.discoverCourse(ctx, sessionBytes, course, &hint, false)
	if errors.Is(err, errStructureChanged) {
		// 指纹变化时必须绕过页码缓存重新枚举，否则仍会读到旧目录。
		return p.discoverCourse(ctx, sessionBytes, course, nil, true)
	}
	return snapshot, err
}

func (p *Platform) discoverCourse(ctx context.Context, sessionBytes []byte, course PlatformCourseRef,
	hint *CourseStructureHint, refreshIndexes bool) (PlatformCourseSnapshot, error) {
	if !p.options.ReadOnlyEnabled {
		return PlatformCourseSnapshot{}, Fail(FailureCapabilityMissing, "学习通只读适配未启用")
	}
	session, err := decodeSession(sessionBytes)
	if err != nil {
		return PlatformCourseSnapshot{}, Fail(FailureIdentityInvalid, "平台会话格式无效")
	}
	ctx, cleanup, err := p.withSessionClient(ctx, session)
	if err != nil {
		return PlatformCourseSnapshot{}, err
	}
	defer cleanup()
	catalog, err := p.catalogDetails(ctx, session, course)
	if err != nil {
		return PlatformCourseSnapshot{}, err
	}
	if hint != nil {
		// 缺键代表出现了新章节，指纹不可信；空列表代表已知但无任务点的章节。
		indexes := make(map[string][]int, len(catalog.Chapters))
		for _, chapter := range catalog.Chapters {
			if chapter.IsGroup || chapter.Closed {
				continue
			}
			known, exists := hint.Indexes[chapter.ExternalID]
			if !exists {
				return PlatformCourseSnapshot{}, errStructureChanged
			}
			if len(known) == 0 {
				known = []int{0}
			}
			indexes[chapter.ExternalID] = known
		}
		hint = &CourseStructureHint{ModifiedAt: hint.ModifiedAt, Indexes: indexes}
	}
	snapshot := PlatformCourseSnapshot{Course: course, Adapter: adapterVersion,
		Chapters: catalog.Chapters}
	var observed atomic.Int64
	skippedCounts := make([]int, len(catalog.Chapters))
	group, readCtx := errgroup.WithContext(ctx)
	jobs := make(chan int)
	group.Go(func() error {
		defer close(jobs)
		for index, chapter := range catalog.Chapters {
			if chapter.IsGroup || chapter.Closed {
				continue
			}
			select {
			case jobs <- index:
			case <-readCtx.Done():
				return readCtx.Err()
			}
		}
		return nil
	})
	for range min(p.chapterConcurrency(), len(catalog.Chapters)) {
		group.Go(func() error {
			for index := range jobs {
				select {
				case p.discoverSlots <- struct{}{}:
				case <-readCtx.Done():
					return readCtx.Err()
				}
				knowledge := catalog.Chapters[index].ExternalID
				var attachments []PlatformAttachment
				var skipped int
				// worker 内必须使用局部错误变量：共享外层变量会在并发章节之间产生数据竞争。
				var readErr error
				if hint != nil {
					var modified int64
					attachments, skipped, modified, readErr = p.readCardsByIndexes(readCtx, session, course,
						knowledge, hint.Indexes[knowledge], &observed)
					if readErr == nil && modified > 0 && modified != hint.ModifiedAt {
						readErr = errStructureChanged
					}
				} else {
					attachments, skipped, _, readErr = p.readCardsMeta(readCtx, session, course, knowledge, &observed, refreshIndexes)
				}
				<-p.discoverSlots
				if readErr != nil {
					return readErr
				}
				taskPointCount := 0
				for _, attachment := range attachments {
					if attachment.TaskPointID != "" {
						taskPointCount++
					}
				}
				for itemIndex := range attachments {
					item := &attachments[itemIndex]
					// 章节计数只能补足恰好一个任务点的状态，不能分摊到多个附件。
					if !item.PassedKnown && taskPointCount == 1 {
						if count, ok := catalog.Pending[knowledge]; ok {
							item.PassedKnown, item.Passed = true, count == 0
						}
					}
				}
				skippedCounts[index] = skipped
				snapshot.Chapters[index].Attachments = attachments
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return PlatformCourseSnapshot{}, err
	}
	for _, skipped := range skippedCounts {
		snapshot.SkippedAttachments += skipped
	}
	snapshot.PlatformModifiedAt = observed.Load()
	return snapshot, nil
}

func (p *Platform) chapterPending(ctx context.Context, session Session, course PlatformCourseRef, knowledge string) (int, bool, error) {
	order, pending, err := p.catalog(ctx, session, course)
	if err != nil {
		return 0, false, err
	}
	for _, item := range order {
		if item == knowledge {
			value, ok := pending[knowledge]
			return value, ok, nil
		}
	}
	return 0, false, nil
}
