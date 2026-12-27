// 通用格式化工具

export const MONO = "'JetBrains Mono Variable', 'JetBrains Mono', monospace"

export function fmtSize(n?: number | null): string {
  return formatBytes(n)
}

export function fmtTime(iso?: string | number | null): string {
  if (iso === undefined || iso === null || iso === '') return '—'
  const t = typeof iso === 'number' ? new Date(iso < 1e12 ? iso * 1000 : iso) : new Date(iso)
  if (Number.isNaN(t.getTime())) return '—'
  return t.toLocaleString('zh-CN', { hour12: false })
}
/** 由创建时间计算相对存活时长（如 18d / 6h / 12m），对齐 kubectl 风格 */
export function age(creationTimestamp?: string): string {
  if (!creationTimestamp) return '—'
  const t = new Date(creationTimestamp).getTime()
  if (Number.isNaN(t)) return '—'
  let s = Math.floor((Date.now() - t) / 1000)
  if (s < 0) s = 0
  const d = Math.floor(s / 86400)
  if (d > 0) return `${d}d`
  const h = Math.floor(s / 3600)
  if (h > 0) return `${h}h`
  const m = Math.floor(s / 60)
  if (m > 0) return `${m}m`
  return `${s}s`
}

export function pct(n: number, total: number): number {
  if (!total) return 0
  return Math.round((n / total) * 100)
}

export function clockNow(): string {
  return new Date().toLocaleTimeString('zh-CN', { hour12: false })
}

/** 字节数 → 人类可读（482 MB / 1.2 GB） */
export function formatBytes(n?: number | null): string {
  if (n === undefined || n === null || Number.isNaN(n)) return '—'
  if (n <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = n
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v >= 100 ? Math.round(v) : v.toFixed(1)} ${units[i]}`
}

const pad2 = (x: number) => String(x).padStart(2, '0')
const validDate = (d: Date) => !Number.isNaN(d.getTime()) && d.getFullYear() >= 2000

/** 时间 → "MM-DD HH:mm"（Go 零值时间返回 —） */
export function formatTime(s?: string | null): string {
  if (!s) return '—'
  const d = new Date(s)
  if (!validDate(d)) return '—'
  return `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`
}

/** 时间 → "MM-DD HH:mm:ss"（用于产物版本区分，Go 零值时间返回 —） */
export function formatTimeWithSeconds(s?: string | null): string {
  if (!s) return '—'
  const d = new Date(s)
  if (!validDate(d)) return '—'
  return `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`
}

/** 时间 → "YYYY-MM-DD HH:mm:ss"（Go 零值时间返回 —） */
export function formatDateTime(s?: string | null): string {
  if (!s) return '—'
  const d = new Date(s)
  if (!validDate(d)) return '—'
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`
}

/** 时间戳 → "YYYY-MM-DD HH:mm:ss（5d前）"，空值返回 — */
export function formatDateTimeWithAge(ts?: string | null): string {
  if (!ts) return '—'
  return `${formatDateTime(ts)}（${age(ts)}前）`
}

/**
 * 工具入参的紧凑 JSON 预览，超长截断。
 * 消息流的工具卡与右侧面板时间线共用——两边都要能看到**未经 describeTool 截断**的原始参数
 * （describeTool 会把 Bash 命令截到 56 字、PromQL 截到 48 字，那是给一行摘要用的，不是全貌）。
 */
export function shortJson(v: unknown, max = 140): string {
  let s: string
  try {
    s = JSON.stringify(v)
  } catch {
    s = String(v)
  }
  if (!s) return ''
  return s.length > max ? `${s.slice(0, max)}…` : s
}
