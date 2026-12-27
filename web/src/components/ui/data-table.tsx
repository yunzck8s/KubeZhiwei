import { useEffect, useMemo, useRef, useState, type ComponentProps, type CSSProperties, type HTMLAttributes, type ReactNode, type UIEvent } from 'react'
import {
  getCoreRowModel,
  getFilteredRowModel,
  getPaginationRowModel,
  getSortedRowModel,
  useReactTable,
  type ColumnFiltersState,
  type SortingState,
} from '@tanstack/react-table'
import { useVirtualizer } from '@tanstack/react-virtual'
import { ChevronRight, ChevronsUpDown, Filter, MoveDown, MoveUp } from 'lucide-react'

import { cn } from '@/lib/cn'
import { Checkbox } from './checkbox'
import {
  nextSortOrder,
  rowIdOf,
  selectionState,
  skeletonRowIds,
  skeletonWidth,
  stickyOffsets,
  toColumnDefs,
  togglePageSelection,
  toSortingState,
  type ColumnFilterOption,
  fixedColumnsMissingWidth,
  type DataColumn,
  type RowKey,
  type SortOrder,
} from './data-table-model'
import { Pagination } from './pagination'
import { clampPage } from './pagination-model'
import { Popover, PopoverContent, PopoverTrigger } from './popover'
import { Skeleton } from './skeleton'
import { SimpleTooltip } from './tooltip'
import { Table, TableBody, TableCell, TableFooter, TableHead, TableHeader, TableRow } from './table'

export interface DataTablePagination {
  current?: number
  pageSize?: number
  /** 传入 total 即为服务端分页（manualPagination）；省略则按 data 长度客户端分页 */
  total?: number
  showSizeChanger?: boolean
  showTotal?: boolean | ((total: number, range: [number, number]) => string)
  pageSizeOptions?: readonly number[]
}

export interface DataTableChange {
  pagination: { current: number; pageSize: number }
  sorter: { key: string; order: SortOrder } | null
  filters: Record<string, ColumnFilterOption['value'][]>
}

export interface DataTableProps<T> {
  columns: readonly DataColumn<T>[]
  data: readonly T[]
  /** 字符串字段名或函数；缺省退化为下标（排序/过滤后下标会变，选中与展开会错位，务必给 rowKey） */
  rowKey?: RowKey<T>
  /** false 关闭分页；省略用默认 { pageSize: 20 } */
  pagination?: false | DataTablePagination
  /** 服务端排序/过滤：true 时表格不再自己排序过滤，只通过 onChange 通知 */
  manual?: boolean
  onChange?: (change: DataTableChange) => void
  /** 首次加载：表头常驻，仅 tbody 渲染 skeletonRows 行骨架（DESIGN §4.3 第 6 条）；不提供整表 loading 遮罩 */
  isInitialLoading?: boolean
  /** antd loading 的无遮罩替代：无数据时渲染骨架，已有数据时保持原行（仅 aria-busy），不提供整表遮罩 */
  loading?: boolean
  skeletonRows?: number
  tableLayout?: 'auto' | 'fixed'
  size?: 'small' | 'middle'
  /** 横向滚动：scroll.x 为 table 最小宽度；scroll.y 为 body 最大高度（粘性表头） */
  scroll?: { x?: number | string; y?: number }
  /** 长列表虚拟滚动（需要 scroll.y）；行高须一致 */
  virtual?: boolean
  /** 虚拟滚动的固定行高（px）。省略时行高随 size 与密度走（DESIGN §3 两档），由 measureElement 实测 */
  rowHeight?: number
  rowSelection?: {
    /** 选择列宽度，默认 40 */
    columnWidth?: number
    /** 选择列固定在左侧（Workloads 等宽表） */
    fixed?: boolean
    selectedRowKeys: readonly string[]
    onChange: (keys: string[], rows: T[]) => void
    getCheckboxProps?: (record: T) => { disabled?: boolean }
  }
  /**
   * columnTitle：展开列表头（antd expandable.columnTitle）；不传时表头放 sr-only 的「展开」，读屏不会遇到无名列。
   * 受控展开（antd 同名）：传 expandedRowKeys 即受控，展开 / 收起经 onExpandedRowsChange 通知；不传则表格自己持有。
   * showExpandColumn={false}：不渲染展开列（由别处的按钮控制展开）；展开行仍占满整行（colSpan = 实际列数）。
   */
  expandable?: {
    expandedRowRender: (record: T) => ReactNode
    rowExpandable?: (record: T) => boolean
    columnTitle?: ReactNode
    expandedRowKeys?: readonly string[]
    onExpandedRowsChange?: (keys: string[]) => void
    showExpandColumn?: boolean
  }
  onRow?: (record: T, index: number) => HTMLAttributes<HTMLTableRowElement>
  rowClassName?: string | ((record: T, index: number) => string)
  /** 页脚汇总行（antd summary） */
  summary?: ReactNode
  /** 空态：调用方传 <EmptyState />；缺省为文字 */
  emptyText?: ReactNode
  className?: string
}

/**
 * 替代 antd Table（@tanstack/react-table + shadcn Table）。
 * 覆盖：rowKey、客户端/服务端分页与排序、过滤、固定列（sticky）、横向滚动、行选择、展开行、onRow、骨架（表头常驻）、虚拟滚动。
 * 刻意不提供：`loading` 遮罩（用 isInitialLoading + 骨架）、`bordered`（单闭合边框）。
 * 固定列带滚动阴影（仅在对应一侧确有被遮住的内容时显示）。
 * shortcut: 嵌套表头(column group)与 rowSpan/colSpan 合并单元格未支持，出现使用者再加。
 */
function DataTable<T>({
  columns,
  data,
  rowKey,
  pagination,
  manual = false,
  onChange,
  isInitialLoading: initialLoadingProp = false,
  loading = false,
  skeletonRows = 8,
  tableLayout = 'auto',
  size = 'middle',
  scroll,
  virtual = false,
  rowHeight,
  rowSelection,
  expandable,
  onRow,
  rowClassName,
  summary,
  emptyText,
  className,
}: DataTableProps<T>) {
  const isInitialLoading = initialLoadingProp || (loading && data.length === 0)
  const paged = pagination !== false
  const pg = pagination === false || pagination === undefined ? {} : pagination
  const serverPaging = typeof pg.total === 'number'
  const [pageIndex, setPageIndex] = useState((pg.current ?? 1) - 1)
  const [pageSizeState, setPageSizeState] = useState(pg.pageSize ?? 20)
  const current = pg.current ?? pageIndex + 1
  const pageSize = pg.pageSize ?? pageSizeState
  const [sorting, setSorting] = useState<SortingState>(() => toSortingState(columns, 'defaultSortOrder'))
  const controlledSort = columns.some((c) => c.sortOrder !== undefined)
  const sortState = controlledSort ? toSortingState(columns, 'sortOrder') : sorting
  const [filters, setFilters] = useState<ColumnFiltersState>([])
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(new Set())

  const defs = useMemo(() => toColumnDefs(columns), [columns])
  // 页码上界先按 data 长度夹取；真正的总数（过滤后）在 table 建好后取 getPrePaginationRowModel（S8）
  // 页码上界按「过滤后」的行数夹取（建议 3）：先用列的 onFilter 数一遍，table 建好前就能得到（服务端过滤时 data 本身已过滤）
  const filteredCount = useMemo(() => {
    if (manual || serverPaging || filters.length === 0) return data.length
    return data.filter((rec) =>
      filters.every((f) => {
        const col = columns.find((c) => c.key === f.id)
        const vals = (f.value as ColumnFilterOption['value'][] | undefined) ?? []
        return !col?.onFilter || vals.length === 0 || vals.some((v) => col.onFilter!(v, rec))
      }),
    ).length
  }, [data, columns, filters, manual, serverPaging])
  const safeCurrent = serverPaging ? current : clampPage(current, filteredCount, pageSize)

  // eslint-disable-next-line react-hooks/incompatible-library -- TanStack Table 的返回值不会被下传给 memo 子组件，不需要 React Compiler 记忆化
  const table = useReactTable<T>({
    data: data as T[],
    columns: defs,
    getRowId: (row, index) => rowIdOf(rowKey, row, index),
    state: { sorting: sortState, columnFilters: filters, pagination: { pageIndex: safeCurrent - 1, pageSize } },
    manualSorting: manual,
    manualFiltering: manual,
    manualPagination: serverPaging,
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: getSortedRowModel(),
    getFilteredRowModel: getFilteredRowModel(),
    ...(paged && !serverPaging ? { getPaginationRowModel: getPaginationRowModel() } : {}),
    enableSortingRemoval: true,
  })

  const emit = (next: Partial<DataTableChange>) => {
    const s = (next.sorter !== undefined ? next.sorter : currentSorter(sortState)) ?? null
    onChange?.({
      pagination: next.pagination ?? { current: safeCurrent, pageSize },
      sorter: s,
      filters: next.filters ?? filtersToRecord(filters),
    })
  }

  const rows = table.getRowModel().rows
  const total = serverPaging ? (pg.total as number) : table.getPrePaginationRowModel().rows.length
  const offsets = useMemo(() => stickyOffsets(columns), [columns])
  // 全选只作用于可选行：被 getCheckboxProps 禁用的行不得被带入（B6，antd 同口径）
  const pageKeys = rows.filter((r) => !rowSelection?.getCheckboxProps?.(r.original).disabled).map((r) => r.id)
  const selectedSet = new Set(rowSelection?.selectedRowKeys ?? [])
  const selState = selectionState(pageKeys, selectedSet)
  const rowsOf = (keys: readonly string[]) => keys.flatMap((k) => { const r = table.getCoreRowModel().rowsById[k]; return r ? [r.original] : [] })
  const showExpandCol = Boolean(expandable) && expandable?.showExpandColumn !== false
  const colCount = columns.length + (rowSelection ? 1 : 0) + (showExpandCol ? 1 : 0)
  const expandedSet: ReadonlySet<string> = expandable?.expandedRowKeys ? new Set(expandable.expandedRowKeys) : expanded
  const toggleExpanded = (id: string) => {
    const n = new Set(expandedSet)
    if (!n.delete(id)) n.add(id)
    if (expandable?.expandedRowKeys === undefined) setExpanded(n)
    expandable?.onExpandedRowsChange?.([...n])
  }

  const scrollRef = useRef<HTMLDivElement>(null)
  const virtualizer = useVirtualizer({
    count: virtual && scroll?.y ? rows.length : 0,
    getScrollElement: () => scrollRef.current,
    // shortcut: 未实测前用舒适密度的两档值估算（45 / 37），挂载后由 measureElement 换成实测值；展开行的详情行不参与测量，虚拟滚动下不要同时用 expandable
    estimateSize: () => rowHeight ?? (size === 'small' ? 37 : 45),
    overscan: 8,
  })
  const useVirtualRows = virtual && Boolean(scroll?.y)
  const vItems = useVirtualRows ? virtualizer.getVirtualItems() : null
  const padTop = vItems && vItems.length > 0 ? vItems[0].start : 0
  const padBottom = vItems && vItems.length > 0 ? virtualizer.getTotalSize() - vItems[vItems.length - 1].end : 0
  const visibleRows = vItems ? vItems.map((v) => ({ row: rows[v.index], vIndex: v.index as number | undefined })) : rows.map((row) => ({ row, vIndex: undefined as number | undefined }))

  // 固定列：sticky 偏移 + 不透明底色（盖住横向滚动的内容）+ 滚动阴影（仅在对应一侧确有被遮住的内容时显示）
  // 只在「缺宽度的固定列集合」变化时警告一次（建议 7），不在每次渲染里重复刷
  const missingWidthKey = fixedColumnsMissingWidth(columns).join(',')
  useEffect(() => {
    if (import.meta.env?.DEV && missingWidthKey !== '') console.warn('[DataTable] 固定列缺少数字 width，sticky 偏移会错位: ' + missingWidthKey)
  }, [missingWidthKey])
  const [edgeScroll, setEdgeScroll] = useState({ left: false, right: false, top: false })
  const syncEdges = (el: HTMLElement) => {
    const left = el.scrollLeft > 0
    const right = el.scrollLeft + el.clientWidth < el.scrollWidth - 1
    const top = el.scrollTop > 0
    setEdgeScroll((p) => (p.left === left && p.right === right && p.top === top ? p : { left, right, top }))
  }
  useEffect(() => {
    if (scrollRef.current) syncEdges(scrollRef.current)
  }, [columns, data.length, scroll?.x, scroll?.y])
  const selWidth = rowSelection?.fixed ? (rowSelection.columnWidth ?? 40) : 0
  // ≤767px 固定列回到文档流（原 antd 规则 global.css「≤767px：固定列回到文档流」的等价物）：position 与阴影走类名而不是内联样式，
  // 这样 max-md 变体能直接覆盖，不需要强制优先级。left / right / z-index 对非定位单元格不生效，可以留在内联样式里。
  const STICKY_CELL = 'sticky max-md:static [box-shadow:var(--cds-sticky-shadow,none)] max-md:[box-shadow:none]'
  const stickyBg = (header: boolean) =>
    cn(
      STICKY_CELL,
      header
        ? 'bg-[var(--cds-surface-3)]'
        : 'bg-[var(--cds-surface-2)] group-hover/row:bg-[color-mix(in_srgb,var(--cds-surface-2),var(--cds-text-primary)_5%)] group-data-[selected=true]/row:bg-[color-mix(in_srgb,var(--cds-interact)_12%,var(--cds-surface-2))]',
    )
  const stickyStyle = (key: string, header: boolean): { style?: CSSProperties; className?: string } => {
    const o = offsets.get(key)
    if (!o) return {}
    const shadow =
      o.edge && o.left !== undefined && edgeScroll.left
        ? '6px 0 8px -6px color-mix(in srgb, var(--cds-text-primary) 18%, transparent)'
        : o.edge && o.right !== undefined && edgeScroll.right
          ? '-6px 0 8px -6px color-mix(in srgb, var(--cds-text-primary) 18%, transparent)'
          : undefined
    return {
      style: { left: o.left !== undefined ? o.left + selWidth : undefined, right: o.right, zIndex: header ? 3 : 2, '--cds-sticky-shadow': shadow } as CSSProperties,
      className: stickyBg(header),
    }
  }
  const selSticky = (header: boolean): { style?: CSSProperties; className?: string } =>
    rowSelection?.fixed ? { style: { left: 0, zIndex: header ? 3 : 2 }, className: stickyBg(header) } : {}
  // 行高两档（DESIGN §3「表格行高（两档）」，令牌见 tokens.css）：页面不得再覆盖单元格内边距。
  // 展开 / 选择列和数据列用同一档内边距，列里的控件包在 1lh 高的容器里，不会把行撑高
  const pad = size === 'small' ? 'py-[var(--cds-table-pad-y-sm)]' : 'py-[var(--cds-table-pad-y)]'

  return (
    <div data-slot="data-table" className={cn('flex w-full min-w-0 flex-col gap-2', className)}>
      <div
        ref={scrollRef}
        className="relative w-full overflow-x-auto"
        style={scroll?.y ? { maxHeight: scroll.y, overflowY: 'auto' } : undefined}
        onScroll={(e: UIEvent<HTMLDivElement>) => syncEdges(e.currentTarget)}
      >
        <Table style={{ tableLayout, minWidth: scroll?.x }}>
          <TableHeader
            data-scrolled={scroll?.y && edgeScroll.top ? 'true' : undefined}
            className={cn(
              scroll?.y && 'sticky top-0 z-[4] transition-shadow duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none',
              scroll?.y && edgeScroll.top && 'shadow-[0_6px_12px_-6px_color-mix(in_srgb,var(--cds-overlay)_24%,transparent)]',
            )}
          >
            <TableRow className="hover:bg-transparent">
              {showExpandCol && expandable ? (
                <TableHead className={expandable.columnTitle ? 'w-24 whitespace-nowrap' : 'w-8'}>
                  {expandable.columnTitle ?? <span className="sr-only">展开</span>}
                </TableHead>
              ) : null}
              {rowSelection ? (
                <TableHead className={cn('w-10', selSticky(true).className)} style={{ width: rowSelection.columnWidth, ...selSticky(true).style }}>
                  <Checkbox
                    aria-label="全选当前页"
                    checked={selState === 'all'}
                    indeterminate={selState === 'some'}
                    onCheckedChange={(on) => {
                      const keys = togglePageSelection(pageKeys, rowSelection.selectedRowKeys, on)
                      rowSelection.onChange(keys, rowsOf(keys))
                    }}
                  />
                </TableHead>
              ) : null}
              {columns.map((c) => {
                const sortable = Boolean(c.sorter)
                const order: SortOrder = sortState.find((s) => s.id === c.key)?.desc === undefined ? null : sortState.find((s) => s.id === c.key)!.desc ? 'descend' : 'ascend'
                const filterSel = (filters.find((f) => f.id === c.key)?.value as ColumnFilterOption['value'][] | undefined) ?? []
                const toggleSort = () => {
                  const nextOrder = nextSortOrder(order, c.sortDirections)
                  const nextState: SortingState = nextOrder ? [{ id: c.key, desc: nextOrder === 'descend' }] : []
                  if (!controlledSort) setSorting(nextState)
                  emit({ sorter: nextOrder ? { key: c.key, order: nextOrder } : null })
                }
                return (
                  <TableHead
                    key={c.key}
                    aria-sort={order === 'ascend' ? 'ascending' : order === 'descend' ? 'descending' : sortable ? 'none' : undefined}
                    style={{ width: c.width, minWidth: c.minWidth, textAlign: c.align, ...stickyStyle(c.key, true).style }}
                    className={cn(stickyStyle(c.key, true).className, sortable && 'cursor-pointer select-none hover:text-foreground', c.className)}
                    // 整个表头单元格可点（antd 同口径），只有一条路径：里面的排序按钮（键盘 Enter / Space 的落点）的点击冒泡到这里。
                    // 筛选图标与它的弹层（React 事件会穿过 Portal 冒泡）不触发排序。
                    onClick={
                      sortable
                        ? (e) => {
                            const target = e.target as HTMLElement
                            if (!e.currentTarget.contains(target) || target.closest('[data-slot="popover-trigger"]')) return
                            toggleSort()
                          }
                        : undefined
                    }
                  >
                    <div className={cn('inline-flex items-center gap-1', c.align === 'right' && 'justify-end', c.align === 'center' && 'justify-center')}>
                      {sortable ? (
                        <button
                          type="button"
                          data-slot="data-table-sort"
                          className="inline-flex items-center gap-1 font-semibold transition-colors hover:text-foreground"
                        >
                          {c.title}
                          {order === 'ascend' ? <MoveUp className="size-3 text-[var(--cds-interact)]" /> : order === 'descend' ? <MoveDown className="size-3 text-[var(--cds-interact)]" /> : <ChevronsUpDown className="size-3 opacity-60" />}
                        </button>
                      ) : (
                        c.title
                      )}
                      {c.filters && c.onFilter ? (
                        <Popover>
                          <PopoverTrigger
                            aria-label="筛选"
                            className={cn('inline-flex size-5 items-center justify-center rounded-cds-xs hover:bg-[var(--cds-fill-ghost-hover)]', filterSel.length > 0 && 'text-[var(--cds-interact)]')}
                          >
                            <Filter className="size-3" />
                          </PopoverTrigger>
                          <PopoverContent align="start" className="min-w-40">
                            <div className="flex max-h-[var(--available-height)] flex-col gap-1.5 overflow-y-auto">
                              {c.filters.map((f) => (
                                <label key={String(f.value)} className="flex items-center gap-2 text-body font-normal text-foreground">
                                  <Checkbox
                                    ignoreReadonly
                                    checked={filterSel.includes(f.value)}
                                    onCheckedChange={(on) => {
                                      const next = on ? [...filterSel, f.value] : filterSel.filter((v) => v !== f.value)
                                      const nextFilters = [...filters.filter((x) => x.id !== c.key), ...(next.length ? [{ id: c.key, value: next }] : [])]
                                      setFilters(nextFilters)
                                      setPageIndex(0)
                                      emit({ filters: filtersToRecord(nextFilters), pagination: { current: 1, pageSize } })
                                    }}
                                  />
                                  {f.text}
                                </label>
                              ))}
                            </div>
                          </PopoverContent>
                        </Popover>
                      ) : null}
                    </div>
                  </TableHead>
                )
              })}
            </TableRow>
          </TableHeader>
          <TableBody aria-busy={loading || undefined}>
            {isInitialLoading
              ? skeletonRowIds(skeletonRows).map((id, ri) => (
                  <TableRow key={id} className="hover:bg-transparent">
                    {showExpandCol ? <TableCell className={pad} /> : null}
                    {rowSelection ? <TableCell className={pad} /> : null}
                    {columns.map((c, ci) => (
                      <TableCell key={c.key} className={pad}>
                        <div className="flex h-[1lh] items-center">
                          <Skeleton className="h-[var(--cds-h-skeleton-line)]" style={{ width: skeletonWidth(ci, ri) }} />
                        </div>
                      </TableCell>
                    ))}
                  </TableRow>
                ))
              : rows.length === 0
                ? (
                  <TableRow className="hover:bg-transparent">
                    <TableCell colSpan={colCount} className="py-8 text-center text-[var(--cds-text-tertiary)]">
                      {emptyText ?? '暂无数据'}
                    </TableCell>
                  </TableRow>
                )
                : (
                  <>
                    {padTop > 0 ? <tr aria-hidden="true" style={{ height: padTop }} /> : null}
                    {visibleRows.map(({ row, vIndex }) => {
                      const rec = row.original
                      const idx = row.index
                      const extra = onRow?.(rec, idx) ?? {}
                      const cls = typeof rowClassName === 'function' ? rowClassName(rec, idx) : rowClassName
                      const isSel = selectedSet.has(row.id)
                      const canExpand = Boolean(expandable) && (expandable?.rowExpandable?.(rec) ?? true)
                      const isOpen = expandedSet.has(row.id)
                      return (
                        <ExpandableRow
                          key={row.id}
                          open={canExpand && isOpen}
                          colSpan={colCount}
                          detail={canExpand && isOpen ? expandable!.expandedRowRender(rec) : null}
                          rowProps={{
                            ...extra,
                            className: cn(extra.className, cls),
                            'data-selected': isSel ? 'true' : undefined,
                            style: { height: useVirtualRows ? rowHeight : undefined, ...extra.style },
                            // 虚拟滚动且没给固定行高：交给 measureElement 实测，行高就是 DESIGN §3 的两档值
                            ...(vIndex !== undefined && rowHeight === undefined ? { ref: virtualizer.measureElement, 'data-index': vIndex } : {}),
                          }}
                        >
                          {showExpandCol ? (
                            <TableCell className={cn('w-8 px-1', pad)}>
                              {canExpand ? (
                                <div className="flex h-[1lh] items-center">
                                  <button
                                    type="button"
                                    data-slot="data-table-expand"
                                    aria-label={isOpen ? '收起' : '展开'}
                                    aria-expanded={isOpen}
                                    onClick={() => toggleExpanded(row.id)}
                                    className="inline-flex size-5 shrink-0 items-center justify-center rounded-cds-xs transition-colors duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none hover:bg-[var(--cds-fill-ghost-hover)]"
                                  >
                                    <ChevronRight
                                      className={cn(
                                        'size-4 transition-[rotate] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none',
                                        isOpen && 'rotate-90',
                                      )}
                                    />
                                  </button>
                                </div>
                              ) : null}
                            </TableCell>
                          ) : null}
                          {rowSelection ? (
                            <TableCell className={cn('w-10', pad, selSticky(false).className)} style={{ width: rowSelection.columnWidth, ...selSticky(false).style }}>
                              <div className="flex h-[1lh] items-center">
                                <Checkbox
                                  aria-label="选择此行"
                                  checked={isSel}
                                  disabled={rowSelection.getCheckboxProps?.(rec).disabled}
                                  onCheckedChange={(on) => {
                                    const keys = on ? [...rowSelection.selectedRowKeys, row.id] : rowSelection.selectedRowKeys.filter((k) => k !== row.id)
                                    rowSelection.onChange(keys, rowsOf(keys))
                                  }}
                                />
                              </div>
                            </TableCell>
                          ) : null}
                          {columns.map((c) => {
                            const value = row.getValue(c.key)
                            const content = c.render ? c.render(value, rec, idx) : (value as ReactNode)
                            const sticky = stickyStyle(c.key, false)
                            return (
                              <TableCell
                                key={c.key}
                                className={cn(pad, CELL_BADGE_FIT, c.ellipsis && 'max-w-0 truncate', sticky.className, c.className)}
                                style={{ textAlign: c.align, ...sticky.style }}
                              >
                                {c.ellipsis && (typeof content === 'string' || typeof content === 'number') ? (
                                  <SimpleTooltip title={String(content)}>
                                    <span className="block truncate">{content}</span>
                                  </SimpleTooltip>
                                ) : (
                                  content
                                )}
                              </TableCell>
                            )
                          })}
                        </ExpandableRow>
                      )
                    })}
                    {padBottom > 0 ? <tr aria-hidden="true" style={{ height: padBottom }} /> : null}
                  </>
                )}
          </TableBody>
          {summary ? <TableFooter>{summary}</TableFooter> : null}
        </Table>
      </div>
      {paged && !isInitialLoading && total > 0 ? (
        <Pagination
          current={safeCurrent}
          pageSize={pageSize}
          total={total}
          showSizeChanger={pg.showSizeChanger}
          showTotal={pg.showTotal}
          pageSizeOptions={pg.pageSizeOptions}
          onChange={(p, s) => {
            setPageIndex(p - 1)
            setPageSizeState(s)
            emit({ pagination: { current: p, pageSize: s } })
          }}
        />
      ) : null}
    </div>
  )
}

// Badge（24 / 20px）比一行正文（20 / 18px）高，放进单元格会把行撑高 4 / 2px，带状态列的行就和纯文本行不等高（审查 Y2）。
// 用负外边距把它的外边距盒收回到一行正文高；视觉上 Badge 在上下内边距里各溢出 2 / 1px，不影响布局。
// Mono（等宽字体的行内元素）与 .cds-copy-trigger（带 20px 复制钮的名称 / IP 格）同理：它们的行内盒与正文 strut 基线不齐，
// 舒适密度多撑 1px（46）、紧凑多撑 2px（37）。align-top 把行内盒顶到行首，复制触发器的高度钉成一行正文高（R4-B1a 合并实测，Y3）。
// 行内 ⋮ 触发钮（RowActions，data-row-actions）与 Badge 同法：24px 按钮用负外边距收回到一行正文高，不在 RowActions 本体里套 1lh 容器（P0c 审查应改 1）。
// shortcut: 其它更高的控件（xs 按钮等）仍会撑高行，出现了再按同样办法加。
const CELL_BADGE_FIT = '[&_[data-slot=badge]]:align-top [&_[data-slot=badge]]:my-[calc((var(--cds-leading-body)_-_var(--cds-h-control--xs))_/_2)] [&_[data-row-actions]]:align-top [&_[data-row-actions]]:my-[calc((var(--cds-leading-body)_-_var(--cds-h-control--xs))_/_2)] [&_.tabular-nums]:align-top [&_.cds-copy-trigger]:h-[1lh] [&_.cds-copy-trigger]:align-top'

function ExpandableRow({
  children,
  rowProps,
  open,
  colSpan,
  detail,
}: {
  children: ReactNode
  rowProps: ComponentProps<'tr'> & { 'data-selected'?: 'true'; 'data-index'?: number }
  open: boolean
  colSpan: number
  detail: ReactNode
}) {
  const [revealed, setRevealed] = useState(open)
  const [prevOpen, setPrevOpen] = useState(open)
  if (prevOpen !== open) {
    setPrevOpen(open)
    setRevealed(false)
  }
  useEffect(() => {
    if (!open) return
    const id = requestAnimationFrame(() => setRevealed(true))
    return () => cancelAnimationFrame(id)
  }, [open])

  return (
    <>
      <TableRow {...rowProps}>{children}</TableRow>
      {open ? (
        <TableRow className="hover:bg-transparent">
          <TableCell colSpan={colSpan} className="bg-[var(--cds-surface-3)]">
            <div className="cds-grid-collapse motion-reduce:transition-none" data-open={revealed ? 'true' : 'false'}>
              <div className="cds-grid-collapse-inner">{detail}</div>
            </div>
          </TableCell>
        </TableRow>
      ) : null}
    </>
  )
}

function currentSorter(s: SortingState): { key: string; order: SortOrder } | null {
  return s.length ? { key: s[0].id, order: s[0].desc ? 'descend' : 'ascend' } : null
}

function filtersToRecord(f: ColumnFiltersState): Record<string, ColumnFilterOption['value'][]> {
  return Object.fromEntries(f.map((x) => [x.id, x.value as ColumnFilterOption['value'][]]))
}

export { DataTable }
