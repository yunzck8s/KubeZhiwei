import type { CorootHeatmapBucket, CorootTraceHeatmap, CorootTraceListItem } from '../../api/coroot.ts'

export interface HeatmapBrushSelection {
  tsFrom?: number
  tsTo?: number
  durFromMs?: number
  durToMs?: number
  errors?: boolean
}

export interface HeatmapMatrixRow {
  kind: 'errors' | 'latency'
  label: string
  minMs: number
  maxMs: number
  /** 速率序列（req/s） */
  counts: number[]
  /** 整数请求数序列 */
  rawCounts?: number[]
}

export interface HeatmapCellMetrics {
  rate: number
  rawCount: number
  errorRate: number
  errorRawCount: number
  p50Ms?: number
  p95Ms?: number
  rowLabel: string
  kind: 'errors' | 'latency'
  timeSliceText: string
  rawCountText: string
  rateText: string
  errorText: string
}

export interface HeatmapRampStop {
  r: number
  g: number
  b: number
}

// CVD-safe 多段色带（严格区分于背景与彼此：Normal = slate-blue -> cobalt -> indigo；Errors = amber -> coral -> crimson）
const NORMAL_RAMP_DARK: readonly [HeatmapRampStop, HeatmapRampStop, HeatmapRampStop] = [
  { r: 71, g: 93, b: 128 },   // #475d80 slate-blue
  { r: 59, g: 130, b: 246 },  // #3b82f6 cobalt
  { r: 129, g: 140, b: 248 }, // #818cf8 indigo
]

const NORMAL_RAMP_LIGHT: readonly [HeatmapRampStop, HeatmapRampStop, HeatmapRampStop] = [
  { r: 124, g: 147, b: 184 }, // #7c93b8 slate-blue
  { r: 37, g: 99, b: 235 },   // #2563eb cobalt
  { r: 67, g: 56, b: 202 },   // #4338ca indigo
]

const ERROR_RAMP_DARK: readonly [HeatmapRampStop, HeatmapRampStop, HeatmapRampStop] = [
  { r: 227, g: 158, b: 54 },  // #e39e36 amber
  { r: 249, g: 115, b: 22 },  // #f97316 coral
  { r: 239, g: 68, b: 68 },   // #ef4444 crimson
]

const ERROR_RAMP_LIGHT: readonly [HeatmapRampStop, HeatmapRampStop, HeatmapRampStop] = [
  { r: 217, g: 119, b: 6 },   // #d97706 amber
  { r: 234, g: 88, b: 12 },   // #ea580c coral
  { r: 185, g: 28, b: 28 },   // #b91c1c crimson
]

export function getHeatmapRampColors(kind: 'errors' | 'normal', theme: 'light' | 'dark'): [string, string, string] {
  const stops =
    kind === 'errors'
      ? theme === 'light'
        ? ERROR_RAMP_LIGHT
        : ERROR_RAMP_DARK
      : theme === 'light'
        ? NORMAL_RAMP_LIGHT
        : NORMAL_RAMP_DARK
  return [
    `rgb(${stops[0].r}, ${stops[0].g}, ${stops[0].b})`,
    `rgb(${stops[1].r}, ${stops[1].g}, ${stops[1].b})`,
    `rgb(${stops[2].r}, ${stops[2].g}, ${stops[2].b})`,
  ]
}

/**
 * 动态对数归一化热力值到 [0, 1]：
 * - val <= 0 返回 0
 * - 对极低流量（如 maxVal = 0.05 req/s）以 Math.max(maxVal, 1e-6) 为峰值基准，防止低速率下颜色坍缩成同一底色。
 */
export function normalizeHeatmapIntensity(val: number, maxVal: number): number {
  if (!Number.isFinite(val) || val <= 0) return 0
  const safeMax = Math.max(Number.isFinite(maxVal) ? maxVal : 0, 1e-6)
  const norm = Math.max(0, Math.min(1, val / safeMax))
  // 对数压缩（k=9），既保持低值可辨，又让峰值精确到达 1.0
  const logT = Math.log1p(norm * 9) / Math.log1p(9)
  return Math.min(1, Math.max(0.08, logT))
}

export function interpolateHeatmapColor(
  t: number,
  kind: 'errors' | 'normal',
  theme: 'light' | 'dark',
): string {
  const clamped = Math.max(0, Math.min(1, t))
  const stops =
    kind === 'errors'
      ? theme === 'light'
        ? ERROR_RAMP_LIGHT
        : ERROR_RAMP_DARK
      : theme === 'light'
        ? NORMAL_RAMP_LIGHT
        : NORMAL_RAMP_DARK

  const seg = clamped <= 0.5 ? clamped * 2 : (clamped - 0.5) * 2
  const a = clamped <= 0.5 ? stops[0] : stops[1]
  const b = clamped <= 0.5 ? stops[1] : stops[2]

  const r = Math.round(a.r + (b.r - a.r) * seg)
  const g = Math.round(a.g + (b.g - a.g) * seg)
  const bl = Math.round(a.b + (b.b - a.b) * seg)
  return `rgb(${r}, ${g}, ${bl})`
}

function readBucketRawCounts(bucket: CorootHeatmapBucket): number[] | undefined {
  if (Array.isArray(bucket.raw_counts)) return bucket.raw_counts
  if (Array.isArray(bucket.raw_count)) return bucket.raw_count
  return undefined
}

/** 从高延迟到低延迟排列桶，第 0 行固定为 Errors 行 */
export function buildOrderedHeatmapRows(heatmap?: CorootTraceHeatmap): HeatmapMatrixRow[] {
  if (!heatmap || (heatmap.timestampsMs?.length ?? 0) === 0) return []
  const latBuckets = (heatmap.buckets ?? [])
    .toSorted((a, b) => (b.minMs || 0) - (a.minMs || 0))
    .map((b) => ({
      kind: 'latency' as const,
      label: b.title || b.name,
      minMs: b.minMs,
      maxMs: b.maxMs,
      counts: b.counts ?? [],
      rawCounts: readBucketRawCounts(b),
    }))
  return [
    {
      kind: 'errors',
      label: 'Errors',
      minMs: 0,
      maxMs: 0,
      counts: heatmap.errors ?? [],
      rawCounts: Array.isArray(heatmap.error_raw_counts) ? heatmap.error_raw_counts : undefined,
    },
    ...latBuckets,
  ]
}

export function getEffectiveCellRate(
  row: Pick<HeatmapMatrixRow, 'counts' | 'rawCounts'>,
  cIdx: number,
  stepMs: number,
): number {
  const rate = row.counts[cIdx] ?? 0
  if (rate > 0) return rate
  const raw = row.rawCounts?.[cIdx]
  if (raw !== undefined && raw > 0) {
    const stepSec = Math.max(1, (stepMs || 15000) / 1000)
    return raw / stepSec
  }
  return 0
}

export function computeHeatmapMaxRates(
  orderedRows: readonly HeatmapMatrixRow[],
  cols: number,
  stepMs: number,
): { maxNormalRate: number; maxErrorRate: number } {
  let maxNormalRate = 0
  let maxErrorRate = 0
  for (const row of orderedRows) {
    for (let c = 0; c < cols; c++) {
      const val = getEffectiveCellRate(row, c, stepMs)
      if (row.kind === 'errors') {
        if (val > maxErrorRate) maxErrorRate = val
      } else if (val > maxNormalRate) {
        maxNormalRate = val
      }
    }
  }
  return { maxNormalRate, maxErrorRate }
}

export function formatHeatmapRate(rate: number): string {
  if (!Number.isFinite(rate) || rate <= 0) return '0 req/s'
  if (rate >= 100) return `${rate.toFixed(0)} req/s`
  if (rate >= 10) return `${rate.toFixed(1)} req/s`
  if (rate >= 0.05) return `${rate.toFixed(2)} req/s`
  return `${rate.toFixed(3)} req/s`
}

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

export function formatTimeSliceRange(tsMs: number, stepMs: number): string {
  const start = new Date(tsMs)
  const end = new Date(tsMs + Math.max(1000, stepMs || 15000))
  const sStr = `${pad2(start.getHours())}:${pad2(start.getMinutes())}:${pad2(start.getSeconds())}`
  const eStr = `${pad2(end.getHours())}:${pad2(end.getMinutes())}:${pad2(end.getSeconds())}`
  return `${sStr} – ${eStr}`
}

function resolveIntCount(rate: number, explicitRaw: number | undefined, stepMs: number): number {
  if (explicitRaw !== undefined && Number.isFinite(explicitRaw)) {
    return Math.max(0, Math.round(explicitRaw))
  }
  if (!Number.isFinite(rate) || rate <= 0) return 0
  const stepSec = Math.max(1, (stepMs || 15000) / 1000)
  return Math.max(1, Math.round(rate * stepSec))
}

export function getHeatmapCellMetrics(
  heatmap: CorootTraceHeatmap,
  orderedRows: readonly HeatmapMatrixRow[],
  rIdx: number,
  cIdx: number,
): HeatmapCellMetrics | null {
  const row = orderedRows[rIdx]
  const ts = heatmap.timestampsMs?.[cIdx]
  if (!row || ts === undefined) return null

  const stepMs = Math.max(1000, heatmap.stepMs || 15000)
  const rate = getEffectiveCellRate(row, cIdx, stepMs)
  const rawCount = resolveIntCount(row.counts[cIdx] ?? 0, row.rawCounts?.[cIdx], stepMs)

  const errRow = orderedRows[0]?.kind === 'errors' ? orderedRows[0] : undefined
  const errorRate = errRow ? getEffectiveCellRate(errRow, cIdx, stepMs) : 0
  const errorRawCount = errRow
    ? resolveIntCount(errRow.counts[cIdx] ?? 0, errRow.rawCounts?.[cIdx], stepMs)
    : 0

  const p50 = heatmap.p50_ms?.[cIdx]
  const p95 = heatmap.p95_ms?.[cIdx]

  return {
    rate,
    rawCount,
    errorRate,
    errorRawCount,
    p50Ms: typeof p50 === 'number' && Number.isFinite(p50) && p50 > 0 ? p50 : undefined,
    p95Ms: typeof p95 === 'number' && Number.isFinite(p95) && p95 > 0 ? p95 : undefined,
    rowLabel: row.label,
    kind: row.kind,
    timeSliceText: formatTimeSliceRange(ts, stepMs),
    rawCountText: `${rawCount} 次`,
    rateText: formatHeatmapRate(rate),
    errorText: `${errorRawCount} 次`,
  }
}

/** 仅 >=10s（或 maxMs <= 0 / > 10000）的顶桶视为无上界；5–10s (maxMs === 10000) 为有界！ */
export function isUnboundedLatencyBucket(bucket: { minMs: number; maxMs: number }): boolean {
  return bucket.maxMs <= 0 || bucket.minMs >= 10000 || bucket.maxMs > 10000
}

/** 根据矩阵行列区间生成筛选条件（支持单格点击与框选） */
export function resolveHeatmapSelectionRange(
  orderedRows: readonly HeatmapMatrixRow[],
  timestampsMs: readonly number[],
  stepMs: number,
  r0: number,
  r1: number,
  c0: number,
  c1: number,
): HeatmapBrushSelection {
  if (orderedRows.length === 0 || timestampsMs.length === 0) return {}
  const safeStep = Math.max(1000, stepMs || 15000)
  const minC = Math.max(0, Math.min(c0, c1, timestampsMs.length - 1))
  const maxC = Math.max(minC, Math.min(Math.max(c0, c1), timestampsMs.length - 1))
  const minR = Math.max(0, Math.min(r0, r1, orderedRows.length - 1))
  const maxR = Math.max(minR, Math.min(Math.max(r0, r1), orderedRows.length - 1))

  const tsFrom = timestampsMs[minC]
  const tsTo = timestampsMs[maxC] + safeStep

  const includesErrors = minR === 0
  const latencyRows = orderedRows.slice(Math.max(1, minR), maxR + 1)

  if (includesErrors && latencyRows.length === 0) {
    return {
      tsFrom,
      tsTo,
      errors: true,
    }
  }

  let durMin = Infinity
  let durMax = 0
  let unboundedMax = false
  for (const lr of latencyRows) {
    if (lr.minMs < durMin) durMin = lr.minMs
    if (isUnboundedLatencyBucket(lr)) {
      unboundedMax = true
    } else if (lr.maxMs > durMax) {
      durMax = lr.maxMs
    }
  }

  return {
    tsFrom,
    tsTo,
    durFromMs: Number.isFinite(durMin) && durMin > 0 ? durMin : undefined,
    durToMs: !unboundedMax && durMax > 0 ? durMax : undefined,
    errors: includesErrors || undefined,
  }
}

/**
 * 使用半开区间交集 [b.minMs, bMax) vs [lo, hi) 计算高亮行范围，
 * 避免边界相等（如 100ms 与 250ms）导致单桶选中误高亮相邻 3 行。
 */
export function resolveHighlightedRowRange(
  orderedRows: readonly HeatmapMatrixRow[],
  selection: HeatmapBrushSelection,
): { rStart: number; rEnd: number } {
  const rows = orderedRows.length
  if (rows === 0) return { rStart: 0, rEnd: 0 }

  if (selection.errors && selection.durFromMs === undefined && selection.durToMs === undefined) {
    return { rStart: 0, rEnd: 0 }
  }

  if (selection.durFromMs !== undefined || selection.durToMs !== undefined) {
    const lo = selection.durFromMs ?? 0
    const hi = selection.durToMs ?? Infinity
    let matchedMin = rows - 1
    let matchedMax = 1
    for (let r = 1; r < rows; r++) {
      const b = orderedRows[r]
      const bMax = isUnboundedLatencyBucket(b) ? Infinity : b.maxMs
      if (b.minMs < hi && lo < bMax) {
        matchedMin = Math.min(matchedMin, r)
        matchedMax = Math.max(matchedMax, r)
      }
    }
    if (matchedMin <= matchedMax) {
      return {
        rStart: selection.errors ? 0 : matchedMin,
        rEnd: matchedMax,
      }
    }
  }

  return { rStart: 0, rEnd: rows - 1 }
}

export function isSameHeatmapSelection(
  a: HeatmapBrushSelection,
  b: HeatmapBrushSelection,
): boolean {
  return (
    a.tsFrom === b.tsFrom &&
    a.tsTo === b.tsTo &&
    a.durFromMs === b.durFromMs &&
    a.durToMs === b.durToMs &&
    Boolean(a.errors) === Boolean(b.errors)
  )
}

/** 从列分桶分布中线性插值估算分位延迟（当后端未显式提供 p50_ms / p95_ms 时回退使用） */
export function estimateColumnQuantileMs(
  orderedRows: readonly HeatmapMatrixRow[],
  cIdx: number,
  q: number,
  stepMs: number,
): number | null {
  // orderedRows[1..] 是从高到低排列的；分位累加需从低延迟到高延迟遍历
  let total = 0
  for (let r = orderedRows.length - 1; r >= 1; r--) {
    total += getEffectiveCellRate(orderedRows[r], cIdx, stepMs)
  }
  if (total <= 0) return null
  const target = total * q
  let cum = 0
  for (let r = orderedRows.length - 1; r >= 1; r--) {
    const row = orderedRows[r]
    const c = getEffectiveCellRate(row, cIdx, stepMs)
    if (c <= 0) continue
    const prev = cum
    cum += c
    if (cum >= target) {
      const lo = row.minMs
      const hi = isUnboundedLatencyBucket(row) ? Math.max(lo * 2, 20000) : row.maxMs
      const frac = (target - prev) / c
      return lo + frac * (hi - lo)
    }
  }
  return null
}

/** 将延迟毫秒值映射到热力图矩阵 Y 坐标（落在第 1..rows-1 延迟桶区间内） */
export function mapLatencyMsToY(
  ms: number,
  orderedRows: readonly HeatmapMatrixRow[],
  padTop: number,
  cellH: number,
): number | null {
  if (!Number.isFinite(ms) || ms < 0 || orderedRows.length <= 1) return null
  for (let r = orderedRows.length - 1; r >= 1; r--) {
    const row = orderedRows[r]
    const effectiveMax = isUnboundedLatencyBucket(row)
      ? Math.max(row.minMs * 2, 20000)
      : row.maxMs
    if (ms <= effectiveMax || r === 1) {
      const span = Math.max(1e-6, effectiveMax - row.minMs)
      const frac = Math.max(0, Math.min(1, (ms - row.minMs) / span))
      const yBottom = padTop + (r + 1) * cellH
      return yBottom - frac * cellH
    }
  }
  return null
}

export function resolveTraceSpanCount(
  row: Pick<CorootTraceListItem, 'spanCount' | 'span_count'>,
): number {
  const count = row.spanCount ?? row.span_count ?? 1
  return Number.isFinite(count) && count >= 1 ? Math.round(count) : 1
}
