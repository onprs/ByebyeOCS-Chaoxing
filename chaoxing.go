package chaoxing

import (
	"github.com/onprs/ByebyeOCS-Chaoxing/internal/protocol"
	"github.com/onprs/ByebyeOCS-Chaoxing/internal/secretfont"
)

// 平台任务点只读核验状态。只有 CheckConfirmed 代表平台明确确认完成。
const (
	CheckConfirmed   = protocol.CheckConfirmed
	CheckUnconfirmed = protocol.CheckUnconfirmed
	CheckUnknown     = protocol.CheckUnknown
)

// ProviderName 是本适配器对应的固定外部平台标识。
const ProviderName = protocol.ProviderName

// ErrInvalidCredentials 表示账号持有人提交的凭据被学习通平台明确拒绝。
// 其他错误一律按外部验证暂不可用或具体失败分类处理。
var ErrInvalidCredentials = protocol.ErrInvalidCredentials

// FailureClass 是可分类上报的失败类别。未知错误由调用方按有界临时失败处理。
type FailureClass = protocol.FailureClass

const (
	FailureTransient          FailureClass = protocol.FailureTransient
	FailureRateLimited        FailureClass = protocol.FailureRateLimited
	FailureVerificationNeeded FailureClass = protocol.FailureVerificationNeeded
	FailureIdentityInvalid    FailureClass = protocol.FailureIdentityInvalid
	FailureForbidden          FailureClass = protocol.FailureForbidden
	FailureCapabilityMissing  FailureClass = protocol.FailureCapabilityMissing
	FailureInvalidTask        FailureClass = protocol.FailureInvalidTask
	FailurePermanent          FailureClass = protocol.FailurePermanent
	FailureAnswerUnavailable  FailureClass = protocol.FailureAnswerUnavailable
	FailureSubmissionUnknown  FailureClass = protocol.FailureSubmissionUnknown
	FailureStopped            FailureClass = protocol.FailureStopped
	FailureCancelled          FailureClass = protocol.FailureCancelled
	// FailurePlatformClosed 表示任务点在学习通已关闭或当前不可作答，不是能力缺陷。
	FailurePlatformClosed FailureClass = protocol.FailurePlatformClosed
)

// Failure 只携带可安全展示的分类和摘要，不包含上游原始响应、Cookie 或地址。
type Failure = protocol.Failure

// Fail 构造可分类的协议或执行失败。
func Fail(class FailureClass, detail string) *Failure {
	return protocol.Fail(class, detail)
}

// RuntimePacing 提供运行中可动态调整的章节发现并发与上游请求节奏。
// 任意方法返回非正值时，自动回退到构造选项中的静态配置或保守默认值。
type RuntimePacing = protocol.RuntimePacing

// Credentials 是用户一次性提交的平台凭据；本包不持久化任何字段，也不写日志。
type Credentials = protocol.Credentials

// VerifiedSubject 是经可信会话探针核验后的稳定主体与序列化会话材料。
type VerifiedSubject = protocol.VerifiedSubject

// PlatformCourse 是一级课程引用。
type PlatformCourse = protocol.PlatformCourse

// CourseCoverImage 是已校验、缩小并去除原始元数据的静态 JPEG。
type CourseCoverImage = protocol.CourseCoverImage

// ResourceCacheStats 是运维统计，不包含课程标识或用户信息。
type ResourceCacheStats = protocol.ResourceCacheStats

// CourseResourceCache 只共享章节卡片页码目录，个人状态始终通过当前用户会话读取。
// 缓存故障按未命中处理，不影响正常的平台读取。
type CourseResourceCache = protocol.CourseResourceCache

// PlatformCourseRef 用于读取指定课程与任务卡片。
type PlatformCourseRef = protocol.PlatformCourseRef

// PlatformAttachment 是平台附件。TaskPointID 为空表示普通学习资料，不计未完成。
type PlatformAttachment = protocol.PlatformAttachment

// PlatformChapter 是 chaoxing-read-v2 课程目录节点（含分组节点与关闭章节状态）。
type PlatformChapter = protocol.PlatformChapter

// PlatformCourseSnapshot 是一次完整课程目录与附件发现快照。
type PlatformCourseSnapshot = protocol.PlatformCourseSnapshot

// CourseStructureHint 是上一版快照的结构指纹：平台课程级修改时间与各章节卡片页码。
// 指纹一致时可跳过逐章页码枚举，只读取已知页码的卡片内容。
type CourseStructureHint = protocol.CourseStructureHint

// PlatformTaskRef 是只读核验、原生执行与测验提交所需的稳定任务引用。
type PlatformTaskRef = protocol.PlatformTaskRef

// PlatformCheck 是平台返回的新鲜只读查询事实。只有 CheckConfirmed 才代表完成。
type PlatformCheck = protocol.PlatformCheck

// PlatformCapabilities 描述当前只读平台适配实例的能力状态。
type PlatformCapabilities = protocol.PlatformCapabilities

// VerificationRequest 是只读核验请求。
type VerificationRequest = protocol.VerificationRequest

// Observation 是执行器观察记录，不构成平台完成确认。
type Observation = protocol.Observation

// MediaEvidence 只能由真实播放执行器产生；原生 HTTP 执行器默认不可用。
type MediaEvidence = protocol.MediaEvidence

// ExecutorCapabilities 描述执行器支持的任务类型与授权状态。
type ExecutorCapabilities = protocol.ExecutorCapabilities

// ExecutionRequest 是原生 HTTP 任务点执行入参。
type ExecutionRequest = protocol.ExecutionRequest

// ExecutionResult 由执行器返回。Completed 仍不等于平台独立核验确认。
type ExecutionResult = protocol.ExecutionResult

// WorkOption 保留平台选项值与可供识别的标签，提交时使用原始值。
type WorkOption = protocol.WorkOption

// WorkImage 是取题时读取的受限图片。
type WorkImage = protocol.WorkImage

// WorkAudio 是取题时读取的受限音频。
type WorkAudio = protocol.WorkAudio

// WorkQuestion 是平台题目的标准表示，ID 与答题顺序均来自当前试卷。
type WorkQuestion = protocol.WorkQuestion

// WorkSheet 的指纹覆盖题目、选项和当前答题机会，用于防止错卷提交。
type WorkSheet = protocol.WorkSheet

// WorkAnswer 的值由确定性映射产生，选择题使用平台选项值。
type WorkAnswer = protocol.WorkAnswer

// WorkSubmission 只描述提交响应；任务完成仍由平台独立核验确认。
type WorkSubmission = protocol.WorkSubmission

// MapWorkAnswer 只接受无歧义的选项标签、完整选项文本或对应题型的标准答案。
// 选项的排序和原始值来自当前平台试卷，不使用相似度匹配或随机兜底。
func MapWorkAnswer(question WorkQuestion, raw string) (WorkAnswer, error) {
	return protocol.MapWorkAnswer(question, raw)
}

// Cookie 描述导出的会话 Cookie 项。
type Cookie = protocol.Cookie

// Session 是认证服务加密保存、业务服务按需解密的平台会话材料。
// 不包含密码、课程参数或任意可伪造的主体字段。
type Session = protocol.Session

// DecodeSession 解析并校验序列化的平台会话材料。
func DecodeSession(raw []byte) (Session, error) {
	return protocol.DecodeSession(raw)
}

// Endpoints 仅用于固定上游入口和隔离契约测试，不接受用户输入。
type Endpoints = protocol.Endpoints

// Options 配置只读平台适配器。
type Options = protocol.Options

// VerifierOptions 配置身份核验器。
type VerifierOptions = protocol.VerifierOptions

// SubjectEvidence 表示可信会话探针返回的主体身份证据。
type SubjectEvidence = protocol.SubjectEvidence

// SubjectProbe 由已核实的可信会话查询实现。它必须独立于客户端 Cookie 自述字段
// 返回稳定主体，并给出命名空间证据引用。
type SubjectProbe = protocol.SubjectProbe

// Platform 实现只读课程发现、任务核验与章节测验读写提交。
type Platform = protocol.Platform

// NewPlatform 构造受控的只读学习通平台适配器。
func NewPlatform(options Options) (*Platform, error) {
	return protocol.NewPlatform(options)
}

// Verifier 实现学习通凭据核验。
type Verifier = protocol.Verifier

// NewVerifier 构造学习通凭据核验器。
func NewVerifier(options VerifierOptions) (*Verifier, error) {
	return protocol.NewVerifier(options)
}

// HTTPExecutorOptions 控制原生请求执行；真实平台连接与执行授权分别确认。
// 不提供倍速、跳过交互、覆盖时长或任意上报地址的生产配置。
type HTTPExecutorOptions = protocol.HTTPExecutorOptions

// HTTPExecutor 按平台上下文执行视频、音频及文档/阅读任务。
// 本执行器不下载或解码媒体，所有观察均为请求执行记录，Media 始终不可用。
type HTTPExecutor = protocol.HTTPExecutor

// NewHTTPExecutor 构造受控的原生 HTTP 执行器。
func NewHTTPExecutor(options HTTPExecutorOptions) (*HTTPExecutor, error) {
	return protocol.NewHTTPExecutor(options)
}

// JSONProbeOptions 配置可信会话查询探针。所有字段由维护配置提供，
// 不接受终端用户提交的地址、方法或 JSON 路径。
//
// 默认关闭。启用前必须核实个人资料 JSON 端点、稳定主体字段与命名空间证据；
// 探针只读取服务端会话响应的配置路径，不读取 Cookie 自述 UID，也不从用户名派生主体。
type JSONProbeOptions = protocol.JSONProbeOptions

// JSONSubjectProbe 通过配置好的 JSON 资料端点校验会话主体。
type JSONSubjectProbe = protocol.JSONSubjectProbe

// NewJSONSubjectProbe 构造基于 JSON 端点的可信会话探针。
func NewJSONSubjectProbe(options JSONProbeOptions) (*JSONSubjectProbe, error) {
	return protocol.NewJSONSubjectProbe(options)
}

// ProfileProbeOptions 配置账户资料页探针。学习通网页没有同时提供稳定主体与
// 会话到期的 JSON 资料端点；账户管理页由服务端渲染稳定 uid，学校信息由 cacheUserOrg
// 返回 JSON。到期时间使用保守 TTL，不读取 Cookie 自述 uid。
type ProfileProbeOptions = protocol.ProfileProbeOptions

// ProfileSubjectProbe 通过账户资料页与学校信息端点校验会话主体。
type ProfileSubjectProbe = protocol.ProfileSubjectProbe

// NewProfileSubjectProbe 构造基于账户资料页的会话探针。
func NewProfileSubjectProbe(options ProfileProbeOptions) (*ProfileSubjectProbe, error) {
	return protocol.NewProfileSubjectProbe(options)
}

// SecretFontSignatures 返回页面内嵌字体每个码点的轮廓签名，供维护工具构建索引。
func SecretFontSignatures(payload []byte) (map[rune]string, error) {
	return secretfont.Signatures(payload)
}

// SecretFontDecodeAudit 只暴露维护计数，不返回页面文字、字体或身份信息。
type SecretFontDecodeAudit = secretfont.DecodeAudit

// AuditSecretFontDecoding 对已经保存的页面执行真实解码路径，不发送网络请求。
func AuditSecretFontDecoding(payload []byte, useLegacy bool) (SecretFontDecodeAudit, error) {
	return secretfont.AuditDecoding(payload, useLegacy)
}

// BuildSecretFeatureTable 用给定字体与码点生成 FRB2 特征表，供维护工具离线构建。
// 运行时只读取生成结果，不在请求路径上生成特征表。
func BuildSecretFeatureTable(fontBytes []byte, codepoints []rune) ([]byte, error) {
	return secretfont.BuildSecretFeatureTable(fontBytes, codepoints)
}

// BuildSecretFontReference 遍历源字体自身的完整 cmap，自动生成可复现的几何参考。
// 不读取任何课程、题目或人工字形标签，构建过程与业务执行完全独立。
func BuildSecretFontReference(fontBytes []byte) ([]byte, error) {
	return secretfont.BuildSecretFontReference(fontBytes)
}
