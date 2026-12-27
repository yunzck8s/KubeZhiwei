import type { Container, NodeDetail, Pod, PodContainerStatus, PodToleration } from '../../api/types.ts'
import { podReadyCounts, podStatus } from '../../lib/pod.ts'
import type { ContainerStatusLike, PodStatusLike, VolumeDiag } from '../../lib/pod.ts'

export const MONO_FONT = "'JetBrains Mono Variable', 'JetBrains Mono', monospace"

export type Kind = 'deployment' | 'statefulset' | 'daemonset' | 'pod'
export const KIND_LABEL: Record<Kind, string> = {
  deployment: 'Deployment',
  statefulset: 'StatefulSet',
  daemonset: 'DaemonSet',
  pod: 'Pod',
}
export const KIND_TAG: Record<Kind, string> = {
  deployment: 'blue',
  statefulset: 'purple',
  daemonset: 'cyan',
  pod: 'orange',
}

/* eslint-disable @typescript-eslint/no-explicit-any */
export interface WL {
  metadata?: {
    name?: string
    namespace?: string
    generation?: number
    labels?: Record<string, string>
    annotations?: Record<string, string>
    creationTimestamp?: string
    deletionTimestamp?: string
    uid?: string
    ownerReferences?: { kind?: string; name?: string; controller?: boolean }[]
  }
  spec?: {
    replicas?: number
    paused?: boolean
    minReadySeconds?: number
    revisionHistoryLimit?: number
    progressDeadlineSeconds?: number
    podManagementPolicy?: string
    selector?: {
      matchLabels?: Record<string, string>
      matchExpressions?: { key: string; operator: string; values?: string[] }[]
    }
    strategy?: { type?: string; rollingUpdate?: { maxSurge?: unknown; maxUnavailable?: unknown } }
    updateStrategy?: { type?: string; rollingUpdate?: { maxSurge?: unknown; maxUnavailable?: unknown; partition?: number } }
    serviceName?: string
    nodeName?: string
    nodeSelector?: Record<string, string>
    serviceAccountName?: string
    restartPolicy?: string
    hostNetwork?: boolean
    dnsPolicy?: string
    dnsConfig?: any
    hostAliases?: { ip?: string; hostnames?: string[] }[]
    terminationGracePeriodSeconds?: number
    tolerations?: PodToleration[]
    affinity?: any
    initContainers?: Container[]
    containers?: Container[]
    volumes?: any[]
    volumeClaimTemplates?: any[]
    template?: {
      metadata?: { labels?: Record<string, string>; annotations?: Record<string, string> }
      spec?: {
        nodeName?: string
        nodeSelector?: Record<string, string>
        serviceAccountName?: string
        restartPolicy?: string
        hostNetwork?: boolean
        dnsPolicy?: string
        dnsConfig?: any
        hostAliases?: { ip?: string; hostnames?: string[] }[]
        terminationGracePeriodSeconds?: number
        tolerations?: PodToleration[]
        affinity?: any
        initContainers?: Container[]
        containers?: Container[]
        volumes?: any[]
      }
    }
  }
  status?: {
    observedGeneration?: number
    replicas?: number
    readyReplicas?: number
    updatedReplicas?: number
    availableReplicas?: number
    unavailableReplicas?: number
    currentReplicas?: number
    currentRevision?: string
    updateRevision?: string
    numberReady?: number
    desiredNumberScheduled?: number
    currentNumberScheduled?: number
    updatedNumberScheduled?: number
    numberAvailable?: number
    numberUnavailable?: number
    numberMisscheduled?: number
    phase?: string
    reason?: string
    qosClass?: string
    podIP?: string
    hostIP?: string
    startTime?: string
    conditions?: {
      type?: string
      status?: string
      reason?: string
      message?: string
      lastTransitionTime?: string
      lastUpdateTime?: string
    }[]
    initContainerStatuses?: (PodContainerStatus | ContainerStatusLike)[]
    containerStatuses?: (PodContainerStatus | ContainerStatusLike)[]
  }
}
/* eslint-enable @typescript-eslint/no-explicit-any */

export type Tab =
  | 'overview'
  | 'metrics'
  | 'config'
  | 'scaling'
  | 'revisions'
  | 'pods'
  | 'storage'
  | 'coverage'
  | 'logs'
  | 'exec'
  | 'events'
  | 'yaml'

export interface LogExecTarget {
  pod?: string
  container?: string
  previous?: boolean
  key: number
}

export function podSpecOf(wl: WL, kind: Kind) {
  return kind === 'pod' ? wl.spec : wl.spec?.template?.spec
}

export function containersOf(wl: WL): { name?: string; image?: string }[] {
  return wl.spec?.template?.spec?.containers ?? wl.spec?.containers ?? []
}

/** 统一计算工作负载/Pod 的就绪数与期望数（Pod 口径含原生常驻 Sidecar，排除一次性 Init） */
export function workloadReadyAndDesired(kind: Kind, wl: WL): { readyCount: number; desiredCount: number } {
  if (kind === 'pod') {
    const counts = podReadyCounts(wl as unknown as PodStatusLike)
    return { readyCount: counts.ready, desiredCount: counts.total }
  }
  if (kind === 'daemonset') {
    return {
      readyCount: wl.status?.numberReady ?? 0,
      desiredCount: wl.status?.desiredNumberScheduled ?? 0,
    }
  }
  return {
    readyCount: wl.status?.readyReplicas ?? 0,
    desiredCount: wl.spec?.replicas ?? 1,
  }
}

export function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

/** 精确判定 Pod 是否归属于当前工作负载（ownerReferences 优先 + matchLabels/matchExpressions 完整匹配） */
export function matchPodToWorkload(p: Pod, kind: Kind, wl: WL | null, name: string): boolean {
  if (!wl) return false
  if (kind === 'pod') return p.metadata?.name === name

  const owners = p.metadata?.ownerReferences ?? []
  if (owners.length > 0) {
    if (kind === 'statefulset' && owners.some((o) => o.kind === 'StatefulSet' && o.name === name)) return true
    if (kind === 'daemonset' && owners.some((o) => o.kind === 'DaemonSet' && o.name === name)) return true
    if (kind === 'deployment') {
      const hash = p.metadata?.labels?.['pod-template-hash']
      const rsPattern = new RegExp(`^${escapeRegExp(name)}-[a-z0-9]{5,10}$`)
      if (
        owners.some(
          (o) =>
            o.kind === 'ReplicaSet' &&
            (o.name === name || (hash && o.name === `${name}-${hash}`) || rsPattern.test(o.name ?? '')),
        )
      ) {
        // 进一步核对 selector（若存在），防止同名短前缀 Deployment 误匹配
        const ml = wl.spec?.selector?.matchLabels
        if (!ml || Object.keys(ml).length === 0) return true
        const pLabels = p.metadata?.labels ?? {}
        if (Object.entries(ml).every(([k, v]) => pLabels[k] === v)) return true
      }
    }
  }

  const sel = wl.spec?.selector
  const ml = sel?.matchLabels ?? {}
  const me = sel?.matchExpressions ?? []
  const hasSelector = Object.keys(ml).length > 0 || me.length > 0
  if (!hasSelector) return false

  const labels = p.metadata?.labels ?? {}
  for (const [k, v] of Object.entries(ml)) {
    if (labels[k] !== v) return false
  }
  for (const expr of me) {
    const val = labels[expr.key]
    const vals = expr.values ?? []
    if (expr.operator === 'In' && (val === undefined || !vals.includes(val))) return false
    if (expr.operator === 'NotIn' && val !== undefined && vals.includes(val)) return false
    if (expr.operator === 'Exists' && !(expr.key in labels)) return false
    if (expr.operator === 'DoesNotExist' && expr.key in labels) return false
  }
  return true
}

export const VOL_TYPE_COLOR: Record<VolumeDiag['type'], string> = {
  PVC: 'cyan',
  volumeClaimTemplate: 'cyan',
  ConfigMap: 'blue',
  Secret: 'purple',
  emptyDir: 'default',
  hostPath: 'orange',
  projected: 'geekblue',
  downwardAPI: 'gold',
  CSI: 'green',
  其他: 'default',
}

export function toleratesTaint(tolerations: PodToleration[], taint: { key?: string; value?: string; effect?: string }): boolean {
  return tolerations.some((tol) => {
    if (tol.effect && taint.effect && tol.effect !== taint.effect) return false
    const op = tol.operator || 'Equal'
    if (op === 'Exists') {
      return !tol.key || tol.key === taint.key
    }
    return tol.key === taint.key && (tol.value ?? '') === (taint.value ?? '')
  })
}

export function evalSelectorExpr(
  actual: string | undefined,
  hasKey: boolean,
  expr: { key: string; operator: string; values?: string[] },
): boolean {
  const vals = expr.values ?? []
  if (expr.operator === 'In') return actual !== undefined && vals.includes(actual)
  if (expr.operator === 'NotIn') return actual === undefined || !vals.includes(actual)
  if (expr.operator === 'Exists') return hasKey
  if (expr.operator === 'DoesNotExist') return !hasKey
  if (expr.operator === 'Gt') return actual !== undefined && vals[0] !== undefined && Number(actual) > Number(vals[0])
  if (expr.operator === 'Lt') return actual !== undefined && vals[0] !== undefined && Number(actual) < Number(vals[0])
  return true
}

export function diagnoseUnscheduledNode(
  node: NodeDetail,
  wl: WL,
): { reason: string; detail: string; tone: 'warning' | 'error' | 'default' } {
  const pSpec = wl.spec?.template?.spec
  const nodeLabels = node.metadata?.labels ?? {}
  const nsel = pSpec?.nodeSelector ?? {}
  for (const [k, v] of Object.entries(nsel)) {
    if (nodeLabels[k] !== v) {
      return {
        reason: 'nodeSelector 不匹配',
        detail: `缺少节点标签 ${k}=${v}`,
        tone: 'default',
      }
    }
  }

  const reqTerms = pSpec?.affinity?.nodeAffinity?.requiredDuringSchedulingIgnoredDuringExecution?.nodeSelectorTerms
  if (Array.isArray(reqTerms) && reqTerms.length > 0) {
    const anyTermMatched = reqTerms.some(
      (term: {
        matchExpressions?: { key: string; operator: string; values?: string[] }[]
        matchFields?: { key: string; operator: string; values?: string[] }[]
      }) => {
        const exprOk = (term.matchExpressions ?? []).every((expr) =>
          evalSelectorExpr(nodeLabels[expr.key], expr.key in nodeLabels, expr),
        )
        const fieldOk = (term.matchFields ?? []).every((field) => {
          const fVal = field.key === 'metadata.name' ? node.metadata?.name : undefined
          return evalSelectorExpr(fVal, fVal !== undefined, field)
        })
        return exprOk && fieldOk
      },
    )
    if (!anyTermMatched) {
      return {
        reason: '节点硬亲和 (nodeAffinity) 不满足',
        detail: 'requiredDuringSchedulingIgnoredDuringExecution 未命中',
        tone: 'default',
      }
    }
  }

  const tols = pSpec?.tolerations ?? []
  const taints = node.spec?.taints ?? []
  for (const t of taints) {
    // DaemonSet 控制器默认自动容忍 node.kubernetes.io/unschedulable 等内置污点
    if (t.key === 'node.kubernetes.io/unschedulable') continue
    if (t.effect === 'NoSchedule' || t.effect === 'NoExecute') {
      if (!toleratesTaint(tols, t)) {
        return {
          reason: '污点未容忍 (Untolerated Taint)',
          detail: `${t.key ?? ''}${t.value ? `=${t.value}` : ''}:${t.effect}`,
          tone: 'warning',
        }
      }
    }
  }

  if (node.spec?.unschedulable === true) {
    return { reason: '节点已隔离 (Cordoned)', detail: 'node.spec.unschedulable = true', tone: 'warning' }
  }

  return {
    reason: '等待调度或资源不足',
    detail: '已满足标签与污点约束，请检查节点可分配资源或事件',
    tone: 'warning',
  }
}

export function evalNodeState(n: NodeDetail, podByNode: Map<string, Pod>) {
  const pod = podByNode.get(n.metadata?.name ?? '')
  const scheduled = !!pod
  const ready = scheduled && pod ? podStatus(pod).ok : false
  const status: 'success' | 'warning' | 'default' = scheduled ? (ready ? 'success' : 'warning') : 'default'
  const bucket: 'ready' | 'notready' | 'unscheduled' = scheduled ? (ready ? 'ready' : 'notready') : 'unscheduled'
  return { pod, scheduled, ready, status, bucket }
}

export type MetricRangeKey = '1h' | '6h' | '24h'
export const METRIC_RANGE_CFG: Record<MetricRangeKey, { label: string; minutes: number; step: number }> = {
  '1h': { label: '近 1 小时', minutes: 60, step: 30 },
  '6h': { label: '近 6 小时', minutes: 360, step: 120 },
  '24h': { label: '近 24 小时', minutes: 720, step: 300 },
}

export function parseK8sCpuCores(raw?: string): number {
  if (!raw) return 0
  const s = raw.trim()
  if (s.endsWith('m')) return (parseFloat(s.slice(0, -1)) || 0) / 1000
  return parseFloat(s) || 0
}

export function parseK8sMemMiB(raw?: string): number {
  if (!raw) return 0
  const m = /^(\d+(?:\.\d+)?)(Ki|Mi|Gi|Ti|K|M|G|T)?$/.exec(raw.trim())
  if (!m) return 0
  const val = parseFloat(m[1])
  const u = m[2]
  if (u === 'Ki') return val / 1024
  if (u === 'Mi') return val
  if (u === 'Gi') return val * 1024
  if (u === 'Ti') return val * 1024 * 1024
  if (u === 'K') return (val * 1e3) / (1024 * 1024)
  if (u === 'M') return (val * 1e6) / (1024 * 1024)
  if (u === 'G') return (val * 1e9) / (1024 * 1024)
  if (u === 'T') return (val * 1e12) / (1024 * 1024)
  return val / (1024 * 1024)
}

export function fmtHm(unixSec: number): string {
  const d = new Date(unixSec * 1000)
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

export function fmtBps(bps: number): string {
  if (bps >= 1024 * 1024) return `${(bps / (1024 * 1024)).toFixed(2)} MB/s`
  if (bps >= 1024) return `${(bps / 1024).toFixed(1)} KB/s`
  return `${Math.round(bps)} B/s`
}
