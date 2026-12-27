import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Eraser, TriangleAlert, Zap } from 'lucide-react'
import type { CorootTraceHeatmap, CorootTraceOverallStat } from '../../api/coroot'
import { Card, CdsButton, EmptyState, Mono } from '../../components/ui'
import { useApp } from '../../context/AppContext'
import { formatDurationMs, formatRps } from './apmModel'
import {
  buildOrderedHeatmapRows,
  computeHeatmapMaxRates,
  estimateColumnQuantileMs,
  formatHeatmapRate,
  getHeatmapCellMetrics,
  getHeatmapRampColors,
  interpolateHeatmapColor,
  isSameHeatmapSelection,
  mapLatencyMsToY,
  normalizeHeatmapIntensity,
  resolveHeatmapSelectionRange,
  resolveHighlightedRowRange,
} from './traceHeatmapModel'
import type { HeatmapBrushSelection, HeatmapCellMetrics } from './traceHeatmapModel'

export type { HeatmapBrushSelection } from './traceHeatmapModel'

const CANVAS_HEIGHT = 216
const PAD_LEFT = 76
const PAD_RIGHT = 12
const PAD_TOP = 10
const PAD_BOTTOM = 24

function formatAxisTick(tsMs: number, spanMs: number): string {
  const d = new Date(tsMs)
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  const ss = String(d.getSeconds()).padStart(2, '0')
  if (spanMs <= 20 * 60 * 1000) return `${hh}:${mm}:${ss}`
  if (spanMs > 24 * 3600 * 1000) return `${d.getMonth() + 1}/${d.getDate()} ${hh}:${mm}`
  return `${hh}:${mm}`
}

function hexWithAlpha(hex: string, alpha: number): string {
  const raw = hex.trim().replace(/^#/, '')
  const norm =
    raw.length === 3 ? `${raw[0]}${raw[0]}${raw[1]}${raw[1]}${raw[2]}${raw[2]}` : raw
  if (!/^[0-9a-fA-F]{6}$/.test(norm)) return hex
  const r = Number.parseInt(norm.slice(0, 2), 16)
  const g = Number.parseInt(norm.slice(2, 4), 16)
  const b = Number.parseInt(norm.slice(4, 6), 16)
  return `rgba(${r}, ${g}, ${b}, ${alpha})`
}

export function TraceHeatmapCard({
  heatmap,
  overall,
  selection,
  onSelectRange,
  onClearRange,
}: {
  heatmap?: CorootTraceHeatmap
  overall?: CorootTraceOverallStat
  selection: HeatmapBrushSelection
  onSelectRange: (next: HeatmapBrushSelection) => void
  onClearRange: () => void
}) {
  const { resolvedTheme, accentTheme } = useApp()
  const [wrapEl, setWrapEl] = useState<HTMLDivElement | null>(null)
  const canvasRef = useRef<HTMLCanvasElement | null>(null)

  const [canvasWidth, setCanvasWidth] = useState(860)
  const handleWrapRef = useCallback((el: HTMLDivElement | null) => {
    setWrapEl(el)
    if (el) {
      const initW = Math.floor(el.clientWidth)
      if (initW > 100) setCanvasWidth(initW)
    }
  }, [])
  const [showP50, setShowP50] = useState(true)
  const [showP95, setShowP95] = useState(true)
  const [dragBox, setDragBox] = useState<{
    x0: number
    y0: number
    x1: number
    y1: number
  } | null>(null)
  const [hoveredCell, setHoveredCell] = useState<{ rIdx: number; cIdx: number } | null>(null)
  const [hoverTip, setHoverTip] = useState<{
    x: number
    y: number
    metrics: HeatmapCellMetrics
  } | null>(null)

  const dragStartRef = useRef<{ active: boolean; x0: number; y0: number }>({
    active: false,
    x0: 0,
    y0: 0,
  })

  const hasSelection = Boolean(
    selection.tsFrom !== undefined ||
      selection.tsTo !== undefined ||
      selection.durFromMs !== undefined ||
      selection.durToMs !== undefined ||
      selection.errors,
  )

  const timestamps = useMemo(() => heatmap?.timestampsMs ?? [], [heatmap?.timestampsMs])
  const stepMs = Math.max(1000, heatmap?.stepMs || 15000)

  const orderedRows = useMemo(() => buildOrderedHeatmapRows(heatmap), [heatmap])

  const { maxNormalRate, maxErrorRate } = useMemo(
    () => computeHeatmapMaxRates(orderedRows, timestamps.length, stepMs),
    [orderedRows, timestamps.length, stepMs],
  )

  const quantileSeries = useMemo(() => {
    const cols = timestamps.length
    const p50: Array<number | null> = new Array(cols).fill(null)
    const p95: Array<number | null> = new Array(cols).fill(null)
    for (let c = 0; c < cols; c++) {
      const explicit50 = heatmap?.p50_ms?.[c]
      p50[c] =
        typeof explicit50 === 'number' && Number.isFinite(explicit50) && explicit50 > 0
          ? explicit50
          : estimateColumnQuantileMs(orderedRows, c, 0.5, stepMs)
      const explicit95 = heatmap?.p95_ms?.[c]
      p95[c] =
        typeof explicit95 === 'number' && Number.isFinite(explicit95) && explicit95 > 0
          ? explicit95
          : estimateColumnQuantileMs(orderedRows, c, 0.95, stepMs)
    }
    return { p50, p95 }
  }, [heatmap?.p50_ms, heatmap?.p95_ms, orderedRows, timestamps.length, stepMs])

  useEffect(() => {
    if (!wrapEl) return
    const ro = new ResizeObserver((entries) => {
      const w = Math.floor(entries[0]?.contentRect.width ?? 0)
      if (w > 100) setCanvasWidth(w)
    })
    ro.observe(wrapEl)
    return () => ro.disconnect()
  }, [wrapEl])

  useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas || !heatmap || orderedRows.length === 0 || timestamps.length === 0) return
    const ctx = canvas.getContext('2d')
    if (!ctx) return

    const dpr = Math.min(window.devicePixelRatio || 1, 2)
    canvas.width = Math.floor(canvasWidth * dpr)
    canvas.height = Math.floor(CANVAS_HEIGHT * dpr)

    const isLight = resolvedTheme === 'light'
    const themeMode: 'light' | 'dark' = isLight ? 'light' : 'dark'
    let textPrimary = isLight ? '#0F172A' : '#E8EDF5'
    let textTertiary = isLight ? '#526074' : '#8B96AA'
    let gridLine = isLight ? '#E8ECF2' : '#1D2432'
    let interactHex =
      accentTheme === 'terracotta'
        ? isLight
          ? '#B85030'
          : '#E07A59'
        : accentTheme === 'ink'
          ? isLight
            ? '#0F172A'
            : '#E2E8F0'
          : isLight
            ? '#0B7285'
            : '#1098AD'
    let errorHex = isLight ? '#dc2626' : '#f87171'

    const syncRootColors = (): boolean => {
      const root = document.documentElement
      if (
        (root.dataset.mode && root.dataset.mode !== resolvedTheme) ||
        (root.dataset.accent && root.dataset.accent !== accentTheme)
      ) {
        return false
      }
      const rootStyle = getComputedStyle(root)
      textPrimary = rootStyle.getPropertyValue('--cds-text-primary').trim() || textPrimary
      textTertiary = rootStyle.getPropertyValue('--cds-text-tertiary').trim() || textTertiary
      gridLine = rootStyle.getPropertyValue('--cds-border-subtle').trim() || gridLine
      interactHex = rootStyle.getPropertyValue('--cds-interact').trim() || interactHex
      errorHex = rootStyle.getPropertyValue('--cds-error').trim() || errorHex
      return true
    }

    const drawTrendLine = (
      values: Array<number | null>,
      strokeHex: string,
      dashed: boolean,
      cellW: number,
      cellH: number,
    ) => {
      const haloColor = isLight ? 'rgba(255, 255, 255, 0.86)' : 'rgba(17, 19, 23, 0.82)'
      const segments: Array<Array<{ x: number; y: number }>> = []
      let cur: Array<{ x: number; y: number }> = []

      for (let c = 0; c < values.length; c++) {
        const ms = values[c]
        if (ms === null || ms <= 0) {
          if (cur.length > 0) {
            segments.push(cur)
            cur = []
          }
          continue
        }
        const y = mapLatencyMsToY(ms, orderedRows, PAD_TOP, cellH)
        if (y === null) continue
        cur.push({ x: PAD_LEFT + c * cellW + cellW / 2, y })
      }
      if (cur.length > 0) segments.push(cur)

      for (const seg of segments) {
        if (seg.length === 1) {
          ctx.fillStyle = haloColor
          ctx.beginPath()
          ctx.arc(seg[0].x, seg[0].y, 3.2, 0, Math.PI * 2)
          ctx.fill()
          ctx.fillStyle = strokeHex
          ctx.beginPath()
          ctx.arc(seg[0].x, seg[0].y, 2, 0, Math.PI * 2)
          ctx.fill()
          continue
        }

        // 先绘制半透明底衬描边，确保高饱和热力格上分位曲线依然锐利可读
        ctx.save()
        ctx.lineCap = 'round'
        ctx.lineJoin = 'round'
        if (dashed) ctx.setLineDash([5, 3])
        ctx.strokeStyle = haloColor
        ctx.lineWidth = 3.2
        ctx.beginPath()
        ctx.moveTo(seg[0].x, seg[0].y)
        for (let i = 1; i < seg.length; i++) ctx.lineTo(seg[i].x, seg[i].y)
        ctx.stroke()

        ctx.strokeStyle = strokeHex
        ctx.lineWidth = 1.75
        ctx.beginPath()
        ctx.moveTo(seg[0].x, seg[0].y)
        for (let i = 1; i < seg.length; i++) ctx.lineTo(seg[i].x, seg[i].y)
        ctx.stroke()
        ctx.restore()
      }
    }

    const drawHeatmap = () => {
      ctx.save()
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
      ctx.clearRect(0, 0, canvasWidth, CANVAS_HEIGHT)

      const plotW = Math.max(40, canvasWidth - PAD_LEFT - PAD_RIGHT)
      const plotH = CANVAS_HEIGHT - PAD_TOP - PAD_BOTTOM
      const cols = timestamps.length
      const rows = orderedRows.length
      const cellW = plotW / cols
      const cellH = plotH / rows

      // 水平与底部分界线（清晰隔离 Errors 顶行与 12 个延迟分桶）
      ctx.strokeStyle = gridLine
      ctx.lineWidth = 1
      ctx.beginPath()
      ctx.moveTo(PAD_LEFT, PAD_TOP + cellH)
      ctx.lineTo(PAD_LEFT + plotW, PAD_TOP + cellH)
      ctx.moveTo(PAD_LEFT, PAD_TOP + plotH)
      ctx.lineTo(PAD_LEFT + plotW, PAD_TOP + plotH)
      ctx.stroke()

      // 渲染动态对数归一化热力矩阵色块（CVD-safe 多段渐变）
      for (let rIdx = 0; rIdx < rows; rIdx++) {
        const row = orderedRows[rIdx]
        const isErr = row.kind === 'errors'
        const maxRef = isErr ? maxErrorRate : maxNormalRate
        const y = PAD_TOP + rIdx * cellH
        for (let cIdx = 0; cIdx < cols; cIdx++) {
          const val = row.counts[cIdx] ?? 0
          const raw = row.rawCounts?.[cIdx]
          const eff = val > 0 ? val : raw && raw > 0 ? raw / Math.max(1, stepMs / 1000) : 0
          if (eff <= 0) continue

          const t = normalizeHeatmapIntensity(eff, maxRef)
          ctx.fillStyle = interpolateHeatmapColor(t, isErr ? 'errors' : 'normal', themeMode)
          ctx.globalAlpha = 0.84 + t * 0.14
          const x = PAD_LEFT + cIdx * cellW
          ctx.fillRect(
            x + 0.5,
            y + 0.5,
            Math.max(1.5, cellW - 1),
            Math.max(1.5, cellH - 1),
          )
        }
      }
      ctx.globalAlpha = 1

      // 叠加 P50 / P95 延迟分位趋势曲线
      if (showP50) {
        drawTrendLine(quantileSeries.p50, isLight ? '#0d9488' : '#2dd4bf', false, cellW, cellH)
      }
      if (showP95) {
        drawTrendLine(quantileSeries.p95, isLight ? '#db2777' : '#f472b6', true, cellW, cellH)
      }

      // Y 轴全部刻度标签（Errors + 全部 12 档延迟分桶，不跳行）
      ctx.font = '500 11px "JetBrains Mono Variable", "JetBrains Mono", monospace'
      ctx.textAlign = 'right'
      ctx.textBaseline = 'middle'
      for (let rIdx = 0; rIdx < rows; rIdx++) {
        const row = orderedRows[rIdx]
        const isHoveredRow = hoveredCell?.rIdx === rIdx
        ctx.fillStyle =
          row.kind === 'errors'
            ? errorHex
            : isHoveredRow
              ? textPrimary
              : textTertiary
        ctx.fillText(row.label, PAD_LEFT - 8, PAD_TOP + rIdx * cellH + cellH / 2)
      }

      // X 轴时间刻度
      const spanMs = Math.max(1, timestamps[timestamps.length - 1] - timestamps[0])
      const tickCount = Math.min(cols, Math.max(3, Math.floor(plotW / 120)))
      ctx.textAlign = 'center'
      ctx.textBaseline = 'top'
      ctx.fillStyle = textTertiary
      for (let i = 0; i < tickCount; i++) {
        const cIdx = Math.min(cols - 1, Math.round((i / Math.max(1, tickCount - 1)) * (cols - 1)))
        const x = PAD_LEFT + cIdx * cellW + cellW / 2
        ctx.fillText(formatAxisTick(timestamps[cIdx], spanMs), x, PAD_TOP + plotH + 6)
      }

      // 悬停十字准星与单元格高亮描边
      if (hoveredCell && !dragBox) {
        const { rIdx, cIdx } = hoveredCell
        if (rIdx >= 0 && rIdx < rows && cIdx >= 0 && cIdx < cols) {
          const cx = PAD_LEFT + cIdx * cellW
          const cy = PAD_TOP + rIdx * cellH

          ctx.save()
          ctx.fillStyle = hexWithAlpha(interactHex, isLight ? 0.05 : 0.07)
          ctx.fillRect(PAD_LEFT, cy, plotW, cellH)
          ctx.fillRect(cx, PAD_TOP, cellW, plotH)

          ctx.strokeStyle = hexWithAlpha(textTertiary, 0.55)
          ctx.lineWidth = 1
          ctx.setLineDash([3, 3])
          ctx.beginPath()
          ctx.moveTo(PAD_LEFT, cy + cellH / 2)
          ctx.lineTo(PAD_LEFT + plotW, cy + cellH / 2)
          ctx.moveTo(cx + cellW / 2, PAD_TOP)
          ctx.lineTo(cx + cellW / 2, PAD_TOP + plotH)
          ctx.stroke()
          ctx.setLineDash([])

          ctx.strokeStyle = rIdx === 0 ? errorHex : textPrimary
          ctx.lineWidth = 1.5
          ctx.strokeRect(cx + 0.5, cy + 0.5, Math.max(2, cellW - 1), Math.max(2, cellH - 1))
          ctx.restore()
        }
      }

      // 绘制当前拖拽选区框或已生效选区高亮框
      if (dragBox) {
        const rx = Math.min(dragBox.x0, dragBox.x1)
        const ry = Math.min(dragBox.y0, dragBox.y1)
        const rw = Math.abs(dragBox.x1 - dragBox.x0)
        const rh = Math.abs(dragBox.y1 - dragBox.y0)
        ctx.fillStyle = hexWithAlpha(interactHex, isLight ? 0.14 : 0.18)
        ctx.strokeStyle = interactHex
        ctx.lineWidth = 1.25
        ctx.fillRect(rx, ry, rw, rh)
        ctx.strokeRect(rx, ry, rw, rh)
      } else if (hasSelection && timestamps.length > 0) {
        const tMin = selection.tsFrom ?? timestamps[0]
        const tMax = selection.tsTo ?? timestamps[timestamps.length - 1] + stepMs
        let cStart = 0
        let cEnd = cols - 1
        for (let i = 0; i < cols; i++) {
          if (timestamps[i] + stepMs > tMin) {
            cStart = i
            break
          }
        }
        for (let i = cols - 1; i >= 0; i--) {
          if (timestamps[i] < tMax) {
            cEnd = i
            break
          }
        }
        const { rStart, rEnd } = resolveHighlightedRowRange(orderedRows, selection)

        const rx = PAD_LEFT + cStart * cellW
        const rw = Math.max(4, (cEnd - cStart + 1) * cellW)
        const ry = PAD_TOP + rStart * cellH
        const rh = Math.max(4, (rEnd - rStart + 1) * cellH)
        ctx.fillStyle = hexWithAlpha(interactHex, isLight ? 0.1 : 0.12)
        ctx.strokeStyle = interactHex
        ctx.setLineDash([4, 3])
        ctx.lineWidth = 1.5
        ctx.fillRect(rx, ry, rw, rh)
        ctx.strokeRect(rx, ry, rw, rh)
        ctx.setLineDash([])
      }

      ctx.restore()
    }

    const readyNow = syncRootColors()
    drawHeatmap()
    if (!readyNow) {
      const rafId = window.requestAnimationFrame(() => {
        syncRootColors()
        drawHeatmap()
      })
      return () => window.cancelAnimationFrame(rafId)
    }
  }, [
    heatmap,
    timestamps,
    stepMs,
    orderedRows,
    maxNormalRate,
    maxErrorRate,
    quantileSeries,
    showP50,
    showP95,
    canvasWidth,
    dragBox,
    hoveredCell,
    hasSelection,
    selection,
    resolvedTheme,
    accentTheme,
  ])

  const commitPointerRange = useCallback(
    (x0: number, y0: number, x1: number, y1: number) => {
      if (!heatmap || timestamps.length === 0 || orderedRows.length === 0) return
      const plotW = Math.max(40, canvasWidth - PAD_LEFT - PAD_RIGHT)
      const plotH = CANVAS_HEIGHT - PAD_TOP - PAD_BOTTOM
      const cols = timestamps.length
      const rows = orderedRows.length
      const cellW = plotW / cols
      const cellH = plotH / rows

      const dist = Math.hypot(x1 - x0, y1 - y0)
      if (dist < 4) {
        if (x1 < PAD_LEFT || x1 > PAD_LEFT + plotW || y1 < PAD_TOP || y1 > PAD_TOP + plotH) {
          return
        }
        const cIdx = Math.max(0, Math.min(cols - 1, Math.floor((x1 - PAD_LEFT) / cellW)))
        const rIdx = Math.max(0, Math.min(rows - 1, Math.floor((y1 - PAD_TOP) / cellH)))
        const singleSel = resolveHeatmapSelectionRange(
          orderedRows,
          timestamps,
          stepMs,
          rIdx,
          rIdx,
          cIdx,
          cIdx,
        )
        if (isSameHeatmapSelection(selection, singleSel)) {
          onClearRange()
        } else {
          onSelectRange(singleSel)
        }
        return
      }

      const minX = Math.max(PAD_LEFT, Math.min(x0, x1))
      const maxX = Math.min(PAD_LEFT + plotW, Math.max(x0, x1))
      const minY = Math.max(PAD_TOP, Math.min(y0, y1))
      const maxY = Math.min(PAD_TOP + plotH, Math.max(y0, y1))
      if (maxX - minX < 2 && maxY - minY < 2) return

      const c0 = Math.max(0, Math.min(cols - 1, Math.floor((minX - PAD_LEFT) / cellW)))
      const c1 = Math.max(c0, Math.min(cols - 1, Math.floor((maxX - PAD_LEFT) / cellW)))
      const r0 = Math.max(0, Math.min(rows - 1, Math.floor((minY - PAD_TOP) / cellH)))
      const r1 = Math.max(r0, Math.min(rows - 1, Math.floor((maxY - PAD_TOP) / cellH)))

      onSelectRange(
        resolveHeatmapSelectionRange(orderedRows, timestamps, stepMs, r0, r1, c0, c1),
      )
    },
    [heatmap, timestamps, stepMs, orderedRows, canvasWidth, selection, onSelectRange, onClearRange],
  )

  const themeMode: 'light' | 'dark' = resolvedTheme === 'light' ? 'light' : 'dark'
  const normalColors = getHeatmapRampColors('normal', themeMode)
  const errorColors = getHeatmapRampColors('errors', themeMode)
  const p50Color = resolvedTheme === 'light' ? '#0d9488' : '#2dd4bf'
  const p95Color = resolvedTheme === 'light' ? '#db2777' : '#f472b6'
  const onlyErrorsActive = Boolean(selection.errors && selection.durFromMs === undefined)
  const slowCallsActive = selection.durFromMs === 500 && selection.durToMs === undefined

  return (
    <Card pad="12px 14px" style={{ marginBottom: 12 }}>
      {/* 顶部紧凑 RED 摘要带 + 趋势曲线开关 + 快捷框选胶囊 */}
      <div className="mb-[8px] flex flex-wrap items-center justify-between gap-[10px]">
        <div className="flex flex-wrap items-center gap-[16px]">
          <span style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-text-primary)' }}>
            延迟分布与异常热力图
          </span>
          {overall && (
            <div className="flex flex-wrap items-center gap-[14px] tabular-nums" style={{ fontSize: 12 }}>
              <span style={{ color: 'var(--cds-text-tertiary)' }}>
                吞吐 <Mono style={{ color: 'var(--cds-text-primary)', fontWeight: 500 }}>{formatRps(overall.totalRps)}</Mono>
              </span>
              <span style={{ color: 'var(--cds-text-tertiary)' }}>
                错误率{' '}
                <Mono
                  style={{
                    color: overall.errorRatePct > 1 ? 'var(--cds-error)' : 'var(--cds-text-primary)',
                    fontWeight: overall.errorRatePct > 1 ? 600 : 500,
                  }}
                >
                  {overall.errorRatePct.toFixed(2)}%
                </Mono>
              </span>
              <span style={{ color: 'var(--cds-text-tertiary)' }}>
                P50 <Mono style={{ color: 'var(--cds-text-primary)' }}>{formatDurationMs(overall.p50Ms)}</Mono>
              </span>
              <span style={{ color: 'var(--cds-text-tertiary)' }}>
                P95 <Mono style={{ color: 'var(--cds-text-primary)', fontWeight: 500 }}>{formatDurationMs(overall.p95Ms)}</Mono>
              </span>
              <span style={{ color: 'var(--cds-text-tertiary)' }}>
                P99 <Mono style={{ color: 'var(--cds-text-primary)', fontWeight: 500 }}>{formatDurationMs(overall.p99Ms)}</Mono>
              </span>
            </div>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-[6px]">
          <CdsButton
            size="xs"
            variant={showP50 ? 'tinted' : 'secondary'}
            aria-pressed={showP50}
            onClick={() => setShowP50((v) => !v)}
            icon={
              <span
                style={{
                  width: 12,
                  height: 2,
                  borderRadius: 1,
                  background: p50Color,
                  opacity: showP50 ? 1 : 0.4,
                }}
              />
            }
          >
            P50 趋势
          </CdsButton>
          <CdsButton
            size="xs"
            variant={showP95 ? 'tinted' : 'secondary'}
            aria-pressed={showP95}
            onClick={() => setShowP95((v) => !v)}
            icon={
              <span
                style={{
                  width: 12,
                  height: 0,
                  borderTop: `2px dashed ${p95Color}`,
                  opacity: showP95 ? 1 : 0.4,
                }}
              />
            }
          >
            P95 趋势
          </CdsButton>
          <CdsButton
            size="xs"
            variant={onlyErrorsActive ? 'tinted' : 'secondary'}
            icon={<TriangleAlert size="1em" />}
            aria-pressed={onlyErrorsActive}
            onClick={() =>
              onSelectRange(
                onlyErrorsActive
                  ? {}
                  : { ...selection, durFromMs: undefined, durToMs: undefined, errors: true },
              )
            }
          >
            仅看错误
          </CdsButton>
          <CdsButton
            size="xs"
            variant={slowCallsActive ? 'tinted' : 'secondary'}
            icon={<Zap size="1em" />}
            aria-pressed={slowCallsActive}
            onClick={() =>
              onSelectRange(
                slowCallsActive
                  ? {}
                  : { ...selection, durFromMs: 500, durToMs: undefined, errors: undefined },
              )
            }
          >
            &gt;500ms 慢调用
          </CdsButton>
          {hasSelection && (
            <CdsButton size="xs" icon={<Eraser size="1em" />} onClick={onClearRange}>
              清除选区
            </CdsButton>
          )}
        </div>
      </div>

      {!heatmap || timestamps.length === 0 ? (
        <EmptyState variant="workload" title="所选时间窗口暂无链路直方图样本" />
      ) : (
        <>
          <div ref={handleWrapRef} style={{ position: 'relative', width: '100%', height: CANVAS_HEIGHT }}>
            <canvas
              ref={canvasRef}
              style={{
                width: '100%',
                height: CANVAS_HEIGHT,
                display: 'block',
                cursor: 'crosshair',
                userSelect: 'none',
              }}
              onPointerDown={(e) => {
                const rect = e.currentTarget.getBoundingClientRect()
                const x = e.clientX - rect.left
                const y = e.clientY - rect.top
                const plotW = Math.max(40, canvasWidth - PAD_LEFT - PAD_RIGHT)
                if (
                  x < PAD_LEFT ||
                  x > PAD_LEFT + plotW ||
                  y < PAD_TOP ||
                  y > CANVAS_HEIGHT - PAD_BOTTOM
                ) {
                  return
                }
                e.currentTarget.setPointerCapture(e.pointerId)
                dragStartRef.current = { active: true, x0: x, y0: y }
              }}
              onPointerMove={(e) => {
                const rect = e.currentTarget.getBoundingClientRect()
                const x = e.clientX - rect.left
                const y = e.clientY - rect.top
                if (dragStartRef.current.active) {
                  const { x0, y0 } = dragStartRef.current
                  if (Math.hypot(x - x0, y - y0) >= 4) {
                    setDragBox({ x0, y0, x1: x, y1: y })
                    setHoveredCell(null)
                    setHoverTip(null)
                  }
                  return
                }

                const plotW = Math.max(40, canvasWidth - PAD_LEFT - PAD_RIGHT)
                const plotH = CANVAS_HEIGHT - PAD_TOP - PAD_BOTTOM
                if (x < PAD_LEFT || x > PAD_LEFT + plotW || y < PAD_TOP || y > PAD_TOP + plotH) {
                  setHoveredCell((prev) => (prev ? null : prev))
                  setHoverTip(null)
                  return
                }
                const cols = timestamps.length
                const rows = orderedRows.length
                const cIdx = Math.min(cols - 1, Math.max(0, Math.floor(((x - PAD_LEFT) / plotW) * cols)))
                const rIdx = Math.min(rows - 1, Math.max(0, Math.floor(((y - PAD_TOP) / plotH) * rows)))
                const metrics = getHeatmapCellMetrics(heatmap, orderedRows, rIdx, cIdx)
                if (!metrics) return

                setHoveredCell((prev) =>
                  prev && prev.rIdx === rIdx && prev.cIdx === cIdx ? prev : { rIdx, cIdx },
                )
                setHoverTip({ x, y, metrics })
              }}
              onPointerUp={(e) => {
                if (!dragStartRef.current.active) return
                e.currentTarget.releasePointerCapture(e.pointerId)
                const rect = e.currentTarget.getBoundingClientRect()
                const x1 = e.clientX - rect.left
                const y1 = e.clientY - rect.top
                const { x0, y0 } = dragStartRef.current
                dragStartRef.current.active = false
                setDragBox(null)
                commitPointerRange(x0, y0, x1, y1)
              }}
              onPointerLeave={() => {
                dragStartRef.current.active = false
                setDragBox(null)
                setHoveredCell(null)
                setHoverTip(null)
              }}
            />

            {hoverTip && (
              <div
                className="tabular-nums"
                style={{
                  position: 'absolute',
                  left: Math.min(Math.max(PAD_LEFT, canvasWidth - 260), hoverTip.x + 12),
                  top: hoverTip.y > 76 ? hoverTip.y - 68 : hoverTip.y + 14,
                  pointerEvents: 'none',
                  padding: '6px 9px',
                  borderRadius: 6,
                  background: 'var(--cds-surface-popover)',
                  boxShadow: 'var(--cds-shadow-popover)',
                  fontSize: 11,
                  lineHeight: 1.45,
                  color: 'var(--cds-text-primary)',
                  whiteSpace: 'nowrap',
                  zIndex: 10,
                }}
              >
                <div className="flex items-center gap-[8px]" style={{ color: 'var(--cds-text-secondary)' }}>
                  <Mono>{hoverTip.metrics.timeSliceText}</Mono>
                  <span>·</span>
                  <span
                    style={{
                      fontWeight: 600,
                      color:
                        hoverTip.metrics.kind === 'errors'
                          ? 'var(--cds-error)'
                          : 'var(--cds-text-primary)',
                    }}
                  >
                    {hoverTip.metrics.rowLabel}
                  </span>
                </div>
                <div className="mt-[2px] flex items-center gap-[10px]">
                  <span>
                    请求{' '}
                    <Mono style={{ fontWeight: 600 }}>{hoverTip.metrics.rawCountText}</Mono>{' '}
                    <Mono style={{ color: 'var(--cds-text-tertiary)' }}>
                      ({hoverTip.metrics.rateText})
                    </Mono>
                  </span>
                  <span
                    style={{
                      color:
                        hoverTip.metrics.errorRawCount > 0
                          ? 'var(--cds-error)'
                          : 'var(--cds-text-tertiary)',
                    }}
                  >
                    异常 <Mono style={{ fontWeight: 600 }}>{hoverTip.metrics.errorText}</Mono>
                  </span>
                </div>
                {(hoverTip.metrics.p50Ms !== undefined || hoverTip.metrics.p95Ms !== undefined) && (
                  <div className="mt-[1px] flex items-center gap-[10px]" style={{ color: 'var(--cds-text-tertiary)' }}>
                    {hoverTip.metrics.p50Ms !== undefined && (
                      <span>
                        P50 <Mono style={{ color: p50Color }}>{formatDurationMs(hoverTip.metrics.p50Ms)}</Mono>
                      </span>
                    )}
                    {hoverTip.metrics.p95Ms !== undefined && (
                      <span>
                        P95 <Mono style={{ color: p95Color }}>{formatDurationMs(hoverTip.metrics.p95Ms)}</Mono>
                      </span>
                    )}
                  </div>
                )}
              </div>
            )}
          </div>

          {/* 显式色带图例与交互说明 */}
          <div
            className="mt-[6px] flex flex-wrap items-center justify-between gap-[12px] tabular-nums"
            style={{
              paddingTop: 6,
              borderTop: 'var(--cds-ring-hairline, 1px) solid var(--cds-border-subtle)',
              fontSize: 11,
              color: 'var(--cds-text-tertiary)',
            }}
          >
            <div className="flex flex-wrap items-center gap-[16px]">
              <div className="flex items-center gap-[6px]">
                <span>请求强度</span>
                <Mono>0</Mono>
                <span
                  aria-hidden="true"
                  style={{
                    width: 84,
                    height: 8,
                    borderRadius: 4,
                    background: `linear-gradient(90deg, ${normalColors[0]}, ${normalColors[1]}, ${normalColors[2]})`,
                  }}
                />
                <Mono>{formatHeatmapRate(maxNormalRate)}</Mono>
              </div>
              <div className="flex items-center gap-[6px]">
                <span>异常强度</span>
                <Mono>0</Mono>
                <span
                  aria-hidden="true"
                  style={{
                    width: 68,
                    height: 8,
                    borderRadius: 4,
                    background: `linear-gradient(90deg, ${errorColors[0]}, ${errorColors[1]}, ${errorColors[2]})`,
                  }}
                />
                <Mono>{formatHeatmapRate(maxErrorRate)}</Mono>
              </div>
            </div>
            <span>点击单格或拖拽框选仅过滤下方明细列表</span>
          </div>
        </>
      )}
    </Card>
  )
}
