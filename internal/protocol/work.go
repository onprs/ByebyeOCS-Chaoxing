package protocol

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
	"github.com/onprs/ByebyeOCS-Chaoxing/internal/secretfont"
)

const (
	maxWorkQuestions   = 200
	maxWorkAnswers     = 200
	maxWorkValueLen    = 4096
	maxWorkShortAnswer = 16384
)

type workJob struct {
	CourseID    string
	ClassID     string
	CPI         string
	KnowledgeID string
	ObjectID    string
	JobID       string
	WorkID      string
	KToken      string
	Enc         string
}

type workQuestion struct {
	WorkQuestion
	TypeCode            string
	BlankStyle          string
	BlankFields         []string
	AnswerField         string
	ImageRefs           []workImageRef
	ImageHashes         []string
	AudioRefs           []workAudioRef
	AudioHashes         []string
	CompositeParentID   string
	CompositeParentCode string
	CompositeChildID    string
	CompositeChildCode  int
}

type workPage struct {
	Sheet           WorkSheet
	Form            url.Values
	Job             workJob
	Questions       []workQuestion
	SubmittedReason string
}

// ReadWork 重新读取当前卡片和测验页面，返回可作答题目与稳定试卷指纹。
// 已提交、未开放和暂不支持的题型不会返回可提交题目。
func (p *Platform) ReadWork(ctx context.Context, sessionBytes []byte, task PlatformTaskRef) (WorkSheet, error) {
	if !p.options.ReadOnlyEnabled {
		return WorkSheet{}, Fail(FailureCapabilityMissing, "学习通测验适配未启用")
	}
	session, err := decodeSession(sessionBytes)
	if err != nil {
		return WorkSheet{}, Fail(FailureIdentityInvalid, "平台会话格式无效")
	}
	// 读取过程中的卡片、试卷与图片必须复用同一 Cookie 容器，否则平台轮换的 Cookie 会丢失。
	ctx, cleanup, err := p.withSessionClient(ctx, session)
	if err != nil {
		return WorkSheet{}, err
	}
	defer cleanup()
	page, err := p.readWorkPage(ctx, session, task, true)
	if err != nil {
		return WorkSheet{}, err
	}
	return page.Sheet, nil
}

// SubmitWork 必须先按同一任务重新读取试卷并核对指纹，之后只发送一次最终提交。
// 返回的 Accepted 只表示平台接收了本次答案，任务完成仍由独立 CheckTask 确认。
func (p *Platform) SubmitWork(ctx context.Context, sessionBytes []byte, task PlatformTaskRef, fingerprint string, answers []WorkAnswer, beforePost func(context.Context) error) (WorkSubmission, error) {
	if !p.options.ReadOnlyEnabled {
		return WorkSubmission{}, Fail(FailureCapabilityMissing, "学习通测验适配未启用")
	}
	if strings.TrimSpace(fingerprint) == "" {
		return WorkSubmission{}, Fail(FailurePermanent, "缺少当前试卷指纹，未提交")
	}
	if len(answers) == 0 || len(answers) > maxWorkAnswers {
		return WorkSubmission{}, Fail(FailurePermanent, "答案数量不符合当前试卷")
	}
	session, err := decodeSession(sessionBytes)
	if err != nil {
		return WorkSubmission{}, Fail(FailureIdentityInvalid, "平台会话格式无效")
	}
	// 重新取题和最终提交必须在同一 Cookie 容器内完成，提交请求要带上本次读取轮换后的 Cookie。
	ctx, cleanup, err := p.withSessionClient(ctx, session)
	if err != nil {
		return WorkSubmission{}, err
	}
	defer cleanup()
	// 提交前重新读取一次当前表单和题目，不能复用调用方缓存。
	page, err := p.readWorkPage(ctx, session, task, true)
	if err != nil {
		return WorkSubmission{}, err
	}
	if page.Sheet.Submitted {
		return WorkSubmission{AlreadySubmitted: true}, nil
	}
	if page.Sheet.Fingerprint != fingerprint {
		return WorkSubmission{}, Fail(FailurePermanent, "试卷或作答机会已变化，未提交")
	}
	form, err := buildWorkSubmissionForm(page, answers)
	if err != nil {
		return WorkSubmission{}, err
	}
	submission, err := p.postWorkSubmission(ctx, session, page, form, beforePost)
	if err != nil {
		return WorkSubmission{}, err
	}
	return submission, nil
}

// checkWorkSubmitted 用工作页判断测验是否已提交；测验卡片本身没有完成字段。
// checkWorkSubmitted 复用执行器的结构化页面判定，只有明确证据才算已提交。
// 读不到可作答表单或页面结构无法确认时返回 false，交给执行器重新读取；
// 不能把“没有表单”当成“已经完成”。
func (p *Platform) checkWorkSubmitted(ctx context.Context, session Session, task PlatformTaskRef) (bool, string, error) {
	page, err := p.readWorkPage(ctx, session, task, false)
	if err != nil {
		var failure *Failure
		if errors.As(err, &failure) {
			switch failure.Class {
			case FailureVerificationNeeded, FailureIdentityInvalid,
				FailureForbidden, FailureRateLimited, FailurePlatformClosed:
				return false, "", err
			}
		}
		return false, "", nil
	}
	return page.Sheet.Submitted, page.SubmittedReason, nil
}

// workPageConfirmedSubmitted 只认带具体结果值的提交或批阅证据。
// 未作答页面常含“重做”“作业详情”“查看正确答案”“已完成章节”等模板文字，
// 单独的“本次成绩/我的答案/正确答案/已批阅”标签也不构成提交事实。
func workPageConfirmedSubmitted(visible string) bool {
	return workSubmittedReason(visible) != ""
}

// workSubmittedReason 返回判定为已提交的依据，仅用于诊断日志，不包含页面文字。
func workSubmittedReason(visible string) string {
	visible = htmlx.CleanText(visible)
	for _, marker := range []string{"无需重复提交", "已提交过", "提交成功", "已提交成功"} {
		if strings.Contains(visible, marker) {
			return "marker"
		}
	}
	if workReviewedScorePattern.MatchString(visible) {
		return "reviewed"
	}
	// 批阅后的试卷可能公布正确答案，也可能仅公布我的答案与本次成绩。
	// 单独的“本次成绩”可能出现在未作答页面的模板里，不能单独作为完成依据。
	if hasConcreteLabeledAnswer(visible, "我的答案") {
		if hasConcreteLabeledAnswer(visible, "正确答案") {
			return "answers"
		}
		if workScorePattern.MatchString(visible) {
			return "my_answer_score"
		}
	}
	return ""
}

var (
	workScorePattern           = regexp.MustCompile(`本次成绩[^0-9]{0,10}[0-9]`)
	workItemScorePattern       = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)?\s*分`)
	workStandaloneScorePattern = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?分`)
	workPureNumberPattern      = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?$`)
	workReviewedScorePattern   = regexp.MustCompile(`已批阅[^0-9]{0,10}[0-9]`)
	workAnswerLeadPattern      = regexp.MustCompile(`^[A-Za-z0-9对错√×]`)
)

// hasConcreteLabeledAnswer 检查纯文本标签（如“我的答案”“正确答案”）紧随冒号/空白后的首个词是否为具体答案值，
// 避免跨过“未作答”或空容器把后续“0.0分”、题号或相邻标签误判为作答内容。
func hasConcreteLabeledAnswer(visible, label string) bool {
	search := visible
	for {
		idx := strings.Index(search, label)
		if idx < 0 {
			return false
		}
		rest := search[idx+len(label):]
		search = rest
		rest = strings.TrimLeft(rest, " \t:：")
		if rest == "" {
			return false
		}
		token := rest
		after := ""
		if space := strings.IndexByte(rest, ' '); space >= 0 {
			token = rest[:space]
			after = strings.TrimSpace(rest[space+1:])
		}
		if !isConcreteSubmittedAnswer(token) {
			continue
		}
		rejected := false
		for _, prefix := range []string{"未作答", "未提交", "未填写", "未答", "暂无", "正确答案", "我的答案", "本次成绩", "已批阅", "查看", "得分"} {
			if strings.HasPrefix(token, prefix) {
				rejected = true
				break
			}
		}
		if rejected {
			continue
		}
		if workStandaloneScorePattern.MatchString(token) || (workPureNumberPattern.MatchString(token) && strings.HasPrefix(after, "分")) {
			continue
		}
		if workAnswerLeadPattern.MatchString(token) {
			return true
		}
	}
}

func isHiddenWorkNode(node *htmlx.Node) bool {
	if node == nil {
		return true
	}
	if node.Tag == "script" || node.Tag == "style" || node.Tag == "template" || node.Tag == "noscript" {
		return true
	}
	if _, hidden := node.Attrs["hidden"]; hidden {
		return true
	}
	style := strings.ToLower(strings.Join(strings.Fields(node.Attr("style")), ""))
	if strings.Contains(style, "display:none") || strings.Contains(style, "visibility:hidden") ||
		strings.EqualFold(node.Attr("type"), "hidden") {
		return true
	}
	return false
}

func isConcreteSubmittedAnswer(value string) bool {
	text := htmlx.CleanText(value)
	if text == "" {
		return false
	}
	switch text {
	case "无", "暂无", "未作答", "未提交", "未填写", "未答", "-", "--", "—", "——":
		return false
	}
	return true
}

func visibleWorkText(n *htmlx.Node) string {
	var builder strings.Builder
	var appendVisible func(*htmlx.Node)
	appendVisible = func(cur *htmlx.Node) {
		if isHiddenWorkNode(cur) {
			return
		}
		block := htmlx.IsBlockTag(cur.Tag)
		if block {
			builder.WriteByte(' ')
		}
		builder.WriteString(cur.Text)
		for _, child := range cur.Children {
			appendVisible(child)
		}
		if block {
			builder.WriteByte(' ')
		}
	}
	appendVisible(n)
	return htmlx.CleanText(builder.String())
}

// workSubmittedNodeReason 结合可见纯文本与可见 DOM 结构判断测验是否已提交或已批阅。
// 覆盖不公开正确答案的已批阅页、中文填空/简答已作答页与待批阅页，
// 同时要求存在真实非空学生作答值与平台状态/成绩证据，并排除隐藏模板节点，避免误判未作答只读关闭页。
func workSubmittedNodeReason(root *htmlx.Node, visible string) string {
	text := visible
	if root != nil {
		text = visibleWorkText(root)
	}
	plainReason := workSubmittedReason(text)
	if root == nil {
		return plainReason
	}
	var sawAnswerCon, hasMyAnswerValue, hasHeaderScore, hasItemScore, hasCompleteStatus, hasPendingReview bool
	var walk func(node *htmlx.Node, inQuestion bool)
	walk = func(node *htmlx.Node, inQuestion bool) {
		if isHiddenWorkNode(node) {
			return
		}
		nextInQuestion := inQuestion || node.HasClass("singleQuesId") || node.HasClass("TiMu")
		if !nextInQuestion {
			if node.HasClass("achievement") && workScorePattern.MatchString(htmlx.CleanText(htmlx.NodeText(node))) {
				hasHeaderScore = true
			}
			if node.HasClass("testTit_status_complete") && strings.Contains(htmlx.CleanText(htmlx.NodeText(node)), "已完成") {
				hasCompleteStatus = true
			}
			if node.HasClass("testTit_status") && strings.Contains(htmlx.CleanText(htmlx.NodeText(node)), "待批阅") {
				hasPendingReview = true
			}
		} else {
			if node.HasClass("myAnswer") {
				if content := node.FirstByClass("answerCon"); content != nil && !isHiddenWorkNode(content) {
					sawAnswerCon = true
					if isConcreteSubmittedAnswer(htmlx.NodeText(content)) {
						hasMyAnswerValue = true
					}
				}
			}
			if (node.HasClass("answerScore") || node.HasClass("newAnswerScore")) &&
				workItemScorePattern.MatchString(htmlx.CleanText(htmlx.NodeText(node))) {
				hasItemScore = true
			}
		}
		for _, child := range node.Children {
			walk(child, nextInQuestion)
		}
	}
	walk(root, false)
	if plainReason != "" {
		// 若页面存在显式的 .answerCon 容器但全部为空或“未作答”，禁止纯文本拼接的答案规则误判完成。
		if sawAnswerCon && !hasMyAnswerValue && (plainReason == "answers" || plainReason == "my_answer_score") {
			return ""
		}
		return plainReason
	}
	if !hasMyAnswerValue {
		return ""
	}
	if hasHeaderScore || hasItemScore {
		return "dom_scored"
	}
	if hasCompleteStatus {
		return "dom_complete"
	}
	if hasPendingReview {
		return "dom_pending_review"
	}
	return ""
}

func (p *Platform) readWorkPage(ctx context.Context, session Session, task PlatformTaskRef, loadImages bool) (*workPage, error) {
	job, err := p.readWorkJob(ctx, session, task)
	if err != nil {
		return nil, err
	}
	pageURL, err := p.workReadURL(job)
	if err != nil {
		return nil, err
	}
	payload, err := p.do(ctx, session, http.MethodGet, p.options.endpoints.Work, workReadQuery(job), "work_read")
	if err != nil {
		return nil, err
	}
	hasFont := false
	if base, parseErr := url.Parse(pageURL); parseErr == nil {
		payload, hasFont = secretfont.EnsureFont(ctx, payload, base, platformFontFetcher{p})
	}
	// 只有拿到字体或文本仍含私用区码点时才按加密页处理；
	// 单纯出现 font-cxsecret 类名的明文页面照常解析。
	encrypted := hasFont || containsPrivateUse(htmlx.NodeText(htmlx.Parse(payload)))
	page, err := parseWorkPage(payload, pageURL, job, encrypted)
	if err != nil {
		return nil, err
	}
	if page.Sheet.Submitted {
		return page, nil
	}
	// 仅判断是否已提交时不需要下载题目图片与内嵌音频。
	if loadImages {
		if err := p.loadWorkImages(ctx, session, pageURL, page); err != nil {
			return nil, err
		}
		if err := p.loadWorkAudios(ctx, session, pageURL, page); err != nil {
			return nil, err
		}
	}
	page.Sheet.Fingerprint = workFingerprint(page.Job, page.Form, page.Questions)
	return page, nil
}

func (p *Platform) readWorkJob(ctx context.Context, session Session, task PlatformTaskRef) (workJob, error) {
	if task.CardIndex < 0 || task.CardIndex >= maxChapterCards {
		return workJob{}, Fail(FailureInvalidTask, "测验任务卡片页码无效")
	}
	for _, value := range []string{task.Course.ExternalCourseID, task.Course.ExternalClassID, task.Course.CPI,
		task.ChapterExternalID, task.ObjectID, task.TaskPointID} {
		if !safeWorkToken(value) {
			return workJob{}, Fail(FailureInvalidTask, "测验任务缺少有效标识")
		}
	}
	// 章节测验所在卡片可能不在 num=0 页面，必须按任务记录的实际卡片页码读取。
	payload, err := p.do(ctx, session, http.MethodGet,
		p.cardsURLAtIndex(task.Course, task.ChapterExternalID, task.CardIndex), nil, "course_cards")
	if err != nil {
		return workJob{}, err
	}
	config, err := parseCards(payload)
	if err != nil {
		return workJob{}, Fail(FailureCapabilityMissing, "测验任务卡片结构未识别")
	}
	defaults := mapValue(config["defaults"])
	rawAttachments, ok := config["attachments"].([]any)
	if !ok {
		return workJob{}, Fail(FailureCapabilityMissing, "测验任务卡片缺少附件列表")
	}
	var matched map[string]any
	for _, raw := range rawAttachments {
		item := mapValue(raw)
		if text(item["jobid"]) != task.TaskPointID {
			continue
		}
		if normalizeAttachmentKind(text(item["type"])) != "quiz" {
			continue
		}
		objectID := attachmentObjectID(item, "quiz", text(item["jobid"]))
		if objectID != task.ObjectID {
			continue
		}
		if matched != nil {
			return workJob{}, Fail(FailureInvalidTask, "当前章节存在重复测验任务，已停止提交")
		}
		matched = item
	}
	if matched == nil {
		return workJob{}, Fail(FailureInvalidTask, "当前章节卡片中未找到对应测验任务")
	}
	property := mapValue(matched["property"])
	jobID := firstText(matched["jobid"])
	workID := strings.TrimPrefix(jobID, "work-")
	if workID == jobID {
		workID = firstText(property["workid"], property["workId"], matched["workid"], matched["workId"])
	}
	knowledgeID := firstText(defaults["knowledgeid"], property["knowledgeid"])
	if knowledgeID == "" {
		return workJob{}, Fail(FailureInvalidTask, "测验任务缺少章节上下文")
	}
	if knowledgeID != task.ChapterExternalID {
		return workJob{}, Fail(FailureInvalidTask, "测验章节上下文不一致")
	}
	cpi := firstText(defaults["cpi"], property["cpi"])
	if cpi == "" {
		cpi = task.Course.CPI
	}
	if cpi != task.Course.CPI {
		return workJob{}, Fail(FailureInvalidTask, "测验课程上下文不一致")
	}
	for _, pair := range [][2]string{
		{text(defaults["courseid"]), task.Course.ExternalCourseID},
		{text(defaults["clazzId"]), task.Course.ExternalClassID},
	} {
		if pair[0] != "" && pair[0] != pair[1] {
			return workJob{}, Fail(FailureInvalidTask, "测验课程或班级上下文不一致")
		}
	}
	ktoken := firstText(defaults["ktoken"], matched["ktoken"])
	if ktoken == "" {
		return workJob{}, Fail(FailureInvalidTask, "测验任务缺少 ktoken")
	}
	enc := firstText(matched["enc"], property["enc"])
	for _, value := range []string{workID, jobID, knowledgeID, cpi, ktoken} {
		if !safeWorkToken(value) {
			return workJob{}, Fail(FailureInvalidTask, "测验任务上下文无效")
		}
	}
	if enc != "" && !safeWorkToken(enc) {
		return workJob{}, Fail(FailureInvalidTask, "测验签名上下文无效")
	}
	return workJob{CourseID: task.Course.ExternalCourseID, ClassID: task.Course.ExternalClassID,
		CPI: cpi, KnowledgeID: knowledgeID, ObjectID: task.ObjectID, JobID: jobID,
		WorkID: workID, KToken: ktoken, Enc: enc}, nil
}

func (p *Platform) workReadURL(job workJob) (string, error) {
	parsed, err := url.Parse(p.options.endpoints.Work)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return "", Fail(FailureCapabilityMissing, "测验入口未配置有效 HTTPS 地址")
	}
	parsed.RawQuery = mergeQuery(parsed.Query(), workReadQuery(job)).Encode()
	return parsed.String(), nil
}

func workReadQuery(job workJob) url.Values {
	return url.Values{
		"api":          {"1"},
		"workId":       {job.WorkID},
		"jobid":        {job.JobID},
		"originJobId":  {job.JobID},
		"needRedirect": {"true"},
		"skipHeader":   {"true"},
		"knowledgeid":  {job.KnowledgeID},
		"ktoken":       {job.KToken},
		"cpi":          {job.CPI},
		"ut":           {"s"},
		"clazzId":      {job.ClassID},
		"type":         {""},
		"enc":          {job.Enc},
		"mooc2":        {"1"},
		"courseid":     {job.CourseID},
	}
}

func parseWorkPage(payload []byte, baseURL string, job workJob, encrypted bool) (*workPage, error) {
	root := htmlx.Parse(payload)
	// 页面关闭状态不依赖题目字体；截止后保留的答题表单不能触发题库查询。
	if failure := workControlFailure(root); failure != nil && failure.Class != FailurePlatformClosed {
		return nil, failure
	}
	if failure := workClosedControlFailure(root); failure != nil {
		if reason := workSubmittedNodeReason(root, htmlx.NodeText(root)); !hasWorkEditableControls(root) && reason != "" {
			return &workPage{Sheet: WorkSheet{Fingerprint: workFingerprint(job, nil, nil), Submitted: true}, Job: job, SubmittedReason: reason}, nil
		}
		return nil, failure
	}
	// 已无答题控件且凭明文状态与作答结构已可确认提交时，不依赖题干加密字体解码。
	if !hasWorkEditableControls(root) {
		if reason := workSubmittedNodeReason(root, htmlx.NodeText(root)); reason != "" {
			return &workPage{Sheet: WorkSheet{Fingerprint: workFingerprint(job, nil, nil), Submitted: true}, Job: job, SubmittedReason: reason}, nil
		}
	}
	// 未作答测验的题干以随机码点渲染；先按字形签名还原，再按正常流程解析。
	if encrypted {
		decoder, err := secretfont.NewDecoder(payload)
		if err != nil {
			// 只透出解码阶段、结构计数与固定原因，便于定位课程差异；不包含题目或字体内容。
			return nil, Fail(FailureCapabilityMissing,
				"测验题目使用字体加密，无法可信解码（"+decodeStage(err)+"；"+secretFontDiagnostics(payload)+"）")
		}
		if err := secretfont.RewriteText(root, decoder); err != nil {
			return nil, Fail(FailureCapabilityMissing,
				"测验题目使用字体加密，无法可信解码（"+decodeStage(err)+"；"+secretFontDiagnostics(payload)+"）")
		}
	}
	visible := htmlx.NodeText(root)
	// 验证控件与错误通知在题目区域之外，必须优先于题目和表单判定识别。
	if failure := workControlFailure(root); failure != nil && failure.Class != FailurePlatformClosed {
		return nil, failure
	}
	questionNodes := collectQuestionNodes(root)
	form, formValues, err := extractWorkForm(root)
	if err != nil {
		return nil, err
	}
	// 平台把可作答题目放在表单内；表单外出现同名容器时只取表单内的真实题目。
	if form != nil {
		if scoped := collectQuestionNodes(form); len(scoped) > 0 {
			questionNodes = scoped
		}
	}
	if len(questionNodes) == 0 {
		if already, failure := classifyWorkPageMessage(visible, payload); failure != nil {
			return nil, failure
		} else if already {
			return &workPage{Sheet: WorkSheet{Fingerprint: workFingerprint(job, nil, nil), Submitted: true},
				Job: job, SubmittedReason: "message"}, nil
		}
	}
	controls := form != nil && hasWorkEditableControls(form)
	fields := form != nil && hasWorkSubmitFields(formValues)
	if reason := workSubmittedNodeReason(root, visible); !controls && reason != "" {
		return &workPage{Sheet: WorkSheet{Fingerprint: workFingerprint(job, nil, nil), Submitted: true}, Form: formValues, Job: job, SubmittedReason: reason}, nil
	}
	if failure := workClosedControlFailure(root); failure != nil {
		return nil, failure
	}
	if !controls || !fields {
		if reason := workSubmittedNodeReason(root, visible); !controls && reason != "" {
			return &workPage{Sheet: WorkSheet{Fingerprint: workFingerprint(job, nil, nil), Submitted: true},
				Form: formValues, Job: job, SubmittedReason: reason}, nil
		}
		if controls && !fields {
			return nil, Fail(FailureCapabilityMissing, "测验表单缺少必要提交字段")
		}
		if len(questionNodes) == 0 {
			return nil, Fail(FailureCapabilityMissing, "测验页面没有可作答题目")
		}
		stateWords := []string{"未作答", "未提交", "已结束", "已过期", "已关闭", "未开放", "已截止", "不允许作答"}
		hits := make([]string, 0, 3)
		for _, word := range stateWords {
			if strings.Contains(visible, word) {
				hits = append(hits, word)
			}
		}
		// 有题目但没有答题控件与提交字段，说明平台已关闭或尚未开放该测验。
		if len(questionNodes) > 0 && !controls && !fields {
			return nil, Fail(FailurePlatformClosed,
				fmt.Sprintf("测验已关闭或当前不可作答（questions=%d ktoken=%t state=%s）",
					len(questionNodes), job.KToken != "", strings.Join(hits, ",")))
		}
		return nil, Fail(FailureCapabilityMissing,
			fmt.Sprintf("测验页面不是可作答表单（form=%t controls=%t fields=%t questions=%d ktoken=%t enc=%t state=%s）",
				form != nil, controls, fields, len(questionNodes),
				job.KToken != "", job.Enc != "", strings.Join(hits, ",")))
	}
	if len(questionNodes) == 0 {
		return nil, Fail(FailureCapabilityMissing, "测验页面没有可作答题目")
	}
	if len(questionNodes) > maxWorkQuestions {
		return nil, Fail(FailureCapabilityMissing, "测验题目数量超出限制")
	}
	if err := verifyWorkForm(formValues, job); err != nil {
		return nil, err
	}
	questions := make([]workQuestion, 0, len(questionNodes))
	seen := map[string]bool{}
	seenParents := map[string]bool{}
	disabled := workDisabledContainers(root)
	for _, node := range questionNodes {
		parsedItems, err := parseWorkQuestionsForNode(node, form, baseURL, disabled)
		if err != nil {
			return nil, err
		}
		for idx, question := range parsedItems {
			if idx == 0 && question.CompositeParentID != "" {
				if seenParents[question.CompositeParentID] {
					return nil, Fail(FailureCapabilityMissing, "测验复合题父编号重复")
				}
				seenParents[question.CompositeParentID] = true
			}
			if seen[question.ID] {
				return nil, Fail(FailureCapabilityMissing, "测验题目编号重复")
			}
			seen[question.ID] = true
			questions = append(questions, question)
			if len(questions) > maxWorkQuestions {
				return nil, Fail(FailureCapabilityMissing, "测验题目数量超出限制")
			}
		}
	}
	page := &workPage{Job: job, Form: formValues, Questions: questions}
	page.Sheet = WorkSheet{Questions: workPublicQuestions(questions)}
	return page, nil
}

func parseWorkQuestionsForNode(node *htmlx.Node, form *htmlx.Node, baseURL string, disabled map[*htmlx.Node]bool) ([]workQuestion, error) {
	specs, isComposite, err := parseCompositeQuestionSpecs(node, form, baseURL, disabled)
	if err != nil {
		return nil, err
	}
	if !isComposite {
		single, err := parseWorkQuestion(node, form, baseURL, disabled)
		if err != nil {
			return nil, err
		}
		return []workQuestion{single}, nil
	}
	result := make([]workQuestion, 0, len(specs))
	for _, spec := range specs {
		if len(spec.ImageURLs) > maxWorkImagesPerQuestion {
			return nil, Fail(FailureCapabilityMissing, "测验题目图片数量超出限制")
		}
		if len(spec.AudioRefs) > maxWorkAudiosPerQuestion {
			return nil, Fail(FailureCapabilityMissing, "测验题目音频数量超出限制")
		}
		if containsPrivateUse(spec.Title) {
			return nil, Fail(FailureCapabilityMissing, "测验题干包含未解码字体字符")
		}
		for _, option := range spec.Options {
			if containsPrivateUse(option.Label) || containsPrivateUse(option.Text) {
				return nil, Fail(FailureCapabilityMissing, "测验选项包含未解码字体字符")
			}
		}
		refs := make([]workImageRef, 0, len(spec.ImageURLs))
		for _, source := range spec.ImageURLs {
			ref, refErr := resolveWorkImageReference(source, baseURL)
			if refErr != nil {
				return nil, refErr
			}
			if ref.ID != "" {
				refs = append(refs, ref)
			}
		}
		result = append(result, workQuestion{
			WorkQuestion: WorkQuestion{
				ID:      spec.ChildQTID,
				Type:    spec.Kind.Kind,
				Title:   spec.Title,
				Options: spec.Options,
				Blanks:  spec.Blanks.Count,
			},
			TypeCode:            spec.Kind.Code,
			BlankStyle:          spec.Blanks.Style,
			BlankFields:         append([]string(nil), spec.Blanks.Fields...),
			AnswerField:         spec.AnswerName,
			ImageRefs:           refs,
			AudioRefs:           append([]workAudioRef(nil), spec.AudioRefs...),
			CompositeParentID:   spec.ParentID,
			CompositeParentCode: spec.ParentCode,
			CompositeChildID:    spec.ChildID,
			CompositeChildCode:  spec.ChildCode,
		})
	}
	return result, nil
}

func parseWorkQuestion(node *htmlx.Node, form *htmlx.Node, baseURL string, disabled map[*htmlx.Node]bool) (workQuestion, error) {
	id, err := parseQuestionID(node)
	if err != nil {
		return workQuestion{}, err
	}
	kind, err := parseQuestionType(node)
	if err != nil {
		return workQuestion{}, err
	}
	title, err := parseQuestionTitle(node)
	if err != nil {
		return workQuestion{}, err
	}
	options, err := parseWorkOptions(node, id, kind.Kind)
	if err != nil {
		return workQuestion{}, err
	}
	blanks, err := parseWorkBlanks(node, form, id, kind.Kind)
	if err != nil {
		return workQuestion{}, err
	}
	sources := collectQuestionImageSources(node)
	if len(sources) > maxWorkImagesPerQuestion {
		return workQuestion{}, Fail(FailureCapabilityMissing, "测验题目图片数量超出限制")
	}
	audioRefs, err := collectQuestionAudioRefs(node, baseURL)
	if err != nil {
		return workQuestion{}, err
	}
	if len(audioRefs) > maxWorkAudiosPerQuestion {
		return workQuestion{}, Fail(FailureCapabilityMissing, "测验题目音频数量超出限制")
	}
	if containsPrivateUse(title) {
		return workQuestion{}, Fail(FailureCapabilityMissing, "测验题干包含未解码字体字符")
	}
	for _, option := range options {
		if containsPrivateUse(option.Label) || containsPrivateUse(option.Text) {
			return workQuestion{}, Fail(FailureCapabilityMissing, "测验选项包含未解码字体字符")
		}
	}
	refs := make([]workImageRef, 0, len(sources))
	for _, source := range sources {
		ref, err := resolveWorkImageReference(source, baseURL)
		if err != nil {
			return workQuestion{}, err
		}
		if ref.ID == "" {
			continue
		}
		refs = append(refs, ref)
	}
	answerField := ""
	if kind.Kind == "shortanswer" {
		// 主观题只写入页面已有的文字字段，不伪造 answer{id} 之类的字段名。
		field, err := parseWorkAnswerField(node, id, disabled)
		if err != nil {
			return workQuestion{}, err
		}
		answerField = field
	}
	return workQuestion{WorkQuestion: WorkQuestion{ID: id, Type: kind.Kind, Title: title,
		Options: options, Blanks: blanks.Count}, TypeCode: kind.Code, BlankStyle: blanks.Style,
		BlankFields: append([]string(nil), blanks.Fields...), AnswerField: answerField, ImageRefs: refs,
		AudioRefs: audioRefs}, nil
}

func workPublicQuestions(questions []workQuestion) []WorkQuestion {
	result := make([]WorkQuestion, 0, len(questions))
	for _, question := range questions {
		copy := question.WorkQuestion
		copy.Options = append([]WorkOption(nil), question.Options...)
		copy.Images = append([]WorkImage(nil), question.Images...)
		copy.Audios = append([]WorkAudio(nil), question.Audios...)
		result = append(result, copy)
	}
	return result
}

func hasWorkSubmitFields(values url.Values) bool {
	if values == nil {
		return false
	}
	required := []string{"workAnswerId", "totalQuestionNum", "fullScore", "knowledgeid", "jobid", "workRelationId", "enc_work"}
	for _, name := range required {
		if firstWorkValue(values, name) == "" {
			return false
		}
	}
	return firstWorkValue(values, "courseId", "courseid") != "" &&
		firstWorkValue(values, "classId", "classid") != "" &&
		firstWorkValue(values, "oldWorkId", "workId", "workid") != ""
}

func verifyWorkForm(values url.Values, job workJob) error {
	if !hasWorkSubmitFields(values) {
		return Fail(FailureCapabilityMissing, "测验表单缺少必要提交字段")
	}
	if knowledge := firstWorkValue(values, "knowledgeid", "knowledgeId"); knowledge != job.KnowledgeID {
		return Fail(FailureInvalidTask, "测验表单章节上下文不一致")
	}
	if formJob := firstWorkValue(values, "jobid"); formJob != job.JobID {
		return Fail(FailureInvalidTask, "测验表单任务上下文不一致")
	}
	if course := firstWorkValue(values, "courseId", "courseid"); course != job.CourseID {
		return Fail(FailureInvalidTask, "测验表单课程上下文不一致")
	}
	if class := firstWorkValue(values, "classId", "classid"); class != job.ClassID {
		return Fail(FailureInvalidTask, "测验表单班级上下文不一致")
	}
	formWorkID := false
	for _, name := range []string{"oldWorkId", "workId", "workid"} {
		for _, value := range values[name] {
			if strings.TrimSpace(value) == job.WorkID {
				formWorkID = true
			}
		}
	}
	if !formWorkID {
		return Fail(FailureInvalidTask, "测验表单试卷上下文不一致")
	}
	return nil
}

func workFingerprint(job workJob, form url.Values, questions []workQuestion) string {
	type fingerprintOption struct {
		Label string `json:"label"`
		Value string `json:"value"`
		Text  string `json:"text"`
	}
	type fingerprintQuestion struct {
		ID          string              `json:"id"`
		TypeCode    string              `json:"type_code"`
		ParentID    string              `json:"parent_id,omitempty"`
		ParentCode  string              `json:"parent_code,omitempty"`
		ChildID     string              `json:"child_id,omitempty"`
		Title       string              `json:"title"`
		Options     []fingerprintOption `json:"options"`
		Blanks      int                 `json:"blanks"`
		BlankFields []string            `json:"blank_fields"`
		AnswerField string              `json:"answer_field"`
		Images      []string            `json:"images"`
		Audios      []string            `json:"audios,omitempty"`
	}
	document := struct {
		Version         int                   `json:"version"`
		WorkID          string                `json:"work_id"`
		JobID           string                `json:"job_id"`
		WorkAnswerID    string                `json:"work_answer_id"`
		WorkRelationID  string                `json:"work_relation_id"`
		TotalQuestionNo string                `json:"total_question_num"`
		FullScore       string                `json:"full_score"`
		Questions       []fingerprintQuestion `json:"questions"`
	}{Version: 3, WorkID: job.WorkID, JobID: job.JobID}
	if form != nil {
		document.WorkAnswerID = firstWorkValue(form, "workAnswerId")
		document.WorkRelationID = firstWorkValue(form, "workRelationId")
		document.TotalQuestionNo = firstWorkValue(form, "totalQuestionNum")
		document.FullScore = firstWorkValue(form, "fullScore")
	}
	for _, question := range questions {
		item := fingerprintQuestion{ID: question.ID, TypeCode: question.TypeCode,
			ParentID: question.CompositeParentID, ParentCode: question.CompositeParentCode,
			ChildID: question.CompositeChildID,
			Title:   question.Title, Blanks: question.Blanks,
			BlankFields: append([]string(nil), question.BlankFields...),
			AnswerField: question.AnswerField}
		for _, option := range question.Options {
			item.Options = append(item.Options, fingerprintOption{Label: option.Label,
				Value: option.Value, Text: option.Text})
		}
		for _, hash := range question.ImageHashes {
			item.Images = append(item.Images, hash)
		}
		for _, hash := range question.AudioHashes {
			item.Audios = append(item.Audios, hash)
		}
		document.Questions = append(document.Questions, item)
	}
	encoded, _ := json.Marshal(document)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

type compositeAnswerEntry struct {
	ChildID string
	Type    int
	Answer  any
}

func encodeUnescapedJSON(value any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func marshalCompositeAnswerPayload(entries []compositeAnswerEntry) (string, error) {
	var builder strings.Builder
	builder.WriteString("[{")
	for i, entry := range entries {
		if i > 0 {
			builder.WriteByte(',')
		}
		keyJSON, err := encodeUnescapedJSON(entry.ChildID)
		if err != nil {
			return "", err
		}
		valJSON, err := encodeUnescapedJSON(struct {
			Type   int `json:"type"`
			Answer any `json:"answer"`
		}{Type: entry.Type, Answer: entry.Answer})
		if err != nil {
			return "", err
		}
		builder.WriteString(keyJSON)
		builder.WriteByte(':')
		builder.WriteString(valJSON)
	}
	builder.WriteString("}]")
	return builder.String(), nil
}

func buildWorkSubmissionForm(page *workPage, answers []WorkAnswer) (url.Values, error) {
	if page == nil || len(page.Questions) == 0 {
		return nil, Fail(FailurePermanent, "当前试卷没有可提交题目")
	}
	if len(answers) != len(page.Questions) {
		return nil, Fail(FailurePermanent, "答案数量与当前试卷不一致")
	}
	byID := make(map[string]WorkAnswer, len(answers))
	for _, answer := range answers {
		if strings.TrimSpace(answer.QuestionID) == "" {
			return nil, Fail(FailurePermanent, "答案缺少题目编号")
		}
		if _, exists := byID[answer.QuestionID]; exists {
			return nil, Fail(FailurePermanent, "答案包含重复题目")
		}
		byID[answer.QuestionID] = answer
	}
	form := cloneWorkValues(page.Form)
	for name := range form {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "answer") || lower == "pyflag" {
			form.Del(name)
		}
	}
	form.Set("pyFlag", "")
	topQuestionIDs := make([]string, 0, len(page.Questions))
	seenTopID := map[string]bool{}
	compositeOrder := make([]string, 0)
	compositeEntries := map[string][]compositeAnswerEntry{}
	compositeParentCodes := map[string]string{}

	for _, question := range page.Questions {
		answer, exists := byID[question.ID]
		if !exists {
			return nil, Fail(FailurePermanent, "答案缺少当前试卷题目")
		}
		values, err := validatedWorkValues(question, answer.Values)
		if err != nil {
			return nil, err
		}
		if question.CompositeParentID != "" {
			parentID := question.CompositeParentID
			if !seenTopID[parentID] {
				seenTopID[parentID] = true
				topQuestionIDs = append(topQuestionIDs, parentID)
				compositeOrder = append(compositeOrder, parentID)
				compositeParentCodes[parentID] = question.CompositeParentCode
			}
			var itemAnswer any
			switch question.CompositeChildCode {
			case 0:
				form.Set("answer"+question.ID, values[0])
				itemAnswer = values[0]
			case 1:
				joined := strings.Join(values, "")
				form.Set("answer"+question.ID, joined)
				itemAnswer = joined
			case 3:
				form.Set("answer"+question.ID, values[0])
				if strings.EqualFold(values[0], "true") {
					itemAnswer = true
				} else if strings.EqualFold(values[0], "false") {
					itemAnswer = false
				} else {
					itemAnswer = values[0]
				}
			case 2:
				if len(question.BlankFields) != len(values) {
					return nil, Fail(FailurePermanent, "填空答案数量与当前试卷不一致")
				}
				type blankItem struct {
					Content string `json:"content"`
					Name    string `json:"name"`
				}
				items := make([]blankItem, 0, len(values))
				seenFields := map[string]bool{}
				for index, field := range question.BlankFields {
					if field == "" {
						return nil, Fail(FailurePermanent, "填空答案缺少当前页面的字段")
					}
					if seenFields[field] {
						form.Add(field, values[index])
					} else {
						form.Set(field, values[index])
						seenFields[field] = true
					}
					items = append(items, blankItem{Content: values[index], Name: strconv.Itoa(index + 1)})
				}
				itemAnswer = items
			case 4:
				if question.AnswerField == "" {
					return nil, Fail(FailurePermanent, "简答题缺少当前页面的作答字段")
				}
				form.Set(question.AnswerField, values[0])
				itemAnswer = values[0]
			default:
				return nil, Fail(FailurePermanent, "复合题小题题型不在支持范围")
			}
			compositeEntries[parentID] = append(compositeEntries[parentID], compositeAnswerEntry{
				ChildID: question.CompositeChildID,
				Type:    question.CompositeChildCode,
				Answer:  itemAnswer,
			})
			continue
		}

		if !seenTopID[question.ID] {
			seenTopID[question.ID] = true
			topQuestionIDs = append(topQuestionIDs, question.ID)
		}
		form.Set("answertype"+question.ID, question.TypeCode)
		switch question.Type {
		case "single", "judgement":
			form.Set("answer"+question.ID, values[0])
		case "shortanswer":
			if question.AnswerField == "" {
				return nil, Fail(FailurePermanent, "简答题缺少当前页面的作答字段")
			}
			form.Set(question.AnswerField, values[0])
		case "multiple":
			for _, value := range values {
				form.Add("answercheck"+question.ID, value)
			}
			form.Set("answer"+question.ID, strings.Join(values, ""))
		case "completion":
			// 只写入当前页面真实存在的空位字段，不构造页面没有的字段名。
			if len(question.BlankFields) != len(values) {
				return nil, Fail(FailurePermanent, "填空答案数量与当前试卷不一致")
			}
			seenFields := map[string]bool{}
			for index, field := range question.BlankFields {
				if field == "" {
					return nil, Fail(FailurePermanent, "填空答案缺少当前页面的字段")
				}
				// 有些页面多个空位共用同一个未编号字段名，此时按空位顺序重复提交。
				if seenFields[field] {
					form.Add(field, values[index])
				} else {
					form.Set(field, values[index])
					seenFields[field] = true
				}
			}
		default:
			return nil, Fail(FailurePermanent, "答案题型不在支持范围")
		}
	}
	for _, parentID := range compositeOrder {
		payload, err := marshalCompositeAnswerPayload(compositeEntries[parentID])
		if err != nil {
			return nil, Fail(FailurePermanent, "无法构造复合题提交数据")
		}
		form.Set("answertype"+parentID, compositeParentCodes[parentID])
		form.Set("answer"+parentID, payload)
	}
	form.Set("answerwqbid", strings.Join(topQuestionIDs, ",")+",")
	return form, nil
}

func validatedWorkValues(question workQuestion, values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, Fail(FailurePermanent, "答案内容为空")
	}
	if question.Type == "shortanswer" {
		if len(values) != 1 {
			return nil, Fail(FailurePermanent, "简答题只能提交一份原文")
		}
		value := strings.TrimSpace(values[0])
		if value == "" || len(value) > maxWorkShortAnswer {
			return nil, Fail(FailurePermanent, "简答题答案为空或超出限制")
		}
		for _, r := range value {
			if r == 0 {
				return nil, Fail(FailurePermanent, "答案包含无效字符")
			}
		}
		return []string{value}, nil
	}
	cleaned := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || len(value) > maxWorkValueLen {
			return nil, Fail(FailurePermanent, "答案内容为空或超出限制")
		}
		for _, r := range value {
			if r == 0 || r == '\r' || r == '\n' {
				return nil, Fail(FailurePermanent, "答案包含无效字符")
			}
		}
		if question.Type != "completion" && seen[value] {
			return nil, Fail(FailurePermanent, "答案包含重复选项")
		}
		seen[value] = true
		cleaned = append(cleaned, value)
	}
	switch question.Type {
	case "single", "judgement":
		if len(cleaned) != 1 {
			return nil, Fail(FailurePermanent, "单选题或判断题只能提交一个选项")
		}
		if !workOptionValueExists(question.Options, cleaned[0]) {
			return nil, Fail(FailurePermanent, "答案选项不在当前试卷中")
		}
		return cleaned, nil
	case "multiple":
		if len(cleaned) > len(question.Options) {
			return nil, Fail(FailurePermanent, "多选答案数量超过当前选项")
		}
		ordered := make([]string, 0, len(cleaned))
		for _, option := range question.Options {
			if seen[option.Value] {
				ordered = append(ordered, option.Value)
			}
		}
		if len(ordered) != len(cleaned) {
			return nil, Fail(FailurePermanent, "答案选项不在当前试卷中")
		}
		for _, value := range ordered {
			if len(value) != 1 || !(value[0] >= 'A' && value[0] <= 'Z' || value[0] >= 'a' && value[0] <= 'z') {
				return nil, Fail(FailurePermanent, "多选选项提交值格式未确认")
			}
		}
		return ordered, nil
	case "completion":
		if len(cleaned) != question.Blanks {
			return nil, Fail(FailurePermanent, "填空答案数量与当前试卷不一致")
		}
		return cleaned, nil
	default:
		return nil, Fail(FailurePermanent, "答案题型不在支持范围")
	}
}

func workOptionValueExists(options []WorkOption, value string) bool {
	for _, option := range options {
		if option.Value == value {
			return true
		}
	}
	return false
}

func cloneWorkValues(values url.Values) url.Values {
	result := url.Values{}
	for key, items := range values {
		result[key] = append([]string(nil), items...)
	}
	return result
}

func (p *Platform) loadWorkImages(ctx context.Context, session Session, pageURL string, page *workPage) error {
	urlCache := map[string]WorkImage{}
	contentCache := map[string]WorkImage{}
	total := 0
	totalRaw := 0
	for index := range page.Questions {
		question := &page.Questions[index]
		images := make([]WorkImage, 0, len(question.ImageRefs))
		hashes := make([]string, 0, len(question.ImageRefs))
		for _, ref := range question.ImageRefs {
			image, cached := urlCache[ref.URL]
			if !cached {
				fetched, err := p.fetchWorkImage(ctx, session, ref, pageURL)
				if err != nil {
					return err
				}
				image = fetched
			}
			hash := workImageContentHash(image)
			if hash == "" {
				return Fail(FailureCapabilityMissing, "测验图片内容无法计算指纹")
			}
			if existing, exists := contentCache[hash]; exists {
				image = existing
			} else {
				if total >= maxWorkImagesPerSheet {
					return Fail(FailureCapabilityMissing, "测验图片总数量超出限制")
				}
				rawSize := workImageRawSize(image)
				if workImageBudgetExceeded(totalRaw, rawSize) {
					return Fail(FailureCapabilityMissing, "测验图片累计体积超出限制")
				}
				totalRaw += rawSize
				total++
				image.ID = hash
				contentCache[hash] = image
			}
			urlCache[ref.URL] = image
			images = append(images, image)
			hashes = append(hashes, hash)
		}
		question.Images = images
		question.ImageHashes = hashes
		page.Sheet.Questions[index].Images = append([]WorkImage(nil), images...)
	}
	return nil
}

func (p *Platform) postWorkSubmission(ctx context.Context, session Session, page *workPage, form url.Values, beforePost func(context.Context) error) (WorkSubmission, error) {
	endpoint, err := url.Parse(p.options.endpoints.WorkSubmit)
	if err != nil || !p.factory.allowedURL(endpoint) || endpoint.Fragment != "" {
		return WorkSubmission{}, Fail(FailureCapabilityMissing, "测验提交入口不在允许范围")
	}
	client, cleanup, err := p.requestClient(ctx, session)
	if err != nil {
		return WorkSubmission{}, err
	}
	defer cleanup()
	// 最终提交不跟随重定向，避免 POST 被改写成 GET 或转向未确认地址。
	// 该 client 只在本次任务的上下文内使用，提交之后不再发出请求。
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if err := p.factory.limiter.wait(ctx, p.requestInterval(), p.requestIntervalFloor()); err != nil {
		return WorkSubmission{}, Fail(FailureStopped, "测验提交等待被停止")
	}
	if err := ctx.Err(); err != nil {
		return WorkSubmission{}, Fail(FailureStopped, "测验提交已停止")
	}
	body := strings.NewReader(form.Encode())
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), body)
	if err != nil {
		return WorkSubmission{}, Fail(FailurePermanent, "无法建立测验提交请求")
	}
	request.Header.Set("User-Agent", session.UserAgent)
	request.Header.Set("Accept", "application/json, text/javascript, */*; q=0.01")
	request.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	request.Header.Set("X-Requested-With", "XMLHttpRequest")
	request.Header.Set("Origin", "https://"+endpoint.Hostname())
	if pageURL, err := p.workReadURL(page.Job); err == nil {
		request.Header.Set("Referer", pageURL)
	} else {
		request.Header.Set("Referer", "https://"+endpoint.Hostname()+"/")
	}
	// 重新取题、图片指纹核对和表单构建均已完成，提交请求也已就绪。
	// 这里只做服务端租约/闭户/暂停状态检查，不是人工确认；失败时绝不发送 POST。
	if beforePost != nil {
		if err := beforePost(ctx); err != nil {
			return WorkSubmission{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return WorkSubmission{}, Fail(FailureStopped, "测验提交已停止")
	}
	response, err := client.Do(request)
	if err != nil {
		// POST 已可能到达平台，无法确认是否已受理，禁止自动重试。
		return WorkSubmission{}, Fail(FailureSubmissionUnknown, "测验提交结果未知，请稍后独立核验")
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusMovedPermanently || response.StatusCode == http.StatusFound ||
		response.StatusCode == http.StatusSeeOther || response.StatusCode == http.StatusTemporaryRedirect ||
		response.StatusCode == http.StatusPermanentRedirect {
		return WorkSubmission{}, Fail(FailureSubmissionUnknown, "测验提交返回未知重定向，请独立核验")
	}
	switch response.StatusCode {
	case http.StatusUnauthorized:
		return WorkSubmission{}, Fail(FailureIdentityInvalid, "平台身份已失效，未确认提交成功")
	case http.StatusForbidden:
		return WorkSubmission{}, Fail(FailureForbidden, "平台拒绝测验提交，已停止")
	case http.StatusTooManyRequests:
		return WorkSubmission{}, &Failure{Class: FailureRateLimited,
			RetryAfter: platformRetryAfter(response.Header.Get("Retry-After"), time.Now()), Detail: "平台限流，已停止测验提交"}
	}
	if response.StatusCode != http.StatusOK {
		return WorkSubmission{}, Fail(FailureSubmissionUnknown, "测验提交返回未知状态，请独立核验")
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, p.options.MaxResponseBytes+1))
	if err != nil || int64(len(payload)) > p.options.MaxResponseBytes {
		return WorkSubmission{}, Fail(FailureSubmissionUnknown, "测验提交响应不可读，请独立核验")
	}
	var result map[string]any
	if json.Unmarshal(payload, &result) != nil {
		if failure := workFailureForMessage(htmlx.NodeText(htmlx.Parse(payload))); failure != nil {
			return WorkSubmission{}, failure
		}
		return WorkSubmission{}, Fail(FailureSubmissionUnknown, "测验提交响应结构未知，请独立核验")
	}
	status, ok := result["status"].(bool)
	if !ok {
		return WorkSubmission{}, Fail(FailureSubmissionUnknown, "测验提交响应缺少状态，请独立核验")
	}
	message := firstText(result["msg"], result["message"], result["msg2"], result["error"])
	if failure := workFailureForFields(result); failure != nil {
		return WorkSubmission{}, failure
	}
	if failure := workFailureForCode(result["code"], result["status"]); failure != nil {
		return WorkSubmission{}, failure
	}
	if status {
		return WorkSubmission{Accepted: true}, nil
	}
	if workAlreadySubmittedMessage(message) {
		return WorkSubmission{AlreadySubmitted: true}, nil
	}
	if failure := workFailureForMessage(message); failure != nil {
		return WorkSubmission{}, failure
	}
	return WorkSubmission{}, Fail(FailurePermanent, "平台拒绝本次测验提交")
}

func classifyWorkPageMessage(visible string, payload []byte) (bool, *Failure) {
	var document map[string]any
	if json.Unmarshal(payload, &document) == nil {
		message := firstText(document["msg"], document["message"], document["msg2"], document["error"])
		if workAlreadySubmittedMessage(message) {
			return true, nil
		}
		if failure := workFailureForMessage(message); failure != nil {
			return false, failure
		}
		if failure := workFailureForFields(document); failure != nil {
			return false, failure
		}
		if failure := workFailureForCode(document["code"], document["status"]); failure != nil {
			return false, failure
		}
		if status, ok := document["status"].(bool); ok && !status {
			return false, Fail(FailurePermanent, "平台拒绝加载测验页面")
		}
	}
	if failure := workFailureForMessage(visible); failure != nil {
		return false, failure
	}
	return false, nil
}

func workFailureForFields(document map[string]any) *Failure {
	for _, key := range []string{"captcha", "needCaptcha", "needVerify", "verification_required"} {
		if required, ok := document[key].(bool); ok && required {
			return Fail(FailureVerificationNeeded, "平台要求验证，已停止测验操作")
		}
	}
	return nil
}

func workFailureForCode(values ...any) *Failure {
	for _, value := range values {
		switch typed := value.(type) {
		case float64:
			switch int(typed) {
			case http.StatusUnauthorized:
				return Fail(FailureIdentityInvalid, "平台身份已失效，需要重新验证")
			case http.StatusForbidden:
				return Fail(FailureForbidden, "平台拒绝访问测验")
			case http.StatusTooManyRequests:
				return &Failure{Class: FailureRateLimited, RetryAfter: 30 * time.Second,
					Detail: "平台限流，已停止测验操作"}
			}
		case string:
			if code, err := strconv.Atoi(typed); err == nil {
				return workFailureForCode(float64(code))
			}
		}
	}
	return nil
}

func workFailureForMessage(message string) *Failure {
	message = strings.ToLower(htmlx.CleanText(message))
	if message == "" {
		return nil
	}
	switch {
	case workClosedMessage(message):
		return Fail(FailurePlatformClosed, "测验已截止或当前不可作答")
	case strings.Contains(message, "验证码") || strings.Contains(message, "安全验证") ||
		strings.Contains(message, "请完成验证") || strings.Contains(message, "captcha") ||
		strings.Contains(message, "请完成人脸识别") || strings.Contains(message, "人脸识别验证"):
		return Fail(FailureVerificationNeeded, "平台要求验证，已停止测验操作")
	case strings.Contains(message, "频繁") || strings.Contains(message, "too many requests") ||
		strings.Contains(message, "rate limit"):
		return &Failure{Class: FailureRateLimited, RetryAfter: 30 * time.Second,
			Detail: "平台限流，已停止测验操作"}
	case strings.Contains(message, "请重新登录") || strings.Contains(message, "登录已失效") ||
		strings.Contains(message, "登录失效") || strings.Contains(message, "请登录") ||
		strings.Contains(message, "未登录") || strings.Contains(message, "fanyalogin") ||
		strings.Contains(message, "passport2.chaoxing.com/login") || strings.Contains(message, "账号异常") ||
		strings.Contains(message, "账号已被冻结"):
		return Fail(FailureIdentityInvalid, "平台身份已失效，需要重新验证")
	case strings.Contains(message, "无效的权限") || strings.Contains(message, "无权限") ||
		strings.Contains(message, "没有权限") || strings.Contains(message, "禁止访问") ||
		strings.Contains(message, "已被老师删除") || strings.Contains(message, "作业不存在") ||
		strings.Contains(message, "章节未开放") || strings.Contains(message, "该章节未开放") ||
		strings.Contains(message, "风控"):
		return Fail(FailureForbidden, "平台拒绝访问该测验")
	case strings.Contains(message, "教师未创建完成") || strings.Contains(message, "作业未创建完成") ||
		strings.Contains(message, "未创建完成"):
		return Fail(FailureCapabilityMissing, "测验尚未创建完成")
	}
	return nil
}

func workAlreadySubmittedMessage(message string) bool {
	message = strings.ToLower(htmlx.CleanText(message))
	return strings.Contains(message, "已提交") || strings.Contains(message, "已作答") ||
		strings.Contains(message, "重复提交") || strings.Contains(message, "无需重复") ||
		strings.Contains(message, "已经完成")
}

func workPageAppearsSubmitted(visible string) bool {
	return workPageConfirmedSubmitted(visible)
}

// decodeStage 把字形解码错误归类为可安全记录的阶段，避免把字体或题目内容写进日志。
func decodeStage(err error) string {
	detail := err.Error()
	switch {
	case strings.Contains(detail, "没有内嵌字体样式"):
		return "未找到内嵌字体样式"
	case strings.Contains(detail, "缺少声明"), strings.Contains(detail, "不是内联数据"):
		return "内嵌字体声明无效"
	case strings.Contains(detail, "内嵌字体数据无效"), strings.Contains(detail, "字体"):
		return "字体结构无法解析"
	case strings.Contains(detail, "字形未收录"):
		return "字形未收录"
	case len(detail) > 80:
		return detail[:80]
	default:
		return detail
	}
}

// secretFontDiagnostics 汇总加密字体相关结构计数，用于定位课程差异。
// 只输出标签与关键字数量，不包含页面文字、字体数据或题目内容。
func secretFontDiagnostics(payload []byte) string {
	lower := bytes.ToLower(payload)
	count := func(value string) int { return bytes.Count(lower, []byte(value)) }
	kind := ""
	if marker := bytes.Index(lower, []byte("secretfont:")); marker >= 0 {
		end := marker + len("secretfont:")
		if end+8 <= len(payload) {
			kind = " kind=" + string(payload[end:end+8])
		}
	}
	if marker := bytes.Index(lower, []byte("secretfont-candidates:")); marker >= 0 {
		end := marker + len("secretfont-candidates:")
		if end+3 <= len(payload) {
			kind += " cand=" + string(payload[end:end+3])
		}
	}
	fontLabel := count("fontlabel")
	return fmt.Sprintf("style=%d face=%d secret=%d cx=%d b64=%d link=%d fontLabel=%d%s",
		count("<style"), count("@font-face"), count("font-cxsecret"),
		count("cxsecretstyle"), count("base64"), count("<link"), fontLabel, kind)
}

func clipText(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "…"
}

type platformFontFetcher struct {
	p *Platform
}

func (f platformFontFetcher) ResolveAssetURL(base *url.URL, raw string) (*url.URL, bool) {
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
	if target.Scheme == "http" && target.Port() == "" && f.p.factory.allowedHost(target.Hostname()) {
		target.Scheme = "https"
	}
	if !f.p.factory.allowedURL(target) {
		return nil, false
	}
	return target, true
}

func (f platformFontFetcher) FetchAsset(ctx context.Context, rawURL string, maxBytes int64, accept string) ([]byte, error) {
	target, ok := f.ResolveAssetURL(&url.URL{Scheme: "https", Host: "mooc1.chaoxing.com"}, rawURL)
	if !ok {
		return nil, errors.New("字体资源地址不在允许范围")
	}
	if err := f.p.factory.limiter.wait(ctx, f.p.requestInterval(), f.p.requestIntervalFloor()); err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", coverUserAgent)
	request.Header.Set("Accept", accept)
	request.Header.Set("Referer", "https://mooc2-ans.chaoxing.com/")
	response, err := f.p.coverClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("字体资源响应未成功")
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil || int64(len(payload)) > maxBytes {
		return nil, errors.New("字体资源超出允许体积")
	}
	return payload, nil
}
