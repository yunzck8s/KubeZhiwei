# KubeZhiwei Helm Chart

KubeZhiwei（自动化运维与可观测监控平台）官方单 Release Helm Chart（v0.3.0），内嵌 **PostgreSQL 18**、**Valkey 9.1**（`standalone` / 3+3 `sentinel`）、**RustFS 1.0.6** 三个解耦本地子 Chart（位于 `charts/{postgresql,valkey,rustfs}/`，无在线仓库依赖），默认部署于 **`kubea-system`** 命名空间（`Service/kubea`、NodePort **`30199`**）。

## 架构概览

- **无状态 Go 主控面（`Deployment/<fullname>` + `Service/kubea`）**：提供 `:19090` API/WS（`/healthz`、`/readyz`）、`:19191` Webhook/OTLP 与 `:19443` OOM MutatingWebhook；启用 `ha.enabled=true` 时不挂载 `/app/data` PVC，以 PostgreSQL 18（持久化 + `pg_advisory_lock` + Fencing Epoch）、Valkey 9.1（缓存/Streams/Turn Broker）与 K8s `Lease` 实现无状态多副本与滚动升级，并通过 `wait-for-deps` `initContainer`（复用主控镜像 `nc -z`）等待依赖端口就绪。
- **嵌入式自研中间件子 Chart（`charts/{postgresql,valkey,rustfs}/`）**：
  - `postgresql`（`postgres:18-alpine`）：挂载 PVC 至 `/var/lib/postgresql`（PostgreSQL 18+ 目录结构），内置 `--locale-provider=builtin --locale=C.UTF-8`、`pg_isready` 探针、`256Mi` 内存型 `/dev/shm` 与匹配 `2C/2Gi` 的基线 GUC 参数（`shared_buffers=512MB`、`effective_cache_size=1536MB` 等），标签设置 `app.kubernetes.io/part-of: kubea`。
  - `valkey`（`valkey/valkey:9.1.4-alpine`）：支持 `standalone`（单实例）与 `sentinel`（3 数据 + 3 Sentinel Quorum=2，含 `SENTINEL FAILOVER ... COORDINATED` `preStop`、默认 `podAntiAffinity: soft`、AOF 持久化、`maxmemory 768mb` + `maxmemory-policy noeviction`、`activedefrag` 与 `16mb` 复制积压），通过 `umask 077` 与 `REDISCLI_AUTH` 注入认证口令。
  - `rustfs`（`rustfs/rustfs:1.0.6`）：UID/GID `10001` 非 root 运行，提供 `:9000` S3 API 与 `:9001` Console 端口及 `/health`（存活）/`/health/ready`（就绪）HTTP 探针，默认开启 `mimalloc` 闲置页回收与 `GeneralPurpose` 缓冲画像；父 Chart 支持 `integrations.minio.externalEndpoint` 用于公网预签名 URL 替换。
- **独立 AI Sidecar（`Deployment/<fullname>-agent-sidecar` + `Service`）** 默认单副本，挂载独立 RWO PVC（`sidecar.persistence`），使用受控账号 `kubea-sidecar-sa`。默认 `sidecar.rbac.mode` 为 `"none"`，不创建侧车集群角色与绑定、不挂载服务账号令牌，并强制关闭内置 Kubernetes MCP 服务。集群操作由 Go MCP 授权和审计。需要侧车直连集群时可显式选择 `"readonly"` 或 `"recovery"`。后者支持核心工作负载、配置、存储、Velero 恢复写与 `pods/exec`。所有模式均排除 Secret、ServiceAccount、RBAC、CRD、Webhook 与节点写权限。
- **命名空间隔离**：
  - 默认 `service.name: "kubea"`、`externalService.apiNodePort: 30199`（`exposeWebhook.enabled: false`，集群内 Alertmanager 走 `http://kubea.kubea-system.svc:19191/webhook-alert`）；
  - `server.appNamespace`（环境变量 `KUBEA_APP_NAMESPACE`）与 `features.oomAutoDump.query.targetNamespaces` 默认指向业务命名空间 `"default"`，与 Release 命名空间相互独立；
  - `ClusterRole`/`ClusterRoleBinding` 与 OOM `MutatingWebhookConfiguration`（`zz-<ns>-<fullname>-oom-injector`）自动按 `.Release.Namespace` 隔离。

## Sidecar 多副本与存量数据

开启 Sidecar HA 需先在目标命名空间准备独立、可跨节点读写的 `ReadWriteMany` PVC。以下示例使用已有卷 `sidecar-shared`。离线渲染只能校验配置声明，安装或升级时若 Helm 能查到该 PVC，还会校验其实际访问模式。

```yaml
ha:
  enabled: true
sidecar:
  ha:
    enabled: true
  replicaCount: 2
  persistence:
    enabled: true
    existingClaim: sidecar-shared
    accessModes: [ReadWriteMany]
```

所有副本将该卷挂载到 `/app/data`，共享 Claude 转录、记忆、技能和工作区文件。Pi 会话条目由 Go 写入 PostgreSQL。升级前先排空回合、暂停写入并备份旧卷，将原有 `/app/data` 内容连同权限和链接复制到共享卷。Helm 不会搬迁数据。

启用远程存储后，首次读取旧 Pi 会话时，Sidecar 核对本地 JSONL 的用户归属与两端已有条目 ID 的顺序，仅补传远程缺少的后续条目。若两端历史分叉，自动迁移会中止。此时保留两端数据，核对分叉点和工具回执后再决定保留哪条历史，避免重复执行操作。

启用后在不同副本核对旧会话、文件读取和新回合续聊。回退到单副本本地存储前，先同步增量数据并验证可恢复性，保留原卷和数据库备份。

## 快速安装

前置条件：Kubernetes >= 1.24、Helm >= 3.14（推荐使用 Helm v4）。

```bash
# 1. 默认开箱安装（kubea-system 命名空间，HA + 嵌入式 PG/Valkey/RustFS + NodePort 30199 + 自动生成密钥）
helm upgrade --install kubea deploy/helm/kubea \
  --namespace kubea-system --create-namespace

# 2. 单机兼容模式（本地 PVC，关闭全部嵌入式中间件子 Chart）
helm upgrade --install kubea deploy/helm/kubea \
  --namespace kubea-system --create-namespace \
  -f deploy/helm/kubea/examples/values-standalone.yaml

# 3. 生产高可用（外部 PostgreSQL + Valkey Sentinel + S3 + global.existingSecret）
helm upgrade --install kubea deploy/helm/kubea \
  --namespace kubea-system --create-namespace \
  -f deploy/helm/kubea/examples/values-prod.yaml
```

## 密钥管理、PVC 保护与存量迁移

1. **Chart 托管 Secret vs `global.existingSecret`（生产/GitOps）**：
   - 默认 `secrets.create=true` 且未设置 `global.existingSecret` 时，首次安装自动生成 `KUBEA_ADMIN_PWD`、`KUBEA_SECRET_KEY`（32 字节）、`KUBEA_PG_PASSWORD`、`KUBEA_VALKEY_PASSWORD`、`KUBEA_S3_ACCESS_KEY`/`KUBEA_S3_SECRET_KEY`、`KUBEA_AGENT_SIDECAR_TOKEN` 与 `KUBEA_AGENT_MCP_TOKEN`，并在升级时通过 Helm `lookup` 自动复用集群中既有键值对（包括 `KUBEA_PG_DSN`、各 Notifier Webhook、`KUBEA_BREAKGLASS_TOKEN`、`CLICKHOUSE_PASSWORD` 等），避免升级覆盖。
   - **灾备提示**：首次安装完成后务必立即备份 Secret（`kubectl get secret -n kubea-system <secret> -o yaml > kubea-secrets-backup.yaml`）。生产环境推荐设为 `secrets.create=false` 并填写 `global.existingSecret`。
   - 启用任一嵌入式子 Chart 时，须统一通过 `global.existingSecret` 与 `global.fullnameOverride` 共享 Secret 与命名前缀，禁止只改顶层 `secrets.existingSecret` 或 `fullnameOverride`。
2. **PVC 卸载保护（`persistence.retainOnUninstall`）**：
   - 主 Chart、Sidecar 与三个子 Chart（PostgreSQL、Valkey 数据/Sentinel、RustFS）均默认开启 `persistence.retainOnUninstall: true`，在 PVC 与 StatefulSet `volumeClaimTemplates[].metadata.annotations` 自动注入 `helm.sh/resource-policy: keep`。即使集群默认 StorageClass 为 `RECLAIMPOLICY=Delete`，执行 `helm uninstall` 时持久化卷仍受保留保护。
3. **存量单机实例迁移至 HA（同命名空间割接，支持 PVC 与 ConfigMap-only）**：
   - **PVC 全量迁移**：设置 `--set legacyMigration.enabled=true --set legacyMigration.migrateOnly=true --set legacyMigration.existingClaim=<旧PVC名>`；
   - **ConfigMap-only 迁移**：设置 `legacyMigration.requireLegacyDir=false` 且 `legacyMigration.existingClaim=""`，迁移 Job 自动省略 `/app/data` 卷挂载与 `--require-legacy-dir`，仅将 `kubea-runtime-state` 导入 PostgreSQL 18。

## 镜像与离线部署

应用镜像默认为 `ghcr.io/yunzck8s/kubea` 与 `ghcr.io/yunzck8s/kubea-agent-sidecar`（`{server,sidecar}.image.{registry,repository}`）。设置 `global.imageRegistry` 会替换应用镜像的仓库前缀，并同时作用于三个中间件子 Chart 镜像。

离线环境用 `scripts/build-images.{sh,bat}` 打包应用镜像，用 `scripts/build-deps-images.{sh,bat}` 打包中间件镜像，安装时配合 `examples/values-offline.yaml`。

## 核心配置项说明

| 配置路径 | 默认值 | 说明 |
|---|---|---|
| `{server,sidecar}.image.registry` | `"ghcr.io/yunzck8s"` | 应用镜像仓库前缀（`global.imageRegistry` 非空时以后者为准） |
| `global.{imageRegistry,imagePullSecrets}` | `"", []` | 全局镜像仓库前缀与拉取凭证（统一透传至主控、Sidecar 与 3 个子 Chart） |
| `global.{storageClass,existingSecret,fullnameOverride}` | `"", "", ""` | 全局存储类、共享 Secret 与资源前缀（子 Chart 启用时统一继承） |
| `service.name` / `externalService.apiNodePort` | `"kubea"` / `30199` | 集群内 ClusterIP 服务名与对外 NodePort |
| `ha.{enabled,legacyImportMode}` | `true, "skip"` | HA 开关（`replicaCount > 1` 强制要求 `true`）与存量迁移检查模式 |
| `legacyMigration.{enabled,migrateOnly,existingClaim,requireLegacyDir}` | `false, false, "", true` | 存量迁移 Job 开关、只迁不启业务阶段、旧 PVC 名称与是否强制挂载 `/app/data` |
| `postgresql.{enabled,persistence.size,persistence.retainOnUninstall,external}` | `true, 10Gi, true` | 嵌入式 PostgreSQL 18 子 Chart 开关、容量、PVC 卸载保留策略与外置连接参数 |
| `valkey.{enabled,mode,sentinel,persistence.retainOnUninstall,external}` | `true, "standalone", ..., true` | 嵌入式 Valkey 9.1 子 Chart 开关、模式（`standalone` \| `sentinel`）与 PVC 卸载保留策略 |
| `rustfs.{enabled,region,persistence.size,persistence.retainOnUninstall}` | `true, "us-east-1", 20Gi, true` | 嵌入式 RustFS 1.0.6 对象存储子 Chart 开关、S3 区域与 PVC 卸载保留策略 |
| `server.appNamespace` | `"default"` | 默认业务命名空间（`KUBEA_APP_NAMESPACE`） |
| `features.oomAutoDump.query.targetNamespaces` | `["default"]` | OOM 注入、回调归属与清理目标命名空间（置空时回退 `server.appNamespace`） |
| `rbac.allowWildcardCRs` | `false` | 最小权限默认关闭 `*/*` 通配授权；开启后为主控 SA 授予集群级 Operator/Stack 安装所需的 `*` 与 `nonResourceURLs` 权限（不影响 Sidecar 隔离权限） |
| `sidecar.rbac.mode` | `"none"` | Sidecar 集群权限模式（`none` \| `readonly` \| `recovery`） |
| `sidecar.settings.k8sMcpEnabled` | `false` | 是否启用内置 `kubernetes-mcp-server`。权限模式为 `none` 时强制关闭 |
| `sidecar.settings.k8sMcpAccess` | `"readonly"` | 内置服务启用后的工具权限级别（`readonly` \| `no-destructive` \| `full`） |
| `configOverrides.{main,monitor,dump}` | `{}` | 深度合并到 ConfigMap 配置文件的高级逃生口 |

## 嵌入式中间件调优基线

三个子 Chart 的默认参数均按各自默认容器配额（PostgreSQL `2C/2Gi/10Gi`、Valkey `1C/1Gi/5Gi`、RustFS `2C/2Gi/20Gi`）设定，可在安装/升级时按需通过 `--set` 单键覆写：

- **PostgreSQL 18（`charts/postgresql/values.yaml`）**：`max_connections=200`、`shared_buffers=512MB`、`effective_cache_size=1536MB`、`256Mi` 内存型 `/dev/shm`、`terminationGracePeriodSeconds=60`。
- **Valkey 9.1（`charts/valkey/values.yaml`）**：`maxmemory=768mb`、`maxmemory-policy noeviction`、AOF `everysec`、`activedefrag yes`、`repl-backlog-size 16mb`。
- **RustFS 1.0.6（`charts/rustfs/values.yaml`）**：`bufferProfile=GeneralPurpose`、`allocatorReclaimEnabled=true`、`obsEnvironment=production`、`terminationGracePeriodSeconds=60`。
