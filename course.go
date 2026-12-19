package chaoxing

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
	"golang.org/x/sync/errgroup"
)

const (
	coverUserAgent      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	maxCoverSourceBytes = 2 << 20
)

var errStructureChanged = errors.New("课程结构指纹已变化")

// ListCourses 读取当前会话可见的全部一级课程列表，并回传轮换后的最新会话。
func (c *Client) ListCourses(ctx context.Context, session Session) (CourseListResult, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return CourseListResult{}, err
	}
	defer scope.Close()
	return c.listCoursesWithScope(ctx, scope)
}

func (c *Client) listCoursesWithScope(ctx context.Context, scope *SessionScope) (CourseListResult, error) {
	if !c.capabilities.AllowRead {
		return CourseListResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "学习通只读适配未启用")
	}
	form := url.Values{"courseType": {"1"}, "courseFolderId": {"0"}, "query": {""}, "superstarClass": {"0"}}
	payload, err := c.doPlatform(ctx, scope, http.MethodPost, c.endpoints.CourseList, form, "course_list")
	if err != nil {
		return CourseListResult{}, err
	}
	courses, err := protocol.ParseCourseList(payload, c.normalizeCoverURL)
	if err != nil {
		return CourseListResult{}, err
	}
	return CourseListResult{
		Courses:        courses,
		UpdatedSession: scope.Session(),
	}, nil
}

// DiscoverCourse 完整发现指定课程的多级目录树与全部章节任务点。
func (c *Client) DiscoverCourse(ctx context.Context, session Session, course CourseRef) (CourseSnapshot, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return CourseSnapshot{}, err
	}
	defer scope.Close()
	return c.discoverCourseWithScope(ctx, scope, course, nil, false)
}

// DiscoverCourseWithHint 结合上一版结构指纹跳过逐章页码枚举；指纹变化时自动回退并刷新缓存。
func (c *Client) DiscoverCourseWithHint(ctx context.Context, session Session, course CourseRef, hint CourseStructureHint) (CourseSnapshot, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return CourseSnapshot{}, err
	}
	defer scope.Close()
	return c.discoverCourseWithHintScope(ctx, scope, course, hint)
}

func (c *Client) discoverCourseWithHintScope(ctx context.Context, scope *SessionScope, course CourseRef, hint CourseStructureHint) (CourseSnapshot, error) {
	if hint.ModifiedAt <= 0 || len(hint.Indexes) == 0 {
		return c.discoverCourseWithScope(ctx, scope, course, nil, false)
	}
	snapshot, err := c.discoverCourseWithScope(ctx, scope, course, &hint, false)
	if errors.Is(err, errStructureChanged) {
		return c.discoverCourseWithScope(ctx, scope, course, nil, true)
	}
	return snapshot, err
}

func (c *Client) discoverCourseWithScope(ctx context.Context, scope *SessionScope, course CourseRef, hint *CourseStructureHint, refreshIndexes bool) (CourseSnapshot, error) {
	if !c.capabilities.AllowRead {
		return CourseSnapshot{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "学习通只读适配未启用")
	}
	catalog, err := c.readCatalog(ctx, scope, course)
	if err != nil {
		return CourseSnapshot{}, err
	}
	if hint != nil {
		indexes := make(map[string][]int, len(catalog.Chapters))
		for _, chapter := range catalog.Chapters {
			if chapter.IsGroup || chapter.Closed {
				continue
			}
			known, exists := hint.Indexes[chapter.ChapterID]
			if !exists {
				return CourseSnapshot{}, errStructureChanged
			}
			if len(known) == 0 {
				known = []int{0}
			}
			indexes[chapter.ChapterID] = known
		}
		hint = &CourseStructureHint{ModifiedAt: hint.ModifiedAt, Indexes: indexes}
	}
	snapshot := CourseSnapshot{
		Course:   course,
		Adapter:  AdapterVersion,
		Chapters: catalog.Chapters,
	}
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
	for range min(c.chapterConcurrency(), len(catalog.Chapters)) {
		group.Go(func() error {
			for index := range jobs {
				select {
				case c.discoverSlots <- struct{}{}:
				case <-readCtx.Done():
					return readCtx.Err()
				}
				chapterID := catalog.Chapters[index].ChapterID
				var attachments []Attachment
				var skipped int
				var readErr error
				if hint != nil {
					var modified int64
					attachments, skipped, modified, readErr = c.readCardsByIndexes(readCtx, scope, course, chapterID, hint.Indexes[chapterID], &observed)
					if readErr == nil && modified > 0 && modified != hint.ModifiedAt {
						readErr = errStructureChanged
					}
				} else {
					attachments, skipped, _, readErr = c.readCardsMeta(readCtx, scope, course, chapterID, &observed, refreshIndexes)
				}
				<-c.discoverSlots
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
					if !item.PassedKnown && taskPointCount == 1 {
						if count, ok := catalog.Pending[chapterID]; ok {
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
		return CourseSnapshot{}, err
	}
	for _, skipped := range skippedCounts {
		snapshot.SkippedAttachments += skipped
	}
	snapshot.PlatformModifiedAt = observed.Load()
	snapshot.UpdatedSession = scope.Session()
	return snapshot, nil
}

func (c *Client) readCatalog(ctx context.Context, scope *SessionScope, course CourseRef) (CourseCatalog, error) {
	query := url.Values{
		"courseid": {course.CourseID},
		"clazzid":  {course.ClassID},
		"cpi":      {course.CPI},
		"ut":       {"s"},
	}
	payload, err := c.doPlatform(ctx, scope, http.MethodGet, c.endpoints.Catalog, query, "catalog")
	if err != nil {
		return CourseCatalog{}, err
	}
	return protocol.ParseCourseCatalog(payload, course, c.maxChapters())
}

func (c *Client) chapterCardIndexes(ctx context.Context, scope *SessionScope, course CourseRef, chapterID string, refresh bool) ([]int, error) {
	if c.endpoints.Study == "" {
		return []int{0}, nil
	}
	load := func() ([]int, error) {
		query := url.Values{
			"courseId":         {course.CourseID},
			"clazzid":          {course.ClassID},
			"chapterId":        {chapterID},
			"cpi":              {course.CPI},
			"verificationcode": {""},
			"mooc2":            {"1"},
		}
		payload, err := c.doPlatform(ctx, scope, http.MethodGet, c.endpoints.Study, query, "chapter_study")
		if err != nil {
			return nil, err
		}
		return protocol.ParseChapterCardIndexes(payload, course, chapterID)
	}
	key := c.resourceKey(course, chapterID)
	if refresh {
		return c.reloadCardIndexes(ctx, key, load)
	}
	return c.cachedCardIndexes(ctx, key, load)
}

func (c *Client) readCardsMeta(ctx context.Context, scope *SessionScope, course CourseRef, chapterID string, observed *atomic.Int64, refreshIndexes bool) ([]Attachment, int, int64, error) {
	indexes, err := c.chapterCardIndexes(ctx, scope, course, chapterID, refreshIndexes)
	if err != nil {
		return nil, 0, 0, err
	}
	return c.readCardsByIndexes(ctx, scope, course, chapterID, indexes, observed)
}

func (c *Client) readCardsByIndexes(ctx context.Context, scope *SessionScope, course CourseRef, chapterID string, indexes []int, observed *atomic.Int64) ([]Attachment, int, int64, error) {
	modifiedAt := int64(0)
	var result []Attachment
	skipped := 0
	seen := map[string]Attachment{}
	for _, cardIndex := range indexes {
		page, err := c.readCardPageAtIndex(ctx, scope, course, chapterID, cardIndex)
		if page.ModifiedAt > 0 {
			if modifiedAt == 0 {
				modifiedAt = page.ModifiedAt
			}
			if observed != nil && observed.Load() == 0 {
				observed.CompareAndSwap(0, page.ModifiedAt)
			}
		}
		if err != nil {
			return nil, 0, 0, err
		}
		skipped += page.Skipped
		for _, attachment := range page.Attachments {
			key := attachment.TaskPointID
			if key == "" {
				key = "resource/" + strconv.Itoa(cardIndex) + "/" + attachment.ObjectID
			}
			if previous, exists := seen[key]; exists {
				if previous.ObjectID != attachment.ObjectID || previous.Kind != attachment.Kind || previous.PassedKnown != attachment.PassedKnown || previous.Passed != attachment.Passed {
					return nil, 0, 0, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeTaskConflict, "章节卡片含相互冲突的任务点标识")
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

func (c *Client) readCardPageAtIndex(ctx context.Context, scope *SessionScope, course CourseRef, chapterID string, cardIndex int) (protocol.CardPage, error) {
	if cardIndex < 0 || cardIndex >= protocol.MaxChapterCards {
		return protocol.CardPage{}, protocol.Fail(protocol.FailureInvalidTask, protocol.CodeInvalidTask, "任务卡片页码无效")
	}
	cardURL := protocol.CardsURL(c.endpoints.Cards, course, chapterID, cardIndex)
	payload, err := c.doPlatform(ctx, scope, http.MethodGet, cardURL, nil, "course_cards")
	if err != nil {
		return protocol.CardPage{}, err
	}
	return protocol.ParseCardPage(payload, cardIndex)
}

// CheckTask 对单个任务点执行新鲜的平台只读完成核验；仅 CheckConfirmed 表示完成。
func (c *Client) CheckTask(ctx context.Context, session Session, ref TaskRef) (TaskCheckResult, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return TaskCheckResult{}, err
	}
	defer scope.Close()
	return c.checkTaskWithScope(ctx, scope, ref)
}

func (c *Client) checkTaskWithScope(ctx context.Context, scope *SessionScope, ref TaskRef) (TaskCheckResult, error) {
	if !c.capabilities.AllowRead {
		return TaskCheckResult{Check: TaskCheck{Status: CheckUnknown}}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "学习通只读适配未启用")
	}
	page, err := c.readCardPageAtIndex(ctx, scope, ref.Course, ref.ChapterID, ref.CardIndex)
	if err != nil {
		return TaskCheckResult{Check: TaskCheck{Status: CheckUnknown}, UpdatedSession: scope.Session()}, err
	}
	pending := map[string]int{}
	for _, attachment := range page.Attachments {
		if attachment.ObjectID == ref.ObjectID && attachment.TaskPointID == ref.TaskPointID && !attachment.PassedKnown {
			catalog, catErr := c.readCatalog(ctx, scope, ref.Course)
			if catErr != nil {
				return TaskCheckResult{Check: TaskCheck{Status: CheckUnknown}, UpdatedSession: scope.Session()}, catErr
			}
			if val, known := catalog.Pending[ref.ChapterID]; known {
				pending[ref.ChapterID] = val
			}
			break
		}
	}
	for _, attachment := range page.Attachments {
		if attachment.ObjectID != ref.ObjectID {
			continue
		}
		if ref.TaskPointID != "" && attachment.TaskPointID != ref.TaskPointID {
			continue
		}
		played := attachment.PlayedSeconds
		check := TaskCheck{
			CheckedAt:       c.now().UTC(),
			Source:          "chaoxing.card",
			PlayTimeSeconds: &played,
		}
		if attachment.PassedKnown {
			if attachment.Passed {
				check.Status = CheckConfirmed
			} else {
				check.Status = CheckUnconfirmed
			}
			check.Passed = attachment.Passed
			return TaskCheckResult{Check: check, UpdatedSession: scope.Session()}, nil
		}
		if attachment.Kind == "quiz" {
			submitted, reason, workErr := c.checkWorkSubmitted(ctx, scope, ref)
			if workErr != nil {
				return TaskCheckResult{
					Check:          TaskCheck{Status: CheckUnknown, CheckedAt: c.now().UTC(), Source: "chaoxing.work"},
					UpdatedSession: scope.Session(),
				}, workErr
			}
			workCheck := TaskCheck{CheckedAt: c.now().UTC(), Source: "chaoxing.work"}
			if submitted {
				workCheck.Status = CheckConfirmed
				workCheck.Passed = true
				workCheck.Note = "测验已提交或已批阅"
				if reason != "" {
					workCheck.Note += "(" + reason + ")"
				}
				return TaskCheckResult{Check: workCheck, UpdatedSession: scope.Session()}, nil
			}
			workCheck.Status = CheckUnconfirmed
			return TaskCheckResult{Check: workCheck, UpdatedSession: scope.Session()}, nil
		}
		if value, pendingKnown := pending[ref.ChapterID]; pendingKnown {
			check.Status = CheckUnconfirmed
			if value == 0 {
				check.Status = CheckConfirmed
				check.Passed = true
			}
			return TaskCheckResult{Check: check, UpdatedSession: scope.Session()}, nil
		}
		check.Status = CheckUnknown
		check.Note = "任务卡片没有明确的完成字段"
		return TaskCheckResult{Check: check, UpdatedSession: scope.Session()}, nil
	}
	return TaskCheckResult{
		Check:          TaskCheck{Status: CheckUnknown, CheckedAt: c.now().UTC(), Source: "chaoxing.card", Note: "任务卡片中未找到对应任务点"},
		UpdatedSession: scope.Session(),
	}, nil
}

func (c *Client) normalizeCoverURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return ""
	}
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	target, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if !target.IsAbs() {
		base, parseErr := url.Parse(c.endpoints.CourseList)
		if parseErr != nil {
			return ""
		}
		target = base.ResolveReference(target)
	}
	if target.Scheme == "http" && target.Port() == "" && c.allowedHost(target.Hostname()) {
		target.Scheme = "https"
	}
	if !c.allowedURL(target) || target.Fragment != "" || len(target.String()) > 2048 {
		return ""
	}
	return target.String()
}

// FetchCourseCover 使用无 Cookie 请求拉取平台课程封面并安全重编码为无元数据 JPEG。
func (c *Client) FetchCourseCover(ctx context.Context, source string) (CourseCoverImage, error) {
	unavailable := func() (CourseCoverImage, error) {
		return CourseCoverImage{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "课程封面暂不可用")
	}
	if !c.capabilities.AllowRead || source == "" || c.normalizeCoverURL(source) != source {
		return unavailable()
	}
	select {
	case c.coverSlots <- struct{}{}:
		defer func() { <-c.coverSlots }()
	case <-ctx.Done():
		return unavailable()
	}
	resp, err := c.send(ctx, requestSpec{
		method: http.MethodGet,
		rawURL: source,
		headers: map[string][]string{
			"User-Agent": {coverUserAgent},
			"Accept":     {"image/jpeg,image/png,image/webp,image/gif"},
			"Referer":    {"https://mooc2-ans.chaoxing.com/"},
		},
		jar:             nil,
		redirect:        redirectStandard,
		maxResponseSize: maxCoverSourceBytes,
	})
	if err != nil || resp.StatusCode != http.StatusOK || len(resp.Body) > maxCoverSourceBytes {
		return unavailable()
	}
	return protocol.NormalizeCourseCover(resp.Body)
}
