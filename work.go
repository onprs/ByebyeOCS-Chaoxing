package chaoxing

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
	"github.com/onprs/ByebyeOCS-Chaoxing/secretfont"
)

// WorkReadRequest 是章节测验读取入参。
type WorkReadRequest struct {
	Task TaskRef `json:"task"`
	// SkipMedia 为 true 时跳过题目图片与音频下载（适合仅检查题干或快速预览）。
	SkipMedia bool `json:"skip_media,omitempty"`
}

// WorkPrepareSubmitRequest 是两阶段测验提交第一阶段入参。
type WorkPrepareSubmitRequest struct {
	Task        TaskRef      `json:"task"`
	Fingerprint string       `json:"fingerprint"`
	Answers     []WorkAnswer `json:"answers"`
}

// WorkCommitSubmitRequest 是两阶段测验提交第二阶段入参。
type WorkCommitSubmitRequest struct {
	Plan WorkSubmissionPlan `json:"plan"`
}

// WorkSubmitRequest 是一键重读核对并提交测验答案的入参（支持可选 Go BeforePost 钩子）。
type WorkSubmitRequest struct {
	Task        TaskRef                     `json:"task"`
	Fingerprint string                      `json:"fingerprint"`
	Answers     []WorkAnswer                `json:"answers"`
	BeforePost  func(context.Context) error `json:"-"`
}

// ReadWork 重新读取当前卡片和测验页面，还原混淆字体并拉取受限题图/音频，返回带指纹的试卷与最新会话。
func (c *Client) ReadWork(ctx context.Context, session Session, req WorkReadRequest) (WorkReadResult, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return WorkReadResult{}, err
	}
	defer scope.Close()
	return c.readWorkWithScope(ctx, scope, req)
}

func (c *Client) readWorkWithScope(ctx context.Context, scope *SessionScope, req WorkReadRequest) (WorkReadResult, error) {
	if !c.capabilities.AllowRead {
		return WorkReadResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "学习通测验读取未启用")
	}
	page, err := c.readWorkPage(ctx, scope, req.Task, !req.SkipMedia)
	if err != nil {
		return WorkReadResult{}, err
	}
	return WorkReadResult{
		Sheet:          page.Sheet,
		UpdatedSession: scope.Session(),
	}, nil
}

// PrepareWorkSubmission 重读当前测验页面、核对指纹并构造可序列化的提交表单计划，不发送最终 POST。
// 跨语言宿主可在拿到计划后执行 UI 确认、租约续期或暂停检查，再调用 CommitWorkSubmission。
func (c *Client) PrepareWorkSubmission(ctx context.Context, session Session, req WorkPrepareSubmitRequest) (WorkSubmissionPlan, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return WorkSubmissionPlan{}, err
	}
	defer scope.Close()
	return c.prepareWorkSubmissionWithScope(ctx, scope, req)
}

func (c *Client) prepareWorkSubmissionWithScope(ctx context.Context, scope *SessionScope, req WorkPrepareSubmitRequest) (WorkSubmissionPlan, error) {
	if !c.capabilities.AllowSubmitWork {
		return WorkSubmissionPlan{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "学习通测验提交未启用")
	}
	if strings.TrimSpace(req.Fingerprint) == "" {
		return WorkSubmissionPlan{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeWorkRejected, "缺少当前试卷指纹，未提交")
	}
	if len(req.Answers) == 0 {
		return WorkSubmissionPlan{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeWorkRejected, "答案数量不符合当前试卷")
	}
	page, err := c.readWorkPage(ctx, scope, req.Task, true)
	if err != nil {
		return WorkSubmissionPlan{}, err
	}
	if page.Sheet.Submitted {
		return WorkSubmissionPlan{
			Endpoint:         c.endpoints.WorkSubmit,
			Fingerprint:      page.Sheet.Fingerprint,
			AlreadySubmitted: true,
			UpdatedSession:   scope.Session(),
		}, nil
	}
	if page.Sheet.Fingerprint != req.Fingerprint {
		return WorkSubmissionPlan{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeWorkFingerprintChanged, "试卷或作答机会已变化，未提交")
	}
	form, err := protocol.BuildWorkSubmissionForm(page, req.Answers)
	if err != nil {
		return WorkSubmissionPlan{}, err
	}
	referer := "https://" + hostFromURL(c.endpoints.WorkSubmit) + "/"
	if pageURL, urlErr := c.workReadURL(page.Job); urlErr == nil {
		referer = pageURL
	}
	return WorkSubmissionPlan{
		Endpoint:       c.endpoints.WorkSubmit,
		Referer:        referer,
		Fingerprint:    page.Sheet.Fingerprint,
		Form:           form,
		UpdatedSession: scope.Session(),
	}, nil
}

// CommitWorkSubmission 发送由 PrepareWorkSubmission 构造的最终测验 POST 提交请求（禁止重定向，不自动重试）。
func (c *Client) CommitWorkSubmission(ctx context.Context, session Session, req WorkCommitSubmitRequest) (WorkSubmitResult, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return WorkSubmitResult{}, err
	}
	defer scope.Close()
	return c.commitWorkSubmissionWithScope(ctx, scope, req)
}

func (c *Client) commitWorkSubmissionWithScope(ctx context.Context, scope *SessionScope, req WorkCommitSubmitRequest) (WorkSubmitResult, error) {
	if !c.capabilities.AllowSubmitWork {
		return WorkSubmitResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "学习通测验提交未启用")
	}
	if req.Plan.AlreadySubmitted {
		return WorkSubmitResult{
			Submission:     WorkSubmission{AlreadySubmitted: true},
			UpdatedSession: scope.Session(),
		}, nil
	}
	if len(req.Plan.Form) == 0 {
		return WorkSubmitResult{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeWorkRejected, "提交计划缺少表单数据")
	}
	endpointRaw := strings.TrimSpace(req.Plan.Endpoint)
	if endpointRaw == "" {
		endpointRaw = c.endpoints.WorkSubmit
	}
	if endpointRaw != c.endpoints.WorkSubmit {
		return WorkSubmitResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamBlockedURL, "测验提交入口与客户端配置不一致")
	}
	endpoint, err := url.Parse(endpointRaw)
	if err != nil || !c.allowedURL(endpoint) || endpoint.Fragment != "" {
		return WorkSubmitResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamBlockedURL, "测验提交入口不在允许范围")
	}
	if err := ctx.Err(); err != nil {
		return WorkSubmitResult{}, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "测验提交已停止")
	}
	referer := strings.TrimSpace(req.Plan.Referer)
	if referer == "" {
		referer = "https://" + endpoint.Hostname() + "/"
	} else {
		refURL, refErr := url.Parse(referer)
		if refErr != nil || !c.allowedURL(refURL) || refURL.Fragment != "" {
			return WorkSubmitResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamBlockedURL, "测验提交来源地址不在允许范围")
		}
		referer = refURL.String()
	}
	resp, transmitted, err := c.sendTracked(ctx, requestSpec{
		method: http.MethodPost,
		rawURL: endpoint.String(),
		headers: map[string][]string{
			"User-Agent":       {scope.userAgent},
			"Accept":           {"application/json, text/javascript, */*; q=0.01"},
			"Accept-Language":  {"zh-CN,zh;q=0.9"},
			"Content-Type":     {"application/x-www-form-urlencoded; charset=UTF-8"},
			"X-Requested-With": {"XMLHttpRequest"},
			"Origin":           {"https://" + endpoint.Hostname()},
			"Referer":          {referer},
		},
		body:     []byte(url.Values(req.Plan.Form).Encode()),
		jar:      scope.jar,
		redirect: redirectDisallow,
	})
	if err != nil {
		if !transmitted {
			if ctx.Err() != nil {
				return WorkSubmitResult{}, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "测验提交已停止")
			}
			var protoErr *protocol.Error
			if errors.As(err, &protoErr) {
				return WorkSubmitResult{}, protoErr
			}
			return WorkSubmitResult{}, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "测验提交在发送前已中断")
		}
		// 一旦进入传输层发送 POST（含等待响应期间的 ctx 超时、断连或违规跳转），提交可能已到达平台，禁止自动重试。
		return WorkSubmitResult{}, protocol.Fail(protocol.FailureSubmissionUnknown, protocol.CodeWorkSubmissionUnknown, "测验提交结果未知，请稍后独立核验")
	}
	if isRedirectStatus(resp.StatusCode) {
		return WorkSubmitResult{}, protocol.Fail(protocol.FailureSubmissionUnknown, protocol.CodeWorkSubmissionUnknown, "测验提交返回未知重定向，请独立核验")
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return WorkSubmitResult{}, protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeUpstreamUnauthorized, "平台身份已失效，未确认提交成功")
	case http.StatusForbidden:
		return WorkSubmitResult{}, protocol.Fail(protocol.FailureForbidden, protocol.CodeUpstreamForbidden, "平台拒绝测验提交，已停止")
	case http.StatusTooManyRequests:
		return WorkSubmitResult{}, protocol.FailWithRetry(protocol.FailureRateLimited, protocol.CodeUpstreamRateLimited, "平台限流，已停止测验提交", platformRetryAfter(headerGet(resp.Headers, "Retry-After"), c.now()))
	}
	if resp.StatusCode != http.StatusOK {
		return WorkSubmitResult{}, protocol.Fail(protocol.FailureSubmissionUnknown, protocol.CodeWorkSubmissionUnknown, "测验提交返回未知状态，请独立核验")
	}
	submission, err := protocol.ClassifyWorkSubmissionResponse(resp.Body)
	if err != nil {
		return WorkSubmitResult{}, err
	}
	return WorkSubmitResult{
		Submission:     submission,
		UpdatedSession: scope.Session(),
	}, nil
}

// SubmitWork 在同一会话容器内完成重读核对指纹、可选 BeforePost 校验与最终 POST 提交。
func (c *Client) SubmitWork(ctx context.Context, session Session, req WorkSubmitRequest) (WorkSubmitResult, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return WorkSubmitResult{}, err
	}
	defer scope.Close()
	return c.submitWorkWithScope(ctx, scope, req)
}

func (c *Client) submitWorkWithScope(ctx context.Context, scope *SessionScope, req WorkSubmitRequest) (WorkSubmitResult, error) {
	plan, err := c.prepareWorkSubmissionWithScope(ctx, scope, WorkPrepareSubmitRequest{
		Task:        req.Task,
		Fingerprint: req.Fingerprint,
		Answers:     req.Answers,
	})
	if err != nil {
		return WorkSubmitResult{}, err
	}
	if plan.AlreadySubmitted {
		return WorkSubmitResult{
			Submission:     WorkSubmission{AlreadySubmitted: true},
			UpdatedSession: scope.Session(),
		}, nil
	}
	if req.BeforePost != nil {
		if err := req.BeforePost(ctx); err != nil {
			return WorkSubmitResult{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return WorkSubmitResult{}, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "测验提交已停止")
	}
	return c.commitWorkSubmissionWithScope(ctx, scope, WorkCommitSubmitRequest{Plan: plan})
}

func (c *Client) checkWorkSubmitted(ctx context.Context, scope *SessionScope, task TaskRef) (bool, string, error) {
	page, err := c.readWorkPage(ctx, scope, task, false)
	if err != nil {
		var protoErr *Error
		if errors.As(err, &protoErr) {
			switch protoErr.Class {
			case FailureVerificationNeeded, FailureIdentityInvalid,
				FailureForbidden, FailureRateLimited, FailurePlatformClosed:
				return false, "", err
			}
		}
		return false, "", nil
	}
	return page.Sheet.Submitted, page.SubmittedReason, nil
}

func (c *Client) readWorkPage(ctx context.Context, scope *SessionScope, task TaskRef, loadMedia bool) (*protocol.ParsedWorkPage, error) {
	if task.CardIndex < 0 || task.CardIndex >= protocol.MaxChapterCards {
		return nil, protocol.Fail(protocol.FailureInvalidTask, protocol.CodeInvalidTask, "测验任务卡片页码无效")
	}
	cardURL := protocol.CardsURL(c.endpoints.Cards, task.Course, task.ChapterID, task.CardIndex)
	cardPayload, err := c.doPlatform(ctx, scope, http.MethodGet, cardURL, nil, "course_cards")
	if err != nil {
		return nil, err
	}
	job, err := protocol.ParseWorkJobFromCards(cardPayload, task)
	if err != nil {
		return nil, err
	}
	pageURL, err := c.workReadURL(job)
	if err != nil {
		return nil, err
	}
	payload, err := c.doPlatform(ctx, scope, http.MethodGet, c.endpoints.Work, protocol.WorkReadQuery(job), "work_read")
	if err != nil {
		return nil, err
	}
	sfRef := c.secretFontReference()
	hasFont := false
	if base, parseErr := url.Parse(pageURL); parseErr == nil {
		payload, hasFont = secretfont.EnsureFont(ctx, payload, base, clientFontFetcher{c}, sfRef)
	}
	encrypted := hasFont || protocol.ContainsPrivateUse(htmlx.NodeText(htmlx.Parse(payload)))
	page, err := protocol.ParseWorkPage(payload, protocol.WorkParseOptions{
		BaseURL:             pageURL,
		Job:                 job,
		Encrypted:           encrypted,
		SecretFontReference: sfRef,
	})
	if err != nil {
		return nil, err
	}
	if page.Sheet.Submitted {
		return page, nil
	}
	if loadMedia {
		if err := c.loadWorkImages(ctx, scope, pageURL, page); err != nil {
			return nil, err
		}
		if err := c.loadWorkAudios(ctx, scope, pageURL, page); err != nil {
			return nil, err
		}
	}
	page.RecomputeFingerprint()
	return page, nil
}

func (c *Client) workReadURL(job WorkJob) (string, error) {
	parsed, err := url.Parse(c.endpoints.Work)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return "", protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeInvalidConfig, "测验入口未配置有效 HTTPS 地址")
	}
	parsed.RawQuery = mergeQuery(parsed.Query(), protocol.WorkReadQuery(job)).Encode()
	return parsed.String(), nil
}

func (c *Client) loadWorkImages(ctx context.Context, scope *SessionScope, pageURL string, page *protocol.ParsedWorkPage) error {
	urlCache := map[string]WorkImage{}
	contentCache := map[string]WorkImage{}
	total := 0
	totalRaw := 0
	for index := range page.Questions {
		question := &page.Questions[index]
		images := make([]WorkImage, 0, len(question.ImageRefs))
		hashes := make([]string, 0, len(question.ImageRefs))
		for _, ref := range question.ImageRefs {
			img, cached := urlCache[ref.URL]
			if !cached {
				fetched, err := c.fetchWorkImage(ctx, scope, ref, pageURL)
				if err != nil {
					return err
				}
				img = fetched
			}
			hash := protocol.WorkImageContentHash(img)
			if hash == "" {
				return protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "测验图片内容无法计算指纹")
			}
			if existing, exists := contentCache[hash]; exists {
				img = existing
			} else {
				if total >= protocol.MaxWorkImagesPerSheet {
					return protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "测验图片总数量超出限制")
				}
				rawSize := protocol.WorkImageRawSize(img)
				if totalRaw < 0 || rawSize < 0 || totalRaw+rawSize > protocol.MaxWorkImageTotalBytes {
					return protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "测验图片累计体积超出限制")
				}
				totalRaw += rawSize
				total++
				img.ID = hash
				contentCache[hash] = img
			}
			urlCache[ref.URL] = img
			images = append(images, img)
			hashes = append(hashes, hash)
		}
		question.Images = images
		question.ImageHashes = hashes
		page.Sheet.Questions[index].Images = append([]WorkImage(nil), images...)
	}
	return nil
}

func (c *Client) fetchWorkImage(ctx context.Context, scope *SessionScope, ref protocol.WorkImageRef, referer string) (WorkImage, error) {
	if strings.HasPrefix(strings.ToLower(ref.URL), "data:") {
		return protocol.DecodeWorkDataImage(ref)
	}
	target, err := url.Parse(ref.URL)
	if err != nil || !c.allowedURL(target) || target.Fragment != "" {
		return WorkImage{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamBlockedURL, "测验图片地址不在允许范围")
	}
	limit := int64(protocol.MaxWorkImageBytes)
	if c.network.MaxResponseBytes > 0 && c.network.MaxResponseBytes < limit {
		limit = c.network.MaxResponseBytes
	}
	headers := map[string][]string{
		"User-Agent":      {scope.userAgent},
		"Accept":          {"image/png,image/jpeg,image/gif;q=0.9,*/*;q=0.1"},
		"Accept-Language": {"zh-CN,zh;q=0.9"},
	}
	if referer != "" {
		if parsed, parseErr := url.Parse(referer); parseErr == nil && c.allowedURL(parsed) {
			headers["Referer"] = []string{parsed.String()}
		}
	}
	resp, err := c.send(ctx, requestSpec{
		method:          http.MethodGet,
		rawURL:          target.String(),
		headers:         headers,
		jar:             scope.jar,
		redirect:        redirectStandard,
		maxResponseSize: limit,
	})
	if err != nil {
		return WorkImage{}, err
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return WorkImage{}, protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeUpstreamUnauthorized, "平台身份已失效，无法读取测验图片")
	case http.StatusForbidden:
		return WorkImage{}, protocol.Fail(protocol.FailureForbidden, protocol.CodeUpstreamForbidden, "平台拒绝读取测验图片")
	case http.StatusTooManyRequests:
		return WorkImage{}, protocol.Fail(protocol.FailureRateLimited, protocol.CodeUpstreamRateLimited, "平台限流，已停止读取测验图片")
	case http.StatusOK:
	default:
		return WorkImage{}, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamUnavailable, "测验图片读取未成功")
	}
	if length, parseErr := strconv.ParseInt(strings.TrimSpace(headerGet(resp.Headers, "Content-Length")), 10, 64); parseErr == nil && length > limit {
		return WorkImage{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamResponseLimit, "测验图片超出允许体积")
	}
	return protocol.ValidateWorkImage(resp.Body, limit, ref.ID)
}

func (c *Client) loadWorkAudios(ctx context.Context, scope *SessionScope, pageURL string, page *protocol.ParsedWorkPage) error {
	refCache := map[string]WorkAudio{}
	contentCache := map[string]WorkAudio{}
	total := 0
	totalRaw := 0
	for index := range page.Questions {
		question := &page.Questions[index]
		if len(question.AudioRefs) == 0 {
			continue
		}
		audios := make([]WorkAudio, 0, len(question.AudioRefs))
		hashes := make([]string, 0, len(question.AudioRefs))
		for _, ref := range question.AudioRefs {
			key := ref.CacheKey()
			audio, cached := refCache[key]
			if !cached {
				fetched, err := c.fetchWorkAudio(ctx, scope, ref, pageURL)
				if err != nil {
					return err
				}
				audio = fetched
			}
			hash := protocol.WorkAudioContentHash(audio)
			if hash == "" {
				return protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "测验音频内容无法计算指纹")
			}
			if existing, exists := contentCache[hash]; exists {
				audio = existing
			} else {
				if total >= protocol.MaxWorkAudiosPerSheet {
					return protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "测验音频总数量超出限制")
				}
				rawSize := protocol.WorkAudioRawSize(audio)
				if totalRaw < 0 || rawSize < 0 || totalRaw+rawSize > protocol.MaxWorkAudioTotalBytes {
					return protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "测验音频累计体积超出限制")
				}
				totalRaw += rawSize
				total++
				audio.ID = hash
				contentCache[hash] = audio
			}
			refCache[key] = audio
			audios = append(audios, audio)
			hashes = append(hashes, hash)
		}
		question.Audios = audios
		question.AudioHashes = hashes
		page.Sheet.Questions[index].Audios = append([]WorkAudio(nil), audios...)
	}
	return nil
}

func (c *Client) fetchWorkAudio(ctx context.Context, scope *SessionScope, ref protocol.WorkAudioRef, referer string) (WorkAudio, error) {
	streamURL := ref.URL
	if strings.HasPrefix(strings.ToLower(streamURL), "data:") {
		return protocol.DecodeWorkDataAudio(ref)
	}
	if ref.ObjectID != "" {
		base, err := url.Parse(referer)
		if err != nil || !c.allowedURL(base) {
			base, err = url.Parse(c.endpoints.Work)
			if err != nil || !c.allowedURL(base) {
				return WorkAudio{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamBlockedURL, "测验音频状态入口不在允许范围")
			}
		}
		statusEndpoint := &url.URL{
			Scheme: "https",
			Host:   base.Host,
			Path:   "/ananas/status/" + url.PathEscape(ref.ObjectID),
		}
		rawStatus, err := c.doPlatform(ctx, scope, http.MethodGet, statusEndpoint.String(), url.Values{"flag": {"normal"}}, "work_audio_status")
		if err != nil {
			return WorkAudio{}, err
		}
		var meta map[string]any
		if json.Unmarshal(rawStatus, &meta) != nil || protocol.TextValue(meta["status"]) != "success" {
			return WorkAudio{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "平台测验音频元数据不可用")
		}
		if duration, ok := protocol.ProtocolNumber(meta["duration"]); ok && duration > protocol.MaxWorkAudioDuration {
			return WorkAudio{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "测验音频时长超出支持范围")
		}
		streamURL = protocol.FirstText(meta["https"], meta["http"], meta["httpaudio"])
		if streamURL == "" {
			return WorkAudio{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeMediaUnsupported, "平台测验音频缺少可用播放地址")
		}
	}
	target, err := protocol.NormalizeWorkAudioStreamURL(streamURL)
	if err != nil {
		return WorkAudio{}, err
	}
	sameDomainAllowed := c.allowedURL(target)
	trustedCDNAllowed := c.allowedAudioCDNURL(target)
	if !sameDomainAllowed && !trustedCDNAllowed {
		return WorkAudio{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamBlockedURL, "测验音频地址不在允许范围")
	}

	var jar *recordingJar
	if sameDomainAllowed {
		jar = scope.jar
	}
	headers := map[string][]string{
		"User-Agent":      {scope.userAgent},
		"Accept":          {"audio/*,*/*;q=0.1"},
		"Accept-Language": {"zh-CN,zh;q=0.9"},
	}
	if referer != "" {
		if parsed, parseErr := url.Parse(referer); parseErr == nil && c.allowedURL(parsed) {
			headers["Referer"] = []string{parsed.String()}
		}
	}
	limit := int64(protocol.MaxWorkAudioBytes)
	resp, err := c.send(ctx, requestSpec{
		method:          http.MethodGet,
		rawURL:          target.String(),
		headers:         headers,
		jar:             jar,
		redirect:        redirectTrustedAudio,
		maxResponseSize: limit,
		useAudioClient:  !sameDomainAllowed,
	})
	if err != nil {
		return WorkAudio{}, err
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return WorkAudio{}, protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeUpstreamUnauthorized, "平台身份已失效，无法读取测验音频")
	case http.StatusForbidden:
		return WorkAudio{}, protocol.Fail(protocol.FailureForbidden, protocol.CodeUpstreamForbidden, "平台拒绝读取测验音频")
	case http.StatusTooManyRequests:
		return WorkAudio{}, protocol.Fail(protocol.FailureRateLimited, protocol.CodeUpstreamRateLimited, "平台限流，已停止读取测验音频")
	case http.StatusOK, http.StatusPartialContent:
	default:
		return WorkAudio{}, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamUnavailable, "测验音频读取未成功")
	}
	if length, parseErr := strconv.ParseInt(strings.TrimSpace(headerGet(resp.Headers, "Content-Length")), 10, 64); parseErr == nil && length > limit {
		return WorkAudio{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamResponseLimit, "测验音频超出允许体积")
	}
	return protocol.ValidateWorkAudio(resp.Body, limit, ref.ID)
}

type clientFontFetcher struct {
	c *Client
}

func (f clientFontFetcher) ResolveAssetURL(base *url.URL, raw string) (*url.URL, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 || base == nil {
		return nil, false
	}
	target, err := url.Parse(raw)
	if err != nil {
		return nil, false
	}
	if !target.IsAbs() {
		target = base.ResolveReference(target)
	}
	if target.Scheme == "http" && target.Port() == "" && f.c.allowedHost(target.Hostname()) {
		target.Scheme = "https"
	}
	if !f.c.allowedURL(target) {
		return nil, false
	}
	return target, true
}

func (f clientFontFetcher) FetchAsset(ctx context.Context, rawURL string, maxBytes int64, accept string) ([]byte, error) {
	target, ok := f.ResolveAssetURL(&url.URL{Scheme: "https", Host: "mooc1.chaoxing.com"}, rawURL)
	if !ok {
		return nil, errors.New("字体资源地址不在允许范围")
	}
	resp, err := f.c.send(ctx, requestSpec{
		method: http.MethodGet,
		rawURL: target.String(),
		headers: map[string][]string{
			"User-Agent": {coverUserAgent},
			"Accept":     {accept},
			"Referer":    {"https://mooc2-ans.chaoxing.com/"},
		},
		jar:             nil,
		redirect:        redirectStandard,
		maxResponseSize: maxBytes,
	})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("字体资源响应未成功")
	}
	return resp.Body, nil
}

func hostFromURL(raw string) string {
	if parsed, err := url.Parse(raw); err == nil && parsed.Hostname() != "" {
		return parsed.Hostname()
	}
	return "mooc1.chaoxing.com"
}
