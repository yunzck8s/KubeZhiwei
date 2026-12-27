import type { AgentTool } from '@earendil-works/pi-agent-core';
import {
  BUILTIN_WRITE_TOOLS,
  canInteractiveReadOnlyPersonalMemory,
  checkScopedToolDecision,
  isUnattendedSystemScope,
  type ExecutionScope,
} from '../../chatScope.ts';
import {
  HOST_EXEC_TIER0_SESSION_ALLOW_KEY,
  canAutoApproveHostExecTier0,
  resolveHostExecTier0Policy,
} from '../../confirmPolicy.ts';
import { isInteractiveUserTool } from '../../interactiveTools.ts';
import {
  classifyShellCommand,
  type ShellInspectionReport,
} from '../../plugins/bash-ast-guard/index.ts';
import {
  isGrayZoneClassifierEligible,
  type GrayZoneCallMeta,
} from '../../plugins/grayzone-classifier/index.ts';
import {
  K8S_MCP_READONLY_TOOLS,
  isKubeaInteractiveReadonlyTool,
  isKubeaK8sWriteTool,
  isKubeaMemoryWriteTool,
  isMemoryTool,
  isKubeaNotifyTool,
  isKubeaPersonalMemoryWriteTool,
  isKubeaReadonlyTool,
} from '../../remediationPermissions.ts';
import { RUNTIME_TASK_TOOLS } from '../../taskState.ts';
import type { GrayZoneClassification, PermissionMode } from '../types.ts';

export type ShellGrayZoneClassifierFn = (
  command: string,
  signal?: AbortSignal,
  meta?: GrayZoneCallMeta,
) => Promise<GrayZoneClassification | null>;

/**
 * 6 interactive/write tools physically stripped from registration in unattended (`investigate` / `schedule` / `watch`) runs.
 */
export const UNATTENDED_PHYSICALLY_REMOVED_TOOLS: ReadonlySet<string> = new Set([
  'Write',
  'Edit',
  'MultiEdit',
  'AskUserQuestion',
  'ExitPlanMode',
  'EnterPlanMode',
]);

/**
 * Safe read-only runtime extension tools that strictly enforce live turn scope and never park.
 */
export const SAFE_EXTENSION_READONLY_TOOLS: ReadonlySet<string> = new Set([
  'ToolSearch',
  'recall_archived_output',
  'run_analysis_script',
  'web_fetch_readonly',
]);

export const UNATTENDED_ALLOWED_BUILTIN = new Set([
  'Read',
  'Glob',
  'Grep',
  'Skill',
  'TodoWrite',
  'Agent',
  'Task',
  'ToolSearch',
  'recall_archived_output',
  'run_analysis_script',
  'web_fetch_readonly',
]);

export const REMEDIATION_SET = new Set([
  'mcp__kubea__remediate_delete_pod',
  'mcp__kubea__remediate_rollout_restart',
  'mcp__kubea__remediate_scale_deployment',
  'mcp__kubea__remediate_rollback_deployment',
]);

/**
 * Physically remove the 6 denied tools (plus Bash) from the registered tool list in unattended scopes.
 */
export function filterUnattendedRegisteredTools<T extends Pick<AgentTool<any>, 'name'>>(
  tools: readonly T[],
  scope?: ExecutionScope,
): T[] {
  const unattended = isUnattendedSystemScope(scope);
  return tools.filter(({ name }) => {
    if (isMemoryTool(name)) return !checkScopedToolDecision(name, scope).denyReason;
    return !unattended || (!UNATTENDED_PHYSICALLY_REMOVED_TOOLS.has(name) && name !== 'Bash');
  });
}

/**
 * Resolve maximum allowed host_exec risk tier from ExecutionScope v2 `host_exec_policy`:
 * - `"none"` -> -1 (blocked)
 * - `"readonly"` -> 0 (Tier 0 only)
 * - `"operate"` -> 2 (Tier 0/1/2; Tier 3 always hard-blocked)
 * - `""` / omitted (v1 scope compat) -> 2 if super-admin or `mcp__kubea__host_exec` in allowed_mcp_tools; else -1
 */
export function resolveHostExecScopeMaxTier(scope?: ExecutionScope): number {
  if (!scope) return -1;
  if (scope.host_exec_policy === 'none') return -1;
  if (scope.host_exec_policy === 'readonly') return 0;
  if (scope.host_exec_policy === 'operate') return 2;
  if (scope.is_super_admin) return 2;
  if (scope.allowed_mcp_tools?.includes('mcp__kubea__host_exec')) return 2;
  return -1;
}

export interface ShellFrontGateOutcome {
  denyReason?: string;
  report?: ShellInspectionReport;
}

/**
 * Unified front gate for BOTH `Bash` and `mcp__kubea__host_exec` across ALL permission modes
 * (`plan`, `default`, `acceptEdits`, `auto`, `dontAsk`, `bypassPermissions`).
 */
export function evaluateShellFrontGate(
  toolName: string,
  input: Record<string, unknown>,
  scope: ExecutionScope | undefined,
  unattended: boolean,
): ShellFrontGateOutcome {
  if (toolName === 'Bash') {
    if (scope?.allow_platform_shell !== true) {
      return { denyReason: '权限不足：当前执行作用域未授权调用 Bash' };
    }
    const cmd = String(input.command ?? '');
    const report = classifyShellCommand(cmd, {
      target: 'local_bash',
      isSuperAdmin: Boolean(scope.is_super_admin),
      allowAllNamespaces: Boolean(scope.is_super_admin || scope.all_namespaces),
    });
    if (report.tier === 3 || report.hardBlocked) {
      return { denyReason: report.reason || '安全策略拦截该终端命令', report };
    }
    return { report };
  }

  if (toolName === 'mcp__kubea__host_exec') {
    if (unattended) {
      return { denyReason: '无人值守模式严禁调用远程主机执行工具 host_exec' };
    }
    const cmd = String(input.command ?? '');
    const report = classifyShellCommand(cmd, {
      target: 'host_exec',
      isSuperAdmin: Boolean(scope?.is_super_admin),
      allowAllNamespaces: Boolean(scope?.is_super_admin || scope?.all_namespaces),
    });
    if (report.tier === 3 || report.hardBlocked) {
      return { denyReason: report.reason || '安全策略拦截该远程主机高危命令', report };
    }
    const maxTier = resolveHostExecScopeMaxTier(scope);
    if (maxTier < 0) {
      return { denyReason: '权限不足：当前执行作用域未授权调用 host_exec', report };
    }
    if (report.tier > maxTier) {
      return {
        denyReason: `权限不足：当前主机执行策略仅允许最高 Tier ${maxTier}，该命令为 Tier ${report.tier}（${report.reason || '超出允许范围'}）`,
        report,
      };
    }
    return { report };
  }

  return {};
}

/**
 * Unattended (`dontAsk` / `investigate` / `schedule` / `watch`) deterministic decision helper.
 * Never parks waiting for human confirmation.
 */
export async function evaluateUnattendedToolDecision(opts: {
  toolName: string;
  input: Record<string, unknown>;
  scope?: ExecutionScope;
  sysKind?: string;
  remediationRunToken?: string;
  scheduleNotifyToken?: string;
  unattendedAllowSet: ReadonlySet<string>;
  isApprovedReadonlyExternalTool?: (toolName: string) => boolean;
  verifyEvidenceSubmission?: (
    toolName: string,
    input: Record<string, unknown>,
    signal?: AbortSignal,
  ) => Promise<{ allow: boolean; reason?: string }>;
  signal?: AbortSignal;
}): Promise<{ allow: boolean; denyReason?: string }> {
  const { toolName, input, scope, sysKind, unattendedAllowSet } = opts;
  if (isInteractiveUserTool(toolName)) {
    return { allow: false, denyReason: '当前处于免打扰模式（dontAsk），无法发起交互式提问或方案确认' };
  }
  if (isKubeaK8sWriteTool(toolName) || isKubeaMemoryWriteTool(toolName) || isKubeaInteractiveReadonlyTool(toolName)) {
    return { allow: false, denyReason: `无人值守模式禁止调用工具 ${toolName}` };
  }
  if (toolName === 'Write' || toolName === 'Edit' || toolName === 'MultiEdit' || toolName === 'Bash') {
    return { allow: false, denyReason: `无人值守模式禁止调用未预批准的 ${toolName} 工具` };
  }
  if (REMEDIATION_SET.has(toolName)) {
    if (scope?.read_only_ceiling || sysKind !== 'investigate' || !opts.remediationRunToken?.trim() || !unattendedAllowSet.has(toolName)) {
      return { allow: false, denyReason: `受控自愈工具 ${toolName} 缺少匹配的 investigate 运行令牌或未授权` };
    }
    if (opts.verifyEvidenceSubmission) {
      const ev = await opts.verifyEvidenceSubmission(toolName, input, opts.signal);
      if (!ev.allow) return { allow: false, denyReason: ev.reason ?? '证据复核未通过，阻断受控自愈提交' };
    }
    return { allow: true };
  }
  if (isKubeaNotifyTool(toolName)) {
    if (scope?.read_only_ceiling || sysKind !== 'schedule' || !opts.scheduleNotifyToken?.trim() || !unattendedAllowSet.has(toolName)) {
      return { allow: false, denyReason: `通知工具 ${toolName} 缺少匹配的 schedule 运行令牌或未授权` };
    }
    if (opts.verifyEvidenceSubmission) {
      const ev = await opts.verifyEvidenceSubmission(toolName, input, opts.signal);
      if (!ev.allow) return { allow: false, denyReason: ev.reason ?? '证据复核未通过，阻断外发通知' };
    }
    return { allow: true };
  }
  if (toolName.startsWith('mcp__ext__')) {
    return opts.isApprovedReadonlyExternalTool?.(toolName)
      ? { allow: true }
      : { allow: false, denyReason: `外部 MCP 工具 ${toolName} 未经管理员只读审批或 Schema 已变更，无人值守模式已拒绝` };
  }
  if (!unattendedAllowSet.has(toolName)) {
    return { allow: false, denyReason: `无人值守模式拒绝未预批准的工具 ${toolName}` };
  }
  return { allow: true };
}

const PLAN_OR_READONLY_ALLOWED_BUILTINS = new Set([
  'Read',
  'Glob',
  'Grep',
  'Skill',
  'Agent',
  'Task',
  'EnterPlanMode',
  'AskUserQuestion',
  'ExitPlanMode',
]);

/**
 * Hard-block all mutating tools in `plan` mode or when `scope.read_only_ceiling === true`,
 * running before `isKubeaMemoryWriteTool`, `mcp__ext__*` parking, and `bypassPermissions`.
 * `AskUserQuestion` and `ExitPlanMode` remain permitted to park so the user can approve the plan.
 */
export function evaluatePlanOrReadOnlyCeiling(opts: {
  toolName: string;
  effectiveMode: PermissionMode;
  scope?: ExecutionScope;
  shellReport?: ShellInspectionReport;
  isApprovedReadonlyExternalTool?: (toolName: string) => boolean;
}): { denyReason?: string } {
  const inPlan = opts.effectiveMode === 'plan';
  const readOnlyCeiling = Boolean(opts.scope?.read_only_ceiling);
  if (!inPlan && !readOnlyCeiling) return {};

  const { toolName } = opts;
  const prefix = inPlan
    ? '当前处于方案规划模式（plan），须先通过 ExitPlanMode 确认后方可执行'
    : '当前会话受只读权限上限约束，禁止调用';

  if (PLAN_OR_READONLY_ALLOWED_BUILTINS.has(toolName)) return {};
  if (
    RUNTIME_TASK_TOOLS.has(toolName) ||
    SAFE_EXTENSION_READONLY_TOOLS.has(toolName) ||
    K8S_MCP_READONLY_TOOLS.has(toolName) ||
    isKubeaReadonlyTool(toolName) ||
    isKubeaInteractiveReadonlyTool(toolName)
  ) {
    return {};
  }

  if (toolName === 'Bash') {
    if (opts.shellReport && opts.shellReport.tier === 0) return {};
    return { denyReason: `${prefix}变更或高危终端命令 (Bash)` };
  }
  if (toolName === 'mcp__kubea__host_exec') {
    if (opts.shellReport && opts.shellReport.tier === 0) return {};
    return { denyReason: `${prefix}非只读远程主机命令 (host_exec Tier ${opts.shellReport?.tier ?? 2})` };
  }
  if (toolName.startsWith('mcp__ext__')) {
    if (opts.isApprovedReadonlyExternalTool?.(toolName)) return {};
    return { denyReason: `${prefix}未审批只读的外部 MCP 工具 ${toolName}` };
  }
  if (isKubeaMemoryWriteTool(toolName)) {
    if (
      !inPlan &&
      readOnlyCeiling &&
      isKubeaPersonalMemoryWriteTool(toolName) &&
      canInteractiveReadOnlyPersonalMemory(opts.scope)
    ) {
      return {};
    }
    return { denyReason: `${prefix}记忆写入工具 ${toolName}` };
  }
  if (isKubeaK8sWriteTool(toolName) || isKubeaNotifyTool(toolName) || toolName.startsWith('mcp__kubea__remediate_')) {
    return { denyReason: `${prefix}写/变更工具 ${toolName}` };
  }
  if (BUILTIN_WRITE_TOOLS.has(toolName)) {
    if (inPlan) return { denyReason: `${prefix}工作区写工具 ${toolName}` };
    return {};
  }
  return { denyReason: `${prefix}非只读工具 ${toolName}` };
}

// Refresh the Tier 0 prompt decision from Go on every turn, including a cold Pi replica.
export function refreshTier0SessionGrant(tools: Set<string>, scope?: ExecutionScope): void {
  if (scope?.host_exec_tier0_policy === 'session_once' && scope.host_exec_tier0_session_granted === true) {
    tools.add(HOST_EXEC_TIER0_SESSION_ALLOW_KEY);
  } else {
    tools.delete(HOST_EXEC_TIER0_SESSION_ALLOW_KEY);
  }
}

export interface HostExecInteractiveDecision {
  action: 'allow' | 'ask' | 'deny';
  reason?: string;
  approvalMode?: 'auto_approve' | 'session_once' | 'bypass';
  grayzoneReason?: string;
}

/**
 * Interactive decision router for `mcp__kubea__host_exec` after passing the common front gate.
 */
export async function evaluateInteractiveHostExec(opts: {
  command: string;
  report: ShellInspectionReport;
  effectiveMode: PermissionMode;
  scope?: ExecutionScope;
  alwaysAllowTools: ReadonlySet<string>;
  classifyGrayZone?: ShellGrayZoneClassifierFn;
  signal?: AbortSignal;
}): Promise<HostExecInteractiveDecision> {
  const { report, effectiveMode, scope } = opts;

  if (report.tier === 0) {
    if (effectiveMode === 'bypassPermissions') {
      return { action: 'allow', approvalMode: 'bypass', reason: 'host_exec Tier 0 只读诊断（bypassPermissions）' };
    }
    if (canAutoApproveHostExecTier0(effectiveMode, scope)) {
      return { action: 'allow', approvalMode: 'auto_approve', reason: 'host_exec Tier 0 只读诊断自动放行' };
    }
    const t0Policy = resolveHostExecTier0Policy(scope);
    if (t0Policy === 'session_once' && opts.alwaysAllowTools.has(HOST_EXEC_TIER0_SESSION_ALLOW_KEY)) {
      return { action: 'allow', approvalMode: 'session_once', reason: 'host_exec Tier 0 只读诊断本会话已放行' };
    }
    return { action: 'ask', reason: 'host_exec Tier 0 只读诊断需人工确认' };
  }

  if (effectiveMode === 'bypassPermissions' && scope?.is_super_admin) {
    return { action: 'allow', approvalMode: 'bypass', reason: `host_exec Tier ${report.tier}（超管 bypassPermissions）` };
  }

  let grayzoneReason: string | undefined;
  if (
    opts.classifyGrayZone &&
    isGrayZoneClassifierEligible({
      enabled: true,
      effectiveMode,
      unattended: false,
      toolName: 'mcp__kubea__host_exec',
      tier: report.tier,
      isGrayzone: report.isGrayzone,
      astDecision: report.legacyDecision,
    })
  ) {
    const gz = await opts.classifyGrayZone(opts.command, opts.signal, {
      target: 'remote_host',
      astSummary: report.astSummary,
    });
    if (gz?.decision === 'deny') {
      return { action: 'deny', reason: gz.reason };
    }
    if (gz?.reason) grayzoneReason = gz.reason;
  }

  return {
    action: 'ask',
    reason: report.hostK8sBypassReason ?? report.reason,
    ...(grayzoneReason ? { grayzoneReason } : {}),
  };
}

export async function runBashGrayZoneCheck(opts: {
  command: string;
  report?: ShellInspectionReport;
  effectiveMode: PermissionMode;
  classifyGrayZone?: ShellGrayZoneClassifierFn;
  signal?: AbortSignal;
}): Promise<{ denyReason?: string; grayzoneReason?: string }> {
  if (
    !opts.classifyGrayZone ||
    !opts.report ||
    !isGrayZoneClassifierEligible({
      enabled: true,
      effectiveMode: opts.effectiveMode,
      unattended: false,
      toolName: 'Bash',
      tier: opts.report.tier,
      isGrayzone: opts.report.isGrayzone,
      astDecision: opts.report.legacyDecision,
    })
  ) {
    return {};
  }
  const gz = await opts.classifyGrayZone(opts.command, opts.signal, {
    target: 'local_bash',
    astSummary: opts.report.astSummary,
  });
  if (gz?.decision === 'deny') return { denyReason: gz.reason };
  return gz?.reason ? { grayzoneReason: gz.reason } : {};
}

export { HOST_EXEC_TIER0_SESSION_ALLOW_KEY };
