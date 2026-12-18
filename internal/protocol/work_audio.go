package protocol

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
)

const (
	maxWorkAudioBytes        = 12 << 20
	maxWorkAudioTotalBytes   = 24 << 20
	maxWorkAudioDuration     = 1800
	maxWorkAudiosPerQuestion = 4
	maxWorkAudiosPerSheet    = 8
)

var trustedWorkAudioMediaHosts = []string{
	"chaoxing.com",
	"cldisk.com",
}

type workAudioRef struct {
	ID       string
	ObjectID string
	URL      string
}

func (r workAudioRef) cacheKey() string {
	if r.ObjectID != "" {
		return "oid:" + strings.ToLower(r.ObjectID)
	}
	return "url:" + r.URL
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

func isTrustedWorkAudioHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	for _, allowed := range trustedWorkAudioMediaHosts {
		if host == allowed || strings.HasSuffix(host, "."+allowed) {
			return true
		}
	}
	return false
}

func normalizeWorkAudioStreamURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, Fail(FailureCapabilityMissing, "测验音频地址为空")
	}
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	target, err := url.Parse(raw)
	if err != nil || !target.IsAbs() {
		return nil, Fail(FailureCapabilityMissing, "测验音频地址无效")
	}
	host := strings.ToLower(target.Hostname())
	if target.Scheme == "http" && isTrustedWorkAudioHost(host) && target.User == nil && (target.Port() == "" || target.Port() == "80") {
		target.Scheme = "https"
		target.Host = host
	}
	target.Fragment = ""
	target.RawFragment = ""
	if target.Scheme != "https" || target.User != nil {
		return nil, Fail(FailureCapabilityMissing, "测验音频地址不在允许范围")
	}
	return target, nil
}

func resolveWorkAudioRefFromIframe(item *htmlx.Node, baseURL string) (workAudioRef, bool, error) {
	module := strings.ToLower(strings.TrimSpace(item.Attr("module")))
	src := strings.TrimSpace(item.Attr("src"))
	lowerSrc := strings.ToLower(src)
	isAudioModule := module == "insertaudio" || module == "_insertaudio" ||
		item.HasClass("ans-insertaudio-module") ||
		strings.Contains(lowerSrc, "audioplay") ||
		strings.Contains(lowerSrc, "/ananas/modules/audio/")
	if !isAudioModule {
		return workAudioRef{}, false, nil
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
				objectID = firstText(meta["objectid"], meta["objectId"])
			}
		} else {
			objectID = candidate
		}
	}
	if !isWorkAudioObjectID(objectID) {
		return workAudioRef{}, true, Fail(FailureCapabilityMissing, "测验内嵌音频缺少有效标识")
	}
	sum := sha256.Sum256([]byte("oid:" + strings.ToLower(objectID)))
	return workAudioRef{ID: hex.EncodeToString(sum[:8]), ObjectID: objectID}, true, nil
}

func resolveWorkAudioRefFromTag(source, baseURL string) (workAudioRef, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return workAudioRef{}, nil
	}
	lower := strings.ToLower(source)
	if strings.HasPrefix(lower, "data:") {
		comma := strings.IndexByte(source, ',')
		if comma < 0 {
			return workAudioRef{}, Fail(FailureCapabilityMissing, "测验音频数据无效")
		}
		sum := sha256.Sum256([]byte(source))
		return workAudioRef{ID: hex.EncodeToString(sum[:8]), URL: source}, nil
	}
	if !strings.HasPrefix(source, "//") {
		parsed, err := url.Parse(source)
		if err != nil {
			return workAudioRef{}, Fail(FailureCapabilityMissing, "测验音频地址无效")
		}
		if oid := strings.TrimSpace(parsed.Query().Get("objectid")); isWorkAudioObjectID(oid) {
			sum := sha256.Sum256([]byte("oid:" + strings.ToLower(oid)))
			return workAudioRef{ID: hex.EncodeToString(sum[:8]), ObjectID: oid}, nil
		}
		if !parsed.IsAbs() {
			base, baseErr := url.Parse(baseURL)
			if baseErr != nil || base.Scheme != "https" || base.Host == "" {
				return workAudioRef{}, Fail(FailureCapabilityMissing, "测验音频缺少可信基准地址")
			}
			source = base.ResolveReference(parsed).String()
		}
	}
	normalized, err := normalizeWorkAudioStreamURL(source)
	if err != nil {
		return workAudioRef{}, err
	}
	stable := normalized.String()
	sum := sha256.Sum256([]byte(stable))
	return workAudioRef{ID: hex.EncodeToString(sum[:8]), URL: stable}, nil
}

func collectNodeAudioRefs(root *htmlx.Node, baseURL string, skip func(*htmlx.Node) bool) ([]workAudioRef, error) {
	var refs []workAudioRef
	seen := map[string]bool{}
	var collectErr error
	appendRef := func(ref workAudioRef) {
		if ref.ID == "" {
			return
		}
		key := ref.cacheKey()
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
			ref, matched, err := resolveWorkAudioRefFromIframe(item, baseURL)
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

func collectQuestionAudioRefs(n *htmlx.Node, baseURL string) ([]workAudioRef, error) {
	var refs []workAudioRef
	seen := map[string]bool{}
	content := false
	var collectErr error
	merge := func(items []workAudioRef) {
		for _, item := range items {
			key := item.cacheKey()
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

func (p *Platform) workAudioStatusURL(pageURL, objectID string) (string, url.Values, error) {
	base, err := url.Parse(pageURL)
	if err != nil || !p.factory.allowedURL(base) {
		base, err = url.Parse(p.options.endpoints.Work)
		if err != nil || !p.factory.allowedURL(base) {
			return "", nil, Fail(FailureCapabilityMissing, "测验音频状态入口不在允许范围")
		}
	}
	endpoint := &url.URL{
		Scheme: "https",
		Host:   base.Host,
		Path:   "/ananas/status/" + url.PathEscape(objectID),
	}
	return endpoint.String(), url.Values{"flag": {"normal"}}, nil
}

func (p *Platform) externalAudioMediaClient() *http.Client {
	if p.factory.options.newClient != nil {
		return p.factory.options.newClient(nil)
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 nil,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		TLSClientConfig:       tlsConfig(),
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, errors.New("上游音频地址无效")
			}
			if !p.factory.allowedHost(host) && !isTrustedWorkAudioHost(host) {
				return nil, errors.New("上游音频主机不在允许范围")
			}
			addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil || len(addresses) == 0 {
				return nil, errors.New("无法解析上游音频主机")
			}
			for _, addr := range addresses {
				if !p.factory.options.allowPrivateNetworks && !isAllowedAddress(addr, p.factory.options.AllowFakeIP) {
					continue
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
				if err == nil {
					return conn, nil
				}
			}
			return nil, errors.New("上游音频目标地址不可用")
		},
	}
	return &http.Client{
		Jar:       nil,
		Transport: transport,
		Timeout:   p.factory.options.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("上游音频重定向次数过多")
			}
			if req.URL == nil || req.URL.Scheme != "https" || req.URL.User != nil {
				return errors.New("上游音频重定向协议无效")
			}
			if !p.factory.options.allowPrivateNetworks && req.URL.Port() != "" && req.URL.Port() != "443" {
				return errors.New("上游音频重定向端口不在允许范围")
			}
			if !p.factory.allowedHost(req.URL.Hostname()) && !isTrustedWorkAudioHost(req.URL.Hostname()) {
				return errors.New("上游音频重定向目标不在允许范围")
			}
			return nil
		},
	}
}

func (p *Platform) fetchWorkAudio(ctx context.Context, session Session, ref workAudioRef, referer string) (WorkAudio, error) {
	streamURL := ref.URL
	if strings.HasPrefix(strings.ToLower(streamURL), "data:") {
		return decodeWorkDataAudio(ref)
	}
	if ref.ObjectID != "" {
		statusEndpoint, query, err := p.workAudioStatusURL(referer, ref.ObjectID)
		if err != nil {
			return WorkAudio{}, err
		}
		rawStatus, err := p.do(ctx, session, http.MethodGet, statusEndpoint, query, "work_audio_status")
		if err != nil {
			return WorkAudio{}, err
		}
		var meta map[string]any
		if json.Unmarshal(rawStatus, &meta) != nil || text(meta["status"]) != "success" {
			return WorkAudio{}, Fail(FailureCapabilityMissing, "平台测验音频元数据不可用")
		}
		if duration, ok := protocolNumber(meta["duration"]); ok && duration > maxWorkAudioDuration {
			return WorkAudio{}, Fail(FailureCapabilityMissing, "测验音频时长超出支持范围")
		}
		streamURL = firstText(meta["https"], meta["http"], meta["httpaudio"])
		if streamURL == "" {
			return WorkAudio{}, Fail(FailureCapabilityMissing, "平台测验音频缺少可用播放地址")
		}
	}
	target, err := normalizeWorkAudioStreamURL(streamURL)
	if err != nil {
		return WorkAudio{}, err
	}
	sameDomainAllowed := p.factory.allowedURL(target)
	trustedCDNAllowed := isTrustedWorkAudioHost(target.Hostname()) &&
		(p.factory.options.allowPrivateNetworks || target.Port() == "" || target.Port() == "443")
	if !sameDomainAllowed && !trustedCDNAllowed {
		return WorkAudio{}, Fail(FailureCapabilityMissing, "测验音频地址不在允许范围")
	}

	var client *http.Client
	var cleanup func()
	if sameDomainAllowed {
		client, cleanup, err = p.requestClient(ctx, session)
		if err != nil {
			return WorkAudio{}, err
		}
		defer cleanup()
	} else {
		// 跨站媒体 CDN（如 cldisk.com）强制使用无 Cookie 客户端，不外发平台会话凭据。
		client = p.externalAudioMediaClient()
	}

	if err := p.factory.limiter.wait(ctx, p.requestInterval(), p.requestIntervalFloor()); err != nil {
		return WorkAudio{}, Fail(FailureTransient, "测验音频读取等待被取消")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return WorkAudio{}, Fail(FailurePermanent, "无法建立测验音频请求")
	}
	request.Header.Set("User-Agent", session.UserAgent)
	request.Header.Set("Accept", "audio/*,*/*;q=0.1")
	request.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	if referer != "" {
		if parsed, parseErr := url.Parse(referer); parseErr == nil && p.factory.allowedURL(parsed) {
			request.Header.Set("Referer", parsed.String())
		}
	}
	response, err := client.Do(request)
	if err != nil {
		return WorkAudio{}, Fail(FailureTransient, "测验音频读取未完成")
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusUnauthorized:
		return WorkAudio{}, Fail(FailureIdentityInvalid, "平台身份已失效，无法读取测验音频")
	case http.StatusForbidden:
		return WorkAudio{}, Fail(FailureForbidden, "平台拒绝读取测验音频")
	case http.StatusTooManyRequests:
		return WorkAudio{}, Fail(FailureRateLimited, "平台限流，已停止读取测验音频")
	case http.StatusOK, http.StatusPartialContent:
	default:
		return WorkAudio{}, Fail(FailureTransient, "测验音频读取未成功")
	}
	limit := int64(maxWorkAudioBytes)
	if length, parseErr := strconv.ParseInt(strings.TrimSpace(response.Header.Get("Content-Length")), 10, 64); parseErr == nil && length > limit {
		return WorkAudio{}, Fail(FailureCapabilityMissing, "测验音频超出允许体积")
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || int64(len(payload)) > limit {
		return WorkAudio{}, Fail(FailureCapabilityMissing, "测验音频不可用或超出允许体积")
	}
	return validateWorkAudio(payload, limit, ref.ID)
}

func decodeWorkDataAudio(ref workAudioRef) (WorkAudio, error) {
	comma := strings.IndexByte(ref.URL, ',')
	if comma < 0 {
		return WorkAudio{}, Fail(FailureCapabilityMissing, "测验音频数据无效")
	}
	header := strings.ToLower(ref.URL[:comma])
	if !strings.HasPrefix(header, "data:audio/") || !strings.Contains(header, ";base64") {
		return WorkAudio{}, Fail(FailureCapabilityMissing, "测验音频编码未支持")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(ref.URL[comma+1:]))
	if err != nil {
		return WorkAudio{}, Fail(FailureCapabilityMissing, "测验音频编码无效")
	}
	if len(raw) > maxWorkAudioBytes {
		return WorkAudio{}, Fail(FailureCapabilityMissing, "测验音频超出允许体积")
	}
	return validateWorkAudio(raw, int64(maxWorkAudioBytes), ref.ID)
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

func validateWorkAudio(payload []byte, limit int64, id string) (WorkAudio, error) {
	if int64(len(payload)) > limit || len(payload) > maxWorkAudioBytes {
		return WorkAudio{}, Fail(FailureCapabilityMissing, "测验音频超出允许体积")
	}
	mimeType, ok := sniffWorkAudioMIMEType(payload)
	if !ok {
		return WorkAudio{}, Fail(FailureCapabilityMissing, "测验音频格式未支持")
	}
	return WorkAudio{
		ID:       id,
		MIMEType: mimeType,
		Base64:   base64.StdEncoding.EncodeToString(payload),
	}, nil
}

func workAudioContentHash(audio WorkAudio) string {
	raw, err := base64.StdEncoding.DecodeString(audio.Base64)
	if err != nil || len(raw) == 0 {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func workAudioRawSize(audio WorkAudio) int {
	size := base64.StdEncoding.DecodedLen(len(audio.Base64))
	if strings.HasSuffix(audio.Base64, "==") {
		return size - 2
	}
	if strings.HasSuffix(audio.Base64, "=") {
		return size - 1
	}
	return size
}

func (p *Platform) loadWorkAudios(ctx context.Context, session Session, pageURL string, page *workPage) error {
	refCache := map[string]WorkAudio{}
	contentCache := map[string]WorkAudio{}
	total := 0
	totalRaw := 0
	for index := range page.Questions {
		question := &page.Questions[index]
		if len(question.AudioRefs) == 0 {
			continue
		}
		audios := make([]WorkAudio, 0, len(question.AudioRefs))
		hashes := make([]string, 0, len(question.AudioRefs))
		for _, ref := range question.AudioRefs {
			key := ref.cacheKey()
			audio, cached := refCache[key]
			if !cached {
				fetched, err := p.fetchWorkAudio(ctx, session, ref, pageURL)
				if err != nil {
					return err
				}
				audio = fetched
			}
			hash := workAudioContentHash(audio)
			if hash == "" {
				return Fail(FailureCapabilityMissing, "测验音频内容无法计算指纹")
			}
			if existing, exists := contentCache[hash]; exists {
				audio = existing
			} else {
				if total >= maxWorkAudiosPerSheet {
					return Fail(FailureCapabilityMissing, "测验音频总数量超出限制")
				}
				rawSize := workAudioRawSize(audio)
				if totalRaw < 0 || rawSize < 0 || totalRaw+rawSize > maxWorkAudioTotalBytes {
					return Fail(FailureCapabilityMissing, "测验音频累计体积超出限制")
				}
				totalRaw += rawSize
				total++
				audio.ID = hash
				contentCache[hash] = audio
			}
			refCache[key] = audio
			audios = append(audios, audio)
			hashes = append(hashes, hash)
		}
		question.Audios = audios
		question.AudioHashes = hashes
		page.Sheet.Questions[index].Audios = append([]WorkAudio(nil), audios...)
	}
	return nil
}
