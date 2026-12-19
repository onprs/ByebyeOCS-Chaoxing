// Package chaoxingtest 提供面向 Go 集成测试的便捷构造辅助，
// 快速将 httptest.NewTLSServer 接入 chaoxing.Client。
package chaoxingtest

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
)

// NewClient 基于指定 httptest.NewTLSServer 构造允许访问本地测试服务的统一客户端。
func NewClient(tb testing.TB, options chaoxing.ClientOptions, server *httptest.Server) (*chaoxing.Client, error) {
	tb.Helper()
	options.Network.AllowPrivateNetworks = true
	if server != nil {
		if parsed, err := url.Parse(server.URL); err == nil && len(options.Network.AllowedHosts) == 0 {
			options.Network.AllowedHosts = []string{parsed.Hostname()}
		}
		if options.Transport == nil {
			options.Transport = chaoxing.NewNetHTTPTransport(server.Client())
		}
	}
	return chaoxing.NewClient(options)
}

// NewClientWithHTTPClient 使用自定义 *http.Client 构造允许访问私网/回环地址的测试客户端。
func NewClientWithHTTPClient(tb testing.TB, options chaoxing.ClientOptions, httpClient *http.Client) (*chaoxing.Client, error) {
	tb.Helper()
	options.Network.AllowPrivateNetworks = true
	if httpClient != nil && options.Transport == nil {
		options.Transport = chaoxing.NewNetHTTPTransport(httpClient)
	}
	return chaoxing.NewClient(options)
}

// EncodeSession 将合成测试会话编码为 JSON 字节流。
func EncodeSession(tb testing.TB, session chaoxing.Session) []byte {
	tb.Helper()
	raw, err := chaoxing.EncodeSession(session)
	if err != nil {
		tb.Fatalf("编码测试会话失败: %v", err)
	}
	return raw
}
