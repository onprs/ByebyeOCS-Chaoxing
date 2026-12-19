package chaoxing

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

// MediaPrepareRequest 是音视频分步执行准备阶段入参。
type MediaPrepareRequest struct {
	Task                 TaskRef `json:"task"`
	TaskKind             string  `json:"task_kind,omitempty"`
	MediaDurationSeconds float64 `json:"media_duration_seconds,omitempty"`
}

// MediaRunRequest 是托管执行完整音视频或文档任务的入参。
type MediaRunRequest struct {
	Task                 TaskRef `json:"task"`
	TaskKind             string  `json:"task_kind,omitempty"`
	MediaDurationSeconds float64 `json:"media_duration_seconds,omitempty"`
	StopRequested        bool    `json:"stop_requested,omitempty"`
}

// PrepareMedia 读取任务卡片、播放器文档与视频元数据，返回可持久化/跨进程恢复的 MediaPlan。
// 本方法不执行长时等待，适合 Android ForegroundService / WorkManager 或外部任务队列编排。
func (c *Client) PrepareMedia(ctx context.Context, session Session, req MediaPrepareRequest) (MediaPlan, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return MediaPlan{}, err
	}
	defer scope.Close()
	return c.prepareMediaWithScope(ctx, scope, req)
}

func (c *Client) prepareMediaWithScope(ctx context.Context, scope *SessionScope, req MediaPrepareRequest) (MediaPlan, error) {
	if !c.capabilities.AllowExecute {
		return MediaPlan{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "原生请求执行未启用或未授权")
	}
	if err := validateMediaTaskRef(req.Task); err != nil {
		return MediaPlan{}, err
	}
	if req.TaskKind != "" && req.TaskKind != "video" && req.TaskKind != "audio" {
		return MediaPlan{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "当前任务类型不支持音视频分步准备")
	}
	cardsURL := protocol.CardsURL(c.endpoints.Cards, req.Task.Course, req.Task.ChapterID, req.Task.CardIndex)
	cardBody, err := c.doMediaGet(ctx, scope, cardsURL, "https://"+hostFromURL(cardsURL)+"/", "course_cards")
	if err != nil {
		return MediaPlan{}, err
	}
	cardCtx, err := protocol.ParseMediaCardContext(cardBody, req.Task, req.TaskKind, cardsURL, c.allowedURL)
	if err != nil {
		return MediaPlan{}, err
	}
	if _, err := c.doMediaGet(ctx, scope, cardCtx.PlayerURL, cardsURL, "player"); err != nil {
		return MediaPlan{}, err
	}
	statusBody, err := c.doMediaGet(ctx, scope, cardCtx.StatusURL, cardCtx.PlayerURL, "metadata")
	if err != nil {
		return MediaPlan{}, err
	}
	meta, err := protocol.ParseMediaStatus(statusBody, cardCtx, req.MediaDurationSeconds, float64(c.execution.MaxDurationSec))
	if err != nil {
		return MediaPlan{}, err
	}
	started := c.now().UTC()
	deadline := started.Add(time.Duration(meta.DurationSec-meta.InitialPositionSec)*time.Second + time.Duration(c.execution.ConfirmGraceSec)*time.Second)
	return MediaPlan{
		Task:                req.Task,
		TaskKind:            cardCtx.TaskKind,
		MediaType:           cardCtx.MediaType,
		UserID:              cardCtx.UserID,
		CardsURL:            cardsURL,
		PlayerURL:           cardCtx.PlayerURL,
		ReportURL:           meta.ReportURL,
		OtherInfo:           cardCtx.OtherInfo,
		RT:                  cardCtx.RT,
		AttDuration:         cardCtx.AttDuration,
		AttDurationEnc:      cardCtx.AttDurationEnc,
		VideoFaceCaptureEnc: cardCtx.VideoFaceCaptureEnc,
		EngineInfo:          cardCtx.EngineInfo,
		DurationSec:         meta.DurationSec,
		InitialPositionSec:  meta.InitialPositionSec,
		CurrentPositionSec:  meta.InitialPositionSec,
		ReportIntervalSec:   cardCtx.ReportIntervalSec,
		StartedAt:           started,
		DeadlineAt:          deadline,
		UpdatedSession:      scope.Session(),
	}, nil
}

// StepMedia 按给定断点计划发送单次签名进度心跳，返回下次建议上报延迟与更新后的断点。
func (c *Client) StepMedia(ctx context.Context, session Session, req MediaStepRequest) (MediaStepResult, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return MediaStepResult{}, err
	}
	defer scope.Close()
	return c.stepMediaWithScope(ctx, scope, req)
}

func (c *Client) stepMediaWithScope(ctx context.Context, scope *SessionScope, req MediaStepRequest) (MediaStepResult, error) {
	if !c.capabilities.AllowExecute {
		return MediaStepResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "原生请求执行未启用或未授权")
	}
	plan := req.Plan
	if err := validateMediaTaskRef(plan.Task); err != nil {
		return MediaStepResult{}, err
	}
	if plan.DurationSec < 1 || plan.ReportIntervalSec < 30 || plan.ReportIntervalSec > 300 {
		return MediaStepResult{}, protocol.Fail(protocol.FailureInvalidTask, protocol.CodeInvalidTask, "媒体执行计划参数无效")
	}
	if c.execution.MaxDurationSec > 0 && int64(plan.DurationSec) > c.execution.MaxDurationSec {
		return MediaStepResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "媒体总时长超出客户端允许上限")
	}
	if req.Event != 0 && req.Event != 3 && req.Event != 4 {
		return MediaStepResult{}, protocol.Fail(protocol.FailureInvalidTask, protocol.CodeInvalidTask, "媒体上报事件码无效")
	}
	reportURL, err := url.Parse(plan.ReportURL)
	if err != nil || !c.allowedURL(reportURL) || reportURL.RawQuery != "" || reportURL.Fragment != "" ||
		!(strings.HasPrefix(reportURL.Path, "/multimedia/log/a/") || strings.HasPrefix(reportURL.Path, "/mooc-ans/multimedia/log/a/")) {
		return MediaStepResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamBlockedURL, "原生请求地址未通过平台范围校验")
	}
	if !plan.DeadlineAt.IsZero() && !c.now().Before(plan.DeadlineAt) && !(req.Event == 4 && plan.Passed) {
		return MediaStepResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaBudgetExceeded, "原生请求已达到执行预算，平台未确认完成")
	}
	position := plan.CurrentPositionSec
	if req.PositionSec != nil {
		position = *req.PositionSec
	} else if req.Event == 3 && !plan.InitialReported {
		position = plan.InitialPositionSec
	} else if !plan.StartedAt.IsZero() {
		elapsed := c.now().Sub(plan.StartedAt)
		computed := min(plan.DurationSec, plan.InitialPositionSec+int(max(elapsed, 0)/time.Second))
		if computed > position {
			position = computed
		}
	}
	if position < 0 || position > plan.DurationSec {
		return MediaStepResult{}, protocol.Fail(protocol.FailureInvalidTask, protocol.CodeInvalidTask, "任务位置超出平台时长")
	}
	signed, err := protocol.SignMediaProgress(protocol.ProgressSignParams{
		CourseID:            plan.Task.Course.CourseID,
		ClassID:             plan.Task.Course.ClassID,
		UserID:              plan.UserID,
		TaskPointID:         plan.Task.TaskPointID,
		ObjectID:            plan.Task.ObjectID,
		PositionSec:         position,
		DurationSec:         plan.DurationSec,
		Event:               req.Event,
		OtherInfo:           plan.OtherInfo,
		RT:                  plan.RT,
		MediaType:           plan.MediaType,
		TimestampMs:         c.now().UnixMilli(),
		AttDuration:         plan.AttDuration,
		AttDurationEnc:      plan.AttDurationEnc,
		VideoFaceCaptureEnc: plan.VideoFaceCaptureEnc,
		EngineInfo:          plan.EngineInfo,
		ReportURL:           plan.ReportURL,
	})
	if err != nil {
		return MediaStepResult{}, err
	}
	referer := plan.PlayerURL
	if referer == "" {
		referer = plan.CardsURL
	}
	body, err := c.doMediaGet(ctx, scope, signed.URL, referer, "progress")
	if err != nil {
		return MediaStepResult{}, err
	}
	passed, err := protocol.ParseProgressReportResponse(body)
	if err != nil {
		return MediaStepResult{}, err
	}
	obs := makeMediaObservation(position, plan.DurationSec, c.now().UTC())
	plan.CurrentPositionSec = position
	plan.InitialReported = true
	plan.Passed = passed
	plan.UpdatedSession = scope.Session()
	nextAfterMs := int64(0)
	if !passed {
		nextAfterMs = int64(plan.ReportIntervalSec) * 1000
		if !plan.DeadlineAt.IsZero() {
			rem := plan.DeadlineAt.Sub(c.now()).Milliseconds()
			if rem <= 0 {
				nextAfterMs = 0
			} else if rem < nextAfterMs {
				nextAfterMs = rem
			}
		}
	}
	return MediaStepResult{
		Passed:            passed,
		Completed:         passed,
		NextReportAfterMs: nextAfterMs,
		Observation:       obs,
		Plan:              plan,
		UpdatedSession:    plan.UpdatedSession,
	}, nil
}

// ExecuteDocument 执行文档或阅读任务点上报，并在受理后执行一次幂等复查。
func (c *Client) ExecuteDocument(ctx context.Context, session Session, task TaskRef) (DocumentExecuteResult, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return DocumentExecuteResult{}, err
	}
	defer scope.Close()
	return c.executeDocumentWithScope(ctx, scope, task)
}

func (c *Client) executeDocumentWithScope(ctx context.Context, scope *SessionScope, task TaskRef) (DocumentExecuteResult, error) {
	if !c.capabilities.AllowExecute {
		return DocumentExecuteResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "原生请求执行未启用或未授权")
	}
	if err := validateMediaTaskRef(task); err != nil {
		return DocumentExecuteResult{}, err
	}
	select {
	case c.execSlots <- struct{}{}:
		defer func() { <-c.execSlots }()
	default:
		return DocumentExecuteResult{}, protocol.FailWithRetry(protocol.FailureRateLimited, protocol.CodeUpstreamRateLimited, "原生请求执行已达到并发上限", 30*time.Second)
	}
	return c.executeDocumentLocked(ctx, scope, task)
}

func (c *Client) executeDocumentLocked(ctx context.Context, scope *SessionScope, task TaskRef) (DocumentExecuteResult, error) {
	cardsURL := protocol.CardsURL(c.endpoints.Cards, task.Course, task.ChapterID, task.CardIndex)
	payload, err := c.doMediaGet(ctx, scope, cardsURL, cardsURL, "cards")
	if err != nil {
		return DocumentExecuteResult{}, err
	}
	docCtx, err := protocol.ParseDocumentCardContext(payload, task)
	if err != nil {
		return DocumentExecuteResult{}, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		jobURL, buildErr := protocol.BuildDocumentJobURL(cardsURL, docCtx, task, c.now().UnixMilli())
		if buildErr != nil {
			return DocumentExecuteResult{}, buildErr
		}
		respBody, getErr := c.doMediaGet(ctx, scope, jobURL, cardsURL, "document")
		if getErr != nil {
			return DocumentExecuteResult{}, getErr
		}
		accepted, completion, parseErr := protocol.ParseDocumentJobResponse(respBody, c.now())
		if parseErr != nil {
			return DocumentExecuteResult{}, parseErr
		}
		if accepted && completion != nil {
			return DocumentExecuteResult{
				Completed:          true,
				PlatformCompletion: completion,
				Observation:        Observation{Source: "chaoxing-http", ObservedAt: c.now().UTC(), Note: "文档考核点已完成"},
				UpdatedSession:     scope.Session(),
			}, nil
		}
		if !accepted || attempt > 0 {
			break
		}
		if waitErr := c.wait(ctx, time.Second); waitErr != nil {
			return DocumentExecuteResult{}, requestFailure(waitErr, "文档复查已停止")
		}
	}
	return DocumentExecuteResult{
		Completed:      true,
		Observation:    Observation{Source: "chaoxing-http", ObservedAt: c.now().UTC(), Note: "文档请求已接受，等待平台确认"},
		UpdatedSession: scope.Session(),
	}, nil
}

// RunMedia 基于 PrepareMedia + StepMedia 托管执行完整视频、音频或文档任务点。
// onEvent 可选，每次上报产生新观察时触发；支持通过 ctx 取消安全停止。
func (c *Client) RunMedia(ctx context.Context, session Session, req MediaRunRequest, onEvent func(context.Context, MediaEvent) error) (ExecutionResult, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return ExecutionResult{}, err
	}
	defer scope.Close()
	return c.runMediaWithScope(ctx, scope, req, onEvent)
}

func (c *Client) runMediaWithScope(ctx context.Context, scope *SessionScope, req MediaRunRequest, onEvent func(context.Context, MediaEvent) error) (ExecutionResult, error) {
	result := ExecutionResult{}
	if !c.capabilities.AllowExecute {
		return result, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "原生请求执行未启用或未授权")
	}
	if req.StopRequested || ctx.Err() != nil {
		result.StopAcknowledged = true
		result.UpdatedSession = scope.Session()
		return result, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "原生请求执行已停止")
	}
	if err := validateMediaTaskRef(req.Task); err != nil {
		return result, err
	}
	if req.TaskKind != "" && !c.Capabilities().Supports(req.TaskKind) {
		return result, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "当前任务类型尚未支持原生执行")
	}
	select {
	case c.execSlots <- struct{}{}:
		defer func() { <-c.execSlots }()
	default:
		return result, protocol.FailWithRetry(protocol.FailureRateLimited, protocol.CodeUpstreamRateLimited, "原生请求执行已达到并发上限", 30*time.Second)
	}

	if req.TaskKind == "document" {
		docRes, err := c.executeDocumentLocked(ctx, scope, req.Task)
		result.Completed = docRes.Completed
		result.Observation = docRes.Observation
		result.Media = docRes.Media
		result.PlatformCompletion = docRes.PlatformCompletion
		result.UpdatedSession = scope.Session()
		if err != nil {
			if ctx.Err() != nil {
				result.Completed = false
				result.StopAcknowledged = true
				return result, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "原生请求执行已按停止请求中断")
			}
			return result, err
		}
		if onEvent != nil {
			sessCopy := result.UpdatedSession
			if cbErr := onEvent(ctx, MediaEvent{Type: "completed", Observation: result.Observation, Passed: result.PlatformCompletion != nil && result.PlatformCompletion.Passed, UpdatedSession: &sessCopy}); cbErr != nil {
				return result, cbErr
			}
		}
		return result, nil
	}

	plan, err := c.prepareMediaWithScope(ctx, scope, MediaPrepareRequest{
		Task:                 req.Task,
		TaskKind:             req.TaskKind,
		MediaDurationSeconds: req.MediaDurationSeconds,
	})
	if err != nil {
		if ctx.Err() != nil {
			result.StopAcknowledged = true
			result.UpdatedSession = scope.Session()
			return result, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "原生请求执行已按停止请求中断")
		}
		return result, err
	}

	initialPos := plan.InitialPositionSec
	stepRes, err := c.stepMediaWithScope(ctx, scope, MediaStepRequest{
		Plan:        plan,
		PositionSec: &initialPos,
		Event:       3,
	})
	plan = stepRes.Plan
	if plan.DurationSec == 0 {
		plan = MediaPlan{}
	}
	result.Observation = stepRes.Observation
	result.UpdatedSession = scope.Session()
	if err != nil {
		if ctx.Err() != nil {
			result.Completed = false
			result.StopAcknowledged = true
			return result, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "原生请求执行已按停止请求中断")
		}
		return result, err
	}
	planCopy := plan
	result.Plan = &planCopy
	if onEvent != nil {
		sessCopy := result.UpdatedSession
		if cbErr := onEvent(ctx, MediaEvent{Type: "observation", Observation: result.Observation, Passed: stepRes.Passed, Plan: &planCopy, UpdatedSession: &sessCopy}); cbErr != nil {
			return result, cbErr
		}
	}
	if stepRes.Passed {
		result.Completed = true
		return result, nil
	}

	interval := time.Duration(plan.ReportIntervalSec) * time.Second
	for {
		remaining := plan.DeadlineAt.Sub(c.now())
		if remaining <= 0 {
			return result, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaBudgetExceeded, "原生请求已达到执行预算，平台未确认完成")
		}
		if remaining < interval {
			if waitErr := c.wait(ctx, remaining); waitErr != nil {
				result.Completed = false
				result.StopAcknowledged = true
				result.UpdatedSession = scope.Session()
				return result, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "原生请求执行已按停止请求中断")
			}
			return result, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaBudgetExceeded, "原生请求已达到执行预算，平台未确认完成")
		}
		if waitErr := c.wait(ctx, interval); waitErr != nil {
			result.Completed = false
			result.StopAcknowledged = true
			result.UpdatedSession = scope.Session()
			return result, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "原生请求执行已按停止请求中断")
		}

		elapsed := c.now().Sub(plan.StartedAt)
		pos := min(plan.DurationSec, plan.InitialPositionSec+int(max(elapsed, 0)/time.Second))
		stepRes, err = c.stepMediaWithScope(ctx, scope, MediaStepRequest{
			Plan:        plan,
			PositionSec: &pos,
			Event:       0,
		})
		result.UpdatedSession = scope.Session()
		if err != nil {
			if ctx.Err() != nil {
				result.Completed = false
				result.StopAcknowledged = true
				return result, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "原生请求执行已按停止请求中断")
			}
			return result, err
		}
		plan = stepRes.Plan
		nextPlanCopy := plan
		result.Plan = &nextPlanCopy
		result.Observation = stepRes.Observation
		if onEvent != nil {
			sessCopy := result.UpdatedSession
			if cbErr := onEvent(ctx, MediaEvent{Type: "observation", Observation: result.Observation, Passed: stepRes.Passed, Plan: &nextPlanCopy, UpdatedSession: &sessCopy}); cbErr != nil {
				return result, cbErr
			}
		}
		if stepRes.Passed {
			if pos == plan.DurationSec {
				finalRes, finalErr := c.stepMediaWithScope(ctx, scope, MediaStepRequest{
					Plan:        plan,
					PositionSec: &pos,
					Event:       4,
				})
				if finalErr != nil {
					if ctx.Err() != nil {
						result.Completed = false
						result.StopAcknowledged = true
						result.UpdatedSession = scope.Session()
						return result, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "原生请求执行已按停止请求中断")
					}
					return result, finalErr
				}
				plan = finalRes.Plan
				finalPlanCopy := plan
				result.Plan = &finalPlanCopy
				result.UpdatedSession = scope.Session()
			}
			result.Completed = true
			return result, nil
		}
	}
}

func validateMediaTaskRef(task TaskRef) error {
	for _, value := range []string{task.Course.CourseID, task.Course.ClassID, task.Course.CPI, task.ChapterID, task.ObjectID, task.TaskPointID} {
		if !protocol.ValidateProtocolID(value) {
			return protocol.Fail(protocol.FailureInvalidTask, protocol.CodeInvalidTask, "任务缺少有效的课程、章节或任务点标识")
		}
	}
	if task.CardIndex < 0 || task.CardIndex >= protocol.MaxChapterCards {
		return protocol.Fail(protocol.FailureInvalidTask, protocol.CodeInvalidTask, "任务卡片页码无效")
	}
	return nil
}

func makeMediaObservation(position, duration int, observedAt time.Time) Observation {
	dur := float64(duration)
	pos := float64(position)
	frac := math.Min(1, pos/dur)
	return Observation{
		Fraction:        &frac,
		PositionSeconds: &pos,
		DurationSeconds: &dur,
		Source:          "chaoxing-http",
		ObservedAt:      observedAt,
		Note:            "原生请求执行记录",
	}
}

func (c *Client) doMediaGet(ctx context.Context, scope *SessionScope, address, referer, role string) ([]byte, error) {
	target, err := url.Parse(address)
	if err != nil || !c.allowedURL(target) || target.Fragment != "" {
		return nil, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamBlockedURL, "原生请求地址未通过平台范围校验")
	}
	headers := map[string][]string{
		"User-Agent":      {scope.userAgent},
		"Accept":          {"application/json,text/html;q=0.9,*/*;q=0.8"},
		"Accept-Language": {"zh-CN,zh;q=0.9"},
		"Referer":         {referer},
	}
	if role == "progress" || role == "course_cards" {
		headers["X-Requested-With"] = []string{"XMLHttpRequest"}
	}
	resp, err := c.send(ctx, requestSpec{
		method:   http.MethodGet,
		rawURL:   target.String(),
		headers:  headers,
		jar:      scope.jar,
		redirect: redirectStandard,
	})
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return nil, protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeUpstreamUnauthorized, "平台身份已失效")
	case http.StatusForbidden:
		return nil, protocol.Fail(protocol.FailureForbidden, protocol.CodeUpstreamForbidden, "平台拒绝原生请求，已停止执行")
	case http.StatusTooManyRequests:
		delay := time.Minute
		if seconds, parseErr := strconv.Atoi(headerGet(resp.Headers, "Retry-After")); parseErr == nil && seconds > 0 && seconds <= 86400 {
			delay = time.Duration(seconds) * time.Second
		}
		return nil, protocol.FailWithRetry(protocol.FailureRateLimited, protocol.CodeUpstreamRateLimited, "平台限流，已停止执行", delay)
	case http.StatusOK:
	default:
		return nil, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamUnavailable, "平台原生请求未成功")
	}
	data := resp.Body
	lower := strings.ToLower(string(data))
	if strings.HasPrefix(strings.TrimSpace(lower), "captcha:") {
		return nil, protocol.Fail(protocol.FailureVerificationNeeded, protocol.CodeVerificationRequired, "平台要求验证，已停止执行")
	}
	if strings.HasPrefix(strings.TrimSpace(lower), "<") {
		if failure := protocol.WorkControlFailureFromHTML(data); failure != nil {
			return nil, failure
		}
	}
	var challenge map[string]any
	if json.Unmarshal(data, &challenge) == nil {
		if failure := protocol.ClassifyWorkFields(challenge); failure != nil {
			return nil, failure
		}
		for _, key := range []string{"error", "message", "msg"} {
			message := strings.ToLower(protocol.TextValue(challenge[key]))
			if failure := protocol.ClassifyWorkMessage(message); failure != nil {
				return nil, failure
			}
			if strings.Contains(message, "captcha") || strings.Contains(message, "验证码") {
				return nil, protocol.Fail(protocol.FailureVerificationNeeded, protocol.CodeVerificationRequired, "平台要求验证，已停止执行")
			}
		}
	}
	if strings.Contains(lower, "fanyalogin") || strings.Contains(lower, "passport2.chaoxing.com/login") {
		return nil, protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeSessionExpired, "平台要求重新登录")
	}
	return data, nil
}
