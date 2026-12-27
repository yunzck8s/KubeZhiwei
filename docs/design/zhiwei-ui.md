# 知微台 UI 与原语规范（CDS 4.0）

触发条件：改动 `web/src/features/zhiwei/`、`web/src/components/ai/`、AI 会话/记忆/检视台/Composer/通知逻辑时阅读。全局色彩、表面、字体与只读不变量见 [`DESIGN.md`](../../DESIGN.md)。

## 1. 跨路由遥测与统一时钟

- **跨路由单例**：`web/src/stores/useGlobalAgentTelemetry.ts` 持有 `/api/agent/events` SSE 与可见性感知的 `scheduleCounts` 轮询，驱动 `TopNav` 内嵌 `DynamicIslandStatus`（在 `/ai-assistant` 静默让位当前聚焦会话）。
- **统一时钟**：`web/src/lib/zhiweiClock.ts` 收敛全部周期定时器（`200 / 500 / 1000ms` 分桶，`document.hidden` 自动暂停），禁止组件自建游离 `setInterval`。
- **独立通知实例**：知微台使用 `<Toaster id="ai" position="top-right" offset={{ top: 100, right: 16 }} visibleToasts={3} />`，避让 `92px` 双顶栏（`TopNav 48px` + `ZhiweiHeader 44px`）并低于 `Dialog z-[1000]`。AI 卡片与操作回调统一经 `web/src/lib/notify.tsx` 传入 `{ toasterId: 'ai' }`，禁止回落全局 `useMessage()`。

## 2. 四层渐进式任务遥测与停靠状态机

1. `TurnTodoStrip`：当前回合紧凑进度条。
2. `ZhiweiFloatingHud` / 顶栏胶囊与速查浮层：
   - 非紧凑视口下，舞台宽度达到 `1040px`（双栏对照 `1440px`）可停靠右栏，锚定主对话列。
   - 收起态表现为顶栏三态胶囊 `ZhiweiHeaderCapsule`（无信号为面板图标，未停靠为可让位胶囊，停靠后为高亮紧凑进度胶囊；次要工具收纳进 `···` 菜单），以及活跃回合未停靠时输入框上方的单行 `ZhiweiLiveRunStrip`。
   - 点击运行态条向上展开 `340px` Portal 速查浮层；顶栏胶囊在可停靠时切换右栏，`<1024px` 紧凑视口切换抽屉，其余窄舞台向下展开同一速查浮层。
   - 产物预览返回态势时，无法停靠则打开检视台抽屉。
   - 自动停靠：本页发起的回合在舞台 `>= 1280px`（双栏对照 `>= 1440px`）出现首个实质信号时自动停靠，每轮至多一次且不写入偏好；手动收起/展开持久化为 `localStorage("kubea_ai_inspector_pref")` 的 `collapsed` / `expanded`，未设置时为 `auto`，抽屉开关不改写偏好。
3. `ZhiweiHudSubagentLanes`：子代理并发泳道。
4. `SubagentTraceWaterfall`：`步骤清单` 自动折叠 `>= 3` 个连续只读工具；`并发瀑布` 呈现 3 级树与 `> 5s` 慢调用警告 Gantt。

## 3. 单挂载 Composer 与双轨消息流排版

- **单挂载槽 `<ZhiweiComposer>`**：包裹于 `<LayoutGroup id="zhiwei-stage">` 内，仅在空态到对话态切换的 `380ms` 瞬态启用 `layout="position"`，稳态锁定 `layout={false}`；仅 `ZhiweiComposer` 订阅 `draftsById`，保障 `6ms` 级单键输入与中文 IME 光标稳定。
- **幽灵建议基线锁步**：`ComposerGhostSuggestion.tsx` 的字号/行高（`text-[14px] leading-[22px]`）与 `ChatComposer.tsx` `<Textarea>` 严格耦合，修改时必须同步更新。
- **上下文计量**：`ContextUsageBadge` 使用 4 段 `ContextMeter` 展示自动压缩阈值并导向真实 `/new`（无 `/compact`）。
- **零负边距双轨排版**：`ZhiweiThread` 外轨 `max-w-[min(100%,880px)]`，正文/过程内轨固定 `--zw-prose-width: 720px`，宽内容使用 `.zw-prose-breakout { width: 100% }`。空态唯一 `<ZhiweiComposer>` 居中起手，首条提交后同节点平滑落底（零卸载）。
- **正文降亮令牌**：`--cds-text-prose`（暗 `#C9D1DC` / 浅 `#1E293B`）仅限 `.zw-*` 下的结论与无工具回答长段正文；标题、加粗与表头保持 `--cds-text-primary`。
- **过程折叠与提前落位**：`TurnProcessGroup` 在流式结束且含结论时 `1000ms` 自动收口为单行 `28px` 静音摘要条；流式期间末段正文以 `【结论】` 开头且无运行中工具与待审批时，结论提前落位并立即收口（回合完成不二次收起，若被新工具挤回导轨则恢复展开且该回合不再提前落位）；错误或待审批态保持展开。
- **操作栏与品牌光球**：`MessageActionBar` 右侧合并单行紧凑遥测 Popover（无独立 `MainSubagentMetricsBar`）；`ZhiweiPresenceOrb`（`thinking-orbs` + 单槽 `bot-avatars`）仅限欢迎头与顶栏胶囊，禁止进入历史消息流。

## 4. `Zw*` 局部原语治理（`web/src/features/zhiwei/ui/primitives.tsx`）

知微台内部使用 `ZwButton`、`ZwBadge`、`ZwCard`、`ZwInput`、`ZwTextarea`、`ZwSkeleton`、`ZwQuotaBar` 等局部原语（样式入口配合 `web/src/styles/zhiwei-tw.css`），必须遵守与 `components/ui/` 等价的底线：

- **只读上下文**：`ZwButton`、`ZwInput`、`ZwTextarea` 必须调用 `useReadonly()` 并以 `disabled || readonly` 合并禁用态。
- **令牌与圆角/高度**：禁止 Tailwind 固定刻度（如 `h-1.5`、`rounded-[var(--radius-md)]`），统一使用 `rounded-cds-sm`、`rounded-cds-card`、`shadow-cta`、`shadow-panel`、`h-[var(--cds-h-track)]`（受 ESLint N7 与契约测试覆盖）。
- **骨架流光**：`ZwSkeleton` 统一使用 `cds-skeleton-shimmer rounded-cds-sm`，禁止裸 `animate-pulse`。
- **输入锚点与动效**：`ZwInput` / `ZwTextarea` 输出 `data-slot="input"` / `data-slot="textarea"` 与 `data-cds-bare-input`，过渡统一使用 `--cds-dur-snap`、`--cds-ease-swift` 与 `motion-reduce:transition-none`。
- **标签色调**：`ZwBadge` 不提供 `brand` tone（品牌陶土色仅用于非文本 AI 脉冲触点与 `--cds-cta-brand-bg` 品牌按钮）。
