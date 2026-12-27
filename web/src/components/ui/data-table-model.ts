// <DataTable> 的纯函数模型：antd Table 列定义 → @tanstack/react-table ColumnDef 的适配，以及固定列偏移、骨架行、排序状态流转。
// 本文件不含 JSX，可直接被 node --test 加载；渲染层见 data-table.tsx。
import type { ColumnDef, FilterFn, SortingFn } from '@tanstack/react-table'
import type { ReactNode } from 'react'

export type SortOrder = 'ascend' | 'descend' | null

export interface ColumnFilterOption {
  text: ReactNode
  value: string | number | boolean
}

/** 表格列定义（仅保留业务所需属性）。 */
export interface DataColumn<T> {
  key: string
  title: ReactNode
  /** 取值路径：'a' / ['a','b'] / 'a.b'；省略则 render 收到整行 */
  dataIndex?: string | readonly string[]
  render?: (value: unknown, record: T, index: number) => ReactNode
  /** 像素宽度；fixed 列必须给数字宽度才能算 sticky 偏移 */
  width?: number
  minWidth?: number
  align?: 'left' | 'center' | 'right'
  fixed?: 'left' | 'right'
  /** 单行省略（配合 tableLayout="fixed"）；完整内容用 <MiddleEllipsisMono> 或 Tooltip 另行提供 */
  ellipsis?: boolean
  /** true：按 dataIndex 值默认比较；函数：自定义比较（与 antd 一致 (a,b)=>number，升序语义） */
  sorter?: boolean | ((a: T, b: T) => number)
  /** 受控排序（antd sortOrder）；undefined 表示不受控 */
  /** antd sortDirections：点击循环的方向集合，默认 ['ascend','descend'] */
  sortDirections?: readonly Exclude<SortOrder, null>[]
  sortOrder?: SortOrder
  defaultSortOrder?: SortOrder
  filters?: ColumnFilterOption[]
  /** 返回 true 保留；filters 多选之间为「或」 */
  onFilter?: (value: ColumnFilterOption['value'], record: T) => boolean
  className?: string
}

export function getByPath(record: unknown, path: string | readonly string[] | undefined): unknown {
  if (path === undefined) return record
  const keys = typeof path === 'string' ? path.split('.') : path
  let cur: unknown = record
  for (const k of keys) {
    if (cur === null || cur === undefined) return undefined
    cur = (cur as Record<string, unknown>)[k]
  }
  return cur
}

/** 默认比较：数字按数值，Date 按时间，其余按本地化字符串；null/undefined 在升序里排最后，降序时 TanStack 整体取反，所以会排最前。 */
export function defaultCompare(a: unknown, b: unknown): number {
  const an = a === null || a === undefined
  const bn = b === null || b === undefined
  if (an || bn) return an && bn ? 0 : an ? 1 : -1
  if (typeof a === 'number' && typeof b === 'number') return a - b
  if (a instanceof Date && b instanceof Date) return a.getTime() - b.getTime()
  return String(a).localeCompare(String(b), 'zh-CN', { numeric: true })
}

/** antd 排序点击循环：默认 升序 → 降序 → 取消（directions 可裁剪，如只允许降序/取消）。 */
export function nextSortOrder(current: SortOrder, directions: readonly Exclude<SortOrder, null>[] = ['ascend', 'descend']): SortOrder {
  const cycle: SortOrder[] = [...directions, null]
  const i = cycle.indexOf(current)
  return cycle[(i + 1) % cycle.length]
}

/** 受控 sortOrder / defaultSortOrder → TanStack SortingState。 */
export function toSortingState<T>(columns: readonly DataColumn<T>[], pick: 'sortOrder' | 'defaultSortOrder'): { id: string; desc: boolean }[] {
  return columns.flatMap((c) => {
    const o = c[pick]
    return o ? [{ id: c.key, desc: o === 'descend' }] : []
  })
}

/** DataColumn[] → ColumnDef[]。排序/过滤交给 TanStack 的 getSortedRowModel / getFilteredRowModel（客户端模式）。 */
export function toColumnDefs<T>(columns: readonly DataColumn<T>[]): ColumnDef<T>[] {
  return columns.map((c) => {
    const sortingFn: SortingFn<T> | undefined =
      typeof c.sorter === 'function'
        ? (a, b) => (c.sorter as (x: T, y: T) => number)(a.original, b.original)
        : c.sorter
          ? (a, b) => defaultCompare(getByPath(a.original, c.dataIndex), getByPath(b.original, c.dataIndex))
          : undefined
    const filterFn: FilterFn<T> | undefined =
      c.onFilter && c.filters
        ? (row, _id, selected: unknown) => {
            const vals = (selected as ColumnFilterOption['value'][]) ?? []
            return vals.length === 0 || vals.some((v) => c.onFilter!(v, row.original))
          }
        : undefined
    return {
      id: c.key,
      accessorFn: (row) => getByPath(row, c.dataIndex),
      header: () => c.title,
      enableSorting: Boolean(c.sorter),
      enableColumnFilter: Boolean(filterFn),
      ...(sortingFn ? { sortingFn } : {}),
      ...(filterFn ? { filterFn } : {}),
      // 升序优先；无值排最后由 defaultCompare 保证，不依赖 TanStack 的 sortUndefined
      sortUndefined: false,
      meta: { column: c },
    } as ColumnDef<T>
  })
}

export interface StickyOffset {
  left?: number
  right?: number
  /** 同侧固定列的最后一个（用于绘制分隔阴影） */
  edge?: boolean
}

/** 固定列 sticky 偏移：左固定列从左累加宽度，右固定列从右累加。缺 width 的 fixed 列视为 0 宽度并在开发期可被测试发现。 */
export function stickyOffsets<T>(columns: readonly DataColumn<T>[]): Map<string, StickyOffset> {
  const out = new Map<string, StickyOffset>()
  let left = 0
  const leftCols = columns.filter((c) => c.fixed === 'left')
  leftCols.forEach((c, i) => {
    out.set(c.key, { left, edge: i === leftCols.length - 1 })
    left += c.width ?? 0
  })
  let right = 0
  const rightCols = columns.filter((c) => c.fixed === 'right')
  for (let i = rightCols.length - 1; i >= 0; i--) {
    const c = rightCols[i]
    out.set(c.key, { right, edge: i === 0 })
    right += c.width ?? 0
  }
  return out
}

/**
 * 缺宽度、会让别的固定列 sticky 偏移错位的固定列——DataTable 在开发模式下据此 console.warn。
 * 每一侧最靠近滚动区的那一列（左侧最后一个、右侧第一个）的宽度不参与任何偏移计算（见 stickyOffsets），允许只写 minWidth；
 * 其余固定列必须写数字 width。名称列这类「唯一左固定列、宽度随内容」因此不再误报（WL-W 交接 §5.2）。
 */
export function fixedColumnsMissingWidth<T>(columns: readonly DataColumn<T>[]): string[] {
  const left = columns.filter((c) => c.fixed === 'left')
  const right = columns.filter((c) => c.fixed === 'right')
  const exempt = new Set([left[left.length - 1]?.key, right[0]?.key])
  return [...left, ...right].filter((c) => typeof c.width !== 'number' && !exempt.has(c.key)).map((c) => c.key)
}

export type RowKey<T> = string | ((record: T) => string)

export function rowIdOf<T>(rowKey: RowKey<T> | undefined, record: T, index: number): string {
  if (typeof rowKey === 'function') return rowKey(record)
  if (typeof rowKey === 'string') return String((record as Record<string, unknown>)[rowKey] ?? index)
  return String(index)
}

/**
 * 骨架行（对应 buildTableSkeleton）：表头常驻，仅 tbody 渲染同行高骨架。
 * 注意：不伪造业务字段凑 rowKey，骨架行用独立渲染路径，rowId 恒为 `__skeleton_${i}`。
 */
export function skeletonRowIds(n: number): string[] {
  return Array.from({ length: Math.max(0, n) }, (_, i) => `__skeleton_${i}`)
}

/** 骨架单元格宽度：按列宽/对齐给出稳定的百分比（不随机，避免每次渲染闪动）。 */
export function skeletonWidth(columnIndex: number, rowIndex: number): string {
  const steps = [62, 48, 74, 55, 68]
  return `${steps[(columnIndex * 3 + rowIndex) % steps.length]}%`
}

/** 受控选中键的「全选当前页」状态。pageKeys 必须已排除被 getCheckboxProps 禁用的行（B6）。 */
export function selectionState(pageKeys: readonly string[], selected: ReadonlySet<string>): 'none' | 'some' | 'all' {
  if (pageKeys.length === 0) return 'none'
  const n = pageKeys.filter((k) => selected.has(k)).length
  return n === 0 ? 'none' : n === pageKeys.length ? 'all' : 'some'
}

export function togglePageSelection(pageKeys: readonly string[], selected: readonly string[], on: boolean): string[] {
  const set = new Set(selected)
  for (const k of pageKeys) {
    if (on) set.add(k)
    else set.delete(k)
  }
  return [...set]
}
