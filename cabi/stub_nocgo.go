//go:build !cgo

// Package main 在未启用 cgo 的构建环境下提供空入口占位，
// 确保无 C 编译器环境执行 `CGO_ENABLED=0 go build ./...` 时不受影响。
package main

func main() {}
