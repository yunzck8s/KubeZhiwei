// 通用状态映射：K8s 资源/负载状态 → antd Tag / Badge 预设色（含四态语义与控制器动态健康判定）
import { podStatus } from './pod.ts'
import type { PodStatusLike } from './pod.ts'

export type StatusColor = 'success' | 'processing' | 'warning' | 'error' | 'default'

export function statusTagColor(status: string): StatusColor {
  const s = (status || '').trim().toLowerCase()
  if (['ready', 'running', 'active', 'bound', 'available', 'healthy', 'true', 'succeeded', 'complete', 'completed'].includes(s)) {
    return 'success'
  }
  if (
    [
      'failed',
      'error',
      'degraded',
      'unavailable',
      'crashloopbackoff',
      'imagepullbackoff',
      'errimagepull',
      'createcontainerconfigerror',
      'invalidimagename',
      'oomkilled',
      'containercannotrun',
      'evicted',
      'nodelost',
      'nodeaffinity',
      'deadlineexceeded',
      'false',
      'unknown',
    ].includes(s) ||
    s.startsWith('exitcode:') ||
    s.startsWith('signal:') ||
    /^init:(error|oomkilled|crashloopbackoff|imagepullbackoff|errimagepull|exitcode|signal)/.test(s)
  ) {
    return 'error'
  }
  if (
    [
      'pending',
      'progressing',
      'updating',
      'scaling',
      'paused',
      'suspended',
      'terminating',
      'notready',
      'schedulingdisabled',
      'released',
      'rollingupdate',
      'containercreating',
      'podinitializing',
      'waiting',
    ].includes(s) ||
    s.startsWith('init:')
  ) {
    return 'warning'
  }
  return 'default'
}

export interface WorkloadStatusInfo {
  label: string
  color: 'success' | 'warning' | 'error' | 'default'
  reason?: string
}

/* eslint-disable @typescript-eslint/no-explicit-any */
export function workloadStatus(
  kind: 'deployment' | 'statefulset' | 'daemonset' | 'pod',
  wl: any,
): WorkloadStatusInfo {
  if (!wl) return { label: 'Unknown', color: 'default' }

  if (kind === 'pod') {
    const st = podStatus(wl as PodStatusLike)
    const c = statusTagColor(st.label)
    return {
      label: st.label,
      color: c === 'processing' ? 'warning' : c,
    }
  }

  if (wl.metadata?.deletionTimestamp) {
    return { label: 'Terminating', color: 'warning', reason: '资源正在销毁中' }
  }

  const gen = wl.metadata?.generation ?? 0
  const obsGen = wl.status?.observedGeneration ?? gen

  if (kind === 'deployment') {
    if (wl.spec?.paused) {
      return { label: 'Paused', color: 'warning', reason: '滚动发布已暂停' }
    }
    const desired = wl.spec?.replicas ?? 1
    const total = wl.status?.replicas ?? 0
    const ready = wl.status?.readyReplicas ?? 0
    const updated = wl.status?.updatedReplicas ?? 0
    const available = wl.status?.availableReplicas ?? 0
    const unavailable = wl.status?.unavailableReplicas ?? 0
    const conds: any[] = Array.isArray(wl.status?.conditions) ? wl.status.conditions : []
    const progFalse = conds.find((c) => c.type === 'Progressing' && c.status === 'False')
    const repFail = conds.find((c) => c.type === 'ReplicaFailure' && c.status === 'True')
    if (progFalse || repFail) {
      const hit = progFalse || repFail
      return { label: 'Degraded', color: 'error', reason: hit.reason || hit.message }
    }
    if (gen > 0 && obsGen < gen) {
      return { label: 'Updating', color: 'warning', reason: '控制器正在同步新版本配置' }
    }
    if (desired === 0) {
      if (total > 0) {
        return { label: 'Updating', color: 'warning', reason: `缩容中 · 剩余 ${total} 副本正在终止` }
      }
      return { label: 'Scaled to 0', color: 'default', reason: '期望副本数为 0' }
    }
    if (ready === 0 && desired > 0) {
      const activeRollout = conds.some(
        (c) => c.type === 'Progressing' && c.status === 'True' && c.reason === 'ReplicaSetUpdated',
      )
      if (activeRollout) {
        return { label: 'Updating', color: 'warning', reason: `滚动更新中 · 就绪 0/${desired}` }
      }
      return { label: 'Unavailable', color: 'error', reason: `0/${desired} 副本就绪` }
    }
    if (
      updated < desired ||
      ready < desired ||
      available < desired ||
      unavailable > 0 ||
      total > desired
    ) {
      return {
        label: 'Updating',
        color: 'warning',
        reason:
          total > desired
            ? `滚动替换中 · 共 ${total} 副本（目标 ${desired}）`
            : `就绪 ${ready}/${desired} · 已更新 ${updated}/${desired}`,
      }
    }
    return { label: 'Active', color: 'success' }
  }

  if (kind === 'statefulset') {
    const desired = wl.spec?.replicas ?? 1
    const total = wl.status?.replicas ?? 0
    const ready = wl.status?.readyReplicas ?? 0
    const updated = wl.status?.updatedReplicas ?? 0
    const curRev = wl.status?.currentRevision
    const updRev = wl.status?.updateRevision
    const revMismatch = Boolean(curRev && updRev && curRev !== updRev)
    if (gen > 0 && obsGen < gen) {
      return { label: 'Updating', color: 'warning', reason: '控制器正在同步新版本配置' }
    }
    if (desired === 0) {
      if (total > 0) {
        return { label: 'Updating', color: 'warning', reason: `缩容中 · 剩余 ${total} 副本正在终止` }
      }
      return { label: 'Scaled to 0', color: 'default', reason: '期望副本数为 0' }
    }
    if (ready === 0 && desired > 0) {
      if (revMismatch) {
        return { label: 'Updating', color: 'warning', reason: `滚动更新中 · 就绪 0/${desired}` }
      }
      return { label: 'Unavailable', color: 'error', reason: `0/${desired} 副本就绪` }
    }
    if (revMismatch || ready < desired || updated < desired || total > desired) {
      return { label: 'Updating', color: 'warning', reason: `就绪 ${ready}/${desired} · 已更新 ${updated}/${desired}` }
    }
    return { label: 'Active', color: 'success' }
  }

  // daemonset
  const desired = wl.status?.desiredNumberScheduled ?? 0
  const current = wl.status?.currentNumberScheduled ?? 0
  const ready = wl.status?.numberReady ?? 0
  const updated = wl.status?.updatedNumberScheduled ?? 0
  const unavailable = wl.status?.numberUnavailable ?? 0
  if (gen > 0 && obsGen < gen) {
    return { label: 'Updating', color: 'warning', reason: '控制器正在同步新版本配置' }
  }
  if (desired === 0) {
    if (current > 0) {
      return { label: 'Updating', color: 'warning', reason: `节点缩退中 · 剩余 ${current} 副本正在终止` }
    }
    return { label: 'No Matching Nodes', color: 'default', reason: '当前无匹配调度条件的节点' }
  }
  if (ready === 0 && desired > 0) {
    return { label: 'Unavailable', color: 'error', reason: `0/${desired} 节点就绪` }
  }
  if (ready < desired || updated < desired || unavailable > 0 || current > desired) {
    return { label: 'Updating', color: 'warning', reason: `就绪 ${ready}/${desired} · 已更新 ${updated}/${desired}` }
  }
  return { label: 'Active', color: 'success' }
}

/**
 * 判断单个 Pod 是否处于创建/启动/探针收敛/销毁过渡态（不含 CrashLoopBackOff 等长驻故障态，避免无限快刷）。
 */
export function isPodTransitioning(pod: PodStatusLike | null | undefined): boolean {
  if (!pod) return false
  if (pod.metadata?.deletionTimestamp) return true
  const label = podStatus(pod).label
  if (
    label === 'Terminating' ||
    label === 'Pending' ||
    label === 'ContainerCreating' ||
    label === 'PodInitializing' ||
    label === 'NotReady'
  ) {
    return true
  }
  if (label.startsWith('Init:')) {
    return !/^init:(error|oomkilled|crashloopbackoff|imagepullbackoff|errimagepull|exitcode|signal)/i.test(label)
  }
  return false
}

/**
 * 判断工作负载或其关联 Pod 是否正处于滚动更新/扩缩容/重建收敛过程中，驱动 2s 快档静默刷新。
 */
export function isWorkloadTransitioning(
  kind: 'deployment' | 'statefulset' | 'daemonset' | 'pod',
  wl: any,
  pods?: PodStatusLike[],
): boolean {
  if (kind === 'pod') {
    return isPodTransitioning(wl as PodStatusLike)
  }
  if (wl && !wl.spec?.paused) {
    const st = workloadStatus(kind, wl)
    if (st.label === 'Updating' || st.label === 'Terminating') {
      return true
    }
  }
  if (Array.isArray(pods) && pods.some((p) => isPodTransitioning(p))) {
    return true
  }
  return false
}
/* eslint-enable @typescript-eslint/no-explicit-any */

