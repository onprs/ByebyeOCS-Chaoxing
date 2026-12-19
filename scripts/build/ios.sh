#!/usr/bin/env bash
# 构建 iOS 原生 XCFramework（gomobile bind）并导出外置字形参考库。
#
# 前置公开工具要求（需在 macOS 执行）：
#   - Go 1.26+
#   - Xcode 及命令行工具（xcodebuild）
#   - gomobile（go install golang.org/x/mobile/cmd/gomobile@latest && gomobile init）
#
# 用法：
#   ./scripts/build/ios.sh [输出目录，默认 dist/ios]
# 环境变量：
#   IOS_TARGETS   gomobile 目标列表（默认 ios）
#   IOS_VERSION   最低 iOS 部署版本（默认 13.0）
#   OBJC_PREFIX   Objective-C/Swift 类型前缀（默认 Chaoxing）

set -euo pipefail

if [ "$(uname -s)" != "Darwin" ]; then
  echo "构建 iOS XCFramework 需要在 macOS（Darwin）环境并安装 Xcode 后执行" >&2
  exit 1
fi

if ! command -v xcodebuild >/dev/null 2>&1; then
  echo "未找到 xcodebuild，请先安装 Xcode 并执行 xcode-select --install" >&2
  exit 1
fi

if ! command -v gomobile >/dev/null 2>&1; then
  echo "未找到 gomobile，请先执行：go install golang.org/x/mobile/cmd/gomobile@latest && gomobile init" >&2
  exit 1
fi

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
OUT_DIR="${1:-$ROOT_DIR/dist/ios}"
IOS_TARGETS="${IOS_TARGETS:-ios}"
IOS_VERSION="${IOS_VERSION:-13.0}"
OBJC_PREFIX="${OBJC_PREFIX:-Chaoxing}"

mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"

echo "正在构建 iOS XCFramework（targets=${IOS_TARGETS}，iOS ${IOS_VERSION}+，外置字形参考库模式）..."
(
  cd "$ROOT_DIR"
  gomobile bind \
    -v \
    -target="$IOS_TARGETS" \
    -iosversion="$IOS_VERSION" \
    -prefix="$OBJC_PREFIX" \
    -tags="secretfont_external" \
    -ldflags="-s -w" \
    -o "$OUT_DIR/Chaoxing.xcframework" \
    ./mobile
)

cp "$ROOT_DIR/internal/secretfont/secretfont_reference.bin.gz" "$OUT_DIR/secretfont_reference.bin.gz"
cp "$ROOT_DIR/schema/bridge-v1.schema.json" "$OUT_DIR/bridge-v1.schema.json"

echo "构建完成："
echo "  XCFramework: $OUT_DIR/Chaoxing.xcframework"
echo "  参考库:      $OUT_DIR/secretfont_reference.bin.gz（随 App Bundle 打包或按需下载）"
echo "  契约文档:    $OUT_DIR/bridge-v1.schema.json"
