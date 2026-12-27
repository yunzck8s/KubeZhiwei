// Pagination / DataTable 分页的纯函数模型（antd Pagination 语义）。

export const DEFAULT_PAGE_SIZE_OPTIONS = [10, 20, 50, 100] as const

export function totalPagesOf(total: number, pageSize: number): number {
  return Math.max(1, Math.ceil(Math.max(0, total) / Math.max(1, pageSize)))
}

/** 把页码夹到 [1, totalPages]（删除当前页最后一条后页码回退、total 缩小时使用）。 */
export function clampPage(page: number, total: number, pageSize: number): number {
  return Math.min(Math.max(1, Math.floor(page) || 1), totalPagesOf(total, pageSize))
}

export type PageItem = number | 'ellipsis-left' | 'ellipsis-right'

/**
 * 页码条：总页数 ≤ 7 全部显示；否则首尾页常驻，当前页前后各 1 页，其余折叠为省略号。
 * 例：current=1,total=20 → 1 2 3 4 5 … 20；current=10 → 1 … 9 10 11 … 20；current=20 → 1 … 16 17 18 19 20。
 */
export function pageItems(current: number, totalPages: number): PageItem[] {
  if (totalPages <= 7) return Array.from({ length: totalPages }, (_, i) => i + 1)
  const c = Math.min(Math.max(1, current), totalPages)
  if (c <= 4) return [1, 2, 3, 4, 5, 'ellipsis-right', totalPages]
  if (c >= totalPages - 3) return [1, 'ellipsis-left', ...Array.from({ length: 5 }, (_, i) => totalPages - 4 + i)]
  return [1, 'ellipsis-left', c - 1, c, c + 1, 'ellipsis-right', totalPages]
}

/** antd showTotal 的中文默认文案。 */
export function totalText(total: number, range: [number, number]): string {
  return total === 0 ? '共 0 条' : `第 ${range[0]}-${range[1]} 条，共 ${total} 条`
}

export function pageRange(current: number, pageSize: number, total: number): [number, number] {
  if (total === 0) return [0, 0]
  return [(current - 1) * pageSize + 1, Math.min(current * pageSize, total)]
}

/** 改每页条数后：保持当前首条记录尽量留在页内（antd 行为：回到第 1 页即可，这里取更稳妥的「保持首条所在页」）。 */
export function pageAfterSizeChange(current: number, oldSize: number, newSize: number, total: number): number {
  if (newSize <= 0) return 1 // 非法尺寸：除以 0 会得到 Infinity 并被夹到末页，回到第 1 页更稳妥
  const firstIndex = (current - 1) * oldSize
  return clampPage(Math.floor(firstIndex / newSize) + 1, total, newSize)
}
