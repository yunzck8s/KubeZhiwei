import { useMemo } from 'react'
import { Crosshair } from 'lucide-react'
import type { EChartsOption } from 'echarts'
import type {
  GatewayNodeSeries,
  NginxAnalyticsUpstreams,
  UpstreamNodeSeries,
} from '../../api/nginxAnalytics'
import { EChart } from '../../components/EChart'
import {
  CdsButton,
  Card,
  CardTitle,
  EmptyState,
  ErrorState,
  Mono,
  SkeletonBlock,
} from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import {
  NGINX_SERIES_PALETTE,
  formatAxisTimestamp,
  formatCompactCount,
  formatLatencySec,
  formatPct,
  formatQps,
  isDrillableDimensionValue,
  normalizeEpochMs,
} from './nginxAnalyticsModel'

export interface UpstreamsSectionProps {
  data: NginxAnalyticsUpstreams | null
  loading: boolean
  error: string | null
  activeServerIp: string
  onRetry: () => void
  onSelectServerIp: (ip: string) => void
}

function buildMultiNodeChartOption(
  timestamps: number[],
  nodes: Array<{ name: string; values: readonly (number | null | undefined)[] }>,
  mode: 'qps' | 'share' | 'latency',
  spanSec: number,
): EChartsOption {
  const activeNodes = nodes.filter((n) => (n.values ?? []).length > 0)
  if (timestamps.length === 0 || activeNodes.length === 0) return {}

  const epochMsList = timestamps.map((t) => normalizeEpochMs(t))
  const isStackedShare = mode === 'share'

  return {
    tooltip: {
      trigger: 'axis',
      valueFormatter: (v) => {
        if (v == null || !Number.isFinite(Number(v))) return '—'
        const num = Number(v)
        if (mode === 'qps') return `${formatQps(num)} /s`
        if (mode === 'share') return `${num.toFixed(1)}%`
        return num >= 1000 ? `${(num / 1000).toFixed(2)} s` : `${num.toFixed(1)} ms`
      },
    },
    legend: {
      bottom: 0,
      type: 'scroll',
      itemWidth: 10,
      itemHeight: 6,
      textStyle: { fontSize: 11 },
    },
    grid: { top: mode === 'qps' ? 26 : 14, right: 16, bottom: 30, left: mode === 'qps' ? 60 : 54 },
    xAxis: {
      type: 'time',
      axisLabel: {
        fontSize: 11,
        formatter: (val: number) => formatAxisTimestamp(val, spanSec),
      },
    },
    yAxis: {
      type: 'value',
      name: mode === 'qps' ? 'QPS (/s)' : undefined,
      nameTextStyle: { fontSize: 11 },
      min: 0,
      max: isStackedShare ? 100 : undefined,
      axisLabel: {
        fontSize: 11,
        formatter: (val: number) => {
          if (mode === 'qps') return `${formatQps(val)}/s`
          if (mode === 'share') return `${Math.round(val)}%`
          return val >= 1000
            ? `${Number((val / 1000).toFixed(2))}s`
            : val > 0 && val < 10
              ? `${Number(val.toFixed(2))}ms`
              : `${Math.round(val)}ms`
        },
      },
    },
    series: activeNodes.map((node, idx) => {
      const color = NGINX_SERIES_PALETTE[idx % NGINX_SERIES_PALETTE.length]
      return {
        name: node.name,
        type: 'line',
        stack: isStackedShare ? 'share' : undefined,
        connectNulls: false,
        showSymbol: false,
        sampling: 'lttb',
        itemStyle: { color },
        lineStyle: { width: 1.7, color },
        areaStyle: isStackedShare ? { color, opacity: 0.24 } : undefined,
        data: epochMsList.map((ms, i) => {
          const raw = node.values[i]
          if (raw == null || !Number.isFinite(raw)) return [ms, null]
          const val = mode === 'latency' ? Number((raw * 1000).toFixed(2)) : Number(raw.toFixed(3))
          return [ms, val]
        }),
      }
    }),
  }
}

export function UpstreamsSection({
  data,
  loading,
  error,
  activeServerIp,
  onRetry,
  onSelectServerIp,
}: UpstreamsSectionProps) {
  const timestamps = useMemo(() => data?.timestamps ?? [], [data?.timestamps])
  const gateways = useMemo(() => data?.gateways ?? [], [data?.gateways])
  const upstreams = useMemo(() => data?.upstreams ?? [], [data?.upstreams])

  const spanSec = useMemo(() => {
    if (timestamps.length >= 2) {
      const t0 = normalizeEpochMs(timestamps[0])
      const t1 = normalizeEpochMs(timestamps[timestamps.length - 1])
      return Math.max(60, Math.round((t1 - t0) / 1000))
    }
    return 3600
  }, [timestamps])

  const gwQpsOption = useMemo(
    () =>
      buildMultiNodeChartOption(
        timestamps,
        gateways.map((g) => ({ name: g.name, values: g.qpsSeries ?? [] })),
        'qps',
        spanSec,
      ),
    [timestamps, gateways, spanSec],
  )

  const gwShareOption = useMemo(
    () =>
      buildMultiNodeChartOption(
        timestamps,
        gateways.map((g) => ({ name: g.name, values: g.sharePctSeries ?? [] })),
        'share',
        spanSec,
      ),
    [timestamps, gateways, spanSec],
  )

  const gwLatencyOption = useMemo(
    () =>
      buildMultiNodeChartOption(
        timestamps,
        gateways.map((g) => ({ name: g.name, values: g.latencySeries ?? [] })),
        'latency',
        spanSec,
      ),
    [timestamps, gateways, spanSec],
  )

  const upQpsOption = useMemo(
    () =>
      buildMultiNodeChartOption(
        timestamps,
        upstreams.map((u) => ({ name: u.name, values: u.qpsSeries ?? [] })),
        'qps',
        spanSec,
      ),
    [timestamps, upstreams, spanSec],
  )

  const upShareOption = useMemo(
    () =>
      buildMultiNodeChartOption(
        timestamps,
        upstreams.map((u) => ({ name: u.name, values: u.sharePctSeries ?? [] })),
        'share',
        spanSec,
      ),
    [timestamps, upstreams, spanSec],
  )

  const upLatencyOption = useMemo(
    () =>
      buildMultiNodeChartOption(
        timestamps,
        upstreams.map((u) => ({ name: u.name, values: u.latencySeries ?? [] })),
        'latency',
        spanSec,
      ),
    [timestamps, upstreams, spanSec],
  )

  const gatewayColumns = useMemo<DataColumn<GatewayNodeSeries>[]>(
    () => [
      {
        title: '网关节点 (server_ip)',
        key: 'name',
        width: 200,
        render: (_, row) => (
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Mono className="font-semibold" style={{ fontSize: 12 }}>{row.name}</Mono>
            {activeServerIp === row.name && (
              <Tag tone="warning" size="sm">
                当前筛选
              </Tag>
            )}
          </div>
        ),
      },
      {
        title: '请求量 (PV)',
        key: 'totalPv',
        align: 'right',
        width: 120,
        render: (_, row) => <span className="tabular-nums">{formatCompactCount(row.totalPv)}</span>,
      },
      {
        title: '接入负载占比',
        key: 'ratioPct',
        width: 190,
        render: (_, row) => (
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <div
              style={{
                flex: 1,
                height: 8,
                borderRadius: 999,
                background: 'var(--cds-alpha-2)',
                overflow: 'hidden',
                minWidth: 70,
              }}
            >
              <div
                style={{
                  width: `${Math.min(100, Math.max(0, row.ratioPct || 0))}%`,
                  height: '100%',
                  borderRadius: 999,
                  background: 'var(--cds-interact)',
                }}
              />
            </div>
            <span className="tabular-nums" style={{ width: 54, textAlign: 'right', fontSize: 12 }}>
              {formatPct(row.ratioPct, 1)}
            </span>
          </div>
        ),
      },
      {
        title: '平均响应耗时',
        key: 'avgLatencySec',
        align: 'right',
        width: 120,
        render: (_, row) => <span className="tabular-nums">{formatLatencySec(row.avgLatencySec)}</span>,
      },
      {
        title: 'P95 响应耗时',
        key: 'p95LatencySec',
        align: 'right',
        width: 120,
        render: (_, row) => (
          <span
            className="tabular-nums font-medium"
            style={{
              color: row.p95LatencySec >= 1 ? 'var(--cds-error)' : row.p95LatencySec >= 0.5 ? 'var(--cds-warning)' : undefined,
            }}
          >
            {formatLatencySec(row.p95LatencySec)}
          </span>
        ),
      },
      {
        title: '5xx 错误数',
        key: 'count5xx',
        align: 'right',
        width: 110,
        render: (_, row) => (
          <span
            className="tabular-nums"
            style={{ color: row.count5xx > 0 ? 'var(--cds-error)' : 'var(--cds-text-tertiary)' }}
          >
            {formatCompactCount(row.count5xx)}
          </span>
        ),
      },
      {
        title: '5xx 错误率',
        key: 'error5xxPct',
        align: 'right',
        width: 110,
        render: (_, row) => (
          <span
            className={row.error5xxPct > 0 ? 'tabular-nums font-semibold' : 'tabular-nums'}
            style={{
              color: row.error5xxPct >= 1 ? 'var(--cds-error)' : row.error5xxPct > 0 ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)',
            }}
          >
            {formatPct(row.error5xxPct, 2)}
          </span>
        ),
      },
      {
        title: '操作',
        key: 'action',
        align: 'right',
        width: 124,
        render: (_, row) => {
          if (!isDrillableDimensionValue(row.name)) {
            return <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>—</span>
          }
          return (
            // xs 按钮（24px）高于一行正文：放进 1lh 高的容器，上下各溢出 2px 而不撑高表格行
            <span className="inline-flex h-[1lh] items-center align-top">
              <CdsButton
                size="xs"
                variant={activeServerIp === row.name ? 'primary' : 'ghost'}
                icon={<Crosshair size="1em" aria-hidden="true" />}
                onClick={(e) => {
                  e.stopPropagation()
                  onSelectServerIp(activeServerIp === row.name ? '' : row.name)
                }}
              >
                {activeServerIp === row.name ? '取消下钻' : '下钻此节点'}
              </CdsButton>
            </span>
          )
        },
      },
    ],
    [activeServerIp, onSelectServerIp],
  )

  const upstreamColumns = useMemo<DataColumn<UpstreamNodeSeries>[]>(
    () => [
      {
        title: '后端上游实例 (upstreamhost)',
        key: 'name',
        width: 240,
        render: (_, row) => {
          const isDirect = row.name === '(本地直响)'
          return (
            <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
              <Mono className="font-medium" style={{ fontSize: 12 }}>{row.name}</Mono>
              {isDirect && (
                <Tag size="sm">Nginx 本地直返</Tag>
              )}
            </div>
          )
        },
      },
      {
        title: '转发请求量',
        key: 'totalPv',
        align: 'right',
        width: 120,
        render: (_, row) => <span className="tabular-nums">{formatCompactCount(row.totalPv)}</span>,
      },
      {
        title: '上游负载占比',
        key: 'ratioPct',
        width: 180,
        render: (_, row) => (
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <div
              style={{
                flex: 1,
                height: 8,
                borderRadius: 999,
                background: 'var(--cds-alpha-2)',
                overflow: 'hidden',
                minWidth: 64,
              }}
            >
              <div
                style={{
                  width: `${Math.min(100, Math.max(0, row.ratioPct || 0))}%`,
                  height: '100%',
                  borderRadius: 999,
                  background: 'var(--cds-info)',
                }}
              />
            </div>
            <span className="tabular-nums" style={{ width: 54, textAlign: 'right', fontSize: 12 }}>
              {formatPct(row.ratioPct, 1)}
            </span>
          </div>
        ),
      },
      {
        title: '上游均值耗时',
        key: 'avgUpstreamSec',
        align: 'right',
        width: 120,
        render: (_, row) => <span className="tabular-nums">{formatLatencySec(row.avgUpstreamSec)}</span>,
      },
      {
        title: '上游 P95 耗时',
        key: 'p95UpstreamSec',
        align: 'right',
        width: 120,
        render: (_, row) => (
          <span
            className="tabular-nums font-medium"
            style={{
              color: row.p95UpstreamSec >= 1 ? 'var(--cds-error)' : row.p95UpstreamSec >= 0.5 ? 'var(--cds-warning)' : undefined,
            }}
          >
            {formatLatencySec(row.p95UpstreamSec)}
          </span>
        ),
      },
      {
        title: '总响应均值',
        key: 'avgLatencySec',
        align: 'right',
        width: 116,
        render: (_, row) => <span className="tabular-nums">{formatLatencySec(row.avgLatencySec)}</span>,
      },
      {
        title: '4xx',
        key: 'count4xx',
        align: 'right',
        width: 90,
        render: (_, row) => (
          <span className="tabular-nums" style={{ color: row.count4xx > 0 ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)' }}>
            {formatCompactCount(row.count4xx)}
          </span>
        ),
      },
      {
        title: '5xx',
        key: 'count5xx',
        align: 'right',
        width: 90,
        render: (_, row) => (
          <span className="tabular-nums" style={{ color: row.count5xx > 0 ? 'var(--cds-error)' : 'var(--cds-text-tertiary)' }}>
            {formatCompactCount(row.count5xx)}
          </span>
        ),
      },
      {
        title: '5xx 错误率',
        key: 'error5xxPct',
        align: 'right',
        width: 110,
        render: (_, row) => (
          <span
            className={row.error5xxPct > 0 ? 'tabular-nums font-semibold' : 'tabular-nums'}
            style={{
              color: row.error5xxPct >= 1 ? 'var(--cds-error)' : row.error5xxPct > 0 ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)',
            }}
          >
            {formatPct(row.error5xxPct, 2)}
          </span>
        ),
      },
    ],
    [],
  )
  if (error && !data) {
    return <ErrorState message={error} retry={onRetry} />
  }

  if (loading && !data) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
        <Card style={{ height: 260 }}>
          <SkeletonBlock rows={5} />
        </Card>
        <Card style={{ height: 260 }}>
          <SkeletonBlock rows={5} />
        </Card>
      </div>
    )
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
      {/* 第一组：NGINX 网关节点对比 */}
      <div
        style={{
          display: 'grid',
          gridTemplateColumns: 'repeat(auto-fit, minmax(min(100%, 360px), 1fr))',
          gap: 14,
        }}
      >
        <Card>
          <CardTitle>各 NGINX 网关节点 QPS 趋势</CardTitle>
          {gateways.length === 0 || timestamps.length === 0 ? (
            <EmptyState variant="logs" title="暂无网关节点时序" />
          ) : (
            <EChart option={gwQpsOption} height={220} connectGroup="nginx-analytics" />
          )}
        </Card>

        <Card>
          <CardTitle>各 NGINX 网关节点 QPS 占比 (%)</CardTitle>
          {gateways.length === 0 || timestamps.length === 0 ? (
            <EmptyState variant="logs" title="暂无网关占比时序" />
          ) : (
            <EChart option={gwShareOption} height={220} connectGroup="nginx-analytics" />
          )}
        </Card>

        <Card>
          <CardTitle>各 NGINX 网关节点响应延迟趋势</CardTitle>
          {gateways.length === 0 || timestamps.length === 0 ? (
            <EmptyState variant="logs" title="暂无网关延迟时序" />
          ) : (
            <EChart option={gwLatencyOption} height={220} connectGroup="nginx-analytics" />
          )}
        </Card>
      </div>

      <Card>
        <CardTitle
          extra={
            <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
              点击行可按指定网关节点下钻全盘数据
            </span>
          }
        >
          NGINX 网关接入节点健康汇总 ({gateways.length})
        </CardTitle>
        {gateways.length === 0 ? (
          <EmptyState variant="logs" title="当前筛选区间暂无网关节点统计" />
        ) : (
          <DataTable<GatewayNodeSeries>
            rowKey="name"
            size="small"
            tableLayout="fixed"
            scroll={{ x: gatewayColumns.reduce((s, c) => s + (c.width ?? 0), 0) }}
            columns={gatewayColumns}
            data={gateways}
            pagination={gateways.length > 15 ? { pageSize: 15, showSizeChanger: false } : false}
            onRow={(record) => {
              const drillable = isDrillableDimensionValue(record.name)
              return {
                style: drillable ? { cursor: 'pointer' } : undefined,
                onClick: drillable
                  ? () => onSelectServerIp(activeServerIp === record.name ? '' : record.name)
                  : undefined,
              }
            }}
          />
        )}
      </Card>

      {/* 第二组：后端 Upstream 实例对比 */}
      <div
        style={{
          display: 'grid',
          gridTemplateColumns: 'repeat(auto-fit, minmax(min(100%, 360px), 1fr))',
          gap: 14,
        }}
      >
        <Card>
          <CardTitle>Top 后端 Upstream 实例 QPS 趋势</CardTitle>
          {upstreams.length === 0 || timestamps.length === 0 ? (
            <EmptyState variant="logs" title="暂无 Upstream 时序" />
          ) : (
            <EChart option={upQpsOption} height={220} connectGroup="nginx-analytics" />
          )}
        </Card>

        <Card>
          <CardTitle>Top 后端 Upstream 负载占比 (%)</CardTitle>
          {upstreams.length === 0 || timestamps.length === 0 ? (
            <EmptyState variant="logs" title="暂无 Upstream 占比时序" />
          ) : (
            <EChart option={upShareOption} height={220} connectGroup="nginx-analytics" />
          )}
        </Card>

        <Card>
          <CardTitle>Top 后端 Upstream 耗时趋势</CardTitle>
          {upstreams.length === 0 || timestamps.length === 0 ? (
            <EmptyState variant="logs" title="暂无 Upstream 耗时时序" />
          ) : (
            <EChart option={upLatencyOption} height={220} connectGroup="nginx-analytics" />
          )}
        </Card>
      </div>

      <Card>
        <CardTitle
          extra={
            <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
              空 upstreamhost 自动归一为 (本地直响)
            </span>
          }
        >
          后端 Upstream 实例健康排行 ({upstreams.length})
        </CardTitle>
        {upstreams.length === 0 ? (
          <EmptyState variant="logs" title="当前筛选区间暂无后端上游统计" />
        ) : (
          <DataTable<UpstreamNodeSeries>
            rowKey="name"
            size="small"
            tableLayout="fixed"
            scroll={{ x: upstreamColumns.reduce((s, c) => s + (c.width ?? 0), 0) }}
            columns={upstreamColumns}
            data={upstreams}
            pagination={upstreams.length > 20 ? { pageSize: 20, showSizeChanger: false } : false}
          />
        )}
      </Card>
    </div>
  )
}
