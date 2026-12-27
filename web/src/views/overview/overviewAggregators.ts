import type { DaemonSet, Deployment, NodeDetail, ResourceCounts, StatefulSet, VmNodeRangePoint, VmNodeUsage } from '../../api/types'
import { pct } from '../../lib/format'
import { nodeStatus } from '../../lib/node'
import { hm, parseCpuMilli, parseMemBytes } from './overviewMetrics'

const finiteNums = (a: (number | null)[]) => a.filter((v): v is number => v != null && Number.isFinite(v))
const lastFinite = (a: (number | null)[]) => {
  const valid = finiteNums(a)
  return valid.length ? valid[valid.length - 1] : undefined
}
const windowPeak = (avg: (number | null)[], max: (number | null)[]) => {
  const valid = [...finiteNums(avg), ...finiteNums(max)]
  return valid.length ? Math.round(Math.max(0, ...valid)) : undefined
}
const hasLineDiff = (avg: (number | null)[], max: (number | null)[]) =>
  max.some((v, i) => {
    const a = avg[i]
    return v != null && a != null && Number.isFinite(v) && Number.isFinite(a) && Math.abs(v - a) >= 0.05
  })

export function computeClusterCapacity(nodeList: readonly NodeDetail[]) {
  let capCpuMilli = 0
  let allocCpuMilli = 0
  let capMemBytes = 0
  let allocMemBytes = 0
  let allocPods = 0
  for (const n of nodeList) {
    const cCpu = parseCpuMilli(n.status?.capacity?.cpu)
    const aCpu = parseCpuMilli(n.status?.allocatable?.cpu) || cCpu
    const cMem = parseMemBytes(n.status?.capacity?.memory)
    const aMem = parseMemBytes(n.status?.allocatable?.memory) || cMem
    const aPods = parseInt(n.status?.allocatable?.pods ?? n.status?.capacity?.pods ?? '0', 10)
    capCpuMilli += cCpu
    allocCpuMilli += aCpu
    capMemBytes += cMem
    allocMemBytes += aMem
    if (Number.isFinite(aPods) && aPods > 0) allocPods += aPods
  }
  return { capCpuMilli, allocCpuMilli, capMemBytes, allocMemBytes, allocPods }
}

export function selectTopNodes(
  nodeList: readonly NodeDetail[],
  nodeUsageOf: (n: NodeDetail) => VmNodeUsage | undefined,
): NodeDetail[] {
  const level = (n: NodeDetail) => {
    const u = nodeUsageOf(n)
    return u ? Math.max(u.cpuPercent, u.memPercent) : -1
  }
  return nodeList
    .toSorted((a, b) => {
      const an = nodeStatus(a).tone !== 'ready' ? 1 : 0
      const bn = nodeStatus(b).tone !== 'ready' ? 1 : 0
      if (an !== bn) return bn - an
      return level(b) - level(a)
    })
    .slice(0, 5)
}

export function computeWorkloadSummary(params: {
  deploysData?: { items?: Deployment[] } | null
  stssData?: { items?: StatefulSet[] } | null
  dssData?: { items?: DaemonSet[] } | null
  deploysError?: string | null
  stssError?: string | null
  dssError?: string | null
  counts: ResourceCounts
  cpuColor: string
  memColor: string
  isLight: boolean
}) {
  const { deploysData, stssData, dssData, deploysError, stssError, dssError, counts, cpuColor, memColor, isLight } = params
  const depItems = (deploysData?.items ?? []) as Deployment[]
  const stsItems = (stssData?.items ?? []) as StatefulSet[]
  const dsItems = (dssData?.items ?? []) as DaemonSet[]
  const sum = <T,>(arr: T[], f: (x: T) => number) => arr.reduce((s, x) => s + f(x), 0)
  const rows = [
    {
      label: 'Deployments',
      to: '/workloads/deployments',
      color: cpuColor,
      count: deploysData ? depItems.length : (counts.Deployments ?? 0),
      ready: sum(depItems, (d) => d.status?.readyReplicas ?? 0),
      total: sum(depItems, (d) => d.spec?.replicas ?? d.status?.replicas ?? 0),
    },
    {
      label: 'StatefulSets',
      to: '/workloads/statefulsets',
      color: memColor,
      count: stssData ? stsItems.length : (counts.StatefulSets ?? 0),
      ready: sum(stsItems, (d) => d.status?.readyReplicas ?? 0),
      total: sum(stsItems, (d) => d.spec?.replicas ?? d.status?.replicas ?? 0),
    },
    {
      label: 'DaemonSets',
      to: '/workloads/daemonsets',
      color: isLight ? '#15803d' : '#3fb950',
      count: dssData ? dsItems.length : (counts.DaemonSets ?? 0),
      ready: sum(dsItems, (d) => d.status?.numberReady ?? 0),
      total: sum(dsItems, (d) => d.status?.desiredNumberScheduled ?? 0),
    },
  ]
  const ready = sum(rows, (r) => r.ready)
  const total = sum(rows, (r) => r.total)
  const loaded = deploysData != null && stssData != null && dssData != null
  const allReady = total > 0 && ready >= total
  const readyPct = total > 0 && !allReady ? Math.min(99, pct(ready, total)) : pct(ready, total)
  const color = !loaded || total === 0 ? 'var(--cds-text-tertiary)' : allReady ? 'var(--cds-success)' : readyPct >= 60 ? 'var(--cds-interact)' : 'var(--cds-warning)'

  return {
    rows,
    ready,
    total,
    controllerTotal: sum(rows, (r) => r.count),
    loaded,
    readyPct,
    color,
    error: deploysError ?? stssError ?? dssError ?? null,
  }
}

export function computeVmTrendStats(params: {
  points: readonly VmNodeRangePoint[]
  nodeUsageList: readonly VmNodeUsage[]
  nodeTotal: number
  clusterCap: { capCpuMilli: number; capMemBytes: number }
  vmUnavailable: boolean
}) {
  const { points, nodeUsageList, nodeTotal, clusterCap, vmUnavailable } = params
  const pickSeries = (pick: (p: VmNodeRangePoint) => number | undefined): (number | null)[] =>
    points.map((p) => {
      const v = pick(p)
      return v != null && Number.isFinite(v) ? v : null
    })
  const cpuAvgData = pickSeries((p) => p.cpuAvg)
  const cpuMaxData = pickSeries((p) => p.cpuMax)
  const memAvgData = pickSeries((p) => p.memAvg)
  const memMaxData = pickSeries((p) => p.memMax)
  const cpuRibbon = points.slice(-24).map((p) => ({
    value: p.cpuAvg != null && Number.isFinite(p.cpuAvg) ? p.cpuAvg : null,
    label: hm(p.t),
  }))

  const fallbackNodeAvg = nodeUsageList.length
    ? {
        cpu: nodeUsageList.reduce((s, u) => s + u.cpuPercent, 0) / nodeUsageList.length,
        mem: nodeUsageList.reduce((s, u) => s + u.memPercent, 0) / nodeUsageList.length,
      }
    : undefined

  const rawCpu = lastFinite(cpuAvgData) ?? fallbackNodeAvg?.cpu
  const rawMem = lastFinite(memAvgData) ?? fallbackNodeAvg?.mem
  const latestCpu = rawCpu != null ? Math.round(rawCpu) : undefined
  const latestMem = rawMem != null ? Math.round(rawMem) : undefined
  const validTrendVals = [...finiteNums(cpuAvgData), ...finiteNums(cpuMaxData), ...finiteNums(memAvgData), ...finiteNums(memMaxData)]
  const trendMax = validTrendVals.length
    ? Math.max(20, Math.ceil((Math.max(1, ...validTrendVals) * 1.25) / 10) * 10)
    : 20

  const totalCapCores = clusterCap.capCpuMilli / 1000
  const totalCapGiB = clusterCap.capMemBytes / 1024 ** 3
  const fmtCapCores = totalCapCores % 1 === 0 ? totalCapCores.toFixed(0) : totalCapCores.toFixed(1)
  const fmtCapGiB = totalCapGiB >= 10 ? totalCapGiB.toFixed(0) : totalCapGiB.toFixed(1)

  return {
    cpuAvgData,
    cpuMaxData,
    memAvgData,
    memMaxData,
    cpuRibbon,
    latestCpu,
    peakCpu: windowPeak(cpuAvgData, cpuMaxData),
    latestMem,
    peakMem: windowPeak(memAvgData, memMaxData),
    showCpuMaxLine: nodeTotal > 1 && hasLineDiff(cpuAvgData, cpuMaxData),
    showMemMaxLine: nodeTotal > 1 && hasLineDiff(memAvgData, memMaxData),
    trendMax,
    gaugeUnavailable: vmUnavailable && fallbackNodeAvg == null,
    clusterCpuPct: latestCpu ?? 0,
    clusterMemPct: latestMem ?? 0,
    usedCoresStr:
      totalCapCores > 0 && rawCpu != null
        ? `已用 ${((totalCapCores * rawCpu) / 100).toFixed(1)} / ${fmtCapCores} 核`
        : totalCapCores > 0
          ? `已用 — / ${fmtCapCores} 核`
          : '已用 — / — 核',
    usedGiBStr:
      totalCapGiB > 0 && rawMem != null
        ? `已用 ${((totalCapGiB * rawMem) / 100).toFixed(1)} / ${fmtCapGiB} GiB`
        : totalCapGiB > 0
          ? `已用 — / ${fmtCapGiB} GiB`
          : '已用 — / — GiB',
  }
}

export function buildPhaseColors(isLight: boolean): Record<string, string> {
  return {
    Running: isLight ? '#15803d' : '#3fb950',
    NotReady: isLight ? '#b45309' : '#e39e36',
    Pending: isLight ? '#7c3aed' : '#a78bfa',
    Failed: isLight ? '#dc2626' : '#f87171',
    Succeeded: isLight ? '#0284c7' : '#38bdf8',
    Unknown: isLight ? '#666d7a' : '#8b919e',
  }
}
