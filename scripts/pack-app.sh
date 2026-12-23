#!/usr/bin/env bash
# 将应用目录打包为 .opkg（tar.gz），manifest.json 位于包根。
# 用法：scripts/pack-app.sh <app-dir> <output.opkg>
# 排除 .git、node_modules、frontend/node_modules、dist、.ffos-dev、*.opkg、
# 本机凭据 fnos.host 以及本地开发/流程目录 .claude、.doc-kit、.superpowers；
# 拒绝未构建的服务占位符。
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "用法：$0 <app-dir> <output.opkg>" >&2
  exit 1
fi

APP_DIR="$1"
OUTPUT="$2"

if [ ! -d "$APP_DIR" ]; then
  echo "错误：应用目录不存在：$APP_DIR" >&2
  exit 1
fi
if [ ! -f "$APP_DIR/manifest.json" ]; then
  echo "错误：应用目录缺少 manifest.json：$APP_DIR" >&2
  exit 1
fi
if [ -f "$APP_DIR/bin/server" ] && grep -q "ffos-app-unbuilt-placeholder" "$APP_DIR/bin/server" 2>/dev/null; then
  echo "错误：bin/server 尚未构建，请先执行 make build" >&2
  exit 1
fi

OUT_DIR="$(dirname "$OUTPUT")"
mkdir -p "$OUT_DIR"
OUT_ABS="$(cd "$OUT_DIR" && pwd)/$(basename "$OUTPUT")"

(
  cd "$APP_DIR"
  shopt -s dotglob nullglob
  entries=(*)
  if [ "${#entries[@]}" -eq 0 ]; then
    echo "错误：应用目录为空：$APP_DIR" >&2
    exit 1
  fi
  # 排除依赖目录、本机凭据与本地流程目录，确保包内不含开发期敏感内容。
  tar -czf "$OUT_ABS" \
    --exclude='.git' --exclude='node_modules' --exclude='frontend/node_modules' \
    --exclude='dist' --exclude='.ffos-dev' --exclude='*.opkg' \
    --exclude='fnos.host' --exclude='.claude' --exclude='.doc-kit' --exclude='.superpowers' \
    -- "${entries[@]}"
)

echo "已生成应用包：$OUTPUT"
