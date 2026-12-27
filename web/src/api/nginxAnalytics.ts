// 原生 ClickHouse Nginx 流量深度分析 API 封装（只读 GET）。
// 严格对齐后端 controller/nginx_analytics.go 注册的 5 个 /api/k8s/monitor/nginx-analytics/* 端点。
import { apiGet } from './client'

export type NginxAnalyticsPresetRange = '15m' | '1h' | '6h' | '24h' | '7d'
export type NginxAnalyticsUriMode = 'path' | 'top_path'
export type NginxAnalyticsSortBy = 'pv' | 'p95' | 'avg' | 'resp_bytes' | 'err_5xx' | 'slow'

export interface NginxAnalyticsFilterQuery {
  start?: number
  end?: number
  time_range?: NginxAnalyticsPresetRange
  step?: number
  server_ip?: string
  /** "" 表示跨全部入口（含空域名）；"__EMPTY__" 精确筛选 domain = '' 宿主机流量 */
  domain?: string
  /** "" | "2xx" | "3xx" | "4xx" | "5xx" | "non2xx" | 具体三位状态码如 "404"、"499"、"502" */
  status?: string
  path?: string
  uri_mode?: NginxAnalyticsUriMode
  client_ip?: string
  limit?: number
  nocache?: boolean
}

// 1. GET /api/k8s/monitor/nginx-analytics/options
export interface NginxAnalyticsOptions {
  connected: boolean
  database: string
  error: string
  serverIps: string[]
  domains: string[]
  hasEmptyDomain: boolean
  topPaths: string[]
  topClientIps: string[]
}

// 2. GET /api/k8s/monitor/nginx-analytics/overview
export interface NginxAnalyticsKPI {
  totalPv: number
  uniqueUv: number
  avgQps: number
  peakQps: number
  /** 200..399 请求成功率，范围 0..100 */
  successRate: number
  avgLatencySec: number
  p50LatencySec: number
  p95LatencySec: number
  p99LatencySec: number
  avgUpstreamSec: number
  totalReqBytes: number
  totalRespBytes: number
  peakOutBps: number
  count2xx: number
  count3xx: number
  count4xx: number
  count5xx: number
  slowCount500ms: number
}

export interface NginxAnalyticsSeriesPoint {
  t: number
  pv: number
  uv: number
  qps: number
  avgLatencySec: number
  p50LatencySec: number
  p95LatencySec: number
  p99LatencySec: number
  avgUpstreamSec: number
  inBps: number
  outBps: number
  c1xx: number
  c2xx: number
  c3xx: number
  c4xx: number
  c5xx: number
  slowCount: number
  slowRatioPct: number
}

export interface LatencyBucketItem {
  bucket: '<10ms' | '10~50ms' | '50~200ms' | '200~500ms' | '500ms~1s' | '>=1s' | string
  count: number
  ratioPct: number
}

export interface DimensionItem {
  name: string
  count: number
  ratioPct: number
}

export interface NginxAnalyticsOverview {
  connected: boolean
  error: string
  start: number
  end: number
  stepSeconds: number
  kpi: NginxAnalyticsKPI
  series: NginxAnalyticsSeriesPoint[]
  latencyBuckets: LatencyBucketItem[]
  methods: DimensionItem[]
}

// 3. GET /api/k8s/monitor/nginx-analytics/upstreams
export interface GatewayNodeSeries {
  name: string
  totalPv: number
  ratioPct: number
  avgLatencySec: number
  p95LatencySec: number
  count5xx: number
  error5xxPct: number
  qpsSeries: number[]
  sharePctSeries: number[]
  latencySeries: number[]
}

export interface UpstreamNodeSeries {
  name: string
  totalPv: number
  ratioPct: number
  avgUpstreamSec: number
  p95UpstreamSec: number
  avgLatencySec: number
  count4xx: number
  count5xx: number
  error5xxPct: number
  qpsSeries: number[]
  sharePctSeries: number[]
  latencySeries: number[]
}

export interface NginxAnalyticsUpstreams {
  connected: boolean
  error: string
  stepSeconds: number
  timestamps: number[]
  gateways: GatewayNodeSeries[]
  upstreams: UpstreamNodeSeries[]
}

// 4. GET /api/k8s/monitor/nginx-analytics/uris
export interface UriRankItem {
  uri: string
  pv: number
  uv: number
  qps: number
  avgRespBytes: number
  totalRespBytes: number
  avgLatencySec: number
  p50LatencySec: number
  p95LatencySec: number
  p99LatencySec: number
  maxLatencySec: number
  count2xx: number
  count4xx: number
  count5xx: number
  slowCount500ms: number
  errorRatePct: number
  error5xxPct: number
}

export interface NginxSampleLog {
  timestamp: string | number
  serverIp: string
  domain: string
  method: string
  path: string
  query: string
  status: number
  responseTimeSec: number
  upstreamTimeSec: number
  upstreamHost: string
  responseBytes: number
  clientIp: string
  region: string
  userAgent: string
}

export interface NginxAnalyticsURIs {
  connected: boolean
  error: string
  groupBy: NginxAnalyticsUriMode | string
  items: UriRankItem[]
  slowOrErrorSamples: NginxSampleLog[]
}

// 5. GET /api/k8s/monitor/nginx-analytics/clients
export interface ClientRankItem {
  clientIp: string
  region: string
  city: string
  pv: number
  qps: number
  totalReqBytes: number
  totalRespBytes: number
  avgLatencySec: number
  count4xx: number
  count5xx: number
  errorRatePct: number
}

export interface NginxAnalyticsClients {
  connected: boolean
  error: string
  clients: ClientRankItem[]
  regions: DimensionItem[]
  cities: DimensionItem[]
  referers: DimensionItem[]
  browsers: DimensionItem[]
  osList: DimensionItem[]
  devices: DimensionItem[]
}

function toCommonQueryRecord(
  q: NginxAnalyticsFilterQuery,
): Record<string, string | number | undefined> {
  return {
    start: q.start && q.start > 0 ? Math.floor(q.start) : undefined,
    end: q.end && q.end > 0 ? Math.floor(q.end) : undefined,
    time_range: q.time_range,
    step: q.step && q.step > 0 ? Math.floor(q.step) : undefined,
    server_ip: q.server_ip || undefined,
    domain: q.domain || undefined,
    status: q.status || undefined,
    path: q.path || undefined,
    uri_mode: q.path ? q.uri_mode || 'path' : undefined,
    client_ip: q.client_ip || undefined,
    limit: q.limit && q.limit > 0 ? q.limit : undefined,
    nocache: q.nocache ? 1 : undefined,
  }
}

export function getNginxAnalyticsOptions(
  query: NginxAnalyticsFilterQuery,
): Promise<NginxAnalyticsOptions> {
  return apiGet<NginxAnalyticsOptions>(
    '/monitor/nginx-analytics/options',
    toCommonQueryRecord(query),
  )
}

export function getNginxAnalyticsOverview(
  query: NginxAnalyticsFilterQuery,
): Promise<NginxAnalyticsOverview> {
  return apiGet<NginxAnalyticsOverview>(
    '/monitor/nginx-analytics/overview',
    toCommonQueryRecord(query),
  )
}

export function getNginxAnalyticsUpstreams(
  query: NginxAnalyticsFilterQuery,
): Promise<NginxAnalyticsUpstreams> {
  return apiGet<NginxAnalyticsUpstreams>(
    '/monitor/nginx-analytics/upstreams',
    toCommonQueryRecord(query),
  )
}

export function getNginxAnalyticsURIs(
  query: NginxAnalyticsFilterQuery & {
    group_by?: NginxAnalyticsUriMode
    sort_by?: NginxAnalyticsSortBy
  },
): Promise<NginxAnalyticsURIs> {
  return apiGet<NginxAnalyticsURIs>('/monitor/nginx-analytics/uris', {
    ...toCommonQueryRecord(query),
    group_by: query.group_by || 'path',
    sort_by: query.sort_by || 'pv',
  })
}

export function getNginxAnalyticsClients(
  query: NginxAnalyticsFilterQuery,
): Promise<NginxAnalyticsClients> {
  return apiGet<NginxAnalyticsClients>(
    '/monitor/nginx-analytics/clients',
    toCommonQueryRecord(query),
  )
}
