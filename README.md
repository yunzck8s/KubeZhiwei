<p align="center">
  <img src="web/public/favicon.svg" width="80" height="80" alt="知微标志，六边形中的圆点与涟漪">
</p>

<h1 align="center">KubeZhiwei 知微</h1>

<p align="center">面向运维与 SRE 的开源 Kubernetes 集群管理与故障诊断平台</p>

[本地开发](#本地开发) · [部署指南](#容器与-kubernetes-部署) · [社区路线图](ROADMAP.md) · [参与贡献](CONTRIBUTING.md) · [Apache 2.0](LICENSE)

知微取自“见微知著”。当一个 Pod 反复重启时，你可以在同一个 Web 控制台里查看事件、对照内存曲线、检索日志，再用 AI 助手梳理可能的原因。

**欢迎一起做知微。** 我们正在[邀请大家一起设计 Logo](ROADMAP.md#邀请大家一起设计知微的-logo)。你也可以从[新手任务](ROADMAP.md#适合第一次参与的任务)里选一项，分享一次脱敏的排障经历、改进安装说明，或补一个测试。

## 主要功能

| 模块 | 能力 |
| --- | --- |
| 总览 | 汇总集群资源、节点与 Pod 状态、资源水位和活动告警 |
| 资源管理 | 管理常见工作负载、网络、存储与配置资源及 CRD；提供详情、YAML 编辑与增删改 |
| 工作负载与应用 | 扩缩容、重启、镜像与环境变量更新、调度配置；Helm Release 管理与应用市场 |
| 可观测性 | 集群事件、容器实时日志、跨应用日志查询、SLA/SLO 看板、原生 APM 与 Grafana 大盘 |
| 告警中心 | 接收 Alertmanager 告警，结合 Nginx 流量与可用性告警，统一静默、抑制、去重与恢复；支持企业微信、钉钉、飞书 |
| Java 内存诊断 | 手动或基于 OOM 触发 JVM 堆转储，上传 S3 兼容存储；提供 Arthas 诊断入口 |
| 运维操作 | Pod 终端、主机 SSH 与 SFTP、节点退役、Velero 备份与恢复 |
| AI 助手 | 对话式排障，通过工具查询事件、日志、指标和资源；告警自动分诊、定时巡检与调用审计 |
| 系统管理 | 用户与三层 RBAC、只读访问、操作审计、AI 模型与诊断手册配置 |

各项能力依赖对应的集群权限与外部服务。备份管理要求目标集群已安装 Velero。

## 技术结构

- **后端**：Go 1.25、Gin、Kubernetes client-go；使用 Informer 缓存资源，提供 REST API、WebSocket 和后台任务。
- **前端**：React 19、TypeScript、Vite、shadcn/ui（Base UI + Tailwind CSS）、ECharts、Monaco Editor 和 xterm.js；视觉与交互遵循 [DESIGN.md](DESIGN.md)。
- **AI 运行层**：Node.js sidecar 编排 AI 会话，通过 MCP 调用 Go 侧业务与诊断工具。
- **部署形态**：前端构建产物可内嵌至 Go 二进制；仓库提供 Docker、Docker Compose 与 Kubernetes Helm Chart 配置。

主要外部服务按功能接入：

| 外部服务 | 用途 |
| --- | --- |
| Loki / VictoriaLogs | 应用日志查询与 OOM 日志监测，按目标集群版本自动选择后端，也可通过配置强制指定 |
| VictoriaMetrics | 集群、工作负载及中间件指标查询 |
| ClickHouse | Nginx 访问日志分析、流量告警与 SLA/SLO 相关计算 |
| Alertmanager | 外部告警接入及告警状态对账 |
| RustFS / MinIO (S3) | 堆转储文件与离线诊断报告对象存储与下载 |
| Velero | Kubernetes 资源备份与恢复 |
| AI 模型服务 | 为 AI 助手与告警分诊提供模型能力，在 AI 设置中配置 |

## 本地开发

### 环境准备

- Go **1.25 或更高版本**，具体版本要求见 [go.mod](go.mod)。
- Node.js **22.19 或更高版本**与 npm，供前端和 AI sidecar 开发使用。
- 可访问的 Kubernetes 集群及具有相应权限的 kubeconfig。
- 至少一个通知渠道及其 Webhook 地址，当前配置加载器会校验此项。

以下命令均从仓库根目录执行。

### 1. 配置后端

检查并调整 `config.yaml`。以下片段展示基础配置项，所有占位值均需替换为自己的配置：

```yaml
server:
  port: "0.0.0.0:19191" # 告警 Webhook 服务，不是主 API 端口

auth:
  username: "admin"
  password: "<your-admin-password>"
  token: "<your-access-token>"

client:
  - wechat

notifiers:
  wechat:
    webhook_url: "<your-wechat-webhook-url>"
```

启动时会向已启用的通知渠道发送连通性测试消息。主 API 地址由 `KUBEA_LISTEN_ADDR` 控制，默认 `0.0.0.0:19090`。

本地模式默认读取当前用户的 `~/.kube/config`，集群标识为 `TST-1`。自定义 kubeconfig 文件映射可通过环境变量指定，例如 PowerShell：

```powershell
$env:KUBEA_KUBECONFIGS = '{"TST-1":"C:/path/to/kubeconfig"}'
```

在 Kubernetes Pod 内运行时，设置 `KUBEA_IN_CLUSTER=true`，使用 Pod 的 ServiceAccount 访问集群。

### 2. 启动后端

```bash
go run . -config ./config.yaml
```

默认服务入口：

| 入口 | 地址或路径 |
| --- | --- |
| 主 API | `http://127.0.0.1:19090/api/*` |
| 健康检查 | `http://127.0.0.1:19090/testapi` |
| Pod 终端 WebSocket | `ws://127.0.0.1:19090/ws` |
| 告警 Webhook | `http://127.0.0.1:19191/webhook-alert` |

普通 `go run` / `go build` 不包含前端页面，本地开发需同时启动 Vite。

### 3. 启动前端

另开一个终端执行：

```bash
npm --prefix web ci
npm --prefix web run dev
```

浏览器打开 `http://localhost:5273/`。Vite 默认将 `/api` 和 `/ws` 代理到 `http://127.0.0.1:19090`；可通过 `KUBEA_BACKEND` 环境变量指定其他后端地址。

### 4. 按需启用 AI 助手

AI 功能需要额外运行 [agent-sidecar](agent-sidecar/package.json)，并在 Go 配置中启用 `agent.enabled`、设置 `agent.sidecar_url`。本地 sidecar 默认端口为 `19192`。

```bash
npm --prefix agent-sidecar ci
npm --prefix agent-sidecar start
```

运行前配对设置两侧凭据与地址：

| Go 主服务 | sidecar | 说明 |
| --- | --- | --- |
| `KUBEA_AGENT_SIDECAR_URL` | — | sidecar 地址，本地通常为 `http://127.0.0.1:19192` |
| `KUBEA_AGENT_SIDECAR_TOKEN` | `SIDECAR_TOKEN` | 两侧使用相同值，供 Go 调用 sidecar |
| `KUBEA_AGENT_MCP_TOKEN` | `KUBEA_MCP_TOKEN` | 两侧使用相同值，供 sidecar 调用 Go MCP 工具 |
| — | `KUBEA_MCP_URL` | Go MCP 地址，本地通常为 `http://127.0.0.1:19090/api/agent/mcp` |
| — | `KUBEA_BFF_URL` | Go 主服务地址，本地通常为 `http://127.0.0.1:19090` |

`KUBEA_AGENT_ENABLED=true` 也可启用 Go 侧 AI 功能。启动后在控制台「AI 设置」中配置模型服务与诊断参数。Docker 环境的地址与数据卷配对示例见 [docker-compose.yml](docker-compose.yml)。

## 构建与检查

### 构建包含前端的程序

```bash
npm --prefix web ci
npm --prefix web run build
go build -tags embed_ui -o kubea .
```

运行 `./kubea -config ./config.yaml`，然后访问 `http://localhost:19090/`；Windows 使用 `go build -tags embed_ui -o kubea.exe .` 构建，再运行 `./kubea.exe -config ./config.yaml`。

前端由 Go 托管在根路径 `/`，包括静态资源与前端路由回退。构建前须生成 `web/dist`。

### 常用检查

```bash
go build ./...
go test ./...
go vet ./...
npm --prefix web run lint
npm --prefix web run build
```

Go 竞态检查可运行 `go test -race ./service/...`，需要支持 race detector 的工具链与环境。AI sidecar 的类型检查为 `npm --prefix agent-sidecar run typecheck`。

前端类型检查通过 `npm --prefix web run build` 中的 `tsc -b` 执行；`web/tsconfig.json` 是 project references 入口，不要使用 `tsc --noEmit` 代替。

## 配置说明

配置默认从工作目录下的 `config.yaml` 读取，可使用 `-config` 指定路径。加载器会依次合并同目录下的 `config-monitor.yaml` 与 `config-dump.yaml`（如存在），再应用环境变量覆盖。

常用环境变量：

| 环境变量 | 作用 |
| --- | --- |
| `KUBEA_LISTEN_ADDR` | 主 API 与 Pod 终端监听地址，默认 `0.0.0.0:19090` |
| `KUBEA_WEBHOOK_PORT` | Webhook 监听地址，默认 `0.0.0.0:19191` |
| `KUBEA_IN_CLUSTER` | 是否使用 Pod ServiceAccount，默认 `false` |
| `KUBEA_KUBECONFIGS` | 集群名称到 kubeconfig 文件路径的 JSON 映射 |
| `KUBEA_ADMIN_USER` / `KUBEA_ADMIN_PWD` / `KUBEA_ADMIN_TOKEN` | 管理员登录凭据与静态访问 token |
| `KUBEA_PG_*` / `KUBEA_PG_DSN` | PostgreSQL 18 高可用持久化连接参数或 DSN |
| `KUBEA_VALKEY_*` / `KUBEA_REDIS_*` | Valkey 9.1 / Redis（Standalone/Sentinel/Cluster）连接与认证参数 |
| `KUBEA_S3_*` / `MINIO_*` | S3 兼容对象存储（RustFS / MinIO）连接与预签名外网地址配置 |
| `LOKI_STANDALONE_ENDPOINT` / `LOKI_CLUSTER_ENDPOINT` / `LOKI_CLUSTER_TENANT_ID` | Loki 日志后端配置 |
| `VLOG_CLUSTER_ENDPOINT` / `VLOG_CLUSTER_TENANT_ID` / `VLOG_AUTH_TOKEN` | VictoriaLogs 日志后端配置 |
| `LOG_BACKEND_FORCE` | 强制使用 `loki_standalone`、`loki_cluster` 或 `vlog_cluster` |
| `VMSELECT_ENDPOINT` / `VMSELECT_TENANT` | VictoriaMetrics 查询入口与租户 |
| `LOG_OOM_AUTODUMP_EXCLUDE_APPS` | OOM 自动采集排除的应用，以逗号分隔 |
| `KUBEA_VELERO_NAMESPACE` | Velero CR 所在命名空间，默认 `velero` |
| `KUBEA_AGENT_ENABLED` / `KUBEA_AGENT_SIDECAR_URL` | AI 功能开关与 sidecar 地址 |
| `KUBEA_APP_NAMESPACE` | 默认业务命名空间，默认 `default` |
| `KUBEA_PROJECT_NAME` | 附加在告警与通知上的项目名称，可选 |
| `KUBEA_READONLY_USER` / `KUBEA_READONLY_PWD` | 同时设置后启用内置只读账号 |
| `KUBEA_NACOS_CONFIGMAP_NAMESPACE` / `KUBEA_NACOS_CONFIGMAP_NAME` | 应用市场导入 Nacos 配置时读取的 ConfigMap，默认 `default/nacos-config` |

主 API 对 `/api/*` 与 `/ws*` 启用统一会话/PAT 认证与三层 RBAC（`/readyz` 并行探活 Kubernetes + PostgreSQL + Valkey/Redis）。

未设置管理员密码时，启动时随机生成并打印到日志。

配置结构与默认值以 [config/](config/) 中的实现为准。

### 日志后端自动识别

KubeZhiwei 在所在集群内读取以下固定 Service，自动选择日志查询及 OOM 日志扫描后端，与 Kubernetes 版本无关：

| Service | 后端 | 默认查询地址 |
| --- | --- | --- |
| `prometheus/loki`，TCP 3100 | `loki_standalone` | `http://loki.prometheus:3100` |
| `prometheus/loki-distributed-gateway`，TCP 80 | `loki_cluster` | `http://loki-distributed-gateway.prometheus` |
| `vmks/vlc-victoria-logs-cluster-vlselect`，TCP 9471 | `vlog_cluster` | `http://vlc-victoria-logs-cluster-vlselect.vmks:9471` |

自动识别要求唯一匹配。组件缺失、多个组件并存、端口不符或 Service 读取失败时返回明确错误；成功结果缓存 10 分钟。现有 endpoint、超时和认证配置继续生效。设置 `LOG_BACKEND_FORCE` 或 `log_oom_autodump.force_backend` 可跳过发现，直接使用指定后端及其连接配置。

连接检查使用 Loki labels 或 VictoriaLogs field_names 查询接口，并校验 HTTP 状态和 JSON 结构；空数组视为成功。KubeZhiwei 通过集群内 Service DNS 连接，不提供跨集群代理。运行中替换 OOM 日志组件后需重启 KubeZhiwei；纯 `hook` 模式不依赖日志后端。

## 容器与 Kubernetes 部署

### Docker Compose

在仓库根目录的 `.env` 中设置 `KUBEA_AGENT_SIDECAR_TOKEN` 与 `KUBEA_AGENT_MCP_TOKEN`（任意足够长的随机串），检查 [docker-compose.yml](docker-compose.yml) 的挂载路径后执行：

```bash
docker compose up -d --build
```

Compose 包含 Go 主服务和 AI sidecar。主 API 与 Webhook 分别映射到宿主机 `19090` 和 `19191`。HA 中间件依赖栈见 [deploy/docker-compose.ha.yaml](deploy/docker-compose.ha.yaml)，其默认口令仅供本地测试。

### Kubernetes (Helm)

Helm Chart 位于 [deploy/helm/kubea/](deploy/helm/kubea/)，内置 PostgreSQL 18、Valkey 9.1、RustFS 子 Chart，默认部署到 `kubea-system` 命名空间（NodePort `30199`）：

```bash
helm upgrade --install kubea deploy/helm/kubea \
  -n kubea-system --create-namespace
```

生产环境建议使用外置中间件与外部 Secret，参考 [examples/values-prod.yaml](deploy/helm/kubea/examples/values-prod.yaml)。更多参数见 [Chart 说明](deploy/helm/kubea/README.md)。

仓库不提供预构建镜像。部署前请用 `scripts/build-images.{sh,bat}` 构建镜像并推送到你自己的仓库。

## API 入口

大部分资源接口使用 `/api/k8s/*` 前缀，常用查询参数包括 `cluster`、`namespace` 和资源名称。

| 接口 | 用途 |
| --- | --- |
| `GET /api/k8s/clusters` | 已配置的集群 |
| `GET /api/k8s/overview/summary` | 概览聚合信息 |
| `GET /api/k8s/deployments` | Deployment 列表 |
| `GET /api/k8s/pods` | Pod 列表 |
| `GET /api/k8s/logs/query` | 日志查询 |
| `GET /api/alerts/active` | 活动告警 |
| `GET /api/alerts/silences` | 告警静默规则 |
| `POST /api/agent/chat` | AI 助手对话 |
| `GET /api/k8s/velero/backups` | Velero 备份列表 |

完整路由见 [controller/router.go](controller/router.go)，相关接口说明见 [docs/](docs/)。

## 项目结构

```text
KubeZhiwei/
├── main.go                 # 启动入口与服务编排
├── config/                 # 配置结构、默认值与环境变量覆盖
├── controller/             # HTTP API、WebSocket、前端托管
├── service/                # K8s 操作、监控告警、诊断与 AI 工具
├── model/                  # 数据模型
├── middle/                 # 认证、权限、审计与跨域中间件
├── third/                  # 配置初始化、Webhook 与通知接入
├── utils/                  # 通用工具
├── web/                    # React 管理控制台
├── agent-sidecar/          # AI 会话运行层
├── skills/                 # AI 诊断手册
├── arthas/                 # Arthas 诊断包说明
├── deploy/helm/kubea/      # Kubernetes Helm Chart 部署配置
└── docs/                   # 设计与接口文档
```

## 许可证

[Apache License 2.0](LICENSE)
