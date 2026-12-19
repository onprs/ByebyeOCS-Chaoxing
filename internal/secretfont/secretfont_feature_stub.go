//go:build !secretfont_legacy

package secretfont

// 默认构建不嵌入仅用于历史诊断的特征表，减少桌面与移动端产物体积。
var secretFeatureData []byte
