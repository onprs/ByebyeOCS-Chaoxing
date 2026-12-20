package chaoxing

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
	"golang.org/x/sync/errgroup"
)

const (
	coverUserAgent         = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	maxCoverSourceBytes    = 2 << 20
	courseReadMaxRetries   = 2
	maxShortRateLimitRetry = 2 * time.Second
)

var (
	errStructureChanged = errors.New("课程结构指纹已变化")
	courseReadBackoffs  = [...]time.Duration{100 * time.Millisecond, 250 * time.Millisecond}
)

type cardPageKey struct {
	chapterID string
	cardIndex int
}

// cardPageCache 仅在单次课程发现调用内暂存刚拉取的新鲜卡片页，用于探测复用与结构变化回退去重。
type cardPageCache struct {
	mu    sync.Mutex
	pages map[cardPageKey]protocol.CardPage
}

func newCardPageCache() *cardPageCache {
	return &cardPageCache{pages: map[cardPageKey]protocol.CardPage{}}
}

func (p *cardPageCache) get(chapterID string, cardIndex int) (protocol.CardPage, bool) {
	if p == nil {
		return protocol.CardPage{}, false
	}
	p.mu.Lock()
	page, ok := p.pages[cardPageKey{chapterID: chapterID, cardIndex: cardIndex}]
	p.mu.Unlock()
	return page, ok
}

func (p *cardPageCache) set(chapterID string, cardIndex int, page protocol.CardPage) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.pages[cardPageKey{chapterID: chapterID, cardIndex: cardIndex}] = page
	p.mu.Unlock()
}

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
	payload, err := c.doCourseRead(ctx, scope, http.MethodPost, c.endpoints.CourseList, form, "course_list", false)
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

// DiscoverCourseWithHint 结合上一版结构指纹跳过逐章页码枚举；指纹变化时自动复用目录与已拉卡片并刷新缓存。
func (c *Client) DiscoverCourseWithHint(ctx context.Context, session Session, course CourseRef, hint CourseStructureHint) (CourseSnapshot, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return CourseSnapshot{}, err
	}
	defer scope.Close()
	return c.discoverCourseWithHintScope(ctx, scope, course, hint)
}

func (c *Client) discoverCourseWithHintScope(ctx context.Context, scope *SessionScope, course CourseRef, hint CourseStructureHint) (CourseSnapshot, error) {
	if !c.capabilities.AllowRead {
		return CourseSnapshot{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "学习通只读适配未启用")
	}
	if hint.ModifiedAt <= 0 || len(hint.Indexes) == 0 {
		return c.discoverCourseWithScope(ctx, scope, course, nil, false)
	}
	catalog, err := c.readCatalog(ctx, scope, course)
	if err != nil {
		return CourseSnapshot{}, err
	}
	return c.discoverCourseFromCatalog(ctx, scope, course, catalog, &hint, false)
}

func (c *Client) discoverCourseWithScope(ctx context.Context, scope *SessionScope, course CourseRef, hint *CourseStructureHint, refreshIndexes bool) (CourseSnapshot, error) {
	if !c.capabilities.AllowRead {
		return CourseSnapshot{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "学习通只读适配未启用")
	}
	catalog, err := c.readCatalog(ctx, scope, course)
	if err != nil {
		return CourseSnapshot{}, err
	}
	return c.discoverCourseFromCatalog(ctx, scope, course, catalog, hint, refreshIndexes)
}

func (c *Client) discoverCourseFromCatalog(ctx context.Context, scope *SessionScope, course CourseRef, catalog CourseCatalog, hint *CourseStructureHint, refreshIndexes bool) (CourseSnapshot, error) {
	activeChapters := make([]int, 0, len(catalog.Chapters))
	for index, chapter := range catalog.Chapters {
		if chapter.IsGroup || chapter.Closed {
			continue
		}
		activeChapters = append(activeChapters, index)
	}
	if len(activeChapters) == 0 {
		return CourseSnapshot{
			Course:         course,
			Adapter:        AdapterVersion,
			Chapters:       catalog.Chapters,
			UpdatedSession: scope.Session(),
		}, nil
	}

	if hint != nil {
		normalizedIndexes := make(map[string][]int, len(activeChapters))
		structureMatched := true
		for _, chIdx := range activeChapters {
			chapterID := catalog.Chapters[chIdx].ChapterID
			known, exists := hint.Indexes[chapterID]
			if !exists {
				structureMatched = false
				break
			}
			if len(known) == 0 {
				normalizedIndexes[chapterID] = []int{0}
			} else {
				normalizedIndexes[chapterID] = append([]int(nil), known...)
			}
		}
		if !structureMatched {
			return c.discoverChaptersFromCatalog(ctx, scope, course, catalog, activeChapters, nil, true, nil)
		}

		normalizedHint := CourseStructureHint{ModifiedAt: hint.ModifiedAt, Indexes: normalizedIndexes}
		prefetched := newCardPageCache()

		// 先用首个有效章节的首张卡片做轻量指纹探测，避免课程变更时在途并发发出大量无效卡片请求。
		firstChapterID := catalog.Chapters[activeChapters[0]].ChapterID
		firstCardIndex := normalizedHint.Indexes[firstChapterID][0]
		probePage, probeErr := c.readCardPageWithSlot(ctx, scope, course, firstChapterID, firstCardIndex, nil)
		if probeErr != nil {
			return CourseSnapshot{}, probeErr
		}
		prefetched.set(firstChapterID, firstCardIndex, probePage)
		if probePage.ModifiedAt > 0 && probePage.ModifiedAt != normalizedHint.ModifiedAt {
			return c.discoverChaptersFromCatalog(ctx, scope, course, catalog, activeChapters, nil, true, prefetched)
		}

		snapshot, err := c.discoverChaptersFromCatalog(ctx, scope, course, catalog, activeChapters, &normalizedHint, false, prefetched)
		if errors.Is(err, errStructureChanged) {
			return c.discoverChaptersFromCatalog(ctx, scope, course, catalog, activeChapters, nil, true, prefetched)
		}
		return snapshot, err
	}

	return c.discoverChaptersFromCatalog(ctx, scope, course, catalog, activeChapters, nil, refreshIndexes, nil)
}

type chapterDiscoverState struct {
	indexes []int
	pages   []protocol.CardPage
}

type cardFetchTask struct {
	chapterIdx int
	cardPos    int
	chapterID  string
	cardIndex  int
}

func (c *Client) discoverChaptersFromCatalog(
	ctx context.Context,
	scope *SessionScope,
	course CourseRef,
	catalog CourseCatalog,
	activeChapters []int,
	hint *CourseStructureHint,
	refreshIndexes bool,
	prefetched *cardPageCache,
) (CourseSnapshot, error) {
	chapters := make([]Chapter, len(catalog.Chapters))
	copy(chapters, catalog.Chapters)
	snapshot := CourseSnapshot{
		Course:   course,
		Adapter:  AdapterVersion,
		Chapters: chapters,
	}

	concurrency := max(1, c.chapterConcurrency())
	courseSlots := make(chan struct{}, concurrency)
	states := make([]chapterDiscoverState, len(chapters))
	var observed atomic.Int64

	group, readCtx := errgroup.WithContext(ctx)
	cardJobs := make(chan cardFetchTask, max(concurrency*4, 32))

	// 阶段 1：并发解析或读取各章节卡片页码，命中预取的卡片直接落位，未命中的即时投入卡片并发队列。
	group.Go(func() error {
		defer close(cardJobs)
		if hint != nil {
			for _, chIdx := range activeChapters {
				chapterID := chapters[chIdx].ChapterID
				indexes := hint.Indexes[chapterID]
				states[chIdx].indexes = indexes
				states[chIdx].pages = make([]protocol.CardPage, len(indexes))
				for pos, cardIndex := range indexes {
					if cached, ok := prefetched.get(chapterID, cardIndex); ok {
						states[chIdx].pages[pos] = cached
						if cached.ModifiedAt > 0 {
							observed.CompareAndSwap(0, cached.ModifiedAt)
						}
						continue
					}
					select {
					case cardJobs <- cardFetchTask{chapterIdx: chIdx, cardPos: pos, chapterID: chapterID, cardIndex: cardIndex}:
					case <-readCtx.Done():
						return readCtx.Err()
					}
				}
			}
			return nil
		}

		indexGroup, indexCtx := errgroup.WithContext(readCtx)
		chapterQueue := make(chan int)
		indexGroup.Go(func() error {
			defer close(chapterQueue)
			for _, chIdx := range activeChapters {
				select {
				case chapterQueue <- chIdx:
				case <-indexCtx.Done():
					return indexCtx.Err()
				}
			}
			return nil
		})
		for range min(concurrency, len(activeChapters)) {
			indexGroup.Go(func() error {
				for chIdx := range chapterQueue {
					chapterID := chapters[chIdx].ChapterID
					indexes, err := c.chapterCardIndexesWithSlot(indexCtx, scope, course, chapterID, refreshIndexes, courseSlots)
					if err != nil {
						return err
					}
					states[chIdx].indexes = indexes
					states[chIdx].pages = make([]protocol.CardPage, len(indexes))
					for pos, cardIndex := range indexes {
						if cached, ok := prefetched.get(chapterID, cardIndex); ok {
							states[chIdx].pages[pos] = cached
							if cached.ModifiedAt > 0 {
								observed.CompareAndSwap(0, cached.ModifiedAt)
							}
							continue
						}
						select {
						case cardJobs <- cardFetchTask{chapterIdx: chIdx, cardPos: pos, chapterID: chapterID, cardIndex: cardIndex}:
						case <-indexCtx.Done():
							return indexCtx.Err()
						}
					}
				}
				return nil
			})
		}
		return indexGroup.Wait()
	})

	// 阶段 2：卡片级并发池消费待拉卡片（单章节多张卡片自动并行），统一受 courseSlots 与全局 discoverSlots 约束。
	for range concurrency {
		group.Go(func() error {
			for task := range cardJobs {
				page, err := c.readCardPageWithSlot(readCtx, scope, course, task.chapterID, task.cardIndex, courseSlots)
				if err != nil {
					return err
				}
				if prefetched != nil {
					prefetched.set(task.chapterID, task.cardIndex, page)
				}
				if page.ModifiedAt > 0 {
					observed.CompareAndSwap(0, page.ModifiedAt)
					if hint != nil && page.ModifiedAt != hint.ModifiedAt {
						return errStructureChanged
					}
				}
				states[task.chapterIdx].pages[task.cardPos] = page
			}
			return nil
		})
	}

	if err := group.Wait(); err != nil {
		return CourseSnapshot{}, err
	}

	// 阶段 3：按章节原始顺序组装附件、核对冲突、结合目录待完成计数推导任务点完成态，并在 Hint 验证通过后回填缓存。
	for _, chIdx := range activeChapters {
		chapterID := chapters[chIdx].ChapterID
		state := states[chIdx]
		attachments, skipped, err := assembleChapterAttachments(state.indexes, state.pages)
		if err != nil {
			return CourseSnapshot{}, err
		}
		taskPointCount := 0
		knownUnpassedCount := 0
		for _, attachment := range attachments {
			if attachment.TaskPointID != "" {
				taskPointCount++
				if attachment.PassedKnown && !attachment.Passed {
					knownUnpassedCount++
				}
			}
		}
		if count, ok := catalog.Pending[chapterID]; ok {
			for itemIndex := range attachments {
				item := &attachments[itemIndex]
				if item.PassedKnown || item.TaskPointID == "" {
					continue
				}
				if count == 0 {
					if knownUnpassedCount == 0 {
						item.PassedKnown, item.Passed = true, true
					}
				} else if taskPointCount == 1 && count == 1 && item.Kind != "quiz" {
					item.PassedKnown, item.Passed = true, false
				}
			}
		}
		snapshot.SkippedAttachments += skipped
		snapshot.Chapters[chIdx].CardIndexes = append([]int(nil), state.indexes...)
		snapshot.Chapters[chIdx].Attachments = attachments
		if hint != nil && c.endpoints.Study != "" {
			c.seedCardIndexes(ctx, c.resourceKey(course, chapterID), state.indexes)
		}
	}
	snapshot.PlatformModifiedAt = observed.Load()
	snapshot.UpdatedSession = scope.Session()
	return snapshot, nil
}

func assembleChapterAttachments(indexes []int, pages []protocol.CardPage) ([]Attachment, int, error) {
	var result []Attachment
	skipped := 0
	seen := map[string]Attachment{}
	for pos, cardIndex := range indexes {
		page := pages[pos]
		skipped += page.Skipped
		for _, attachment := range page.Attachments {
			key := attachment.TaskPointID
			if key == "" {
				key = "resource/" + strconv.Itoa(cardIndex) + "/" + attachment.ObjectID
			}
			if previous, exists := seen[key]; exists {
				if previous.ObjectID != attachment.ObjectID || previous.Kind != attachment.Kind || previous.PassedKnown != attachment.PassedKnown || previous.Passed != attachment.Passed {
					return nil, 0, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeTaskConflict, "章节卡片含相互冲突的任务点标识")
				}
				continue
			}
			seen[key] = attachment
			attachment.SortOrder = len(result)
			result = append(result, attachment)
		}
	}
	return result, skipped, nil
}

func (c *Client) acquireDiscoverSlot(ctx context.Context, courseSlots chan struct{}) (func(), error) {
	if courseSlots != nil {
		select {
		case courseSlots <- struct{}{}:
		case <-ctx.Done():
			return nil, requestFailure(ctx.Err(), "请求已取消")
		}
	}
	select {
	case c.discoverSlots <- struct{}{}:
	case <-ctx.Done():
		if courseSlots != nil {
			<-courseSlots
		}
		return nil, requestFailure(ctx.Err(), "请求已取消")
	}
	return func() {
		<-c.discoverSlots
		if courseSlots != nil {
			<-courseSlots
		}
	}, nil
}

func (c *Client) doCourseRead(ctx context.Context, scope *SessionScope, method, rawURL string, form url.Values, role string, allowShortRateLimitRetry bool) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt <= courseReadMaxRetries; attempt++ {
		payload, err := c.doPlatform(ctx, scope, method, rawURL, form, role)
		if err == nil {
			return payload, nil
		}
		lastErr = err
		var protoErr *protocol.Error
		if !errors.As(err, &protoErr) || protoErr == nil {
			return nil, err
		}
		var delay time.Duration
		switch {
		case protoErr.Class == protocol.FailureTransient && attempt < courseReadMaxRetries:
			delay = courseReadBackoffs[attempt]
		case allowShortRateLimitRetry && protoErr.Class == protocol.FailureRateLimited && attempt == 0 && protoErr.RetryAfterDuration() > 0 && protoErr.RetryAfterDuration() <= maxShortRateLimitRetry:
			delay = protoErr.RetryAfterDuration()
		default:
			return nil, err
		}
		if waitErr := c.wait(ctx, delay); waitErr != nil {
			return nil, requestFailure(waitErr, "平台请求等待中断")
		}
	}
	return nil, lastErr
}

func (c *Client) readCatalog(ctx context.Context, scope *SessionScope, course CourseRef) (CourseCatalog, error) {
	query := url.Values{
		"courseid": {course.CourseID},
		"clazzid":  {course.ClassID},
		"cpi":      {course.CPI},
		"ut":       {"s"},
	}
	payload, err := c.doCourseRead(ctx, scope, http.MethodGet, c.endpoints.Catalog, query, "catalog", true)
	if err != nil {
		return CourseCatalog{}, err
	}
	return protocol.ParseCourseCatalog(payload, course, c.maxChapters())
}

func (c *Client) chapterCardIndexesWithSlot(ctx context.Context, scope *SessionScope, course CourseRef, chapterID string, refresh bool, courseSlots chan struct{}) ([]int, error) {
	if c.endpoints.Study == "" {
		return []int{0}, nil
	}
	load := func() ([]int, error) {
		release, err := c.acquireDiscoverSlot(ctx, courseSlots)
		if err != nil {
			return nil, err
		}
		defer release()
		query := url.Values{
			"courseId":         {course.CourseID},
			"clazzid":          {course.ClassID},
			"chapterId":        {chapterID},
			"cpi":              {course.CPI},
			"verificationcode": {""},
			"mooc2":            {"1"},
		}
		payload, err := c.doCourseRead(ctx, scope, http.MethodGet, c.endpoints.Study, query, "chapter_study", true)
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

func (c *Client) readCardPageWithSlot(ctx context.Context, scope *SessionScope, course CourseRef, chapterID string, cardIndex int, courseSlots chan struct{}) (protocol.CardPage, error) {
	if cardIndex < 0 || cardIndex >= protocol.MaxChapterCards {
		return protocol.CardPage{}, protocol.Fail(protocol.FailureInvalidTask, protocol.CodeInvalidTask, "任务卡片页码无效")
	}
	release, err := c.acquireDiscoverSlot(ctx, courseSlots)
	if err != nil {
		return protocol.CardPage{}, err
	}
	defer release()
	return c.readCardPageAtIndex(ctx, scope, course, chapterID, cardIndex)
}

func (c *Client) readCardPageAtIndex(ctx context.Context, scope *SessionScope, course CourseRef, chapterID string, cardIndex int) (protocol.CardPage, error) {
	if cardIndex < 0 || cardIndex >= protocol.MaxChapterCards {
		return protocol.CardPage{}, protocol.Fail(protocol.FailureInvalidTask, protocol.CodeInvalidTask, "任务卡片页码无效")
	}
	cardURL := protocol.CardsURL(c.endpoints.Cards, course, chapterID, cardIndex)
	payload, err := c.doCourseRead(ctx, scope, http.MethodGet, cardURL, nil, "course_cards", true)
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
	pageHasKnownUnpassed := false
	for _, item := range page.Attachments {
		if item.TaskPointID != "" && item.PassedKnown && !item.Passed {
			pageHasKnownUnpassed = true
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
		if attachment.Kind == "quiz" && attachment.TaskPointID != "" {
			workRef := ref
			if workRef.TaskPointID == "" {
				workRef.TaskPointID = attachment.TaskPointID
			}
			submitted, reason, workErr := c.checkWorkSubmitted(ctx, scope, workRef)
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
		if attachment.TaskPointID != "" {
			catalog, catErr := c.readCatalog(ctx, scope, ref.Course)
			if catErr != nil {
				return TaskCheckResult{Check: TaskCheck{Status: CheckUnknown}, UpdatedSession: scope.Session()}, catErr
			}
			if value, pendingKnown := catalog.Pending[ref.ChapterID]; pendingKnown {
				if value == 0 {
					if pageHasKnownUnpassed {
						check.Status = CheckUnknown
						check.Note = "目录完成状态与当前卡片任务点冲突"
						return TaskCheckResult{Check: check, UpdatedSession: scope.Session()}, nil
					}
					check.Status = CheckConfirmed
					check.Passed = true
					return TaskCheckResult{Check: check, UpdatedSession: scope.Session()}, nil
				}
				check.Status = CheckUnconfirmed
				return TaskCheckResult{Check: check, UpdatedSession: scope.Session()}, nil
			}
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
// 封面由独立 coverSlots 并发控制，不挤占主站课程同步的限流配额。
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
		skipRateLimit:   true,
	})
	if err != nil || resp.StatusCode != http.StatusOK || len(resp.Body) > maxCoverSourceBytes {
		return unavailable()
	}
	return protocol.NormalizeCourseCover(resp.Body)
}
