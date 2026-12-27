import { apiGet, apiSend } from './client'

export type CorootStatusLevel = 'ok' | 'warning' | 'critical' | 'info' | 'unknown'

export interface CorootProjectInfo {
  id: string
  name: string
}

export interface ApmStatusResponse {
  cluster: string
  connected: boolean
  metricsReady: boolean
  metricsBackend?: string
  metricsDetection?: string
  metricsError?: string
  clickhouseReady: boolean
  clickhouseAddr?: string
  clickhouseDatabase?: string
  clickhouseDetection?: string
  clickhouseError?: string
  traceIngestUrl?: string
  profileIngestUrl: string
  nodeAgentNodes: number
  applicationsCount: number
  projects: CorootProjectInfo[]
  error?: string
}

export type CorootStatusResponse = ApmStatusResponse

export interface ApmDatasourceView {
  scope: 'default' | 'cluster' | 'env'
  cluster?: string
  clickhouseAddr: string
  clickhouseDatabase: string
  clickhouseUser: string
  passwordSet: boolean
  metricsEndpoint: string
  updatedAt?: string
}

export interface ApmSettingsResponse {
  secretNamespace: string
  secretName: string
  persistedInSecret: boolean
  envFallback: ApmDatasourceView
  default: ApmDatasourceView
  clusters: ApmDatasourceView[]
  effectiveSource: 'cluster_secret' | 'default_secret' | 'env_config' | 'auto' | 'none'
  status: ApmStatusResponse
}

export type CorootSettingsResponse = ApmSettingsResponse

export interface UpsertApmDatasourcePayload {
  scope: 'default' | 'cluster'
  cluster?: string
  clickhouseAddr: string
  clickhouseDatabase: string
  clickhouseUser: string
  clickhousePassword?: string
  clearPassword?: boolean
  metricsEndpoint: string
}

export interface TestApmDatasourcePayload extends UpsertApmDatasourcePayload {
  targetCluster?: string
}

export interface KubeaWorkloadRef {
  kind: string
  namespace: string
  name: string
  route: string
}

export interface CorootMetricCell {
  value: string
  status: CorootStatusLevel
  chart: Array<number | null>
}

export interface CorootTechType {
  name: string
  icon: string
  report: string
  status: CorootStatusLevel
}

export interface CorootAppMetrics {
  instances: CorootMetricCell
  latency: CorootMetricCell
  errors: CorootMetricCell
  upstreams: CorootMetricCell
  restarts: CorootMetricCell
  cpu: CorootMetricCell
  memory: CorootMetricCell
  diskIoLoad: CorootMetricCell
  diskUsage: CorootMetricCell
  network: CorootMetricCell
  dns: CorootMetricCell
  logs: CorootMetricCell
}

export type ServiceTierHint =
  | 'ingress'
  | 'application'
  | 'datastore'
  | 'messaging'
  | 'external'
  | 'infra'

export interface CorootApplicationItem {
  id: string
  name: string
  namespace: string
  kind: string
  cluster: string
  category: string
  tier?: ServiceTierHint | string
  source_kind?: 'k8s' | 'host' | 'docker' | 'external' | string
  upstream_count?: number
  downstream_count?: number
  status: CorootStatusLevel
  external: boolean
  techType: CorootTechType
  labels: Record<string, string>
  ips?: string[]
  serviceVips?: string[]
  listenPorts?: string[]
  primaryEndpoint?: string
  kubeaRef?: KubeaWorkloadRef
  metrics: CorootAppMetrics
  hasLogErrors: boolean
  needsIntegration: boolean
}

export interface CorootAppsSummary {
  total: number
  critical: number
  warning: number
  ok: number
  info: number
  unknown: number
  logErrors: number
  needsIntegration: number
}

export interface CorootApplicationsResponse {
  projectId: string
  cluster?: string
  metricsReady: boolean
  clickhouseReady: boolean
  metricsError?: string
  summary: CorootAppsSummary
  categories: string[]
  namespaces: string[]
  items: CorootApplicationItem[]
}

export interface CorootIndicator {
  status: CorootStatusLevel
  message: string
}

export interface CorootMapNode {
  id: string
  name: string
  namespace: string
  kind: string
  cluster: string
  category: string
  tier?: ServiceTierHint | string
  tech_name?: string
  runtime_kind?: string
  source_kind?: 'k8s' | 'host' | 'docker' | 'external' | string
  status: CorootStatusLevel
  icon: string
  external: boolean
  custom: boolean
  tierHint: ServiceTierHint
  readyInstances?: number
  desiredReplicas?: number
  inboundRps?: number
  errorRatePct?: number
  p95LatencyMs?: number
  labels: Record<string, string>
  ips?: string[]
  serviceVips?: string[]
  listenPorts?: string[]
  primaryEndpoint?: string
  indicators: CorootIndicator[]
  kubeaRef?: KubeaWorkloadRef
}

export interface CorootMapEdge {
  id: string
  source: string
  target: string
  status: CorootStatusLevel
  statusReason?: string
  protocols?: string[]
  weight: number
  rps?: number
  errorRatePct?: number
  latencyMs?: number
  tcpFailedRps?: number
  txBytesPerSec?: number
  rxBytesPerSec?: number
  statsLabel?: string
  is_infra_noise?: boolean
}

export interface CorootServiceMapSummary {
  nodeCount: number
  edgeCount: number
  criticalNodes: number
  warningNodes: number
  errorEdges: number
}

export interface CorootServiceMapResponse {
  projectId: string
  cluster?: string
  metricsReady: boolean
  clickhouseReady: boolean
  metricsError?: string
  summary: CorootServiceMapSummary
  categories: string[]
  namespaces: string[]
  nodes: CorootMapNode[]
  edges: CorootMapEdge[]
}

export interface CorootAppInstance {
  id: string
  name?: string
  podName?: string
  nodeName?: string
  podIp?: string
  phase?: string
  ready?: boolean
  status?: CorootStatusLevel
  restarts?: number
  oomKills?: number
  cpuUsageCores?: number
  cpuLimitCores?: number
  memRssBytes?: number
  memLimitBytes?: number
  labels: Record<string, string>
  kubeaRef?: KubeaWorkloadRef
}

export interface CorootAuditCheck {
  id: string
  title: string
  status: CorootStatusLevel
  message: string
  threshold: number
  unit: string
  conditionFormatTemplate: string
}

export interface CorootChartSeries {
  name: string
  title?: string
  color?: string
  fill?: boolean
  data: Array<number | null>
}

export interface CorootChart {
  title: string
  unit?: string
  stacked: boolean
  timestampsMs: number[]
  series: CorootChartSeries[]
}

export interface CorootChartGroup {
  title: string
  charts: CorootChart[]
}

export interface CorootTableCell {
  text: string
  status?: CorootStatusLevel
  unit?: string
  appId?: string
  chart?: Array<number | null>
}

export interface CorootTableRow {
  id: string
  cells: CorootTableCell[]
}

export interface CorootTableWidget {
  header: string[]
  rows: CorootTableRow[]
}

export interface CorootLogPattern {
  severity: string
  sample: string
  messages: number
  sum?: string
  chart: Array<number | null>
}

export interface CorootHeatmapBucket {
  name: string
  title: string
  minMs: number
  maxMs: number
  counts: number[]
  raw_counts?: number[]
  raw_count?: number[]
}

export interface CorootTraceHeatmapCell {
  rate?: number
  raw_count?: number
}

export interface CorootTraceHeatmap {
  title: string
  timestampsMs: number[]
  stepMs: number
  buckets: CorootHeatmapBucket[]
  errors: number[]
  error_raw_counts?: number[]
  p50_ms?: number[]
  p95_ms?: number[]
}

export interface CorootReportWidget {
  kind: 'chart' | 'chart_group' | 'heatmap' | 'table' | 'log_patterns'
  width?: string
  title?: string
  chart?: CorootChart
  chartGroup?: CorootChartGroup
  heatmap?: CorootTraceHeatmap
  table?: CorootTableWidget
  logPatterns?: CorootLogPattern[]
}

export interface CorootAppReport {
  name: string
  status: CorootStatusLevel
  checks: CorootAuditCheck[]
  widgets: CorootReportWidget[]
}

export interface CorootAppDetailResponse {
  projectId: string
  cluster?: string
  metricsReady?: boolean
  clickhouseReady?: boolean
  tracingStatus?: CorootStatusLevel
  profilingStatus?: CorootStatusLevel
  application: CorootMapNode
  instances: CorootAppInstance[]
  nodes: CorootMapNode[]
  edges: CorootMapEdge[]
  reports: CorootAppReport[]
}

export interface CorootTraceOverallStat {
  totalRps: number
  failedRps: number
  errorRatePct: number
  p50Ms: number
  p95Ms: number
  p99Ms: number
}

export interface CorootTraceRouteStat {
  cluster: string
  serviceName: string
  spanName: string
  totalCount?: number
  totalRps: number
  failedRps: number
  errorRatePct: number
  p50Ms: number
  p95Ms: number
  p99Ms: number
}

export interface ApmTraceErrorCause {
  serviceName: string
  spanName: string
  errorMessage: string
  count: number
  sharePct: number
  sampleTraceId: string
}

export interface ApmTraceAttrDiffValue {
  value: string
  selectionPct: number
  baselinePct: number
  deltaPct: number
}

export interface ApmTraceAttrDiff {
  key: string
  maxDelta: number
  topValues: ApmTraceAttrDiffValue[]
}

export type ApmTraceChannel = 'otel' | 'ebpf'
export type ApmTraceSort = 'timestamp_desc' | 'duration_desc' | 'duration_asc'

export interface CorootTracesOverviewResponse {
  projectId: string
  cluster?: string
  source?: string
  metricsReady: boolean
  clickhouseReady: boolean
  ebpfAvailable?: boolean
  services: string[]
  heatmap?: CorootTraceHeatmap
  overall: CorootTraceOverallStat
  routes: CorootTraceRouteStat[]
  errorCauses: ApmTraceErrorCause[]
  attrDiffs: ApmTraceAttrDiff[]
}

export interface CorootTraceListItem {
  traceId: string
  spanId: string
  source?: string
  service: string
  client?: string
  targetService?: string
  protocol?: string
  name: string
  cluster: string
  timestampMs: number
  durationMs: number
  spanCount?: number
  span_count?: number
  errorSpanCount?: number
  services?: string[]
  error: boolean
  statusMessage?: string
  k8sNamespace?: string
  k8sPod?: string
  k8sNode?: string
  httpMethod?: string
  httpStatusCode?: string
  httpUrl?: string
  dbSystem?: string
  dbStatement?: string
  attributes: Record<string, string>
}

export interface CorootTracesListResponse {
  projectId: string
  cluster?: string
  source?: string
  metricsReady: boolean
  clickhouseReady: boolean
  services: string[]
  heatmap?: CorootTraceHeatmap
  page: number
  pageSize: number
  total: number
  limit: number
  items: CorootTraceListItem[]
}

export type CorootAppTracingSource = 'otel' | 'ebpf' | 'agent'

export interface CorootAppTracingResponse extends CorootTracesListResponse {
  sources: Array<{ type: CorootAppTracingSource; name: string; selected: boolean; count?: number }>
}

export interface CorootSpanEvent {
  timestampMs: number
  name: string
  attributes: Record<string, string>
}

export interface CorootTraceSpan {
  id: string
  traceId: string
  parentId: string
  name: string
  service: string
  kind?: string
  cluster: string
  depth: number
  childIds: string[]
  timestampMs: number
  startOffsetMs: number
  durationMs: number
  selfDurationMs: number
  onCriticalPath: boolean
  error: boolean
  isLeafError?: boolean
  statusMessage?: string
  serviceColorIndex: number
  k8sNamespace?: string
  k8sPod?: string
  k8sNode?: string
  k8sDeployment?: string
  kubeaRef?: KubeaWorkloadRef
  httpMethod?: string
  httpStatusCode?: string
  httpUrl?: string
  dbSystem?: string
  dbOperation?: string
  codeLang?: string
  codeStatement?: string
  attributes: Record<string, string>
  resourceAttributes?: Record<string, string>
  events: CorootSpanEvent[]
}

export interface CorootTraceServiceStat {
  name: string
  spanCount: number
  errorCount: number
  selfDurationMs: number
  colorIndex: number
}

export interface CorootTraceDetailResponse {
  projectId: string
  cluster?: string
  traceId: string
  rootService: string
  rootSpanName: string
  startedAtMs: number
  totalDurationMs: number
  spanCount: number
  serviceCount: number
  errorCount: number
  services: CorootTraceServiceStat[]
  spans: CorootTraceSpan[]
}

export interface CorootTraceFilterParam {
  field: 'ServiceName' | 'SpanName' | 'TraceId' | string
  op: '=' | '!=' | '~' | '!~'
  value: string
}

export interface CorootTraceQueryParams {
  cluster?: string
  source?: ApmTraceChannel
  sort?: ApmTraceSort
  page?: number
  pageSize?: number
  from?: string
  to?: string
  tsFrom?: number
  tsTo?: number
  durFromMs?: number
  durToMs?: number
  errors?: boolean
  excludeAux?: boolean
  service?: string
  serviceOp?: string
  spanName?: string
  spanOp?: string
  traceId?: string
  filters?: CorootTraceFilterParam[]
}

export function getApmSettings(cluster?: string): Promise<ApmSettingsResponse> {
  return apiGet<ApmSettingsResponse>('/apm/settings', { cluster })
}

export function upsertApmSettings(
  payload: UpsertApmDatasourcePayload,
  statusCluster?: string,
): Promise<ApmSettingsResponse> {
  return apiSend<ApmSettingsResponse>('PUT', '/apm/settings', payload, {
    cluster: statusCluster,
  })
}

export function deleteApmSettings(params: {
  scope: 'default' | 'cluster'
  cluster?: string
  statusCluster?: string
}): Promise<ApmSettingsResponse> {
  return apiSend<ApmSettingsResponse>('DELETE', '/apm/settings', undefined, {
    scope: params.scope,
    cluster: params.cluster,
    status_cluster: params.statusCluster,
  })
}

export function testApmSettings(
  payload: TestApmDatasourcePayload,
): Promise<ApmStatusResponse> {
  return apiSend<ApmStatusResponse>('POST', '/apm/settings/test', payload)
}

export function getApmStatus(cluster?: string): Promise<ApmStatusResponse> {
  return apiGet<ApmStatusResponse>('/apm/status', { cluster })
}

export const getCorootStatus = getApmStatus

export function getCorootApplications(params: {
  cluster?: string
  from?: string
  to?: string
  refresh?: boolean
}): Promise<CorootApplicationsResponse> {
  return apiGet<CorootApplicationsResponse>('/apm/applications', {
    cluster: params.cluster,
    from: params.from,
    to: params.to,
    refresh: params.refresh ? '1' : undefined,
  })
}

export function getCorootApplicationDetail(params: {
  cluster?: string
  appId: string
  from?: string
  to?: string
  refresh?: boolean
}): Promise<CorootAppDetailResponse> {
  return apiGet<CorootAppDetailResponse>('/apm/application', {
    cluster: params.cluster,
    app_id: params.appId,
    from: params.from,
    to: params.to,
    refresh: params.refresh ? '1' : undefined,
  })
}

export function getCorootServiceMap(params: {
  cluster?: string
  from?: string
  to?: string
  refresh?: boolean
}): Promise<CorootServiceMapResponse> {
  return apiGet<CorootServiceMapResponse>('/apm/map', {
    cluster: params.cluster,
    from: params.from,
    to: params.to,
    refresh: params.refresh ? '1' : undefined,
  })
}

function serializeTraceParams(p: CorootTraceQueryParams): Record<string, string | number | undefined> {
  return {
    cluster: p.cluster,
    source: p.source,
    sort: p.sort,
    page: p.page,
    page_size: p.pageSize,
    from: p.from,
    to: p.to,
    ts_from: p.tsFrom,
    ts_to: p.tsTo,
    dur_from_ms: p.durFromMs !== undefined && p.durFromMs > 0 ? p.durFromMs : undefined,
    dur_to_ms: p.durToMs !== undefined && p.durToMs > 0 ? p.durToMs : undefined,
    errors: p.errors ? 'true' : undefined,
    exclude_aux: p.excludeAux === false ? 'false' : 'true',
    service: p.service || undefined,
    service_op: p.service ? p.serviceOp || '=' : undefined,
    span_name: p.spanName || undefined,
    span_op: p.spanName ? p.spanOp || '=' : undefined,
    trace_id: p.traceId || undefined,
    filters: p.filters && p.filters.length > 0 ? JSON.stringify(p.filters) : undefined,
  }
}

export function getCorootTracesOverview(
  params: CorootTraceQueryParams,
): Promise<CorootTracesOverviewResponse> {
  return apiGet<CorootTracesOverviewResponse>('/apm/traces/overview', serializeTraceParams(params))
}

export function getCorootTracesList(
  params: CorootTraceQueryParams,
): Promise<CorootTracesListResponse> {
  return apiGet<CorootTracesListResponse>('/apm/traces/list', serializeTraceParams(params))
}

export function getCorootTraceDetail(params: {
  cluster?: string
  traceId: string
  from?: string
  to?: string
}): Promise<CorootTraceDetailResponse> {
  return apiGet<CorootTraceDetailResponse>('/apm/traces/detail', {
    cluster: params.cluster,
    trace_id: params.traceId,
    from: params.from,
    to: params.to,
  })
}

export function getCorootAppTracing(params: {
  cluster?: string
  appId: string
  source?: CorootAppTracingSource
  sort?: ApmTraceSort
  page?: number
  pageSize?: number
  from?: string
  to?: string
  tsFrom?: number
  tsTo?: number
  durFromMs?: number
  durToMs?: number
  errors?: boolean
}): Promise<CorootAppTracingResponse> {
  return apiGet<CorootAppTracingResponse>('/apm/application/tracing', {
    cluster: params.cluster,
    app_id: params.appId,
    source: params.source,
    sort: params.sort,
    page: params.page,
    page_size: params.pageSize,
    from: params.from,
    to: params.to,
    ts_from: params.tsFrom,
    ts_to: params.tsTo,
    dur_from_ms: params.durFromMs !== undefined && params.durFromMs > 0 ? params.durFromMs : undefined,
    dur_to_ms: params.durToMs !== undefined && params.durToMs > 0 ? params.durToMs : undefined,
    errors: params.errors ? 'true' : undefined,
  })
}

export function getCorootAppTraceDetail(params: {
  cluster?: string
  appId: string
  source?: CorootAppTracingSource
  traceId: string
  from?: string
  to?: string
}): Promise<CorootTraceDetailResponse> {
  return apiGet<CorootTraceDetailResponse>('/apm/application/tracing/detail', {
    cluster: params.cluster,
    app_id: params.appId,
    source: params.source,
    trace_id: params.traceId,
    from: params.from,
    to: params.to,
  })
}
