#!/usr/bin/env sh
# 拉取 KubeZhiwei 嵌入式中间件子 Chart（PostgreSQL / Valkey / RustFS）固定版本镜像并打包为离线 tar.gz。
# 镜像清单直接从 deploy/helm/kubea/charts/*/values.yaml 解析（scripts/helm-images.mjs），保证与 Chart 锁步。
#
# 用法:
#   scripts/build-deps-images.sh <amd|arm> [registry|--upstream]
# 示例:
#   scripts/build-deps-images.sh amd                              # → dist/kubea-deps-images-amd64.tar.gz（默认 ghcr.io/yunzck8s）
#   scripts/build-deps-images.sh arm registry.example.com/kubea
#   scripts/build-deps-images.sh amd --upstream                   # 保留上游原始镜像名（global.imageRegistry=""）
set -eu

ARCH="${1:-}"
REG_ARG="${2:-ghcr.io/yunzck8s}"

usage() {
  echo "用法: $0 <amd|arm> [registry|--upstream]" >&2
  exit 1
}

case "$ARCH" in
  amd) PLATFORM="linux/amd64" ;;
  arm) PLATFORM="linux/arm64" ;;
  *)   usage ;;
esac

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OUT_DIR="$ROOT/dist"
OUT="$OUT_DIR/kubea-deps-images-${ARCH}64.tar.gz"
mkdir -p "$OUT_DIR"

if [ "$REG_ARG" = "--upstream" ] || [ -z "$REG_ARG" ]; then
  REG_FLAG="--upstream"
else
  REG_FLAG="--registry=$REG_ARG"
fi

IMAGES_TSV="$(node "$ROOT/scripts/helm-images.mjs" --format=tsv "$REG_FLAG")"
SAVE_LIST=""

printf '%s\n' "$IMAGES_TSV" | while IFS="$(printf '\t')" read -r chart src dst; do
  [ -z "$src" ] && continue
  echo "↓ [$chart] 拉取 $src ($PLATFORM) ..."
  docker pull --platform "$PLATFORM" "$src"
  if [ "$src" != "$dst" ]; then
    echo "  标记 -> $dst"
    docker tag "$src" "$dst"
  fi
done

for target in $(node "$ROOT/scripts/helm-images.mjs" --format=list "$REG_FLAG"); do
  SAVE_LIST="$SAVE_LIST $target"
done

TMP_TAR="$OUT.tmp.tar"
trap 'rm -f "$TMP_TAR"' EXIT INT TERM

echo "⇢ 打包中间件镜像到 $OUT ..."
# shellcheck disable=SC2086
docker save -o "$TMP_TAR" $SAVE_LIST
gzip -c "$TMP_TAR" > "$OUT"
rm -f "$TMP_TAR"

echo "✔ 完成: $OUT ($(du -h "$OUT" | cut -f1))"
echo "  目标机器加载: docker load -i $(basename "$OUT")"
