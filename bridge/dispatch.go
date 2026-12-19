package bridge

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
	"github.com/onprs/ByebyeOCS-Chaoxing/secretfont"
)

// SupportedMethods 返回 Invoke 支持的全部 v1 命令路由名称。
func SupportedMethods() []string {
	return []string{
		"meta.info",
		"engine.capabilities",
		"engine.stats",
		"engine.update_pacing",
		"cache.export",
		"cache.import",
		"auth.login",
		"auth.probe_subject",
		"auth.login_and_verify",
		"session.encode",
		"session.decode",
		"course.list",
		"course.discover",
		"course.cover",
		"task.check",
		"media.prepare",
		"media.step",
		"document.execute",
		"work.read",
		"work.map_answer",
		"work.prepare_submit",
		"work.commit_submit",
		"work.submit",
		"offline.secretfont.status",
		"offline.secretfont.load_ref",
		"offline.secretfont.release_ref",
		"offline.secretfont.decode_html",
		"offline.secretfont.decode_font",
		"offline.secretfont.signatures",
		"offline.encrypt_login",
		"offline.sign_progress",
		"offline.parse.course_list",
		"offline.parse.catalog",
		"offline.parse.card_indexes",
		"offline.parse.cards",
		"offline.parse.work",
		"offline.normalize_cover",
	}
}

// Invoke 执行单次同步或分步命令，始终返回标准 v1 JSON 信封；传入非空 callID 时可由 Cancel 中断。
func (e *Engine) Invoke(callID, method string, paramsJSON []byte) []byte {
	return e.InvokeContext(context.Background(), callID, method, paramsJSON)
}

// InvokeContext 与 Invoke 相同，支持随调用方 parent 上下文取消（如 HTTP 客户端断连）即时中止底层调用。
func (e *Engine) InvokeContext(parent context.Context, callID, method string, paramsJSON []byte) []byte {
	ctx, cleanup, err := e.beginCall(parent, callID)
	if err != nil {
		return MarshalError(err)
	}
	defer cleanup()

	data, err := e.dispatch(ctx, method, paramsJSON)
	if err != nil {
		return MarshalError(err)
	}
	return MarshalOK(data)
}

func decodeParams(raw []byte, target any) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if err := decodeStrictJSON(trimmed, target); err != nil {
		return protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "参数 JSON 格式无效: "+err.Error())
	}
	return nil
}

func decodeHTMLInput(htmlText, htmlBase64 string) ([]byte, error) {
	if htmlBase64 != "" {
		raw, err := base64.StdEncoding.DecodeString(htmlBase64)
		if err != nil {
			return nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "html_base64 解码失败")
		}
		return raw, nil
	}
	return []byte(htmlText), nil
}

func (e *Engine) dispatch(ctx context.Context, method string, paramsJSON []byte) (any, error) {
	switch method {
	case "meta.info":
		return map[string]any{
			"schema_version":    SchemaVersion,
			"provider":          chaoxing.ProviderName,
			"adapter":           chaoxing.AdapterVersion,
			"methods":           SupportedMethods(),
			"job_methods":       SupportedJobMethods(),
			"secretfont_status": secretfont.CurrentStatus(),
		}, nil

	case "engine.capabilities":
		return e.client.Capabilities(), nil

	case "engine.stats":
		return e.client.Stats(), nil

	case "engine.update_pacing":
		var patch chaoxing.PacingConfig
		if err := decodeParams(paramsJSON, &patch); err != nil {
			return nil, err
		}
		if err := e.client.UpdatePacing(patch); err != nil {
			return nil, err
		}
		return e.client.Stats(), nil

	case "cache.export":
		return map[string]any{
			"entries": e.client.ExportResourceCache(),
		}, nil

	case "cache.import":
		var params struct {
			Entries []chaoxing.ResourceCacheEntry `json:"entries"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return map[string]any{
			"imported": e.client.ImportResourceCache(params.Entries),
		}, nil

	case "auth.login":
		var creds chaoxing.Credentials
		if err := decodeParams(paramsJSON, &creds); err != nil {
			return nil, err
		}
		return e.client.Login(ctx, creds)

	case "auth.probe_subject":
		var params struct {
			Session chaoxing.Session             `json:"session"`
			Probe   chaoxing.SubjectProbeRequest `json:"probe"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return e.client.ProbeSubject(ctx, params.Session, params.Probe)

	case "auth.login_and_verify":
		var params struct {
			Credentials chaoxing.Credentials         `json:"credentials"`
			Probe       chaoxing.SubjectProbeRequest `json:"probe"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return e.client.LoginAndVerify(ctx, params.Credentials, params.Probe)

	case "session.encode":
		var params struct {
			Session chaoxing.Session `json:"session"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		raw, err := chaoxing.EncodeSession(params.Session)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"raw_json": string(raw),
			"session":  params.Session,
		}, nil

	case "session.decode":
		var params struct {
			RawJSON   string `json:"raw_json,omitempty"`
			RawBase64 string `json:"raw_base64,omitempty"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		var raw []byte
		if params.RawBase64 != "" {
			decoded, err := base64.StdEncoding.DecodeString(params.RawBase64)
			if err != nil {
				return nil, protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeSessionInvalid, "raw_base64 解码失败")
			}
			raw = decoded
		} else {
			raw = []byte(params.RawJSON)
		}
		return chaoxing.DecodeSession(raw)

	case "course.list":
		var params struct {
			Session chaoxing.Session `json:"session"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return e.client.ListCourses(ctx, params.Session)

	case "course.discover":
		var params struct {
			Session chaoxing.Session              `json:"session"`
			Course  chaoxing.CourseRef            `json:"course"`
			Hint    *chaoxing.CourseStructureHint `json:"hint,omitempty"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		if params.Hint != nil {
			return e.client.DiscoverCourseWithHint(ctx, params.Session, params.Course, *params.Hint)
		}
		return e.client.DiscoverCourse(ctx, params.Session, params.Course)

	case "course.cover":
		var params struct {
			URL string `json:"url"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		img, err := e.client.FetchCourseCover(ctx, params.URL)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"mime_type": img.MIMEType,
			"base64":    base64.StdEncoding.EncodeToString(img.Bytes),
		}, nil

	case "task.check":
		var params struct {
			Session chaoxing.Session `json:"session"`
			Task    chaoxing.TaskRef `json:"task"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return e.client.CheckTask(ctx, params.Session, params.Task)

	case "media.prepare":
		var params struct {
			Session              chaoxing.Session `json:"session"`
			Task                 chaoxing.TaskRef `json:"task"`
			TaskKind             string           `json:"task_kind,omitempty"`
			MediaDurationSeconds float64          `json:"media_duration_seconds,omitempty"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return e.client.PrepareMedia(ctx, params.Session, chaoxing.MediaPrepareRequest{
			Task:                 params.Task,
			TaskKind:             params.TaskKind,
			MediaDurationSeconds: params.MediaDurationSeconds,
		})

	case "media.step":
		var params struct {
			Session     chaoxing.Session   `json:"session"`
			Plan        chaoxing.MediaPlan `json:"plan"`
			PositionSec *int               `json:"position_sec,omitempty"`
			Event       int                `json:"event"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return e.client.StepMedia(ctx, params.Session, chaoxing.MediaStepRequest{
			Plan:        params.Plan,
			PositionSec: params.PositionSec,
			Event:       params.Event,
		})

	case "document.execute":
		var params struct {
			Session chaoxing.Session `json:"session"`
			Task    chaoxing.TaskRef `json:"task"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return e.client.ExecuteDocument(ctx, params.Session, params.Task)

	case "work.read":
		var params struct {
			Session   chaoxing.Session `json:"session"`
			Task      chaoxing.TaskRef `json:"task"`
			SkipMedia bool             `json:"skip_media,omitempty"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return e.client.ReadWork(ctx, params.Session, chaoxing.WorkReadRequest{
			Task:      params.Task,
			SkipMedia: params.SkipMedia,
		})

	case "work.map_answer":
		var params struct {
			Question chaoxing.WorkQuestion `json:"question"`
			Raw      string                `json:"raw"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return chaoxing.MapWorkAnswer(params.Question, params.Raw)

	case "work.prepare_submit":
		var params struct {
			Session     chaoxing.Session      `json:"session"`
			Task        chaoxing.TaskRef      `json:"task"`
			Fingerprint string                `json:"fingerprint"`
			Answers     []chaoxing.WorkAnswer `json:"answers"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return e.client.PrepareWorkSubmission(ctx, params.Session, chaoxing.WorkPrepareSubmitRequest{
			Task:        params.Task,
			Fingerprint: params.Fingerprint,
			Answers:     params.Answers,
		})

	case "work.commit_submit":
		var params struct {
			Session chaoxing.Session            `json:"session"`
			Plan    chaoxing.WorkSubmissionPlan `json:"plan"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return e.client.CommitWorkSubmission(ctx, params.Session, chaoxing.WorkCommitSubmitRequest{
			Plan: params.Plan,
		})

	case "work.submit":
		var params struct {
			Session     chaoxing.Session      `json:"session"`
			Task        chaoxing.TaskRef      `json:"task"`
			Fingerprint string                `json:"fingerprint"`
			Answers     []chaoxing.WorkAnswer `json:"answers"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return e.client.SubmitWork(ctx, params.Session, chaoxing.WorkSubmitRequest{
			Task:        params.Task,
			Fingerprint: params.Fingerprint,
			Answers:     params.Answers,
		})

	case "offline.secretfont.status":
		status := secretfont.CurrentStatus()
		engineRef := e.currentSecretFontRef()
		return map[string]any{
			"embedded":            status.Embedded,
			"default_loaded":      status.DefaultLoaded,
			"default_entry_count": status.DefaultEntryCount,
			"default_byte_size":   status.DefaultByteSize,
			"engine_loaded":       engineRef != nil,
			"engine_entry_count":  engineRef.EntryCount(),
			"engine_byte_size":    engineRef.ByteSize(),
		}, nil

	case "offline.secretfont.load_ref":
		var params struct {
			Path       string `json:"path,omitempty"`
			GzipBase64 string `json:"gzip_base64,omitempty"`
			Scope      string `json:"scope,omitempty"` // "engine"（默认）| "default"
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		var ref *secretfont.Reference
		var err error
		if params.GzipBase64 != "" {
			raw, decErr := base64.StdEncoding.DecodeString(params.GzipBase64)
			if decErr != nil {
				return nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "gzip_base64 解码失败")
			}
			ref, err = secretfont.LoadReference(raw)
		} else if strings.TrimSpace(params.Path) != "" {
			ref, err = secretfont.LoadReferenceFile(strings.TrimSpace(params.Path))
		} else {
			return nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "需要提供 path 或 gzip_base64")
		}
		if err != nil {
			return nil, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeSecretFontRefMissing, "加载字形参考库失败: "+err.Error())
		}
		scope := strings.ToLower(strings.TrimSpace(params.Scope))
		if scope == "default" {
			secretfont.SetDefaultReference(ref)
		} else {
			e.sfMu.Lock()
			e.sfRef = ref
			e.sfMu.Unlock()
			e.client.SetSecretFontReference(ref)
		}
		return map[string]any{
			"entry_count": ref.EntryCount(),
			"byte_size":   ref.ByteSize(),
		}, nil

	case "offline.secretfont.release_ref":
		var params struct {
			Scope string `json:"scope,omitempty"` // "engine" | "default" | "all"（默认）
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		scope := strings.ToLower(strings.TrimSpace(params.Scope))
		if scope == "" || scope == "all" || scope == "engine" {
			e.sfMu.Lock()
			e.sfRef = nil
			e.sfMu.Unlock()
			e.client.ReleaseSecretFontReference()
		}
		if scope == "" || scope == "all" || scope == "default" {
			secretfont.ReleaseDefaultReference()
		}
		return map[string]any{"released": true}, nil

	case "offline.secretfont.decode_html":
		var params struct {
			HTML       string `json:"html,omitempty"`
			HTMLBase64 string `json:"html_base64,omitempty"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		payload, err := decodeHTMLInput(params.HTML, params.HTMLBase64)
		if err != nil {
			return nil, err
		}
		res, err := secretfont.DecodeHTML(payload, e.currentSecretFontRef())
		if err != nil {
			code := protocol.CodeSecretFontDecodeFailed
			if errors.Is(err, secretfont.ErrReferenceMissing) {
				code = protocol.CodeSecretFontRefMissing
			}
			return nil, protocol.Fail(protocol.FailureCapabilityMissing, code, err.Error())
		}
		return res, nil

	case "offline.secretfont.decode_font":
		var params struct {
			FontBase64 string `json:"font_base64"`
			Text       string `json:"text"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		fontBytes, err := base64.StdEncoding.DecodeString(params.FontBase64)
		if err != nil {
			return nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "font_base64 解码失败")
		}
		dec, err := secretfont.NewDecoderFromFont(fontBytes, e.currentSecretFontRef())
		if err != nil {
			code := protocol.CodeSecretFontDecodeFailed
			if errors.Is(err, secretfont.ErrReferenceMissing) {
				code = protocol.CodeSecretFontRefMissing
			}
			return nil, protocol.Fail(protocol.FailureCapabilityMissing, code, err.Error())
		}
		decoded, err := dec.DecodeText(params.Text)
		if err != nil {
			code := protocol.CodeSecretFontDecodeFailed
			if errors.Is(err, secretfont.ErrReferenceMissing) {
				code = protocol.CodeSecretFontRefMissing
			}
			return nil, protocol.Fail(protocol.FailureCapabilityMissing, code, err.Error())
		}
		return map[string]any{
			"text":           decoded,
			"resolved_count": dec.ResolvedCount(),
			"empty_count":    dec.EmptyCount(),
		}, nil

	case "offline.secretfont.signatures":
		var params struct {
			HTML       string `json:"html,omitempty"`
			HTMLBase64 string `json:"html_base64,omitempty"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		payload, err := decodeHTMLInput(params.HTML, params.HTMLBase64)
		if err != nil {
			return nil, err
		}
		sigs, err := secretfont.Signatures(payload)
		if err != nil {
			return nil, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeSecretFontDecodeFailed, err.Error())
		}
		out := make(map[string]string, len(sigs))
		for code, sig := range sigs {
			out[fmt.Sprintf("U+%04X", code)] = sig
		}
		return map[string]any{"signatures": out}, nil

	case "offline.encrypt_login":
		var creds chaoxing.Credentials
		if err := decodeParams(paramsJSON, &creds); err != nil {
			return nil, err
		}
		form := protocol.BuildLoginForm(creds)
		return map[string]any{
			"fid":      form.Get("fid"),
			"uname":    form.Get("uname"),
			"password": form.Get("password"),
			"form":     map[string][]string(form),
		}, nil

	case "offline.sign_progress":
		var params protocol.ProgressSignParams
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		return protocol.SignMediaProgress(params)

	case "offline.parse.course_list":
		var params struct {
			HTML       string `json:"html,omitempty"`
			HTMLBase64 string `json:"html_base64,omitempty"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		payload, err := decodeHTMLInput(params.HTML, params.HTMLBase64)
		if err != nil {
			return nil, err
		}
		courses, err := protocol.ParseCourseList(payload, nil)
		if err != nil {
			return nil, err
		}
		return map[string]any{"courses": courses}, nil

	case "offline.parse.catalog":
		var params struct {
			HTML        string             `json:"html,omitempty"`
			HTMLBase64  string             `json:"html_base64,omitempty"`
			Course      chaoxing.CourseRef `json:"course"`
			MaxChapters int                `json:"max_chapters,omitempty"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		payload, err := decodeHTMLInput(params.HTML, params.HTMLBase64)
		if err != nil {
			return nil, err
		}
		return protocol.ParseCourseCatalog(payload, params.Course, params.MaxChapters)

	case "offline.parse.card_indexes":
		var params struct {
			HTML       string             `json:"html,omitempty"`
			HTMLBase64 string             `json:"html_base64,omitempty"`
			Course     chaoxing.CourseRef `json:"course"`
			ChapterID  string             `json:"chapter_id"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		payload, err := decodeHTMLInput(params.HTML, params.HTMLBase64)
		if err != nil {
			return nil, err
		}
		indexes, err := protocol.ParseChapterCardIndexes(payload, params.Course, params.ChapterID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"indexes": indexes}, nil

	case "offline.parse.cards":
		var params struct {
			HTML       string `json:"html,omitempty"`
			HTMLBase64 string `json:"html_base64,omitempty"`
			CardIndex  int    `json:"card_index,omitempty"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		payload, err := decodeHTMLInput(params.HTML, params.HTMLBase64)
		if err != nil {
			return nil, err
		}
		return protocol.ParseCardPage(payload, params.CardIndex)

	case "offline.parse.work":
		var params struct {
			HTML           string           `json:"html,omitempty"`
			HTMLBase64     string           `json:"html_base64,omitempty"`
			BaseURL        string           `json:"base_url,omitempty"`
			Job            chaoxing.WorkJob `json:"job"`
			Encrypted      bool             `json:"encrypted,omitempty"`
			SkipFormVerify bool             `json:"skip_form_verify,omitempty"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		payload, err := decodeHTMLInput(params.HTML, params.HTMLBase64)
		if err != nil {
			return nil, err
		}
		return protocol.ParseWorkPage(payload, protocol.WorkParseOptions{
			BaseURL:             params.BaseURL,
			Job:                 params.Job,
			Encrypted:           params.Encrypted,
			SkipFormVerify:      params.SkipFormVerify,
			SecretFontReference: e.currentSecretFontRef(),
		})

	case "offline.normalize_cover":
		var params struct {
			ImageBase64 string `json:"image_base64"`
		}
		if err := decodeParams(paramsJSON, &params); err != nil {
			return nil, err
		}
		raw, err := base64.StdEncoding.DecodeString(params.ImageBase64)
		if err != nil {
			return nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "image_base64 解码失败")
		}
		img, err := protocol.NormalizeCourseCover(raw)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"mime_type": img.MIMEType,
			"base64":    base64.StdEncoding.EncodeToString(img.Bytes),
		}, nil

	default:
		return nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeUnknownMethod, "未知的桥接方法: "+method)
	}
}
