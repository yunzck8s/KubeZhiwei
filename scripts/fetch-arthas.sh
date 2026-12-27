#!/usr/bin/env sh
# 下载官方 arthas-bin.zip 并转换为 kubea 约定的 arthas-<version>.tar.gz，放入预置目录。
# 供本地（非容器）运行 kubea 时填充 Arthas 预置包；镜像构建由 Dockerfile 的 arthas 阶段完成。
#
# 用法:
#   scripts/fetch-arthas.sh [version]        # 默认 4.3.4
#   KUBEA_ARTHAS_DIR=/data/arthas scripts/fetch-arthas.sh 4.3.4
set -eu

VERSION="${1:-4.3.4}"
DEST="${KUBEA_ARTHAS_DIR:-./arthas}"
URL="https://github.com/alibaba/arthas/releases/download/arthas-all-${VERSION}/arthas-bin.zip"

mkdir -p "$DEST"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

echo "↓ 下载 Arthas ${VERSION} ..."
curl -fsSL -o "$TMP/arthas-bin.zip" "$URL"

echo "↻ 转换为 arthas-${VERSION}.tar.gz ..."
mkdir -p "$TMP/pkg"
unzip -q "$TMP/arthas-bin.zip" -d "$TMP/pkg"
tar -czf "$DEST/arthas-${VERSION}.tar.gz" -C "$TMP/pkg" .

echo "✔ 已写入 $DEST/arthas-${VERSION}.tar.gz"
