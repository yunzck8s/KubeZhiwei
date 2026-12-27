// Pod 行内操作菜单、容器自动选择、YAML 规范化与右栏状态纯模型（零 React/DOM 依赖，供 node --test 直测）。
import type { Job, Pod } from '../../api/types.ts'
import {
  nativeSidecarNames,
  podExecContainerOptions,
  podLogContainerOptions,
  podReadyCounts,
  podRestartCount,
  podSteadyStateContainers,
  podStatus,
  resolvePodOwner,
} from '../../lib/pod.ts'
import type { PodOwnerRef, PodStatusLike } from '../../lib/pod.ts'
import type { ScopeLevel } from '../../lib/rbac.ts'
import { statusTagColor } from '../../lib/status.ts'

export type ContainerOpt = { value: string; label: string }

export type ResourceKind = 'pod' | 'deployment' | 'statefulset' | 'daemonset' | 'job' | 'cronjob'

export type RightPaneState =
  | null
  | { kind: 'detail'; name: string; namespace: string; raw?: unknown }
  | { kind: 'job'; name: string; namespace: string }
  | {
      kind: 'logs'
      name: string
      namespace: string
      pod?: Pod
      containers: ContainerOpt[]
      defaultPrevious?: boolean
      triggerKey?: number
    }
  | {
      kind: 'terminal'
      name: string
      namespace: string
      pod?: Pod
      containers: ContainerOpt[]
    }
  | { kind: 'events'; resourceKind?: ResourceKind; name: string; namespace: string }
  | {
      kind: 'yaml'
      resourceKind: ResourceKind
      name: string
      namespace: string
      raw: unknown
    }
  | { kind: 'dump'; name: string; namespace: string; pod: Pod }

export type PodDotKind = 'ready' | 'running' | 'warning' | 'error' | 'unknown'

/** 删除某资源后，判断当前右栏是否正指向该资源（若匹配则应同步关闭右栏） */
export function doesDeleteTargetMatchRightPane(
  rightPane: RightPaneState,
  kind: string,
  name: string,
  namespace: string,
): boolean {
  if (!rightPane || !name || !namespace) return false
  if (rightPane.name !== name || rightPane.namespace !== namespace) return false
  if (kind === 'pod') {
    return (
      rightPane.kind === 'logs' ||
      rightPane.kind === 'terminal' ||
      rightPane.kind === 'dump' ||
      (rightPane.kind === 'events' && (!rightPane.resourceKind || rightPane.resourceKind === 'pod')) ||
      (rightPane.kind === 'yaml' && rightPane.resourceKind === 'pod')
    )
  }
  if (kind === 'deployment') {
    return (
      (rightPane.kind === 'events' && rightPane.resourceKind === 'deployment') ||
      (rightPane.kind === 'yaml' && rightPane.resourceKind === 'deployment')
    )
  }
  if (kind === 'statefulset' || kind === 'daemonset') {
    return (
      (rightPane.kind === 'events' && rightPane.resourceKind === kind) ||
      (rightPane.kind === 'yaml' && rightPane.resourceKind === kind)
    )
  }
  if (kind === 'job') {
    return (
      rightPane.kind === 'job' ||
      (rightPane.kind === 'events' && rightPane.resourceKind === 'job') ||
      (rightPane.kind === 'yaml' && rightPane.resourceKind === 'job')
    )
  }
  if (kind === 'cronjob') {
    return (
      rightPane.kind === 'detail' ||
      (rightPane.kind === 'events' && rightPane.resourceKind === 'cronjob') ||
      (rightPane.kind === 'yaml' && rightPane.resourceKind === 'cronjob')
    )
  }
  return false
}

/**
 * 校验用户已选容器并计算日志默认容器（对齐 RuntimeDiagTabs.tsx:51-67）：
 * - 若 containerSel 仍在当前 containers 列表内，沿用之；
 * - 否则在 Init:* / Init:CrashLoopBackOff 等场景下优先选中正在等待、非零退出或运行中的 Init 容器；
 * - 最后回退到列表首项。
 */
export function resolveDefaultLogContainer(
  pod: PodStatusLike | undefined,
  containerOptions: readonly ContainerOpt[],
  containerSel?: string,
): string {
  if (containerSel && containerOptions.some((o) => o.value === containerSel)) {
    return containerSel
  }
  const initStatuses = pod?.status?.initContainerStatuses ?? []
  const sidecars = nativeSidecarNames(pod?.spec)
  const activeOrFailedInit = initStatuses.find((cs) => {
    if (cs.state?.waiting) return true
    if (cs.state?.terminated && cs.state.terminated.exitCode !== 0) return true
    if (cs.state?.running) {
      return !(sidecars.has(cs.name ?? '') && cs.started)
    }
    return false
  })
  if (activeOrFailedInit?.name && containerOptions.some((o) => o.value === activeOrFailedInit.name)) {
    return activeOrFailedInit.name
  }
  return containerOptions[0]?.value ?? ''
}

/** 校验用户已选 Exec 容器是否仍在当前 Pod 可进入容器列表中，否则回退首项 */
export function resolveDefaultExecContainer(
  containerOptions: readonly ContainerOpt[],
  containerSel?: string,
): string {
  if (containerSel && containerOptions.some((o) => o.value === containerSel)) {
    return containerSel
  }
  return containerOptions[0]?.value ?? ''
}

/** 判定 Pod 是否允许打开容器终端；不可用时返回明确的 Tooltip 原因 */
export function getPodExecDisabledReason(pod?: PodStatusLike | null): string | null {
  if (!pod) return 'Pod 信息不可用'
  if (pod.metadata?.deletionTimestamp) {
    return 'Pod 正在销毁中 (Terminating)，无法进入终端'
  }
  const st = podStatus(pod)
  const phase = pod.status?.phase ?? 'Unknown'
  if (phase !== 'Running') {
    return `Pod 当前状态为 ${st.label}，仅 Running 状态支持容器终端`
  }
  const execOpts = podExecContainerOptions(pod.spec)
  if (execOpts.length === 0) {
    return '该 Pod 暂无可进入终端的常驻容器'
  }
  const steadyNames = new Set(
    podSteadyStateContainers(pod.spec)
      .map((c) => (c as { name?: string }).name)
      .filter((n): n is string => Boolean(n)),
  )
  const allStatuses = [...(pod.status?.containerStatuses ?? []), ...(pod.status?.initContainerStatuses ?? [])].filter(
    (cs) => !cs.name || steadyNames.size === 0 || steadyNames.has(cs.name),
  )
  if (allStatuses.length > 0 && !allStatuses.some((cs) => Boolean(cs.state?.running))) {
    return `Pod 当前无运行中的容器（${st.label}），无法进入终端`
  }
  return null
}

/** 为缺少 apiVersion/kind 的 K8s 资源对象补齐标准 TypeMeta，确保导出和 applyYaml 可直接提交 */
export function normalizeResourceForYaml(
  raw: unknown,
  defaults?: { apiVersion?: string; kind?: string },
): unknown {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return raw
  const obj = raw as Record<string, unknown>
  const apiVersion = (typeof obj.apiVersion === 'string' && obj.apiVersion.trim()) || defaults?.apiVersion
  const kind = (typeof obj.kind === 'string' && obj.kind.trim()) || defaults?.kind
  if (!apiVersion && !kind) return raw
  const rest: Record<string, unknown> = { ...obj }
  delete rest.apiVersion
  delete rest.kind
  return {
    ...(apiVersion ? { apiVersion } : {}),
    ...(kind ? { kind } : {}),
    ...rest,
  }
}

export function buildPodHistoryLogsUrl(pod: PodStatusLike): string {
  const ns = pod.metadata?.namespace ?? ''
  const name = pod.metadata?.name ?? ''
  const q = new URLSearchParams({ tab: 'k8s', namespace: ns, pod: name })
  return `/logs?${q.toString()}`
}

export function buildPodAiDiagnoseUrl(pod: PodStatusLike, cluster?: string): string {
  const ns = pod.metadata?.namespace ?? ''
  const name = pod.metadata?.name ?? ''
  const st = podStatus(pod)
  const restarts = podRestartCount(pod)
  const nodeName = (pod.spec as { nodeName?: string } | undefined)?.nodeName
  const prompt = `请诊断集群 ${cluster || '当前集群'} 命名空间 ${ns} 下 Pod ${name}（状态 ${st.label}，累计重启 ${restarts} 次${nodeName ? `，所在节点 ${nodeName}` : ''}）的异常原因并给出排查建议。`
  const q = new URLSearchParams({ new: '1', prompt })
  return `/ai-assistant?${q.toString()}`
}

export function buildPodKubectlLogsCmd(pod: PodStatusLike, container?: string): string {
  const ns = pod.metadata?.namespace ?? 'default'
  const name = pod.metadata?.name ?? ''
  const logOpts = podLogContainerOptions(pod.spec)
  const targetContainer = container || resolveDefaultLogContainer(pod, logOpts)
  const containerPart = targetContainer && logOpts.length > 1 ? ` -c ${targetContainer}` : ''
  return `kubectl logs -n ${ns} ${name}${containerPart}`
}

export function resolvePodStatusDotKind(pod: PodStatusLike): PodDotKind {
  const st = podStatus(pod)
  if (st.ok) return 'ready'
  const color = statusTagColor(st.label)
  if (color === 'error') return 'error'
  if (color === 'warning') return 'warning'
  if (color === 'processing') return 'running'
  return 'unknown'
}

export interface PodMenuPermSpec {
  key: string
  label: string
  group: 'inspect' | 'ops' | 'nav' | 'danger'
  perm: string | string[]
  scopeLevel?: ScopeLevel
  disabled?: boolean
  tooltip?: string
  url?: string
  danger?: boolean
}

export interface PodMenuDescriptor {
  header: {
    name: string
    namespace: string
    statusLabel: string
    statusOk: boolean
    dotKind: PodDotKind
    ready: number
    total: number
    restarts: number
    nodeName: string
    podIP: string
  }
  owner: PodOwnerRef | null
  execDisabledReason: string | null
  logContainers: ContainerOpt[]
  execContainers: ContainerOpt[]
  defaultLogContainer: string
  kubectlLogsCmd: string
  historyLogsUrl: string
  aiDiagnoseUrl: string
  deleteLabel: '删除并重建 Pod' | '删除 Pod'
  items: PodMenuPermSpec[]
}

export function jobDuration(j: Job): string {
  const start = j.status?.startTime ? new Date(j.status.startTime).getTime() : NaN
  if (Number.isNaN(start)) return '—'
  const end = j.status?.completionTime ? new Date(j.status.completionTime).getTime() : Date.now()
  let s = Math.floor((end - start) / 1000)
  if (s < 0) s = 0
  if (s >= 3600) return `${Math.floor(s / 3600)}h${Math.floor((s % 3600) / 60)}m`
  if (s >= 60) return `${Math.floor(s / 60)}m${s % 60}s`
  return `${s}s`
}

export function jobStatus(j: Job): { label: string; ok: boolean } {
  const target = j.spec?.completions ?? 1
  if ((j.status?.succeeded ?? 0) >= target && target > 0) return { label: 'Complete', ok: true }
  if ((j.status?.failed ?? 0) > 0) return { label: 'Failed', ok: false }
  if ((j.status?.active ?? 0) > 0) return { label: 'Running', ok: true }
  return { label: 'Pending', ok: false }
}

/** 生成 Pod `...` 操作菜单的纯结构化描述（含上下文头、4 个分组、跳转 URL 与精确 RBAC 权限绑定） */
export function buildPodMenuDescriptor(
  pod: PodStatusLike,
  ctx: {
    cluster: string
    namespaceFallback?: string
    hideOwner?: boolean
    hideNode?: boolean
    hideDump?: boolean
    hideDelete?: boolean
  },
): PodMenuDescriptor {
  const name = pod.metadata?.name ?? ''
  const namespace = pod.metadata?.namespace || ctx.namespaceFallback || ''
  const podForHelpers: PodStatusLike =
    namespace && !pod.metadata?.namespace
      ? { ...pod, metadata: { ...pod.metadata, namespace } }
      : pod
  const st = podStatus(podForHelpers)
  const { ready, total } = podReadyCounts(podForHelpers)
  const restarts = podRestartCount(podForHelpers)
  const nodeName = (pod.spec as { nodeName?: string } | undefined)?.nodeName ?? ''
  const podIP = (pod.status as { podIP?: string } | undefined)?.podIP ?? ''
  const owner = resolvePodOwner(podForHelpers)
  const execDisabledReason = getPodExecDisabledReason(podForHelpers)
  const logContainers = podLogContainerOptions(podForHelpers.spec)
  const execContainers = podExecContainerOptions(podForHelpers.spec)
  const defaultLogContainer = resolveDefaultLogContainer(podForHelpers, logContainers)
  const historyLogsUrl = buildPodHistoryLogsUrl(podForHelpers)
  const aiDiagnoseUrl = buildPodAiDiagnoseUrl(podForHelpers, ctx.cluster)
  const kubectlLogsCmd = buildPodKubectlLogsCmd(podForHelpers, defaultLogContainer)
  const deleteLabel = owner ? '删除并重建 Pod' : '删除 Pod'

  const items: PodMenuPermSpec[] = [
    { key: 'detail', label: '详情', group: 'inspect', perm: 'pod.read', scopeLevel: 'namespace' },
    { key: 'logs', label: '实时日志', group: 'inspect', perm: 'pod.log.read', scopeLevel: 'namespace' },
    ...(restarts > 0
      ? [{ key: 'prev-logs', label: `崩溃前日志 (重启 ${restarts} 次)`, group: 'inspect' as const, perm: 'pod.log.read', scopeLevel: 'namespace' as const }]
      : []),
    { key: 'history-logs', label: '历史日志(探索器)', group: 'inspect', perm: 'log.read', scopeLevel: 'namespace', url: historyLogsUrl },
    {
      key: 'terminal',
      label: '容器终端',
      group: 'inspect',
      perm: 'pod.exec',
      scopeLevel: 'namespace',
      disabled: Boolean(execDisabledReason),
      tooltip: execDisabledReason ?? undefined,
    },
    { key: 'events', label: '事件', group: 'inspect', perm: 'event.read', scopeLevel: 'namespace' },
    { key: 'yaml', label: '查看/编辑 YAML', group: 'inspect', perm: ['pod.read', 'apply.yaml'], scopeLevel: 'namespace' },
    { key: 'ai-diagnose', label: 'AI 根因诊断', group: 'ops', perm: 'agent.chat', url: aiDiagnoseUrl },
    ...(!ctx.hideDump
      ? [{ key: 'dump', label: '触发堆 Dump', group: 'ops' as const, perm: 'oom.manage', scopeLevel: 'namespace' as const }]
      : []),
    ...(!ctx.hideOwner && owner?.route
      ? [
          {
            key: 'owner',
            label: `所属控制器 (${owner.kind})`,
            group: 'nav' as const,
            perm: owner.kind === 'Node' ? 'cluster.node.read' : 'workload.read',
            scopeLevel: (owner.kind === 'Node' ? 'cluster' : 'namespace') as ScopeLevel,
            url: owner.route,
          },
        ]
      : []),
    ...(!ctx.hideNode && nodeName
      ? [
          {
            key: 'node',
            label: `所在节点 (${nodeName})`,
            group: 'nav' as const,
            perm: 'cluster.node.read',
            scopeLevel: 'cluster' as const,
            url: `/nodes/${encodeURIComponent(nodeName)}`,
          },
        ]
      : []),
    { key: 'copy-name', label: '复制 Pod 名', group: 'nav', perm: 'pod.read', scopeLevel: 'namespace' },
    ...(podIP
      ? [{ key: 'copy-ip', label: '复制 Pod IP', group: 'nav' as const, perm: 'pod.read', scopeLevel: 'namespace' as const }]
      : []),
    { key: 'copy-kubectl', label: '复制 kubectl logs', group: 'nav', perm: 'pod.read', scopeLevel: 'namespace' },
    ...(!ctx.hideDelete
      ? [{ key: 'delete', label: deleteLabel, group: 'danger' as const, perm: 'pod.write', scopeLevel: 'namespace' as const, danger: true }]
      : []),
  ]

  return {
    header: {
      name,
      namespace,
      statusLabel: st.label,
      statusOk: st.ok,
      dotKind: resolvePodStatusDotKind(pod),
      ready,
      total,
      restarts,
      nodeName,
      podIP,
    },
    owner,
    execDisabledReason,
    logContainers,
    execContainers,
    defaultLogContainer,
    kubectlLogsCmd,
    historyLogsUrl,
    aiDiagnoseUrl,
    deleteLabel,
    items,
  }
}
