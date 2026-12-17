// Package chaoxingtest 提供面向下游集成测试的隔离构造辅助，
// 允许在测试中接入 httptest.NewTLSServer 而不向生产配置暴露私网或自定义客户端开关。
package chaoxingtest

import (
	"net/http"
	"testing"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
	"github.com/onprs/ByebyeOCS-Chaoxing/internal/testhook"
)

// ClientFactory 构造带独立 CookieJar 的隔离测试 HTTP 客户端。
type ClientFactory func(jar http.CookieJar) *http.Client

// NewPlatform 创建允许访问本地隔离测试服务的 Platform，仅限测试使用。
func NewPlatform(tb testing.TB, options chaoxing.Options, newClient ClientFactory) (*chaoxing.Platform, error) {
	tb.Helper()
	instance, err := testhook.NewPlatformWithHTTP(options, testhook.HTTPOverrides{
		AllowPrivateNetworks: true,
		NewClient:            newClient,
	})
	if err != nil {
		return nil, err
	}
	return instance.(*chaoxing.Platform), nil
}

// NewHTTPExecutor 创建允许访问本地隔离测试服务的 HTTPExecutor，仅限测试使用。
func NewHTTPExecutor(tb testing.TB, options chaoxing.HTTPExecutorOptions, newClient ClientFactory) (*chaoxing.HTTPExecutor, error) {
	tb.Helper()
	instance, err := testhook.NewHTTPExecutorWithHTTP(options, testhook.HTTPOverrides{
		AllowPrivateNetworks: true,
		NewClient:            newClient,
	})
	if err != nil {
		return nil, err
	}
	return instance.(*chaoxing.HTTPExecutor), nil
}

// NewVerifier 创建允许访问本地隔离测试服务的 Verifier，仅限测试使用。
func NewVerifier(tb testing.TB, options chaoxing.VerifierOptions, newClient ClientFactory) (*chaoxing.Verifier, error) {
	tb.Helper()
	instance, err := testhook.NewVerifierWithHTTP(options, testhook.HTTPOverrides{
		AllowPrivateNetworks: true,
		NewClient:            newClient,
	})
	if err != nil {
		return nil, err
	}
	return instance.(*chaoxing.Verifier), nil
}

// NewJSONSubjectProbe 创建允许访问本地隔离测试服务的 JSONSubjectProbe，仅限测试使用。
func NewJSONSubjectProbe(tb testing.TB, options chaoxing.JSONProbeOptions, newClient ClientFactory) (*chaoxing.JSONSubjectProbe, error) {
	tb.Helper()
	instance, err := testhook.NewJSONProbeWithHTTP(options, testhook.HTTPOverrides{
		AllowPrivateNetworks: true,
		NewClient:            newClient,
	})
	if err != nil {
		return nil, err
	}
	return instance.(*chaoxing.JSONSubjectProbe), nil
}

// NewProfileSubjectProbe 创建允许访问本地隔离测试服务的 ProfileSubjectProbe，仅限测试使用。
func NewProfileSubjectProbe(tb testing.TB, options chaoxing.ProfileProbeOptions, newClient ClientFactory) (*chaoxing.ProfileSubjectProbe, error) {
	tb.Helper()
	instance, err := testhook.NewProfileProbeWithHTTP(options, testhook.HTTPOverrides{
		AllowPrivateNetworks: true,
		NewClient:            newClient,
	})
	if err != nil {
		return nil, err
	}
	return instance.(*chaoxing.ProfileSubjectProbe), nil
}

// EncodeSession 将合成测试会话编码为 JSON 字节流，仅限测试使用。
func EncodeSession(tb testing.TB, session chaoxing.Session) []byte {
	tb.Helper()
	raw, err := testhook.EncodeSessionForTest(session)
	if err != nil {
		tb.Fatalf("编码测试会话失败: %v", err)
	}
	return raw
}
