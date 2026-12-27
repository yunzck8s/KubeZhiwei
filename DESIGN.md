# KubeZhiwei 前端设计规范（Precision Atelier · CDS 4.0）

KubeZhiwei 控制台（`web/`）唯一权威的全局前端设计契约，技术栈为 **shadcn/ui（Base UI，`@base-ui/react`）+ Tailwind 4 + CSS 变量**。颜色、圆角、高度、字号与阴影数值以 [`web/src/styles/tokens.css`](web/src/styles/tokens.css) 为唯一事实源。

## 分支文档导航（按需加载）

| 文档 | 触发条件 |
| :--- | :--- |
| [`docs/design/zhiwei-ui.md`](docs/design/zhiwei-ui.md) | 改动 `web/src/features/zhiwei/`、`web/src/components/ai/`、知微台遥测/Composer/通知或 `Zw*` 局部原语 |
| [`docs/design/table-row-heights.md`](docs/design/table-row-heights.md) | 改动 `<DataTable>` 内边距、行高、展开/选择列或新增多行/水位条单元格 |
| [`docs/design/motion-and-surfaces.md`](docs/design/motion-and-surfaces.md) | 新增动效、Showcase 页面、自定义浮层/玻璃、`z-index` 或工作站滚动/键盘守卫 |
| [`docs/design/charts-and-canvas.md`](docs/design/charts-and-canvas.md) | 新增或修改 ECharts、`ServiceMapCanvas2D`、Mermaid 或灯箱独立 SVG 导出 |

## 选型单赢家矩阵

由 `web/tests/bannedDepsContract.test.ts` 与 `scripts/no-antd.mjs` 守护，禁止混入竞争库（`antd`、`@ant-design/*`、`@rc-component/*`、`rc-*`、`@radix-ui/*`、`@base-ui-components/*`、`three`、`gsap`、`@tsparticles/*`、`@hugeicons/*`、`@tabler/*`、`noto-sans-sc`）：

- 无头原语与浮层动效：`@base-ui/react` + `@animate-ui/react`（16 个 `components/ui/` 文件）
- 物理动画：`motion` v15 + `components/motion/index.ts`（44 个组件模块 / 53 个导出）
- 图标：`lucide-react`（全局 `<LucideProvider strokeWidth={1.75}>` + `nonScalingStroke`）
- 轻提示：`sonner` v2（`lib/notify.tsx`，全球 `bottom-right` + 知微台 `toasterId="ai"`）
- 命令面板：`cmdk` v1.1.1（`0ms` 瞬开）
- 表格 / 虚拟滚动 / 图表：`@tanstack/react-table` + `@tanstack/react-virtual` + `echarts` v6
- 表单校验：`react-hook-form` + `zod` + `components/ui/field.tsx`

---

## 1. 视觉与物理设计底座（CDS 4.0）

### 1.1 四层正交色彩隔离与别名契约
1. **品牌陶土橙（`--cds-clay`）**：恒定不变，收敛于 AI 非文本脉冲触点；独立品牌按钮实底为 `--cds-cta-brand-bg` 配恒定白字 `--cds-on-dark`，不借给常规链接、Tabs、表单、状态点或 Badge。
2. **三主色交互控制（`--cds-interact` / `--cds-interact-text`）**：支持 `data-accent="teal" | "terracotta" | "ink"`（默认 `teal`，`localStorage("kubea_accent_theme")` + `BroadcastChannel` 跨标签页同步）。凡使用 `--cds-tint-interact` 底衬的交互控件，前景色必须使用 `var(--cds-interact-text)`（禁止复用语义色 `--cds-info`）。
3. **主 CTA（`--cds-cta-*`）与单主 CTA 纪律**：同一视口至多 1 个实底 `<CdsButton variant="primary">`，行内重复操作改用 `variant="tinted"`。
4. **5 级语义色**：`--cds-success`、`--cds-info`、`--cds-warning`、`--cds-high`、`--cds-error` 及 `--cds-tint-*` 底衬，随主题色调切换保持恒定；禁止业务代码散落硬编码 Hex。
5. **图表色板**：见 [`docs/design/charts-and-canvas.md`](docs/design/charts-and-canvas.md)（8 色色盲安全色板；不引入 shadcn `chart` / `--chart-*`）。
6. **shadcn 别名层**：`web/src/styles/shadcn-alias.css` 在 `:root, [data-mode], .dark, [data-accent]` 作用域内将语义变量纯映射至 `--cds-*`（禁止 `#hex`/`rgb()` 字面量，使嵌套 `data-mode="dark"` 子树如 `CodeBlock` 正确翻转）。`--primary` 仅指主 CTA（`--cds-cta-*`），链接/焦点/选中一律用 `--cds-interact`。

### 1.2 双模 6 级表面阶梯、文本五级与双密度
| 令牌 | 职责 |
| :--- | :--- |
| `--cds-surface-0` | `TopNav`、`Sidebar`、代码/终端内凹沙盒（`.cds-sandbox`） |
| `--cds-surface-1` | 页面主画布（`body` / `<main>`）、`StatusFilterPills` 外轨底槽 |
| `--cds-surface-2` | `Card`、`ListCard`、`Dialog`、`Sheet` 实底主体 |
| `--cds-surface-3` | 卡片内嵌子块（`.cds-subcard` / `CdsMetaGrid`）、表头、输入控件默认态、选中导航胶囊 |
| `--cds-surface-4` | 输入控件悬停态、禁用底色（`disabled:bg-[var(--cds-surface-4)]`） |
| `--cds-surface-popover` | `DropdownMenu` / `Select` / `Combobox` / `Popover` / `Tooltip` / `CommandPalette` |

- **关键实测值（以 `tokens.css` 为准）**：`--cds-segmented-thumb` 暗色为 `#1C222E`；`--cds-panel-shadow` 暗色顶边微光为 `inset 0 1px 0 rgba(255, 255, 255, 0.08)`；`--cds-font-size-title` 为 `22px`（舒适）/ `19px`（紧凑）。
- **五级文本**：`primary` / `prose` / `secondary` / `tertiary` / `muted`；`--cds-text-prose` 仅用于知微台 `.zw-*` 长段正文。
- **双语境密度**：Showcase（`density: 6` Bento）仅限登录、总览、应用市场目录与知微空态；其余页面均为 Workbench（`density: 8` 哑光实底）。
- **双密度切换（`data-density="comfortable" | "compact"`）**：高度、圆角、字号统一引用 `--cds-*` 令牌，禁止写死 `h-9` / `rounded-md` / `text-sm` 等固定刻度，禁止叠加第二套密度算法。
- **叠加层基准**：`--cds-z-toast: 900 < Dialog/Sheet: 1000 < Popover/DropdownMenu/Select: 1050 < CommandPalette: 1200`（完整清单见 [`docs/design/motion-and-surfaces.md`](docs/design/motion-and-surfaces.md)）。

### 1.3 双环倒角阴影与单闭合边框铁律（1-Border Rule）
- 卡片与面板禁止生硬 `border: 1px solid`，统一使用 `box-shadow: var(--cds-panel-shadow)`；发丝线走 `--cds-ring-hairline`；浮层用 `--cds-shadow-popover`；内凹沙盒用 `--cds-sandbox-shadow`。
- **浅色可点卡片悬停不灰陷**：`.cds-card-interactive` / `.kpi-lift` 悬停保持纯白 `Surface 2`，以 `--cds-panel-shadow-hover` + 淡交互色边框微环表达反馈。
- **1-Border Rule**：从 `Surface 1` 向内穿透任意路径至多穿过 **1 层** 闭合边框。
- **容器无关输入边框**：`components/ui/control-styles.ts` 直接为原生表单原语提供 `Surface 3` + `1px var(--cds-input-border)`（悬停 `Surface 4` + `--cds-border-strong`，聚焦 `Surface 2` + `--cds-interact` + `--cds-focus-shadow`）；`data-slot` 锚点包括 `input`、`textarea`、`select-trigger`、`input-group`、`combobox-chips`、`date-range-trigger`（内层 `input-group-control` 与 `combobox-chip-input` 无边框）。
- **豁免与优先级**：错误 `[aria-invalid="true"]`、警告 `[data-status="warning"]`、无边框/下划线 `[data-variant="borderless|underlined"]` 与禁用 `:disabled` / `[data-disabled]` 均豁免默认边界；禁用态与校验态同时出现时禁用优先。
- **复合与裸输入焦点屏蔽**：`[data-cds-composite-input]`、`.cds-composite-input`、`.logs-dsl-composer input`、`[data-cds-bare-input]` 内部控件不画全局矩形 `:focus-visible` 环，改由外框 `:focus-within` 绘制 `--cds-focus-shadow`。
- **键值详情**：一律使用 `<CdsMetaGrid>`，禁止带边框双列 KV 表。

### 1.4 字体策略、整数字阶与 `tabular-nums`
- **Latin-Only 离线字体**（`web/src/styles/fonts.css`）：`Geist Variable`、`JetBrains Mono Variable` + 系统原生 CJK 栈；`Instrument Serif` 仅限登录舞台与知微欢迎斜体关键词。禁止引入无 Hinting 的中文字体分片。
- **字重与字号**：禁止全局锁定 `font-variation-settings`；正文与控件字重上限 `600`（暗色 `semibold` 收紧至 `560`），展示大数使用 `--cds-wght-display-strong`；禁止 `fontWeight: 700/800/'bold'` 及 Tailwind `font-bold/extrabold/black`。`--cds-rem-scale: 1`，全部整数字号 `>= 11px`（禁 `.5px`）；仅 `>= 2x` Retina 启用 antialiased。
- **数字锁定**：所有指标、配额、计数、百分比、时间戳、时长与 Tooltip 必须挂载 `.tabular-nums` 或 `<Mono>`。

### 1.5 动效、玻璃与通知概要
- 细节与频率预算见 [`docs/design/motion-and-surfaces.md`](docs/design/motion-and-surfaces.md)。
- 浮层玻璃统一为 **`86%`（`--cds-surface-popover-glass`）+ `blur(18px) saturate(180%)`** 及 `@supports` / `prefers-reduced-transparency` / `prefers-contrast` 三重实底回退；`<DialogContent>` / `<SheetContent>` 保持 `Surface 2` 实底，遮罩 `backdrop-blur-[3px]`。
- 动画仅操作 `transform` / `opacity`，展开折叠用 `.cds-grid-collapse`，流式 SSE 追加禁止 `initial` 入场动画。
- 通知统一经 `web/src/lib/notify.tsx`（Sonner v2；知微台传 `{ toasterId: 'ai' }`）。

### 1.6 样式书写纪律
- `web/src/styles/tokens.css` 是令牌唯一事实源；`components/ui/**` 禁 `#hex`/`rgb()`/`hsl()`/`oklch()` 字面量。
- 新代码禁止 `!important`，全仓 `.ant-*` 恒为 `0`。

---

## 2. 功能页面四大核心架构范式

### 范式一：全局导航与扁平分组式二级侧栏
- `TopNav` 固定 `--cds-topnav-h`（`48px`），单叶子模块隐藏左侧栏。主题切换使用 View Transitions 圆形扩散（`<= 400ms`）。
- `Sidebar` 扁平分组左对齐（禁折叠树与深缩进），`nav.tsx` 全部静态路由使用全局唯一 `lucide-react` 图标，激活胶囊用 `layoutId="sidebar-active-pill"`。
- 状态指示必须使用带色盲友好几何形状的 `<StatusDot>` / `<Dot>`（`● / ◎ / ▲ / ◆ / ▬ / ◌ / clay`）。
- 侧栏 `208px ↔ 52px` 折叠（`localStorage("kubea_sider_collapsed")`），折叠态用右侧 `<Tooltip>` 显示「分组 · 名称」。新增详情/新建路由须登记至 `LIST_ROUTE_BY_KIND` / `LIST_ROUTE_BY_CREATE`。

### 范式二：紧凑顶栏、满铺工作台与一体式列表工具栏
- 探索工作台（`/ai-assistant`、`/logs`）走 `data-full-bleed="true"` 满铺锁高；常规页外边距 `12px 18px 0`、底垫 `24px`。
- 标准 K8s 资源列表页省略独立 `<PageHeader>`，以 `<ListCard>` 直顶并用 `<ResourceToolbar title badge>` 内嵌标题、搜索、`<StatusFilterPills>`、刷新与 `<WriteOnly>` 新建按钮；非列表工作台/设置页 `<PageHeader>` 保持单行 `32px`。
- Pod/工作负载表使用 `<DataTable tableLayout="fixed" scrollX={minTotalWidth}>`：「名称」主列自适应富余宽度并配 `<MiddleEllipsisMono>`，辅助列显式定宽；「操作」定宽 `60px center` 收敛至 `<RowActions>`；「运行时长」定宽 `88px right` 使用 `<AgeCell>`；水位条空轨道使用 `var(--cds-alpha-2)` 且无指标时等高占位。
- 行内 `iconOnly` `<CopyButton>` 必须开启 `revealOnHover` 并置于 `.cds-copy-trigger` / `.cds-copy-area`。

### 范式三：零闪烁加载与总览指令中心
- 每个路由视图根节点挂载 `.cds-page-enter`（关键帧 `100%` 收尾 `transform: none`）；多子项共用视图必须绑定 `key={tab}`。
- `tab` / `cluster` / `namespace` 变化时，在组件函数体渲染期（且排在 `useDebouncedValue` / `useApi` 前）同步重置筛选与分页状态：
  ```tsx
  const envKey = `${tab}/${cluster}/${namespace}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setKeyword(''); setStatusFilter('all'); setPage(1)
  }
  const debounced = useDebouncedValue(keyword)
  ```
- 多 Tab / 依赖参数请求一律使用 `useApi(fn, deps, { enabled, resetKey })`，禁止传 `Promise.resolve(...)`；级联下游须合并上游 `loading` 守卫（`waitingUpstream || trend.loading`）：
  ```tsx
  const pods = useApi(() => getPods(ctx), [cluster, namespace, refreshToken], {
    enabled: tab === 'pods',
    resetKey: `${cluster}/${namespace}`,
  })
  ```
- 首次加载保持 `<ResourceToolbar>` 与表头 `<thead>` 常驻，仅用 `<DataTable isInitialLoading skeletonRows={8} />` 渲染流光骨架；后台刷新原地保留行数据。总览 `SituationStrip` 禁裸 `'…'`；`<RollingNumber>` 仅用于汇总 KPI 大数；首屏错峰 `20–30ms`（总计 `<= 150ms`）且刷新不重播。

### 范式四：详情页壳体恒定、新建分流与只读/空态安全
- 详情页首次加载保持面包屑、头部卡与 Tab 栏常驻（内容区 `<SkeletonBlock>`），页内操作刷新不卸载，跨资源跳转用 `resetKey` 同步重置。
- 新建入口按资源分流（Deployment → `/workloads/create`，Service → `/services/create`，其余 → `/resources/create?kind=<kind>`）。
- 销毁/重启/回滚确认统一使用 `<ConfirmationDialog>` 或 `useCdsConfirm()`，禁止 `window.confirm` / `window.alert`。
- **只读门禁（`ReadonlyContext`）**：写按钮包 `<WriteOnly>`；写表单区包 `<ReadonlyDisabled>`；`components/ui/*`、`<CdsButton>`、`ZwButton`/`ZwInput`/`ZwTextarea` 必须读取 `useReadonly()` 并以 `disabled || readonly` 合并禁用态；`<ReadonlyDisabled>` 子树内的大写组件 `disabled={expr}` 须以 `|| undefined` 结尾。非写按钮在 `components/**` 内通过 `ignoreReadonly` 豁免（白名单受 `cdsTokensContract.test.ts` 锁死）；**`views/**` 禁用 `ignoreReadonly`**，取消/关闭/筛选/导出等读操作放在 `<ReadonlyDisabled>` 子树之外。行内 `RowActions` 仅 `READONLY_ACTION_KEYS` 对只读可见；纯写页面在 `nav.tsx` 标 `writeOnly: true` 并用 `<WritePage>` 包裹。
- 未提供接口或空结果诚实渲染 `<EmptyState>`，不编造数据。

---

## 3. 标准组件入口速查

| 职责 | 标准入口 | 路径 |
| :--- | :--- | :--- |
| 列表容器 / 工具栏 / 筛选 / 批量条 / 行操作 / 时长 | `<ListCard>` / `<ResourceToolbar>` / `<StatusFilterPills>` / `<BatchBar>` / `<RowActions>` / `<AgeCell>` | `components/list.tsx` |
| 数据表格（两档行高 + 14 项登记例外见 [`table-row-heights.md`](docs/design/table-row-heights.md)） | `<DataTable size="middle" \| "small" isInitialLoading>` | `components/ui/data-table.tsx` |
| 按钮 / 表单校验 / 控件 | `<CdsButton>` / `<Form>`+`Field`+`zod` / `Input`、`Select`、`Combobox`、`Checkbox`、`RadioGroup`、`Tabs`、`DateRangePicker`、`Sheet`、`Dialog` | `components/cds/CdsButton.tsx`, `components/ui/` |
| 卡片 / KPI / 元数据 / 分段 / 滚动数字 / 空态 | `<Card>` / `<CdsKpiCard>` / `<CdsMetaGrid>` / `<SegmentedControl>` / `<RollingNumber>` / `<EmptyState>` | `components/ui/index.tsx`, `components/cds/` |
| 状态几何点 / 水位条 / 差异对比 / 分栏 / 复制 / 省略 | `<StatusDot>` / `<ResourceMeter>` / `<StreamingDiffViewer>` / `<SplitWorkbench>` / `<CopyButton revealOnHover>` / `<MiddleEllipsisMono>` | `components/cds/`, `components/ResourceMeter.tsx` |
| 提示 / 命令面板 / 轻提示 / 只读门禁 | `<Tooltip>` / `<CommandPalette>` / `notify.*` / `<WriteOnly>`+`<ReadonlyDisabled>` | `components/ui/`, `components/layout/`, `lib/notify.tsx` |
| 知微台专属与 `Zw*` 局部原语 | 见 [`docs/design/zhiwei-ui.md`](docs/design/zhiwei-ui.md) | `features/zhiwei/`, `components/ai/` |
| 动效原语桶（44 模块 / 53 导出） | 见 [`docs/design/motion-and-surfaces.md`](docs/design/motion-and-surfaces.md) | `components/motion/index.ts` |
| 数据请求 / 防抖 / 贴底滚动 | `useApi` / `useDebouncedValue` / `useClaudeScrollPinning` | `hooks/` |

**`<Badge tone>`**：仅允许 `info` / `interact` / `neutral` / `warning` / `high` / `success` / `error`。**品牌陶土色不借给 Badge**（`Badge` 与 `ZwBadge` 均已移除 `brand` tone）。

---

## 4. 验证门禁与工具盲区

### 4.1 必跑命令
```bash
npm --prefix web run lint
npm --prefix web run typecheck
npm --prefix web test
npm --prefix web run build
go build -tags embed_ui ./...
```
交付前无参数运行 `scripts/check.ps1`（全栈）；触及 >= 3 个非测试源码文件时按 `AGENTS.md` 执行 `Standards` + `Spec` 双轴审查。

### 4.2 自动化门禁与仍需审查盯防的盲区
确定性门禁真相以源码为准，不再在本文复述清单：
- **ESLint AST 门禁**：[`web/eslint.config.js`](web/eslint.config.js)（原生弹窗禁令、`fontWeight`/`.5px`/主题背景配 `#hex`、纯图标 `aria-label`、`<ReadonlyDisabled>` `|| undefined`、`.cds-grid-collapse`、`.ai-hover-actions`、IME `isComposing`/`229`、`.toSorted()`/`toReversed()`、`navigator.clipboard.writeText` 仅限 `lib/clipboard.ts`、全仓禁 `rounded-[var(--radius-*)]`、N1 禁 antd、N7 禁固定刻度并覆盖 `features/zhiwei/ui/**`）。
- **契约测试**：[`web/tests/cdsTokensContract.test.ts`](web/tests/cdsTokensContract.test.ts)、`noAntdContract.test.ts`、`bannedDepsContract.test.ts`、`tableRowHeightContract.test.ts`、`overlayLayersContract.test.ts`、`eslintRulesContract.test.ts`、`openapiWireContract.test.ts`。

**静态工具无法覆盖、必须由代码审查把关的盲区**：
1. 跨文件或变量拼接的 `className`、`onKeyDown={handler}` 引用、`keyCode === 13`、展开写法 `{...props}` 与别名导入的 `ReadonlyDisabled`。
2. `docs/design/table-row-heights.md` 的 14 项注册例外清单与实际渲染行高。
3. 单视口仅 1 个 `primary` CTA、浅色可点卡片悬停不变灰、Spotlight/点阵/RollingNumber 使用范围、6 条零光污染红线。
4. 知微台 `ComposerGhostSuggestion` 与 `ChatComposer` 文本框行高锁步、`toasterId: 'ai'` 归属及复杂交互态视觉回归（UI 变更需实机或 Playwright 验收）。
