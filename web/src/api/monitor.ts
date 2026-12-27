// Nginx 接口与微服务监控（SLA/SLO）端点封装。映射 controller/nginx_monitor.go 注册的路由。
// 延迟字段单位与后端一致：秒（展示时转 ms）；请求成功率口径统一为 2xx + 3xx（301/302/303/304/307/308）。
import { apiGet, apiSend } from './client'

export type TimeRange = '1h' | '6h' | '24h' | '7d' | '30d'

// GET /api/k8s/monitor/overview
export interface MonitorOverview {
  total_requests: number
  availability: number
  error_rate?: number
  slo?: number
  err_5xx_rate: number
  err_4xx_rate: number
  latency_avg?: number
  latency_p50: number
  latency_p75?: number
  latency_p95: number
  latency_p99: number
  upstream_latency_p95: number
  error_budget_remaining: number
  burn_rate: number
  budget_total_requests?: number
  budget_allowed_errors?: number
  budget_consumed_errors?: number
  budget_remaining_errors?: number
  qps_mom_rate: number
  qps_yoy_rate: number
  availability_mom_diff: number
  availability_yoy_diff: number
  latency_p95_mom_rate: number
  latency_p95_yoy_rate: number
}

// GET /api/k8s/monitor/domains/summary
export interface DomainSLOSummary {
  domain: string
  entrance: 'external' | 'internal' | string
  slo: number
  total_requests: number
  availability: number
  error_rate?: number
  error_budget_remaining: number
  burn_rate: number
  latency_avg?: number
  latency_p95: number
  breach_count: number
}
export type DomainSummaryItem = DomainSLOSummary

// GET / PUT /api/k8s/monitor/slo-config
export interface MonitorSLOConfig {
  default_slo: number
  domain_slos: Record<string, number>
}

export interface ServiceRouteMapping {
  path_prefix: string
  service: string
  deployment?: string
}

// GET / PUT /api/k8s/monitor/sla-settings
export interface MonitorSLASettings {
  rule_schema_version?: number
  alert_enabled: boolean
  check_interval_seconds: number
  eval_window_minutes?: number
  short_window_minutes?: number
  long_window_minutes: number
  yesterday_pad_minutes: number
  min_requests?: number
  short_window_min_requests?: number
  long_window_min_requests?: number
  fluctuation_min_delta_ms?: number
  sustain_cycles: number
  resolve_cycles: number

  // v2 4-rule fields
  error_5xx_enabled?: boolean
  error_5xx_rate_p2?: number
  error_5xx_rate_p1?: number
  error_5xx_min_count?: number

  latency_enabled?: boolean
  latency_increase_p2?: number
  latency_increase_p1?: number
  latency_min_p95_ms?: number
  latency_min_delta_ms?: number
  latency_p1_floor_ms?: number
  latency_exempt_paths?: string[]

  slow_cancel_enabled?: boolean
  slow_cancel_rate_p3?: number
  slow_cancel_min_seconds?: number
  slow_cancel_min_count?: number

  client_4xx_enabled?: boolean
  client_4xx_rate_p3?: number
  client_4xx_min_count?: number
  client_4xx_ignore_404?: boolean

  // v1 legacy fields (optional for backward compatibility)
  interface_p99_error_rate_p3?: number
  interface_p95_error_rate_p2?: number
  interface_p95_error_rate_p1?: number
  interface_p95_fluctuation_p1?: number
  service_p99_error_rate_p1?: number
  service_p95_fluctuation_p1?: number

  ops_release_lookback_hours: number
  ignore_websocket: boolean
  websocket_paths: string[]
  ignored_paths: string[]
  service_mappings: ServiceRouteMapping[]
  updated_at?: string
  persistence_warning?: string
}

// GET /api/k8s/monitor/trend
export interface TrendPoint {
  time_bucket: string
  timestamp: string
  qps: number
  ingress_mb: number
  egress_mb: number
  avg?: number
  p50: number
  p75?: number
  p95: number
  p99: number
  availability: number
  error_rate?: number
}

// GET /api/k8s/monitor/top
export interface TopPathItem {
  path: string
  count: number
  avg_latency?: number
  p95_latency: number
  p99_latency?: number
  error_count: number
  error_rate: number
}
export interface TopPathsResp {
  slow_paths: TopPathItem[]
  error_paths: TopPathItem[]
}

// GET /api/k8s/monitor/interfaces
export interface InterfaceSLOItem {
  domain: string
  path: string
  service?: string
  total_requests: number
  availability: number
  error_rate?: number
  slo: number
  error_budget_remaining: number
  latency_avg?: number
  latency_p50?: number
  latency_p75?: number
  latency_p95: number
  latency_p99: number
  err_5xx_rate: number
  burn_rate: number
  breach: boolean
  budget_total_requests?: number
  budget_allowed_errors?: number
  budget_consumed_errors?: number
  budget_remaining_errors?: number
}

// GET /api/k8s/monitor/services
export interface ServiceSLOItem {
  service: string
  source: 'custom' | 'gateway' | 'nacos' | 'prefix' | string
  deployment?: string
  namespace?: string
  interface_count: number
  entrances: string[]
  sample_paths?: string[]
  total_requests: number
  availability: number
  error_rate: number
  slo: number
  error_budget_remaining: number
  latency_avg: number
  latency_p50: number
  latency_p75: number
  latency_p95: number
  latency_p99: number
  burn_rate: number
  breach: boolean
  budget_total_requests?: number
  budget_allowed_errors?: number
  budget_consumed_errors?: number
  budget_remaining_errors?: number
}

// GET /api/k8s/monitor/service-release
export interface ReleaseRecord {
  ticket_id?: string
  title?: string
  version?: string
  status?: string
  released_at?: string
  source: 'k8s_deployment' | string
}

export interface ReleaseCheckResult {
  service: string
  checked: boolean
  has_release: boolean
  source: 'k8s_deployment' | 'unconfigured' | 'error' | string
  lookback_hours: number
  namespace?: string
  deployment?: string
  records: ReleaseRecord[]
  summary: string
  error?: string
}

// GET /api/k8s/monitor/alert-eval
export interface SLARuleTriggerSample {
  target: string
  service?: string
  current_value: number
  detail: string
  release_info?: string
}

export interface SLARulePosture {
  rule_id: string
  name: string
  scope: 'interface' | 'service'
  category:
    | 'error_5xx'
    | 'latency_p95'
    | 'slow_cancel'
    | 'client_4xx'
    | 'error_rate'
    | 'p95_fluctuation'
    | 'cancellation'
  priority: 'P1' | 'P2' | 'P3'
  severity: 'critical' | 'warning' | 'info'
  enabled?: boolean
  threshold: number
  threshold_p1?: number
  window_desc: string
  evaluated_count: number
  triggered_count: number
  samples: SLARuleTriggerSample[]
}

export interface SLAAlertEvalSummary {
  alert_enabled: boolean
  evaluated_at: string
  eval_window_minutes?: number
  short_window_minutes: number
  long_window_minutes: number
  yesterday_pad_minutes: number
  total_triggered: number
  rules: SLARulePosture[]
}

// GET /api/k8s/monitor/burnrate
export interface BurnRateWindow {
  name: string
  long_window: string
  short_window: string
  factor: number
  severity: string
  speed_desc: string
  long_burn: number
  short_burn: number
  long_requests?: number
  short_requests?: number
  min_requests?: number
  triggered: boolean
}

// GET /api/k8s/monitor/requests
export interface RequestLogItem {
  timestamp: string
  domain?: string
  method: string
  status: number
  path: string
  query: string
  response_time: number
  upstream_time: number
  request_length: number
  response_length: number
  client_ip: string
  trace_id: string
}
export interface RequestLogsResp {
  total: number
  items: RequestLogItem[] | null
}

export interface MonitorQueryOptions {
  nocache?: boolean
}

function noCacheParam(opts?: MonitorQueryOptions): number | undefined {
  return opts?.nocache ? 1 : undefined
}

export const getMonitorDomains = (opts?: MonitorQueryOptions) =>
  apiGet<string[]>('/monitor/domains', { nocache: noCacheParam(opts) })

export const getMonitorDomainSummaries = (timeRange: TimeRange, opts?: MonitorQueryOptions) =>
  apiGet<DomainSLOSummary[]>('/monitor/domains/summary', {
    time_range: timeRange,
    nocache: noCacheParam(opts),
  })

export const getMonitorSLOConfig = () =>
  apiGet<MonitorSLOConfig>('/monitor/slo-config')

export const updateMonitorSLOConfig = (cfg: MonitorSLOConfig) =>
  apiSend<MonitorSLOConfig>('PUT', '/monitor/slo-config', cfg)

export const getMonitorSLASettings = () =>
  apiGet<MonitorSLASettings>('/monitor/sla-settings')

export const updateMonitorSLASettings = (cfg: MonitorSLASettings) =>
  apiSend<MonitorSLASettings>('PUT', '/monitor/sla-settings', cfg)

export const getMonitorPaths = (domain: string, opts?: MonitorQueryOptions) =>
  apiGet<string[]>('/monitor/paths', { domain, nocache: noCacheParam(opts) })

export const getMonitorOverview = (
  domain: string,
  path: string,
  timeRange: TimeRange,
  service?: string,
  opts?: MonitorQueryOptions,
) =>
  apiGet<MonitorOverview>('/monitor/overview', {
    domain,
    path,
    service,
    time_range: timeRange,
    nocache: noCacheParam(opts),
  })

export const getMonitorTrend = (
  domain: string,
  path: string,
  timeRange: TimeRange,
  service?: string,
  opts?: MonitorQueryOptions,
) =>
  apiGet<TrendPoint[] | null>('/monitor/trend', {
    domain,
    path,
    service,
    time_range: timeRange,
    nocache: noCacheParam(opts),
  })

export const getMonitorTop = (
  domain: string,
  path: string,
  timeRange: TimeRange,
  opts?: MonitorQueryOptions,
) =>
  apiGet<TopPathsResp>('/monitor/top', {
    domain,
    path,
    time_range: timeRange,
    nocache: noCacheParam(opts),
  })

export const getMonitorInterfaces = (
  domain: string,
  timeRange: TimeRange,
  service?: string,
  path?: string,
  opts?: MonitorQueryOptions,
) =>
  apiGet<InterfaceSLOItem[]>('/monitor/interfaces', {
    domain,
    service,
    path,
    time_range: timeRange,
    nocache: noCacheParam(opts),
  })

export const getMonitorServices = (
  domain: string,
  timeRange: TimeRange,
  opts?: MonitorQueryOptions,
) =>
  apiGet<ServiceSLOItem[]>('/monitor/services', {
    domain,
    time_range: timeRange,
    nocache: noCacheParam(opts),
  })

export const getMonitorServiceRelease = (
  service: string,
  hours?: number,
  namespace?: string,
  deployment?: string,
) => apiGet<ReleaseCheckResult>('/monitor/service-release', { service, hours, namespace, deployment })

export const getMonitorAlertEval = (domain: string, opts?: MonitorQueryOptions) =>
  apiGet<SLAAlertEvalSummary>('/monitor/alert-eval', {
    domain,
    nocache: noCacheParam(opts),
  })

export const getMonitorBurnRate = (domain: string, path: string) =>
  apiGet<BurnRateWindow[]>('/monitor/burnrate', { domain, path })

export const getMonitorRequests = (
  domain: string,
  path: string,
  timeRange: TimeRange,
  onlyErrors: boolean,
  page: number,
  limit = 20,
  service?: string,
) =>
  apiGet<RequestLogsResp>('/monitor/requests', {
    domain,
    path,
    service,
    time_range: timeRange,
    errors: onlyErrors ? 1 : 0,
    page,
    limit,
  })
