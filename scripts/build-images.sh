#!/usr/bin/env sh
# 构建 kubea-server（默认连同 kubea-agent-sidecar）镜像，并 docker save 打包为一个 tar.gz。
# 用于交叉构建后离线分发：目标机器 docker load 即可，镜像地址由部署程序按需改写。
# 若需一并打包嵌入式中间件子 Chart（PostgreSQL / Valkey / RustFS）离线镜像，请另行执行 scripts/build-deps-images.sh。
#
# 用法:
#   scripts/build-images.sh <amd|arm> <tag> [--no-agent]
# 示例:
#   scripts/build-images.sh amd 3.0.0.2              # → dist/kubea-images-3.0.0.2-amd64.tar.gz（含 sidecar）
#   scripts/build-images.sh arm 3.0.0.2              # → dist/kubea-images-3.0.0.2-arm64.tar.gz（含 sidecar）
#   scripts/build-images.sh amd 3.0.0.2 --no-agent   # 只构建 kubea-server，不含 sidecar
set -eu

ARCH="${1:-}"
TAG="${2:-}"
OPT="${3:-}"

usage() {
  echo "用法: $0 <amd|arm> <tag> [--no-agent]" >&2
  exit 1
}

case "$ARCH" in
  amd) PLATFORM="linux/amd64" ;;
  arm) PLATFORM="linux/arm64" ;;
  *)   usage ;;
esac
[ -z "$TAG" ] && usage

WITH_AGENT=1
case "$OPT" in
  "")           ;;
  --no-agent)   WITH_AGENT=0 ;;
  *)            usage ;;
esac

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
REGISTRY="${IMAGE_REGISTRY:-ghcr.io/yunzck8s}"
REGISTRY="${REGISTRY%/}"
SERVER_IMG="$REGISTRY/kubea:$TAG"
SIDECAR_IMG="$REGISTRY/kubea-agent-sidecar:$TAG"

OUT_DIR="$ROOT/dist"
OUT="$OUT_DIR/kubea-images-$TAG-${ARCH}64.tar.gz"
mkdir -p "$OUT_DIR"

if [ "$WITH_AGENT" -eq 1 ]; then
  echo "↓ [1/2] 构建 kubea-server ($PLATFORM) ..."
  docker build --platform "$PLATFORM" -t "$SERVER_IMG" "$ROOT"

  echo "↓ [2/2] 构建 kubea-agent-sidecar ($PLATFORM) ..."
  docker build --platform "$PLATFORM" -t "$SIDECAR_IMG" "$ROOT/agent-sidecar"

  echo "⇢ 打包两个镜像到 $OUT ..."
  docker save "$SERVER_IMG" "$SIDECAR_IMG" | gzip > "$OUT"
else
  echo "↓ 构建 kubea-server ($PLATFORM)（--no-agent，跳过 sidecar） ..."
  docker build --platform "$PLATFORM" -t "$SERVER_IMG" "$ROOT"

  echo "⇢ 打包 kubea-server 镜像到 $OUT ..."
  docker save "$SERVER_IMG" | gzip > "$OUT"
fi

echo "✔ 完成: $OUT ($(du -h "$OUT" | cut -f1))"
echo "  目标机器加载: docker load -i $(basename "$OUT")"
echo "  离线 Helm 部署: helm upgrade --install kubea deploy/helm/kubea -f deploy/helm/kubea/examples/values-offline.yaml --set global.imageRegistry=$REGISTRY --set server.image.tag=$TAG --set sidecar.image.tag=$TAG"
