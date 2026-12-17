// Package testhook 仅在模块内部用于隔离测试接入受控本地 TLS 服务，
// 避免在生产 Options 中导出 AllowPrivateNetworks 或自定义 HTTP 客户端入口。
package testhook

import "net/http"

// HTTPOverrides 仅由 chaoxingtest 子包注入。
type HTTPOverrides struct {
	AllowPrivateNetworks bool
	NewClient            func(jar http.CookieJar) *http.Client
}

var (
	NewPlatformWithHTTP     func(options any, overrides HTTPOverrides) (any, error)
	NewHTTPExecutorWithHTTP func(options any, overrides HTTPOverrides) (any, error)
	NewVerifierWithHTTP     func(options any, overrides HTTPOverrides) (any, error)
	NewJSONProbeWithHTTP    func(options any, overrides HTTPOverrides) (any, error)
	NewProfileProbeWithHTTP func(options any, overrides HTTPOverrides) (any, error)
	EncodeSessionForTest    func(session any) ([]byte, error)
)
