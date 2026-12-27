// 工具确认决策前端策略：识别 K8s 写操作、Secret 带外（OOB）安全填报、单次审批约束与高风险命名空间/命令行旁路预警。
// 保持零 React / DOM 依赖，供 McpToolDecisionCard、ToolPreviewBanner 与 node:test 单测共用。
import { isSystemProtectedNamespace } from './remediation.ts'

export const K8S_WRITE_TOOL_NAMES = new Set([
  'k8s_rollout_restart',
  'k8s_scale_workload',
  'k8s_rollback_workload',
  'k8s_delete_pod',
  'k8s_patch_configmap',
  'k8s_apply_yaml',
  'k8s_prepare_secret_update',
  'k8s_delete_resource',
  'k8s_node_operate',
  'k8s_helm_rollback',
  'k8s_velero_backup',
])

const SECRET_OOB_TOOL_NAME = 'k8s_prepare_secret_update'

const KUBERNETES_READONLY_RE =
  /^(?:(?:get|list|describe|logs?|top|events)_|.*_(?:get|list|describe|logs?|top|events))$/i

const KUBECTL_MUTATING_VERBS =
  'delete|apply|patch|edit|replace|scale|autoscale|drain|cordon|uncordon|taint|label|annotate|create|expose|run|set|cp|exec'
const KUBECTL_FLAG_GROUP = `(?:--?[a-zA-Z0-9_-]+(?:=[^\\s;|&]+|\\s+(?!(?:${KUBECTL_MUTATING_VERBS}|rollout)\\b)[^\\s;|&-]+)?\\s+)*`
const KUBECTL_MUTATING_RE = new RegExp(`\\bkubectl\\s+${KUBECTL_FLAG_GROUP}(?:${KUBECTL_MUTATING_VERBS})\\b`, 'i')
const KUBECTL_ROLLOUT_MUTATING_RE = new RegExp(
  `\\bkubectl\\s+${KUBECTL_FLAG_GROUP}rollout\\s+(?!status\\b|history\\b)[a-z]+`,
  'i',
)

const HELM_MUTATING_VERBS = 'install|upgrade|uninstall|delete|rollback'
const HELM_FLAG_GROUP = `(?:--?[a-zA-Z0-9_-]+(?:=[^\\s;|&]+|\\s+(?!(?:${HELM_MUTATING_VERBS})\\b)[^\\s;|&-]+)?\\s+)*`
const HELM_MUTATING_RE = new RegExp(`\\bhelm\\s+${HELM_FLAG_GROUP}(?:${HELM_MUTATING_VERBS})\\b`, 'i')
const HOST_K8S_ADMIN_CONF_RE = /\/etc\/kubernetes\/(?:super-)?admin\.conf\b/i

const CONTAINER_MUTATING_VERBS = 'rm|rmi|stop|kill|exec|run|prune|start|restart|create|update|pull|push'
const CONTAINER_FLAG_GROUP = `(?:--?[a-zA-Z0-9_-]+(?:=[^\\s;|&]+|\\s+(?!(?:${CONTAINER_MUTATING_VERBS})\\b)[^\\s;|&-]+)?\\s+)*`
const CONTAINER_MUTATING_RE = new RegExp(
  `\\b(?:docker|crictl|nerdctl|ctr)\\s+${CONTAINER_FLAG_GROUP}(?:${CONTAINER_MUTATING_VERBS})\\b`,
  'i',
)

const MUTATING_BASH_PATTERNS: RegExp[] = [
  KUBECTL_MUTATING_RE,
  KUBECTL_ROLLOUT_MUTATING_RE,
  HELM_MUTATING_RE,
  CONTAINER_MUTATING_RE,
  /\bsystemctl\s+(?:--?[a-zA-Z0-9_-]+(?:=[^\s;|&]+|\s+[^\s;|&-]+)?\s+)*(?:start|stop|restart|reload|try-restart|reload-or-restart|enable|disable|mask|unmask|daemon-reload|daemon-reexec|reset-failed|kill|isolate|poweroff|reboot|halt|suspend|hibernate|set-property|edit)\b/i,
  /\bservice\s+[^\s;|&-][^\s;|&]*\s+(?:start|stop|restart|reload|force-reload)\b/i,
  /\b(?:iptables|ip6tables)\s+[^\n;|&]*(?:-[a-zA-Z]*[FXZAIDRPN]\b|--(?:flush|delete|insert|append|replace|policy|new-chain|delete-chain|zero)\b)/,
  /\bnft\s+(?:add|delete|flush|insert|replace|create|destroy)\b/,
  /\bsed\s+(?:[^\n;|&]*\s+)?(?:--in-place\b|-[a-zA-Z]*i[a-zA-Z]*\b)/,
  /\bsysctl\s+(?:[^\n;|&]*\s+)?(?:-[a-zA-Z]*w\b|--write\b)/,
  /(?:^|[;|&()`$]\s*|\b(?:sudo|nohup|env|xargs)\s+)(?:\/usr\/bin\/|\/bin\/|\/sbin\/|\/usr\/sbin\/)?(rm|rmdir|mv|cp|tee|truncate|shred|mkfs(?:\.[a-z0-9]+)?|dd|fdisk|parted|mount|umount|kill|pkill|killall|reboot|shutdown|poweroff|halt|ufw|useradd|userdel|usermod|groupdel|passwd|chpasswd|chown|chmod)\b/,
  /\bgit\s+(?:push|reset\s+--hard|clean\s+-[a-zA-Z]*f|branch\s+-D)\b/,
]

export function normalizeDecisionToolShortName(toolName: string): string {
  return toolName.replace(/^mcp__(kubea|kubernetes|k8s|vm)__/, '')
}

export function isSecretOobTool(toolName: string): boolean {
  return normalizeDecisionToolShortName(toolName) === SECRET_OOB_TOOL_NAME
}

export function isK8sWriteTool(toolName: string): boolean {
  return K8S_WRITE_TOOL_NAMES.has(normalizeDecisionToolShortName(toolName))
}

export function isPreviewableDecisionTool(toolName: string): boolean {
  const short = normalizeDecisionToolShortName(toolName)
  return (isK8sWriteTool(toolName) && !isSecretOobTool(toolName)) || short === 'host_exec'
}

export interface DecisionReadonlyPerm {
  perm?: string | string[]
  scopeLevel?: 'platform' | 'cluster' | 'namespace'
}

/**
 * 决策卡片 `<ReadonlyDisabled>` 权限映射：
 * - AskUserQuestion / ExitPlanMode：只需 agent.chat（多作用域，不锁死 scopeLevel），保障纯只读用户正常交互；
 * - host_exec：校验 host.exec.readonly / host.exec.operate / host.ssh.exec（平台级 OR 匹配）；
 * - send_wecom_notification：校验 platform.notifier.write（平台级）；
 * - K8s 写工具（工作负载/Pod/ConfigMap/Secret/Apply/节点/Helm/Velero/通用删除）映射对应细粒度写权限；
 * - 其余写工具沿用目标集群/命名空间的默认写权限守卫。
 */
export function resolveDecisionReadonlyPerm(toolName: string, input?: unknown): DecisionReadonlyPerm {
  const short = normalizeDecisionToolShortName(toolName)
  if (short === 'AskUserQuestion' || short === 'ExitPlanMode') {
    return { perm: 'agent.chat' }
  }
  if (short === 'host_exec') {
    return { perm: ['host.exec.readonly', 'host.exec.operate', 'host.ssh.exec'], scopeLevel: 'platform' }
  }
  if (short === 'send_wecom_notification') {
    return { perm: 'platform.notifier.write', scopeLevel: 'platform' }
  }
  if (
    short === 'k8s_rollout_restart' ||
    short === 'k8s_scale_workload' ||
    short === 'k8s_rollback_workload'
  ) {
    return { perm: 'workload.write' }
  }
  if (short === 'k8s_delete_pod') {
    return { perm: 'pod.write' }
  }
  if (short === 'k8s_patch_configmap') {
    return { perm: 'configmap.write' }
  }
  if (short === 'k8s_apply_yaml') {
    return { perm: 'apply.yaml' }
  }
  if (short === 'k8s_prepare_secret_update') {
    return { perm: 'secret.write' }
  }
  if (short === 'k8s_node_operate') {
    return { perm: 'cluster.node.write', scopeLevel: 'cluster' }
  }
  if (short === 'k8s_helm_rollback') {
    return { perm: 'helm.write' }
  }
  if (short === 'k8s_velero_backup') {
    return { perm: 'velero.write' }
  }
  if (short === 'k8s_delete_resource') {
    const rec = asRecord(input)
    const kind = typeof rec?.kind === 'string' ? rec.kind.trim().toLowerCase() : ''
    const hasApiVersion = typeof rec?.api_version === 'string' && rec.api_version.trim() !== ''
    if (!hasApiVersion) {
      if (kind === 'service' || kind === 'services' || kind === 'svc' || kind === 'ingress' || kind === 'ingresses' || kind === 'ing') {
        return { perm: 'service.write' }
      }
      if (kind === 'configmap' || kind === 'configmaps' || kind === 'cm') {
        return { perm: 'configmap.write' }
      }
      if (kind === 'job' || kind === 'jobs' || kind === 'cronjob' || kind === 'cronjobs' || kind === 'cj') {
        return { perm: 'workload.write' }
      }
      if (kind === 'pvc' || kind === 'persistentvolumeclaim' || kind === 'persistentvolumeclaims') {
        return { perm: 'pvc.write' }
      }
    }
    return { perm: ['service.write', 'configmap.write', 'workload.write', 'pvc.write', 'apply.yaml', 'cluster.crd.write'] }
  }
  return {}
}

export interface ShellInspectionPayload {
  tier?: number | string
  command_tier?: number | string
  decision?: string
  reason?: string
  grayzone_reason?: string
  binaries?: string[]
  touchedPaths?: string[]
  touched_paths?: string[]
  redirections?: string[]
  flags?: string[]
  hostK8sBypass?: boolean
  host_k8s_bypass?: boolean
  hostK8sBypassReason?: string | null
  host_k8s_bypass_reason?: string | null
  hardBlocked?: boolean
  hard_blocked?: boolean
  astSummary?: string
  ast_summary?: string
  isGrayzone?: boolean
  is_grayzone?: boolean
  require_hold_confirm?: boolean
  requireHoldConfirm?: boolean
  host_name?: string
  host_ip?: string
  ssh_user?: string
  sensitivity?: string
}

export interface HostExecCardMeta {
  hostLabel: string
  hostName: string
  hostIp: string
  sshUser: string
  isRootUser: boolean
  isControlPlane: boolean
  command: string
  tierNum: number | null
  tierLabel: string
  requireHoldConfirm: boolean
  binaries: string[]
  touchedPaths: string[]
  reason: string
  grayzoneReason: string
  astSummary: string
}

function parseTierNum(raw: unknown): number | null {
  if (typeof raw === 'number' && Number.isFinite(raw)) return raw
  if (typeof raw === 'string') {
    const t = raw.trim().toLowerCase()
    if (/^[0-3]$/.test(t)) return Number(t)
    if (t.includes('tier0') || t === 'readonly_verified') return 0
    if (t.includes('tier1') || t === 'standard_ops') return 1
    if (t.includes('tier2') || t === 'high_risk_or_grayzone') return 2
    if (t.includes('tier3') || t === 'hard_blocked') return 3
  }
  return null
}

function pickStr(...values: unknown[]): string {
  for (const v of values) {
    if (typeof v === 'string' && v.trim()) return v.trim()
  }
  return ''
}

function pickStrArr(...values: unknown[]): string[] {
  const out: string[] = []
  const seen = new Set<string>()
  for (const v of values) {
    if (!Array.isArray(v)) continue
    for (const entry of v) {
      if (typeof entry !== 'string') continue
      const t = entry.trim()
      if (t && !seen.has(t)) {
        seen.add(t)
        out.push(t)
      }
    }
  }
  return out
}

export function extractHostExecCardMeta(
  input: unknown,
  shellInspection?: ShellInspectionPayload | Record<string, unknown> | null,
  preview?: Record<string, unknown> | null,
  grayzoneReason?: string | null,
): HostExecCardMeta {
  const inp = asRecord(input) ?? {}
  const ins = (asRecord(shellInspection) ?? {}) as ShellInspectionPayload
  const prv = asRecord(preview) ?? {}
  const prvHostTarget = asRecord(prv.host_target) ?? {}
  const prvHost = asRecord(prv.host) ?? {}
  const prvIns = (asRecord(prv.shell_inspection) ?? {}) as ShellInspectionPayload

  const hostName = pickStr(prvHostTarget.host_name, prvHostTarget.name, prv.host_name, prvHost.name, ins.host_name, inp.host_name, inp.host, prv.name)
  const hostIp = pickStr(prvHostTarget.ip, prv.host_ip, prvHost.ip, ins.host_ip, inp.host_ip)
  const sshUser = pickStr(prvHostTarget.ssh_user, prv.ssh_user, prvHost.ssh_user, ins.ssh_user, inp.ssh_user)
  const sensitivity = pickStr(prvHostTarget.sensitivity, prv.sensitivity, prvHost.sensitivity, ins.sensitivity, inp.sensitivity).toLowerCase()
  const command = pickStr(inp.command, inp.cmd, prv.command)

  const tierNum =
    parseTierNum(prv.command_tier) ??
    parseTierNum(prv.risk_tier) ??
    parseTierNum(prvIns.tier) ??
    parseTierNum(ins.tier) ??
    parseTierNum(ins.command_tier)

  const isGrayzone = Boolean(ins.isGrayzone || ins.is_grayzone || prvIns.isGrayzone || prvIns.is_grayzone)
  const requireHoldConfirm = Boolean(
    ins.require_hold_confirm ||
      ins.requireHoldConfirm ||
      prvIns.require_hold_confirm ||
      prv.require_hold_confirm ||
      (tierNum !== null && tierNum >= 2),
  )

  const tierLabel =
    tierNum === 0
      ? 'Tier 0 只读'
      : tierNum === 1
        ? 'Tier 1 常规运维'
        : tierNum === 2
          ? isGrayzone
            ? 'Tier 2 高危 / 灰区'
            : 'Tier 2 高危变更'
          : tierNum === 3
            ? 'Tier 3 硬拦截'
            : ''

  const hostLabel = [hostName, hostIp && hostIp !== hostName ? hostIp : '', sshUser]
    .filter(Boolean)
    .join(' · ')

  return {
    hostLabel: hostLabel || '目标主机',
    hostName,
    hostIp,
    sshUser,
    isRootUser: sshUser.toLowerCase() === 'root',
    isControlPlane: sensitivity === 'control_plane',
    command,
    tierNum,
    tierLabel,
    requireHoldConfirm,
    binaries: pickStrArr(prvIns.binaries, ins.binaries),
    touchedPaths: pickStrArr(prvIns.touchedPaths, prvIns.touched_paths, ins.touchedPaths, ins.touched_paths),
    reason: pickStr(prvIns.reason, ins.reason, prvIns.hostK8sBypassReason, prvIns.host_k8s_bypass_reason, ins.hostK8sBypassReason, ins.host_k8s_bypass_reason),
    grayzoneReason: pickStr(grayzoneReason, prvIns.grayzone_reason, ins.grayzone_reason, prv.grayzone_reason),
    astSummary: pickStr(prvIns.astSummary, prvIns.ast_summary, ins.astSummary, ins.ast_summary),
  }
}

function asRecord(input: unknown): Record<string, unknown> | null {
  return input && typeof input === 'object' && !Array.isArray(input)
    ? (input as Record<string, unknown>)
    : null
}

function extractCommandText(input: unknown): string {
  const rec = asRecord(input)
  if (!rec) return ''
  for (const key of ['command', 'cmd'] as const) {
    const val = rec[key]
    if (typeof val === 'string' && val.trim()) return val.trim()
  }
  return ''
}

function isMutatingBashCommand(rawCmd: string): boolean {
  const cmd = rawCmd.trim()
  if (!cmd) return false
  if (MUTATING_BASH_PATTERNS.some((re) => re.test(cmd))) return true
  const unquoted = cmd.replace(/'[^']*'|"(?:\\.|[^"\\])*"/g, '""')
  return /(?:^|[\s;|&()])(?:\d+|&)?>>?\s*(?!&|\/dev\/null(?:$|\s|[;|&)]))[/.~a-zA-Z0-9_-]/.test(unquoted)
}

export interface SingleApprovalCheckOptions {
  itemSingleApprovalOnly?: boolean
  previewSingleApprovalOnly?: boolean
  hostExecTierNum?: number | null
}

export function isSingleApprovalOnlyTool(
  toolName: string,
  input?: unknown,
  options?: SingleApprovalCheckOptions,
): boolean {
  const short = normalizeDecisionToolShortName(toolName)
  if (isK8sWriteTool(toolName)) return true
  if (short === 'host_exec') {
    const cmd = extractCommandText(input)
    if (cmd && detectClientHostK8sBypass(cmd) !== null) return true
    if (
      options?.itemSingleApprovalOnly === false &&
      (options.previewSingleApprovalOnly === false || options.previewSingleApprovalOnly === undefined) &&
      options.hostExecTierNum === 0
    ) {
      return false
    }
    return true
  }
  if (short === 'send_wecom_notification') return true
  if (toolName.startsWith('mcp__kubernetes__') || toolName.startsWith('mcp__k8s__')) {
    return !KUBERNETES_READONLY_RE.test(short)
  }
  if (short === 'Bash') {
    const cmd = extractCommandText(input)
    return Boolean(cmd && (detectClientHostK8sBypass(cmd) !== null || isMutatingBashCommand(cmd)))
  }
  return false
}

function extractNamespacesFromYaml(rawYaml: string): string[] {
  const found: string[] = []
  for (const line of rawYaml.split(/\r?\n/)) {
    const trimmed = line.trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    const m = /^namespace\s*:\s*["']?([a-zA-Z0-9][a-zA-Z0-9._-]*)["']?(?:\s+#.*)?$/.exec(trimmed)
    if (m?.[1]) found.push(m[1])
  }
  return found
}

function extractNamespacesFromCommand(cmd: string): string[] {
  const found: string[] = []
  for (const m of cmd.matchAll(/(?:^|\s)(?:-n|--namespace)(?:=|\s+)["']?([a-zA-Z0-9][a-zA-Z0-9._-]*)["']?/g)) {
    if (m[1]) found.push(m[1])
  }
  return found
}

export function extractTargetNamespaces(input: unknown): string[] {
  const rec = asRecord(input)
  if (!rec) return []
  const out: string[] = []
  const pushUnique = (ns: string) => {
    const t = ns.trim()
    if (t && !out.includes(t)) out.push(t)
  }

  if (typeof rec.namespace === 'string') pushUnique(rec.namespace)
  for (const field of ['yaml', 'manifest'] as const) {
    const raw = rec[field]
    if (typeof raw === 'string' && raw.trim()) {
      for (const ns of extractNamespacesFromYaml(raw)) pushUnique(ns)
    }
  }
  const cmd = extractCommandText(rec)
  if (cmd) {
    for (const ns of extractNamespacesFromCommand(cmd)) pushUnique(ns)
  }
  return out
}

export function extractTargetNamespace(input: unknown): string {
  const namespaces = extractTargetNamespaces(input)
  if (namespaces.length === 0) return ''
  const protectedNs = namespaces.find((ns) => isSystemProtectedNamespace(ns))
  return protectedNs ?? namespaces[0]
}

export function detectClientHostK8sBypass(command: string): string | null {
  const cmd = command.trim()
  if (!cmd) return null
  if (KUBECTL_MUTATING_RE.test(cmd) || KUBECTL_ROLLOUT_MUTATING_RE.test(cmd)) {
    return '检测到通过主机命令执行 kubectl 写操作，将绕过 KubeZhiwei K8s 结构化预检与 Diff 审计'
  }
  if (HELM_MUTATING_RE.test(cmd)) {
    return '检测到通过主机命令执行 Helm 变更，将绕过结构化预检与托管漂移提示'
  }
  if (HOST_K8S_ADMIN_CONF_RE.test(cmd)) {
    return '检测到访问集群管理员 kubeconfig（admin.conf），属于高风险主机操作'
  }
  return null
}

export interface ClientDecisionRisk {
  riskLevel: 'low' | 'medium' | 'high'
  reasons: string[]
  systemNamespace: boolean
  targetNamespace: string
  singleApprovalOnly: boolean
  isSecretOob: boolean
  isK8sWrite: boolean
  previewable: boolean
  hostK8sBypassWarning: string | null
}

export function evaluateClientDecisionRisk(toolName: string, input: unknown): ClientDecisionRisk {
  const short = normalizeDecisionToolShortName(toolName)
  const isSecretOob = isSecretOobTool(toolName)
  const isK8sWrite = isK8sWriteTool(toolName)
  const previewable = isPreviewableDecisionTool(toolName)
  const singleApprovalOnly = isSingleApprovalOnlyTool(toolName, input)

  const namespaces = extractTargetNamespaces(input)
  const targetNamespace = extractTargetNamespace(input)
  const systemNamespaces = namespaces.filter((ns) => isSystemProtectedNamespace(ns))
  const systemNamespace = systemNamespaces.length > 0

  const cmd = extractCommandText(input)
  const hostK8sBypassWarning =
    (short === 'host_exec' || short === 'Bash') && cmd ? detectClientHostK8sBypass(cmd) : null

  const reasons: string[] = []
  if (systemNamespace) {
    reasons.push(
      `目标涉及系统或关键基础设施命名空间「${systemNamespaces.join(', ')}」，变更可能影响集群核心稳定性`,
    )
  }
  if (hostK8sBypassWarning) {
    reasons.push(hostK8sBypassWarning)
  }
  if (isSecretOob) {
    reasons.push('涉及 Secret 凭据写入，明文仅通过独立安全表单提交，绝不回传模型上下文')
  }
  if (short === 'k8s_apply_yaml') {
    reasons.push('将应用原始 YAML 清单，请仔细核对 Dry-Run Diff 与影响范围')
  }

  let riskLevel: 'low' | 'medium' | 'high' = 'low'
  if (systemNamespace || hostK8sBypassWarning) {
    riskLevel = 'high'
  } else if (isK8sWrite || singleApprovalOnly) {
    riskLevel = 'medium'
  }

  return {
    riskLevel,
    reasons,
    systemNamespace,
    targetNamespace,
    singleApprovalOnly,
    isSecretOob,
    isK8sWrite,
    previewable,
    hostK8sBypassWarning,
  }
}
