package secretfont

import (
	"bytes"
	"compress/gzip"
	"io"
	"sync"
)

var (
	secretFeatureOnce  sync.Once
	secretFeatureCache *secretFeatureTable
)

// secretFeatures 返回兜底特征表；未启用 secretfont_legacy 构建标签或数据不可用时返回 nil。
func secretFeatures() *secretFeatureTable {
	secretFeatureOnce.Do(func() {
		if len(secretFeatureData) == 0 {
			return
		}
		reader, err := gzip.NewReader(bytes.NewReader(secretFeatureData))
		if err != nil {
			return
		}
		payload, err := io.ReadAll(reader)
		if err != nil {
			return
		}
		table, err := parseSecretFeatureTable(payload)
		if err != nil {
			return
		}
		secretFeatureCache = table
	})
	return secretFeatureCache
}
