// 多集群异构版本 Grafana（9.4.7 / 11.1.5 / 13.0.1）只读 API 客户端。
// 后端统一包裹 { msg, data } 信封并全量采用 GET 路由（天然兼容 readonly 账号且不污染平台写操作审计）。

import { apiGet } from './client'

export type GrafanaSceneHint = 'cluster' | 'node' | 'pod' | 'namespace'

export interface GrafanaDatasourceSummary {
  uid: string
  name: string
  type: string
  isDefault: boolean
}

export interface GrafanaStatus {
  connected: boolean
  backendType: string
  version: string
  service: string
  detection: string
  externalUrl: string
  dashboardCount: number
  datasources: GrafanaDatasourceSummary[]
  error: string
}

export interface GrafanaFolderItem {
  uid: string
  title: string
  count: number
}

export interface GrafanaDashboardSummary {
  uid: string
  title: string
  folderUid: string
  folderTitle: string
  tags: string[]
  url: string
  sceneHints?: GrafanaSceneHint[]
}

export interface GrafanaCatalog {
  externalUrl: string
  version: string
  backendType: string
  folders: GrafanaFolderItem[]
  dashboards: GrafanaDashboardSummary[]
}

export type GrafanaVarType =
  | 'query'
  | 'datasource'
  | 'custom'
  | 'interval'
  | 'constant'
  | 'textbox'

export interface GrafanaVarOption {
  text: string
  value: string
}

export interface NormalizedVariable {
  name: string
  label: string
  type: GrafanaVarType
  hide: 0 | 1 | 2 | number
  multi: boolean
  includeAll: boolean
  allValue: string
  current: string[]
  options: GrafanaVarOption[]
  dependsOn: string[]
}

export type NormalizedPanelType =
  | 'timeseries'
  | 'stat'
  | 'gauge'
  | 'bargauge'
  | 'barchart'
  | 'piechart'
  | 'table'
  | 'logs'
  | 'text'
  | 'unsupported'

export interface GrafanaThresholdStep {
  value: number | null
  color: string
}

export interface GrafanaValueMapping {
  type: string
  match: string
  text: string
  color: string
}

export interface GrafanaTargetSummary {
  refId: string
  expr: string
  datasourceType: string
}

export interface NormalizedPanel {
  id: number
  title: string
  description: string
  type: NormalizedPanelType
  rawType: string
  gridPos: { x: number; y: number; w: number; h: number }
  unit: string
  decimals?: number | null
  min?: number | null
  max?: number | null
  stackMode: 'none' | 'normal' | 'percent' | string
  fillOpacity: number
  drawStyle: 'line' | 'bars' | 'points' | string
  legendMode: 'list' | 'table' | 'hidden' | string
  legendCalcs: string[]
  reducer: string
  sparkline: boolean
  orientation: 'horizontal' | 'vertical' | string
  textMode: 'markdown' | 'html' | string
  textContent: string
  thresholds: GrafanaThresholdStep[]
  mappings: GrafanaValueMapping[]
  targetsSummary: GrafanaTargetSummary[]
  unsupportedReason: string
  externalPanelUrl: string
}

export interface NormalizedSection {
  id: string
  title: string
  collapsed: boolean
  panels: NormalizedPanel[]
}

export interface NormalizedDashboard {
  uid: string
  title: string
  description: string
  tags: string[]
  folderTitle: string
  schemaVersion: number
  timezone: string
  editable: boolean
  externalDashboardUrl: string
  variables: NormalizedVariable[]
  sections: NormalizedSection[]
}

export interface GrafanaVarValuesResult {
  name: string
  options: GrafanaVarOption[]
}

export interface GrafanaSeriesStats {
  min?: number | null
  max?: number | null
  mean?: number | null
  last?: number | null
  lastNotNull?: number | null
  sum?: number | null
}

export interface GrafanaSeries {
  name: string
  refId: string
  labels?: Record<string, string>
  points: [number, number | null][]
  stats?: GrafanaSeriesStats
  textValue?: string
}

export interface GrafanaTableData {
  columns: string[]
  rows: (string | number | boolean | null)[][]
}

export interface GrafanaLogEntry {
  ts?: string
  timestamp?: string
  line?: string
  message?: string
  level?: string
  labels?: Record<string, string>
}

export interface GrafanaPanelQueryResult {
  panelId: number
  kind: string
  series: GrafanaSeries[]
  table?: GrafanaTableData
  logs?: (GrafanaLogEntry | string)[]
  unsupportedReason?: string
  warnings?: string[]
}

function serializeVarsParam(vars?: Record<string, string[]>): string | undefined {
  if (!vars) return undefined
  const keys = Object.keys(vars)
  if (keys.length === 0) return undefined
  // api/client.ts buildQuery 内部通过 URLSearchParams 自动编码查询参数，此处仅做 JSON 序列化避免双重编码
  return JSON.stringify(vars)
}

export interface GrafanaQueryOptions {
  nocache?: boolean
}

function noCacheParam(nocache?: boolean): number | undefined {
  return nocache ? 1 : undefined
}

// 1. GET /api/k8s/grafana/status?cluster=<cluster>
export const getGrafanaStatus = (cluster?: string, opts?: GrafanaQueryOptions) =>
  apiGet<GrafanaStatus>('/grafana/status', { cluster, nocache: noCacheParam(opts?.nocache) })

// 2. GET /api/k8s/grafana/dashboards?cluster=<cluster>
export const getGrafanaDashboards = (cluster?: string, opts?: GrafanaQueryOptions) =>
  apiGet<GrafanaCatalog>('/grafana/dashboards', { cluster, nocache: noCacheParam(opts?.nocache) })

// 3. GET /api/k8s/grafana/dashboard?cluster=<cluster>&uid=<uid>
export const getGrafanaDashboard = (uid: string, cluster?: string, opts?: GrafanaQueryOptions) =>
  apiGet<NormalizedDashboard>('/grafana/dashboard', {
    cluster,
    uid,
    nocache: noCacheParam(opts?.nocache),
  })

// 4. GET /api/k8s/grafana/var-values?cluster=<cluster>&uid=<uid>&var=<varName>&start=<unixSec>&end=<unixSec>&vars=<json>
export const getGrafanaVarValues = (params: {
  cluster?: string
  uid: string
  varName: string
  start: number
  end: number
  vars?: Record<string, string[]>
  nocache?: boolean
}) =>
  apiGet<GrafanaVarValuesResult>('/grafana/var-values', {
    cluster: params.cluster,
    uid: params.uid,
    var: params.varName,
    start: params.start,
    end: params.end,
    vars: serializeVarsParam(params.vars),
    nocache: noCacheParam(params.nocache),
  })

// 5. GET /api/k8s/grafana/panel-query?cluster=<cluster>&uid=<uid>&panel_id=<int64>&start=<unixSec>&end=<unixSec>&step=<sec>&vars=<json>
export const queryGrafanaPanel = (params: {
  cluster?: string
  uid: string
  panelId: number
  start: number
  end: number
  step?: number
  vars?: Record<string, string[]>
  nocache?: boolean
}) =>
  apiGet<GrafanaPanelQueryResult>('/grafana/panel-query', {
    cluster: params.cluster,
    uid: params.uid,
    panel_id: params.panelId,
    start: params.start,
    end: params.end,
    step: params.step,
    vars: serializeVarsParam(params.vars),
    nocache: noCacheParam(params.nocache),
  })
