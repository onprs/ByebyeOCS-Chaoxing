package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/url"
	"strings"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
)

const (
	MaxWorkImageBytes        = 2 << 20
	MaxWorkImageTotalBytes   = 16 << 20
	MaxWorkImageSide         = 4096
	MaxWorkImagePixels       = 12_000_000
	MaxWorkImagesPerQuestion = 8
	MaxWorkImagesPerSheet    = 32

	MaxWorkAudioBytes        = 12 << 20
	MaxWorkAudioTotalBytes   = 24 << 20
	MaxWorkAudioDuration     = 1800
	MaxWorkAudiosPerQuestion = 4
	MaxWorkAudiosPerSheet    = 8
)

var trustedWorkAudioMediaHosts = []string{
	"chaoxing.com",
	"cldisk.com",
}

// WorkImageRef 描述解析自题目 HTML 的单张图片引用。
type WorkImageRef struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

// WorkAudioRef 描述解析自题目 HTML 的单条音频引用。
type WorkAudioRef struct {
	ID       string `json:"id"`
	ObjectID string `json:"object_id,omitempty"`
	URL      string `json:"url,omitempty"`
}

// CacheKey 返回去重使用的音频缓存键。
func (r WorkAudioRef) CacheKey() string {
	if r.ObjectID != "" {
		return "oid:" + strings.ToLower(r.ObjectID)
	}
	return "url:" + r.URL
}

// IsTrustedWorkAudioHost 判断主机名是否属于允许无 Cookie 拉取的受信任测验音频 CDN 域。
func IsTrustedWorkAudioHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	for _, allowed := range trustedWorkAudioMediaHosts {
		if host == allowed || strings.HasSuffix(host, "."+allowed) {
			return true
		}
	}
	return false
}

func isWorkAudioObjectID(value string) bool {
	value = strings.TrimSpace(value)
	if len(value) < 8 || len(value) > 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func workImageReference(source string) (WorkImageRef, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return WorkImageRef{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片地址为空")
	}
	lower := strings.ToLower(source)
	if strings.HasPrefix(lower, "data:") {
		comma := strings.IndexByte(source, ',')
		if comma < 0 {
			return WorkImageRef{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片数据无效")
		}
		sum := sha256.Sum256([]byte(source))
		return WorkImageRef{ID: hex.EncodeToString(sum[:8]), URL: source}, nil
	}
	if strings.HasPrefix(source, "//") {
		source = "https:" + source
	}
	target, err := url.Parse(source)
	if err != nil {
		return WorkImageRef{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片地址无效")
	}
	if !target.IsAbs() {
		return WorkImageRef{}, nil
	}
	host := strings.ToLower(target.Hostname())
	if target.Scheme == "http" && (host == "chaoxing.com" || strings.HasSuffix(host, ".chaoxing.com")) && target.User == nil && (target.Port() == "" || target.Port() == "80") {
		target.Scheme = "https"
		target.Host = host
	}
	target.Fragment = ""
	target.RawFragment = ""
	if target.Scheme != "https" || target.User != nil {
		return WorkImageRef{}, Fail(FailureCapabilityMissing, CodeUpstreamBlockedURL, "测验图片地址不在允许范围")
	}
	stable := target.String()
	sum := sha256.Sum256([]byte(stable))
	return WorkImageRef{ID: hex.EncodeToString(sum[:8]), URL: stable}, nil
}

func resolveWorkImageReference(source, baseURL string) (WorkImageRef, error) {
	source = strings.TrimSpace(source)
	lower := strings.ToLower(source)
	if strings.HasPrefix(lower, "data:") || strings.HasPrefix(source, "//") {
		return workImageReference(source)
	}
	target, err := url.Parse(source)
	if err != nil {
		return WorkImageRef{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片地址无效")
	}
	if !target.IsAbs() {
		base, parseErr := url.Parse(baseURL)
		if parseErr != nil || base.Scheme != "https" || base.Host == "" {
			return WorkImageRef{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片缺少可信基准地址")
		}
		target = base.ResolveReference(target)
	}
	return workImageReference(target.String())
}

// DecodeWorkDataImage 离线解码并校验 data:image/...;base64 内联图片。
func DecodeWorkDataImage(ref WorkImageRef) (WorkImage, error) {
	comma := strings.IndexByte(ref.URL, ',')
	if comma < 0 {
		return WorkImage{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片数据无效")
	}
	header := strings.ToLower(ref.URL[:comma])
	if !strings.Contains(header, ";base64") {
		return WorkImage{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片编码未支持")
	}
	raw, err := base64.StdEncoding.DecodeString(ref.URL[comma+1:])
	if err != nil {
		return WorkImage{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片编码无效")
	}
	if len(raw) > MaxWorkImageBytes {
		return WorkImage{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片超出允许体积")
	}
	return ValidateWorkImage(raw, MaxWorkImageBytes, ref.ID)
}

// ValidateWorkImage 校验原始图片字节的体积、尺寸与受支持格式（PNG/JPEG/GIF）。
func ValidateWorkImage(payload []byte, limit int64, id string) (WorkImage, error) {
	if limit <= 0 || limit > MaxWorkImageBytes {
		limit = MaxWorkImageBytes
	}
	if int64(len(payload)) > limit || len(payload) > MaxWorkImageBytes {
		return WorkImage{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片超出允许体积")
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(payload))
	if err != nil {
		return WorkImage{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片格式未支持")
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > MaxWorkImageSide ||
		config.Height > MaxWorkImageSide || int64(config.Width)*int64(config.Height) > MaxWorkImagePixels {
		return WorkImage{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片尺寸超出限制")
	}
	mimeType := ""
	switch format {
	case "png":
		mimeType = "image/png"
	case "jpeg":
		mimeType = "image/jpeg"
	case "gif":
		mimeType = "image/gif"
	default:
		return WorkImage{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验图片格式未支持")
	}
	return WorkImage{
		ID:       id,
		MIMEType: mimeType,
		Base64:   base64.StdEncoding.EncodeToString(payload),
	}, nil
}

// WorkImageContentHash 计算题目图片实际解码字节的 SHA-256 十六进制指纹。
func WorkImageContentHash(img WorkImage) string {
	raw, err := base64.StdEncoding.DecodeString(img.Base64)
	if err != nil || len(raw) == 0 {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// WorkImageRawSize 估算 Base64 题目图片的原始字节体积。
func WorkImageRawSize(img WorkImage) int {
	size := base64.StdEncoding.DecodedLen(len(img.Base64))
	if strings.HasSuffix(img.Base64, "==") {
		return size - 2
	}
	if strings.HasSuffix(img.Base64, "=") {
		return size - 1
	}
	return size
}

// NormalizeWorkAudioStreamURL 规范化并校验音频流 HTTPS 地址。
func NormalizeWorkAudioStreamURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验音频地址为空")
	}
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	target, err := url.Parse(raw)
	if err != nil || !target.IsAbs() {
		return nil, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验音频地址无效")
	}
	host := strings.ToLower(target.Hostname())
	if target.Scheme == "http" && IsTrustedWorkAudioHost(host) && target.User == nil && (target.Port() == "" || target.Port() == "80") {
		target.Scheme = "https"
		target.Host = host
	}
	target.Fragment = ""
	target.RawFragment = ""
	if target.Scheme != "https" || target.User != nil {
		return nil, Fail(FailureCapabilityMissing, CodeUpstreamBlockedURL, "测验音频地址不在允许范围")
	}
	return target, nil
}

func resolveWorkAudioRefFromIframe(item *htmlx.Node) (WorkAudioRef, bool, error) {
	module := strings.ToLower(strings.TrimSpace(item.Attr("module")))
	src := strings.TrimSpace(item.Attr("src"))
	lowerSrc := strings.ToLower(src)
	isAudioModule := module == "insertaudio" || module == "_insertaudio" ||
		item.HasClass("ans-insertaudio-module") ||
		strings.Contains(lowerSrc, "audioplay") ||
		strings.Contains(lowerSrc, "/ananas/modules/audio/")
	if !isAudioModule {
		return WorkAudioRef{}, false, nil
	}
	objectID := ""
	if src != "" {
		if parsed, err := url.Parse(src); err == nil {
			objectID = strings.TrimSpace(parsed.Query().Get("objectid"))
			if objectID == "" {
				objectID = strings.TrimSpace(parsed.Query().Get("objectId"))
			}
		}
	}
	if objectID == "" {
		candidate := strings.TrimSpace(item.Attr("data"))
		if strings.HasPrefix(candidate, "{") {
			var meta map[string]any
			if json.Unmarshal([]byte(candidate), &meta) == nil {
				objectID = FirstText(meta["objectid"], meta["objectId"])
			}
		} else {
			objectID = candidate
		}
	}
	if !isWorkAudioObjectID(objectID) {
		return WorkAudioRef{}, true, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验内嵌音频缺少有效标识")
	}
	sum := sha256.Sum256([]byte("oid:" + strings.ToLower(objectID)))
	return WorkAudioRef{ID: hex.EncodeToString(sum[:8]), ObjectID: objectID}, true, nil
}

func resolveWorkAudioRefFromTag(source, baseURL string) (WorkAudioRef, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return WorkAudioRef{}, nil
	}
	lower := strings.ToLower(source)
	if strings.HasPrefix(lower, "data:") {
		comma := strings.IndexByte(source, ',')
		if comma < 0 {
			return WorkAudioRef{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验音频数据无效")
		}
		sum := sha256.Sum256([]byte(source))
		return WorkAudioRef{ID: hex.EncodeToString(sum[:8]), URL: source}, nil
	}
	if !strings.HasPrefix(source, "//") {
		parsed, err := url.Parse(source)
		if err != nil {
			return WorkAudioRef{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验音频地址无效")
		}
		if oid := strings.TrimSpace(parsed.Query().Get("objectid")); isWorkAudioObjectID(oid) {
			sum := sha256.Sum256([]byte("oid:" + strings.ToLower(oid)))
			return WorkAudioRef{ID: hex.EncodeToString(sum[:8]), ObjectID: oid}, nil
		}
		if !parsed.IsAbs() {
			base, baseErr := url.Parse(baseURL)
			if baseErr != nil || base.Scheme != "https" || base.Host == "" {
				return WorkAudioRef{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验音频缺少可信基准地址")
			}
			source = base.ResolveReference(parsed).String()
		}
	}
	normalized, err := NormalizeWorkAudioStreamURL(source)
	if err != nil {
		return WorkAudioRef{}, err
	}
	stable := normalized.String()
	sum := sha256.Sum256([]byte(stable))
	return WorkAudioRef{ID: hex.EncodeToString(sum[:8]), URL: stable}, nil
}

func collectNodeAudioRefs(root *htmlx.Node, baseURL string, skip func(*htmlx.Node) bool) ([]WorkAudioRef, error) {
	var refs []WorkAudioRef
	seen := map[string]bool{}
	var collectErr error
	appendRef := func(ref WorkAudioRef) {
		if ref.ID == "" {
			return
		}
		key := ref.CacheKey()
		if !seen[key] {
			seen[key] = true
			refs = append(refs, ref)
		}
	}
	root.Walk(func(item *htmlx.Node) bool {
		if collectErr != nil {
			return false
		}
		if item != root && skip != nil && skip(item) {
			return false
		}
		switch item.Tag {
		case "iframe":
			ref, matched, err := resolveWorkAudioRefFromIframe(item)
			if err != nil {
				collectErr = err
				return false
			}
			if matched {
				appendRef(ref)
			}
			return false
		case "audio":
			src := strings.TrimSpace(item.Attr("src"))
			if src == "" {
				for _, child := range item.Children {
					if child.Tag == "source" && strings.TrimSpace(child.Attr("src")) != "" {
						src = strings.TrimSpace(child.Attr("src"))
						break
					}
				}
			}
			if src != "" {
				ref, err := resolveWorkAudioRefFromTag(src, baseURL)
				if err != nil {
					collectErr = err
					return false
				}
				appendRef(ref)
			}
			return false
		}
		return true
	})
	if collectErr != nil {
		return nil, collectErr
	}
	return refs, nil
}

func collectQuestionAudioRefs(n *htmlx.Node, baseURL string) ([]WorkAudioRef, error) {
	var refs []WorkAudioRef
	seen := map[string]bool{}
	content := false
	var collectErr error
	merge := func(items []WorkAudioRef) {
		for _, item := range items {
			key := item.CacheKey()
			if !seen[key] {
				seen[key] = true
				refs = append(refs, item)
			}
		}
	}
	n.Walk(func(item *htmlx.Node) bool {
		if collectErr != nil {
			return false
		}
		if item == n {
			return true
		}
		if item.HasClass("Zy_TItle") || item.HasClass("Py-m1-title") || item.HasClass("mark_name") ||
			item.HasClass("answer_p") || item.HasClass("after") || item.HasClass("choose-desc") {
			content = true
			found, err := collectNodeAudioRefs(item, baseURL, nil)
			if err != nil {
				collectErr = err
				return false
			}
			merge(found)
			return false
		}
		return true
	})
	if collectErr != nil {
		return nil, collectErr
	}
	if !content {
		return collectNodeAudioRefs(n, baseURL, nil)
	}
	return refs, nil
}

// DecodeWorkDataAudio 离线解码并校验 data:audio/...;base64 内联音频。
func DecodeWorkDataAudio(ref WorkAudioRef) (WorkAudio, error) {
	comma := strings.IndexByte(ref.URL, ',')
	if comma < 0 {
		return WorkAudio{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验音频数据无效")
	}
	header := strings.ToLower(ref.URL[:comma])
	if !strings.HasPrefix(header, "data:audio/") || !strings.Contains(header, ";base64") {
		return WorkAudio{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验音频编码未支持")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(ref.URL[comma+1:]))
	if err != nil {
		return WorkAudio{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验音频编码无效")
	}
	if len(raw) > MaxWorkAudioBytes {
		return WorkAudio{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验音频超出允许体积")
	}
	return ValidateWorkAudio(raw, MaxWorkAudioBytes, ref.ID)
}

func sniffWorkAudioMIMEType(data []byte) (string, bool) {
	if len(data) < 12 {
		return "", false
	}
	switch {
	case bytes.HasPrefix(data, []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE")):
		return "audio/wav", true
	case bytes.HasPrefix(data, []byte("ID3")):
		return "audio/mpeg", true
	case bytes.HasPrefix(data, []byte("OggS")):
		return "audio/ogg", true
	case bytes.HasPrefix(data, []byte("fLaC")):
		return "audio/flac", true
	case bytes.Equal(data[4:8], []byte("ftyp")):
		return "audio/mp4", true
	case bytes.HasPrefix(data, []byte{0x1A, 0x45, 0xDF, 0xA3}):
		return "audio/webm", true
	case data[0] == 0xFF && (data[1]&0xF6) == 0xF0:
		return "audio/aac", true
	case isWorkMPEGAudioFrame(data):
		return "audio/mpeg", true
	default:
		return "", false
	}
}

func isWorkMPEGAudioFrame(data []byte) bool {
	if len(data) < 4 || data[0] != 0xFF || (data[1]&0xE0) != 0xE0 {
		return false
	}
	versionBits := (data[1] >> 3) & 0x03
	layerBits := (data[1] >> 1) & 0x03
	bitrateIndex := (data[2] >> 4) & 0x0F
	sampleRateIndex := (data[2] >> 2) & 0x03
	return versionBits != 0x01 && layerBits != 0x00 && bitrateIndex != 0x00 && bitrateIndex != 0x0F && sampleRateIndex != 0x03
}

// ValidateWorkAudio 按文件头魔数与体积上限校验测验题目音频。
func ValidateWorkAudio(payload []byte, limit int64, id string) (WorkAudio, error) {
	if limit <= 0 || limit > MaxWorkAudioBytes {
		limit = MaxWorkAudioBytes
	}
	if int64(len(payload)) > limit || len(payload) > MaxWorkAudioBytes {
		return WorkAudio{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验音频超出允许体积")
	}
	mimeType, ok := sniffWorkAudioMIMEType(payload)
	if !ok {
		return WorkAudio{}, Fail(FailureCapabilityMissing, CodeMediaUnsupported, "测验音频格式未支持")
	}
	return WorkAudio{
		ID:       id,
		MIMEType: mimeType,
		Base64:   base64.StdEncoding.EncodeToString(payload),
	}, nil
}

// WorkAudioContentHash 计算测验音频解码内容的 SHA-256 指纹。
func WorkAudioContentHash(audio WorkAudio) string {
	raw, err := base64.StdEncoding.DecodeString(audio.Base64)
	if err != nil || len(raw) == 0 {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// WorkAudioRawSize 估算 Base64 题目音频的原始字节体积。
func WorkAudioRawSize(audio WorkAudio) int {
	size := base64.StdEncoding.DecodedLen(len(audio.Base64))
	if strings.HasSuffix(audio.Base64, "==") {
		return size - 2
	}
	if strings.HasSuffix(audio.Base64, "=") {
		return size - 1
	}
	return size
}
