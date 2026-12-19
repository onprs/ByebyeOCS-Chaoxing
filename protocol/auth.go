package protocol

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const loginAESKey = "u2oh6Vu^HWe4_AES"

var (
	profileUIDPattern  = regexp.MustCompile(`(?s)id=["']uid["'][^>]*>\s*([0-9]{3,64})\s*<`)
	profileNamePattern = regexp.MustCompile(`(?s)id=["']messageName["'][^>]*value=["']([^"']{0,128})["']`)
)

// SchoolFID 规范化学校编号；非纯数字或为空时返回平台通用标识 "-1"。
func SchoolFID(school string) string {
	value := strings.TrimSpace(school)
	if value == "" {
		return "-1"
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return "-1"
		}
	}
	return value
}

// EncryptLoginField 使用学习通登录接口要求的 AES-128-CBC + PKCS7 加密单字段。
func EncryptLoginField(message string) string {
	data := []byte(message)
	padding := aes.BlockSize - len(data)%aes.BlockSize
	for range padding {
		data = append(data, byte(padding))
	}
	block, err := aes.NewCipher([]byte(loginAESKey))
	if err != nil {
		return ""
	}
	output := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, []byte(loginAESKey)).CryptBlocks(output, data)
	return base64.StdEncoding.EncodeToString(output)
}

// BuildLoginForm 构造学习通 fanyalogin 表单载荷（纯离线）。
func BuildLoginForm(credentials Credentials) url.Values {
	return url.Values{
		"fid":               {SchoolFID(credentials.School)},
		"uname":             {EncryptLoginField(credentials.Account)},
		"password":          {EncryptLoginField(credentials.Password)},
		"refer":             {"https%3A%2F%2Fi.chaoxing.com"},
		"t":                 {"true"},
		"forbidotherlogin":  {"0"},
		"validate":          {""},
		"doubleFactorLogin": {"0"},
		"independentId":     {"0"},
		"independentNameId": {"0"},
	}
}

// ParseLoginResponse 解析 fanyalogin 返回的 JSON 响应体。
func ParseLoginResponse(body []byte) error {
	var payload map[string]any
	if json.Unmarshal(body, &payload) != nil {
		return Fail(FailureCapabilityMissing, CodeParseUnrecognized, "登录响应结构未确认")
	}
	if value, _ := payload["containTwoFactorLogin"].(bool); value {
		return Fail(FailureVerificationNeeded, CodeTwoFactorRequired, "平台要求二次验证")
	}
	if status, _ := payload["status"].(bool); !status {
		message := TextValue(payload["msg2"])
		if message == "" {
			message = TextValue(payload["msg"])
		}
		if strings.Contains(message, "验证") {
			return Fail(FailureVerificationNeeded, CodeVerificationRequired, "平台要求验证码或身份验证")
		}
		return ErrInvalidCredentials
	}
	return nil
}

// ProfileIdentity 表示从学习通账户资料页 HTML 解析出的服务端渲染身份信息。
type ProfileIdentity struct {
	UID         string `json:"uid"`
	DisplayName string `json:"display_name,omitempty"`
}

// ParseProfilePage 从账户资料页 HTML 中提取服务端渲染的稳定 UID 与展示名称（纯离线）。
func ParseProfilePage(page []byte) (ProfileIdentity, error) {
	uid := profileUIDPattern.FindSubmatch(page)
	if len(uid) != 2 {
		return ProfileIdentity{}, Fail(FailureCapabilityMissing, CodeProbeFailed, "账户资料页缺少稳定主体字段")
	}
	subject := strings.TrimSpace(string(uid[1]))
	displayName := ""
	if match := profileNamePattern.FindSubmatch(page); len(match) == 2 {
		displayName = truncateRunes(strings.TrimSpace(html.UnescapeString(string(match[1]))), 128)
	}
	return ProfileIdentity{UID: subject, DisplayName: displayName}, nil
}

// ParseSchoolOrgJSON 从 cacheUserOrg 响应中按优先 fid 解析学校名称（纯离线）。
func ParseSchoolOrgJSON(body []byte, preferredFID string) (string, error) {
	var document struct {
		Site []struct {
			FID        any    `json:"fid"`
			SchoolName string `json:"schoolname"`
		} `json:"site"`
	}
	if err := json.Unmarshal(body, &document); err != nil || len(document.Site) == 0 {
		return "", errors.New("学校信息结构无效")
	}
	preferredFID = strings.TrimSpace(preferredFID)
	for _, site := range document.Site {
		if preferredFID != "" && strings.TrimSpace(fmt.Sprint(site.FID)) == preferredFID {
			return truncateRunes(strings.TrimSpace(html.UnescapeString(site.SchoolName)), 190), nil
		}
	}
	return truncateRunes(strings.TrimSpace(html.UnescapeString(document.Site[0].SchoolName)), 190), nil
}

// JSONProbeSpec 定义从任意可信 JSON 资料响应提取主体与到期时间的路径规则。
type JSONProbeSpec struct {
	Namespace       string `json:"namespace"`
	SubjectPath     string `json:"subject_path"`
	ExpiresAtPath   string `json:"expires_at_path"`
	ExpiresAtFormat string `json:"expires_at_format,omitempty"` // rfc3339 / unix / unix_ms
	DisplayNamePath string `json:"display_name_path,omitempty"`
	SchoolPath      string `json:"school_path,omitempty"`
}

// ParseJSONProbeResponse 按给定路径规则解析 JSON 资料端点响应（纯离线）。
func ParseJSONProbeResponse(payload []byte, spec JSONProbeSpec, now time.Time) (SubjectEvidence, error) {
	decoder := json.NewDecoder(strings.NewReader(string(payload)))
	decoder.UseNumber()
	var document any
	if err := decoder.Decode(&document); err != nil {
		return SubjectEvidence{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "可信会话响应不是有效 JSON")
	}
	subjectValue, ok := LookupJSONPath(document, spec.SubjectPath)
	if !ok {
		return SubjectEvidence{}, Fail(FailureCapabilityMissing, CodeProbeFailed, "可信会话响应缺少稳定主体字段")
	}
	subject := strings.TrimSpace(jsonScalarText(subjectValue))
	if subject == "" || len(subject) > 256 {
		return SubjectEvidence{}, Fail(FailureIdentityInvalid, CodeProbeFailed, "可信会话返回的稳定主体无效")
	}
	expiresValue, ok := LookupJSONPath(document, spec.ExpiresAtPath)
	if !ok {
		return SubjectEvidence{}, Fail(FailureCapabilityMissing, CodeProbeFailed, "可信会话响应缺少到期时间")
	}
	format := spec.ExpiresAtFormat
	if format == "" {
		format = "rfc3339"
	}
	expiresAt, err := ParseProbeExpiry(expiresValue, format)
	if err != nil || !expiresAt.After(now) {
		return SubjectEvidence{}, Fail(FailureIdentityInvalid, CodeSessionExpired, "可信会话到期时间无效")
	}
	displayName := probeOptionalString(document, spec.DisplayNamePath, 128)
	school := probeOptionalString(document, spec.SchoolPath, 190)
	return SubjectEvidence{
		Namespace:   spec.Namespace,
		Subject:     subject,
		DisplayName: displayName,
		School:      school,
		ExpiresAt:   expiresAt.UTC(),
	}, nil
}

// LookupJSONPath 按点分与下标路径（例如 data.items[0].uid）检索解码后的 JSON 文档。
func LookupJSONPath(document any, path string) (any, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, false
	}
	current := document
	index := 0
	for index < len(path) {
		switch path[index] {
		case '.':
			if index == 0 || index+1 >= len(path) || path[index+1] == '.' || path[index+1] == '[' {
				return nil, false
			}
			index++
			continue
		case '[':
			end := strings.IndexByte(path[index:], ']')
			if end < 0 {
				return nil, false
			}
			number, err := strconv.Atoi(path[index+1 : index+end])
			if err != nil || number < 0 {
				return nil, false
			}
			array, ok := current.([]any)
			if !ok || number >= len(array) {
				return nil, false
			}
			current = array[number]
			index += end + 1
		default:
			end := index
			for end < len(path) && path[end] != '.' && path[end] != '[' {
				end++
			}
			key := path[index:end]
			if key == "" {
				return nil, false
			}
			object, ok := current.(map[string]any)
			if !ok {
				return nil, false
			}
			current, ok = object[key]
			if !ok {
				return nil, false
			}
			index = end
		}
	}
	return current, true
}

// ParseProbeExpiry 按 rfc3339 / unix / unix_ms 格式解析会话到期时间。
func ParseProbeExpiry(value any, format string) (time.Time, error) {
	switch format {
	case "unix", "unix_ms":
		number, ok := value.(json.Number)
		if !ok {
			return time.Time{}, errors.New("到期时间不是数字")
		}
		seconds, err := number.Int64()
		if err != nil {
			return time.Time{}, err
		}
		if format == "unix_ms" {
			return time.UnixMilli(seconds), nil
		}
		return time.Unix(seconds, 0), nil
	case "rfc3339", "":
		str, ok := value.(string)
		if !ok {
			return time.Time{}, errors.New("到期时间不是字符串")
		}
		return time.Parse(time.RFC3339, strings.TrimSpace(str))
	default:
		return time.Time{}, errors.New("可信会话探针到期时间格式无效")
	}
}

func jsonScalarText(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case json.Number:
		return typed.String()
	}
	return ""
}

func probeOptionalString(document any, path string, limit int) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	value, ok := LookupJSONPath(document, path)
	if !ok {
		return ""
	}
	return truncateRunes(strings.TrimSpace(jsonScalarText(value)), limit)
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}
