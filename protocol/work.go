package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
	"github.com/onprs/ByebyeOCS-Chaoxing/secretfont"
)

const (
	maxWorkQuestions   = 200
	maxWorkAnswers     = 200
	maxWorkValueLen    = 4096
	maxWorkShortAnswer = 16384
)

// ParsedWorkQuestion 保存离线解析后的单题公开信息及提交表单构造所需的内部字段元数据。
type ParsedWorkQuestion struct {
	WorkQuestion
	TypeCode            string         `json:"type_code"`
	BlankStyle          string         `json:"blank_style,omitempty"`
	BlankFields         []string       `json:"blank_fields,omitempty"`
	AnswerField         string         `json:"answer_field,omitempty"`
	ImageRefs           []WorkImageRef `json:"image_refs,omitempty"`
	ImageHashes         []string       `json:"image_hashes,omitempty"`
	AudioRefs           []WorkAudioRef `json:"audio_refs,omitempty"`
	AudioHashes         []string       `json:"audio_hashes,omitempty"`
	CompositeParentID   string         `json:"composite_parent_id,omitempty"`
	CompositeParentCode string         `json:"composite_parent_code,omitempty"`
	CompositeChildID    string         `json:"composite_child_id,omitempty"`
	CompositeChildCode  int            `json:"composite_child_code,omitempty"`
}

// ParsedWorkPage 保存一次测验页面离线解析得到的试卷、隐藏表单及已提交依据。
type ParsedWorkPage struct {
	Sheet           WorkSheet            `json:"sheet"`
	Form            url.Values           `json:"form,omitempty"`
	Job             WorkJob              `json:"job"`
	Questions       []ParsedWorkQuestion `json:"questions,omitempty"`
	SubmittedReason string               `json:"submitted_reason,omitempty"`
}

// WorkParseOptions 控制纯离线测验页面解析行为。
type WorkParseOptions struct {
	BaseURL             string
	Job                 WorkJob
	Encrypted           bool
	SkipFormVerify      bool
	SecretFontReference *secretfont.Reference
}

// ParseWorkJobFromCards 从章节卡片 HTML 离线提取测验任务所需的 workId、ktoken 与 enc 上下文。
func ParseWorkJobFromCards(cardPayload []byte, task TaskRef) (WorkJob, error) {
	if task.CardIndex < 0 || task.CardIndex >= MaxChapterCards {
		return WorkJob{}, Fail(FailureInvalidTask, CodeInvalidTask, "测验任务卡片页码无效")
	}
	for _, value := range []string{task.Course.CourseID, task.Course.ClassID, task.Course.CPI,
		task.ChapterID, task.ObjectID, task.TaskPointID} {
		if !safeWorkToken(value) {
			return WorkJob{}, Fail(FailureInvalidTask, CodeInvalidTask, "测验任务缺少有效标识")
		}
	}
	config, err := ParseCardsConfig(cardPayload)
	if err != nil {
		return WorkJob{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验任务卡片结构未识别")
	}
	defaults := MapValue(config["defaults"])
	rawAttachments, ok := config["attachments"].([]any)
	if !ok {
		return WorkJob{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验任务卡片缺少附件列表")
	}
	var matched map[string]any
	for _, raw := range rawAttachments {
		item := MapValue(raw)
		if TextValue(item["jobid"]) != task.TaskPointID {
			continue
		}
		if NormalizeAttachmentKind(TextValue(item["type"])) != "quiz" {
			continue
		}
		objectID := AttachmentObjectID(item, "quiz", TextValue(item["jobid"]))
		if objectID != task.ObjectID {
			continue
		}
		if matched != nil {
			return WorkJob{}, Fail(FailureInvalidTask, CodeTaskConflict, "当前章节存在重复测验任务，已停止提交")
		}
		matched = item
	}
	if matched == nil {
		return WorkJob{}, Fail(FailureInvalidTask, CodeInvalidTask, "当前章节卡片中未找到对应测验任务")
	}
	property := MapValue(matched["property"])
	jobID := FirstText(matched["jobid"])
	workID := strings.TrimPrefix(jobID, "work-")
	if workID == jobID {
		workID = FirstText(property["workid"], property["workId"], matched["workid"], matched["workId"])
	}
	knowledgeID := FirstText(defaults["knowledgeid"], property["knowledgeid"])
	if knowledgeID == "" {
		return WorkJob{}, Fail(FailureInvalidTask, CodeInvalidTask, "测验任务缺少章节上下文")
	}
	if knowledgeID != task.ChapterID {
		return WorkJob{}, Fail(FailureInvalidTask, CodeInvalidTask, "测验章节上下文不一致")
	}
	cpi := FirstText(defaults["cpi"], property["cpi"])
	if cpi == "" {
		cpi = task.Course.CPI
	}
	if cpi != task.Course.CPI {
		return WorkJob{}, Fail(FailureInvalidTask, CodeInvalidTask, "测验课程上下文不一致")
	}
	for _, pair := range [][2]string{
		{TextValue(defaults["courseid"]), task.Course.CourseID},
		{TextValue(defaults["clazzId"]), task.Course.ClassID},
	} {
		if pair[0] != "" && pair[0] != pair[1] {
			return WorkJob{}, Fail(FailureInvalidTask, CodeInvalidTask, "测验课程或班级上下文不一致")
		}
	}
	ktoken := FirstText(defaults["ktoken"], matched["ktoken"])
	if ktoken == "" {
		return WorkJob{}, Fail(FailureInvalidTask, CodeInvalidTask, "测验任务缺少 ktoken")
	}
	enc := FirstText(matched["enc"], property["enc"])
	for _, value := range []string{workID, jobID, knowledgeID, cpi, ktoken} {
		if !safeWorkToken(value) {
			return WorkJob{}, Fail(FailureInvalidTask, CodeInvalidTask, "测验任务上下文无效")
		}
	}
	if enc != "" && !safeWorkToken(enc) {
		return WorkJob{}, Fail(FailureInvalidTask, CodeInvalidTask, "测验签名上下文无效")
	}
	return WorkJob{
		CourseID:    task.Course.CourseID,
		ClassID:     task.Course.ClassID,
		CPI:         cpi,
		KnowledgeID: knowledgeID,
		ObjectID:    task.ObjectID,
		JobID:       jobID,
		WorkID:      workID,
		KToken:      ktoken,
		Enc:         enc,
	}, nil
}

// WorkReadQuery 构造学习通测验读取接口的标准查询参数（纯离线）。
func WorkReadQuery(job WorkJob) url.Values {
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

// ParseWorkPage 对测验 HTML 执行纯离线解析、关闭/提交状态判定、密文字体还原与题目结构提取。
func ParseWorkPage(payload []byte, opts WorkParseOptions) (*ParsedWorkPage, error) {
	root := htmlx.Parse(payload)
	if failure := workControlFailure(root); failure != nil && failure.Class != FailurePlatformClosed {
		return nil, failure
	}
	if failure := workClosedControlFailure(root); failure != nil {
		if reason := workSubmittedNodeReason(root, htmlx.NodeText(root)); !hasWorkEditableControls(root) && reason != "" {
			return &ParsedWorkPage{
				Sheet:           WorkSheet{Fingerprint: ComputeWorkFingerprint(opts.Job, nil, nil), Submitted: true},
				Job:             opts.Job,
				SubmittedReason: reason,
			}, nil
		}
		return nil, failure
	}
	if !hasWorkEditableControls(root) {
		if reason := workSubmittedNodeReason(root, htmlx.NodeText(root)); reason != "" {
			return &ParsedWorkPage{
				Sheet:           WorkSheet{Fingerprint: ComputeWorkFingerprint(opts.Job, nil, nil), Submitted: true},
				Job:             opts.Job,
				SubmittedReason: reason,
			}, nil
		}
	}
	encrypted := opts.Encrypted || ContainsPrivateUse(htmlx.NodeText(root))
	if encrypted {
		decoded, err := secretfont.DecodeHTML(payload, opts.SecretFontReference)
		if err != nil {
			code := CodeSecretFontDecodeFailed
			if errors.Is(err, secretfont.ErrReferenceMissing) {
				code = CodeSecretFontRefMissing
			}
			return nil, Fail(FailureCapabilityMissing, code,
				"测验题目使用字体加密，无法可信解码（"+decodeStage(err)+"；"+secretFontDiagnostics(payload)+"）")
		}
		if !decoded.HadFont {
			return nil, Fail(FailureCapabilityMissing, CodeSecretFontDecodeFailed,
				"测验题目使用字体加密，无法可信解码（未找到内嵌字体样式；"+secretFontDiagnostics(payload)+"）")
		}
		root = htmlx.Parse([]byte(decoded.HTML))
	}
	visible := htmlx.NodeText(root)
	if failure := workControlFailure(root); failure != nil && failure.Class != FailurePlatformClosed {
		return nil, failure
	}
	questionNodes := collectQuestionNodes(root)
	form, formValues, err := extractWorkForm(root)
	if err != nil {
		return nil, err
	}
	if form != nil {
		if scoped := collectQuestionNodes(form); len(scoped) > 0 {
			questionNodes = scoped
		}
	}
	if len(questionNodes) == 0 {
		if already, failure := classifyWorkPageMessage(visible, payload); failure != nil {
			return nil, failure
		} else if already {
			return &ParsedWorkPage{
				Sheet:           WorkSheet{Fingerprint: ComputeWorkFingerprint(opts.Job, nil, nil), Submitted: true},
				Job:             opts.Job,
				SubmittedReason: "message",
			}, nil
		}
	}
	controls := form != nil && hasWorkEditableControls(form)
	fields := form != nil && hasWorkSubmitFields(formValues)
	if reason := workSubmittedNodeReason(root, visible); !controls && reason != "" {
		return &ParsedWorkPage{
			Sheet:           WorkSheet{Fingerprint: ComputeWorkFingerprint(opts.Job, nil, nil), Submitted: true},
			Form:            formValues,
			Job:             opts.Job,
			SubmittedReason: reason,
		}, nil
	}
	if failure := workClosedControlFailure(root); failure != nil {
		return nil, failure
	}
	if !controls || !fields {
		if reason := workSubmittedNodeReason(root, visible); !controls && reason != "" {
			return &ParsedWorkPage{
				Sheet:           WorkSheet{Fingerprint: ComputeWorkFingerprint(opts.Job, nil, nil), Submitted: true},
				Form:            formValues,
				Job:             opts.Job,
				SubmittedReason: reason,
			}, nil
		}
		if controls && !fields {
			return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验表单缺少必要提交字段")
		}
		if len(questionNodes) == 0 {
			return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验页面没有可作答题目")
		}
		stateWords := []string{"未作答", "未提交", "已结束", "已过期", "已关闭", "未开放", "已截止", "不允许作答"}
		hits := make([]string, 0, 3)
		for _, word := range stateWords {
			if strings.Contains(visible, word) {
				hits = append(hits, word)
			}
		}
		if len(questionNodes) > 0 && !controls && !fields {
			return nil, Fail(FailurePlatformClosed, CodeWorkClosed,
				fmt.Sprintf("测验已关闭或当前不可作答（questions=%d ktoken=%t state=%s）",
					len(questionNodes), opts.Job.KToken != "", strings.Join(hits, ",")))
		}
		return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized,
			fmt.Sprintf("测验页面不是可作答表单（form=%t controls=%t fields=%t questions=%d ktoken=%t enc=%t state=%s）",
				form != nil, controls, fields, len(questionNodes),
				opts.Job.KToken != "", opts.Job.Enc != "", strings.Join(hits, ",")))
	}
	if len(questionNodes) == 0 {
		return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验页面没有可作答题目")
	}
	if len(questionNodes) > maxWorkQuestions {
		return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题目数量超出限制")
	}
	if !opts.SkipFormVerify {
		if err := verifyWorkForm(formValues, opts.Job); err != nil {
			return nil, err
		}
	}
	questions := make([]ParsedWorkQuestion, 0, len(questionNodes))
	seen := map[string]bool{}
	seenParents := map[string]bool{}
	disabled := workDisabledContainers(root)
	for _, node := range questionNodes {
		parsedItems, err := parseWorkQuestionsForNode(node, form, opts.BaseURL, disabled)
		if err != nil {
			return nil, err
		}
		for idx, question := range parsedItems {
			if idx == 0 && question.CompositeParentID != "" {
				if seenParents[question.CompositeParentID] {
					return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验复合题父编号重复")
				}
				seenParents[question.CompositeParentID] = true
			}
			if seen[question.ID] {
				return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题目编号重复")
			}
			seen[question.ID] = true
			questions = append(questions, question)
			if len(questions) > maxWorkQuestions {
				return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题目数量超出限制")
			}
		}
	}
	page := &ParsedWorkPage{Job: opts.Job, Form: formValues, Questions: questions}
	page.Sheet = WorkSheet{
		Fingerprint: ComputeWorkFingerprint(opts.Job, formValues, questions),
		Questions:   workPublicQuestions(questions),
	}
	return page, nil
}

// RecomputeFingerprint 根据当前题目与已装载图片/音频内容哈希重算试卷防重放指纹。
func (p *ParsedWorkPage) RecomputeFingerprint() string {
	if p == nil {
		return ""
	}
	p.Sheet.Fingerprint = ComputeWorkFingerprint(p.Job, p.Form, p.Questions)
	return p.Sheet.Fingerprint
}

func parseWorkQuestionsForNode(node *htmlx.Node, form *htmlx.Node, baseURL string, disabled map[*htmlx.Node]bool) ([]ParsedWorkQuestion, error) {
	specs, isComposite, err := parseCompositeQuestionSpecs(node, form, baseURL, disabled)
	if err != nil {
		return nil, err
	}
	if !isComposite {
		single, err := parseWorkQuestion(node, form, baseURL, disabled)
		if err != nil {
			return nil, err
		}
		return []ParsedWorkQuestion{single}, nil
	}
	result := make([]ParsedWorkQuestion, 0, len(specs))
	for _, spec := range specs {
		if len(spec.ImageURLs) > MaxWorkImagesPerQuestion {
			return nil, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验题目图片数量超出限制")
		}
		if len(spec.AudioRefs) > MaxWorkAudiosPerQuestion {
			return nil, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验题目音频数量超出限制")
		}
		if ContainsPrivateUse(spec.Title) {
			return nil, Fail(FailureCapabilityMissing, CodeSecretFontDecodeFailed, "测验题干包含未解码字体字符")
		}
		for _, option := range spec.Options {
			if ContainsPrivateUse(option.Label) || ContainsPrivateUse(option.Text) {
				return nil, Fail(FailureCapabilityMissing, CodeSecretFontDecodeFailed, "测验选项包含未解码字体字符")
			}
		}
		refs := make([]WorkImageRef, 0, len(spec.ImageURLs))
		for _, source := range spec.ImageURLs {
			ref, refErr := resolveWorkImageReference(source, baseURL)
			if refErr != nil {
				return nil, refErr
			}
			if ref.ID != "" {
				refs = append(refs, ref)
			}
		}
		result = append(result, ParsedWorkQuestion{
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
			AudioRefs:           append([]WorkAudioRef(nil), spec.AudioRefs...),
			CompositeParentID:   spec.ParentID,
			CompositeParentCode: spec.ParentCode,
			CompositeChildID:    spec.ChildID,
			CompositeChildCode:  spec.ChildCode,
		})
	}
	return result, nil
}

func parseWorkQuestion(node *htmlx.Node, form *htmlx.Node, baseURL string, disabled map[*htmlx.Node]bool) (ParsedWorkQuestion, error) {
	id, err := parseQuestionID(node)
	if err != nil {
		return ParsedWorkQuestion{}, err
	}
	kind, err := parseQuestionType(node)
	if err != nil {
		return ParsedWorkQuestion{}, err
	}
	title, err := parseQuestionTitle(node)
	if err != nil {
		return ParsedWorkQuestion{}, err
	}
	options, err := parseWorkOptions(node, id, kind.Kind)
	if err != nil {
		return ParsedWorkQuestion{}, err
	}
	blanks, err := parseWorkBlanks(node, form, id, kind.Kind)
	if err != nil {
		return ParsedWorkQuestion{}, err
	}
	sources := collectQuestionImageSources(node)
	if len(sources) > MaxWorkImagesPerQuestion {
		return ParsedWorkQuestion{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验题目图片数量超出限制")
	}
	audioRefs, err := collectQuestionAudioRefs(node, baseURL)
	if err != nil {
		return ParsedWorkQuestion{}, err
	}
	if len(audioRefs) > MaxWorkAudiosPerQuestion {
		return ParsedWorkQuestion{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验题目音频数量超出限制")
	}
	if ContainsPrivateUse(title) {
		return ParsedWorkQuestion{}, Fail(FailureCapabilityMissing, CodeSecretFontDecodeFailed, "测验题干包含未解码字体字符")
	}
	for _, option := range options {
		if ContainsPrivateUse(option.Label) || ContainsPrivateUse(option.Text) {
			return ParsedWorkQuestion{}, Fail(FailureCapabilityMissing, CodeSecretFontDecodeFailed, "测验选项包含未解码字体字符")
		}
	}
	refs := make([]WorkImageRef, 0, len(sources))
	for _, source := range sources {
		ref, refErr := resolveWorkImageReference(source, baseURL)
		if refErr != nil {
			return ParsedWorkQuestion{}, refErr
		}
		if ref.ID != "" {
			refs = append(refs, ref)
		}
	}
	answerField := ""
	if kind.Kind == "shortanswer" {
		field, fieldErr := parseWorkAnswerField(node, id, disabled)
		if fieldErr != nil {
			return ParsedWorkQuestion{}, fieldErr
		}
		answerField = field
	}
	return ParsedWorkQuestion{
		WorkQuestion: WorkQuestion{
			ID:      id,
			Type:    kind.Kind,
			Title:   title,
			Options: options,
			Blanks:  blanks.Count,
		},
		TypeCode:    kind.Code,
		BlankStyle:  blanks.Style,
		BlankFields: append([]string(nil), blanks.Fields...),
		AnswerField: answerField,
		ImageRefs:   refs,
		AudioRefs:   audioRefs,
	}, nil
}

func workPublicQuestions(questions []ParsedWorkQuestion) []WorkQuestion {
	result := make([]WorkQuestion, 0, len(questions))
	for _, question := range questions {
		cp := question.WorkQuestion
		cp.Options = append([]WorkOption(nil), question.Options...)
		cp.Images = append([]WorkImage(nil), question.Images...)
		cp.Audios = append([]WorkAudio(nil), question.Audios...)
		result = append(result, cp)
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

func verifyWorkForm(values url.Values, job WorkJob) error {
	if !hasWorkSubmitFields(values) {
		return Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验表单缺少必要提交字段")
	}
	if knowledge := firstWorkValue(values, "knowledgeid", "knowledgeId"); knowledge != job.KnowledgeID {
		return Fail(FailureInvalidTask, CodeInvalidTask, "测验表单章节上下文不一致")
	}
	if formJob := firstWorkValue(values, "jobid"); formJob != job.JobID {
		return Fail(FailureInvalidTask, CodeInvalidTask, "测验表单任务上下文不一致")
	}
	if course := firstWorkValue(values, "courseId", "courseid"); course != job.CourseID {
		return Fail(FailureInvalidTask, CodeInvalidTask, "测验表单课程上下文不一致")
	}
	if class := firstWorkValue(values, "classId", "classid"); class != job.ClassID {
		return Fail(FailureInvalidTask, CodeInvalidTask, "测验表单班级上下文不一致")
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
		return Fail(FailureInvalidTask, CodeInvalidTask, "测验表单试卷上下文不一致")
	}
	return nil
}

// ComputeWorkFingerprint 基于试卷隐藏字段、题目结构、选项与媒体内容哈希计算防重放 SHA-256 指纹。
func ComputeWorkFingerprint(job WorkJob, form url.Values, questions []ParsedWorkQuestion) string {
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
		item := fingerprintQuestion{
			ID:          question.ID,
			TypeCode:    question.TypeCode,
			ParentID:    question.CompositeParentID,
			ParentCode:  question.CompositeParentCode,
			ChildID:     question.CompositeChildID,
			Title:       question.Title,
			Blanks:      question.Blanks,
			BlankFields: append([]string(nil), question.BlankFields...),
			AnswerField: question.AnswerField,
		}
		for _, option := range question.Options {
			item.Options = append(item.Options, fingerprintOption{
				Label: option.Label,
				Value: option.Value,
				Text:  option.Text,
			})
		}
		item.Images = append(item.Images, question.ImageHashes...)
		item.Audios = append(item.Audios, question.AudioHashes...)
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

// BuildWorkSubmissionForm 根据当前已解析试卷与全部答案构造最终 POST 提交表单（纯离线）。
func BuildWorkSubmissionForm(page *ParsedWorkPage, answers []WorkAnswer) (url.Values, error) {
	if page == nil || len(page.Questions) == 0 {
		return nil, Fail(FailurePermanent, CodeWorkRejected, "当前试卷没有可提交题目")
	}
	if len(answers) == 0 || len(answers) > maxWorkAnswers || len(answers) != len(page.Questions) {
		return nil, Fail(FailurePermanent, CodeWorkRejected, "答案数量与当前试卷不一致")
	}
	byID := make(map[string]WorkAnswer, len(answers))
	for _, answer := range answers {
		if strings.TrimSpace(answer.QuestionID) == "" {
			return nil, Fail(FailurePermanent, CodeWorkRejected, "答案缺少题目编号")
		}
		if _, exists := byID[answer.QuestionID]; exists {
			return nil, Fail(FailurePermanent, CodeWorkRejected, "答案包含重复题目")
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
			return nil, Fail(FailurePermanent, CodeWorkRejected, "答案缺少当前试卷题目")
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
					return nil, Fail(FailurePermanent, CodeWorkRejected, "填空答案数量与当前试卷不一致")
				}
				type blankItem struct {
					Content string `json:"content"`
					Name    string `json:"name"`
				}
				items := make([]blankItem, 0, len(values))
				seenFields := map[string]bool{}
				for index, field := range question.BlankFields {
					if field == "" {
						return nil, Fail(FailurePermanent, CodeWorkRejected, "填空答案缺少当前页面的字段")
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
					return nil, Fail(FailurePermanent, CodeWorkRejected, "简答题缺少当前页面的作答字段")
				}
				form.Set(question.AnswerField, values[0])
				itemAnswer = values[0]
			default:
				return nil, Fail(FailurePermanent, CodeWorkRejected, "复合题小题题型不在支持范围")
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
				return nil, Fail(FailurePermanent, CodeWorkRejected, "简答题缺少当前页面的作答字段")
			}
			form.Set(question.AnswerField, values[0])
		case "multiple":
			for _, value := range values {
				form.Add("answercheck"+question.ID, value)
			}
			form.Set("answer"+question.ID, strings.Join(values, ""))
		case "completion":
			if len(question.BlankFields) != len(values) {
				return nil, Fail(FailurePermanent, CodeWorkRejected, "填空答案数量与当前试卷不一致")
			}
			seenFields := map[string]bool{}
			for index, field := range question.BlankFields {
				if field == "" {
					return nil, Fail(FailurePermanent, CodeWorkRejected, "填空答案缺少当前页面的字段")
				}
				if seenFields[field] {
					form.Add(field, values[index])
				} else {
					form.Set(field, values[index])
					seenFields[field] = true
				}
			}
		default:
			return nil, Fail(FailurePermanent, CodeWorkRejected, "答案题型不在支持范围")
		}
	}
	for _, parentID := range compositeOrder {
		payload, err := marshalCompositeAnswerPayload(compositeEntries[parentID])
		if err != nil {
			return nil, Fail(FailurePermanent, CodeWorkRejected, "无法构造复合题提交数据")
		}
		form.Set("answertype"+parentID, compositeParentCodes[parentID])
		form.Set("answer"+parentID, payload)
	}
	form.Set("answerwqbid", strings.Join(topQuestionIDs, ",")+",")
	return form, nil
}

func validatedWorkValues(question ParsedWorkQuestion, values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, Fail(FailurePermanent, CodeWorkRejected, "答案内容为空")
	}
	if question.Type == "shortanswer" {
		if len(values) != 1 {
			return nil, Fail(FailurePermanent, CodeWorkRejected, "简答题只能提交一份原文")
		}
		value := strings.TrimSpace(values[0])
		if value == "" || len(value) > maxWorkShortAnswer {
			return nil, Fail(FailurePermanent, CodeWorkRejected, "简答题答案为空或超出限制")
		}
		for _, r := range value {
			if r == 0 {
				return nil, Fail(FailurePermanent, CodeWorkRejected, "答案包含无效字符")
			}
		}
		return []string{value}, nil
	}
	cleaned := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || len(value) > maxWorkValueLen {
			return nil, Fail(FailurePermanent, CodeWorkRejected, "答案内容为空或超出限制")
		}
		for _, r := range value {
			if r == 0 || r == '\r' || r == '\n' {
				return nil, Fail(FailurePermanent, CodeWorkRejected, "答案包含无效字符")
			}
		}
		if question.Type != "completion" && seen[value] {
			return nil, Fail(FailurePermanent, CodeWorkRejected, "答案包含重复选项")
		}
		seen[value] = true
		cleaned = append(cleaned, value)
	}
	switch question.Type {
	case "single", "judgement":
		if len(cleaned) != 1 {
			return nil, Fail(FailurePermanent, CodeWorkRejected, "单选题或判断题只能提交一个选项")
		}
		if !workOptionValueExists(question.Options, cleaned[0]) {
			return nil, Fail(FailurePermanent, CodeWorkRejected, "答案选项不在当前试卷中")
		}
		return cleaned, nil
	case "multiple":
		if len(cleaned) > len(question.Options) {
			return nil, Fail(FailurePermanent, CodeWorkRejected, "多选答案数量超过当前选项")
		}
		ordered := make([]string, 0, len(cleaned))
		for _, option := range question.Options {
			if seen[option.Value] {
				ordered = append(ordered, option.Value)
			}
		}
		if len(ordered) != len(cleaned) {
			return nil, Fail(FailurePermanent, CodeWorkRejected, "答案选项不在当前试卷中")
		}
		for _, value := range ordered {
			if len(value) != 1 || !(value[0] >= 'A' && value[0] <= 'Z' || value[0] >= 'a' && value[0] <= 'z') {
				return nil, Fail(FailurePermanent, CodeWorkRejected, "多选选项提交值格式未确认")
			}
		}
		return ordered, nil
	case "completion":
		if len(cleaned) != question.Blanks {
			return nil, Fail(FailurePermanent, CodeWorkRejected, "填空答案数量与当前试卷不一致")
		}
		return cleaned, nil
	default:
		return nil, Fail(FailurePermanent, CodeWorkRejected, "答案题型不在支持范围")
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

// ClassifyWorkSubmissionResponse 离线解析测验提交接口的 JSON/HTML 响应。
func ClassifyWorkSubmissionResponse(payload []byte) (WorkSubmission, error) {
	var result map[string]any
	if json.Unmarshal(payload, &result) != nil {
		if failure := ClassifyWorkMessage(htmlx.NodeText(htmlx.Parse(payload))); failure != nil {
			return WorkSubmission{}, failure
		}
		return WorkSubmission{}, Fail(FailureSubmissionUnknown, CodeWorkSubmissionUnknown, "测验提交响应结构未知，请独立核验")
	}
	status, ok := result["status"].(bool)
	if !ok {
		return WorkSubmission{}, Fail(FailureSubmissionUnknown, CodeWorkSubmissionUnknown, "测验提交响应缺少状态，请独立核验")
	}
	message := FirstText(result["msg"], result["message"], result["msg2"], result["error"])
	if failure := ClassifyWorkFields(result); failure != nil {
		return WorkSubmission{}, failure
	}
	if failure := ClassifyWorkCode(result["code"], result["status"]); failure != nil {
		return WorkSubmission{}, failure
	}
	if status {
		return WorkSubmission{Accepted: true}, nil
	}
	if workAlreadySubmittedMessage(message) {
		return WorkSubmission{AlreadySubmitted: true}, nil
	}
	if failure := ClassifyWorkMessage(message); failure != nil {
		return WorkSubmission{}, failure
	}
	return WorkSubmission{}, Fail(FailurePermanent, CodeWorkRejected, "平台拒绝本次测验提交")
}

func classifyWorkPageMessage(visible string, payload []byte) (bool, *Error) {
	var document map[string]any
	if json.Unmarshal(payload, &document) == nil {
		message := FirstText(document["msg"], document["message"], document["msg2"], document["error"])
		if workAlreadySubmittedMessage(message) {
			return true, nil
		}
		if failure := ClassifyWorkMessage(message); failure != nil {
			return false, failure
		}
		if failure := ClassifyWorkFields(document); failure != nil {
			return false, failure
		}
		if failure := ClassifyWorkCode(document["code"], document["status"]); failure != nil {
			return false, failure
		}
		if status, ok := document["status"].(bool); ok && !status {
			return false, Fail(FailurePermanent, CodeWorkRejected, "平台拒绝加载测验页面")
		}
	}
	if failure := ClassifyWorkMessage(visible); failure != nil {
		return false, failure
	}
	return false, nil
}

// ClassifyWorkFields 检查 JSON 响应中的验证码/人机校验布尔标记。
func ClassifyWorkFields(document map[string]any) *Error {
	for _, key := range []string{"captcha", "needCaptcha", "needVerify", "verification_required"} {
		if required, ok := document[key].(bool); ok && required {
			return Fail(FailureVerificationNeeded, CodeVerificationRequired, "平台要求验证，已停止测验操作")
		}
	}
	return nil
}

// ClassifyWorkCode 检查 JSON 响应中嵌套的 HTTP 状态码字段。
func ClassifyWorkCode(values ...any) *Error {
	for _, value := range values {
		switch typed := value.(type) {
		case float64:
			switch int(typed) {
			case http.StatusUnauthorized:
				return Fail(FailureIdentityInvalid, CodeUpstreamUnauthorized, "平台身份已失效，需要重新验证")
			case http.StatusForbidden:
				return Fail(FailureForbidden, CodeUpstreamForbidden, "平台拒绝访问测验")
			case http.StatusTooManyRequests:
				return FailWithRetry(FailureRateLimited, CodeUpstreamRateLimited, "平台限流，已停止测验操作", 30*time.Second)
			}
		case string:
			if code, err := strconv.Atoi(typed); err == nil {
				return ClassifyWorkCode(float64(code))
			}
		}
	}
	return nil
}

// ClassifyWorkMessage 将平台返回的中文/英文错误提示映射为结构化错误分类。
func ClassifyWorkMessage(message string) *Error {
	message = strings.ToLower(htmlx.CleanText(message))
	if message == "" {
		return nil
	}
	switch {
	case workClosedMessage(message):
		return Fail(FailurePlatformClosed, CodeWorkClosed, "测验已截止或当前不可作答")
	case strings.Contains(message, "验证码") || strings.Contains(message, "安全验证") ||
		strings.Contains(message, "请完成验证") || strings.Contains(message, "captcha") ||
		strings.Contains(message, "请完成人脸识别") || strings.Contains(message, "人脸识别验证"):
		return Fail(FailureVerificationNeeded, CodeVerificationRequired, "平台要求验证，已停止测验操作")
	case strings.Contains(message, "频繁") || strings.Contains(message, "too many requests") ||
		strings.Contains(message, "rate limit"):
		return FailWithRetry(FailureRateLimited, CodeUpstreamRateLimited, "平台限流，已停止测验操作", 30*time.Second)
	case strings.Contains(message, "请重新登录") || strings.Contains(message, "登录已失效") ||
		strings.Contains(message, "登录失效") || strings.Contains(message, "请登录") ||
		strings.Contains(message, "未登录") || strings.Contains(message, "fanyalogin") ||
		strings.Contains(message, "passport2.chaoxing.com/login") || strings.Contains(message, "账号异常") ||
		strings.Contains(message, "账号已被冻结"):
		return Fail(FailureIdentityInvalid, CodeSessionExpired, "平台身份已失效，需要重新验证")
	case strings.Contains(message, "无效的权限") || strings.Contains(message, "无权限") ||
		strings.Contains(message, "没有权限") || strings.Contains(message, "禁止访问") ||
		strings.Contains(message, "已被老师删除") || strings.Contains(message, "作业不存在") ||
		strings.Contains(message, "章节未开放") || strings.Contains(message, "该章节未开放") ||
		strings.Contains(message, "风控"):
		return Fail(FailureForbidden, CodeUpstreamForbidden, "平台拒绝访问该测验")
	case strings.Contains(message, "教师未创建完成") || strings.Contains(message, "作业未创建完成") ||
		strings.Contains(message, "未创建完成"):
		return Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验尚未创建完成")
	}
	return nil
}

func workAlreadySubmittedMessage(message string) bool {
	message = strings.ToLower(htmlx.CleanText(message))
	return strings.Contains(message, "已提交") || strings.Contains(message, "已作答") ||
		strings.Contains(message, "重复提交") || strings.Contains(message, "无需重复") ||
		strings.Contains(message, "已经完成")
}

var (
	workScorePattern           = regexp.MustCompile(`本次成绩[^0-9]{0,10}[0-9]`)
	workItemScorePattern       = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)?\s*分`)
	workStandaloneScorePattern = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?分`)
	workPureNumberPattern      = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?$`)
	workReviewedScorePattern   = regexp.MustCompile(`已批阅[^0-9]{0,10}[0-9]`)
	workAnswerLeadPattern      = regexp.MustCompile(`^[A-Za-z0-9对错√×]`)
)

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
