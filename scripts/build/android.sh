#!/usr/bin/env bash
# 构建 Android 原生 AAR（gomobile bind）并导出外置字形参考库，默认启用 16KB 内存页对齐（Android 15+）。
#
# 前置公开工具要求：
#   - Go 1.26+
#   - gomobile（go install golang.org/x/mobile/cmd/gomobile@latest && gomobile init）
#   - Android SDK 与 Android NDK r28+（需支持 -Wl,-z,max-page-size=16384）
#
# 用法：
#   ./scripts/build/android.sh [输出目录，默认 dist/android]

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
OUT_DIR="${1:-$ROOT_DIR/dist/android}"
ANDROID_API="${ANDROID_API:-21}"
JAVA_PKG="${JAVA_PKG:-com.byebyeocs.chaoxing}"
ANDROID_TARGETS="${ANDROID_TARGETS:-android/arm64,android/arm,android/amd64}"

if ! command -v gomobile >/dev/null 2>&1; then
  echo "未找到 gomobile，请先执行：go install golang.org/x/mobile/cmd/gomobile@latest && gomobile init" >&2
  exit 1
fi

mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"

export CGO_LDFLAGS="${CGO_LDFLAGS:+$CGO_LDFLAGS }-Wl,-z,max-page-size=16384"

echo "正在构建 Android AAR（API ${ANDROID_API}，targets=${ANDROID_TARGETS}，外置字形参考库模式）..."
(
  cd "$ROOT_DIR"
  gomobile bind \
    -v \
    -target="$ANDROID_TARGETS" \
    -androidapi="$ANDROID_API" \
    -javapkg="$JAVA_PKG" \
    -tags="secretfont_external" \
    -ldflags="-s -w" \
    -o "$OUT_DIR/chaoxing.aar" \
    ./mobile
)

cp "$ROOT_DIR/internal/secretfont/secretfont_reference.bin.gz" "$OUT_DIR/secretfont_reference.bin.gz"
cp "$ROOT_DIR/schema/bridge-v1.schema.json" "$OUT_DIR/bridge-v1.schema.json"

# 校验 64 位 .so 是否满足 Android 15+ 16KB ELF LOAD 段页对齐（Align 0x4000）。
READELF_BIN=""
if command -v llvm-readelf >/dev/null 2>&1; then
  READELF_BIN="llvm-readelf"
elif command -v readelf >/dev/null 2>&1; then
  READELF_BIN="readelf"
fi

if [ -n "$READELF_BIN" ] && command -v unzip >/dev/null 2>&1; then
  TMP_CHECK="$(mktemp -d)"
  trap 'rm -rf "$TMP_CHECK"' EXIT
  unzip -q "$OUT_DIR/chaoxing.aar" 'jni/arm64-v8a/*.so' 'jni/x86_64/*.so' -d "$TMP_CHECK" 2>/dev/null || true
  CHECKED_SO=0
  while IFS= read -r -d '' sofile; do
    CHECKED_SO=$((CHECKED_SO + 1))
    if ! "$READELF_BIN" -lW "$sofile" | awk '
      function parse_num(s,    val, i, ch, d) {
        s = tolower(s)
        if (substr(s, 1, 2) == "0x") {
          val = 0
          for (i = 3; i <= length(s); i++) {
            ch = substr(s, i, 1)
            d = index("0123456789abcdef", ch) - 1
            if (d < 0) return -1
            val = val * 16 + d
          }
          return val
        }
        if (s ~ /^[0-9]+$/) return s + 0
        return -1
      }
      $1 == "LOAD" {
        loads++
        off = parse_num($2)
        vaddr = parse_num($3)
        align = parse_num($NF)
        if (off < 0 || vaddr < 0 || align < 16384 || (align % 16384) != 0) {
          bad = 1
        }
        if ((off % 16384) != (vaddr % 16384)) {
          bad = 1
        }
      }
      END {
        if (loads == 0 || bad) exit 1
      }
    '; then
      echo "错误：$sofile 的 LOAD 段对齐未满足 16KB 页对齐要求，请确认使用 Android NDK r28+" >&2
      exit 1
    fi
    echo "16KB 页对齐校验通过：$sofile"
  done < <(find "$TMP_CHECK" -name '*.so' -print0)
  if [[ ",$ANDROID_TARGETS," == *",android/arm64,"* || ",$ANDROID_TARGETS," == *",android/amd64,"* || ",$ANDROID_TARGETS," == *",android,"* ]]; then
    if [ "$CHECKED_SO" -eq 0 ]; then
      echo "错误：未在 $OUT_DIR/chaoxing.aar 中发现 64 位原生库（jni/arm64-v8a 或 jni/x86_64），无法验证 16KB 页对齐" >&2
      exit 1
    fi
  fi
fi

echo "构建完成："
echo "  AAR:      $OUT_DIR/chaoxing.aar"
echo "  参考库:   $OUT_DIR/secretfont_reference.bin.gz（放入 APK assets/ 或按需下载）"
echo "  契约文档: $OUT_DIR/bridge-v1.schema.json"
