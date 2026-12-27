# 动效、玻璃层级、Showcase 氛围与叠加层规范（CDS 4.0）

触发条件：新增动效、修改 `web/src/components/motion/`、Showcase 页面（`Login` / `Overview` / `Market` / 知微空态）、浮层/抽屉/弹窗 `z-index`、毛玻璃或工作站级滚动/键盘守卫时阅读。全局规范见 [`DESIGN.md`](../../DESIGN.md)。

## 1. 动效底座与库边界

- 根应用由 `<MotionConfig reducedMotion="user" transition={SPRING_CRITICAL}>` 与 `<LucideProvider strokeWidth={1.75}>` 包裹（图标 `nonScalingStroke`，零 `absoluteStrokeWidth`）。
- 16 个 `web/src/components/ui/` Base UI 原语接入 `@animate-ui/react/primitives/base-ui/*`（`collapsible`、`checkbox`、`combobox`、`auto-complete`、`dialog`、`sheet`、`dropdown-menu`、`popover`、`progress`、`radio-group`、`select`、`slider`、`switch`、`tabs`、`tooltip`、`index`）。
- `web/src/components/motion/index.ts` 集中导出 **44 个组件模块（53 个值导出）**；JS 弹簧统一取自 `web/src/lib/motion.ts`（`SPRING_BOUNCY`、`SPRING_SNAPPY`、`SPRING_GENTLE`、`SPRING_HEAVY_SNAP`、`SPRING_SOFT`、`SPRING_SOFT_PRESS` 及 `visualDuration + bounce` 临界阻尼配置）。
- CSS 时序令牌定义于 `web/src/styles/tokens.css`：`--cds-dur-fast: 60ms`、`instant: 100ms`、`snap: 120ms`、`base: 200ms`、`sheet: 300ms`、`slow: 450ms`，曲线 `--cds-ease-swift`、`--cds-ease-enter`、`--cds-btn-spring`、`--ease-out`、`--ease-in-out`、`--ease-drawer`。

## 2. Apple WWDC 动效频率预算

| 频率层级 | 时序预算 | 适用范围 |
| :--- | :--- | :--- |
| 高频重复操作 | `0ms` / `<= 100ms` | 表格行 hover 与键盘切行（零动画）；连续划过同组 `<Tooltip>` 借助 `[data-instant]:duration-0` 瞬切；`CommandPalette`（`⌘K`）`90–120ms` 微缩入场 `scale(0.97 -> 1)` |
| 空间连续过渡 | `150–260ms`（可中途打断） | 浮层展开、线型 `<Tabs>` 下划线、状态胶囊滑块、展开行、工作区面板 |
| 抽屉完整侧滑 | `300ms` (`--cds-dur-sheet`) | `<Sheet>` 与 `<SplitWorkbench>` 小屏抽屉沿停靠边完整滑入/滑出 |
| 低频仪式过渡 | `<= 400ms`（退场快约 `20%`） | `TopNav` 明暗主题 View Transitions 圆形扩散（不支持或 `prefers-reduced-motion` 直切） |

## 3. 合成器红线与控件微交互

- 动画仅允许操作合成器属性 `transform` 与 `opacity`（禁止过渡 `width` / `height` / `top` / `left`）；展开/折叠统一使用 `.cds-grid-collapse`（`data-open` + 直接子元素 `.cds-grid-collapse-inner`）。
- SSE 高频流式追加节点禁止挂载 `initial` 入场动画。
- Tailwind 过渡须显式声明属性（如 `transition-[translate]`、`transition-[rotate]`）并配 `motion-reduce:transition-none`。
- `<CdsButton>` 与 `components/ui/button.tsx` 共用纯 CSS 令牌态（按压缩放 `0.97–0.985`，仅显式 `.cds-btn-squish` 启用弹簧形变），并保持 `ErrorBoundary → CdsButton → readonly-context` 零外部 Provider 依赖隔离。
- 控件微交互：`<Select>` / `<Combobox>` 箭头 `[data-popup-open]` `180°` 旋变；`<Checkbox>` / `<RadioGroupItem>` 按压微缩与弹性勾选；`<Combobox>` 多选标签 `.cds-chip-in`；线型 `<Tabs>` 指示条同时过渡位置与宽度；`<CopyButton>` `blur(2px)` 图标切换与 `2.5s` 复原；`<DataTable>` 首屏 `105°` `<SkeletonSweep>`、粘性表头滚动底影与展开行 `90°` 箭头。

## 4. 单层玻璃预算与磨砂景深分层

| 层级 | 背景与滤镜 | 约束与回退 |
| :--- | :--- | :--- |
| 实底主体层 | `var(--cds-surface-2)`（不透明） | `<DialogContent>`、`<SheetContent>` 与全部常规卡片，保障 WCAG AA 与门禁 `S19/S20` |
| 轻磨砂遮罩层 | `--cds-overlay` 混合 + `backdrop-blur-[3px]` | `<Dialog>` / `<Sheet>` 遮罩与 `<SplitWorkbench>` 小屏抽屉遮罩（门禁 `B1`） |
| 单层玻璃浮层 | `var(--cds-surface-popover-glass)`（**`86%`**）+ `blur(18px) saturate(180%)` + `1px` 顶边微光 | 仅限登录卡、`TopNav` 滚动玻璃层、`<Popover>` / `<DropdownMenu>` / `<Select>` / `<Combobox>`、`Sonner`、知微悬浮胶囊/态势卡/小屏抽屉与「回到最新 ↓」胶囊；强制配套 `@supports not ((backdrop-filter: blur(1px)) or (-webkit-backdrop-filter: blur(1px)))`、`prefers-reduced-transparency: reduce` 与 `prefers-contrast: more` 的 `100%` 实底回退 |

禁止在常规卡片或消息流内部叠加嵌套 `backdrop-filter`。

## 5. Z-Index 叠加层契约

| 层级 | `z-index` | 组件 / 令牌 |
| :--- | ---: | :--- |
| 焦点全屏层 | `40` | `MorphSurface` / `ExpandableScreen` |
| 顶栏内嵌动态岛 | `50` | `DynamicIslandStatus` |
| 轻提示通知 | `900` | `--cds-z-toast`（全局 `<Toaster>` 与 `toasterId="ai"`） |
| 模态框 / 抽屉 | `1000` | `<Dialog>` / `<Sheet>` |
| 轻量浮层 | `1050` | `<Popover>` / `<DropdownMenu>` / `<Select>` |
| 命令面板 | `1200` | `<CommandPalette>` |
| 登记的超层全屏视图 | `> 1000` | 仅限 `web/tests/overlayLayersContract.test.ts` 白名单（`MediaLightboxViewer` `1250`、`AppProfilingPanel`） |

## 6. Showcase 语境、高危操作守卫与零光污染红线

- **Showcase（`density: 6` Bento）**：仅限 `Login.tsx`、`Overview.tsx`（`--cds-radius-bento: 16px` / 内嵌 `10px`）、`MarketCatalogView.tsx` 与 `OpsBriefingEmptyState.tsx`。其余页面均为 Workbench（`density: 8` 哑光实底）。
- **指针微光（Spotlight）**：仅限总览可点聚焦大卡（带 `onClick` 的 `<CdsKpiCard>`）与登录卡（暗色 `rgba(255,255,255,0.045)`，`pointer-events: none`）；禁止普通列表/表单/详情子卡开启。
- **24px 径向淡出点阵**：仅限登录舞台（`.kubea-login-dot-grid`）、`<EmptyState>` 与总览首区顶部焦点带；禁止铺在表格、日志流、YAML/代码编辑器或长表单背后。
- **高危销毁物理守卫**：节点 Drain、卸载 Release、备份清理等高危操作启用 `confirmMode="hold" | "slide"`（`HoldButton` `2000ms` 线性推进 / `200ms` 回弹，或 `SlideCommit`），严格读取 `useReadonly()`（禁止 `ignoreReadonly`）并禁用单键 `A` 绕过审批。
- **工作站交互守卫**：流式容器（AI 消息流、`Logs`、`Events`）必须接入 `useClaudeScrollPinning`（`40px` 贴底容差 + `150ms` 冷却锁 + 未读胶囊）与 `.cds-scroll-mask-y`；复合选择器接入 `useClaudeRovingFocus`；主从并排统一 `<SplitWorkbench>`（`4px` 死区、`html[data-pane-dragging="true"]`、双击 `50%/50%`、`<18%` 或 `<260px` 收起、`Escape` 回滚、`<1024px` 抽屉降级）；工具栏与分栏列表挂载 `.cds-toolbar-container` / `.cds-workbench-list` 容器查询。
- **零光污染六条红线**：① 禁彩色霓虹外发光与紫青赛博渐变；② 禁常驻呼吸闪烁与旋转流光边框（仅 `ClayBreatheDot` 与 `running` 状态 `livedot` 除外）；③ 禁后台无限粒子/极光/动态 Shader；④ 禁高透明磨砂导致正文跌破 WCAG AA；⑤ 禁 `>= 400ms` 拖沓弹跳与 `scale(0)`；⑥ 禁高频表格行 `hover` / 键盘切行动画。
