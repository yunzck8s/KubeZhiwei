# 表格行高两档公式与已登记例外清单（CDS 4.0）

触发条件：修改 `<DataTable>` 单元格内边距、行高、展开/选择列、附属控件对齐，或新增多行/水位条复合单元格时阅读。全局规范见 [`DESIGN.md`](../../DESIGN.md)。

## 1. 标准两档行高公式

`<DataTable size="middle" | "small">` 的单元格纵向内边距只来自 `web/src/styles/tokens.css`：

| 档位 | 内边距令牌 | 舒适 / 紧凑内边距 | 1x 屏行高参考（2 × pad + line-height + 1px） |
| :--- | :--- | :--- | :--- |
| `middle` | `--cds-table-pad-y` | `12px` / `8px` | `45px`（舒适）/ `35px`（紧凑） |
| `small` | `--cds-table-pad-y-sm` | `8px` / `6px` | `37px`（舒适）/ `31px`（紧凑） |

- 舒适正文行高 `20px`，紧凑正文行高 `18px`；表头高度恒为 `--cds-h-control`（`32px` / `28px`）。
- 发丝线取 `--cds-ring-hairline`（1x 为 `1px`、2x 为 `0.5px`、3x 为 `⅓px`），上表及下表数值均为 1x 屏参考值，测试禁止按像素死值做断言。
- 展开列、选择列与数据列使用同一档内边距，内部按钮与复选框放入 `1lh` 高的容器，确保带/不带展开或选择列的行等高。
- 数据格内的 `Badge`、`⋮` 按钮（`data-row-actions`）与复制触发器（`.cds-copy-trigger`）由 `DataTable` 样式收回到 `1lh` 行高；其它更高的附属控件由页面包入 `1lh` 容器或先补充 `DataTable` 收回规则。
- 业务页面禁止使用 `[&_td]:py-*`、`!py-*` 或内联 `style` 覆盖单元格内边距或写死行高（由 `web/tests/tableRowHeightContract.test.ts` 拦截）。

## 2. 已登记例外清单（共 14 项）

清单之外的单元格一律遵循上述两档。新增例外必须同步修订本表并写明组件、内容高度与各档 1x 行高；`ResourceMeter`、`NodeMeter` 与 `showHostShare` 目前仅登记 `middle` 档，放入 `small` 表前须先修订本表。

| # | 模块 / 组件 | 档位 | 单元格与内容高度（舒适 / 紧凑） | 1x 行高（舒适 / 紧凑） | 备注 |
| ---: | :--- | :--- | :--- | :--- | :--- |
| 1 | `components/ResourceMeter.tsx` (`ResourceMeter`) | `middle` | 名称 + 水位条两行，共 `26px` | `51px` / `43px` | `12+26+12+1` / `8+26+8+1` |
| 2 | `NodeMeter`（节点列表 CPU / 内存列） | `middle` | 水位条 + 「用量 / 容量」两行，`2lh + 3px`（`43px` / `39px`） | `68px` / `56px` | — |
| 3 | `ResourceMeter` (`showHostShare`) | `middle` | 节点详情 Pods 页签 CPU / 内存列，三行 `44px` | `69px` / `61px` | — |
| 4 | `views/market` 名称 + id 两行格 | `small` | 目录列表、Stack 实例、支撑资产名称列，`2lh`（`40px` / `36px`） | `57px` / `49px` | — |
| 5 | `views/market` 已部署 Helm Release 名称格 | `small` | 两行格（第二行上边距 `2px`），`2lh + 2px`（`42px` / `38px`） | `59px` / `51px` | — |
| 6 | `views/market` 镜像制品库平铺表 | `small` | auto 布局（名称最小宽 `270`），折两行 + 版本标签（`66px` / `60px`） | `83px` / `73px` | 更长名称折更多行不属登记范围；分组表为单行 `37/31px` |
| 7 | `views/sla` 服务表与接口表 | `middle` | 名称 + 副信息两行格，`2lh + 2px`（`42px` / `38px`） | `67px` / `55px` | — |
| 8 | `views/alerts` 活动告警平铺表「告警摘要与标签」格 | `middle` | 摘要一行 + `5px` 间隔 + 标签行（`47px` / `45px`） | `72px` / `62px` | — |
| 9 | `views/alerts` 静默规则表「静默原因与匹配标签」格 | `middle` | 两行格（`50px` / `48px`） | `75px` / `65px` | 备注展开行随内容增高（实测 `123/109px`）不属登记范围 |
| 10 | `views/alerts` AI 根因分诊表 | `middle` | 两行格（`44px` / `40px`） | `69px` / `57px` | — |
| 11 | `views/hosts/HostAssetsTab.tsx`（含 `HostMeter`） | `middle` | 固定两行（间隔 `3px`，首枚标签 + `+N` Tooltip），`2lh + 3px`（`43px` / `39px`） | `68px` / `56px` | 不随标签数量、系统名或长主机名折行变高 |

本清单目前由代码审查人工把关；`web/tests/tableRowHeightContract.test.ts` 负责守护令牌、内边距不可覆盖、`1lh` 容器与单边发丝线规则。
