// 节点（Node）行内操作菜单、URL 深链与事件精确匹配纯模型（零 React/DOM 依赖，供 node --test 直测）。
import type { NodeDetail, NodeMetric } from '../../api/types.ts'
import { nodeRoles, nodeStatus } from '../../lib/node.ts'
import type { ScopeLevel } from '../../lib/rbac.ts'
import { buildNodeGrafanaHref } from '../grafana/grafanaModel.ts'

export type NodeTab = 'overview' | 'labels' | 'pods' | 'events' | 'yaml'

export type NodeDotKind = 'ready' | 'warning' | 'error' | 'muted'

export type NodeStatusColor = 'success' | 'warning' | 'error' | 'default'

const VALID_NODE_TABS: readonly NodeTab[] = ['overview', 'labels', 'pods', 'events', 'yaml']

export function resolveNodeTabParam(raw: string | null): NodeTab {
  if (!raw) return 'overview'
  return VALID_NODE_TABS.includes(raw as NodeTab) ? (raw as NodeTab) : 'overview'
}

export function isNodeRetired(node: NodeDetail): boolean {
  return (node.spec?.taints ?? []).some((t) => t.key === 'kubea.io/retired')
}

export function extractNodeInternalIp(node: NodeDetail): string {
  return node.status?.addresses?.find((a) => a.type === 'InternalIP')?.address?.trim() ?? ''
}

/** 精确匹配节点自身事件（Kind 为 Node 或缺省且名称全等），避免 worker1 误伤 worker12 或 Pod/worker1 */
export function matchNodeEvent(ev: { object?: string }, nodeName: string): boolean {
  if (!nodeName) return false
  const obj = ev.object ?? ''
  const slashIdx = obj.indexOf('/')
  const objKind = slashIdx >= 0 ? obj.slice(0, slashIdx).toLowerCase() : ''
  const objName = slashIdx >= 0 ? obj.slice(slashIdx + 1) : obj
  return objName === nodeName && (!objKind || objKind === 'node')
}

export function buildNodeKubectlDescribeCmd(name: string): string {
  return `kubectl describe node ${name}`
}

export function buildNodeKubectlCordonCmd(name: string, unschedulable: boolean): string {
  return unschedulable ? `kubectl uncordon ${name}` : `kubectl cordon ${name}`
}

export function buildNodeKubectlDrainCmd(name: string): string {
  return `kubectl drain ${name} --ignore-daemonsets --delete-emptydir-data`
}

export function buildNodeAiDiagnoseUrl(
  node: NodeDetail,
  ctx: { cluster?: string; metric?: NodeMetric; podCount?: number } = {},
): string {
  const name = node.metadata?.name ?? ''
  const st = nodeStatus(node)
  const retired = isNodeRetired(node)
  const roles = nodeRoles(node)
  const internalIp = extractNodeInternalIp(node)
  const statusText = retired ? `${st.label} / 退役中` : st.label
  const parts: string[] = [`角色 ${roles}`, `状态 ${statusText}`]
  if (internalIp) parts.push(`内网 IP ${internalIp}`)
  if (ctx.metric) {
    parts.push(`CPU ${ctx.metric.cpuPercent}%`, `内存 ${ctx.metric.memPercent}%`)
  }
  if (ctx.podCount != null) {
    const capPods = node.status?.capacity?.pods
    parts.push(capPods ? `Pod ${ctx.podCount}/${capPods}` : `Pod ${ctx.podCount}`)
  }
  const prompt = `请诊断集群 ${ctx.cluster || '当前集群'} 下节点 ${name}（${parts.join('，')}）的健康状况、资源瓶颈或调度异常原因并给出排查建议。`
  const q = new URLSearchParams({ new: '1', prompt })
  return `/ai-assistant?${q.toString()}`
}

export interface NodeMenuPermSpec {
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

export interface NodeMenuDescriptor {
  header: {
    name: string
    statusLabel: string
    statusColor: NodeStatusColor
    dotKind: NodeDotKind
    metricLabel: string
    metricValue: string
    metricWarn: boolean
    secondaryText: string
    secondaryTitle: string
  }
  unschedulable: boolean
  retired: boolean
  internalIp: string
  roles: string
  grafanaUrl: string
  aiDiagnoseUrl: string
  items: NodeMenuPermSpec[]
}

/** 生成节点行内 `...` 操作菜单的纯结构化描述（上下文头、四语义分组、精确 RBAC 权限绑定） */
export function buildNodeMenuDescriptor(
  node: NodeDetail,
  ctx: { cluster: string; metric?: NodeMetric; podCount?: number; busy?: boolean },
): NodeMenuDescriptor {
  const name = node.metadata?.name ?? ''
  const st = nodeStatus(node)
  const retired = isNodeRetired(node)
  const unschedulable = node.spec?.unschedulable === true
  const roles = nodeRoles(node)
  const internalIp = extractNodeInternalIp(node)

  let dotKind: NodeDotKind = 'ready'
  let statusColor: NodeStatusColor = 'success'
  let statusLabel = st.label
  if (st.tone === 'notready') {
    dotKind = 'error'
    statusColor = 'error'
  } else if (retired) {
    dotKind = 'warning'
    statusColor = 'warning'
    statusLabel = '退役中'
  } else if (st.tone === 'isolated') {
    dotKind = 'muted'
    statusColor = 'default'
  }

  const capPods = Number(node.status?.capacity?.pods ?? 0)
  const hasPodCount = ctx.podCount != null
  const metricLabel = hasPodCount ? 'Pods' : '角色'
  const metricValue = hasPodCount
    ? capPods > 0
      ? `${ctx.podCount}/${capPods}`
      : String(ctx.podCount)
    : roles
  const metricWarn = hasPodCount
    ? (capPods > 0 && ctx.podCount! / capPods >= 0.85) || st.tone === 'notready'
    : st.tone === 'notready'

  const secondaryText = internalIp || roles
  const secondaryTitle = internalIp ? `${internalIp} · ${roles}` : roles

  const detailBase = `/nodes/${encodeURIComponent(name)}`
  const grafanaUrl = buildNodeGrafanaHref({ nodeName: name, internalIp: internalIp || undefined })
  const aiDiagnoseUrl = buildNodeAiDiagnoseUrl(node, {
    cluster: ctx.cluster,
    metric: ctx.metric,
    podCount: ctx.podCount,
  })

  const items: NodeMenuPermSpec[] = [
    { key: 'detail', label: '详情', group: 'inspect', perm: 'cluster.node.read', scopeLevel: 'cluster', url: detailBase },
    { key: 'pods', label: '节点 Pods', group: 'inspect', perm: 'cluster.node.read', scopeLevel: 'cluster', url: `${detailBase}?tab=pods` },
    { key: 'events', label: '事件', group: 'inspect', perm: 'event.read', scopeLevel: 'namespace' },
    { key: 'grafana', label: '监控大盘', group: 'inspect', perm: 'monitor.observability.read', scopeLevel: 'cluster', url: grafanaUrl },
    {
      key: 'yaml',
      label: '查看/编辑 YAML',
      group: 'inspect',
      perm: ['cluster.node.read', 'cluster.node.write'],
      scopeLevel: 'cluster',
    },
    {
      key: 'cordon',
      label: unschedulable ? '恢复调度' : '隔离节点',
      group: 'ops',
      perm: 'cluster.node.write',
      scopeLevel: 'cluster',
      disabled: ctx.busy,
    },
    { key: 'labels', label: '编辑标签', group: 'ops', perm: 'cluster.node.write', scopeLevel: 'cluster' },
    { key: 'taints', label: '设置污点', group: 'ops', perm: 'cluster.node.write', scopeLevel: 'cluster' },
    { key: 'ai-diagnose', label: 'AI 根因诊断', group: 'ops', perm: 'agent.chat', url: aiDiagnoseUrl },
    {
      key: 'copy-name',
      label: '复制节点名称',
      group: 'nav',
      perm: 'cluster.node.read',
      scopeLevel: 'cluster',
      copyValue: name,
      copyLabel: '节点名称',
    },
    ...(internalIp
      ? [
          {
            key: 'copy-ip',
            label: `复制内网 IP (${internalIp})`,
            group: 'nav' as const,
            perm: 'cluster.node.read',
            scopeLevel: 'cluster' as const,
            copyValue: internalIp,
            copyLabel: '内网 IP',
          },
        ]
      : []),
    {
      key: 'copy-describe',
      label: '复制 kubectl describe',
      group: 'nav',
      perm: 'cluster.node.read',
      scopeLevel: 'cluster',
      copyValue: buildNodeKubectlDescribeCmd(name),
      copyLabel: ' kubectl describe 命令',
    },
    {
      key: 'copy-cordon',
      label: unschedulable ? '复制 kubectl uncordon' : '复制 kubectl cordon',
      group: 'nav',
      perm: 'cluster.node.read',
      scopeLevel: 'cluster',
      copyValue: buildNodeKubectlCordonCmd(name, unschedulable),
      copyLabel: unschedulable ? ' kubectl uncordon 命令' : ' kubectl cordon 命令',
    },
    {
      key: 'copy-drain',
      label: '复制 kubectl drain',
      group: 'nav',
      perm: 'cluster.node.read',
      scopeLevel: 'cluster',
      copyValue: buildNodeKubectlDrainCmd(name),
      copyLabel: ' kubectl drain 命令',
    },
    {
      key: 'drain',
      label: '排水 Drain',
      group: 'danger',
      perm: 'cluster.node.write',
      scopeLevel: 'cluster',
      disabled: ctx.busy,
      danger: true,
    },
    {
      key: 'retire',
      label: retired ? '节点退役（退役中）' : '节点退役',
      group: 'danger',
      perm: 'cluster.node.write',
      scopeLevel: 'cluster',
      disabled: ctx.busy,
      danger: true,
    },
  ]

  return {
    header: {
      name,
      statusLabel,
      statusColor,
      dotKind,
      metricLabel,
      metricValue,
      metricWarn,
      secondaryText,
      secondaryTitle,
    },
    unschedulable,
    retired,
    internalIp,
    roles,
    grafanaUrl,
    aiDiagnoseUrl,
    items,
  }
}
