// Package secretfont 提供超星测验动态混淆字体的纯离线几何还原、参考库外置加载与内存释放能力。
//
// 默认构建内置 SFR2 原版字形参考库；面向 Android / iOS 等移动端产物可使用
// `-tags secretfont_external` 跳过 14MB 内置数据，并在运行时通过 LoadReference / LoadReferenceFile 注入。
package secretfont

import (
	"context"
	"net/url"

	isf "github.com/onprs/ByebyeOCS-Chaoxing/internal/secretfont"
)

// ErrReferenceMissing 表示解码需要 SFR2 原版字形参考库但当前尚未加载。
var ErrReferenceMissing = isf.ErrReferenceMissing

// Reference 表示已解析的 SFR2 原版字形轮廓参考库，可在多请求间复用并按需释放。
type Reference struct {
	inner *isf.Reference
}

// Status 描述当前进程密文字体参考库的构建与加载状态。
type Status struct {
	Embedded          bool `json:"embedded"`
	DefaultLoaded     bool `json:"default_loaded"`
	DefaultEntryCount int  `json:"default_entry_count,omitempty"`
	DefaultByteSize   int  `json:"default_byte_size,omitempty"`
}

// HTMLDecodeResult 表示对完整 HTML 文档执行离线密文字体解码的结果。
type HTMLDecodeResult struct {
	HTML          string `json:"html"`
	VisibleText   string `json:"visible_text"`
	HadFont       bool   `json:"had_font"`
	ResolvedCount int    `json:"resolved_count"`
	EmptyCount    int    `json:"empty_count"`
}

// DecodeAudit 只暴露离线审计计数，不包含页面文字、字体或身份信息。
type DecodeAudit struct {
	Resolved        int `json:"resolved"`
	Reference       int `json:"reference"`
	Legacy          int `json:"legacy"`
	Empty           int `json:"empty"`
	CorrectedLegacy int `json:"corrected_legacy"`
}

// AssetFetcher 为按需加载同域外部 CSS 与字体文件提供受控静态资源抓取能力。
type AssetFetcher interface {
	ResolveAssetURL(base *url.URL, raw string) (*url.URL, bool)
	FetchAsset(ctx context.Context, rawURL string, maxBytes int64, accept string) ([]byte, error)
}

// Decoder 对单份页面内嵌字体或原始字体字节流执行按需码点解码。
type Decoder struct {
	inner *isf.Decoder
}

// LoadReference 从 SFR2 gzip 压缩字节流加载独立字形参考库实例。
func LoadReference(gzData []byte) (*Reference, error) {
	ref, err := isf.LoadReference(gzData)
	if err != nil {
		return nil, err
	}
	return &Reference{inner: ref}, nil
}

// LoadReferenceFile 从文件系统读取 SFR2 gzip 参考库（推荐用于移动端外置资产）。
func LoadReferenceFile(path string) (*Reference, error) {
	ref, err := isf.LoadReferenceFile(path)
	if err != nil {
		return nil, err
	}
	return &Reference{inner: ref}, nil
}

// EntryCount 返回参考库包含的字形条目数。
func (r *Reference) EntryCount() int {
	if r == nil || r.inner == nil {
		return 0
	}
	return r.inner.EntryCount()
}

// ByteSize 返回解压后参考载荷占用的内存字节数。
func (r *Reference) ByteSize() int {
	if r == nil || r.inner == nil {
		return 0
	}
	return r.inner.ByteSize()
}

// ClearCache 清空该参考库在运行期积累的轮廓匹配缓存。
func (r *Reference) ClearCache() {
	if r == nil || r.inner == nil {
		return
	}
	r.inner.ClearCache()
}

// HasEmbeddedReference 返回当前二进制是否内置了 SFR2 参考库。
func HasEmbeddedReference() bool {
	return isf.HasEmbeddedReference()
}

// DefaultReferenceLoaded 返回默认参考库是否已常驻内存。
func DefaultReferenceLoaded() bool {
	return isf.DefaultReferenceLoaded()
}

// SetDefaultReference 设置进程级默认参考库；传入 nil 会清空默认引用。
func SetDefaultReference(ref *Reference) {
	if ref == nil {
		isf.SetDefaultReference(nil)
		return
	}
	isf.SetDefaultReference(ref.inner)
}

// ReleaseDefaultReference 释放默认参考库引用以允许 GC 回收内存（适合 Android onTrimMemory）。
func ReleaseDefaultReference() {
	isf.ReleaseDefaultReference()
}

// DefaultReference 获取当前默认参考库；启用内置数据时会自动按需解析。
func DefaultReference() (*Reference, error) {
	ref, err := isf.DefaultReference()
	if err != nil {
		return nil, err
	}
	return &Reference{inner: ref}, nil
}

// CurrentStatus 返回当前参考库的嵌入与加载状态，单次读锁原子采集且绝不触发延迟解析。
func CurrentStatus() Status {
	embedded, loaded, count, size := isf.CurrentStatus()
	return Status{
		Embedded:          embedded,
		DefaultLoaded:     loaded,
		DefaultEntryCount: count,
		DefaultByteSize:   size,
	}
}

// HasEncryptedMarker 判断 HTML 是否声明了密文字体样式或加密容器类名。
func HasEncryptedMarker(payload []byte) bool {
	return isf.HasEncryptedMarker(payload)
}

// NewDecoder 解析 HTML 页面内嵌字体并构建按需解码器；ref 为 nil 时使用默认参考库。
func NewDecoder(htmlPayload []byte, ref *Reference) (*Decoder, error) {
	var rawRef *isf.Reference
	if ref != nil {
		rawRef = ref.inner
	}
	dec, err := isf.NewDecoderWithReference(htmlPayload, rawRef)
	if err != nil {
		return nil, err
	}
	return &Decoder{inner: dec}, nil
}

// NewDecoderFromFont 从原始 TTF/OTF/WOFF 字节流构建按需解码器；ref 为 nil 时使用默认参考库。
func NewDecoderFromFont(fontBytes []byte, ref *Reference) (*Decoder, error) {
	var rawRef *isf.Reference
	if ref != nil {
		rawRef = ref.inner
	}
	dec, err := isf.NewDecoderFromFont(fontBytes, rawRef)
	if err != nil {
		return nil, err
	}
	return &Decoder{inner: dec}, nil
}

// DecodeText 逐字还原混淆文本；遇无法唯一确认的码点返回错误，不做相似度猜测。
func (d *Decoder) DecodeText(text string) (string, error) {
	if d == nil || d.inner == nil {
		return "", nil
	}
	return d.inner.DecodeText(text)
}

// ResolvedCount 返回本解码器已成功还原的唯一码点数。
func (d *Decoder) ResolvedCount() int {
	if d == nil || d.inner == nil {
		return 0
	}
	return d.inner.ResolvedCount()
}

// EmptyCount 返回本解码器识别出的空轮廓码点数。
func (d *Decoder) EmptyCount() int {
	if d == nil || d.inner == nil {
		return 0
	}
	return d.inner.EmptyCount()
}

// DecodeHTML 对完整 HTML 文档执行纯离线密文字体解码，返回改写后的 HTML 与可见纯文本。
func DecodeHTML(payload []byte, ref *Reference) (HTMLDecodeResult, error) {
	var rawRef *isf.Reference
	if ref != nil {
		rawRef = ref.inner
	}
	res, err := isf.DecodeHTML(payload, rawRef)
	if err != nil {
		return HTMLDecodeResult{}, err
	}
	return HTMLDecodeResult{
		HTML:          res.HTML,
		VisibleText:   res.VisibleText,
		HadFont:       res.HadFont,
		ResolvedCount: res.ResolvedCount,
		EmptyCount:    res.EmptyCount,
	}, nil
}

// EnsureFont 在页面引用外部同域样式字体时，通过 fetcher 拉取并内联可用密文字体。
func EnsureFont(ctx context.Context, payload []byte, pageURL *url.URL, fetcher AssetFetcher, ref *Reference) ([]byte, bool) {
	var rawRef *isf.Reference
	if ref != nil {
		rawRef = ref.inner
	}
	return isf.EnsureFontWithReference(ctx, payload, pageURL, fetcher, rawRef)
}

// Signatures 提取页面内嵌字体中每个码点的几何轮廓签名，供维护工具构建索引。
func Signatures(payload []byte) (map[rune]string, error) {
	return isf.Signatures(payload)
}

// AuditDecoding 对离线页面执行真实解码路径并返回统计计数。
func AuditDecoding(payload []byte, useLegacy bool) (DecodeAudit, error) {
	res, err := isf.AuditDecoding(payload, useLegacy)
	return DecodeAudit{
		Resolved:        res.Resolved,
		Reference:       res.Reference,
		Legacy:          res.Legacy,
		Empty:           res.Empty,
		CorrectedLegacy: res.CorrectedLegacy,
	}, err
}

// BuildReference 从原版 TTF/OTF 字体生成可复现的 SFR2 gzip 参考库。
func BuildReference(fontBytes []byte) ([]byte, error) {
	return isf.BuildSecretFontReference(fontBytes)
}

// BuildFeatureTable 用给定字体与码点列表生成 FRB2 特征表，供维护工具离线构建。
func BuildFeatureTable(fontBytes []byte, codepoints []rune) ([]byte, error) {
	return isf.BuildSecretFeatureTable(fontBytes, codepoints)
}
