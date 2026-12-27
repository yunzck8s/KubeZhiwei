# 知微台引擎接口

## 证据范围与采集时间

知微台回答当前状态时须在本轮重新取数。巡检快照的 `generated_at` 是汇总时间，`window` 是查询范围。事件发生时间、指标采样时间、历史报告生成时间各自独立。旧对话中的工具结果保留原值。

`GET /api/k8s/node/metrics` 接受可选查询参数 `cluster`，需要 `cluster.node.read`。成功响应的 `data[]`、节点指标工具和快照的 `cluster.node_metrics_top[]` 使用可选的 `timestamp` 返回 metrics-server 原始采样时间。缓存命中保留采样时间，旧缓存或无时间戳的数据源省略该字段。

巡检中被采样的列表保留原字段，另附同级 `<字段名>_coverage`。独立工具的覆盖范围可直接位于结果对象中。`total` 和 `omitted` 仅在已知授权范围内的全量时提供数字，否则为 null。`shown` 是实际返回数量，`selection` 表示筛选或排序方式，`is_complete` 仅对指定范围生效。保留期内的 Warning 不代表窗口内所有曾发生的事件。PromQL Top K 仅展示排名结果。

`workloads.pods.high_restart` 对可见、运行中且已就绪、累计重启至少 3 次的 Pod 分组。按每个 Pod 最近可核实的上次终止时间计一次，`recent`、`older`、`unknown` 相加等于 `total`。没有有效时间的 Pod 归入未知，部分容器缺少记录的已知 Pod 数记为 `partial_timestamp_pods`，已计入日期分布。北京时间日期分布仅计已知时间，过大时整体省略并标记 `date_distribution_omitted`。窗口内重启增量须单独查指标。

## 修改供应商协议

`PUT /api/agent/providers?id=<供应商 ID>` 要求 `agent.chat` 或 `agent.settings.manage`，并校验供应商归属或管理员权限。请求示例为 `{"api_protocol":"openai-completions","auth_style":"auth_token"}`。省略或留空 `api_protocol` 会保留原协议，留空 `api_key` 会保留原凭据。成功后 `data` 返回脱敏的供应商信息。

主模型与启用的子模型各自使用供应商的 `api_protocol`。Pi Agent 统一编排 `anthropic-messages`、`openai-completions`、`openai-responses` 和 `google-generative-ai`。切换模型或协议不会改变会话引擎。紧急禁用 Pi 后仍可查看历史，继续对话返回 `pi_disabled`。

新对话绑定 `pi:` 前缀的标识。旧 Claude UUID 会话支持只读回放，原位续聊和 `!` 命令均返回 `legacy_session_readonly`。需要继续时请新建对话，有派生权限时也可 Fork。旧客户端提交 `harness_engine: "claude"` 会收到 HTTP 409 和 `harness_engine_locked`。

## 插话和追问

`POST /api/agent/chat/steer` 要求 `agent.chat` 和对应会话的对话权限。请求示例为 `{"session_id":"s1","turn_id":"t1","target_task_id":"task-sub-1","message":"只列出异常实例","mode":"steer"}`。`turn_id` 必须匹配活动回合。`target_task_id` 可选，格式为 `^[a-zA-Z0-9._:-]{1,128}$`，用于定向投递至运行中的子代理任务；目标子代理已结束或不存在时返回 HTTP 409 和 `error: task_not_active`。消息去空白后不能为空，原文最多 32 KiB。`steer` 在下一次可插话时送入，`follow_up` 在当前任务结束后继续。成功返回 `data.session_id` 和 `data.mode`，表示已入队。

`POST /api/agent/chat` 与 `GET /api/agent/chat/attach` 的 SSE 事件 `queue_update` 用 `steering` 和 `follow_up` 数组给出两条队列的完整快照。Pi 实际消费消息时，快照另含 `consumed`（本次送入模型的用户文本）和 `turn_id`。即使文本相同，每次消费也各有一条事件。入队快照不含 `consumed`，旧版本回放也可能缺少此字段。

例如，消费追问后两条队列都为空时，事件的 `data` 为 `{"steering":[],"follow_up":[],"consumed":"只列出异常实例","turn_id":"t1"}`。追问与首问属于同一回合。已调用工具的回合正常结束后，只有最后一条有效助手答复展示「结论与建议」。停止或中断时保留过程。

Pi 尚在初始化、已经取消或正在写入本轮历史时拒绝入队。会话或活动回合不可用返回 404，引擎不支持返回 409 和 `error: harness_unsupported`，定向子代理非活跃返回 409 和 `error: task_not_active`。失败时应保留草稿。若触达轮次上限而暂停，已接受但尚未消费的消息会按插话在前、追问在后的顺序写入历史，供继续对话时读取。

## 插件治理与会话能力

### 内置插件目录与 CAS 更新

`GET /api/agent/plugins` 与 `PUT /api/agent/plugins/:id` 要求平台权限 `agent.settings.manage`。`GET` 返回 `data.plugins[]` 与 `data.sidecar_compat`（`min_version: "1.0.0"`、`protocol: "pi-extension-v1"`），配置字段经脱敏处理且禁止落库或回显任何含 `secret`、`token`、`password`、`api_key`、`authorization`、`cookie`、`header`、`credential` 或 `private_key` 的键名。

`PUT /api/agent/plugins/:id` 请求体包含必填 `enabled`（布尔）、可选 `config`（非密对象，上限 16 KiB）与 `expected_revision`（CAS 乐观锁，非负整数）。未知插件返回 HTTP 404；版本冲突返回 HTTP 409 和 `error: plugin_revision_conflict`；禁用锁定核心插件（如 `bash-ast-guard`）返回 HTTP 409 和 `error: plugin_locked`；参数或敏感键名校验失败返回 HTTP 400。`tool-search` 与 `SidecarSettings.EnableToolSearch` 共享单一事实源并双向同步，同步失败时执行补偿回滚。

13 个内置插件默认启用。未保存过开关的实例升级后采用新默认值，已显式关闭的插件保持关闭。`bash-ast-guard` 锁定启用。目录的 `default_enabled` 表示内置默认值，`enabled` 表示当前生效值。设置读取失败时，回合快照关闭可选工具，保留 AST 守卫并强制证据门禁。

- `output-compressor`、`context-manager`、`commands` 和 `tool-search` 管理上下文和工具检索。重置 Sidecar 工具搜索开关时恢复内置默认值。
- `expert-registry`、`evidence-verifier`、`grayzone-classifier` 提供专家编排、证据评审与灰区分类。强制提交门禁仍需单独设置 `mandatory`。
- `codemode`、`external-mcp`、`ext-compat` 和 `web-access` 沿用各自的执行范围。`telemetry-otel` 未配置导出端点时不外发。

### 会话能力与斜杠命令

`GET /api/agent/capabilities` 和 `GET /api/agent/sessions/:id/capabilities` 均要求 `agent.chat`，可传查询参数 `cluster` 指定目标集群。前者无需创建会话，返回 `session_id=default`。后者要求会话读取权限，未传或传空 `cluster` 时沿用会话的来源集群。`default`、`new`、`_default` 为虚拟会话 ID，无需读取已有会话。

两个接口的 `data` 结构相同，能力按请求时的权限和目标集群计算。

| 字段 | 含义 |
| :--- | :--- |
| `session_id`、`slash_commands[]` | 会话 ID 和命令列表，每条含 `name`、`usage`、`description`、`available` |
| `plugins[]` | 用户可见插件，每项含 `plugin_id`、`display_name`、`category`、`description`、`enabled`、`slash_commands` |
| `effective_role_summary`、`allowed_permission_modes[]` | 可选的角色摘要和可选模式列表，模式取值为 `plan`、`default`、`auto`、`bypassPermissions` |
| `allow_platform_shell`、`has_write_tools`、`allowed_mcp_tools[]` | 是否允许平台 Shell、是否有写工具，以及获准使用的 MCP 工具名称 |
| `authorized_namespaces[]`、`all_namespaces` | 授权命名空间列表及是否覆盖全部命名空间 |
| `host_exec_policy`、`host_exec_tier0_policy` | 主机执行权限（`none`、`readonly`、`operate`）与 Tier 0 审批方式（`auto_approve`、`session_once`、`always_ask`） |

执行斜杠命令要求 `agent.chat` 和会话变更权限。

`POST /api/agent/sessions/:id/commands` 请求体为 `{"command":"/tree","args":"","request_id":""}`，支持以下 11 条命令，返回 `data.session_id`、`data.command`、`data.request_id`、`data.handled_by`（`go` 或 `sidecar`）、`data.summary` 与 `data.data`：

| 命令 | 依赖插件 | 语义 |
| :--- | :--- | :--- |
| `/context` | `commands` + `context-manager` | 查看当前会话上下文窗口与各层记忆占用 |
| `/cost` | `commands` | 查看当前会话累计输入/输出 Token 与估算费用 |
| `/tools` | `commands` | 查看已授权 MCP 工具数量及 `ToolSearch` 状态 |
| `/compact` | `commands` + `context-manager` | 转发 Sidecar 手动触发上下文压缩 |
| `/agents` | `commands` + `expert-registry` | 查看已授权只读运维专家与 DAG 状态 |
| `/review` | `commands` + `evidence-verifier` | 对当前结论触发只读证据核验评审 |
| `/memory` | `commands` | Go 检查本人、会话归属和停用状态，返回 `personal_count`、`contested_count` 与 `source=bff`。共享或停用时不查个人库 |
| `/tree` | `commands` | 查看个人 Pi 会话的树状节点、分支头与版本 |
| `/checkpoint` | `commands` | 列出快照；`args` 为 `save` 或 `create` 时显式创建工作区快照 |
| `/rewind` | `commands` | 列出可预览/恢复的快照及确认恢复说明（外部操作不会回滚） |
| `/watch` | `commands` | 查看当前会话有界只读监测任务与活跃数量 |

命令未启用或不在允许清单内时返回 HTTP 400。

空闲会话中的 `/compact` 和 `/review` 通过会话绑定的模型执行，每次命令单独检查预算。命令路由的有效期最长 30 秒，结束时立即撤销并结算用量。HA 模式下通过独立的命令 ID 和 Valkey 反向索引核验，不占用聊天回合租约。核对 `/review` 是否使用真实模型时检查 `data.data.model_used`，`deterministic` 表示仅执行规则检查。`/memory` 只返回数量，个人内容通过本人管理接口查看。

手动 `/review` 只有一个模型可用时最多请求一次，配置了单独的子模型时先尝试子模型、失败后回退到主模型；输出上限统一由 `resolveUtilityMaxTokens` 计算（基础可见上限 `1,400` Token，推理/思考共享 `max_tokens` 的模型如 K3.2 Flash 自动增加 `2,048` 缓冲至 `3,448` Token，并受 `model.maxTokens` 封顶），默认超时 23 秒。确认评审已保存时，应使用返回的 `review_id` 在 `GET /api/agent/sessions/:id/reviews` 中核对记录。

上下文摘要输出上限同样由 `resolveUtilityMaxTokens` 计算（基础可见上限 `1,200` Token，推理/思考模型自动增加 `2,048` 缓冲至 `3,248` Token）。Go 转发 `/compact` 和 `/review` 的超时为 28 秒，模型路由仍在 30 秒内过期。空闲会话手动压缩的模型调用超时为 23 秒，超时后使用规则摘要并返回 `model_used=deterministic`。独立命令仍受总预算和取消信号限制。`/context` 按压缩后摘要与保留的最近消息估算窗口占用，`/cost` 仍累计全部历史用量。

## 日志导出与下载

交互式回合可用 `mcp__kubea__export_logs`。默认导出原文，传入 `redact: true` 可在生成文本、CSV 或 JSONL 前脱敏。服务端环境变量 `KUBEA_FORCE_LOG_EXPORT_REDACTION=true` 强制脱敏，各副本应保持一致。未设置时默认关闭，配置值无法解析时按开启处理。启用后，已有未脱敏快照需重新生成。脱敏沿用 `SanitizeAuditText` 规则。

导出默认 10,000 行，最多 100,000 行，单文件上限 32 MiB，服务端超时 3 分钟。工具仅返回下载描述和统计信息。Pod 原始日志读取上限为 128 MiB。升序超出该上限时仅输出完整记录，返回 `truncated=true` 和 `truncate_reason=source_limit`。降序对匹配记录取最新 N 条，超出原始读取上限时无法判定最新记录，会返回错误，需缩小 `since_seconds` 或 `tail_lines`。实时导出（`live_export`）下载时查询，提前未知的行数不表示零行。两种下载入口均可通过 `withAuthTicket` 申请绑定下载路径的 30 秒一次性票据。成功响应为附件流，不包裹 JSON。

- `download_mode=artifact` 使用 `GET /api/agent/sessions/{id}/log-exports/{refId}/download`。仅允许下载会话内的 `log_export` 快照，检查 `agent.chat`、会话归属与当前数据读取权限。统一日志按原查询范围核验 `log.read` 和中间件观测权限，Pod 日志核验 `pod.log.read`。快照默认保存 7 天，单会话配额 200 MiB。
- HA 未配置对象存储时，统一日志返回 `download_mode=live_export`。将 `live_export_params` 原样传给 `GET /api/k8s/logs/export`。其中 `cluster` 为目标集群，`q` 以 `@kubea-live-v1:` 开头，指向 Valkey 中保存 7 天的完整查询、时间范围、格式、排序、行数、文件名和脱敏要求。下载时核验用户和集群并重新检查查询权限，按保存的参数查询当时仍可用的数据。新启用的强制脱敏同样生效。共享存储不可用时生成失败，Pod 日志需要对象存储。

参数错误返回 400，身份或权限不符返回 403，引用过期返回 410，存储暂不可用返回 503。下载已开始后连接中断时，重新申请票据再下载。

## 工具变更预览

工具确认事件中的 `dry_run_ok=true` 表示服务端预演已成功。`false` 且 `dry_run_error` 非空表示预演失败，错误为空表示未执行预演。Helm 历史版本对比仅提供变更预览。

## 受管归档召回

`POST /api/agent/sessions/:id/archives/recall` 要求 `agent.chat` 与目标会话读取权限。请求体为 `{"ref_id":"...","keyword":"","offset":0,"limit":4096}`，禁止传入任何文件路径。响应 `data` 返回 `ref_id`、`source_tool`、`kind`、`content`、`offset`、`next_offset`、`returned_bytes`、`total_bytes`、`source_truncated`、`sha256`、`expires_at`，绝不包含 `storage_key` 或对象存储 URL。

约束与错误码：

- 单条归档写入上限 `16 MiB`，单会话有效归档配额上限 `64 MiB`，默认存活 TTL 为 `7d`。
- 单次召回正文上限 `8192` 字节（默认 `4096` 字节）。
- 归档不存在或不属于当前会话返回 HTTP 404；已过期、撤销或所属会话已删除返回 HTTP 410；无源工具权限返回 HTTP 403；超限返回 HTTP 413；SHA-256 校验失败返回 HTTP 500；参数无效返回 HTTP 400。
- 内部写入 `POST /api/agent/internal/artifacts` 与内部召回 `POST /api/agent/internal/artifacts/recall` 校验 `SIDECAR_TOKEN` Bearer；启用 IAM 时内部召回同时强制校验 HMAC 签名请求头 `X-Kubea-MCP-Scope` 与实时源工具权限。

## 记忆与经验 V4

本节路径均相对 `/api/agent`。除 SSE 外，成功响应沿用 `{msg,data}`。无效请求返回 400，权限不足返回 403，目标不存在或不属于本人返回 404，版本或状态冲突返回 409。存储或服务不可用可能返回 503。部分既有接口仍以 500 表示读写失败。收到 409 后先重新读取并核对差异，再决定是否提交。版本字段为整数，`expected_revision` 必须使用相应对象的当前正版本。

### 会话开关、召回与撤销

- `GET /session/detail?id=...` 在 `data` 返回 `memory_disabled` 与 `policy_revision`。`PUT /sessions/:id/memory` 需要 `agent.chat`、登录身份与会话访问权，提交 `{"memory_disabled":true,"expected_revision":1}`，成功返回新的两个字段。策略按用户和会话分别保存。
- `POST /chat` 首轮可传 `memory_disabled:true`。后续省略继承策略，恢复使用上述 PUT 明确提交 `false`。停用保留平台规范与普通聊天历史，跳过个人记忆和团队经验，关闭相应工具、提炼与纠偏。共享会话不注入个人记忆。删除会话不删除独立的长期记忆。
- `resolved` 只向回合发起者返回 `memory_disabled,policy_revision,memory_warning`。其他共享订阅者仍能收到该回合的模型信息，沿用自己的会话设置。版本为 0 表示本轮临时降级，不可作为恢复开关的版本。某一层读取失败时通过 `memory_warning` 提示，其他可用层仍按权限使用。
- 回合事件 `memory_recalled` 和 `memory_saved` 含 `session_id,turn_id,items`。召回仅表示选入上下文。新保存项含 `id,revision,operation`，操作包括 `create,correct,extend,invalidate,conflict`。旧 `update` 只读。查看正文差异与依据时再请求修订历史。
- `GET /events` 把本人保存载荷放在 `memory_saved` 字段。客户端按用户、条目 ID 和版本合并双通道，后台整理没有回合时刷新列表及运行历史。`GET /session/detail` 的可选 `data.turn_memory_recalls` 按回合 ID 返回可见的 `recalls`、`saved`。历史收件箱帧不再提供操作。
- `POST /memories/undo` 需要 `agent.chat`，提交 `{"session_id":"s-1","turn_id":"t-1","id":"pm-1","expected_revision":2}`。仅本人最后一笔仍有效且有依据的变更可撤销。撤销新建会删除该条记忆，撤销纠正、补充或失效会从前值生成新版本。成功返回 `data.undone=true`。凭据无效返回 404 或 409。

### 平台规范

- `GET /memory` 允许 `agent.chat`、`agent.settings.manage` 或 `agent.skill.manage`。普通聊天用户看到生效的 `claude_md`、`effective_revision`、`revision` 与 `degraded`。管理员的 `revision` 表示当前文件的写入版本，降级时可能与生效版本不同。管理员还可查看 `previous_revision`、`previous_claude_md`、`warning` 及文件信息。`automatic_writes_paused` 表示本实例已暂停自动流程。`memory_statistics` 返回进程级累计数量、字节、召回耗时（微秒）及提炼用量，不含用户或正文。上一版本号为 0 表示无法恢复。
- `PUT /memory/claude-md` 需要平台级 `agent.settings.manage` 或 `agent.skill.manage`。提交 `expected_revision` 和完整 `content`，或以 `restore_previous:true` 代替正文。正文上限 8192 个 UTF-8 字节，清空另传 `confirm_clear:true`。版本冲突或上一版不可用返回 409。保存成功返回同形快照，下一轮生效。`/memory/file` 的 GET、PUT、DELETE 同样仅限上述管理员。

### 回合后输入建议

- `GET /api/agent/events` 的 `prompt_suggestion` 事件严格限定 `self-only`（仅目标用户本人接收，超管与其他用户不可见），`data` 含 `type`、`ts` 与 `prompt_suggestion = { session_id, turn_id, suggestion }`。
- `GET /api/agent/session/detail` 的可选字段 `data.prompt_suggestion` 返回同结构对象，数据来自按 `(session_id, user_id)` 隔离的 30 分钟 TTL 临时缓存；无有效建议或已被新回合清理时省略。

### 个人记忆与修订

这些接口需要 `agent.chat`，只处理当前用户本人的数据。原收件箱列表和审批路由已退场，新的冲突附着于原条目。

| 接口 | 请求与响应 |
| --- | --- |
| `GET /memories/personal` | 按 `kind`、`q`、`source_kind`、`cluster_scope`、`namespace_scope` 过滤。`status=active/conflict/inactive/all` 指列表分组。`data[]` 中的状态为 `active/contested/invalidated/archived`。含 `revision,user_edited` 及可选来源、核验时间、范围、过期时间与 `conflict_note` |
| `POST /memories/personal`、`PUT /memories/personal/:id` | 新建传 `kind=instruction/note,title,content`，可带 `tags,cluster_scope,namespace_scope,entity_key`。更新支持局部字段并要求 `expected_revision`。指定 `service/<name>/...` 等环境事实键时须同时提供集群和命名空间。手动写入受保护，返回最新记录 |
| `DELETE /memories/personal/:id?expected_revision=...` | 永久删除本人记忆，清除对应修订和衍生记录。原聊天消息保留，返回 `data:null` |
| `GET /memories/personal/:id/revisions` | 按版本倒序，首批省略游标，后续传上一批末条的 `before_revision`。每次 `limit=1..50`，默认 50。返回数组，含 `revision,op,before,after,reason,evidence_summary,created_at` 等 |
| `POST /memories/personal/:id/rollback` | `expected_revision,target_revision`，从目标快照生成新版本 |
| `POST /memories/personal/:id/restore` | `expected_revision,confirm_content:true`，恢复已失效或归档的记忆。可另传 `expires_at`，省略时按确认后 90 天处理 |
| `POST /memories/personal/:id/resolve-conflict` | `expected_revision,decision`，选择 `accept_proposed` 或 `keep_mine`。变更依据见 `conflict_note.proposed_action,proposed_title,proposed_content,reason,evidence_summary` |

个人变更可传 `operation_id` 或请求头 `Idempotency-Key`。同一操作重试复用原 ID，修改载荷后使用新 ID。DELETE 使用请求头。

### 团队经验与反馈

- `GET /experiences` 支持 `status,category,q,cluster_scope,namespace_scope`，最多 200 条。`POST /experiences` 创建草稿，`PUT /experiences/:id` 更新，`DELETE /experiences/:id` 通过查询参数传 `expected_revision`。需要 `agent.chat` 或 `agent.settings.manage`，普通作者只能改删本人草稿。
- `POST /experiences/:id/publish`、`/deprecate` 和 `/quarantine` 限平台 `agent.settings.manage`。更新与状态变更在 JSON 中提交 `expected_revision`，隔离另传非空 `reason`。发布前核对现象、适用范围、根因、处置方案、验证步骤和脱敏情况。通过 `publish` 复核过期或隔离经验，过期时间与业务状态分开判断。
- `POST /experiences/:id/reference` 要求 `agent.chat`。回合反馈提交 `session_id,turn_id,event_type,expected_revision`，服务端核对本人可访问回合的召回项和版本。独立手动引用用 `cite`，省略会话，将稳定操作 ID 作为 `turn_id` 并提交已审阅版本。
- 响应含 `experience_id,recorded,renewed`。仅首次有效的 `cite/adopt` 可能续期 90 天且不增加业务版本。仅当 `renewed=true` 时提示续期。`explicit_reference`（默认）和 `detail_read` 只记录引用，`irrelevant` 记录本版负反馈，不计命中、不续期。

### 本人偏好与整理

- `GET /memories/dream/preference` 和 `PUT /memories/dream/preference` 需要 `agent.chat`，仅限本人。返回 `auto_memory_enabled,hygiene_enabled,revision`。新用户两项默认关闭。PUT 传 `expected_revision` 与至少一项新布尔开关，未传项保持不变。兼容字段 `dream_enabled,memory_auto_write,post_turn_extract_enabled` 不得与新字段混传，旧开关不能单独授权新能力。混部兼容阶段仅允许收紧。启用操作返回 409 时先核对发布状态与本人设置版本。
- `POST /memories/dream/run` 提交 `{"scope":"personal","force":true}` 手动整理本人已保存的自动笔记，不扫描聊天。传 `session_id` 返回 400。个人整理需要 `agent.chat`，`force` 仅跳过定期整理开关。系统整理传 `scope=system`，需要平台级 `agent.settings.manage`，产出待审核草稿或治理建议。
- `GET /memories/dream/runs?scope=personal&limit=10` 返回运行历史。权限同上，省略 `scope` 时管理员默认 `system`，普通用户默认 `personal`。每次 1 到 200 条，默认 30。新整理指标包括 `scanned_memories,archived_count,merged_count`，历史记录可能仅有会话、建议与去重计数。

## 子代理任务、证据核验与跨协议回退

### 任务与证据评审查询

- `GET /api/agent/sessions/:id/tasks?turn_id=&limit=100`：要求 `agent.chat` 与目标会话读取权限，`limit` 上限 `500`，返回 `data.items[]`（字段含 `task_id`、`session_id`、`turn_id`、`parent_task_id`、`owner_user_id`、`subagent_type`、`depends_on`、`status`、`evidence_refs`、`usage`、`artifact_key`、`error_msg`、`created_at`、`updated_at`）。`status` 取值为 `queued`、`running`、`verifying`、`fallback`、`completed`、`failed`、`cancelled`。
- `GET /api/agent/sessions/:id/reviews?turn_id=&limit=100`：要求 `agent.chat` 与目标会话读取权限，`limit` 上限 `500`，返回 `data.items[]`（字段含 `review_id`、`session_id`、`turn_id`、`owner_user_id`、`target_kind`、`content_sha256`、`verdict`、`findings`、`evidence_refs`、`revision`、`created_at`）。`verdict` 取值为 `pass`、`revise`、`insufficient`。
- 内部回调 `POST /api/agent/internal/subagent-tasks` 与 `POST /api/agent/internal/evidence-reviews` 校验 `SIDECAR_TOKEN` Bearer，单次请求体上限 `256 KiB`；跨会话、跨回合或归属冲突返回 HTTP 409（`task_conflict` / `review_conflict`）。

### 跨协议子模型回退与强制证据门禁

- Go LLMRouter 校验请求头 `X-Kubea-Subagent-Task-Id`（格式 `^[a-zA-Z0-9._:-]{1,128}$`）与当前活跃回合的归属关系；格式非法返回 HTTP 400，归属不匹配返回 HTTP 403。
- 子模型协议与主模型不同且遭遇非平台鉴权/非 SSRF 的配额不足或上游异常（401/403/404/429/5xx 或网络错误）时，若主模型配额可用，路由器返回 HTTP 424（Failed Dependency）与响应头 `X-Kubea-Fallback: protocol_mismatch_fallback`，响应体含 `error`、`target_protocol`、`target_model`、`reason`，同时发出 SSE `subagent_fallback` 事件。平台级共享/禁用/私密权限拒绝禁止通过回退绕过。
- 插件 `evidence-verifier` 启用且 `config.mandatory == true` 时，外部提交（如通知、报告或修复提案）执行 fail-closed 门禁校验：要求对应 `(session_id, turn_id, target_kind)` 最新评审存在、`content_sha256` 与正文完全匹配且 `verdict == "pass"`，否则分别返回 `evidence_review_missing`、`evidence_review_content_mutated`、`evidence_review_not_passed`、`evidence_review_context_missing` 或 `evidence_review_unavailable`。

## 会话树与分支

`GET /api/agent/sessions/:id/tree` 与 `POST /api/agent/sessions/:id/branch` 要求 `agent.chat` 与目标会话读取/变更权限，且仅适用于当前用户本人拥有的 `pi:` 会话。

- `GET /api/agent/sessions/:id/tree`：返回 `session_id`、`sdk_session_id`、`active_leaf_entry_id`、`branch_revision`、`branched`、`active_ancestor_ids[]` 与 `nodes[]`（每项含 `entry_id`、`parent_id`、`seq`、`entry_type`、`role`、`turn_id`、`created_at`）。
- `POST /api/agent/sessions/:id/branch`：请求体含 `mode`（`fork` 或 `switch`）、`entry_id`；`switch` 模式另含 `expected_leaf`（可选，首次从线性会话切换时允许传 `""` 或当前合成叶子 ID）与必填 `revision`（`>= 1`）。
  - `mode="fork"`：克隆目标节点祖先链至新 `pi:` 会话，原会话保持不变；返回 `source_session_id`、`source_entry_id`、`new_session_id`、`sdk_session_id`、`copied_entries`、`session`。
  - `mode="switch"`：在 PostgreSQL 事务内按 `expected_leaf` 与 `revision` 原子 CAS 切换活跃分支头；返回 `session_id`、`active_leaf_entry_id`、`branch_revision`、`branched`、`active_ancestor_ids[]`。

错误码：`404 session_not_found`、`403`（非本人会话）、`409 legacy_session_readonly`（旧版 Claude UUID 会话）、`409 system_session_use_fork`（系统会话须使用 `/api/agent/sessions/:id/fork`）、`409 turn_active`（活跃回合禁止切换）、`409 switch_requires_pg`（单机无事务模式禁止 `switch`）、`409 branch_conflict`（CAS 冲突）、`400 tool_batch_split`（目标节点会截断成对的 `tool_call`/`tool_result` 批次）、`400 branch_validation_error`。

## 工作区文件快照

所有快照接口要求 `agent.chat` 与目标会话读取/变更权限。单会话最多保留 `30` 个快照，累计体积上限 `256 MiB`。快照仅覆盖会话工作区文件，**已执行的外部 K8s、SSH、通知等操作不会回滚**。

- `GET /api/agent/sessions/:id/checkpoints?limit=30`：返回 `data.items[]`（每项含 `checkpoint_id`、`session_id`、`owner_user_id`、`entry_id`、`source_tool`、`partial`、`manifest[]`、`skipped[]`、`total_bytes`、`created_at`）。
- `POST /api/agent/sessions/:id/checkpoints`：可选请求体 `entry_id`、`source_tool`、`partial`、`manifest`、`skipped`、`total_bytes`。配置 Sidecar 时会转发 `/session/:id/checkpoints/snapshot` 并携带 `user_id` 与 `owner_user_id` 执行真实文件快照。超过 `256 MiB` 返回 `413 checkpoint_quota_exceeded`。
- `POST /api/agent/sessions/:id/checkpoints/:cid/diff`：可选请求体 `{"paths":[]}`。返回 `checkpoint_id`、`session_id`、`files[]`、`expected_hashes`、`skipped`、`partial`、`redacted`、`notice`。对 `.env` / `.env.*` / `*.pem` / `*.key` / `*.pfx` / `*.p12` / `*.jks` / `*.keystore` / `kubeconfig` / `credentials` / `id_rsa` / `id_ed25519` 以及 `/secrets/`、`/.ssh/` 路径直接替换为 `[REDACTED: sensitive file path]`，并对私钥、Bearer、API Key 与密码等文本执行脱敏。
- `POST /api/agent/sessions/:id/checkpoints/:cid/restore`：请求体必填 `confirm: true` 与非空 `expected_hashes`（`map[path]sha256`，已删除文件传 `""`），可选 `paths[]`。活跃回合返回 `409 turn_active`；缺失确认返回 `400 confirm_required`；缺失基线哈希返回 `400 expected_hashes_required`。恢复前自动创建保护快照 `pre_restore_checkpoint`，响应强制包含 `external_ops_not_rolled_back: true` 与提示 `notice`。
- 内部回调 `POST /api/agent/internal/checkpoints` 校验 `SIDECAR_TOKEN` Bearer，单次请求体上限 `1 MiB`，并按配额自动淘汰旧快照。

## 有界只读 `/watch` 监测

`GET /api/agent/sessions/:id/watches`、`POST /api/agent/sessions/:id/watches` 与 `POST /api/agent/sessions/:id/watches/:wid/cancel` 要求 `agent.chat`，且严格限定为个人会话创建者本人（系统会话与非创建者返回 `403 watch_forbidden`）。

- `POST /api/agent/sessions/:id/watches`：请求体含必填 `prompt`（最长 `4000` 字符）与可选 `interval_sec`（默认 `120`，范围 `[30, 3600]`）、`max_rounds`（默认 `5`，范围 `[1, 20]`）、`max_cost_usd`（`>= 0`）、`expires_at`（RFC3339）或 `duration_sec`（最长存活 `24h`）、`stop_condition`（最长 `1000` 字符）。单用户活跃监测任务上限为 `10` 个，超限返回 `429 watch_limit_reached`。
- 调度与安全边界：由 HA Leader 单活循环（每 `15s` 扫描）执行，每轮通过 `(watch_id, round_no)` 唯一认领防重叠，直查 IAM 实时校验创建者身份与权限（失效时置为 `stopped_revoked`）。`/watch` 执行轮次仅开放 24 个只读诊断工具白名单，显式排除 `propose_troubleshooting_experience`、`personal_memory_{write,delete}`、`send_wecom_notification`、`list_wecom_targets`、`probe_host`、`host_exec`、`host_file_read`、`remediate_*` 与全部 K8s 写工具。任务状态取值为 `active`、`completed`、`cancelled`、`expired`、`stopped_budget`、`stopped_revoked`、`stopped_error`。
- `GET /api/agent/sessions/:id/watches?limit=50`：返回 `data.items[]`，每项含任务字段及 `rounds[]`（`watch_id`、`round_no`、`lease_owner`、`status`、`summary`、`sampled_at`、`cost_usd`、`created_at`、`finished_at`）。
- `POST /api/agent/sessions/:id/watches/:wid/cancel`：幂等取消指定监测任务并返回最新视图。

## 受管外部 MCP 与可选只读 Web 访问

以下管理接口要求平台权限 `agent.settings.manage`。外部 MCP 网关启用后，仍需单独登记并启用具体服务器。

- `GET /api/agent/external-mcp-servers`：返回已登记的外部 MCP 服务器列表（仅暴露 `has_secret: bool`，绝不回显明文或密文凭据）。
- `POST /api/agent/external-mcp-servers`：注册外部 MCP 服务器，支持 `transport`（`streamable_http`、`sse`、`stdio`）、`endpoint_url`、`command_template_id`、`auth_secret`、`auth_header_name`（默认 `Authorization`）、`visible_users`、`visible_clusters`、`direct_tools_mode`（`search` 默认、`false`、`allowlist`、`true`）、`direct_tools`、`approved_readonly_tools`、`idle_timeout_sec`（默认 `600`）与 `enabled`（默认 `false`）。`auth_secret` 经 `enc:v2:` 静态加密存储；`stdio` 传输仅允许静态白名单内的 `command_template_id`，拒绝任意命令字符串与 shell 元字符（HTTP 400）。
- `PUT /api/agent/external-mcp-servers/:id`：按 `expected_revision` CAS 更新配置（冲突返回 HTTP 409）；当 `catalog_schema_sha256` 发生变化时自动清空 `approved_readonly_tools`，要求管理员重新审核后方可免单次确认调用。
- 出站隔离与授权范围
  - 外部 MCP 内部调用由 Go 出站网关执行拨号时 SSRF 校验与逐跳重定向校验（超时 `<= 30s`，响应体上限 `512 KiB`），仅向目标注入该服务器专用解密凭据，严禁向外部目标透传任何 KubeZhiwei 内部认证头（如平台/Sidecar Bearer、`X-Kubea-MCP-Scope`、`X-Kubea-Tool-Use-Id`、`X-Kubea-Remediation-Run`、`X-Kubea-Schedule-Notify-Run`）。
  - `web-access` 默认启用（可配键 `allowed_domains`、`timeout_ms`、`max_bytes`）；关闭或域名白名单为空时 fail-closed 返回 HTTP 403，仅允许 GET、精确域名匹配、拨号时 SSRF 与逐跳重定向校验，响应体截断至 `<= 64 KiB` 且不携带内部凭据或私有会话上下文。
  - `codemode` 默认启用，仅向沙箱注入显式授权且非禁用的只读 MCP 工具（排除 Secret、Bash、`host_exec`、记忆写、通知、K8s 写、自愈与嵌套代理），受 `maxCalls=20`、`timeoutMs=30000`、`memoryLimitMiB=64`、`maxReturnBytes=16384` 与单回合并发上限约束，零文件系统、网络、环境变量与子进程权限。

### 外部 MCP 内部接口

以下接口只接受已通过 Sidecar 共享令牌校验的服务请求，响应使用 `{msg, data}`。浏览器通过插件设置和工具确认卡操作。HTTP 网关支持 `streamable_http` 和 `sse`，不启动已登记的 `stdio` 模板。

- `GET /api/agent/internal/external-mcp/catalog?user_id=…&cluster=…` 按用户和集群过滤启用的服务器。每个 `data.servers[]` 条目包含 `id`、`revision`、`tools[]`（`name`、`description`、`inputSchema`）、管理配置摘要 `catalog_schema_sha256` 和本次发现摘要 `observed_catalog_schema_sha256`。发现失败时工具列表为空。摘要不一致时本次目录不提供免审工具。更换端点或传输方式会清空已保存的摘要和免审名单。
- `POST /api/agent/internal/external-mcp/invoke` 传入 `server_id`、`tool_name`、`user_id`、`cluster`、目录中的 `revision` 和 `observed_catalog_schema_sha256`，可传 `arguments` 对象和 `timeout_ms`。只有用户已确认当前调用时，Sidecar 才传 `single_approved: true`。免审调用同时要求服务端保存的摘要与实时目录一致，且工具在 `approved_readonly_tools` 中。
- 网关在同一 MCP 会话中先请求 `tools/list`，再执行 `tools/call`。目录、修订号或授权变化时返回 HTTP 403，调用方需重新发现并按新目录审批。连接或协议错误返回 HTTP 502。HTTP 200 的 `data` 提供 `status_code`、`is_error`、`truncated` 和 `result` 或 `raw_text`，调用方需检查工具层错误。

## 对话与历史

### 回合提交与接管

- 内部 `POST /api/agent/internal/turns/step-commit` 随步骤发送 `entries`、`sdk_session_id`、`owner_user_id`、`lease_generation`。在 HA 中，活跃回合和代次需同时匹配，过期或已停止返回 409，无法核验返回 503。PG 在同一事务中写入历史和步骤，冲突时整批回滚。已分支会话按活跃叶校验首条新增记录的父节点，事务内推进叶节点与修订号。
- Broker 的会话元数据使用 `meta:v3`，占用键沿用 `active:v2` 并检查旧 `active:v1`。混部期间先排空旧回合。重连时若连续两个续租周期未更新（约 80 秒），新属主尝试接管并持续拉取 Sidecar 事件。历史不足时明确中断，禁止重放已执行或结果未知的外部写操作。
- 接管无法恢复回合时，实时订阅和历史回放均以 SSE `error`（`code=turn_interrupted`）结束，不再发送 `done`。历史损坏或截断时拒绝续写。专家任务只恢复当前回合和当前分支上已完整结束的祖先回合，切到某回合中途时不恢复该回合后续的任务。
- Watch 以 3 分钟租约认领，执行期间每秒检查共享取消状态，按同一认领标识原子结算轮次和费用。Dream 部分失败返回 500，保留成功计数，响应隐藏底层错误。

Helm 主服务启用 HA 后，单副本和多副本 Sidecar 均使用 `SIDECAR_SESSION_STORAGE=remote`。工作区仍沿用原卷。旧 JSONL 在读取时校验用户与历史前缀后增量补入 PG，分支会话禁用自动补写。切换后产生的新历史以 PG 为准，回退镜像时仍需保留 remote 配置。

### 会话详情与断线恢复

`GET /api/agent/session/detail?id=<会话 ID>` 要求 `agent.chat` 和目标会话的读取权限。即使 HTTP 返回 200，也要检查 `data.history_error`、`data.truncated` 和 `data.messages_truncated`，确认历史可读且未截断。

Pi 历史中的用户消息 `text` 去除自动注入的集群、命名空间和告警上下文前缀，保留用户正文及附件说明。模型仍能使用这些上下文。

`data.messages[]` 中的 Pi 助手消息可包含 `stop_reason`。该字段取自持久化的 `stopReason`，仅返回 `stop`、`error`、`aborted`、`length` 或 `toolUse`。旧记录缺少该值或值未知时省略。它只说明本次模型调用如何结束，无法单独证明整个回合已发出 SSE `done`。

Pi 最后一次助手输出达到长度上限时，侧车通过 SSE `error` 返回 `output_truncated`，保留正文片段。模型返回中止或失败但无错误描述时，仍按中断处理。

重连 `GET /api/agent/chat/attach` 收到 404，或回放出现 `buffer_overflow` 后收到 `done` 时，知微台读取同一会话的历史。已结束回合的缓冲溢出且缺少终态帧时，服务端在回放末尾发送 SSE `error`（`code=no_live_turn`），触发同样的核实流程。仅当历史可读且未截断，并且同一 `turn_id` 的最后一条消息满足以下全部条件时，才恢复结果。否则保留中断提示。普通历史也在过滤工具之前核实同一回合的末答。

- `role` 为 `assistant`，且 `stop_reason` 为 `stop`。
- `text` 去除首尾空白后非空，且该消息没有工具调用（`tools` 为空）。若末条消息正文为空，不回退到更早的回复。

### 巡检证据与主机数据时效

巡检工具的 `generated_at` 是汇总时间。节点指标以 `timestamp` 为准。样本列表旁的 `*_coverage` 说明总数、展示数、遗漏数及选取方式，未知总数不能推导为零。高重启日期分布使用每个 Pod 最近可验证的终止时间，`partial_timestamp_pods` 表示存在缺少时间戳的重启容器。

`GET /api/k8s/hosts`、`list_hosts` 和巡检的 `backup_hosts.hosts` 均按 `last_checked_at` 判断时效。平台纳管主机与 Kubernetes 节点范围不同。超过 5 分钟、未来、缺失或无效的时间按未知处理，失败或过期时不提供旧的资源水位。巡检还受所选时间窗口约束，`stale_or_unchecked` 包含在 `unknown` 中，`oldest_checked_at` 与 `newest_checked_at` 只统计有效探测时间。

Leader 启动后每 30 秒检查一次，距上次探测满 2 分钟且有凭据的主机才进入 SSH 只读采集，最多并行 4 台。未探测的资产需先手动探测或在导入时启用探测。认证失败暂停自动重试，修复凭据后手动探测恢复。资产页可见时每 30 秒读取结果。巡检和查看页面均不触发 SSH。

新增主机时忽略请求里的探测结果。修改 IP 或端口、重新导入同名节点且地址变化时，旧状态和时间清空，需重新探测。终端登录不更新探测时间。版本不匹配的旧探测结果不写回。

### 会话行为

`POST /api/agent/chat` 中以 `!` 开头的直通命令沿用本地 Shell 权限和审计，执行当轮不调用模型。后续普通对话会将最近 5 条待注入命令和每条最多 4,000 个字符的输出作为模型上下文，Pi 在当前回合具备 Shell 权限时才加入这些内容。请避免在命令和输出中包含敏感信息。

Pi 仅在达到轮次上限且仍需继续时返回 `max_turns_paused`。历史未能完整写入时返回 SSE `error`，错误码为 `session_storage_failed`，不会再发 `done`。远程写入按 4 MiB 请求体上限分批，按记录 ID 幂等重试。单条超限会失败，后续批次失败时已保存的批次仍保留。重试对话前应先核对已执行的操作。

多副本需要共享工作区和旧转录文件，切换步骤及已有卷要求见 [Helm 说明](../deploy/helm/kubea/README.md)。
