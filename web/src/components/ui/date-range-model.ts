// <DateRangePicker> 的纯函数模型：antd RangePicker 的 dayjs/Date 互转、format、showTime、presets、disabledDate 语义，便于单测。
// 不依赖 dayjs：迁移期调用方可能仍传 dayjs 对象，这里按「有 toDate() 即视为 dayjs」鸭子类型转换，P5 删 antd 后自然退化为 Date。

export interface DateRangeValue {
  from?: Date
  to?: Date
}

export type DateLike = Date | number | string | { toDate: () => Date } | null | undefined

/** Date / 时间戳 / dayjs 对象 → Date；非法返回 undefined。 */
export function toDate(v: DateLike): Date | undefined {
  if (v === null || v === undefined) return undefined
  const d =
    v instanceof Date ? v : typeof v === 'number' || typeof v === 'string' ? new Date(v) : typeof v.toDate === 'function' ? v.toDate() : undefined
  return d && !Number.isNaN(d.getTime()) ? d : undefined
}

/** antd RangePicker 的 [start, end] 元组 → DateRangeValue。 */
export function fromTuple(t: readonly [DateLike, DateLike] | null | undefined): DateRangeValue {
  return t ? { from: toDate(t[0]), to: toDate(t[1]) } : {}
}

/** DateRangeValue → [start, end]（调用方需要 dayjs 时自行包 dayjs(x)）。 */
export function toTuple(r: DateRangeValue): [Date | null, Date | null] {
  return [r.from ?? null, r.to ?? null]
}

const pad = (n: number, len = 2) => String(n).padStart(len, '0')

/** 极简 format：支持 YYYY YY MM M DD D HH H hh h mm m ss s SSS A a（与 dayjs 同名 token），其余字符原样。 */
export function formatDate(d: Date, fmt = 'YYYY-MM-DD'): string {
  const h12 = d.getHours() % 12 === 0 ? 12 : d.getHours() % 12
  const map: Record<string, string> = {
    YYYY: pad(d.getFullYear(), 4),
    YY: pad(d.getFullYear() % 100),
    MM: pad(d.getMonth() + 1),
    M: String(d.getMonth() + 1),
    DD: pad(d.getDate()),
    D: String(d.getDate()),
    HH: pad(d.getHours()),
    H: String(d.getHours()),
    hh: pad(h12),
    h: String(h12),
    mm: pad(d.getMinutes()),
    m: String(d.getMinutes()),
    ss: pad(d.getSeconds()),
    s: String(d.getSeconds()),
    SSS: pad(d.getMilliseconds(), 3),
    A: d.getHours() < 12 ? 'AM' : 'PM',
    a: d.getHours() < 12 ? 'am' : 'pm',
  }
  return fmt.replace(/YYYY|YY|MM|M|DD|D|HH|H|hh|h|mm|m|ss|s|SSS|A|a/g, (tok) => map[tok])
}

export function formatRange(r: DateRangeValue, fmt = 'YYYY-MM-DD', separator = ' ~ '): string {
  if (!r.from && !r.to) return ''
  return `${r.from ? formatDate(r.from, fmt) : ''}${separator}${r.to ? formatDate(r.to, fmt) : ''}`
}

/** 'HH:mm:ss' / 'HH:mm' → [h, m, s]；非法返回 null。 */
export function parseTime(text: string): [number, number, number] | null {
  const m = /^(\d{1,2}):(\d{2})(?::(\d{2}))?$/.exec(text.trim())
  if (!m) return null
  const h = Number(m[1])
  const mi = Number(m[2])
  const s = Number(m[3] ?? 0)
  return h < 24 && mi < 60 && s < 60 ? [h, mi, s] : null
}

/** 把日期部分保留、时间部分替换为 timeText（showTime 用）。timeText 非法时原样返回。 */
export function withTime(d: Date, timeText: string, isEnd = false): Date {
  const t = parseTime(timeText)
  if (!t) return d
  const r = new Date(d)
  // 终点的 :59 秒按 dayjs endOf 口径补 999 毫秒，与 endOfDay() 一致，避免 23:59:59.500 的数据被排除
  r.setHours(t[0], t[1], t[2], isEnd && t[2] === 59 ? 999 : 0)
  return r
}

export function timeOf(d: Date | undefined, fallback: string): string {
  return d ? formatDate(d, 'HH:mm:ss') : fallback
}

export function startOfDay(d: Date): Date {
  const r = new Date(d)
  r.setHours(0, 0, 0, 0)
  return r
}

export function endOfDay(d: Date): Date {
  const r = new Date(d)
  r.setHours(23, 59, 59, 999)
  return r
}

/** 保证 from <= to（用户先点了较晚的日期时交换）。 */
export function normalizeRange(r: DateRangeValue): DateRangeValue {
  if (r.from && r.to && r.from.getTime() > r.to.getTime()) return { from: r.to, to: r.from }
  return r
}

export interface RangePreset {
  label: string
  /** 延迟计算，打开面板时取当前时间 */
  range: () => DateRangeValue
}

/** 常用预设（antd presets 的默认集合，调用方可自行传入覆盖）。 */
export function defaultPresets(now: () => Date = () => new Date()): RangePreset[] {
  const daysBack = (n: number): DateRangeValue => {
    const to = endOfDay(now())
    const from = startOfDay(now())
    from.setDate(from.getDate() - (n - 1))
    return { from, to }
  }
  return [
    { label: '今天', range: () => daysBack(1) },
    { label: '最近 7 天', range: () => daysBack(7) },
    { label: '最近 30 天', range: () => daysBack(30) },
    {
      label: '本月',
      range: () => {
        const n = now()
        return { from: startOfDay(new Date(n.getFullYear(), n.getMonth(), 1)), to: endOfDay(new Date(n.getFullYear(), n.getMonth() + 1, 0)) }
      },
    },
  ]
}

/** antd disabledDate(current) → react-day-picker 的 disabled matcher。 */
export function toDisabledMatcher(disabledDate?: (d: Date) => boolean): ((d: Date) => boolean) | undefined {
  return disabledDate ? (d) => disabledDate(d) : undefined
}
