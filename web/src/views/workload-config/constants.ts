import type { NodeDetail } from '../../api/types.ts'
import type { DnsPolicyType, EnvType, LifecycleMode, NodeStatus, ProbeMode } from './types.ts'

export const MONO_FONT = "'JetBrains Mono', monospace"
export const TEXT_MUTED = 'var(--cds-text-tertiary)'
export const TEXT_SECONDARY = 'var(--cds-text-secondary)'
export const BORDER_SUBTLE = 'var(--cds-border-subtle)'
export const BG_SANDBOX = 'var(--cds-surface-1)'
export const C_BRAND = 'var(--cds-interact)'
export const C_SUCCESS = 'var(--cds-success)'
export const C_WARNING = 'var(--cds-warning)'

export const OPS = ['In', 'NotIn', 'Exists', 'DoesNotExist', 'Gt', 'Lt']
export const TOL_OPS = ['Equal', 'Exists']
export const EFFECTS = ['', 'NoSchedule', 'PreferNoSchedule', 'NoExecute']

export const DNS_POLICY_DEFS: { value: DnsPolicyType; label: string; desc: string }[] = [
  {
    value: 'ClusterFirst',
    label: 'ClusterFirst',
    desc: '默认策略：优先通过集群 CoreDNS 解析集群内 Service，未命中时转发上游 DNS（非主机网络推荐）',
  },
  {
    value: 'ClusterFirstWithHostNet',
    label: 'ClusterFirstWithHostNet',
    desc: '主机网络专用：开启 hostNetwork 时仍强制使用集群 CoreDNS，确保能正常解析集群内 Service 域名',
  },
  {
    value: 'Default',
    label: 'Default',
    desc: '继承宿主机 DNS：直接使用所在节点的 /etc/resolv.conf 配置，无法解析集群内部 Service 域名',
  },
  {
    value: 'None',
    label: 'None',
    desc: '纯自定义 DNS：忽略集群与宿主机默认 DNS 环境，完全由下方 dnsConfig 参数决定',
  },
]

export const RESOURCE_PRESETS: { label: string; reqCpu: string; reqMem: string; limCpu: string; limMem: string }[] = [
  { label: '0.5C / 1Gi', reqCpu: '250m', reqMem: '512Mi', limCpu: '500m', limMem: '1Gi' },
  { label: '1C / 2Gi', reqCpu: '500m', reqMem: '1Gi', limCpu: '1', limMem: '2Gi' },
  { label: '2C / 4Gi', reqCpu: '1', reqMem: '2Gi', limCpu: '2', limMem: '4Gi' },
  { label: '4C / 8Gi', reqCpu: '2', reqMem: '4Gi', limCpu: '4', limMem: '8Gi' },
]

export const ENV_TYPE_OPTIONS: { value: EnvType; label: string }[] = [
  { value: 'value', label: '直接值 (value)' },
  { value: 'configMapKeyRef', label: 'ConfigMap 键' },
  { value: 'secretKeyRef', label: 'Secret 键' },
  { value: 'fieldRef', label: 'Pod 字段 (fieldRef)' },
]

export const PROBE_MODE_OPTIONS: { value: ProbeMode; label: string }[] = [
  { value: 'none', label: '未启用' },
  { value: 'httpGet', label: 'HTTP GET' },
  { value: 'tcpSocket', label: 'TCP Socket' },
  { value: 'exec', label: 'Exec 命令' },
  { value: 'grpc', label: 'gRPC' },
]

export const LIFECYCLE_OPTIONS: { value: LifecycleMode; label: string }[] = [
  { value: 'none', label: '未启用' },
  { value: 'exec', label: 'Exec 命令' },
  { value: 'httpGet', label: 'HTTP GET' },
  { value: 'tcpSocket', label: 'TCP Socket' },
]

export function fmtMem(v?: string): string {
  if (!v) return '?'
  const m = v.match(/^(\d+(?:\.\d+)?)(Ki|Mi|Gi|Ti)?$/)
  if (!m) return v
  let ki = Number(m[1])
  const unit = m[2]
  if (unit === 'Mi') ki *= 1024
  else if (unit === 'Gi') ki *= 1024 * 1024
  else if (unit === 'Ti') ki *= 1024 * 1024 * 1024
  else if (!unit) ki = ki / 1024
  const gi = ki / (1024 * 1024)
  return `${gi >= 10 ? Math.round(gi) : gi.toFixed(1)}Gi`
}

export const nodeStatusColor = (st: NodeStatus) =>
  st === 'Ready' ? C_SUCCESS : st === 'SchedDisabled' ? C_WARNING : TEXT_MUTED

export const nodeStatusLabel = (st: NodeStatus) =>
  st === 'SchedDisabled' ? '调度已禁用' : st === 'Ready' ? 'Ready' : 'NotReady'

export function nodeMeta(n: NodeDetail): { zone: string; spec: string; status: NodeStatus; taint?: string } {
  const labels = n.metadata?.labels ?? {}
  const zone = labels['topology.kubernetes.io/zone'] || labels['failure-domain.beta.kubernetes.io/zone'] || '—'
  const cpu = n.status?.capacity?.cpu ?? '?'
  const spec = `${cpu} vCPU · ${fmtMem(n.status?.capacity?.memory)}`
  const ready = (n.status?.conditions ?? []).some((c) => c.type === 'Ready' && c.status === 'True')
  const status: NodeStatus = n.spec?.unschedulable === true ? 'SchedDisabled' : ready ? 'Ready' : 'NotReady'
  const taints = n.spec?.taints ?? []
  const taint = taints.length ? taints[0].key + (taints.length > 1 ? ` +${taints.length - 1}` : '') : undefined
  return { zone, spec, status, taint }
}
