package protocol

import (
	"context"
	"time"
)

// ProviderName 是本适配器对应的固定外部平台标识。
const ProviderName = "chaoxing"

// AdapterVersion 描述当前协议解析与目录发现的数据结构版本。
const AdapterVersion = "chaoxing-read-v2"

// DefaultUserAgent 是默认上游请求客户端标识。
const DefaultUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36"

// 平台任务点只读核验状态；只有 CheckConfirmed 代表平台明确确认完成。
const (
	CheckConfirmed   = "confirmed"
	CheckUnconfirmed = "unconfirmed"
	CheckUnknown     = "unknown"
)

// MaxChapterCards 是单章节允许读取的最大卡片页码数量。
const MaxChapterCards = 32

// MaxDiscoverConcurrency 是章节并发与全局发现槽位的共同上限。
const MaxDiscoverConcurrency = 64

// Cookie 描述跨语言可序列化的单条平台会话 Cookie。
type Cookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Secure   bool    `json:"secure"`
	HTTPOnly bool    `json:"httpOnly"`
	Expires  float64 `json:"expires"`
}

// Session 是跨语言流转的受校验平台会话材料，不包含密码或伪造主体字段。
type Session struct {
	Cookies    []Cookie `json:"cookies"`
	UserAgent  string   `json:"user_agent"`
	Authorized bool     `json:"authorized_by_user"`
}

// Credentials 是用户一次性提交的登录凭据，本库不持久化也不写入日志。
type Credentials struct {
	School       string `json:"school,omitempty"`
	Account      string `json:"account"`
	Password     string `json:"password"`
	Verification string `json:"verification,omitempty"`
}

// LoginResult 是纯登录成功后的返回结果，包含序列化就绪的会话材料。
type LoginResult struct {
	Provider string  `json:"provider"`
	Session  Session `json:"session"`
}

// SubjectEvidence 表示可信会话探针返回的主体身份证据。
type SubjectEvidence struct {
	Namespace   string    `json:"namespace"`
	Subject     string    `json:"subject"`
	DisplayName string    `json:"display_name,omitempty"`
	School      string    `json:"school,omitempty"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// SubjectProbeResult 是会话主体核验结果，同时回传轮换后的最新会话。
type SubjectProbeResult struct {
	Evidence       SubjectEvidence `json:"evidence"`
	UpdatedSession Session         `json:"updated_session"`
}

// VerifiedSubject 是登录并经可信主体探针核验后的完整主体信息与最新会话。
type VerifiedSubject struct {
	Provider    string    `json:"provider"`
	Namespace   string    `json:"namespace"`
	Subject     string    `json:"subject"`
	DisplayName string    `json:"display_name"`
	School      string    `json:"school,omitempty"`
	Session     Session   `json:"session"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// Course 是一级课程条目引用。
type Course struct {
	CourseID      string `json:"course_id"`
	ClassID       string `json:"class_id"`
	CPI           string `json:"cpi"`
	Title         string `json:"title,omitempty"`
	Teacher       string `json:"teacher,omitempty"`
	Term          string `json:"term,omitempty"`
	CoverURL      string `json:"cover_url,omitempty"`
	CoverKnown    bool   `json:"cover_known"`
	PlatformState string `json:"platform_state,omitempty"`
}

// CourseListResult 是课程列表读取结果，包含最新会话。
type CourseListResult struct {
	Courses        []Course `json:"courses"`
	UpdatedSession Session  `json:"updated_session"`
}

// CourseCoverImage 是经校验、缩放并去除原始元数据的静态 JPEG 封面。
type CourseCoverImage struct {
	MIMEType string `json:"mime_type"`
	Bytes    []byte `json:"bytes"`
}

// CourseRef 用于定位指定课程与任务卡片。
type CourseRef struct {
	CourseID string `json:"course_id"`
	ClassID  string `json:"class_id"`
	CPI      string `json:"cpi"`
	CycleKey string `json:"cycle_key,omitempty"`
}

// Attachment 是章节卡片中的平台附件；TaskPointID 为空表示普通资料，不计未完成。
type Attachment struct {
	CardIndex         int        `json:"card_index"`
	ObjectID          string     `json:"object_id"`
	TaskPointID       string     `json:"task_point_id,omitempty"`
	Kind              string     `json:"kind"`
	Title             string     `json:"title,omitempty"`
	DurationSeconds   float64    `json:"duration_seconds"`
	PlayedSeconds     float64    `json:"played_seconds"`
	Passed            bool       `json:"passed"`
	PassedKnown       bool       `json:"passed_known"`
	SortOrder         int        `json:"sort_order"`
	ProgressCheckedAt *time.Time `json:"progress_checked_at,omitempty"`
}

// Chapter 是课程目录节点（含分组节点与关闭章节状态）。
type Chapter struct {
	ChapterID       string       `json:"chapter_id"`
	ParentChapterID string       `json:"parent_chapter_id,omitempty"`
	Number          string       `json:"number,omitempty"`
	IsGroup         bool         `json:"is_group"`
	Closed          bool         `json:"closed"`
	Title           string       `json:"title,omitempty"`
	SortOrder       int          `json:"sort_order"`
	CardIndexes     []int        `json:"card_indexes,omitempty"`
	Attachments     []Attachment `json:"attachments,omitempty"`
}

// CourseCatalog 是离线解析课程目录页得到的章节树与待完成任务计数。
type CourseCatalog struct {
	Chapters []Chapter      `json:"chapters"`
	Pending  map[string]int `json:"pending,omitempty"`
}

// CourseSnapshot 是一次完整课程目录与附件发现快照。
type CourseSnapshot struct {
	Course             CourseRef `json:"course"`
	Title              string    `json:"title,omitempty"`
	Teacher            string    `json:"teacher,omitempty"`
	Term               string    `json:"term,omitempty"`
	Adapter            string    `json:"adapter"`
	Chapters           []Chapter `json:"chapters"`
	SkippedAttachments int       `json:"skipped_attachments"`
	PlatformModifiedAt int64     `json:"platform_modified_at"`
	UpdatedSession     Session   `json:"updated_session"`
}

// CourseStructureHint 是上一版快照的结构指纹：平台课程级修改时间与各章节卡片页码。
type CourseStructureHint struct {
	ModifiedAt int64            `json:"modified_at"`
	Indexes    map[string][]int `json:"indexes"`
}

// StructureHint 从当前课程快照提取零误差结构指纹，可直接传入 DiscoverCourseWithHint 进行增量同步。
// 保留无附件的空章节与完整卡片页码列表，避免下次同步被误判为结构变化。
func (s CourseSnapshot) StructureHint() CourseStructureHint {
	indexes := make(map[string][]int, len(s.Chapters))
	for _, chapter := range s.Chapters {
		if chapter.IsGroup || chapter.Closed || chapter.ChapterID == "" {
			continue
		}
		if len(chapter.CardIndexes) > 0 {
			indexes[chapter.ChapterID] = append([]int(nil), chapter.CardIndexes...)
			continue
		}
		if len(chapter.Attachments) == 0 {
			indexes[chapter.ChapterID] = []int{}
			continue
		}
		seen := make(map[int]struct{}, len(chapter.Attachments))
		cards := make([]int, 0, len(chapter.Attachments))
		for _, att := range chapter.Attachments {
			if att.CardIndex < 0 || att.CardIndex >= MaxChapterCards {
				continue
			}
			if _, ok := seen[att.CardIndex]; ok {
				continue
			}
			seen[att.CardIndex] = struct{}{}
			cards = append(cards, att.CardIndex)
		}
		sortInts(cards)
		indexes[chapter.ChapterID] = cards
	}
	return CourseStructureHint{
		ModifiedAt: s.PlatformModifiedAt,
		Indexes:    indexes,
	}
}

func sortInts(items []int) {
	for i := 1; i < len(items); i++ {
		v := items[i]
		j := i - 1
		for j >= 0 && items[j] > v {
			items[j+1] = items[j]
			j--
		}
		items[j+1] = v
	}
}

// TaskRef 是只读核验、音视频/文档执行与测验提交所需的稳定任务点引用。
type TaskRef struct {
	CardIndex   int       `json:"card_index"`
	Course      CourseRef `json:"course"`
	ChapterID   string    `json:"chapter_id"`
	ObjectID    string    `json:"object_id"`
	TaskPointID string    `json:"task_point_id,omitempty"`
}

// TaskCheck 是平台返回的新鲜只读查询事实；仅 CheckConfirmed 代表确认完成。
type TaskCheck struct {
	Status          string    `json:"status"`
	Passed          bool      `json:"passed"`
	CheckedAt       time.Time `json:"checked_at"`
	Source          string    `json:"source"`
	PlayTimeSeconds *float64  `json:"play_time_seconds,omitempty"`
	Note            string    `json:"note,omitempty"`
}

// TaskCheckResult 包含平台只读核验结论及更新后的会话。
type TaskCheckResult struct {
	Check          TaskCheck `json:"check"`
	UpdatedSession Session   `json:"updated_session"`
}

// Observation 是执行器上报观察记录，不构成平台完成确认。
type Observation struct {
	Fraction        *float64  `json:"fraction,omitempty"`
	PositionSeconds *float64  `json:"position_seconds,omitempty"`
	DurationSeconds *float64  `json:"duration_seconds,omitempty"`
	Source          string    `json:"source"`
	ObservedAt      time.Time `json:"observed_at"`
	Note            string    `json:"note,omitempty"`
}

// MediaEvidence 只能由真实播放执行器产生；原生 HTTP 执行器默认不可用。
type MediaEvidence struct {
	Available  bool      `json:"available"`
	Source     string    `json:"source,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	ObservedAt time.Time `json:"observed_at,omitempty"`
}

// MediaPlan 是音视频分步执行的可序列化断点计划，可持久化于数据库/Android DataStore 并在任意进程恢复。
type MediaPlan struct {
	Task                TaskRef   `json:"task"`
	TaskKind            string    `json:"task_kind"`
	MediaType           string    `json:"media_type"`
	UserID              string    `json:"user_id"`
	CardsURL            string    `json:"cards_url"`
	PlayerURL           string    `json:"player_url"`
	ReportURL           string    `json:"report_url"`
	OtherInfo           string    `json:"other_info"`
	RT                  string    `json:"rt"`
	AttDuration         string    `json:"att_duration,omitempty"`
	AttDurationEnc      string    `json:"att_duration_enc,omitempty"`
	VideoFaceCaptureEnc string    `json:"video_face_capture_enc,omitempty"`
	EngineInfo          *bool     `json:"engine_info,omitempty"`
	DurationSec         int       `json:"duration_sec"`
	InitialPositionSec  int       `json:"initial_position_sec"`
	CurrentPositionSec  int       `json:"current_position_sec"`
	ReportIntervalSec   int       `json:"report_interval_sec"`
	StartedAt           time.Time `json:"started_at"`
	DeadlineAt          time.Time `json:"deadline_at"`
	InitialReported     bool      `json:"initial_reported"`
	Passed              bool      `json:"passed"`
	UpdatedSession      Session   `json:"updated_session"`
}

// MediaStepRequest 是单步进度上报入参。
// PositionSec 为空时由引擎按 StartedAt 与真实经过时间自动推导；Event 为 3（开始）、0（周期）、4（结束）。
type MediaStepRequest struct {
	Plan        MediaPlan `json:"plan"`
	PositionSec *int      `json:"position_sec,omitempty"`
	Event       int       `json:"event"`
}

// MediaStepResult 是单步进度上报结果，返回下次建议上报延迟与最新可序列化断点。
type MediaStepResult struct {
	Passed            bool        `json:"passed"`
	Completed         bool        `json:"completed"`
	NextReportAfterMs int64       `json:"next_report_after_ms"`
	Observation       Observation `json:"observation"`
	Plan              MediaPlan   `json:"plan"`
	UpdatedSession    Session     `json:"updated_session"`
}

// DocumentExecuteResult 是文档/阅读任务点执行结果。
type DocumentExecuteResult struct {
	Completed          bool          `json:"completed"`
	Observation        Observation   `json:"observation"`
	Media              MediaEvidence `json:"media"`
	PlatformCompletion *TaskCheck    `json:"platform_completion,omitempty"`
	UpdatedSession     Session       `json:"updated_session"`
}

// ExecutionResult 描述一次完整托管任务点执行的最终结果。
type ExecutionResult struct {
	Completed          bool          `json:"completed"`
	StopAcknowledged   bool          `json:"stop_acknowledged"`
	Observation        Observation   `json:"observation"`
	Media              MediaEvidence `json:"media"`
	PlatformCompletion *TaskCheck    `json:"platform_completion,omitempty"`
	Plan               *MediaPlan    `json:"plan,omitempty"`
	UpdatedSession     Session       `json:"updated_session"`
}

// MediaEvent 是托管执行过程向调用方或跨语言事件流发出的增量事件。
type MediaEvent struct {
	Type           string      `json:"type"`
	Observation    Observation `json:"observation"`
	Passed         bool        `json:"passed"`
	Plan           *MediaPlan  `json:"plan,omitempty"`
	UpdatedSession *Session    `json:"updated_session,omitempty"`
}

// WorkOption 保留平台选项提交值与可供识别的标签，提交时使用原始 Value。
type WorkOption struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Text  string `json:"text"`
}

// WorkImage 是取题时读取并完成校验的受限题目图片。
type WorkImage struct {
	ID       string `json:"id"`
	MIMEType string `json:"mime_type"`
	Base64   string `json:"base64"`
}

// WorkAudio 是取题时读取并完成校验的受限题目音频。
type WorkAudio struct {
	ID       string `json:"id"`
	MIMEType string `json:"mime_type"`
	Base64   string `json:"base64"`
}

// WorkQuestion 是平台题目的标准表示，ID 与顺序来自当前试卷。
type WorkQuestion struct {
	ID      string       `json:"id"`
	Type    string       `json:"type"`
	Title   string       `json:"title"`
	Options []WorkOption `json:"options,omitempty"`
	Blanks  int          `json:"blanks,omitempty"`
	Images  []WorkImage  `json:"images,omitempty"`
	Audios  []WorkAudio  `json:"audios,omitempty"`
}

// WorkSheet 的指纹覆盖题目、选项、媒体内容哈希与当前答题机会，用于防止错卷提交。
type WorkSheet struct {
	Fingerprint string         `json:"fingerprint"`
	Questions   []WorkQuestion `json:"questions,omitempty"`
	Submitted   bool           `json:"submitted"`
}

// WorkAnswer 由确定性映射产生，选择题提交平台原始选项值。
type WorkAnswer struct {
	QuestionID string   `json:"question_id"`
	Values     []string `json:"values"`
}

// WorkSubmission 描述提交响应；最终完成状态仍由独立 CheckTask 确认。
type WorkSubmission struct {
	Accepted         bool `json:"accepted"`
	AlreadySubmitted bool `json:"already_submitted"`
}

// WorkJob 封装测验卡片解析出的平台上下文。
type WorkJob struct {
	CourseID    string `json:"course_id"`
	ClassID     string `json:"class_id"`
	CPI         string `json:"cpi"`
	KnowledgeID string `json:"knowledge_id"`
	ObjectID    string `json:"object_id"`
	JobID       string `json:"job_id"`
	WorkID      string `json:"work_id"`
	KToken      string `json:"ktoken"`
	Enc         string `json:"enc,omitempty"`
}

// WorkReadResult 是读取章节测验试卷的结果，附带轮换后的最新会话。
type WorkReadResult struct {
	Sheet          WorkSheet `json:"sheet"`
	UpdatedSession Session   `json:"updated_session"`
}

// WorkSubmissionPlan 是两阶段测验提交第一阶段产出的可序列化提交计划。
// 外部系统可在拿到该计划后执行租约检查、UI 确认或风控拦截，再决定是否调用 CommitWorkSubmission。
type WorkSubmissionPlan struct {
	Endpoint         string              `json:"endpoint"`
	Referer          string              `json:"referer"`
	Fingerprint      string              `json:"fingerprint"`
	Form             map[string][]string `json:"form,omitempty"`
	AlreadySubmitted bool                `json:"already_submitted"`
	UpdatedSession   Session             `json:"updated_session"`
}

// WorkSubmitResult 是测验提交响应及最新会话。
type WorkSubmitResult struct {
	Submission     WorkSubmission `json:"submission"`
	UpdatedSession Session        `json:"updated_session"`
}

// CapabilitiesConfig 按副作用正交控制各协议能力开关；默认全关，遵循安全优先原则。
type CapabilitiesConfig struct {
	AllowLogin      bool `json:"allow_login"`
	AllowRead       bool `json:"allow_read"`
	AllowExecute    bool `json:"allow_execute"`
	AllowSubmitWork bool `json:"allow_submit_work"`
}

// ClientCapabilities 描述当前客户端实例的能力启用状态与支持的任务类型。
type ClientCapabilities struct {
	Adapter               string   `json:"adapter"`
	Provider              string   `json:"provider"`
	AllowLogin            bool     `json:"allow_login"`
	AllowRead             bool     `json:"allow_read"`
	AllowExecute          bool     `json:"allow_execute"`
	AllowSubmitWork       bool     `json:"allow_submit_work"`
	TaskKinds             []string `json:"task_kinds"`
	ProducesMediaEvidence bool     `json:"produces_media_evidence"`
	ReadRequiresSession   bool     `json:"read_requires_session"`
}

// Supports 判断客户端执行能力是否支持指定任务类型。
func (c ClientCapabilities) Supports(kind string) bool {
	for _, item := range c.TaskKinds {
		if item == kind {
			return true
		}
	}
	return false
}

// NetworkOptions 控制上游网络访问安全边界与可选代理/根证书扩展。
type NetworkOptions struct {
	AllowedHosts []string `json:"allowed_hosts,omitempty"`
	TimeoutMs    int64    `json:"timeout_ms,omitempty"`
	// MaxResponseBytes 限制单次普通上游响应体积（默认 2MiB，上限 8MiB）。
	MaxResponseBytes int64 `json:"max_response_bytes,omitempty"`
	// ProxyURL 显式指定上游代理地址（如 http://127.0.0.1:7890）；为空且未启用 UseSystemProxy 时直连。
	ProxyURL string `json:"proxy_url,omitempty"`
	// UseSystemProxy 显式允许使用环境变量代理；默认关闭以避免会话意外转发。
	UseSystemProxy bool `json:"use_system_proxy,omitempty"`
	// AllowFakeIP 显式放行 RFC 2544 TUN Fake-IP（198.18.0.0/15），仍严格校验白名单域名与 HTTPS/TLS。
	AllowFakeIP bool `json:"allow_fake_ip,omitempty"`
	// AllowPrivateNetworks 显式放行私网/回环地址（用于跨语言本地 Mock 测试或内网环境）；默认关闭。
	AllowPrivateNetworks bool `json:"allow_private_networks,omitempty"`
	// ExtraRootCAPEMs 附加 PEM 格式受信任根证书（供校园网代理、Android 用户 CA 或自签本地测试服务使用）。
	ExtraRootCAPEMs []string `json:"extra_root_ca_pems,omitempty"`
	// DNSServers 可选自定义 DNS 服务器地址（如 "223.5.5.5:53"），为空时使用系统默认解析器。
	DNSServers []string `json:"dns_servers,omitempty"`
}

// PacingConfig 控制章节发现并发与上游自适应请求节奏，支持运行期通过 UpdatePacing 动态调整。
type PacingConfig struct {
	ChapterConcurrency     int   `json:"chapter_concurrency,omitempty"`
	RequestIntervalMs      int64 `json:"request_interval_ms,omitempty"`
	RequestIntervalFloorMs int64 `json:"request_interval_floor_ms,omitempty"`
	RequestBurst           int   `json:"request_burst,omitempty"`
	MaxChapters            int   `json:"max_chapters,omitempty"`
}

// ExecutionConfig 控制音视频/文档任务执行并发与时长预算。
type ExecutionConfig struct {
	Concurrency     int   `json:"concurrency,omitempty"`
	MaxDurationSec  int64 `json:"max_duration_sec,omitempty"`
	ConfirmGraceSec int64 `json:"confirm_grace_sec,omitempty"`
}

// Endpoints 配置固定上游入口地址，未填写的字段自动采用学习通默认 HTTPS 地址。
type Endpoints struct {
	Login          string `json:"login,omitempty"`
	CourseList     string `json:"course_list,omitempty"`
	Catalog        string `json:"catalog,omitempty"`
	Cards          string `json:"cards,omitempty"`
	Study          string `json:"study,omitempty"`
	Work           string `json:"work,omitempty"`
	WorkSubmit     string `json:"work_submit,omitempty"`
	AccountProfile string `json:"account_profile,omitempty"`
	SchoolOrg      string `json:"school_org,omitempty"`
}

// DefaultEndpoints 返回学习通默认固定 HTTPS 上游入口地址。
func DefaultEndpoints() Endpoints {
	return Endpoints{
		Login:          "https://passport2.chaoxing.com/fanyalogin",
		CourseList:     "https://mooc2-ans.chaoxing.com/mooc2-ans/visit/courselistdata",
		Catalog:        "https://mooc2-ans.chaoxing.com/mooc2-ans/mycourse/studentcourse",
		Cards:          "https://mooc1.chaoxing.com/mooc-ans/knowledge/cards",
		Study:          "https://mooc1.chaoxing.com/mooc-ans/mycourse/studentstudyAjax",
		Work:           "https://mooc1.chaoxing.com/mooc-ans/api/work",
		WorkSubmit:     "https://mooc1.chaoxing.com/mooc-ans/work/addStudentWorkNew",
		AccountProfile: "https://passport2.chaoxing.com/mooc/accountManage",
	}
}

// ClientStats 汇总进程内客户端限流与缓存的脱敏运维指标。
type ClientStats struct {
	CurrentRequestIntervalMs int64              `json:"current_request_interval_ms"`
	RequestThrottles         int64              `json:"request_throttles"`
	RequestCount             int64              `json:"request_count"`
	ResourceCache            ResourceCacheStats `json:"resource_cache"`
}

// HTTPRequest 是语言无关的纯数据 HTTP 请求结构，供内置网络栈或外部宿主传输层（如 Android OkHttp）执行。
type HTTPRequest struct {
	Method           string              `json:"method"`
	URL              string              `json:"url"`
	Headers          map[string][]string `json:"headers,omitempty"`
	Body             []byte              `json:"body,omitempty"`
	FollowRedirects  bool                `json:"follow_redirects"`
	MaxRedirects     int                 `json:"max_redirects,omitempty"`
	TimeoutMs        int64               `json:"timeout_ms,omitempty"`
	MaxResponseBytes int64               `json:"max_response_bytes,omitempty"`
}

// HTTPResponse 是语言无关的纯数据 HTTP 响应结构。
type HTTPResponse struct {
	StatusCode int                 `json:"status_code"`
	FinalURL   string              `json:"final_url,omitempty"`
	Headers    map[string][]string `json:"headers,omitempty"`
	Body       []byte              `json:"body,omitempty"`
}

// HTTPTransport 是可插拔的底层网络传输抽象。
// 重定向策略、域名白名单、Cookie 轮换与自适应限流均由核心客户端在 Transport 之上统一执行。
type HTTPTransport interface {
	Do(ctx context.Context, req HTTPRequest) (HTTPResponse, error)
}

// RuntimePacing 提供 Go 进程内运行期动态读取并发与请求间隔的扩展接口。
// 非 Go 宿主可直接调用声明式 UpdatePacing(PacingConfig)。
type RuntimePacing interface {
	ChapterConcurrency() int
	RequestInterval() time.Duration
	RequestIntervalFloor() time.Duration
}

// ResourceCacheStats 是脱敏的卡片目录缓存命中统计。
type ResourceCacheStats struct {
	Hits   uint64 `json:"hits"`
	Misses uint64 `json:"misses"`
}

// ResourceCacheEntry 是可跨语言序列化导入/导出的章节卡片页码缓存条目。
type ResourceCacheEntry struct {
	Key       string    `json:"key"`
	Indexes   []int     `json:"indexes"`
	ExpiresAt time.Time `json:"expires_at"`
}

// CourseResourceCache 只共享章节卡片页码目录，个人完成状态始终通过当前用户会话读取。
type CourseResourceCache interface {
	LoadCardIndexes(ctx context.Context, key string) ([]int, time.Time, bool)
	StoreCardIndexes(ctx context.Context, key string, indexes []int, expires time.Time)
}
