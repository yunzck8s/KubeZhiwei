// 告警受控自愈（Guarded Auto-Remediation）前端领域类型与纯函数归一化/校验工具

export type RemediationMode = 'off' | 'approval' | 'auto'

export interface AgentRemediationSettings {
  mode: RemediationMode
  allowed_namespaces: string[]
  excluded_workloads: string[]
  cooldown_minutes: number
  max_actions_per_hour: number
  external_console_url: string
}

export type RemediationStatus =
  | 'pending_approval'
  | 'executing'
  | 'executed'
  | 'failed'
  | 'rejected'
  | 'expired'
export type RemediationRiskTier = 'L1' | 'L2'

export interface RemediationVerification {
  passed: boolean
  detail: string
  checked_at: string
  duration_ms: number
}

export interface RemediationAction {
  id: string
  tool: string
  risk_tier: RemediationRiskTier
  namespace: string
  target_kind: string
  target_name: string
  owner_workload?: string
  summary: string
  reason: string
  from_replicas?: number
  to_replicas?: number
  from_image?: string
  to_image?: string
  target_revision?: number
  status: RemediationStatus
  trigger_source?: 'auto' | 'human_approved'
  degraded_reason?: string
  error?: string
  verification?: RemediationVerification
  created_at: string
  expires_at?: string
  decided_at?: string
  reject_reason?: string
}

export interface RemediationSummary {
  action_id: string
  status: RemediationStatus
  risk_tier: RemediationRiskTier
  summary: string
  expires_at?: string
}

// 与后端 service/agent_provider_store.go systemProtectedNamespaces 保持一致的系统/监控/存储禁区
export const SYSTEM_PROTECTED_NAMESPACES = new Set([
  'kube-system',
  'kube-public',
  'kube-node-lease',
  'vmks',
  'prometheus',
  'monitoring',
  'openebs',
  'velero',
  'ingress-nginx',
  'kube-flannel',
  'calico-system',
  'deepflow',
  'cert-manager',
  'argocd',
  'harbor',
  'longhorn-system',
  'rook-ceph',
  'istio-system',
  'kyverno',
  'gatekeeper-system',
  'kubea-system',
])

export const DEFAULT_REMEDIATION_COOLDOWN_MINUTES = 60
export const DEFAULT_REMEDIATION_MAX_ACTIONS_PER_HOUR = 5

export function isSystemProtectedNamespace(ns: string): boolean {
  return SYSTEM_PROTECTED_NAMESPACES.has(ns.trim().toLowerCase())
}

export function defaultRemediationSettings(): AgentRemediationSettings {
  return {
    mode: 'off',
    allowed_namespaces: [],
    excluded_workloads: [],
    cooldown_minutes: DEFAULT_REMEDIATION_COOLDOWN_MINUTES,
    max_actions_per_hour: DEFAULT_REMEDIATION_MAX_ACTIONS_PER_HOUR,
    external_console_url: '',
  }
}

function normalizeStringList(items?: string[] | null): string[] {
  if (!items || items.length === 0) return []
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of items) {
    const v = raw.trim()
    if (!v || seen.has(v)) continue
    seen.add(v)
    out.push(v)
  }
  return out
}

export function normalizeRemediationSettings(
  raw?: Partial<AgentRemediationSettings> | null,
): AgentRemediationSettings {
  const mode: RemediationMode =
    raw?.mode === 'approval' || raw?.mode === 'auto' ? raw.mode : 'off'
  const cooldown =
    typeof raw?.cooldown_minutes === 'number' && raw.cooldown_minutes > 0
      ? Math.round(raw.cooldown_minutes)
      : DEFAULT_REMEDIATION_COOLDOWN_MINUTES
  const maxPerHour =
    typeof raw?.max_actions_per_hour === 'number' && raw.max_actions_per_hour > 0
      ? Math.round(raw.max_actions_per_hour)
      : DEFAULT_REMEDIATION_MAX_ACTIONS_PER_HOUR
  const url = (raw?.external_console_url ?? '').trim().replace(/\/+$/, '')

  return {
    mode,
    allowed_namespaces: normalizeStringList(raw?.allowed_namespaces),
    excluded_workloads: normalizeStringList(raw?.excluded_workloads),
    cooldown_minutes: cooldown,
    max_actions_per_hour: maxPerHour,
    external_console_url: url,
  }
}

export function validateRemediationSettingsDraft(r: AgentRemediationSettings): string | null {
  for (const ns of r.allowed_namespaces) {
    if (isSystemProtectedNamespace(ns)) {
      return `系统/监控/存储命名空间「${ns}」属于不可绕过的安全禁区，禁止加入自愈白名单`
    }
  }
  if (r.mode !== 'off' && r.allowed_namespaces.length === 0) {
    return '开启「拟定待批」或「受控自愈」时，必须至少配置 1 个业务命名空间白名单'
  }
  if (r.cooldown_minutes < 5 || r.cooldown_minutes > 1440) {
    return '单工作负载冷却时间需在 5 ~ 1440 分钟之间'
  }
  if (r.max_actions_per_hour < 1 || r.max_actions_per_hour > 50) {
    return '全集群每小时自动自愈上限需在 1 ~ 50 次之间'
  }
  if (
    r.external_console_url &&
    !r.external_console_url.startsWith('http://') &&
    !r.external_console_url.startsWith('https://')
  ) {
    return '外部控制台地址必须以 http:// 或 https:// 开头'
  }
  return null
}

const TOOL_LABELS: Record<string, string> = {
  remediate_delete_pod: '重建异常 Pod',
  remediate_rollout_restart: '滚动重启 Deployment',
  remediate_scale_deployment: '水平扩容 Deployment',
  remediate_rollback_deployment: '回滚 Deployment 至上一版本',
}

export function remediationToolLabel(tool: string): string {
  return TOOL_LABELS[tool] ?? tool
}

export interface RemediationPillMeta {
  label: string
  bg: string
  color: string
  accent: string
}

export interface RemediationActionTone {
  accent: string
  badgeBg: string
  badgeColor: string
}

interface RemediationStatusMeta {
  pillLabel: string
  pillBg: string
  pillColor: string
  accent: string
  badgeBg: string
  badgeColor: string
  actionLabel: string
}

const REMEDIATION_STATUS_META: Record<RemediationStatus, RemediationStatusMeta> = {
  pending_approval: {
    pillLabel: '待批自愈',
    pillBg: 'var(--cds-tint-warning)',
    pillColor: 'var(--cds-warning)',
    accent: 'var(--cds-warning)',
    badgeBg: 'var(--cds-tint-warning)',
    badgeColor: 'var(--cds-warning)',
    actionLabel: '待人工审批',
  },
  executing: {
    pillLabel: '自愈执行中',
    pillBg: 'var(--cds-tint-brand)',
    pillColor: 'var(--cds-clay)',
    accent: 'var(--cds-clay)',
    badgeBg: 'var(--cds-tint-brand)',
    badgeColor: 'var(--cds-clay)',
    actionLabel: '自愈执行中',
  },
  executed: {
    pillLabel: '自愈已执行',
    pillBg: 'var(--cds-tint-success)',
    pillColor: 'var(--cds-success)',
    accent: 'var(--cds-success)',
    badgeBg: 'var(--cds-tint-success)',
    badgeColor: 'var(--cds-success)',
    actionLabel: '已自动执行',
  },
  failed: {
    pillLabel: '自愈未生效',
    pillBg: 'var(--cds-tint-error)',
    pillColor: 'var(--cds-error)',
    accent: 'var(--cds-error)',
    badgeBg: 'var(--cds-tint-error)',
    badgeColor: 'var(--cds-error)',
    actionLabel: '执行失败',
  },
  rejected: {
    pillLabel: '自愈已拒绝',
    pillBg: 'var(--cds-surface-3)',
    pillColor: 'var(--cds-text-secondary)',
    accent: 'var(--cds-border-strong)',
    badgeBg: 'var(--cds-alpha-2)',
    badgeColor: 'var(--cds-text-tertiary)',
    actionLabel: '已拒绝',
  },
  expired: {
    pillLabel: '待批已过期',
    pillBg: 'var(--cds-surface-3)',
    pillColor: 'var(--cds-text-tertiary)',
    accent: 'var(--cds-border-strong)',
    badgeBg: 'var(--cds-alpha-2)',
    badgeColor: 'var(--cds-text-tertiary)',
    actionLabel: '已过期失效',
  },
}

const DEFAULT_ACTION_TONE: RemediationActionTone = {
  accent: 'var(--cds-border-strong)',
  badgeBg: 'var(--cds-alpha-2)',
  badgeColor: 'var(--cds-text-tertiary)',
}

export function remediationPillMeta(
  summary?: RemediationSummary | null,
): RemediationPillMeta | null {
  if (!summary) return null
  const meta = REMEDIATION_STATUS_META[summary.status as RemediationStatus]
  if (!meta) return null
  return {
    label: meta.pillLabel,
    bg: meta.pillBg,
    color: meta.pillColor,
    accent: meta.accent,
  }
}

export function remediationActionTone(status: RemediationStatus | string): RemediationActionTone {
  const meta = REMEDIATION_STATUS_META[status as RemediationStatus]
  if (!meta) return DEFAULT_ACTION_TONE
  return {
    accent: meta.accent,
    badgeBg: meta.badgeBg,
    badgeColor: meta.badgeColor,
  }
}

export function remediationActionStatusLabel(act: RemediationAction): string {
  if (act.status === 'executed' && act.trigger_source === 'human_approved') {
    return '已人工批准执行'
  }
  return REMEDIATION_STATUS_META[act.status as RemediationStatus]?.actionLabel ?? act.status
}
