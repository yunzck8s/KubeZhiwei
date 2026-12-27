import { detectHostK8sBypassCommand } from './bashGuard.ts';
import { isUnattendedSystemScope, type ExecutionScope, type HostExecTier0Policy } from './chatScope.ts';
import type { PermissionMode } from './harness/types.ts';
import { SAFE_AUTO_TOOLS, WRITE_PATH_TOOLS, isInteractiveUserTool } from './interactiveTools.ts';
import {
  classifyBashCommand,
  classifyShellCommand,
  type ShellInspectionReport,
} from './plugins/bash-ast-guard/index.ts';
import {
  K8S_MCP_READONLY_TOOLS,
  isKubeaInteractiveReadonlyTool,
  isKubeaK8sWriteTool,
  isKubeaNotifyTool,
  isKubeaReadonlyTool,
} from './remediationPermissions.ts';
import { RUNTIME_TASK_TOOLS } from './taskState.ts';

/** Session-level grant key specifically scoped to Tier 0 host_exec ONLY (NEVER Tier 1/2). */
export const HOST_EXEC_TIER0_SESSION_ALLOW_KEY = 'mcp__kubea__host_exec:tier0';

export interface ToolConfirmMeta {
  single_approval_only: boolean;
  risk_warning?: string;
  risk_tier?: 'tier0' | 'tier1' | 'tier2' | 'tier3';
  shell_inspection?: ShellInspectionReport;
  grayzone_reason?: string;
}

export interface AutoPreToolDecision {
  permissionDecision: 'allow' | 'ask' | 'deny';
  permissionDecisionReason?: string;
  shellInspection?: ShellInspectionReport;
}

export function resolveHostExecTier0Policy(scope?: ExecutionScope): HostExecTier0Policy {
  const p = scope?.host_exec_tier0_policy;
  if (p === 'auto_approve' || p === 'session_once' || p === 'always_ask') return p;
  return 'auto_approve';
}

/**
 * Determine whether a Tier 0 `host_exec` call may auto-approve without human confirmation,
 * matching Go `verifyHostExecApproval` 1:1 across `auto`, `plan`, and interactive `read_only_ceiling` scopes.
 */
export function canAutoApproveHostExecTier0(
  effectiveMode: PermissionMode | 'ask' | string,
  scope?: ExecutionScope,
): boolean {
  if (resolveHostExecTier0Policy(scope) !== 'auto_approve') return false;
  if (isUnattendedSystemScope(scope)) return false;
  const raw = (effectiveMode ?? '').trim();
  const mode = raw === 'ask' ? 'default' : raw;
  if (mode === 'dontAsk') return false;
  if (mode === 'auto' || mode === 'plan') return true;
  return Boolean(scope?.read_only_ceiling && scope?.auth_mode === 'interactive');
}

function inspectHostExec(cmd: string, scope?: ExecutionScope): ShellInspectionReport {
  return classifyShellCommand(cmd, {
    target: 'host_exec',
    isSuperAdmin: Boolean(scope?.is_super_admin),
    allowAllNamespaces: Boolean(scope?.is_super_admin || scope?.all_namespaces),
  });
}

/**
 * Policy 1 (`single_approval_only`):
 * 判定工具调用是否禁止进入 `alwaysAllowTools`（前端不展示「本会话总是允许」）。
 * - 3 个强交互工具、11 个交互式 K8s 写工具、企微通知、6 个非只读 kubernetes MCP、非只读 Bash 均为 true。
 * - `host_exec`：Tier 1/2/3 严格 `single_approval_only = true`；仅当 Tier 0 且策略为 `session_once` 时允许会话级 Tier 0 授权。
 */
export function isSingleApprovalOnlyTool(
  toolName: string,
  input?: Record<string, unknown> | null,
  scope?: ExecutionScope,
): boolean {
  if (isInteractiveUserTool(toolName)) return true;
  if (isKubeaK8sWriteTool(toolName)) return true;
  if (toolName === 'mcp__kubea__host_exec') {
    if (scope?.host_exec_tier0_policy === 'session_once') {
      const report = inspectHostExec(String(input?.command ?? ''), scope);
      if (report.tier === 0) return false;
    }
    return true;
  }
  if (isKubeaNotifyTool(toolName)) return true;
  if (toolName.startsWith('mcp__kubernetes__') && !K8S_MCP_READONLY_TOOLS.has(toolName)) return true;
  if (toolName === 'Bash') {
    const cmd = String(input?.command ?? '');
    return classifyBashCommand(cmd).decision !== 'readonly';
  }
  return false;
}

/**
 * Policy 2 (`mustApproveThisCall`):
 * 判定当前这一次工具调用是否必须在当前权限模式下停驻并请求单次人工审批（与 `single_approval_only` 显式解耦）：
 * - 无人值守 `dontAsk` 模式永不停驻审批（由独立白名单控制允许/拒绝）；
 * - 3 个强交互工具在所有交互模式（含 bypassPermissions）下均须停驻；
 * - `host_exec` Tier 0 在 `auto` + `auto_approve`（或 `session_once` 已授权）下免弹窗放行；Tier 1/2 须当次人工审批。
 */
export function mustApproveThisCall(
  toolName: string,
  input?: Record<string, unknown> | null,
  permissionMode: PermissionMode | 'ask' = 'auto',
  scope?: ExecutionScope,
  alwaysAllowTools?: ReadonlySet<string>,
): boolean {
  const raw = (permissionMode ?? 'auto').trim();
  const mode = raw === 'ask' ? 'default' : raw || 'auto';
  if (mode === 'dontAsk') return false;
  if (isInteractiveUserTool(toolName)) return true;
  if (mode === 'bypassPermissions') return false;
  if (toolName === 'mcp__kubea__host_exec' && scope) {
    const report = inspectHostExec(String(input?.command ?? ''), scope);
    if (report.tier === 0) {
      if (canAutoApproveHostExecTier0(mode, scope)) return false;
      const t0 = resolveHostExecTier0Policy(scope);
      if (t0 === 'session_once' && alwaysAllowTools?.has(HOST_EXEC_TIER0_SESSION_ALLOW_KEY)) return false;
      return true;
    }
    return true;
  }
  return isSingleApprovalOnlyTool(toolName, input, scope);
}

/**
 * 构造发送给前端 tool_confirm_request SSE 事件的确认元数据。
 */
export function buildToolConfirmMeta(
  toolName: string,
  input?: Record<string, unknown> | null,
  extra?: {
    scope?: ExecutionScope;
    shellInspection?: ShellInspectionReport;
    grayzoneReason?: string;
  },
): ToolConfirmMeta {
  const single_approval_only = isSingleApprovalOnlyTool(toolName, input, extra?.scope);
  const meta: ToolConfirmMeta = { single_approval_only };

  if (extra?.shellInspection) {
    meta.shell_inspection = extra.shellInspection;
    meta.risk_tier = `tier${extra.shellInspection.tier}`;
    if (extra.shellInspection.hostK8sBypassReason) {
      meta.risk_warning = extra.shellInspection.hostK8sBypassReason;
    }
  } else if (toolName === 'mcp__kubea__host_exec') {
    const cmd = String(input?.command ?? '');
    const riskWarning = detectHostK8sBypassCommand(cmd);
    if (riskWarning) meta.risk_warning = riskWarning;
  }

  if (extra?.grayzoneReason?.trim()) {
    meta.grayzone_reason = extra.grayzoneReason.trim();
  }
  return meta;
}

/**
 * 返回交互式工具（AskUserQuestion / ExitPlanMode / k8s_prepare_secret_update）在 PreToolUse 触发 ask 时的提示原因。
 */
export function interactiveToolAskReason(toolName: string): string {
  if (toolName === 'AskUserQuestion') return '等待用户回答澄清问题';
  if (toolName === 'ExitPlanMode') return '等待用户确认执行方案';
  if (toolName === 'mcp__kubea__k8s_prepare_secret_update') {
    return '等待用户通过安全表单录入并提交 Secret 变更';
  }
  return '等待用户确认';
}

/**
 * Auto 模式下 PreToolUse 本地确定性权限路由：
 * - 只读/安全/工作区文件写/交互式只读导出（export_logs）/已记忆非单次允许工具 -> allow
 * - readonly Bash -> allow；require_once / unknown Bash -> ask；Tier 3 Bash -> deny
 * - host_exec：Tier 3 -> deny；Tier 0 遵循 host_exec_tier0_policy（auto_approve 默认放行 / session_once / always_ask）；Tier 1/2 -> ask
 * - k8s_* 写工具、非只读 kubernetes MCP、企微通知 -> ask
 */
export function evaluateAutoPreToolDecision(
  toolName: string,
  input?: Record<string, unknown> | null,
  alwaysAllowTools?: ReadonlySet<string>,
  scope?: ExecutionScope,
): AutoPreToolDecision {
  if (
    alwaysAllowTools?.has(toolName) &&
    !isSingleApprovalOnlyTool(toolName, input, scope) &&
    !mustApproveThisCall(toolName, input, 'auto', scope, alwaysAllowTools)
  ) {
    return { permissionDecision: 'allow' };
  }
  if (
    RUNTIME_TASK_TOOLS.has(toolName) ||
    K8S_MCP_READONLY_TOOLS.has(toolName) ||
    isKubeaReadonlyTool(toolName) ||
    isKubeaInteractiveReadonlyTool(toolName) ||
    SAFE_AUTO_TOOLS.has(toolName) ||
    WRITE_PATH_TOOLS.has(toolName)
  ) {
    return { permissionDecision: 'allow' };
  }
  if (toolName === 'mcp__kubea__host_exec') {
    const cmd = String(input?.command ?? '');
    const report = inspectHostExec(cmd, scope);
    if (report.tier === 3 || report.hardBlocked) {
      return {
        permissionDecision: 'deny',
        permissionDecisionReason: report.reason || '安全策略拦截该远程主机高危命令',
        shellInspection: report,
      };
    }
    if (report.tier === 0) {
      const t0 = resolveHostExecTier0Policy(scope);
      if (t0 === 'auto_approve') {
        return {
          permissionDecision: 'allow',
          permissionDecisionReason: 'Tier 0 只读主机诊断命令自动放行',
          shellInspection: report,
        };
      }
      if (t0 === 'session_once' && alwaysAllowTools?.has(HOST_EXEC_TIER0_SESSION_ALLOW_KEY)) {
        return {
          permissionDecision: 'allow',
          permissionDecisionReason: 'Tier 0 只读主机诊断命令已获本会话放行',
          shellInspection: report,
        };
      }
      return {
        permissionDecision: 'ask',
        permissionDecisionReason: '远程主机 Tier 0 只读命令按策略需确认',
        shellInspection: report,
      };
    }
    return {
      permissionDecision: 'ask',
      permissionDecisionReason:
        report.hostK8sBypassReason ??
        (report.reason
          ? `检测到远程主机 Tier ${report.tier} 命令：${report.reason}`
          : '远程主机命令执行需当次人工确认'),
      shellInspection: report,
    };
  }
  if (toolName === 'Bash') {
    const cmd = String(input?.command ?? '');
    const report = classifyShellCommand(cmd, {
      target: 'local_bash',
      isSuperAdmin: scope ? Boolean(scope.is_super_admin) : true,
      allowAllNamespaces: scope ? Boolean(scope.is_super_admin || scope.all_namespaces) : true,
    });
    if (report.tier === 3 || report.hardBlocked) {
      return {
        permissionDecision: 'deny',
        permissionDecisionReason: report.reason || '安全策略拦截该终端命令',
        shellInspection: report,
      };
    }
    if (report.tier === 0) {
      return { permissionDecision: 'allow', shellInspection: report };
    }
    return {
      permissionDecision: 'ask',
      permissionDecisionReason:
        report.reason ||
        (report.isGrayzone
          ? '命令语法或动态内容无法静态确定，需人工单次确认'
          : '检测到高风险或集群变更命令，需人工确认'),
      shellInspection: report,
    };
  }
  if (isKubeaK8sWriteTool(toolName)) {
    return {
      permissionDecision: 'ask',
      permissionDecisionReason:
        toolName === 'mcp__kubea__k8s_prepare_secret_update'
          ? '涉及 Secret 变更，需通过带外安全表单由人工确认提交'
          : '该 K8s 结构化写工具含集群变更副作用，需人工确认',
    };
  }
  if (isKubeaNotifyTool(toolName)) {
    return {
      permissionDecision: 'ask',
      permissionDecisionReason: '即将向企业微信群发送消息或报告，需人工确认',
    };
  }
  return {
    permissionDecision: 'ask',
    permissionDecisionReason: '该工具含集群变更或执行副作用，需人工确认',
  };
}

export const evaluateToolConfirmation = evaluateAutoPreToolDecision;
