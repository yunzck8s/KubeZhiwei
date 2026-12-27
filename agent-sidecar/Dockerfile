# KubeZhiwei AI agent sidecar 镜像（Node，Pi Agent 运行时）
# 与 Go 主服务同网（compose）或同 Pod（k8s，localhost:19192）部署。
# 构建：docker build -t kubea-agent-sidecar ./agent-sidecar
FROM node:22-bookworm-slim

# 诊断 shell 环境：Debian（glibc）打底，apt 生态装全常用诊断工具
# （sshpass/git/ping/dig/netcat 等；alpine 的 musl 对只发 glibc 二进制的工具不友好）
# kubectl 用官方二进制（Debian 无 apk 那样的现成包）
# Pi Bash 工具与直通 Shell 共用显式设置的 SHELL。
RUN apt-get update && apt-get install -y --no-install-recommends \
        bash ca-certificates curl wget jq git \
        openssh-client sshpass \
        iputils-ping dnsutils netcat-openbsd procps \
        python3 python3-pip \
        fontconfig fonts-wqy-microhei fonts-wqy-zenhei fonts-dejavu-core \
        poppler-utils \
        libpango-1.0-0 libpangoft2-1.0-0 libharfbuzz0b libgdk-pixbuf-2.0-0 libffi8 libcairo2 shared-mime-info \
    && fc-cache -f \
    && pip3 install --break-system-packages --no-cache-dir \
        requests clickhouse-driver \
        weasyprint pypdf pdfplumber reportlab \
        python-docx openpyxl python-pptx Pillow \
    && curl -fsSL -o /usr/local/bin/kubectl \
        "https://dl.k8s.io/release/$(curl -fsSL https://dl.k8s.io/release/stable.txt)/bin/linux/$(dpkg --print-architecture)/kubectl" \
    && chmod +x /usr/local/bin/kubectl \
    && rm -rf /var/lib/apt/lists/*
ENV SHELL=/bin/bash

WORKDIR /app

# 依赖层（tsx 在 devDependencies 中，npm ci 全量安装；直接跑 TS 与 dev 行为一致）
COPY package.json package-lock.json ./
RUN npm ci

COPY . .

ENV PORT=19192
EXPOSE 19192

CMD ["npx", "tsx", "src/index.ts"]
