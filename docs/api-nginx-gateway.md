# Nginx 网关与 TLS 证书管理接口契约

提供基于 `nginx-proxy` Helm Release 与 `cert-manager.io/v1` 的多集群 Nginx 网关配置编排、受控 `extraConfig` 托管块（HTTP→HTTPS 强制跳转、HSTS 与漂移检测）、Pod 沙箱 `nginx -t` 预检、版本历史与回滚、零中断 DaemonSet 重载及 TLS 证书全生命周期接口。

相关实现：

| 层 | 文件 |
|---|---|
| 路由与权限 | `controller/router.go`、`middle/rbac_routes.go` → `/api/k8s/nginx-gateway/*` |
| Controller | `controller/nginx_gateway.go` |
| 核心编排与预检 | `service/nginx_gateway_{types,codec,codec_params,validate,service,baseline}.go` |
| TLS 证书与 Watcher | `service/nginx_gateway_certs{_types,_x509,}.go`、`service/nginx_gateway_watcher.go`、`service/ha_leader.go` |
| 平台审计 | `service/platform_audit.go` |

---

## 1. 端点清单、RBAC 与审计边界

所有接口均受 `middle.TokenAuth()` 与 `middle.RoutePolicies()` 保护；标准成功响应信封为 `{"msg": "...", "data": <payload>}`，错误响应为 `{"msg": "...", "data": null}`，且所有列表字段均返回非 `null` 数组 `[]`。

| Method | Path | 作用域 & 权限（`RoutePolicy`） | 只读账号 | 平台审计 |
|---|---|---|---|---|
| `GET` | `/api/k8s/nginx-gateway/instances` | `namespace`: `helm.read`（`AllowAnyNS: true`） | 放行 | 不审计 |
| `GET` | `/api/k8s/nginx-gateway/detail` | `namespace`: `helm.read`（`AllowAnyNS: false`） | 放行 | 不审计 |
| `POST` | `/api/k8s/nginx-gateway/preview` | `namespace`: `helm.write`（`AllowAnyNS: false`） | `403` | `NginxGateway` |
| `POST` | `/api/k8s/nginx-gateway/apply` | `namespace`: `helm.write`（`AllowAnyNS: false`） | `403` | `NginxGateway` |
| `GET` | `/api/k8s/nginx-gateway/history` | `namespace`: `helm.read`（`AllowAnyNS: false`） | 放行 | 不审计 |
| `POST` | `/api/k8s/nginx-gateway/rollback` | `namespace`: `helm.write`（`AllowAnyNS: false`） | `403` | `NginxGateway` |
| `POST` | `/api/k8s/nginx-gateway/reload` | `namespace`: `helm.write` 或 `workload.write`（`AltNamespacePerms`） | `403` | `NginxGateway` |
| `PUT` | `/api/k8s/nginx-gateway/auto-reload` | `namespace`: `helm.write` 或 `workload.write`（`AltNamespacePerms`） | `403` | `NginxGateway` |
| `GET` | `/api/k8s/nginx-gateway/certificates` | `namespace`: `helm.read`（`AllowAnyNS: true`） | 放行 | 不审计 |
| `GET` | `/api/k8s/nginx-gateway/cert-issuers` | `namespace`: `helm.read`（`AllowAnyNS: false`） | 放行 | 不审计 |
| `POST` | `/api/k8s/nginx-gateway/certificates` | `namespace`: `secret.write`（当 `reload_after=true` 时另须 `helm.write` 或 `workload.write`） | `403` | `NginxCertificate` |
| `POST` | `/api/k8s/nginx-gateway/certificates/renew` | `namespace`: `secret.write`（`AllowAnyNS: false`） | `403` | `NginxCertificate` |
| `DELETE` | `/api/k8s/nginx-gateway/certificates` | `namespace`: `secret.write`（`AllowAnyNS: false`） | `403` | `NginxCertificate` |

> **安全边界**：所有响应结构体与审计记录**严禁**包含 `tls.key` 私钥内容；Pod `/tmp` 沙箱 `nginx -t` 预先拦截高危 `load_module` / Lua / JS / Perl / 非白名单 `include` / 文件路径指令，仅写入内存生成的临时 1 天自签 ECDSA 哑证书并在执行结束后立即清理；非超级管理员在渲染清单中仅当持有目标命名空间 `service.write` 或 `helm.write` 时才允许跨命名空间 Headless `Service`（`clusterIP: None`）。

---

## 2. 网关实例与配置编排接口

### 2.1 `GET /api/k8s/nginx-gateway/instances`
- **Query**：`cluster`（可选，默认当前默认集群）
- **Data**：`NginxGatewayInstanceSummary[]`（含 `cluster`、`namespace`、`release_name`、`chart`、`chart_version`、`app_version`、`revision`、`status`、`updated`、`daemonset_name`、`desired_pods`、`ready_pods`、`available_pods`、`auto_reload_enabled`、`service_type`、`health_port`、`site_count`、`upstream_count`、`tls_sync_status`、`image`、`warnings`）

### 2.2 `GET /api/k8s/nginx-gateway/detail`
- **Query**：`cluster`、`namespace`（必填）、`release_name`（必填，兼容 `name`）
- **Data**：`NginxGatewayDetail`（`summary`、`config`、`values_yaml`、`default_values_yaml`、`rendered_nginx_conf`、`rendered_default_conf`、`rendered_manifest`、`tls_sync_status`、`drift_warnings`、`can_write`、`chart_default_locations`、`chart_default_locations_error`、`chart_default_locations_warnings`）
- **`chart_default_locations`**（只读，独立于 `config`）：
  - 顶层按站点名映射到数组，数组项为 `{ "rule": NginxLocationRule, "raw": string }`：`rule` 为结构化规则供表格展示、接管与新建表单使用，`raw` 为该 Location 的 Chart 原始配置块原文供展开查看。
  - 基线来自当前 Release Chart + 当前 effective values 的纯内存渲染（复用 client-side Helm Dry-Run 能力，不写集群、不读取额外 Secret）：强制 `defaultLocations=true`、清空各站点 `extraConfig`，server→站点映射优先使用仅存在于内存基线的唯一临时 `server_name`；Chart 不输出该指令时，按相邻 server 间的 `# 站点 <name>` 注释回退到已知站点，health server 无站点标识时静默跳过。因此即使站点已接管、编辑或删除现有规则，基线仍返回稳定的 Chart 默认模板。
  - 解析保持 Chart 原始顺序并按 `modifier + path` 去重；WebSocket 三件套（`proxy_http_version 1.1` / `Upgrade` / `Connection`）只映射为 `websocket=true`，不重复进入 `proxy_set_headers` 或 `extra_directives`；CORS `add_header`、`proxy_max_temp_file_size`、`otel_trace` 等未建模合法指令按原文保留在 `extra_directives`；无法可靠归属到站点的块宁可省略并记入 `chart_default_locations_warnings`，不错挂到其他站点（fail-closed）。基线对独立 health server 的排除与多站点映射属预期行为，不产生警告。
  - 该字段不参与草稿脏比较、结构化请求编码或 values 写入，仅随 detail 响应下发。
- **`chart_default_locations_warnings`**（可选）：基线渲染/解析期间的非致命警告数组（如被省略的无法归属块）。与 `drift_warnings` 明确隔离：基线的预期排除（health server、临时 `server_name` 映射等）不构成漂移，实际生效配置与受管块的漂移仍只走 `drift_warnings`；前端仅在 Chart 默认模板上下文中展示基线警告，不得混入漂移提示。
- **`chart_default_locations_error`**（可选）：基线渲染或解析失败时的错误信息。此时 detail 其余字段仍正常返回，前端必须明确提示并禁用「接管为可编辑规则」，禁止回退到旧的简化硬编码模板造成静默丢配置。
- **无损接管语义**：「接管为可编辑规则」仅将 `chart_default_locations` 中不存在的规则按 `modifier + path` 去重后追加到现有自定义规则之后，并关闭 `default_locations`；已有同键规则优先、绝不覆盖，既有规则顺序与 `custom_extra_config` 保持不变。
- **新建 Location 默认值**：新建表单以当前站点 Chart `/` 规则作为代理高级配置模板（预填包体、连接/发送/读取超时、WebSocket、buffering、转发 Header 与附加指令），匹配规则沿用 `path=/api/`、`modifier=^~`，转发目标沿用现有 Upstream/自定义 URL 选择逻辑；模板不可用时保留基础新建能力并显示警告，但不伪造 Chart 默认值。

### 2.3 `POST /api/k8s/nginx-gateway/preview`
- **Body（`NginxGatewayPreviewRequest`）**：
  - `cluster`、`namespace`、`release_name`
  - `mode`：`"structured"` | `"raw_values"`
  - `config`（`mode="structured"` 时传入 `NginxGatewayConfigSpec`）或 `values_yaml`（`mode="raw_values"` 时传入）
  - `expected_revision`（可选乐观锁）、`skip_sandbox_test`（可选）
- **Data**：`NginxGatewayPreviewResponse`（`values_diff`、`nginx_conf_diff`、`default_conf_diff`、`manifest_diff`、`effective_values_yaml`、`rendered_nginx_conf`、`rendered_default_conf`、`preflight_checks`、`drift_warnings`、`sandbox_nginx_test`、`can_apply`）

### 2.4 `POST /api/k8s/nginx-gateway/apply`
- **Body（`NginxGatewayApplyRequest`）**：在 Preview 字段基础上增加 `reload_daemonset`（bool）
- **并发与约束**：持 `RedisKeyMarketReleaseLock` 执行；传入 `expected_revision > 0` 且与现网不一致时返回 `409 Conflict`；存在阻断性预检失败或越权清单时分别返回 `400` / `403`。
- **Data**：`NginxGatewayApplyResponse`（`revision`、`status`、`reloaded`、`warnings`）

### 2.5 `GET /api/k8s/nginx-gateway/history` & `POST /api/k8s/nginx-gateway/rollback`
- `history` Query：`cluster`、`namespace`、`release_name` → `data`: `HelmReleaseSummary[]`
- `rollback` Body：`{ cluster, namespace, release_name, revision, expected_revision }` → `data`: `NginxGatewayApplyResponse`

### 2.6 `POST /api/k8s/nginx-gateway/reload` & `PUT /api/k8s/nginx-gateway/auto-reload`
- `reload` Body：`{ cluster, namespace, release_name }` → 写入 `kubectl.kubernetes.io/restartedAt`、`kubea.io/tls-fingerprint` 与 `kubea.io/tls-observed-fingerprint` 触发 DaemonSet 零中断滚动更新，返回 `NginxGatewayReloadResponse`（`restarted_at`、`tls_fingerprint`、`daemonset_name`）。
- `auto-reload` Body：`{ cluster, namespace, release_name, enabled }` → 设置 DaemonSet 注解 `kubea.io/tls-auto-reload`（`"true"` / `"false"`），返回 `{"enabled": <bool>}`。

---

## 3. TLS 证书与 `cert-manager` 管理接口

### 3.1 `GET /api/k8s/nginx-gateway/certificates`
- **Query**：`cluster`、`namespace`、`scope`（`"namespace"` 默认 | `"all"` 按主体 `helm.read` / `secret.read` 过滤全集群可访问命名空间）
- **Data**：`NginxCertListResp`（`items: NginxCertSummary[]`、`cert_manager_installed`、`scope`、`total`）。合并 `kubernetes.io/tls` Secret 与 `cert-manager.io/v1` `Certificate` CR，附带 X.509 公钥元数据（`subject_cn`、`dns_names`、`ip_sans`、`sha256_fingerprint`、`days_remaining`、`status`）、`bound_sites` 与 `reload_pending`。

### 3.2 `GET /api/k8s/nginx-gateway/cert-issuers`
- **Query**：`cluster`、`namespace`（必填）
- **Data**：`NginxCertIssuersResp`（`cert_manager_installed`、`items: NginxCertIssuerOption[]`）；`cert-manager` CRD 未安装时优雅降级返回 `cert_manager_installed: false` 与空列表。

### 3.3 `POST /api/k8s/nginx-gateway/certificates`
- **Body（`NginxCertUpsertRequest`）**：`cluster`、`namespace`、`secret_name`、`mode`（`"upload"` | `"self_signed"` | `"cert_manager"`），按模式传入 `cert_pem`/`key_pem`、`common_name`/`dns_names`/`ip_sans`/`validity_days` 或 `cert_manager_name`（兼容 `cert_name`）/`issuer_name`/`issuer_kind`/`duration`/`renew_before`，以及可选 `reload_after`（需同时持有 `helm.write` 或 `workload.write`）。
- **Data**：`NginxCertUpsertResponse`（`secret_name`、`namespace`、`mode`、`cert_manager_name`、`reloaded_releases`、`reload_errors`、`cert`）。

### 3.4 `POST /api/k8s/nginx-gateway/certificates/renew` & `DELETE /api/k8s/nginx-gateway/certificates`
- `renew` Body：`{ cluster, namespace, name }`（兼容 `cert_name`）→ 触发 `cert-manager` `Certificate` `/status` `Issuing=True` 手动续签，返回 `{"name": ..., "namespace": ..., "renewed": true}`。
- `DELETE` Query 或 Body：`{ cluster, namespace, secret_name, delete_cr }` → 若目标 `secret_name` 仍被同命名空间任一 `nginx-proxy` 站点引用则返回 `409 Conflict`；仅允许删除 `kubernetes.io/tls` 类型 Secret，`delete_cr=true` 时先删除关联 `Certificate` CR，返回 `{"secret_name": ..., "namespace": ..., "deleted": true}`。

---

## 4. HTTP 状态码映射

| 状态码 | 触发场景 |
|---|---|
| `200` | 操作成功，响应为 `{"msg": "...", "data": ...}` |
| `400` | 必填参数缺失、指令注入校验失败、PEM 密钥不匹配、非 TLS/不可变 Secret 或 `nginx -t` / 预检阻断（`ErrBadRequest`） |
| `403` | 只读账号写操作、缺少 `helm`/`workload`/`secret` 权限、操作受保护对象或跨命名空间资源越权（`ErrMarketForbidden`） |
| `404` | 目标 `nginx-proxy` Release、DaemonSet（含 `/reload` 与 `/auto-reload`）、Secret 或 `Certificate` 不存在（`ErrMarketNotFound` / `ErrHelmReleaseNotFound` / `ErrWorkloadNotFound`） |
| `409` | `expected_revision` 乐观锁冲突、Release 并发锁碰撞、资源版本冲突或删除仍绑定站点的 TLS 证书（`ErrMarketConflict`） |
