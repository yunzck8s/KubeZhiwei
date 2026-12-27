// 日志探索器时间分布堆叠直方图（支持 Error/Warn/Info 语义分层、横向拖拽缩放 Brush 与单桶点击下钻）
import { useCallback, useEffect, useMemo, useRef } from 'react'
import { ChevronUp, ZoomOut } from 'lucide-react'
import dayjs from 'dayjs'
import type { EChartsOption, EChartsType } from 'echarts'
import type { HistogramBucket } from '../../api/logsTypes'
import { EChart } from '../../components/EChart'
import { CdsButton, SkeletonSweep } from '../../components/ui'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useApp } from '../../context/AppContext'

export interface LogHistogramChartProps {
  buckets: HistogramBucket[]
  accuracy?: string
  total?: number
  loading?: boolean
  isZoomed?: boolean
  onSelectRange: (startIso: string, endIso: string) => void
  onResetZoom?: () => void
  onCollapse?: () => void
}

function escapeHtml(raw: string): string {
  return raw
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
}

function formatAxisTick(ms: number, spanMs: number): string {
  const d = dayjs(ms)
  if (!d.isValid()) return ''
  if (spanMs > 36 * 3600 * 1000) return d.format('MM-DD HH:mm')
  if (spanMs <= 20 * 60 * 1000) return d.format('HH:mm:ss')
  return d.format('HH:mm')
}

export function LogHistogramChart({
  buckets,
  accuracy,
  total,
  loading = false,
  isZoomed = false,
  onSelectRange,
  onResetZoom,
  onCollapse,
}: LogHistogramChartProps) {
  const { resolvedTheme, accentTheme } = useApp()
  const isDark = resolvedTheme !== 'light'
  const chartRef = useRef<EChartsType | null>(null)

  const bucketTimestamps = useMemo(
    () =>
      buckets.map((b) => {
        const ms = Date.parse(b.timestamp)
        return Number.isFinite(ms) ? ms : 0
      }),
    [buckets],
  )

  const stepMs = useMemo(() => {
    if (bucketTimestamps.length >= 2) {
      const diff = bucketTimestamps[1] - bucketTimestamps[0]
      if (Number.isFinite(diff) && diff > 0) return diff
    }
    return 60_000
  }, [bucketTimestamps])

  const spanMs = useMemo(() => {
    if (bucketTimestamps.length < 2) return stepMs
    return Math.max(stepMs, bucketTimestamps[bucketTimestamps.length - 1] - bucketTimestamps[0])
  }, [bucketTimestamps, stepMs])

  const palette = useMemo(() => {
    const error = isDark ? '#f87171' : '#dc2626'
    const warn = isDark ? '#e39e36' : '#b45309'
    const info = isDark ? '#60a5fa' : '#2563eb'
    const brushStroke =
      accentTheme === 'terracotta'
        ? isDark
          ? '#E07A59'
          : '#B85030'
        : accentTheme === 'ink'
          ? isDark
            ? '#E2E8F0'
            : '#0F172A'
          : isDark
            ? '#1098AD'
            : '#0B7285'
    const brushFill =
      accentTheme === 'terracotta'
        ? isDark
          ? 'rgba(224, 122, 89, 0.18)'
          : 'rgba(184, 80, 48, 0.14)'
        : accentTheme === 'ink'
          ? isDark
            ? 'rgba(226, 232, 240, 0.14)'
            : 'rgba(15, 23, 42, 0.10)'
          : isDark
            ? 'rgba(16, 152, 173, 0.18)'
            : 'rgba(11, 114, 133, 0.14)'
    return { error, warn, info, brushStroke, brushFill }
  }, [isDark, accentTheme])

  const option = useMemo<EChartsOption>(() => {
    const labels = bucketTimestamps.map((ms) => formatAxisTick(ms, spanMs))
    const errSeries = buckets.map((b) => b.error ?? 0)
    const warnSeries = buckets.map((b) => b.warn ?? 0)
    const infoSeries = buckets.map((b) => {
      const explicit = b.info ?? 0
      if (explicit > 0) return explicit
      return Math.max(0, (b.total ?? 0) - (b.error ?? 0) - (b.warn ?? 0))
    })

    return {
      animation: false,
      grid: { top: 4, right: 10, bottom: 18, left: 8, containLabel: true },
      tooltip: {
        trigger: 'axis',
        confine: true,
        order: 'valueDesc',
        axisPointer: { type: 'shadow' },
        extraCssText: 'font-variant-numeric: tabular-nums; font-feature-settings: "tnum" 1;',
        formatter: (params: unknown) => {
          const list = Array.isArray(params)
            ? (params as Array<{ dataIndex?: number; seriesName?: string; value?: number; color?: string }>)
            : []
          const idx = list[0]?.dataIndex ?? -1
          if (idx < 0 || idx >= buckets.length) return ''
          const b = buckets[idx]
          const ms = bucketTimestamps[idx]
          const tsLabel = ms > 0 ? dayjs(ms).format('YYYY-MM-DD HH:mm:ss') : b.timestamp
          const rowsHtml = list
            .map((item) => {
              const val = Number(item.value ?? 0)
              const dotColor = escapeHtml(String(item.color ?? ''))
              const name = escapeHtml(String(item.seriesName ?? ''))
              return `<div style="display:flex;align-items:center;justify-content:space-between;gap:14px;font-variant-numeric:tabular-nums;">
                <span style="display:inline-flex;align-items:center;gap:6px;">
                  <span style="display:inline-block;width:7px;height:7px;border-radius:2px;background:${dotColor};"></span>
                  <span>${name}</span>
                </span>
                <span style="font-weight:600;">${val.toLocaleString()}</span>
              </div>`
            })
            .join('')
          return `<div style="min-width:168px;font-variant-numeric:tabular-nums;">
            <div style="font-size:11px;opacity:0.78;margin-bottom:4px;">${escapeHtml(tsLabel)} · 共 ${b.total.toLocaleString()} 条</div>
            ${rowsHtml}
          </div>`
        },
      },
      toolbox: { show: false },
      brush: {
        toolbox: ['lineX'],
        xAxisIndex: 0,
        brushLink: 'all',
        outOfBrush: { colorAlpha: 0.35 },
        brushStyle: {
          borderWidth: 1,
          color: palette.brushFill,
          borderColor: palette.brushStroke,
        },
      },
      xAxis: {
        type: 'category',
        data: labels,
        boundaryGap: true,
        axisLabel: { fontSize: 11 },
      },
      yAxis: {
        type: 'value',
        splitNumber: 1,
        minInterval: 1,
        axisLabel: { fontSize: 11 },
      },
      series: [
        {
          name: 'Info',
          type: 'bar',
          stack: 'logs',
          barMaxWidth: 18,
          itemStyle: { color: palette.info, borderRadius: [0, 0, 0, 0] },
          data: infoSeries,
        },
        {
          name: 'Warn',
          type: 'bar',
          stack: 'logs',
          barMaxWidth: 18,
          itemStyle: { color: palette.warn, borderRadius: [0, 0, 0, 0] },
          data: warnSeries,
        },
        {
          name: 'Error',
          type: 'bar',
          stack: 'logs',
          barMaxWidth: 18,
          itemStyle: { color: palette.error, borderRadius: [2, 2, 0, 0] },
          data: errSeries,
        },
      ],
    }
  }, [buckets, bucketTimestamps, spanMs, palette])

  const activateBrushCursor = useCallback((instance: EChartsType) => {
    if (instance.isDisposed()) return
    instance.dispatchAction({
      type: 'takeGlobalCursor',
      key: 'brush',
      brushOption: {
        brushType: 'lineX',
        brushMode: 'single',
      },
    })
  }, [])

  const handleReady = useCallback(
    (instance: EChartsType) => {
      chartRef.current = instance
      activateBrushCursor(instance)
    },
    [activateBrushCursor],
  )

  useEffect(() => {
    if (chartRef.current && !chartRef.current.isDisposed()) {
      activateBrushCursor(chartRef.current)
    }
  }, [option, activateBrushCursor])

  useEffect(() => {
    if (!isZoomed && chartRef.current && !chartRef.current.isDisposed()) {
      chartRef.current.dispatchAction({ type: 'brush', areas: [] })
      activateBrushCursor(chartRef.current)
    }
  }, [isZoomed, activateBrushCursor])

  const chartEvents = useMemo(
    () => ({
      click: (raw: unknown) => {
        const p = raw as { dataIndex?: number }
        const idx = p?.dataIndex
        if (typeof idx !== 'number' || idx < 0 || idx >= bucketTimestamps.length) return
        const startMs = bucketTimestamps[idx]
        if (!Number.isFinite(startMs) || startMs <= 0) return
        const endMs =
          idx + 1 < bucketTimestamps.length && bucketTimestamps[idx + 1] > startMs
            ? bucketTimestamps[idx + 1]
            : startMs + stepMs
        onSelectRange(new Date(startMs).toISOString(), new Date(endMs).toISOString())
      },
      brushEnd: (raw: unknown) => {
        const p = raw as { areas?: Array<{ coordRange?: [number, number] }> }
        const range = p?.areas?.[0]?.coordRange
        if (!range || bucketTimestamps.length === 0) return
        const lo = Math.min(range[0], range[1])
        const hi = Math.max(range[0], range[1])
        const i0 = Math.max(0, Math.min(bucketTimestamps.length - 1, Math.round(lo)))
        const i1 = Math.max(i0, Math.min(bucketTimestamps.length - 1, Math.round(hi)))
        const startMs = bucketTimestamps[i0]
        const lastMs = bucketTimestamps[i1]
        if (!Number.isFinite(startMs) || !Number.isFinite(lastMs) || startMs <= 0 || lastMs <= 0) {
          return
        }
        const endMs =
          i1 + 1 < bucketTimestamps.length && bucketTimestamps[i1 + 1] > lastMs
            ? bucketTimestamps[i1 + 1]
            : lastMs + stepMs
        chartRef.current?.dispatchAction({ type: 'brush', areas: [] })
        onSelectRange(new Date(startMs).toISOString(), new Date(endMs).toISOString())
      },
    }),
    [bucketTimestamps, stepMs, onSelectRange],
  )

  const computedTotal = useMemo(
    () => total ?? buckets.reduce((acc, b) => acc + (b.total ?? 0), 0),
    [total, buckets],
  )

  const isSampled = accuracy === 'sampled'
  const isExact = accuracy === 'exact'

  return (
    <div className="logs-histogram-band">
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 8,
          flexWrap: 'wrap',
          marginBottom: 2,
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
          <span className="tabular-nums" style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-secondary)' }}>
            共 {computedTotal.toLocaleString()} 条
          </span>
          {(isSampled || isExact) && (
            <SimpleTooltip
              title={
                isSampled
                  ? '部分数据源仅支持采样估算分桶'
                  : '精确分桶聚合统计'
              }
            >
              <span
                style={{
                  fontSize: 11,
                  padding: '0 5px',
                  borderRadius: 'var(--radius-sm)',
                  background: isSampled ? 'var(--cds-tint-warning)' : 'var(--cds-tint-success)',
                  color: isSampled ? 'var(--cds-warning)' : 'var(--cds-success)',
                  fontWeight: 500,
                }}
              >
                {isSampled ? '抽样' : '精确'}
              </span>
            </SimpleTooltip>
          )}

          <div
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: 10,
              fontSize: 11,
              color: 'var(--cds-text-tertiary)',
            }}
          >
            <span style={{ display: 'inline-flex', alignItems: 'center', gap: 4 }}>
              <span style={{ width: 7, height: 7, borderRadius: 2, background: 'var(--cds-error)' }} />
              Error
            </span>
            <span style={{ display: 'inline-flex', alignItems: 'center', gap: 4 }}>
              <span style={{ width: 7, height: 7, borderRadius: 2, background: 'var(--cds-warning)' }} />
              Warn
            </span>
            <span style={{ display: 'inline-flex', alignItems: 'center', gap: 4 }}>
              <span style={{ width: 7, height: 7, borderRadius: 2, background: 'var(--cds-info)' }} />
              Info
            </span>
          </div>
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
          {isZoomed && onResetZoom && (
            <CdsButton
              variant="tinted"
              size="xs"
              icon={<ZoomOut size={14} aria-hidden="true" />}
              onClick={onResetZoom}
            >
              重置缩放
            </CdsButton>
          )}
          {onCollapse && (
            <SimpleTooltip title="收起时序分布（横向拖拽或点击柱桶可框选时段）">
              <CdsButton
                variant="ghost"
                size="xs"
                aria-label="收起时序分布图"
                icon={<ChevronUp size={14} aria-hidden="true" />}
                onClick={onCollapse}
                style={{ width: 'var(--cds-h-control--xs)', paddingInline: 0 }}
              />
            </SimpleTooltip>
          )}
        </div>
      </div>

      {loading && buckets.length === 0 ? (
        <SkeletonSweep height={56} />
      ) : buckets.length === 0 ? (
        <div
          style={{
            height: 56,
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'center',
            fontSize: 12,
            color: 'var(--cds-text-muted)',
          }}
        >
          当前时间窗与过滤条件下暂无时间分桶数据
        </div>
      ) : (
        <EChart option={option} height={56} onReady={handleReady} onEvents={chartEvents} />
      )}
    </div>
  )
}
