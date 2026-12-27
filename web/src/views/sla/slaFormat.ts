// SLA 页面树共用的常量与格式化函数（来自 Sla.tsx 原 77-160 行，逐字搬移；不含 antd）
import type { TimeRange } from '../../api/monitor'

// 延迟分位配色。ECharts canvas 渲染器无法解析 var()，故保留同源 Hex 常量（DESIGN.md §1.1 豁免）；
// DOM 图例必须复用同一常量，否则浅色模式下图例色块会与折线颜色分叉。
export const QUANTILE_COLOR = {
  avg: '#38bdf8',
  p50: '#94a3b8',
  p95: '#818cf8',
  p99: '#f472b6',
} as const

export const fmtLatencyAxisMs = (v: number): string => {
  if (!Number.isFinite(v)) return '—'
  if (v >= 1000) return `${(v / 1000).toFixed(2)} s`
  if (v > 0 && v < 10) return `${Number(v.toFixed(2))} ms`
  return `${Math.round(v)} ms`
}

export const SOURCE_LABELS: Record<string, string> = {
  custom: '自定义映射',
  gateway: '网关路由',
  nacos: 'Nacos 服务',
  prefix: 'URL 前缀',
}

// ===== 格式化 =====
export const fmtMs = (sec: number) => `${Math.round(sec * 1000)} ms`
export const fmtAvail = (v: number) => `${(v * 100).toFixed(3)}%`
export const fmtPct = (v: number, digits = 2) => `${(v * 100).toFixed(digits)}%`
export const fmtReq = (n: number) => {
  if (n >= 1e6) return `${(n / 1e6).toFixed(2)}M`
  if (n >= 1e3) return `${(n / 1e3).toFixed(1)}k`
  return String(Math.round(n))
}

export const fmtPointTime = (ts: string, range: TimeRange) => {
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ts
  const p = (n: number) => String(n).padStart(2, '0')
  const hm = `${p(d.getHours())}:${p(d.getMinutes())}`
  return range === '7d' || range === '30d' ? `${p(d.getMonth() + 1)}-${p(d.getDate())} ${hm}` : hm
}

export const fmtReqTime = (ts: string) => {
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ts
  const p = (n: number) => String(n).padStart(2, '0')
  const hms = `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
  const now = new Date()
  const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()
  return sameDay ? `${hms}.${String(d.getMilliseconds()).padStart(3, '0')}` : `${p(d.getMonth() + 1)}-${p(d.getDate())} ${hms}`
}

export const fmtDur = (sec: number) => (sec < 1 ? `${Math.round(sec * 1000)} ms` : `${sec.toFixed(2)} s`)
export const fmtBytes = (n: number) => {
  if (n >= 1024 * 1024) return `${(n / 1024 / 1024).toFixed(2)} MB`
  if (n >= 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${n} B`
}
export const burnColor = (b: number) => (b >= 3 ? 'var(--cds-error)' : b >= 1 ? 'var(--cds-warning)' : 'var(--cds-success)')
export const budgetColor = (b: number) => (b < 0 ? 'var(--cds-error)' : b < 0.3 ? 'var(--cds-warning)' : 'var(--cds-success)')

export const isSuccessStatus = (code: number) => (code >= 200 && code < 300) || code === 301 || code === 302 || code === 303 || code === 304 || code === 307 || code === 308
