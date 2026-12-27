# 图表、Canvas 2D 与独立 SVG 导出规范（CDS 4.0）

触发条件：新增或修改 ECharts 图表（`web/src/components/echartTheme.ts`）、Canvas 2D 拓扑（`ServiceMapCanvas2D`）、Mermaid 渲染或灯箱独立 SVG 导出（`web/src/lib/mermaidSvgExport.ts`）时阅读。全局规范见 [`DESIGN.md`](../../DESIGN.md)。

## 1. ECharts 8 色色盲安全分类色板

常规多 Pod / 多节点 / 多 Upstream 序列禁止复用红/绿/琥珀语义色；`#f87171` / `#dc2626` 仅保留给 SLO 违约阈值 `markLine` 与真实故障序列。

- 暗色 `CDS_DARK_SERIES_PALETTE`：`['#60a5fa', '#2dd4bf', '#a78bfa', '#38bdf8', '#f472b6', '#818cf8', '#c084fc', '#94a3b8']`
- 浅色 `CDS_LIGHT_SERIES_PALETTE`：`['#2563eb', '#0d9488', '#7c3aed', '#0284c7', '#db2777', '#4f46e5', '#9333ea', '#64748b']`
- 不在 `shadcn-alias.css` 声明 `--chart-*` 别名，也不引入 shadcn `chart` 组件。
- Tooltip 全局开启 `confine: true`、`order: 'valueDesc'` 与 `tabular-nums`。
- 同屏联动图表绑定 `connectGroup`。
- 时间序列默认关闭 `smooth` 样条过冲；断采空桶保留 `null`（`connectNulls: false`），不得前向填 `0`。

## 2. Canvas 字体与状态色豁免

Canvas 无法直接读取 CSS `var()`，允许使用显式字体栈与双模常量：

- **字体栈**：与 `web/src/styles/fonts.css` 保持一致（`Geist Variable` / `JetBrains Mono Variable` + 系统原生 CJK 字体栈，禁止引入 `noto-sans-sc` 或 MiSans）。
- **`ServiceMapCanvas2D`**：按 `resolvedTheme` 切换双模 `CANVAS_STATUS_HEX`，并为 `critical` 节点绘制双层/菱形警示轮廓，配合色盲安全几何编码。

## 3. Mermaid 独立 SVG 导出同步契约

灯箱以 `data:image/svg+xml` 渲染的 `<img>` 隔离于文档 CSS 变量之外，因此 `web/src/lib/mermaidSvgExport.ts` 维护 `DARK_FALLBACK_VARS` 与 `LIGHT_FALLBACK_VARS` 内联变量表。

- 所有兜底 Hex 与字体栈必须与 `web/src/styles/tokens.css` 暗/亮模式值保持 1:1 一致。
- 该同步关系由 `web/tests/cdsTokensContract.test.ts` 自动断言，修改 `tokens.css` 对应令牌时须同步更新。
