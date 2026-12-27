# 日志查询接口（VictoriaLogs）

通用日志查询 API：`GET /api/k8s/logs/query`。  
kubea 按目标集群的 **K8s 版本** 自动选择日志后端；**K8s 1.35** 走 **VictoriaLogs（VLog）**。

相关实现：

| 层 | 文件 |
|---|---|
| 路由 | `controller/router.go` → `GET /api/k8s/logs/query` |
| Controller | `controller/log_query.go` |
| 服务 | `service/log_query_service.go` |
| 后端选择 | `service/log_backend_resolver.go`、`service/k8s_version.go` |
| VLog 客户端 | `service/vlog_client.go` |

---

## 1. 接口概览

| 项 | 说明 |
|---|---|
| **Method** | `GET` |
| **Path** | `/api/k8s/logs/query` |
| **Content-Type** | 无 body；参数为 query string |
| **成功 HTTP** | `200` |
| **参数错误** | `400` |
| **服务端/后端错误** | `500` |

响应统一 envelope：

```json
{ "msg": "success", "data": { ... } }
```

---

## 2. 请求参数

| 参数 | 类型 | 必填 | 默认 | 说明 |
|------|------|------|------|------|
| `cluster` | string | 否 | 已注册集群 | 目标集群名；用于探测 K8s 版本并选择 backend。空串或任意未知名一律归一到已注册集群（`K8s.Normalize`） |
| `namespace` | string | 否 | — | 过滤 `kubernetes.pod_namespace`（精确匹配） |
| `pod` | string | 否 | — | 过滤 `kubernetes.pod_name`（精确匹配） |
| `container` | string | 否 | — | 过滤 `kubernetes.container_name`（精确匹配） |
| `keyword` | string | 否 | — | 日志正文短语匹配（LogsQL phrase） |
| `start` | string | 否 | `end - 1h` | 起始时间，**RFC3339**（如 `2026-07-21T10:00:00Z`） |
| `end` | string | 否 | `now` | 结束时间，**RFC3339** |
| `limit` | int | 否 | `200` | 返回条数上限；`<=0` 用默认；**硬顶 1000** |

### 参数校验规则

- `cluster` 为空或未知名 → 归一到已注册集群（不再返回 400）
- `start` / `end` 非 RFC3339 → `400`，提示时间格式错误
- `limit > 1000` → 静默截断为 `1000`

### 示例

```http
GET /api/k8s/logs/query?cluster=PROD-1&namespace=default&pod=app-xxx-0&container=app&keyword=OutOfMemoryError&start=2026-07-21T08:00:00Z&end=2026-07-21T09:00:00Z&limit=100
```

```bash
curl -sG 'http://localhost:19090/api/k8s/logs/query' \
  --data-urlencode 'cluster=PROD-1' \
  --data-urlencode 'namespace=default' \
  --data-urlencode 'keyword=OutOfMemoryError' \
  --data-urlencode 'start=2026-07-21T08:00:00Z' \
  --data-urlencode 'end=2026-07-21T09:00:00Z' \
  --data-urlencode 'limit=50'
```

---

## 3. 成功响应

### 3.1 查得日志（`total > 0`）

```json
{
  "msg": "success",
  "data": {
    "entries": [
      {
        "timestamp": "2026-07-21T08:15:32.123456789Z",
        "namespace": "default",
        "pod": "app-xxx-0",
        "app": "app",
        "container": "app",
        "node": "node-01",
        "stream": "stdout",
        "message": "java.lang.OutOfMemoryError: Java heap space"
      }
    ],
    "total": 1
  }
}
```

### 3.2 无日志输出（`total == 0`）

当所选时间范围内未产生日志时，HTTP 状态码仍为 `200`，`entries` 归一为空切片 `[]`（绝不返回 `null`），且在顶层 `msg` 与 `data.message` 明确提示：

```json
{
  "msg": "此区间没有日志输出",
  "data": {
    "entries": [],
    "total": 0,
    "message": "此区间没有日志输出"
  }
}
```

### `data.entries[]` 字段

| 字段 | 类型 | 来源（VLog / Vector） | 说明 |
|------|------|----------------------|------|
| `timestamp` | string (RFC3339Nano) | `_time` | 日志时间 |
| `namespace` | string | `kubernetes.pod_namespace` | 命名空间 |
| `pod` | string | `kubernetes.pod_name` | Pod 名 |
| `app` | string | `kubernetes.pod_labels.app` | app 标签 |
| `container` | string | `kubernetes.container_name` | 容器名 |
| `node` | string | `kubernetes.pod_node_name` | 所在节点 |
| `stream` | string | `stream` | `stdout` / `stderr` |
| `message` | string | `_msg` | 日志正文 |
| `total` | int | — | 本次返回条数（`len(entries)`，非全量 count） |

---

## 4. 错误响应

| HTTP | 场景 | 示例 `msg` |
|------|------|------------|
| 400 | 参数绑定失败 | `绑定参数失败: ...` |
| 400 | 时间格式错误 | `start 时间格式错误，需为 RFC3339: ...` |
| 500 | 版本探测 / backend 解析失败 | （错误原文） |
| 500 | VLog 请求失败或非 200 | `请求VLog失败: ...` / `VLog返回错误: status=..., body=...` |

错误时 `data` 均为 `null`：

```json
{ "msg": "start 时间格式错误，需为 RFC3339: ...", "data": null }
```

---

## 5. Backend 选择（何时走 VLog）

解析顺序（`LogBackendResolver`）：

1. 若配置了 `log_oom_autodump.force_backend`（或环境变量 `LOG_BACKEND_FORCE`），**强制**使用该后端，跳过版本探测。
2. 否则对 `cluster` 探测 K8s 版本（缓存 10 分钟），按 major.minor 映射：

| K8s 版本 | Backend | 说明 |
|----------|---------|------|
| `1.24` | `loki_standalone` | Loki 单机 |
| `1.30` | `loki_cluster` | Loki 分布式 |
| `1.35` | **`vlog_cluster`** | **VictoriaLogs** |

未识别版本且未 force → 返回错误。

---

## 6. VLog 下游协议（实现细节）

kubea 将结构化参数翻译为 **LogsQL**，再请求 VictoriaLogs 的 HTTP API。

### 6.1 下游请求

| 项 | 值 |
|---|---|
| Method | `POST` |
| URL | `{endpoint}/select/logsql/query` |
| Content-Type | `application/x-www-form-urlencoded` |
| Form 字段 | `query`, `start`, `end`, `limit` |
| 鉴权 | 可选 `Authorization: Bearer {auth_token}`（单租户部署通常不需要） |

**注意**：VictoriaLogs 单租户部署 **不使用** Loki 的 `X-Scope-OrgID`。

### 6.2 LogsQL 构造规则（`buildLogsQL`）

| 条件 | LogsQL |
|------|--------|
| 无过滤 | `*` |
| 仅 namespace | `{kubernetes.pod_namespace="ns1"}` |
| ns + pod + container | `{kubernetes.pod_namespace="ns1",kubernetes.pod_name="pod1",kubernetes.container_name="c1"}` |
| 带 keyword | `{...} "out of memory"`（短语匹配，追加在 stream filter 后） |

字段名以 **Vector `kubernetes_logs` source** 采集的真实字段为准。

### 6.3 下游响应

- 格式：**JSON Lines**（每行一条 JSON）
- 单行关键字段：`_msg`、`_time`、`_stream`，以及展开的 `kubernetes.*` 字段
- kubea 扫描缓冲最大 **8MB/行**（node labels 等可能很大）

### 6.4 默认 endpoint

```text
http://vlc-victoria-logs-cluster-vlselect.vmks:9471
```

（`config.DefaultVLogClusterEndpoint`，对应 vmks 命名空间的 vlselect Service）

---

## 7. 配置

配置挂在 `log_oom_autodump` 下（与 OOM 自动 Dump **共用** backends 配置，但查询服务与 Dump 逻辑解耦）。

```yaml
log_oom_autodump:
  # 可选：强制后端，跳过版本识别
  # force_backend: "vlog_cluster"   # loki_standalone | loki_cluster | vlog_cluster

  backends:
    vlog_cluster:
      endpoint: "http://vlc-victoria-logs-cluster-vlselect.vmks:9471"  # 空则用默认
      timeout: 30          # 秒，默认 30
      # auth_token: ""     # 可选 Bearer token
      # tenant_id: ""      # VLog 客户端当前忽略（预留给统一配置结构）
```

### 环境变量覆盖

| 变量 | 含义 |
|------|------|
| `VLOG_CLUSTER_ENDPOINT` | VLog 查询入口 |
| `VLOG_CLUSTER_TENANT_ID` | 配置字段（VLog 客户端当前不发租户头） |
| `VLOG_AUTH_TOKEN` | Bearer Token |
| `LOG_BACKEND_FORCE` | 强制 backend：`loki_standalone` \| `loki_cluster` \| `vlog_cluster` |

---

## 8. 前端约定

TypeScript 类型见 `web/src/api/types.ts`（`LogEntry`），调用封装见 `web/src/api/k8s.ts`：

```ts
queryLogs(
  { cluster },
  { namespace, pod, container, keyword, start, end, limit },
)
// → GET /api/k8s/logs/query
// → data: { entries: LogEntry[]; total: number }
```

---

## 9. 与 OOM 自动 Dump 的关系

| 能力 | 通用日志查询 | OOM 自动 Dump |
|------|--------------|---------------|
| HTTP API | `GET /api/k8s/logs/query` | 无对外查询 API（内部轮询） |
| Backend 配置 | 共用 `log_oom_autodump.backends` | 同左 |
| 服务实例 | `service.LogQuery` | `service.LogOOMAutoDump` |
| VLog 查询 | `buildLogsQL`（结构化过滤） | `buildOOMLogsQL`（namespaces + 正则，并排除 `kubea` 容器） |

二者解耦：通用查询只负责按 cluster 查日志，不触发 dump。

---

## 10. 行为摘要（给调用方）

1. **必须传 `cluster`**；1.35 集群自动走 VLog。
2. 默认查 **最近 1 小时**，最多 **200** 条（上限 1000）。
3. `namespace` / `pod` / `container` 均为 **精确匹配**；`keyword` 为正文 **短语** 匹配。
4. `total` 是本次返回条数，不是全局命中总数。
5. 调试 VLog 连通性时，可关注服务日志中的 `初始化VLog客户端` / `VLog连通性探测成功`（Debug 级会打 query 时间窗，Info 不打印 query 原文，避免 OOM 关键字自激告警）。
