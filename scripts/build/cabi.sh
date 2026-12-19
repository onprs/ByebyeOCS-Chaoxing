#!/usr/bin/env bash
# 构建 C-ABI 共享库（libchaoxing.so / libchaoxing.dylib）与配套 C 头文件。
#
# 前置公开工具要求：Go 1.26+、C 编译器（gcc 或 clang）。
#
# 用法：
#   ./scripts/build/cabi.sh [输出目录，默认 dist/cabi]
# 环境变量：
#   SECRETFONT_EXTERNAL=1   启用 -tags secretfont_external 剥离 14MB 内置字形参考库（默认 0）
#   ANDROID_16KB_ALIGN=1    附加 -Wl,-z,max-page-size=16384 链接标志（交叉编译 Android .so 时使用）

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
OUT_DIR="${1:-$ROOT_DIR/dist/cabi}"
SECRETFONT_EXTERNAL="${SECRETFONT_EXTERNAL:-0}"
ANDROID_16KB_ALIGN="${ANDROID_16KB_ALIGN:-0}"

mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"

OS_NAME="$(uname -s)"
case "$OS_NAME" in
  Darwin)
    EXT="dylib"
    ;;
  MINGW*|MSYS*|CYGWIN*)
    echo "检测到 Windows Unix 模拟环境（$OS_NAME），请改用 PowerShell 执行 scripts/build/cabi.ps1 构建 chaoxing.dll" >&2
    exit 1
    ;;
  *)
    EXT="so"
    ;;
esac

BUILD_ARGS=(-buildmode=c-shared -ldflags="-s -w")
if [ "$SECRETFONT_EXTERNAL" = "1" ]; then
  BUILD_ARGS+=(-tags "secretfont_external")
fi
if [ "$ANDROID_16KB_ALIGN" = "1" ]; then
  export CGO_LDFLAGS="${CGO_LDFLAGS:+$CGO_LDFLAGS }-Wl,-z,max-page-size=16384"
fi

(
  cd "$ROOT_DIR"
  CGO_ENABLED=1 go build "${BUILD_ARGS[@]}" -o "$OUT_DIR/libchaoxing.$EXT" ./cabi
)

cp "$ROOT_DIR/schema/bridge-v1.schema.json" "$OUT_DIR/bridge-v1.schema.json"
if [ "$SECRETFONT_EXTERNAL" = "1" ]; then
  cp "$ROOT_DIR/internal/secretfont/secretfont_reference.bin.gz" "$OUT_DIR/secretfont_reference.bin.gz"
fi

echo "构建完成："
echo "  动态库: $OUT_DIR/libchaoxing.$EXT"
echo "  头文件: $OUT_DIR/libchaoxing.h"
echo "  契约:   $OUT_DIR/bridge-v1.schema.json"
