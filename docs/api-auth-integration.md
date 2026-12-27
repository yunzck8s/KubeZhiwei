# KubeZhiwei 开放 API 对接文档（认证与调用指南）

面向需要调用 kubea 后端接口的第三方服务/脚本。
**主 API 服务（默认 `:19090`）对全部 `/api/*` 与 `/ws*` 接口启用统一鉴权与三层 RBAC 授权**（公共白名单除外，见第 4 节）。

相关实现与配套文档：

| 层 | 文件 |
|---|---|
| 认证与 RBAC 中间件 | `middle/token_auth.go`、`middle/rbac_routes.go`（主服务全局注册） |
| 登录、自服务与 IAM 控制器 | `controller/{login,auth,iam}.go` → `POST /api/login`、`/api/auth/*`、`/api/iam/*` |
| IAM/票据/探针/审计详单 | [`api-iam-auth.md`](api-iam-auth.md) |
| 凭据与 HA 配置 | `config.yaml` 的 `auth:` / `postgres:` / `valkey:` / `security:` 段，环境变量 `KUBEA_ADMIN_USER`、`KUBEA_ADMIN_PWD`、`KUBEA_BREAKGLASS_TOKEN`、`KUBEA_PG_*`、`KUBEA_VALKEY_*` |

---

## 1. 认证凭据体系

| 凭据类型 | 适用场景 | 传递方式与生命周期 |
|---|---|---|
| **Session Token（Opaque 32B）** | 控制台网页交互登录（`POST /api/login`） | `Authorization: Bearer <token>`；默认 24h 有效，支持注销/改密/踢人即时吊销 |
| **个人访问令牌（PAT）** | 第三方系统/自动化运维平台（`/deployment/deploy`）/CI 脚本（`POST /api/auth/tokens`） | `Authorization: Bearer kubea_pat_<32chars>`；可设 `0~3650` 天有效期，支持按用户粒度的 RBAC 最小授权与随时吊销；**HA 模式强烈推荐** |
| **短时一次性票据（Ticket）** | WebSocket / EventSource / 浏览器受限直链（`POST /api/auth/ticket`） | URL `?ticket=<ticket>`；**30 秒有效、Valkey/Redis `GETDEL` 原子消费、严格绑定请求路径** |
| **Break-glass 应急令牌** | PostgreSQL/Valkey 故障时的平台管理员应急逃生 | `KUBEA_BREAKGLASS_TOKEN`（`security.breakglass_token`），支持 `Bearer` 或 `?token=` |
| **无数据库兼容静态令牌** | 仅未配置 PostgreSQL/Valkey 的单机或测试模式（`HARuntime == nil`） | `config.AdminToken`（`KUBEA_ADMIN_TOKEN`）与派生的 `ReadonlyToken()`；**HA 模式下不生效（携带将返回 `401`）** |

> 请将 Session Token、PAT 与 `KUBEA_BREAKGLASS_TOKEN` 按高敏密钥妥善保管；不要写进公开仓库、前端代码或日志。第三方自动化集成（如 CI/CD 平台）在 HA 模式下须为专用服务账号配置 `"must_change_password": false` 并签发最小权限 PAT，详细迁移步骤与双向鉴权边界包格式见 [`market-bundle-spec.md`](market-bundle-spec.md)。

## 2. 调用方式

### 2.1 普通 HTTP 接口（推荐）

请求头携带 `Authorization: Bearer <token>`（Session Token 或 `kubea_pat_...`）：

```bash
TOKEN="<YOUR_SESSION_OR_PAT_TOKEN>"
curl -H "Authorization: Bearer $TOKEN" http://<host>:19090/api/k8s/clusters
```

### 2.2 无法自定义请求头的场景（WebSocket / EventSource / 直链下载）

先用 `Bearer` 调用 `POST /api/auth/ticket` 为精确目标路径换取 30s 一次性 `ticket`，再拼接 `?ticket=`：

```bash
# 1. 申请 30s 一次性路径绑定票据
TICKET=$(curl -s -X POST http://<host>:19090/api/auth/ticket \
  -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"path":"/ws/log"}' | jq -r '.data.ticket')

# 2. Pod 日志 WebSocket（仅允许消费一次且 path 必须为 /ws/log）
wscat -c "ws://<host>:19090/ws/log?cluster=TST-1&namespace=default&pod_name=xxx&ticket=$TICKET"

# arthas 上传进度（SSE/EventSource，同样先申请 path="/api/k8s/pod/arthas/upload" 的 ticket）
curl -N "http://<host>:19090/api/k8s/pod/arthas/upload?cluster=TST-1&namespace=default&pod_name=xxx&container=app&version=4.3.4&ticket=$ARTHAS_TICKET"
```

### 2.3 通过登录接口换取会话令牌

```bash
curl -X POST http://<host>:19090/api/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"<YOUR_PASSWORD>"}'
# 返回：{"msg":"登录成功","data":{"token":"...","expires_at":"...","role":"admin","must_change_password":false,"user":{...}}}
```

## 3. 响应格式与错误码

统一信封：

```json
{ "msg": "成功或错误描述", "data": { } }
```

| HTTP | 含义 | 处理建议 |
|---|---|---|
| `200` | 成功（`msg` 可能仍含业务提示） | 取 `data` |
| `400` | 参数错误 | 检查 query/body |
| `401` | 未携带令牌 / 令牌无效、过期或已被吊销 | 检查 `Authorization` 头或重新登录 / 申请新 `?ticket=` |
| `403` | 认证通过但缺少对应平台/集群/命名空间 RBAC 权限，或账号已禁用 | 联系管理员在「IAM → 用户管理」调整角色绑定 |
| `404` | 资源不存在 | 核对名称/命名空间 |
| `429` | 连续登录失败触发限流或账号锁定 | 按响应 `msg` 中的剩余锁定分钟数稍后重试 |
| `500/502/503` | 服务端或下游（K8s/PostgreSQL/Valkey/sidecar）异常 | 看 `msg` 详情 |

`401` 响应体固定为：`{"msg":"未登录或登录已失效","data":null}`；`403` 响应体为：`{"msg":"无权访问该资源或执行此操作","data":null}`（或具体缺失权限提示）。

## 4. 无需登录会话的白名单端点

| 端点 | 说明 |
|---|---|
| `POST /api/login` | 登录换取 Session Token |
| `GET /testapi` | 轻量探活（Docker HEALTHCHECK） |
| `GET /healthz` | K8s Liveness 探针（恒返回 `200 {"status":"ok"}`） |
| `GET /readyz` | K8s Readiness 探针（校验 K8s + PostgreSQL + Valkey/Redis 连通性） |
| 非 `/api/`、非 `/ws` 的 GET | 前端 SPA 页面与静态资源（返回公开的前端外壳，不含数据） |
| `POST /api/agent/internal/audit` | sidecar 审计回调（校验 `SIDECAR_TOKEN` Bearer 或本机回环/AdminToken） |
| `ANY /api/agent/internal/llm-router/:turnToken/*path` | sidecar 零翻译 Anthropic LLM 路由（校验每轮高熵 `turnToken` 与 `RouterAuthToken`） |
| `ANY /api/agent/mcp` | MCP 工具端点（校验 `mcp_token` Bearer，未配置时仅放行本机回环或 `AdminToken`） |
| `POST /api/v1/traces` | OTLP 链路跨集群上报入口（校验 `collector_token` 或 `AdminToken`） |
| `POST /api/v1/profiles` | eBPF pprof 剖析跨集群上报入口（校验 `collector_token` 或 `AdminToken`） |

**注意**：webhook 服务（默认 `:19191`，`/webhook-alert`、`/oom-hook`、`/v1/traces`、`/v1/profiles`）是独立集群内服务端口，**不在 `:19090` 控制台鉴权范围内**，请勿对公网暴露。

## 5. 主要 API 分组索引

完整路由与 RBAC 策略以 `controller/router.go` 与 `middle/rbac_routes.go` 为准，常用分组：

| 分组 | 路径前缀 | 说明 |
|---|---|---|
| 认证与自服务 | `/api/login`、`/api/auth/*` | 登录、注销、个人权限快照、改密、30s `?ticket=`、会话/PAT 管理（参见 [`api-iam-auth.md`](api-iam-auth.md)） |
| IAM 权限中心 | `/api/iam/*` | 权限矩阵（含 `market.read`/`market.write`）、内置/自定义角色、用户生命周期、集群/命名空间绑定与主机授权范围（参见 [`api-iam-auth.md`](api-iam-auth.md)） |
| 应用市场与离线包 | `/api/market/*` | 离线应用包单次直传与分片上传、版本/镜像校验、详情查询（参见 [`api-ops-console-market.md`](api-ops-console-market.md)） |
| 集群与资源 | `/api/k8s/*` | 集群、节点、工作负载、服务、存储、配置、事件、CRD/CR、Velero、主机 SSH/SFTP |
| 日志 | `/api/k8s/logs/*`、`/ws/log`、`/ws/logs/tail`（WS） | 统一日志探索、VLog/Loki 查询与实时流（参见 `docs/api-log-explorer.md`、`docs/api-logs-query-vlog.md`） |
| Pod 终端 | `/ws`（WS） | 交互式终端（query 带 `pod_name`/`namespace`/`cluster`/`shell`/`ticket`） |
| 告警中心 | `/api/alerts/*` | 触发中告警、静默、AI 分诊报告与受控自愈审批（`/api/alerts/reports*`） |
| AI agent | `/api/agent/*` | 对话（SSE）、会话、provider、设置、定时巡检、审计查询（`/api/agent/audit`，参见 `docs/ai-agent-design.md`） |
| 监控/SLA/APM | `/api/k8s/vm/*`、`/api/k8s/monitor/*`、`/api/k8s/grafana/*`、`/api/k8s/apm/*` | 指标、网关 SLA、Nginx 流量分析、Grafana 代理与原生 APM |
| 通知与审计 | `/api/notifiers`、`/api/audit/platform`、`/api/k8s/hosts/audit` | 通知渠道管理，平台与主机审计，支持按来源、操作人、会话、回合和工具调用筛选（参见 [`api-iam-auth.md`](api-iam-auth.md)） |

## 6. 调用方改造清单（checklist）

1. 所有对 `:19090` 的 HTTP 请求统一在请求头携带 `Authorization: Bearer <SessionToken_or_PAT>`。
2. WebSocket / EventSource / 浏览器直链请求先调用 `POST /api/auth/ticket` 换取 30s 一次性 `?ticket=`，禁止在持久化的 URL 中硬编码常规令牌。
3. 处理 `401` 与 `403`：提示令牌失效或权限不足并中止重试（`429` 按锁定时长退避）。
4. 若之前直连 `:19191` 的 `/webhook-alert`：无需改造，但确认该端口未暴露公网。
