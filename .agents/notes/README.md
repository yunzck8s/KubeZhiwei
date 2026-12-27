# Agent Notes 决策记忆规范

`.agents/notes/` 用于在 KubeZhiwei 仓库中沉淀**跨任务持续生效的工程决策、架构权衡与明确否决的方案记录**。所有 Agent Notes 与本目录规范均采用**单语中文 `.md`**（不维护 `.zh.md` / `.i18n.yaml` 双语三元组），使用 UTF-8 编码与 LF 换行。

## 1. 双轴目录布局与命名规则

目录按「生命周期状态轴 × 决策分类轴」两维组织：

```text
.agents/notes/
├── README.md
├── AGENTS.md
├── proposed/{feature,bug-fix,simplification,architecture,process,testing}/yyyy-mm-dd-<english-kebab-slug>.md
├── implemented/
│   ├── AGENTS.md
│   └── {feature,bug-fix,simplification,architecture,process,testing}/yyyy-mm-dd-<english-kebab-slug>.md
├── rejected/{feature,bug-fix,simplification,architecture,process,testing}/yyyy-mm-dd-<english-kebab-slug>.md
└── archived/
    ├── AGENTS.md
    ├── manifest.json
    └── {feature,bug-fix,simplification,architecture,process,testing}/yyyy-mm-dd-<english-kebab-slug>.md
```

- **文件名约束**：必须匹配 `^\d{4}-\d{2}-\d{2}-[a-z0-9][a-z0-9-]*\.md$`，日期前缀为合法公历日期（`YYYY-MM-DD`），slug 使用英文小写 kebab-case。
- **闭合 6 分类（Closed Classes）**：仅允许以下 6 个分类目录，**刻意排除 `refactor`**：
  - `feature`：跨模块业务能力或交互范式决策
  - `bug-fix`：根因复杂、需长期防御契约的缺陷治理决策
  - `simplification`：消除冗余抽象、兼容垫片或巨型文件拆解决策
  - `architecture`：系统边界、安全模型、数据流与持久化事实源决策
  - `process`：研发流程、Harness 门禁与工具链协作规范
  - `testing`：跨栈契约测试、冒烟验证或回归门槛策略
  - *为何排除 `refactor`*：重构是实现手段而非决策目的；涉及系统结构或接口边界改变归入 `architecture`，旨在消减复杂度与死代码归入 `simplification`。
- **禁止集中索引与旧式决策目录**：
  - 严禁在 `.agents/notes/` 下创建集中式 `INDEX.md`（日常检索依赖目录结构与 `rg`，根目录 [`.rgignore`](../../.rgignore) 已将 `/.agents/notes/archived/` 屏蔽出默认搜索）。
  - 严禁创建或使用旧式 `docs/adr/`、`docs/rfc/`、`docs/rfcs/` 目录（由 `scripts/verify-agent-notes.mjs` 强制阻断）。

## 2. 准入边界与 `tasks/plan/` 正交分工

| 产物 | 唯一职责 | 严禁混入的内容 |
|---|---|---|
| `.agents/notes/` | 跨任务持续生效的决策、边界契约、备选方案权衡与否决原因 | 单次任务的实施步骤、排期清单、测试流水与发版版本号 |
| `tasks/plan/` + `tasks/todo.md` | 单次任务的执行检查清单、验证结果与发版记录 | 脱离单次任务生命周期的长期跨模块架构约束或孤立否决结论 |
| [`AGENTS.md`](../../AGENTS.md) / [`CONTEXT.md`](../../CONTEXT.md) / 规范文档 | 当前系统的唯一全局索引与现行领域不变量事实源 | 冗长的历史备选方案论证与被否决路线清单 |
| 根目录 `skills/` | KubeZhiwei 生产容器内 AI 诊断助手运行时加载的容器技能手册 | 研发期代码审查、门禁或文档治理技能（归属 `.agents/skills/`） |

判断是否新增 Agent Note 时遵循**单一事实源**原则：若仅修改单个现有模块的局部实现或数值且无需保留备选方案论证，直接原地更新对应的领域文档即可；仅当存在非显而易见的路线权衡、安全/架构边界约束或需要防止后续会话重复踩坑的否决方案时，才创建或更新 Agent Note。

## 3. 精确头部与小节骨架契约

以下契约由 `scripts/verify-agent-notes.mjs` 强制校验（校验时会将 CRLF 归一化为 LF，并剥离围栏代码块后再检查标题与重复状态行）：

1. **头部四行（活跃笔记）**：
   - 第 1 行：`# Agent Note: <标题>`（`<标题>` 非空）
   - 第 2 行：空行
   - 第 3 行：精确匹配生命周期状态（正文内仅允许出现 1 行 `Status:`）：
     - `proposed/`：`Status: proposed`
     - `implemented/`：`Status: implemented`
     - `rejected/`：`Status: rejected — <原因>`（必须使用全角破折号 `—` 且前后各留一个半角空格，原因非空）
   - 第 4 行：空行
2. **归档笔记额外头行（`archived/{class}/`）**：
   - 第 3 行保持 `Status: implemented`
   - 第 4 行插入 `Archived: YYYY-MM-DD`（合法公历日期且 `>=` 文件名日期）
   - 第 5 行：空行
3. **正文小节契约（首个 H2 必须为 `## 问题背景`）**：
   - `proposed/` 必填：`## 问题背景`、`## 方案提案`、`## 备选方案`、`## 验收标准`、`## 风险与代价`
   - `implemented/` 必填：`## 问题背景`、`## 最终决策`、`## 备选方案`、`## 影响与后果`；**严禁**包含 `## 方案提案`、`## 实施计划`、`## 迁移计划`、`## 验收标准`、`## Proposal`、`## Plan`、`## Migration plan`、`## Acceptance criteria`
   - `rejected/` 必填：`## 问题背景`、`## 方案提案`、`## 备选方案`

`proposed/` 骨架示例：

```markdown
# Agent Note: <提案标题>

Status: proposed

## 问题背景
...

## 方案提案
...

## 备选方案
...

## 验收标准
...

## 风险与代价
...
```

`implemented/` 骨架示例（只陈述现时态系统事实与长期影响，不含施工计划或历史变更日志）：

```markdown
# Agent Note: <决策标题>

Status: implemented

## 问题背景
...

## 最终决策
...

## 备选方案
...

## 影响与后果
...
```

`rejected/` 骨架示例：

```markdown
# Agent Note: <被拒方案标题>

Status: rejected — <一句话说明否决核心原因>

## 问题背景
...

## 方案提案
...

## 备选方案
...
```

## 4. 创建时的作用域替代检查

新建任何 Agent Note 前，必须先对同领域及相邻分类的活跃笔记（`proposed/`、`implemented/`、`rejected/`）执行作用域替代检查（例如使用 `rg` 搜索核心符号、路径或关键词）：

- 若发现同一问题已被 `rejected/` 明确否决，须先核对前提条件是否发生实质变化，禁止静默绕过既有否决结论；
- 若新 `implemented/` 笔记直接替代旧的 `implemented/` 笔记，应在同一变更中将旧笔记移入 `archived/{class}/` 并更新相关入链；
- 若新笔记与现存 `proposed/` 重叠或冲突，应先推进旧提案落定或移至 `rejected/`。

详情参见子树指令 [`AGENTS.md`](AGENTS.md) 与 `implemented/AGENTS.md`。

## 5. 语义级保留 / 归档 / 删除标准

判定一条 `implemented/` 笔记去留的唯一依据是其**语义上的前瞻指导价值**，**严禁以字数、创建天数或固定条目配额触发归档或删除**：

- **保留（Keep）**：仍在约束当前代码架构边界、权限/安全防线、不可直觉推断的兼容性保留字段，或防止后续会话重走错误路线的关键权衡。
- **归档（Archive）**：决策已被更新的 Agent Note 正式替代、对应子系统或功能已从代码库彻底移除，或全部约束已完全内化为局部常识且不再需要跨任务保留备选方案论证。归档操作严格遵循 [`kubea-archive-agent-notes`](../skills/kubea-archive-agent-notes/SKILL.md) 与 `archived/AGENTS.md`。
- **删除（Delete）**：仅适用于尚未落地且从未作为历史决策合入的误建草稿或重复 `proposed/` 条目；**已进入 `archived/` 并完成封条的笔记严禁删除或修改**。

## 6. 不可变归档封条（`archived/manifest.json`）与门禁校验

- `archived/manifest.json` 存储格式为 `{"version":1,"files":{"<class>/<file>.md":"<sha256>"}}`，其中哈希值为文件内容先执行 **CRLF 归一化为 LF（`\r\n` → `\n`）后的 UTF-8 SHA-256 十六进制摘要**。
- 将新归档笔记移入 `archived/{class}/` 并插入 `Archived: YYYY-MM-DD`、修复全库入链后，运行：
  - `node scripts/verify-agent-notes.mjs --seal`：先校验 `manifest.json` 中所有既有封条文件均存在于磁盘且 SHA-256 未被篡改（发现缺失或篡改立即拒绝覆写），随后为新归档笔记计算 LF 归一化 SHA-256 并按字典序写入 `manifest.json`。
- 日常验证与全栈门禁运行：
  - `node scripts/verify-agent-notes.mjs`（目录、格式、禁用目录与归档封条完整性校验）
  - `node scripts/verify-doc-links.mjs`（活跃文档相对路径链接与行预算校验；跳过 `archived/*/*.md` 内部出站链接）
