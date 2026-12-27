// Nginx 流量分析（原生直连 ClickHouse nginxlogs.nginx_access）纯函数领域模型：
// 1. URL 查询参数解析与构建（支持时间预设/自定义区间、步长、网关/域名/状态码/接口/访客 IP 下钻与四大板块状态）
// 2. 宿主机空域名哨兵 __EMPTY__ 双向语义映射（遵守 CONTEXT.md EmptyDomainSentinel 不变量）
// 3. 吞吐 QPS、分位延迟、字节带宽、百分比与时间戳格式化器
// 4. Grafana nginx-starsl / ClickHouse nginxlogs 面板识别与带时间窗跳转链接生成

import type {
  NginxAnalyticsPresetRange,
  NginxAnalyticsSortBy,
  NginxAnalyticsUriMode,
} from '../../api/nginxAnalytics'
import type { NormalizedPanel } from '../../api/grafana'

export const NGINX_EMPTY_DOMAIN_SENTINEL = '__EMPTY__'

export type NginxAnalyticsSection = 'overview' | 'upstreams' | 'uris' | 'clients'
export type NginxAnalyticsRange = NginxAnalyticsPresetRange | 'custom'
export type NginxAnalyticsStep = 0 | 10 | 60 | 300 | 3600
export type NginxAnalyticsRefreshSec = 0 | 15 | 30 | 60

export const NGINX_SECTIONS: { value: NginxAnalyticsSection; label: string }[] = [
  { value: 'overview', label: '全景总览' },
  { value: 'upstreams', label: '网关与上游' },
  { value: 'uris', label: '接口与慢请求' },
  { value: 'clients', label: '访客与终端' },
]

export const NGINX_RANGE_PRESETS: {
  value: NginxAnalyticsPresetRange
  label: string
  seconds: number
}[] = [
  { value: '15m', label: '15m', seconds: 15 * 60 },
  { value: '1h', label: '1h', seconds: 60 * 60 },
  { value: '6h', label: '6h', seconds: 6 * 3600 },
  { value: '24h', label: '24h', seconds: 24 * 3600 },
  { value: '7d', label: '7d', seconds: 7 * 86400 },
]

export const NGINX_STEP_OPTIONS: { value: NginxAnalyticsStep; label: string }[] = [
  { value: 0, label: '步长：自动' },
  { value: 10, label: '步长：10s' },
  { value: 60, label: '步长：1m' },
  { value: 300, label: '步长：5m' },
  { value: 3600, label: '步长：1h' },
]

export const NGINX_REFRESH_OPTIONS: { value: NginxAnalyticsRefreshSec; label: string }[] = [
  { value: 0, label: '自动刷新：关' },
  { value: 15, label: '15s' },
  { value: 30, label: '30s' },
  { value: 60, label: '1m' },
]

export const NGINX_STATUS_OPTIONS: { value: string; label: string }[] = [
  { value: '', label: '状态码：全部' },
  { value: '2xx', label: '2xx 正常' },
  { value: '3xx', label: '3xx 重定向' },
  { value: '4xx', label: '4xx 客户端错误' },
  { value: '5xx', label: '5xx 服务端错误' },
  { value: 'non2xx', label: '非 2xx 异常' },
  { value: '404', label: '404 Not Found' },
  { value: '499', label: '499 客户端取消' },
  { value: '502', label: '502 Bad Gateway' },
  { value: '503', label: '503 Service Unavail' },
  { value: '504', label: '504 Gateway Timeout' },
]

export const NGINX_SORT_OPTIONS: { value: NginxAnalyticsSortBy; label: string }[] = [
  { value: 'pv', label: '按请求量 (PV)' },
  { value: 'p95', label: '按 P95 延迟' },
  { value: 'avg', label: '按平均延迟' },
  { value: 'resp_bytes', label: '按响应总流量' },
  { value: 'err_5xx', label: '按 5xx 错误数' },
  { value: 'slow', label: '按 >500ms 慢请求' },
]

// ECharts Canvas 分类序列色盘（去 2xx 绿 / 4xx 黄橙 / 5xx 红语义撞色，色盲友好）
export const NGINX_SERIES_PALETTE = [
  '#60a5fa',
  '#2dd4bf',
  '#a78bfa',
  '#38bdf8',
  '#f472b6',
  '#818cf8',
  '#c084fc',
  '#0ea5e9',
  '#6366f1',
  '#94a3b8',
] as const

export const NGINX_STATUS_COLORS = {
  c1xx: '#94a3b8',
  c2xx: '#2fb344',
  c3xx: '#38bdf8',
  c4xx: '#e39e36',
  c5xx: '#e05252',
} as const

export interface NginxAnalyticsUrlState {
  section: NginxAnalyticsSection
  rangePreset: NginxAnalyticsRange
  customRangeMs: [number, number] | null
  step: NginxAnalyticsStep
  serverIp: string
  domain: string
  status: string
  path: string
  uriMode: NginxAnalyticsUriMode
  clientIp: string
  groupBy: NginxAnalyticsUriMode
  sortBy: NginxAnalyticsSortBy
}

const VALID_SECTIONS = new Set<NginxAnalyticsSection>(['overview', 'upstreams', 'uris', 'clients'])
const VALID_PRESETS = new Set<NginxAnalyticsPresetRange>(['15m', '1h', '6h', '24h', '7d'])
const VALID_STEPS = new Set<number>([0, 10, 60, 300, 3600])
const VALID_SORTS = new Set<NginxAnalyticsSortBy>([
  'pv',
  'p95',
  'avg',
  'resp_bytes',
  'err_5xx',
  'slow',
])

export function isValidStatusFilter(raw: string): boolean {
  const s = raw.trim()
  if (!s) return true
  if (s === '2xx' || s === '3xx' || s === '4xx' || s === '5xx' || s === 'non2xx') return true
  return /^[1-5]\d{2}$/.test(s)
}

export function parseNginxAnalyticsUrlState(
  searchParams: URLSearchParams,
): NginxAnalyticsUrlState {
  const rawTab = (searchParams.get('tab') ?? '').trim() as NginxAnalyticsSection
  const section: NginxAnalyticsSection = VALID_SECTIONS.has(rawTab) ? rawTab : 'overview'

  const rawFrom = Number(searchParams.get('from'))
  const rawTo = Number(searchParams.get('to'))
  const hasValidCustom = Number.isFinite(rawFrom) && Number.isFinite(rawTo) && rawFrom > 0 && rawTo > rawFrom

  const rawRange = (searchParams.get('range') ?? '').trim()
  let rangePreset: NginxAnalyticsRange = '1h'
  let customRangeMs: [number, number] | null = null

  if (hasValidCustom && (rawRange === 'custom' || !rawRange)) {
    rangePreset = 'custom'
    customRangeMs = [rawFrom, rawTo]
  } else if (VALID_PRESETS.has(rawRange as NginxAnalyticsPresetRange)) {
    rangePreset = rawRange as NginxAnalyticsPresetRange
  }

  const rawStep = Number(searchParams.get('step') ?? '0')
  const step: NginxAnalyticsStep = VALID_STEPS.has(rawStep) ? (rawStep as NginxAnalyticsStep) : 0

  const serverIp = (searchParams.get('server_ip') ?? '').trim()
  const domain = (searchParams.get('domain') ?? '').trim()
  const rawStatus = (searchParams.get('status') ?? '').trim()
  const status = isValidStatusFilter(rawStatus) ? rawStatus : ''
  const path = (searchParams.get('path') ?? '').trim()
  const rawUriMode = (searchParams.get('uri_mode') ?? '').trim()
  const uriMode: NginxAnalyticsUriMode = rawUriMode === 'top_path' ? 'top_path' : 'path'
  const clientIp = (searchParams.get('client_ip') ?? '').trim()
  const rawGroupBy = (searchParams.get('group_by') ?? '').trim()
  const groupBy: NginxAnalyticsUriMode = rawGroupBy === 'top_path' ? 'top_path' : 'path'
  const rawSort = (searchParams.get('sort_by') ?? '').trim() as NginxAnalyticsSortBy
  const sortBy: NginxAnalyticsSortBy = VALID_SORTS.has(rawSort) ? rawSort : 'pv'

  return {
    section,
    rangePreset,
    customRangeMs,
    step,
    serverIp,
    domain,
    status,
    path,
    uriMode,
    clientIp,
    groupBy,
    sortBy,
  }
}

export function buildNginxAnalyticsSearchParams(
  state: NginxAnalyticsUrlState,
): URLSearchParams {
  const next = new URLSearchParams()
  if (state.section !== 'overview') next.set('tab', state.section)

  if (state.rangePreset === 'custom' && state.customRangeMs) {
    next.set('range', 'custom')
    next.set('from', String(Math.floor(state.customRangeMs[0])))
    next.set('to', String(Math.floor(state.customRangeMs[1])))
  } else if (state.rangePreset !== '1h' && state.rangePreset !== 'custom') {
    next.set('range', state.rangePreset)
  }

  if (state.step > 0) next.set('step', String(state.step))
  if (state.serverIp) next.set('server_ip', state.serverIp)
  if (state.domain) next.set('domain', state.domain)
  if (state.status) next.set('status', state.status)
  if (state.path) {
    next.set('path', state.path)
    if (state.uriMode === 'top_path') next.set('uri_mode', 'top_path')
  }
  if (state.clientIp) next.set('client_ip', state.clientIp)
  if (state.groupBy === 'top_path') next.set('group_by', 'top_path')
  if (state.sortBy !== 'pv') next.set('sort_by', state.sortBy)

  return next
}

/**
 * 从 Grafana 大盘视图构造跳往原生 /nginx-analytics 的深链（自动携带当前选中的时间范围）。
 */
export function buildGrafanaToNginxAnalyticsHref(
  grafanaRange: string,
  customRangeMs: [number, number] | null,
): string {
  const params = new URLSearchParams()
  if (grafanaRange === 'custom' && customRangeMs && customRangeMs[1] > customRangeMs[0]) {
    params.set('range', 'custom')
    params.set('from', String(Math.floor(customRangeMs[0])))
    params.set('to', String(Math.floor(customRangeMs[1])))
  } else if (VALID_PRESETS.has(grafanaRange as NginxAnalyticsPresetRange)) {
    if (grafanaRange !== '1h') {
      params.set('range', grafanaRange)
    }
  }
  const qs = params.toString()
  return qs ? `/nginx-analytics?${qs}` : '/nginx-analytics'
}

export interface ActiveFilterChip {
  key: 'serverIp' | 'domain' | 'status' | 'path' | 'clientIp'
  label: string
  valueText: string
}

export function buildActiveFilterChips(state: {
  serverIp: string
  domain: string
  status: string
  path: string
  uriMode: NginxAnalyticsUriMode
  clientIp: string
}): ActiveFilterChip[] {
  const chips: ActiveFilterChip[] = []
  if (state.serverIp) {
    chips.push({ key: 'serverIp', label: '网关节点', valueText: state.serverIp })
  }
  if (state.domain) {
    chips.push({
      key: 'domain',
      label: '访问域名',
      valueText:
        state.domain === NGINX_EMPTY_DOMAIN_SENTINEL ? '宿主机空域名 (domain="")' : state.domain,
    })
  }
  if (state.status) {
    const matched = NGINX_STATUS_OPTIONS.find((o) => o.value === state.status)
    chips.push({
      key: 'status',
      label: '状态码',
      valueText: matched ? matched.label.replace(/^状态码：/, '') : state.status,
    })
  }
  if (state.path) {
    chips.push({
      key: 'path',
      label: state.uriMode === 'top_path' ? '聚合接口 (top_path)' : '指定接口',
      valueText: state.path,
    })
  }
  if (state.clientIp) {
    chips.push({ key: 'clientIp', label: '访客 IP', valueText: state.clientIp })
  }
  return chips
}

const NON_DRILLABLE_PLACEHOLDERS = new Set([
  '(未知网关)',
  '(未知)',
  '(本地直响)',
  '(直接访问)',
])

/**
 * 判断表格行的聚合维度值是否为真实可下钻值（过滤空值占位符如 (未知网关) / (未知)）
 */
export function isDrillableDimensionValue(value: string): boolean {
  const trimmed = (value ?? '').trim()
  if (!trimmed) return false
  return !NON_DRILLABLE_PLACEHOLDERS.has(trimmed)
}

/**
 * 识别 Grafana 面板是否属于 ClickHouse nginxlogs / nginx_access 降级面板
 */
export function isClickHouseNginxPanel(
  panel: Pick<NormalizedPanel, 'unsupportedReason' | 'targetsSummary'>,
  runtimeReason?: string,
): boolean {
  const reason = `${runtimeReason ?? ''} ${panel.unsupportedReason ?? ''}`.toLowerCase()
  if (reason.includes('nginxlogs') || reason.includes('nginx_access')) {
    return true
  }
  const targets = panel.targetsSummary ?? []
  return targets.some((t) => {
    const expr = (t.expr ?? '').toLowerCase()
    return expr.includes('nginxlogs') || expr.includes('nginx_access')
  })
}

/**
 * 识别 Grafana 大盘是否为 nginx-starsl 或包含 ClickHouse nginxlogs 面板的 Nginx 日志大盘
 */
export function isClickHouseNginxDashboard(
  dashboard:
    | {
        uid?: string
        title?: string
        tags?: string[]
        sections?: Array<{
          panels?: Array<Pick<NormalizedPanel, 'unsupportedReason' | 'targetsSummary'>>
        }>
      }
    | null
    | undefined,
): boolean {
  if (!dashboard) return false
  if ((dashboard.uid ?? '').trim().toLowerCase() === 'nginx-starsl') return true
  for (const sec of dashboard.sections ?? []) {
    for (const p of sec.panels ?? []) {
      if (isClickHouseNginxPanel(p)) return true
    }
  }
  return false
}

export function toDomainDisplayLabel(domain: string): string {
  const d = domain.trim()
  if (!d) return '全部域名（含空域名）'
  if (d === NGINX_EMPTY_DOMAIN_SENTINEL) return '宿主机空域名 (domain="")'
  return d
}

export function toLogDomainBadge(domain: string): {
  text: string
  isEmpty: boolean
  filterValue: string
} {
  const trimmed = (domain ?? '').trim()
  if (!trimmed) {
    return {
      text: '(宿主机空域名)',
      isEmpty: true,
      filterValue: NGINX_EMPTY_DOMAIN_SENTINEL,
    }
  }
  return {
    text: trimmed,
    isEmpty: false,
    filterValue: trimmed,
  }
}

export function normalizeEpochMs(ts: number): number {
  if (!Number.isFinite(ts) || ts <= 0) return 0
  return ts < 1e11 ? Math.round(ts * 1000) : Math.round(ts)
}

export function formatCompactCount(val: number): string {
  if (!Number.isFinite(val)) return '0'
  const abs = Math.abs(val)
  if (abs >= 1e8) return `${(val / 1e8).toFixed(2)} 亿`
  if (abs >= 1e4) return `${(val / 1e4).toFixed(2)} 万`
  return Math.round(val).toLocaleString('en-US')
}

export function formatQps(val: number): string {
  if (!Number.isFinite(val) || val <= 0) return '0'
  if (val >= 1000) return `${(val / 1000).toFixed(2)}k`
  if (val >= 100) return val.toFixed(1)
  if (val >= 1) return val.toFixed(2)
  return val.toFixed(3)
}

export function formatLatencySec(sec: number): string {
  if (!Number.isFinite(sec) || sec <= 0) return '0 ms'
  if (sec < 0.001) return '<1 ms'
  if (sec < 0.01) return `${(sec * 1000).toFixed(2)} ms`
  if (sec < 1) return `${Math.round(sec * 1000)} ms`
  return `${sec.toFixed(2)} s`
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = bytes
  let idx = 0
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024
    idx += 1
  }
  return idx === 0 ? `${Math.round(v)} B` : `${v.toFixed(2)} ${units[idx]}`
}

export function formatBps(bps: number): string {
  if (!Number.isFinite(bps) || bps <= 0) return '0 B/s'
  return `${formatBytes(bps)}/s`
}

export function formatPct(pct: number, digits = 2): string {
  if (!Number.isFinite(pct)) return '0.00%'
  return `${pct.toFixed(digits)}%`
}

export function formatAxisTimestamp(epochMs: number, spanSec: number): string {
  const d = new Date(epochMs)
  if (Number.isNaN(d.getTime())) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  const hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`
  if (spanSec <= 1800) {
    return `${hm}:${pad(d.getSeconds())}`
  }
  if (spanSec > 86400) {
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${hm}`
  }
  return hm
}

export function formatSampleTimestamp(ts: string | number): string {
  const d = typeof ts === 'number' ? new Date(normalizeEpochMs(ts)) : new Date(ts)
  if (Number.isNaN(d.getTime())) return String(ts)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

export function resolveStatusSemanticColor(status: number): string {
  if (status >= 500) return 'var(--cds-error)'
  if (status >= 400) return 'var(--cds-warning)'
  if (status >= 300) return 'var(--cds-info)'
  if (status >= 200) return 'var(--cds-success)'
  return 'var(--cds-text-tertiary)'
}
