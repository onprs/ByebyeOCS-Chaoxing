//go:build secretfont_legacy

package secretfont

import _ "embed"

// 历史形状兜底特征表仅在显式启用 secretfont_legacy 构建标签时内置，不进入默认正式产物。
//
//go:embed secretfont_features.bin.gz
var secretFeatureData []byte
