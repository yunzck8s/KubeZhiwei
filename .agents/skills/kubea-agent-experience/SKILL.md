---
name: kubea-agent-experience
description: Design KubeZhiwei Go MCP tools and runtime container skills (skills/*/SKILL.md) with stateless HA, RBAC, and cross-stack contracts. Use when editing MCP tools or runtime skills.
---

# KubeZhiwei MCP 工具与运行时技能设计规程

专门约束 KubeZhiwei AI 诊断与受控运维链路的两类运行时资产：Go 进程内暴露的 51 个 MCP 工具（[`service/agent_tools.go`](../../../service/agent_tools.go)、[`service/agent_tools_extra.go`](../../../service/agent_tools_extra.go)、[`service/agent_tools_deep_triage.go`](../../../service/agent_tools_deep_triage.go)、[`service/agent_tools_k8s_resource.go`](../../../service/agent_tools_k8s_resource.go)、`service/agent_tools_k8s_phase4.go`、[`service/agent_tools_log_export.go`](../../../service/agent_tools_log_export.go)、[`service/agent_tools_http_probe.go`](../../../service/agent_tools_http_probe.go)、[`service/agent_tools_host.go`](../../../service/agent_tools_host.go)、[`service/agent_tools_notify.go`](../../../service/agent_tools_notify.go)、[`service/agent_tools_inspection.go`](../../../service/agent_tools_inspection.go)、[`service/agent_tools_remediation.go`](../../../service/agent_tools_remediation.go)、[`service/agent_tools_memory.go`](../../../service/agent_tools_memory.go) 与交互式 K8s 写/Secret 带外模块 `service/agent_tools_k8s_write*.go`、`service/agent_secret_oob.go`、`service/audit_sanitize.go`）与随镜像同步的 15 个容器运行时技能（`skills/*/SKILL.md`）。架构全貌见 [`docs/ai-agent-design.md`](../../../docs/ai-agent-design.md)。

**目录边界**：仓库根 `skills/*/SKILL.md` 经 [`service/agent_skill_store.go`](../../../service/agent_skill_store.go) 启动同步至 `<data>/claude/skills/` 供 Pi Agent 侧车运行时加载；`.agents/skills/` 仅服务仓库开发代理，严禁混放。

## 1. Go MCP 工具设计契约（51 个工具）

1. **诊断聚合、流式导出与写态隔离分层**：
   - **31 项只读工具**：24 项诊断/K8s 资源与受控探针（含 `get_secret_metadata` 仅返回 Secret 元信息与键名、绝不返回明文值，以及 `list_namespaces`、`query_namespace_metrics`、`k8s_helm_list`、`k8s_velero_list`）+ `list_hosts` / `probe_host`（`host.read`）/ `host_file_read`（含敏感路径封禁与主机审计）+ `list_wecom_targets` + 3 项三层记忆检索（`personal_memory_list`、`personal_memory_read`、`search_troubleshooting_experience`）。
   - **1 项交互式流式日志导出工具**（`export_logs`）：绕过 8 KiB 返回预算，将 `unified`（`log.read` + 多命名空间 DSL）或 `k8s_pod`（`pod.log.read`）日志直接流式写入独立配额存储桶（单文件 `32 MiB` / 单会话 `200 MiB` / `7d` TTL，超时 `3m`，上限 `100,000` 行，支持可选 `redact` 经 `SanitizeAuditText` 脱敏），仅向模型返回 `< 1 KiB` 清单 JSON（由专用票据下载路由 `/api/agent/sessions/:id/log-exports/:refId/download` 提供下载）；HA 且 S3/RustFS 不可用时禁止落 Pod 本地盘，`unified` 降级返回 `download_mode: "live_export"` 描述符；严格限交互式对话（排除 `investigate` / `schedule` / `watch`）。
   - **3 项交互式记忆与经验提案工具**（`personal_memory_write`、`personal_memory_delete`、`propose_troubleshooting_experience`）：仅交互式对话开放，`plan` 模式、`ReadOnlyCeiling` 与无人值守 `investigate` / `schedule` / `watch`（`dontAsk`）严格禁止。
   - **11 项交互式 K8s 写工具**（`k8s_rollout_restart`、`k8s_scale_workload`、`k8s_rollback_workload`、`k8s_delete_pod`、`k8s_patch_configmap`、`k8s_apply_yaml`、`k8s_prepare_secret_update`、`k8s_delete_resource`、`k8s_node_operate`、`k8s_helm_rollback`、`k8s_velero_backup`）：仅在交互式对话（`AgentSessionKindChat`）下按调用者实时集群+命名空间 IAM 权限开放，且严禁放入 Sidecar 只读 `allowedTools`；无人值守 `AgentSessionKindInvestigate` / `AgentSessionKindSchedule` / `watch`（`dontAsk`）及 `plan` / `ReadOnlyCeiling` 严格屏蔽全部 11 项。
   - **1 项主机命令工具**（`host_exec`）、**1 项通知工具**（`send_wecom_notification`，对话需单次审批；定时巡检凭 `X-Kubea-Schedule-Notify-Run` 限 5 次/轮）与 **4 项受控自愈工具**（`remediate_*`，仅凭 `X-Kubea-Remediation-Run` 放行）。
2. **命名与「何时用 / 参数 / 返回」描述**：
   - 使用清晰的 `snake_case` 动宾命名（`list_*`、`get_*`、`query_*`、`probe_*`、`host_*`、`send_*`、`remediate_*`、`k8s_*`）。
   - `mcp.Tool.Description` 写明适用场景、返回概要与截断边界；入参 struct 字段通过 `jsonschema:"..."` 写清格式、默认值与范围。
3. **错误一律文本化前缀 `ERROR:`**：
   - 所有工具失败分支必须调用 `agentToolError(...)`（同时置位 `IsError: true` 且 `Content` 文本以 `"ERROR: "` 开头），避免兼容端点忽略协议层 `is_error`。
4. **无状态 HA、并发安全与 HMAC 作用域授权**：
   - [`service/agent_service.go`](../../../service/agent_service.go) 的 `newAgentMCPHTTPHandler` 必须启用 `&mcp.StreamableHTTPOptions{Stateless: true}`（由 `TestAgentMCPStatelessAcrossHAReplicas` 保护），严禁依赖单 Pod 内存 `Mcp-Session-Id`；[`service/agent_tools_authz.go`](../../../service/agent_tools_authz.go) 与 `service/agent_tools_k8s_write_authz.go` 校验每轮 `X-Kubea-MCP-Scope` HMAC 签名并按实时 `Principal` 授权（`k8s_apply_yaml` 含集群级/CRD 文档时额外要求 `cluster.crd.write`）。Handler 禁止读写未加锁的可变状态，外部 I/O 绑定有界超时 `context.Context`。
5. **8KB 体积预算、全角色脱敏、`host_exec` 分级审查与零 RBAC Sidecar**：
   - 成功返回值（`export_logs` 流式下载清单除外）统一经 `s.toolResult(v)` 序列化输出，受 `ToolResultMaxBytes`（默认 `8192` 字节）约束：数组二分法裁剪输出合法 JSON `{truncated: true, total, shown, items, hint}`；`get_k8s_resource`（ConfigMap/Env）与 `get_custom_resource` 在 AI MCP 路径对全部角色（含超级管理员）统一脱敏敏感字段，防止明文密钥发往外部大模型；返回对象前经 `trimPodForAgent`、`RedactSensitiveCRDetail`（[`service/crd_redact.go`](../../../service/crd_redact.go)）与 `WithoutDownloadURL` 裁剪脱敏。
   - **交互式 K8s 写与 Dry-Run 预览**：11 项 `k8s_*` 写工具、`send_wecom_notification` 与写态 `kubernetes-mcp-server` / `Bash` 强制单次审批（禁止 `allow_always`）；前端决策卡片经 `POST /api/agent/k8s/preview` 获取 `DryRun=All` Diff、Helm/ArgoCD/Flux 托管漂移提示（`detectManagedByDrift`）与系统命名空间（21 项 + 动态 `POD_NAMESPACE`）高风险标注；硬拦截 KubeZhiwei 自保护对象（`isProtectedKubeaLabels` / `isSelfProtectedKubeaObject`）、`oom-dump=quarantined` 隔离 Pod 及 `k8s_apply_yaml` / `k8s_delete_resource` 内的 `Secret`、`Node` 与 `forbiddenApplyExactGroups`（`k8s_node_operate` 禁用 `NoExecute` 污点且永不删除 Node）；全部 K8s 写操作直写 `audit_platform_logs` 并注入 `kubea.io/{actor,via-agent,session-id,turn-id}` 非 PII 注解（保留 `FieldManager: "kubea-agent"`）。
   - **`host_exec` 双端 `mvdan/sh` AST 与防 TOCTOU 票据**：Go（`mvdan.cc/sh/v3`）与 Pi Sidecar（`sh-syntax` WASM）共用黄金测试集实施 Tier 0–3 正向白名单分级审查（复合命令取 `max(tier)`，未识别/动态命令 Fail-Closed 落入 Tier 2，`grayzone-classifier` 仅允许维持或升级，Tier 3 双端硬拦截）。平台 `host_exec_tier0_policy` 默认 `auto_approve`（`auto` 模式下经双端 AST 校验的 Tier 0 只读命令免弹窗自动执行），支持切换 `session_once`（`RedisKeyAgentHostExecTier0Session`）或 `always_ask`。Tier 1/2 强制单次审批并禁止 `allow_always`：`publishWithCursor` 在持锁外计算规范 `(host.ID, command_sha256)` 存入 `PendingConfirmMeta`（`restorePendingToolMeta` 逐字段拷贝），`confirmToolLocal` 在 `ConfirmToolAt` 前单次签发 `RedisKeyAgentHostExecApproval`（5m TTL，失败即 `DEL` 回滚），`toolHostExec` 通过 `X-Kubea-Tool-Use-Id` 原子 `GETDEL`/Lua CAS 校验 6 元组 `(user_id, session_id, turn_id, tool_use_id, host.ID, command_sha256)`；同时叠加强制 `HostScope`（默认排除控制面）、每主机可选 `readonly_credential_id`、单用户并发 2 / 频控 20 次每分钟 / 超时封顶 60s 以及输出 `SanitizeAuditText` 脱敏。
   - **OOB Secret 更新与零明文审计**：`k8s_prepare_secret_update` 列入 `INTERACTIVE_USER_TOOLS`（`bypassPermissions` 下仍强制弹窗），由浏览器经 `POST /api/agent/k8s/secret-changes/prepare` 与 `/:ticketId/commit` 直交 Go BFF，`AgentSecretOOB`（Valkey `GETDEL` / 内存互斥锁，键名由 [`store/redis_keys.go`](../../../store/redis_keys.go) `RedisKeyAgentSecretTicket` / `RedisKeyAgentSecretReceipt` 生成）原子消费 10m ticket 并写入 5m 零明文 receipt（仅含键名与 `sha256_prefix`），确认载荷仅回填 `answers.ticket_id`。`SanitizeAuditText` / `SanitizeAuditInput` 在 [`service/host_audit.go`](../../../service/host_audit.go)（先风险分类再脱敏）与 [`service/agent_audit.go`](../../../service/agent_audit.go) 落盘前自动擦除凭证；所有内部回调与 MCP 审计依赖已验签 `X-Kubea-MCP-Scope` v2 与实时 `Principal`，绝不信任请求体自报身份。
   - **Go-MCP-Only 零 RBAC Sidecar 默认契约**：Helm Chart `sidecar.rbac.mode` 默认 `"none"`（不创建 Sidecar `ClusterRole`/`ClusterRoleBinding`，Pod 置 `automountServiceAccountToken: false`，强制 `K8S_MCP_ENABLED="false"`，`sidecar.settings.k8sMcpEnabled` 默认 `false`、`k8sMcpAccess` 默认 `"readonly"`）；显式切换 `"readonly"`（纯只读）或 `"recovery"`（核心工作负载/配置/PVC/Ingress/HPA/PDB/Velero 恢复写与 `pods/exec`）时，`$sidecarClusterRoleName` 跨升级稳定且全模式严格排除 `secrets`/`serviceaccounts`/`roles`/`rolebindings`/`clusterroles`/`clusterrolebindings`/`customresourcedefinitions`/`mutatingwebhookconfigurations`/`validatingwebhookconfigurations` 与节点写。Sidecar 本地 `Bash`、`!` 直通终端与遗留 `kubernetes-mcp-server` 仅对持有 `agent.shell.exec` 的超级管理员开放。
6. **可选 `cluster` 入参与多集群 RBAC 授权**：
   - 各工具保留 `Cluster string`（`json:"cluster,omitempty"`），缺省使用会话绑定集群，传入时由 `authorizeMCPTool` 校验目标集群读/写权限（`list_clusters` 保持移除，保留可选字段同时保障 MCP `additionalProperties: false` 下历史会话 `resume` 兼容）。
7. **跨栈工具清单与权限一致性**：
   - 51 个工具必须与 [`agent-sidecar/src/remediationPermissions.ts`](../../../agent-sidecar/src/remediationPermissions.ts)（`KUBEA_MCP_READONLY_TOOLS` 31 项 + `KUBEA_MCP_INTERACTIVE_READONLY_TOOLS` 1 项 `export_logs` + `KUBEA_MCP_MEMORY_WRITE_TOOLS` 3 项 + `KUBEA_MCP_K8S_WRITE_TOOLS` 11 项 + `KUBEA_MCP_REMEDIATION_TOOLS` 4 项 + `KUBEA_MCP_NOTIFY_TOOLS` 1 项 + `mcp__kubea__host_exec` 1 项）及 [`web/src/lib/toolLabel.ts`](../../../web/src/lib/toolLabel.ts) 严格对齐；严禁把 `k8s_*` 写工具、`host_exec`、`send_wecom_notification` 或 `remediate_*` 放入只读白名单，也绝不恢复已退役的 `fetch_skill`。

## 2. 容器运行时技能契约（15 个 `skills/*/SKILL.md`）

1. **渐进式披露 Frontmatter**：[`service/agent_skills.go`](../../../service/agent_skills.go) 解析 `skills/<name>/SKILL.md` 头部 `name` 与 `description`，并由 [`service/json_slice_contract_test.go`](../../../service/json_slice_contract_test.go) 的 `TestBuiltinSkillsFrontmatterAndNoRetiredFetchSkill` 强校验：`name` 必须与目录名完全一致，`description` 精炼说明触发条件，禁止空目录或 `fetch_skill` 引用。
2. **分类、正文结构与安全红线**：
   - 8 个运维诊断与巡检技能（`alert-triage`、`gateway-routing-4xx-troubleshooting`、`slow-api-troubleshooting`、`oom-troubleshooting`、`workload-troubleshooting`、`node-host-troubleshooting`、`crd-platform-troubleshooting`、`cluster-inspection`）与 6 个办公文档/前端技能（`pdf`、`docx`、`xlsx`、`pptx`、`doc-coauthoring`、`frontend-design`）；调整内置技能能力或产物要求时，同步核对 [`agent-sidecar/src/chatScope.ts`](../../../agent-sidecar/src/chatScope.ts) 提示词约束，避免相互矛盾。
   - 诊断与巡检手册保持 `## Goal` / `## Workflow` / `## Synthesize Findings` / `## Recommended Remediation Steps` 结构，区分「已确认事实」与「推断」。

## 3. 必跑跨栈契约测试

修改任意 `service/agent_*.go`、`agent-sidecar/src/` 权限/交互模块、`web/src/lib/{remediation,toolLabel}` 或 `skills/*/SKILL.md` 后，必须跑通以下校验：

1. [`web/tests/remediationModel.test.ts`](../../../web/tests/remediationModel.test.ts)（51 工具清单与 21 系统命名空间 Go↔Web 一致性）
2. [`agent-sidecar/test/remediationPermissions.test.ts`](../../../agent-sidecar/test/remediationPermissions.test.ts)（51 工具清单 Go↔Sidecar 一致性、`X-Kubea-Remediation-Run` / `X-Kubea-Schedule-Notify-Run` 门控与 Helm Sidecar RBAC 对齐）
3. [`web/tests/interactiveToolsContract.test.ts`](../../../web/tests/interactiveToolsContract.test.ts)（交互式工具集与前端一致性）

```powershell
go test -v ./service -run "TestAgent|TestJSONSlices|TestBuiltinSkills|TestClassifyAudit|TestSanitizeAudit"
npm --prefix agent-sidecar test
Push-Location web
try { node --test tests/remediationModel.test.ts tests/interactiveToolsContract.test.ts tests/toolDecisionPolicy.test.ts } finally { Pop-Location }
```
