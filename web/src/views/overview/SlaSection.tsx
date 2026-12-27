// 总览分区 2 · 业务 SLA。
//
// 回答「业务现在好不好」——这是集群资源指标回答不了的问题。
// 四个大数字来自服务端聚合（已带 5min 缓存），趋势与破线接口另拉两个接口；
// 三者都走 5 分钟档轮询：GetOverview 会对 ClickHouse raw 表发 4 个查询，
// 含 30 天错误预算窗口的全量扫描，按 30s 轮询会把 ClickHouse 压垮。
import { useMemo } from 'react'
import { Link } from 'react-router-dom'
import type { EChartsOption } from 'echarts'
import { useApp } from '../../context/AppContext'
import { useApi } from '../../hooks/useApi'
import { getMonitorInterfaces, getMonitorTrend } from '../../api/monitor'
import type { OverviewSlaStat, SectionEnvelope } from '../../api/types'
import { Card, CardTitle, EmptyState, ErrorState, Loading, Mono } from '../../components/ui'
import { EChart } from '../../components/EChart'
import { THRESHOLDS } from './thresholds'

/** 大数字块：数值 + 单位 + 说明 */
function Stat({ label, value, tone, hint }: { label: string; value: string; tone?: string; hint?: string }) {
  return (
    <div>
      <div style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-secondary)' }}>{label}</div>
      <div className="tabular-nums" style={{ marginTop: 6, fontSize: 24, fontWeight: 600, letterSpacing: '-0.03em', color: tone ?? 'var(--cds-text-primary)' }}>
        {value}
      </div>
      {hint && (
        <div className="tabular-nums" style={{ marginTop: 4, fontSize: 12, fontWeight: 400, color: 'var(--cds-text-tertiary)' }}>
          {hint}
        </div>
      )}
    </div>
  )
}

export function SlaSection({ sla, tick }: { sla: SectionEnvelope<OverviewSlaStat>; tick: number }) {
  const { resolvedTheme } = useApp()
  const isLight = resolvedTheme === 'light'
  const trend = useApi(() => getMonitorTrend('', '', '24h'), [tick])
  const ifaces = useApi(() => getMonitorInterfaces('', '24h'), [tick])

  const s = sla.data
  const availPct = s ? (s.availability > 0 && s.availability <= 1 ? s.availability * 100 : s.availability) : 0
  const budgetPct = s
    ? Math.abs(s.error_budget_remaining) <= 1 && s.availability <= 1
      ? s.error_budget_remaining * 100
      : s.error_budget_remaining
    : 0
  const latencyMs = s ? (s.latency_p95 > 0 && s.latency_p95 < 10 && s.availability <= 1 ? s.latency_p95 * 1000 : s.latency_p95) : 0

  const availTone = !s
    ? undefined
    : availPct < THRESHOLDS.slaBad
      ? 'var(--cds-error)'
      : availPct < THRESHOLDS.slaWarn
        ? 'var(--cds-warning)'
        : 'var(--cds-success)'

  const points = useMemo(() => trend.data ?? [], [trend.data])
  const qpsColor = isLight ? '#0d9488' : '#2dd4bf'
  const p95Color = isLight ? '#2563eb' : '#60a5fa'
  // QPS 与 P95 延迟同图：左右双轴（p.p95 后端单位为秒，转换为 ms）
  const trendOption = useMemo<EChartsOption>(
    () => ({
      grid: { left: 8, right: 8, top: 30, bottom: 8, containLabel: true },
      tooltip: { trigger: 'axis' },
      legend: { data: ['QPS', 'P95 延迟'], top: 0, textStyle: { fontSize: 11 } },
      xAxis: { type: 'category', boundaryGap: false, data: points.map((p) => p.time_bucket) },
      yAxis: [
        {
          type: 'value',
          name: 'QPS (/s)',
          nameTextStyle: { fontSize: 11 },
          axisLabel: {
            fontSize: 11,
            formatter: (v: number) => (v >= 1000 ? `${(v / 1000).toFixed(1)}k/s` : `${Number(v.toFixed(1))}/s`),
          },
        },
        {
          type: 'value',
          name: 'ms',
          nameTextStyle: { fontSize: 11 },
          splitLine: { show: false },
          axisLabel: {
            fontSize: 11,
            formatter: (v: number) =>
              v >= 1000
                ? `${Number((v / 1000).toFixed(2))}s`
                : v > 0 && v < 10
                  ? `${Number(v.toFixed(1))}ms`
                  : `${Math.round(v)}ms`,
          },
        },
      ],
      series: [
        {
          name: 'QPS',
          type: 'line',
          smooth: false,
          showSymbol: false,
          color: qpsColor,
          tooltip: {
            valueFormatter: (v) =>
              v == null || !Number.isFinite(Number(v))
                ? '—'
                : `${Number(v) >= 1000 ? `${(Number(v) / 1000).toFixed(2)}k` : Number(Number(v).toFixed(2))} /s`,
          },
          data: points.map((p) => p.qps),
        },
        {
          name: 'P95 延迟',
          type: 'line',
          yAxisIndex: 1,
          smooth: false,
          showSymbol: false,
          color: p95Color,
          tooltip: {
            valueFormatter: (v) => {
              if (v == null || !Number.isFinite(Number(v))) return '—'
              const n = Number(v)
              return n >= 1000 ? `${(n / 1000).toFixed(2)} s` : `${n > 0 && n < 10 ? Number(n.toFixed(2)) : Math.round(n)} ms`
            },
          },
          data: points.map((p) => Number((p.p95 * 1000).toFixed(2))),
        },
      ],
    }),
    [p95Color, points, qpsColor],
  )

  // 破线接口：后端已按 breach 标记，这里只取前 5 条
  const breached = (ifaces.data ?? []).filter((i) => i.breach).slice(0, 5)

  return (
    <div style={{ display: 'grid', gridTemplateColumns: '1fr 380px', gap: 16, marginBottom: 16 }}>
      <Card>
        <CardTitle
          extra={
            <Link to="/sla" style={{ fontSize: 12, color: 'var(--cds-interact-text)', fontWeight: 500 }}>
              SLA / SLO →
            </Link>
          }
        >
          业务 SLA · 最近 24 小时
        </CardTitle>
        {sla.error && !s ? (
          <EmptyState title="业务 SLA 暂不可用" hint={sla.error} />
        ) : !s ? (
          <Loading />
        ) : (
          <>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(4,1fr)', gap: 16, marginBottom: 14 }}>
              <Stat label="可用率" value={`${availPct.toFixed(3)}%`} tone={availTone} />
              <Stat
                label="错误预算剩余"
                value={`${budgetPct.toFixed(1)}%`}
                tone={budgetPct < 20 ? 'var(--cds-error)' : undefined}
                hint="30 天窗口"
              />
              <Stat
                label="燃烧率"
                value={`${s.burn_rate.toFixed(2)}x`}
                tone={s.burn_rate > 1 ? 'var(--cds-warning)' : undefined}
                hint={s.burn_rate > 1 ? '快于预算消耗' : '在预算内'}
              />
              <Stat label="P95 延迟" value={`${latencyMs.toFixed(0)} ms`} hint={`${s.total_requests} 次请求`} />
            </div>
            {trend.loading && !trend.data ? (
              <Loading />
            ) : trend.error && !trend.data ? (
              <ErrorState message={trend.error} />
            ) : points.length === 0 ? (
              <EmptyState title="暂无趋势数据" />
            ) : (
              <EChart option={trendOption} height={168} />
            )}
          </>
        )}
      </Card>

      <Card>
        <CardTitle
          extra={<span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 400 }}>可用率 / P95</span>}
        >
          破线接口
        </CardTitle>
        {ifaces.loading && !ifaces.data ? (
          <Loading />
        ) : ifaces.error && !ifaces.data ? (
          <ErrorState message={ifaces.error} />
        ) : ifaces.error && breached.length === 0 ? (
          <EmptyState title="破线状态未更新" hint={ifaces.error} />
        ) : !ifaces.error && breached.length === 0 ? (
          <EmptyState title="无接口破线" hint="全部接口的可用率均在各自 SLO 之上。" />
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 2, margin: '0 -6px' }}>
            {breached.map((i) => (
              <div
                key={`${i.domain}${i.path}`}
                style={{ display: 'flex', alignItems: 'center', gap: 10, padding: '9px 6px', borderRadius: 8 }}
              >
                <div style={{ flex: 1, minWidth: 0 }}>
                  <Mono
                    style={{
                      fontSize: 12,
                      fontWeight: 500,
                      color: 'var(--cds-text-primary)',
                      display: 'block',
                      whiteSpace: 'nowrap',
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                    }}
                  >
                    {i.path}
                  </Mono>
                  <Mono
                    style={{
                      fontSize: 11,
                      color: 'var(--cds-text-tertiary)',
                      fontWeight: 400,
                      display: 'block',
                      whiteSpace: 'nowrap',
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                      marginTop: 2,
                    }}
                  >
                    {i.domain}
                  </Mono>
                </div>
                <div className="tabular-nums" style={{ flex: 'none', textAlign: 'right' }}>
                  <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-error)' }}>
                    {(i.availability * 100).toFixed(2)}%
                  </div>
                  <div style={{ fontSize: 11, fontWeight: 400, color: 'var(--cds-text-tertiary)', marginTop: 2 }}>
                    {Math.round(i.latency_p95 * 1000)} ms
                  </div>
                </div>
              </div>
            ))}
          </div>
        )}
      </Card>
    </div>
  )
}
