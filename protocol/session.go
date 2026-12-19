package protocol

import (
	"encoding/json"
	"strings"
)

const maxSessionBytes = 256 * 1024

// Clone 深拷贝会话，避免调用方修改切片影响内部状态。
func (s Session) Clone() Session {
	cp := s
	if len(s.Cookies) > 0 {
		cp.Cookies = make([]Cookie, len(s.Cookies))
		copy(cp.Cookies, s.Cookies)
	}
	return cp
}

// ValidateSession 校验会话授权标记、客户端上下文与全部 Cookie 的合法性。
func ValidateSession(session Session) error {
	if !session.Authorized || strings.TrimSpace(session.UserAgent) == "" || len(session.Cookies) == 0 {
		return Fail(FailureIdentityInvalid, CodeSessionInvalid, "平台会话缺少授权标记或客户端上下文")
	}
	if len(session.UserAgent) > 512 {
		return Fail(FailureIdentityInvalid, CodeSessionInvalid, "平台会话客户端上下文无效")
	}
	for _, cookie := range session.Cookies {
		if !ValidCookie(cookie) {
			return Fail(FailureIdentityInvalid, CodeSessionInvalid, "平台会话包含无效 Cookie")
		}
	}
	return nil
}

// ValidCookie 校菜单条 Cookie 名称、值与域名是否存在控制字符或越界。
func ValidCookie(cookie Cookie) bool {
	if cookie.Name == "" || len(cookie.Name) > 128 || len(cookie.Value) > 8192 {
		return false
	}
	for _, r := range cookie.Name + cookie.Value + cookie.Domain + cookie.Path {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	domain := strings.TrimPrefix(strings.ToLower(cookie.Domain), ".")
	return domain != ""
}

// EncodeSession 校验并将平台会话编码为标准 JSON 字节流。
// 供外部编程体系在自定义登录（如扫码登录、浏览器导入）后构造受校验会话。
func EncodeSession(session Session) ([]byte, error) {
	if err := ValidateSession(session); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(session)
	if err != nil {
		return nil, Fail(FailurePermanent, CodeSessionInvalid, "无法编码平台会话")
	}
	if len(raw) > maxSessionBytes {
		return nil, Fail(FailureIdentityInvalid, CodeSessionInvalid, "平台会话体积超出限制")
	}
	return raw, nil
}

// DecodeSession 解析并严格校验序列化的平台会话字节流。
func DecodeSession(raw []byte) (Session, error) {
	if len(raw) == 0 || len(raw) > maxSessionBytes {
		return Session{}, Fail(FailureIdentityInvalid, CodeSessionInvalid, "平台会话为空或过大")
	}
	var session Session
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&session); err != nil {
		return Session{}, Fail(FailureIdentityInvalid, CodeSessionInvalid, "平台会话格式无效")
	}
	if err := ValidateSession(session); err != nil {
		return Session{}, err
	}
	return session, nil
}
