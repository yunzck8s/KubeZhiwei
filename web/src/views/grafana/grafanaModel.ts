// Grafana 监控大盘纯函数领域模型：
// 1. ~25+ 种 K8s 高频 Grafana 单位格式化器与阈值/值映射求值
// 2. 三集群（devtest v9.4.7 / qatest v11.1.5 / ms v13.0.1）智能选盘与 ?scene=cluster|node|pod|namespace 解析
// 3. 顶栏 AppContext.namespace 单向受控预填（不反向污染全局状态）与节点/工作负载深链提示匹配
// 4. 模板变量 DAG 拓扑排序、级联下游推导、localStorage 收藏/最近访问持久化与 6 路并发池

import type {
  GrafanaDashboardSummary,
  GrafanaSceneHint,
  GrafanaSeries,
  GrafanaThresholdStep,
  GrafanaValueMapping,
  GrafanaVarOption,
  NormalizedVariable,
} from '../../api/grafana'

export const ALL_VAR_SENTINEL = '__all__'
export const GENERAL_FOLDER_UID = '__general__'

export type GrafanaRangePreset = '15m' | '1h' | '6h' | '24h' | 'custom'
export type GrafanaRefreshInterval = 0 | 15 | 30 | 60

export const GRAFANA_RANGE_PRESETS: { value: Exclude<GrafanaRangePreset, 'custom'>; label: string; seconds: number }[] = [
  { value: '15m', label: '15m', seconds: 15 * 60 },
  { value: '1h', label: '1h', seconds: 60 * 60 },
  { value: '6h', label: '6h', seconds: 6 * 3600 },
  { value: '24h', label: '24h', seconds: 24 * 3600 },
]

export const GRAFANA_REFRESH_OPTIONS: { value: GrafanaRefreshInterval; label: string }[] = [
  { value: 0, label: '自动刷新：关' },
  { value: 15, label: '15s' },
  { value: 30, label: '30s' },
  { value: 60, label: '1m' },
]

export interface StorageLike {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
}

function defaultStorage(): StorageLike | null {
  try {
    if (typeof globalThis !== 'undefined' && 'localStorage' in globalThis && globalThis.localStorage) {
      return globalThis.localStorage
    }
  } catch {
    // 隐私模式或 Node 单测环境无 localStorage 时静默降级
  }
  return null
}

function clusterBucketKey(cluster?: string): string {
  const clean = (cluster ?? '').trim()
  return clean || 'default'
}

export function readFavoriteUids(cluster?: string, storage: StorageLike | null = defaultStorage()): string[] {
  if (!storage) return []
  try {
    const raw = storage.getItem(`kubea.grafana.favs.${clusterBucketKey(cluster)}`)
    if (!raw) return []
    const parsed = JSON.parse(raw)
    return Array.isArray(parsed) ? parsed.filter((x): x is string => typeof x === 'string' && x.length > 0) : []
  } catch {
    return []
  }
}

export function toggleFavoriteUid(
  uid: string,
  cluster?: string,
  storage: StorageLike | null = defaultStorage(),
): string[] {
  const current = readFavoriteUids(cluster, storage)
  const exists = current.includes(uid)
  const next = exists ? current.filter((item) => item !== uid) : [uid, ...current]
  if (storage) {
    try {
      storage.setItem(`kubea.grafana.favs.${clusterBucketKey(cluster)}`, JSON.stringify(next))
    } catch {
      /* 忽略配额异常 */
    }
  }
  return next
}

export function readLastDashboardUid(cluster?: string, storage: StorageLike | null = defaultStorage()): string {
  if (!storage) return ''
  try {
    return storage.getItem(`kubea.grafana.lastUid.${clusterBucketKey(cluster)}`) ?? ''
  } catch {
    return ''
  }
}

export function writeLastDashboardUid(
  uid: string,
  cluster?: string,
  storage: StorageLike | null = defaultStorage(),
): void {
  if (!storage || !uid) return
  try {
    storage.setItem(`kubea.grafana.lastUid.${clusterBucketKey(cluster)}`, uid)
  } catch {
    /* 忽略配额异常 */
  }
}

/** 根据时间跨度自适应计算步长（秒），控制单条曲线采样点在 ~60..240 点之间 */
export function computeGrafanaStep(startSec: number, endSec: number, maxPoints = 220): number {
  const span = Math.max(60, endSec - startSec)
  const raw = Math.ceil(span / Math.max(30, maxPoints))
  const candidates = [15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200]
  for (const c of candidates) {
    if (c >= raw) return c
  }
  return 7200
}

// ============================ 单位格式化器 ============================

function formatNumberFixed(val: number, decimals?: number | null, fallbackDecimals = 2): string {
  if (!Number.isFinite(val)) return '—'
  if (decimals != null && decimals >= 0 && decimals <= 8) {
    return val.toFixed(decimals)
  }
  const abs = Math.abs(val)
  if (abs === 0) return '0'
  if (abs >= 100) return val.toFixed(Math.min(1, fallbackDecimals))
  if (abs >= 10) return val.toFixed(Math.min(2, fallbackDecimals))
  if (abs >= 1) return Number(val.toFixed(fallbackDecimals)).toString()
  if (abs >= 0.01) return Number(val.toFixed(Math.max(2, fallbackDecimals))).toString()
  return Number(val.toFixed(4)).toString()
}

function scaleUnits(val: number, base: 1000 | 1024, units: string[], decimals?: number | null): string {
  if (!Number.isFinite(val)) return '—'
  const sign = val < 0 ? '-' : ''
  let abs = Math.abs(val)
  let idx = 0
  while (abs >= base && idx < units.length - 1) {
    abs /= base
    idx++
  }
  const numStr = idx === 0 && Number.isInteger(abs) && decimals == null
    ? String(abs)
    : formatNumberFixed(abs, decimals, idx === 0 ? 0 : 2)
  const suffix = units[idx]
  return suffix ? `${sign}${numStr} ${suffix}` : `${sign}${numStr}`
}

function formatDurationSeconds(seconds: number, decimals?: number | null, compound = false): string {
  if (!Number.isFinite(seconds)) return '—'
  const sign = seconds < 0 ? '-' : ''
  const abs = Math.abs(seconds)
  if (abs === 0) return '0 s'

  if (compound) {
    if (abs < 1) return `${sign}${formatNumberFixed(abs * 1000, decimals, 0)} ms`
    const d = Math.floor(abs / 86400)
    const h = Math.floor((abs % 86400) / 3600)
    const m = Math.floor((abs % 3600) / 60)
    const s = Math.floor(abs % 60)
    if (d > 0) return h > 0 ? `${sign}${d}d ${h}h` : `${sign}${d}d`
    if (h > 0) return m > 0 ? `${sign}${h}h ${m}m` : `${sign}${h}h`
    if (m > 0) return s > 0 ? `${sign}${m}m ${s}s` : `${sign}${m}m`
    return `${sign}${formatNumberFixed(abs, decimals, 1)} s`
  }

  if (abs < 1e-6) return `${sign}${formatNumberFixed(abs * 1e9, decimals, 1)} ns`
  if (abs < 1e-3) return `${sign}${formatNumberFixed(abs * 1e6, decimals, 1)} µs`
  if (abs < 1) return `${sign}${formatNumberFixed(abs * 1e3, decimals, 1)} ms`
  if (abs < 60) return `${sign}${formatNumberFixed(abs, decimals, 2)} s`
  if (abs < 3600) return `${sign}${formatNumberFixed(abs / 60, decimals, 1)} min`
  if (abs < 86400) return `${sign}${formatNumberFixed(abs / 3600, decimals, 1)} hour`
  return `${sign}${formatNumberFixed(abs / 86400, decimals, 1)} day`
}

const IEC_BYTE_UNITS = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']
const SI_BYTE_UNITS = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']
const IEC_BPS_UNITS = ['B/s', 'KiB/s', 'MiB/s', 'GiB/s', 'TiB/s']
const SI_BPS_UNITS = ['B/s', 'KB/s', 'MB/s', 'GB/s', 'TB/s']
const IEC_BITPS_UNITS = ['b/s', 'Kib/s', 'Mib/s', 'Gib/s', 'Tib/s']
const SI_BITPS_UNITS = ['b/s', 'Kb/s', 'Mb/s', 'Gb/s', 'Tb/s']
const SHORT_UNITS = ['', 'K', 'M', 'B', 'T']
const PPS_UNITS = ['pps', 'Kpps', 'Mpps', 'Gpps']
const HZ_UNITS = ['Hz', 'kHz', 'MHz', 'GHz', 'THz']

/**
 * 格式化 K8s 监控大盘 ~25+ 种高频 Grafana 单位。
 * 未知自定义单位安全回退为紧凑数值拼接原单位后缀。
 */
export function formatGrafanaValue(
  value: number | null | undefined,
  unit?: string | null,
  decimals?: number | null,
): string {
  if (value === null || value === undefined || Number.isNaN(value) || !Number.isFinite(value)) {
    return '—'
  }
  const u = (unit ?? '').trim()

  switch (u) {
    case '':
    case 'none':
    case 'string':
      return formatNumberFixed(value, decimals, 2)
    case 'locale':
      return decimals != null
        ? value.toLocaleString('en-US', { minimumFractionDigits: decimals, maximumFractionDigits: decimals })
        : value.toLocaleString('en-US', { maximumFractionDigits: 2 })
    case 'short':
      return scaleUnits(value, 1000, SHORT_UNITS, decimals)

    // 百分比族
    case 'percent':
      return `${formatNumberFixed(value, decimals, 1)}%`
    case 'percentunit':
      return `${formatNumberFixed(value * 100, decimals, 1)}%`

    // 容量字节族（IEC 1024 与 SI 1000）
    case 'bytes':
    case 'iecbytes':
      return scaleUnits(value, 1024, IEC_BYTE_UNITS, decimals)
    case 'decbytes':
      return scaleUnits(value, 1000, SI_BYTE_UNITS, decimals)
    case 'kbytes':
      return scaleUnits(value * 1024, 1024, IEC_BYTE_UNITS, decimals)
    case 'mbytes':
      return scaleUnits(value * 1024 * 1024, 1024, IEC_BYTE_UNITS, decimals)
    case 'gbytes':
      return scaleUnits(value * 1024 * 1024 * 1024, 1024, IEC_BYTE_UNITS, decimals)
    case 'deckbytes':
      return scaleUnits(value * 1000, 1000, SI_BYTE_UNITS, decimals)
    case 'decmbytes':
      return scaleUnits(value * 1e6, 1000, SI_BYTE_UNITS, decimals)
    case 'decgbytes':
      return scaleUnits(value * 1e9, 1000, SI_BYTE_UNITS, decimals)

    // 网络与磁盘吞吐速率族
    case 'Bps':
      return scaleUnits(value, 1000, SI_BPS_UNITS, decimals)
    case 'binBps':
      return scaleUnits(value, 1024, IEC_BPS_UNITS, decimals)
    case 'bps':
      return scaleUnits(value, 1000, SI_BITPS_UNITS, decimals)
    case 'binbps':
      return scaleUnits(value, 1024, IEC_BITPS_UNITS, decimals)
    case 'KBs':
      return scaleUnits(value * 1000, 1000, SI_BPS_UNITS, decimals)
    case 'MBs':
      return scaleUnits(value * 1e6, 1000, SI_BPS_UNITS, decimals)
    case 'GBs':
      return scaleUnits(value * 1e9, 1000, SI_BPS_UNITS, decimals)
    case 'KiBs':
      return scaleUnits(value * 1024, 1024, IEC_BPS_UNITS, decimals)
    case 'MiBs':
      return scaleUnits(value * 1024 * 1024, 1024, IEC_BPS_UNITS, decimals)
    case 'GiBs':
      return scaleUnits(value * 1024 * 1024 * 1024, 1024, IEC_BPS_UNITS, decimals)
    case 'pps':
      return scaleUnits(value, 1000, PPS_UNITS, decimals)

    // 时延与持续时长族
    case 'ns':
      return formatDurationSeconds(value / 1e9, decimals, false)
    case 'µs':
    case 'us':
      return formatDurationSeconds(value / 1e6, decimals, false)
    case 'ms':
      return formatDurationSeconds(value / 1e3, decimals, false)
    case 's':
      return formatDurationSeconds(value, decimals, false)
    case 'm':
      return formatDurationSeconds(value * 60, decimals, false)
    case 'h':
      return formatDurationSeconds(value * 3600, decimals, false)
    case 'd':
      return formatDurationSeconds(value * 86400, decimals, false)
    case 'dtdurations':
    case 'dthms':
    case 'timeticks':
      return formatDurationSeconds(u === 'timeticks' ? value / 100 : value, decimals, true)

    // 速率、QPS、IOPS 与 CPU 核数
    case 'reqps':
      return `${scaleUnits(value, 1000, SHORT_UNITS, decimals)} req/s`.replace('  ', ' ')
    case 'ops':
      return `${scaleUnits(value, 1000, SHORT_UNITS, decimals)} ops/s`.replace('  ', ' ')
    case 'rps':
      return `${scaleUnits(value, 1000, SHORT_UNITS, decimals)} r/s`.replace('  ', ' ')
    case 'wps':
      return `${scaleUnits(value, 1000, SHORT_UNITS, decimals)} w/s`.replace('  ', ' ')
    case 'iops':
      return `${scaleUnits(value, 1000, SHORT_UNITS, decimals)} iops`.replace('  ', ' ')
    case 'cpm':
      return `${formatNumberFixed(value, decimals, 1)} cpm`
    case 'opm':
      return `${formatNumberFixed(value, decimals, 1)} opm`
    case 'cores':
    case 'cpu': {
      const abs = Math.abs(value)
      if (abs > 0 && abs < 0.1 && decimals == null) {
        return `${Math.round(value * 1000)}m`
      }
      return `${formatNumberFixed(value, decimals, 2)} cores`
    }
    case 'hertz':
    case 'Hz':
      return scaleUnits(value, 1000, HZ_UNITS, decimals)
    case 'rotrpm':
      return `${formatNumberFixed(value, decimals, 0)} rpm`

    // 布尔与时间戳
    case 'bool':
      return value === 0 ? 'False' : 'True'
    case 'bool_yes_no':
      return value === 0 ? 'No' : 'Yes'
    case 'bool_on_off':
      return value === 0 ? 'Off' : 'On'
    case 'dateTimeAsIso': {
      const ms = value > 1e11 ? value : value * 1000
      return new Date(ms).toISOString().replace('T', ' ').slice(0, 19)
    }
    case 'dateTimeFromNow': {
      const ms = value > 1e11 ? value : value * 1000
      const diffSec = Math.max(0, (Date.now() - ms) / 1000)
      return `${formatDurationSeconds(diffSec, 0, true)} ago`
    }
    default:
      return `${formatNumberFixed(value, decimals, 2)} ${u}`
  }
}

// ============================ 颜色归一化、阈值与值映射 ============================

const GRAFANA_NAMED_COLORS: Record<string, string> = {
  green: '#3fb950',
  'semi-dark-green': '#3fb950',
  'dark-green': '#2ea043',
  'light-green': '#56d364',
  'super-light-green': '#56d364',
  yellow: '#e39e36',
  'semi-dark-yellow': '#e39e36',
  'dark-yellow': '#d29922',
  'light-yellow': '#f0b72f',
  orange: '#d97757',
  'semi-dark-orange': '#d97757',
  'dark-orange': '#c6613f',
  'light-orange': '#e88e6d',
  red: '#f87171',
  'semi-dark-red': '#f87171',
  'dark-red': '#ef4444',
  'light-red': '#fca5a5',
  blue: '#60a5fa',
  'semi-dark-blue': '#60a5fa',
  'dark-blue': '#3b82f6',
  'light-blue': '#38bdf8',
  purple: '#a78bfa',
  'semi-dark-purple': '#a78bfa',
  text: 'var(--cds-text-primary)',
  transparent: 'var(--cds-text-primary)',
}

export function normalizeGrafanaColor(raw?: string | null): string {
  if (!raw) return ''
  const key = raw.trim().toLowerCase()
  if (!key) return ''
  if (GRAFANA_NAMED_COLORS[key]) return GRAFANA_NAMED_COLORS[key]
  if (key.startsWith('#') || key.startsWith('rgb') || key.startsWith('var(')) return raw.trim()
  return ''
}

export function resolveThresholdColor(
  value: number | null | undefined,
  thresholds?: GrafanaThresholdStep[] | null,
): string {
  if (!thresholds || thresholds.length === 0 || value == null || !Number.isFinite(value)) {
    return ''
  }
  let chosen = ''
  const numericSteps: { value: number; color: string }[] = []
  for (const step of thresholds) {
    if (step.value === null || step.value === undefined) {
      chosen = normalizeGrafanaColor(step.color) || chosen
    } else if (Number.isFinite(step.value)) {
      numericSteps.push({ value: step.value, color: normalizeGrafanaColor(step.color) })
    }
  }
  numericSteps.sort((a, b) => a.value - b.value)
  for (const step of numericSteps) {
    if (value >= step.value && step.color) {
      chosen = step.color
    }
  }
  return chosen
}

export function applyValueMappings(
  rawValue: string | number | boolean | null | undefined,
  mappings?: GrafanaValueMapping[] | null,
): { matched: boolean; text: string; color: string } {
  if (!mappings || mappings.length === 0) {
    return { matched: false, text: '', color: '' }
  }
  const strVal = rawValue === null || rawValue === undefined ? '' : String(rawValue)
  const numVal = typeof rawValue === 'number' ? rawValue : strVal !== '' ? Number(strVal) : NaN

  for (const m of mappings) {
    const mType = (m.type || '').toLowerCase()
    const matchExpr = m.match ?? ''
    if (mType === 'special') {
      const cond = matchExpr.toLowerCase()
      const isNull = rawValue === null || rawValue === undefined
      const isNaNVal = typeof rawValue === 'number' && Number.isNaN(rawValue)
      if (
        ((cond === 'null' || cond === 'null+nan') && isNull) ||
        ((cond === 'nan' || cond === 'null+nan') && isNaNVal) ||
        (cond === 'empty' && strVal === '') ||
        (cond === 'true' && (rawValue === true || strVal.toLowerCase() === 'true' || numVal === 1)) ||
        (cond === 'false' && (rawValue === false || strVal.toLowerCase() === 'false' || numVal === 0))
      ) {
        return { matched: true, text: m.text || strVal, color: normalizeGrafanaColor(m.color) }
      }
    } else if (mType === 'value') {
      if (strVal === matchExpr || (Number.isFinite(numVal) && matchExpr !== '' && numVal === Number(matchExpr))) {
        return { matched: true, text: m.text || strVal, color: normalizeGrafanaColor(m.color) }
      }
    } else if (mType === 'range' && Number.isFinite(numVal)) {
      // 支持 "0..10"、"0:10" 或 JSON 范围字符串
      const sepMatch = /^(-?\d+(?:\.\d+)?)\s*(?:\.\.|:|~)\s*(-?\d+(?:\.\d+)?)$/.exec(matchExpr.trim())
      if (sepMatch) {
        const from = Number(sepMatch[1])
        const to = Number(sepMatch[2])
        if (numVal >= from && numVal <= to) {
          return { matched: true, text: m.text || strVal, color: normalizeGrafanaColor(m.color) }
        }
      }
    } else if (mType === 'regex' && matchExpr) {
      try {
        const re = new RegExp(matchExpr)
        if (re.test(strVal)) {
          return { matched: true, text: strVal.replace(re, m.text || strVal), color: normalizeGrafanaColor(m.color) }
        }
      } catch {
        /* 忽略非法正则 */
      }
    }
  }
  return { matched: false, text: '', color: '' }
}

/** 按面板配置的 reducer 聚合单条序列值（优先消费后端预计算的 stats） */
export function reduceSeriesValue(series: GrafanaSeries, reducer = 'lastNotNull'): number | null {
  const r = (reducer || 'lastNotNull').trim().toLowerCase()
  const stats = series.stats
  if (stats) {
    if ((r === 'lastnotnull' || r === 'current') && stats.lastNotNull != null) return stats.lastNotNull
    if (r === 'last' && stats.last != null) return stats.last
    if ((r === 'mean' || r === 'avg') && stats.mean != null) return stats.mean
    if (r === 'max' && stats.max != null) return stats.max
    if (r === 'min' && stats.min != null) return stats.min
    if ((r === 'sum' || r === 'total') && stats.sum != null) return stats.sum
  }

  const pts = series.points ?? []
  const valid: number[] = []
  for (const [, v] of pts) {
    if (v !== null && v !== undefined && Number.isFinite(v)) valid.push(v)
  }
  if (r === 'count') return valid.length
  if (pts.length === 0) return null
  if (r === 'last') {
    const v = pts[pts.length - 1]?.[1]
    return v != null && Number.isFinite(v) ? v : null
  }
  if (valid.length === 0) return null
  if (r === 'first' || r === 'firstnotnull') return valid[0]
  if (r === 'min') return Math.min(...valid)
  if (r === 'max') return Math.max(...valid)
  if (r === 'sum' || r === 'total') return valid.reduce((acc, x) => acc + x, 0)
  if (r === 'mean' || r === 'avg') return valid.reduce((acc, x) => acc + x, 0) / valid.length
  if (r === 'range') return Math.max(...valid) - Math.min(...valid)
  if (r === 'diff') return valid[valid.length - 1] - valid[0]
  return valid[valid.length - 1]
}

// ============================ 三集群智能选盘与场景深链 ============================

const CANONICAL_UIDS_BY_SCENE: Record<GrafanaSceneHint, string[]> = {
  // qatest & ms: k8s_views_global | devtest: Kubernetes / Compute Resources / Cluster
  cluster: ['k8s_views_global', 'efa86fd1d0c121a26444b636a3f509a8'],
  // qatest & ms: Node Exporter Full / k8s_views_nodes | devtest: Node Exporter / Nodes
  node: ['rYdddlPWk', 'k8s_views_nodes', 'AYA42jeNk'],
  // qatest & ms: k8s_views_pods | devtest: Kubernetes / Compute Resources / Pod
  pod: ['k8s_views_pods', '6581e46e4e5c7ba40a07646395ef7b23', 'app-monitoring-generic-v1'],
  // qatest & ms: k8s_views_ns | devtest: Kubernetes / Compute Resources / Namespace (Pods)
  namespace: ['k8s_views_ns', '85a562078cdf77779eaa1add43ccec1e'],
}

const TITLE_PATTERNS_BY_SCENE: Record<GrafanaSceneHint, RegExp[]> = {
  cluster: [
    /compute resources\s*\/\s*cluster$/i,
    /views\s*\/\s*global/i,
    /cluster\s*overview/i,
    /kubernetes.*cluster/i,
  ],
  node: [
    /node\s*exporter\s*full/i,
    /node\s*exporter\s*\/\s*nodes/i,
    /views\s*\/\s*nodes/i,
    /compute resources\s*\/\s*node/i,
    /node\s*exporter/i,
  ],
  pod: [
    /compute resources\s*\/\s*pod$/i,
    /views\s*\/\s*pods/i,
    /通用应用监控/,
    /\bpod(s)?\b/i,
  ],
  namespace: [
    /namespace\s*\(pods\)/i,
    /views\s*\/\s*namespaces/i,
    /compute resources\s*\/\s*namespace/i,
  ],
}

export function pickBestDashboardForScene(
  dashboards: GrafanaDashboardSummary[],
  scene: GrafanaSceneHint,
): string {
  if (dashboards.length === 0) return ''
  const byUid = new Map(dashboards.map((d) => [d.uid, d]))

  // 1. 精确命中三集群实测核心权威 UID
  for (const canonicalUid of CANONICAL_UIDS_BY_SCENE[scene]) {
    if (byUid.has(canonicalUid)) return canonicalUid
  }

  // 2. 命中标题启发式正则（在带有 sceneHints 的候选中优先）
  const hinted = dashboards.filter((d) => d.sceneHints?.includes(scene))
  const poolOrder = hinted.length > 0 ? [hinted, dashboards] : [dashboards]
  for (const pool of poolOrder) {
    for (const pattern of TITLE_PATTERNS_BY_SCENE[scene]) {
      const hit = pool.find((d) => pattern.test(d.title))
      if (hit) return hit.uid
    }
    if (pool === hinted && hinted.length > 0) {
      return hinted[0].uid
    }
  }
  return ''
}

export interface ResolveDashboardInput {
  dashboards: GrafanaDashboardSummary[]
  urlUid?: string | null
  scene?: GrafanaSceneHint | string | null
  lastVisitedUid?: string | null
  favoriteUids?: string[]
}

/**
 * 看板初始 UID 决策回退链：
 * 1. URL ?uid= 显式指定（在目录中存在）
 * 2. URL ?scene=cluster|node|pod|namespace 场景适配
 * 3. 当前集群最近浏览的 lastVisitedUid
 * 4. 当前集群 ★ 收藏置顶首项
 * 5. 集群总览核心看板启发式兜底 -> 目录首项
 */
export function resolveInitialDashboard(input: ResolveDashboardInput): string {
  const { dashboards } = input
  if (!dashboards || dashboards.length === 0) return ''
  const validUids = new Set(dashboards.map((d) => d.uid))

  const explicitUid = (input.urlUid ?? '').trim()
  if (explicitUid && validUids.has(explicitUid)) {
    return explicitUid
  }

  const rawScene = (input.scene ?? '').trim().toLowerCase()
  if (rawScene === 'cluster' || rawScene === 'node' || rawScene === 'pod' || rawScene === 'namespace') {
    const byScene = pickBestDashboardForScene(dashboards, rawScene)
    if (byScene) return byScene
  }

  const last = (input.lastVisitedUid ?? '').trim()
  if (last && validUids.has(last)) {
    return last
  }

  for (const fav of input.favoriteUids ?? []) {
    if (validUids.has(fav)) return fav
  }

  const clusterDefault = pickBestDashboardForScene(dashboards, 'cluster')
  if (clusterDefault) return clusterDefault

  return dashboards[0].uid
}

// ============================ URL 状态解析、深链构造与 $namespace 单向预填 ============================

export interface GrafanaUrlState {
  uid: string
  scene: GrafanaSceneHint | ''
  viewMode: 'dashboard' | 'catalog'
  rangePreset: GrafanaRangePreset
  customRangeMs: [number, number] | null
  urlVars: Record<string, string[]>
  hintNode: string
  hintIp: string
  hintPod: string
  hintKind: string
}

export function parseGrafanaUrlState(search: string): GrafanaUrlState {
  const usp = new URLSearchParams(search.startsWith('?') ? search.slice(1) : search)
  const uid = (usp.get('uid') ?? '').trim()
  const rawScene = (usp.get('scene') ?? '').trim().toLowerCase()
  const scene: GrafanaSceneHint | '' =
    rawScene === 'cluster' || rawScene === 'node' || rawScene === 'pod' || rawScene === 'namespace'
      ? rawScene
      : ''
  const viewMode = usp.get('view') === 'catalog' ? 'catalog' : 'dashboard'

  const rawFrom = Number(usp.get('from') ?? '')
  const rawTo = Number(usp.get('to') ?? '')
  const hasValidCustomRange =
    usp.has('from') &&
    usp.has('to') &&
    Number.isFinite(rawFrom) &&
    Number.isFinite(rawTo) &&
    rawFrom > 0 &&
    rawTo > rawFrom

  const rawRange = usp.get('range') ?? ''
  const rangePreset: GrafanaRangePreset = hasValidCustomRange
    ? 'custom'
    : rawRange === '15m' || rawRange === '1h' || rawRange === '6h' || rawRange === '24h'
      ? rawRange
      : '1h'
  const customRangeMs: [number, number] | null = hasValidCustomRange ? [rawFrom, rawTo] : null

  const urlVars: Record<string, string[]> = {}
  for (const key of new Set(Array.from(usp.keys()))) {
    if (key.startsWith('var-') && key.length > 4) {
      const varName = key.slice(4)
      const vals = usp.getAll(key).map((v) => v.trim()).filter((v) => v.length > 0)
      if (vals.length > 0) {
        urlVars[varName] = vals
      }
    }
  }

  return {
    uid,
    scene,
    viewMode,
    rangePreset,
    customRangeMs,
    urlVars,
    hintNode: (usp.get('hint_node') ?? '').trim(),
    hintIp: (usp.get('hint_ip') ?? '').trim(),
    hintPod: (usp.get('hint_pod') ?? '').trim(),
    hintKind: (usp.get('hint_kind') ?? '').trim().toLowerCase(),
  }
}

export function buildNodeGrafanaHref(params: { nodeName: string; internalIp?: string }): string {
  const usp = new URLSearchParams()
  usp.set('scene', 'node')
  if (params.nodeName) usp.set('hint_node', params.nodeName)
  if (params.internalIp && params.internalIp !== '—') usp.set('hint_ip', params.internalIp)
  return `/grafana?${usp.toString()}`
}

export function buildWorkloadGrafanaHref(params: {
  kind: string
  name: string
  namespace: string
}): string {
  const usp = new URLSearchParams()
  usp.set('scene', 'pod')
  if (params.namespace) usp.set('var-namespace', params.namespace)
  if (params.name) usp.set('hint_pod', params.name)
  if (params.kind) usp.set('hint_kind', params.kind)
  return `/grafana?${usp.toString()}`
}

function isNamespaceVarName(name: string): boolean {
  const lower = name.trim().toLowerCase()
  return lower === 'namespace' || lower === 'ns' || lower === 'kube_namespace'
}

function isNodeVarName(name: string): boolean {
  const lower = name.trim().toLowerCase()
  return lower === 'node' || lower === 'instance' || lower === 'host' || lower === 'nodename'
}

function isPodVarName(name: string): boolean {
  const lower = name.trim().toLowerCase()
  return lower === 'pod' || lower === 'pod_name' || lower === 'pods'
}

function isWorkloadVarName(name: string): boolean {
  const lower = name.trim().toLowerCase()
  return lower === 'workload' || lower === 'deployment' || lower === 'statefulset' || lower === 'daemonset' || lower === 'app'
}

function matchNodeOption(options: GrafanaVarOption[], hintNode: string, hintIp: string): string | null {
  const realOpts = options.filter((o) => o.value !== ALL_VAR_SENTINEL)
  if (realOpts.length === 0) return null
  if (hintNode) {
    const exact = realOpts.find((o) => o.value === hintNode || o.text === hintNode)
    if (exact) return exact.value
  }
  if (hintIp) {
    const exactIp = realOpts.find((o) => o.value === hintIp || o.value.startsWith(`${hintIp}:`) || o.text.startsWith(`${hintIp}:`))
    if (exactIp) return exactIp.value
    const containsIp = realOpts.find((o) => o.value.includes(hintIp))
    if (containsIp) return containsIp.value
  }
  if (hintNode) {
    const prefix = realOpts.find((o) => o.value.startsWith(`${hintNode}:`) || o.value.includes(hintNode))
    if (prefix) return prefix.value
  }
  return null
}

function matchPodOrWorkloadOptions(
  variable: NormalizedVariable,
  options: GrafanaVarOption[],
  hintPod: string,
  hintKind: string,
): string[] | null {
  if (!hintPod) return null
  const realOpts = options.filter((o) => o.value !== ALL_VAR_SENTINEL)
  if (realOpts.length === 0) return null

  if (isWorkloadVarName(variable.name)) {
    const exact = realOpts.find((o) => o.value === hintPod)
    if (exact) return [exact.value]
  }

  if (isPodVarName(variable.name)) {
    const exact = realOpts.find((o) => o.value === hintPod)
    if (exact) return [exact.value]
    if (hintKind !== 'pod') {
      const prefixMatches = realOpts.filter((o) => o.value.startsWith(`${hintPod}-`))
      if (prefixMatches.length > 0) {
        return variable.multi ? prefixMatches.slice(0, 12).map((o) => o.value) : [prefixMatches[0].value]
      }
    }
  }
  return null
}

export interface InitialVarSeedInput {
  variables: NormalizedVariable[]
  urlVars?: Record<string, string[]>
  globalNamespace?: string
  hintNode?: string
  hintIp?: string
  hintPod?: string
  hintKind?: string
}

/**
 * 计算看板初始变量键值表：
 * - 优先级：URL var-* > 节点/工作负载深链 hint > 顶栏 AppContext.namespace 单向预填 > 看板定义默认值
 * - 隐式 constant 变量（hide=2）始终保留在字典中供下游查询插值使用
 */
export function computeInitialVariables(input: InitialVarSeedInput): Record<string, string[]> {
  const {
    variables,
    urlVars = {},
    globalNamespace = '',
    hintNode = '',
    hintIp = '',
    hintPod = '',
    hintKind = '',
  } = input

  const result: Record<string, string[]> = {}
  const cleanGlobalNs = globalNamespace.trim()

  for (const v of variables) {
    // 1. URL 显式指定 var-<name>
    const fromUrl = urlVars[v.name]
    if (fromUrl && fromUrl.length > 0) {
      result[v.name] = v.multi ? fromUrl : [fromUrl[0]]
      continue
    }

    // 2. 节点详情深链提示匹配（若静态 options 已就绪则精确落点，否则先由默认项占位待 options 拉取后二次对齐）
    if ((hintNode || hintIp) && isNodeVarName(v.name) && v.options.length > 0) {
      const matched = matchNodeOption(v.options, hintNode, hintIp)
      if (matched) {
        result[v.name] = [matched]
        continue
      }
    }

    // 3. 工作负载/Pod 深链提示匹配
    if (hintPod && (isPodVarName(v.name) || isWorkloadVarName(v.name))) {
      if (v.options.length > 0) {
        const matched = matchPodOrWorkloadOptions(v, v.options, hintPod, hintKind)
        if (matched) {
          result[v.name] = matched
          continue
        }
      } else if (hintKind === 'pod' && isPodVarName(v.name)) {
        result[v.name] = [hintPod]
        continue
      }
    }

    // 4. 顶栏全局 namespace 单向预填（仅当全局选中了具体命名空间且 URL 未覆盖时生效）
    if (cleanGlobalNs && isNamespaceVarName(v.name) && v.type !== 'constant') {
      if (v.options.length === 0 || v.options.some((o) => o.value === cleanGlobalNs)) {
        result[v.name] = [cleanGlobalNs]
        continue
      }
    }

    // 5. 看板自身默认选中项 -> 首选项 -> 全选哨兵
    if (v.current && v.current.length > 0) {
      result[v.name] = v.multi ? [...v.current] : [v.current[0]]
    } else if (v.includeAll) {
      result[v.name] = [ALL_VAR_SENTINEL]
    } else if (v.options && v.options.length > 0) {
      result[v.name] = [v.options[0].value]
    } else {
      result[v.name] = []
    }
  }

  return result
}

/**
 * 当异步拉取到变量的最新 options 后，校准当前选中值：
 * - 若带深链提示且尚未消费，优先对齐节点 IP:Port / Pod 前缀
 * - 若当前选中值在新候选列表中仍有效则保留，否则回退到 All 或第一项
 */
export function reconcileVariableSelection(params: {
  variable: NormalizedVariable
  options: GrafanaVarOption[]
  currentSelected: string[]
  hintNode?: string
  hintIp?: string
  hintPod?: string
  hintKind?: string
  applyHints?: boolean
}): string[] {
  const {
    variable,
    options,
    currentSelected,
    hintNode = '',
    hintIp = '',
    hintPod = '',
    hintKind = '',
    applyHints = false,
  } = params

  if (options.length === 0) return currentSelected

  if (applyHints) {
    if ((hintNode || hintIp) && isNodeVarName(variable.name)) {
      const matchedNode = matchNodeOption(options, hintNode, hintIp)
      if (matchedNode) return [matchedNode]
    }
    if (hintPod && (isPodVarName(variable.name) || isWorkloadVarName(variable.name))) {
      const matchedPod = matchPodOrWorkloadOptions(variable, options, hintPod, hintKind)
      if (matchedPod) return matchedPod
    }
  }

  const allowed = new Set(options.map((o) => o.value))
  if (variable.includeAll) allowed.add(ALL_VAR_SENTINEL)

  const valid = currentSelected.filter((val) => allowed.has(val))
  if (valid.length > 0) {
    if (!variable.multi) return [valid[0]]
    if (valid.length > 1 && valid.includes(ALL_VAR_SENTINEL)) {
      return valid.filter((v) => v !== ALL_VAR_SENTINEL)
    }
    return valid
  }

  if (variable.includeAll && allowed.has(ALL_VAR_SENTINEL)) {
    return [ALL_VAR_SENTINEL]
  }
  return [options[0].value]
}

// ============================ 变量拓扑依赖排序与文本插值 ============================

/** 按 dependsOn 对变量进行拓扑排序（遇到环路时按原定义顺序安全回退） */
export function topologicalSortVariables(variables: NormalizedVariable[]): NormalizedVariable[] {
  const byName = new Map(variables.map((v) => [v.name, v]))
  const visited = new Set<string>()
  const visiting = new Set<string>()
  const ordered: NormalizedVariable[] = []

  const visit = (v: NormalizedVariable) => {
    if (visited.has(v.name) || visiting.has(v.name)) return
    visiting.add(v.name)
    for (const dep of v.dependsOn ?? []) {
      const upstream = byName.get(dep)
      if (upstream) visit(upstream)
    }
    visiting.delete(v.name)
    visited.add(v.name)
    ordered.push(v)
  }

  for (const v of variables) visit(v)
  return ordered
}

/** 获取某个变量变更后受影响的传递下游变量列表（保持拓扑顺序） */
export function getDownstreamVariables(
  variables: NormalizedVariable[],
  changedVarName: string,
): NormalizedVariable[] {
  const ordered = topologicalSortVariables(variables)
  const affected = new Set<string>([changedVarName])
  const downstream: NormalizedVariable[] = []

  for (const v of ordered) {
    if (v.name === changedVarName) continue
    if ((v.dependsOn ?? []).some((dep) => affected.has(dep))) {
      affected.add(v.name)
      downstream.push(v)
    }
  }
  return downstream
}

/** 将面板标题或 Markdown 文本中的 $var / ${var} 占位符替换为当前可读值 */
export function interpolateTextVariables(
  text: string,
  vars: Record<string, string[]>,
): string {
  if (!text || !text.includes('$')) return text
  const formatVals = (name: string): string | null => {
    const vals = vars[name]
    if (!vals || vals.length === 0) return null
    if (vals.length === 1 && vals[0] === ALL_VAR_SENTINEL) return 'All'
    return vals.join(', ')
  }
  return text
    .replace(/\$\{([A-Za-z0-9_]+)(?::[A-Za-z0-9_]+)?\}/g, (full, name: string) => formatVals(name) ?? full)
    .replace(/\$([A-Za-z0-9_]+)/g, (full, name: string) => formatVals(name) ?? full)
}

/** 为原站 (:30090) 外跳深链注入当前时间窗与 var-* 上下文 */
export function buildExternalUrlWithContext(
  baseUrl: string,
  params: {
    startSec: number
    endSec: number
    vars?: Record<string, string[]>
  },
): string {
  if (!baseUrl) return ''
  try {
    const u = new URL(baseUrl)
    u.searchParams.set('from', String(params.startSec * 1000))
    u.searchParams.set('to', String(params.endSec * 1000))
    for (const [k, vals] of Object.entries(params.vars ?? {})) {
      if (!vals || vals.length === 0) continue
      const key = `var-${k}`
      u.searchParams.delete(key)
      for (const v of vals) {
        u.searchParams.append(key, v === ALL_VAR_SENTINEL ? 'All' : v)
      }
    }
    return u.toString()
  } catch {
    return baseUrl
  }
}

// ============================ 视口懒加载请求并发上限池 ============================

export interface ConcurrencyPool {
  run<T>(task: () => Promise<T>, signal?: AbortSignal): Promise<T>
  activeCount(): number
  pendingCount(): number
}

export function createConcurrencyPool(limit = 6): ConcurrencyPool {
  const max = Math.max(1, limit)
  let active = 0
  interface QueueItem {
    start: () => void
    abortCleanup?: () => void
  }
  const queue: QueueItem[] = []

  const pump = () => {
    while (active < max && queue.length > 0) {
      const next = queue.shift()!
      next.abortCleanup?.()
      active++
      next.start()
    }
  }

  return {
    run<T>(task: () => Promise<T>, signal?: AbortSignal): Promise<T> {
      if (signal?.aborted) {
        return Promise.reject(new DOMException('Aborted', 'AbortError'))
      }
      return new Promise<T>((resolve, reject) => {
        const execute = () => {
          if (signal?.aborted) {
            active--
            pump()
            reject(new DOMException('Aborted', 'AbortError'))
            return
          }
          task()
            .then(resolve, reject)
            .finally(() => {
              active--
              pump()
            })
        }

        if (active < max) {
          active++
          execute()
          return
        }

        const item: QueueItem = { start: execute }
        if (signal) {
          const onAbort = () => {
            const idx = queue.indexOf(item)
            if (idx >= 0) {
              queue.splice(idx, 1)
              reject(new DOMException('Aborted', 'AbortError'))
            }
          }
          signal.addEventListener('abort', onAbort, { once: true })
          item.abortCleanup = () => signal.removeEventListener('abort', onAbort)
        }
        queue.push(item)
      })
    },
    activeCount: () => active,
    pendingCount: () => queue.length,
  }
}
