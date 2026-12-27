# ==================== Arthas 预置包阶段 ====================
# 下载官方 arthas-bin.zip 并转换为 kubea 约定的 arthas-<version>.tar.gz
# （容器普遍自带 tar、未必有 unzip，故统一转成 tar.gz；见 arthas/README.md）
# 构建阶段一律跑宿主机原生架构（--platform=$BUILDPLATFORM）：产物与目标架构无关，
# 避免交叉构建时 QEMU 模拟拖慢；go 阶段用 GOARCH 原生交叉编译（见 builder 阶段）
FROM --platform=$BUILDPLATFORM alpine:3.19 AS arthas
ARG ARTHAS_VERSION=4.3.4
RUN apk add --no-cache curl unzip
WORKDIR /arthas-build
RUN curl -fsSL -o arthas-bin.zip \
        "https://github.com/alibaba/arthas/releases/download/arthas-all-${ARTHAS_VERSION}/arthas-bin.zip" \
    && mkdir -p pkg out \
    && unzip -q arthas-bin.zip -d pkg \
    && tar -czf "out/arthas-${ARTHAS_VERSION}.tar.gz" -C pkg . \
    && rm -rf arthas-bin.zip pkg

# ==================== 前端构建阶段 ====================
FROM --platform=$BUILDPLATFORM node:22-alpine AS web-builder
WORKDIR /app/web
COPY web/package.json web/package-lock.json* ./
RUN npm ci
COPY web/ .
RUN npm run build

# ==================== 构建阶段 ====================
FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS builder

# 安装构建依赖
RUN apk add --no-cache git ca-certificates tzdata

# 设置工作目录
WORKDIR /app

# 复制 go mod 文件
COPY go.mod go.sum ./

# 下载依赖（利用 Docker 缓存层）
ARG GOPROXY=https://goproxy.cn,https://proxy.golang.org,direct
RUN GOPROXY="${GOPROXY}" NO_PROXY="${NO_PROXY:+$NO_PROXY,}goproxy.cn,sum.golang.google.cn" no_proxy="${no_proxy:+$no_proxy,}goproxy.cn,sum.golang.google.cn" go mod download

# 复制源代码
COPY . .

# 复制前端构建产物（供 -tags embed_ui 内嵌）
COPY --from=web-builder /app/web/dist ./web/dist

# 构建二进制文件
# - -tags embed_ui: 关键！启用 web/ui_embed.go，把 web/dist 内嵌进二进制（否则 /ui 返回 503）
# - CGO_ENABLED=0: 禁用 CGO，生成静态链接的二进制文件（交叉编译零成本的前提）
# - GOOS/GOARCH=$TARGET*: buildx 注入的目标平台，Go 原生交叉编译（builder 阶段跑宿主机
#   原生架构，不吃 QEMU 模拟）；本地非 buildx 构建时为目标机默认值，行为与原来一致
# - -ldflags="-s -w": 去除调试信息，减小二进制大小
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -tags embed_ui -ldflags="-s -w" -o /kubea-server .

# ==================== 运行阶段 ====================
FROM alpine:3.19

# 安装运行时依赖
RUN apk add --no-cache ca-certificates tzdata

# 设置时区
ENV TZ=Asia/Shanghai
RUN ln -snf /usr/share/zoneinfo/$TZ /etc/localtime && echo $TZ > /etc/timezone

# 创建必要的目录
RUN mkdir -p /app /app/arthas /root/.kube /deployment/deploy/events /tmp

# 设置工作目录
WORKDIR /app

# 从构建阶段复制二进制文件
COPY --from=builder /kubea-server /app/kubea-server

# 预置 Arthas 包（KUBEA_ARTHAS_DIR 默认 ./arthas，即 /app/arthas）
COPY --from=arthas /arthas-build/out/ /app/arthas/

# AI agent 诊断手册（agent.skills_dir 默认 ./skills）
COPY --from=builder /app/skills /app/skills

# 复制默认配置文件（运行时可以通过 volume 覆盖）
COPY config.yaml /app/config.yaml

# 设置权限
RUN chmod +x /app/kubea-server

# 暴露端口
# API 端口（Pod 终端 WebSocket /ws 与此合用同一端口）
EXPOSE 19090
# Webhook 端口
EXPOSE 19191

# 健康检查
HEALTHCHECK --interval=30s --timeout=10s --start-period=10s --retries=3 \
    CMD wget --no-verbose --tries=1 --spider http://localhost:19090/testapi || exit 1

# 设置环境变量默认值
ENV KUBEA_LISTEN_ADDR="0.0.0.0:19090" \
    KUBEA_IN_CLUSTER="false" \
    KUBEA_ARTHAS_DIR="/app/arthas"

# 启动命令
ENTRYPOINT ["/app/kubea-server"]
CMD ["-config", "/app/config.yaml"]
