package chaoxing

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

// SubjectProbeRequest 配置一次可信会话主体核验，支持内置学习通资料页探针（profile）与通用 JSON 探针（json）。
type SubjectProbeRequest struct {
	// Mode 可选 "profile"（默认）或 "json"。
	Mode string `json:"mode,omitempty"`
	// Namespace 标注主体所属命名空间；默认在 profile 模式下为 "chaoxing-uid-v1"。
	Namespace string `json:"namespace,omitempty"`
	// ExpectedNamespace 若非空，则强制要求核验结果命名空间与其完全一致。
	ExpectedNamespace string `json:"expected_namespace,omitempty"`
	// EvidenceRef 可选审计证据引用；当 RequireEvidenceGate 为 true 时必须非空。
	EvidenceRef         string `json:"evidence_ref,omitempty"`
	RequireEvidenceGate bool   `json:"require_evidence_gate,omitempty"`

	// Profile 模式参数：AccountURL 缺省使用 ClientOptions.Endpoints.AccountProfile。
	AccountURL string `json:"account_url,omitempty"`
	SchoolURL  string `json:"school_url,omitempty"`
	TTLSec     int64  `json:"ttl_sec,omitempty"`

	// JSON 模式参数。
	JSONEndpoint string                  `json:"json_endpoint,omitempty"`
	JSONMethod   string                  `json:"json_method,omitempty"`
	JSONSpec     *protocol.JSONProbeSpec `json:"json_spec,omitempty"`
}

// Login 使用学习通账号与密码执行原生 AES-CBC 登录，产出可序列化的受校验 Session。
func (c *Client) Login(ctx context.Context, credentials Credentials) (LoginResult, error) {
	if !c.capabilities.AllowLogin {
		return LoginResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "学习通登录未启用")
	}
	if strings.TrimSpace(credentials.Account) == "" || strings.TrimSpace(credentials.Password) == "" {
		return LoginResult{}, protocol.Fail(protocol.FailureVerificationNeeded, protocol.CodeVerificationRequired, "请填写学习通账号与密码")
	}
	if strings.TrimSpace(credentials.Verification) != "" {
		return LoginResult{}, protocol.Fail(protocol.FailureVerificationNeeded, protocol.CodeVerificationRequired, "需要账号持有人完成平台验证")
	}
	jar, err := newRecordingJar()
	if err != nil {
		return LoginResult{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInternal, "无法建立会话容器")
	}
	form := protocol.BuildLoginForm(credentials)
	resp, err := c.send(ctx, requestSpec{
		method: http.MethodPost,
		rawURL: c.endpoints.Login,
		headers: map[string][]string{
			"User-Agent":       {c.userAgent},
			"Content-Type":     {"application/x-www-form-urlencoded; charset=UTF-8"},
			"X-Requested-With": {"XMLHttpRequest"},
			"Origin":           {"https://passport2.chaoxing.com"},
			"Referer":          {"https://passport2.chaoxing.com/login?fid=&refer=https%3A%2F%2Fi.chaoxing.com"},
		},
		body:          []byte(form.Encode()),
		jar:           jar,
		redirect:      redirectStandard,
		skipRateLimit: true,
	})
	if err != nil {
		var protoErr *protocol.Error
		if errors.As(err, &protoErr) {
			return LoginResult{}, protoErr
		}
		return LoginResult{}, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamInterrupted, "登录请求未完成")
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return LoginResult{}, protocol.FailWithRetry(protocol.FailureRateLimited, protocol.CodeUpstreamRateLimited, "平台限流，请稍后再试", platformRetryAfter(headerGet(resp.Headers, "Retry-After"), c.now()))
	}
	if resp.StatusCode != http.StatusOK {
		return LoginResult{}, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamUnavailable, "登录接口未成功")
	}
	if err := protocol.ParseLoginResponse(resp.Body); err != nil {
		return LoginResult{}, err
	}
	session := jar.exportSession(c.userAgent, true)
	if len(session.Cookies) == 0 {
		return LoginResult{}, protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeSessionInvalid, "登录后没有取得平台会话")
	}
	return LoginResult{
		Provider: ProviderName,
		Session:  session,
	}, nil
}

// ProbeSubject 通过服务端可信资料页或受控 JSON 端点核验会话稳定主体，不依赖 Cookie 自述 UID。
func (c *Client) ProbeSubject(ctx context.Context, session Session, req SubjectProbeRequest) (SubjectProbeResult, error) {
	scope, err := c.NewSessionScope(session)
	if err != nil {
		return SubjectProbeResult{}, err
	}
	defer scope.Close()
	return c.probeSubjectWithScope(ctx, scope, req)
}

func (c *Client) probeSubjectWithScope(ctx context.Context, scope *SessionScope, req SubjectProbeRequest) (SubjectProbeResult, error) {
	if !c.capabilities.AllowRead && !c.capabilities.AllowLogin {
		return SubjectProbeResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "学习通主体探针未启用")
	}
	if req.RequireEvidenceGate && strings.TrimSpace(req.EvidenceRef) == "" {
		return SubjectProbeResult{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeCapabilityDisabled, "缺少已核实命名空间证据引用，主体核验已拒绝")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "profile"
	}
	var evidence SubjectEvidence
	var err error
	switch mode {
	case "profile":
		evidence, err = c.probeProfile(ctx, scope, req)
	case "json":
		evidence, err = c.probeJSON(ctx, scope, req)
	default:
		return SubjectProbeResult{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "主体探针模式无效")
	}
	if err != nil {
		return SubjectProbeResult{}, err
	}
	if expected := strings.TrimSpace(req.ExpectedNamespace); expected != "" && strings.TrimSpace(evidence.Namespace) != expected {
		return SubjectProbeResult{}, protocol.Fail(protocol.FailureVerificationNeeded, protocol.CodeProbeNamespaceMismatch, "稳定身份命名空间与预期不一致")
	}
	if strings.TrimSpace(evidence.Subject) == "" || len(evidence.Subject) > 256 {
		return SubjectProbeResult{}, protocol.Fail(protocol.FailureVerificationNeeded, protocol.CodeProbeFailed, "可信会话未返回稳定主体")
	}
	if evidence.ExpiresAt.IsZero() || !evidence.ExpiresAt.After(c.now()) {
		return SubjectProbeResult{}, protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeSessionExpired, "平台会话到期时间无效")
	}
	return SubjectProbeResult{
		Evidence:       evidence,
		UpdatedSession: scope.Session(),
	}, nil
}

func (c *Client) probeProfile(ctx context.Context, scope *SessionScope, req SubjectProbeRequest) (SubjectEvidence, error) {
	accountRaw := strings.TrimSpace(req.AccountURL)
	if accountRaw == "" {
		accountRaw = c.endpoints.AccountProfile
	}
	accountURL, err := url.Parse(accountRaw)
	if err != nil || !c.allowedURL(accountURL) || accountURL.Fragment != "" {
		return SubjectEvidence{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "账户资料探针地址不在允许范围")
	}
	var schoolURL *url.URL
	schoolRaw := strings.TrimSpace(req.SchoolURL)
	if schoolRaw == "" {
		schoolRaw = c.endpoints.SchoolOrg
	}
	if schoolRaw != "" {
		schoolURL, err = url.Parse(schoolRaw)
		if err != nil || !c.allowedURL(schoolURL) || schoolURL.Fragment != "" {
			return SubjectEvidence{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "学校查询地址不在允许范围")
		}
	}
	ttlSec := req.TTLSec
	if ttlSec == 0 {
		ttlSec = int64((24 * time.Hour) / time.Second)
	}
	if ttlSec < 3600 || ttlSec > int64((7*24*time.Hour)/time.Second) {
		return SubjectEvidence{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "账户资料探针会话时长必须在 1 小时至 7 天之间")
	}
	namespace := strings.TrimSpace(req.Namespace)
	if namespace == "" {
		namespace = "chaoxing-uid-v1"
	}

	resp, err := c.send(ctx, requestSpec{
		method: http.MethodGet,
		rawURL: accountURL.String(),
		headers: map[string][]string{
			"User-Agent": {scope.userAgent},
			"Accept":     {"text/html"},
		},
		jar:      scope.jar,
		redirect: redirectProfileHTTPSUpgrade,
	})
	if err != nil {
		return SubjectEvidence{}, err
	}
	if err := classifyProbeHTTPStatus(resp); err != nil {
		return SubjectEvidence{}, err
	}
	identity, err := protocol.ParseProfilePage(resp.Body)
	if err != nil {
		return SubjectEvidence{}, err
	}
	school := ""
	if schoolURL != nil {
		for attempt := 0; attempt < 2; attempt++ {
			orgResp, orgErr := c.send(ctx, requestSpec{
				method: http.MethodGet,
				rawURL: schoolURL.String(),
				headers: map[string][]string{
					"User-Agent": {scope.userAgent},
					"Accept":     {"application/json"},
				},
				jar:      scope.jar,
				redirect: redirectProfileHTTPSUpgrade,
			})
			if orgErr != nil {
				continue
			}
			if statusErr := classifyProbeHTTPStatus(orgResp); statusErr != nil {
				if statusErr.Class == FailureTransient {
					continue
				}
				break
			}
			preferredFID := ""
			for _, cookie := range scope.jar.Cookies(schoolURL) {
				if cookie.Name == "fid" {
					preferredFID = cookie.Value
					break
				}
			}
			if name, parseErr := protocol.ParseSchoolOrgJSON(orgResp.Body, preferredFID); parseErr == nil {
				school = name
			}
			break
		}
	}
	return SubjectEvidence{
		Namespace:   namespace,
		Subject:     identity.UID,
		DisplayName: identity.DisplayName,
		School:      school,
		ExpiresAt:   c.now().Add(time.Duration(ttlSec) * time.Second).UTC(),
	}, nil
}

func (c *Client) probeJSON(ctx context.Context, scope *SessionScope, req SubjectProbeRequest) (SubjectEvidence, error) {
	if req.JSONSpec == nil || strings.TrimSpace(req.JSONSpec.SubjectPath) == "" || strings.TrimSpace(req.JSONSpec.ExpiresAtPath) == "" {
		return SubjectEvidence{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "JSON 探针缺少主体与到期路径配置")
	}
	method := strings.ToUpper(strings.TrimSpace(req.JSONMethod))
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodPost {
		return SubjectEvidence{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "JSON 探针仅支持 GET 或 POST")
	}
	endpoint, err := url.Parse(strings.TrimSpace(req.JSONEndpoint))
	if err != nil || !c.allowedURL(endpoint) || endpoint.Fragment != "" {
		return SubjectEvidence{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "JSON 探针地址不在允许范围")
	}
	spec := *req.JSONSpec
	if spec.Namespace == "" {
		spec.Namespace = strings.TrimSpace(req.Namespace)
	}
	if spec.Namespace == "" {
		return SubjectEvidence{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "JSON 探针必须配置命名空间")
	}
	resp, err := c.send(ctx, requestSpec{
		method: method,
		rawURL: endpoint.String(),
		headers: map[string][]string{
			"User-Agent": {scope.userAgent},
			"Accept":     {"application/json"},
		},
		jar:      scope.jar,
		redirect: redirectSameOrigin,
	})
	if err != nil {
		return SubjectEvidence{}, err
	}
	if err := classifyProbeHTTPStatus(resp); err != nil {
		return SubjectEvidence{}, err
	}
	contentType := strings.ToLower(headerGet(resp.Headers, "Content-Type"))
	if !strings.Contains(contentType, "application/json") {
		return SubjectEvidence{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeParseUnrecognized, "可信会话端点未返回 JSON")
	}
	return protocol.ParseJSONProbeResponse(resp.Body, spec, c.now())
}

func classifyProbeHTTPStatus(resp HTTPResponse) *Error {
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeUpstreamUnauthorized, "可信会话查询被平台拒绝")
	case resp.StatusCode == http.StatusTooManyRequests:
		return protocol.Fail(protocol.FailureRateLimited, protocol.CodeUpstreamRateLimited, "可信会话查询被限流")
	case resp.StatusCode != http.StatusOK:
		return protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamUnavailable, "可信会话查询未成功")
	default:
		return nil
	}
}

// LoginAndVerify 在单一会话内连续完成登录与可信主体核验，返回稳定主体与最终会话。
func (c *Client) LoginAndVerify(ctx context.Context, credentials Credentials, probe SubjectProbeRequest) (VerifiedSubject, error) {
	loginRes, err := c.Login(ctx, credentials)
	if err != nil {
		return VerifiedSubject{}, err
	}
	probeRes, err := c.ProbeSubject(ctx, loginRes.Session, probe)
	if err != nil {
		return VerifiedSubject{}, err
	}
	school := strings.TrimSpace(probeRes.Evidence.School)
	if school == "" {
		school = strings.TrimSpace(credentials.School)
	}
	display := strings.TrimSpace(probeRes.Evidence.DisplayName)
	if display == "" {
		display = "学习通用户"
	}
	return VerifiedSubject{
		Provider:    ProviderName,
		Namespace:   probeRes.Evidence.Namespace,
		Subject:     probeRes.Evidence.Subject,
		DisplayName: display,
		School:      school,
		Session:     probeRes.UpdatedSession,
		ExpiresAt:   probeRes.Evidence.ExpiresAt,
	}, nil
}
