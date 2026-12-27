---
name: kubea-archive-agent-notes
description: Manage KubeZhiwei Agent Notes lifecycle under .agents/notes/ including supersession checks, archiving, and SHA-256 sealing. Use when creating, auditing, or archiving Agent Notes.
---

# KubeZhiwei Agent Notes 生命周期与归档规程

管理 `.agents/notes/` 单语中文决策记录的生命周期，保证活跃区（`proposed/`、`implemented/`、`rejected/`）与不可变历史快照区（`archived/`）各自承担清晰职责。目录布局、6 个封闭分类、格式契约与条目准入标准以 [`.agents/notes/README.md`](../../notes/README.md) 与 [`.agents/notes/AGENTS.md`](../../notes/AGENTS.md) 为准。

## 1. 新增 Note 时的强制取代检查（Supersession Check）

在 `.agents/notes/proposed/`、`.agents/notes/implemented/` 或 `.agents/notes/rejected/` 新建任意 Note 前，必须先执行取代检查：

1. 扫描 `.agents/notes/implemented/` 与 `.agents/notes/proposed/` 中相关主题的活跃 Note（注意 `.rgignore` 默认忽略 `.agents/notes/archived/`；严禁把 `archived/` 当作现行约束来源）。
2. 判断新 Note 与既有活跃 Note 的关系：
   - **完全取代既有 `implemented/` Note**：写入新 Note 后，按第 3 节归档规程将旧 Note 迁入 `.agents/notes/archived/`，并在新 Note 的 `## 问题背景` 或 `## 影响与后果` 中交叉链接归档后的路径；同时更新指向旧路径的活跃文档入站链接。
   - **局部修正或补充既有 `implemented/` Note**：优先就地更新原 Note 的路径、符号、默认值或边界（遵循 `.agents/notes/implemented/AGENTS.md`，不追加变更流水账）；仅当颠覆核心决策或引入独立权衡维度时才新增 Note 并互链。
   - **重启曾被 `rejected/` 否决的方案**：必须在 `## 备选方案` 或 `## 问题背景` 中链接原 `rejected/` Note 并说明哪些前提条件已改变。

## 2. 语义保留 / 归档 / 删除判定标准

**严禁按字数、行数、创建天数或目录配额决定留存或清理。** 仅依据该 Note 对当前及后续工程改动的前瞻指导价值裁决：

| 处置 | 语义判定准则 | KubeZhiwei 校准示例 |
| :--- | :--- | :--- |
| **保留在 `implemented/`**（按需就地保鲜） | 仍承载跨模块约束、安全边界、协议陷阱或未完全下沉为静态门禁的工程权衡，后续开发者改动相关模块仍须遵守 | 1. `2026-12-27-pi-agent-sidecar-and-go-mcp-boundary.md`：Go 进程内 52 MCP 工具与无状态 Pi Agent `agent-sidecar` 凭据隔离、文本化 `ERROR:` 错误与零 RBAC 默认约束持续有效。<br>2. `2026-11-13-alert-guarded-remediation-sandbox.md`：`X-Kubea-Remediation-Run` 一次性令牌、21 项系统命名空间禁区与 25h `auto_execution_log` 双重熔断跨 Go/Sidecar/Web 三端生效。 |
| **归档至 `archived/{class}/`**（封存历史快照） | 原决策在历史节点成立，但**已失去前瞻指导作用**：① 已被更新的 `implemented/` Note 或根规范（[`CONTEXT.md`](../../../CONTEXT.md) / [`CODING_STANDARDS.md`](../../../CODING_STANDARDS.md) / [`DESIGN.md`](../../../DESIGN.md)）完整吸收并取代；② 对应子系统或机制已下线退役；③ 全部不变量已由单测/ESLint/AST 门禁机械兜底，无额外边界需向后解释 | 1. 一份记录已彻底完成且完全被 `service/json_slice_contract_test.go` 与 `agent-sidecar/test/remediationPermissions.test.ts` 锁死的一次性退役记录（如示例路径 `implemented/process/2026-xx-xx-legacy-migration.md`）。<br>2. 已被新方案整体替换的旧架构 Note，在确认新 Note 生效且无独立活跃约束残留后封存留档。 |
| **直接删除**（不进 `archived/`） | 仅存在于未合并或已放弃的 `proposed/` 草稿、空白占位文件，或内容与既有规范/Note 完全重复且不具备独立决策教训（有价值的失败教训应补全 `## 备选方案` 后按 `Status: rejected — <原因>` 保留在 `rejected/`） | 1. 从未实施且无复用经验的废弃提案草稿（如示例路径 `proposed/feature/2026-xx-xx-abandoned-draft.md`）。<br>2. 仅复述 [`CODING_STANDARDS.md`](../../../CODING_STANDARDS.md) 或 [`web/eslint.config.js`](../../../web/eslint.config.js) 既有规则、无独立权衡过程的重复文档。 |

## 3. 归档执行步骤（Strict Seal Workflow）

仅允许将 `.agents/notes/implemented/` 下的 Note 迁入 `.agents/notes/archived/`；严禁新建文件直接落入 `archived/`，也严禁改动已在 `.agents/notes/archived/manifest.json` 封存的既有历史文件（详见 `.agents/notes/archived/AGENTS.md`）。

1. **移动文件**：将待归档文件从 `.agents/notes/implemented/{class}/yyyy-mm-dd-<slug>.md` 移动到 `.agents/notes/archived/{class}/yyyy-mm-dd-<slug>.md`（保持文件名与 `{class}` 分类不变）。
2. **仅做最小头部插入**：保持第 1 行 `# Agent Note: <标题>`、第 2 行空行、第 3 行 `Status: implemented` 不变；在第 3 行正下方插入第 4 行 `Archived: YYYY-MM-DD`（日期不早于文件名日期）和第 5 行空行。**禁止改写正文段落、重排标题或“顺手修复”归档文件内部的出站链接。**
3. **修复活跃文档中的入站链接**：检索仓库根文档、`docs/agents/`、`.agents/notes/{proposed,implemented,rejected}/` 与 `.agents/skills/` 中指向旧 `implemented/{class}/...` 路径的引用，更新为新 `archived/{class}/...` 路径或取代它的新 Note 路径。
4. **计算并写入不可变 SHA-256 封条**：运行封存命令：

```powershell
node scripts/verify-agent-notes.mjs --seal
```

`--seal` 会先校验 `archived/manifest.json` 中全部既有条目在磁盘上是否存在且 LF 归一化 UTF-8 SHA-256 未被篡改（若有篡改或缺失立即拒绝覆盖），再按字典序追加新归档文件的哈希。

## 4. 校验命令（归档或清理后必跑）

```powershell
node scripts/verify-agent-notes.mjs
node scripts/verify-doc-links.mjs
```

- [`scripts/verify-agent-notes.mjs`](../../../scripts/verify-agent-notes.mjs)：校验目录结构、标题与必需 H2 章节、禁用章名、所有已封存文件哈希完整性，并确认 `archived/` 下无未封存文件。
- [`scripts/verify-doc-links.mjs`](../../../scripts/verify-doc-links.mjs)：跳过 `archived/*/*.md` 自身作为链接源，同时校验活跃文档与技能文件中所有相对链接（含指向 `archived/` 的入站链接）真实存在。
