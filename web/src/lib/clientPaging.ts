// 前端切片分页。列表在拿到全量 items 并完成状态过滤后，再按页切给表格。

export interface ClientPage<T> {
  items: T[]
  page: number
  total: number
}

/** 按 page/pageSize 切片。页码小于 1 或超过末页时钳回合法页；空集停在第 1 页。 */
export function paginateClient<T>(items: readonly T[], page: number, pageSize: number): ClientPage<T> {
  const total = items.length
  const size = Number.isFinite(pageSize) && pageSize > 0 ? Math.floor(pageSize) : Math.max(total, 1)
  const pageCount = Math.max(1, Math.ceil(total / size))
  const requested = Number.isFinite(page) ? Math.floor(page) : 1
  const current = Math.min(Math.max(requested, 1), pageCount)
  const start = (current - 1) * size
  return { items: items.slice(start, start + size), page: current, total }
}
