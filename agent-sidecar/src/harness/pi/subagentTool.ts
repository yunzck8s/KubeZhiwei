import { DEFAULT_SUBAGENT_MAX_CONCURRENT, FifoSemaphore } from './subagentQueue.ts';
export { DEFAULT_SUBAGENT_MAX_CONCURRENT, FifoSemaphore };
import { auditCallBaseKey } from './auditIdentity.ts';
import { createInvocationTracker } from './invocations.ts';
import { Agent, type AgentEvent, type AgentMessage, type AgentTool, type AgentToolResult, type StreamFn } from '@earendil-works/pi-agent-core';
import type { Api, Model, ThinkingBudgets } from '@earendil-works/pi-ai';
import { unsafe } from '@earendil-works/pi-schema';
import type { PluginStorageView, TelemetryAPI } from '../../extensions/api.ts';
import {
  DEFAULT_SUBAGENT_RESUME_TTL_MS,
  MAX_DAG_NODES,
  SubagentManagedStore,
  buildExpertSpecs,
  createFallbackAwareSubagentStreamFn,
  executeDagBatch,
  type BuildExpertSpecsOptions,
  type DagNodeOutcome,
  type DagTaskSpec,
} from '../../plugins/expert-registry/index.ts';
import { SUBAGENT_HARD_BANNED_TOOL_SET, type SubagentSsePayload } from '../../subagents.ts';
import { createThinkTagSplitter, stripThinkTags } from '../../thinking.ts';
import { createTurnGuard } from '../../turnGuards.ts';
import type { SseEmitter, SteerMode, SubagentTaskRecord, SubagentTaskStatus } from '../types.ts';
import { createCompactionTracker } from './compaction.ts';
import { withoutMemoryTools } from './memoryHistory.ts';
import {
  auditIdentityKey,
  computeAuditEventIdFromIdentity,
  normalizeAuditParentId,
  normalizeInvocationSeq,
} from './permissionGate.ts';
import {
  DEFAULT_SUBAGENT_TERMINAL_PERSIST_WAIT_MS,
  MAX_SUBAGENT_DAG_TOTAL_HANDOFF_BYTES,
  MAX_SUBAGENT_SINGLE_HANDOFF_BYTES,
  classifySubagentTerminalResult,
  createOrderedTaskPersister,
  formatDagBatchHandoff,
  truncateSubagentHandoff,
} from './subagentResult.ts';

export {
  DEFAULT_SUBAGENT_TERMINAL_PERSIST_WAIT_MS,
  MAX_SUBAGENT_DAG_TOTAL_HANDOFF_BYTES,
  MAX_SUBAGENT_SINGLE_HANDOFF_BYTES,
  classifySubagentTerminalResult,
  formatDagBatchHandoff,
  truncateSubagentHandoff,
};

export const DEFAULT_SUBAGENT_QUEUE_TIMEOUT_MS = 60_000;
export const DEFAULT_SUBAGENT_TASK_TIMEOUT_MS = 150_000;
const REF_ID_RE = /\bart_[a-zA-Z0-9_-]{4,60}\b/g;

export interface PiSubagentSpec {
  name: string;
  description: string;
  systemPrompt: string;
  maxTurns: number;
  tools: string[];
  source?: 'builtin' | 'admin';
  allowZeroTools?: boolean;
}

export interface ActiveSubagentHandle {
  steer: (message: AgentMessage, mode: SteerMode) => boolean;
  abort: () => void;
}

interface EnhancedSubTurnGuard {
  registerThreadBudget?: (threadKey: string, maxTurns: number) => void;
  advanceStep(threadKey?: string): number;
  getStep(threadKey?: string): number;
  recordBeforeToolCall?(toolName: string, toolInput: unknown, meta?: { agentId?: string }): { block?: boolean; reason?: string } | null;
  recordPostToolUse(
    toolName: string,
    toolInput: unknown,
    toolResponse: unknown,
    meta?: { agentId?: string; isError?: boolean },
  ): { additionalContext?: string; hardBlock?: boolean; blockReason?: string } | null;
  isHardStopped?: (threadKey?: string) => boolean;
  getHardStopReason?: (threadKey?: string) => string | null | undefined;
}

export function buildPiSubagentSpecs(opts: BuildExpertSpecsOptions): Record<string, PiSubagentSpec> | undefined {
  return buildExpertSpecs(opts).specs;
}

export function computeSubagentAuditEventId(
  sessionId: string | undefined,
  turnId: string | undefined,
  parentToolUseId: string,
  rawToolCallId: string,
  invocationSeq = 1,
): string {
  return computeAuditEventIdFromIdentity({
    sessionId: sessionId ?? '',
    turnId: turnId ?? '',
    role: 'subagent',
    parentToolUseId: normalizeAuditParentId(parentToolUseId),
    rawToolCallId,
    invocationSeq: normalizeInvocationSeq(invocationSeq),
  });
}

export interface SubagentExecutedToolAudit {
  toolCallId: string;
  rawToolCallId: string;
  parentToolUseId: string;
  invocationSeq: number;
  toolName: string;
  args: unknown;
  isError: boolean;
  durationMs?: number;
  skipped?: boolean;
  decision?: 'allow' | 'cancelled' | 'deny';
  cancelled?: boolean;
  auditEventId?: string;
}

export interface SubagentToolFactoryOptions {
  specs: Record<string, PiSubagentSpec>;
  subModel: Model<Api>;
  streamFn: StreamFn;
  mainModel?: Model<Api>;
  mainStreamFn?: StreamFn;
  thinkingLevel: 'off' | 'low' | 'medium' | 'high' | 'max';
  thinkingBudgets?: ThinkingBudgets;
  thinkingDisplay?: 'summarized' | 'omitted';
  modelLabel: string | null;
  allTools: readonly AgentTool<any>[];
  createSubagentRead?: (usingMainModel: () => boolean) => AgentTool<any>;
  getAdditionalTools?: () => readonly AgentTool<any>[];
  emit: SseEmitter;
  sessionId?: string;
  turnId?: string;
  userId?: string;
  branchId?: string;
  maxConcurrent?: number;
  queueTimeoutMs?: number;
  taskTimeoutMs?: number;
  terminalPersistWaitMs?: number;
  maxSingleHandoffBytes?: number;
  maxDagHandoffBytes?: number;
  maxDagNodes?: number;
  resumeTtlMs?: number;
  storage?: PluginStorageView;
  getStorage?: () => PluginStorageView | undefined;
  managedStore?: SubagentManagedStore;
  isBudgetExhausted?: () => boolean;
  tryAcquireSubagentCall?: () => { allowed: boolean; reason?: string };
  onAssistantUsage?: (usage: { input?: number; output?: number; cacheRead?: number; cacheWrite?: number }) => void;
  persistTask?: (record: SubagentTaskRecord) => Promise<boolean | void> | boolean | void;
  telemetry?: TelemetryAPI;
  createSubTurnGuard?: (maxTurns: number) => EnhancedSubTurnGuard;
  onDeniedTool?: (
    toolCallId: string,
    toolName: string,
    reason?: string,
    parentToolUseId?: string,
    invocationSeq?: number,
  ) => void;
  onExecutedTool?: (audit: SubagentExecutedToolAudit) => void;
  maxRetries?: number;
  registerActiveSubagent?: (abort: () => void) => () => void;
  registerActiveSubagentTask?: (taskId: string, handle: ActiveSubagentHandle) => () => void;
}

function extractResultText(result: unknown): string {
  if (!result || typeof result !== 'object') return String(result ?? '');
  const content = (result as { content?: unknown }).content;
  if (Array.isArray(content)) {
    return content.map((c: { type?: string; text?: string }) => (c?.type === 'text' ? (c.text ?? '') : '')).join('\n');
  }
  return typeof content === 'string' ? content : '';
}

function collectTranscriptToolNames(messages: readonly AgentMessage[]): Set<string> {
  const used = new Set<string>();
  for (const raw of messages) {
    const m = raw as { role?: string; toolName?: string; content?: unknown };
    if (m.role === 'toolResult' && typeof m.toolName === 'string' && m.toolName.trim()) {
      used.add(m.toolName.trim());
    } else if (m.role === 'assistant' && Array.isArray(m.content)) {
      for (const b of m.content as Array<{ type?: string; name?: string }>) {
        if (b?.type === 'toolCall' && typeof b.name === 'string' && b.name.trim()) {
          used.add(b.name.trim());
        }
      }
    }
  }
  return used;
}

interface SubagentExecuteParams {
  subagent_type?: string;
  description?: string;
  prompt?: string;
  resume_task_id?: string;
  artifact_key?: string;
  depends_on?: string[];
  tasks?: DagTaskSpec[];
}

/**
 * Create the in-process `Agent` tool supporting:
 * - Built-in 5 read-only specialists + admin declarative `.md` specialists (hard-banned tools physically removed)
 * - Single-task dispatch AND acyclic DAG batch orchestration (`tasks[]`, `depends_on`, `artifact_key`, `resume_task_id`)
 * - Bounded FIFO concurrency semaphore (default 3, 60s queue timeout; slots NEVER held while waiting on `depends_on`)
 * - Distinct per-task execution timeout (default 150s) with clean `subAgent.abort()` convergence BEFORE releasing slot
 * - Honest terminal-state classifier & boundary-only UTF-8 handoff truncation (10 KiB single / 24 KiB DAG + archive `ref_id`)
 * - Ordered per-task persistence with 3,000ms terminal wait (`subagent_persist_failed` warning on real timeout/error)
 */
export function createSubagentTool(opts: SubagentToolFactoryOptions): AgentTool<any> {
  const names = Object.keys(opts.specs);
  const toolsByName = new Map(opts.allTools.map((t) => [t.name, t]));
  const terminatedTasks = new Set<string>();
  const semaphore = new FifoSemaphore(opts.maxConcurrent ?? DEFAULT_SUBAGENT_MAX_CONCURRENT);
  const queueTimeoutMs = opts.queueTimeoutMs ?? DEFAULT_SUBAGENT_QUEUE_TIMEOUT_MS;
  const taskTimeoutMs = opts.taskTimeoutMs ?? DEFAULT_SUBAGENT_TASK_TIMEOUT_MS;
  const managedStore = opts.managedStore ?? new SubagentManagedStore();
  const persistOrdered = createOrderedTaskPersister({
    persistTask: opts.persistTask,
    emit: opts.emit,
    terminalWaitMs: opts.terminalPersistWaitMs,
  });
  let taskCounter = 0;
  const callSeqCounter = new Map<string, number>();

  const nextTaskId = (hint?: string): string =>
    `pi-sub-${hint ? `${hint.replace(/[^a-zA-Z0-9_-]/g, '').slice(0, 16)}-` : ''}${++taskCounter}-${Date.now()}`;

  const resolveStorage = (): PluginStorageView | undefined => opts.storage ?? opts.getStorage?.();

  const buildLiveToolMap = (): Map<string, AgentTool<any>> => {
    const live = new Map(toolsByName);
    for (const extra of opts.getAdditionalTools?.() ?? []) {
      if (!live.has(extra.name)) live.set(extra.name, extra);
    }
    return live;
  };

  const runSingleTask = async (args: {
    toolCallId: string;
    taskId: string;
    nodeId?: string;
    specName: string;
    description: string;
    prompt: string;
    parentTaskId?: string;
    dependsOn?: string[];
    artifactKey?: string;
    resumeTaskId?: string;
    upstreamContext?: string;
    signal?: AbortSignal;
    skipQueuedPersist?: boolean;
  }): Promise<{ toolResult: AgentToolResult<undefined>; outcome: DagNodeOutcome }> => {
    const { toolCallId, taskId, specName, description, artifactKey, resumeTaskId } = args;
    const spec = opts.specs[specName];
    const startedAt = Date.now();
    const zeroUsage = () => ({ total_tokens: 0, tool_uses: 0, duration_ms: Math.max(0, Date.now() - startedAt) });

    const persistState = async (status: SubagentTaskStatus, extra?: Partial<SubagentTaskRecord>) => {
      await persistOrdered({
        task_id: taskId,
        session_id: opts.sessionId ?? '',
        turn_id: opts.turnId ?? '',
        parent_task_id: args.parentTaskId,
        owner_user_id: opts.userId,
        subagent_type: specName,
        depends_on: args.dependsOn,
        status,
        artifact_key: artifactKey,
        ...extra,
      });
    };

    let activeModelLabel = opts.modelLabel;
    let toolUses = 0;
    let totalTokens = 0;
    let inputTokens = 0;
    let outputTokens = 0;
    let lastToolName: string | null = null;
    let finalText = '';
    let lastStopReason: string | undefined;
    let lastHadThinkingOnly = false;
    let turns = 0;
    const evidenceRefs = new Set<string>();

    const emitPayload = (
      event: 'subagent_start' | 'subagent_progress' | 'subagent_done',
      status: SubagentSsePayload['status'],
      summary: string | null,
    ) => {
      if (event === 'subagent_progress' && terminatedTasks.has(taskId)) return;
      if (event === 'subagent_done') {
        if (terminatedTasks.has(taskId)) return;
        terminatedTasks.add(taskId);
      }
      const payload: SubagentSsePayload = {
        task_id: taskId,
        tool_use_id: toolCallId,
        subagent_type: spec?.name ?? specName,
        description,
        last_tool_name: lastToolName,
        summary: summary !== null ? stripThinkTags(summary) : null,
        usage:
          event === 'subagent_start'
            ? null
            : { total_tokens: totalTokens, tool_uses: toolUses, duration_ms: Date.now() - startedAt },
        model_label: activeModelLabel,
        status,
      };
      opts.emit({ event, data: payload });
    };

    const makeFail = async (
      status: 'failed' | 'cancelled',
      sseStatus: 'failed' | 'stopped',
      errText: string,
      optsFail?: { partialText?: string; usage?: SubagentTaskRecord['usage'] },
    ) => {
      const usage = optsFail?.usage ?? zeroUsage();
      emitPayload('subagent_done', sseStatus, errText.slice(0, 300));
      await persistState(status, { error_msg: errText.slice(0, 500), usage, evidence_refs: [...evidenceRefs] });
      const returnedText = status === 'cancelled' ? (optsFail?.partialText || errText) : `ERROR: ${errText}`;
      return {
        toolResult: { content: [{ type: 'text' as const, text: returnedText }], details: undefined, isError: true },
        outcome: {
          id: args.nodeId ?? taskId,
          task_id: taskId,
          subagent_type: spec?.name ?? specName,
          status,
          summary: errText,
          artifact_key: artifactKey,
          evidence_refs: [...evidenceRefs],
          usage,
          error: errText,
        },
      };
    };

    if (!spec) return makeFail('failed', 'failed', `unknown or disallowed subagent_type: ${specName}`);
    if (opts.isBudgetExhausted?.()) return makeFail('failed', 'failed', '当前回合预算已耗尽，拒绝启动子代理');
    const callBudget = opts.tryAcquireSubagentCall?.();
    if (callBudget && !callBudget.allowed) {
      return makeFail('failed', 'failed', callBudget.reason ?? '子代理调用次数已达上限');
    }

    let initialMessages: AgentMessage[] | undefined;
    if (resumeTaskId?.trim()) {
      const loaded = managedStore.loadTranscriptForResume({
        taskId: resumeTaskId.trim(),
        ownerUserId: opts.userId,
        sessionId: opts.sessionId ?? '',
        branchId: opts.branchId,
      });
      if (!loaded.ok) return makeFail('failed', 'failed', loaded.error);
      if (loaded.record.subagentType !== spec.name || !opts.specs[loaded.record.subagentType]) {
        return makeFail('failed', 'failed', `子任务续接权限校验失败：原角色 ${loaded.record.subagentType} 与当前授权角色不匹配`);
      }
      const liveToolMap = buildLiveToolMap();
      for (const priorTool of collectTranscriptToolNames(loaded.record.messages)) {
        if (
          SUBAGENT_HARD_BANNED_TOOL_SET.has(priorTool) ||
          !spec.tools.includes(priorTool) ||
          (liveToolMap.size > 0 && !liveToolMap.has(priorTool))
        ) {
          return makeFail('failed', 'failed', `子任务续接权限校验失败：历史调用工具 ${priorTool} 当前未获授权`);
        }
      }
      initialMessages = withoutMemoryTools(loaded.record.messages);
      for (const r of loaded.record.evidenceRefs) evidenceRefs.add(r);
    }

    const localAbort = new AbortController();
    const onParentAbort = () => localAbort.abort(args.signal?.reason ?? 'parent_aborted');
    if (args.signal?.aborted) localAbort.abort(args.signal.reason ?? 'parent_aborted');
    else args.signal?.addEventListener('abort', onParentAbort, { once: true });

    const unregisterLegacy = opts.registerActiveSubagent?.(() => localAbort.abort('turn_aborted'));
    if (localAbort.signal.aborted) {
      args.signal?.removeEventListener('abort', onParentAbort);
      unregisterLegacy?.();
      return makeFail('cancelled', 'stopped', 'Operation aborted');
    }

    if (!args.skipQueuedPersist) await persistState('queued');

    let releaseSlot: (() => void) | null = null;
    try {
      releaseSlot = await semaphore.acquire({ signal: localAbort.signal, timeoutMs: queueTimeoutMs });
    } catch (err) {
      args.signal?.removeEventListener('abort', onParentAbort);
      unregisterLegacy?.();
      const msg = err instanceof Error ? err.message : String(err);
      const stopped = localAbort.signal.aborted;
      return makeFail(stopped ? 'cancelled' : 'failed', stopped ? 'stopped' : 'failed', stopped ? 'Operation aborted' : msg);
    }

    const runWithSpan = async (): Promise<{ toolResult: AgentToolResult<undefined>; outcome: DagNodeOutcome }> => {
      const liveToolsByName = buildLiveToolMap();
      let usingMainModel = false;
      const allowedTools: AgentTool<any>[] = [];
      for (const toolName of spec.tools) {
        if (SUBAGENT_HARD_BANNED_TOOL_SET.has(toolName)) continue;
        const tool = liveToolsByName.get(toolName);
        if (!tool) continue;
        // Rebind only the already-authorized Read. Protocol fallback is local to this task.
        allowedTools.push(toolName === 'Read' && opts.createSubagentRead
          ? opts.createSubagentRead(() => usingMainModel)
          : tool);
      }

      const subTurnGuard: EnhancedSubTurnGuard = opts.createSubTurnGuard
        ? opts.createSubTurnGuard(spec.maxTurns)
        : (createTurnGuard({ maxTurns: spec.maxTurns }) as EnhancedSubTurnGuard);
      subTurnGuard.registerThreadBudget?.(taskId, spec.maxTurns);
      const subCompaction = createCompactionTracker([]);
      const pendingSubHints: string[] = [];
      let latchedStopReason: string | null = null;
      let subFinishing = false;
      let taskTimedOut = false;

      const pendingSubDecisions = new Map<
        string,
        { rawToolCallId: string; invocationSeq: number; toolName: string; args: unknown }
      >();
      const subAuditedKeys = new Set<string>();
      const calls = createInvocationTracker((rawId) => {
        const key = auditCallBaseKey('subagent', normalizeAuditParentId(toolCallId), rawId);
        const next = (callSeqCounter.get(key) ?? 0) + 1;
        callSeqCounter.set(key, next);
        return next;
      });
      const makeSubKey = (rawId: string, invocationSeq: number): string =>
        auditIdentityKey({
          role: 'subagent',
          parentToolUseId: normalizeAuditParentId(toolCallId),
          rawToolCallId: rawId,
          invocationSeq,
        });

      const wrappedStreamFn = createFallbackAwareSubagentStreamFn({
        taskId,
        subModel: opts.subModel,
        subStreamFn: opts.streamFn,
        mainModel: opts.mainModel,
        mainStreamFn: opts.mainStreamFn,
        isBudgetExhausted: opts.isBudgetExhausted,
        onFallback: (info) => {
          usingMainModel = true;
          activeModelLabel = info.toModel;
          opts.emit({
            event: 'subagent_fallback',
            data: {
              task_id: taskId,
              subagent_type: spec.name,
              reason: info.reason,
              from_model: info.fromModel,
              from_protocol: info.fromProtocol,
              to_model: info.toModel,
              to_protocol: info.toProtocol,
            },
          });
        },
      });

      const subAgent = new Agent({
        initialState: {
          systemPrompt: spec.systemPrompt,
          model: opts.subModel,
          thinkingLevel: opts.thinkingLevel,
          tools: allowedTools,
          ...(initialMessages ? { messages: initialMessages } : {}),
        },
        streamFn: wrappedStreamFn,
        thinkingBudgets: opts.subModel.api === 'anthropic-messages' ? opts.thinkingBudgets : undefined,
        beforeToolCall: async ({ toolCall, args: callArgs }) => {
          const invocationSeq = calls.prepare(toolCall);
          const idKey = makeSubKey(toolCall.id, invocationSeq);
          if (latchedStopReason || subTurnGuard.isHardStopped?.(taskId)) {
            const reason = latchedStopReason ?? subTurnGuard.getHardStopReason?.(taskId) ?? '子代理循环守卫已触发硬阻断';
            subAuditedKeys.add(idKey);
            opts.onDeniedTool?.(toolCall.id, toolCall.name, reason, toolCallId, invocationSeq);
            return { block: true, reason, terminate: true };
          }
          if (opts.isBudgetExhausted?.()) {
            const reason = '当前回合预算已耗尽，停止子代理后续工具调用';
            latchedStopReason = reason;
            subAuditedKeys.add(idKey);
            opts.onDeniedTool?.(toolCall.id, toolCall.name, reason, toolCallId, invocationSeq);
            return { block: true, reason, terminate: true };
          }
          if (SUBAGENT_HARD_BANNED_TOOL_SET.has(toolCall.name)) {
            const reason = `子代理禁止调用高危或写操作工具: ${toolCall.name}`;
            subAuditedKeys.add(idKey);
            opts.onDeniedTool?.(toolCall.id, toolCall.name, reason, toolCallId, invocationSeq);
            return { block: true, reason };
          }
          if (!spec.tools.includes(toolCall.name)) {
            const reason = `子代理 ${spec.name} 未获授权调用工具: ${toolCall.name}`;
            subAuditedKeys.add(idKey);
            opts.onDeniedTool?.(toolCall.id, toolCall.name, reason, toolCallId, invocationSeq);
            return { block: true, reason };
          }
          pendingSubDecisions.set(idKey, { rawToolCallId: toolCall.id, invocationSeq, toolName: toolCall.name, args: callArgs });
          return undefined;
        },
        afterToolCall: async ({ toolCall, args: callArgs, result, isError }) => {
          calls.executed(toolCall, result);
          for (const m of extractResultText(result).matchAll(REF_ID_RE)) evidenceRefs.add(m[0]);
          const guardOut = subTurnGuard.recordPostToolUse(toolCall.name, callArgs, result, { agentId: taskId, isError });
          if (guardOut?.additionalContext) pendingSubHints.push(guardOut.additionalContext);
          if (guardOut?.hardBlock || subTurnGuard.isHardStopped?.(taskId)) {
            latchedStopReason = guardOut?.blockReason ?? subTurnGuard.getHardStopReason?.(taskId) ?? '子代理连续无进展重复调用，已自动收敛停止';
            return { terminate: true };
          }
          return undefined;
        },
        transformContext: async (messages, ctxSignal) => {
          const out = await subCompaction.transform(
            messages,
            { contextWindow: opts.subModel.contextWindow, activeTools: allowedTools },
            ctxSignal,
          );
          if (pendingSubHints.length > 0) {
            out.push({ role: 'user', content: pendingSubHints.splice(0, pendingSubHints.length).join('\n'), timestamp: Date.now() } as AgentMessage);
          }
          return out;
        },
        finishTurn: ({ message, toolResults }, agentSignal) => {
          turns++;
          subTurnGuard.advanceStep(taskId);
          const hasContinuationWork = toolResults.length > 0 || message.stopReason === 'toolUse';
          const budgetExhausted = Boolean(opts.isBudgetExhausted?.());
          if (
            localAbort.signal.aborted ||
            agentSignal?.aborted ||
            latchedStopReason !== null ||
            subTurnGuard.isHardStopped?.(taskId) ||
            budgetExhausted ||
            turns >= spec.maxTurns
          ) {
            if (!latchedStopReason && budgetExhausted && hasContinuationWork) {
              latchedStopReason = '当前回合预算已耗尽，子代理提前停止';
            }
            return { action: 'end' };
          }
          return undefined;
        },
      });

      const unregisterTask = opts.registerActiveSubagentTask?.(taskId, {
        steer: (msg, mode) => {
          if (subFinishing || localAbort.signal.aborted || !subAgent.state.isStreaming) return false;
          if (mode === 'follow_up') subAgent.followUp(msg);
          else subAgent.steer(msg);
          return true;
        },
        abort: () => localAbort.abort('turn_aborted'),
      });

      const onLocalAbort = () => subAgent.abort();
      localAbort.signal.addEventListener('abort', onLocalAbort, { once: true });

      const unsub = subAgent.subscribe((ev: AgentEvent) => {
        if (ev.type === 'agent_end') {
          subFinishing = true;
          unregisterTask?.();
        } else if (ev.type === 'tool_execution_start') {
          calls.start(ev.toolCallId);
          toolUses++;
          lastToolName = ev.toolName;
          emitPayload('subagent_progress', 'running', null);
        } else if (ev.type === 'tool_execution_end') {
          const call = calls.end(ev.toolCallId, ev.result);
          if (!call) return;
          const idKey = makeSubKey(ev.toolCallId, call.seq);
          const pending = pendingSubDecisions.get(idKey);
          pendingSubDecisions.delete(idKey);
          const wasExecuted = call.executed;
          const preCancelled = !wasExecuted && Boolean(ev.isError) && localAbort.signal.aborted;
          const skipped = !wasExecuted && Boolean(ev.isError) && !localAbort.signal.aborted;
          const auditEventId = computeSubagentAuditEventId(opts.sessionId, opts.turnId, toolCallId, ev.toolCallId, call.seq);
          if (!subAuditedKeys.has(idKey)) {
            subAuditedKeys.add(idKey);
            if (opts.onExecutedTool) {
              opts.onExecutedTool({
                toolCallId: ev.toolCallId,
                rawToolCallId: ev.toolCallId,
                parentToolUseId: toolCallId,
                invocationSeq: call.seq,
                toolName: ev.toolName,
                args: pending?.args,
                isError: Boolean(ev.isError),
                durationMs: preCancelled ? undefined : (typeof ev.durationMs === 'number' ? ev.durationMs : undefined),
                skipped,
                ...(preCancelled ? { decision: 'cancelled' as const, cancelled: true } : {}),
                auditEventId,
              });
            } else if (skipped) {
              opts.onDeniedTool?.(ev.toolCallId, ev.toolName, undefined, toolCallId, call.seq);
            }
          }
        } else if (ev.type === 'message_end') {
          const msg = ev.message as {
            role?: string;
            stopReason?: string;
            usage?: { input?: number; output?: number; cacheRead?: number; cacheWrite?: number };
            content?: Array<{ type?: string; text?: string; thinking?: string }>;
          };
          if (msg.role === 'assistant') {
            if (msg.usage) {
              const inTok = (msg.usage.input ?? 0) + (msg.usage.cacheRead ?? 0) + (msg.usage.cacheWrite ?? 0);
              const outTok = msg.usage.output ?? 0;
              inputTokens += inTok;
              outputTokens += outTok;
              totalTokens += inTok + outTok;
              opts.onAssistantUsage?.(msg.usage);
            }
            const msgSplitter = createThinkTagSplitter();
            const visibleParts: string[] = [];
            let sawThinking = false;
            for (const b of msg.content ?? []) {
              if (b?.type === 'thinking') {
                if (typeof b.thinking === 'string' && b.thinking.trim()) sawThinking = true;
                continue;
              }
              if (b?.type !== 'text' || typeof b.text !== 'string' || !b.text) continue;
              for (const c of msgSplitter.push(b.text)) {
                if (c.kind === 'thinking' && c.text.trim()) sawThinking = true;
                else if (c.kind === 'text' && c.text) visibleParts.push(c.text);
              }
            }
            for (const tail of msgSplitter.flush()) {
              if (tail.kind === 'thinking' && tail.text.trim()) sawThinking = true;
              else if (tail.kind === 'text' && tail.text) visibleParts.push(tail.text);
            }
            // Reset finalText on EVERY assistant message_end so Turn 1 progress text never masks an empty final turn.
            finalText = visibleParts.join('').trim();
            lastStopReason = msg.stopReason;
            lastHadThinkingOnly = !finalText && sawThinking;
          }
        }
      });

      emitPayload('subagent_start', 'running', null);
      await persistState('running');
      const effectivePrompt = args.upstreamContext?.trim()
        ? `${args.upstreamContext.trim()}\n\n---\n${args.prompt}`
        : args.prompt;

      // Distinct task execution timer starts strictly AFTER semaphore acquisition.
      let taskTimer: ReturnType<typeof setTimeout> | undefined;
      if (Number.isFinite(taskTimeoutMs) && taskTimeoutMs > 0) {
        taskTimer = setTimeout(() => {
          taskTimedOut = true;
          localAbort.abort(`subagent_task_timeout:${taskTimeoutMs}ms`);
        }, taskTimeoutMs);
        taskTimer.unref?.();
      }

      let promptThrew: unknown = null;
      try {
        if (!localAbort.signal.aborted) {
          // Await settled completion directly (no Promise.race) so subAgent.abort() converges
          // completely BEFORE releasing the semaphore slot — zero leaked background runs.
          await subAgent.prompt(effectivePrompt);
        }
      } catch (err) {
        promptThrew = err;
      } finally {
        if (taskTimer) clearTimeout(taskTimer);
        subFinishing = true;
        unregisterTask?.();
        unsub();
        localAbort.signal.removeEventListener('abort', onLocalAbort);
        for (const [idKey, pending] of [...pendingSubDecisions.entries()]) {
          pendingSubDecisions.delete(idKey);
          if (subAuditedKeys.has(idKey)) continue;
          subAuditedKeys.add(idKey);
          const preCancelled = localAbort.signal.aborted;
          const auditEventId = computeSubagentAuditEventId(opts.sessionId, opts.turnId, toolCallId, pending.rawToolCallId, pending.invocationSeq);
          opts.onExecutedTool?.({
            toolCallId: pending.rawToolCallId,
            rawToolCallId: pending.rawToolCallId,
            parentToolUseId: toolCallId,
            invocationSeq: pending.invocationSeq,
            toolName: pending.toolName,
            args: pending.args,
            isError: true,
            ...(preCancelled ? { decision: 'cancelled' as const, cancelled: true } : {}),
            auditEventId,
          });
        }
      }

      const usage = {
        total_tokens: totalTokens,
        tool_uses: toolUses,
        duration_ms: Math.max(0, Date.now() - startedAt),
        input_tokens: inputTokens,
        output_tokens: outputTokens,
      };
      const thrownMsg = promptThrew ? (promptThrew instanceof Error ? promptThrew.message : String(promptThrew)) : undefined;
      const classified = classifySubagentTerminalResult({
        aborted: localAbort.signal.aborted && !taskTimedOut,
        timedOut: taskTimedOut,
        taskTimeoutMs,
        errorMessage: subAgent.state.errorMessage || thrownMsg,
        latchedStopReason,
        finalText,
        lastStopReason,
        hadThinkingOnly: lastHadThinkingOnly,
        turns,
        maxTurns: spec.maxTurns,
      });

      if (!classified.ok) {
        return makeFail(classified.status, classified.sseStatus, classified.reason, {
          partialText: classified.partialText,
          usage,
        });
      }

      for (const m of classified.text.matchAll(REF_ID_RE)) evidenceRefs.add(m[0]);
      const handoff = await truncateSubagentHandoff({
        text: classified.text,
        maxBytes: opts.maxSingleHandoffBytes,
        storage: resolveStorage(),
        taskId,
        branchId: opts.branchId,
      });
      if (handoff.refId) evidenceRefs.add(handoff.refId);

      const savedTranscript = await managedStore.saveTranscript({
        taskId,
        ownerUserId: opts.userId,
        sessionId: opts.sessionId ?? '',
        branchId: opts.branchId,
        subagentType: spec.name,
        messages: withoutMemoryTools(subAgent.state.messages),
        evidenceRefs: [...evidenceRefs],
        ttlMs: opts.resumeTtlMs ?? DEFAULT_SUBAGENT_RESUME_TTL_MS,
        storage: resolveStorage(),
      });
      for (const r of savedTranscript.evidenceRefs) evidenceRefs.add(r);

      if (artifactKey?.trim()) {
        const wb = await managedStore.writeWhiteboard({
          ownerUserId: opts.userId,
          sessionId: opts.sessionId ?? '',
          branchId: opts.branchId,
          artifactKey: artifactKey.trim(),
          taskId,
          subagentType: spec.name,
          summary: handoff.text,
          evidenceRefs: [...evidenceRefs],
          storage: resolveStorage(),
        });
        for (const r of wb.evidenceRefs) evidenceRefs.add(r);
      }

      // Emit validated final text once on completed (never stream unvalidated tokens live).
      opts.emit({ event: 'message_delta', data: { text: handoff.text, parent_id: toolCallId } });
      emitPayload('subagent_done', 'completed', handoff.text.slice(0, 400));
      await persistState('completed', { usage, evidence_refs: [...evidenceRefs] });
      return {
        toolResult: { content: [{ type: 'text', text: handoff.text }], details: undefined },
        outcome: {
          id: args.nodeId ?? taskId,
          task_id: taskId,
          subagent_type: spec.name,
          status: 'completed',
          summary: handoff.text,
          artifact_key: artifactKey,
          evidence_refs: [...evidenceRefs],
          usage,
        },
      };
    };

    try {
      if (opts.telemetry) {
        return await opts.telemetry.startSpan(
          'kubea.subagent',
          { stage: 'subagent', 'subagent.type': spec.name, model: opts.subModel.name },
          () => runWithSpan(),
        );
      }
      return await runWithSpan();
    } finally {
      releaseSlot?.();
      args.signal?.removeEventListener('abort', onParentAbort);
      unregisterLegacy?.();
    }
  };

  return {
    name: 'Agent',
    label: 'Agent',
    description: `Launch read-only investigation specialists in parallel or as a dependency DAG (${names.join(', ')}).`,
    parameters: unsafe({
      type: 'object',
      properties: {
        subagent_type: { type: 'string', enum: names, description: 'Specialist role name (single-task mode)' },
        description: { type: 'string', description: 'Short task summary for UI display' },
        prompt: { type: 'string', description: 'Focused investigation prompt' },
        resume_task_id: { type: 'string', description: 'Optional prior task_id to resume within the same user/session/branch' },
        artifact_key: { type: 'string', description: 'Optional whiteboard key storing structured evidence summary' },
        depends_on: {
          type: 'array',
          items: { type: 'string' },
          description: 'Single-task mode only: whiteboard artifact_key names produced by earlier tasks to inject as upstream context (for DAG node dependencies, use tasks[].depends_on)',
        },
        tasks: {
          type: 'array',
          maxItems: MAX_DAG_NODES,
          description: 'DAG batch mode: specialist nodes executed in dependency order',
          items: {
            type: 'object',
            properties: {
              id: { type: 'string', description: 'Unique DAG node ID within this batch' },
              subagent_type: { type: 'string', enum: names },
              description: { type: 'string' },
              prompt: { type: 'string' },
              depends_on: {
                type: 'array',
                items: { type: 'string' },
                description: 'DAG batch mode: upstream node IDs within this tasks[] array that must complete first',
              },
              artifact_key: { type: 'string' },
              resume_task_id: { type: 'string' },
            },
            required: ['id', 'subagent_type', 'prompt'],
          },
        },
      },
    }),
    execute: async (
      toolCallId: string,
      params: SubagentExecuteParams,
      signal?: AbortSignal,
    ): Promise<AgentToolResult<undefined>> => {
      if (Array.isArray(params?.tasks)) {
        const dag = await executeDagBatch({
          tasks: params.tasks,
          specs: opts.specs,
          sessionId: opts.sessionId ?? '',
          turnId: opts.turnId ?? '',
          ownerUserId: opts.userId,
          branchId: opts.branchId,
          parentTaskId: toolCallId,
          maxNodes: opts.maxDagNodes ?? MAX_DAG_NODES,
          store: managedStore,
          signal,
          allocateTaskId: (nodeId) => nextTaskId(nodeId),
          persistTask: persistOrdered,
          onNodeCancelled: (node, tid, reason) => {
            if (terminatedTasks.has(tid)) return;
            terminatedTasks.add(tid);
            opts.emit({
              event: 'subagent_done',
              data: {
                task_id: tid,
                tool_use_id: toolCallId,
                subagent_type: node.subagent_type,
                description: node.description?.trim() || node.prompt.slice(0, 80),
                last_tool_name: null,
                summary: reason,
                usage: { total_tokens: 0, tool_uses: 0, duration_ms: 0 },
                model_label: opts.modelLabel,
                status: 'stopped',
              } satisfies SubagentSsePayload,
            });
          },
          runNode: async ({ node, taskId, upstreamContext, signal: nodeSig }) => {
            const res = await runSingleTask({
              toolCallId,
              taskId,
              nodeId: node.id,
              specName: node.subagent_type,
              description: node.description?.trim() || node.prompt.slice(0, 80),
              prompt: node.prompt,
              parentTaskId: toolCallId,
              dependsOn: node.depends_on,
              artifactKey: node.artifact_key,
              resumeTaskId: node.resume_task_id,
              upstreamContext,
              signal: nodeSig,
              skipQueuedPersist: true,
            });
            return res.outcome;
          },
        });
        if (dag.error) {
          return { content: [{ type: 'text', text: `ERROR: ${dag.error}` }], details: undefined, isError: true };
        }
        const batchHandoff = await formatDagBatchHandoff({
          outcomes: dag.outcomes,
          maxTotalBytes: opts.maxDagHandoffBytes,
          storage: resolveStorage(),
          parentTaskId: toolCallId,
          branchId: opts.branchId,
        });
        return {
          content: [{ type: 'text', text: batchHandoff.text }],
          details: undefined,
          ...(dag.ok ? {} : { isError: true }),
        };
      }

      const specName = typeof params?.subagent_type === 'string' ? params.subagent_type.trim() : '';
      const prompt = typeof params?.prompt === 'string' ? params.prompt : '';
      if (!specName || !prompt.trim()) {
        return { content: [{ type: 'text', text: 'ERROR: subagent_type and prompt are required (or provide tasks[] for DAG mode)' }], details: undefined, isError: true };
      }

      const upstreamParts: string[] = [];
      for (const depKey of Array.isArray(params.depends_on) ? params.depends_on : []) {
        const wb = managedStore.readWhiteboard({
          ownerUserId: opts.userId,
          sessionId: opts.sessionId ?? '',
          branchId: opts.branchId,
          artifactKey: depKey,
        });
        if (wb) {
          upstreamParts.push(`[白板 ${wb.artifactKey} (${wb.subagentType})]\n${wb.summary}`);
        }
      }

      const res = await runSingleTask({
        toolCallId,
        taskId: nextTaskId(),
        specName,
        description: params.description?.trim() || prompt.slice(0, 80),
        prompt,
        dependsOn: params.depends_on,
        artifactKey: params.artifact_key,
        resumeTaskId: params.resume_task_id,
        upstreamContext: upstreamParts.join('\n\n'),
        signal,
      });
      return res.toolResult;
    },
  };
}
