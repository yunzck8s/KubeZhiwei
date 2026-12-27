---
name: kubea-find-simplifications
description: Find evidence-backed simplifications, dead code, and giant-file splits while protecting KubeZhiwei invariants. Use when auditing complexity or proposing refactors.
---

# KubeZhiwei 代码简化与重构发现规程

以全栈调用检索与代码事实为依据，识别可安全清理的复杂度与巨型文件拆分机会，同时严守 KubeZhiwei 不可简化掉的领域与安全不变量。

## 1. 证据先行（Evidence-Backed Discovery）

任何简化或删除建议必须附带：
1. 精确 `file:line` 位置；
2. 跨后端/前端/Sidecar/测试的 `rg` 引用检索结果（证明零调用或重复模式）；
3. 等价性说明（确认删除或合并后不改变边界行为与序列化契约）。

## 2. 五类简化目标

1. **死代码与孤儿路径**：零调用的导出/非导出函数、废弃配置字段、无路由挂载的旧处理器或未使用的前端辅助函数（联动排查 `controller/`、`service/`、`middle/`、`web/src/`、`agent-sidecar/src/`、`scripts/`）。
2. **投机性抽象**：仅有唯一实现且无测试替身价值的接口、透传包装 struct 或过度分层工厂函数（注：为注入 `fake.NewSimpleClientset()` 而使用 `kubernetes.Interface` 属于有效可测抽象，予以保留）。
3. **过时兼容垫片**：确认已完成全量切换且线上与持久化数据不再依赖的过渡分支（清理前必须核对 [`CONTEXT.md`](../../../CONTEXT.md) 与 `tasks/lessons.md`）。
4. **重复逻辑**：结构一致的校验、格式化、ClickHouse 条件拼接或列表页工具栏/状态计数逻辑，优先收拢为单辅助函数或表驱动映射（对照 [`CODING_STANDARDS.md`](../../../CODING_STANDARDS.md) 与 [`DESIGN.md`](../../../DESIGN.md)）。
5. **巨型文件拆分候选**：核查 [`scripts/max-lines-baseline.json`](../../../scripts/max-lines-baseline.json) 中登记的 1,000 行以上基线文件（如 `web/src/views/Sla.tsx`、`service/grafana_query_service.go`、`service/apm_world_builder.go`、`service/apm_traces_ch.go`、`service/grafana_normalizer.go`、`service/vm_middleware.go`、`service/agent_remediation.go`），优先按领域内聚边界拆出可单测的纯 `.ts` 模型或同包 Go 子文件，压低 [`scripts/check-file-lines.mjs`](../../../scripts/check-file-lines.mjs) 基线水位。

## 3. 禁止误删或误合并的 KubeZhiwei 不变量（Guardrails）

看似“多余”却属于硬性契约的设计，**严禁**作为简化对象清理：

1. **MCP 工具可选 `cluster` 入参**：[`service/agent_tools.go`](../../../service/agent_tools.go) 与 [`service/agent_tools_extra.go`](../../../service/agent_tools_extra.go) 中保留可选 `Cluster string`（`json:"cluster,omitempty"`），缺省使用会话绑定集群，传入时经 `authorizeMCPTool` 做多集群 RBAC 校验，并保障 MCP `additionalProperties: false` 下历史会话 `resume` 兼容（由 [`service/agent_tools_test.go`](../../../service/agent_tools_test.go) 断言保护）。
2. **`EmptyDomainSentinel`（`"__EMPTY__"`）与 `""`（`ALL_DOMAINS_KEY`）**：见 [`CONTEXT.md`](../../../CONTEXT.md) §1，空串表示跨全部入口聚合，`__EMPTY__` 表示精确筛选宿主机空域名行（`domain = ''`），两者语义正交不可合并。
3. **三个历史 API 响应信封例外**：见 [`CONTEXT.md`](../../../CONTEXT.md) §4（`GET /api/k8s/node/list` 返回 `{"nodes":[...]}` 且过滤污点节点、`GET /api/k8s/version` 返回字符串 `data`、`GET /api/k8s/ingress` 返回布尔 `data`），以及 `/api/v1/{traces,profiles}` 与 `/api/agent/files/raw` 的原始负载输出。
4. **路径沙箱与 Fail-Closed 安全防线**：
   - 会话工作区双层收敛与防符号链接逃逸：`resolveWorkspace` + `evalUnderRoot`（`filepath.EvalSymlinks` 根前缀校验）与 `StreamWorkspaceTarGz` 跳过符号链接（[`service/agent_files.go`](../../../service/agent_files.go)）。
   - 只读与内部鉴权边界：`middle.TokenAuth()`、`readonlyDeniedGET` 原始路径与 `c.FullPath()` 双匹配（[`middle/token_auth.go`](../../../middle/token_auth.go)）、`AgentService.checkToken`（`subtle.ConstantTimeCompare` + `IsLoopbackRemoteAddr` + `AdminToken` 兜底，[`service/agent_service.go`](../../../service/agent_service.go)）、`RedactSensitiveCRDetail`（[`service/crd_redact.go`](../../../service/crd_redact.go)）、`forbiddenNonCRDExactGroups`（[`service/crd_service.go`](../../../service/crd_service.go)）与 `forbiddenApplyExactGroups`（[`service/apply_service.go`](../../../service/apply_service.go)）。
5. **前端 AST 与交互保底写法**：[`web/eslint.config.js`](../../../web/eslint.config.js) 强制的模式（如 `<ReadonlyDisabled>` 内 `disabled={!cond || undefined}`、IME `isComposing || keyCode === 229`、`.toSorted()`）、共用视图容器 `key={tab}`，以及 `tasks/lessons.md` §5 要求保留的独立交互参数（如日志行内上下文与深度上下文各自配置行数）。

## 4. 结论输出方式

- **小型安全清理**（单模块内无歧义死代码或局部去重）：直接清理并运行对应单测 + `node scripts/check-file-lines.mjs`；若缩小了 [`scripts/max-lines-baseline.json`](../../../scripts/max-lines-baseline.json) 中的文件行数，同步下调对应基线值。
- **跨模块或需权衡的重构建议**：按 [`.agents/notes/README.md`](../../notes/README.md) 规范编写提案 Note（落盘在 `.agents/notes/proposed/simplification/yyyy-mm-dd-<english-kebab-slug>.md`，包含 `## 问题背景`、`## 方案提案`、`## 备选方案`、`## 验收标准`、`## 风险与代价`），并用 `node scripts/verify-agent-notes.mjs` 与 `node scripts/verify-doc-links.mjs` 校验格式与链接。
