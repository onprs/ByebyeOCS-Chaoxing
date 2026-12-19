//go:build !secretfont_external

package secretfont

import _ "embed"

// 参考数据由原版字体自动生成，不含课程内容或人工识字标签。
// 来源、校验值与重建方式见 docs/development/secretfont-index.md。
//
//go:embed secretfont_reference.bin.gz
var secretReferenceData []byte
