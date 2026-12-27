# KubeZhiwei 应用市场交付包规范（Bundle Spec v2）

面向应用打包团队、CI/CD 流水线与离线交付工程人员。本规范定义 KubeZhiwei 应用市场离线交付包的归档格式、`bundle.yaml` 清单协议、子构件质量要求、API 与控制台页面双通道上传契约，以及面向现存 `vmks` 多组件套装的最小侵入改造评估。

> 本文档中，`vmks` 完整样板参见 [`vmks-bundle.yaml`](examples/vmks-bundle.yaml)；本地静态自检工具参见 [`kubea-bundle-lint.mjs`](../scripts/kubea-bundle-lint.mjs)。

---

## 1. 交付包分类与支持矩阵

KubeZhiwei 应用市场通过包根目录的 `bundle.yaml`（或无清单时的目录探测）识别五类离线交付形态：

| `kind` | `runtime_type` | 适用场景 | 典型样例 | KubeZhiwei 引擎当前支持状态 |
|---|---|---|---|---|
| `helm` | `k8s` | 单 Helm Chart（或带 `single/` / `cluster/` 拓扑变体）+ 离线镜像 | `nginx-proxy`、`nacos`、`metersphere` | **已就绪**：直接解析、入库、镜像重写与 Helm 部署 |
| `manifest` | `k8s` | 无 `Chart.yaml` 的原生 K8s YAML + 外置配置 + 可选 `flyway/`、`nacos/` Hook | `seata-server` | **已就绪**：自动合成托管 Chart + 执行前置 Hook |
| `binary` | `binary` | 宿主机二进制中间件描述符（`deploy.json` 声明 `runtimeType: "binary"`） | `mysql`、`redis`、`minio` 主机包 | **已就绪**：入库登记并联动监控大盘（禁止 K8s 部署） |
| `tool_image` | `tool_image` | 独立工具镜像归档（供 Flyway 等一次性迁移任务选用） | `flyway-v18` | **已就绪**：作为独立工具镜像入库并供向导选择 |
| `stack` | `k8s` | **多组件编排套装**（多 Helm Chart + Kustomize/YAML + 声明式 DAG 依赖 + 等待门控 + 集群条件参数） | **`vmks` 可观测全家桶** | **已就绪**：支持 `kind: stack` 解析（`parseStackBundle`）、DAG 拓扑排序与 Helm + 内存 Kustomize（`krusty`）+ SSA + `WaitStackConditions` 引擎及 `/api/market/stacks*` 全生命周期接口 |

> **兼容原则**：单应用标准 Helm 包或已按旧版 `deploy.json` / `bundle.json` v1.1 打包的存量包继续 100% 兼容；新制作的多组件套装及新接入应用统一采用 `bundle.yaml`（`schema_version: "2.0"`）。

---

## 2. 归档格式、嵌套压缩与安全红线

### 2.1 允许的归档与嵌套压缩形态

1. **外层归档格式**：支持 `.tar.gz`（推荐）、`.tgz`、`.tar`、`.tar.xz` 与 `.txz`（纯 Go `github.com/ulikunitz/xz` 流式解压）。
2. **目录包裹方式**：外层归档内部允许直接平铺交付内容，也允许包裹在单一顶层目录（例如 `vmks/`、`nginx-proxy-1.31.9/`）下。
3. **允许受控的嵌套压缩（解决现场传包体积控制）**：
   - **整体双层包装**：外层归档（`.tar.gz` / `.tgz` / `.tar` / `.tar.xz` / `.txz`）允许包裹 **1 层**单文件嵌套归档（`.tar` / `.tar.gz` / `.tgz` / `.tar.xz` / `.txz`，且可包裹在单一顶层目录如 `vmks-1.0.0/vmks-1.0.0-amd64.tar.gz` 下并附带伴生 `.sha256` / `.sha256sum` 校验文件与 `README.md`）。KubeZhiwei 服务端通过 `ExtractBundleFromReaderSafe` 自动校验伴生 SHA-256（若存在）并展开该单层归档；**严禁超过 1 层**（`maxNestedTarDepth = 1`，`>= 2` 层嵌套归档视为递归归档炸弹直接拒绝并返回 `400`）。
   - **内部构件压缩**：`images/` 目录下的镜像归档允许使用 `.tar`、`.tar.gz`、`.tgz`、`.tar.xz` 与 `.txz`；Helm Chart 的 `charts/` 子依赖目录允许包含标准子 Chart `.tgz`。
4. **压缩率实践建议**：当套装内含大量共享基础层的镜像（如 `vmks` 32 个镜像）时，建议内层 `images/*.tar` 保持未压缩 `.tar` 并由最外层统一执行一次 `gzip` / `xz` 压缩——实测 `vmks` 展开 4.49 GiB（4.82 GB）经外层单次 `gzip` 可压至 1.65 GiB（1.77 GB），压缩率高于内层逐个 `gzip` 后再二次打包。

### 2.2 体积、安全与清洁度红线

| 校验维度 | 强制边界 | 超限/违规处理 |
|---|---|---|
| **解压条目数** | 单个离线包展开后文件/目录总条目数 `<= 16384` | 服务端返回 `400 Bad Request` |
| **解压总体积** | 单个离线包展开后未压缩总字节数 `<= 16 GiB` | 服务端返回 `400 Bad Request` |
| **单次直传上限** | `POST /api/market/packages/upload` 请求体 `<= 512 MiB` | 返回 `413` / `400`，超限改用分片上传 |
| **路径与链接安全** | 禁止符号链接（`TypeSymlink`）、硬链接（`TypeLink`）、绝对路径（`/` 或盘符）、`..` 目录穿越及空字节 | 服务端直接拒绝解包并返回 `400` |
| **顶层运维脚本** | 顶层（或单层包裹目录下）`install*.sh`、`uninstall*.sh`、`deploy.sh`、`restart.sh`、`status.sh`、`podlist.sh`、`log*.sh` | **服务端一律忽略且永不执行**（Chart 内 `files/*.sh` 原样保留） |
| **打包残留清理** | 打包前必须剔除 `.xterminal-transfer/`、`.git/`、`__MACOSX/`、`tmpcharts/`、`._*` 等工具与临时残留 | 本地校验报错/告警，禁止带入生产交付包 |

---

## 3. 目录结构与 `bundle.yaml`（Schema v2.0）规范

### 3.1 两种推荐目录布局

#### 形态 A：单应用 Helm 包（极简）

```text
<app-slug>-<version>/
├── bundle.yaml                  # 推荐：应用元信息、源仓库声明与预检提示
├── README.md                    # 可选：控制台详情页展示文档
├── Chart.yaml                   # 必填（apiVersion: v2，含合法 SemVer version 与非空 appVersion）
├── values.yaml                  # 默认配置
├── values.schema.json           # 推荐：参数校验与部署向导表单生成
├── templates/                   # K8s 模板
├── charts/                      # 已 vendor 的子 Chart（无 tmpcharts/）
└── images/                      # 离线镜像归档（支持单 tar 含多镜像）
    └── <component>-amd64.tar
```

#### 形态 B：多组件套装包（`kind: stack`，兼容现有平铺目录）

打包方既可以使用规整的 `charts/` + `manifests/` 分层目录，也可以**直接沿用现有平铺目录结构**（在 `bundle.yaml` 的 `steps[].chart_path` 与 `steps[].path` 中声明相对路径即可，无需强制迁移已有 Chart 文件夹）：

```text
<stack-slug>-<version>/
├── bundle.yaml                  # 必填（schema_version: "2.0", kind: stack）
├── README.md                    # 推荐：套装说明与前置注意事项
├── <chart-a>/                   # 各组件 Helm Chart 目录（可放在根目录或 charts/ 子目录下）
├── <chart-b>/
├── kustomize/                   # 或 manifests/：各组件 Kustomize / 原生 YAML 目录
│   ├── <addon-1>/               # 每个 Kustomize 目录必须含唯一 kustomization.yaml
│   └── <addon-2>/
├── hooks/                       # 可选：前置初始化目录（或顶层 flyway/ 与 nacos/）
└── images/                      # 离线镜像归档目录（允许 .tar / .tar.gz / .tgz / .tar.xz / .txz，允许单 tar 多镜像）
    └── <component>-amd64.tar
```

### 3.2 `bundle.yaml` 核心字段规范

| 顶层字段 | 必填 | 类型 | 说明 |
|---|---|---|---|
| `schema_version` | 是 | string | 固定为 `"2.0"`（向后兼容旧版 `"1"` / `"1.0"` / `"1.1"`） |
| `kind` | 是 | enum | `helm` \| `stack` \| `manifest` \| `binary` \| `tool_image` |
| `runtime_type` | 是 | enum | `k8s` \| `binary` \| `tool_image` |
| `metadata` | 是 | object | 含 `app_slug`（DNS 小写短横线，全局唯一）、`display_name`、`version`（严格 SemVer 2.0，无 `v` 前缀）、`app_version`、`category`（`gateway`/`middleware`/`observability`/`business`/`infra`）、`description`、`changelog`、`default_namespace`、`min_kube_version` |
| `preflight` | 否 | object | 含 `requires_cluster_admin`（预览阻断且部署校验超管权限）、`min_nodes`、`recommended_nodes`、`required_storage_classes`、`required_node_labels`、`conflicts`（声明式存量冲突检测，支持 `type`、`namespace`、`release_names`、`action` `warn`\|`block`、`allow_guided_cleanup` 与 `message`） |
| `parameters` | 否 | list | 部署向导参数定义（`name`、`label`、`type`、`required`、`default`、`when`、`description`）；`type` 支持 `string` \| `boolean` \| `number` \| `storage_class` \| `secret` |
| `images` | 否 | object | `source_registries`（需要重写为目标集群仓库的源镜像域名列表，如 `["harbor.example.com"]`）与 `archives`（声明各镜像 tar 文件、架构 `arch`、镜像数与关联 `steps`） |
| `variants` | 否 | list | 仅 `kind: helm` 多拓扑变体使用，每项含 `name`、`label`、`chart_path` |
| `steps` | 条件必填 | list | **`kind: stack` 必填**：按有向无环图（DAG）编排的部署步骤列表，见下文 |

#### `steps[]` 编排步骤字段说明（替代命令式 Shell）

- `id`（必填，唯一标识）、`type`（`helm` \| `kustomize` \| `manifest`）、`depends_on`（前置步骤 `id` 列表，不得存在环依赖）、`enabled_when`（可选布尔条件表达式，例如 `"${params.enable_otel_java}"`）。
- 当 `type: helm`：`release_name`、`chart_path`（相对路径指向含 `Chart.yaml` 的目录或 `.tgz`）、`namespace`、`create_namespace`、`upgrade_crds`、`timeout`、`value_bindings`、`conditional_values`（`when` + `set`，例如按节点数切换 `strictAntiAffinity`）。
- 当 `type: kustomize` / `manifest`：`path`（目录或单文件相对路径）、`namespace`、`template_vars`（键值映射，替换清单中的 `${VAR}` 占位符，例如 `${MASTER_IP}`）。
- `wait`（可选等待门控）：`timeout` + `conditions[]`，支持校验标准工作负载（`Deployment` / `StatefulSet` / `DaemonSet` `Available` / `Ready`）、Pod 集合（`kind: Pod` 支持 `all_pods: true` 等待命名空间内全部 Pod 就绪或 `label_selector` 按标签筛选 Pod 就绪，允许 `Succeeded` 状态 Job Pod 并在 `Failed` 时报错）、CRD（`CustomResourceDefinition` `Established=True`）或自定义资源状态（如 `cert-manager.io/v1` `Certificate` `Ready=True`）。
- **受控存量冲突引导清理（`preflight.conflicts[].allow_guided_cleanup`）**：当 `type: helm_release` 冲突项显式声明 `allow_guided_cleanup: true` 时，部署向导在预检阶段向管理员展示冲突命名空间与 Release 列表并提供需显式确认的清理入口，经 `POST /api/market/stacks/conflicts/cleanup`（必传 `confirm: true`）按 `bundle.yaml` 白名单与 `helm.write`/清单安全校验受控卸载并等待 Pod 终止；服务端与控制台**绝不**在安装流程中静默自动卸载存量 Release。

#### 内置只读上下文变量（可在 `parameters[].default`、`conditional_values`、`value_bindings`、`template_vars` 中引用）

| 变量名 | 含义 |
|---|---|
| `${cluster.node_count}` | 目标集群当前节点总数（整数） |
| `${cluster.master_ip}` | 目标集群控制面首个节点内网 IP |
| `${cluster.default_storage_class}` | 目标集群默认 `StorageClass` 名称 |
| `${cluster.pull_registry}` | KubeZhiwei 为目标集群解析出的有效拉取仓库地址 |
| `${release.namespace}` | 本次部署用户选择的目标命名空间 |

> 完整可用样板见 [`vmks-bundle.yaml`](examples/vmks-bundle.yaml)。

---

## 4. 子构件规范（Helm Chart / Kustomize / 镜像归档）

### 4.1 Helm Chart 规范

1. **元数据完整性**：每个 `Chart.yaml` 必须包含非空的 `name`、`version` 与 `appVersion`。
   - 包主版本号（`bundle.yaml` `metadata.version` 与自研主 Chart `Chart.yaml` `version`）必须为**严格 SemVer 2.0**（如 `1.0.0`、`1.31.9-otel.1`，不含前导 `v`）。
   - `kind: stack` 引用的第三方上游 Chart（如 `cert-manager` 的 `v1.18.6`）允许保留原样前导 `v`，解析时归一化处理。
2. **依赖自包含**：部署期集群可能完全离线，必须在打包前完成 `helm dependency update` 并将子 Chart 打包到 `charts/`；禁止保留 `tmpcharts/`，禁止在同一 `charts/` 下同时存在同名解压目录和 `.tgz`。
3. **可配置性与表单友好**：推荐为业务/主 Chart 提供 `values.schema.json` 或 `questions.yaml`；若模板支持统一镜像仓库前缀（如 `global.imageRegistry` 或 `image.registry`），需在 `values.yaml` 中保留明确字段，便于与 `images.source_registries` 联动重写。

### 4.2 镜像归档规范（允许单 tar 含多镜像）

1. **允许单 tar 多镜像**：支持按组件打包为多镜像归档（例如 `vm-stack-amd64.tar` 内含 19 个镜像），也支持单镜像单 tar。为便于并发传输、增量替换与失败重试，单个镜像 tar 体积建议控制在 `<= 1 GiB`（超过时建议按子组件适度拆分，不作硬性阻断）。
2. **归档格式与 Tag 完整**：必须使用 `docker save`、`nerdctl save` 或 `crane` 导出包含完整 `manifest.json`（Docker save / Docker 25+ OCI tar）或纯 OCI 布局（`oci-layout` + `index.json`）的归档；Docker save 格式每个条目必须带有完整非空的 `RepoTags`（`<registry>/<project>/<name>:<tag>`），纯 OCI 布局回退时条目 `annotations` 必须包含带显式 Tag 的 `io.containerd.image.name` 或 `org.opencontainers.image.ref.name`（缺省或无 Tag 条目一律拒绝）。S3 存储按镜像 tar 文件 SHA-256（`images/<appID>/archives/<sha16>.tar`）内容寻址去重。
3. **版本不可变与禁止 `:latest`**：
   - 离线包面向 `IfNotPresent` 缓存策略集群交付，**生产发版禁止使用 `:latest` 标签**（若包内含 `:latest` 镜像，本地校验发出告警，后续升级一旦变更镜像内容将因同 Tag 摘要冲突触发 `409 Conflict`）。
   - 仅更新镜像代码时，必须赋予新的镜像 Tag 后重新导出并上传。
4. **源仓库声明**：必须在 `bundle.yaml` 的 `images.source_registries` 中列出全部原镜像域名（如 `harbor.example.com`、`docker.io` 等），确保跨集群部署时工作负载与 CRD 内的镜像引用均能准确重写为目标集群私有仓库地址。

### 4.3 Kustomize 与原生 YAML 规范

1. **唯一确定的 `kustomization.yaml`**：凡 `type: kustomize` 引用的目录必须包含 `kustomization.yaml`；禁止同一目录下放置定义相同 `(apiVersion, kind, namespace, name)` 的两份互斥 YAML 文件（若存在多套配置模式，必须通过 `kustomization.yaml` 显式引用其一，或拆分为两个独立目录由 `enabled_when` 切换）。
2. **禁止硬编码环境参数与命令式改写**：禁止在 YAML 中写死宿主机 IP（如 `masterip`）、固定 `StorageClass` 名称或明文密码，一律替换为 `${VAR}` 占位符并通过 `template_vars` / `parameters` 绑定；不得依赖 `sed -i` 改写包内文件。
3. **剥离非幂等运维动作**：严禁在安装包内附带自动卸载存量监控栈（`helm delete`）或操作底层存储组件（如重启 `openebs` provisioner）的脚本；旧版本共存检查通过 `preflight.conflicts` 声明提示，由管理员显式确认。

### 4.4 S3 镜像归档留存策略、跨仓接力与补传恢复

1. **默认 7 天可配置留存与 5 闸门 GC**：
   - S3 桶（`kubea-app-market`）不挂载桶级生命周期过期规则，改由服务端存储治理策略（`platform_kv_configs["market_storage_settings"]`，默认 `image_retention_days: 7`、可通过 `KUBEA_MARKET_IMAGE_RETENTION_DAYS` 覆盖，`0` 表示永久保留；`retention_clock_mode: "last_used_at"` 滑动续期）与 HA Leader 周期 GC（`RunPeriodicMarketStorageGC`，默认每 `6h`）统一管理；
   - GC 执行前严格校验 5 道保护闸门：① `pinned`（用户常驻固定）；② `tool_image`（`protect_tool_images: true`）；③ `not_expired`；④ `unsynced`（`protect_unsynced_images: true` 时保护未同步至任何集群仓库的归档）；⑤ `in_use`（存在进行中的上传/解析或发布任务）。同时在 `raw_bundle_cleanup_mode: "after_parse"`（默认）下解析完成后自动清理 `bundles/` 原始上传压缩包。
2. **淘汰后跨集群复制与 `rehydrated` 补传恢复闭环**：
   - 当镜像 tar 归档因超期被 GC 淘汰（`tar_status = "evicted"`）后，向新集群部署或同步时，服务端先通过 `copyEvictedArtifactFromPeerRegistry` 检查同一 `artifact_id` 是否已在其他通过 SSRF 安全校验的对等集群仓库存在同摘要副本（单镜像或经 `remote.WriteIndex` 的多架构 OCI 索引）并执行流式接力复制；
   - 在 `POST /api/market/stacks/preview` 响应的 `resolved_images[]` 中通过 `sync_source`（`target_cached` / `s3_archive` / `registry_copy` / `evicted_unavailable`）提前告知可用性；
   - 若既无 S3 归档又无可用对等集群副本，同步返回 `410 Gone`（`ErrMarketArtifactEvicted`），运维或管理员只需重新上传同版本离线包或对应镜像 tar，服务端命中校验后自动触发 `outcome: "rehydrated"` 补传恢复 S3 归档、`tar_status = "stored"` 并重置留存计时。

---

## 5. 双通道上传规范（接口上传 + 页面上传）

接口与页面共用同一套鉴权、分片、SHA-256 校验、5 态幂等/恢复判定与安全检查边界。

### 5.1 通道一：接口上传（CI/CD 与自动化运维平台）

1. **认证与权限**：
   - 使用专用服务账号（`must_change_password: false`）签发的个人访问令牌（PAT），请求头携带 `Authorization: Bearer kubea_pat_...`。
   - 上传与查询需具备平台权限 `market.write` / `market.read`。
2. **模式 A — 小包单次直传（`<= 512 MiB`）**：
   - `POST /api/market/packages/upload`（`multipart/form-data`）
   - 支持整包模式（`file=@<bundle>.tar.gz`）与拆分模式（`chart=@<chart>.tgz` + 多个 `images=@<img1>.tar`）；支持附加 `sha256`、`app_slug`、`chart_path` 与 `dry_run=true`（仅校验不入库）。
3. **模式 B — 大包分片上传（`> 512 MiB` 必选，建议 `> 50 MiB` 启用，如 `vmks` 1.65 GiB）**：
   - **初始化会话**：`POST /api/market/packages/uploads/init`（传入 `file_name`、`file_size`、`part_size` `[1 MiB, 128 MiB]`、可选 `sha256`）→ 返回 `upload_id`、`total_parts`、`expires_at`（24h）。
   - **上传分片**：`PUT /api/market/packages/uploads/:uploadId/parts/:partNum`（`1 <= partNum <= total_parts`，支持 `application/octet-stream` 与失败幂等覆盖重传）。
   - **断点查询**：`GET /api/market/packages/uploads/:uploadId` 查询上传会话状态、已上传字节数与已上传分片清单，支持断网续传。
   - **完成合并与解析**：`POST /api/market/packages/uploads/:uploadId/complete`（支持 `dry_run` 与可选 `async` 布尔开关）；`dry_run=false` 且请求体传 `async: true` 或省略 `async` 且文件总大小超过 `128 MiB`（`marketAsyncUploadThresholdBytes`）时异步返回 `202 Accepted`（`status: "parsing"`、`parse_stage`、`progress_pct`），否则同步返回 `200 OK`；异步模式下通过轮询 `GET /api/market/packages/:bundleId` 获取解析阶段（`verifying_extracting` → `uploading_images` → `completed`）与最终结果，避免网关 504 超时。
   - **异常中止**：`DELETE /api/market/packages/uploads/:uploadId` 中止会话并清理 S3 暂存分片。

```bash
# 大包分片上传标准参考流程（CI/CD 脚本模板）
KUBEA_BASE="http://<kubea-host>:19090"
KUBEA_PAT="<YOUR_KUBEA_PAT>"
BUNDLE="vmks-1.0.0-amd64.tar.gz"
SIZE=$(stat -c%s "$BUNDLE")
SHA=$(sha256sum "$BUNDLE" | awk '{print $1}')

# 1. 初始化分片会话（推荐 part_size 取 16 MiB 或 32 MiB）
INIT_RESP=$(curl -fsS -X POST "$KUBEA_BASE/api/market/packages/uploads/init" \
  -H "Authorization: Bearer $KUBEA_PAT" \
  -H 'Content-Type: application/json' \
  -d "{\"file_name\":\"$BUNDLE\",\"file_size\":$SIZE,\"part_size\":16777216,\"sha256\":\"$SHA\"}")
UPLOAD_ID=$(echo "$INIT_RESP" | jq -r '.data.upload_id')
PART_SIZE=$(echo "$INIT_RESP" | jq -r '.data.part_size')

# 2. 切分并逐片上传（出错时调 DELETE /api/market/packages/uploads/$UPLOAD_ID 清理）
split -b "$PART_SIZE" -d -a 4 "$BUNDLE" /tmp/kubea_part_
PART_NUM=1
for f in /tmp/kubea_part_*; do
  curl -fsS -X PUT "$KUBEA_BASE/api/market/packages/uploads/$UPLOAD_ID/parts/$PART_NUM" \
    -H "Authorization: Bearer $KUBEA_PAT" \
    -H 'Content-Type: application/octet-stream' \
    --data-binary "@$f" >/dev/null
  PART_NUM=$((PART_NUM + 1))
done
rm -f /tmp/kubea_part_*

# 3. 合并并解析入库（> 128 MiB 默认返回 202，轮询 GET /api/market/packages/:bundleId）
curl -fsS -X POST "$KUBEA_BASE/api/market/packages/uploads/$UPLOAD_ID/complete" \
  -H "Authorization: Bearer $KUBEA_PAT" \
  -H 'Content-Type: application/json' \
  -d "{\"sha256\":\"$SHA\"}" | jq .
```

#### 统一返回与 5 态幂等 / 恢复 / 冲突判定

| 结果 / 状态码 | `outcome` | 触发条件 |
|---|---|---|
| `200 OK` | `duplicate` | 同应用同版本，Chart/编排摘要与全部镜像 `(repository:tag, digest)` 完全一致（且 S3 归档均未处于 `evicted`），幂等返回既有 `bundle_id` |
| `200 OK` | `rehydrated` | 同应用同版本，Chart/编排摘要与镜像摘要一致，但存在至少 1 个处于 `evicted` 状态的匹配镜像制品；重新写入 S3 归档、恢复 `tar_status = "stored"` 并返回 `rehydrated_count`（`already_exists: false`） |
| `200 OK` | `image_only` | Chart/编排模板与非镜像配置未变更，仅新增新 Tag 镜像制品，复用既有 Chart 版本 |
| `200 OK` | `chart_upgrade` | 首次入库，或提交了递增后的新 SemVer `version` |
| `202 Accepted` | —（异步解析中） | `dry_run=false` 且 `async=true`（或未指定 `async` 且总大小 `> 128 MiB`）；返回 `status: "parsing"`、`parse_stage`、`progress_pct` |
| `400 Bad Request` | — | 归档格式损坏、`>= 2` 层嵌套归档、伴生 `.sha256` 校验失败、越界/链接安全违规、缺少必填字段、`bundle.yaml` Schema 非法或 SHA-256 不匹配 |
| `409 Conflict` | — | 同 `version` 下篡改了模板/编排/非镜像 `values.yaml`，或沿用相同 `repository:tag` 却更换了镜像 Digest |
| `429 Too Many Requests` | — | 并发提交同一分片上传锁（`withUploadLock` 5s 抖动退避后仍忙），响应头含 `Retry-After: 1` |

### 5.2 通道二：页面上传（KubeZhiwei 控制台 UI）

进入控制台 **「应用市场 → 上传离线应用包」**，支持以下标准交互：

1. **单包上传**：拖拽或选择 `.tar.gz` / `.tgz` / `.tar` / `.tar.xz` / `.txz` 文件。体积 `<= 50 MiB` 自动走直传；超过 `50 MiB` 自动切换 `16 MiB` 分片上传并展示分片/合并/解析阶段进度条，支持随时取消并清理暂存分片。
2. **拆分上传（推荐用于大包增量更新）**：分别选择 Chart 包（或轻量编排包）与需要变更的 1 个或多个镜像 `.tar`（可多选），无需重复上传数 GB 未变更镜像。
3. **Dry-Run 预检开关**：上传前可开启「仅预检不入库」，验证包结构、版本与冲突检查后再正式入库。
4. **解析回显与一键部署**：上传完成后直接展示应用元数据、`stack` 编排步骤/变体、参数提示、Hook 与镜像明细表；校验通过后可点击 **「立即部署 / 升级」** 直接拉起部署向导。

---

## 6. 打包方改造成本评估（以现存 `vmks` 为例）

对照 `D:\vmks`（展开总体积 4.49 GiB、压缩后 1.65 GiB、8 个 Helm Chart、5 组 Kustomize、9 个镜像归档共 32 个镜像）实测评估，打包方**无需重构目录或拆分已有镜像包**，改造成本极低：

| 类别 | 现存 `vmks` 情况 | 是否需要改造 | 具体说明 |
|---|---|---|---|
| **8 个 Helm Chart 目录** | `cert-manager`、`victoria-metrics-k8s-stack` 等 | **零改动** | 保持现有目录位置与 `values.yaml` 原样；`cert-manager` 的 `v1.18.6` 由 `stack` 子图规范直接兼容 |
| **9 个镜像归档 (`images/*.tar`)** | 含 `vm-stack-amd64.tar`（2.03 GiB / 19 镜像）等 | **零改动** | 允许单 tar 含多镜像；全部 32 个镜像均含完整 `RepoTags` |
| **外层压缩打包方式** | 单层/双层 `tar + gzip` | **零改动** | 允许外层 `.tar.gz`（及 1 层内嵌 `.tar`），现场无需调整打包压缩流程 |
| **新增根目录 `bundle.yaml`** | 缺失（原用 `install.sh` + `helmfile-*.yaml`） | **需新增（1 个文件）** | 直接套用 [`vmks-bundle.yaml`](examples/vmks-bundle.yaml)，声明 13 步顺序、参数与冲突提示（可先保留原 `install.sh`，KubeZhiwei 自动忽略） |
| **清理打包残留目录** | 含空目录 `.xterminal-transfer/` | **需清理（1 条命令）** | 打包 `tar` 命令增加 `--exclude='.xterminal-transfer' --exclude='.git' --exclude='__MACOSX'` |
| **参数化 Webhook IP** | `kustomize/webhoos-svc/ep.yaml` 硬编码 `ip: masterip` | **微调（1 行）** | 将 `masterip` 改为 `${MASTER_IP}`，由 `bundle.yaml` 的 `parameters.webhook_host_ip` 自动注入 |
| **消除 `otel-java` 目录互斥冲突** | `kustomize/otel-java/` 缺 `kustomization.yaml` 且并存 `otel-collector.yaml` 与 `otel-collector-batch.yaml` | **微调（1 个小文件）** | 在 `kustomize/otel-java/` 新增 `kustomization.yaml` 显式引用 `instrumentation.yaml` 与线上生效的 `otel-collector-batch.yaml` |
| **固定 `:latest` 镜像标签** | `vm-stack-amd64.tar` 含 `grafana-image-renderer:latest` | **建议优化（非阻断）** | 首次入库不阻断；建议下次发版为该镜像赋予显式版本号 Tag，避免后续升级触发 `409` |

---

## 7. 本地自检与交付前检查清单

打包方在上传至 KubeZhiwei 之前，必须在本地先执行零依赖校验脚本（无需上传 2 GB 文件即可秒级定位规范问题）：

```bash
# 1. 校验待打包源目录（支持外挂待评审的 bundle.yaml）
node scripts/kubea-bundle-lint.mjs /path/to/vmks --bundle-yaml docs/examples/vmks-bundle.yaml

# 2. 直接校验已打好的压缩包（流式索引检查）
node scripts/kubea-bundle-lint.mjs /path/to/vmks.tar.gz

# 3. CI 流水线严格模式 + JSON 输出（存在 WARN 也返回非 0 退出码）
node scripts/kubea-bundle-lint.mjs /path/to/bundle-dir --strict --json
```

交付前逐项核对：
- [ ] `bundle.yaml` 位于包根目录，`schema_version: "2.0"`，版本号为合法 SemVer 2.0；
- [ ] 已剔除 `.xterminal-transfer/`、`.git/`、`__MACOSX/`、`tmpcharts/` 等残留；
- [ ] 所有 Kustomize 目录均有 `kustomization.yaml`，无硬编码宿主机 IP 或互斥重复资源文件；
- [ ] `images/` 下全部镜像具备非空 `RepoTags`，生产包尽量消除 `:latest`；
- [ ] 本地运行 `node scripts/kubea-bundle-lint.mjs` 无 `ERROR`。
