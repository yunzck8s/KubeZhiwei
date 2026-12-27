import type { AfterToolCallContext, AfterToolCallResult, AgentMessage, AgentTool, BeforeToolCallContext, BeforeToolCallResult, PrepareNextTurnContext, StreamFn } from '@earendil-works/pi-agent-core';
import type { Api, Model } from '@earendil-works/pi-ai';
import { buildScopedSystemPrompt, isScopedRestricted, isUnattendedSystemScope } from '../../chatScope.ts';
import { config, effectiveSettings } from '../../config.ts';
import type { PluginStorageView, SessionKind, TurnRuntimeInspectSnapshot, TurnScopeInfo } from '../../extensions/api.ts';
import { TurnBudgetController } from '../../extensions/budget.ts';
import { visibleArchiveTurns } from './sessionTree.ts';
import { createTurnExtensionRuntime, type TurnExtensionRuntime } from '../../extensions/lifecycle.ts';
import { PluginRegistry } from '../../extensions/registry.ts';
import { createPluginStorage } from '../../extensions/storage.ts';
import { isMemoryTool } from '../../remediationPermissions.ts';
import { createCommandsPluginFactory, createP3CommandHandlers, type ExtendedSlashCommandContext } from '../../plugins/commands/index.ts';
import { createTurnCheckpointSetup, createWorkspaceCheckpointsPluginFactory, type WorkspaceCheckpointManager } from '../../plugins/workspace-checkpoints/index.ts';
import { createContextManagerPluginFactory } from '../../plugins/context-manager/index.ts';
import { EvidenceSubmissionGateController, createEvidenceVerifierPluginFactory, extractLatestAssistantDraft, extractStructuredEvidenceFromMessages, runEvidenceVerifierPass } from '../../plugins/evidence-verifier/index.ts';
import { createExpertRegistryPluginFactory, type ExpertSpec } from '../../plugins/expert-registry/index.ts';
import { createGrayZoneClassifierCallback, createGrayZoneClassifierPluginFactory, type GrayZoneCallMeta } from '../../plugins/grayzone-classifier/index.ts';
import { createOutputCompressorPluginFactory } from '../../plugins/output-compressor/index.ts';
import { createTelemetryOtelPluginFactory, createTurnTelemetryRuntime, resolveTelemetryRuntimeOptions, type TurnTelemetryRuntime } from '../../plugins/telemetry-otel/index.ts';
import { createToolSearchPluginFactory } from '../../plugins/tool-search/index.ts';
import { createTurnGuard } from '../../turnGuards.ts';
import type { ChatRequest, GrayZoneClassification, SessionCommandRequest, SessionCommandResult, SseEmitter } from '../types.ts';
import { createCompactionTracker, createSummarizer, estimateCalibratedContextTokens, type CompactBoundaryMeta } from './compaction.ts';
import { bindTurnP4Runtime, registerP4DefaultPlugins } from './p4PluginWiring.ts';
import { filterUnattendedRegisteredTools, type createPermissionGate } from './permissionGate.ts';
import type { PiSessionEntry } from './sessionStore.ts';

export const ORIGINAL_TOOL_RESULT_SYMBOL = Symbol.for('kubea.pi.originalToolResult');

function parsePositiveEnvInt(raw?: string): number | null {
  if (!raw) return null;
  const n = Number(raw.trim());
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : null;
}

/**
 * Optional settled-usage-only turn circuit breaker limits from environment variables.
 * Disabled (all `null`) when env vars are unset; NEVER guesses bytes, holds tokens, or mutates `max_tokens`.
 */
export function resolveTurnBudgetEnvLimits(env: NodeJS.ProcessEnv = process.env): {
  maxTokens: number | null;
  maxWallMs: number | null;
  maxSubagentCalls: number | null;
} {
  return {
    maxTokens: parsePositiveEnvInt(env.KUBEA_TURN_MAX_TOKENS),
    maxWallMs: parsePositiveEnvInt(env.KUBEA_TURN_MAX_WALL_MS),
    maxSubagentCalls: parsePositiveEnvInt(env.KUBEA_TURN_MAX_SUBAGENT_CALLS),
  };
}

export interface EnhancedTurnGuard {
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

export interface PiRuntimeAdapterOptions {
  req: ChatRequest;
  sessionId: string;
  sdkSessionId: string;
  turnId: string;
  userId?: string;
  workspaceCwd: string;
  baseTools: readonly AgentTool<any>[];
  subagentSpecs?: Readonly<Record<string, ExpertSpec>>;
  systemPromptExtra?: string;
  prevEntries: readonly PiSessionEntry[];
  mainModel: Model<Api>;
  subModel: Model<Api>;
  mainStreamFn: StreamFn;
  subStreamFn: StreamFn;
  effectiveMaxTurns: number;
  storageMode: 'remote' | 'standalone';
  artifactDir?: string;
  emit: SseEmitter;
  signal: AbortSignal;
  registry?: PluginRegistry;
  storageOverride?: PluginStorageView;
  telemetryOverride?: TurnTelemetryRuntime;
  telemetryFetchFn?: typeof fetch;
  bffFetchFn?: typeof fetch;
  checkpointManager?: WorkspaceCheckpointManager;
  hasActiveModifyingTurn?: () => boolean;
  turnGuardFactory?: (maxTurns: number) => EnhancedTurnGuard;
  onCompactBoundary?: (meta: CompactBoundaryMeta) => void;
  now?: () => number;
}

export interface PiRuntimeAdapter {
  readonly runtime: TurnExtensionRuntime;
  readonly telemetry: TurnTelemetryRuntime;
  readonly budget: TurnBudgetController;
  readonly compaction: ReturnType<typeof createCompactionTracker>;
  readonly initialTools: AgentTool<any>[];
  readonly systemPrompt: string;
  readonly toolSearchEnabled: boolean;
  readonly classifyGrayZone?: (command: string, signal?: AbortSignal, meta?: GrayZoneCallMeta) => Promise<GrayZoneClassification>;
  isApprovedReadonlyExternalTool(toolName: string): boolean;
  verifyEvidenceSubmission(toolName: string, input: Record<string, unknown>, signal?: AbortSignal): Promise<{ allow: boolean; reason?: string }>;
  isHardStopped(): { stopped: boolean; reason?: string } | null;
  getTurnCount(): number;
  didHitMaxTurns(): boolean;
  recordAssistantUsage(usage?: { input?: number; output?: number; cacheRead?: number; cacheWrite?: number }): void;
  recordSubagentUsage(usage?: { input?: number; output?: number; cacheRead?: number; cacheWrite?: number }): void;
  bindMessagesGetter(fn: () => readonly AgentMessage[]): void;
  createLoopHooks(opts: {
    gate: ReturnType<typeof createPermissionGate>;
    prepareInvocation: (toolCall: BeforeToolCallContext['toolCall']) => number;
    markExecuted: (toolCall: AfterToolCallContext['toolCall'], result: object) => void;
    hasQueuedMessages: () => boolean;
    onStepFinish?: (info: { newMessages: readonly AgentMessage[]; stopReason?: string; willEnd: boolean; hitMaxTurns: boolean; hardStopped: boolean; aborted: boolean }) => Promise<boolean>;
  }): {
    beforeToolCall: (ctx: BeforeToolCallContext, signal?: AbortSignal) => Promise<BeforeToolCallResult | undefined>;
    afterToolCall: (ctx: AfterToolCallContext, signal?: AbortSignal) => Promise<AfterToolCallResult | undefined>;
    prepareNextTurnWithContext: (ctx: PrepareNextTurnContext, signal?: AbortSignal) => Promise<{ context: PrepareNextTurnContext['context'] } | undefined>;
    transformContext: (messages: AgentMessage[], signal?: AbortSignal) => Promise<AgentMessage[]>;
    finishTurn: (turn: { message: { stopReason?: string }; toolResults: readonly unknown[]; newMessages: AgentMessage[] }) => Promise<{ action: 'end' } | undefined>;
  };
  getInspectSnapshot(): TurnRuntimeInspectSnapshot;
  executeCommand(cmdReq: SessionCommandRequest, signal?: AbortSignal): Promise<SessionCommandResult>;
  dispose(): Promise<void>;
}

export function resolveSessionKind(req: Pick<ChatRequest, 'execution_scope'>): SessionKind {
  const sysKind = req.execution_scope?.system_kind?.trim();
  if (sysKind === 'investigate') return 'investigate';
  if (sysKind === 'schedule') return 'schedule';
  return 'chat';
}

export function createDefaultPluginRegistry(opts?: { telemetryFetchFn?: typeof fetch; bffFetchFn?: typeof fetch }): PluginRegistry {
  const registry = new PluginRegistry();
  registry.register(createTelemetryOtelPluginFactory(undefined, opts?.telemetryFetchFn));
  registry.register(createOutputCompressorPluginFactory());
  registry.register(createContextManagerPluginFactory());
  registry.register(createToolSearchPluginFactory());
  registry.register(createCommandsPluginFactory());
  registry.register(createExpertRegistryPluginFactory());
  registry.register(createEvidenceVerifierPluginFactory());
  registry.register(createGrayZoneClassifierPluginFactory());
  registry.register(createWorkspaceCheckpointsPluginFactory());
  return registerP4DefaultPlugins(registry, { bffFetchFn: opts?.bffFetchFn });
}

function extractResultText(result: unknown): string {
  if (!result || typeof result !== 'object') return String(result ?? '');
  const content = (result as { content?: unknown }).content;
  if (Array.isArray(content)) {
    return content.map((c: { type?: string; text?: string }) => (c?.type === 'text' ? (c.text ?? '') : '')).join('\n');
  }
  return typeof content === 'string' ? content : JSON.stringify(result);
}

function ensurePairedToolResults(messages: AgentMessage[]): AgentMessage[] {
  const knownCallIds = new Set<string>();
  const out: AgentMessage[] = [];
  for (const m of messages) {
    const rec = m as { role?: string; content?: unknown; toolCallId?: string };
    if (rec.role === 'assistant' && Array.isArray(rec.content)) {
      for (const b of rec.content as Array<{ type?: string; id?: string }>) {
        if (b?.type === 'toolCall' && typeof b.id === 'string') knownCallIds.add(b.id);
      }
      out.push(m);
    } else if (rec.role !== 'toolResult' || !rec.toolCallId || knownCallIds.has(rec.toolCallId)) {
      out.push(m);
    }
  }
  return out;
}

/**
 * Sole bridge mapping Pi 1.10.0 SDK lifecycle hooks onto KubeZhiwei's Extension Runtime,
 * PermissionGate (locked outermost), TurnGuard latching, ToolSearch (`prepareNextTurnWithContext`),
 * L0-L2 Context Pipeline, OTel Telemetry, P1/P2 Slash Commands, Expert Registry, Evidence Verifier,
 * and Optional Gray-Zone Classifier.
 */
export async function createPiRuntimeAdapter(opts: PiRuntimeAdapterOptions): Promise<PiRuntimeAdapter> {
  const now = opts.now ?? Date.now;
  const eff = effectiveSettings();
  const sessionKind = resolveSessionKind(opts.req);
  const toolSearchEnabled =
    opts.req.plugin_snapshot?.['tool-search']?.enabled !== undefined
      ? Boolean(opts.req.plugin_snapshot['tool-search'].enabled)
      : eff.enableToolSearch;

  const telemetry =
    opts.telemetryOverride ??
    createTurnTelemetryRuntime(resolveTelemetryRuntimeOptions(opts.req.traceparent, opts.req.plugin_snapshot, opts.telemetryFetchFn));

  const envLimits = resolveTurnBudgetEnvLimits();
  const budget = new TurnBudgetController({
    maxSteps: opts.effectiveMaxTurns,
    maxTokens: envLimits.maxTokens,
    maxWallMs: envLimits.maxWallMs,
    maxSubagentCalls: envLimits.maxSubagentCalls,
    now,
  });
  const registeredBaseTools = filterUnattendedRegisteredTools(opts.baseTools, opts.req.execution_scope);
  const authorizedNameSet = new Set(registeredBaseTools.map((t) => t.name));

  const storage =
    opts.storageOverride ??
    createPluginStorage({
      mode: opts.storageMode, bffUrl: config.kubeaBffUrl, sidecarToken: config.token, mcpScopeToken: opts.req.mcp_scope_token,
      workspaceBase: config.workspaceBase, workspaceCwd: opts.workspaceCwd, artifactDir: opts.artifactDir,
      sessionId: opts.sessionId, userId: opts.userId, turnId: opts.turnId,
      isToolAuthorized: (name) => authorizedNameSet.has(name), now,
      visibleTurns: opts.req.branched ? visibleArchiveTurns(opts.turnId, opts.prevEntries) : undefined,
    });

  const scopeInfo: TurnScopeInfo = {
    sessionId: opts.sessionId, sdkSessionId: opts.sdkSessionId, turnId: opts.turnId, userId: opts.userId,
    sessionKind, unattended: isUnattendedSystemScope(opts.req.execution_scope), restricted: isScopedRestricted(opts.req.execution_scope),
    modelName: opts.mainModel.name, apiProtocol: opts.mainModel.api, contextWindow: opts.mainModel.contextWindow, traceparent: telemetry.rootTraceparent,
  };

  const p4 = bindTurnP4Runtime({ signal: opts.signal, scope: opts.req.execution_scope, mcpScopeToken: opts.req.mcp_scope_token, cluster: opts.req.context?.cluster, bffFetchFn: opts.bffFetchFn });
  const registry = opts.registry ?? createDefaultPluginRegistry({ telemetryFetchFn: opts.telemetryFetchFn, bffFetchFn: opts.bffFetchFn });
  const runtime = createTurnExtensionRuntime({
    registry, scope: scopeInfo, baseTools: registeredBaseTools, storage, budget, signal: opts.signal,
    pluginSnapshot: opts.req.plugin_snapshot, enabledOverrides: { 'tool-search': toolSearchEnabled }, emitSse: opts.emit, telemetry: telemetry.api,
  });
  await runtime.setup();
  p4.afterSetup(runtime);

  // Deferred tools are usable by specialists even before the main model discovers them.
  const registered = new Set(runtime.tools.getAuthorizedTools().map((tool) => tool.name));
  const liveSubagentSpecs: Record<string, ExpertSpec> = {};
  if (registered.has('Agent')) {
    for (const spec of Object.values(opts.subagentSpecs ?? {})) {
      const liveTools = spec.tools.filter((name) => registered.has(name));
      if (liveTools.length > 0 || spec.allowZeroTools) {
        liveSubagentSpecs[spec.name] = { ...spec, tools: liveTools };
      }
    }
  }
  const experts = Object.values(liveSubagentSpecs);
  const basePrompt = buildScopedSystemPrompt(opts.req.execution_scope, opts.systemPromptExtra, undefined, experts);
  const effectiveSystemPrompt = [basePrompt, ...runtime.tools.getSystemPromptSections()].filter(Boolean).join('\n\n');

  const compaction = createCompactionTracker(opts.prevEntries);
  const useDistinctSub = Boolean(opts.req.subagent_config?.enabled !== false && (opts.subModel.id !== opts.mainModel.id || opts.subModel.name !== opts.mainModel.name));
  const subSummarize = useDistinctSub ? createSummarizer(opts.subStreamFn, opts.subModel) : undefined;
  const mainSummarize = createSummarizer(opts.mainStreamFn, opts.mainModel);
  const turnGuard: EnhancedTurnGuard = opts.turnGuardFactory
    ? opts.turnGuardFactory(opts.effectiveMaxTurns)
    : (createTurnGuard({ maxTurns: opts.effectiveMaxTurns }) as EnhancedTurnGuard);

  const pendingGuardHints: string[] = [];
  let latchedHardStopReason: string | null = null;
  let turnCount = 0, hitMaxTurns = false, lastRealInputTokens = 0, lastCacheReadTokens = 0, totalPrunedCount = 0;
  let getMessages: () => readonly AgentMessage[] = () => [];

  const evCfg = opts.req.plugin_snapshot?.['evidence-verifier']?.config;
  const evActive = runtime.activePluginIds.includes('evidence-verifier');
  const evidenceGate = new EvidenceSubmissionGateController({
    enabled: evActive || opts.req.plugin_snapshot?.['evidence-verifier']?.enabled === true,
    policyUnavailable: !evActive || evCfg?.policy_unavailable === true,
    mandatory: Boolean(evCfg?.mandatory_gate === true || evCfg?.mandatory === true),
    requireRefs: Boolean(evCfg?.require_refs === true),
    maxRevisions: typeof evCfg?.max_revisions === 'number' ? evCfg.max_revisions : 1,
    timeoutMs: typeof evCfg?.timeout_ms === 'number' ? evCfg.timeout_ms : undefined,
    sessionId: opts.sessionId, turnId: opts.turnId, ownerUserId: opts.userId,
    subModel: opts.subModel, subStreamFn: opts.subStreamFn, mainModel: opts.mainModel, mainStreamFn: opts.mainStreamFn,
    getMessages: () => getMessages(), bffUrl: config.kubeaBffUrl, sidecarToken: config.token, mcpScopeToken: opts.req.mcp_scope_token, fetchFn: opts.bffFetchFn, now,
    onReviewCompleted: (rev) => runtime.events.emitPluginEvent('evidence-verifier', 'evidence_review_completed', {
      target_kind: rev.target_kind, verdict: rev.verdict, content_sha256: rev.content_sha256,
      findings_count: rev.findings.length, model_used: rev.model_used ?? 'deterministic',
    }),
  });

  const gzActive = runtime.activePluginIds.includes('grayzone-classifier');
  const gzCfg = opts.req.plugin_snapshot?.['grayzone-classifier']?.config;
  const classifyGrayZone = createGrayZoneClassifierCallback({
    enabled: gzActive && !scopeInfo.unattended,
    subModel: opts.subModel, subStreamFn: opts.subStreamFn,
    timeoutMs: typeof gzCfg?.timeout_ms === 'number' ? gzCfg.timeout_ms : undefined,
    isBudgetExhausted: () => budget.isExhausted().exhausted, now,
    onClassified: (res) => runtime.events.emitPluginEvent('grayzone-classifier', 'grayzone_classified', {
      decision: res.decision, timed_out: Boolean(res.timed_out), failed_closed: Boolean(res.failed_closed),
    }),
  });

  const { manager: cpManager, hooks: cpHooks } = createTurnCheckpointSetup({
    enabled: runtime.activePluginIds.includes('workspace-checkpoints') && Boolean(opts.workspaceCwd) && !scopeInfo.unattended,
    workspaceBase: config.workspaceBase, pluginConfig: opts.req.plugin_snapshot?.['workspace-checkpoints']?.config,
    checkpointManager: opts.checkpointManager, sessionId: opts.sessionId, ownerUserId: opts.userId, turnId: opts.turnId,
    workspaceCwd: opts.workspaceCwd, bffUrl: config.kubeaBffUrl, sidecarToken: config.token, mcpScopeToken: opts.req.mcp_scope_token,
    notifyBff: Boolean(config.kubeaBffUrl),
    fetchFn: opts.bffFetchFn, now,
    onCheckpointCreated: (rec) => runtime.events.emitPluginEvent('workspace-checkpoints', 'checkpoint_created', {
      checkpoint_id: rec.checkpoint_id, source_tool: rec.source_tool, partial: rec.partial, files: rec.manifest.length, skipped: rec.skipped.length,
    }),
  });

  const isHardStopped = (): { stopped: boolean; reason?: string } | null => {
    if (latchedHardStopReason) return { stopped: true, reason: latchedHardStopReason };
    const budgetStop = budget.isResourceExhausted();
    if (budgetStop.exhausted) {
      latchedHardStopReason = budgetStop.reason ?? '当前回合预算已耗尽，停止后续工具调用';
      return { stopped: true, reason: latchedHardStopReason };
    }
    return turnGuard.isHardStopped?.('__main__')
      ? { stopped: true, reason: turnGuard.getHardStopReason?.('__main__') ?? '循环守卫已触发硬阻断，停止后续工具调用' }
      : null;
  };

  const getInspectSnapshot = (): TurnRuntimeInspectSnapshot => {
    const est = estimateCalibratedContextTokens(getMessages());
    const snap = budget.getSnapshot();
    return {
      sessionId: opts.sessionId, turnId: opts.turnId, model: opts.mainModel.name, protocol: opts.mainModel.api,
      contextWindow: opts.mainModel.contextWindow, estimatedTokens: est.tokens, realInputTokens: lastRealInputTokens || est.realInputTokens,
      usage: { input: snap.inputTokens, output: snap.outputTokens, cacheRead: snap.cacheReadTokens, cacheWrite: snap.cacheWriteTokens, totalTokens: snap.totalTokens, estimatedCostUsd: snap.costUsd },
      tools: { active: runtime.tools.getActiveTools().map((t) => t.name), deferred: runtime.tools.getDeferredTools().map((t) => t.name), totalAuthorized: runtime.tools.getAuthorizedTools().length, toolSearchEnabled },
      compactionCount: compaction.compactionCount, prunedCount: totalPrunedCount,
    };
  };

  const triggerManualCompact = async (cmdSignal?: AbortSignal) => {
    const msgs = [...getMessages()];
    if (msgs.length === 0) return { compacted: false, preTokens: 0, postTokens: 0, modelUsed: 'none', error: '当前会话无历史消息' };
    const before = estimateCalibratedContextTokens(msgs).tokens;
    let usedModel = 'deterministic';
    const out = await compaction.transform(msgs, {
      contextWindow: opts.mainModel.contextWindow, subSummarize, mainSummarize,
      activeTools: runtime.tools.getActiveTools(), authorizedToolNames: runtime.tools.getAuthorizedToolNames(), force: true,
      onCompactBoundary: (meta) => { if (meta.model_used) usedModel = meta.model_used; opts.onCompactBoundary?.(meta); },
    }, cmdSignal ?? opts.signal);
    const after = estimateCalibratedContextTokens(out).tokens;
    return { compacted: out.length < msgs.length || after < before, preTokens: before, postTokens: after, modelUsed: usedModel };
  };

  return {
    runtime, telemetry, budget, compaction, initialTools: [...runtime.tools.getActiveTools()],
    systemPrompt: effectiveSystemPrompt, toolSearchEnabled, classifyGrayZone,
    isApprovedReadonlyExternalTool: (toolName) => p4.isApprovedReadonlyExternalTool(toolName),
    verifyEvidenceSubmission: (toolName, input, sig) => evidenceGate.verifyToolSubmission(toolName, input, sig),
    isHardStopped, getTurnCount: () => turnCount, didHitMaxTurns: () => hitMaxTurns,
    recordAssistantUsage(usage) {
      if (!usage) return;
      const input = usage.input ?? 0, cacheRead = usage.cacheRead ?? 0, cacheWrite = usage.cacheWrite ?? 0, output = usage.output ?? 0;
      if (input + cacheRead + cacheWrite > 0) lastRealInputTokens = input + cacheRead + cacheWrite;
      if (cacheRead >= 0) lastCacheReadTokens = cacheRead;
      budget.recordUsage({ inputTokens: input, outputTokens: output, cacheReadTokens: cacheRead, cacheWriteTokens: cacheWrite });
    },
    recordSubagentUsage(usage) {
      if (!usage) return;
      budget.recordUsage({
        inputTokens: usage.input ?? 0,
        outputTokens: usage.output ?? 0,
        cacheReadTokens: usage.cacheRead ?? 0,
        cacheWriteTokens: usage.cacheWrite ?? 0,
      });
    },
    bindMessagesGetter(fn) { getMessages = fn; },
    createLoopHooks({ gate, prepareInvocation, markExecuted, hasQueuedMessages, onStepFinish }) {
      p4.bindGate(gate, runtime, isHardStopped);
      return {
        beforeToolCall: async (ctx, signal) => {
          const seq = prepareInvocation(ctx.toolCall);
          if (!runtime.tools.isAuthorized(ctx.toolCall.name)) {
            const reason = `工具 ${ctx.toolCall.name} 已被撤销或未获授权`;
            gate.recordSkippedCall(ctx.toolCall.id, ctx.toolCall.name, null, reason, { role: 'main', invocationSeq: seq });
            return { block: true, reason };
          }
          const gateRes = await gate.beforeToolCall(ctx, signal, seq);
          if (gateRes?.block) return gateRes;
          const budgetStop = budget.isResourceExhausted();
          if (budgetStop.exhausted) {
            latchedHardStopReason = budgetStop.reason ?? '当前回合预算已耗尽';
            gate.cancelBeforeExecution(ctx.toolCall.id, ctx.toolCall.name, ctx.args, null, latchedHardStopReason, { role: 'main', invocationSeq: seq });
            return { block: true, reason: latchedHardStopReason, terminate: true };
          }
          const preGuard = turnGuard.recordBeforeToolCall?.(ctx.toolCall.name, ctx.args);
          if (preGuard?.block) {
            latchedHardStopReason = preGuard.reason ?? '循环守卫预检阻断';
            gate.cancelBeforeExecution(ctx.toolCall.id, ctx.toolCall.name, ctx.args, null, latchedHardStopReason, { role: 'main', invocationSeq: seq });
            return { block: true, reason: latchedHardStopReason, terminate: true };
          }
          await cpHooks.beforeToolExecute(ctx.toolCall.id, ctx.toolCall.name, ctx.args);
          if (ctx.toolCall.name.startsWith('mcp__ext__') && !p4.isApprovedReadonlyExternalTool(ctx.toolCall.name)) {
            p4.approvalRegistry.confirmCall(ctx.toolCall.name, ctx.toolCall.id);
          }
          return gateRes;
        },
        afterToolCall: async ({ toolCall, args, isError, result }) => {
          markExecuted(toolCall, result as object);
          await cpHooks.afterToolExecute(toolCall.id, toolCall.name);
          const rawText = extractResultText(result);
          runtime.events.emit('tool_end', { tool_name: toolCall.name, is_error: isError, bytes: Buffer.byteLength(rawText, 'utf8') });
          let override: AfterToolCallResult | undefined;
          const transformed = isMemoryTool(toolCall.name) ? { changed: false, text: rawText } : await runtime.context.runToolResultTransforms({
            toolName: toolCall.name, toolCallId: toolCall.id, safeText: rawText, isError, sourceTruncated: false, sessionId: opts.sessionId, turnId: opts.turnId,
          });
          if (transformed.changed) {
            const origContent = (result as { content?: unknown } | undefined)?.content;
            const preservedImages = Array.isArray(origContent)
              ? origContent.filter((b: { type?: string }) => b?.type === 'image')
              : [];
            override = {
              content: [{ type: 'text', text: transformed.text }, ...preservedImages],
              isError,
            };
          }
          const guardOut = turnGuard.recordPostToolUse(toolCall.name, args, result, { isError });
          if (guardOut?.additionalContext) pendingGuardHints.push(guardOut.additionalContext);
          if (guardOut?.hardBlock || turnGuard.isHardStopped?.('__main__')) {
            latchedHardStopReason = guardOut?.blockReason ?? turnGuard.getHardStopReason?.('__main__') ?? '连续无进展重复调用，已自动收敛停止';
            override = { ...(override ?? {}), terminate: true };
          }
          if (override && result && typeof result === 'object') {
            (result as unknown as Record<PropertyKey, unknown>)[ORIGINAL_TOOL_RESULT_SYMBOL] = result;
          }
          return override;
        },
        prepareNextTurnWithContext: async (turnCtx) => {
          const nextTools = runtime.tools.consumeNextTurnTools(turnCtx.context.tools);
          return nextTools ? { context: { ...turnCtx.context, tools: nextTools } } : undefined;
        },
        transformContext: async (messages, signal) => {
          const cal = estimateCalibratedContextTokens(messages);
          const l1 = await runtime.context.runContextTransforms({
            messages, contextWindow: opts.mainModel.contextWindow,
            activeToolNames: runtime.tools.getActiveTools().map((t) => t.name),
            authorizedToolNames: runtime.tools.getAuthorizedToolNames(),
            lastRealInputTokens: cal.calibrated ? cal.realInputTokens : lastRealInputTokens, cacheReadTokens: lastCacheReadTokens, signal,
          });
          if (typeof l1.prunedCount === 'number' && l1.prunedCount > 0) totalPrunedCount += l1.prunedCount;
          const out = await compaction.transform(l1.messages, {
            contextWindow: opts.mainModel.contextWindow, subSummarize, mainSummarize,
            activeTools: runtime.tools.getActiveTools(), authorizedToolNames: runtime.tools.getAuthorizedToolNames(),
            onCompactBoundary: (meta) => {
              runtime.events.emit('compaction', { pre_tokens: meta.pre_tokens, post_tokens: meta.post_tokens, saved_tokens: Math.max(0, meta.pre_tokens - meta.post_tokens), model_used: meta.model_used ?? 'main' });
              opts.onCompactBoundary?.(meta);
            },
          }, signal);
          const paired = ensurePairedToolResults(out);
          if (pendingGuardHints.length > 0) {
            paired.push({ role: 'user', content: pendingGuardHints.splice(0, pendingGuardHints.length).join('\n'), timestamp: now() } as AgentMessage);
          }
          return paired;
        },
        finishTurn: async ({ message, toolResults, newMessages }) => {
          const abortedNow = opts.signal.aborted || message.stopReason === 'aborted';
          turnCount++; budget.recordStep(); turnGuard.advanceStep();
          runtime.events.emit('step_end', { step: turnCount, stop_reason: message.stopReason ?? '', tool_results: toolResults.length });
          const reachedMax = !abortedNow && turnCount >= opts.effectiveMaxTurns;
          const hardStoppedNow = !abortedNow && !reachedMax && Boolean(isHardStopped()?.stopped);
          if (reachedMax) hitMaxTurns = message.stopReason !== 'error' && message.stopReason !== 'aborted' && (toolResults.length > 0 || hasQueuedMessages());
          const willEnd = abortedNow || hardStoppedNow || reachedMax || message.stopReason === 'error' || (toolResults.length === 0 && !hasQueuedMessages());
          if (scopeInfo.unattended && evidenceGate.isMandatory && willEnd && !abortedNow &&
              !hardStoppedNow && !hitMaxTurns && message.stopReason === 'stop') {
            // Review while the turn still owns its model route. Go rechecks the actual report before delivery.
            const draft = extractLatestAssistantDraft(newMessages);
            if (draft) await evidenceGate.verifyCandidate('unattended_report', draft, opts.signal);
          }
          const ok = onStepFinish ? await onStepFinish({ newMessages, stopReason: message.stopReason, willEnd, hitMaxTurns, hardStopped: hardStoppedNow, aborted: abortedNow }) : true;
          return !ok || abortedNow || hardStoppedNow || reachedMax ? { action: 'end' } : undefined;
        },
      };
    },
    getInspectSnapshot,
    executeCommand: (cmdReq, signal) => {
      const ctx: ExtendedSlashCommandContext = {
        sessionId: opts.sessionId, turnId: opts.turnId, userId: opts.userId,
        command: cmdReq.command, args: cmdReq.args ?? '', signal: signal ?? opts.signal,
        getRuntimeSummary: getInspectSnapshot, triggerManualCompact,
        getAuthorizedExperts: () => ({
          enabled: Object.keys(liveSubagentSpecs).length > 0,
          specs: Object.keys(liveSubagentSpecs).length > 0 ? liveSubagentSpecs : undefined,
        }),
        triggerEvidenceReview: evActive
          ? async (draftOverride, sig) => {
              const msgs = getMessages();
              return runEvidenceVerifierPass({
                candidateText: draftOverride?.trim() || extractLatestAssistantDraft(msgs),
                targetKind: 'manual_review', evidence: extractStructuredEvidenceFromMessages(msgs),
                sessionId: opts.sessionId, turnId: opts.turnId, ownerUserId: opts.userId,
                subModel: opts.subModel, subStreamFn: opts.subStreamFn, mainModel: opts.mainModel, mainStreamFn: opts.mainStreamFn,
                mandatory: false, signal: sig ?? opts.signal, bffUrl: config.kubeaBffUrl, sidecarToken: config.token, mcpScopeToken: opts.req.mcp_scope_token, fetchFn: opts.bffFetchFn, now,
              });
            }
          : undefined,
        p3: createP3CommandHandlers({
          sessionId: opts.sessionId, userId: opts.userId, workspaceCwd: opts.workspaceCwd, workspaceBase: config.workspaceBase,
          activeLeafEntryId: opts.req.active_leaf_entry_id, getEntries: () => opts.prevEntries,
          hasActiveModifyingTurn: opts.hasActiveModifyingTurn ?? (() => true), checkpointManager: cpManager,
          bffUrl: config.kubeaBffUrl, sidecarToken: config.token, mcpScopeToken: opts.req.mcp_scope_token, notifyBff: opts.storageMode === 'remote', fetchFn: opts.bffFetchFn,
        }),
      };
      return runtime.commands.execute(cmdReq.command, ctx);
    },
    async dispose(): Promise<void> {
      cpHooks.clearPending();
      p4.dispose();
      await runtime.dispose();
      await telemetry.flush();
    },
  };
}
