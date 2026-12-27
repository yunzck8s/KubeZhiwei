import { filterMcpAllowedTools } from '../../chatScope.ts';
import { projectMemoryHistory } from '../../harness/pi/memoryHistory.ts';
import { randomUUID } from 'node:crypto';
import type { AgentMessage, StreamFn } from '@earendil-works/pi-agent-core';
import { config, effectiveSettings } from '../../config.ts';
import type { KubeaPlugin, KubeaPluginFactory, SlashCommandContext, SlashCommandDefinition } from '../../extensions/api.ts';
import { TurnCommandRegistry } from '../../extensions/commandRegistry.ts';
import { createCompactionTracker, createSummarizer, estimateCalibratedContextTokens } from '../../harness/pi/compaction.ts';
import { buildPiModel, createProtocolStreamFn, resolveSubagentContextWindow } from '../../harness/pi/models.ts';
import {
  isSyntheticToolSystemPayload,
  restoreAgentMessageFromPayload,
  type PiSessionEntry,
  type SessionStore,
} from '../../harness/pi/sessionStore.ts';
import type { ChatRequest, EvidenceReviewResult, SessionCommandRequest, SessionCommandResult } from '../../harness/types.ts';
import {
  extractLatestAssistantDraft,
  extractStructuredEvidenceFromMessages,
  formatEvidenceReviewCommandResult,
  runEvidenceVerifierPass,
} from '../evidence-verifier/index.ts';
import {
  buildExpertSpecs,
  formatAuthorizedExpertsCommandResult,
  type ExpertSpec,
} from '../expert-registry/index.ts';
import { getBaseClaudeConfigDir, resolveUserWorkspacePath } from '../../userConfigDir.ts';
import { COMMANDS_MANIFEST } from './manifest.ts';
import {
  P3_SLASH_COMMANDS,
  buildP3CommandDefinitions,
  createP3CommandHandlers,
  type P3SlashCommandContext,
  type P3SlashCommandHandlers,
} from './p3Commands.ts';

export const P1_SLASH_COMMANDS = ['/context', '/cost', '/tools', '/compact'] as const;
export const P2_SLASH_COMMANDS = ['/agents', '/review', '/memory'] as const;
export { P3_SLASH_COMMANDS, buildP3CommandDefinitions, createP3CommandHandlers, type P3SlashCommandHandlers };

export interface ExtendedSlashCommandContext extends P3SlashCommandContext {
  readonly getAuthorizedExperts?: () => { enabled: boolean; specs?: Readonly<Record<string, ExpertSpec>> };
  readonly triggerEvidenceReview?: (draftOverride?: string, signal?: AbortSignal) => Promise<EvidenceReviewResult>;
}

export function buildP1CommandDefinitions(): SlashCommandDefinition[] {
  return [
    {
      name: '/context',
      description: '查看当前会话上下文窗口占用、校准输入 Token 与压缩/裁剪统计',
      readOnly: true,
      execute(ctx) {
        const snap = ctx.getRuntimeSummary();
        const usedTokens = snap.realInputTokens > 0 ? snap.realInputTokens : snap.estimatedTokens;
        const pct = snap.contextWindow > 0 ? Number(((usedTokens / snap.contextWindow) * 100).toFixed(1)) : 0;
        const text = [
          `上下文状态 (${snap.model} / ${snap.protocol})`,
          `- 窗口占用: ${usedTokens} / ${snap.contextWindow} tokens (${pct}%)`,
          `- 估算 Token: ${snap.estimatedTokens}，最近实测输入 Token: ${snap.realInputTokens}`,
          `- 已声明工具: ${snap.tools.active.length} / ${snap.tools.totalAuthorized} (ToolSearch: ${snap.tools.toolSearchEnabled ? '开启' : '关闭'})`,
          `- 裁剪次数: ${snap.prunedCount}，摘要压缩次数: ${snap.compactionCount}`,
        ].join('\n');
        return {
          ok: true, status: 200, command: '/context', summary: text, text,
          data: {
            model: snap.model, protocol: snap.protocol, context_window: snap.contextWindow, used_tokens: usedTokens,
            estimated_tokens: snap.estimatedTokens, real_input_tokens: snap.realInputTokens, percentage: pct,
            active_tools: snap.tools.active.length, total_authorized_tools: snap.tools.totalAuthorized,
            compaction_count: snap.compactionCount, pruned_count: snap.prunedCount,
          },
        };
      },
    },
    {
      name: '/cost',
      description: '查看当前会话或回合的 Token 分项与费用汇总',
      readOnly: true,
      execute(ctx) {
        const snap = ctx.getRuntimeSummary();
        const costText = snap.usage.estimatedCostUsd !== null ? `$${snap.usage.estimatedCostUsd.toFixed(6)}` : '未知（以平台账单为准）';
        const text = [
          `用量汇总 (${snap.model})`,
          `- Input: ${snap.usage.input} | Output: ${snap.usage.output}`,
          `- Cache Read: ${snap.usage.cacheRead} | Cache Write: ${snap.usage.cacheWrite}`,
          `- Total Tokens: ${snap.usage.totalTokens}`,
          `- 估算费用: ${costText}`,
        ].join('\n');
        return {
          ok: true, status: 200, command: '/cost', summary: text, text,
          data: {
            model: snap.model, input_tokens: snap.usage.input, output_tokens: snap.usage.output,
            cache_read_tokens: snap.usage.cacheRead, cache_write_tokens: snap.usage.cacheWrite,
            total_tokens: snap.usage.totalTokens, estimated_cost_usd: snap.usage.estimatedCostUsd,
          },
        };
      },
    },
    {
      name: '/tools',
      description: '查看当前权限范围内已声明与按需可发现工具列表',
      readOnly: true,
      execute(ctx) {
        const snap = ctx.getRuntimeSummary();
        const text = [
          `授权工具清单 (共 ${snap.tools.totalAuthorized} 项，ToolSearch: ${snap.tools.toolSearchEnabled ? '开启' : '关闭'})`,
          `- 已加载 (${snap.tools.active.length}): ${snap.tools.active.join(', ') || '(无)'}`,
          `- 延迟可发现 (${snap.tools.deferred.length}): ${snap.tools.deferred.join(', ') || '(无)'}`,
        ].join('\n');
        return {
          ok: true, status: 200, command: '/tools', summary: text, text,
          data: { tool_search_enabled: snap.tools.toolSearchEnabled, total_authorized: snap.tools.totalAuthorized, active: [...snap.tools.active], deferred: [...snap.tools.deferred] },
        };
      },
    },
    {
      name: '/compact',
      description: '手动触发上下文摘要压缩（受当前预算与模型链约束）',
      readOnly: false,
      async execute(ctx) {
        if (!ctx.triggerManualCompact) return { ok: false, status: 409, command: '/compact', error: '当前会话无可供压缩的历史上下文' };
        const res = await ctx.triggerManualCompact(ctx.signal);
        if (res.error) return { ok: false, status: 409, command: '/compact', error: res.error };
        const saved = Math.max(0, res.preTokens - res.postTokens);
        const text = res.compacted
          ? `已完成手动上下文压缩（模型: ${res.modelUsed}）：${res.preTokens} -> ${res.postTokens} tokens（节省 ${saved} tokens）。`
          : `当前上下文无需压缩（估算 ${res.preTokens} tokens）。`;
        return {
          ok: true, status: 200, command: '/compact', summary: text, text,
          data: { compacted: res.compacted, pre_tokens: res.preTokens, post_tokens: res.postTokens, saved_tokens: saved, model_used: res.modelUsed, ...(res.summaryPreview ? { summary_preview: res.summaryPreview } : {}) },
        };
      },
    },
  ];
}

export function buildP2CommandDefinitions(): SlashCommandDefinition[] {
  return [
    {
      name: '/agents',
      description: '查看当前会话已授权的内置与管理员声明式只读专家清单',
      readOnly: true,
      execute(rawCtx) {
        const ctx = rawCtx as ExtendedSlashCommandContext;
        const info = ctx.getAuthorizedExperts?.() ?? { enabled: false, specs: undefined };
        return formatAuthorizedExpertsCommandResult(info.specs, info.enabled);
      },
    },
    {
      name: '/review',
      description: '在干净只读上下文中复核最新回复或指定草稿的证据引用、时效与样本范围',
      readOnly: true,
      async execute(rawCtx) {
        const ctx = rawCtx as ExtendedSlashCommandContext;
        if (!ctx.triggerEvidenceReview) {
          return { ok: false, status: 409, command: '/review', error: '当前会话未启用证据复核器' };
        }
        const review = await ctx.triggerEvidenceReview(ctx.args?.trim() || undefined, ctx.signal);
        return formatEvidenceReviewCommandResult(review);
      },
    },
    {
      name: '/memory',
      description: '在知微台查看本人的记忆摘要与设置',
      readOnly: true,
      execute() {
        // Only Go can bind the live user, session and policy. Old sidecar callers get no invented counts.
        const text = '记忆摘要暂不可用，请在知微台的「记忆与经验」中查看。';
        return { ok: true, status: 200, command: '/memory', summary: text, text, data: { available: false } };
      },
    },
  ];
}

export async function executeIdleSessionCommand(opts: {
  sessionId: string;
  req: SessionCommandRequest;
  sessionStore: SessionStore;
  streamFnFactory?: (args: {
    req: ChatRequest;
    apiKey: string;
    maxRetries: number;
    role: 'main' | 'sub';
    thinkingDisplay: 'summarized' | 'omitted';
    clock: () => number;
  }) => StreamFn;
  now: () => number;
  signal?: AbortSignal;
  fetchFn?: typeof fetch;
}): Promise<SessionCommandResult> {
  const { sessionId, req, sessionStore, now, signal } = opts;
  const eff = effectiveSettings();
  const effectiveUserId = req.user_id?.trim() || req.execution_scope?.user_id?.trim() || undefined;
  const sdkSessionId = req.sdk_session_id?.trim() || '';
  let prevEntries: PiSessionEntry[] = [];
  if (sdkSessionId) {
    try {
      prevEntries = await sessionStore.listEntries(sdkSessionId, effectiveUserId, {
        activeLeafEntryId: req.active_leaf_entry_id,
        branched: req.branched,
      });
    } catch {
      return { ok: false, status: 409, command: req.command, error: '读取会话历史失败，请刷新后重试' };
    }
  }
  const visibleEntries = projectMemoryHistory(prevEntries);
  const messages: AgentMessage[] = visibleEntries
    .filter((e) => e.entry_type === 'message' && e.payload && !isSyntheticToolSystemPayload(e.payload))
    .map((e) => restoreAgentMessageFromPayload(e.payload) as AgentMessage);

  let inSum = 0, outSum = 0, crSum = 0, cwSum = 0;
  for (const m of messages) {
    const u = (m as { role?: string; usage?: { input?: number; output?: number; cacheRead?: number; cacheWrite?: number } }).usage;
    if (m.role === 'assistant' && u) {
      inSum += u.input ?? 0; outSum += u.output ?? 0; crSum += u.cacheRead ?? 0; cwSum += u.cacheWrite ?? 0;
    }
  }

  // Context uses the live summary and tail. Cost and evidence still need full history.
  const tracker = createCompactionTracker(visibleEntries);
  const est = estimateCalibratedContextTokens(tracker.restoreContext(messages));
  const modelInfo = req.model_info ?? req.credentials;
  const contextWindow = modelInfo?.context_window ?? 128_000;
  const modelName = modelInfo?.model || '__kubea_main__';
  const protocol = modelInfo?.api_protocol ?? 'anthropic-messages';
  const toolSearchEnabled =
    req.plugin_snapshot?.['tool-search']?.enabled !== undefined
      ? Boolean(req.plugin_snapshot['tool-search'].enabled)
      : eff.enableToolSearch;
  const authorizedTools = filterMcpAllowedTools(req.execution_scope?.allowed_mcp_tools ?? [], req.execution_scope);

  const buildStreamForRole = (role: 'main' | 'sub') => {
    const usingRouter = Boolean(req.llm_router_url?.trim() && req.llm_router_token?.trim());
    const baseUrl = usingRouter ? req.llm_router_url!.trim() : (req.credentials?.base_url ?? '');
    const apiKey = usingRouter ? req.llm_router_token!.trim() : (req.credentials?.api_key ?? '');
    if (!baseUrl || !apiKey) return null;
    const model = buildPiModel({
      apiProtocol: role === 'sub' ? (req.subagent_config?.api_protocol ?? req.credentials?.api_protocol) : req.credentials?.api_protocol,
      baseUrl,
      modelName: role === 'sub' ? (req.subagent_config?.model_label ?? req.credentials?.model) : req.credentials?.model,
      contextWindow: role === 'sub'
        ? resolveSubagentContextWindow({ ...req.credentials, context_window: contextWindow }, req.subagent_config)
        : contextWindow,
      usingLlmRouter: usingRouter,
      role,
      authStyle: req.credentials?.auth_style,
      apiKey,
    });
    const streamFn = opts.streamFnFactory
      ? opts.streamFnFactory({ req: { message: req.command, ...req }, apiKey, maxRetries: eff.maxRetries, role, thinkingDisplay: 'omitted', clock: now })
      : createProtocolStreamFn({ apiKey, maxRetries: eff.maxRetries, thinkingDisplay: 'omitted', clock: now });
    return { model, streamFn };
  };

  const registry = new TurnCommandRegistry();
  for (const def of [...buildP1CommandDefinitions(), ...buildP2CommandDefinitions(), ...buildP3CommandDefinitions()]) {
    registry.register('commands', def);
  }
  registry.freeze();

  let workspaceCwd = '';
  if (req.workspace_id) {
    try { workspaceCwd = resolveUserWorkspacePath(config.workspaceBase, req.workspace_id, effectiveUserId, { allowLegacyRoot: false }); } catch { workspaceCwd = ''; }
  }
  const p3Handlers = createP3CommandHandlers({
    sessionId, userId: effectiveUserId, workspaceCwd, workspaceBase: config.workspaceBase, activeLeafEntryId: req.active_leaf_entry_id,
    getEntries: () => prevEntries, bffUrl: config.kubeaBffUrl, sidecarToken: config.token, notifyBff: sessionStore.mode === 'remote', fetchFn: opts.fetchFn,
  });

  const extendedCtx: ExtendedSlashCommandContext = {
    sessionId,
    userId: effectiveUserId,
    command: req.command,
    args: req.args ?? '',
    signal,
    p3: p3Handlers,
    getRuntimeSummary: () => ({
      sessionId, model: modelName, protocol, contextWindow,
      estimatedTokens: est.tokens, realInputTokens: est.realInputTokens,
      usage: { input: inSum, output: outSum, cacheRead: crSum, cacheWrite: cwSum, totalTokens: inSum + outSum + crSum + cwSum, estimatedCostUsd: null },
      tools: { active: authorizedTools, deferred: [], totalAuthorized: authorizedTools.length, toolSearchEnabled },
      compactionCount: prevEntries.filter((e) => e.entry_type === 'compaction').length,
      prunedCount: 0,
    }),
    getAuthorizedExperts: () => {
      const enabled = req.subagent_config?.enabled !== false && req.plugin_snapshot?.['expert-registry']?.enabled !== false;
      const cfgDir = typeof req.plugin_snapshot?.['expert-registry']?.config?.experts_dir === 'string'
        ? req.plugin_snapshot['expert-registry'].config.experts_dir
        : undefined;
      const built = buildExpertSpecs({
        scope: req.execution_scope,
        k8sMcpEnabled: eff.k8sMcpEnabled,
        subagentConfig: req.subagent_config,
        includeExtendedBuiltins: enabled,
        loadAdminExperts: enabled,
        expertsDir: cfgDir,
        claudeConfigDir: getBaseClaudeConfigDir(),
      });
      return { enabled: Boolean(enabled && built.specs), specs: built.specs };
    },
    triggerEvidenceReview:
      req.plugin_snapshot?.['evidence-verifier']?.enabled === false
        ? undefined
        : async (draftOverride, cmdSig) => {
            const candidateText = draftOverride?.trim() || extractLatestAssistantDraft(messages);
            // Without a separate submodel the router maps both roles to the same model.
            const subPair = req.subagent_config?.enabled ? buildStreamForRole('sub') : null;
            const mainPair = buildStreamForRole('main');
            return runEvidenceVerifierPass({
              candidateText,
              targetKind: 'manual_review',
              evidence: extractStructuredEvidenceFromMessages(messages),
              sessionId,
              turnId: req.request_id?.trim() || `idle-${now()}`,
              ownerUserId: effectiveUserId,
              subModel: subPair?.model,
              subStreamFn: subPair?.streamFn,
              mainModel: mainPair?.model,
              mainStreamFn: mainPair?.streamFn,
              mandatory: false,
              signal: cmdSig,
              bffUrl: config.kubeaBffUrl,
              sidecarToken: config.token,
              fetchFn: opts.fetchFn,
              now,
            });
          },
    triggerManualCompact: async (cmdSig) => {
      if (messages.length < 2) return { compacted: false, preTokens: est.tokens, postTokens: est.tokens, modelUsed: 'none' };
      const pair = buildStreamForRole('main');
      const mainSummarize = pair ? createSummarizer(pair.streamFn, pair.model, 23_000) : undefined;
      let usedModel = 'deterministic', boundaryPre = est.tokens, boundaryPost = est.tokens;
      const compactedOut = await tracker.transform(messages, {
        contextWindow, mainSummarize, force: true,
        onCompactBoundary: (meta) => { boundaryPre = meta.pre_tokens; boundaryPost = meta.post_tokens; if (meta.model_used) usedModel = meta.model_used; },
      }, cmdSig);
      const pending = tracker.pending;
      cmdSig?.throwIfAborted();
      if (pending && sdkSessionId) {
        const lastSeq = prevEntries.length > 0 ? prevEntries[prevEntries.length - 1].seq : 0;
        const lastId = prevEntries.length > 0 ? prevEntries[prevEntries.length - 1].entry_id : '';
        await sessionStore.appendEntries(sdkSessionId, effectiveUserId, [{
          session_id: sdkSessionId, user_id: effectiveUserId ?? '', entry_id: `ent-${randomUUID().slice(0, 12)}`,
          parent_id: lastId, seq: lastSeq + 1, entry_type: 'compaction', payload: pending, created_at: new Date(now()).toISOString(),
        }]);
      }
      const summaryContent = pending && typeof (pending.message as { content?: unknown }).content === 'string'
        ? String((pending.message as { content?: unknown }).content) : undefined;
      return {
        compacted: Boolean(pending), preTokens: pending ? boundaryPre : est.tokens,
        postTokens: pending ? boundaryPost : estimateCalibratedContextTokens(compactedOut).tokens,
        modelUsed: pending ? usedModel : 'none', summaryPreview: summaryContent?.slice(0, 400),
      };
    },
  };
  return registry.execute(req.command, extendedCtx);
}

export function createCommandsPluginFactory(): KubeaPluginFactory {
  return {
    manifest: COMMANDS_MANIFEST,
    create(): KubeaPlugin {
      return {
        manifest: COMMANDS_MANIFEST,
        setup(api) {
          for (const def of [...buildP1CommandDefinitions(), ...buildP2CommandDefinitions(), ...buildP3CommandDefinitions()]) {
            api.commands.registerCommand(def);
          }
        },
      };
    },
  };
}

export { COMMANDS_MANIFEST };
