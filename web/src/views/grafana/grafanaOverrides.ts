import type { EChartsOption } from 'echarts'
import type {
  GrafanaSeries,
  GrafanaTableData,
  GrafanaThresholdStep,
  GrafanaValueMapping,
  NormalizedPanel,
} from '../../api/grafana.ts'
import {
  formatGrafanaValue,
  normalizeGrafanaColor,
  reduceSeriesValue,
  resolveThresholdColor,
} from './grafanaModel.ts'

export interface GrafanaFieldOverride {
  matcherId: 'byName' | 'byRegexp' | 'byFrameRefID' | string
  matcherOptions: string
  unit?: string
  decimals?: number | null
  min?: number | null
  max?: number | null
  color?: string
  displayName?: string
  axisPlacement?: string
  transform?: string
  fillOpacity?: number | null
  drawStyle?: string
  lineInterpolation?: string
  thresholds?: GrafanaThresholdStep[]
  mappings?: GrafanaValueMapping[]
}

export interface GrafanaTransformation {
  id: 'organize' | 'merge' | 'filterFieldsByName' | string
  excludeByName?: Record<string, boolean>
  indexByName?: Record<string, number>
  renameByName?: Record<string, string>
  includeNames?: string[]
  excludeNames?: string[]
  includePattern?: string
  excludePattern?: string
}

export type NormalizedPanelExtended = NormalizedPanel & {
  lineInterpolation?: string
  axisPlacement?: string
  colorMode?: string
  overrides?: GrafanaFieldOverride[]
  transformations?: GrafanaTransformation[]
}

export type GrafanaTableDataExtended = GrafanaTableData & {
  columnRefIds?: string[]
}

export interface ResolvedFieldStyle {
  unit?: string
  decimals?: number | null
  min?: number | null
  max?: number | null
  color?: string
  displayName?: string
  axisPlacement?: string
  transform?: string
  fillOpacity?: number | null
  drawStyle?: string
  lineInterpolation?: string
  thresholds?: GrafanaThresholdStep[]
  mappings?: GrafanaValueMapping[]
}

function compileOverrideRegex(raw: string): RegExp | null {
  const s = raw.trim()
  if (!s) return null
  if (s.startsWith('/') && s.length >= 2) {
    const last = s.lastIndexOf('/')
    if (last > 0) {
      const pattern = s.slice(1, last)
      const flags = s.slice(last + 1).replace(/[^ims]/g, '')
      try {
        return new RegExp(pattern, flags)
      } catch {
        return null
      }
    }
  }
  try {
    return new RegExp(s)
  } catch {
    return null
  }
}

export function matchesGrafanaOverride(
  ov: GrafanaFieldOverride,
  targetName: string,
  refId?: string,
): boolean {
  const opt = (ov.matcherOptions ?? '').trim()
  if (!opt) return false
  switch (ov.matcherId) {
    case 'byName':
      return targetName === opt || (Boolean(refId) && `Value #${refId}` === opt)
    case 'byFrameRefID':
      return Boolean(refId) && refId === opt
    case 'byRegexp': {
      const re = compileOverrideRegex(opt)
      return re ? re.test(targetName) : false
    }
    default:
      return false
  }
}

export function resolveFieldOverrides(
  panel: NormalizedPanelExtended,
  targetName: string,
  refId?: string,
): ResolvedFieldStyle {
  const out: ResolvedFieldStyle = {}
  const list = panel.overrides ?? []
  for (const ov of list) {
    if (!matchesGrafanaOverride(ov, targetName, refId)) continue
    if (ov.unit) out.unit = ov.unit
    if (ov.decimals !== undefined && ov.decimals !== null) out.decimals = ov.decimals
    if (ov.min !== undefined && ov.min !== null) out.min = ov.min
    if (ov.max !== undefined && ov.max !== null) out.max = ov.max
    if (ov.color) {
      const c = normalizeGrafanaColor(ov.color)
      if (c) out.color = c
    }
    if (ov.displayName) out.displayName = ov.displayName
    if (ov.axisPlacement) out.axisPlacement = ov.axisPlacement
    if (ov.transform) out.transform = ov.transform
    if (ov.fillOpacity !== undefined && ov.fillOpacity !== null) out.fillOpacity = ov.fillOpacity
    if (ov.drawStyle) out.drawStyle = ov.drawStyle
    if (ov.lineInterpolation) out.lineInterpolation = ov.lineInterpolation
    if (ov.thresholds && ov.thresholds.length > 0) out.thresholds = ov.thresholds
    if (ov.mappings && ov.mappings.length > 0) out.mappings = ov.mappings
  }
  return out
}

export function resolveSeriesOverrideStyle(
  panel: NormalizedPanelExtended,
  series: GrafanaSeries,
): ResolvedFieldStyle {
  const name = series.name || series.refId || ''
  return resolveFieldOverrides(panel, name, series.refId)
}

// ==================== 24 列真实坐标布局与防重叠压缩 ====================

export interface PanelGridPlacement {
  x: number
  relY: number
  w: number
  h: number
  mdSpan: number
  cardHeight: number
}

function boxesOverlap(
  a: { x: number; relY: number; w: number; h: number },
  b: { x: number; relY: number; w: number; h: number },
): boolean {
  return a.x < b.x + b.w && a.x + a.w > b.x && a.relY < b.relY + b.h && a.relY + a.h > b.relY
}

export function computeSectionGridLayout(
  panels: NormalizedPanel[],
): Map<number, PanelGridPlacement> {
  const result = new Map<number, PanelGridPlacement>()
  if (panels.length === 0) return result

  const rawItems = panels.map((p) => {
    const w = Math.min(24, Math.max(1, Math.round(p.gridPos?.w || 12)))
    const h = Math.min(48, Math.max(3, Math.round(p.gridPos?.h || 8)))
    const x = Math.min(24 - w, Math.max(0, Math.round(p.gridPos?.x ?? 0)))
    const y = Math.max(0, Math.round(p.gridPos?.y ?? 0))
    return { panel: p, x, y, w, h }
  })

  const minY = Math.min(...rawItems.map((it) => it.y))
  const shifted = rawItems.map((it) => ({ ...it, relY: it.y - minY }))

  // 压缩完全空白的垂直行区间（保留错落并排面板的相对行高）
  const boundaries = new Set<number>([0])
  for (const it of shifted) {
    boundaries.add(it.relY)
    boundaries.add(it.relY + it.h)
  }
  const sortedBounds = Array.from(boundaries).sort((a, b) => a - b)
  const compressedAt = new Map<number, number>([[0, 0]])
  let accY = 0
  for (let i = 0; i + 1 < sortedBounds.length; i++) {
    const yStart = sortedBounds[i]
    const yEnd = sortedBounds[i + 1]
    const occupied = shifted.some((it) => it.relY < yEnd && it.relY + it.h > yStart)
    if (occupied) {
      accY += yEnd - yStart
    }
    compressedAt.set(yEnd, accY)
  }

  const ordered = shifted
    .map((it, idx) => ({
      idx,
      panel: it.panel,
      x: it.x,
      relY: compressedAt.get(it.relY) ?? it.relY,
      w: it.w,
      h: Math.max(3, (compressedAt.get(it.relY + it.h) ?? it.relY + it.h) - (compressedAt.get(it.relY) ?? it.relY)),
    }))
    .sort((a, b) => (a.relY !== b.relY ? a.relY - b.relY : a.x - b.x || a.idx - b.idx))

  const placed: { x: number; relY: number; w: number; h: number }[] = []
  for (const item of ordered) {
    let curY = item.relY
    // 若原始 JSON 存在重复或交叉坐标，向下顺延避免卡片重叠
    let safety = 0
    while (safety < 64) {
      const candidate = { x: item.x, relY: curY, w: item.w, h: item.h }
      const hit = placed.find((p) => boxesOverlap(candidate, p))
      if (!hit) break
      curY = hit.relY + hit.h
      safety++
    }
    const finalBox = { x: item.x, relY: curY, w: item.w, h: item.h }
    placed.push(finalBox)

    const mdSpan = item.w <= 8 ? 12 : 24
    const minCardPx = item.panel.type === 'text' ? 96 : item.panel.type === 'stat' ? 100 : 128
    const trackPx = item.h * 28 + (item.h - 1) * 8
    const cardHeight = Math.max(minCardPx, trackPx)

    result.set(item.panel.id, {
      ...finalBox,
      mdSpan,
      cardHeight,
    })
  }
  return result
}

// ==================== 字体、Gauge、Pie 动态测量与渐变/阈值工具 ====================

export function computeStatHeroFontSize(params: {
  text: string
  tileWidth: number
  tileHeight: number
  compact: boolean
  hasLabel: boolean
  hasSparkline: boolean
}): number {
  const { text, tileWidth, tileHeight, compact, hasLabel, hasSparkline } = params
  const len = Math.max(1, text.length)
  const availW = Math.max(56, tileWidth - (compact ? 14 : 18))
  const availH = Math.max(28, tileHeight - (hasLabel ? 18 : 0) - (hasSparkline ? 36 : 0))
  const byWidth = Math.floor(availW / Math.max(1.8, len * 0.62))
  const byHeight = Math.floor(availH * (compact ? 0.44 : 0.48))
  const maxCap = compact ? 22 : 28
  return Math.max(12, Math.min(maxCap, byWidth, byHeight))
}

export function computeGaugeLayout(params: {
  text: string
  tileWidth: number
  tileHeight: number
  hasLabel: boolean
}): {
  fontSize: number
  lineWidth: number
  radius: string
  centerY: string
} {
  const { text, tileWidth, tileHeight, hasLabel } = params
  const minDim = Math.max(56, Math.min(tileWidth, tileHeight))
  const lineWidth = Math.max(5, Math.min(11, Math.round(minDim * 0.085)))
  const innerDiam = Math.max(36, minDim * 0.64 - lineWidth * 2)
  const len = Math.max(1, text.length)
  const byDiam = Math.floor(innerDiam / Math.max(1.8, len * 0.60))
  const byScale = Math.floor(minDim * 0.165)
  const fontSize = Math.max(11, Math.min(22, byDiam, byScale))
  return {
    fontSize,
    lineWidth,
    radius: hasLabel ? '84%' : '90%',
    centerY: hasLabel ? '54%' : '58%',
  }
}

export function colorWithAlpha(rawColor: string, alpha: number): string {
  const a = Math.max(0, Math.min(1, alpha))
  const c = rawColor.trim()
  if (/^#[0-9a-f]{6}$/i.test(c)) {
    const r = Number.parseInt(c.slice(1, 3), 16)
    const g = Number.parseInt(c.slice(3, 5), 16)
    const b = Number.parseInt(c.slice(5, 7), 16)
    return `rgba(${r}, ${g}, ${b}, ${a})`
  }
  if (/^#[0-9a-f]{3}$/i.test(c)) {
    const r = Number.parseInt(c[1] + c[1], 16)
    const g = Number.parseInt(c[2] + c[2], 16)
    const b = Number.parseInt(c[3] + c[3], 16)
    return `rgba(${r}, ${g}, ${b}, ${a})`
  }
  const rgbMatch = /^rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)/i.exec(c)
  if (rgbMatch) {
    return `rgba(${rgbMatch[1]}, ${rgbMatch[2]}, ${rgbMatch[3]}, ${a})`
  }
  return c
}

export function buildAreaGradient(color: string, opacity: number) {
  const topAlpha = Math.max(0.06, Math.min(0.45, opacity))
  return {
    type: 'linear' as const,
    x: 0,
    y: 0,
    x2: 0,
    y2: 1,
    colorStops: [
      { offset: 0, color: colorWithAlpha(color, topAlpha) },
      { offset: 1, color: colorWithAlpha(color, 0.02) },
    ],
  }
}

export function buildGaugeThresholdStops(
  minBound: number,
  maxBound: number,
  thresholds: GrafanaThresholdStep[] | undefined,
  fallbackTrackColor: string,
): [number, string][] {
  if (!thresholds || thresholds.length === 0 || maxBound <= minBound) {
    return [[1, fallbackTrackColor]]
  }
  let baseColor = ''
  const numeric: { value: number; color: string }[] = []
  for (const step of thresholds) {
    const norm = normalizeGrafanaColor(step.color)
    if (!norm || norm.startsWith('var(')) continue
    if (step.value === null || step.value === undefined) {
      baseColor = norm
    } else if (Number.isFinite(step.value)) {
      numeric.push({ value: step.value, color: norm })
    }
  }
  numeric.sort((a, b) => a.value - b.value)
  if (numeric.length === 0) {
    return [[1, baseColor ? colorWithAlpha(baseColor, 0.24) : fallbackTrackColor]]
  }
  const span = maxBound - minBound
  const stops: [number, string][] = []
  let prevColor = baseColor ? colorWithAlpha(baseColor, 0.26) : fallbackTrackColor

  for (const st of numeric) {
    const ratio = Math.max(0, Math.min(1, (st.value - minBound) / span))
    if (ratio > 0 && (stops.length === 0 || ratio > stops[stops.length - 1][0])) {
      stops.push([Number(ratio.toFixed(4)), prevColor])
    }
    prevColor = colorWithAlpha(st.color, 0.30)
  }
  if (stops.length === 0 || stops[stops.length - 1][0] < 1) {
    stops.push([1, prevColor])
  }
  return stops
}

export function buildPieLayout(width: number, height: number): {
  legendOrient: 'vertical' | 'horizontal'
  legendMaxWidth: number
  legendTruncateChars: number
  center: [string, string]
  radius: [string, string]
} {
  const w = Math.max(120, width)
  const h = Math.max(80, height)
  const isNarrow = w < 340 || w < h * 1.15
  if (isNarrow) {
    const maxW = Math.max(90, w - 24)
    return {
      legendOrient: 'horizontal',
      legendMaxWidth: maxW,
      legendTruncateChars: Math.max(10, Math.floor(maxW / 14)),
      center: ['50%', '42%'],
      radius: ['38%', '64%'],
    }
  }
  // 严格限制图例最大宽度 <= 容器宽度 42%（取 40% 保守值防止与环形图重叠）
  const maxW = Math.max(84, Math.floor(w * 0.4))
  return {
    legendOrient: 'vertical',
    legendMaxWidth: maxW,
    legendTruncateChars: Math.max(8, Math.floor((maxW - 26) / 6.8)),
    center: ['28%', '50%'],
    radius: ['44%', '72%'],
  }
}

export function truncateLegendLabel(name: string, maxChars: number): string {
  if (maxChars <= 3 || name.length <= maxChars) return name
  return `${name.slice(0, maxChars - 1)}…`
}

// ==================== 图例统计列归一与点击隔离状态机 ====================

export interface LegendCalcColumn {
  key: string
  label: string
  reducer: string
}

const CALC_LABEL_MAP: Record<string, LegendCalcColumn> = {
  min: { key: 'min', label: 'Min', reducer: 'min' },
  max: { key: 'max', label: 'Max', reducer: 'max' },
  mean: { key: 'mean', label: 'Avg', reducer: 'mean' },
  avg: { key: 'mean', label: 'Avg', reducer: 'mean' },
  lastnotnull: { key: 'lastNotNull', label: 'Last', reducer: 'lastNotNull' },
  last: { key: 'last', label: 'Last', reducer: 'last' },
  current: { key: 'lastNotNull', label: 'Last', reducer: 'lastNotNull' },
  sum: { key: 'sum', label: 'Total', reducer: 'sum' },
  total: { key: 'sum', label: 'Total', reducer: 'sum' },
  count: { key: 'count', label: 'Count', reducer: 'count' },
}

export function resolveLegendCalcs(rawCalcs?: string[] | null): LegendCalcColumn[] {
  const seen = new Set<string>()
  const cols: LegendCalcColumn[] = []
  for (const c of rawCalcs ?? []) {
    const mapped = CALC_LABEL_MAP[c.trim().toLowerCase()]
    if (mapped && !seen.has(mapped.key)) {
      seen.add(mapped.key)
      cols.push(mapped)
    }
  }
  if (cols.length > 0) return cols
  return [
    CALC_LABEL_MAP.min,
    CALC_LABEL_MAP.max,
    CALC_LABEL_MAP.lastnotnull,
  ]
}

export function toggleLegendSeriesIsolation(
  currentHidden: ReadonlySet<string>,
  clickedKey: string,
  allKeys: readonly string[],
  multiToggle: boolean,
): Set<string> {
  if (allKeys.length <= 1) return new Set()
  if (multiToggle) {
    const next = new Set(currentHidden)
    if (next.has(clickedKey)) {
      next.delete(clickedKey)
    } else {
      next.add(clickedKey)
    }
    if (next.size >= allKeys.length) {
      return new Set()
    }
    return next
  }
  const visibleKeys = allKeys.filter((k) => !currentHidden.has(k))
  if (visibleKeys.length === 1 && visibleKeys[0] === clickedKey) {
    return new Set()
  }
  return new Set(allKeys.filter((k) => k !== clickedKey))
}

// ==================== 纯函数 ECharts Option 构建器 ====================

function escapeTooltipHtml(raw: string): string {
  return raw
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
}

function formatTsAxisLabel(ms: number, spanSec: number): string {
  const d = new Date(ms)
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  if (spanSec <= 1800) {
    const ss = String(d.getSeconds()).padStart(2, '0')
    return `${hh}:${mm}:${ss}`
  }
  if (spanSec <= 86400) {
    return `${hh}:${mm}`
  }
  const mo = String(d.getMonth() + 1).padStart(2, '0')
  const day = String(d.getDate()).padStart(2, '0')
  return `${mo}-${day} ${hh}:${mm}`
}

function normalizeThresholdLineColor(raw?: string): string {
  const lower = (raw ?? '').toLowerCase()
  if (lower.includes('red')) return '#f87171'
  if (lower.includes('yellow') || lower.includes('orange')) return '#e39e36'
  if (lower.includes('green')) return '#3fb950'
  if (lower.startsWith('#')) return raw!
  return '#f87171'
}

export interface TimeseriesEntryInput {
  label: string
  color: string
  unit: string
  decimals?: number | null
  series: GrafanaSeries
  ov: ResolvedFieldStyle
}

export function buildTimeseriesChartOption(params: {
  panel: NormalizedPanelExtended
  visibleEntries: TimeseriesEntryInput[]
  startSec: number
  endSec: number
  chartHeight: number
  palette: readonly string[]
}): EChartsOption {
  const { panel, visibleEntries, startSec, endSec, chartHeight, palette } = params
  if (visibleEntries.length === 0) return {}

  const spanSec = Math.max(60, endSec - startSec)
  const stackMode = panel.stackMode || 'none'
  const isStacked = stackMode === 'normal' || stackMode === 'percent'

  let alignedDataByIdx: [number, number | null][][]
  if (isStacked && visibleEntries.length > 1) {
    const tsSet = new Set<number>()
    for (const { series } of visibleEntries) {
      for (const [ts] of series.points ?? []) tsSet.add(ts)
    }
    const sortedTs = Array.from(tsSet).toSorted((a, b) => a - b)
    const maps = visibleEntries.map(({ series }) => new Map((series.points ?? []).map(([t, v]) => [t, v])))
    if (stackMode === 'percent') {
      const sums = sortedTs.map((t) =>
        maps.reduce((acc, m) => {
          const v = m.get(t)
          return v != null && Number.isFinite(v) && v > 0 ? acc + v : acc
        }, 0),
      )
      alignedDataByIdx = maps.map((m, vIdx) => {
        const sign = visibleEntries[vIdx].ov.transform === 'negative-Y' ? -1 : 1
        return sortedTs.map((t, idx) => {
          const v = m.get(t)
          const total = sums[idx]
          if (v == null || !Number.isFinite(v)) return [t * 1000, 0]
          return [t * 1000, (total > 0 ? (Math.max(0, v) / total) * 100 : 0) * sign]
        })
      })
    } else {
      alignedDataByIdx = maps.map((m, vIdx) => {
        const sign = visibleEntries[vIdx].ov.transform === 'negative-Y' ? -1 : 1
        return sortedTs.map((t) => {
          const v = m.get(t)
          return [t * 1000, v != null && Number.isFinite(v) ? v * sign : 0]
        })
      })
    }
  } else {
    alignedDataByIdx = visibleEntries.map(({ series, ov }) => {
      const sign = ov.transform === 'negative-Y' ? -1 : 1
      return (series.points ?? []).map(([t, v]) => [
        t * 1000,
        v != null && Number.isFinite(v) ? v * sign : null,
      ])
    })
  }

  const effectiveUnit = stackMode === 'percent' ? 'percent' : panel.unit
  const defaultPlacement = panel.axisPlacement || 'auto'
  const hasLeft = visibleEntries.some(({ ov }) => (ov.axisPlacement || defaultPlacement) !== 'right')
  const rightEntries = visibleEntries.filter(({ ov }) => (ov.axisPlacement || defaultPlacement) === 'right')
  const hasRight = rightEntries.length > 0
  const dualYAxis = hasLeft && hasRight
  const rightUnit = stackMode === 'percent' ? 'percent' : rightEntries[0]?.unit || effectiveUnit
  const rightDecimals = rightEntries[0]?.decimals ?? panel.decimals

  const buildYAxis = (position: 'left' | 'right', unitStr: string, dec?: number | null, hidden?: boolean) => ({
    type: 'value' as const,
    position,
    show: !hidden,
    min: stackMode === 'percent' ? 0 : panel.min ?? undefined,
    max: stackMode === 'percent' ? 100 : panel.max ?? undefined,
    splitNumber: chartHeight < 120 ? 2 : 4,
    splitLine: position === 'right' && dualYAxis ? { show: false } : undefined,
    axisLabel: {
      fontSize: 11,
      hideOverlap: true,
      formatter: (val: number) => formatGrafanaValue(val, unitStr, dec),
    },
  })

  const yAxisOption = dualYAxis
    ? [
        buildYAxis('left', effectiveUnit, panel.decimals, defaultPlacement === 'hidden'),
        buildYAxis('right', rightUnit, rightDecimals, false),
      ]
    : buildYAxis(
        hasRight && !hasLeft ? 'right' : 'left',
        hasRight && !hasLeft ? rightUnit : effectiveUnit,
        hasRight && !hasLeft ? rightDecimals : panel.decimals,
        defaultPlacement === 'hidden',
      )

  const markLines = (panel.thresholds ?? [])
    .filter((step) => step.value !== null && step.value !== undefined && Number.isFinite(step.value) && step.value !== 0)
    .slice(0, 3)
    .map((step) => ({
      yAxis: step.value as number,
      lineStyle: {
        color: normalizeThresholdLineColor(step.color),
        type: 'dashed' as const,
        width: 1,
      },
      label: { show: false },
    }))

  const unitBySeriesName = new Map(
    visibleEntries.map((entry) => [
      entry.label,
      { unit: stackMode === 'percent' ? 'percent' : entry.unit, decimals: entry.decimals },
    ]),
  )

  return {
    animation: false,
    grid: { left: 8, right: 12, top: 10, bottom: 4, containLabel: true },
    tooltip: {
      trigger: 'axis',
      confine: true,
      axisPointer: { type: 'cross', label: { show: false } },
      formatter: (p: unknown) => {
        const items = Array.isArray(p) ? p : [p]
        if (items.length === 0) return ''
        const first = items[0] as { value?: [number, number | null] }
        const tsMs = Array.isArray(first?.value) ? first.value[0] : 0
        const timeStr = tsMs ? new Date(tsMs).toLocaleString('zh-CN', { hour12: false }) : ''

        const validRows = (items as {
          seriesName?: string
          color?: string
          value?: [number, number | null]
        }[])
          .map((it) => ({
            name: it.seriesName ?? '',
            color: typeof it.color === 'string' ? it.color : palette[0],
            val: Array.isArray(it.value) ? it.value[1] : null,
          }))
          .filter((r) => r.val !== null && r.val !== undefined && Number.isFinite(r.val))
          .toSorted((a, b) => (b.val ?? 0) - (a.val ?? 0))

        const shown = validRows.slice(0, 12)
        const restCount = validRows.length - shown.length
        const lines = shown.map((r) => {
          const fmtMeta = unitBySeriesName.get(r.name)
          return (
            `<div style="display:flex;align-items:center;justify-content:space-between;gap:14px;font-size:12px;line-height:1.6;">` +
            `<span style="display:inline-flex;align-items:center;gap:6px;max-width:240px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">` +
            `<span style="width:7px;height:7px;border-radius:50%;background:${escapeTooltipHtml(r.color)};flex-shrink:0;"></span>` +
            `${escapeTooltipHtml(r.name)}</span>` +
            `<span style="font-variant-numeric:tabular-nums;font-weight:600;">${escapeTooltipHtml(formatGrafanaValue(r.val, fmtMeta?.unit ?? effectiveUnit, fmtMeta?.decimals ?? panel.decimals))}</span>` +
            `</div>`
          )
        })
        if (restCount > 0) {
          lines.push(`<div style="font-size:11px;opacity:0.68;margin-top:2px;">… 其余 ${restCount} 条序列</div>`)
        }
        return `<div style="font-size:11px;opacity:0.75;margin-bottom:4px;font-variant-numeric:tabular-nums;">${escapeTooltipHtml(timeStr)}</div>${lines.join('')}`
      },
    },
    xAxis: {
      type: 'time',
      min: startSec * 1000,
      max: endSec * 1000,
      axisLabel: {
        fontSize: 11,
        hideOverlap: true,
        alignMinLabel: 'left',
        alignMaxLabel: 'right',
        formatter: (val: number) => formatTsAxisLabel(val, spanSec),
      },
    },
    yAxis: yAxisOption,
    series: visibleEntries.map((entry, vIdx) => {
      const { ov } = entry
      const data = alignedDataByIdx[vIdx]
      const drawStyle = ov.drawStyle || panel.drawStyle || 'line'
      const rawOpacity =
        ov.fillOpacity !== undefined && ov.fillOpacity !== null
          ? ov.fillOpacity
          : Number.isFinite(panel.fillOpacity)
            ? panel.fillOpacity
            : 0
      const areaOpacity =
        drawStyle === 'line' && rawOpacity > 0
          ? Math.min(0.42, Math.max(0.06, rawOpacity / 100))
          : isStacked && drawStyle === 'line'
            ? 0.18
            : 0
      const yAxisIndex = dualYAxis && (ov.axisPlacement || defaultPlacement) === 'right' ? 1 : 0
      const interp = ov.lineInterpolation || panel.lineInterpolation || 'linear'

      if (drawStyle === 'bars') {
        return {
          name: entry.label,
          type: 'bar' as const,
          yAxisIndex,
          stack: isStacked ? 'total' : undefined,
          itemStyle: { color: entry.color },
          barMaxWidth: 16,
          data,
        }
      }
      if (drawStyle === 'points') {
        return {
          name: entry.label,
          type: 'scatter' as const,
          yAxisIndex,
          symbolSize: 5,
          itemStyle: { color: entry.color },
          data,
        }
      }
      return {
        name: entry.label,
        type: 'line' as const,
        yAxisIndex,
        showSymbol: false,
        smooth: interp === 'smooth' ? 0.35 : false,
        step: interp === 'stepAfter' ? ('end' as const) : interp === 'stepBefore' ? ('start' as const) : false,
        ...(!isStacked && data.length > 250 ? { sampling: 'lttb' as const } : {}),
        stack: isStacked ? 'total' : undefined,
        lineStyle: { width: 1.5, color: entry.color },
        itemStyle: { color: entry.color },
        ...(areaOpacity > 0 ? { areaStyle: { color: buildAreaGradient(entry.color, areaOpacity) } } : {}),
        ...(vIdx === 0 && markLines.length > 0
          ? { markLine: { silent: true, symbol: 'none', data: markLines } }
          : {}),
        data,
      }
    }),
  }
}

export function buildBarChartOption(params: {
  panel: NormalizedPanel
  series: GrafanaSeries[]
  palette: readonly string[]
}): EChartsOption {
  const { panel, series, palette } = params
  if (series.length === 0) return {}
  const isHorizontal = panel.orientation === 'horizontal'
  const categories = series.map((s, idx) => s.name || s.refId || `#${idx + 1}`)
  const values = series.map((s) => reduceSeriesValue(s, panel.reducer || 'lastNotNull') ?? 0)

  const catAxis = {
    type: 'category' as const,
    data: categories,
    axisLabel: {
      fontSize: 11,
      hideOverlap: true,
      width: isHorizontal ? 110 : 88,
      overflow: 'truncate' as const,
      ...(isHorizontal ? {} : { alignMinLabel: 'left' as const, alignMaxLabel: 'right' as const }),
    },
  }
  const valAxis = {
    type: 'value' as const,
    axisLabel: {
      fontSize: 11,
      hideOverlap: true,
      ...(isHorizontal ? { alignMinLabel: 'left' as const, alignMaxLabel: 'right' as const } : {}),
      formatter: (v: number) => formatGrafanaValue(v, panel.unit, panel.decimals),
    },
  }

  return {
    animation: false,
    grid: { left: 8, right: 14, top: 10, bottom: 6, containLabel: true },
    tooltip: {
      trigger: 'axis',
      confine: true,
      valueFormatter: (v) => formatGrafanaValue(Number(v), panel.unit, panel.decimals),
    },
    xAxis: isHorizontal ? valAxis : catAxis,
    yAxis: isHorizontal ? catAxis : valAxis,
    series: [
      {
        type: 'bar',
        barMaxWidth: 24,
        data: values.map((v, idx) => ({
          value: v,
          itemStyle: {
            color: resolveThresholdColor(v, panel.thresholds) || palette[idx % palette.length],
            borderRadius: isHorizontal ? [0, 4, 4, 0] : [4, 4, 0, 0],
          },
        })),
      },
    ],
  }
}

export function buildPieChartOption(params: {
  panel: NormalizedPanel
  slices: { name: string; value: number }[]
  bodyWidth: number
  bodyHeight: number
  borderColor: string
  palette: readonly string[]
}): EChartsOption {
  const { panel, slices, bodyWidth, bodyHeight, borderColor, palette } = params
  if (slices.length === 0) return {}
  const layout = buildPieLayout(bodyWidth, bodyHeight)
  const isHorizontal = layout.legendOrient === 'horizontal'

  return {
    animation: false,
    color: [...palette],
    tooltip: {
      trigger: 'item',
      confine: true,
      formatter: (p: unknown) => {
        const item = p as { name?: string; value?: number; percent?: number }
        return `${escapeTooltipHtml(item.name ?? '')}: <b>${escapeTooltipHtml(formatGrafanaValue(item.value ?? 0, panel.unit, panel.decimals))}</b> (${(item.percent ?? 0).toFixed(1)}%)`
      },
    },
    legend: {
      type: 'scroll',
      orient: layout.legendOrient,
      ...(isHorizontal
        ? { bottom: 0, left: 'center', width: layout.legendMaxWidth }
        : { right: 4, top: 'middle', width: layout.legendMaxWidth }),
      tooltip: { show: true },
      formatter: (name: string) => truncateLegendLabel(name, layout.legendTruncateChars),
      textStyle: { fontSize: 11, width: layout.legendMaxWidth - 20, overflow: 'truncate' },
    },
    series: [
      {
        type: 'pie',
        radius: layout.radius,
        center: layout.center,
        avoidLabelOverlap: true,
        label: { show: false },
        itemStyle: { borderColor, borderWidth: 2 },
        data: slices,
      },
    ],
  }
}
