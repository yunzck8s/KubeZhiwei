// 工作负载列表的表格与分页脚（来自原 Workloads.tsx 的 columns / <Table> / <Pagination>，已改用 shadcn DataTable）。
import type { ReactNode } from 'react'
import { Badge, CopyButton, Dot, MiddleEllipsisMono, Mono } from '../../components/ui'
import { DataTable } from '../../components/ui/data-table'
import type { DataTableChange } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Pagination } from '../../components/ui/pagination'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { ACTION_WIDTH, NS_WIDTH } from '../../components/list'
import { CellLine } from './CellLine'
import { shortContainerImage } from './controllerActionsModel'
import { NAME_MIN_WIDTH, SELECT_WIDTH, STATUS_WIDTH } from './workloadsListModel'
import type { Cell, Row, TabKey, TrailingCol } from './workloadsListModel'

/** 镜像单元格：显示 名称:tag，Tooltip 给完整地址，鼠标悬停时显现复制按钮（需阻止冒泡，否则触发行跳转） */
function ImageCell({ full }: { full: string }) {
  if (full === '—') return <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>—</Mono>
  return (
    <span className="cds-copy-trigger" onClick={(e) => e.stopPropagation()} style={{ maxWidth: '100%' }}>
      <SimpleTooltip title={full}>
        <span className="block min-w-0 text-[var(--cds-text-tertiary)]">
          {/* Mono 自己做块级截断：行内 Mono（12px 等宽字体）放进 20px 行高的块里会把行盒撑到 21px，表格行多出 1px */}
          <Mono style={{ fontSize: 12, display: 'block', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{shortContainerImage(full)}</Mono>
        </span>
      </SimpleTooltip>
      <CopyButton text={full} size="xxs" iconOnly revealOnHover title="复制完整镜像地址" />
    </span>
  )
}

/** 数据单元格渲染：node 优先；image 走 ImageCell；muted 次要小字；faint 浅色；默认等宽加粗 */
function renderCell(c?: Cell): ReactNode {
  if (!c) return '—'
  if (c.node) return c.node
  if (c.kind === 'image') return <CellLine><ImageCell full={c.text} /></CellLine>
  if (c.kind === 'muted') return <CellLine><Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{c.text}</Mono></CellLine>
  if (c.kind === 'faint') return <CellLine><span className="font-semibold text-[var(--cds-text-tertiary)]">{c.text}</span></CellLine>
  return <CellLine><Mono style={{ fontWeight: 600 }}>{c.text}</Mono></CellLine>
}

export interface VisibleTrailingCol extends TrailingCol {
  /** 在 Row.cells 里的下标（次要列被剔除后下标不变） */
  cellIndex: number
}

export interface PodSort {
  field: 'cpu' | 'memory'
  order: 'asc' | 'desc'
}

export function WorkloadsTable({
  tab,
  rows,
  isInitialLoading,
  showNs,
  trailing,
  selectable,
  checkedKeys,
  canSelect,
  onCheckedChange,
  podSort,
  onSort,
  onRowOpen,
  renderActions,
}: {
  tab: TabKey
  rows: Row[]
  isInitialLoading: boolean
  /** 顶栏未选命名空间时才显示命名空间列 */
  showNs: boolean
  trailing: VisibleTrailingCol[]
  selectable: boolean
  checkedKeys: string[]
  canSelect: (r: Row) => boolean
  onCheckedChange: (keys: string[]) => void
  podSort: PodSort | null
  onSort: (sorter: DataTableChange['sorter']) => void
  onRowOpen: (r: Row) => void
  renderActions: (r: Row) => ReactNode
}) {
  // 表格总宽下限 = 定宽列之和 + 名称列保底：宽屏时表格宽 = 容器宽、多余空间归名称列；窄屏退到此值后横向滚动
  const scrollX =
    (selectable ? SELECT_WIDTH : 0) +
    NAME_MIN_WIDTH +
    (showNs ? NS_WIDTH : 0) +
    STATUS_WIDTH +
    trailing.reduce((sum, c) => sum + c.width, 0) +
    ACTION_WIDTH

  const columns: DataColumn<Row>[] = [
    {
      key: 'name',
      title: '名称',
      minWidth: NAME_MIN_WIDTH,
      fixed: 'left',
      render: (_, r) => (
        <CellLine>
          <MiddleEllipsisMono text={r.name} copyable style={{ fontWeight: 600, color: 'var(--cds-info)' }} />
        </CellLine>
      ),
    },
    ...(showNs
      ? [
          {
            key: 'namespace',
            title: '命名空间',
            width: NS_WIDTH,
            render: (_: unknown, r: Row) => (
              <CellLine>
                <Mono style={{ color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>{r.namespace}</Mono>
              </CellLine>
            ),
          } satisfies DataColumn<Row>,
        ]
      : []),
    {
      key: 'status',
      title: '状态',
      width: STATUS_WIDTH,
      render: (_, r) => (
        // 相位与就绪数合并成一列：就绪不足时把分数标橙加粗，一眼能看出哪些容器没起来
        <div className="flex items-center gap-1">
          <Badge status={r.status}>
            <Dot color={r.ok ? 'var(--cds-success)' : 'var(--cds-warning)'} /> {r.status}
          </Badge>
          {r.ready && (
            <Mono
              style={{
                fontWeight: 600,
                color: !r.ok || r.ready.ready < r.ready.total ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)',
              }}
            >
              {r.ready.ready}/{r.ready.total}
            </Mono>
          )}
        </div>
      ),
    },
    ...trailing.map(
      (c): DataColumn<Row> => ({
        key: c.title,
        title: c.title,
        width: c.width,
        align: c.align,
        ...(c.sortKey
          ? {
              sorter: true,
              sortDirections: ['descend', 'ascend'] as const,
              sortOrder: podSort?.field === c.sortKey ? (podSort.order === 'asc' ? 'ascend' : 'descend') : null,
            }
          : {}),
        // 12px 的行内内容放进 13px 单元格会让行盒多出 1px（基线错位），外包一层 12px 的块把行盒收回 20px
        render: (_, r) => (c.title === '运行时长' ? <div style={{ fontSize: 12 }}>{renderCell(r.cells[c.cellIndex])}</div> : renderCell(r.cells[c.cellIndex])),
      }),
    ),
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      fixed: 'right',
      className: 'wl-actions-cell',
      // 阻止冒泡：整格点击 ⋮ 均不触发行点击（跳转 / 抽屉）
      render: (_, r) => (
        <span onClick={(e) => e.stopPropagation()} className="flex h-[1lh] items-center justify-center">
          {renderActions(r)}
        </span>
      ),
    },
  ]

  return (
    <DataTable<Row>
      columns={columns}
      data={rows}
      rowKey={(r) => `${r.namespace}/${r.name}`}
      pagination={false}
      manual
      tableLayout="fixed"
      isInitialLoading={isInitialLoading}
      scroll={{ x: scrollX }}
      onChange={(c) => {
        if (tab === 'pods') onSort(c.sorter)
      }}
      rowSelection={
        selectable && !isInitialLoading
          ? {
              columnWidth: SELECT_WIDTH,
              fixed: true,
              selectedRowKeys: checkedKeys,
              getCheckboxProps: (r) => ({ disabled: !canSelect(r) }),
              onChange: onCheckedChange,
            }
          : undefined
      }
      onRow={(r) => ({
        className: 'cursor-pointer',
        onClick: (e) => {
          // 点击多选列（含复选框的格，仅可多选时存在）或操作列（wl-actions-cell）不触发行跳转；行点击只是鼠标快捷方式，键盘走 ⋮ 菜单的「详情」
          const td = (e.target as HTMLElement).closest('td')
          if (!td) return
          if (td.querySelector('[aria-label="选择此行"]')) return
          if (td.classList.contains('wl-actions-cell')) return
          onRowOpen(r)
        },
      })}
    />
  )
}

/** 列表卡片底部分页脚：每页 8 / 15 / 30；改每页条数后停在原页第一条所在的页（由 Pagination 计算） */
export function WorkloadsPager({
  page,
  pageSize,
  total,
  onChange,
}: {
  page: number
  pageSize: number
  total: number
  onChange: (page: number, pageSize: number) => void
}) {
  if (total <= 0) return null
  return (
    <div className="flex justify-end px-5 py-3" style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
      <Pagination
        current={page}
        pageSize={pageSize}
        total={total}
        showSizeChanger
        pageSizeOptions={[8, 15, 30]}
        showTotal={(t) => `共 ${t} 条`}
        onChange={onChange}
      />
    </div>
  )
}
