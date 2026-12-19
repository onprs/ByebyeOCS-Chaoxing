package chaoxing

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
	"github.com/onprs/ByebyeOCS-Chaoxing/secretfont"
)

// ProviderName 是本适配器对应的固定外部平台标识。
const ProviderName = protocol.ProviderName

// AdapterVersion 描述当前协议解析与目录发现版本。
const AdapterVersion = protocol.AdapterVersion

// DefaultUserAgent 是默认上游请求客户端标识。
const DefaultUserAgent = protocol.DefaultUserAgent

// 平台任务点只读核验状态；只有 CheckConfirmed 代表平台明确确认完成。
const (
	CheckConfirmed   = protocol.CheckConfirmed
	CheckUnconfirmed = protocol.CheckUnconfirmed
	CheckUnknown     = protocol.CheckUnknown
)

// FailureClass 是跨语言统一的失败分类。
type FailureClass = protocol.FailureClass

const (
	FailureTransient          = protocol.FailureTransient
	FailureRateLimited        = protocol.FailureRateLimited
	FailureVerificationNeeded = protocol.FailureVerificationNeeded
	FailureIdentityInvalid    = protocol.FailureIdentityInvalid
	FailureForbidden          = protocol.FailureForbidden
	FailureCapabilityMissing  = protocol.FailureCapabilityMissing
	FailureInvalidTask        = protocol.FailureInvalidTask
	FailurePermanent          = protocol.FailurePermanent
	FailureAnswerUnavailable  = protocol.FailureAnswerUnavailable
	FailureSubmissionUnknown  = protocol.FailureSubmissionUnknown
	FailureStopped            = protocol.FailureStopped
	FailureCancelled          = protocol.FailureCancelled
	FailurePlatformClosed     = protocol.FailurePlatformClosed
)

// ErrInvalidCredentials 表示账号持有人提交的凭据被学习通平台明确拒绝。
var ErrInvalidCredentials = protocol.ErrInvalidCredentials

// Error 是统一的结构化协议与执行错误类型，携带稳定机器码与失败分类。
type Error = protocol.Error

// Fail 构造携带稳定机器码的结构化错误。
func Fail(class FailureClass, code, message string) *Error {
	return protocol.Fail(class, code, message)
}

// 常用公开协议类型导出，便于 Go 调用方仅导入根包即可使用完整能力。
type (
	Cookie                = protocol.Cookie
	Session               = protocol.Session
	Credentials           = protocol.Credentials
	LoginResult           = protocol.LoginResult
	SubjectEvidence       = protocol.SubjectEvidence
	SubjectProbeResult    = protocol.SubjectProbeResult
	VerifiedSubject       = protocol.VerifiedSubject
	Course                = protocol.Course
	CourseListResult      = protocol.CourseListResult
	CourseCoverImage      = protocol.CourseCoverImage
	CourseRef             = protocol.CourseRef
	Attachment            = protocol.Attachment
	Chapter               = protocol.Chapter
	CourseCatalog         = protocol.CourseCatalog
	CourseSnapshot        = protocol.CourseSnapshot
	CourseStructureHint   = protocol.CourseStructureHint
	TaskRef               = protocol.TaskRef
	TaskCheck             = protocol.TaskCheck
	TaskCheckResult       = protocol.TaskCheckResult
	Observation           = protocol.Observation
	MediaEvidence         = protocol.MediaEvidence
	MediaPlan             = protocol.MediaPlan
	MediaStepRequest      = protocol.MediaStepRequest
	MediaStepResult       = protocol.MediaStepResult
	DocumentExecuteResult = protocol.DocumentExecuteResult
	ExecutionResult       = protocol.ExecutionResult
	MediaEvent            = protocol.MediaEvent
	WorkOption            = protocol.WorkOption
	WorkImage             = protocol.WorkImage
	WorkAudio             = protocol.WorkAudio
	WorkQuestion          = protocol.WorkQuestion
	WorkSheet             = protocol.WorkSheet
	WorkAnswer            = protocol.WorkAnswer
	WorkSubmission        = protocol.WorkSubmission
	WorkSubmissionPlan    = protocol.WorkSubmissionPlan
	WorkReadResult        = protocol.WorkReadResult
	WorkSubmitResult      = protocol.WorkSubmitResult
	WorkJob               = protocol.WorkJob
	CapabilitiesConfig    = protocol.CapabilitiesConfig
	ClientCapabilities    = protocol.ClientCapabilities
	NetworkOptions        = protocol.NetworkOptions
	PacingConfig          = protocol.PacingConfig
	ExecutionConfig       = protocol.ExecutionConfig
	Endpoints             = protocol.Endpoints
	ClientStats           = protocol.ClientStats
	HTTPRequest           = protocol.HTTPRequest
	HTTPResponse          = protocol.HTTPResponse
	HTTPTransport         = protocol.HTTPTransport
	RuntimePacing         = protocol.RuntimePacing
	CourseResourceCache   = protocol.CourseResourceCache
	ResourceCacheEntry    = protocol.ResourceCacheEntry
	ResourceCacheStats    = protocol.ResourceCacheStats
	JSONProbeSpec         = protocol.JSONProbeSpec
	SecretFontDecodeAudit = secretfont.DecodeAudit
)

// DefaultEndpoints 返回学习通默认固定 HTTPS 上游入口地址。
func DefaultEndpoints() Endpoints {
	return protocol.DefaultEndpoints()
}

// EncodeSession 校验并将平台会话编码为标准 JSON 字节流。
func EncodeSession(session Session) ([]byte, error) {
	return protocol.EncodeSession(session)
}

// DecodeSession 解析并严格校验序列化的平台会话字节流。
func DecodeSession(raw []byte) (Session, error) {
	return protocol.DecodeSession(raw)
}

// MapWorkAnswer 只接受无歧义的选项标签、完整选项文本或对应题型的标准答案。
func MapWorkAnswer(question WorkQuestion, raw string) (WorkAnswer, error) {
	return protocol.MapWorkAnswer(question, raw)
}

// SecretFontSignatures 提取页面内嵌字体每个码点的几何轮廓签名，供维护工具使用。
func SecretFontSignatures(payload []byte) (map[rune]string, error) {
	return secretfont.Signatures(payload)
}

// AuditSecretFontDecoding 对离线页面执行真实密文字体解码路径并返回脱敏统计。
func AuditSecretFontDecoding(payload []byte, useLegacy bool) (SecretFontDecodeAudit, error) {
	return secretfont.AuditDecoding(payload, useLegacy)
}

// BuildSecretFeatureTable 用给定字体与码点列表生成 FRB2 特征表，供维护工具离线构建。
func BuildSecretFeatureTable(fontBytes []byte, codepoints []rune) ([]byte, error) {
	return secretfont.BuildFeatureTable(fontBytes, codepoints)
}

// BuildSecretFontReference 从原版 TTF/OTF 字体生成可复现的 SFR2 gzip 轮廓参考库。
func BuildSecretFontReference(fontBytes []byte) ([]byte, error) {
	return secretfont.BuildReference(fontBytes)
}

// ClientOptions 配置统一学习通客户端；全部可序列化配置项扁平导出，Go 专属扩展项通过 json:"-" 标记隔离。
type ClientOptions struct {
	Capabilities CapabilitiesConfig `json:"capabilities"`
	Network      NetworkOptions     `json:"network,omitempty"`
	Pacing       PacingConfig       `json:"pacing,omitempty"`
	Execution    ExecutionConfig    `json:"execution,omitempty"`
	Endpoints    Endpoints          `json:"endpoints,omitempty"`
	UserAgent    string             `json:"user_agent,omitempty"`
	// SecretFontReferencePath 可选外置 SFR2 参考库文件路径（移动端 -tags secretfont_external 推荐）。
	SecretFontReferencePath string `json:"secret_font_reference_path,omitempty"`

	// 以下为 Go 进程内可选扩展注入项，跨语言桥接层通过 bridge.HostHooks 挂载。
	Transport           HTTPTransport                              `json:"-"`
	ResourceCache       CourseResourceCache                        `json:"-"`
	PacingProvider      RuntimePacing                              `json:"-"`
	SecretFontReference *secretfont.Reference                      `json:"-"`
	Now                 func() time.Time                           `json:"-"`
	Wait                func(context.Context, time.Duration) error `json:"-"`
}

// Client 是统一的学习通协议客户端，共享传输层、自适应限流器、卡片目录缓存与密文字体参考库。
type Client struct {
	capabilities CapabilitiesConfig
	network      NetworkOptions
	endpoints    Endpoints
	execution    ExecutionConfig
	userAgent    string

	transport        HTTPTransport
	audioTransport   HTTPTransport
	ownedTransport   *netHTTPTransport
	ownedAudioClient *netHTTPTransport

	limiter *hostRateLimiter

	pacingMu       sync.RWMutex
	pacing         PacingConfig
	pacingProvider RuntimePacing

	resourceCache resourceCache
	discoverSlots chan struct{}
	coverSlots    chan struct{}
	execSlots     chan struct{}

	sfMu  sync.RWMutex
	sfRef *secretfont.Reference

	now  func() time.Time
	wait func(context.Context, time.Duration) error
}

// NewClient 构造受控的统一学习通协议客户端。
func NewClient(options ClientOptions) (*Client, error) {
	netOpts, err := normalizeNetworkOptions(options.Network)
	if err != nil {
		return nil, err
	}
	pacing, err := normalizePacingConfig(options.Pacing)
	if err != nil {
		return nil, err
	}
	execCfg, err := normalizeExecutionConfig(options.Execution)
	if err != nil {
		return nil, err
	}
	endpoints, err := normalizeEndpoints(options.Endpoints)
	if err != nil {
		return nil, err
	}
	ua := strings.TrimSpace(options.UserAgent)
	if ua == "" {
		ua = protocol.DefaultUserAgent
	}
	if len(ua) > 512 {
		return nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "User-Agent 过长")
	}

	var transport HTTPTransport = options.Transport
	var audioTransport HTTPTransport = options.Transport
	var ownedMain, ownedAudio *netHTTPTransport
	if transport == nil {
		ownedMain, err = newHardenedHTTPTransport(netOpts, false)
		if err != nil {
			return nil, err
		}
		ownedAudio, err = newHardenedHTTPTransport(netOpts, true)
		if err != nil {
			return nil, err
		}
		transport = ownedMain
		audioTransport = ownedAudio
	}

	sfRef := options.SecretFontReference
	if sfRef == nil && strings.TrimSpace(options.SecretFontReferencePath) != "" {
		loaded, loadErr := secretfont.LoadReferenceFile(strings.TrimSpace(options.SecretFontReferencePath))
		if loadErr != nil {
			return nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeSecretFontRefMissing, "无法加载外置字形参考库: "+loadErr.Error())
		}
		sfRef = loaded
	}

	nowFn := options.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	waitFn := options.Wait
	if waitFn == nil {
		waitFn = waitWithContext
	}

	client := &Client{
		capabilities:     options.Capabilities,
		network:          netOpts,
		endpoints:        endpoints,
		execution:        execCfg,
		userAgent:        ua,
		transport:        transport,
		audioTransport:   audioTransport,
		ownedTransport:   ownedMain,
		ownedAudioClient: ownedAudio,
		limiter:          newHostRateLimiter(),
		pacing:           pacing,
		pacingProvider:   options.PacingProvider,
		discoverSlots:    make(chan struct{}, protocol.MaxDiscoverConcurrency),
		coverSlots:       make(chan struct{}, 8),
		execSlots:        make(chan struct{}, execCfg.Concurrency),
		sfRef:            sfRef,
		now:              nowFn,
		wait:             waitFn,
	}
	if options.ResourceCache != nil {
		client.SetResourceCache(options.ResourceCache)
	}
	return client, nil
}

func normalizeNetworkOptions(opts NetworkOptions) (NetworkOptions, error) {
	if len(opts.AllowedHosts) == 0 {
		opts.AllowedHosts = []string{"chaoxing.com"}
	} else {
		copied := make([]string, len(opts.AllowedHosts))
		for i, host := range opts.AllowedHosts {
			host = strings.TrimSpace(strings.ToLower(host))
			if host == "" || strings.ContainsAny(host, "/:@ \t\r\n") {
				return NetworkOptions{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "上游允许域名无效")
			}
			copied[i] = host
		}
		opts.AllowedHosts = copied
	}
	if opts.TimeoutMs <= 0 {
		opts.TimeoutMs = 20_000
	}
	if opts.TimeoutMs > 120_000 {
		return NetworkOptions{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "上游超时过长")
	}
	if opts.MaxResponseBytes <= 0 {
		opts.MaxResponseBytes = 2 << 20
	}
	if opts.MaxResponseBytes > 8<<20 {
		return NetworkOptions{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "上游响应上限过大")
	}
	if len(opts.DNSServers) > 0 {
		normalizedDNS := make([]string, 0, len(opts.DNSServers))
		for _, raw := range opts.DNSServers {
			addr, err := normalizeDNSServerAddr(raw)
			if err != nil {
				return NetworkOptions{}, err
			}
			normalizedDNS = append(normalizedDNS, addr)
		}
		opts.DNSServers = normalizedDNS
	}
	return opts, nil
}

func normalizeDNSServerAddr(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "/ \t\r\n") {
		return "", protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "自定义 DNS 服务器地址无效")
	}
	if ip, err := netip.ParseAddr(trimmed); err == nil {
		return net.JoinHostPort(ip.String(), "53"), nil
	}
	host, port, err := net.SplitHostPort(trimmed)
	if err != nil || strings.TrimSpace(host) == "" {
		return "", protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "自定义 DNS 服务器地址格式无效")
	}
	portNum, portErr := strconv.Atoi(port)
	if portErr != nil || portNum < 1 || portNum > 65535 {
		return "", protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "自定义 DNS 服务器端口无效")
	}
	return net.JoinHostPort(host, port), nil
}

const (
	defaultChapterConcurrency = 12
	defaultRequestIntervalMs  = 40
	defaultRequestBurst       = 4
)

func normalizePacingConfig(cfg PacingConfig) (PacingConfig, error) {
	if cfg.RequestIntervalMs < 0 {
		return PacingConfig{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "上游请求间隔无效")
	}
	if cfg.RequestIntervalMs == 0 {
		cfg.RequestIntervalMs = defaultRequestIntervalMs
	}
	if cfg.RequestIntervalFloorMs < 0 {
		return PacingConfig{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "上游请求间隔下限无效")
	}
	if cfg.RequestBurst < 0 {
		return PacingConfig{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "上游突发配额无效")
	}
	if cfg.RequestBurst == 0 {
		cfg.RequestBurst = defaultRequestBurst
	}
	if cfg.RequestBurst > protocol.MaxDiscoverConcurrency {
		return PacingConfig{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "上游突发配额过大")
	}
	if cfg.MaxChapters < 0 {
		return PacingConfig{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "章节上限无效")
	}
	if cfg.MaxChapters == 0 {
		cfg.MaxChapters = 300
	}
	if cfg.MaxChapters > 1000 {
		return PacingConfig{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "章节上限过大")
	}
	if cfg.ChapterConcurrency < 0 {
		return PacingConfig{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "并发章节上限无效")
	}
	if cfg.ChapterConcurrency == 0 {
		cfg.ChapterConcurrency = defaultChapterConcurrency
	}
	if cfg.ChapterConcurrency > protocol.MaxDiscoverConcurrency {
		return PacingConfig{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "并发章节上限过大")
	}
	return cfg, nil
}

func normalizeExecutionConfig(cfg ExecutionConfig) (ExecutionConfig, error) {
	if cfg.Concurrency == 0 {
		cfg.Concurrency = 4
	}
	if cfg.MaxDurationSec == 0 {
		cfg.MaxDurationSec = int64((6 * time.Hour) / time.Second)
	}
	if cfg.ConfirmGraceSec == 0 {
		cfg.ConfirmGraceSec = int64((10 * time.Minute) / time.Second)
	}
	if cfg.Concurrency < 1 || cfg.Concurrency > 256 ||
		cfg.MaxDurationSec < 60 || cfg.MaxDurationSec > int64((24*time.Hour)/time.Second) ||
		cfg.ConfirmGraceSec < 1 || cfg.ConfirmGraceSec > int64((30*time.Minute)/time.Second) {
		return ExecutionConfig{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "原生请求执行预算无效")
	}
	return cfg, nil
}

func normalizeEndpoints(ep Endpoints) (Endpoints, error) {
	def := protocol.DefaultEndpoints()
	if ep.Login == "" {
		ep.Login = def.Login
	}
	if ep.CourseList == "" {
		ep.CourseList = def.CourseList
	}
	if ep.Catalog == "" {
		ep.Catalog = def.Catalog
	}
	if ep.Cards == "" {
		ep.Cards = def.Cards
		if ep.Study == "" {
			ep.Study = def.Study
		}
	}
	if ep.Work == "" {
		ep.Work = def.Work
	}
	if ep.WorkSubmit == "" {
		ep.WorkSubmit = def.WorkSubmit
	}
	if ep.AccountProfile == "" {
		ep.AccountProfile = def.AccountProfile
	}
	for _, raw := range []string{ep.Login, ep.CourseList, ep.Catalog, ep.Cards, ep.Study, ep.Work, ep.WorkSubmit, ep.AccountProfile, ep.SchoolOrg} {
		if raw == "" {
			continue
		}
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Scheme != "https" || parsed.User != nil {
			return Endpoints{}, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "上游入口必须是 HTTPS 地址")
		}
	}
	return ep, nil
}

func waitWithContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Close 释放内置底层传输连接池。
func (c *Client) Close() {
	if c == nil {
		return
	}
	c.ownedTransport.closeIdle()
	c.ownedAudioClient.closeIdle()
}

// Capabilities 返回当前客户端各能力授权状态与支持的任务分类。
func (c *Client) Capabilities() ClientCapabilities {
	return ClientCapabilities{
		Adapter:               AdapterVersion,
		Provider:              ProviderName,
		AllowLogin:            c.capabilities.AllowLogin,
		AllowRead:             c.capabilities.AllowRead,
		AllowExecute:          c.capabilities.AllowExecute,
		AllowSubmitWork:       c.capabilities.AllowSubmitWork,
		TaskKinds:             []string{"video", "audio", "document"},
		ProducesMediaEvidence: false,
		ReadRequiresSession:   true,
	}
}

// UpdatePacing 声明式动态调整并发度与请求节奏，无需实现 Go 接口，线程安全。
// 零值字段保持原配置不变，负数字段将被拒绝。
func (c *Client) UpdatePacing(patch PacingConfig) error {
	if patch.ChapterConcurrency < 0 || patch.RequestIntervalMs < 0 || patch.RequestIntervalFloorMs < 0 || patch.RequestBurst < 0 || patch.MaxChapters < 0 {
		return protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "节奏配置不允许负值")
	}
	c.pacingMu.Lock()
	defer c.pacingMu.Unlock()
	next := c.pacing
	if patch.ChapterConcurrency > 0 {
		next.ChapterConcurrency = patch.ChapterConcurrency
	}
	if patch.RequestIntervalMs > 0 {
		next.RequestIntervalMs = patch.RequestIntervalMs
	}
	if patch.RequestIntervalFloorMs > 0 {
		next.RequestIntervalFloorMs = patch.RequestIntervalFloorMs
	}
	if patch.RequestBurst > 0 {
		next.RequestBurst = patch.RequestBurst
	}
	if patch.MaxChapters > 0 {
		next.MaxChapters = patch.MaxChapters
	}
	normalized, err := normalizePacingConfig(next)
	if err != nil {
		return err
	}
	c.pacing = normalized
	return nil
}

// Stats 返回脱敏的限流间隔、请求计数与资源缓存运维指标。
func (c *Client) Stats() ClientStats {
	interval, throttles, total := c.limiter.observe(c.requestInterval(), c.requestIntervalFloor())
	return ClientStats{
		CurrentRequestIntervalMs: interval.Milliseconds(),
		RequestThrottles:         throttles,
		RequestCount:             total,
		ResourceCache:            c.ResourceCacheStats(),
	}
}

// SetSecretFontReference 为当前客户端挂载独立字形参考库实例（适合移动端动态加载）。
func (c *Client) SetSecretFontReference(ref *secretfont.Reference) {
	c.sfMu.Lock()
	c.sfRef = ref
	c.sfMu.Unlock()
}

// ReleaseSecretFontReference 释放当前客户端持有的独立字形参考库引用。
func (c *Client) ReleaseSecretFontReference() {
	c.sfMu.Lock()
	c.sfRef = nil
	c.sfMu.Unlock()
}

// SecretFontReference 返回当前客户端持有的独立字形参考库引用（未显式挂载时为 nil）。
func (c *Client) SecretFontReference() *secretfont.Reference {
	return c.secretFontReference()
}

func (c *Client) secretFontReference() *secretfont.Reference {
	c.sfMu.RLock()
	ref := c.sfRef
	c.sfMu.RUnlock()
	return ref
}

func (c *Client) chapterConcurrency() int {
	if c.pacingProvider != nil {
		if value := c.pacingProvider.ChapterConcurrency(); value > 0 {
			return min(value, protocol.MaxDiscoverConcurrency)
		}
	}
	c.pacingMu.RLock()
	val := c.pacing.ChapterConcurrency
	c.pacingMu.RUnlock()
	if val > 0 {
		return val
	}
	return defaultChapterConcurrency
}

func (c *Client) requestBurst() int {
	c.pacingMu.RLock()
	val := c.pacing.RequestBurst
	c.pacingMu.RUnlock()
	if val > 0 {
		return val
	}
	return defaultRequestBurst
}

func (c *Client) maxChapters() int {
	c.pacingMu.RLock()
	val := c.pacing.MaxChapters
	c.pacingMu.RUnlock()
	if val > 0 {
		return val
	}
	return 300
}

func (c *Client) requestInterval() time.Duration {
	if c.pacingProvider != nil {
		if value := c.pacingProvider.RequestInterval(); value > 0 {
			return value
		}
	}
	c.pacingMu.RLock()
	ms := c.pacing.RequestIntervalMs
	c.pacingMu.RUnlock()
	return time.Duration(ms) * time.Millisecond
}

func (c *Client) requestIntervalFloor() time.Duration {
	if c.pacingProvider != nil {
		if value := c.pacingProvider.RequestIntervalFloor(); value > 0 {
			return value
		}
	}
	c.pacingMu.RLock()
	ms := c.pacing.RequestIntervalFloorMs
	c.pacingMu.RUnlock()
	if ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return 0
}

func (c *Client) allowedHost(host string) bool {
	return hostInAllowlist(host, c.network.AllowedHosts)
}

func (c *Client) allowedURL(target *url.URL) bool {
	if target == nil || target.Scheme != "https" || target.User != nil {
		return false
	}
	if !c.allowedHost(target.Hostname()) {
		return false
	}
	if !c.network.AllowPrivateNetworks && target.Port() != "" && target.Port() != "443" {
		return false
	}
	return true
}

func (c *Client) allowedAudioCDNURL(target *url.URL) bool {
	if target == nil || target.Scheme != "https" || target.User != nil {
		return false
	}
	if !protocol.IsTrustedWorkAudioHost(target.Hostname()) {
		return false
	}
	if !c.network.AllowPrivateNetworks && target.Port() != "" && target.Port() != "443" {
		return false
	}
	return true
}

type requestSpec struct {
	method          string
	rawURL          string
	headers         map[string][]string
	body            []byte
	jar             *recordingJar
	redirect        redirectMode
	maxResponseSize int64
	skipRateLimit   bool
	useAudioClient  bool
}

func (c *Client) send(ctx context.Context, spec requestSpec) (HTTPResponse, error) {
	resp, _, err := c.sendTracked(ctx, spec)
	return resp, err
}

func (c *Client) sendTracked(ctx context.Context, spec requestSpec) (HTTPResponse, bool, error) {
	currentURL, err := url.Parse(spec.rawURL)
	if err != nil {
		return HTTPResponse{}, false, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamBlockedURL, "上游地址无效")
	}
	baseURL := *currentURL
	urlPermitted := func(u *url.URL) bool {
		if spec.redirect == redirectTrustedAudio {
			return c.allowedURL(u) || c.allowedAudioCDNURL(u)
		}
		return c.allowedURL(u)
	}
	if !urlPermitted(currentURL) {
		return HTTPResponse{}, false, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamBlockedURL, "上游地址不在允许范围")
	}

	limit := spec.maxResponseSize
	if limit <= 0 {
		limit = c.network.MaxResponseBytes
	}

	method := spec.method
	body := spec.body
	headers := make(map[string][]string, len(spec.headers)+2)
	for k, vals := range spec.headers {
		headers[k] = append([]string(nil), vals...)
	}

	maxHops := 3
	switch spec.redirect {
	case redirectSameOrigin, redirectProfileHTTPSUpgrade:
		maxHops = 2
	case redirectDisallow:
		maxHops = 0
	}

	transmitted := false
	for hop := 0; ; hop++ {
		if !spec.skipRateLimit && (hop == 0 || spec.redirect == redirectProfileHTTPSUpgrade) {
			if waitErr := c.limiter.wait(ctx, currentURL.Hostname(), c.requestInterval(), c.requestIntervalFloor(), c.requestBurst()); waitErr != nil {
				return HTTPResponse{}, transmitted, requestFailure(waitErr, "平台请求等待中断")
			}
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return HTTPResponse{}, transmitted, requestFailure(ctxErr, "请求已取消")
		}

		hopTransport := c.transport
		if c.audioTransport != nil && (spec.useAudioClient || (spec.redirect == redirectTrustedAudio && !c.allowedURL(currentURL))) {
			hopTransport = c.audioTransport
		}

		reqHeaders := make(map[string][]string, len(headers)+1)
		for k, vals := range headers {
			reqHeaders[k] = append([]string(nil), vals...)
		}
		if spec.jar != nil && c.allowedURL(currentURL) {
			if cookieHeader := formatCookieHeader(spec.jar.Cookies(currentURL)); cookieHeader != "" {
				reqHeaders["Cookie"] = []string{cookieHeader}
			}
		}

		transmitted = true
		resp, doErr := hopTransport.Do(ctx, HTTPRequest{
			Method:           method,
			URL:              currentURL.String(),
			Headers:          reqHeaders,
			Body:             body,
			FollowRedirects:  false,
			TimeoutMs:        c.network.TimeoutMs,
			MaxResponseBytes: limit,
		})
		if doErr != nil {
			return HTTPResponse{}, transmitted, requestFailure(doErr, "平台连接暂时中断，等待自动恢复")
		}

		cookieURL := currentURL
		if rawFinal := strings.TrimSpace(resp.FinalURL); rawFinal != "" && rawFinal != currentURL.String() {
			finalURL, parseErr := url.Parse(rawFinal)
			if parseErr != nil || finalURL.User != nil {
				return HTTPResponse{}, transmitted, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamBlockedURL, "底层传输返回无效最终地址")
			}
			if !c.finalURLPermitted(spec.redirect, &baseURL, currentURL, finalURL) {
				return HTTPResponse{}, transmitted, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamBlockedURL, "底层传输最终地址违反重定向安全策略")
			}
			cookieURL = finalURL
		}

		if spec.jar != nil && c.allowedURL(cookieURL) {
			if cookies := parseResponseCookies(resp.Headers); len(cookies) > 0 {
				spec.jar.SetCookies(cookieURL, cookies)
			}
		}

		if !isRedirectStatus(resp.StatusCode) || spec.redirect == redirectDisallow {
			if int64(len(resp.Body)) > limit {
				return HTTPResponse{}, transmitted, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamResponseLimit, "上游响应超出允许体积")
			}
			return resp, transmitted, nil
		}

		if hop >= maxHops {
			return HTTPResponse{}, transmitted, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamUnavailable, "上游重定向次数过多")
		}
		location := strings.TrimSpace(headerGet(resp.Headers, "Location"))
		if location == "" {
			return HTTPResponse{}, transmitted, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamUnavailable, "上游重定向缺少目标地址")
		}
		nextURL, parseErr := currentURL.Parse(location)
		if parseErr != nil || nextURL.User != nil {
			return HTTPResponse{}, transmitted, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamBlockedURL, "上游重定向目标无效")
		}

		switch spec.redirect {
		case redirectProfileHTTPSUpgrade:
			if sameOrigin(nextURL, &baseURL) {
				// 允许同源重定向。
			} else if nextURL.Scheme == "http" && strings.EqualFold(nextURL.Host, baseURL.Host) {
				// 绝不向明文地址发送平台 Cookie；保留路径和查询参数并强制改回 HTTPS。
				nextURL.Scheme = "https"
			} else {
				return HTTPResponse{}, transmitted, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamBlockedURL, "账户资料查询禁止跨域重定向")
			}
		case redirectSameOrigin:
			if !sameOrigin(nextURL, &baseURL) {
				return HTTPResponse{}, transmitted, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamBlockedURL, "可信会话探针禁止跨域重定向")
			}
		case redirectTrustedAudio:
			if !c.allowedURL(nextURL) && !c.allowedAudioCDNURL(nextURL) {
				return HTTPResponse{}, transmitted, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamBlockedURL, "上游音频重定向目标不在允许范围")
			}
		default:
			if !c.allowedURL(nextURL) {
				return HTTPResponse{}, transmitted, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamBlockedURL, "上游重定向目标不在允许范围")
			}
		}

		if resp.StatusCode == http.StatusSeeOther ||
			((resp.StatusCode == http.StatusMovedPermanently || resp.StatusCode == http.StatusFound) && method == http.MethodPost) {
			method = http.MethodGet
			body = nil
			delete(headers, "Content-Type")
			delete(headers, "Content-Length")
		}
		currentURL = nextURL
	}
}

func (c *Client) finalURLPermitted(mode redirectMode, baseURL, currentURL, finalURL *url.URL) bool {
	if finalURL == nil || finalURL.User != nil {
		return false
	}
	switch mode {
	case redirectDisallow:
		return sameURL(currentURL, finalURL)
	case redirectSameOrigin, redirectProfileHTTPSUpgrade:
		return finalURL.Scheme == "https" && sameOrigin(finalURL, baseURL)
	case redirectTrustedAudio:
		return c.allowedURL(finalURL) || c.allowedAudioCDNURL(finalURL)
	default:
		return c.allowedURL(finalURL)
	}
}

func sameURL(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Host, b.Host) &&
		a.EscapedPath() == b.EscapedPath() &&
		a.RawQuery == b.RawQuery
}

func (c *Client) doPlatform(ctx context.Context, scope *SessionScope, method, rawURL string, form url.Values, role string) ([]byte, error) {
	target, err := url.Parse(rawURL)
	if err != nil || !c.allowedURL(target) {
		return nil, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamBlockedURL, "上游地址不在允许范围")
	}
	var body []byte
	if method == http.MethodPost {
		body = []byte(form.Encode())
	} else if len(form) > 0 {
		target.RawQuery = mergeQuery(target.Query(), form).Encode()
	}
	headers := map[string][]string{
		"User-Agent":      {scope.userAgent},
		"Accept":          {"text/html,application/json;q=0.9,*/*;q=0.8"},
		"Accept-Language": {"zh-CN,zh;q=0.9"},
		"Referer":         {"https://" + target.Hostname() + "/"},
	}
	if role == "course_list" || role == "course_cards" {
		headers["X-Requested-With"] = []string{"XMLHttpRequest"}
	}
	if method == http.MethodPost {
		headers["Content-Type"] = []string{"application/x-www-form-urlencoded; charset=UTF-8"}
		headers["Origin"] = []string{"https://" + target.Hostname()}
	}
	resp, err := c.send(ctx, requestSpec{
		method:   method,
		rawURL:   target.String(),
		headers:  headers,
		body:     body,
		jar:      scope.jar,
		redirect: redirectStandard,
	})
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return nil, protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeUpstreamUnauthorized, "平台身份已失效，需要重新验证")
	case http.StatusForbidden:
		return nil, protocol.Fail(protocol.FailureForbidden, protocol.CodeUpstreamForbidden, "平台拒绝访问，可能需要重新验证身份")
	case http.StatusTooManyRequests:
		c.limiter.onThrottle(target.Hostname(), c.requestInterval(), c.requestIntervalFloor())
		return nil, protocol.FailWithRetry(protocol.FailureRateLimited, protocol.CodeUpstreamRateLimited, "平台限流，等待冷却后恢复", platformRetryAfter(headerGet(resp.Headers, "Retry-After"), c.now()))
	case http.StatusOK:
		c.limiter.onSuccess(target.Hostname(), c.requestInterval(), c.requestIntervalFloor())
		return resp.Body, nil
	default:
		return nil, protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamUnavailable, "平台暂时不可用，等待自动恢复")
	}
}

func mergeQuery(base, extra url.Values) url.Values {
	result := url.Values{}
	for key, values := range base {
		result[key] = append([]string(nil), values...)
	}
	for key, values := range extra {
		result[key] = append([]string(nil), values...)
	}
	return result
}
