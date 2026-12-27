import { useCallback, useEffect, useMemo, useState, type ReactNode } from 'react'
import { useNavigate } from 'react-router-dom'
import { Box, Globe, Network, Server } from 'lucide-react'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import {
  getAllNodes,
  getDaemonSets,
  getDeployments,
  getEvents,
  getOverviewSummary,
  getResourceCounts,
  getStatefulSets,
  getVersion,
  getVmNodeRange,
  getVmNodeUsage,
} from '../api/k8s'
import { getOverviewPodsSummary } from '../api/overview'
import { getActiveAlerts } from '../api/alerts'
import type { EventItem, NodeDetail, VmNodeUsage } from '../api/types'
import { BentoGrid, BentoTile } from '../components/motion/BentoGrid'
import { CDS_DARK_SERIES_PALETTE, CDS_LIGHT_SERIES_PALETTE } from '../components/echartTheme'
import { Card, ErrorState } from '../components/ui'
import { useFilteredNavModules } from '../components/layout/nav'
import { clusterHealth } from '../lib/health'
import { pct } from '../lib/format'
import { AiSection } from './overview/AiSection'
import { AnomalySpotlightCard } from './overview/AnomalySpotlightCard'
import { ClusterActivityFeed } from './overview/ClusterActivityFeed'
import { ClusterHeroBento } from './overview/ClusterHeroBento'
import { OpsSection } from './overview/OpsSection'
import { OverviewBentoCustomizer } from './overview/OverviewBentoCustomizer'
import { readStoredBentoOrder, saveBentoOrder } from './overview/bentoLayout'
import type { OverviewModuleId } from './overview/bentoLayout'
import { OverviewStagger, SectionHeader } from './overview/OverviewMotion'
import { PodNamespaceInsights } from './overview/PodNamespaceInsights'
import { ResourceCapacityMatrix } from './overview/ResourceCapacityMatrix'
import { SituationStrip } from './overview/SituationStrip'
import { SlaSection } from './overview/SlaSection'
import { TelemetryMetricTile } from './overview/TelemetryMetricTile'
import {
  buildPhaseColors,
  computeClusterCapacity,
  computeVmTrendStats,
  computeWorkloadSummary,
  selectTopNodes,
} from './overview/overviewAggregators'
import { EMPTY_SECTION, TREND_WINDOWS } from './overview/overviewMetrics'
import type { NsSortKey, QosClass, TrendWindow } from './overview/overviewMetrics'

const POD_PHASE_ORDER = ['Running', 'NotReady', 'Pending', 'Failed', 'Succeeded', 'Unknown'] as const
const POD_PHASE_LABELS: Record<string, string> = {
  Running: 'Running (Ready)',
  NotReady: 'NotReady',
  Pending: 'Pending',
  Failed: 'Failed',
  Succeeded: 'Succeeded',
  Unknown: 'Unknown',
}

function metricState(loaded: boolean, error: string | null, value: number) {
  if (error) return loaded ? 'stale' : 'unavailable'
  if (!loaded) return 'pending'
  return value === 0 ? 'zero' : 'ready'
}

export function Overview() {
  const { cluster, refreshToken, resolvedTheme, setNamespace } = useApp()
  const navigate = useNavigate()
  const routes = new Set(useFilteredNavModules().flatMap((m) => m.items.map((item) => item.to)))
  const isLight = resolvedTheme === 'light'
  const cpuColor = isLight ? '#0d9488' : '#2dd4bf'
  const memColor = isLight ? '#2563eb' : '#60a5fa'
  const nsPalette = isLight ? CDS_LIGHT_SERIES_PALETTE : CDS_DARK_SERIES_PALETTE

  const [trendWin, setTrendWin] = useState<TrendWindow>('1h')
  const [nsSort, setNsSort] = useState<NsSortKey>('pods')
  const [bentoOrder, setBentoOrder] = useState<OverviewModuleId[]>(() => readStoredBentoOrder())
  const winCfg = TREND_WINDOWS[trendWin]

  const handleBentoOrderChange = useCallback((next: OverviewModuleId[]) => {
    setBentoOrder(next)
    saveBentoOrder(next)
  }, [])

  // 首次挂载错峰锁：后台轮询或手动刷新绝不重播
  const [entranceActive, setEntranceActive] = useState(true)
  useEffect(() => {
    const timer = window.setTimeout(() => setEntranceActive(false), 240)
    return () => window.clearTimeout(timer)
  }, [])

  // 分频自动刷新：fast 30s / mid 60s / slow 5min；页面不可见暂停轮询
  const [tick, setTick] = useState(0)
  useEffect(() => {
    const t = setInterval(() => {
      if (!document.hidden) setTick((x) => x + 1)
    }, 30_000)
    return () => clearInterval(t)
  }, [])
  const midTick = Math.floor(tick / 2)
  const slowTick = Math.floor(tick / 10)

  const summary = useApi(() => getOverviewSummary(cluster), [cluster, refreshToken, tick], { resetKey: cluster })
  const counts = useApi(() => getResourceCounts(cluster), [cluster, refreshToken], { resetKey: cluster })
  const version = useApi(() => getVersion(cluster), [cluster, refreshToken], { resetKey: cluster })
  const nodes = useApi(() => getAllNodes(cluster), [cluster, refreshToken, tick], { resetKey: cluster })
  const podsSummary = useApi(() => getOverviewPodsSummary({ cluster }), [cluster, refreshToken, tick], { resetKey: cluster })
  const nodeUsage = useApi(() => getVmNodeUsage(cluster), [cluster, refreshToken, midTick], { resetKey: cluster })
  const events = useApi(() => getEvents({ cluster }, 30), [cluster, refreshToken, tick], { resetKey: cluster })
  const alerts = useApi(() => getActiveAlerts(cluster), [cluster, refreshToken, tick], {
    enabled: routes.has('/alerts'),
    resetKey: cluster,
  })
  const deploys = useApi(() => getDeployments({ cluster }, '', 1, 500), [cluster, refreshToken, midTick], { resetKey: cluster })
  const stss = useApi(() => getStatefulSets({ cluster }, '', 1, 500), [cluster, refreshToken, midTick], { resetKey: cluster })
  const dss = useApi(() => getDaemonSets({ cluster }, '', 1, 500), [cluster, refreshToken, midTick], { resetKey: cluster })
  const vmRange = useApi(
    () => getVmNodeRange(cluster, winCfg.minutes, winCfg.step),
    [cluster, refreshToken, midTick, winCfg.minutes, winCfg.step],
    { resetKey: cluster },
  )

  const meta = summary.data?.meta.data
  const nodeList = useMemo(() => (nodes.data?.items ?? []) as NodeDetail[], [nodes.data])
  const usageByIP = useMemo(() => {
    const m = new Map<string, VmNodeUsage>()
    for (const u of nodeUsage.data ?? []) m.set(u.ip, u)
    return m
  }, [nodeUsage.data])
  const nodeUsageOf = useCallback(
    (n: NodeDetail) => {
      for (const a of n.status?.addresses ?? []) {
        if (a.type === 'InternalIP' && a.address) {
          const u = usageByIP.get(a.address)
          if (u) return u
        }
      }
      return undefined
    },
    [usageByIP],
  )

  const evList = useMemo(() => (events.data?.items ?? []) as EventItem[], [events.data])
  const warnEvents = useMemo(() => evList.filter((e) => e.type === 'Warning').slice(0, 8), [evList])
  const warningEventsCount = useMemo(() => evList.filter((e) => e.type === 'Warning').length, [evList])
  const topNodes = useMemo(() => selectTopNodes(nodeList, nodeUsageOf), [nodeList, nodeUsageOf])
  const nodeUsageUnavailable = !(nodeUsage.loading && !nodeUsage.data) && usageByIP.size === 0

  const c = useMemo(() => counts.data ?? {}, [counts.data])
  const nodeTotal = nodes.data ? nodeList.length : (c.Nodes ?? 0)
  const readyCount = nodeList.filter((n) => (n.status?.conditions ?? []).find((cd) => cd.type === 'Ready')?.status === 'True').length
  const notReadyCount = nodeList.length ? nodeList.length - readyCount : 0
  const readyPct = pct(readyCount, nodeTotal || readyCount)
  const clusterCap = useMemo(() => computeClusterCapacity(nodeList), [nodeList])

  const phaseColors = useMemo(() => buildPhaseColors(isLight), [isLight])
  const pods = useMemo(() => {
    const s = podsSummary.data
    const statusMap: Record<string, number> = {
      Running: s?.status?.running ?? 0,
      NotReady: s?.status?.notReady ?? 0,
      Pending: s?.status?.pending ?? 0,
      Failed: s?.status?.failed ?? 0,
      Succeeded: s?.status?.succeeded ?? 0,
      Unknown: s?.status?.unknown ?? 0,
    }
    const qosCounts: Record<QosClass, number> = {
      Guaranteed: s?.qos?.guaranteed ?? 0,
      Burstable: s?.qos?.burstable ?? 0,
      BestEffort: s?.qos?.bestEffort ?? 0,
    }
    const allNs = s?.namespaces ?? []
    return {
      phaseSegs: POD_PHASE_ORDER.filter((k) => statusMap[k] > 0).map((k) => ({ key: k, label: POD_PHASE_LABELS[k], value: statusMap[k], color: phaseColors[k] })),
      legendSegs: POD_PHASE_ORDER.filter((k) => k === 'Running' || k === 'NotReady' || statusMap[k] > 0).map((k) => ({ key: k, label: POD_PHASE_LABELS[k], value: statusMap[k], color: phaseColors[k] })),
      podTotal: s?.total ?? 0,
      runningReadyCount: statusMap.Running,
      notReadyPodCount: statusMap.NotReady,
      failedPods: statusMap.Failed,
      activePodCount: s?.activePods ?? 0,
      qosCounts,
      totalRestarts: s?.totalRestarts ?? 0,
      restartingPods: s?.restartingPods ?? 0,
      unboundedPods: s?.unboundedPods ?? 0,
      clusterQuota: s?.clusterQuota ?? { reqCpuMilli: 0, limCpuMilli: 0, reqMemBytes: 0, limMemBytes: 0 },
      nsList: allNs,
      totalNsCpuMilli: allNs.reduce((acc, x) => acc + x.cpuMilli, 0),
      totalNsMemBytes: allNs.reduce((acc, x) => acc + x.memBytes, 0),
    }
  }, [phaseColors, podsSummary.data])

  const nsBars = useMemo(() => {
    const sorted = pods.nsList.toSorted((a, b) => {
      if (nsSort === 'cpu') return b.cpuMilli - a.cpuMilli || b.activePods - a.activePods || b.pods - a.pods
      if (nsSort === 'memory') return b.memBytes - a.memBytes || b.activePods - a.activePods || b.pods - a.pods
      return b.activePods - a.activePods || b.pods - a.pods || b.cpuMilli - a.cpuMilli
    })
    return sorted.slice(0, 6).map((item, i) => ({ ...item, color: nsPalette[i % nsPalette.length] }))
  }, [nsPalette, pods.nsList, nsSort])

  const firingList = useMemo(() => {
    const items = (alerts.data?.items ?? []).filter((a) => a.status === 'firing')
    const rank = (s?: string) => (s === 'critical' ? 0 : s === 'warning' ? 1 : s === 'info' ? 2 : 3)
    return items.toSorted((a, b) => {
      const r = rank(a.labels.severity) - rank(b.labels.severity)
      return r !== 0 ? r : (b.starts_at || '').localeCompare(a.starts_at || '')
    })
  }, [alerts.data])
  const criticalAlerts = firingList.filter((a) => a.labels.severity === 'critical').length

  const wl = useMemo(
    () =>
      computeWorkloadSummary({
        deploysData: deploys.data,
        stssData: stss.data,
        dssData: dss.data,
        deploysError: deploys.error,
        stssError: stss.error,
        dssError: dss.error,
        counts: c,
        cpuColor,
        memColor,
        isLight,
      }),
    [c, cpuColor, deploys.data, deploys.error, dss.data, dss.error, isLight, memColor, stss.data, stss.error],
  )

  const points = useMemo(() => vmRange.data?.points ?? [], [vmRange.data])
  const vmInitialLoading = vmRange.loading && !vmRange.data
  const vmUnavailable = !vmInitialLoading && points.length === 0
  const vmStats = useMemo(
    () => computeVmTrendStats({ points, nodeUsageList: nodeUsage.data ?? [], nodeTotal, clusterCap, vmUnavailable }),
    [clusterCap, nodeTotal, nodeUsage.data, points, vmUnavailable],
  )

  const runningOrActivePods = pods.runningReadyCount + pods.notReadyPodCount || pods.activePodCount
  const signals = [alerts, nodes, podsSummary, events]
  const loadingSignals = signals.some((q) => q.loading && !q.data)
  const incomplete = signals.some((q) => q.error || !q.data) || !routes.has('/alerts')
  const health = clusterHealth({
    firingAlerts: firingList.length,
    notReadyNodes: notReadyCount,
    failedPods: pods.failedPods,
    warningEvents: warningEventsCount,
    cpuPct: vmStats.gaugeUnavailable ? undefined : vmStats.clusterCpuPct,
    memPct: vmStats.gaugeUnavailable ? undefined : vmStats.clusterMemPct,
  })

  const inventoryCells = [
    { label: 'Jobs 任务', value: `${c.Jobs ?? 0}`, to: '/workloads/jobs' },
    { label: 'PV 持久卷', value: `${c.PVs ?? 0}`, to: '/storage/persistentvolumes' },
    { label: 'Services / Ingress', value: `${c.Services ?? 0} / ${c.Ingresses ?? 0}`, to: '/services/services' },
    { label: 'ConfigMaps / Secrets', value: `${c.ConfigMaps ?? 0} / ${c.Secrets ?? 0}`, to: '/config/configmaps' },
  ]

  const modules: Record<OverviewModuleId, ReactNode> = {
    capacity: (
      <ResourceCapacityMatrix
        isLight={isLight}
        trendWin={trendWin}
        onTrendWinChange={setTrendWin}
        points={points}
        vmInitialLoading={vmInitialLoading}
        vmUnavailable={vmUnavailable}
        nodeUsageLoading={vmInitialLoading && !nodeUsage.data}
        nodesLoading={nodes.loading && !nodes.data}
        nodeTotal={nodeTotal}
        readyCount={readyCount}
        {...vmStats}
        readyPct={readyPct}
        clusterQuota={pods.clusterQuota}
        clusterCap={clusterCap}
        runningOrActivePods={runningOrActivePods}
      />
    ),
    workloads: (
      <PodNamespaceInsights
        isLight={isLight}
        podsLoading={podsSummary.loading && !podsSummary.data}
        podsError={podsSummary.error && !podsSummary.data ? podsSummary.error : null}
        podTotal={pods.podTotal}
        phaseSegs={pods.phaseSegs}
        legendSegs={pods.legendSegs}
        qosCounts={pods.qosCounts}
        totalRestarts={pods.totalRestarts}
        restartingPods={pods.restartingPods}
        unboundedPods={pods.unboundedPods}
        nsSort={nsSort}
        onNsSortChange={setNsSort}
        nsBars={nsBars}
        nsTotalCount={pods.nsList.length}
        totalNsCpuMilli={pods.totalNsCpuMilli}
        totalNsMemBytes={pods.totalNsMemBytes}
        onDrillNamespace={(ns) => { setNamespace(ns); navigate('/workloads/pods') }}
        wlLoaded={wl.loaded}
        wlError={wl.error}
        wlRows={wl.rows}
        wlReady={wl.ready}
        wlTotal={wl.total}
        wlControllerTotal={wl.controllerTotal}
        wlColor={wl.color}
        countsLoading={counts.loading && !counts.data}
        inventoryCells={inventoryCells}
      />
    ),
    activity: (
      <ClusterActivityFeed
        isLight={isLight}
        nodeList={nodeList}
        topNodes={topNodes}
        readyCount={readyCount}
        notReadyCount={notReadyCount}
        nodesLoading={nodes.loading && !nodes.data}
        nodesError={nodes.error && !nodes.data ? nodes.error : null}
        nodeUsageOf={nodeUsageOf}
        nodeUsageUnavailable={nodeUsageUnavailable}
        firingList={firingList}
        alertsLoading={alerts.loading && !alerts.data}
        alertsError={alerts.error && !alerts.data ? alerts.error : null}
        warnEvents={warnEvents}
        eventsLoading={events.loading && !events.data}
        eventsError={events.error && !events.data ? events.error : null}
      />
    ),
    sla: (
      <>
        <SectionHeader>业务 SLA</SectionHeader>
        <SlaSection sla={summary.data?.sla ?? EMPTY_SECTION} tick={slowTick + refreshToken} />
      </>
    ),
    ai: (
      <>
        <SectionHeader>AI 洞察</SectionHeader>
        <AiSection tick={tick + refreshToken} />
      </>
    ),
    ops: (
      <>
        <SectionHeader>运维作业</SectionHeader>
        <OpsSection
          backup={summary.data?.backup ?? EMPTY_SECTION}
          oom={summary.data?.oom ?? EMPTY_SECTION}
          events={{ data: warnEvents, hasData: Boolean(events.data), loading: events.loading, error: events.error }}
        />
      </>
    ),
  }

  return (
    <div className="cds-page-enter flex flex-col gap-4 pb-6">
      <div className="relative -mx-2.5 -mt-2 overflow-hidden rounded-bento px-2.5 pb-1 pt-2">
        <div aria-hidden="true" className="cds-dot-grid-ambient" />
        <div className="relative z-[1] flex flex-col gap-4">
          <OverviewStagger index={0} active={entranceActive}>
            <BentoGrid>
              <BentoTile colSpan={8}>
                <ClusterHeroBento
                  routes={routes}
                  clusterName={meta?.cluster || cluster || '默认集群'}
                  k8sVersion={meta?.k8s_version ?? version.data}
                  versionLoading={version.loading}
                  nodeTotal={nodeTotal}
                  readyNodes={readyCount}
                  namespaceCount={c.Namespaces}
                  healthLevel={incomplete && health.level === 'good' ? 'warn' : health.level}
                  healthLabel={incomplete && health.level === 'good' ? (loadingSignals ? '加载中' : '数据不完整') : health.label}
                  healthReason={health.reasons[0] ?? (incomplete ? '等待集群数据更新' : undefined)}
                  readinessScore={nodes.data && nodeTotal > 0 ? readyPct : undefined}
                  cpuSparkline={vmStats.cpuRibbon}
                  latestCpu={vmStats.latestCpu}
                  latestMem={vmStats.latestMem}
                  vmLoading={vmInitialLoading}
                  vmUnavailable={vmUnavailable}
                  customizerSlot={<OverviewBentoCustomizer order={bentoOrder} onChange={handleBentoOrderChange} />}
                />
              </BentoTile>
              <BentoTile colSpan={4}>
                <AnomalySpotlightCard
                  canDiagnose={routes.has('/ai-assistant')}
                  clusterName={meta?.cluster || cluster || '默认集群'}
                  firingAlerts={firingList.length}
                  criticalAlerts={criticalAlerts}
                  notReadyNodes={notReadyCount}
                  failedPods={pods.failedPods}
                  warningEvents={warningEventsCount}
                  topAlertName={firingList[0]?.labels.alertname}
                  loading={loadingSignals}
                  incomplete={incomplete}
                />
              </BentoTile>
            </BentoGrid>
          </OverviewStagger>

          <OverviewStagger index={1} active={entranceActive}>
            <SituationStrip summary={summary.data} />
          </OverviewStagger>

          {counts.error && !counts.data && (
            <Card className="rounded-bento">
              <ErrorState message={counts.error} />
            </Card>
          )}

          <OverviewStagger index={2} active={entranceActive}>
            <SectionHeader>集群资源</SectionHeader>
            <BentoGrid>
              <BentoTile colSpan={3}>
                <TelemetryMetricTile
                  label="节点"
                  icon={<Server size={14} aria-hidden="true" />}
                  iconColorClass="text-[var(--cds-info)]"
                  value={nodeTotal}
                  valueColorClass={notReadyCount > 0 ? 'text-[var(--cds-error)]' : undefined}
                  highlight={notReadyCount > 0}
                  state={metricState(!!nodes.data, nodes.error, nodeTotal)}
                  sparkline={vmStats.cpuRibbon}
                  to="/nodes"
                  foot={nodeList.length > 0 ? `${readyCount} Ready${notReadyCount > 0 ? ` · ${notReadyCount} 未就绪` : ''}` : undefined}
                  detailRows={[{ label: 'Ready 节点', value: `${readyCount}` }, { label: 'NotReady 节点', value: `${notReadyCount}` }, { label: 'CPU / 内存均值', value: `${vmStats.latestCpu ?? '—'}% / ${vmStats.latestMem ?? '—'}%` }]}
                />
              </BentoTile>
              <BentoTile colSpan={3}>
                <TelemetryMetricTile
                  label="Pods"
                  icon={<Box size={14} aria-hidden="true" />}
                  iconColorClass="text-[var(--cds-success)]"
                  value={podsSummary.data ? pods.podTotal : (c.Pods ?? 0)}
                  valueColorClass={pods.failedPods > 0 ? 'text-[var(--cds-error)]' : pods.notReadyPodCount > 0 ? 'text-[var(--cds-warning)]' : undefined}
                  highlight={pods.failedPods > 0}
                  state={metricState(!!podsSummary.data, podsSummary.error, pods.podTotal)}
                  to="/workloads/pods"
                  foot={pods.podTotal ? `${pods.runningReadyCount} Ready${pods.notReadyPodCount > 0 ? ` · ${pods.notReadyPodCount} NotReady` : ''}${pods.failedPods > 0 ? ` · ${pods.failedPods} Failed` : ''}` : undefined}
                  detailRows={[{ label: 'Running (Ready)', value: `${pods.runningReadyCount}` }, { label: 'NotReady', value: `${pods.notReadyPodCount}` }, { label: 'Failed', value: `${pods.failedPods}` }, { label: '累计容器重启', value: `${pods.totalRestarts} 次` }]}
                />
              </BentoTile>
              <BentoTile colSpan={3}>
                <TelemetryMetricTile
                  label="工作负载"
                  icon={<Network size={14} aria-hidden="true" />}
                  iconColorClass="text-[var(--cds-interact-text)]"
                  value={wl.loaded ? wl.controllerTotal : (c.Deployments ?? 0) + (c.StatefulSets ?? 0) + (c.DaemonSets ?? 0)}
                  valueColorClass={wl.loaded && wl.total > 0 && wl.readyPct < 60 ? 'text-[var(--cds-warning)]' : undefined}
                  sub="Deploy / STS / DS"
                  state={metricState(wl.loaded, wl.error, wl.controllerTotal)}
                  to="/workloads/deployments"
                  foot={wl.loaded ? `副本就绪 ${wl.ready}/${wl.total}` : wl.error ? '副本就绪 —' : '正在汇总副本…'}
                  detailRows={wl.rows.map((r) => ({ label: `${r.label} (${r.count})`, value: `${r.ready}/${r.total}` }))}
                />
              </BentoTile>
              <BentoTile colSpan={3}>
                <TelemetryMetricTile
                  label="服务 / Ingress"
                  icon={<Globe size={14} aria-hidden="true" />}
                  iconColorClass="text-[var(--cds-text-secondary)]"
                  value={c.Services ?? 0}
                  sub={`/ ${c.Ingresses ?? 0} Ingress`}
                  state={metricState(!!counts.data, counts.error, c.Services ?? 0)}
                  to="/services/services"
                  foot={`ConfigMaps ${c.ConfigMaps ?? 0} · Secrets ${c.Secrets ?? 0}`}
                  detailRows={inventoryCells.map((cell) => ({ label: cell.label, value: cell.value }))}
                />
              </BentoTile>
            </BentoGrid>
          </OverviewStagger>
        </div>
      </div>

      {bentoOrder.map((moduleId, idx) => (
        <OverviewStagger key={moduleId} index={Math.min(idx + 3, 5)} active={entranceActive}>
          {modules[moduleId]}
        </OverviewStagger>
      ))}
    </div>
  )
}
