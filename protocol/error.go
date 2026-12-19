// Package protocol 提供超星学习通的语言无关数据契约、统一错误模型及纯离线协议原语。
//
// 本包不执行任何网络 I/O，不依赖操作系统 DNS 或根证书环境，可供 Go 核心客户端、
// 跨语言桥接层及需要自管网络栈的外部编程体系直接复用。
package protocol

import (
	"fmt"
	"time"
)

// FailureClass 是跨语言统一的结构化失败分类。
type FailureClass string

const (
	FailureTransient          FailureClass = "transient"
	FailureRateLimited        FailureClass = "rate_limited"
	FailureVerificationNeeded FailureClass = "verification_required"
	FailureIdentityInvalid    FailureClass = "identity_invalid"
	FailureForbidden          FailureClass = "forbidden"
	FailureCapabilityMissing  FailureClass = "capability_missing"
	FailureInvalidTask        FailureClass = "invalid_task"
	FailurePermanent          FailureClass = "permanent"
	FailureAnswerUnavailable  FailureClass = "answer_unavailable"
	FailureSubmissionUnknown  FailureClass = "submission_unknown"
	FailureStopped            FailureClass = "stopped"
	FailureCancelled          FailureClass = "cancelled"
	// FailurePlatformClosed 表示课程、章节或测验在学习通已关闭或当前不可作答。
	FailurePlatformClosed FailureClass = "platform_closed"
)

// 稳定机器错误码常量，供跨语言宿主精确分支与多语言本地化展示。
const (
	CodeCapabilityDisabled     = "policy.capability_disabled"
	CodeInvalidConfig          = "config.invalid"
	CodeInvalidCredentials     = "auth.invalid_credentials"
	CodeTwoFactorRequired      = "auth.two_factor_required"
	CodeVerificationRequired   = "auth.verification_required"
	CodeSessionInvalid         = "session.invalid"
	CodeSessionExpired         = "session.expired"
	CodeProbeFailed            = "auth.probe_failed"
	CodeProbeNamespaceMismatch = "auth.probe_namespace_mismatch"
	CodeUpstreamRateLimited    = "upstream.rate_limited"
	CodeUpstreamForbidden      = "upstream.forbidden"
	CodeUpstreamUnauthorized   = "upstream.unauthorized"
	CodeUpstreamUnavailable    = "upstream.unavailable"
	CodeUpstreamTimeout        = "upstream.timeout"
	CodeUpstreamInterrupted    = "upstream.interrupted"
	CodeUpstreamBlockedURL     = "upstream.blocked_url"
	CodeUpstreamResponseLimit  = "upstream.response_too_large"
	CodeParseUnrecognized      = "protocol.unrecognized_structure"
	CodeInvalidTask            = "task.invalid"
	CodeTaskConflict           = "task.conflict"
	CodeMediaBudgetExceeded    = "media.budget_exceeded"
	CodeMediaUnsupported       = "media.unsupported"
	CodeWorkClosed             = "work.closed"
	CodeWorkFingerprintChanged = "work.fingerprint_mismatch"
	CodeWorkAnswerUnavailable  = "work.answer_unavailable"
	CodeWorkSubmissionUnknown  = "work.submission_unknown"
	CodeWorkRejected           = "work.rejected"
	CodeSecretFontDecodeFailed = "secretfont.decode_failed"
	CodeSecretFontRefMissing   = "secretfont.reference_missing"
	CodeStopped                = "execution.stopped"
	CodeCancelled              = "execution.cancelled"
	CodeBridgeInvalidRequest   = "bridge.invalid_request"
	CodeBridgeUnknownMethod    = "bridge.unknown_method"
	CodeBridgeHandleNotFound   = "bridge.handle_not_found"
	CodeInternal               = "internal.error"
)

// Error 是跨语言与 Go 层统一的协议与执行错误模型。
// 仅包含可安全透出的机器码、分类与摘要，不携带上游原文、Cookie 或敏感地址。
type Error struct {
	Code         string            `json:"code"`
	Class        FailureClass      `json:"class"`
	Retryable    bool              `json:"retryable"`
	RetryAfterMs int64             `json:"retry_after_ms,omitempty"`
	Message      string            `json:"message"`
	Details      map[string]string `json:"details,omitempty"`
}

// ErrInvalidCredentials 表示账号持有人提交的凭据被学习通平台明确拒绝。
// 同时支持 errors.Is(err, ErrInvalidCredentials) 与 errors.As(err, &protoErr)。
var ErrInvalidCredentials = &Error{
	Code:      CodeInvalidCredentials,
	Class:     FailureIdentityInvalid,
	Retryable: false,
	Message:   "chaoxing: 外部凭据无效",
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return string(e.Class)
}

// Is 支持按稳定机器错误码与 errors.Is 匹配（例如 errors.Is(err, ErrInvalidCredentials)）。
func (e *Error) Is(target error) bool {
	if e == nil || target == nil {
		return false
	}
	other, ok := target.(*Error)
	if !ok || other == nil {
		return false
	}
	if e.Code != "" && other.Code != "" {
		return e.Code == other.Code
	}
	return e.Class == other.Class
}

// RetryAfterDuration 以 Go time.Duration 形式返回建议退避时长。
func (e *Error) RetryAfterDuration() time.Duration {
	if e == nil || e.RetryAfterMs <= 0 {
		return 0
	}
	return time.Duration(e.RetryAfterMs) * time.Millisecond
}

// WithDetail 返回附加结构化非敏感诊断字段的错误副本。
func (e *Error) WithDetail(key, value string) *Error {
	if e == nil {
		return nil
	}
	cp := *e
	cp.Details = make(map[string]string, len(e.Details)+1)
	for k, v := range e.Details {
		cp.Details[k] = v
	}
	cp.Details[key] = value
	return &cp
}

// DefaultCodeForClass 为未显式指定机器码的失败分类提供确定性默认码。
func DefaultCodeForClass(class FailureClass) string {
	switch class {
	case FailureTransient:
		return CodeUpstreamUnavailable
	case FailureRateLimited:
		return CodeUpstreamRateLimited
	case FailureVerificationNeeded:
		return CodeVerificationRequired
	case FailureIdentityInvalid:
		return CodeSessionInvalid
	case FailureForbidden:
		return CodeUpstreamForbidden
	case FailureCapabilityMissing:
		return CodeParseUnrecognized
	case FailureInvalidTask:
		return CodeInvalidTask
	case FailurePermanent:
		return CodeWorkRejected
	case FailureAnswerUnavailable:
		return CodeWorkAnswerUnavailable
	case FailureSubmissionUnknown:
		return CodeWorkSubmissionUnknown
	case FailureStopped:
		return CodeStopped
	case FailureCancelled:
		return CodeCancelled
	case FailurePlatformClosed:
		return CodeWorkClosed
	default:
		return CodeInternal
	}
}

// IsRetryableClass 判断失败分类默认是否具备自动重试语义。
func IsRetryableClass(class FailureClass) bool {
	return class == FailureTransient || class == FailureRateLimited
}

// Fail 构造携带稳定机器码与失败分类的结构化错误。
func Fail(class FailureClass, code, message string) *Error {
	if code == "" {
		code = DefaultCodeForClass(class)
	}
	return &Error{
		Code:      code,
		Class:     class,
		Retryable: IsRetryableClass(class),
		Message:   message,
	}
}

// Failf 构造带格式化摘要的结构化错误。
func Failf(class FailureClass, code, format string, args ...any) *Error {
	return Fail(class, code, fmt.Sprintf(format, args...))
}

// FailWithRetry 构造携带显式退避毫秒数的结构化错误（如 429 限流）。
func FailWithRetry(class FailureClass, code, message string, retryAfter time.Duration) *Error {
	err := Fail(class, code, message)
	if retryAfter > 0 {
		err.RetryAfterMs = retryAfter.Milliseconds()
	}
	return err
}
