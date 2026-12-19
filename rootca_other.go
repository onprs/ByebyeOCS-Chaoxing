//go:build !android

package chaoxing

import (
	"crypto/tls"
	"crypto/x509"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

func buildTLSConfig(extraPEMs []string) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if len(extraPEMs) == 0 {
		return cfg, nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	for _, pemData := range extraPEMs {
		if pemData == "" {
			continue
		}
		if !pool.AppendCertsFromPEM([]byte(pemData)) {
			return nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "附加根证书 PEM 格式无效")
		}
	}
	cfg.RootCAs = pool
	return cfg, nil
}
