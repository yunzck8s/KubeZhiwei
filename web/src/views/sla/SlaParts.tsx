// SLA 页面树共用的小组件。SummaryLine / LatencyMiniChart 逐字来自 Sla.tsx 原 270-317 行（不含 antd）；VerdictTag 取代原来散落 4 处的 antd Tag + Dot。
import type { CSSProperties } from 'react'
import type { TimeRange, TrendPoint } from '../../api/monitor'
import { EChart } from '../../components/EChart'
import { CdsMetaGrid, Dot, EmptyState, Mono } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { fmtLatencyAxisMs, fmtPointTime, QUANTILE_COLOR } from './slaFormat'

/** 「违约 / 达标」状态标签（原 antd Tag color=error|success + Dot） */
export function VerdictTag({ breach }: { breach: boolean }) {
  return (
    <Tag tone={breach ? 'error' : 'success'} icon={<Dot color={breach ? 'var(--cds-error)' : 'var(--cds-success)'} />}>
      {breach ? '违约' : '达标'}
    </Tag>
  )
}

/** 单行省略的等宽文字，悬停显示全文（取代 antd Tooltip 包 Mono + 手写 ellipsis 样式） */
export function EllipsisMono({ text, title, style }: { text: string; title?: string; style?: CSSProperties }) {
  return (
    <SimpleTooltip title={title ?? text}>
      <span className="block truncate">
        <Mono style={style}>{text}</Mono>
      </span>
    </SimpleTooltip>
  )
}

/** 详情抽屉里的指标格（两个抽屉原来各写一份相同的 CdsMetaGrid 映射） */
export function StatGrid({ stats }: { stats: { label: string; value: string; color: string }[] }) {
  return (
    <CdsMetaGrid
      columns={3}
      size="sm"
      style={{ marginBottom: 18 }}
      items={stats.map((s) => ({
        key: s.label,
        label: s.label,
        value: <span className="tabular-nums" style={{ fontSize: 14, fontWeight: 600, color: s.color }}>{s.value}</span>,
      }))}
    />
  )
}

export function SummaryLine({ text, time }: { text: string; time: string }) {
  return (
    <div>
      <div style={{ fontSize: 13, fontWeight: 600 }}>{text}</div>
      <Mono style={{ fontSize: 11, color: 'var(--cds-text-muted)', fontWeight: 500, marginTop: 2, display: 'block' }}>{time}</Mono>
    </div>
  )
}

export function LatencyMiniChart({ pts, range }: { pts: TrendPoint[]; range: TimeRange }) {
  const miniSeries = [
    { name: 'P99 线', color: QUANTILE_COLOR.p99, width: 2, data: pts.map((p) => p.p99 * 1000) },
    { name: 'P95 线', color: QUANTILE_COLOR.p95, width: 2, area: true, data: pts.map((p) => p.p95 * 1000) },
    { name: '平均延迟', color: QUANTILE_COLOR.avg, width: 1.5, data: pts.map((p) => (p.avg ?? p.p50) * 1000) },
  ]
  return (
    <div style={{ background: 'var(--cds-surface-3)', borderRadius: 8, padding: '14px 16px 4px', marginBottom: 18 }}>
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 10 }}>
        <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-tertiary)' }}>延迟趋势（{range}）</span>
        <div style={{ display: 'flex', alignItems: 'center', gap: 12, fontSize: 11, fontWeight: 400, color: 'var(--cds-text-tertiary)' }}>
          {miniSeries.map((s) => (
            <span key={s.name} style={{ display: 'inline-flex', alignItems: 'center', gap: 5 }}>
              <span style={{ width: 14, height: 3, borderRadius: 2, background: s.color }} />{s.name}
            </span>
          ))}
        </div>
      </div>
      {pts.length === 0 ? (
        <EmptyState title="窗口内无数据" />
      ) : (
        <EChart
          height={180}
          option={{
            grid: { left: 8, right: 12, top: 12, bottom: 4, containLabel: true },
            tooltip: { trigger: 'axis', valueFormatter: (v) => (v == null || !Number.isFinite(Number(v)) ? '—' : fmtLatencyAxisMs(Number(v))) },
            xAxis: { type: 'category', data: pts.map((p) => fmtPointTime(p.timestamp, range)) },
            yAxis: { type: 'value', axisLabel: { formatter: (v: number) => fmtLatencyAxisMs(v) } },
            series: miniSeries.map((s) => ({
              name: s.name, type: 'line' as const, smooth: false, showSymbol: false, data: s.data,
              lineStyle: { color: s.color, width: s.width }, itemStyle: { color: s.color },
              ...(s.area ? { areaStyle: { color: s.color, opacity: 0.14 } } : {}),
            })),
          }}
        />
      )}
    </div>
  )
}
