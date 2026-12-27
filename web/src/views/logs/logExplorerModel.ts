// 统一日志探索器纯函数模型：时间窗边界、状态映射、条目去重合并、DSL 操作、URL 序列化与上下文转换
import type {
  HistogramBucket,
  LogAnalyticsChartType,
  LogAnalyticsMetric,
  LogNLQResponse,
  LogStatus,
  LogSummarizeResponse,
  LogTailMode,
  LogTimePreset,
  LogViewMode,
  OutlierInsight,
  UnifiedAnalyticsResponse,
  UnifiedFacetGroup,
  UnifiedFacetValue,
  UnifiedFieldInfo,
  UnifiedFieldValueHit,
  UnifiedLogEntry,
  UnifiedPatternsResponse,
} from '../../api/logsTypes'
import type { LogEntry } from '../../api/types'
import {
  addAttrChip,
  canonicalizeFacetKey,
  excludeFacetValue,
  onlyFacetValue,
  parseLogQueryDsl,
  toggleFacetValue,
} from '../../lib/logQueryDsl'
import {
  compareRfc3339Nano,
  createEmptyStage,
  createTermItem,
  extractHighlightMatchers,
  parseKeywordFormula,
  parseQuickTokenToTerm,
  stagesToExpr,
} from '../../lib/keywordExpr'
import { DEFAULT_LOG_COLUMNS, getLogEntryKey } from './LogTableView'
import type { InlineContextSize } from './useInlineContextMap'

const RANGE_MINUTES: Record<Exclude<LogTimePreset, 'custom'>, number> = {
  '15m': 15,
  '30m': 30,
  '1h': 60,
  '6h': 360,
  '24h': 1440,
  '7d': 10080,
}

export const VALID_PRESETS = new Set<LogTimePreset>(['15m', '30m', '1h', '6h', '24h', '7d', 'custom'])

export const BUILTIN_COLS = new Set([
  'timestamp', 'status', 'service', 'target', 'source', 'host',
  'namespace', 'pod', 'container', 'stream', 'trace_id', 'message',
])

export interface ZoomRestore { range: LogTimePreset; start: string; end: string }
export interface NlqSnapshot { query: string; range: LogTimePreset; start: string; end: string; viewMode: LogViewMode }
export interface AnalyticsCfg { chartType: LogAnalyticsChartType; groupBy: string[]; metric: LogAnalyticsMetric; metricField: string; limit: number }
export interface NavState {
  range: LogTimePreset; start: string; end: string; zoom: ZoomRestore | null
  viewMode: LogViewMode; columns: string[]; limit: number; ctxSize: InlineContextSize; sortAsc: boolean
}
export interface ExploreState {
  entries: UnifiedLogEntry[]; loading: boolean; loadingMore: boolean; hasMore: boolean; nextCursor: string
  tookMs?: number; backend: string; warnings: string[]; queryError: string | null
  buckets: HistogramBucket[]; histTotal: number; histAccuracy: string; histLoading: boolean
  facets: UnifiedFacetGroup[]; outliers: OutlierInsight[]; facetsAccuracy: string; facetsSampleSize: number; facetsLoading: boolean
  fields: UnifiedFieldInfo[]; fieldValuesCache: Record<string, UnifiedFieldValueHit[]>
  patterns: UnifiedPatternsResponse | null; patternsLoading: boolean; patternsError: string | null
  analytics: UnifiedAnalyticsResponse | null; analyticsLoading: boolean; analyticsError: string | null
}
export interface TailState { active: boolean; paused: boolean; mode?: LogTailMode; connected: boolean; bufferedCount: number }
export interface AiState { nlqResult: LogNLQResponse | null; nlqPrevious: NlqSnapshot | null; nlqLoading: boolean; summarizeLoading: boolean; summaryResult: LogSummarizeResponse | null }

export const createDefaultNav = (): NavState => ({
  range: '15m', start: '', end: '', zoom: null, viewMode: 'list',
  columns: DEFAULT_LOG_COLUMNS, limit: 200, ctxSize: 0, sortAsc: false,
})

export const createExploreState = (initView: LogViewMode = 'list'): ExploreState => ({
  entries: [], loading: true, loadingMore: false, hasMore: false, nextCursor: '', backend: '', warnings: [], queryError: null,
  buckets: [], histTotal: 0, histAccuracy: '', histLoading: true,
  facets: [], outliers: [], facetsAccuracy: '', facetsSampleSize: 0, facetsLoading: true, fields: [], fieldValuesCache: {},
  patterns: null, patternsLoading: initView === 'patterns', patternsError: null,
  analytics: null, analyticsLoading: initView === 'analytics', analyticsError: null,
})

export const createTailState = (): TailState => ({ active: false, paused: false, mode: undefined, connected: false, bufferedCount: 0 })
export const createAiState = (): AiState => ({ nlqResult: null, nlqPrevious: null, nlqLoading: false, summarizeLoading: false, summaryResult: null })
export const createDefaultAnalytics = (): AnalyticsCfg => ({ chartType: 'timeseries', groupBy: ['service'], metric: 'count', metricField: '', limit: 10 })

export function computeRangeBounds(preset: LogTimePreset, customStart: string, customEnd: string): { start?: string; end?: string } {
  if (preset === 'custom') {
    const s = customStart ? new Date(customStart) : null
    const e = customEnd ? new Date(customEnd) : null
    if (s && e && !Number.isNaN(s.getTime()) && !Number.isNaN(e.getTime())) return { start: s.toISOString(), end: e.toISOString() }
  }
  const end = new Date()
  const mins = preset === 'custom' ? 15 : RANGE_MINUTES[preset]
  return { start: new Date(end.getTime() - mins * 60_000).toISOString(), end: end.toISOString() }
}

export function inferQuickStatus(message: string, stream?: string): LogStatus {
  if (/\b(ERROR|FATAL|PANIC|Exception|OutOfMemoryError)\b/i.test(message)) return 'error'
  if (/\bWARN(?:ING)?\b/i.test(message)) return 'warn'
  if (/\b(DEBUG|TRACE)\b/i.test(message)) return 'debug'
  return stream === 'stderr' ? 'warn' : 'info'
}

export const getUnifiedStreamKey = (e: UnifiedLogEntry): string => `k8s:${e.namespace}/${e.pod}/${e.container}`

export function mergeLogEntries(existing: UnifiedLogEntry[], incoming: UnifiedLogEntry[], maxCap?: number): UnifiedLogEntry[] {
  if (incoming.length === 0) return existing
  const seen = new Set(existing.map(getLogEntryKey))
  const added = incoming.filter((item) => {
    const k = getLogEntryKey(item)
    if (seen.has(k)) return false
    seen.add(k)
    return true
  })
  if (added.length === 0) return existing
  const merged = [...existing, ...added]
  return maxCap && merged.length > maxCap ? merged.toSorted((a, b) => compareRfc3339Nano(b.timestamp, a.timestamp)).slice(0, maxCap) : merged
}

export function mutateFacetInDsl(q: string, mode: 'toggle' | 'only' | 'exclude', dim: string, val: string): string {
  const km = canonicalizeFacetKey(dim)
  if (!km.isKnown && !dim.startsWith('@')) return addAttrChip(q, dim, val, mode === 'exclude')
  return mode === 'only' ? onlyFacetValue(q, dim, val) : mode === 'exclude' ? excludeFacetValue(q, dim, val) : toggleFacetValue(q, dim, val)
}

export function negateDslExpr(raw: string): string {
  const t = raw.trim()
  if (!t || t.startsWith('-') || t.startsWith('NOT ')) return t
  if (t.startsWith('/')) return `NOT ${t}`
  return (t.startsWith('"') && t.endsWith('"')) || !/[\s()]/.test(t) ? `-${t}` : `-(${t})`
}

export function buildSearchMatchers(q: string) {
  const terms = parseLogQueryDsl(q).freeTerms
  const pos: string[] = []
  for (let i = 0; i < terms.length; i += 1) {
    const tok = terms[i].trim()
    if (!tok) continue
    if (tok === 'NOT') { i += 1; continue }
    if (!tok.startsWith('-')) pos.push(tok)
  }
  const core = pos.filter((t) => t !== 'AND' && t !== 'OR')
  if (core.length === 0) return []
  const formula = parseKeywordFormula(pos.join(' '))
  if (formula.expr && !formula.error) return extractHighlightMatchers(formula.expr)
  const items = core
    .map((t) => t.replace(/^\(+|\)+$/g, '').trim())
    .filter((t) => t && t !== 'AND' && t !== 'OR' && t !== 'NOT' && !t.startsWith('-'))
    .map((t) => (t.startsWith('/') || t.startsWith('"') || t.startsWith("'") ? parseQuickTokenToTerm(t) : createTermItem(t)))
  return items.length > 0 ? extractHighlightMatchers(stagesToExpr([createEmptyStage(items)], false)) : []
}

export function buildUrlSearchParams(q: string, nav: NavState): URLSearchParams {
  const next = new URLSearchParams()
  if (q.trim()) next.set('q', q.trim())
  if (nav.range !== '15m') next.set('range', nav.range)
  if (nav.range === 'custom') {
    if (nav.start) next.set('start', nav.start)
    if (nav.end) next.set('end', nav.end)
  }
  if (nav.viewMode !== 'list') next.set('view', nav.viewMode)
  const isDefCols = nav.columns.length === DEFAULT_LOG_COLUMNS.length && nav.columns.every((c, i) => c === DEFAULT_LOG_COLUMNS[i])
  if (!isDefCols && nav.columns.length > 0) next.set('cols', nav.columns.join(','))
  if (nav.limit !== 200) next.set('limit', String(nav.limit))
  if (nav.ctxSize > 0) next.set('ctx', String(nav.ctxSize))
  return next
}

export function mergeFieldValueHits(
  existing: readonly UnifiedFieldValueHit[] | undefined,
  incoming: readonly UnifiedFieldValueHit[],
): UnifiedFieldValueHit[] {
  const byValue = new Map<string, number>()
  for (const item of existing ?? []) {
    if (!item.value) continue
    const prev = byValue.get(item.value)
    byValue.set(item.value, prev === undefined ? item.hits : Math.max(prev, item.hits))
  }
  for (const item of incoming) {
    if (!item.value) continue
    const prev = byValue.get(item.value)
    byValue.set(item.value, prev === undefined ? item.hits : Math.max(prev, item.hits))
  }
  return Array.from(byValue.entries())
    .map(([value, hits]) => ({ value, hits }))
    .sort((a, b) => b.hits - a.hits || a.value.localeCompare(b.value))
}

export function mergeFacetGroupValues(
  existing: readonly UnifiedFacetValue[],
  incoming: readonly UnifiedFacetValue[],
): UnifiedFacetValue[] {
  const byValue = new Map<string, number>()
  for (const item of existing) {
    if (!item.value) continue
    const prev = byValue.get(item.value)
    byValue.set(item.value, prev === undefined ? item.count : Math.max(prev, item.count))
  }
  for (const item of incoming) {
    if (!item.value) continue
    const prev = byValue.get(item.value)
    byValue.set(item.value, prev === undefined ? item.count : Math.max(prev, item.count))
  }
  return Array.from(byValue.entries())
    .map(([value, count]) => ({ value, count }))
    .sort((a, b) => b.count - a.count || a.value.localeCompare(b.value))
}

export function mapContextEntries(anchor: UnifiedLogEntry, raw: LogEntry[]): UnifiedLogEntry[] {
  return raw.map((k) => ({
    timestamp: k.timestamp, status: inferQuickStatus(k.message, k.stream), source: 'kubernetes',
    service: k.app || anchor.service, host: k.node || anchor.host, target: [k.namespace, k.pod, k.container].filter(Boolean).join('/'),
    namespace: k.namespace, pod: k.pod, container: k.container, stream: k.stream, log_type: '', file: '', message: k.message,
  }))
}
