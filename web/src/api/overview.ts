import { apiGet } from './client'

export interface OverviewPodsStatusCounts {
  running: number
  notReady: number
  pending: number
  failed: number
  succeeded: number
  unknown: number
}

export interface OverviewPodsQosCounts {
  guaranteed: number
  burstable: number
  bestEffort: number
}

export interface OverviewClusterQuota {
  reqCpuMilli: number
  limCpuMilli: number
  reqMemBytes: number
  limMemBytes: number
}

export interface OverviewNamespacePodStat {
  name: string
  pods: number
  activePods: number
  cpuMilli: number
  memBytes: number
}

export interface OverviewPodsSummary {
  total: number
  activePods: number
  status: OverviewPodsStatusCounts
  qos: OverviewPodsQosCounts
  totalRestarts: number
  restartingPods: number
  unboundedPods: number
  clusterQuota: OverviewClusterQuota
  namespaces: OverviewNamespacePodStat[]
}

// GET /api/k8s/overview/pods-summary → { data: OverviewPodsSummary }
// 服务端聚合集群（及受限命名空间范围）内 Pod 健康状态、QoS、配额与命名空间分布，避免全量拉取完整 Pod 对象。
export const getOverviewPodsSummary = (ctx?: { cluster?: string }) =>
  apiGet<OverviewPodsSummary>('/overview/pods-summary', { cluster: ctx?.cluster })
