// 统一日志探索器 API 契约类型定义（覆盖全量探索、分析、视图与 Live Tail）

export type LogStatus = 'error' | 'warn' | 'info' | 'debug' | 'ok'

export type LogSource = 'kubernetes'

export type LogViewMode = 'list' | 'patterns' | 'analytics'

export type LogTimePreset = '15m' | '30m' | '1h' | '6h' | '24h' | '7d' | 'custom'

export type LogExportFormat = 'txt' | 'log' | 'csv' | 'jsonl'

export type LogExportOrder = 'asc' | 'desc'

export type LogNLQAction = 'query' | 'export' | 'summarize' | 'live_tail'

export interface UnifiedLogEntry {
  timestamp: string
  status: LogStatus
  source: LogSource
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
  fields?: Record<string, string>
  trace_id?: string
}

export interface UnifiedLogCapabilities {
  exact_facets: boolean
  exact_histogram: boolean
  native_tail: boolean
  dynamic_field_analytics: boolean
  ai_nlq_available: boolean
}

export interface UnifiedLogMeta {
  cluster: string
  primary_backend: string
  capabilities: UnifiedLogCapabilities
  message?: string
}

export interface UnifiedQueryParams {
  cluster?: string
  q?: string
  start?: string
  end?: string
  limit?: number
  cursor?: string
  keyword_expr?: string
  excludes?: string[]
}

export interface UnifiedQueryResponse {
  entries: UnifiedLogEntry[]
  total: number
  has_more: boolean
  next_cursor: string
  backend: string
  sources_queried: string[]
  warnings: string[]
  took_ms: number
}

export interface HistogramBucket {
  timestamp: string
  total: number
  error: number
  warn: number
  info: number
}

export interface UnifiedHistogramParams {
  cluster?: string
  q?: string
  start?: string
  end?: string
  buckets?: number
}

export interface UnifiedHistogramResponse {
  step_ms: number
  buckets: HistogramBucket[]
  total: number
  accuracy: 'exact' | 'sampled' | string
}

export interface UnifiedFacetValue {
  value: string
  count: number
}

export interface UnifiedFacetGroup {
  key: string
  label: string
  values: UnifiedFacetValue[]
}

export interface OutlierInsight {
  dimension: string
  value: string
  error_count: number
  total_error_count: number
  share: number
  message: string
}

export interface UnifiedFacetsParams {
  cluster?: string
  q?: string
  start?: string
  end?: string
  limit?: number
}

export interface UnifiedFacetsResponse {
  accuracy: string
  sample_size: number
  total: number
  facets: UnifiedFacetGroup[]
  outliers: OutlierInsight[]
}

export interface UnifiedFieldInfo {
  name: string
  label: string
  kind: string
  hits: number
}

export interface UnifiedFieldValueHit {
  value: string
  hits: number
}

export interface UnifiedFieldsParams {
  cluster?: string
  field?: string
  search?: string
  q?: string
  start?: string
  end?: string
  limit?: number
}

export interface UnifiedFieldsResponse {
  fields: UnifiedFieldInfo[]
  values: UnifiedFieldValueHit[]
}

export interface LogPatternVarValue {
  value: string
  count: number
}

export interface LogPatternToken {
  text: string
  is_var: boolean
  slot_index: number
  top_values: LogPatternVarValue[]
}

export interface LogPatternItem {
  pattern_id: string
  template: string
  tokens: LogPatternToken[]
  count: number
  ratio: number
  status_counts: Record<string, number>
  sample: UnifiedLogEntry
  filter_expr: string
}

export interface UnifiedPatternsParams {
  cluster?: string
  q?: string
  start?: string
  end?: string
  sample_limit?: number
  max_patterns?: number
}

export interface UnifiedPatternsResponse {
  total_sampled: number
  truncated: boolean
  patterns: LogPatternItem[]
}

export type LogAnalyticsChartType = 'timeseries' | 'toplist' | 'table'

export type LogAnalyticsMetric = 'count' | 'uniq'

export interface LogAnalyticsPoint {
  timestamp: string
  value: number | null
}

export interface LogAnalyticsSeries {
  key: string
  labels: Record<string, string>
  total: number
  points: LogAnalyticsPoint[]
}

export interface LogAnalyticsRow {
  key: string
  dimensions: Record<string, string>
  value: number
  ratio: number
}

export interface UnifiedAnalyticsParams {
  cluster?: string
  q?: string
  start?: string
  end?: string
  chart_type?: LogAnalyticsChartType
  group_by?: string[]
  metric?: LogAnalyticsMetric
  metric_field?: string
  step?: string
  limit?: number
}

export interface UnifiedAnalyticsResponse {
  chart_type: LogAnalyticsChartType
  metric: LogAnalyticsMetric
  group_by: string[]
  step_ms: number
  series: LogAnalyticsSeries[]
  rows: LogAnalyticsRow[]
  total: number
  limited: boolean
  limitation_reason?: string
  supported_dimensions: string[]
}

export interface LogNLQRequest {
  cluster?: string
  prompt: string
  current_query?: string
  current_range?: string
  current_view?: LogViewMode
}

export interface LogNLQExportIntent {
  format?: LogExportFormat
  order?: LogExportOrder
  limit?: number
  filename_hint?: string
}

export interface LogNLQResponse {
  query: string
  explanation: string
  action?: LogNLQAction
  time_range?: {
    preset?: string
    start?: string
    end?: string
  }
  view_mode?: LogViewMode
  analytics?: {
    chart_type?: LogAnalyticsChartType
    group_by?: string[]
    metric?: LogAnalyticsMetric
    metric_field?: string
  }
  export?: LogNLQExportIntent
  warnings: string[]
  model: string
}

export interface LogExportParams {
  cluster?: string
  q?: string
  start?: string
  end?: string
  format?: LogExportFormat
  order?: LogExportOrder
  limit?: number
  fields?: string[]
  filename?: string
}

export interface LogSummarizeRequest {
  cluster?: string
  q: string
  start?: string
  end?: string
  max_samples?: number
}

export interface LogSummarizeResponse {
  summary: string
  suggestions: string[]
  analyzed_count: number
  top_patterns: string[]
  deep_dive_prompt: string
  model: string
}

export interface LogSavedView {
  id: string
  name: string
  description?: string
  query: string
  time_range: string
  view_mode: LogViewMode
  columns: string[]
  builtin: boolean
  updated_at?: string
  updated_by?: string
}

export interface LogSavedViewInput {
  name: string
  description?: string
  query: string
  time_range: string
  view_mode: LogViewMode
  columns: string[]
}

export interface LogSavedViewsListResponse {
  views: LogSavedView[]
  persistence_warning?: string
}

export interface LogSavedViewMutateResponse {
  view: LogSavedView
  persistence_warning?: string
}

export interface LogSavedViewDeleteResponse {
  id: string
  persistence_warning?: string
}

export type LogTailMode = 'k8s_pod' | 'vlog_tail' | 'loki_tail' | 'poll_fallback'

export interface LogTailFrame {
  type: 'status' | 'entries' | 'heartbeat' | 'error'
  mode?: LogTailMode
  entries?: UnifiedLogEntry[]
  message?: string
  ts?: string
}
