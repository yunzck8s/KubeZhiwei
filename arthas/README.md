# Arthas 预置包目录

「Pod 终端上传 Arthas」功能从本目录读取预置发行包，通过 K8s exec 流式推送进容器并解压。

## 约定

- 目录由 `KUBEA_ARTHAS_DIR` 指定，默认 `./arthas`（相对启动工作目录）。
- 文件命名：`arthas-<version>.tar.gz`，例如 `arthas-3.7.2.tar.gz`。
- 版本号为点分数字（`3.7.2`）；扫描时按版本号降序排列，最高版本自动标记为「推荐」。
- 选用 **tar.gz** 而非官方 zip：容器普遍自带 `tar`，未必有 `unzip`。

## 内置版本

镜像构建（`Dockerfile` 的 `arthas` 阶段）默认内置 **Arthas 4.3.4**，落地于
`/app/arthas/arthas-4.3.4.tar.gz`。换版本时构建传参即可：

```bash
docker build --build-arg ARTHAS_VERSION=4.3.4 -t kubea .
```

## 本地运行：填充预置包

非容器方式运行 kubea 时，用脚本下载并转换（默认 4.3.4）：

```bash
scripts/fetch-arthas.sh             # → ./arthas/arthas-4.3.4.tar.gz
scripts/fetch-arthas.sh 3.7.2       # 指定版本
KUBEA_ARTHAS_DIR=/data/arthas scripts/fetch-arthas.sh
```

## 手动从官方 zip 转换

官方 Arthas 发行包是 `arthas-bin.zip`，需转换为本功能所需的 tar.gz：

```bash
VERSION=4.3.4
curl -fsSL -o arthas.zip \
  https://github.com/alibaba/arthas/releases/download/arthas-all-${VERSION}/arthas-bin.zip
mkdir -p /tmp/arthas-pkg && unzip -q arthas.zip -d /tmp/arthas-pkg
# 关键：归档内容须为顶层文件（arthas-boot.jar 等），解压后即可 java -jar arthas-boot.jar
tar -czf arthas-${VERSION}.tar.gz -C /tmp/arthas-pkg .
mv arthas-${VERSION}.tar.gz <KUBEA_ARTHAS_DIR>/
```

放好后，前端「上传 Arthas」面板的版本下拉会自动出现该版本。

> 注意：`./arthas/*.tar.gz` 已在 `.gitignore` 中忽略，二进制包不入库。

## 容器侧要求

- 目标镜像需包含 `sh` 与 `tar`（绝大多数基础镜像满足）。
- 启动 Arthas 需容器内有 `java`（Java 应用镜像通常满足）。
