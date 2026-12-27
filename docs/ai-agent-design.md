# KubeZhiwei AI Agent 设计方案（知微台：智能诊断 / 问题定位）

> 当前 Sidecar 统一使用 Pi Agent。供应商协议、会话绑定与旧历史回放见[知微台引擎接口](api-agent-harness.md)。下文中 Claude Agent SDK、CLI 和双引擎相关内容保留为历史设计。Anthropic 模型仍可经 Pi 使用，原有记忆、技能和历史目录继续保留。

> 状态：**v9 — 纯 Pi Agent 单引擎知微台全面落地**（全站「知微台 / 知微工作台 / 知微治理」+ 个人/共享/平台三级 BYOK 供应商与三模混合配额引擎 + Go 零翻译四协议 LLM 路由 + **52 个** Go MCP 工具含 6 项三层记忆 V4 工具与流式 `export_logs` + 严格个人会话隐私隔离与系统会话 Fork + 13 个默认启用 Pi 插件与专家 DAG 子代理 / 双引擎 `mvdan/sh` AST 守卫 / 零 RBAC 侧车默认 + Tailwind v4 无 Preflight / `@assistant-ui/react` / `Streamdown` / `Zustand` 多会话并发工作台 + OOB Secret 零明文更新 + 告警自动分诊/受控自愈 + AI 定时巡检工作台 + HA PostgreSQL/Valkey/RustFS 持久化，迁移至 `035`）。
> 现行决策见 Pi Agent 单引擎 Note、记忆 V4 Note 与 [`docs/api-agent-harness.md`](api-agent-harness.md)。本文部分历史设计章节保留为背景参考。

## 0. TL;DR

- 目标：基于 kubea 已有的日志（Loki/VictoriaLogs 自动探测）、指标（Prometheus/VictoriaMetrics 自动探测）、SLO（ClickHouse）、告警流水线、K8s/CRD 事件等能力，接入 AI agent 实现「告警/问题/定时巡检 → 根因定位 → 受控处置与企微报告推送」。
- 架构（已落地）：**能力层（现有 service）→ 工具层（Go 进程内 MCP server，51 个工具直调 service 单例）→ agent 运行时（Node sidecar + Pi Agent `@earendil-works/pi-agent-core@1.10.0` + 专家 DAG 子代理 + Go 零翻译四协议 LLM 路由）→ 接入层（知微工作台 `/ai-assistant` / 定时任务工作台 + 嵌入式「模型与额度」「记忆与经验」面板 + 知微治理 `/ai-settings` + 告警自动分诊与受控自愈）**。
- LLM 渠道与多租户路由：支持个人 BYOK（`private` / `specific_users` / `all_users` 受控共享）与平台级供应商（内置 11 个预置模板 + 自定义 Anthropic 兼容端点共 12 项），对话中可通过底部选择浮层按「我的模型 / 共享给我 / 平台提供」分组切换模型、思考强度、独立只读子代理模型及六档权限模式（`plan` / `default` / `acceptEdits` / `auto` / `dontAsk` / `bypassPermissions`）；Go 零翻译 LLM 路由层以 `__kubea_main__` / `__kubea_sub__` 哨兵接管请求并完成配额预检与步级记账，真实 `api_key` 永不出 Go 进程。

## 1. 关键决策记录（含拷问环节结论）

| # | 决策 | 结论 |
|---|---|---|
| 1 | agent 运行时 | **Pi Agent 独立 Node sidecar**（`@earendil-works/pi-agent-core@1.10.0`），复用插件、权限门禁、DAG 子代理与远程会话；Go 经 HTTP 调用，内部 LLM 流量反向经 Go 零翻译四协议路由透传 |
| 2 | 工具层位置 | **留在 Go 进程**，以 MCP（Streamable HTTP，官方 go-sdk v1.7.0）暴露 **51 个**工具；sidecar 经 HTTP MCP 消费；P2 外挂客户端复用同一层 |
| 3 | key 归属与隔离 | **个人 BYOK（私有或受控共享）+ 平台级共享双轨**：`platform` 供应商强制清空 `owner_user_id`，其中 `share_mode=private` 表示「仅后台任务（不开放人工对话）」（仅 `system:investigate`/`system:schedule` 可调用）；`personal` 供应商对所有人工管理员/超管隐私隔离且禁止无人值守后台任务调用。Go 侧持久化密文（`enc:v2:` / JSON `0600`），仅归属者/平台管理员可见掩码，非归属者剥离 `api_key` 与敏感 `base_url`；真实 `api_key` 仅由 Go `AgentLLMRouter` 进程内注入 |
| 4 | 配额与计费 | **三模混合配额引擎**（费用 `cost` / 加权 Token `weighted_tokens` / 轮次 `turns` + `unlimited`），支持共享总池（Provider Pool）+ 按人/全员配额、Valkey Lua 回合前原子预占与步级幂等记账；个人供应商归属者不占共享总池，平台 `Provider Pool` 仅约束人工对话并在超限时熔断（`pool_quota_exceeded`），无人值守后台任务豁免总池熔断且用量不计入人工共享总池（全量写入 `agent_usage_ledger`） |
| 5 | 切换语义 | 跨 provider 切换 = 新 CLI 子进程 + SDK `resume`（forkSession）旧 transcript，上下文保留；持久化已绑定会话默认固定主/子模型，但思考强度可随时调节（不覆写个人偏好）；打开模型选择器点击「切换模型继续本会话」（`allow_model_switch=true`）可就地切模且不覆盖个人粘性偏好；`subagent_enabled` 持久化三态（沿用主模型/指定模型/显式关闭）；新空白会话继承个人粘性偏好，sidecar 需挂持久卷 |
| 6 | 思考强度 | 四档 `low`/`medium`/`high`/`max`（映射 SDK 原生 `effort`），按 provider-model 能力表降级，UI 显示实际生效档；子代理支持独立指定轻量模型与思考强度 |
| 7 | 失败与收敛处理 | 对话场景：配额耗尽发出 `quota_alert` 横幅并引导切换模型或查看额度；达到 80% 轮次注入收敛提示，连续 3 次同参失败/空结果阻断死循环，超限发出 `max_turns_paused` 支持一键续跑或就地汇总；自动诊断走降级链 |
| 8 | provider 配置形态 | 内置 11 个预置模板（百炼 Token Plan / 按量 / Coding Plan、Kimi 会员 / 按量、智谱 GLM 订阅 / 按量、MiniMax M Plan 订阅 / 按量、DeepSeek 按量、Ollama 本地）+ 自定义 Anthropic 兼容端点（共 12 项） |
| 9 | 会话隐私与记忆分层 | 人工个人对话强制按 `owner_user_id` 严格隐私隔离（即使超管与 breakglass 亦不可访问他人会话）；告警/定时系统会话支持 Fork 为个人私有副本；三层记忆替代旧全局 `CLAUDE.md` 单层写入，将平台规范、半自动人工确认全局经验库与 `user_id` 个人记忆解耦 |

## 2. LLM 端点事实（官方文档核实，2026-08-18）

| | DeepSeek 按量 | Kimi Code 订阅 | Kimi 开放平台按量 |
|---|---|---|---|
| base_url | `https://api.deepseek.com/anthropic` | `https://api.kimi.com/coding/` | `https://api.moonshot.cn/anthropic` |
| 鉴权 | `x-api-key` | `x-api-key` | **`Authorization: Bearer`**（与前两者不同！） |
| 模型 | `deepseek-v4-pro` / `v4-flash`；claude 名自动映射，未知名兜底 flash | 按会员档位：`kimi-for-coding` / `k3-256k` / `k3[1m]`(1M) / `-highspeed` | `kimi-k3[1m]` / `kimi-k2.6` / `kimi-k2.7-code` |
| 思考强度 | effort 支持（budget_tokens 忽略） | 原生 low/high/max 三档 | k3 默认开思考；k2.7-code 强制 thinking |
| 上下文窗口 | 1M（官方文档确认，v4-pro/v4-flash 均 1M） | 256K / 1M（`k3[1m]`），必须同步配 `AUTO_COMPACT_WINDOW` | 同左 |
| 频控 | RPM 令牌桶 | **会员 5h/周窗口**——不适合无人值守场景 | RPM |
| 坑 | `is_error`/`cache_control`/`anthropic-beta` 全部忽略；并行 tool use 不可关 | 关 thinking 会把 K3/K2.7 **静默降级路由到 K2.6** | 同左 |

工具层硬约束（来自上表）：**错误一律文本化进 content**（`ERROR: ...`，不依赖 MCP `is_error`）；工具实现无共享可变状态（并行调用不可避免）。

### 2.1 Ollama（本地/自建，2026-08-20 官方文档核实）

- base_url：`http://<host>:11434`（官方 Anthropic 兼容层，Claude Code 同款接法）；鉴权不校验，`ANTHROPIC_AUTH_TOKEN` 填占位（如 `ollama`）即可
- 坑：① 默认只监听 127.0.0.1，跨容器/主机需 `OLLAMA_HOST=0.0.0.0`；② 默认上下文很小，建议 `OLLAMA_CONTEXT_LENGTH=65536+`；③ 必须选支持工具调用的模型
- 模型列表：`GET /api/tags`（本地已拉取模型，含参数规模，无 context length）

### 2.1.1 GLM Coding 套餐（智谱订阅，2026-08-28 官方文档核实）

- base_url：`https://open.bigmodel.cn/api/anthropic`（Anthropic 协议）；鉴权 `ANTHROPIC_AUTH_TOKEN`（Bearer）
- 模型：`glm-5.3`（旗舰，强制深度思考）/ `glm-5.3-flash`（原生多模态，高性价比）/ `glm-5.2` / `glm-4.5-air`（轻量 128K）；默认上下文 204.8K，**1M 需 `[1m]` 后缀**（如 `glm-5.3[1m]`）
- 思考强度：关 thinking 映射 low（仍轻量思考），`reasoning_effort` low/high/max 原生三档
- 坑：个人版/团队版套餐 key 不通用；套餐有额度窗口；无 Anthropic 侧模型列表接口（fetch-models 返回提示，模板预置模型）

### 2.1.2 MiniMax（M Plan 订阅与开放平台按量）

- base_url：国内站 `https://api.minimaxi.com/anthropic` / 国际站 `https://api.minimax.io/anthropic`（均走 Anthropic 协议）；支持前端一键切换站点，后端 `isOfficialMinimaxOrigin` 允许两官方域名间安全复用已存密钥
- 鉴权：**必须使用 `ANTHROPIC_AUTH_TOKEN`（`Authorization: Bearer`）**，MiniMax Anthropic 兼容端点明确拒绝 `x-api-key`
- 模型：`MiniMax-M4` / `MiniMax-M3.1-Flash` / `MiniMax-M3`（1,000,000 上下文，支持 `low`/`high`/`max` 三档思考强度），以及默认不勾选的上一代兼容模型 `MiniMax-M2.7`（204,800 上下文）/ `MiniMax-M2.5`（196,608 上下文）
- 坑：按量计费 API Key 与 M Plan 订阅套餐密钥互不通用，国内站与国际站账号及密钥亦相互独立；`minimax-coding` 属订阅制套餐（`IsSubscriptionAgentTemplate`），后台自动告警分诊优先推荐 `minimax-platform`

### 2.2 一键获取模型列表（fetch-models）

- `POST /api/agent/providers/fetch-models`，body 为 provider 表单当前值（无需先保存）：`bailian-payg`、`deepseek`、`kimi-platform`、`glm-platform`、`minimax-coding`、`minimax-platform`、`ollama`、`custom` 设 `CanFetchModels: true`（MiniMax 双模板统一走 Anthropic `GET {base}/v1/models` + Bearer 鉴权）；其余订阅制模板（`bailian-token-plan`、`bailian-coding-plan`、`kimi-coding`、`glm-coding`）设 `CanFetchModels: false`，使用预置模型清单（见 `service/agent_provider_fetch.go` 与 `agent_provider.go`）。
- 列表接口只给模型 id：context_window / effort_levels 由内置已知模型表（种子=内置模板数据）命中补全，未命中默认 `65536 + [low,high]`，导入后可手改
- 前端合并策略：按 id 去重追加新模型，已有条目不覆盖、不自动删除

## 3. 架构（as-built）

个人供应商的对话、自动标题和模型探测共用出站地址策略。Go 在拨号阶段校验解析地址，个人请求禁用环境代理和 HTTP 重定向。

```
React（知微台：/ai-assistant 知微工作台 + /ai-settings 知微治理）
   │ SSE(POST fetch 流 + /api/agent/events) / REST
   ▼
Go BFF（kubea 进程）
   ├─ controller/agent.go                  provider CRUD、共享配额/用量分析、个人偏好、场景设置
   ├─ controller/agent_chat.go             /api/agent/chat(SSE)、attach/stop/confirm、sessions(+fork)、events、internal/llm-router、audit
   ├─ controller/agent_files.go            会话工作区文件 list/read/download/raw/write/upload/mkdir/rename/del
   ├─ controller/agent_skills.go           Skill CRUD/enabled/upload/install（SSE 代理）
   ├─ controller/agent_memory.go           三层记忆接口（CLAUDE.md、个人长期记忆 CRUD、排障经验 CRUD/publish/deprecate）
   ├─ controller/agent_sidecar_settings.go Sidecar 运行时参数设置
   ├─ controller/agent_schedules.go        AI 定时巡检任务与运行历史接口（12 路由）
   ├─ controller/agent_k8s_ops.go          交互式 K8s 预览（/k8s/preview）与 OOB Secret 更新（prepare/commit）
   ├─ service/agent_router.go              ResolveChatForUser（个人/共享/平台权限与配额预检、子代理回退）+ ResolveInvestigate 降级链
   ├─ service/agent_llm_router.go          Go 零翻译 Anthropic 路由（__kubea_main__/__kubea_sub__ 哨兵、步前预检、SSE/JSON 步级记账）
   ├─ service/agent_pricing.go             12 模板参考单价目录（DeepSeek 峰谷倍率）与模板推荐配额模式
   ├─ service/agent_quota_service.go       三模混合配额引擎（cost/weighted_tokens/turns/unlimited，Valkey Lua 原子占位 + 步级账本对账）
   ├─ service/agent_provider*.go           provider 持久化（enc:v2:/JSON 0600）、个人/共享（private/specific_users/all_users）/平台可见视图
   ├─ service/agent_concurrency.go         交互池（12 全局/3 单人）与后台自动化池并发准入（Valkey Lua / 单机互斥 + 30s 排队）
   ├─ service/agent_user_events.go         用户级全局运行事件流（GET /api/agent/events，HA Redis Pub/Sub 跨副本广播）
   ├─ service/agent_session*.go            会话元数据、严格个人隐私隔离（agent_session_rbac.go）与系统会话 Fork（ForkSystemSessionForUser）
   ├─ service/agent_memory_v2.go           三层记忆服务（Layer 1 CLAUDE.md + Layer 2 脱敏排障经验 + Layer 3 个人记忆）+ agent_prefs_service.go
   ├─ service/agent_turn_broker.go         脱离 HTTP 连接存活的回合托管与断线重连（attach）
   ├─ service/agent_investigate.go         告警自动分诊 worker、同名冷却窗与一次性自愈令牌签发
   ├─ service/agent_scheduler.go           定时巡检 15s 调度引擎、并发 2 信号量、HTML 双写与企微报告投递
   ├─ service/agent_audit.go               工具调用审计（JSONL/PG，入库前经 audit_sanitize.go 脱敏）
   ├─ service/audit_sanitize.go            INI/KV/CLI/Bearer/URL 凭证与敏感字段递归脱敏（SanitizeAuditText/Input）
   ├─ service/agent_chat.go                sidecar 客户端 + 并发租约/配额预占 + SSE 逐帧代理 + 事件拦截
   ├─ service/agent_tools*.go              MCP 工具层（51 个工具：30 只读 + 1 export_logs + 3 个人记忆/经验写 + 11 交互式 K8s 写 + host_exec + send_wecom_notification + 4 受控自愈）
   ├─ service/agent_tools_k8s_write*.go    交互式 K8s 写工具实现、Dry-Run Diff 预览与交互式分集群/命名空间 IAM 授权
   ├─ service/agent_secret_oob.go          OOB Secret 更新一次性 ticket/receipt 存储（Valkey GETDEL / 内存互斥锁）
   ├─ service/agent_skill*.go              SKILL.md 同步与 SDK 原生 15 个内置 Skill 发现
   └─ /api/agent/mcp                       StreamableHTTPHandler（Stateless 无状态，支持 HA 多副本经 ClusterIP 分流；checkToken + X-Kubea-MCP-Scope 校验）
        ▲ HTTP MCP                      │ HTTP（下发 llm_router_url + 一次性令牌，不传真实 api_key）
        │                               ▼
        │                    agent-sidecar/（Node 22+，@anthropic-ai/claude-agent-sdk@0.3.234 锁版）
        │                    POST /chat：per-user 隔离 CLAUDE_CONFIG_DIR 与工作区路径，禁用 SDK auto-memory
        │                    （userConfigDir.ts 注入 __kubea_main__/__kubea_sub__ + MAX_RETRIES=2 快速失败），
        │                    支持 `!` 前缀 0-Token 终端直连；六档权限模式（`plan`/`default`/
        │                    `acceptEdits`/`auto`(默认)/`dontAsk`/`bypassPermissions`）：
        │                    注册 3 个动态 RBAC 只读子代理（subagents.ts：k8s-inspector/obs-investigator/host-explorer），
        │                    turnGuards.ts 执行 80% 轮次软收敛提示、连续 3 次同参失败/空结果阻断与 step_usage 拆分，
        │                    超限输出结构化 max_turns_paused 事件；
        │                    PreToolUse + canUseTool 确定性接管（remediationPermissions.ts +
        │                    confirmPolicy.ts + bashGuard.ts + interactiveTools.ts），BUILTINS 默认 full；
        │                    `AskUserQuestion`/`ExitPlanMode`/`k8s_prepare_secret_update` 在非 dontAsk
        │                    模式下始终弹交互卡（不受 bypassPermissions / allow_always 放行）；
        │                    `k8s_*` 写、`host_exec`、`send_wecom_notification` 与写态 `kubernetes` MCP /
        │                    `Bash` 强制单次审批（`single_approval_only`，禁用本会话放行）；
        │                    写文件仅放行会话 cwd 与 CLAUDE.md/plans/memory（拒绝越权路径）；
        │                    挂起确认经 SSE tool_confirm_request 等前端回执，30m 超时拒绝；
        │                    TaskCreate/TaskUpdate 转 todo_update 事件；PostToolUse → Go 审计
        │                    通用 K8s 工具：k8sMcpDaemon.ts 常驻本机 Streamable HTTP kubernetes-mcp-server@0.0.66
        │                    守护进程（失败或测试回退 stdio；访问级别 Helm 默认关闭，K8S_MCP_ACCESS 默认 readonly；
        │                    Helm `sidecar.rbac.mode` 默认 none，严格排除 Secret/RBAC/CRD/Webhook/Node 写）
        │                               │ Anthropic Messages 协议（经 Go /api/agent/internal/llm-router/:turnToken 零翻译转发）
        │                               ▼
        │                    国产模型 Anthropic 兼容端点（百炼 / DeepSeek / Kimi / GLM / MiniMax / Ollama）
        └── P2：同一 MCP server 对 Claude Code/IDE 开放
```

数据/密钥与权限边界：**LLM `api_key` 仅存在于 Go 进程内存与加密持久化存储（`enc:v2:` / JSON `0600`）**，通过 `AgentLLMRouter` 的每轮一次性高熵 `turnToken` + `RouterAuthToken`（SHA-256 + `subtle.ConstantTimeCompare`）在 Go 进程内代签发上游请求，真实 `api_key` 零出 Go 进程、绝不进入 sidecar 子进程环境；对共享/平台供应商非归属者调用 `RedactedForNonOwner` 彻底清空 `api_key` 与敏感 `base_url`。kubea 43 个 MCP 工具使用的集群/主机/企微 Webhook 凭证永不出 Go 进程（`get_custom_resource` 与 `get_k8s_resource` 同步脱敏敏感字段并硬拦截 Secret，`get_secret_metadata` 仅返回元数据与键名，`k8s_prepare_secret_update` 通过浏览器↔Go BFF OOB 接口提交密文并经 `AgentSecretOOB` 消费一次性 `ticket_id` 写入零明文 `receipt` 且确认载荷仅透传 `ticket_id`，Secret 明文永不进入 LLM 上下文、Sidecar、`confirmTool`、`HostAuditLog`、`AgentAuditLog` 或 `PlatformAudit`；`SanitizeAuditText` / `SanitizeAuditInput` 在审计与排障经验入库前擦除 INI/KV/CLI/Bearer/URL 凭据；`http_probe_readonly` 仅放行平台已知入口/授权 Ingress/非系统 Service 且拨号期防重绑定并剥离 `Set-Cookie`、`list_wecom_targets` 与错误信息经 `MaskWebhookURL`/`sanitizeWeComNotifyError` 掩码）。sidecar 内的 `kubernetes-mcp-server` 与 `kubectl` 使用运行环境自身的 kubeconfig / in-cluster `kubea-sidecar-sa`（Helm `sidecar.rbac.mode` 默认 `none`，可显式选用 `readonly` 或 `recovery`，只有 `recovery` 包含工作负载/配置/PVC/Ingress/HPA/PDB/Velero 恢复写及 `pods/exec`；全模式严禁 Secret/ServiceAccount/RBAC/CRD/Webhook 与节点写；Chart 与生产示例 `values-prod.yaml` 均默认关闭直连，`K8S_MCP_ACCESS` 默认 `readonly`，写操作受六档权限模式 + `confirmPolicy.ts` + `bashGuard.ts` 把门）。告警分诊与定时巡检会话使用 `permission_mode=dontAsk` 并通过 `remediationPermissions.ts` 将 `allowedTools` 收敛为 27 项 kubea 只读（含 3 项个人记忆/经验只读工具）+ 14 项 `kubernetes-mcp-server` 只读 + `TASK_LIST_TOOLS` + 仅随 `X-Kubea-Remediation-Run` 开放的 4 项受控自愈工具或仅随 `X-Kubea-Schedule-Notify-Run` 开放的 `send_wecom_notification`，严格屏蔽全部 7 项交互式 `k8s_*` 写工具及 3 项记忆/经验写入工具，并自动拒绝未预批准的内置写/Bash 工具；MCP 与 `/api/agent/internal/audit` 端点启用常量时间内部令牌校验（未设 `mcp_token` 时仅放行本机回环 `IsLoopbackRemoteAddr`，非回环须持 `AdminToken`）。

## 4. 工具层（51 个 MCP 工具，Go 进程暴露）

诊断导向聚合、流式导出与受控写/自愈/三层记忆，不做 REST 1:1 映射；单工具结果 8KB 预算（`export_logs` 走流式制品/直连旁路）；描述按「何时用/参数/返回」打磨；工具清单由 `agent-sidecar/test/remediationPermissions.test.ts` 与 `web/tests/remediationModel.test.ts` 做跨栈 **52 项**全覆盖校验。

- **只读诊断、K8s 资源与受控探针（19）**：`list_active_alerts` / `get_alert_context`（聚合：告警+事件+Pod 状态+错误日志计数）/ `get_events` / `query_logs`（自动路由 Loki/VLog）/ `query_metrics`（裸 PromQL，瞬时带标签 + 区间带标签）/ `get_pod_metrics` / `get_node_metrics` / `get_workload_topology`（release→控制器→Pod）/ `get_pod_detail`（裁剪版）/ `get_pod_logs_k8s`（支持 `previous=true` 与尾部保留截断）/ `get_k8s_resource`（14 类核心 K8s 资源摘要/脱敏详情 + Deployment ReplicaSet 历史，硬禁 Secret）/ `get_secret_metadata`（仅返回 Secret 元信息、类型、不可变标记、托管标签与键名，零明文）/ `get_middleware_status` / `get_slo_status`（聚合 overview+top+slo）/ `get_sla_error_details`（状态码分布/Referer/UA/ClientIP/上游/样本明细，支持 `EmptyDomainSentinel`）/ `http_probe_readonly`（受控白名单 + `search` 片段提取 + SSRF 防护）/ `list_oom_dumps`（脱敏不返回下载链接）/ `list_crds` / `get_custom_resource`（CR 实例详情经 `RedactSensitiveCRDetail` 脱敏并保留 `secretKeyRef.key`）/ `get_inspection_snapshot`（6 域 15s 并发全景快照，8KB 裁剪且各域独立降级）。
- **主机协同探针（4）**：`list_hosts` / `probe_host` / `host_file_read`（只读；`list_hosts`/`probe_host` 同时对 `investigate`/`schedule` 开放，宿主机文件与命令仍禁止）与 `host_exec`（须经前端单次审批或禁用，自动分诊禁用；保留 6 类物理高危命令硬拦截，对 `kubectl`/`helm` 写命令及 `/etc/kubernetes/(super-)?admin.conf` 返回非阻断 `warning` + 单次审批；执行命令先分类风险再经 `SanitizeAuditText` 脱敏入库）。
- **企微通知与离线报告（2）**：`list_wecom_targets`（只读，掩码 URL）与 `send_wecom_notification`（支持 `markdown` 分块消息与自包含 CDS 4.0 `html_report` 离线 HTML 附件上传，对话模式下强制单次人工确认，定时巡检 `agent_tool` 模式下携带一次性 `X-Kubea-Schedule-Notify-Run` 令牌按单次运行 5 次上限放行并记入工具审计）。
- **交互式 K8s 受控写操作（11，仅 `AgentSessionKindChat` 按调用者实时集群+命名空间 IAM 授权开放，`investigate`/`schedule` 严格屏蔽，强制单次审批）**：`k8s_rollout_restart`（Deployment/StatefulSet/DaemonSet 滚动重启，支持 `wait_ready_seconds` 0–90s）/ `k8s_scale_workload`（Deployment/StatefulSet 扩缩容，含 HPA 冲突告警）/ `k8s_rollback_workload`（Deployment 按修订版本回滚与差异摘要）/ `k8s_delete_pod`（硬拦截 KubeZhiwei 自保护与 `oom-dump=quarantined` Pod，裸 Pod 风险提示）/ `k8s_patch_configmap`（`set_keys`/`delete_keys` + `DryRun=All` 统一 diff）/ `k8s_apply_yaml`（全文档预检硬禁 `Secret`、`Node` 与 `forbiddenApplyExactGroups`、硬禁 KubeZhiwei 自保护对象、集群级/CRD 要求 `cluster.crd.write`、`DryRun=All` + SSA `FieldManager="kubea-agent"`）/ `k8s_prepare_secret_update`（准备 OOB Secret 变更并消费已提交 `ticket_id` 返回零明文 `sha256_prefix` 回执）/ `k8s_delete_resource` / `k8s_node_operate` / `k8s_helm_rollback` / `k8s_velero_backup`。对 21 项系统命名空间与动态 `POD_NAMESPACE` 在交互式对话中放行并标注高风险红卡；对 Helm/ArgoCD/Flux 托管对象发出漂移警告。
- **受控自愈（4，仅携带分诊一次性 `X-Kubea-Remediation-Run` 令牌开放）**：`remediate_delete_pod`（L1）/ `remediate_rollout_restart`（L1）/ `remediate_scale_deployment`（L2 待批）/ `remediate_rollback_deployment`（L2 待批）。
- **三层记忆与六个 MCP 工具**见[记忆与经验 V4](api-agent-harness.md#记忆与经验-v4)。Go 在签发执行作用域前保存回合策略。停用会话仅保留平台规范，关闭六个工具。系统、共享和无人值守上下文不读取个人记忆，子代理不写记忆。
  - `personal_memory_list` 和 `personal_memory_read` 只返回本人当前可用的条目。`search_troubleshooting_experience` 与自动召回均按集群、命名空间、发布状态及有效期过滤。普通召回不计命中或续期。
  - 本人交互会话可按授权使用 `personal_memory_write` 和 `personal_memory_delete`。更正、补充和软失效须核对版本、原因和同轮证据。永久删除由本人在管理页完成。`propose_troubleshooting_experience` 只生成脱敏草稿。`plan` 模式关闭三项写工具和回合提炼。

各工具保留可选 `cluster` 入参（缺省使用会话绑定集群，传入时由 `service/agent_tools_authz.go` 的 `authorizeMCPTool` 校验多集群 RBAC）；`list_clusters` 保持移除，保留 `cluster` 字段同时保障 MCP `additionalProperties: false` schema 下历史会话续聊兼容。

Runbook/skill：`skills/*/SKILL.md`（frontmatter `name`/`description` + 操作规程），由 Go `service/agent_skill_store.go` 同步至 `<data>/claude/skills/` 供 Pi Agent 侧车运行时按需发现调用（早期 `fetch_skill` 与空目录 `env-inspection` 已退役，由 `service/json_slice_contract_test.go` 自动校验）。内置 15 个：排障/巡检核心 9 个（`alert-triage` / `gateway-routing-4xx-troubleshooting` / `slow-api-troubleshooting` / `oom-troubleshooting` / `workload-troubleshooting` / `middleware-troubleshooting` / `node-host-troubleshooting` / `crd-platform-troubleshooting` / `cluster-inspection`）+ 通用文档与前端生成 6 个（`pdf` / `docx` / `xlsx` / `pptx` / `doc-coauthoring` / `frontend-design`）。

## 5. P0 spike 验证结果

| 验证项 | 结果 |
|---|---|
| Go MCP server 协议/工具调用/鉴权/截断 | ✅ 单测覆盖（`service/agent_tools_test.go`） |
| per-query `env` 注入子进程 | ✅ 无效 key 打到 DeepSeek 真实端点返回 401（key 后缀回显证明注入生效） |
| SSE 事件翻译（init/delta/done/error） | ✅ |
| 错误分类（provider_unavailable / provider_auth_failed） | ✅ |
| 快速失败 | ✅ `CLAUDE_CODE_MAX_RETRIES=2` 后 176s→3.2s |
| SDK 终态事件时序（result 后 throw） | ✅ 已修（终态只发一次） |
| 真实 tool calling / resume 跨子进程 / compaction×thinking / json_schema 服从度 | ⏳ 需真实 LLM key，联调时验证 |
| `canUseTool` 与白名单 | ⚠️ 行为符合预期：仅 `TASK_LIST_TOOLS` 与精确只读 MCP 放入 `allowedTools` 预批准，其余工具（含 `AskUserQuestion`/`ExitPlanMode`）全部走 `PreToolUse` + `canUseTool` 本地规则路由（覆盖 `plan`/`default`/`acceptEdits`/`auto`/`dontAsk`/`bypassPermissions` 六档） |

## 6. 前后端接口契约

共注册 **97 个** `/api/agent*` 路由（见 `controller/router.go`）：
- 供应商、共享与配额管理：`GET/POST/PUT/DELETE /api/agent/providers`（支持 `?view=chat` 仅返回当前用户有权对话的可见供应商与实时配额，及 `scope=platform&view=manage` 管理员治理全量清单与 `share_summary`；支持个人 `owner_scope=personal` 与平台 `owner_scope=platform`；仅归属者/平台管理员返回掩码 `api_key`，非归属者剥离 `api_key` 与敏感 `base_url`；内置 12 项模板与单价目录随 `GET` 下发）+ `POST /api/agent/providers/fetch-models`（按显式 `owner_scope` 校验 SSRF，见 `2.2）+ `GET /api/agent/providers/share-candidates?provider_id=`（自动排除归属者本人）+ `GET/PUT /api/agent/providers/:id/sharing`（配置 `private`/`specific_users`/`all_users`、`shared_models`、总池与按人/全员配额，原子落库并剔除 `private`/`specific_users` 遗留通配规则）+ `GET /api/agent/providers/:id/usage`（分用户筛选周期用量与实时规则周期 `quota_status`/`pool_used`/`pool_limit`/`pool_period`）
- 用户偏好与全局事件流：`GET/PUT /api/agent/preferences`（个人主模型、子代理开关/模型/思考强度粘性偏好）、`GET /api/agent/events`（用户级 SSE 事件流：`run_started` / `run_updated` / `run_finished` / `quota_alert`，按 `CanPrincipalReadSession` 过滤隔离）
- 平台治理设置：`GET/PUT /api/agent/settings`（`investigate` / `investigate_fallbacks` / `investigate_enabled` / `remediation`）与 `GET/PUT /api/agent/sidecar-settings`
- `POST /api/agent/k8s/preview`（交互式 K8s 写工具及 `host_exec` 待批决策预览：`DryRun=All` Diff、Helm/ArgoCD/Flux 漂移提示、系统命名空间高风险判定与拦截原因）、`POST /api/agent/k8s/secret-changes/prepare` 与 `POST /api/agent/k8s/secret-changes/:ticketId/commit`（浏览器↔Go BFF OOB Secret 变更预检、10m 一次性 ticket 原子消费与 5m 零明文 receipt 签发，仅要求 `agent.chat` + 实时 `secret.write`，无需 `secret.value.read`）
- `POST /api/alerts/reports/:id/actions/:actionId/approve` 与 `/reject`（管理员审批/拒绝待批自愈动作，批准后同步执行 K8s 变更、45s 就绪复核与多渠道执行回执推送；多渠道分诊摘要先经 `reportSummary` 剥离围栏代码块）
- `GET /api/alerts/reports/:id/pdf`（导出完整 A4 分诊 PDF 报告，`alert.read` 只读令牌亦可访问，支持 `?include_followups=false`；由 Go `ExportReportPDF` 编译零外链 A4 浅色打印 HTML 并调用 sidecar 渲染，`Content-Type: application/pdf`、`Content-Disposition: attachment; filename*=UTF-8''...`、`X-Content-Type-Options: nosniff`、`Cache-Control: no-store`）
- `POST /api/agent/chat`（SSE：`resolved`→`init`→`message_delta`*→`step_usage`*→`subagent_start/progress/done`*→`subagent_fallback`*→`tool_call_start/result`*→`tool_confirm_request/resolved`*→`todo_update`*→`experience_proposed`*→`max_turns_paused`/`quota_exhausted`→`done`/`error`；全局 `quota_alert` 经 `GET /api/agent/events` 推送）、`GET /api/agent/chat/attach`、`POST /api/agent/chat/stop`、`GET /api/agent/chat/running`、`POST /api/agent/chat/confirm`（含 `AskUserQuestion` `answers` 透传）；body 支持 `subagent_enabled`/`subagent_follow_main`/`subagent_provider_id`/`subagent_model_id`/`subagent_effort`、`continue_from_max_turns`（在基准轮次上追加 50 轮）、`allow_model_switch`（允许异常/配额耗尽后在历史会话就地切模且不覆写个人偏好）与 `permission_mode`（`plan`/`default`/`acceptEdits`/`auto`/`dontAsk`/`bypassPermissions`，缺省 `auto`）；Go 下发 `workspace_id`（8 位 hex）与 `user_id`，sidecar 以 `<WORKSPACE_BASE>/users/<safeUserID>/<workspace_id>` 为 CLI cwd（兼容存量历史目录）
  - `allow_model_switch` 回合持久化新绑定后发送可回放的 `model_binding_committed`，随后发送 `done` 或 `max_turns_paused`。前端以该事件更新会话模型绑定。`experience_proposed` 使用签名 MCP 作用域中的回合 ID，跨副本仅向匹配的活动回合投递。
- 会话管理：`POST/GET/DELETE /api/agent/sessions`、`GET /api/agent/session/detail?id=`、`PUT /api/agent/sessions/title`、`POST /api/agent/sessions/summarize`、`POST /api/agent/sessions/:id/fork`（将告警分诊/定时巡检系统会话分叉为当前用户的私有个人会话，写入 `forked_from_session_id`，模型绑定留空并在首轮注入截断至 6KB 的父会话摘要）
  - 会话列表按更新时间降序、会话 ID 升序分页。`X-Has-More` 为 `true` 时，将 `X-Next-Before` 与可选 `X-Next-Before-Id` 原样传入 `before` 和 `before_id`。候选页经授权复核全部过滤时，服务端继续查找可见会话（每次请求最多查询 4 个候选页并共用 5 秒查询预算）：若找到可见会话，响应头以当前调用者获准查看的末条会话作为 `(X-Next-Before, X-Next-Before-Id)` 游标；若 4 个候选页或 5 秒预算内仍无可见会话且尚有更早候选记录，则返回 `data: []`、`X-Has-More: true` 与带 `asp1.` 前缀的 AES-256-GCM URL 安全加密续页游标 `X-Next-Before`（绑定当前调用者主体、1 小时 TTL、上限 2048 字节，省略 `X-Next-Before-Id`）。非法、过期、跨主体或滚动升级期间旧副本无法识别的 `asp1.` 游标返回 HTTP `400`（`before 游标无效`），前端自动复位过期游标并提供重新加载。列表项的 `updated_at_sort_key` 保留纳秒级排序精度；查询数据库失败时返回 HTTP `500`（`获取会话列表失败`）。
- Skills 与三层记忆：`GET /api/agent/skills`、`GET/PUT /api/agent/skills/file`、`PUT /api/agent/skills/enabled`、`DELETE /api/agent/skills`、`POST /api/agent/skills/upload`、`POST /api/agent/skills/install`（SSE 流式安装）。记忆路由及权限见[记忆与经验 V4](api-agent-harness.md#记忆与经验-v4)，持久化、切换策略与回归结果见实施记录。
- 排障经验：`GET/POST /api/agent/experiences` 返回带正整数 `revision` 的经验记录，新建一律为 `draft`。`PUT /api/agent/experiences/:id`、`POST /api/agent/experiences/:id/publish` 和 `POST /api/agent/experiences/:id/deprecate` 的 JSON 请求体须提供用户已审阅的 `expected_revision`，`DELETE /api/agent/experiences/:id` 通过同名查询参数传入。版本或状态冲突返回 `409`，客户端刷新后重新审阅。平台管理员持 `agent.settings.manage` 可发布草稿、废弃经验或将 `deprecated` 经验恢复发布为 `published`。
- 会话工作区文件与审计：`GET /api/agent/files/list|read|download|raw?session=&path=`（`raw` 仅放行静态资源且强制 `Content-Security-Policy: sandbox`、`X-Content-Type-Options: nosniff` 防 SVG/HTML XSS，并由 `readonlyDeniedGET` 拦截只读令牌）、`POST /api/agent/files/rename|write|upload|mkdir`、`DELETE /api/agent/files`、`GET /api/agent/audit`
- 定时巡检与报告（12 路由）：`GET/POST /api/agent/schedules`、`PUT/DELETE /api/agent/schedules/:id`、`POST /api/agent/schedules/:id/{toggle,run,reset}`、`POST /api/agent/schedules/preview-cron`、`GET /api/agent/schedules/runs`、`POST /api/agent/schedules/runs/:runId/{cancel,push}`、`GET /api/agent/schedules/runs/:runId/report`（`readonlyDeniedGET` 拦截只读令牌，强制 `Content-Security-Policy: sandbox allow-scripts allow-forms allow-popups allow-modals`、`X-Content-Type-Options: nosniff`、`Cache-Control: no-store`）
- 内部端点：`POST /api/agent/internal/audit`（sidecar→Go，未配共享 token 时仅限回环 `IsLoopbackRemoteAddr`，否则强制 Bearer 校验）、`ANY /api/agent/internal/llm-router/:turnToken/*path`（sidecar→Go 零翻译 Anthropic 路由，校验每轮随机 `turnToken` + `RouterAuthToken`）、`ANY /api/agent/mcp`（配置 `mcp_token` 时使用 `subtle.ConstantTimeCompare` 校验 Bearer；未配置 `mcp_token` 时允许本机回环 `IsLoopbackRemoteAddr`，非回环请求必须携带 `AdminToken`，见 `service/agent_service.go`；透传 `X-Kubea-Remediation-Run` 与 `X-Kubea-Schedule-Notify-Run`）
- sidecar：`POST /chat`、`POST /skills/install`、`POST /session/:id/confirm`、`DELETE /session/:id`、`GET /session/:id/messages`、`POST /internal/render/pdf`（受 `SIDECAR_TOKEN` Bearer 鉴权，基于 `python3` + WeasyPrint + 文泉驿字体并配置严禁外链的 `blocked_url_fetcher` 将自包含 A4 打印 HTML 转为 `%PDF-` 字节流，限并发 2 / 排队 4 / 25s 超时）、`GET /healthz`

前端架构（知微工作台 `/ai-assistant` + 知微治理 `/ai-settings`）：
- **样式与渲染底座**：`web/src/styles/zhiwei-tw.css` 以 Tailwind CSS v4 分层引入（跳过 `preflight.css` 兼容存量 CDS 4.0 页面）并映射 `--cds-*` 语义令牌；对话消息区（`web/src/features/zhiwei/ZhiweiThread.tsx`）采用 `@assistant-ui/react`（`ThreadPrimitive` + `useExternalStoreRuntime`），流式 Markdown 由 `StreamdownMessage`（基于 `Streamdown`）渲染并内嵌 `<MermaidDiagram>`、`<CodeBlock>` 与工作区产物拦截打开；空态与流式输出采用动态知微标志，助手气泡头部统一展示「知微助手」配 `20×20` 陶土橙 `✦` 徽标。
- **多会话状态机与实时协同**：`web/src/stores/useZhiweiStore.ts` 按 `userId` 隔离本地粘性偏好、置顶与侧栏状态，维护最多 `4` 路并行 SSE 订阅（`MAX_CONCURRENT_SSE = 4`，超出时淘汰最久非活跃后台流，Go TurnBroker 继续托管运行）并接入 `/api/agent/events` 同步后台运行态与 `quota_alert`。
- **三栏工作台与并行子代理可视化**：`web/src/views/AiAssistant.tsx` 挂载 `<ZhiweiWorkspace />`，左侧 `MissionRail` 分「运行中 / 置顶 / 全部我的诊断 / 告警分诊与定时巡检」分组检索并支持双栏对照与「定时巡检任务 / 模型与额度 / 记忆与经验 / 知微治理」入口；对话区挂载 `<LiveSubagentGrid>` 并行子代理卡片、主/子代理分步用量条、`<MaxTurnsPausedCard>`、`<QuotaExhaustedBanner>`、`<ExperienceProposalCard>`、`<TurnProcessTimeline>` 与待批 `<McpToolDecisionCard>`；底部 `ZhiweiComposer` 按「我的模型 / 共享给我 / 平台提供」分组并实时展示配额余量、思考强度、子代理开关及六档权限模式；右侧 `ZhiweiInspectorPanel`（集成于 `SplitWorkbench`）展示态势与产物。
- **嵌入式个人设置与平台治理**：工作台内嵌 `<ModelsAndQuotaPanel>`（个人 BYOK 增删改查、`ShareQuotaModal` 共享与用量分析、`SubagentPreferenceCard` 子代理默认偏好；变更后通过 `reloadProviders` 即时刷新对话选择器）与 `<MemoryAndExperiencePanel>`（个人记忆的自动记忆与整理开关、历史和冲突裁决，团队经验审阅、隔离和验证，平台规范的版本校验、恢复与清空，支持从 `ExperienceProposalCard` 直跳 `experiences` Tab）；`/ai-settings`（`web/src/views/AiSettings.tsx`）作为管理员控制面「知微治理」，管理平台级供应商、共享/用量、告警分诊降级链、受控自愈、排障经验与 Sidecar 参数。

### 6.1 Claude Agent SDK (`@anthropic-ai/claude-agent-sdk@0.3.234`) 任务与转录黑盒契约（免查 `node_modules`）
- **`TaskCreate` / `TaskUpdate` 序号契约**（`agent-sidecar/src/taskState.ts` & `web/src/lib/aiInspectorModel.ts`）：
  - CLI `0.3.234` 将旧版全量快照 `TodoWrite` 替换为增量工具 `TaskCreate({ subject, description, activeForm })` 与 `TaskUpdate({ taskId, status, subject, activeForm })`。
  - `TaskCreate` 的 `tool_result` 文本固定返回 `"Task #<N> created successfully: <subject>"`（`<N>` 为跨轮会话级自增序号 `sessionSeq`）。模型在后续轮次调用 `TaskUpdate` 时既可能传跨轮序号（`"#3"` 或 `"3"`），也可能传本轮局部序号（`"1"`..`"K"`）；因此状态机同时维护 `id`（CLI `#N`）、`sessionSeq`（跨轮序号）与 `turnSeq`（本轮 `1..K`）三元匹配，且一旦检测到模型传入 `< firstSessionSeq` 的无 `#` 局部编号，该轮自动锁定 `turnSeq` 优先。
- **Transcript JSONL `user` 消息回放契约**（`restoreSessionTodos`）：
  - CLI 转录文件中，工具执行回执同样以 `role: "user"` 消息落盘，且常在 `tool_result` 块旁伴随注入 `<system-reminder>...</system-reminder>` 文本块；判定是否为“真实用户新提问回合”（以触发清空上一轮进度）时，必须排除含 `tool_result` 或纯 `<system-reminder>` 的载体消息。
- **交互式工具与路径写入边界契约**（`agent-sidecar/src/interactiveTools.ts` & `McpToolDecisionCard.tsx`）：
  - `AskUserQuestion`、`ExitPlanMode` 与 `mcp__kubea__k8s_prepare_secret_update` 在 `dontAsk` 之外的所有权限模式（含 `bypassPermissions`）下始终进入 `canUseTool` 并渲染为内联交互卡片（`AskUserQuestion` 展示单选/多选/自定义输入表单并回填 `updatedInput.answers`；`ExitPlanMode` 渲染方案 Markdown，批准后前端自动从 `plan` 切回 `auto`；`k8s_prepare_secret_update` 渲染 `SecretUpdateDecisionForm` 经 OOB 接口直交 Go 后端并仅回填 `answers.ticket_id`，提交后立即清零 React 内存密文），绝不因 `bypassPermissions` 或 `allow_always` 静默放行。
  - 写文件路径边界除会话工作区 `cwd` 外，仅额外精确放行 `${CLAUDE_CONFIG_DIR}` 下的 `CLAUDE.md`、`plans/`（Plan 模式方案落盘）与 `memory/`（auto-memory），且越出 `cwd` 的路径在 `tool_input_delta` 中规范化为空串，不泄漏至工作区文件面板。

## 7. 配置与部署

`config.yaml` 的 `agent:` 段（enabled/sidecar_url/tokens/文件路径/预算等，见文件注释）；env 覆盖：`KUBEA_AGENT_ENABLED` / `KUBEA_AGENT_MCP_TOKEN` / `KUBEA_AGENT_SIDECAR_TOKEN` / `KUBEA_AGENT_SIDECAR_URL`。初始化：`main.go` 在 AlertPipeline 之后 `InitAgentService`（并拉起 `AgentUserEventsHub.StartSubscriber` 订阅跨副本全局事件）。

Go 与 Sidecar 默认运行参数（`config/agent_config.go` & `agent-sidecar/src/config.ts`）：
- `AgentDefaultAgentMaxTurns = 150`（交互默认 150 轮，`continue_from_max_turns` 续增 50 轮；Sidecar `AGENT_MAX_TURNS` 默认 `150`）
- `AgentDefaultAlertMaxTurns = 60`（告警分诊默认 60 轮；定时巡检默认 50 轮、上限 100 轮）
- `AgentDefaultStreamStallMs = 180000`（模型响应流停滞超时 `180s`；Sidecar `STREAM_STALL_MS` 默认 `180_000`）
- `AgentDefaultMaxConcurrentSessions = 12`（全局交互并发上限 `12`，后台自动化并发池 `max(2, globalMax/3)`；Sidecar `MAX_CONCURRENT_SESSIONS` 默认 `12`）
- `AgentDefaultPerUserMaxConcurrent = 3`（单用户交互并发上限 `3`）
- `AgentDefaultQueueTimeoutSec = 30`（并发槽位排队等待超时 `30s`）
- `AgentDefaultToolConfirmTimeoutMs = 1800000`（工具确认超时 `30m`）与 `AgentDefaultSessionIdleTTLMs = 1800000`（空闲会话回收 `30m`）

sidecar：`agent-sidecar/`（tsx 运行，`npm start`）；镜像为 **node:22-bookworm-slim**（预装 bash/kubectl/git/jq/openssh-client/sshpass/iputils-ping/dnsutils/netcat-openbsd/procps/python3 及 WeasyPrint/poppler-utils/文泉驿中文字体/Office 套件）。env：`PORT`/`SIDECAR_TOKEN`/`KUBEA_MCP_URL`/`KUBEA_MCP_TOKEN`/`KUBEA_BFF_URL`/`MAX_CONCURRENT_SESSIONS`(默认 12)/`AGENT_MAX_TURNS`(默认 150)/`STREAM_STALL_MS`(默认 180000)/`SESSION_IDLE_TTL_MS`(默认 1800000)/`K8S_MCP_ENABLED`(Helm 默认 false)/`K8S_MCP_ACCESS`(readonly/no-destructive/full，Helm 默认 `readonly`)/`BUILTIN_TOOLS_ACCESS`(full/off，默认 full)/`KUBECONFIG_PATH`/`WORKSPACE_BASE`(默认 `/app/data/workspaces`)/`CLAUDE_CONFIG_DIR`(默认 `~/.claude`；部署置 `/app/data/claude`，按用户挂载 `users/<safeUserID>` 并强制 `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1`)。单机模式共享 `kubea-data` 卷挂 `/app/data`，HA Helm 默认 `sidecarStorageMode=remote` 下由独立 `kubea-agent-sidecar`（`kubea-sidecar-sa`，`sidecar.rbac.mode` 默认 `none`，可选 `readonly` 或 `recovery`，`$sidecarClusterRoleName` 跨升级稳定）挂载 RWO PVC 并通过 `service/agent_sidecar_fs.go` 代理工作区读写；HA 数据库通过只增迁移 `store/migrations/013_*.sql` 至 `035_*.sql` 维护多用户供应商/共享/配额池/账本/偏好/会话条目/插件/制品/子代理/Watch/外部 MCP/审计归因/`host_exec` 作用域与三层记忆 V4 表。

**构建要求变化**：go.mod 升至 go 1.25（MCP go-sdk 依赖），Dockerfile builder 已升 golang:1.25-alpine。

## 8. 能力状态与演化要点

- **多租户知微台、BYOK 共享与三模混合配额（已落地）**：个人会话绝对隐私隔离（含超管）+ 系统会话 Fork；个人/受控共享/平台三级供应商 + `cost`/`weighted_tokens`/`turns`/`unlimited` 配额引擎 + Valkey Lua 原子预占 + Go 零翻译 `AgentLLMRouter`（`__kubea_main__`/`__kubea_sub__` 哨兵、步级记账、`api_key` 零出 Go 进程）；交互/后台双池并发隔离与 `/api/agent/events` 全局事件流。
- **三层记忆体系与并行只读子代理（已落地）**：Layer 1 平台 `CLAUDE.md` + Layer 2 脱敏排障经验库 + Layer 3 `user_id` 个人记忆 V4（全站 MCP 工具共 52 个）；Sidecar 通过专家 DAG 注册并调度只读子代理，结合软收敛与死循环阻断。
- **P2 告警自动诊断（已落地）**：管道首次通知钩子 → `ResolveInvestigate()` 凭据链 → worker 复用 Chat 编排（`permission_mode=dontAsk`，默认 60 轮，10m 超时，按主代理 `tool_call_start` 分段过滤子代理事件与工具前过渡旁白并收敛最终结构化报告）→ 报告按 `fingerprint+starts_at` 落盘 `investigate_reports_file`；企微渠道优先经 `RenderAlertReportPrintHTML` → Sidecar `POST /internal/render/pdf` 渲染含追问附录的 A4 PDF 文件推送（仅存在未过期 `pending_approval` 自愈动作时附加 3 行待批提醒卡，PDF 渲染失败自动回退企微 Markdown），钉钉/飞书保持摘要推送（剥离围栏代码块）+ 告警中心「AI 分诊」在线导出 PDF 与 `/ai-assistant?session=` 追问跳转。MCP server 对外 OAuth/网关前置仍待演进。
- **P4 告警受控自愈（已落地）**：窄能力 MCP 沙箱（21 项系统命名空间硬屏蔽、`auto_execution_log` 双重熔断、一次性 `X-Kubea-Remediation-Run` 令牌与 45s 就绪复核），详细领域不变量统一以 [`CONTEXT.md`](../CONTEXT.md) §2「Alert AI Triage & Guarded Auto-Remediation」为单源事实；跨栈契约由 `agent-sidecar/test/remediationPermissions.test.ts`、`web/tests/remediationModel.test.ts` 与 `web/tests/interactiveToolsContract.test.ts` 自动守护。
- **P3 写操作、OOB Secret 与 Sidecar 可选恢复权限**：Helm 默认 `sidecar.rbac.mode=none`、`K8S_MCP_ENABLED=false` 和 `K8S_MCP_ACCESS=readonly`。显式启用 `recovery` 仍排除 Secret/RBAC/CRD/Webhook/Node 写。Go MCP 写操作受六档权限模式 + **11 项**交互式 `k8s_*` Go MCP 写工具 + OOB Secret 更新（`AgentSecretOOB` + `SecretUpdateDecisionForm`）+ `DryRun=All` Diff 预览（`ToolPreviewBanner`）+ `SanitizeAuditText`/`SanitizeAuditInput` 审计脱敏；企微交互确认通道暂未开启。
- **AI 定时巡检与企微离线报告（已落地）**：15s 调度循环（`Asia/Shanghai` 默认时区与 `time/tzdata` 内置时区库、防重入、并发 2 信号量、默认 50 轮次上限 100、内置 `builtin-cluster-inspection` 任务默认关闭不可删）→ `get_inspection_snapshot` 五域全景快照 + `cluster-inspection` 手册 → 编译零外链 CDS 4.0 6-Tab SVG 离线 HTML 报告（`service/html_report_{charts,dashboard,workspace}.go`）双写至归档目录与会话工作区 → 按模式自动推送企微摘要与报告附件或经 `X-Kubea-Schedule-Notify-Run` 一次性限额令牌由模型按需调用 `send_wecom_notification` 推送。
- **eval**：`service/agent/eval/` 骨架已建（cases JSON + run.sh），待积累 10 个历史故障 case 作为回归门槛（根因命中 ≥7）。

## 9. 风险

1. 推理模型透传（`<think>` 与输出共享 `max_tokens`）：后台结构化提炼须设 `max_tokens >= 4096` 并回归 §5 清单与真实端到端测试。
2. 订阅 key 频控不可预测：对话报错+一键切换；自动诊断走降级链。
3. 每会话 ~1GiB 子进程：并发上限（`MAX_CONCURRENT_SESSIONS`）+ 空闲 TTL 回收。
4. 运行时鉴权与内部密钥姿态：控制台全站受 `middle.TokenAuth()`、`middle.RoutePolicies()`（61 项 RBAC / HA IAM 会话与 PAT / 30s `?ticket=`）与 `readonlyDeniedGET` 保护，HA 部署由 Helm 自动生成并复用 `KUBEA_SECRET_KEY`、`KUBEA_AGENT_MCP_TOKEN` 与 `KUBEA_AGENT_SIDECAR_TOKEN`（单机兼容模式配置静态 `AdminToken`；未配 `mcp_token` 时 `/api/agent/mcp` 仅允许本机回环 `IsLoopbackRemoteAddr`）。
5. sidecar 单点：宕机只影响 AI 功能；会话 transcript 依赖共享持久化卷，无持久卷时重启会丢失 SDK resume 上下文（元数据在 Go 侧不丢）。
