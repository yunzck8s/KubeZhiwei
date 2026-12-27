// 控制器（Deployment / StatefulSet / DaemonSet / Job / CronJob）行内操作菜单与事件匹配纯模型（零 React/DOM 依赖，供 node --test 直测）。
import type { CronJob, DaemonSet, Deployment, Job, StatefulSet } from '../../api/types.ts'
import type { ScopeLevel } from '../../lib/rbac.ts'
import { workloadStatus } from '../../lib/status.ts'
import { jobDuration, jobStatus } from './podActionsModel.ts'
import type { PodDotKind, ResourceKind } from './podActionsModel.ts'

export type ControllerKind = 'deployment' | 'statefulset' | 'daemonset' | 'job' | 'cronjob'

export type ControllerResource = Deployment | StatefulSet | DaemonSet | Job | CronJob

export type ControllerDotKind = PodDotKind | 'muted'

export type ControllerStatusColor = 'success' | 'info' | 'warning' | 'error' | 'default'

export const CONTROLLER_KIND_LABEL: Record<ControllerKind, string> = {
  deployment: 'Deployment',
  statefulset: 'StatefulSet',
  daemonset: 'DaemonSet',
  job: 'Job',
  cronjob: 'CronJob',
}

const KUBECTL_RESOURCE_ALIAS: Record<ControllerKind, string> = {
  deployment: 'deploy',
  statefulset: 'sts',
  daemonset: 'ds',
  job: 'job',
  cronjob: 'cronjob',
}

interface TemplateWithMeta {
  metadata?: { labels?: Record<string, string> }
  spec?: { containers?: { image?: string }[] }
}

function getPodTemplate(kind: ControllerKind, raw: ControllerResource): TemplateWithMeta | undefined {
  if (kind === 'cronjob') {
    return (raw as CronJob).spec?.jobTemplate?.spec?.template as TemplateWithMeta | undefined
  }
  return (raw as Deployment | StatefulSet | DaemonSet | Job).spec?.template as TemplateWithMeta | undefined
}

/** 镜像地址取尾段：digest 压到前 7 位，空值返回 '—' */
export function shortContainerImage(full: string): string {
  if (!full || full === '—') return '—'
  const last = full.slice(full.lastIndexOf('/') + 1)
  const at = last.indexOf('@sha256:')
  return at >= 0 ? `${last.slice(0, at)}@sha256:${last.slice(at + 8, at + 15)}…` : last
}

/** 提取控制器首个主容器镜像，缺失返回空串 */
export function extractControllerImage(kind: ControllerKind, raw: ControllerResource): string {
  const img = getPodTemplate(kind, raw)?.spec?.containers?.[0]?.image?.trim() ?? ''
  return img && img !== '—' ? img : ''
}

/** 提取控制器关联的 app 标签（模板 labels -> 资源 labels -> 资源名） */
export function extractControllerAppName(kind: ControllerKind, raw: ControllerResource): string {
  const tplLabels = getPodTemplate(kind, raw)?.metadata?.labels
  const ownLabels = raw.metadata?.labels
  return (
    tplLabels?.['app'] ||
    tplLabels?.['app.kubernetes.io/name'] ||
    tplLabels?.['k8s-app'] ||
    ownLabels?.['app'] ||
    ownLabels?.['app.kubernetes.io/name'] ||
    ownLabels?.['k8s-app'] ||
    raw.metadata?.name ||
    ''
  )
}

export function resolveControllerDotKind(color: ControllerStatusColor): ControllerDotKind {
  if (color === 'success') return 'ready'
  if (color === 'error') return 'error'
  if (color === 'warning') return 'warning'
  return 'muted'
}

export function buildControllerHistoryLogsUrl(kind: ControllerKind, raw: ControllerResource): string {
  const ns = raw.metadata?.namespace ?? ''
  const app = extractControllerAppName(kind, raw)
  const q = new URLSearchParams({ tab: 'k8s', namespace: ns })
  if (app) q.set('app', app)
  return `/logs?${q.toString()}`
}

export function buildControllerKubectlDescribeCmd(
  kind: ControllerKind,
  namespace: string,
  name: string,
): string {
  return `kubectl describe ${KUBECTL_RESOURCE_ALIAS[kind]} -n ${namespace || 'default'} ${name}`
}

export function buildControllerKubectlRestartCmd(
  kind: 'deployment' | 'statefulset' | 'daemonset',
  namespace: string,
  name: string,
): string {
  return `kubectl rollout restart ${KUBECTL_RESOURCE_ALIAS[kind]} -n ${namespace || 'default'} ${name}`
}

export function buildJobKubectlLogsCmd(namespace: string, name: string): string {
  return `kubectl logs -n ${namespace || 'default'} job/${name}`
}

interface ControllerSummary {
  statusLabel: string
  statusColor: ControllerStatusColor
  dotKind: ControllerDotKind
  metricLabel: string
  metricValue: string
  metricWarn: boolean
  secondaryText: string
  secondaryTitle?: string
  image: string
  schedule?: string
  suspended?: boolean
  ownerCronJob?: string
  replicas?: number
}

function summarizeController(kind: ControllerKind, raw: ControllerResource): ControllerSummary {
  const image = extractControllerImage(kind, raw)
  const shortImg = image ? shortContainerImage(image) : ''

  if (kind === 'deployment') {
    const d = raw as Deployment
    const st = workloadStatus('deployment', d)
    const ready = d.status?.readyReplicas ?? 0
    const desired = d.spec?.replicas ?? 1
    const ok = st.color === 'success' || st.label === 'Scaled to 0'
    return {
      statusLabel: st.label,
      statusColor: st.color,
      dotKind: resolveControllerDotKind(st.color),
      metricLabel: '就绪',
      metricValue: `${ready}/${desired}`,
      metricWarn: !ok || ready < desired,
      secondaryText: shortImg,
      secondaryTitle: image || undefined,
      image,
      replicas: desired,
    }
  }

  if (kind === 'statefulset') {
    const s = raw as StatefulSet
    const st = workloadStatus('statefulset', s)
    const ready = s.status?.readyReplicas ?? 0
    const desired = s.spec?.replicas ?? 1
    const ok = st.color === 'success' || st.label === 'Scaled to 0'
    return {
      statusLabel: st.label,
      statusColor: st.color,
      dotKind: resolveControllerDotKind(st.color),
      metricLabel: '就绪',
      metricValue: `${ready}/${desired}`,
      metricWarn: !ok || ready < desired,
      secondaryText: shortImg,
      secondaryTitle: image || undefined,
      image,
      replicas: desired,
    }
  }

  if (kind === 'daemonset') {
    const ds = raw as DaemonSet
    const st = workloadStatus('daemonset', ds)
    const ready = ds.status?.numberReady ?? 0
    const desired = ds.status?.desiredNumberScheduled ?? 0
    const ok = st.color === 'success' || st.label === 'No Matching Nodes'
    return {
      statusLabel: st.label,
      statusColor: st.color,
      dotKind: resolveControllerDotKind(st.color),
      metricLabel: '节点',
      metricValue: `${ready}/${desired}`,
      metricWarn: !ok || ready < desired,
      secondaryText: shortImg,
      secondaryTitle: image || undefined,
      image,
    }
  }

  if (kind === 'job') {
    const j = raw as Job
    const st = jobStatus(j)
    const succeeded = j.status?.succeeded ?? 0
    const completions = j.spec?.completions ?? 1
    const statusColor: ControllerStatusColor =
      st.label === 'Failed' ? 'error' : st.label === 'Running' ? 'info' : st.ok ? 'success' : 'warning'
    const dotKind: ControllerDotKind =
      st.label === 'Running' ? 'running' : st.label === 'Failed' ? 'error' : st.ok ? 'ready' : 'warning'
    const dur = jobDuration(j)
    const ownerCronJob = j.metadata?.ownerReferences?.find((o) => o.kind === 'CronJob')?.name
    return {
      statusLabel: st.label,
      statusColor,
      dotKind,
      metricLabel: '完成',
      metricValue: `${succeeded}/${completions}`,
      metricWarn: !st.ok,
      secondaryText: dur !== '—' ? `耗时 ${dur}` : '',
      image,
      ownerCronJob,
    }
  }

  const cj = raw as CronJob
  const suspended = cj.spec?.suspend === true
  const schedule = cj.spec?.schedule ?? ''
  const activeCount = cj.status?.active?.length ?? 0
  return {
    statusLabel: suspended ? '已暂停' : '活跃',
    statusColor: suspended ? 'warning' : 'success',
    dotKind: suspended ? 'warning' : 'ready',
    metricLabel: '活跃',
    metricValue: String(activeCount),
    metricWarn: false,
    secondaryText: schedule || '—',
    secondaryTitle: schedule || undefined,
    image,
    schedule,
    suspended,
  }
}

export function buildControllerAiDiagnoseUrl(
  kind: ControllerKind,
  raw: ControllerResource,
  cluster?: string,
  summaryInput?: ControllerSummary,
): string {
  const ns = raw.metadata?.namespace ?? ''
  const name = raw.metadata?.name ?? ''
  const s = summaryInput ?? summarizeController(kind, raw)
  const extra =
    kind === 'cronjob'
      ? s.schedule
        ? `，调度 ${s.schedule}`
        : ''
      : s.image
        ? `，镜像 ${s.image}`
        : ''
  const prompt = `请诊断集群 ${cluster || '当前集群'} 命名空间 ${ns} 下 ${CONTROLLER_KIND_LABEL[kind]} ${name}（状态 ${s.statusLabel}，${s.metricLabel} ${s.metricValue}${extra}）的异常原因并给出排查建议。`
  const q = new URLSearchParams({ new: '1', prompt })
  return `/ai-assistant?${q.toString()}`
}

/** 精确匹配控制器或 Pod 自身及直属子资源事件，避免前缀包含误伤同名异前缀工作负载 */
export function matchResourceEvent(
  ev: { object?: string },
  kind: ResourceKind,
  name: string,
): boolean {
  if (!name) return false
  const obj = ev.object ?? ''
  const slashIdx = obj.indexOf('/')
  const objKind = slashIdx >= 0 ? obj.slice(0, slashIdx).toLowerCase() : ''
  const objName = slashIdx >= 0 ? obj.slice(slashIdx + 1) : obj
  if (objName === name && (!objKind || objKind === kind)) return true

  const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  if (kind === 'deployment') {
    if (objKind === 'replicaset') return new RegExp(`^${escaped}-[a-z0-9]{5,10}$`).test(objName)
    if (objKind === 'pod') return new RegExp(`^${escaped}-[a-z0-9]{5,10}-[a-z0-9]{5}$`).test(objName)
    return false
  }
  if (kind === 'statefulset') {
    return objKind === 'pod' && new RegExp(`^${escaped}-\\d+$`).test(objName)
  }
  if (kind === 'daemonset' || kind === 'job') {
    return objKind === 'pod' && new RegExp(`^${escaped}-[a-z0-9]{5}$`).test(objName)
  }
  if (kind === 'cronjob') {
    return objKind === 'job' && new RegExp(`^${escaped}-(?:\\d+|manual-[a-z0-9]+)$`).test(objName)
  }
  return false
}

export interface ControllerMenuPermSpec {
  key: string
  label: string
  group: 'inspect' | 'ops' | 'nav' | 'danger'
  perm: string | string[]
  scopeLevel?: ScopeLevel
  disabled?: boolean
  tooltip?: string
  url?: string
  copyValue?: string
  copyLabel?: string
  danger?: boolean
}

export interface ControllerMenuDescriptor {
  kind: ControllerKind
  header: {
    name: string
    namespace: string
    statusLabel: string
    statusColor: ControllerStatusColor
    dotKind: ControllerDotKind
    metricLabel: string
    metricValue: string
    metricWarn: boolean
    secondaryText: string
    secondaryTitle?: string
  }
  replicas?: number
  image: string
  schedule?: string
  suspended?: boolean
  ownerCronJob?: string
  historyLogsUrl?: string
  aiDiagnoseUrl: string
  items: ControllerMenuPermSpec[]
}

/** 生成 5 类控制器 `...` 操作菜单的纯结构化描述（上下文头、4 个语义分组、精确 RBAC 权限绑定） */
export function buildControllerMenuDescriptor(
  kind: ControllerKind,
  raw: ControllerResource,
  ctx: { cluster: string; busy?: boolean },
): ControllerMenuDescriptor {
  const name = raw.metadata?.name ?? ''
  const namespace = raw.metadata?.namespace ?? ''
  const summary = summarizeController(kind, raw)
  const aiDiagnoseUrl = buildControllerAiDiagnoseUrl(kind, raw, ctx.cluster, summary)
  const historyLogsUrl = kind === 'cronjob' ? undefined : buildControllerHistoryLogsUrl(kind, raw)
  const detailBase =
    kind === 'deployment' || kind === 'statefulset' || kind === 'daemonset'
      ? `/workloads/${kind}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`
      : ''
  const describeCmd = buildControllerKubectlDescribeCmd(kind, namespace, name)
  const kindLabel = CONTROLLER_KIND_LABEL[kind]

  const items: ControllerMenuPermSpec[] = []

  if (kind === 'deployment' || kind === 'statefulset' || kind === 'daemonset') {
    items.push(
      { key: 'detail', label: '详情', group: 'inspect', perm: 'workload.read', scopeLevel: 'namespace', url: detailBase },
      { key: 'pods', label: '关联 Pods', group: 'inspect', perm: 'workload.read', scopeLevel: 'namespace', url: `${detailBase}?tab=pods` },
      { key: 'logs', label: '实时日志', group: 'inspect', perm: 'pod.log.read', scopeLevel: 'namespace', url: `${detailBase}?tab=logs` },
      { key: 'history-logs', label: '历史日志(探索器)', group: 'inspect', perm: 'log.read', scopeLevel: 'namespace', url: historyLogsUrl },
      { key: 'events', label: '事件', group: 'inspect', perm: 'event.read', scopeLevel: 'namespace' },
      { key: 'yaml', label: '查看/编辑 YAML', group: 'inspect', perm: ['workload.read', 'workload.write'], scopeLevel: 'namespace' },
    )
  } else if (kind === 'job') {
    items.push(
      { key: 'detail', label: '详情与关联 Pod', group: 'inspect', perm: 'workload.read', scopeLevel: 'namespace' },
      { key: 'history-logs', label: '历史日志(探索器)', group: 'inspect', perm: 'log.read', scopeLevel: 'namespace', url: historyLogsUrl },
      { key: 'events', label: '事件', group: 'inspect', perm: 'event.read', scopeLevel: 'namespace' },
      { key: 'yaml', label: '查看/编辑 YAML', group: 'inspect', perm: ['workload.read', 'apply.yaml'], scopeLevel: 'namespace' },
    )
  } else {
    items.push(
      { key: 'detail', label: '详情与历史 Job', group: 'inspect', perm: 'workload.read', scopeLevel: 'namespace' },
      { key: 'events', label: '事件', group: 'inspect', perm: 'event.read', scopeLevel: 'namespace' },
      { key: 'yaml', label: '查看/编辑 YAML', group: 'inspect', perm: ['workload.read', 'apply.yaml'], scopeLevel: 'namespace' },
    )
  }

  if (kind === 'deployment') {
    items.push(
      { key: 'scale', label: '扩缩容', group: 'ops', perm: 'workload.write', scopeLevel: 'namespace' },
      { key: 'image', label: '改镜像', group: 'ops', perm: 'workload.write', scopeLevel: 'namespace' },
      { key: 'restart', label: '滚动重启', group: 'ops', perm: 'workload.write', scopeLevel: 'namespace', disabled: ctx.busy },
    )
  } else if (kind === 'statefulset') {
    items.push(
      { key: 'scale', label: '扩缩容', group: 'ops', perm: 'workload.write', scopeLevel: 'namespace' },
      { key: 'restart', label: '滚动重启', group: 'ops', perm: 'workload.write', scopeLevel: 'namespace', disabled: ctx.busy },
    )
  } else if (kind === 'daemonset') {
    items.push(
      { key: 'restart', label: '滚动重启', group: 'ops', perm: 'workload.write', scopeLevel: 'namespace', disabled: ctx.busy },
    )
  } else if (kind === 'job') {
    items.push(
      { key: 'trigger', label: '立即重跑', group: 'ops', perm: 'workload.write', scopeLevel: 'namespace', disabled: ctx.busy },
    )
  } else {
    items.push(
      { key: 'trigger', label: '立即触发一次', group: 'ops', perm: 'workload.write', scopeLevel: 'namespace', disabled: ctx.busy },
      {
        key: 'suspend',
        label: summary.suspended ? '恢复调度' : '暂停调度',
        group: 'ops',
        perm: 'workload.write',
        scopeLevel: 'namespace',
        disabled: ctx.busy,
      },
    )
  }

  items.push({
    key: 'ai-diagnose',
    label: 'AI 根因诊断',
    group: 'ops',
    perm: 'agent.chat',
    url: aiDiagnoseUrl,
  })

  if (kind === 'deployment') {
    items.push(
      { key: 'scaling', label: '弹性伸缩 (HPA)', group: 'nav', perm: 'workload.read', scopeLevel: 'namespace', url: `${detailBase}?tab=scaling` },
      { key: 'revisions', label: '版本历史与回滚', group: 'nav', perm: 'workload.read', scopeLevel: 'namespace', url: `${detailBase}?tab=revisions` },
    )
  } else if (kind === 'statefulset') {
    items.push(
      { key: 'storage', label: '存储卷', group: 'nav', perm: 'workload.read', scopeLevel: 'namespace', url: `${detailBase}?tab=storage` },
    )
  } else if (kind === 'daemonset') {
    items.push(
      { key: 'coverage', label: '节点覆盖', group: 'nav', perm: 'workload.read', scopeLevel: 'namespace', url: `${detailBase}?tab=coverage` },
    )
  } else if (kind === 'job' && summary.ownerCronJob) {
    items.push({
      key: 'owner-cronjob',
      label: `所属 CronJob (${summary.ownerCronJob})`,
      group: 'nav',
      perm: 'workload.read',
      scopeLevel: 'namespace',
    })
  }

  items.push({
    key: 'copy-name',
    label: `复制 ${kindLabel} 名称`,
    group: 'nav',
    perm: 'workload.read',
    scopeLevel: 'namespace',
    copyValue: name,
    copyLabel: ` ${kindLabel} 名称`,
  })

  if (kind === 'cronjob' && summary.schedule) {
    items.push({
      key: 'copy-schedule',
      label: '复制 Cron 表达式',
      group: 'nav',
      perm: 'workload.read',
      scopeLevel: 'namespace',
      copyValue: summary.schedule,
      copyLabel: ' Cron 表达式',
    })
  }

  if (summary.image) {
    items.push({
      key: 'copy-image',
      label: '复制完整镜像',
      group: 'nav',
      perm: 'workload.read',
      scopeLevel: 'namespace',
      copyValue: summary.image,
      copyLabel: '完整镜像地址',
    })
  }

  items.push({
    key: 'copy-describe',
    label: '复制 kubectl describe',
    group: 'nav',
    perm: 'workload.read',
    scopeLevel: 'namespace',
    copyValue: describeCmd,
    copyLabel: ' kubectl describe 命令',
  })

  if (kind === 'deployment' || kind === 'statefulset' || kind === 'daemonset') {
    items.push({
      key: 'copy-restart',
      label: '复制 kubectl rollout restart',
      group: 'nav',
      perm: 'workload.read',
      scopeLevel: 'namespace',
      copyValue: buildControllerKubectlRestartCmd(kind, namespace, name),
      copyLabel: ' kubectl rollout restart 命令',
    })
  } else if (kind === 'job') {
    items.push({
      key: 'copy-kubectl-logs',
      label: '复制 kubectl logs',
      group: 'nav',
      perm: 'workload.read',
      scopeLevel: 'namespace',
      copyValue: buildJobKubectlLogsCmd(namespace, name),
      copyLabel: ' kubectl logs 命令',
    })
  }

  items.push({
    key: 'delete',
    label: `删除 ${kindLabel}`,
    group: 'danger',
    perm: 'workload.write',
    scopeLevel: 'namespace',
    danger: true,
  })

  return {
    kind,
    header: {
      name,
      namespace,
      statusLabel: summary.statusLabel,
      statusColor: summary.statusColor,
      dotKind: summary.dotKind,
      metricLabel: summary.metricLabel,
      metricValue: summary.metricValue,
      metricWarn: summary.metricWarn,
      secondaryText: summary.secondaryText,
      secondaryTitle: summary.secondaryTitle,
    },
    replicas: summary.replicas,
    image: summary.image,
    schedule: summary.schedule,
    suspended: summary.suspended,
    ownerCronJob: summary.ownerCronJob,
    historyLogsUrl,
    aiDiagnoseUrl,
    items,
  }
}
