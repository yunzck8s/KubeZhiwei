# 统一日志探索器接口（Unified Log Explorer）

统一日志探索器提供面向 Kubernetes 容器流与宿主机二进制中间件流的跨源、跨引擎检索、直方图分桶、分面归因、字段自动补全、Drain 模板聚类、多维统计分析、AI 自然语言检索（NLQ）/错误摘要、团队共享保存视图及 Live Tail WebSocket 流。

相关实现：

| 层 | 文件 |
|---|---|
| 路由 | `controller/router.go` → `/api/k8s/logs/*`、`/ws/logs/tail` |
| Controller | `controller/log_explorer.go` |
| 统一查询/直方图/分面 | `service/log_unified_service.go`、`service/log_unified_dsl.go`、`service/vlog_unified.go`、`service/loki_unified.go` |
| 多格式流式导出 | `service/log_export_service.go`（`GET /api/k8s/logs/export`） |
| 模式聚类 / 多维分析 | `service/log_patterns.go`、`service/log_analytics_service.go` |
| AI NLQ / 摘要 / 实时流 | `service/log_nlq_service.go`、`service/log_tail_service.go` |
| 保存视图存储 | `service/log_views_store.go`（`ConfigMap/kubea-runtime-state`） |

---

## 1. 端点清单与鉴权边界

所有 HTTP 接口均位于 `/api/k8s/logs/*`、WebSocket 位于 `/ws/logs/tail`，受 `middle.TokenAuth()` 保护（`Authorization: Bearer <token>` 或 `?token=`）：

| Method | Path | 说明 | 只读角色（`readonly`） |
|---|---|---|---|
| `GET` | `/api/k8s/logs/meta` | 集群日志主引擎、中间件 VLog 可用性与能力矩阵 | 放行 |
| `GET` | `/api/k8s/logs/unified/query` | 跨源统一日志检索与游标分页 | 放行 |
| `GET` | `/api/k8s/logs/unified/histogram` | 分层时间直方图（`total/error/warn/info`） | 放行 |
| `GET` | `/api/k8s/logs/unified/facets` | 左侧维度计数、动态属性与 ERROR 异常归因洞察 | 放行 |
| `GET` | `/api/k8s/logs/unified/fields` | 可用字段目录及指定字段候选值 | 放行 |
| `GET` | `/api/k8s/logs/unified/patterns` | Drain 算法日志模板聚类与变量槽位统计 | 放行 |
| `GET` | `/api/k8s/logs/unified/analytics` | 多维分组时序/TopN/明细表格聚合（`count`/`uniq`） | 放行 |
| `GET` | `/api/k8s/logs/export` | 多格式（`txt`/`log`/`csv`/`jsonl`）分批流式导出（记入 `LogExport` 审计） | 放行（`log.read` + 命名空间级 RBAC） |
| `POST` | `/api/k8s/logs/nlq` | 自然语言转统一 DSL 与动作/导出意图（不记入变更审计） | `403` |
| `POST` | `/api/k8s/logs/summarize` | 错误样本聚合去重与 AI 根因摘要（不记入变更审计） | `403` |
| `GET` | `/api/k8s/logs/views` | 内置只读视图与团队共享视图列表 | 放行 |
| `POST` | `/api/k8s/logs/views` | 创建团队共享视图（记入 `LogSavedView` 审计） | `403` |
| `PUT` | `/api/k8s/logs/views/:id` | 更新自定义视图（内置视图返回 `403`，记入审计） | `403` |
| `DELETE` | `/api/k8s/logs/views/:id` | 删除自定义视图（内置视图返回 `403`，记入审计） | `403` |
| `GET` | `/ws/logs/tail` | 实时日志流 WebSocket（JSON 文本帧） | 放行 |

标准 JSON 响应信封：`{ "msg": "success", "data": <payload> }`（`/api/k8s/logs/views*` 在存在 `persistence_warning` 时顶层 `msg` 会设为对应警告文本）；所有列表切片均返回空数组 `[]` 而非 `null`。

---

## 2. 查询与分析接口参数

### 2.1 `GET /api/k8s/logs/meta`

- Query：`cluster`（可选，按 `K8s.Normalize` 归一）
- Data：`UnifiedLogMeta`（`cluster`、`primary_backend`、`middleware_vlog_available`、`capabilities: { exact_facets, exact_histogram, native_tail, dynamic_field_analytics, ai_nlq_available }`）

### 2.2 `GET /api/k8s/logs/unified/query`

- Query：`cluster`、`q`（统一 DSL）、`start` / `end`（RFC3339/RFC3339Nano，默认最近 15m）、`limit`（默认 200，上限 1000）、`cursor`、`service_port`、`keyword_expr`（JSON AST）、`excludes`（JSON 字符串数组或重复参数）
- Data：`UnifiedQueryResponse`（`entries`、`total`、`has_more`、`next_cursor`、`backend`、`sources_queried`、`warnings`、`took_ms`）

### 2.3 `GET /api/k8s/logs/unified/histogram`

- Query：`cluster`、`q`、`start`、`end`、`buckets`（10..120，默认 45）
- Data：`UnifiedHistogramResponse`（`step_ms`、`buckets`、`total`、`accuracy`）

### 2.4 `GET /api/k8s/logs/unified/facets`

- Query：`cluster`、`q`、`start`、`end`、`limit`（1..50，默认 10）
- Data：`UnifiedFacetsResponse`（`accuracy`、`sample_size`、`total`、`facets`、`outliers`）
- VictoriaLogs 的复合维度先按值合并各分区计数，再按 `limit` 截取全局 Top-N。来源或状态计数、分区分组查询出错时返回错误，避免将部分计数当作完整排名。

### 2.5 `GET /api/k8s/logs/unified/fields`

- Query：`cluster`、`field`（内置字段名或 `@<attr>`）、`search`（可选，大小写不敏感子串过滤，先过滤再按 `limit` 截断，上限 128 字符）、`q`、`start`、`end`、`limit`（1..200，默认 20）
- Data：`UnifiedFieldsResponse`（`fields`、`values`）

### 2.6 `GET /api/k8s/logs/unified/patterns`

- Query：`cluster`、`q`、`start`、`end`、`sample_limit`（默认 2000，上限 5000）、`max_patterns`（默认 50，上限 200）
- Data：`UnifiedPatternsResponse`（`total_sampled`、`truncated`、`patterns`）

### 2.7 `GET /api/k8s/logs/unified/analytics`

- Query：`cluster`、`q`、`start`、`end`、`chart_type`（`timeseries|toplist|table`）、`group_by`（同时支持逗号分隔 `group_by=service,status` 与重复参数 `group_by=service&group_by=status`，最多 6 维）、`metric`（`count|uniq`）、`metric_field`（`metric=uniq` 必填）、`step`、`limit`（默认 10，上限 50）
- Data：`UnifiedAnalyticsResponse`（`chart_type`、`metric`、`group_by`、`step_ms`、`series`、`rows`、`total`、`limited`、`limitation_reason`、`supported_dimensions`）

### 2.8 `GET /api/k8s/logs/export`

- Query：`cluster`、`q`（统一 DSL，含命名空间级 RBAC 过滤）、`start` / `end`（RFC3339/RFC3339Nano，默认最近 15m）、`format`（`txt|log|csv|jsonl`，默认 `txt`）、`order`（`asc|desc`，默认 `asc`）、`limit`（默认 `10000`，上限 `100000`）、`fields`（逗号分隔导出列，作用于 `csv`/`jsonl`）、`filename`（自动清洗路径分隔符并补全扩展名）、`service_port`
- 响应：`200` 原始文件流（覆盖 `middle.Cors()` 默认 `Content-Type`，绕过 Gzip 实时分块刷新，含 `Content-Disposition: attachment` RFC 5987 文件名、`Cache-Control: no-store`、`X-Content-Type-Options: nosniff`；`csv` 附带 UTF-8 BOM 并对 `= + - @ \t \r` 开头单元格执行公式注入转义）。参数/DSL/时间窗/后端可用性校验均在写出 `200` 头前执行（失败返回 `400`/`401`/`403`/`500` JSON 信封）。

---

## 3. AI 辅助与团队共享视图

### 3.1 `POST /api/k8s/logs/nlq`

- Body：`{ "cluster": "", "prompt": "...", "current_query": "", "current_range": "", "current_view": "" }`
- Data：`LogNLQResponse`（`query`、`explanation`、`action`［`query|export|summarize|live_tail`］、`time_range`、`view_mode`、`analytics`、`export`［`{ format, order, limit, filename_hint }`］、`warnings`、`model`）
- 常见状态：`400`（空描述/超长/参数格式错误）、`403`（只读令牌无权访问）、`500`（服务未初始化或大模型调用失败）、`503`（未配置可用的大模型供应商凭据）

### 3.2 `POST /api/k8s/logs/summarize`

- Body：`{ "cluster": "", "q": "...", "start": "...", "end": "...", "max_samples": 80 }`
- Data：`LogSummarizeResponse`（`summary`、`suggestions`、`analyzed_count`、`top_patterns`、`deep_dive_prompt`、`model`）
- 常见状态：`400`（非法 DSL/时间/参数格式错误）、`403`（只读令牌无权访问）、`500`（服务未初始化、日志查询或大模型调用失败）、`503`（未配置可用的大模型供应商凭据）

### 3.3 `/api/k8s/logs/views` 与 `/api/k8s/logs/views/:id`

- `GET /api/k8s/logs/views` → `data: { "views": LogSavedView[], "persistence_warning": string }`
- `POST /api/k8s/logs/views`（Body：`LogSavedView`）→ `data: { "view": LogSavedView, "persistence_warning": string }`
- `PUT /api/k8s/logs/views/:id`（Body：`LogSavedView`）→ `data: { "view": LogSavedView, "persistence_warning": string }`
- `DELETE /api/k8s/logs/views/:id` → `data: { "id": string, "persistence_warning": string }`
- 降级响应：当 `persistence_warning != ""` 时，接口仍返回 HTTP `200`，且顶层 `msg` 同步设为该警告文本（而非 `"success"`）。
- 错误映射：`400` 参数校验失败（含单视图校验与 512 KiB 总大小上限）、`403` 只读令牌拒绝写操作或修改/删除/冲突内置视图 ID、`404` 视图不存在、`500` 集群 `ConfigMap/kubea-runtime-state` 写入失败（不污染内存与本地缓存）。

---

## 4. WebSocket Live Tail（`GET /ws/logs/tail`）

- Query：`cluster`、`q`（统一 DSL）、`tail_lines`（非负整数，默认 100，上限 500）、`token`
- 服务端推送 JSON 文本帧（`LogTailFrame`）：
  - `{"type":"status","mode":"k8s_pod|vlog_tail|loki_tail|poll_fallback","message":"...","ts":"..."}`
  - `{"type":"entries","entries":[...],"ts":"..."}`
  - `{"type":"heartbeat","ts":"..."}`
  - `{"type":"error","message":"...","ts":"..."}`
- 正常完成发送 WebSocket `CloseNormalClosure (1000)`；客户端断开自动取消后端流上下文。
