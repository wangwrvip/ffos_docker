#!/usr/bin/env bash
# 将应用运行所需文件打包为 .opkg（tar.gz），manifest.json 位于包根。
# 只打包运行时白名单：manifest.json、可选 app-key.json / icon.svg、bin/server、ui/；
# 源码、文档、工具、测试、构建脚本、本机凭据与本地开发目录不会进入安装包。
# 用法：scripts/pack-app.sh <app-dir> <output.opkg>
# 退出码：0 成功；1 参数错误、目录/清单/服务/前端产物缺失或打包失败。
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
# 服务应用必须已构建出真实二进制，拒绝未构建的占位脚本。
if [ ! -f "$APP_DIR/bin/server" ]; then
  echo "错误：缺少 bin/server，请先执行 make build" >&2
  exit 1
fi
if grep -q "ffos-app-unbuilt-placeholder" "$APP_DIR/bin/server" 2>/dev/null; then
  echo "错误：bin/server 尚未构建，请先执行 make build" >&2
  exit 1
fi
# 前端构建产物目录必须存在；Go 后端托管其静态资源。
if [ ! -d "$APP_DIR/ui" ]; then
  echo "错误：应用目录缺少 ui 目录，请先执行 make web-build" >&2
  exit 1
fi

OUT_DIR="$(dirname "$OUTPUT")"
mkdir -p "$OUT_DIR"
OUT_ABS="$(cd "$OUT_DIR" && pwd)/$(basename "$OUTPUT")"

(
  cd "$APP_DIR"
  # 运行必需文件白名单；app-key.json 与 icon.svg 存在时才打入。
  entries=(manifest.json bin/server ui)
  if [ -f app-key.json ]; then
    entries+=(app-key.json)
  fi
  if [ -f icon.svg ]; then
    entries+=(icon.svg)
  fi
  tar -czf "$OUT_ABS" -- "${entries[@]}"
)

echo "已生成应用包：$OUTPUT"
