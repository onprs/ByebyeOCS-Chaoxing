package chaoxing

import (
	"net/url"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
	"github.com/onprs/ByebyeOCS-Chaoxing/secretfont"
)

// 常用纯离线协议与密文字体辅助类型导出，供仅导入根包的 Go 调用方直接使用。
type (
	ProgressSignParams         = protocol.ProgressSignParams
	ProgressSignResult         = protocol.ProgressSignResult
	CardPage                   = protocol.CardPage
	WorkParseOptions           = protocol.WorkParseOptions
	ParsedWorkPage             = protocol.ParsedWorkPage
	SecretFontReference        = secretfont.Reference
	SecretFontStatus           = secretfont.Status
	SecretFontHTMLDecodeResult = secretfont.HTMLDecodeResult
)

// EncryptLoginField 使用学习通登录页约定的 AES-CBC + PKCS7 + Base64 加密账号或密码字段。
func EncryptLoginField(message string) string {
	return protocol.EncryptLoginField(message)
}

// BuildLoginForm 构造学习通登录接口表单参数，不执行网络请求。
func BuildLoginForm(credentials Credentials) url.Values {
	return protocol.BuildLoginForm(credentials)
}

// SignMediaProgress 纯离线计算音视频学习进度上报签名（enc）与标准参数。
func SignMediaProgress(params ProgressSignParams) (ProgressSignResult, error) {
	return protocol.SignMediaProgress(params)
}

// ParseCourseList 纯离线解析课程列表 HTML。
func ParseCourseList(payload []byte, normalizeCoverURL func(string) string) ([]Course, error) {
	return protocol.ParseCourseList(payload, normalizeCoverURL)
}

// ParseCourseCatalog 纯离线解析课程章节目录 HTML。
func ParseCourseCatalog(payload []byte, course CourseRef, maxChapters int) (CourseCatalog, error) {
	return protocol.ParseCourseCatalog(payload, course, maxChapters)
}

// ParseChapterCardIndexes 纯离线解析章节页包含的任务卡片索引集合。
func ParseChapterCardIndexes(payload []byte, course CourseRef, chapterID string) ([]int, error) {
	return protocol.ParseChapterCardIndexes(payload, course, chapterID)
}

// ParseCardPage 纯离线解析单个章节任务卡片页中的任务点列表与结构指纹。
func ParseCardPage(payload []byte, cardIndex int) (CardPage, error) {
	return protocol.ParseCardPage(payload, cardIndex)
}

// ParseWorkPage 纯离线解析章节测验 HTML（支持动态密文字体还原、选项映射与提交表单校验）。
func ParseWorkPage(payload []byte, opts WorkParseOptions) (*ParsedWorkPage, error) {
	return protocol.ParseWorkPage(payload, opts)
}

// NormalizeCourseCover 校验并规范化课程封面二进制图片。
func NormalizeCourseCover(payload []byte) (CourseCoverImage, error) {
	return protocol.NormalizeCourseCover(payload)
}

// LoadSecretFontReference 从 SFR2 gzip 压缩字节流加载独立密文字体参考库实例。
func LoadSecretFontReference(gzData []byte) (*SecretFontReference, error) {
	return secretfont.LoadReference(gzData)
}

// LoadSecretFontReferenceFile 从文件系统加载 SFR2 gzip 密文字体参考库（推荐用于 -tags secretfont_external 模式）。
func LoadSecretFontReferenceFile(path string) (*SecretFontReference, error) {
	return secretfont.LoadReferenceFile(path)
}

// SetDefaultSecretFontReference 设置进程级默认密文字体参考库。
func SetDefaultSecretFontReference(ref *SecretFontReference) {
	secretfont.SetDefaultReference(ref)
}

// ReleaseDefaultSecretFontReference 释放进程级默认密文字体参考库引用以允许 GC 回收内存。
func ReleaseDefaultSecretFontReference() {
	secretfont.ReleaseDefaultReference()
}

// CurrentSecretFontStatus 原子读取当前进程密文字体参考库的嵌入与加载状态，不触发延迟解析。
func CurrentSecretFontStatus() SecretFontStatus {
	return secretfont.CurrentStatus()
}

// DecodeSecretFontHTML 对完整 HTML 文档执行纯离线密文字体解码，ref 为 nil 时使用默认参考库。
func DecodeSecretFontHTML(payload []byte, ref *SecretFontReference) (SecretFontHTMLDecodeResult, error) {
	return secretfont.DecodeHTML(payload, ref)
}

// DecodeSecretFontBytes 使用原始 TTF/OTF/WOFF 字体字节流对混淆文本执行离线解码，ref 为 nil 时使用默认参考库。
func DecodeSecretFontBytes(fontBytes []byte, text string, ref *SecretFontReference) (decoded string, resolved int, empty int, err error) {
	dec, err := secretfont.NewDecoderFromFont(fontBytes, ref)
	if err != nil {
		return "", 0, 0, err
	}
	decoded, err = dec.DecodeText(text)
	if err != nil {
		return "", 0, 0, err
	}
	return decoded, dec.ResolvedCount(), dec.EmptyCount(), nil
}
