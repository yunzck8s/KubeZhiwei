# KubeZhiwei IAM、会话票据、探针与安全审计接口文档

面向 KubeZhiwei 控制台前端、自动化运维脚本与运维平台探针。涵盖统一认证与自服务（`/api/login`、`/api/auth/*`）、多租户用户/角色/绑定管理（`/api/iam/*`）、K8s 存活/就绪探针（`/healthz`、`/readyz`）及平台、AI 与主机审计查询（`/api/audit/platform`、`/api/agent/audit`、`/api/k8s/hosts/audit`）。

- 认证与全局对接概览参见 [`api-auth-integration.md`](api-auth-integration.md)
- 路由注册与策略定义：`controller/router.go`、`middle/token_auth.go`、`middle/rbac_routes.go`
- 领域与控制器实现：`controller/{login,auth,iam,platform_audit,agent_chat}.go`、`service/{login,auth_session,iam_service,rbac_service}.go`、`store/{iam_catalog,iam_repo,audit_repo}.go`

---

## 1. 认证方式与公共边界

1. **常规 HTTP 请求**：请求头携带 `Authorization: Bearer <token>`（支持 `POST /api/login` 签发的 32 字节 Opaque Session Token、`kubea_pat_` 前缀个人访问令牌 PAT，或应急 `KUBEA_BREAKGLASS_TOKEN`）。**HA 模式下第三方系统与运维脚本一律推荐专用服务账号签发的 PAT**（旧静态 `KUBEA_ADMIN_TOKEN` 仅在 `HARuntime == nil` 时有效，HA 模式下会返回 `401`）。
2. **WebSocket / EventSource / 浏览器受限直链**：先调用 `POST /api/auth/ticket` 换取 **30 秒一次性路径与来源凭证双绑定 `?ticket=`**（Redis `GETDEL` 原子消费，校验请求路径完全匹配且签发时的 `SessionID` 未注销/未过期/`TokenVersion` 未变更、或签发时的 `APITokenID` 未吊销/未过期，同时实时校验账号处于 `active` 且未处于 `MustChangePassword` 状态）。`?token=` 查询参数在启用 HA IAM 运行时仅接受 `KUBEA_BREAKGLASS_TOKEN`；仅当未启用数据库（`HARuntime == nil`）时兼容静态 `AdminToken` / `ReadonlyToken()`。
3. **首登 / 重置密码强制改密门禁（`MustChangePassword`）**：当已认证主体 `MustChangePassword == true`（且非 `Breakglass`）时，`middle.TokenAuth` 仅放行 `AuthSource == "session"` 的 3 条自服务接口（`GET /api/auth/me`、`PUT /api/auth/password`、`POST /api/auth/logout`）；其余一切接口（含 `POST /api/auth/tokens`、`POST /api/auth/ticket`、`/ws*` 与 PAT 认证请求）统一返回 HTTP **`403`**（`{"code": "MUST_CHANGE_PASSWORD", "msg": "首次登录或密码已重置，请先修改密码", "data": null}`）。
4. **公共免鉴权白名单（`middle.PublicAPIPaths`）**：`/api/login`、`/testapi`、`/healthz`、`/readyz`、`/api/agent/internal/audit`（内校验 `SIDECAR_TOKEN`/回环）、`/api/agent/internal/llm-router/:turnToken/*path`（内校验每轮随机 `turnToken` + `RouterAuthToken`）、`/api/agent/mcp`（内校验 `mcp_token`/回环及 `X-Kubea-MCP-Scope`）、`/api/v1/traces` 与 `/api/v1/profiles`（内校验 `collector_token`/`AdminToken`）。

---

## 2. 登录与当前用户自服务接口（`/api/login`、`/api/auth/*`）

> 除 `/api/login` 外，本节全部接口在 `middle.RoutePolicies()` 中归类为 `authenticated`（任意已登录主体可访问，无需额外 RBAC 权限码）。

### 2.1 `POST /api/login`

校验用户名与密码并签发 Opaque Session Token（启用 HA IAM 时执行 Valkey/Redis 滑动窗口 + PostgreSQL `locked_until` 双重防爆破锁定，默认连续失败 `5` 次锁定 `15` 分钟并返回 `429`）。

- **请求体**：
  ```json
  { "username": "admin", "password": "<password>" }
  ```
- **成功响应（`200`）**：
  ```json
  {
    "msg": "登录成功",
    "data": {
      "token": "<32-byte-opaque-token>",
      "expires_at": "2026-11-24T10:00:00Z",
      "role": "admin",
      "must_change_password": true,
      "user": {
        "id": "u-xxxxxxxx",
        "username": "admin",
        "display_name": "System Admin",
        "email": "",
        "status": "active",
        "is_super_admin": true,
        "must_change_password": true,
        "token_version": 1,
        "is_builtin": true,
        "roles": [],
        "bindings_count": 0
      }
    }
  }
  ```
- **错误码**：`400` 参数无效；`401` 用户名或密码错误；`403` 账号已禁用（`disabled`）；`429` 登录过于频繁或账号已锁定（含剩余锁定分钟数）。

### 2.2 自服务接口清单（`/api/auth/*`）

| 方法与路径 | 请求参数 / 请求体 | 响应 `data` 结构 | 说明 |
|---|---|---|---|
| `GET /api/auth/me` | — | `AuthMeDTO` 含 `{ user, is_super_admin, platform_permissions, cluster_grants, roles, host_scopes?, breakglass }` | 返回合并后的平台权限、按集群/命名空间聚合的 `cluster_grants`、展开后的角色绑定与已配置的主机范围（见 §3.3） |
| `POST /api/auth/logout` | — | `{"ok": true}` | 吊销当前 Session（写 PostgreSQL `revoked_at` 并清除 Valkey/Redis 缓存与写入 `revoked:<sid>`） |
| `PUT /api/auth/password` | `{"old_password": "...", "new_password": "..."}` | `{"ok": true}` | 校验旧密码并更新 bcrypt 摘要（默认 `>= 8` 位、`<= 72` 字节），清除 `must_change_password`、递增 `token_version` 并吊销**其他**活跃会话（保留当前会话）；Break-glass/legacy 凭证不可调用（`400`） |
| `POST /api/auth/ticket` | `{"path": "/ws/log"}` | `{"ticket": "...", "expires_in": 30}` | 校验 `path` 须以 `/api/` 或 `/ws` 开头且不含 `..`（自动剥离 `?` 后缀），签发绑定 `SessionID`/`APITokenID`/`TokenVersion` 的 30s 一次性 Valkey/Redis `GETDEL` 票据；`MustChangePassword` 期间返回 `403` |
| `GET /api/auth/sessions` | — | `{"items": SessionRecord[], "total": N}` | 列出当前用户的未过期且未吊销会话（含 `id`, `client_ip`, `user_agent`, `current`, `expires_at`, `last_seen_at`, `created_at`） |
| `DELETE /api/auth/sessions/:id` | Path `:id` | `{"deleted": true}` | 吊销当前用户指定会话 `:id` |
| `GET /api/auth/tokens` | — | `{"items": APITokenRecord[], "total": N}` | 列出当前用户 PAT 元信息（含 `id`, `name`, `token_prefix`, `expires_at`, `last_used_at`, `revoked_at`, `created_at`，绝不返回哈希或明文） |
| `POST /api/auth/tokens` | `{"name": "ci-bot", "expires_in_days": 30}` | `{"token": "kubea_pat_...", "item": APITokenRecord}` | `expires_in_days` 须在 `0~3650`（`0` 表示永不过期）；明文 `kubea_pat_` 令牌仅创建时返回一次；`MustChangePassword` 期间返回 `403` |
| `DELETE /api/auth/tokens/:id` | Path `:id` | `{"deleted": true}` | 幂等吊销当前用户的 PAT。Valkey 同步无法确认时返回 `503`，可用同一 `:id` 重试 |

---

## 3. IAM 多租户权限与用户管理接口（`/api/iam/*`）

> `GET` 类查询要求平台权限 **`iam.read`**；所有写操作要求平台权限 **`iam.write`**（`super-admin` 与 `breakglass` 自动放行）。未启用 PostgreSQL+Valkey 时返回 `503`。

### 3.1 权限字典、目标目录与角色管理

| 方法与路径 | 所需权限 | 请求参数 / 请求体 | 响应 `data` 与关键约束 |
|---|---|---|---|
| `GET /api/iam/permissions` | `iam.read` | — | 返回全站 **61** 项内置权限字典 `{"items": PermissionMeta[], "total": 61}`（`platform` 19 项含 `host.exec.readonly`、`host.exec.operate` 和 `agent.shell.exec`，`cluster` 16 项含 `agent.chat`，`namespace` 26 项） |
| `GET /api/iam/clusters` | `iam.read` | — | 返回未按当前主体裁剪的全量集群名称目录 `{"items": string[], "total": N}`（供 IAM 授权抽屉选择目标集群；`/api/k8s/clusters` 保持按主体权限严格裁剪） |
| `GET /api/iam/namespaces` | `iam.read` | Query: `cluster` | 返回指定集群未裁剪的全量命名空间名称目录 `{"items": string[], "total": N}`（缺省 `cluster` 且无默认集群时返回 `400`；`/api/k8s/namespaces` 保持按主体权限严格裁剪） |
| `GET /api/iam/roles` | `iam.read` | — | 返回 8 个内置系统角色与全部自定义角色 `{"items": RoleDTO[], "total": N}`，同时输出 `builtin` 与 `is_builtin` |
| `POST /api/iam/roles` | `iam.write` | `{"code","name","scope_level","description","permissions":[]}` | `code` 匹配 `^[a-z][a-z0-9_-]{1,63}$`，`scope_level` 为 `platform`/`cluster`/`namespace`。默认只允许对应层级权限，`cluster` 角色可另含命名空间权限，`agent.chat` 支持三个层级 |
| `PUT /api/iam/roles/:id` | `iam.write` | `{"name","scope_level","description","permissions":[]}` | 禁止修改 `builtin=true` 系统内置角色（返回 `403`）；自定义角色 `scope_level` 不可变，传入与原角色不同的 `scope_level` 返回 `400`；修改成功后递增 Redis `kubea:auth:rbac:epoch` 并广播失效 |
| `DELETE /api/iam/roles/:id` | `iam.write` | Path `:id` | 禁止删除 `builtin=true` 系统内置角色（返回 `403`）；删除后递增 `rbac:epoch` 立即生效 |

8 个系统内置角色：`super-admin`、`platform-admin`、`platform-viewer`、`audit-viewer`、`cluster-admin`、`cluster-viewer`、`namespace-operator`、`namespace-viewer`。

### 3.2 用户生命周期、超级管理员隔离与授权绑定

> **超级管理员五重隔离守卫（`service/iam_service_guards.go`）**：仅超级管理员（`is_super_admin=true`、`role-super-admin` 绑定或 `breakglass`）可执行以下操作，普通 `iam.write` 主体触犯任一项即返回 **`403 Forbidden`**：
> 1. `POST /api/iam/users` 创建 `is_super_admin: true` 账号；
> 2. `PUT /api/iam/users/:id` 编辑有效超管账号（含 `is_super_admin=true` 或持有 `role-super-admin` 绑定）或将普通用户提升为 `is_super_admin: true`；
> 3. `POST /api/iam/users/:id/{status,reset-password,kick}` 对有效超管账号执行启停、重置密码或强制下线；
> 4. `DELETE /api/iam/users/:id` 删除有效超管账号；
> 5. `PUT /api/iam/users/:id/bindings` 修改有效超管账号绑定或为任意用户授予 `role-super-admin`（`code="super-admin"`）角色。
> 同时系统校验有效活跃超管数量（含 `is_super_admin` 与 `role-super-admin` 绑定），禁止禁用、删除或摘除最后一位活跃超管的 `role-super-admin` 绑定。

| 方法与路径 | 所需权限 | 请求参数 / 请求体 | 响应 `data` 与关键约束 |
|---|---|---|---|
| `GET /api/iam/users` | `iam.read` | Query: `keyword`, `status` (`active`\|`disabled`\|`locked`), `page`, `page_size` | 返回 `{"items": UserDTO[], "total": N}`（含 `is_builtin`、`roles` 展开列表与 `bindings_count`） |
| `POST /api/iam/users` | `iam.write` | `{"username","display_name","email","password","must_change_password?","status?","is_super_admin?"}` | `username` 匹配 `^[a-zA-Z0-9._-]{2,64}$`；`status` 仅支持 `active`（默认）或 `disabled`；`must_change_password` 默认 `true`（**自动化服务账号须显式传 `false`**，否则 PAT 返回 `403 MUST_CHANGE_PASSWORD`）；非超管传 `is_super_admin: true` 返回 `403` |
| `PUT /api/iam/users/:id` | `iam.write` | 指针局部更新：`{"display_name?","email?","status?","is_super_admin?","must_change_password?"}` | 非超管操作有效超管或提权返回 `403`；禁止取消内置初始管理员超管身份（`403`）、禁止取消自身超管或禁用最后一位活跃超管（`400`）；置为 `disabled` 时立即踢出全部会话 |
| `DELETE /api/iam/users/:id` | `iam.write` | Path `:id` | 非超管删除有效超管返回 `403`；禁止删除当前登录账号、内置初始管理员或最后一位活跃超管；删除前先吊销全部会话并清理缓存 |
| `POST /api/iam/users/:id/status` | `iam.write` | `{"status": "active" \| "disabled"}` | 非超管启停有效超管返回 `403`；改为 `active` 时同步清零锁定计数；改为 `disabled` 时立即吊销全部会话与递增 `token_version` |
| `POST /api/iam/users/:id/reset-password` | `iam.write` | `{"password": "...", "must_change_password": true}` | 非超管重置有效超管密码返回 `403`；重置 bcrypt 哈希、递增 `token_version` 并强制下线目标用户全部活跃会话，返回 `{"ok": true}` |
| `POST /api/iam/users/:id/kick` | `iam.write` | Path `:id` | 非超管踢出有效超管返回 `403`；强制吊销目标用户全部活跃会话并递增 `token_version`，返回 `{"kicked": N}` |
| `GET /api/iam/users/:id/bindings` | `iam.read` | Path `:id` | 返回 `{"items": RoleBindingDTO[], "total": N}`（多命名空间绑定按单 `namespace` 展开返回） |
| `PUT /api/iam/users/:id/bindings` | `iam.write` | `{"bindings": [{ "role_id"\|"role_code", "scope_type?", "cluster?", "namespace?", "namespaces?", "all_namespaces?", "host_scope?" }]}` | 全量替换并返回与 GET 相同的绑定列表，递增 `token_version`、刷新 `kubea:auth:rbac_ver:{<uid>}` 并广播 RBAC 失效。`scope_type` 默认为所选角色的 `scope_level`，显式传入时必须一致。非超管操作有效超管或授予 `role-super-admin` 返回 `403`，禁止摘除最后一位活跃超管的 `role-super-admin` 绑定 |

### 3.3 主机授权范围

只有 `platform` 绑定支持非空 `host_scope`，其他作用域传入非空值返回 `400`。GET 和 PUT 的 `data.items[]` 以及 `GET /api/auth/me` 的 `data.roles[]` 可带 `host_scope`。后者还在 `data.host_scopes[]` 汇总已配置的范围，无范围时省略。每条绑定单独判定权限和主机范围，不能将一个角色的权限套用到另一个角色的范围。

| `host_scope` 可选字段 | 取值与匹配规则 |
|---|---|
| `all_hosts` | 布尔值，设为 `true` 时无需匹配下列列表 |
| `host_ids`、`groups`、`tags`、`clusters` | 字符串数组，任一列表命中即可。主机 ID 精确匹配，组、标签和集群名忽略大小写。每个列表最多 500 项，去除首尾空白后每项最多 128 字节，忽略空值并去重。单项为 `*` 或超限返回 `400` |
| `allow_control_plane` | 布尔值，默认排除控制面节点，即使 `all_hosts=true` 也需显式开启才能包含这些节点 |

仅有 `host.exec.readonly` 或 `host.exec.operate` 且未配置范围的绑定不授予主机执行权限。兼容已有 `host.ssh.exec` 绑定，未限定范围时可访问全部主机。只有超级管理员可以分配或变更含 `agent.shell.exec` 的角色。

---

## 4. 存活与就绪探针（`/healthz`、`/readyz`）

> 两个探针端点均为免鉴权 `GET`（注册于 `controller/router.go`），直接返回 JSON 状态对象（不使用 `{"msg","data"}` 信封）。

- **`GET /healthz`**（Liveness）：恒返回 `200 {"status": "ok"}`。
- **`GET /readyz`**（Readiness）：以 2 秒超时并发/顺序探测：
  1. K8s 默认集群客户端连通性（`service.K8s.GetClient("")`）
  2. 当 `HARuntime != nil` 且启用 PostgreSQL/Valkey 时，校验 `rt.Postgres.Ping` 与 `rt.Redis.HealthCheck`
  - **就绪响应（`200`）**：`{"status": "ready", "checks": {"kubernetes": "ok", "postgres": "ok", "redis": "ok"}}`
  - **未就绪响应（`503`）**：`{"status": "not_ready", "checks": {...}, "errors": {...}}`

---

## 5. 平台、AI 工具与主机审计

三个 GET 接口都支持以下可选查询参数。可同时指定多个条件，跨接口追踪同一次工具调用时使用相同的 `session_id`、`turn_id` 或 `tool_use_id`。

| 参数 | 含义 |
|---|---|
| `source` | 按 `system`、`ai`、`human` 三类互斥来源筛选，未知值忽略。系统身份优先，剩余记录中通过 AI 发起的操作、历史 `ai-agent` 和主机 `ai_*` 动作计入 AI |
| `actor`、`actor_type` | 操作人和身份类型，例如 `human`、`human_via_ai`、`system`、`service` |
| `via_agent` | 按是否经由 AI 筛选，支持 `true`、`false`、`1`、`0`，其他值忽略 |
| `session_id`、`turn_id`、`tool_use_id` | 会话、回合、工具调用 ID |
| `keyword`、`page`、`page_size` | 关键词、页码（默认 1）、每页条数（默认 50，范围 1 至 200） |

- **`GET /api/audit/platform`**（权限：`platform.audit.read`）：
  - 另支持 `method`、`kind`、`cluster`、`tool_name`。`actor` 和 `cluster` 精确匹配，JSONL 回落时忽略大小写。
  - 说明：`POST /api/auth/ticket` 属于高频无状态凭证派生，故意不写入平台变更审计；其余人工写操作与敏感读取（`/ws`、`/ws/ssh`、`/api/k8s/secret/value`、`/api/k8s/dump/{download,url}`、SFTP 读写下载、AI 工作区文件操作与定时巡检报告查看）统一记录 `user_id`、`actor`、`cluster`、`kind`、`namespace`、`name`、`status`、`duration_ms`。
  - 响应：`{"msg": "ok", "data": {"total": N, "items": PlatformAuditEntry[]}}`
- **`GET /api/agent/audit`**（权限：`platform.audit.read` 或 `agent.settings.manage`）：
  - 另支持 `cluster`、`tool_name`、`decision`（`confirm` 全部确认决策，`exec` 全部执行记录，或具体决策 `allow`、`allow_always`、`deny`、`timeout`）。`actor` 在 PostgreSQL 中匹配操作人，JSONL 回落时匹配 `actor` 或 `user_id`。
  - 响应：`{"msg": "获取审计记录成功", "data": {"total": N, "items": AgentAuditEntry[]}}`
- **`GET /api/k8s/hosts/audit`** 要求 `platform.audit.read`。
  - 另支持 `host_id`、`risk_level`、`risk_tier`。记录可含风险分级 `risk_tier` 与审批方式 `approval_mode`。
  - 响应的 `data` 含 `{total, items: HostAuditEntry[], page, page_size}`。
