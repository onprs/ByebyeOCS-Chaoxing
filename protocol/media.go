package protocol

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	playerFramePattern   = regexp.MustCompile(`(?is)<iframe\b[^>]*\bsrc\s*=\s*["']([^"']+)["']`)
	insertedVideoPattern = regexp.MustCompile(`(?i)\bmodule\s*=\s*["']insertvideo["']`)
	insertedAudioPattern = regexp.MustCompile(`(?i)\bmodule\s*=\s*["']insertaudio["']`)
	mediaRTPattern       = regexp.MustCompile(`(?:^|-)rt_([^&-]+)`)
)

// ValidateProtocolID 校验学习通协议标识符仅由安全字符组成。
func ValidateProtocolID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// ProtocolNumber 将平台 JSON 中的数值或数字字符串解析为有限浮点数。
func ProtocolNumber(value any) (float64, bool) {
	var parsed float64
	switch typed := value.(type) {
	case float64:
		parsed = typed
	case json.Number:
		var err error
		parsed, err = typed.Float64()
		if err != nil {
			return 0, false
		}
	case string:
		var err error
		parsed, err = strconv.ParseFloat(typed, 64)
		if err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return parsed, !math.IsNaN(parsed) && !math.IsInf(parsed, 0)
}

// ProgressSignParams 描述单次音视频进度上报签名所需参数（纯离线）。
type ProgressSignParams struct {
	CourseID            string `json:"course_id"`
	ClassID             string `json:"class_id"`
	UserID              string `json:"user_id"`
	TaskPointID         string `json:"task_point_id"`
	ObjectID            string `json:"object_id"`
	PositionSec         int    `json:"position_sec"`
	DurationSec         int    `json:"duration_sec"`
	Event               int    `json:"event"`
	OtherInfo           string `json:"other_info"`
	RT                  string `json:"rt"`
	MediaType           string `json:"media_type"` // Video / Audio
	TimestampMs         int64  `json:"timestamp_ms"`
	AttDuration         string `json:"att_duration,omitempty"`
	AttDurationEnc      string `json:"att_duration_enc,omitempty"`
	VideoFaceCaptureEnc string `json:"video_face_capture_enc,omitempty"`
	EngineInfo          *bool  `json:"engine_info,omitempty"`
	ReportURL           string `json:"report_url,omitempty"`
}

// ProgressSignResult 是进度签名结果，包含 MD5 签名、标准查询参数与完整上报 URL（当传入 ReportURL 时）。
type ProgressSignResult struct {
	Enc   string              `json:"enc"`
	Query map[string][]string `json:"query"`
	URL   string              `json:"url,omitempty"`
}

// SignMediaProgress 计算音视频进度上报 MD5 签名并构造完整查询参数（纯离线）。
func SignMediaProgress(params ProgressSignParams) (ProgressSignResult, error) {
	if params.DurationSec < 1 {
		return ProgressSignResult{}, Fail(FailureInvalidTask, CodeInvalidTask, "媒体总时长无效")
	}
	if params.PositionSec < 0 || params.PositionSec > params.DurationSec {
		return ProgressSignResult{}, Fail(FailureInvalidTask, CodeInvalidTask, "任务位置超出平台时长")
	}
	for _, value := range []string{params.CourseID, params.ClassID, params.UserID, params.TaskPointID, params.ObjectID} {
		if !ValidateProtocolID(value) {
			return ProgressSignResult{}, Fail(FailureInvalidTask, CodeInvalidTask, "进度签名缺少有效的协议标识")
		}
	}
	mediaType := params.MediaType
	if mediaType == "" {
		mediaType = "Video"
	}
	rt := params.RT
	if rt == "" {
		rt = "0.9"
	}
	clip := "0_" + strconv.Itoa(params.DurationSec)
	signature := fmt.Sprintf("[%s][%s][%s][%s][%d][d_yHJ!$pdA~5][%d][%s]",
		params.ClassID, params.UserID, params.TaskPointID, params.ObjectID,
		params.PositionSec*1000, params.DurationSec*1000, clip)
	digest := md5.Sum([]byte(signature))
	enc := hex.EncodeToString(digest[:])
	values := url.Values{
		"clazzId":             {params.ClassID},
		"userid":              {params.UserID},
		"jobid":               {params.TaskPointID},
		"objectId":            {params.ObjectID},
		"courseId":            {params.CourseID},
		"playingTime":         {strconv.Itoa(params.PositionSec)},
		"duration":            {strconv.Itoa(params.DurationSec)},
		"clipTime":            {clip},
		"otherInfo":           {params.OtherInfo},
		"rt":                  {rt},
		"dtype":               {mediaType},
		"view":                {"pc"},
		"_t":                  {strconv.FormatInt(params.TimestampMs, 10)},
		"attDuration":         {params.AttDuration},
		"attDurationEnc":      {params.AttDurationEnc},
		"videoFaceCaptureEnc": {params.VideoFaceCaptureEnc},
		"enc":                 {enc},
		"isdrag":              {strconv.Itoa(params.Event)},
	}
	if params.EngineInfo != nil {
		values.Set("courseEngineInfo", strconv.FormatBool(*params.EngineInfo))
	}
	fullURL := ""
	if params.ReportURL != "" {
		parsed, err := url.Parse(params.ReportURL)
		if err != nil {
			return ProgressSignResult{}, Fail(FailureCapabilityMissing, CodeUpstreamBlockedURL, "进度上报地址无效")
		}
		parsed.RawQuery = values.Encode()
		fullURL = parsed.String()
	}
	return ProgressSignResult{Enc: enc, Query: values, URL: fullURL}, nil
}

// MediaCardContext 保存从卡片页面提取的音视频任务前置上下文。
type MediaCardContext struct {
	TaskKind            string
	MediaType           string
	UserID              string
	FID                 string
	PlayerURL           string
	StatusURL           string
	ReportBaseURL       string
	OtherInfo           string
	RT                  string
	ReportIntervalSec   int
	SavedPositionSec    float64
	AttDuration         string
	AttDurationEnc      string
	VideoFaceCaptureEnc string
	EngineInfo          *bool
}

// ParseMediaCardContext 从卡片 HTML 提取并核对音视频任务执行所需的全部平台字段（纯离线）。
func ParseMediaCardContext(cardPayload []byte, task TaskRef, expectedKind, cardsURL string, isAllowedURL func(*url.URL) bool) (MediaCardContext, error) {
	target, err := url.Parse(cardsURL)
	if err != nil {
		return MediaCardContext{}, Fail(FailureInvalidTask, CodeInvalidTask, "任务卡片地址无效")
	}
	cards, err := ParseCardsConfig(cardPayload)
	if err != nil {
		return MediaCardContext{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "任务卡片结构未确认")
	}
	defaults := MapValue(cards["defaults"])
	items, ok := cards["attachments"].([]any)
	if !ok {
		return MediaCardContext{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "任务卡片缺少附件列表")
	}
	var matched map[string]any
	matches := 0
	for _, raw := range items {
		item := MapValue(raw)
		if FirstText(item["objectId"], item["objectid"], MapValue(item["property"])["objectid"]) == task.ObjectID &&
			TextValue(item["jobid"]) == task.TaskPointID {
			matched = item
			matches++
		}
	}
	kind := AttachmentKind(matched)
	if matches != 1 || (kind != "video" && kind != "audio") || (expectedKind != "" && kind != expectedKind) {
		return MediaCardContext{}, Fail(FailureInvalidTask, CodeInvalidTask, "任务卡片中没有唯一匹配的音视频任务点")
	}
	mediaType, module := "Video", "video"
	if kind == "audio" {
		mediaType, module = "Audio", "audio"
	}
	for key, expected := range map[string]string{
		"courseid": task.Course.CourseID,
		"clazzId":  task.Course.ClassID,
		"cpi":      task.Course.CPI,
	} {
		if TextValue(defaults[key]) != expected {
			return MediaCardContext{}, Fail(FailureInvalidTask, CodeInvalidTask, "任务卡片课程归属与已领取任务不一致")
		}
	}
	userID := TextValue(defaults["userid"])
	fid := TextValue(defaults["fid"])
	if !ValidateProtocolID(userID) || !ValidateProtocolID(fid) {
		return MediaCardContext{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "任务缺少平台下发的用户或机构上下文")
	}
	playerURL := ""
	for _, frame := range playerFramePattern.FindAllSubmatch(cardPayload, -1) {
		relative, parseErr := url.Parse(html.UnescapeString(string(frame[1])))
		if parseErr != nil {
			continue
		}
		resolved := target.ResolveReference(relative)
		allowed := isAllowedURL == nil || isAllowedURL(resolved)
		if allowed && strings.HasPrefix(resolved.Path, "/ananas/modules/"+module+"/") && strings.HasSuffix(resolved.Path, "/index.html") {
			playerURL = resolved.String()
		}
	}
	if playerURL == "" && (module == "video" && insertedVideoPattern.Match(cardPayload) || module == "audio" && insertedAudioPattern.Match(cardPayload)) {
		playerURL = target.Scheme + "://" + target.Host + "/ananas/modules/" + module + "/index.html"
	}
	if playerURL == "" {
		return MediaCardContext{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "任务卡片未提供可核对的播放器文档")
	}
	interval, intervalKnown := ProtocolNumber(defaults["reportTimeInterval"])
	saved, positionKnown := 0.0, true
	if value, exists := matched["playTime"]; exists && value != nil {
		saved, positionKnown = ProtocolNumber(value)
		saved /= 1000
	}
	if !intervalKnown || !positionKnown || interval < 30 || interval > 300 || saved < 0 {
		return MediaCardContext{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "平台时长、保存位置或请求间隔超出已支持范围")
	}
	reportBase, err := url.Parse(TextValue(defaults["reportUrl"]))
	allowedReport := err == nil && (isAllowedURL == nil || isAllowedURL(reportBase))
	if !allowedReport || reportBase.RawQuery != "" || reportBase.Fragment != "" ||
		!(strings.HasPrefix(reportBase.Path, "/multimedia/log/a/") || strings.HasPrefix(reportBase.Path, "/mooc-ans/multimedia/log/a/")) ||
		!strings.HasSuffix(strings.TrimRight(reportBase.Path, "/"), "/"+task.Course.CPI) {
		return MediaCardContext{}, Fail(FailureCapabilityMissing, CodeUpstreamBlockedURL, "平台任务请求入口未通过校验")
	}
	other := TextValue(matched["otherInfo"])
	if strings.Contains(other, "&") {
		parts, queryErr := url.ParseQuery("otherInfo=" + other)
		if queryErr != nil || len(parts) != 2 || len(parts["otherInfo"]) != 1 || len(parts["courseId"]) != 1 || parts.Get("courseId") != task.Course.CourseID {
			return MediaCardContext{}, Fail(FailureInvalidTask, CodeInvalidTask, "任务内嵌课程上下文不一致或含未知参数")
		}
		other = parts.Get("otherInfo")
	}
	match := mediaRTPattern.FindStringSubmatch(other)
	if len(match) != 2 {
		return MediaCardContext{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "平台未提供已确认的执行比例编码")
	}
	rt := ""
	switch match[1] {
	case "d":
		rt = "0.9"
	case "1", "0.9":
		rt = match[1]
	default:
		return MediaCardContext{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "平台执行比例编码尚未支持")
	}
	var enginePtr *bool
	if rawEngine, exists := defaults["courseEngineInfo"]; exists {
		engine, ok := rawEngine.(bool)
		if !ok {
			return MediaCardContext{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "课程引擎上下文结构未确认")
		}
		enginePtr = &engine
	}
	status := &url.URL{Scheme: target.Scheme, Host: target.Host, Path: "/ananas/status/" + task.ObjectID}
	status.RawQuery = url.Values{"k": {fid}, "flag": {"normal"}}.Encode()
	return MediaCardContext{
		TaskKind:            kind,
		MediaType:           mediaType,
		UserID:              userID,
		FID:                 fid,
		PlayerURL:           playerURL,
		StatusURL:           status.String(),
		ReportBaseURL:       reportBase.String(),
		OtherInfo:           other,
		RT:                  rt,
		ReportIntervalSec:   int(interval),
		SavedPositionSec:    saved,
		AttDuration:         TextValue(matched["attDuration"]),
		AttDurationEnc:      TextValue(matched["attDurationEnc"]),
		VideoFaceCaptureEnc: TextValue(matched["videoFaceCaptureEnc"]),
		EngineInfo:          enginePtr,
	}, nil
}

// MediaStatusMeta 表示解析 /ananas/status 元数据后得到的时长与上报令牌。
type MediaStatusMeta struct {
	DurationSec        int    `json:"duration_sec"`
	InitialPositionSec int    `json:"initial_position_sec"`
	DToken             string `json:"dtoken"`
	ReportURL          string `json:"report_url"`
}

// ParseMediaStatus 校验并解析平台视频/音频状态元数据 JSON（纯离线）。
func ParseMediaStatus(statusPayload []byte, cardCtx MediaCardContext, expectedDurationSec, maxDurationSec float64) (MediaStatusMeta, error) {
	var metadata map[string]any
	if json.Unmarshal(statusPayload, &metadata) != nil || TextValue(metadata["status"]) != "success" {
		return MediaStatusMeta{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "平台视频元数据不可用")
	}
	duration, durationKnown := ProtocolNumber(metadata["duration"])
	if !durationKnown || duration < 1 || duration != math.Floor(duration) ||
		(maxDurationSec > 0 && duration > maxDurationSec) || cardCtx.SavedPositionSec > duration {
		return MediaStatusMeta{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "平台时长、保存位置或请求间隔超出已支持范围")
	}
	if expectedDurationSec > 0 && math.Abs(expectedDurationSec-duration) > 2 {
		return MediaStatusMeta{}, Fail(FailureInvalidTask, CodeInvalidTask, "视频元数据时长与课程快照不一致，需要重新同步")
	}
	dtoken := TextValue(metadata["dtoken"])
	if !ValidateProtocolID(dtoken) {
		return MediaStatusMeta{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "平台未提供有效的任务请求令牌")
	}
	base, err := url.Parse(cardCtx.ReportBaseURL)
	if err != nil {
		return MediaStatusMeta{}, Fail(FailureCapabilityMissing, CodeUpstreamBlockedURL, "平台任务请求入口未通过校验")
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/" + dtoken
	return MediaStatusMeta{
		DurationSec:        int(duration),
		InitialPositionSec: int(math.Floor(cardCtx.SavedPositionSec)),
		DToken:             dtoken,
		ReportURL:          base.String(),
	}, nil
}

// ParseProgressReportResponse 校验并解析进度上报接口返回的 JSON，返回 isPassed 标志（纯离线）。
func ParseProgressReportResponse(body []byte) (bool, error) {
	var payload map[string]any
	if json.Unmarshal(body, &payload) != nil {
		return false, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "任务请求响应结构未确认")
	}
	for _, key := range []string{"success", "status"} {
		if value, ok := payload[key].(bool); ok && !value {
			return false, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "平台拒绝本次任务请求")
		}
	}
	passed, ok := payload["isPassed"].(bool)
	if !ok {
		return false, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "任务请求响应缺少完成状态")
	}
	return passed, nil
}

// DocumentCardContext 保存文档/阅读任务卡片解析出的上报地址上下文。
type DocumentCardContext struct {
	DocType string
	JToken  string
	JobPath string
}

// ParseDocumentCardContext 从卡片 HTML 中提取并校验文档/阅读任务点上下文（纯离线）。
func ParseDocumentCardContext(cardPayload []byte, task TaskRef) (DocumentCardContext, error) {
	config, err := ParseCardsConfig(cardPayload)
	if err != nil {
		return DocumentCardContext{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "文档任务卡片无法读取")
	}
	defaults := MapValue(config["defaults"])
	for key, expected := range map[string]string{
		"courseid":    task.Course.CourseID,
		"clazzId":     task.Course.ClassID,
		"cpi":         task.Course.CPI,
		"knowledgeid": task.ChapterID,
	} {
		if actual := TextValue(defaults[key]); actual != "" && actual != expected {
			return DocumentCardContext{}, Fail(FailureInvalidTask, CodeInvalidTask, "文档任务归属与已领取任务不一致")
		}
	}
	attachments, ok := config["attachments"].([]any)
	if !ok {
		return DocumentCardContext{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "文档任务卡片缺少附件列表")
	}
	var matched map[string]any
	for _, raw := range attachments {
		item := MapValue(raw)
		if TextValue(item["jobid"]) != task.TaskPointID || AttachmentObjectID(item, AttachmentKind(item), TextValue(item["jobid"])) != task.ObjectID {
			continue
		}
		if matched != nil || AttachmentKind(item) != "document" {
			return DocumentCardContext{}, Fail(FailureInvalidTask, CodeInvalidTask, "文档任务点不唯一或类型不符")
		}
		matched = item
	}
	if matched == nil {
		return DocumentCardContext{}, Fail(FailureInvalidTask, CodeInvalidTask, "未找到对应文档任务点")
	}
	property := MapValue(matched["property"])
	jtoken := FirstText(matched["jtoken"], property["jtoken"])
	if !safeWorkToken(jtoken) {
		return DocumentCardContext{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "文档任务缺少有效请求令牌")
	}
	if info := FirstText(matched["otherInfo"], matched["otherinfo"]); info != "" {
		if start := strings.Index(info, "nodeId_"); start >= 0 {
			node := strings.SplitN(info[start+len("nodeId_"):], "-", 2)[0]
			if node != task.ChapterID {
				return DocumentCardContext{}, Fail(FailureInvalidTask, CodeInvalidTask, "文档任务章节上下文不一致")
			}
		}
	}
	docType := strings.ToLower(TextValue(matched["type"]))
	jobPath := ""
	switch docType {
	case "read":
		jobPath = "/ananas/job/readv2"
	case "document", "ppt", "pdf", "pptx":
		jobPath = "/ananas/job/document"
	default:
		return DocumentCardContext{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "当前文档任务协议尚未支持")
	}
	return DocumentCardContext{DocType: docType, JToken: jtoken, JobPath: jobPath}, nil
}

// BuildDocumentJobURL 构造文档/阅读任务点上报 URL（纯离线）。
func BuildDocumentJobURL(cardsURL string, docCtx DocumentCardContext, task TaskRef, nowMs int64) (string, error) {
	target, err := url.Parse(cardsURL)
	if err != nil {
		return "", Fail(FailureInvalidTask, CodeInvalidTask, "文档任务卡片地址无效")
	}
	target.RawQuery = ""
	target.Path = docCtx.JobPath
	query := url.Values{
		"jobid":       {task.TaskPointID},
		"knowledgeid": {task.ChapterID},
		"courseid":    {task.Course.CourseID},
		"clazzid":     {task.Course.ClassID},
		"jtoken":      {docCtx.JToken},
	}
	if docCtx.JobPath == "/ananas/job/document" {
		query.Set("_dc", strconv.FormatInt(nowMs, 10))
	}
	target.RawQuery = query.Encode()
	return target.String(), nil
}

// ParseDocumentJobResponse 解析文档/阅读任务点响应 JSON（纯离线）。
func ParseDocumentJobResponse(payload []byte, now time.Time) (accepted bool, completion *TaskCheck, err error) {
	var response map[string]any
	if json.Unmarshal(payload, &response) != nil {
		return false, nil, nil
	}
	for _, key := range []string{"status", "success", "result"} {
		if value, ok := response[key].(bool); ok {
			if !value {
				return false, nil, Fail(FailureInvalidTask, CodeInvalidTask, "平台未接受本次文档请求")
			}
			accepted = true
		}
	}
	message := FirstText(response["msg"], response["message"])
	completed := false
	for _, marker := range []string{"考核点已经完成", "考核点已完成", "任务点已完成", "阅读已完成"} {
		if strings.Contains(message, marker) {
			completed = true
		}
	}
	if strings.Contains(message, "未完成") || strings.Contains(message, "无法完成") {
		completed = false
	}
	if accepted && completed {
		return true, &TaskCheck{
			Status:    CheckConfirmed,
			Passed:    true,
			CheckedAt: now.UTC(),
			Source:    "chaoxing.document",
			Note:      message,
		}, nil
	}
	return accepted, nil, nil
}
