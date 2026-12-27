// 统一日志探索器 HTTP / WebSocket API 客户端（对齐 /api/k8s/logs/* 与 /ws/logs/tail）

import { withAuthTicket } from './auth'
import { apiGet, apiSend } from './client'
import type {
  LogExportFormat,
  LogExportParams,
  LogNLQRequest,
  LogNLQResponse,
  LogSavedViewDeleteResponse,
  LogSavedViewInput,
  LogSavedViewMutateResponse,
  LogSavedViewsListResponse,
  LogSummarizeRequest,
  LogSummarizeResponse,
  UnifiedAnalyticsParams,
  UnifiedAnalyticsResponse,
  UnifiedFacetsParams,
  UnifiedFacetsResponse,
  UnifiedFieldsParams,
  UnifiedFieldsResponse,
  UnifiedHistogramParams,
  UnifiedHistogramResponse,
  UnifiedLogMeta,
  UnifiedPatternsParams,
  UnifiedPatternsResponse,
  UnifiedQueryParams,
  UnifiedQueryResponse,
} from './logsTypes'

/** 查询当前集群日志后端能力元数据（Loki / VictoriaLogs / AI NLQ） */
export function getLogsMeta(cluster?: string): Promise<UnifiedLogMeta> {
  return apiGet<UnifiedLogMeta>('/logs/meta', { cluster })
}

/** 统一检索 K8s 容器日志 */
export function queryUnifiedLogs(params: UnifiedQueryParams = {}): Promise<UnifiedQueryResponse> {
  return apiGet<UnifiedQueryResponse>('/logs/unified/query', {
    cluster: params.cluster,
    q: params.q,
    start: params.start,
    end: params.end,
    limit: params.limit,
    cursor: params.cursor,
    keyword_expr: params.keyword_expr,
    excludes:
      params.excludes && params.excludes.length > 0
        ? JSON.stringify(params.excludes)
        : undefined,
  })
}

/** 获取时间分布柱状图分桶（按 status 分层计数） */
export function getUnifiedLogsHistogram(
  params: UnifiedHistogramParams = {},
): Promise<UnifiedHistogramResponse> {
  return apiGet<UnifiedHistogramResponse>('/logs/unified/histogram', {
    cluster: params.cluster,
    q: params.q,
    start: params.start,
    end: params.end,
    buckets: params.buckets,
  })
}

/** 获取左侧维度 Facets 分布与异常聚集 Outlier Insights */
export function getUnifiedLogsFacets(
  params: UnifiedFacetsParams = {},
): Promise<UnifiedFacetsResponse> {
  return apiGet<UnifiedFacetsResponse>('/logs/unified/facets', {
    cluster: params.cluster,
    q: params.q,
    start: params.start,
    end: params.end,
    limit: params.limit,
  })
}

/** 获取自动发现字段列表及指定字段的热点候选值（用于 DSL 自动补全） */
export function getUnifiedLogsFields(
  params: UnifiedFieldsParams = {},
): Promise<UnifiedFieldsResponse> {
  return apiGet<UnifiedFieldsResponse>('/logs/unified/fields', {
    cluster: params.cluster,
    field: params.field,
    search: params.search,
    q: params.q,
    start: params.start,
    end: params.end,
    limit: params.limit,
  })
}

/** 获取 Drain 日志模板聚类（Patterns 视图） */
export function getUnifiedLogsPatterns(
  params: UnifiedPatternsParams = {},
): Promise<UnifiedPatternsResponse> {
  return apiGet<UnifiedPatternsResponse>('/logs/unified/patterns', {
    cluster: params.cluster,
    q: params.q,
    start: params.start,
    end: params.end,
    sample_limit: params.sample_limit,
    max_patterns: params.max_patterns,
  })
}

/** 多维分组统计聚合查询（Analytics 视图：Timeseries / Top List / Table） */
export function getUnifiedLogsAnalytics(
  params: UnifiedAnalyticsParams = {},
): Promise<UnifiedAnalyticsResponse> {
  return apiGet<UnifiedAnalyticsResponse>('/logs/unified/analytics', {
    cluster: params.cluster,
    q: params.q,
    start: params.start,
    end: params.end,
    chart_type: params.chart_type,
    group_by:
      params.group_by && params.group_by.length > 0 ? params.group_by.join(',') : undefined,
    metric: params.metric,
    metric_field: params.metric_field,
    step: params.step,
    limit: params.limit,
  })
}

/** 自然语言转日志查询 DSL（AI NLQ） */
export function askLogsNlq(body: LogNLQRequest): Promise<LogNLQResponse> {
  return apiSend<LogNLQResponse>('POST', '/logs/nlq', body)
}

/** AI 报错摘要与根因排查建议 */
export function summarizeUnifiedLogs(
  body: LogSummarizeRequest,
): Promise<LogSummarizeResponse> {
  return apiSend<LogSummarizeResponse>('POST', '/logs/summarize', body)
}

/** 读取团队共享 Saved Views（内置只读视图 + 集群持久化视图） */
export function getLogSavedViews(): Promise<LogSavedViewsListResponse> {
  return apiGet<LogSavedViewsListResponse>('/logs/views')
}

/** 创建团队共享 Saved View（仅管理员） */
export function createLogSavedView(
  body: LogSavedViewInput,
): Promise<LogSavedViewMutateResponse> {
  return apiSend<LogSavedViewMutateResponse>('POST', '/logs/views', body)
}

/** 更新团队共享 Saved View（仅管理员） */
export function updateLogSavedView(
  id: string,
  body: LogSavedViewInput,
): Promise<LogSavedViewMutateResponse> {
  return apiSend<LogSavedViewMutateResponse>(
    'PUT',
    `/logs/views/${encodeURIComponent(id)}`,
    body,
  )
}

/** 删除团队共享 Saved View（仅管理员） */
export function deleteLogSavedView(id: string): Promise<LogSavedViewDeleteResponse> {
  return apiSend<LogSavedViewDeleteResponse>(
    'DELETE',
    `/logs/views/${encodeURIComponent(id)}`,
  )
}

/** 构造统一 Live Tail WebSocket 连接 URL（异步换取 30s 单次 ?ticket=） */
export function buildLogsTailWsUrl(params: {
  cluster?: string
  q: string
  tail_lines?: number
}): Promise<string> {
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:'
  const usp = new URLSearchParams()
  if (params.cluster) usp.set('cluster', params.cluster)
  usp.set('q', params.q)
  if (params.tail_lines !== undefined && params.tail_lines > 0) {
    usp.set('tail_lines', String(params.tail_lines))
  }
  return withAuthTicket(`${proto}//${location.host}/ws/logs/tail?${usp.toString()}`)
}

// ===== 多格式日志导出与 AI 动作展示辅助函数 =====

export function buildLogsExportPath(params: LogExportParams = {}): string {
  const usp = new URLSearchParams()
  if (params.cluster) usp.set('cluster', params.cluster)
  if (params.q) usp.set('q', params.q)
  if (params.start) usp.set('start', params.start)
  if (params.end) usp.set('end', params.end)
  usp.set('format', params.format ?? 'txt')
  usp.set('order', params.order ?? 'asc')
  if (params.limit && params.limit > 0) usp.set('limit', String(params.limit))
  if (params.fields && params.fields.length > 0) usp.set('fields', params.fields.join(','))
  if (params.filename) usp.set('filename', params.filename)
  return `/api/k8s/logs/export?${usp.toString()}`
}

export async function downloadLogsExport(params: LogExportParams = {}): Promise<void> {
  const signedUrl = await withAuthTicket(buildLogsExportPath(params))
  const a = document.createElement('a')
  a.href = signedUrl
  if (params.filename) {
    const ext = params.format ?? 'txt'
    a.download = params.filename.toLowerCase().endsWith(`.${ext}`) ? params.filename : `${params.filename}.${ext}`
  } else {
    a.download = ''
  }
  a.rel = 'noopener noreferrer'
  document.body.appendChild(a)
  a.click()
  a.remove()
}

export function sanitizeCSVFormulaCell(val: string): string {
  if (!val) return val
  const isFormulaChar = (ch: string) =>
    ch === '=' || ch === '+' || ch === '-' || ch === '@' || ch === '\t' || ch === '\r'
  const trimmedFirst = val.trimStart()[0] ?? ''
  if (isFormulaChar(val[0]) || isFormulaChar(trimmedFirst)) {
    return `'${val}`
  }
  return val
}

export function csvEscapeCell(val: string): string {
  const safe = sanitizeCSVFormulaCell(val)
  if (/[",\r\n]/.test(safe)) {
    return `"${safe.replace(/"/g, '""')}"`
  }
  return safe
}

function formatUtcExportStamp(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso || '—'
  const p2 = (n: number) => String(n).padStart(2, '0')
  const ms = String(d.getUTCMilliseconds()).padStart(3, '0')
  return `${d.getUTCFullYear()}-${p2(d.getUTCMonth() + 1)}-${p2(d.getUTCDate())} ${p2(d.getUTCHours())}:${p2(d.getUTCMinutes())}:${p2(d.getUTCSeconds())}.${ms}`
}

function formatEntryScope(e: {
  source?: string
  namespace?: string
  service?: string
  pod?: string
  target?: string
  host?: string
}): string {
  return [e.namespace, e.service, e.pod].filter(Boolean).join('/') || e.target || e.host || e.source || '-'
}

export function formatLogEntriesForExport(
  entries: ReadonlyArray<{
    timestamp: string
    status: string
    source: string
    service: string
    host: string
    target: string
    namespace: string
    pod: string
    container: string
    stream: string
    log_type: string
    file: string
    message: string
    trace_id?: string
  }>,
  format: LogExportFormat,
): string {
  if (format === 'jsonl') {
    return entries.map((e) => JSON.stringify(e)).join('\n') + (entries.length > 0 ? '\n' : '')
  }
  if (format === 'csv') {
    const header = ['timestamp', 'status', 'source', 'service', 'namespace', 'pod', 'container', 'host', 'target', 'log_type', 'file', 'trace_id', 'message']
    const rows = [header.join(',')]
    for (const e of entries) {
      rows.push(
        [
          e.timestamp, e.status, e.source, e.service, e.namespace, e.pod,
          e.container, e.host, e.target, e.log_type, e.file, e.trace_id ?? '', e.message,
        ].map((c) => csvEscapeCell(String(c ?? ''))).join(','),
      )
    }
    return '\uFEFF' + rows.join('\r\n') + '\r\n'
  }
  return entries
    .map((e) => `[${formatUtcExportStamp(e.timestamp)}] [${String(e.status || 'info').toUpperCase()}] [${formatEntryScope(e)}] ${e.message}`)
    .join('\n') + (entries.length > 0 ? '\n' : '')
}

export function triggerLogTextDownload(content: string, filenameBase: string, format: LogExportFormat): void {
  const mime = format === 'csv' ? 'text/csv;charset=utf-8' : format === 'jsonl' ? 'application/x-ndjson;charset=utf-8' : 'text/plain;charset=utf-8'
  const blob = new Blob([content], { type: mime })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filenameBase.toLowerCase().endsWith(`.${format}`) ? filenameBase : `${filenameBase}.${format}`
  document.body.appendChild(a)
  a.click()
  a.remove()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function formatNlqTimeRangeLabel(tr?: { preset?: string; start?: string; end?: string }): string | null {
  if (!tr) return null
  if (tr.start && tr.end) {
    const s = new Date(tr.start)
    const e = new Date(tr.end)
    if (!Number.isNaN(s.getTime()) && !Number.isNaN(e.getTime())) {
      const p2 = (n: number) => String(n).padStart(2, '0')
      const fmt = (d: Date) => `${p2(d.getMonth() + 1)}-${p2(d.getDate())} ${p2(d.getHours())}:${p2(d.getMinutes())}`
      return `${fmt(s)} ~ ${fmt(e)}`
    }
  }
  return tr.preset && tr.preset !== 'custom' ? tr.preset : null
}
