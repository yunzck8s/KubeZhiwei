import { randomUUID } from 'node:crypto';
import type { StreamFn } from '@earendil-works/pi-agent-core';
import { streamSimple as streamAnthropic } from '@earendil-works/pi-ai/api/anthropic-messages';
import { streamSimple as streamGoogle } from '@earendil-works/pi-ai/api/google-generative-ai';
import { streamSimple as streamOpenAICompletions } from '@earendil-works/pi-ai/api/openai-completions';
import { streamSimple as streamOpenAIResponses } from '@earendil-works/pi-ai/api/openai-responses';
import type {
  Api,
  AssistantMessage,
  AssistantMessageEvent,
  AssistantMessageEventStream,
  Model,
  ProviderHeaders,
  SimpleStreamOptions,
  ThinkingBudgets,
} from '@earendil-works/pi-ai';
import {
  MAX_THINKING_BUDGET_TOKENS,
  MIN_THINKING_BUDGET_TOKENS,
  THINKING_BUDGET_BY_EFFORT,
  clampThinkingBudgetTokens,
  getAnthropicModelCapability,
  isNativeClaudeModel,
  requiresKimiThinking,
  resolveThinkingConfig,
  supportsAdaptiveThinking,
  type EffortLevel,
} from '../../thinking.ts';
import { LLM_ROUTER_MAIN_MODEL, LLM_ROUTER_SUBAGENT_MODEL } from '../../userConfigDir.ts';
import type { ApiProtocol } from '../types.ts';
import { contextHasImages, stripContextImagesForFallback, wrapStreamWithVisionFallback } from './visionFallback.ts';
import { rejectedImageHashes } from './imageReplay.ts';

export const DEFAULT_CONTEXT_WINDOW = 128_000;
export const DEFAULT_MAX_TOKENS = 8192;
export const ADAPTIVE_DEFAULT_MAX_TOKENS = 16_384;
export const ADAPTIVE_MAX_EFFORT_MAX_TOKENS = 32_768;
export const NON_ANTHROPIC_DEFAULT_MAX_TOKENS = 16_384;
export const NON_ANTHROPIC_MAX_EFFORT_MAX_TOKENS = 32_768;
export const CLASSIC_MAX_EFFORT_BUDGET = 24_576;
export const SMALL_WINDOW_DISABLE_THINKING_MAX_TOKENS = 2048;
export const MIN_ANSWER_RESERVE_TOKENS = 1024;

/**
 * Resolve subagent context window without silently inheriting a huge main-model window
 * when an independent submodel differs from the main model and omits `context_window`.
 */
export function resolveSubagentContextWindow(
  main?: { model?: string; api_protocol?: string; context_window?: number },
  sub?: { model_label?: string; api_protocol?: string; context_window?: number },
): number | undefined {
  if (typeof sub?.context_window === 'number' && Number.isFinite(sub.context_window) && sub.context_window > 0) {
    return Math.round(sub.context_window);
  }
  const mainModel = main?.model?.trim().toLowerCase() ?? '';
  const subModel = sub?.model_label?.trim().toLowerCase() ?? '';
  const mainProto = main?.api_protocol?.trim().toLowerCase() ?? '';
  const subProto = sub?.api_protocol?.trim().toLowerCase() ?? '';
  const differsByModel = Boolean(subModel && subModel !== mainModel);
  const differsByProto = Boolean(subProto && mainProto && subProto !== mainProto);
  if (differsByModel || differsByProto) {
    return DEFAULT_CONTEXT_WINDOW;
  }
  return main?.context_window;
}

export const HTTP_STATUS_SYMBOL = Symbol.for('kubea.pi.httpStatus');

export function attachHttpStatus(target: unknown, status: number): void {
  if (target && typeof target === 'object' && Number.isFinite(status) && status >= 100) {
    (target as Record<PropertyKey, unknown>)[HTTP_STATUS_SYMBOL] = Math.trunc(status);
  }
}

export function readHttpStatus(target: unknown): number | undefined {
  if (!target || typeof target !== 'object') return undefined;
  const obj = target as Record<PropertyKey, unknown>;
  const sym = obj[HTTP_STATUS_SYMBOL];
  if (typeof sym === 'number' && Number.isFinite(sym) && sym >= 100) return Math.trunc(sym);
  const prop = obj.status ?? obj.httpStatus ?? obj.http_status;
  if (typeof prop === 'number' && Number.isFinite(prop) && prop >= 100) return Math.trunc(prop);
  return undefined;
}

export function normalizeApiProtocol(raw?: string): ApiProtocol {
  switch (raw?.trim()) {
    case 'openai-completions':
    case 'openai-responses':
    case 'google-generative-ai':
    case 'anthropic-messages':
      return raw.trim() as ApiProtocol;
    default:
      return 'anthropic-messages';
  }
}

export interface BuildPiModelOptions {
  apiProtocol?: ApiProtocol | string;
  baseUrl?: string;
  modelName?: string;
  contextWindow?: number;
  maxTokens?: number;
  usingLlmRouter: boolean;
  role: 'main' | 'sub';
  reasoning?: boolean;
  supportsVision?: boolean;
  authStyle?: 'api_key' | 'auth_token';
  apiKey?: string;
  isNativeAnthropic?: boolean;
  effort?: EffortLevel;
  thinkingType?: 'adaptive' | 'enabled' | 'disabled';
  thinkingDisplay?: 'summarized' | 'omitted';
  thinkingBudgetTokens?: number;
}

function isAdaptiveAnthropic(opts: {
  api: ApiProtocol;
  modelName: string;
  baseUrl: string;
  isNativeAnthropic?: boolean;
  thinkingType?: 'adaptive' | 'enabled' | 'disabled';
}): boolean {
  if (opts.api !== 'anthropic-messages') return false;
  if (opts.thinkingType === 'enabled' || opts.thinkingType === 'disabled') return false;
  if (!isNativeClaudeModel(opts.modelName, opts.baseUrl, opts.isNativeAnthropic)) return false;
  return supportsAdaptiveThinking(opts.modelName);
}

/**
 * Construct a Pi Model descriptor routed through Go's AgentLLMRouter (or direct creds in tests).
 * Applies per-protocol capabilities strictly so Anthropic adaptive/budget settings never leak
 * into OpenAI or Google requests.
 * Sentinel IDs `__kubea_main__` / `__kubea_sub__` preserve Go router routing.
 */
export function buildPiModel(opts: BuildPiModelOptions): Model<Api> {
  const api = normalizeApiProtocol(opts.apiProtocol);
  const id = opts.usingLlmRouter
    ? (opts.role === 'sub' ? LLM_ROUTER_SUBAGENT_MODEL : LLM_ROUTER_MAIN_MODEL)
    : (opts.modelName?.trim() || (opts.role === 'sub' ? LLM_ROUTER_SUBAGENT_MODEL : LLM_ROUTER_MAIN_MODEL));
  const rawBaseUrl = (opts.baseUrl ?? '').trim().replace(/\/+$/, '');
  // Anthropic SDK appends /v1/messages; OpenAI and Google SDKs require versioned baseUrl.
  const version = api === 'google-generative-ai' ? '/v1beta' : '/v1';
  const baseUrl = opts.usingLlmRouter && api !== 'anthropic-messages'
    ? rawBaseUrl + version
    : rawBaseUrl;
  const contextWindow =
    typeof opts.contextWindow === 'number' && Number.isFinite(opts.contextWindow) && opts.contextWindow > 0
      ? Math.round(opts.contextWindow)
      : DEFAULT_CONTEXT_WINDOW;
  const effectiveModelName = opts.modelName?.trim() || id;
  const catalogCap = api === 'anthropic-messages' ? getAnthropicModelCapability(effectiveModelName) : undefined;
  const adaptive = isAdaptiveAnthropic({
    api,
    modelName: effectiveModelName,
    baseUrl: rawBaseUrl,
    isNativeAnthropic: opts.isNativeAnthropic,
    thinkingType: opts.thinkingType,
  });

  let defaultMaxTokens = DEFAULT_MAX_TOKENS;
  if (api === 'anthropic-messages') {
    if (adaptive) {
      defaultMaxTokens = opts.effort === 'max' ? ADAPTIVE_MAX_EFFORT_MAX_TOKENS : ADAPTIVE_DEFAULT_MAX_TOKENS;
    } else if (opts.thinkingType !== 'disabled') {
      const effortFallback =
        opts.effort === 'max'
          ? CLASSIC_MAX_EFFORT_BUDGET
          : THINKING_BUDGET_BY_EFFORT[opts.effort ?? 'high'] ?? THINKING_BUDGET_BY_EFFORT.high;
      const budgetCeiling = catalogCap?.maxTokens
        ? Math.min(MAX_THINKING_BUDGET_TOKENS, Math.max(MIN_THINKING_BUDGET_TOKENS, catalogCap.maxTokens - MIN_ANSWER_RESERVE_TOKENS))
        : MAX_THINKING_BUDGET_TOKENS;
      const budget = clampThinkingBudgetTokens(opts.thinkingBudgetTokens, effortFallback, budgetCeiling);
      defaultMaxTokens = Math.max(DEFAULT_MAX_TOKENS, budget + DEFAULT_MAX_TOKENS);
    }
    if (catalogCap?.maxTokens) {
      defaultMaxTokens = Math.min(defaultMaxTokens, catalogCap.maxTokens);
    }
  } else {
    defaultMaxTokens = opts.effort === 'max' ? NON_ANTHROPIC_MAX_EFFORT_MAX_TOKENS : NON_ANTHROPIC_DEFAULT_MAX_TOKENS;
  }

  const maxTokens =
    typeof opts.maxTokens === 'number' && Number.isFinite(opts.maxTokens) && opts.maxTokens > 0
      ? Math.min(Math.round(opts.maxTokens), contextWindow)
      : Math.min(defaultMaxTokens, contextWindow);

  const headers: Record<string, string> = {};
  if (api === 'anthropic-messages' && opts.authStyle === 'auth_token' && opts.apiKey) {
    headers.Authorization = `Bearer ${opts.apiKey}`;
  }

  const model: Record<string, unknown> = {
    id,
    name: effectiveModelName,
    api,
    provider: api === 'anthropic-messages' ? 'anthropic' : api === 'google-generative-ai' ? 'google' : 'openai',
    baseUrl,
    input: opts.supportsVision === false ? ['text'] : ['text', 'image'],
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
    contextWindow,
    maxTokens,
    reasoning: opts.reasoning ?? true,
    ...(Object.keys(headers).length > 0 ? { headers } : {}),
  };

  // Native adaptive Anthropic ONLY (endpoint native AND catalog forceAdaptiveThinking === true):
  // attach compat.forceAdaptiveThinking + catalog thinkingLevelMap.
  // Never attach thinkingLevelMap to OpenAI/Google or classic budget Anthropic models.
  if (adaptive) {
    model.compat = { forceAdaptiveThinking: true };
    if (catalogCap?.thinkingLevelMap && Object.keys(catalogCap.thinkingLevelMap).length > 0) {
      model.thinkingLevelMap = { ...catalogCap.thinkingLevelMap };
    }
  }

  return model as unknown as Model<Api>;
}

export interface ResolvedPiThinking {
  level: 'off' | EffortLevel;
  budgets: ThinkingBudgets | undefined;
  display: 'summarized' | 'omitted';
  isAdaptive: boolean;
}

export function resolvePiThinkingLevel(opts: {
  apiProtocol?: ApiProtocol | string;
  model: string;
  baseUrl: string;
  isNativeAnthropic?: boolean;
  effort?: EffortLevel;
  thinkingType?: 'adaptive' | 'enabled' | 'disabled';
  thinkingDisplay?: 'summarized' | 'omitted';
  thinkingBudgetTokens?: number;
}): ResolvedPiThinking {
  const api = normalizeApiProtocol(opts.apiProtocol);
  const display = opts.thinkingDisplay === 'omitted' ? 'omitted' : 'summarized';
  if (opts.thinkingType === 'disabled') {
    return { level: 'off', budgets: undefined, display, isAdaptive: false };
  }
  const effort: EffortLevel = opts.effort ?? 'high';

  // Non-Anthropic protocols must not inherit Anthropic thinking budgets or adaptive flags.
  if (api !== 'anthropic-messages') {
    return { level: effort, budgets: undefined, display, isAdaptive: false };
  }

  const resolved = resolveThinkingConfig({ ...opts, strictCatalog: true });
  if (resolved.type === 'disabled') {
    return { level: 'off', budgets: undefined, display, isAdaptive: false };
  }

  if (resolved.type === 'adaptive') {
    return { level: effort, budgets: undefined, display, isAdaptive: true };
  }

  // Classic budget Anthropic:
  // - Custom budget overrides all effective budget tiers ({ low: B, medium: B, high: B }) so low+6000 sends 6000,
  //   clamped into valid Anthropic bounds [1024, ceiling] so budget=1 is never sent.
  // - Default `max` maps to `budgets.high = 24576` because pi-ai clamps max/xhigh to high in budget mode.
  const hasCustomBudget =
    typeof opts.thinkingBudgetTokens === 'number' &&
    Number.isFinite(opts.thinkingBudgetTokens) &&
    opts.thinkingBudgetTokens > 0;
  if (hasCustomBudget) {
    const cap = getAnthropicModelCapability(opts.model);
    const ceiling = cap.maxTokens
      ? Math.min(MAX_THINKING_BUDGET_TOKENS, Math.max(MIN_THINKING_BUDGET_TOKENS, cap.maxTokens - MIN_ANSWER_RESERVE_TOKENS))
      : MAX_THINKING_BUDGET_TOKENS;
    const b = clampThinkingBudgetTokens(opts.thinkingBudgetTokens, THINKING_BUDGET_BY_EFFORT[effort] ?? THINKING_BUDGET_BY_EFFORT.high, ceiling);
    return {
      level: effort,
      budgets: { low: b, medium: b, high: b },
      display,
      isAdaptive: false,
    };
  }
  return {
    level: effort,
    budgets: {
      low: THINKING_BUDGET_BY_EFFORT.low,
      medium: THINKING_BUDGET_BY_EFFORT.medium,
      high: effort === 'max' ? CLASSIC_MAX_EFFORT_BUDGET : THINKING_BUDGET_BY_EFFORT.high,
    },
    display,
    isAdaptive: false,
  };
}

export const KUBEA_REQUEST_ID_HEADER = 'X-Kubea-Request-Id';

export function generateKubeaRequestId(prefix = 'req'): string {
  const safePrefix = prefix.replace(/[^a-zA-Z0-9_-]/g, '').slice(0, 24) || 'req';
  return `${safePrefix}-${randomUUID()}`;
}

export interface CreateProtocolStreamFnOptions {
  apiKey: string;
  maxRetries?: number;
  authStyle?: 'api_key' | 'auth_token';
  extraHeaders?: ProviderHeaders;
  thinkingDisplay?: 'summarized' | 'omitted';
  requestIdPrefix?: string;
  fetchFn?: typeof fetch;
  onRequestId?: (requestId: string) => void;
  clock?: () => number;
  onApiDuration?: (durationMs: number) => void;
  onHttpError?: (info: { status: number; message?: string }) => void;
  isVisionDowngraded?: () => boolean;
  onVisionDowngraded?: (info: { model: string; status?: number; reason: string; rejectedImageHashes: string[] }) => void;
}

function wrapEventStream(
  inner: AssistantMessageEventStream,
  hooks: {
    getLastHttpStatus: () => number | undefined;
    recordDuration: () => void;
    onHttpError?: (info: { status: number; message?: string }) => void;
  },
): AssistantMessageEventStream {
  let errorNotified = false;
  const annotateError = (msg: AssistantMessage | undefined) => {
    const status = hooks.getLastHttpStatus();
    if (msg && msg.stopReason === 'error' && status !== undefined && status >= 400) {
      attachHttpStatus(msg, status);
      if (!errorNotified) {
        errorNotified = true;
        hooks.onHttpError?.({ status, message: msg.errorMessage });
      }
    }
  };

  return {
    [Symbol.asyncIterator](): AsyncIterator<AssistantMessageEvent> {
      const it = inner[Symbol.asyncIterator]();
      return {
        async next() {
          try {
            const step = await it.next();
            if (step.done) {
              hooks.recordDuration();
              return step;
            }
            const ev = step.value;
            if (ev.type === 'done') {
              hooks.recordDuration();
            } else if (ev.type === 'error') {
              hooks.recordDuration();
              annotateError(ev.error);
            }
            return step;
          } catch (err) {
            hooks.recordDuration();
            const status = hooks.getLastHttpStatus();
            if (status !== undefined && status >= 400) {
              attachHttpStatus(err, status);
              if (!errorNotified) {
                errorNotified = true;
                hooks.onHttpError?.({ status, message: err instanceof Error ? err.message : String(err) });
              }
            }
            throw err;
          }
        },
        return: it.return ? (v?: unknown) => it.return!(v) : undefined,
        throw: it.throw ? (e?: unknown) => it.throw!(e) : undefined,
      };
    },
    async result(): Promise<AssistantMessage> {
      try {
        const res = await inner.result();
        hooks.recordDuration();
        annotateError(res);
        return res;
      } catch (err) {
        hooks.recordDuration();
        const status = hooks.getLastHttpStatus();
        if (status !== undefined && status >= 400) {
          attachHttpStatus(err, status);
          if (!errorNotified) {
            errorNotified = true;
            hooks.onHttpError?.({ status, message: err instanceof Error ? err.message : String(err) });
          }
        }
        throw err;
      }
    },
  } as unknown as AssistantMessageEventStream;
}

/**
 * Return a Pi StreamFn dispatching strictly to the matching `@earendil-works/pi-ai/api/*` subpath.
 * - Guards Anthropic small windows (`max_tokens <= 2048` disables thinking; otherwise clamps budget <= max_tokens - 1024).
 * - Applies `thinking.display = 'omitted'` (Anthropic) and `includeThoughts: false` (Google).
 * - For Google Router requests, passes `capModel` (`id = model.name`) into `streamGoogle` BEFORE message
 *   transformation so Gemini `textSignature`/`thoughtSignature` survive same-model resume and degrade safely
 *   on model switches or unknown provenance, then rewrites `params.model` back to the router sentinel in `onPayload`.
 * - Tracks per-request API duration (via injectable clock) and per-request isolated HTTP error status via `onResponse`.
 */
export function createProtocolStreamFn(opts: CreateProtocolStreamFnOptions): StreamFn {
  const clock = opts.clock ?? Date.now;
  return (model, context, streamOptions) => {
    const reqPrefix = opts.requestIdPrefix ?? 'req';
    let wireMessages: unknown;
    const dispatchOnce = (targetModel: Model<Api>, targetContext: typeof context, suppressHttpError: boolean) => {
      const initialRequestId = generateKubeaRequestId(reqPrefix);
      const mergedHeaders: ProviderHeaders = {
        ...(opts.extraHeaders ?? {}),
        ...(streamOptions?.headers ?? {}),
        [KUBEA_REQUEST_ID_HEADER]: initialRequestId,
      };
      if (targetModel.api === 'anthropic-messages' && opts.authStyle === 'auth_token' && opts.apiKey) {
        mergedHeaders.Authorization = `Bearer ${opts.apiKey}`;
        mergedHeaders['x-api-key'] = null;
      }

      // Generate a distinct X-Kubea-Request-Id on EVERY actual HTTP attempt (including internal retries,
      // vision-fallback retries, and concurrent subagent/verifier/classifier/compaction calls) so Go billing
      // deduplication is exact.
      let httpAttempt = 0;
      const perAttemptFetch: typeof fetch = (input, init) => {
        httpAttempt += 1;
        const attemptReqId = httpAttempt === 1 ? initialRequestId : generateKubeaRequestId(reqPrefix);
        opts.onRequestId?.(attemptReqId);
        const targetFetch = streamOptions?.fetch ?? opts.fetchFn ?? globalThis.fetch;
        const headers = new Headers(input instanceof Request ? input.headers : undefined);
        if (init?.headers) {
          new Headers(init.headers).forEach((v, k) => headers.set(k, v));
        }
        headers.set(KUBEA_REQUEST_ID_HEADER, attemptReqId);
        return targetFetch(input, { ...init, headers });
      };

      const reqStartedAt = clock();
      let durationRecorded = false;
      const recordDuration = () => {
        if (durationRecorded) return;
        durationRecorded = true;
        opts.onApiDuration?.(Math.max(0, clock() - reqStartedAt));
      };

      // Per-request isolated HTTP status (never shared across concurrent requests or stale across retries).
      let lastHttpStatus: number | undefined;
      let deferredHttpError: { status: number; message?: string } | null = null;
      let httpErrorFlushed = false;
      const flushHttpError = () => {
        if (httpErrorFlushed || !deferredHttpError) return;
        httpErrorFlushed = true;
        opts.onHttpError?.(deferredHttpError);
      };
      const userOnResponse = streamOptions?.onResponse;
      const wrappedOnResponse: SimpleStreamOptions['onResponse'] = async (resp, m) => {
        if (typeof resp?.status === 'number' && Number.isFinite(resp.status)) {
          lastHttpStatus = resp.status >= 400 ? Math.trunc(resp.status) : undefined;
        }
        await userOnResponse?.(resp, m);
      };

      // For Google through Go LLM Router, expose real model name during transformMessages/convertMessages
      // so Gemini model capability checks & thought/text signatures match accurately.
      const isGoogle = targetModel.api === 'google-generative-ai';
      const hasRealGoogleName = Boolean(isGoogle && targetModel.name && targetModel.name !== targetModel.id);
      const dispatchModel: Model<Api> = hasRealGoogleName
        ? ({ ...targetModel, id: targetModel.name } as Model<Api>)
        : targetModel;

      const userOnPayload = streamOptions?.onPayload;
      const wrappedOnPayload: SimpleStreamOptions['onPayload'] = async (rawParams, m) => {
        let params = rawParams;
        if (userOnPayload) {
          const replaced = await userOnPayload(params, m);
          if (replaced !== undefined) params = replaced;
        }
        if (!params || typeof params !== 'object') return params;
        const p = params as Record<string, unknown>;
        if (suppressHttpError) wireMessages = p.messages;

        if (targetModel.api === 'anthropic-messages') {
          const maxTokens = typeof p.max_tokens === 'number' && Number.isFinite(p.max_tokens) ? p.max_tokens : undefined;
          const thinking = p.thinking && typeof p.thinking === 'object'
            ? { ...(p.thinking as Record<string, unknown>) }
            : undefined;
          // The SDK explicitly disables thinking when a utility call omits effort.
          // K3.2 Flash rejects that payload. Let the provider apply its required mode.
          if ((maxTokens !== undefined && maxTokens <= SMALL_WINDOW_DISABLE_THINKING_MAX_TOKENS) ||
              (thinking?.type === 'disabled' && requiresKimiThinking(targetModel.name))) {
            delete p.thinking;
          } else if (thinking) {
            if (
              thinking.type === 'enabled' &&
              typeof thinking.budget_tokens === 'number'
            ) {
              const ceiling =
                maxTokens !== undefined
                  ? Math.min(
                      MAX_THINKING_BUDGET_TOKENS,
                      Math.max(MIN_ANSWER_RESERVE_TOKENS, maxTokens - MIN_ANSWER_RESERVE_TOKENS),
                    )
                  : MAX_THINKING_BUDGET_TOKENS;
              thinking.budget_tokens = clampThinkingBudgetTokens(
                thinking.budget_tokens,
                MIN_THINKING_BUDGET_TOKENS,
                ceiling,
              );
            }
            if (opts.thinkingDisplay === 'omitted') {
              thinking.display = 'omitted';
            }
            p.thinking = thinking;
          }
        } else if (isGoogle) {
          if (hasRealGoogleName) {
            p.model = targetModel.id;
          }
          if (
            opts.thinkingDisplay === 'omitted' &&
            p.config &&
            typeof p.config === 'object'
          ) {
            const cfg = { ...(p.config as Record<string, unknown>) };
            if (cfg.thinkingConfig && typeof cfg.thinkingConfig === 'object') {
              cfg.thinkingConfig = {
                ...(cfg.thinkingConfig as Record<string, unknown>),
                includeThoughts: false,
              };
            }
            p.config = cfg;
          }
        }
        return p;
      };

      const effectiveOpts: SimpleStreamOptions = {
        ...streamOptions,
        apiKey: streamOptions?.apiKey ?? opts.apiKey,
        ...(typeof opts.maxRetries === 'number' ? { maxRetries: opts.maxRetries } : {}),
        ...(Object.keys(mergedHeaders).length > 0 ? { headers: mergedHeaders } : {}),
        ...(targetModel.api !== 'anthropic-messages' ? { thinkingBudgets: undefined } : {}),
        fetch: perAttemptFetch,
        onPayload: wrappedOnPayload,
        onResponse: wrappedOnResponse,
      };

      const dispatch = (): AssistantMessageEventStream => {
        switch (targetModel.api) {
          case 'openai-completions':
            return streamOpenAICompletions(dispatchModel as Model<'openai-completions'>, targetContext, effectiveOpts);
          case 'openai-responses':
            return streamOpenAIResponses(dispatchModel as Model<'openai-responses'>, targetContext, effectiveOpts);
          case 'google-generative-ai':
            return streamGoogle(dispatchModel as Model<'google-generative-ai'>, targetContext, effectiveOpts);
          case 'anthropic-messages':
          default:
            return streamAnthropic(dispatchModel as Model<'anthropic-messages'>, targetContext, effectiveOpts);
        }
      };

      const inner = dispatch();
      return {
        stream: wrapEventStream(inner, {
          getLastHttpStatus: () => lastHttpStatus,
          recordDuration,
          onHttpError: suppressHttpError
            ? (info) => { deferredHttpError = info; }
            : opts.onHttpError,
        }),
        getLastHttpStatus: () => lastHttpStatus,
        flushHttpError,
      };
    };

    const dispatchFallback = () => {
      const textOnlyModel = { ...model, input: ['text'] } as Model<Api>;
      return dispatchOnce(textOnlyModel, stripContextImagesForFallback(context, model.name, model.api), false).stream;
    };
    if (opts.isVisionDowngraded?.() || !model.input.includes('image')) return dispatchFallback();
    if (!contextHasImages(context)) {
      // The SDK can build text arrays for both replayed and current user turns.
      const textContext = model.api === 'openai-completions'
        ? stripContextImagesForFallback(context, model.name, model.api)
        : context;
      return dispatchOnce(model, textContext, false).stream;
    }
    const attempt1 = dispatchOnce(model, context, true);
    return wrapStreamWithVisionFallback({
      api: model.api,
      attempt1: attempt1.stream,
      getAttempt1Status: attempt1.getLastHttpStatus,
      flushAttempt1HttpError: attempt1.flushHttpError,
      signal: streamOptions?.signal,
      onDowngrade: ({ status, reason }) => {
        opts.onVisionDowngraded?.({
          model: model.name, status, reason, rejectedImageHashes: rejectedImageHashes(context, reason, wireMessages),
        });
      },
      dispatchFallback,
    });
  };
}
