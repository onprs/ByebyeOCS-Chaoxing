package chaoxing

import (
	"context"
	"errors"
	"time"
)

// ProviderName 是本适配器对应的固定外部平台标识。
const ProviderName = "chaoxing"

// ErrInvalidCredentials 表示账号持有人提交的凭据被学习通平台明确拒绝。
// 其他错误一律按外部验证暂不可用或具体失败分类处理。
var ErrInvalidCredentials = errors.New("chaoxing: 外部凭据无效")

// 平台任务点只读核验状态。只有 CheckConfirmed 代表平台明确确认完成。
const (
	CheckConfirmed   = "confirmed"
	CheckUnconfirmed = "unconfirmed"
	CheckUnknown     = "unknown"
)

// FailureClass 是可分类上报的失败类别。未知错误由调用方按有界临时失败处理。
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
	// FailurePlatformClosed 表示任务点在学习通已关闭或当前不可作答，不是能力缺陷。
	FailurePlatformClosed FailureClass = "platform_closed"
)

// Failure 只携带可安全展示的分类和摘要，不包含上游原始响应、Cookie 或地址。
type Failure struct {
	Code       string
	Class      FailureClass
	RetryAfter time.Duration
	Detail     string
}

func (f *Failure) Error() string {
	if f.Detail == "" {
		return string(f.Class)
	}
	return f.Detail
}

// Fail 构造可分类的协议或执行失败。
func Fail(class FailureClass, detail string) *Failure {
	return &Failure{Class: class, Detail: detail}
}

// RuntimePacing 提供运行中可动态调整的章节发现并发与上游请求节奏。
// 任意方法返回非正值时，自动回退到构造选项中的静态配置或保守默认值。
type RuntimePacing interface {
	ChapterConcurrency() int
	RequestInterval() time.Duration
	RequestIntervalFloor() time.Duration
}

// Credentials 是用户一次性提交的平台凭据；本包不持久化任何字段，也不写日志。
type Credentials struct {
	School       string
	Account      string
	Password     string
	Verification string
}

// VerifiedSubject 是经可信会话探针核验后的稳定主体与序列化会话材料。
type VerifiedSubject struct {
	Provider    string
	Namespace   string
	Subject     string
	DisplayName string
	School      string
	Session     []byte
	ExpiresAt   time.Time
}

// PlatformCourse 是一级课程引用。
type PlatformCourse struct {
	ExternalCourseID string
	ExternalClassID  string
	CPI              string
	Title            string
	Teacher          string
	Term             string
	CoverURL         string
	CoverKnown       bool
	// PlatformState 为 active/closed/unknown；closed 表示平台已结束课程。
	PlatformState string
}

// CourseCoverImage 是已校验、缩小并去除原始元数据的静态 JPEG。
type CourseCoverImage struct {
	Bytes []byte
}

// CourseResourceCache 只共享章节卡片页码目录，个人状态始终通过当前用户会话读取。
// 缓存故障按未命中处理，不影响正常的平台读取。
type CourseResourceCache interface {
	LoadCardIndexes(ctx context.Context, key string) ([]int, time.Time, bool)
	StoreCardIndexes(ctx context.Context, key string, indexes []int, expires time.Time)
}

// PlatformCourseRef 用于读取指定课程与任务卡片。
type PlatformCourseRef struct {
	ExternalCourseID string
	ExternalClassID  string
	CPI              string
	CycleKey         string
}

// PlatformAttachment 是平台附件。TaskPointID 为空表示普通学习资料，不计未完成。
type PlatformAttachment struct {
	CardIndex         int
	ObjectID          string
	TaskPointID       string
	Kind              string
	Title             string
	DurationSeconds   float64
	PlayedSeconds     float64
	Passed            bool
	PassedKnown       bool
	SortOrder         int
	ProgressCheckedAt *time.Time
}

// PlatformChapter 是 chaoxing-read-v2 课程目录节点（含分组节点与关闭章节状态）。
type PlatformChapter struct {
	ExternalID       string
	ParentExternalID string
	Number           string
	IsGroup          bool
	Closed           bool
	Title            string
	SortOrder        int
	Attachments      []PlatformAttachment
}

// PlatformCourseSnapshot 是一次完整课程目录与附件发现快照。
type PlatformCourseSnapshot struct {
	Course             PlatformCourseRef
	Title              string
	Teacher            string
	Term               string
	Adapter            string
	Chapters           []PlatformChapter
	SkippedAttachments int
	PlatformModifiedAt int64
}

// CourseStructureHint 是上一版快照的结构指纹：平台课程级修改时间与各章节卡片页码。
// 指纹一致时可跳过逐章页码枚举，只读取已知页码的卡片内容。
type CourseStructureHint struct {
	ModifiedAt int64
	Indexes    map[string][]int
}

// PlatformTaskRef 是只读核验、原生执行与测验提交所需的稳定任务引用。
type PlatformTaskRef struct {
	CardIndex         int
	Course            PlatformCourseRef
	ChapterExternalID string
	ObjectID          string
	TaskPointID       string
}

// PlatformCheck 是平台返回的新鲜只读查询事实。只有 CheckConfirmed 才代表完成。
type PlatformCheck struct {
	Status          string
	Passed          bool
	CheckedAt       time.Time
	Source          string
	PlayTimeSeconds *float64
	Note            string
}

// PlatformCapabilities 描述当前只读平台适配实例的能力状态。
type PlatformCapabilities struct {
	Adapter             string
	CourseRead          bool
	TaskCheck           bool
	CredentialVerify    bool
	ReadRequiresSession bool
	DisabledReason      string
}

// VerificationRequest 是只读核验请求。
type VerificationRequest struct {
	Session []byte
	Task    PlatformTaskRef
}

// Observation 是执行器观察记录，不构成平台完成确认。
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

// ExecutorCapabilities 描述执行器支持的任务类型与授权状态。
type ExecutorCapabilities struct {
	Name                  string
	Enabled               bool
	TaskKinds             []string
	ProducesMediaEvidence bool
	SafeLeaseRecovery     bool
	DisabledReason        string
}

func (c ExecutorCapabilities) Supports(kind string) bool {
	for _, item := range c.TaskKinds {
		if item == kind {
			return true
		}
	}
	return false
}

// ExecutionRequest 是原生 HTTP 任务点执行入参。
type ExecutionRequest struct {
	// ReportObservation 只写执行观察，不产生平台完成或播放证据。
	ReportObservation func(context.Context, Observation) error
	Session           []byte
	TaskKind          string
	Task              PlatformTaskRef
	// MediaDurationSeconds 是课程快照中的附件时长；0 表示未知。
	MediaDurationSeconds float64
	// StopRequested 在外部请求暂停或取消后为 true，执行器必须安全确认后返回。
	StopRequested bool
}

// ExecutionResult 由执行器返回。Completed 仍不等于平台独立核验确认。
type ExecutionResult struct {
	Completed        bool
	StopAcknowledged bool
	Observation      Observation
	Media            MediaEvidence
	// PlatformCompletion 是平台在执行响应里明确返回的完成事实，
	// 用于卡片不提供完成字段的任务（例如文档“考核点已经完成”）。
	PlatformCompletion *PlatformCheck
}

// WorkOption 保留平台选项值与可供识别的标签，提交时使用原始值。
type WorkOption struct {
	Label string
	Value string
	Text  string
}

// WorkImage 是取题时读取的受限图片。
type WorkImage struct {
	ID       string
	MIMEType string
	Base64   string
}

// WorkAudio 是取题时读取的受限音频。
type WorkAudio struct {
	ID       string
	MIMEType string
	Base64   string
}

// WorkQuestion 是平台题目的标准表示，ID 与答题顺序均来自当前试卷。
type WorkQuestion struct {
	ID      string
	Type    string
	Title   string
	Options []WorkOption
	Blanks  int
	Images  []WorkImage
	Audios  []WorkAudio
}

// WorkSheet 的指纹覆盖题目、选项和当前答题机会，用于防止错卷提交。
type WorkSheet struct {
	Fingerprint string
	Questions   []WorkQuestion
	Submitted   bool
}

// WorkAnswer 的值由确定性映射产生，选择题使用平台选项值。
type WorkAnswer struct {
	QuestionID string
	Values     []string
}

// WorkSubmission 只描述提交响应；任务完成仍由平台独立核验确认。
type WorkSubmission struct {
	Accepted         bool
	AlreadySubmitted bool
}
