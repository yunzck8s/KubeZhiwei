import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { BarChart3 } from 'lucide-react'
import type { EChartsOption } from 'echarts'
import { CdsButton, EmptyState, ErrorState, Loading, Mono, SegmentedControl } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { buildWorkloadGrafanaHref } from '../grafana/grafanaModel'
import { useApi } from '../../hooks/useApi'
import { getWorkloadRange } from '../../api/k8s'
import type { VmWorkloadRangePoint } from '../../api/types'
import { EChart } from '../../components/EChart'
import { podSteadyStateContainers } from '../../lib/pod'
import {
  METRIC_RANGE_CFG,
  fmtBps,
  fmtHm,
  parseK8sCpuCores,
  parseK8sMemMiB,
  podSpecOf,
} from './workloadDetailModel'
import type { Kind, MetricRangeKey, WL } from './workloadDetailModel'

// ============================ VictoriaMetrics 历史监控趋势图 Tab ============================
export function WorkloadMetricsTab({
  wl,
  kind,
  name,
  namespace,
  cluster,
  tick,
  refreshToken,
}: {
  wl: WL
  kind: Kind
  name: string
  namespace: string
  cluster: string
  tick: number
  refreshToken: number
}) {
  const navigate = useNavigate()
  const [rangeKey, setRangeKey] = useState<MetricRangeKey>('1h')
  const cfg = METRIC_RANGE_CFG[rangeKey]
  const rangeData = useApi(
    () => getWorkloadRange(namespace, kind, name, cfg.minutes, cfg.step, cluster),
    [namespace, kind, name, cfg.minutes, cfg.step, cluster, tick, refreshToken],
    { resetKey: `${cluster}/${namespace}/${kind}/${name}` },
  )

  const replicas =
    kind === 'pod'
      ? 1
      : kind === 'daemonset'
        ? (wl.status?.desiredNumberScheduled ?? 0)
        : (wl.spec?.replicas ?? 0)
  const containers = podSteadyStateContainers(podSpecOf(wl, kind))
  let reqCpuCores = 0
  let limCpuCores = 0
  let reqMemMiB = 0
  let limMemMiB = 0
  for (const c of containers) {
    reqCpuCores += parseK8sCpuCores(c.resources?.requests?.cpu) * replicas
    limCpuCores += parseK8sCpuCores(c.resources?.limits?.cpu) * replicas
    reqMemMiB += parseK8sMemMiB(c.resources?.requests?.memory) * replicas
    limMemMiB += parseK8sMemMiB(c.resources?.limits?.memory) * replicas
  }

  const points = useMemo(() => (rangeData.data?.points ?? []) as VmWorkloadRangePoint[], [rangeData.data])
  const maxThrottle = useMemo(() => Math.max(0, ...points.map((p) => p.cpuThrottlePct ?? 0)), [points])

  const { cpuOption, memOption, netOption, throttleOption } = useMemo(() => {
    const xLabels = points.map((p) => fmtHm(p.t))
    const cpuMarkLines = [
      ...(reqCpuCores > 0 ? [{ yAxis: Number(reqCpuCores.toFixed(3)), name: 'Request', lineStyle: { color: '#60a5fa', type: 'dashed' as const } }] : []),
      ...(limCpuCores > 0 ? [{ yAxis: Number(limCpuCores.toFixed(3)), name: 'Limit', lineStyle: { color: '#e39e36', type: 'dashed' as const } }] : []),
    ]
    const memMarkLines = [
      ...(reqMemMiB > 0 ? [{ yAxis: Math.round(reqMemMiB), name: 'Request', lineStyle: { color: '#60a5fa', type: 'dashed' as const } }] : []),
      ...(limMemMiB > 0 ? [{ yAxis: Math.round(limMemMiB), name: 'Limit', lineStyle: { color: '#e39e36', type: 'dashed' as const } }] : []),
    ]

    const cpuOpt: EChartsOption = {
      grid: { left: 10, right: 18, top: 24, bottom: 8, containLabel: true },
      tooltip: {
        trigger: 'axis',
        valueFormatter: (v) => (v == null || !Number.isFinite(Number(v)) ? '—' : `${Number(v).toFixed(3)} 核`),
      },
      xAxis: { type: 'category', boundaryGap: false, data: xLabels },
      yAxis: {
        type: 'value',
        axisLabel: {
          formatter: (v: number) =>
            v === 0 ? '0' : Math.abs(v) < 1 ? `${Math.round(v * 1000)}m` : `${Number(v.toFixed(2))}c`,
        },
      },
      series: [
        {
          name: 'CPU 使用量',
          type: 'line',
          smooth: false,
          showSymbol: false,
          areaStyle: { opacity: 0.16 },
          data: points.map((p) => (p.cpuCores != null ? Number(p.cpuCores.toFixed(4)) : null)),
          ...(cpuMarkLines.length > 0 ? { markLine: { symbol: 'none', data: cpuMarkLines } } : {}),
        },
      ],
    }

    const memOpt: EChartsOption = {
      grid: { left: 10, right: 18, top: 24, bottom: 8, containLabel: true },
      tooltip: {
        trigger: 'axis',
        valueFormatter: (v) => {
          if (v == null || !Number.isFinite(Number(v))) return '—'
          const n = Number(v)
          return n >= 1024 ? `${(n / 1024).toFixed(2)} GiB` : `${n.toFixed(1)} MiB`
        },
      },
      xAxis: { type: 'category', boundaryGap: false, data: xLabels },
      yAxis: {
        type: 'value',
        axisLabel: {
          formatter: (v: number) => (v >= 1024 ? `${Number((v / 1024).toFixed(2))}Gi` : `${Math.round(v)}Mi`),
        },
      },
      series: [
        {
          name: '内存 WorkingSet',
          type: 'line',
          smooth: false,
          showSymbol: false,
          itemStyle: { color: '#a78bfa' },
          areaStyle: { opacity: 0.16 },
          data: points.map((p) => (p.memBytes != null ? Number((p.memBytes / (1024 * 1024)).toFixed(1)) : null)),
          ...(memMarkLines.length > 0 ? { markLine: { symbol: 'none', data: memMarkLines } } : {}),
        },
      ],
    }

    const netOpt: EChartsOption = {
      grid: { left: 10, right: 18, top: 28, bottom: 8, containLabel: true },
      tooltip: {
        trigger: 'axis',
        valueFormatter: (v) => (v == null || !Number.isFinite(Number(v)) ? '—' : fmtBps(Number(v))),
      },
      legend: { data: ['入站 Rx', '出站 Tx'], top: 0, textStyle: { fontSize: 11 } },
      xAxis: { type: 'category', boundaryGap: false, data: xLabels },
      yAxis: { type: 'value', axisLabel: { formatter: (v: number) => fmtBps(v) } },
      series: [
        {
          name: '入站 Rx',
          type: 'line',
          smooth: false,
          showSymbol: false,
          itemStyle: { color: '#38bdf8' },
          data: points.map((p) => (p.netRxBps != null ? Math.round(p.netRxBps) : null)),
        },
        {
          name: '出站 Tx',
          type: 'line',
          smooth: false,
          showSymbol: false,
          itemStyle: { color: '#a78bfa' },
          data: points.map((p) => (p.netTxBps != null ? Math.round(p.netTxBps) : null)),
        },
      ],
    }

    const throttleOpt: EChartsOption = {
      grid: { left: 10, right: 18, top: 24, bottom: 8, containLabel: true },
      tooltip: {
        trigger: 'axis',
        valueFormatter: (v) => (v == null || !Number.isFinite(Number(v)) ? '—' : `${Number(v).toFixed(1)}%`),
      },
      xAxis: { type: 'category', boundaryGap: false, data: xLabels },
      yAxis: { type: 'value', min: 0, max: (val) => Math.max(25, Math.ceil(val.max)), axisLabel: { formatter: '{value}%' } },
      series: [
        {
          name: 'CFS 限流率',
          type: 'line',
          smooth: false,
          showSymbol: false,
          itemStyle: { color: maxThrottle > 20 ? '#f87171' : '#3fb950' },
          areaStyle: { opacity: 0.14 },
          data: points.map((p) => (p.cpuThrottlePct != null ? Number(p.cpuThrottlePct.toFixed(2)) : null)),
          markLine: {
            symbol: 'none',
            data: [{ yAxis: 20, name: '20% 告警线', lineStyle: { color: '#f87171', type: 'dashed' } }],
          },
        },
      ],
    }

    return { cpuOption: cpuOpt, memOption: memOpt, netOption: netOpt, throttleOption: throttleOpt }
  }, [points, reqCpuCores, limCpuCores, reqMemMiB, limMemMiB, maxThrottle])

  const connectGroup = `wl-metrics-${cluster}-${namespace}-${kind}-${name}`

  return (
    <div>
      <div className="flex items-center justify-between gap-3 flex-wrap" style={{ marginBottom: 16 }}>
        <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
          数据来自 VictoriaMetrics（cAdvisor 容器指标按 Pod 聚合）
        </span>
        <div className="flex items-center gap-2 flex-wrap">
          <SegmentedControl<MetricRangeKey>
            value={rangeKey}
            onChange={(v) => setRangeKey(v)}
            options={Object.entries(METRIC_RANGE_CFG).map(([k, v]) => ({ value: k as MetricRangeKey, label: v.label }))}
          />
          <CdsButton
            size="sm"
            icon={<BarChart3 size="1em" />}
            onClick={() => navigate(buildWorkloadGrafanaHref({ kind, name, namespace }))}
          >
            监控大盘 ↗
          </CdsButton>
        </div>
      </div>
      {rangeData.loading && !rangeData.data ? (
        <Loading />
      ) : rangeData.error && !rangeData.data ? (
        <ErrorState message={rangeData.error} />
      ) : points.length === 0 ? (
        <EmptyState title="暂无该工作负载的历史监控指标" hint="请确认集群 cAdvisor 指标已接入 VictoriaMetrics 且该工作负载有运行中的 Pod" />
      ) : (
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(380px, 1fr))', gap: 16 }}>
          <div style={{ background: 'var(--cds-surface-3)', borderRadius: 8, padding: 14 }}>
            <div className="flex items-center justify-between" style={{ marginBottom: 6 }}>
              <span style={{ fontSize: 13, fontWeight: 600 }}>CPU 使用量（核）</span>
              <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                {reqCpuCores > 0 ? `Req ${reqCpuCores.toFixed(2)}c` : ''}{limCpuCores > 0 ? ` / Lim ${limCpuCores.toFixed(2)}c` : ''}
              </Mono>
            </div>
            <EChart option={cpuOption} height={220} connectGroup={connectGroup} />
          </div>
          <div style={{ background: 'var(--cds-surface-3)', borderRadius: 8, padding: 14 }}>
            <div className="flex items-center justify-between" style={{ marginBottom: 6 }}>
              <span style={{ fontSize: 13, fontWeight: 600 }}>内存 WorkingSet（MiB）</span>
              <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                {reqMemMiB > 0 ? `Req ${Math.round(reqMemMiB)}Mi` : ''}{limMemMiB > 0 ? ` / Lim ${Math.round(limMemMiB)}Mi` : ''}
              </Mono>
            </div>
            <EChart option={memOption} height={220} connectGroup={connectGroup} />
          </div>
          <div style={{ background: 'var(--cds-surface-3)', borderRadius: 8, padding: 14 }}>
            <div className="flex items-center justify-between" style={{ marginBottom: 6 }}>
              <span style={{ fontSize: 13, fontWeight: 600 }}>网络吞吐率（Rx / Tx）</span>
              <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>container_network_*_bytes_total</Mono>
            </div>
            <EChart option={netOption} height={220} connectGroup={connectGroup} />
          </div>
          <div style={{ background: 'var(--cds-surface-3)', borderRadius: 8, padding: 14 }}>
            <div className="flex items-center justify-between" style={{ marginBottom: 6 }}>
              <span style={{ fontSize: 13, fontWeight: 600 }}>CPU CFS 限流率（Throttling %）</span>
              {maxThrottle > 20 && <Badge tone="error" className="tabular-nums">峰值 {maxThrottle.toFixed(1)}%</Badge>}
            </div>
            <EChart option={throttleOption} height={220} connectGroup={connectGroup} />
          </div>
        </div>
      )}
    </div>
  )
}
