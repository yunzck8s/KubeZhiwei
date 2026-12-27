// Select / Combobox 的纯函数模型：选项过滤、多选切换、选中项解析，以及带防抖与过期丢弃的远程搜索。
// 对应 antd Select 的 showSearch + filterOption/optionFilterProp、mode="multiple"、onSearch 远程搜索。

import type { ReactNode } from 'react'

export type OptionValue = string | number

export interface SelectOption<V extends OptionValue = OptionValue> {
  value: V
  label: string
  disabled?: boolean
  /** 选项图标（如供应商 Logo）。Select 与单选 Combobox 的触发器和选项行显示；多选标签不显示。label 仍是纯字符串，过滤与 title 用它。 */
  icon?: ReactNode
  /** 额外参与搜索的文本（antd optionFilterProp 的替代） */
  keywords?: string
  /** 下拉项副标题（仅在弹层列表中渲染，过滤与回显仍使用纯字符串 label） */
  description?: ReactNode
  /** 下拉项右侧辅助元素（如计数徽标） */
  trailing?: ReactNode
}

export type FilterOption<V extends OptionValue = OptionValue> = (query: string, option: SelectOption<V>) => boolean

/** 默认过滤：不区分大小写，匹配 label / keywords / String(value)。空查询全部通过。 */
export function defaultFilterOption<V extends OptionValue>(query: string, option: SelectOption<V>): boolean {
  const q = query.trim().toLowerCase()
  if (q === '') return true
  return [option.label, option.keywords ?? '', String(option.value)].some((s) => s.toLowerCase().includes(q))
}

export function filterOptions<V extends OptionValue>(
  options: readonly SelectOption<V>[],
  query: string,
  filter: FilterOption<V> = defaultFilterOption,
): SelectOption<V>[] {
  return options.filter((o) => filter(query, o))
}

/** 多选：已选则移除，未选则追加（保持选择顺序）。 */
export function toggleValue<V extends OptionValue>(values: readonly V[], v: V): V[] {
  return values.includes(v) ? values.filter((x) => x !== v) : [...values, v]
}

/**
 * 把受控的值解析成选项：先查当前 options，再查调用方维护的缓存（远程搜索时已选项可能不在当前结果里），
 * 都没有则以 String(value) 作 label，保证已选值永远可见、不会被搜索结果刷掉。
 */
export function resolveSelected<V extends OptionValue>(
  values: readonly V[],
  options: readonly SelectOption<V>[],
  cache: ReadonlyMap<V, SelectOption<V>>,
): SelectOption<V>[] {
  return values.map((v) => options.find((o) => o.value === v) ?? cache.get(v) ?? { value: v, label: String(v) })
}

/** antd tokenSeparators：按任一分隔符拆分，去空白、去空串、去重并保持顺序。 */
export function splitTokens(text: string, separators: readonly string[]): string[] {
  if (separators.length === 0) return text.trim() === '' ? [] : [text.trim()]
  let parts = [text]
  for (const sep of separators) parts = parts.flatMap((p) => p.split(sep))
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of parts) {
    const t = raw.trim()
    if (t !== '' && !seen.has(t)) {
      seen.add(t)
      out.push(t)
    }
  }
  return out
}

/** tags 模式：查询非空且与任何选项（label 或 value）都不完全相同时，给出一个「创建」选项。 */
export function creatableOption(query: string, options: readonly SelectOption<string>[]): SelectOption<string> | null {
  const q = query.trim()
  if (q === '') return null
  if (options.some((o) => o.value === q || o.label === q)) return null
  return { value: q, label: q }
}

export interface RemoteSearchOptions<T> {
  fetch: (query: string, signal: AbortSignal) => Promise<T>
  debounceMs?: number
  /** 查询长度不足时不请求，直接以 onResult 的空串约定由调用方处理；默认 0 */
  minChars?: number
  onStart?: () => void
  /** 查询长度不足 minChars（含清空）时调用：调用方据此清掉旧结果与 loading */
  onIdle?: () => void
  onResult: (result: T, query: string) => void
  onError?: (error: unknown, query: string) => void
}

export interface RemoteSearch {
  search: (query: string) => void
  cancel: () => void
}

/**
 * 远程搜索：防抖 + 新请求中止旧请求 + 过期响应丢弃（即使 fetch 实现忽略 signal 也不会回写旧结果）。
 * 防抖期间不触发 onStart，因此输入法组词中途（调用方只在 input-change 后调用）不会产生请求风暴。
 */
export function createRemoteSearch<T>(opts: RemoteSearchOptions<T>): RemoteSearch {
  const { debounceMs = 250, minChars = 0 } = opts
  let timer: ReturnType<typeof setTimeout> | null = null
  let seq = 0
  let controller: AbortController | null = null

  const cancel = () => {
    if (timer) clearTimeout(timer)
    timer = null
    seq++
    controller?.abort()
    controller = null
  }

  const search = (query: string) => {
    if (timer) clearTimeout(timer)
    timer = null
    controller?.abort()
    const mine = ++seq
    if (query.trim().length < minChars) {
      opts.onIdle?.()
      return
    }
    timer = setTimeout(() => {
      timer = null
      controller = new AbortController()
      const { signal } = controller
      opts.onStart?.()
      // fetch 可能同步抛错：统一当作被拒绝的 Promise，走 onError，而不是变成未捕获异常
      let pending: Promise<T>
      try {
        pending = opts.fetch(query, signal)
      } catch (e) {
        pending = Promise.reject(e)
      }
      pending.then(
        (result) => {
          if (mine === seq) opts.onResult(result, query)
        },
        (error: unknown) => {
          if (mine === seq && !signal.aborted) opts.onError?.(error, query)
        },
      )
    }, debounceMs)
  }

  return { search, cancel }
}
