import { useMemo } from 'react'
import { ArrowLeftRight, BellRing, CircleCheck, Clock, Gauge, Globe, Server, Users } from 'lucide-react'
import type { EChartsOption } from 'echarts'
import type { NginxAnalyticsOverview } from '../../api/nginxAnalytics'
import { EChart } from '../../components/EChart'
import {
  CdsButton,
  Card,
  CardTitle,
  CdsKpiCard,
  EmptyState,
  ErrorState,
  SkeletonBlock,
} from '../../components/ui'
import {
  NGINX_SERIES_PALETTE,
  NGINX_STATUS_COLORS,
  formatAxisTimestamp,
  formatBps,
  formatBytes,
  formatCompactCount,
  formatLatencySec,
  formatPct,
  formatQps,
  normalizeEpochMs,
  type NginxAnalyticsSection,
} from './nginxAnalyticsModel'

export interface OverviewSectionProps {
  data: NginxAnalyticsOverview | null
  loading: boolean
  error: string | null
  onRetry: () => void
  onSelectStatus: (status: string) => void
  onNavigateSection: (sec: NginxAnalyticsSection) => void
}

const BUCKET_COLORS: Record<string, string> = {
  '<10ms': '#2fb344',
  '10~50ms': '#38bdf8',
  '50~200ms': '#2dd4bf',
  '200~500ms': '#e39e36',
  '500ms~1s': '#fb923c',
  '>=1s': '#f87171',
}

export function OverviewSection({
  data,
  loading,
  error,
  onRetry,
  onSelectStatus,
  onNavigateSection,
}: OverviewSectionProps) {
  const series = useMemo(() => data?.series ?? [], [data?.series])
  const kpi = data?.kpi
  const spanSec = useMemo(() => {
    if (data && data.end > data.start) return data.end - data.start
    if (series.length >= 2) {
      const t0 = normalizeEpochMs(series[0].t)
      const t1 = normalizeEpochMs(series[series.length - 1].t)
      return Math.max(60, Math.round((t1 - t0) / 1000))
    }
    return 3600
  }, [data, series])

  // 1. QPS 吞吐与并发 UV 双轴趋势
  const qpsUvOption = useMemo<EChartsOption>(() => {
    if (series.length === 0) return {}
    return {
      tooltip: {
        trigger: 'axis',
        axisPointer: { type: 'line' },
      },
      legend: {
        bottom: 0,
        itemWidth: 10,
        itemHeight: 6,
        textStyle: { fontSize: 11 },
      },
      grid: { top: 26, right: 50, bottom: 28, left: 60 },
      xAxis: {
        type: 'time',
        axisLabel: {
          fontSize: 11,
          formatter: (val: number) => formatAxisTimestamp(val, spanSec),
        },
      },
      yAxis: [
        {
          type: 'value',
          name: 'QPS (/s)',
          nameTextStyle: { fontSize: 11 },
          axisLabel: { fontSize: 11, formatter: (v: number) => `${formatQps(v)}/s` },
        },
        {
          type: 'value',
          name: 'UV',
          nameTextStyle: { fontSize: 11 },
          splitLine: { show: false },
          axisLabel: { fontSize: 11, formatter: (v: number) => formatCompactCount(v) },
        },
      ],
      series: [
        {
          name: 'QPS 吞吐',
          type: 'line',
          yAxisIndex: 0,
          showSymbol: false,
          sampling: 'lttb',
          itemStyle: { color: '#2dd4bf' },
          lineStyle: { width: 2, color: '#2dd4bf' },
          areaStyle: { color: '#2dd4bf', opacity: 0.14 },
          tooltip: {
            valueFormatter: (v) =>
              v == null || !Number.isFinite(Number(v)) ? '—' : `${formatQps(Number(v))} /s`,
          },
          data: series.map((pt) => [normalizeEpochMs(pt.t), Number(pt.qps.toFixed(3))]),
        },
        {
          name: '时间桶独立 UV',
          type: 'line',
          yAxisIndex: 1,
          showSymbol: false,
          sampling: 'lttb',
          itemStyle: { color: '#38bdf8' },
          lineStyle: { width: 1.6, type: 'dashed', color: '#38bdf8' },
          tooltip: {
            valueFormatter: (v) =>
              v == null || !Number.isFinite(Number(v)) ? '—' : formatCompactCount(Number(v)),
          },
          data: series.map((pt) => [normalizeEpochMs(pt.t), pt.uv]),
        },
      ],
    }
  }, [series, spanSec])

  // 2. 响应耗时分位（Avg / P50 / P95 / P99）与上游耗时趋势（毫秒展示）
  const latencyOption = useMemo<EChartsOption>(() => {
    if (series.length === 0) return {}
    const toMs = (sec: number) => Number((Math.max(0, sec || 0) * 1000).toFixed(2))
    return {
      tooltip: {
        trigger: 'axis',
        valueFormatter: (v) =>
          typeof v === 'number'
            ? v >= 1000
              ? `${(v / 1000).toFixed(2)} s`
              : `${v.toFixed(1)} ms`
            : String(v ?? ''),
      },
      legend: {
        bottom: 0,
        itemWidth: 10,
        itemHeight: 6,
        textStyle: { fontSize: 11 },
      },
      grid: { top: 26, right: 16, bottom: 28, left: 56 },
      xAxis: {
        type: 'time',
        axisLabel: {
          fontSize: 11,
          formatter: (val: number) => formatAxisTimestamp(val, spanSec),
        },
      },
      yAxis: {
        type: 'value',
        name: '延迟 (ms)',
        nameTextStyle: { fontSize: 11 },
        axisLabel: {
          fontSize: 11,
          formatter: (v: number) =>
            v >= 1000
              ? `${Number((v / 1000).toFixed(2))}s`
              : v > 0 && v < 10
                ? `${Number(v.toFixed(2))}ms`
                : `${Math.round(v)}ms`,
        },
      },
      series: [
        {
          name: 'P99',
          type: 'line',
          showSymbol: false,
          sampling: 'lttb',
          itemStyle: { color: '#f472b6' },
          lineStyle: { width: 1.6, color: '#f472b6' },
          markLine: {
            silent: true,
            symbol: 'none',
            label: {
              show: true,
              position: 'insideEndTop',
              formatter: '500 ms',
              fontSize: 11,
              color: '#f87171',
            },
            lineStyle: { color: '#f87171', type: 'dashed', width: 1.2 },
            data: [{ yAxis: 500 }],
          },
          data: series.map((pt) => [normalizeEpochMs(pt.t), toMs(pt.p99LatencySec)]),
        },
        {
          name: 'P95',
          type: 'line',
          showSymbol: false,
          sampling: 'lttb',
          itemStyle: { color: '#818cf8' },
          lineStyle: { width: 2, color: '#818cf8' },
          data: series.map((pt) => [normalizeEpochMs(pt.t), toMs(pt.p95LatencySec)]),
        },
        {
          name: 'Avg 均值',
          type: 'line',
          showSymbol: false,
          sampling: 'lttb',
          itemStyle: { color: '#38bdf8' },
          lineStyle: { width: 1.6, color: '#38bdf8' },
          data: series.map((pt) => [normalizeEpochMs(pt.t), toMs(pt.avgLatencySec)]),
        },
        {
          name: 'Upstream 上游均值',
          type: 'line',
          showSymbol: false,
          sampling: 'lttb',
          itemStyle: { color: '#2dd4bf' },
          lineStyle: { width: 1.5, type: 'dashed', color: '#2dd4bf' },
          data: series.map((pt) => [normalizeEpochMs(pt.t), toMs(pt.avgUpstreamSec)]),
        },
        {
          name: 'P50 中位',
          type: 'line',
          showSymbol: false,
          sampling: 'lttb',
          itemStyle: { color: '#94a3b8' },
          lineStyle: { width: 1.3, color: '#94a3b8' },
          data: series.map((pt) => [normalizeEpochMs(pt.t), toMs(pt.p50LatencySec)]),
        },
      ],
    }
  }, [series, spanSec])

  // 3. HTTP 状态码堆叠趋势（1xx ~ 5xx）
  const statusOption = useMemo<EChartsOption>(() => {
    if (series.length === 0) return {}
    const defs = [
      { key: 'c2xx' as const, name: '2xx 成功', color: NGINX_STATUS_COLORS.c2xx },
      { key: 'c3xx' as const, name: '3xx 重定向', color: NGINX_STATUS_COLORS.c3xx },
      { key: 'c4xx' as const, name: '4xx 客户端异常', color: NGINX_STATUS_COLORS.c4xx },
      { key: 'c5xx' as const, name: '5xx 服务端错误', color: NGINX_STATUS_COLORS.c5xx },
      { key: 'c1xx' as const, name: '1xx 信息', color: NGINX_STATUS_COLORS.c1xx },
    ]
    return {
      tooltip: { trigger: 'axis' },
      legend: {
        bottom: 0,
        itemWidth: 10,
        itemHeight: 6,
        textStyle: { fontSize: 11 },
      },
      grid: { top: 14, right: 16, bottom: 28, left: 52 },
      xAxis: {
        type: 'time',
        axisLabel: {
          fontSize: 11,
          formatter: (val: number) => formatAxisTimestamp(val, spanSec),
        },
      },
      yAxis: {
        type: 'value',
        axisLabel: { fontSize: 11, formatter: (v: number) => formatCompactCount(v) },
      },
      series: defs.map((d) => ({
        name: d.name,
        type: 'bar',
        stack: 'status',
        barMaxWidth: 14,
        itemStyle: { color: d.color },
        data: series.map((pt) => [normalizeEpochMs(pt.t), pt[d.key] ?? 0]),
      })),
    }
  }, [series, spanSec])

  // 4. 出入站带宽与 >500ms 慢请求占比趋势
  const bandwidthSlowOption = useMemo<EChartsOption>(() => {
    if (series.length === 0) return {}
    return {
      tooltip: {
        trigger: 'axis',
      },
      legend: {
        bottom: 0,
        itemWidth: 10,
        itemHeight: 6,
        textStyle: { fontSize: 11 },
      },
      grid: { top: 26, right: 54, bottom: 28, left: 68 },
      xAxis: {
        type: 'time',
        axisLabel: {
          fontSize: 11,
          formatter: (val: number) => formatAxisTimestamp(val, spanSec),
        },
      },
      yAxis: [
        {
          type: 'value',
          name: '带宽速率',
          nameTextStyle: { fontSize: 11 },
          axisLabel: { fontSize: 11, formatter: (v: number) => formatBps(v) },
        },
        {
          type: 'value',
          name: '慢请求率',
          nameTextStyle: { fontSize: 11 },
          min: 0,
          max: (val: { max: number }) => Math.max(5, Math.ceil(val.max * 1.2)),
          splitLine: { show: false },
          axisLabel: { fontSize: 11, formatter: (v: number) => `${v}%` },
        },
      ],
      series: [
        {
          name: '响应出站速率',
          type: 'line',
          yAxisIndex: 0,
          showSymbol: false,
          sampling: 'lttb',
          itemStyle: { color: '#38bdf8' },
          lineStyle: { width: 1.8, color: '#38bdf8' },
          areaStyle: { color: '#38bdf8', opacity: 0.12 },
          tooltip: { valueFormatter: (v) => formatBps(Number(v)) },
          data: series.map((pt) => [normalizeEpochMs(pt.t), Math.round(pt.outBps || 0)]),
        },
        {
          name: '请求入站速率',
          type: 'line',
          yAxisIndex: 0,
          showSymbol: false,
          sampling: 'lttb',
          itemStyle: { color: '#2dd4bf' },
          lineStyle: { width: 1.5, color: '#2dd4bf' },
          tooltip: { valueFormatter: (v) => formatBps(Number(v)) },
          data: series.map((pt) => [normalizeEpochMs(pt.t), Math.round(pt.inBps || 0)]),
        },
        {
          name: '>500ms 慢请求占比',
          type: 'line',
          yAxisIndex: 1,
          showSymbol: false,
          sampling: 'lttb',
          itemStyle: { color: '#e05252' },
          lineStyle: { width: 1.6, type: 'dashed', color: '#e05252' },
          tooltip: { valueFormatter: (v) => `${Number(v).toFixed(2)}%` },
          data: series.map((pt) => [normalizeEpochMs(pt.t), Number((pt.slowRatioPct || 0).toFixed(2))]),
        },
      ],
    }
  }, [series, spanSec])

  // 5. HTTP 请求方法环形图
  const methods = useMemo(() => data?.methods ?? [], [data?.methods])
  const methodsPieOption = useMemo<EChartsOption>(() => {
    if (methods.length === 0) return {}
    return {
      tooltip: {
        trigger: 'item',
        formatter: '{b}: {c} ({d}%)',
      },
      series: [
        {
          type: 'pie',
          radius: ['48%', '74%'],
          center: ['50%', '50%'],
          avoidLabelOverlap: true,
          label: { show: false },
          data: methods.map((m, i) => ({
            name: m.name || 'UNKNOWN',
            value: m.count,
            itemStyle: { color: NGINX_SERIES_PALETTE[i % NGINX_SERIES_PALETTE.length] },
          })),
        },
      ],
    }
  }, [methods])

  if (error && !data) {
    return <ErrorState message={error} retry={onRetry} />
  }

  if (loading && !data) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
        <div
          style={{
            display: 'grid',
            gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))',
            gap: 12,
          }}
        >
          {Array.from({ length: 8 }).map((_, idx) => (
            <CdsKpiCard key={idx} label="加载中" value="-" loading />
          ))}
        </div>
        <div
          style={{
            display: 'grid',
            gridTemplateColumns: 'repeat(auto-fit, minmax(min(100%, 440px), 1fr))',
            gap: 14,
          }}
        >
          {Array.from({ length: 4 }).map((_, idx) => (
            <Card key={idx} style={{ height: 280 }}>
              <SkeletonBlock rows={5} />
            </Card>
          ))}
        </div>
      </div>
    )
  }

  const latencyBuckets = data?.latencyBuckets ?? []
  const successColor =
    !kpi || kpi.totalPv === 0
      ? 'var(--cds-text-primary)'
      : kpi.successRate >= 99.9
        ? 'var(--cds-success)'
        : kpi.successRate >= 99
          ? 'var(--cds-warning)'
          : 'var(--cds-error)'

  const anomalyAccent =
    !kpi
      ? 'var(--cds-text-primary)'
      : kpi.count5xx > 0
        ? 'var(--cds-error)'
        : kpi.slowCount500ms > 0
          ? 'var(--cds-warning)'
          : 'var(--cds-success)'

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
      {/* 8 项核心 KPI 指标矩阵 */}
      <div
        style={{
          display: 'grid',
          gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))',
          gap: 12,
        }}
      >
        <CdsKpiCard
          label="总请求量 (PV)"
          icon={<Globe size={13} aria-hidden="true" />}
          value={formatCompactCount(kpi?.totalPv ?? 0)}
          sub={`2xx ${formatCompactCount(kpi?.count2xx ?? 0)}`}
          foot={`3xx 重定向 ${formatCompactCount(kpi?.count3xx ?? 0)}`}
        />

        <CdsKpiCard
          label="QPS 吞吐"
          icon={<Gauge size={13} aria-hidden="true" />}
          value={`${formatQps(kpi?.avgQps ?? 0)} /s`}
          sub={`峰值 ${formatQps(kpi?.peakQps ?? 0)} /s`}
          foot={`聚合步长 ${data?.stepSeconds || 60}s`}
        />

        <CdsKpiCard
          label="独立访客 (UV)"
          icon={<Users size={13} aria-hidden="true" />}
          accentColor="var(--cds-info)"
          value={formatCompactCount(kpi?.uniqueUv ?? 0)}
          sub={
            kpi && kpi.uniqueUv > 0
              ? `人均 ${(kpi.totalPv / kpi.uniqueUv).toFixed(1)} 次`
              : undefined
          }
          foot="点击查看访客 IP 与地域画像 ↗"
          onClick={() => onNavigateSection('clients')}
        />

        <CdsKpiCard
          label="请求成功率 (2xx/3xx)"
          icon={<CircleCheck size={13} aria-hidden="true" />}
          accentColor={successColor}
          value={kpi && kpi.totalPv > 0 ? formatPct(kpi.successRate, 2) : '—'}
          valueColor={kpi && kpi.totalPv > 0 && kpi.successRate < 99.9 ? successColor : undefined}
          foot={`4xx ${formatCompactCount(kpi?.count4xx ?? 0)} · 5xx ${formatCompactCount(kpi?.count5xx ?? 0)}`}
        />

        <CdsKpiCard
          label="响应延迟 P95"
          icon={<Clock size={13} aria-hidden="true" />}
          value={formatLatencySec(kpi?.p95LatencySec ?? 0)}
          sub={`P99 ${formatLatencySec(kpi?.p99LatencySec ?? 0)}`}
          foot={`均值 ${formatLatencySec(kpi?.avgLatencySec ?? 0)} · P50 ${formatLatencySec(kpi?.p50LatencySec ?? 0)}`}
        />

        <CdsKpiCard
          label="上游平均耗时"
          icon={<Server size={13} aria-hidden="true" />}
          value={formatLatencySec(kpi?.avgUpstreamSec ?? 0)}
          sub={
            kpi && kpi.avgLatencySec > 0
              ? `占总延迟 ${Math.min(100, Math.round((kpi.avgUpstreamSec / kpi.avgLatencySec) * 100))}%`
              : undefined
          }
          foot="点击对比网关与 Upstream 实例 ↗"
          onClick={() => onNavigateSection('upstreams')}
        />

        <CdsKpiCard
          label="响应出站总流量"
          icon={<ArrowLeftRight size={13} aria-hidden="true" />}
          value={formatBytes(kpi?.totalRespBytes ?? 0)}
          sub={`入站 ${formatBytes(kpi?.totalReqBytes ?? 0)}`}
          foot={`峰值出站速率 ${formatBps(kpi?.peakOutBps ?? 0)}`}
        />

        <CdsKpiCard
          label="5xx 与 >500ms 慢请求"
          icon={<BellRing size={13} aria-hidden="true" />}
          accentColor={anomalyAccent}
          value={formatCompactCount((kpi?.count5xx ?? 0) + (kpi?.slowCount500ms ?? 0))}
          valueColor={kpi && (kpi.count5xx > 0 || kpi.slowCount500ms > 0) ? anomalyAccent : undefined}
          sub={`5xx ${formatCompactCount(kpi?.count5xx ?? 0)}`}
          foot={`>500ms 慢请求 ${formatCompactCount(kpi?.slowCount500ms ?? 0)} · 点击排查 ↗`}
          onClick={() => onNavigateSection('uris')}
        />
      </div>

      {/* 四宫格联动时序图（共享 connectGroup="nginx-analytics" 十字准星联动） */}
      <div
        style={{
          display: 'grid',
          gridTemplateColumns: 'repeat(auto-fit, minmax(min(100%, 460px), 1fr))',
          gap: 14,
        }}
      >
        <Card>
          <CardTitle
            extra={
              <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                十字准星同步联动
              </span>
            }
          >
            QPS 吞吐与时间桶 UV 趋势
          </CardTitle>
          {series.length === 0 ? (
            <EmptyState variant="logs" title="当前筛选区间暂无流量数据" />
          ) : (
            <EChart option={qpsUvOption} height={240} connectGroup="nginx-analytics" />
          )}
        </Card>

        <Card>
          <CardTitle
            extra={
              <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                P50 / Avg / P95 / P99 / Upstream
              </span>
            }
          >
            响应延迟分位与后端上游耗时趋势
          </CardTitle>
          {series.length === 0 ? (
            <EmptyState variant="logs" title="当前筛选区间暂无延迟数据" />
          ) : (
            <EChart option={latencyOption} height={240} connectGroup="nginx-analytics" />
          )}
        </Card>

        <Card>
          <CardTitle
            extra={
              <div style={{ display: 'flex', gap: 6 }}>
                <CdsButton size="xs" variant="ghost" onClick={() => onSelectStatus('4xx')} style={{ fontSize: 11 }}>
                  仅看 4xx
                </CdsButton>
                <CdsButton size="xs" variant="ghost" onClick={() => onSelectStatus('5xx')} style={{ fontSize: 11 }}>
                  仅看 5xx
                </CdsButton>
              </div>
            }
          >
            HTTP 状态码分布堆叠趋势 (1xx ~ 5xx)
          </CardTitle>
          {series.length === 0 ? (
            <EmptyState variant="logs" title="当前筛选区间暂无状态码数据" />
          ) : (
            <EChart option={statusOption} height={240} connectGroup="nginx-analytics" />
          )}
        </Card>

        <Card>
          <CardTitle
            extra={
              <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                左轴带宽 · 右轴慢请求率
              </span>
            }
          >
            出入站带宽速率与 &gt;500ms 慢请求占比
          </CardTitle>
          {series.length === 0 ? (
            <EmptyState variant="logs" title="当前筛选区间暂无带宽数据" />
          ) : (
            <EChart option={bandwidthSlowOption} height={240} connectGroup="nginx-analytics" />
          )}
        </Card>
      </div>

      {/* 底部两栏：耗时 6 档分段分布 + HTTP 请求方法占比 */}
      <div
        style={{
          display: 'grid',
          gridTemplateColumns: 'repeat(auto-fit, minmax(min(100%, 440px), 1fr))',
          gap: 14,
        }}
      >
        <Card>
          <CardTitle
            extra={
              <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                6 档响应时间直方分布
              </span>
            }
          >
            响应耗时分段分布 (responsetime)
          </CardTitle>
          {latencyBuckets.length === 0 ? (
            <EmptyState variant="logs" title="暂无耗时分段统计" />
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
              {latencyBuckets.map((b) => {
                const barColor = BUCKET_COLORS[b.bucket] || 'var(--cds-interact)'
                const pctWidth = Math.min(100, Math.max(0, b.ratioPct || 0))
                return (
                  <div
                    key={b.bucket}
                    style={{
                      display: 'grid',
                      gridTemplateColumns: '92px 1fr 136px',
                      alignItems: 'center',
                      gap: 10,
                    }}
                  >
                    <span
                      className="tabular-nums"
                      style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-secondary)' }}
                    >
                      {b.bucket}
                    </span>
                    <div
                      style={{
                        height: 10,
                        borderRadius: 999,
                        background: 'var(--cds-alpha-2)',
                        overflow: 'hidden',
                      }}
                    >
                      <div
                        style={{
                          width: `${pctWidth}%`,
                          height: '100%',
                          borderRadius: 999,
                          background: barColor,
                          transition: 'width 0.24s ease',
                        }}
                      />
                    </div>
                    <div
                      className="tabular-nums"
                      style={{
                        fontSize: 12,
                        textAlign: 'right',
                        color: 'var(--cds-text-primary)',
                      }}
                    >
                      <span style={{ fontWeight: 600 }}>{formatPct(b.ratioPct, 1)}</span>
                      <span style={{ color: 'var(--cds-text-tertiary)', marginLeft: 6 }}>
                        ({formatCompactCount(b.count)})
                      </span>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </Card>

        <Card>
          <CardTitle
            extra={
              <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                共 {methods.length} 种 HTTP 方法
              </span>
            }
          >
            HTTP 请求方法占比 (request_method)
          </CardTitle>
          {methods.length === 0 ? (
            <EmptyState variant="logs" title="暂无请求方法统计" />
          ) : (
            <div
              style={{
                display: 'grid',
                gridTemplateColumns: 'minmax(160px, 200px) 1fr',
                alignItems: 'center',
                gap: 14,
              }}
            >
              <EChart option={methodsPieOption} height={190} />
              <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                {methods.slice(0, 7).map((m, idx) => (
                  <div
                    key={m.name}
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      justifyContent: 'space-between',
                      gap: 8,
                      fontSize: 12,
                    }}
                  >
                    <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
                      <span
                        style={{
                          width: 8,
                          height: 8,
                          borderRadius: 999,
                          background: NGINX_SERIES_PALETTE[idx % NGINX_SERIES_PALETTE.length],
                          flexShrink: 0,
                        }}
                      />
                      <span style={{ fontWeight: 500, color: 'var(--cds-text-primary)' }}>
                        {m.name || 'UNKNOWN'}
                      </span>
                    </div>
                    <div className="tabular-nums" style={{ color: 'var(--cds-text-secondary)' }}>
                      <span style={{ fontWeight: 600, color: 'var(--cds-text-primary)' }}>
                        {formatPct(m.ratioPct, 1)}
                      </span>
                      <span style={{ color: 'var(--cds-text-tertiary)', marginLeft: 6 }}>
                        {formatCompactCount(m.count)}
                      </span>
                    </div>
                  </div>
                ))}
              </div>
            </div>
          )}
        </Card>
      </div>
    </div>
  )
}
