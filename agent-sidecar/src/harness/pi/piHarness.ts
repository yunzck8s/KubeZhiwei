import { Agent, type AgentMessage, type AgentTool, type StreamFn } from '@earendil-works/pi-agent-core';
import type { ImageContent } from '@earendil-works/pi-ai';
import { randomUUID } from 'node:crypto';
import { mkdir, open } from 'node:fs/promises';
import { resolveConfined } from '../../filesApi.ts';
import {
  BUILTIN_WRITE_TOOLS,
  isUnattendedSystemScope,
  postAgentAuditRecord,
  shouldEnableKubernetesMcp,
  type ExecutionScope,
} from '../../chatScope.ts';
import { config, effectiveSettings } from '../../config.ts';
import type { PluginStorageView } from '../../extensions/api.ts';
import type { PluginRegistry } from '../../extensions/registry.ts';
import { resolveK8sMcpServerConfig } from '../../k8sMcpDaemon.ts';
import { executeIdleSessionCommand } from '../../plugins/commands/index.ts';
import { SubagentManagedStore, persistSubagentTaskToGo, type ExpertSpec } from '../../plugins/expert-registry/index.ts';
import { createTurnTelemetryRuntime, resolveTelemetryRuntimeOptions, turnTelemetrySummary } from '../../plugins/telemetry-otel/index.ts';
import { buildMcpAndAllowedToolsConfig } from '../../remediationPermissions.ts';
import { resolveAuthoritativeTurnId } from '../../turnManager.ts';
import { ensureUserClaudeConfigDir, getBaseClaudeConfigDir, resolveUserWorkspacePath } from '../../userConfigDir.ts';
import { readShellHistory, shellContextIds, withShellContext } from '../historyFormat.ts';
import type {
  AgentHarnessEngine, ChatRequest, ConfirmToolRequest, DrainAndFlushResult, HistoryMessage,
  ReadSessionMessagesOptions, ReplayResponse, SessionCommandRequest, SessionCommandResult,
  SessionMessagesReadResult, SseEmitter, SteerMode, SteerResult,
} from '../types.ts';
import type { WorkspaceCheckpointManager } from '../../plugins/workspace-checkpoints/index.ts';
import { createBuiltinTools, createReadTool } from './builtinTools.ts';
import { buildSkillsPromptIndex, createInteractiveAdapterTools } from './interactiveAdapter.ts';
import { createInvocationTracker } from './invocations.ts';
import { McpHttpAuthError, createMcpBridgeManager, type K8sMcpEndpointConfig, type McpBridgeDeps } from './mcpBridge.ts';
import { buildPiModel, createProtocolStreamFn, readHttpStatus, resolvePiThinkingLevel, resolveSubagentContextWindow } from './models.ts';
import {
  createPermissionGate,
  filterUnattendedRegisteredTools,
  findPendingConfirm,
  type PendingApprovedDecision,
  type PendingPiConfirm,
} from './permissionGate.ts';
import {
  ORIGINAL_TOOL_RESULT_SYMBOL,
  createDefaultPluginRegistry,
  createPiRuntimeAdapter,
  type EnhancedTurnGuard,
  type PiRuntimeAdapter,
} from './piRuntimeAdapter.ts';
import { readPiSessionMessagesDetailed } from './sessionReadback.ts';
import { restoreVisionHistory } from './imageReplay.ts';
import { projectMemoryHistory } from './memoryHistory.ts';
import {
  MAX_IMAGE_DISK_BYTES,
  INLINE_IMAGE_NOTE,
  MAX_PROMPT_IMAGES_RAW_BYTES,
  MEDIA_PEEK_BYTES,
  readFilePrefix,
  TARGET_IMAGE_RAW_BYTES,
  detectImageMimeFromMagic,
  formatOversizedImageInterceptMessage,
  formatVisionInterceptMessage,
  parseImageDimensions,
  prepareImageBufferForVision,
} from './readFileMedia.ts';
import {
  createPiSessionId, createSessionStore, isSyntheticToolSystemPayload,
  type PiSessionEntry, type SessionStore,
} from './sessionStore.ts';
import { createScopedSessionStoreView, loadTurnInitialEntries } from './sessionTree.ts';
import {
  SessionReplayRegistry, StepCommitter, drainActiveCommitters,
  postStepCommitToGo, resolveTurnTerminalStatus, type StepCommitNotification,
} from './stepCommitter.ts';
import { createPiStreamMapper } from './streamMapper.ts';
import { buildPiSubagentSpecs, createSubagentTool, type ActiveSubagentHandle } from './subagentTool.ts';

interface ActivePiSession {
  leaseGeneration?: number;
  turnId: string;
  userId?: string;
  agent: Agent | null;
  adapter: PiRuntimeAdapter | null;
  committer: StepCommitter | null;
  getTurnMessages: () => readonly unknown[];
  finishing: boolean;
  controller: AbortController;
  pendingConfirms: Map<string, PendingPiConfirm>;
  activeSubagents: Map<string, ActiveSubagentHandle>;
  steering: Set<AgentMessage>;
  followUps: Set<AgentMessage>;
  emitQueueUpdate: (consumed?: string) => void;
  lastActive: number;
  scope?: ExecutionScope;
}

export interface PiHarnessDeps {
  sessionStore?: SessionStore;
  mcpBridge?: ReturnType<typeof createMcpBridgeManager>;
  pluginRegistry?: PluginRegistry;
  storageOverride?: PluginStorageView;
  telemetryFetchFn?: typeof fetch;
  bffFetchFn?: typeof fetch;
  checkpointManager?: WorkspaceCheckpointManager;
  notifyStepCommit?: (payload: StepCommitNotification) => Promise<void>;
  replayMaxEvents?: number;
  turnGuardFactory?: (maxTurns: number) => EnhancedTurnGuard;
  streamFnFactory?: (opts: {
    req: ChatRequest;
    apiKey: string;
    maxRetries: number;
    role: 'main' | 'sub';
    thinkingDisplay: 'summarized' | 'omitted';
    clock: () => number;
    onApiDuration?: (durationMs: number) => void;
    onHttpError?: (info: { status: number; message?: string }) => void;
  }) => StreamFn;
  postAudit?: (sessionId: string, fields: Record<string, unknown>, scope?: ExecutionScope, mcpScopeToken?: string) => void;
  resolveK8sMcp?: () => Promise<K8sMcpEndpointConfig | null>;
  now?: () => number;
  stallPollMs?: number;
}

export function classifyPiError(err: unknown, httpStatus?: number): { code: string; message: string } {
  if (err instanceof McpHttpAuthError) {
    return { code: err.status === 403 ? 'mcp_forbidden' : 'provider_auth_failed', message: err.message };
  }
  const status = httpStatus ?? readHttpStatus(err);
  const msg = err instanceof Error ? err.message : String(err);
  if (status === 429 || /\b429\b|rate.?limit|too many requests/i.test(msg)) {
    return { code: 'provider_unavailable', message: `模型端点限流（429）: ${msg}` };
  }
  if (status === 401 || status === 403 || /\b401\b|\b403\b|unauthorized|forbidden|invalid.*key/i.test(msg)) {
    return { code: 'provider_auth_failed', message: `模型端点鉴权失败${status ? `（${status}）` : ''}: ${msg}` };
  }
  if ((status !== undefined && status >= 500 && status < 600) || /\b50[0-9]\b|\b5[1-9][0-9]\b/.test(msg)) {
    return { code: 'provider_unavailable', message: `模型端点服务异常${status ? `（${status}）` : ''}: ${msg}` };
  }
  if (/ECONNREFUSED|ENOTFOUND|ETIMEDOUT|ECONNRESET|fetch failed/i.test(msg)) {
    return { code: 'provider_unavailable', message: `模型端点网络不可达: ${msg}` };
  }
  return { code: 'internal', message: msg };
}

function extractUserText(msg: unknown): string {
  const m = msg as { content?: unknown };
  if (typeof m.content === 'string') return m.content;
  if (Array.isArray(m.content)) return m.content.map((b: { text?: string }) => b?.text ?? '').join('');
  return '';
}

async function preparePromptWithAttachments(
  req: ChatRequest,
  workspaceCwd: string,
  opts?: { visionAvailable?: boolean },
): Promise<{ prompt: string; contextLength: number; images: ImageContent[] }> {
  let prefix = '';
  if (req.context && (req.context.cluster || req.context.namespace || req.context.alert)) {
    const parts: string[] = [];
    if (req.context.cluster) parts.push(`集群: ${req.context.cluster}`);
    if (req.context.namespace) parts.push(`命名空间: ${req.context.namespace}`);
    if (req.context.alert) parts.push(`告警: ${JSON.stringify(req.context.alert)}`);
    prefix = `[当前上下文] ${parts.join('，')}\n\n`;
  }
  let prompt = prefix + req.message;
  const images: ImageContent[] = [];
  if (req.attachments?.length) {
    const lines: string[] = [];
    let totalImageBytes = 0;
    let hasNonInlineFile = false;
    for (const a of req.attachments) {
      const sizeLabel = a.size ? ` (${a.size} B${a.mime ? ', ' + a.mime : ''})` : '';
      let line = `- ./${a.path}${sizeLabel}`;
      if (workspaceCwd && a.path) {
        try {
          const loc = resolveConfined(workspaceCwd, a.path);
          const handle = await open(loc.realAbs, 'r');
          try {
            const st = await handle.stat();
            if (st.isFile()) {
              const headBuf = await readFilePrefix(handle, Math.min(st.size, MEDIA_PEEK_BYTES));
              const imgMime = detectImageMimeFromMagic(headBuf);
              if (imgMime) {
                if (opts?.visionAvailable === false) {
                  const dims = parseImageDimensions(headBuf, imgMime);
                  line += ` — ${formatVisionInterceptMessage(a.path, imgMime, st.size, dims)}`;
                } else if (st.size > MAX_IMAGE_DISK_BYTES) {
                  line += ` — ${formatOversizedImageInterceptMessage(a.path, st.size)}`;
                } else if (totalImageBytes >= MAX_PROMPT_IMAGES_RAW_BYTES) {
                  hasNonInlineFile = true;
                  line += ' — [因多图直附体积上限，可按需用 Read 工具逐张查看]';
                } else {
                  const fullBuf = await readFilePrefix(handle, st.size, headBuf);
                  const remaining = MAX_PROMPT_IMAGES_RAW_BYTES - totalImageBytes;
                  const prepared = await prepareImageBufferForVision(fullBuf, imgMime, a.path, {
                    visionAvailable: true,
                    targetBytes: Math.min(TARGET_IMAGE_RAW_BYTES, remaining),
                  });
                  if (prepared.kind === 'image' && totalImageBytes + prepared.rawBytes <= MAX_PROMPT_IMAGES_RAW_BYTES) {
                    images.push({ type: 'image', data: prepared.data, mimeType: prepared.mimeType });
                    totalImageBytes += prepared.rawBytes;
                    line += INLINE_IMAGE_NOTE;
                  } else if (prepared.kind === 'image') {
                    hasNonInlineFile = true;
                    line += ' — [因多图直附体积上限，可按需用 Read 工具逐张查看]';
                  } else {
                    line += ` — ${prepared.text}`;
                  }
                }
                lines.push(line);
                continue;
              }
            }
          } finally {
            await handle.close();
          }
        } catch {
          // Keep safe path-only listing on missing/confined paths.
        }
      }
      hasNonInlineFile = true;
      lines.push(line);
    }
    const tail = hasNonInlineFile ? '\n需要时用 Read 工具读取。' : '';
    prompt = `${prompt}\n\n---\n用户本轮上传了以下文件到当前工作目录：\n${lines.join('\n')}${tail}`;
  }
  return { prompt, contextLength: prefix.length, images };
}

function resolveTurnModels(req: ChatRequest, eff: ReturnType<typeof effectiveSettings>) {
  const usingLlmRouter = Boolean(req.llm_router_url?.trim() && req.llm_router_token?.trim());
  const baseUrl = usingLlmRouter ? req.llm_router_url!.trim() : (req.credentials?.base_url ?? '');
  const apiKey = usingLlmRouter ? req.llm_router_token!.trim() : (req.credentials?.api_key ?? '');
  const mainName = req.credentials?.model || '__kubea_main__';
  const subIsNative =
    req.subagent_config?.is_native_anthropic !== undefined
      ? req.subagent_config.is_native_anthropic
      : (req.subagent_config?.api_protocol === undefined && req.subagent_config?.model_label === undefined
        ? req.credentials?.is_native_anthropic
        : undefined);
  const sharedThink = { baseUrl, thinkingType: eff.thinkingType, thinkingDisplay: eff.thinkingDisplay, thinkingBudgetTokens: eff.thinkingBudgetTokens };
  const mainThinking = resolvePiThinkingLevel({
    ...sharedThink,
    apiProtocol: req.credentials?.api_protocol,
    model: mainName,
    isNativeAnthropic: req.credentials?.is_native_anthropic,
    effort: req.effort,
  });
  const subThinking = resolvePiThinkingLevel({
    ...sharedThink,
    apiProtocol: req.subagent_config?.api_protocol ?? req.credentials?.api_protocol,
    model: req.subagent_config?.model_label ?? req.credentials?.model ?? '__kubea_sub__',
    isNativeAnthropic: subIsNative,
    effort: req.subagent_config?.effort ?? req.effort,
  });
  const sharedModel = { baseUrl, usingLlmRouter, authStyle: req.credentials?.auth_style, apiKey, thinkingType: eff.thinkingType, thinkingBudgetTokens: eff.thinkingBudgetTokens };
  const mainModel = buildPiModel({
    ...sharedModel,
    apiProtocol: req.credentials?.api_protocol,
    modelName: req.credentials?.model,
    contextWindow: req.credentials?.context_window,
    role: 'main',
    isNativeAnthropic: req.credentials?.is_native_anthropic,
    effort: req.effort,
    thinkingDisplay: mainThinking.display,
  });
  const subModel = buildPiModel({
    ...sharedModel,
    apiProtocol: req.subagent_config?.api_protocol ?? req.credentials?.api_protocol,
    modelName: req.subagent_config?.model_label ?? req.credentials?.model,
    contextWindow: resolveSubagentContextWindow(req.credentials, req.subagent_config),
    role: 'sub',
    isNativeAnthropic: subIsNative,
    effort: req.subagent_config?.effort ?? req.effort,
    thinkingDisplay: subThinking.display,
  });
  return { apiKey, mainName, mainThinking, subThinking, mainModel, subModel };
}

export function createPiHarness(deps: PiHarnessDeps = {}): AgentHarnessEngine {
  const sessionStore =
    deps.sessionStore ??
    createSessionStore({
      mode: config.sessionStorage,
      baseDir: config.piSessionsBase,
      bffUrl: config.kubeaBffUrl,
      sidecarToken: config.token,
    });
  const mcpBridge = deps.mcpBridge ?? createMcpBridgeManager();
  const pluginRegistry = deps.pluginRegistry ?? createDefaultPluginRegistry({ telemetryFetchFn: deps.telemetryFetchFn, bffFetchFn: deps.bffFetchFn });
  const postAudit =
    deps.postAudit ??
    ((sessionId, fields, scope, mcpScopeToken) =>
      postAgentAuditRecord(config.kubeaBffUrl, config.token, sessionId, fields, scope, mcpScopeToken));
  const now = deps.now ?? Date.now;

  const activeSessions = new Map<string, ActivePiSession>();
  const sessionAlwaysAllow = new Map<string, { tools: Set<string>; lastActive: number }>();
  const managedSubagentStore = new SubagentManagedStore(now);
  const replayRegistry = new SessionReplayRegistry({ maxEventsPerTurn: deps.replayMaxEvents, now });

  const cancelAllPending = (s: ActivePiSession) => {
    for (const p of [...s.pendingConfirms.values()]) p.settle('deny', { denyMessage: '会话已中断，操作已取消' });
    for (const sub of [...s.activeSubagents.values()]) {
      try { sub.abort(); } catch { /* ignore */ }
    }
  };

  const reaper = setInterval(() => {
    const ttl = effectiveSettings().sessionIdleTtlMs;
    const t = now();
    for (const [id, mem] of sessionAlwaysAllow) {
      if (t - mem.lastActive > ttl) sessionAlwaysAllow.delete(id);
    }
    managedSubagentStore.prune(t);
  }, 60_000);
  reaper.unref?.();

  return {
    id: 'pi',
    activeSessionCount: () => activeSessions.size,
    hasActiveTurn: (sessionId: string) => activeSessions.has(sessionId),
    getReplayEvents: (sessionId: string, turnId: string, afterSeq = 0, generation = 0): ReplayResponse | null => {
      const replay = replayRegistry.getReplay(sessionId, turnId, afterSeq);
      if (!replay) return null;
      const active = activeSessions.get(sessionId);
      if (active?.turnId !== turnId) return { ...replay, active: false };
      if (Number.isSafeInteger(generation) && generation > (active.leaseGeneration ?? 0)) {
        active.leaseGeneration = generation;
        active.committer?.advanceLeaseGeneration(generation);
      }
      return { ...replay, active: true, pending_confirm_ids: [...active.pendingConfirms.values()].map((item) => item.toolCallId) };
    },

    async drainAndFlush(timeoutMs = 15_000): Promise<DrainAndFlushResult> {
      return drainActiveCommitters(
        [...activeSessions.values()].map((s) => ({
          committer: s.committer, getTurnMessages: s.getTurnMessages,
          getPendingCompaction: () => s.adapter?.compaction.pending,
          abort: () => { s.finishing = true; s.controller.abort('sidecar_shutdown'); },
        })),
        timeoutMs, now,
      );
    },

    abortSession(sessionId: string, reason: string, turnId?: string): boolean {
      const tid = typeof turnId === 'string' ? turnId.trim() : '';
      const s = tid ? activeSessions.get(sessionId) : undefined;
      if (!s || s.turnId !== tid) return false;
      console.warn(`[pi-harness] abortSession ${sessionId}${reason ? `（${reason}）` : ''}`);
      s.controller.abort(reason);
      return true;
    },

    settleConfirm(sessionId: string, body: ConfirmToolRequest): boolean {
      const tid = typeof body.turn_id === 'string' ? body.turn_id.trim() : '';
      const s = tid ? activeSessions.get(sessionId) : undefined;
      if (!s || s.turnId !== tid) return false;
      const p = findPendingConfirm(s.pendingConfirms, body.tool_use_id);
      if (!p) return false;
      s.lastActive = now();
      p.settle(body.decision, { reason: body.reason, answers: body.answers });
      return true;
    },

    steerSession(sessionId: string, message: string, mode: SteerMode, turnId?: string, targetTaskId?: string): SteerResult {
      const tid = typeof turnId === 'string' ? turnId.trim() : '';
      if (!tid) return { ok: false, status: 400, error: 'turn_id_required' };
      const s = activeSessions.get(sessionId);
      if (!s) return { ok: false, status: 404, error: '无对应的活跃 Pi 会话' };
      if (s.turnId !== tid) return { ok: false, status: 409, error: 'turn_mismatch' };
      const text = message.trim();
      if (!text) return { ok: false, status: 400, error: 'message 不能为空' };
      const userMsg = { role: 'user', content: text, timestamp: now() } as AgentMessage;
      const subTarget = typeof targetTaskId === 'string' ? targetTaskId.trim() : '';
      if (subTarget) {
        const sub = s.activeSubagents.get(subTarget);
        if (!sub || s.finishing || s.controller.signal.aborted || !sub.steer(userMsg, mode)) {
          return { ok: false, status: 409, error: 'task_not_active' };
        }
        s.lastActive = now();
        return { ok: true, status: 200, target_task_id: subTarget };
      }
      if (s.finishing || s.controller.signal.aborted || !s.agent?.state.isStreaming) {
        return { ok: false, status: 409, error: 'steer_unavailable' };
      }
      if (mode === 'follow_up') {
        s.agent.followUp(userMsg);
        s.followUps.add(userMsg);
      } else {
        s.agent.steer(userMsg);
        s.steering.add(userMsg);
      }
      s.lastActive = now();
      s.emitQueueUpdate();
      return { ok: true, status: 200 };
    },

    async executeCommand(sessionId: string, req: SessionCommandRequest, signal?: AbortSignal): Promise<SessionCommandResult> {
      const cmd = typeof req.command === 'string' ? req.command.trim() : '';
      if (!cmd) return { ok: false, status: 400, error: 'command 为必填' };
      const effectiveUserId = req.user_id?.trim() || req.execution_scope?.user_id?.trim() || undefined;
      const active = activeSessions.get(sessionId);
      if (active?.adapter) {
        if (active.userId && effectiveUserId && active.userId !== effectiveUserId) {
          return { ok: false, status: 403, error: 'session ownership mismatch' };
        }
        return active.adapter.executeCommand(req, signal);
      }
      return executeIdleSessionCommand({ sessionId, req, sessionStore, streamFnFactory: deps.streamFnFactory, now, signal });
    },

    readSessionMessagesDetailed: (sessionId: string, opts: ReadSessionMessagesOptions): Promise<SessionMessagesReadResult> =>
      readPiSessionMessagesDetailed(createScopedSessionStoreView(sessionStore, opts) as SessionStore, sessionId, opts),

    async readSessionMessages(sessionId: string, opts: ReadSessionMessagesOptions): Promise<HistoryMessage[]> {
      const res = await this.readSessionMessagesDetailed!(sessionId, opts);
      if (res.status === 'forbidden' || res.status === 'error') throw new Error(res.error ?? `session read failed (${res.status})`);
      return res.messages;
    },

    async runTurn(req: ChatRequest, emit: SseEmitter, outerSignal: AbortSignal): Promise<void> {
      if (req.message.trimStart().startsWith('!')) {
        emit({ event: 'error', data: { code: 'invalid_request', message: '直通命令不能提交给模型' } });
        return;
      }
      const eff = effectiveSettings();
      const turnIdCheck = resolveAuthoritativeTurnId(req);
      if (!turnIdCheck.ok) {
        emit({ event: 'error', data: { code: turnIdCheck.code, message: turnIdCheck.message } });
        return;
      }
      const sessionId = req.session_id?.trim() || `anon-pi-${randomUUID().slice(0, 8)}`;
      const turnId = turnIdCheck.turnId;
      const sdkSessionId = req.sdk_session_id?.trim() || createPiSessionId();
      const effectiveUserId = req.user_id?.trim() || req.execution_scope?.user_id?.trim() || undefined;
      if (activeSessions.size >= eff.maxConcurrentSessions && !activeSessions.has(sessionId)) {
        emit({ event: 'error', data: { code: 'too_many_sessions', message: `并发会话数已达上限 ${eff.maxConcurrentSessions}，请稍后重试` } });
        return;
      }

      const startedAt = now();
      const workspaceCwd = req.workspace_id
        ? resolveUserWorkspacePath(config.workspaceBase, req.workspace_id, effectiveUserId, { allowLegacyRoot: false })
        : '';
      const effectiveMaxTurns =
        typeof req.max_turns === 'number' && req.max_turns > 0 ? Math.floor(req.max_turns) : eff.maxTurns;
      const { apiKey, mainName, mainThinking, subThinking, mainModel, subModel } = resolveTurnModels(req, eff);
      const turnTelemetry = createTurnTelemetryRuntime(
        resolveTelemetryRuntimeOptions(req.traceparent, req.plugin_snapshot, deps.telemetryFetchFn),
      );

      let mainApiDurationMs = 0;
      let lastObservedHttpStatus: number | undefined;
      let mainVisionDowngraded = false;
      let rejectedImages: string[] = [];
      let subVisionDowngraded = false;
      const makeStream = (role: 'main' | 'sub'): StreamFn => {
        const hooks =
          role === 'main'
            ? {
                onApiDuration: (d: number) => { mainApiDurationMs += Math.max(0, d); },
                onHttpError: (info: { status: number; message?: string }) => { lastObservedHttpStatus = info.status; },
              }
            : {};
        const thinkingDisplay = role === 'main' ? mainThinking.display : subThinking.display;
        return deps.streamFnFactory
          ? deps.streamFnFactory({ req, apiKey, maxRetries: eff.maxRetries, role, thinkingDisplay, clock: now, ...hooks })
          : createProtocolStreamFn({
              apiKey, maxRetries: eff.maxRetries, authStyle: req.credentials?.auth_style,
              extraHeaders: { traceparent: turnTelemetry.rootTraceparent }, thinkingDisplay, requestIdPrefix: role, clock: now, ...hooks,
              isVisionDowngraded: () => (role === 'main' ? mainVisionDowngraded : subVisionDowngraded),
              onVisionDowngraded: (info) => {
                if (role === 'main') {
                  mainVisionDowngraded = true;
                  rejectedImages = info.rejectedImageHashes;
                } else subVisionDowngraded = true;
                console.warn(`[pi-harness] 会话 ${sessionId} ${role} 模型 ${info.model} 拒绝图片输入（status=${info.status ?? 'n/a'}），本轮已降级为文本拦截模式`);
              },
            });
      };
      const mainStreamFn = makeStream('main');
      const subStreamFn = makeStream('sub');

      const replayBuffer = replayRegistry.createForTurn(sessionId, turnId);
      const emitWithReplay: SseEmitter = (e) => emit(replayBuffer.recordForDelivery(e, Boolean(req.lease_generation)));
      const mapper = createPiStreamMapper({
        emit: emitWithReplay, sessionId, sdkSessionId, turnId, model: mainName, contextWindow: mainModel.contextWindow,
        workspaceCwd, sidecarUrl: config.sidecarAdvertiseUrl || undefined, sidecarPod: config.podName || undefined,
        startedAt, thinkingDisplay: mainThinking.display, getApiDurationMs: () => mainApiDurationMs,
      });

      const controller = new AbortController();
      const onOuterAbort = () => controller.abort(outerSignal.reason ?? 'outer_abort');
      if (outerSignal.aborted) {
        onOuterAbort();
        mapper.emitError('aborted', 'Operation aborted');
        return;
      }
      outerSignal.addEventListener('abort', onOuterAbort, { once: true });

      const pendingConfirms = new Map<string, PendingPiConfirm>();
      const confirmedInputs = new Map<string, Record<string, unknown>>();
      const auditedToolCallIds = new Set<string>();
      const pendingApprovedDecisions = new Map<string, PendingApprovedDecision>();
      const activeSubagents = new Map<string, ActiveSubagentHandle>();
      const alwaysAllowMem = sessionAlwaysAllow.get(sessionId) ?? { tools: new Set<string>(), lastActive: now() };
      alwaysAllowMem.lastActive = now();
      sessionAlwaysAllow.set(sessionId, alwaysAllowMem);

      let mcpTurn: Awaited<ReturnType<typeof mcpBridge.prepareTurn>> | null = null;
      let adapter: PiRuntimeAdapter | null = null;
      let unsubAgent: (() => void) | null = null;
      let stallTimer: ReturnType<typeof setInterval> | null = null;
      let gate: ReturnType<typeof createPermissionGate> | null = null;

      const activeEntry: ActivePiSession = {
        turnId, userId: effectiveUserId, leaseGeneration: req.lease_generation, agent: null, adapter: null, committer: null, getTurnMessages: () => [],
        finishing: false, controller, pendingConfirms, activeSubagents, steering: new Set(), followUps: new Set(),
        emitQueueUpdate: (consumed) => mapper.emitQueueUpdate(Array.from(activeEntry.steering, extractUserText), Array.from(activeEntry.followUps, extractUserText), consumed),
        lastActive: startedAt, scope: req.execution_scope,
      };
      const onCtrlAbort = () => {
        cancelAllPending(activeEntry);
        activeEntry.agent?.abort();
      };
      controller.signal.addEventListener('abort', onCtrlAbort, { once: true });
      activeSessions.get(sessionId)?.controller.abort('replaced_by_new_turn');
      activeSessions.set(sessionId, activeEntry);

      let prevEntries: PiSessionEntry[] = [];
      let initialParentId = '';
      let initialMaxSeq = 0;
      let terminalEmitted = false;
      const emitTerminalOnce = (fn: () => void) => {
        if (terminalEmitted) return;
        terminalEmitted = true;
        fn();
      };

      try {
        mapper.emitInit();
        if (req.subagent_config?.fallback_reason?.trim()) {
          emitWithReplay({ event: 'subagent_fallback', data: { reason: req.subagent_config.fallback_reason.trim(), to_model: mainName } });
        }
        controller.signal.throwIfAborted();
        const claudeConfigDir = await ensureUserClaudeConfigDir(getBaseClaudeConfigDir(), effectiveUserId);
        if (workspaceCwd) await mkdir(workspaceCwd, { recursive: true });
        controller.signal.throwIfAborted();
        if (req.sdk_session_id?.trim()) {
          const loaded = await loadTurnInitialEntries(sessionStore, sdkSessionId, effectiveUserId, {
            activeLeafEntryId: req.active_leaf_entry_id, branched: req.branched, mcpScopeToken: req.mcp_scope_token,
          });
          prevEntries = projectMemoryHistory(loaded.entries);
          if (loaded.branched) req.branched = true;
          initialParentId = loaded.initialParentId;
          initialMaxSeq = loaded.initialMaxSeq;
        }

        const unattended = isUnattendedSystemScope(req.execution_scope);
        const restricted = !req.execution_scope || !req.execution_scope.allow_platform_shell;
        const { mcpHeaders } = buildMcpAndAllowedToolsConfig(
          config.kubeaMcpToken, req.remediation_run_token, [], req.schedule_notify_token, req.mcp_scope_token, !unattended,
        );

        controller.signal.throwIfAborted();
        let k8sMcpEndpoint: K8sMcpEndpointConfig | null = null;
        if (deps.resolveK8sMcp) {
          k8sMcpEndpoint = await deps.resolveK8sMcp();
        } else if (shouldEnableKubernetesMcp(req.execution_scope)) {
          const cfg = await resolveK8sMcpServerConfig({ enabled: eff.k8sMcpEnabled, access: eff.k8sMcpAccess, kubeconfigPath: config.kubeconfigPath });
          if (cfg) {
            k8sMcpEndpoint = cfg.type === 'http' ? { type: 'http', url: cfg.url } : cfg.type === 'stdio' ? { type: 'stdio', command: cfg.command, args: cfg.args, env: cfg.env } : null;
          }
        }

        controller.signal.throwIfAborted();
        mcpTurn = await mcpBridge.prepareTurn({
          kubeaMcpUrl: config.kubeaMcpUrl, kubeaMcpHeaders: mcpHeaders, k8sMcp: k8sMcpEndpoint,
          scope: req.execution_scope, remediationRunToken: req.remediation_run_token, scheduleNotifyToken: req.schedule_notify_token,
          getConfirmedInput: (id) => gate?.takeConfirmedInput(id), traceparent: turnTelemetry.rootTraceparent,
          archiveK8sOutput: async (toolName, content, sourceTruncated) =>
            adapter ? adapter.runtime.storage.archiveOutput({ sourceTool: toolName, content, sourceTruncated }) : { ok: false },
          signal: controller.signal,
        });

        controller.signal.throwIfAborted();
        const builtinOptions = {
          workspaceCwd, claudeConfigDir, allowPlatformShell: req.execution_scope?.allow_platform_shell === true,
          allowMemoryWrite: false, restricted, builtinToolsAccess: eff.builtinToolsAccess,
        };
        const rawBuiltinTools = createBuiltinTools({ ...builtinOptions, isVisionAvailable: () => !mainVisionDowngraded });
        const builtinTools = req.execution_scope ? rawBuiltinTools : rawBuiltinTools.filter((t) => !BUILTIN_WRITE_TOOLS.has(t.name));
        let enterPlanCallback = () => {};
        const interactiveTools = createInteractiveAdapterTools({
          claudeConfigDir, enabledSkills: req.skills,
          emitTodoUpdate: (todos) => emitWithReplay({ event: 'todo_update', data: { todos, source: 'todo_write', turn_id: turnId } }),
          getConfirmedInput: (id) => gate?.takeConfirmedInput(id), onEnterPlanMode: () => enterPlanCallback(),
        });

        const baseTools: AgentTool<any>[] = [...builtinTools, ...interactiveTools, ...mcpTurn.tools];
        const availableToolNames = new Set(filterUnattendedRegisteredTools(baseTools, req.execution_scope).map((t) => t.name));
        if (req.plugin_snapshot?.['output-compressor']?.enabled !== false) {
          availableToolNames.add('recall_archived_output');
        }

        const expertsPluginOn = req.plugin_snapshot?.['expert-registry']?.enabled !== false;
        const expertsCfg = req.plugin_snapshot?.['expert-registry']?.config;
        const subagentSpecs = buildPiSubagentSpecs({
          scope: req.execution_scope, k8sMcpEnabled: Boolean(k8sMcpEndpoint), subagentConfig: req.subagent_config,
          includeExtendedBuiltins: expertsPluginOn, loadAdminExperts: expertsPluginOn,
          availableToolNames,
          expertsDir: typeof expertsCfg?.experts_dir === 'string' ? expertsCfg.experts_dir : undefined,
          claudeConfigDir: getBaseClaudeConfigDir(), workspaceCwd,
        });

        gate = createPermissionGate({
          sessionId, turnId, sdkSessionId, requestedPermissionMode: req.permission_mode, scope: req.execution_scope,
          workspaceCwd, claudeConfigDir, remediationRunToken: req.remediation_run_token, scheduleNotifyToken: req.schedule_notify_token,
          allowedAgents: subagentSpecs, enabledSkills: req.skills, subagentsDisabled: req.subagent_config?.enabled === false,
          confirmTimeoutMs: eff.confirmTimeoutMs, alwaysAllowTools: alwaysAllowMem.tools, pendingConfirms, confirmedInputs,
          auditedToolCallIds, pendingApprovedDecisions, emit: emitWithReplay,
          postAudit: (fields) => postAudit(sessionId, fields, req.execution_scope, req.mcp_scope_token),
          isHardStopped: () => adapter?.isHardStopped() ?? null,
          isApprovedReadonlyExternalTool: (toolName) => adapter?.isApprovedReadonlyExternalTool(toolName) ?? false,
          classifyGrayZone: async (cmd, sig, meta) => (adapter?.classifyGrayZone ? adapter.classifyGrayZone(cmd, sig, meta) : null),
          verifyEvidenceSubmission: (tool, input, sig) => (adapter ? adapter.verifyEvidenceSubmission(tool, input, sig) : Promise.resolve({ allow: true })),
        });
        enterPlanCallback = () => gate?.setPlanMode();
        const activeGate = gate;
        const calls = createInvocationTracker(activeGate.allocateMainSeq);

        if (subagentSpecs && Object.keys(subagentSpecs).length > 0) {
          baseTools.push(
            createSubagentTool({
              specs: subagentSpecs, subModel, streamFn: subStreamFn, mainModel, mainStreamFn,
              thinkingLevel: subThinking.level, thinkingBudgets: subThinking.budgets, thinkingDisplay: subThinking.display,
              modelLabel: req.subagent_config?.model_label ?? req.credentials?.model ?? null,
              allTools: baseTools, getAdditionalTools: () => adapter?.runtime.tools.getAuthorizedTools() ?? [],
              createSubagentRead: builtinTools.some((tool) => tool.name === 'Read')
                ? (usingMainModel) => createReadTool({
                    ...builtinOptions,
                    isVisionAvailable: () => !(usingMainModel() ? mainVisionDowngraded : subVisionDowngraded),
                  })
                : undefined,
              emit: emitWithReplay, sessionId, turnId, userId: effectiveUserId, branchId: sdkSessionId,
              maxConcurrent:
                typeof expertsCfg?.max_concurrent_experts === 'number'
                  ? expertsCfg.max_concurrent_experts
                  : typeof expertsCfg?.max_concurrent === 'number'
                    ? expertsCfg.max_concurrent
                    : undefined,
              queueTimeoutMs: typeof expertsCfg?.default_timeout_ms === 'number' ? expertsCfg.default_timeout_ms : undefined,
              taskTimeoutMs: typeof expertsCfg?.task_timeout_ms === 'number' ? expertsCfg.task_timeout_ms : undefined,
              maxDagNodes: typeof expertsCfg?.max_dag_nodes === 'number' ? expertsCfg.max_dag_nodes : undefined,
              resumeTtlMs: typeof expertsCfg?.resume_ttl_ms === 'number' ? expertsCfg.resume_ttl_ms : undefined,
              managedStore: managedSubagentStore, getStorage: () => adapter?.runtime.storage,
              isBudgetExhausted: () => Boolean(adapter?.budget.isExhausted().exhausted),
              tryAcquireSubagentCall: () => adapter?.budget.recordSubagentCall() ?? { allowed: true },
              onAssistantUsage: (usage) => adapter?.recordSubagentUsage(usage),
              persistTask: config.kubeaBffUrl
                ? (record) => persistSubagentTaskToGo({ bffUrl: config.kubeaBffUrl, sidecarToken: config.token, mcpScopeToken: req.mcp_scope_token, record, fetchFn: deps.bffFetchFn })
                : undefined,
              telemetry: turnTelemetry.api,
              onDeniedTool: (id, name, reason, parentId, invocationSeq) =>
                activeGate.recordSkippedCall(id, name, parentId, reason, { role: 'subagent', invocationSeq }),
              onExecutedTool: (audit) => {
                const extra = audit as { decision?: 'allow' | 'allow_always' | 'deny' | 'timeout' | 'cancelled'; cancelled?: boolean; reason?: string };
                activeGate.finalizeExecutedCall(audit.rawToolCallId, audit.toolName, audit.args, {
                  isError: audit.isError, durationMs: extra.cancelled ? undefined : audit.durationMs,
                  parentToolUseId: audit.parentToolUseId, role: 'subagent', invocationSeq: audit.invocationSeq, skipped: audit.skipped,
                  ...(extra.cancelled ? { decision: 'cancelled' } : extra.decision ? { decision: extra.decision } : {}),
                  ...(extra.reason ? { reason: extra.reason } : {}),
                });
              },
              maxRetries: eff.maxRetries,
              registerActiveSubagentTask: (tid, handle) => {
                activeSubagents.set(tid, handle);
                return () => { activeSubagents.delete(tid); };
              },
            }),
          );
        }

        const skillIndex = await buildSkillsPromptIndex(claudeConfigDir, req.skills);
        const systemPromptExtra = [req.system_prompt_extra?.trim(), skillIndex].filter(Boolean).join('\n\n');

        adapter = await createPiRuntimeAdapter({
          req, sessionId, sdkSessionId, turnId, userId: effectiveUserId, workspaceCwd, baseTools,
          subagentSpecs: subagentSpecs as Record<string, ExpertSpec> | undefined, systemPromptExtra, prevEntries,
          mainModel, subModel, mainStreamFn, subStreamFn, effectiveMaxTurns,
          storageMode: sessionStore.mode === 'remote' ? 'remote' : 'standalone', emit: emitWithReplay, signal: controller.signal,
          registry: pluginRegistry, storageOverride: deps.storageOverride, telemetryOverride: turnTelemetry,
          telemetryFetchFn: deps.telemetryFetchFn, bffFetchFn: deps.bffFetchFn, checkpointManager: deps.checkpointManager,
          hasActiveModifyingTurn: () => activeSessions.has(sessionId), turnGuardFactory: deps.turnGuardFactory,
          onCompactBoundary: (meta) => mapper.onCompactBoundary(meta), now,
        });
        activeEntry.adapter = adapter;

        const initialMessages = restoreVisionHistory(prevEntries, mainModel);

        const { prompt: userPrompt, contextLength, images: promptImages } = await preparePromptWithAttachments(
          req,
          workspaceCwd,
          { visionAvailable: !mainVisionDowngraded },
        );
        const notifyStepCommit = deps.notifyStepCommit ?? (
          sessionStore.mode === 'remote' && req.lease_generation !== undefined && config.kubeaBffUrl
            ? (payload: StepCommitNotification) => postStepCommitToGo({ bffUrl: config.kubeaBffUrl, sidecarToken: config.token, mcpScopeToken: req.mcp_scope_token, payload, fetchFn: deps.bffFetchFn })
            : undefined
        );
        const committer = new StepCommitter({
          rejectedImageHashes: () => rejectedImages,
          sessionStore, sessionId, sdkSessionId, effectiveUserId, turnId, initialParentId, initialMaxSeq,
          contextLength, mainModel, thinkingDisplay: mainThinking.display, leaseGeneration: activeEntry.leaseGeneration, mcpScopeToken: req.mcp_scope_token, notifyStepCommit, now,
        });
        activeEntry.committer = committer;

        let lastEventAt = now();
        let agentRef: Agent | null = null;
        const collectUnconsumed = (hitMax: boolean, aborted: boolean) =>
          hitMax && !aborted && agentRef?.hasQueuedMessages() ? [...activeEntry.steering, ...activeEntry.followUps] : undefined;

        const hooks = adapter.createLoopHooks({
          gate: activeGate, prepareInvocation: (tc) => calls.prepare(tc), markExecuted: (tc, res) => calls.executed(tc, res),
          hasQueuedMessages: () => Boolean(agentRef?.hasQueuedMessages()),
          onStepFinish: async ({ newMessages: stepMsgs, stopReason, willEnd, hitMaxTurns, aborted }) => {
            if (willEnd) activeEntry.finishing = true;
            try {
              await committer.commitStep({
                allTurnMessages: stepMsgs, pendingCompaction: adapter?.compaction.pending,
                ...(willEnd ? { finalize: { status: resolveTurnTerminalStatus(stopReason, aborted, hitMaxTurns), unconsumedQueued: collectUnconsumed(hitMaxTurns, aborted) } } : {}),
              });
              return true;
            } catch { return false; }
          },
        });

        const agent = new Agent({
          initialState: { systemPrompt: adapter.systemPrompt, model: mainModel, thinkingLevel: mainThinking.level, tools: adapter.initialTools, messages: initialMessages },
          streamFn: mainStreamFn, sessionId: sdkSessionId,
          thinkingBudgets: mainModel.api === 'anthropic-messages' ? mainThinking.budgets : undefined, toolExecution: 'parallel',
          beforeToolCall: hooks.beforeToolCall, afterToolCall: hooks.afterToolCall,
          prepareNextTurnWithContext: hooks.prepareNextTurnWithContext, transformContext: hooks.transformContext, finishTurn: hooks.finishTurn,
        });
        agentRef = agent;
        activeEntry.agent = agent;
        adapter.bindMessagesGetter(() => agent.state.messages);

        unsubAgent = agent.subscribe((ev) => {
          lastEventAt = now();
          activeEntry.lastActive = lastEventAt;
          if (ev.type === 'agent_end') {
            activeEntry.finishing = true;
            activeEntry.agent = null;
          }
          if (ev.type === 'message_end') {
            const msg = ev.message as { role?: string; usage?: { input?: number; output?: number; cacheRead?: number; cacheWrite?: number } };
            if (msg.role === 'assistant' && msg.usage) adapter?.recordAssistantUsage(msg.usage);
          }
          if (ev.type === 'tool_execution_start') calls.start(ev.toolCallId);
          if (ev.type === 'tool_execution_end') {
            const origResult = (ev.result as Record<PropertyKey, unknown> | undefined)?.[ORIGINAL_TOOL_RESULT_SYMBOL];
            const call = calls.end(ev.toolCallId, (origResult && typeof origResult === 'object' ? origResult : ev.result) as object);
            if (call) {
              activeGate.finalizeExecutedCall(ev.toolCallId, ev.toolName, undefined, {
                role: 'main',
                invocationSeq: call.seq,
                isError: Boolean(ev.isError),
                durationMs: ev.durationMs,
                skipped: !call.executed,
                ...(!call.executed && controller.signal.aborted ? { decision: 'cancelled' as const } : {}),
              });
            }
          }
          if (ev.type === 'message_start' && (activeEntry.steering.delete(ev.message) || activeEntry.followUps.delete(ev.message))) {
            activeEntry.emitQueueUpdate(extractUserText(ev.message));
          }
          mapper.handleEvent(ev);
        });

        stallTimer = setInterval(() => {
          if (mapper.getRunningToolCount() > 0 || pendingConfirms.size > 0) {
            lastEventAt = now();
            return;
          }
          const silentMs = now() - lastEventAt;
          if (silentMs > eff.streamStallMs) {
            if (stallTimer) clearInterval(stallTimer);
            stallTimer = null;
            console.warn(`[pi-harness] 会话 ${sessionId} 模型响应停滞 ${Math.round(silentMs / 1000)}s，主动中断`);
            emitTerminalOnce(() =>
              mapper.emitError('provider_unavailable', `模型响应停滞（${Math.round(silentMs / 1000)}s 无数据），已中断本次生成，可重试或切换供应商`),
            );
            controller.abort('stream_stall');
          }
        }, deps.stallPollMs ?? 15_000);
        stallTimer.unref?.();

        const beforeCount = agent.state.messages.length;
        activeEntry.getTurnMessages = () => agent.state.messages.slice(beforeCount);
        let prompt = userPrompt;
        if (workspaceCwd && effectiveUserId && req.execution_scope?.allow_platform_shell === true) {
          const shell = await readShellHistory(workspaceCwd, { workspaceBase: config.workspaceBase });
          if (shell.length) {
            const seen = new Set(initialMessages.flatMap((m) => (m.role === 'user' ? shellContextIds(extractUserText(m)) : [])));
            prompt = withShellContext(prompt, shell.filter((s) => !s.injectedToAi && !seen.has(s.id)));
          }
        }
        controller.signal.throwIfAborted();
        await adapter.telemetry.api.startSpan(
          'kubea.turn',
          { stage: 'turn', model: mainModel.name, protocol: mainModel.api, 'session.kind': adapter.runtime.scope.sessionKind },
          () => agent.prompt(prompt, promptImages.length > 0 ? promptImages : undefined),
        );
        if (adapter.runtime.activePluginIds.includes('telemetry-otel')) {
          adapter.runtime.events.emitPluginEvent('telemetry-otel', 'telemetry_summary',
            turnTelemetrySummary(adapter.telemetry, req.traceparent, mainApiDurationMs));
        }
        activeEntry.finishing = true;
        activeEntry.agent = null;
        clearInterval(stallTimer);
        stallTimer = null;

        const newMessages = agent.state.messages.slice(beforeCount).filter((m) => !isSyntheticToolSystemPayload(m));
        const last = newMessages.at(-1);
        const reason = last?.role === 'assistant' ? last.stopReason : undefined;
        const emitStorageFail = () => emitTerminalOnce(() => mapper.emitError('session_storage_failed', '本轮历史未能完整保存，已执行的操作可能已生效，请先核对结果，避免重复执行。'));
        if (committer.getStorageError()) { emitStorageFail(); return; }
        try {
          await committer.commitStep({
            allTurnMessages: newMessages, pendingCompaction: adapter.compaction.pending,
            finalize: {
              status: resolveTurnTerminalStatus(reason, controller.signal.aborted, adapter.didHitMaxTurns()),
              unconsumedQueued: collectUnconsumed(adapter.didHitMaxTurns(), controller.signal.aborted),
            },
          });
        } catch { emitStorageFail(); return; }

        const durationMs = now() - startedAt;
        emitTerminalOnce(() => {
          if (controller.signal.aborted || reason === 'aborted') {
            mapper.emitError('aborted', String(controller.signal.reason || 'Operation aborted'));
          } else if (agent.state.errorMessage || mapper.getLastError()) {
            const msg = agent.state.errorMessage || mapper.getLastError();
            const classified = classifyPiError(new Error(msg), mapper.getLastErrorStatus() ?? lastObservedHttpStatus);
            mapper.emitError(classified.code, classified.message);
          } else if (adapter!.didHitMaxTurns()) {
            mapper.emitMaxTurnsPaused(durationMs, effectiveMaxTurns);
          } else if (reason === 'length') {
            mapper.emitError('output_truncated', '模型输出达到长度上限，已保留收到的内容。可继续追问。');
          } else if (reason === 'error') {
            mapper.emitError('stream_error', '模型未能完成本次输出。');
          } else {
            mapper.emitDone(durationMs);
          }
        });
      } catch (err) {
        if (activeEntry.committer?.hasCommittedAnything()) {
          await activeEntry.committer.commitStep({
            allTurnMessages: activeEntry.getTurnMessages(),
            pendingCompaction: adapter?.compaction.pending,
            finalize: { status: controller.signal.aborted ? 'interrupted' : 'error', reason: err instanceof Error ? err.message : String(err) },
          }).catch(() => {});
        }
        const classified = controller.signal.aborted
          ? { code: 'aborted', message: 'Operation aborted' }
          : classifyPiError(err, readHttpStatus(err) ?? lastObservedHttpStatus);
        emitTerminalOnce(() => mapper.emitError(classified.code, classified.message));
      } finally {
        activeEntry.finishing = true;
        if (stallTimer) clearInterval(stallTimer);
        if (unsubAgent) unsubAgent();
        outerSignal.removeEventListener('abort', onOuterAbort);
        controller.signal.removeEventListener('abort', onCtrlAbort);
        cancelAllPending(activeEntry);
        gate?.flushPendingAudits();
        confirmedInputs.clear();
        if (adapter) await adapter.dispose().catch(() => {});
        else await turnTelemetry.flush().catch(() => {});
        if (mcpTurn) await mcpTurn.close().catch(() => {});
        if (activeSessions.get(sessionId) === activeEntry) activeSessions.delete(sessionId);
      }
    },
  };
}

export type { McpBridgeDeps };
