//go:build secretfont_external

package secretfont

// 移动端或轻量构建（-tags secretfont_external）不内置 14MB 字形参考库，
// 由宿主应用按需从外部文件或 APK assets 加载并传入 LoadReference / SetDefaultReference。
var secretReferenceData []byte
