---
name: kubea-prose-and-cot-hygiene
description: Enforce KubeZhiwei documentation layering, present-tense contract prose, and zero CoT/review-turn leakage. Use when writing or reviewing docs, notes, skills, or comments.
---

# KubeZhiwei 工程文本精度与思维链防泄漏规范

统一约束 KubeZhiwei 文档、Agent Notes、工程 Skills 与非平凡代码注释的归属边界与行文密度，确保仓库文本只表达当前真实契约、可验证事实与不可妥协的安全边界。

## 1. 一条事实一处归属（One Home Per Fact）

每类工程事实只在一个权威层维护；其余文档通过相对链接引用，不跨层全文复刻：

| 事实类别 | 唯一权威归属 | 链接 / 边界 |
| :--- | :--- | :--- |
| 构建测试命令、仓库导航、交卷双轴门禁 | 根目录引导文件 | [`AGENTS.md`](../../../AGENTS.md)（严格 `<= 120` 行 / `<= 9,000` 字符） |
| 静态工具无法替代的代码审查判断准则 | 工程审查标准 | [`CODING_STANDARDS.md`](../../../CODING_STANDARDS.md) |
| 业务与领域核心不变量（SLA、告警自愈、CRD 脱敏、Grafana/APM、认证与信封） | 领域上下文权威 | [`CONTEXT.md`](../../../CONTEXT.md) |
| 前端视觉令牌、Surface 阶梯、1-Border Rule 与四大页面范式 | 前端设计规范 | [`DESIGN.md`](../../../DESIGN.md) |
| AI Sidecar、51 MCP 工具、Pi Agent 引擎与知微台接口 | AI 架构设计文档 | [`docs/ai-agent-design.md`](../../../docs/ai-agent-design.md) |
| 跨模块架构决策、提案、否决方案与简化提案（含备选方案权衡） | `.agents/notes/` | [`.agents/notes/README.md`](../../notes/README.md)（严禁建 `INDEX.md` 或 `docs/adr/`） |
| 面向编码代理的可复用工程作业流 | `.agents/skills/` | 通过 `--sync` 单向映射至 `.claude/skills/` 薄存根 |
| AI 诊断侧车运行时业务排障与办公/前端手册 | 仓库根目录 `skills/*/SKILL.md` | 随镜像同步至容器 `<data>/claude/skills/`，与 `.agents/skills/` 严格隔离 |
| 静态检查之外的跨会话运行时排坑教训 | 教训备忘录 | `tasks/lessons.md`（严格 `<= 120` 行 / `<= 5,000` 字符） |
| 单任务实施清单与发版核验记录 | 任务计划与索引 | `tasks/plan/<日期>-<主题>.md` + `tasks/todo.md` |

## 2. 现时态契约写法（Present-Tense Contract Prose）

- **活跃文档描述当前现实**：[`AGENTS.md`](../../../AGENTS.md)、[`CONTEXT.md`](../../../CONTEXT.md)、[`DESIGN.md`](../../../DESIGN.md)、[`CODING_STANDARDS.md`](../../../CODING_STANDARDS.md)、`.agents/notes/implemented/`、`.agents/skills/` 与代码注释一律用现在时直接陈述系统当前的约束、路径、默认值与不变量。
- **就地刷新而非追加历史**：当代码改变了符号、路径、默认值或行为时，直接原位更新对应的 `implemented/` Note 或权威文档；禁止在活跃 Note 或注释末尾追加时间线式修改记录（`implemented/` 契约亦明确禁止出现 `## 方案提案`、`## 实施计划`、`## 迁移计划`、`## 验收标准`）。
- **单语中文 + 精确英文标识**：`.agents/notes/` 与新增工程文档采用单一中文撰写，符号名、文件名、CLI 命令与协议字段保留原样英文标识，禁止生成 `.zh.md` / `.i18n.yaml` 多语冗余副本。

## 3. 清除思维链（CoT）与评审过程泄漏

合入或评审任何注释、docstring、Agent Note、Skill 或根文档前，逐项清除以下过程残留：

| 泄漏模式 | 禁用写法示例 | 改写方向（现时态 + 事实边界） |
| :--- | :--- | :--- |
| 变更过程与时间差叙事 | `此前是`、`之前采用`、`不再`、`已从 X 改为 Y` | 直接陈述当前实现（仅当代码仍保留运行时兼容别名如 `/api/k8s/coroot/*` 时，说明当前保留原因与拦截方式） |
| 评审轮次与草稿回指 | `审查意见第 N 条`、`评审意见 #N`、`decision N`、`按上述方案`、`见第 3.2 节草稿`、`未提交草稿节号`、`Phase 1/Wave 2` | 删除回指，直接写出具体技术条件与对应文件路径 |
| 复述控制流与废话填充 | `// 遍历切片并追加到 out`、`// 如果 err != nil 返回错误`、`需要注意的是`、`为了更好地支持`、`适当优化` | 删掉复述型注释；只注释非显而易见的 *Why*（如死锁顺序、协议坑、兼容约束） |

## 4. 精度与可验证链接纪律

- **保留高信号要素**：严禁为了“精简字数”删除真实的 Go/TS 符号名（如 `RedactSensitiveCRDetail`、`IsLoopbackRemoteAddr`、`EmptyDomainSentinel`）、精确数值上限（如 `60m`、`5/h`、`8192` 字节、`21` 项系统命名空间）与否定/失败保护边界（“未配 `mcp_token` 时非回环请求强制回退校验 `AdminToken`”）。
- **防止相对链接触发门禁误报**：在所有受 [`scripts/verify-doc-links.mjs`](../../../scripts/verify-doc-links.mjs) 校验的文档中，真实文件使用合法相对路径（如 `../../../CONTEXT.md`、`../../notes/README.md`）；**任何示例性占位路径（如 `proposed/simplification/yyyy-mm-dd-<slug>.md` 或 `tasks/plan/<日期>-<主题>.md`）必须纯用反引号或代码块包裹，绝不能写成裸 `[示例](placeholder.md)` Markdown 链接**。
- **落地前自检**：确认换行符为 LF（`\n`）、无空话废话后，运行 `node scripts/verify-doc-links.mjs` 与 `node scripts/verify-agent-notes.mjs` 验证通过。
