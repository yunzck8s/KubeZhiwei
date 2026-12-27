import type { BeforeToolCallContext, BeforeToolCallResult } from '@earendil-works/pi-agent-core';
import {
  checkScopedToolUse,
  filterMcpAllowedTools,
  isUnattendedSystemScope,
  resolveEffectivePermissionMode,
  type ExecutionScope,
} from '../../chatScope.ts';
import {
  buildToolConfirmMeta,
  evaluateAutoPreToolDecision,
  isSingleApprovalOnlyTool,
} from '../../confirmPolicy.ts';
import {
  SECRET_OOB_SAFE_ABORT_REASON,
  SECRET_OOB_SAFE_MISSING_TICKET_REASON,
  SECRET_OOB_TOOL_NAME,
  buildConfirmedToolInput,
  checkToolPathScope,
  extractSecretTicketId,
  filterToolConfirmAnswers,
  isInteractiveUserTool,
  resolveSafeConfirmReason,
} from '../../interactiveTools.ts';
import {
  K8S_MCP_READONLY_TOOLS,
  buildMcpAndAllowedToolsConfig,
  isKubeaInteractiveReadonlyTool,
  isKubeaMemoryWriteTool,
  isMemoryTool,
  isKubeaReadonlyTool,
} from '../../remediationPermissions.ts';
import type { ShellInspectionReport } from '../../plugins/bash-ast-guard/index.ts';
import { classifyGatedTool } from '../../plugins/evidence-verifier/index.ts';
import { validateSubagentOrDagCall } from '../../plugins/expert-registry/index.ts';
import { RUNTIME_TASK_TOOLS } from '../../taskState.ts';
import type { AuditDecision, ConfirmDecision, SseEmitter } from '../types.ts';
import {
  auditCallBaseKey,
  auditIdentityKey,
  computeAuditEventId,
  computeAuditEventIdFromIdentity,
  normalizeAuditParentId,
  normalizeAuditRole,
  normalizeInvocationSeq,
  sanitizeAuditInput,
  type AuditCallIdentity,
  type AuditCallRole,
} from './auditIdentity.ts';
import { isSkillEnabled, skillNameFromInput } from './interactiveAdapter.ts';
import {
  HOST_EXEC_TIER0_SESSION_ALLOW_KEY,
  SAFE_EXTENSION_READONLY_TOOLS,
  UNATTENDED_ALLOWED_BUILTIN,
  UNATTENDED_PHYSICALLY_REMOVED_TOOLS,
  evaluateInteractiveHostExec,
  evaluatePlanOrReadOnlyCeiling,
  evaluateShellFrontGate,
  evaluateUnattendedToolDecision,
  filterUnattendedRegisteredTools,
  refreshTier0SessionGrant,
  runBashGrayZoneCheck,
  type ShellGrayZoneClassifierFn,
} from './permissionGateShell.ts';

export {
  SAFE_EXTENSION_READONLY_TOOLS,
  UNATTENDED_PHYSICALLY_REMOVED_TOOLS,
  filterUnattendedRegisteredTools,
  auditCallBaseKey,
  auditIdentityKey,
  computeAuditEventId,
  computeAuditEventIdFromIdentity,
  normalizeAuditParentId,
  normalizeAuditRole,
  normalizeInvocationSeq,
  sanitizeAuditInput,
  type AuditCallIdentity,
  type AuditCallRole,
};

export interface PendingPiConfirm {
  identity: AuditCallIdentity;
  toolCallId: string;
  toolName: string;
  input: Record<string, unknown>;
  settle: (
    decision: ConfirmDecision,
    opts?: { reason?: string; denyMessage?: string; answers?: Record<string, string>; auditDecision?: AuditDecision },
  ) => void;
  timer: ReturnType<typeof setTimeout>;
}

export function findPendingConfirm(
  pendingConfirms: ReadonlyMap<string, PendingPiConfirm>,
  toolUseId: string,
  opts?: { role?: AuditCallRole; parentToolUseId?: string | null; invocationSeq?: number },
): PendingPiConfirm | undefined {
  const parent = normalizeAuditParentId(opts?.parentToolUseId);
  const role = normalizeAuditRole(opts?.role, parent);
  if (opts?.invocationSeq !== undefined) {
    return pendingConfirms.get(
      auditIdentityKey({
        role,
        parentToolUseId: parent,
        rawToolCallId: toolUseId,
        invocationSeq: normalizeInvocationSeq(opts.invocationSeq),
      }),
    );
  }
  let match: PendingPiConfirm | undefined;
  for (const p of pendingConfirms.values()) {
    if (
      p.identity.role === role &&
      p.identity.parentToolUseId === parent &&
      p.identity.rawToolCallId === toolUseId
    ) {
      if (!match || p.identity.invocationSeq < match.identity.invocationSeq) {
        match = p;
      }
    }
  }
  return match;
}

export interface PendingApprovedDecision {
  identity: AuditCallIdentity;
  toolCallId: string;
  toolName: string;
  input: Record<string, unknown>;
  decision: AuditDecision;
  reason?: string;
  parentToolUseId?: string;
  auditExtra?: Record<string, unknown>;
}

export interface PermissionGateOptions {
  sessionId: string;
  turnId?: string;
  sdkSessionId: string;
  requestedPermissionMode?: string;
  scope?: ExecutionScope;
  workspaceCwd: string;
  claudeConfigDir: string;
  remediationRunToken?: string;
  scheduleNotifyToken?: string;
  allowedAgents?: Record<string, unknown>;
  enabledSkills?: readonly string[] | null;
  subagentsDisabled?: boolean;
  confirmTimeoutMs: number;
  alwaysAllowTools: Set<string>;
  pendingConfirms: Map<string, PendingPiConfirm>;
  confirmedInputs: Map<string, Record<string, unknown>>;
  auditedToolCallIds: Set<string>;
  pendingApprovedDecisions?: Map<string, PendingApprovedDecision>;
  emit: SseEmitter;
  postAudit: (fields: Record<string, unknown>) => void;
  agentId?: string;
  onPlanModeApproved?: () => void;
  /** Optional latched hard-stop callback (e.g. from TurnGuard 5x loop block or budget exhaustion). */
  isHardStopped?: () => { stopped: boolean; reason?: string } | null;
  /** Optional gray-zone subModel classifier for AST-unknown / Tier 2 Bash & host_exec commands. */
  classifyGrayZone?: ShellGrayZoneClassifierFn;
  /** Optional mandatory evidence review gate before external notify / ExitPlanMode / remediation submission. */
  verifyEvidenceSubmission?: (
    toolName: string,
    input: Record<string, unknown>,
    signal?: AbortSignal,
  ) => Promise<{ allow: boolean; reason?: string }>;
  /** Optional external MCP approval verifier (true only when in admin approved_readonly_tools and matching catalog_schema_sha256). */
  isApprovedReadonlyExternalTool?: (toolName: string) => boolean;
}

const PRE_EXEC_CANCEL_REASON = '工具在执行前已取消';

function normalizeDurationMs(durationMs: unknown): number | undefined {
  if (typeof durationMs !== 'number' || !Number.isFinite(durationMs) || durationMs < 0) return undefined;
  return Math.round(durationMs);
}

/**
 * Deterministic permission gate for Pi `beforeToolCall`.
 *
 * - Common front gate: Skill enabled -> Bash hard-block + fail-closed execution_scope -> subagent check -> scope/path guard.
 * - Branch A (Unattended: dontAsk / investigate / schedule): independent pre-approved allowlist via
 *   buildMcpAndAllowedToolsConfig(). Never calls evaluateAutoPreToolDecision(). Never parks.
 * - Branch B (Interactive): AskUserQuestion, ExitPlanMode, and k8s_prepare_secret_update ALWAYS park even
 *   under bypassPermissions. Secret OOB approval enforces secondary fail-closed ticket_id validation and
 *   filters SSE `tool_confirm_resolved.answers` strictly to `{ ticket_id }`.
 * - Audit identity: every map/set (`pendingApproved`, `auditedToolCallIds`, `confirmedInputs`, `pendingConfirms`)
 *   is keyed strictly by `JSON.stringify([role, parentToolUseId, rawToolCallId, invocationSeq])`.
 *   Pi starts reserve a sequence even before validation. End events carry that exact sequence
 *   so a duplicate delivery is deduplicated independently from re-executions.
 */
export function createPermissionGate(opts: PermissionGateOptions) {
  let effectiveMode = resolveEffectivePermissionMode(
    opts.requestedPermissionMode as Parameters<typeof resolveEffectivePermissionMode>[0],
    opts.scope,
  );
  const unattended = isUnattendedSystemScope(opts.scope) || effectiveMode === 'dontAsk';
  refreshTier0SessionGrant(opts.alwaysAllowTools, unattended ? undefined : opts.scope);
  const sysKind = opts.scope?.system_kind?.trim();
  const pendingApproved = opts.pendingApprovedDecisions ?? new Map<string, PendingApprovedDecision>();
  const turnId = opts.turnId?.trim() ?? '';
  const isUnapprovedExternalMcp = (name: string): boolean =>
    name.startsWith('mcp__ext__') && !opts.isApprovedReadonlyExternalTool?.(name);

  const callSeqCounters = new Map<string, number>();
  const activeSeqQueues = new Map<string, number[]>();
  const confirmedSeqQueues = new Map<string, number[]>();
  const lastSettledSeqByBaseKey = new Map<string, number>();

  const makeIdentity = (
    rawToolCallId: string,
    parentToolUseId: string | null | undefined,
    role: AuditCallRole | undefined,
    invocationSeq: number,
  ): AuditCallIdentity => {
    const normalizedParent = normalizeAuditParentId(parentToolUseId);
    const normalizedRole = normalizeAuditRole(role, normalizedParent);
    return {
      sessionId: opts.sessionId,
      turnId,
      role: normalizedRole,
      parentToolUseId: normalizedParent,
      rawToolCallId,
      invocationSeq: normalizeInvocationSeq(invocationSeq),
    };
  };

  const pushSeq = (map: Map<string, number[]>, baseKey: string, seq: number) => {
    const list = map.get(baseKey);
    if (list) {
      if (!list.includes(seq)) list.push(seq);
    } else {
      map.set(baseKey, [seq]);
    }
  };

  const shiftSeq = (map: Map<string, number[]>, baseKey: string): number | undefined => {
    const list = map.get(baseKey);
    if (!list || list.length === 0) return undefined;
    const next = list.shift();
    if (list.length === 0) map.delete(baseKey);
    return next;
  };

  const removeSeq = (map: Map<string, number[]>, baseKey: string, seq: number) => {
    const list = map.get(baseKey);
    if (!list) return;
    const idx = list.indexOf(seq);
    if (idx >= 0) list.splice(idx, 1);
    if (list.length === 0) map.delete(baseKey);
  };

  const allocInvocationSeq = (
    role: AuditCallRole,
    parentToolUseId: string | null,
    rawToolCallId: string,
  ): number => {
    const baseKey = auditCallBaseKey(role, parentToolUseId, rawToolCallId);
    const next = (callSeqCounters.get(baseKey) ?? 0) + 1;
    callSeqCounters.set(baseKey, next);
    return next;
  };

  const resolveSeqForSettlement = (
    role: AuditCallRole,
    parentToolUseId: string | null,
    rawToolCallId: string,
    explicitSeq?: number,
  ): number => {
    const baseKey = auditCallBaseKey(role, parentToolUseId, rawToolCallId);
    if (explicitSeq !== undefined) {
      const seq = normalizeInvocationSeq(explicitSeq);
      const prevMax = callSeqCounters.get(baseKey) ?? 0;
      if (seq > prevMax) callSeqCounters.set(baseKey, seq);
      removeSeq(activeSeqQueues, baseKey, seq);
      lastSettledSeqByBaseKey.set(baseKey, Math.max(lastSettledSeqByBaseKey.get(baseKey) ?? 0, seq));
      return seq;
    }
    const queued = shiftSeq(activeSeqQueues, baseKey);
    if (queued !== undefined) {
      lastSettledSeqByBaseKey.set(baseKey, Math.max(lastSettledSeqByBaseKey.get(baseKey) ?? 0, queued));
      return queued;
    }
    const lastSettled = lastSettledSeqByBaseKey.get(baseKey);
    if (lastSettled !== undefined) {
      return lastSettled;
    }
    const seq = allocInvocationSeq(role, parentToolUseId, rawToolCallId);
    lastSettledSeqByBaseKey.set(baseKey, seq);
    return seq;
  };

  const stageConfirmedInput = (identity: AuditCallIdentity, updatedInput: Record<string, unknown>) => {
    const key = auditIdentityKey(identity);
    const baseKey = auditCallBaseKey(identity.role, identity.parentToolUseId, identity.rawToolCallId);
    opts.confirmedInputs.set(key, updatedInput);
    pushSeq(confirmedSeqQueues, baseKey, identity.invocationSeq);
  };

  const clearConfirmedInput = (identity: AuditCallIdentity) => {
    const key = auditIdentityKey(identity);
    const baseKey = auditCallBaseKey(identity.role, identity.parentToolUseId, identity.rawToolCallId);
    opts.confirmedInputs.delete(key);
    removeSeq(confirmedSeqQueues, baseKey, identity.invocationSeq);
  };

  const validRemediationToken = sysKind === 'investigate' ? opts.remediationRunToken : undefined;
  const validScheduleNotifyToken = sysKind === 'schedule' ? opts.scheduleNotifyToken : undefined;
  const { allowedTools: rawUnattendedAllowed } = buildMcpAndAllowedToolsConfig(
    '',
    validRemediationToken,
    [...RUNTIME_TASK_TOOLS, ...UNATTENDED_ALLOWED_BUILTIN],
    validScheduleNotifyToken,
    undefined,
    false,
  );
  const unattendedAllowSet = new Set(filterMcpAllowedTools(rawUnattendedAllowed, opts.scope));

  const recordAuditForIdentity = (identity: AuditCallIdentity, fields: Record<string, unknown>) => {
    const key = auditIdentityKey(identity);
    const baseKey = auditCallBaseKey(identity.role, identity.parentToolUseId, identity.rawToolCallId);
    pendingApproved.delete(key);
    removeSeq(activeSeqQueues, baseKey, identity.invocationSeq);
    clearConfirmedInput(identity);
    lastSettledSeqByBaseKey.set(baseKey, Math.max(lastSettledSeqByBaseKey.get(baseKey) ?? 0, identity.invocationSeq));
    if (opts.auditedToolCallIds.has(key)) return;
    opts.auditedToolCallIds.add(key);

    const toolNameForReason = typeof fields.tool_name === 'string' ? fields.tool_name : '';
    const decisionForReason = typeof fields.decision === 'string' ? fields.decision : '';
    // Go records successful exports with the final row count and byte size.
    if (toolNameForReason === 'mcp__kubea__export_logs' && fields.is_error === false &&
        (decisionForReason === 'allow' || decisionForReason === 'allow_always')) return;
    const sanitizedReason =
      fields.reason !== undefined
        ? resolveSafeConfirmReason(toolNameForReason, decisionForReason, fields.reason, {
            missingSecretTicket:
              toolNameForReason === SECRET_OOB_TOOL_NAME &&
              typeof fields.reason === 'string' &&
              fields.reason.includes('ticket_id'),
          })
        : undefined;
    const durationMs =
      decisionForReason === 'cancelled' ? undefined : normalizeDurationMs(fields.duration_ms);
    const payload: Record<string, unknown> = {
      sdk_session_id: opts.sdkSessionId,
      ...fields,
      tool_use_id: identity.rawToolCallId,
      audit_event_id: computeAuditEventIdFromIdentity(identity),
    };
    if (identity.parentToolUseId !== null) {
      payload.parent_tool_use_id = identity.parentToolUseId;
    } else {
      delete payload.parent_tool_use_id;
    }
    if (sanitizedReason !== undefined) payload.reason = sanitizedReason;
    else delete payload.reason;
    if (durationMs !== undefined) payload.duration_ms = durationMs;
    else delete payload.duration_ms;
    if (isMemoryTool(toolNameForReason)) payload.tool_input = {};
    opts.postAudit(payload);
  };

  const recordAuditOnce = (
    toolCallId: string,
    fields: Record<string, unknown>,
    parentToolUseId?: string | null,
    idOpts?: { role?: AuditCallRole; invocationSeq?: number },
  ) => {
    const rawParent =
      typeof fields.parent_tool_use_id === 'string' && fields.parent_tool_use_id.trim()
        ? fields.parent_tool_use_id
        : parentToolUseId;
    const normalizedParent = normalizeAuditParentId(rawParent);
    const normalizedRole = normalizeAuditRole(idOpts?.role, normalizedParent);
    const seq = resolveSeqForSettlement(normalizedRole, normalizedParent, toolCallId, idOpts?.invocationSeq);
    const identity = makeIdentity(toolCallId, normalizedParent, normalizedRole, seq);
    recordAuditForIdentity(identity, fields);
  };

  const allowAndStage = (
    identity: AuditCallIdentity,
    toolName: string,
    input: Record<string, unknown>,
    stagedSubagentInput?: Record<string, unknown>,
    auditMeta?: { reason?: string; auditExtra?: Record<string, unknown> },
  ): undefined => {
    const key = auditIdentityKey(identity);
    const baseKey = auditCallBaseKey(identity.role, identity.parentToolUseId, identity.rawToolCallId);
    if (stagedSubagentInput) {
      stageConfirmedInput(identity, stagedSubagentInput);
    }
    const stagedInput = opts.confirmedInputs.get(key) ?? input;
    pendingApproved.set(key, {
      identity,
      toolCallId: identity.rawToolCallId,
      toolName,
      input: stagedInput,
      decision: 'allow',
      ...(auditMeta?.reason ? { reason: auditMeta.reason } : {}),
      ...(auditMeta?.auditExtra ? { auditExtra: auditMeta.auditExtra } : {}),
      ...(identity.parentToolUseId !== null ? { parentToolUseId: identity.parentToolUseId } : {}),
    });
    pushSeq(activeSeqQueues, baseKey, identity.invocationSeq);
    return undefined;
  };

  const denyWithAudit = (
    identity: AuditCallIdentity,
    toolName: string,
    input: Record<string, unknown>,
    reason: string,
    emitDeniedEvent = true,
    auditDecision: AuditDecision = 'deny',
  ): BeforeToolCallResult => {
    const safeReason =
      resolveSafeConfirmReason(toolName, auditDecision, reason) ??
      (auditDecision === 'cancelled' ? PRE_EXEC_CANCEL_REASON : '操作已被安全策略拒绝');
    if (emitDeniedEvent) {
      opts.emit({
        event: 'tool_permission_denied',
        data: { tool_use_id: identity.rawToolCallId, tool_name: toolName, reason: safeReason },
      });
    }
    recordAuditForIdentity(identity, {
      tool_name: toolName,
      tool_input: sanitizeAuditInput(input),
      decision: auditDecision,
      is_error: true,
      reason: safeReason,
    });
    return { block: true, reason: safeReason };
  };

  const parkForApproval = (
    identity: AuditCallIdentity,
    toolName: string,
    input: Record<string, unknown>,
    signal?: AbortSignal,
    confirmExtra?: { shellInspection?: ShellInspectionReport; grayzoneReason?: string },
  ): Promise<BeforeToolCallResult | undefined> => {
    // A verifier or classifier may have returned after the work phase ended.
    if (signal?.aborted) {
      return Promise.resolve(denyWithAudit(identity, toolName, input, PRE_EXEC_CANCEL_REASON, false, 'cancelled'));
    }
    const key = auditIdentityKey(identity);
    const baseKey = auditCallBaseKey(identity.role, identity.parentToolUseId, identity.rawToolCallId);
    const confirmMeta = buildToolConfirmMeta(toolName, input, {
      scope: opts.scope,
      shellInspection: confirmExtra?.shellInspection,
      grayzoneReason: confirmExtra?.grayzoneReason,
    });
    if (isUnapprovedExternalMcp(toolName)) confirmMeta.single_approval_only = true;
    opts.emit({
      event: 'tool_confirm_request',
      data: {
        tool_use_id: identity.rawToolCallId,
        name: toolName,
        input,
        timeout_ms: opts.confirmTimeoutMs,
        ...confirmMeta,
      },
    });
    return new Promise<BeforeToolCallResult | undefined>((resolvePromise) => {
      let settled = false;
      const cleanup = () => {
        clearTimeout(timer);
        opts.pendingConfirms.delete(key);
        signal?.removeEventListener('abort', onAbort);
      };
      const settle = (
        decision: ConfirmDecision,
        detail?: {
          reason?: string;
          denyMessage?: string;
          answers?: Record<string, string>;
          auditDecision?: AuditDecision;
        },
      ) => {
        if (settled) return;
        settled = true;
        cleanup();

        let effectiveDecision: ConfirmDecision = decision;
        let resolvedAnswers: Record<string, string> | undefined;
        let updatedInput: Record<string, unknown> = input;
        let missingSecretTicket = false;

        if (decision === 'allow' || decision === 'allow_always') {
          if (toolName === SECRET_OOB_TOOL_NAME) {
            const ticketId = extractSecretTicketId(detail?.answers);
            if (!ticketId) {
              effectiveDecision = 'deny';
              missingSecretTicket = true;
              resolvedAnswers = undefined;
            } else {
              resolvedAnswers = { ticket_id: ticketId };
              updatedInput = buildConfirmedToolInput(toolName, input, resolvedAnswers);
            }
          } else {
            resolvedAnswers = filterToolConfirmAnswers(toolName, decision, detail?.answers);
            updatedInput = buildConfirmedToolInput(toolName, input, resolvedAnswers);
          }
        }

        const effectiveAuditDecision: AuditDecision =
          effectiveDecision === 'allow' || effectiveDecision === 'allow_always'
            ? effectiveDecision
            : (detail?.auditDecision ?? effectiveDecision);
        const safeDetailReason = resolveSafeConfirmReason(
          toolName,
          effectiveAuditDecision,
          detail?.reason,
          { missingSecretTicket },
        );

        opts.emit({
          event: 'tool_confirm_resolved',
          data: {
            tool_use_id: identity.rawToolCallId,
            decision: effectiveDecision,
            ...(safeDetailReason ? { reason: safeDetailReason } : {}),
            ...(resolvedAnswers !== undefined ? { answers: resolvedAnswers } : {}),
          },
        });

        if (effectiveDecision === 'allow' || effectiveDecision === 'allow_always') {
          if (
            effectiveDecision === 'allow_always' &&
            !isInteractiveUserTool(toolName) &&
            !isSingleApprovalOnlyTool(toolName, input, opts.scope) &&
            !isUnapprovedExternalMcp(toolName)
          ) {
            if (toolName === 'mcp__kubea__host_exec' && confirmExtra?.shellInspection?.tier === 0) {
              opts.alwaysAllowTools.add(HOST_EXEC_TIER0_SESSION_ALLOW_KEY);
            } else if (toolName !== 'mcp__kubea__host_exec') {
              opts.alwaysAllowTools.add(toolName);
            }
          }
          if (toolName === 'ExitPlanMode' && effectiveMode === 'plan') {
            effectiveMode = 'auto';
            opts.onPlanModeApproved?.();
          }
          stageConfirmedInput(identity, updatedInput);
          pendingApproved.set(key, {
            identity,
            toolCallId: identity.rawToolCallId,
            toolName,
            input: updatedInput,
            decision: effectiveDecision,
            ...(safeDetailReason ? { reason: safeDetailReason } : {}),
          });
          pushSeq(activeSeqQueues, baseKey, identity.invocationSeq);
          resolvePromise(undefined);
        } else {
          const defaultDeny =
            toolName === 'AskUserQuestion' ? '用户跳过了该提问' : '用户拒绝了该操作';
          const reason = missingSecretTicket
            ? SECRET_OOB_SAFE_MISSING_TICKET_REASON
            : toolName === SECRET_OOB_TOOL_NAME
              ? (safeDetailReason ?? SECRET_OOB_SAFE_ABORT_REASON)
              : (resolveSafeConfirmReason(toolName, effectiveAuditDecision, detail?.denyMessage) ??
                (defaultDeny + (safeDetailReason ? `：${safeDetailReason}` : '')));
          recordAuditForIdentity(identity, {
            tool_name: toolName,
            tool_input: sanitizeAuditInput(input),
            decision: effectiveAuditDecision,
            is_error: true,
            reason,
          });
          resolvePromise({ block: true, reason });
        }
      };

      const onAbort = () => {
        settle('deny', { denyMessage: 'Operation aborted', auditDecision: 'cancelled' });
      };

      const timer = setTimeout(() => {
        const mins = Math.max(1, Math.round(opts.confirmTimeoutMs / 60_000));
        settle('timeout', { denyMessage: `用户未在 ${mins} 分钟内确认，操作已自动取消` });
      }, opts.confirmTimeoutMs);
      timer.unref?.();

      if (signal?.aborted) {
        onAbort();
        return;
      }
      signal?.addEventListener('abort', onAbort, { once: true });
      opts.pendingConfirms.set(key, {
        identity,
        toolCallId: identity.rawToolCallId,
        toolName,
        input,
        settle,
        timer,
      });
    });
  };

  return {
    getEffectiveMode: () => effectiveMode,
    setPlanMode: () => {
      effectiveMode = 'plan';
    },
    recordAuditOnce,
    takeConfirmedInput(
      rawToolCallId: string,
      idOpts?: { role?: AuditCallRole; parentToolUseId?: string | null; invocationSeq?: number },
    ): Record<string, unknown> | undefined {
      const normalizedParent = normalizeAuditParentId(idOpts?.parentToolUseId);
      const normalizedRole = normalizeAuditRole(idOpts?.role, normalizedParent);
      const baseKey = auditCallBaseKey(normalizedRole, normalizedParent, rawToolCallId);
      const seq =
        idOpts?.invocationSeq !== undefined
          ? normalizeInvocationSeq(idOpts.invocationSeq)
          : shiftSeq(confirmedSeqQueues, baseKey);
      if (seq === undefined) return undefined;
      if (idOpts?.invocationSeq !== undefined) {
        removeSeq(confirmedSeqQueues, baseKey, seq);
      }
      const key = auditIdentityKey({
        role: normalizedRole,
        parentToolUseId: normalizedParent,
        rawToolCallId,
        invocationSeq: seq,
      });
      const val = opts.confirmedInputs.get(key);
      if (val !== undefined) opts.confirmedInputs.delete(key);
      return val;
    },
    allocateMainSeq: (id: string) => allocInvocationSeq('main', null, id),
    hasPendingDecision(
      toolCallId: string,
      parentToolUseId?: string | null,
      idOpts?: { role?: AuditCallRole; invocationSeq?: number },
    ): boolean {
      const normalizedParent = normalizeAuditParentId(parentToolUseId);
      const normalizedRole = normalizeAuditRole(idOpts?.role, normalizedParent);
      if (idOpts?.invocationSeq !== undefined) {
        return pendingApproved.has(
          auditIdentityKey({
            role: normalizedRole,
            parentToolUseId: normalizedParent,
            rawToolCallId: toolCallId,
            invocationSeq: normalizeInvocationSeq(idOpts.invocationSeq),
          }),
        );
      }
      const list = activeSeqQueues.get(auditCallBaseKey(normalizedRole, normalizedParent, toolCallId));
      if (list && list.length > 0) {
        for (const seq of list) {
          if (
            pendingApproved.has(
              auditIdentityKey({
                role: normalizedRole,
                parentToolUseId: normalizedParent,
                rawToolCallId: toolCallId,
                invocationSeq: seq,
              }),
            )
          ) {
            return true;
          }
        }
      }
      for (const p of pendingApproved.values()) {
        if (
          p.identity.role === normalizedRole &&
          p.identity.parentToolUseId === normalizedParent &&
          p.identity.rawToolCallId === toolCallId
        ) {
          return true;
        }
      }
      return false;
    },
    cancelBeforeExecution(
      toolCallId: string,
      toolName: string,
      args?: unknown,
      parentToolUseId?: string | null,
      reason?: string,
      idOpts?: { role?: AuditCallRole; invocationSeq?: number },
    ) {
      const normalizedParent = normalizeAuditParentId(parentToolUseId);
      const normalizedRole = normalizeAuditRole(idOpts?.role, normalizedParent);
      const seq = resolveSeqForSettlement(normalizedRole, normalizedParent, toolCallId, idOpts?.invocationSeq);
      const identity = makeIdentity(toolCallId, normalizedParent, normalizedRole, seq);
      const key = auditIdentityKey(identity);
      const pending = pendingApproved.get(key);
      pendingApproved.delete(key);
      const targetName = pending?.toolName ?? toolName;
      const safeReason =
        resolveSafeConfirmReason(targetName, 'cancelled', reason ?? PRE_EXEC_CANCEL_REASON) ??
        PRE_EXEC_CANCEL_REASON;
      recordAuditForIdentity(identity, {
        tool_name: targetName,
        tool_input: sanitizeAuditInput(pending?.input ?? args ?? {}),
        decision: 'cancelled',
        is_error: true,
        reason: safeReason,
      });
    },
    // 未注册工具及无效参数会在 Pi 执行权限钩子前被拒绝，勿记录未经校验的原始输入。
    recordSkippedCall(
      toolCallId: string,
      toolName: string,
      parentToolUseId?: string | null,
      reason?: string,
      idOpts?: { role?: AuditCallRole; invocationSeq?: number },
    ) {
      const normalizedParent = normalizeAuditParentId(parentToolUseId);
      const normalizedRole = normalizeAuditRole(idOpts?.role, normalizedParent);
      const seq = resolveSeqForSettlement(normalizedRole, normalizedParent, toolCallId, idOpts?.invocationSeq);
      const identity = makeIdentity(toolCallId, normalizedParent, normalizedRole, seq);
      const key = auditIdentityKey(identity);
      if (!opts.auditedToolCallIds.has(key)) {
        denyWithAudit(
          identity,
          toolName,
          {},
          reason?.trim() || '工具未获授权或参数校验失败',
          true,
        );
      }
    },

    finalizeExecutedCall(
      toolCallId: string,
      toolName: string,
      args: unknown,
      execOpts: {
        isError?: boolean;
        durationMs?: number;
        parentToolUseId?: string | null;
        role?: AuditCallRole;
        invocationSeq?: number;
        skipped?: boolean;
        decision?: AuditDecision;
        reason?: string;
      } = {},
    ) {
      if (execOpts.decision === 'cancelled') {
        this.cancelBeforeExecution(toolCallId, toolName, args, execOpts.parentToolUseId, execOpts.reason, {
          role: execOpts.role,
          invocationSeq: execOpts.invocationSeq,
        });
        return;
      }
      const normalizedParent = normalizeAuditParentId(execOpts.parentToolUseId);
      const normalizedRole = normalizeAuditRole(execOpts.role, normalizedParent);
      const seq = resolveSeqForSettlement(normalizedRole, normalizedParent, toolCallId, execOpts.invocationSeq);
      const identity = makeIdentity(toolCallId, normalizedParent, normalizedRole, seq);
      const key = auditIdentityKey(identity);
      const pending = pendingApproved.get(key);
      if (pending) {
        pendingApproved.delete(key);
        recordAuditForIdentity(identity, {
          ...(pending.auditExtra ?? {}),
          tool_name: pending.toolName,
          tool_input: sanitizeAuditInput(pending.input),
          decision: execOpts.decision ?? pending.decision,
          ...(pending.reason ? { reason: pending.reason } : execOpts.reason ? { reason: execOpts.reason } : {}),
          is_error: Boolean(execOpts.isError),
          ...(execOpts.durationMs !== undefined ? { duration_ms: execOpts.durationMs } : {}),
        });
        return;
      }
      if (execOpts.skipped) {
        if (!opts.auditedToolCallIds.has(key)) {
          denyWithAudit(identity, toolName, {}, execOpts.reason?.trim() || '工具未获授权或参数校验失败', true);
        }
        return;
      }
      recordAuditForIdentity(identity, {
        tool_name: toolName,
        tool_input: sanitizeAuditInput(args),
        decision: execOpts.decision ?? 'allow',
        ...(execOpts.reason ? { reason: execOpts.reason } : {}),
        is_error: Boolean(execOpts.isError),
        ...(execOpts.durationMs !== undefined ? { duration_ms: execOpts.durationMs } : {}),
      });
    },

    flushPendingAudits() {
      for (const [key, pending] of [...pendingApproved.entries()]) {
        pendingApproved.delete(key);
        const safeReason =
          pending.toolName === SECRET_OOB_TOOL_NAME ? SECRET_OOB_SAFE_ABORT_REASON : PRE_EXEC_CANCEL_REASON;
        recordAuditForIdentity(pending.identity, {
          tool_name: pending.toolName,
          tool_input: sanitizeAuditInput(pending.input),
          decision: 'cancelled',
          is_error: true,
          reason: safeReason,
        });
      }
    },

    async beforeToolCall(
      ctx: Pick<BeforeToolCallContext, 'toolCall' | 'args'>,
      signal?: AbortSignal,
      reservedSeq?: number,
    ): Promise<BeforeToolCallResult | undefined> {
      const toolName = ctx.toolCall.name;
      const toolCallId = ctx.toolCall.id;
      const input = (ctx.args && typeof ctx.args === 'object' && !Array.isArray(ctx.args)
        ? (ctx.args as Record<string, unknown>)
        : {}) as Record<string, unknown>;
      const invocationSeq = reservedSeq ?? allocInvocationSeq('main', null, toolCallId);
      const identity = makeIdentity(toolCallId, null, 'main', invocationSeq);

      if (signal?.aborted) {
        return denyWithAudit(identity, toolName, input, PRE_EXEC_CANCEL_REASON, false, 'cancelled');
      }

      // Latched batch hard-stop (e.g. TurnGuard 5x repeat/oscillation block or budget exhaustion):
      // block subsequent calls in the batch with terminate: true so execution halts cleanly.
      const hardStop = opts.isHardStopped?.();
      if (hardStop?.stopped) {
        const res = denyWithAudit(
          identity,
          toolName,
          input,
          hardStop.reason ?? '循环守卫已触发硬阻断，停止后续工具调用',
          true,
          'deny',
        );
        return { ...res, terminate: true };
      }

      // ===== 1. Common Front Gate (ALL modes) =====
      if (toolName === 'Skill' && !isSkillEnabled(skillNameFromInput(input), opts.enabledSkills)) {
        return denyWithAudit(identity, toolName, input, '当前会话未启用该技能');
      }
      const shellFront = evaluateShellFrontGate(toolName, input, opts.scope, unattended);
      if (shellFront.denyReason) {
        return denyWithAudit(identity, toolName, input, shellFront.denyReason);
      }
      const subagentCheck = validateSubagentOrDagCall(toolName, input, {
        agentId: opts.agentId,
        allowedAgents: opts.allowedAgents,
        subagentsDisabled: opts.subagentsDisabled,
      });
      if (!subagentCheck.allowed) {
        return denyWithAudit(identity, toolName, input, subagentCheck.reason ?? '子代理工具调用被拒绝');
      }
      const stagedSubagentInput = subagentCheck.updatedInput;

      const scopeCheck = checkScopedToolUse(toolName, input, {
        workspaceCwd: opts.workspaceCwd,
        claudeConfigDir: opts.claudeConfigDir,
        scope: opts.scope,
        checkPath: checkToolPathScope,
      });
      if (scopeCheck.denyReason) {
        return denyWithAudit(identity, toolName, input, scopeCheck.denyReason);
      }

      // ===== 2. Branch A: Unattended (dontAsk / investigate / schedule / watch) =====
      if (unattended) {
        const res = await evaluateUnattendedToolDecision({
          toolName,
          input,
          scope: opts.scope,
          sysKind,
          remediationRunToken: opts.remediationRunToken,
          scheduleNotifyToken: opts.scheduleNotifyToken,
          unattendedAllowSet,
          isApprovedReadonlyExternalTool: opts.isApprovedReadonlyExternalTool,
          verifyEvidenceSubmission: opts.verifyEvidenceSubmission,
          signal,
        });
        return res.allow
          ? allowAndStage(identity, toolName, input, stagedSubagentInput)
          : denyWithAudit(identity, toolName, input, res.denyReason ?? `无人值守模式拒绝工具 ${toolName}`);
      }

      // ===== 3. Branch B: Interactive =====
      // Enforce plan mode and read_only_ceiling before memory-write, external MCP, and bypassPermissions.
      const ceilingCheck = evaluatePlanOrReadOnlyCeiling({
        toolName,
        effectiveMode,
        scope: opts.scope,
        shellReport: shellFront.report,
        isApprovedReadonlyExternalTool: opts.isApprovedReadonlyExternalTool,
      });
      if (ceilingCheck.denyReason) {
        return denyWithAudit(identity, toolName, input, ceilingCheck.denyReason);
      }

      // Mandatory evidence review gate (when enabled) runs BEFORE external send or ExitPlanMode approval.
      if (opts.verifyEvidenceSubmission && classifyGatedTool(toolName, input) !== null) {
        const ev = await opts.verifyEvidenceSubmission(toolName, input, signal);
        if (!ev.allow) return denyWithAudit(identity, toolName, input, ev.reason ?? '证据复核未通过，已保留草稿并阻断提交');
      }
      // Strong interactive tools ALWAYS park even under bypassPermissions or allow_always.
      if (isInteractiveUserTool(toolName)) {
        return parkForApproval(identity, toolName, input, signal);
      }

      // host_exec Tier 0/1/2 interactive routing (Tier 3 and scopeMaxTier already enforced in front gate).
      if (toolName === 'mcp__kubea__host_exec' && shellFront.report) {
        const hostDec = await evaluateInteractiveHostExec({
          command: String(input.command ?? ''),
          report: shellFront.report,
          effectiveMode,
          scope: opts.scope,
          alwaysAllowTools: opts.alwaysAllowTools,
          classifyGrayZone: opts.classifyGrayZone,
          signal,
        });
        if (hostDec.action === 'deny') {
          return denyWithAudit(identity, toolName, input, hostDec.reason ?? '灰区安全策略拒绝该主机命令');
        }
        if (hostDec.action === 'allow') {
          if (shellFront.report.tier === 0 && hostDec.approvalMode !== 'bypass') {
            opts.emit({
              event: 'host_exec_tier0_auto_approved',
              data: {
                tool_use_id: identity.rawToolCallId,
                approval_mode: hostDec.approvalMode,
                risk_tier: 'tier0',
                shell_inspection: shellFront.report,
              },
            });
          }
          return allowAndStage(identity, toolName, input, stagedSubagentInput, {
            reason: hostDec.reason,
            auditExtra: { risk_tier: `tier${shellFront.report.tier}`, approval_mode: hostDec.approvalMode ?? 'auto_approve' },
          });
        }
        return parkForApproval(identity, toolName, input, signal, {
          shellInspection: shellFront.report,
          grayzoneReason: hostDec.grayzoneReason,
        });
      }

      // External MCP tools fail closed to single-call approval unless explicitly approved readonly with matching SHA.
      if (toolName.startsWith('mcp__ext__')) {
        return opts.isApprovedReadonlyExternalTool?.(toolName)
          ? allowAndStage(identity, toolName, input, stagedSubagentInput)
          : parkForApproval(identity, toolName, input, signal);
      }

      if (effectiveMode === 'bypassPermissions') {
        return allowAndStage(identity, toolName, input, stagedSubagentInput);
      }

      if (
        RUNTIME_TASK_TOOLS.has(toolName) ||
        SAFE_EXTENSION_READONLY_TOOLS.has(toolName) ||
        K8S_MCP_READONLY_TOOLS.has(toolName) ||
        isKubeaReadonlyTool(toolName) ||
        isKubeaInteractiveReadonlyTool(toolName) ||
        isKubeaMemoryWriteTool(toolName)
      ) {
        return allowAndStage(identity, toolName, input, stagedSubagentInput);
      }

      if (opts.alwaysAllowTools.has(toolName) && !isSingleApprovalOnlyTool(toolName, input, opts.scope)) {
        return allowAndStage(identity, toolName, input, stagedSubagentInput);
      }

      if (effectiveMode === 'auto') {
        const autoDecision = evaluateAutoPreToolDecision(toolName, input, opts.alwaysAllowTools, opts.scope);
        if (autoDecision.permissionDecision === 'deny') {
          return denyWithAudit(identity, toolName, input, autoDecision.permissionDecisionReason ?? '安全策略拦截该操作');
        }
        if (autoDecision.permissionDecision === 'allow') {
          return allowAndStage(identity, toolName, input, stagedSubagentInput);
        }
        const gz = toolName === 'Bash'
          ? await runBashGrayZoneCheck({ command: String(input.command ?? ''), report: shellFront.report, effectiveMode, classifyGrayZone: opts.classifyGrayZone, signal })
          : {};
        if (gz.denyReason) return denyWithAudit(identity, toolName, input, gz.denyReason);
        return parkForApproval(identity, toolName, input, signal, {
          shellInspection: shellFront.report,
          grayzoneReason: gz.grayzoneReason,
        });
      }

      if (effectiveMode === 'acceptEdits' && (toolName === 'Write' || toolName === 'Edit' || toolName === 'MultiEdit')) {
        return allowAndStage(identity, toolName, input, stagedSubagentInput);
      }

      if (effectiveMode === 'plan' && (toolName === 'Read' || toolName === 'Glob' || toolName === 'Grep' || toolName === 'Skill')) {
        return allowAndStage(identity, toolName, input, stagedSubagentInput);
      }

      return parkForApproval(identity, toolName, input, signal, { shellInspection: shellFront.report });
    },
  };
}
