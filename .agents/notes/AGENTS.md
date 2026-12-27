# Agent Notes 子树指令

本目录规范由 [`README.md`](README.md) 权威定义，工作于 `.agents/notes/` 下时严格遵守以下规则：

1. **创建前强制作用域替代检查（Scoped Supersession Check）**：
   - 新增任何 Agent Note 前，必须使用 `rg` 在 `.agents/notes/` 活跃目录（`proposed/`、`implemented/`、`rejected/`）内按主题、模块路径与核心符号检索既有笔记；根目录 `.rgignore` 已自动排除 `/.agents/notes/archived/`。
   - 若新笔记替代了既有 `implemented/` 决策，须在同一次变更中按 [`kubea-archive-agent-notes`](../skills/kubea-archive-agent-notes/SKILL.md) 将旧笔记迁入 `archived/{class}/`、更新活跃文档入链并运行 `--seal`。
   - 若新笔记针对已被 `rejected/` 否决的方案重新立项，须显式引用该 `rejected/` 笔记并说明前提条件变化。

2. **严禁修改或采信 `archived/` 为现行权威**：
   - `.agents/notes/archived/` 中的笔记属于冻结历史快照，受 `archived/manifest.json` 的 LF SHA-256 封条保护；严禁编辑、重排格式、修复其内部出站链接或将其当作当前系统的权威规范引用。

3. **严格遵守双轴结构、单语中文与禁令**：
   - 仅使用 `{proposed,implemented,rejected}/{feature,bug-fix,simplification,architecture,process,testing}/yyyy-mm-dd-<english-kebab-slug>.md` 路径与闭合 6 分类（禁止 `refactor`）。
   - 严禁创建 `INDEX.md` 或 `docs/adr/`、`docs/rfc/`、`docs/rfcs/`；严禁把单次任务检查清单或 发版流水写入本目录（此类内容归属 `tasks/todo.md` 与 `tasks/plan/`）。
   - 所有新建或改动须通过 `node scripts/verify-agent-notes.mjs` 与 `node scripts/verify-doc-links.mjs`。

相关子树规则参见 `implemented/AGENTS.md`、`archived/AGENTS.md` 与根指引 [`AGENTS.md`](../../AGENTS.md)。
