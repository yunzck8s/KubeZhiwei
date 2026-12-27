import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { CircleCheck, FileSearch } from 'lucide-react'
import type { EChartsOption } from 'echarts'
import type {
  CorootAuditCheck,
  CorootChart,
  CorootChartGroup,
  CorootLogPattern,
  CorootReportWidget,
  CorootTableRow,
  CorootTableWidget,
  CorootTraceHeatmap,
} from '../../api/coroot'
import { EChart } from '../../components/EChart'
import { Card, CardTitle, CdsButton, CodeBlock, Dot, EmptyState, Mono, SegmentedControl } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { paginateClient } from '../../lib/clientPaging'
import { ApmPagerFooter } from './ApmPagerFooter'
import { buildWorkloadLogsHref } from './apmModel'
import type { ApmTimePreset } from './apmModel'
import { corootStatusColor, corootStatusDotKind, corootStatusLabel, corootStatusTint } from './apmStatus'

// ECharts Canvas 调色板（DESIGN.md §1.1 豁免：Canvas 不支持 CSS var()，采用同源暖灰/语义色常量）
const SERIES_PALETTE = [
  '#d97757',
  '#60a5fa',
  '#3fb950',
  '#e39e36',
  '#a78bfa',
  '#38bdf8',
  '#f87171',
  '#fbbf24',
]

const COROOT_NAMED_COLOR: Record<string, string> = {
  red: '#f87171',
  error: '#f87171',
  critical: '#f87171',
  orange: '#e39e36',
  amber: '#e39e36',
  warning: '#e39e36',
  yellow: '#fbbf24',
  green: '#3fb950',
  ok: '#3fb950',
  blue: '#60a5fa',
  cyan: '#38bdf8',
  purple: '#a78bfa',
  grey: '#9c9a92',
  gray: '#9c9a92',
}

function resolveSeriesColor(rawColor: string | undefined, idx: number): string {
  if (rawColor) {
    const trimmed = rawColor.trim()
    if (trimmed.startsWith('#') || trimmed.startsWith('rgb')) return trimmed
    const mapped = COROOT_NAMED_COLOR[trimmed.toLowerCase()]
    if (mapped) return mapped
  }
  return SERIES_PALETTE[idx % SERIES_PALETTE.length]
}

function formatAxisTime(tsMs: number, spanMs: number): string {
  const d = new Date(tsMs)
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  if (spanMs > 24 * 3600 * 1000) {
    return `${d.getMonth() + 1}/${d.getDate()} ${hh}:${mm}`
  }
  return `${hh}:${mm}`
}

function formatTooltipValue(val: unknown): string {
  if (typeof val !== 'number' || !Number.isFinite(val)) return '-'
  const abs = Math.abs(val)
  if (abs === 0) return '0'
  if (abs < 0.01) return val.toExponential(2)
  if (abs < 10) return val.toFixed(3).replace(/\.?0+$/, '')
  if (abs < 1000) return val.toFixed(2).replace(/\.?0+$/, '')
  return val.toFixed(1).replace(/\.0$/, '')
}

export function AuditChecksGrid({ checks }: { checks?: CorootAuditCheck[] | null }) {
  const safeChecks = checks ?? []
  if (safeChecks.length === 0) return null
  return (
    <Card style={{ marginBottom: 14 }}>
      <CardTitle
        extra={
          <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
            共 {safeChecks.length} 项自动巡检规则
          </span>
        }
      >
        SLO 与自动巡检断言
      </CardTitle>
      <div
        style={{
          display: 'grid',
          gridTemplateColumns: 'repeat(auto-fit, minmax(260px, 1fr))',
          gap: 10,
        }}
      >
        {safeChecks.map((chk) => {
          const isAlert = chk.status === 'critical' || chk.status === 'warning'
          return (
            <div
              key={chk.id}
              style={{
                padding: '10px 12px',
                borderRadius: 'var(--cds-radius, 8px)',
                background: isAlert ? corootStatusTint(chk.status) : 'var(--cds-surface-3)',
                display: 'flex',
                flexDirection: 'column',
                gap: 4,
              }}
            >
              <div className="flex items-center justify-between gap-2">
                <div className="flex min-w-0 items-center gap-1.5">
                  {chk.status === 'ok' ? (
                    <CircleCheck size={13} aria-hidden="true" className="shrink-0" style={{ color: 'var(--cds-success)' }} />
                  ) : (
                    <Dot kind={corootStatusDotKind(chk.status)} pulse={chk.status === 'critical'} />
                  )}
                  <span
                    className="line-clamp-1"
                    style={{
                      fontSize: 13,
                      fontWeight: 550,
                      color: 'var(--cds-text-primary)',
                    }}
                  >
                    {chk.title || chk.id}
                  </span>
                </div>
                <span
                  style={{
                    fontSize: 11,
                    fontWeight: 600,
                    color: corootStatusColor(chk.status),
                    flexShrink: 0,
                  }}
                >
                  {corootStatusLabel(chk.status)}
                </span>
              </div>
              <div style={{ fontSize: 12, color: 'var(--cds-text-secondary)', lineHeight: 1.5 }}>
                {chk.message || '所有受检实例指标均在健康阈值范围内'}
              </div>
              {chk.threshold > 0 && (
                <div className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                  阈值上限：{chk.threshold}
                  {chk.unit ? ` ${chk.unit}` : ''}
                </div>
              )}
            </div>
          )
        })}
      </div>
    </Card>
  )
}

function CorootLineChartView({
  chart,
  connectGroup,
}: {
  chart: CorootChart
  connectGroup?: string
}) {
  const ts = useMemo(() => chart.timestampsMs ?? [], [chart.timestampsMs])
  const series = useMemo(() => chart.series ?? [], [chart.series])
  const option = useMemo<EChartsOption>(() => {
    const spanMs = ts.length >= 2 ? ts[ts.length - 1] - ts[0] : 3600_000
    const labels = ts.map((t) => formatAxisTime(t, spanMs))

    return {
      animation: false,
      grid: { top: 14, right: 14, bottom: series.length > 1 ? 42 : 24, left: 48 },
      tooltip: {
        trigger: 'axis',
        confine: true,
        valueFormatter: (v) => formatTooltipValue(v),
      },
      legend:
        series.length > 1
          ? {
              bottom: 0,
              type: 'scroll',
              icon: 'circle',
              itemWidth: 8,
              itemHeight: 8,
              textStyle: { fontSize: 11 },
            }
          : undefined,
      xAxis: {
        type: 'category',
        boundaryGap: false,
        data: labels,
        axisLabel: { fontSize: 11, hideOverlap: true },
      },
      yAxis: {
        type: 'value',
        splitNumber: 4,
        axisLabel: {
          fontSize: 11,
          formatter: (v: number) => formatTooltipValue(v),
        },
      },
      series: series.map((s, idx) => {
        const col = resolveSeriesColor(s.color, idx)
        return {
          name: s.title || s.name || `series-${idx + 1}`,
          type: 'line' as const,
          smooth: 0.2,
          showSymbol: false,
          stack: chart.stacked ? 'total' : undefined,
          lineStyle: { width: 1.6, color: col },
          itemStyle: { color: col },
          areaStyle: s.fill || chart.stacked ? { opacity: chart.stacked ? 0.32 : 0.14, color: col } : undefined,
          data: s.data ?? [],
        }
      }),
    }
  }, [chart.stacked, series, ts])

  if (series.length === 0 || ts.length === 0) {
    return <EmptyState variant="workload" title="当前窗口暂无时序采样点" />
  }
  return <EChart option={option} height={220} connectGroup={connectGroup} />
}

function CorootChartGroupView({
  group,
  connectGroup,
}: {
  group: CorootChartGroup
  connectGroup?: string
}) {
  const [selectedIdx, setSelectedIdx] = useState(0)
  const charts = group.charts ?? []
  const safeIdx = selectedIdx < charts.length ? selectedIdx : 0
  const activeChart = charts[safeIdx]

  return (
    <Card>
      <CardTitle
        extra={
          charts.length > 1 ? (
            <SegmentedControl<number>
              size="sm"
              value={safeIdx}
              onChange={(val) => setSelectedIdx(val)}
              options={charts.slice(0, 5).map((c, idx) => ({
                value: idx,
                label: c.title || `视图 ${idx + 1}`,
              }))}
            />
          ) : undefined
        }
      >
        {group.title || activeChart?.title || '指标组'}
      </CardTitle>
      {activeChart ? (
        <CorootLineChartView chart={activeChart} connectGroup={connectGroup} />
      ) : (
        <EmptyState variant="workload" title="暂无图表数据" />
      )}
    </Card>
  )
}

function MiniHeatmapWidgetView({ heatmap }: { heatmap: CorootTraceHeatmap }) {
  const buckets = useMemo(() => heatmap.buckets ?? [], [heatmap.buckets])
  const option = useMemo<EChartsOption>(() => {
    const ts = heatmap.timestampsMs ?? []
    const spanMs = ts.length >= 2 ? ts[ts.length - 1] - ts[0] : 3600_000
    const xLabels = ts.map((t) => formatAxisTime(t, spanMs))
    const yLabels = buckets.map((b) => b.title || b.name)

    const points: Array<[number, number, number]> = []
    let maxVal = 1
    buckets.forEach((b, yIdx) => {
      ;(b.counts ?? []).forEach((cnt, xIdx) => {
        if (cnt > 0) {
          if (cnt > maxVal) maxVal = cnt
          points.push([xIdx, yIdx, cnt])
        }
      })
    })

    return {
      animation: false,
      grid: { top: 12, right: 18, bottom: 26, left: 64 },
      tooltip: {
        position: 'top',
        formatter: (params: unknown) => {
          const p = params as { data?: [number, number, number] }
          if (!p?.data) return ''
          const [xIdx, yIdx, val] = p.data
          return `${xLabels[xIdx] ?? ''}<br/>延迟区间 ${yLabels[yIdx] ?? ''}: <b>${formatTooltipValue(val)}</b> req/s`
        },
      },
      xAxis: { type: 'category', data: xLabels, axisLabel: { fontSize: 11, hideOverlap: true } },
      yAxis: { type: 'category', data: yLabels, axisLabel: { fontSize: 11 } },
      visualMap: {
        min: 0,
        max: maxVal,
        show: false,
        inRange: {
          color: ['rgba(217, 119, 87, 0.14)', '#e39e36', '#d97757', '#f87171'],
        },
      },
      series: [
        {
          type: 'heatmap',
          data: points,
          progressive: 0,
        },
      ],
    }
  }, [buckets, heatmap.timestampsMs])

  return (
    <Card>
      <CardTitle>{heatmap.title || '延迟分布热力图'}</CardTitle>
      {buckets.length === 0 ? (
        <EmptyState variant="workload" title="暂无热力分布数据" />
      ) : (
        <EChart option={option} height={220} />
      )}
    </Card>
  )
}

const TABLE_PAGE_SIZE = 15

function CorootTableWidgetView({
  table,
  title,
  timePreset,
}: {
  table: CorootTableWidget
  title?: string
  timePreset: ApmTimePreset
}) {
  const navigate = useNavigate()
  const header = useMemo(() => table.header ?? [], [table.header])
  const rows = useMemo(() => table.rows ?? [], [table.rows])
  const [page, setPage] = useState(1)
  const columns: DataColumn<CorootTableRow>[] = useMemo(
    () =>
      header.map((hdr, colIdx) => ({
        title: hdr || `列 ${colIdx + 1}`,
        key: `col-${colIdx}`,
        render: (_: unknown, row: CorootTableRow) => {
          const cell = row.cells?.[colIdx]
          if (!cell) return <span style={{ color: 'var(--cds-text-muted)' }}>—</span>
          const content = (
            <div className="flex min-w-0 items-center gap-1.5">
              {cell.status && cell.status !== 'unknown' && (
                <Dot kind={corootStatusDotKind(cell.status)} />
              )}
              <Mono
                style={{
                  fontSize: 12,
                  color: cell.appId ? 'var(--cds-interact)' : 'var(--cds-text-primary)',
                  cursor: cell.appId ? 'pointer' : undefined,
                }}
              >
                {cell.text || '—'}
                {cell.unit ? ` ${cell.unit}` : ''}
              </Mono>
            </div>
          )
          if (cell.appId) {
            return (
              <span
                onClick={() =>
                  navigate(
                    `/apm/applications/${encodeURIComponent(cell.appId!)}?from=${encodeURIComponent(timePreset)}`,
                  )
                }
              >
                {content}
              </span>
            )
          }
          return content
        },
      })),
    [header, navigate, timePreset],
  )
  const paged = paginateClient(rows, page, TABLE_PAGE_SIZE)

  return (
    <Card pad="0">
      {title && (
        <div style={{ padding: '14px 16px 0' }}>
          <CardTitle>{title}</CardTitle>
        </div>
      )}
      <DataTable<CorootTableRow>
        rowKey="id"
        size="small"
        columns={columns}
        data={paged.items}
        pagination={false}
        scroll={{ x: 'max-content' }}
      />
      {rows.length > TABLE_PAGE_SIZE && (
        <ApmPagerFooter current={paged.page} pageSize={TABLE_PAGE_SIZE} total={rows.length} onChange={(next) => setPage(next)} />
      )}
    </Card>
  )
}

function LogPatternsWidgetView({
  patterns,
  namespace,
  appName,
}: {
  patterns?: CorootLogPattern[] | null
  namespace?: string
  appName: string
}) {
  const navigate = useNavigate()
  const safePatterns = patterns ?? []
  if (safePatterns.length === 0) {
    return (
      <Card>
        <CardTitle>日志聚类模式</CardTitle>
        <EmptyState variant="logs" title="当前时间窗口未捕获异常或高频日志模式" />
      </Card>
    )
  }

  return (
    <Card>
      <CardTitle
        extra={
          namespace && namespace !== '_' ? (
            <CdsButton
              size="sm"
              variant="secondary"
              icon={<FileSearch size="1em" aria-hidden="true" />}
              onClick={() => {
                const href = buildWorkloadLogsHref({ namespace, app: appName })
                if (href) navigate(href)
              }}
            >
              前往日志中心深潜
            </CdsButton>
          ) : undefined
        }
      >
        智能日志异常聚类 ({safePatterns.length})
      </CardTitle>
      <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
        {safePatterns.slice(0, 20).map((pat, idx) => {
          const sev = (pat.severity ?? '').toLowerCase()
          const isErr = sev.includes('err') || sev.includes('fatal') || sev.includes('crit')
          const isWarn = sev.includes('warn')
          return (
            <div
              key={idx}
              style={{
                padding: '10px 12px',
                borderRadius: 'var(--cds-radius, 8px)',
                background: 'var(--cds-surface-3)',
                display: 'flex',
                flexDirection: 'column',
                gap: 8,
              }}
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <Badge tone={isErr ? 'error' : isWarn ? 'warning' : 'neutral'}>{pat.severity || 'LOG'}</Badge>
                  <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
                    累计命中 <b>{pat.sum || pat.messages}</b> 条
                  </span>
                </div>
              </div>
              {pat.sample && <CodeBlock code={pat.sample} language="log" maxHeight={140} />}
            </div>
          )
        })}
      </div>
    </Card>
  )
}

export function ReportWidgetsSection({
  widgets,
  reportName,
  namespace,
  appName,
  timePreset,
}: {
  widgets?: CorootReportWidget[] | null
  reportName: string
  namespace?: string
  appName: string
  timePreset: ApmTimePreset
}) {
  const safeWidgets = widgets ?? []
  if (safeWidgets.length === 0) {
    return (
      <Card>
        <EmptyState
          variant="workload"
          title={`当前 ${reportName} 报告暂无可视化图表`}
          hint="在所选时间窗口内未采集到相关时序指标，可扩大时间范围后重试。"
        />
      </Card>
    )
  }

  const syncGroup = `apm-report-${reportName}`

  return (
    <div
      style={{
        display: 'grid',
        gridTemplateColumns: 'repeat(12, minmax(0, 1fr))',
        gap: 14,
      }}
    >
      {safeWidgets.map((w, idx) => {
        const isHalf =
          w.width === '50%' ||
          ((w.kind === 'chart' || w.kind === 'chart_group') && safeWidgets.length > 1 && w.width !== '100%')
        const colSpan = isHalf ? 'span 6' : 'span 12'

        return (
          <div
            key={idx}
            style={{
              gridColumn: colSpan,
              minWidth: 0,
            }}
          >
            {w.kind === 'chart' && w.chart && (
              <Card>
                <CardTitle>{w.chart.title || w.title || '时序指标'}</CardTitle>
                <CorootLineChartView chart={w.chart} connectGroup={syncGroup} />
              </Card>
            )}
            {w.kind === 'chart_group' && w.chartGroup && (
              <CorootChartGroupView group={w.chartGroup} connectGroup={syncGroup} />
            )}
            {w.kind === 'heatmap' && w.heatmap && <MiniHeatmapWidgetView heatmap={w.heatmap} />}
            {w.kind === 'table' && w.table && (
              <CorootTableWidgetView table={w.table} title={w.title} timePreset={timePreset} />
            )}
            {w.kind === 'log_patterns' && w.logPatterns && (
              <LogPatternsWidgetView
                patterns={w.logPatterns}
                namespace={namespace}
                appName={appName}
              />
            )}
          </div>
        )
      })}
    </div>
  )
}
