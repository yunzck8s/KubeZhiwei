import type { StreamFn } from '@earendil-works/pi-agent-core';
import {
  createAssistantMessageEventStream,
  type Api,
  type AssistantMessageEvent,
  type Model,
  type ProviderResponse,
  type SimpleStreamOptions,
  type TranscriptContext,
} from '@earendil-works/pi-ai';
import type { KubeaPlugin, KubeaPluginFactory } from '../../extensions/api.ts';
import { readHttpStatus } from '../../harness/pi/models.ts';
import type { SessionCommandResult, SubagentTaskRecord } from '../../harness/types.ts';
import { validateSubagentToolCall, type SubagentToolValidationResult } from '../../subagents.ts';
import {
  DEFAULT_SUBAGENT_RESUME_TTL_MS,
  MAX_DAG_NODES,
  SubagentManagedStore,
  executeDagBatch,
  sanitizeSubagentMessages,
  validateDagTasks,
  type DagNodeOutcome,
  type DagTaskSpec,
  type StoredSubagentTranscript,
  type WhiteboardEntry,
} from './dagExecutor.ts';
import {
  EVIDENCE_VERIFIER_TOOLS,
  MAX_EXPERT_TURNS,
  WORKSPACE_ANALYST_TOOLS,
  buildExpertSpecs,
  intersectSpecialistTools,
  loadAdminDeclarativeExperts,
  parseDeclarativeExpertMarkdown,
  resolveAdminExpertsDir,
  type BuildExpertSpecsOptions,
  type ExpertLoadError,
  type ExpertSpec,
  type ParsedExpertDefinition,
} from './loader.ts';
import { EXPERT_REGISTRY_MANIFEST } from './manifest.ts';

function readHeaderCI(headers: Record<string, string> | undefined, name: string): string | undefined {
  if (!headers) return undefined;
  const target = name.toLowerCase();
  for (const [k, v] of Object.entries(headers)) {
    if (k.toLowerCase() === target) return v;
  }
  return undefined;
}

/**
 * Re-encode message context cleanly for cross-protocol fallback (strips provider-specific thinking blocks,
 * thought/text signatures, failed assistant messages, and unpaired tool results).
 */
export function reencodeContextForModel(context: TranscriptContext, targetModel: Model<Api>): TranscriptContext {
  const knownCallIds = new Set<string>();
  const messages: TranscriptContext['messages'] = [];
  for (const raw of context.messages) {
    const m = raw as { role?: string; content?: unknown; toolCallId?: string; stopReason?: string };
    if (m.role === 'system') {
      messages.push(raw);
      continue;
    }
    if (m.role === 'assistant') {
      if (m.stopReason === 'error') continue;
      if (Array.isArray(m.content)) {
        const blocks: unknown[] = [];
        for (const rawBlock of m.content as Array<Record<string, unknown>>) {
          if (rawBlock?.type === 'thinking') continue;
          const b = { ...rawBlock };
          delete b.thinkingSignature;
          delete b.textSignature;
          delete b.thoughtSignature;
          if (b.type === 'toolCall' && typeof b.id === 'string') knownCallIds.add(b.id);
          blocks.push(b);
        }
        messages.push({ ...raw, api: targetModel.api, provider: targetModel.provider, model: targetModel.id, content: blocks } as typeof raw);
      } else {
        messages.push(raw);
      }
      continue;
    }
    if (m.role === 'toolResult') {
      if (m.toolCallId && knownCallIds.has(m.toolCallId)) messages.push(raw);
      continue;
    }
    messages.push(raw);
  }
  return { ...context, messages };
}

export function isProtocolMismatchFallbackSignal(info: {
  httpStatus?: number;
  responseHeaders?: Record<string, string>;
  errorCode?: string;
  errorMessage?: string;
}): boolean {
  const msg = (info.errorMessage ?? '').toLowerCase();
  const code = (info.errorCode ?? '').toLowerCase();
  if (
    code === 'platform_auth_denied' ||
    code === 'permission_denied' ||
    code === 'mcp_forbidden' ||
    code === 'total_budget_exhausted' ||
    code === 'budget_exhausted' ||
    /platform_auth_denied|total_budget_exhausted|mcp_forbidden/.test(msg)
  ) {
    return false;
  }
  const okStatus = info.httpStatus === undefined || info.httpStatus === 424 || info.httpStatus === 503;
  if (!okStatus) return false;
  if (readHeaderCI(info.responseHeaders, 'x-kubea-fallback')?.trim().toLowerCase() === 'protocol_mismatch_fallback') return true;
  if (code === 'protocol_mismatch_fallback' || msg.includes('protocol_mismatch_fallback')) return true;
  return false;
}

export interface SubagentFallbackStreamOptions {
  taskId: string;
  subModel: Model<Api>;
  subStreamFn: StreamFn;
  mainModel?: Model<Api>;
  mainStreamFn?: StreamFn;
  isBudgetExhausted?: () => boolean;
  onFallback?: (info: { fromModel: string; fromProtocol: string; toModel: string; toProtocol: string; reason: string }) => void;
}

/**
 * Wrap a subagent StreamFn to inject `X-Kubea-Subagent-Task-Id` on every request and retry AT MOST ONCE
 * on `mainModel + mainStreamFn` upon Go's `protocol_mismatch_fallback` when zero visible output or tool
 * side-effects occurred on that request.
 */
export function createFallbackAwareSubagentStreamFn(opts: SubagentFallbackStreamOptions): StreamFn {
  let fallbackUsed = false;

  return (model, context, streamOptions) => {
    const outer = createAssistantMessageEventStream();
    const withTaskHeader = (baseOpts?: SimpleStreamOptions, targetModel?: Model<Api>): SimpleStreamOptions => ({
      ...baseOpts,
      ...(targetModel && targetModel.api !== 'anthropic-messages' ? { thinkingBudgets: undefined } : {}),
      headers: { ...(baseOpts?.headers ?? {}), 'X-Kubea-Subagent-Task-Id': opts.taskId },
    });

    const run = async () => {
      if (fallbackUsed && opts.mainModel && opts.mainStreamFn) {
        const cleanCtx = reencodeContextForModel(context, opts.mainModel);
        const mainStream = await opts.mainStreamFn(opts.mainModel, cleanCtx, withTaskHeader(streamOptions, opts.mainModel));
        for await (const ev of mainStream) outer.push(ev);
        outer.end();
        return;
      }

      let lastStatus: number | undefined;
      let lastHeaders: Record<string, string> | undefined;
      const attemptOpts: SimpleStreamOptions = {
        ...withTaskHeader(streamOptions),
        onResponse: async (resp: ProviderResponse, m: Model<Api>) => {
          lastStatus = resp?.status;
          lastHeaders = resp?.headers;
          await streamOptions?.onResponse?.(resp, m);
        },
      };

      let emittedVisibleOrTool = false;
      let bufferedStart: AssistantMessageEvent | null = null;
      const flushStart = () => {
        if (bufferedStart) {
          outer.push(bufferedStart);
          bufferedStart = null;
        }
      };

      const tryFallback = async (errInfo: {
        httpStatus?: number;
        headers?: Record<string, string>;
        errorCode?: string;
        errorMessage?: string;
      }): Promise<boolean> => {
        if (fallbackUsed || emittedVisibleOrTool || !opts.mainModel || !opts.mainStreamFn || opts.isBudgetExhausted?.()) {
          return false;
        }
        if (
          !isProtocolMismatchFallbackSignal({
            httpStatus: errInfo.httpStatus ?? lastStatus,
            responseHeaders: errInfo.headers ?? lastHeaders,
            errorCode: errInfo.errorCode,
            errorMessage: errInfo.errorMessage,
          })
        ) {
          return false;
        }
        fallbackUsed = true;
        opts.onFallback?.({
          fromModel: opts.subModel.name,
          fromProtocol: opts.subModel.api,
          toModel: opts.mainModel.name,
          toProtocol: opts.mainModel.api,
          reason: 'protocol_mismatch_fallback',
        });
        const cleanCtx = reencodeContextForModel(context, opts.mainModel);
        const fbStream = await opts.mainStreamFn(opts.mainModel, cleanCtx, withTaskHeader(streamOptions, opts.mainModel));
        for await (const ev of fbStream) outer.push(ev);
        outer.end();
        return true;
      };

      try {
        const inner = await opts.subStreamFn(model, context, attemptOpts);
        for await (const ev of inner) {
          if (ev.type === 'start') {
            bufferedStart = ev;
            continue;
          }
          if (ev.type === 'error') {
            const errObj = ev.error as unknown as { errorMessage?: string; code?: string; headers?: Record<string, string> };
            if (await tryFallback({ httpStatus: readHttpStatus(ev.error), headers: errObj?.headers, errorCode: errObj?.code, errorMessage: errObj?.errorMessage })) {
              return;
            }
            flushStart();
            outer.push(ev);
            outer.end();
            return;
          }
          if ((ev.type === 'text_delta' && Boolean(ev.delta)) || ev.type === 'toolcall_start' || ev.type === 'toolcall_delta' || ev.type === 'toolcall_end') {
            emittedVisibleOrTool = true;
          }
          flushStart();
          outer.push(ev);
        }
        flushStart();
        outer.end();
      } catch (err) {
        const rec = err as { code?: string; headers?: Record<string, string> };
        const errMsg = err instanceof Error ? err.message : String(err);
        if (await tryFallback({ httpStatus: readHttpStatus(err), headers: rec?.headers, errorCode: rec?.code, errorMessage: errMsg })) {
          return;
        }
        flushStart();
        outer.push({
          type: 'error',
          reason: 'error',
          error: {
            role: 'assistant',
            content: [],
            api: model.api,
            provider: model.provider,
            model: model.id,
            usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
            stopReason: 'error',
            errorMessage: errMsg,
            timestamp: Date.now(),
          },
        });
        outer.end();
      }
    };

    void run();
    return outer;
  };
}

export function createExpertRegistryPluginFactory(): KubeaPluginFactory {
  return {
    manifest: EXPERT_REGISTRY_MANIFEST,
    create(): KubeaPlugin {
      return {
        manifest: EXPERT_REGISTRY_MANIFEST,
        setup(api) {
          api.storage.setState('initialized', true);
          api.events.emitPluginEvent('expert_registry_ready', {
            max_dag_nodes: typeof api.config.max_dag_nodes === 'number' ? api.config.max_dag_nodes : MAX_DAG_NODES,
            max_concurrent:
              typeof api.config.max_concurrent_experts === 'number'
                ? api.config.max_concurrent_experts
                : typeof api.config.max_concurrent === 'number'
                  ? api.config.max_concurrent
                  : 3,
          });
        },
      };
    },
  };
}

export function validateSubagentOrDagCall(
  toolName: string,
  input: Record<string, unknown> | undefined,
  opts: { agentId?: string; allowedAgents?: Record<string, unknown>; subagentsDisabled?: boolean },
): SubagentToolValidationResult {
  if ((toolName === 'Agent' || toolName === 'Task') && Array.isArray(input?.tasks)) {
    if (opts.agentId?.trim()) return { allowed: false, reason: `子代理禁止递归调用 ${toolName}` };
    if (opts.subagentsDisabled) return { allowed: false, reason: '当前设置已禁用子代理（subagent_enabled=false）' };
    const allowedMap = opts.allowedAgents;
    const allowedNames = allowedMap ? Object.keys(allowedMap) : [];
    if (allowedNames.length === 0) return { allowed: false, reason: '当前会话未开放任何可用子代理' };
    if (input.tasks.length === 0 || input.tasks.length > MAX_DAG_NODES) {
      return { allowed: false, reason: `DAG 节点数必须在 1..${MAX_DAG_NODES} 之间` };
    }
    for (const rawTask of input.tasks) {
      const task = rawTask as Record<string, unknown> | null | undefined;
      if (!task || typeof task !== 'object') return { allowed: false, reason: 'DAG 任务项格式无效' };
      if (task.isolation === 'remote') return { allowed: false, reason: '只读调查子代理仅支持本地前台运行，请移除 remote 隔离参数' };
      const role = typeof task.subagent_type === 'string' ? task.subagent_type.trim() : '';
      if (!role || role === 'general-purpose' || !Object.prototype.hasOwnProperty.call(allowedMap, role)) {
        return { allowed: false, reason: `仅允许调用已注册的只读调查子代理: ${allowedNames.join(', ')}` };
      }
    }
    if (Object.prototype.hasOwnProperty.call(input, 'run_in_background')) {
      const { run_in_background: _ignored, ...rest } = input;
      return { allowed: true, updatedInput: rest };
    }
    return { allowed: true };
  }
  return validateSubagentToolCall(toolName, input, opts);
}

export async function persistSubagentTaskToGo(opts: {
  bffUrl?: string;
  sidecarToken?: string;
  mcpScopeToken?: string;
  record: SubagentTaskRecord;
  fetchFn?: typeof fetch;
}): Promise<boolean> {
  const base = (opts.bffUrl ?? '').trim().replace(/\/+$/, '');
  if (!base) return false;
  const scopeTok = opts.mcpScopeToken?.trim() ?? '';
  try {
    const res = await (opts.fetchFn ?? globalThis.fetch)(`${base}/api/agent/internal/subagent-tasks`, {
      method: 'POST',
      headers: {
        'content-type': 'application/json',
        ...(opts.sidecarToken ? { authorization: `Bearer ${opts.sidecarToken}` } : {}),
        ...(scopeTok ? { 'X-Kubea-MCP-Scope': scopeTok } : {}),
      },
      body: JSON.stringify(opts.record),
      signal: AbortSignal.timeout(4000),
    });
    return res.ok;
  } catch {
    return false;
  }
}

export function formatAuthorizedExpertsCommandResult(
  specs: Readonly<Record<string, ExpertSpec>> | undefined,
  enabled: boolean,
): SessionCommandResult {
  const list = specs ? Object.values(specs).sort((a, b) => a.name.localeCompare(b.name)) : [];
  const agents = list.map((s) => ({
    name: s.name,
    description: s.description,
    max_turns: s.maxTurns,
    tool_count: s.tools.length,
    tools: [...s.tools],
    source: s.source,
    status: enabled ? 'authorized' : 'disabled',
  }));
  const lines = [
    `已授权只读专家清单 (状态: ${enabled ? '已启用' : '已禁用'}，共 ${agents.length} 个)`,
    ...agents.map((a) => `- ${a.name} [${a.source}] (tools: ${a.tool_count}, maxTurns: ${a.max_turns}): ${a.description}`),
  ];
  if (agents.length === 0) lines.push('- (当前权限作用域或配置下无可用只读专家)');
  const text = lines.join('\n');
  return { ok: true, status: 200, command: '/agents', summary: text, text, data: { enabled, count: agents.length, agents } };
}

export {
  EXPERT_REGISTRY_MANIFEST,
  WORKSPACE_ANALYST_TOOLS,
  EVIDENCE_VERIFIER_TOOLS,
  MAX_EXPERT_TURNS,
  MAX_DAG_NODES,
  DEFAULT_SUBAGENT_RESUME_TTL_MS,
  SubagentManagedStore,
  buildExpertSpecs,
  intersectSpecialistTools,
  resolveAdminExpertsDir,
  parseDeclarativeExpertMarkdown,
  loadAdminDeclarativeExperts,
  validateDagTasks,
  executeDagBatch,
  sanitizeSubagentMessages,
  type BuildExpertSpecsOptions,
  type ExpertSpec,
  type ExpertLoadError,
  type ParsedExpertDefinition,
  type DagTaskSpec,
  type DagNodeOutcome,
  type StoredSubagentTranscript,
  type WhiteboardEntry,
};
