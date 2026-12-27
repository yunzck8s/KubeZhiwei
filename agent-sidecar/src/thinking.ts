import { ANTHROPIC_MODELS } from '@earendil-works/pi-ai/providers/anthropic.models';

export type EffortLevel = 'low' | 'medium' | 'high' | 'max';

export const MIN_THINKING_BUDGET_TOKENS = 1024;
export const MAX_THINKING_BUDGET_TOKENS = 64_000;

// K3.2 Flash always reasons. Its reasoning and final answer share max_tokens.
export function requiresKimiThinking(model: string): boolean {
  return /^(?:kimi-)?k3\.2-flash(?:\[1m\])?$/i.test(model.trim());
}

const SHARED_REASONING_POOL_MODEL_RE =
  /(?:^(?:kimi-)?k3\.2-flash(?:\[1m\])?$|kimi-k2(?:\.\d+)?-thinking|deepseek-(?:r1|reasoner)|^(?:openai[./])?(?:o[134](?:$|[-.])|gpt-5(?:$|[-.]))|\bqwq\b|qwen3(?:\.\d+)?(?:$|[-.])|glm-(?:z1|4\.5|5)|gemini-(?:2\.5|3)(?:$|[-.])|minimax-m\d|(?:^|[-_.])(?:thinking|reasoner|reasoning|r1)(?:$|[-_.]))/i;

export const UTILITY_REASONING_BUFFER_TOKENS = 2048;

export interface UtilityTokenModelLike {
  name?: string;
  id?: string;
  reasoning?: boolean;
  maxTokens?: number;
}

/**
 * Identify models whose internal reasoning shares `max_tokens` with visible output on
 * utility calls (compaction, evidence verification, gray-zone classification) where `effort` is omitted.
 */
export function isUtilityReasoningModel(model: UtilityTokenModelLike | string): boolean {
  const name = typeof model === 'string' ? model.trim() : (model.name ?? model.id ?? '').trim();
  if (requiresKimiThinking(name)) return true;
  if (typeof model !== 'string' && model.reasoning === false) return false;
  return Boolean(name && SHARED_REASONING_POOL_MODEL_RE.test(name));
}

/**
 * Centralized output ceiling for utility LLM calls (compaction, evidence verifier, gray-zone classifier).
 * Adds a reasoning buffer for reasoning/thinking models so hidden thinking never starves visible output,
 * while respecting any explicit smaller `model.maxTokens` ceiling.
 */
export function resolveUtilityMaxTokens(
  model: UtilityTokenModelLike | string,
  baseVisibleTokens: number,
): number {
  const base = Math.max(64, Math.round(baseVisibleTokens));
  const ceiling =
    typeof model !== 'string' && typeof model.maxTokens === 'number' && Number.isFinite(model.maxTokens) && model.maxTokens > 0
      ? Math.round(model.maxTokens)
      : undefined;
  const desired = isUtilityReasoningModel(model)
    ? (base <= 256 ? Math.max(512, base * 2) : base + UTILITY_REASONING_BUFFER_TOKENS)
    : base;
  return ceiling ? Math.min(desired, ceiling) : desired;
}

export const THINKING_BUDGET_BY_EFFORT: Record<EffortLevel, number> = {
  low: 4096,
  medium: 8192,
  high: 12288,
  max: 24576,
};

export interface AnthropicModelCapability {
  found: boolean;
  forceAdaptiveThinking: boolean;
  thinkingLevelMap?: Record<string, string | null>;
  maxTokens?: number;
}

/**
 * Look up Anthropic model capabilities strictly from `@earendil-works/pi-ai`'s model catalog
 * (separating model capability from endpoint nativeness). Strips optional `anthropic/` or
 * `anthropic.` prefix and falls back from dated aliases (`-YYYYMMDD`) to the base model ID.
 */
export function getAnthropicModelCapability(model: string): AnthropicModelCapability {
  const raw = (model ?? '').trim().toLowerCase().replace(/^anthropic[./]/, '');
  if (!raw) return { found: false, forceAdaptiveThinking: false };

  const catalog = ANTHROPIC_MODELS as Record<
    string,
    {
      maxTokens?: number;
      compat?: { forceAdaptiveThinking?: boolean };
      thinkingLevelMap?: Record<string, string | null>;
    } | undefined
  >;
  const candidates = [raw];
  const undated = raw.replace(/-\d{8}$/, '');
  if (undated && undated !== raw) candidates.push(undated);

  for (const id of candidates) {
    const entry = catalog[id];
    if (entry) {
      return {
        found: true,
        forceAdaptiveThinking: entry.compat?.forceAdaptiveThinking === true,
        ...(entry.thinkingLevelMap ? { thinkingLevelMap: { ...entry.thinkingLevelMap } } : {}),
        ...(typeof entry.maxTokens === 'number' && entry.maxTokens > 0 ? { maxTokens: entry.maxTokens } : {}),
      };
    }
  }
  return { found: false, forceAdaptiveThinking: false };
}

/**
 * Whether the model's `@earendil-works/pi-ai` catalog entry explicitly supports adaptive thinking.
 * Models like `claude-haiku-4-5` and `claude-opus-4-5` return `false` even on native endpoints.
 */
export function supportsAdaptiveThinking(model: string): boolean {
  return getAnthropicModelCapability(model).forceAdaptiveThinking;
}

/**
 * Clamp classic thinking budget into Anthropic's valid `[1024, maxCeiling]` bounds so values
 * like `budget_tokens: 1` are never emitted. Non-positive or non-finite values fall back safely.
 */
export function clampThinkingBudgetTokens(
  budget: number | undefined,
  fallback: number,
  maxCeiling: number = MAX_THINKING_BUDGET_TOKENS,
): number {
  const safeCeiling = Math.max(MIN_THINKING_BUDGET_TOKENS, Math.round(maxCeiling));
  if (typeof budget !== 'number' || !Number.isFinite(budget) || budget <= 0) {
    return Math.min(safeCeiling, Math.max(MIN_THINKING_BUDGET_TOKENS, Math.round(fallback)));
  }
  return Math.min(safeCeiling, Math.max(MIN_THINKING_BUDGET_TOKENS, Math.round(budget)));
}

/**
 * Determine whether the target endpoint is native Anthropic Claude.
 * Third-party Anthropic-compatible gateways (Bailian/Qwen, DeepSeek, GLM, Kimi, MiniMax, Ollama, custom)
 * often reject or ignore `{ type: 'adaptive' }` and require classic `{ type: 'enabled', budget_tokens }`.
 */
export function isNativeClaudeModel(model: string, baseUrl: string, isNativeAnthropic?: boolean): boolean {
  if (typeof isNativeAnthropic === 'boolean') {
    return isNativeAnthropic;
  }
  const m = (model ?? '').trim().toLowerCase();
  if (!/^(?:anthropic[./])?claude-/.test(m)) {
    return false;
  }
  const u = (baseUrl ?? '').trim();
  if (!u) {
    return true;
  }
  try {
    const parsed = new URL(u);
    const host = parsed.hostname.toLowerCase();
    return host === 'api.anthropic.com' || host.endsWith('.anthropic.com');
  } catch {
    return false;
  }
}

type ThinkingConfig =
  | { type: 'disabled' }
  | { type: 'enabled'; display: 'summarized' | 'omitted'; budgetTokens: number }
  | { type: 'adaptive'; display: 'summarized' | 'omitted' };

export function resolveThinkingConfig(opts: {
  model: string;
  baseUrl: string;
  isNativeAnthropic?: boolean;
  effort?: EffortLevel;
  thinkingType?: 'adaptive' | 'enabled' | 'disabled';
  thinkingDisplay?: 'summarized' | 'omitted';
  thinkingBudgetTokens?: number;
  strictCatalog?: boolean;
  maxBudgetTokens?: number;
}): ThinkingConfig {
  const display = opts.thinkingDisplay ?? 'summarized';
  if (opts.thinkingType === 'disabled') {
    return { type: 'disabled' };
  }
  const effort: EffortLevel = opts.effort ?? 'high';
  const fallbackBudget = THINKING_BUDGET_BY_EFFORT[effort] ?? THINKING_BUDGET_BY_EFFORT.high;
  const ceiling =
    typeof opts.maxBudgetTokens === 'number' && Number.isFinite(opts.maxBudgetTokens)
      ? opts.maxBudgetTokens
      : MAX_THINKING_BUDGET_TOKENS;
  const budgetTokens = clampThinkingBudgetTokens(opts.thinkingBudgetTokens, fallbackBudget, ceiling);

  const endpointNative = isNativeClaudeModel(opts.model, opts.baseUrl, opts.isNativeAnthropic);
  if (endpointNative) {
    if (opts.thinkingType === 'enabled') {
      return { type: 'enabled', display, budgetTokens };
    }
    const cap = getAnthropicModelCapability(opts.model);
    const allowAdaptive = opts.strictCatalog
      ? cap.found && cap.forceAdaptiveThinking
      : !cap.found || cap.forceAdaptiveThinking;
    if (allowAdaptive) {
      return { type: 'adaptive', display };
    }
  }

  return { type: 'enabled', display, budgetTokens };
}

export interface ThinkTagChunk {
  kind: 'text' | 'thinking';
  text: string;
}

const OPEN_TAG = '<think>';
const CLOSE_TAG = '</think>';

function findPartialTagStart(bufLower: string, tag: string): number {
  const maxCheck = Math.min(bufLower.length, tag.length - 1);
  for (let len = maxCheck; len >= 1; len--) {
    if (bufLower.endsWith(tag.slice(0, len))) {
      return bufLower.length - len;
    }
  }
  return -1;
}

/**
 * Streaming `<think>...</think>` splitter state machine for gateways that embed reasoning inside `text_delta`.
 */
export function createThinkTagSplitter(): {
  push: (chunk: string) => ThinkTagChunk[];
  flush: () => ThinkTagChunk[];
} {
  let inThinking = false;
  let buffer = '';

  const pushChunk = (out: ThinkTagChunk[], kind: 'text' | 'thinking', text: string) => {
    if (!text) return;
    const prev = out[out.length - 1];
    if (prev && prev.kind === kind) {
      prev.text += text;
    } else {
      out.push({ kind, text });
    }
  };

  return {
    push(chunk: string): ThinkTagChunk[] {
      if (!chunk) return [];
      buffer += chunk;
      const out: ThinkTagChunk[] = [];

      while (buffer.length > 0) {
        const lower = buffer.toLowerCase();
        const tag = inThinking ? CLOSE_TAG : OPEN_TAG;
        const idx = lower.indexOf(tag);
        if (idx >= 0) {
          if (idx > 0) {
            pushChunk(out, inThinking ? 'thinking' : 'text', buffer.slice(0, idx));
          }
          buffer = buffer.slice(idx + tag.length);
          inThinking = !inThinking;
          continue;
        }
        const partialIdx = findPartialTagStart(lower, tag);
        if (partialIdx >= 0) {
          if (partialIdx > 0) {
            pushChunk(out, inThinking ? 'thinking' : 'text', buffer.slice(0, partialIdx));
            buffer = buffer.slice(partialIdx);
          }
          break;
        }
        pushChunk(out, inThinking ? 'thinking' : 'text', buffer);
        buffer = '';
      }

      return out;
    },

    flush(): ThinkTagChunk[] {
      const out: ThinkTagChunk[] = buffer ? [{ kind: inThinking ? 'thinking' : 'text', text: buffer }] : [];
      buffer = '';
      inThinking = false;
      return out;
    },
  };
}

export function splitThinkText(text: string): ThinkTagChunk[] {
  if (!text) return [];
  const splitter = createThinkTagSplitter();
  const parts = splitter.push(text);
  for (const tail of splitter.flush()) {
    const prev = parts[parts.length - 1];
    if (prev && prev.kind === tail.kind) {
      prev.text += tail.text;
    } else {
      parts.push(tail);
    }
  }
  return parts;
}

/**
 * Remove all `<think>...</think>` segments (including unclosed trailing `<think>`) from text.
 */
export function stripThinkTags(text: string): string {
  if (!text) return '';
  if (!/<think/i.test(text) && !/<\/think>/i.test(text)) return text;
  return splitThinkText(text)
    .filter((c) => c.kind === 'text')
    .map((c) => c.text)
    .join('');
}

export interface StreamOutputEvent {
  event: 'message_delta' | 'thinking_delta';
  data: { text: string; parent_id: string | null };
}

interface StreamedBlockRecord {
  type: 'thinking' | 'text';
  rawText: string;
  consumed: boolean;
}

interface ThreadStreamState {
  inStreamMessage: boolean;
  activeBlockIndex: number | null;
  blocksByIndex: Map<number, StreamedBlockRecord>;
}

const isStreamedMatch = (
  rec: StreamedBlockRecord | undefined,
  blockType: 'thinking' | 'text',
): rec is StreamedBlockRecord => Boolean(rec && !rec.consumed && rec.type === blockType && rec.rawText.length > 0);

const matchStreamedBlock = (
  state: ThreadStreamState | undefined,
  blockType: 'thinking' | 'text',
  raw: string,
  blockIndex: number,
  blockCount: number,
): StreamedBlockRecord | undefined => {
  if (!state) return undefined;
  if (state.activeBlockIndex !== null) {
    const activeRec = state.blocksByIndex.get(state.activeBlockIndex);
    if (isStreamedMatch(activeRec, blockType)) return activeRec;
  }
  if (blockCount > 1) {
    const indexedRec = state.blocksByIndex.get(blockIndex);
    if (isStreamedMatch(indexedRec, blockType)) return indexedRec;
  }
  for (const rec of state.blocksByIndex.values()) {
    if (
      isStreamedMatch(rec, blockType) &&
      (rec.rawText === raw || (blockType === 'text' && rec.rawText.trim() === raw.trim()))
    ) {
      return rec;
    }
  }
  if (blockCount === 1) {
    for (const rec of state.blocksByIndex.values()) {
      if (isStreamedMatch(rec, blockType)) return rec;
    }
  }
  return undefined;
};

/**
 * Coordinates per-thread `<think>...</think>` stream splitting and tracks per-block streamed
 * records so non-streaming `assistant` fallback blocks (including SDK per-block `assistant`
 * messages emitted before `content_block_stop`) are emitted only when stream deltas were absent.
 */
export function createThreadOutputRouter(emit: (e: StreamOutputEvent) => void) {
  const statesByThread = new Map<string, ThreadStreamState>();
  const splittersByThread = new Map<string, ReturnType<typeof createThinkTagSplitter>>();

  const getSplitter = (threadKey: string) => {
    let s = splittersByThread.get(threadKey);
    if (!s) {
      s = createThinkTagSplitter();
      splittersByThread.set(threadKey, s);
    }
    return s;
  };

  const getState = (threadKey: string): ThreadStreamState => {
    let state = statesByThread.get(threadKey);
    if (!state) {
      state = { inStreamMessage: false, activeBlockIndex: null, blocksByIndex: new Map() };
      statesByThread.set(threadKey, state);
    }
    return state;
  };

  const emitChunks = (chunks: ThinkTagChunk[], parentId: string | null) => {
    for (const c of chunks) {
      if (!c.text) continue;
      emit({
        event: c.kind === 'thinking' ? 'thinking_delta' : 'message_delta',
        data: { text: c.text, parent_id: parentId },
      });
    }
  };

  const recordDelta = (
    threadKey: string,
    blockType: 'thinking' | 'text',
    index: number | undefined,
    text: string,
  ) => {
    const state = getState(threadKey);
    const blockIdx = index ?? state.activeBlockIndex ?? -1;
    const existing = state.blocksByIndex.get(blockIdx);
    if (existing && existing.type === blockType) {
      existing.rawText += text;
    } else {
      state.blocksByIndex.set(blockIdx, { type: blockType, rawText: text, consumed: false });
    }
  };

  return {
    onMessageStart(parentId: string | null) {
      const key = parentId ?? '__main__';
      emitChunks(getSplitter(key).flush(), parentId);
      const state = getState(key);
      state.inStreamMessage = true;
      state.activeBlockIndex = null;
      state.blocksByIndex.clear();
    },

    onTextDelta(parentId: string | null, index: number | undefined, text: string) {
      if (!text) return;
      const key = parentId ?? '__main__';
      recordDelta(key, 'text', index, text);
      emitChunks(getSplitter(key).push(text), parentId);
    },

    onThinkingDelta(parentId: string | null, index: number | undefined, text: string) {
      if (!text) return;
      const key = parentId ?? '__main__';
      recordDelta(key, 'thinking', index, text);
      emit({ event: 'thinking_delta', data: { text, parent_id: parentId } });
    },

    flush(parentId: string | null) {
      const key = parentId ?? '__main__';
      emitChunks(getSplitter(key).flush(), parentId);
    },

    consumeAssistantFallback(
      parentId: string | null,
      blocks: ReadonlyArray<{ type?: string; text?: string; thinking?: string }>,
    ) {
      const key = parentId ?? '__main__';
      emitChunks(getSplitter(key).flush(), parentId);
      const state = statesByThread.get(key);
      for (let i = 0; i < blocks.length; i++) {
        const b = blocks[i];
        if (!b || (b.type !== 'thinking' && b.type !== 'text')) continue;
        const raw = b.type === 'thinking' ? (b.thinking ?? b.text ?? '') : (b.text ?? '');
        if (!raw) continue;
        const matched = matchStreamedBlock(state, b.type, raw, i, blocks.length);
        if (matched) {
          matched.consumed = true;
          continue;
        }
        if (b.type === 'thinking') {
          emit({ event: 'thinking_delta', data: { text: raw, parent_id: parentId } });
        } else {
          emitChunks(splitThinkText(raw), parentId);
        }
      }
    },

    handleStreamTextAndThinking(
      parentId: string | null,
      ev: {
        type?: string;
        index?: number;
        content_block?: { type?: string; text?: string; thinking?: string };
        delta?: { type?: string; text?: string; thinking?: string };
      },
      onOutputDelta?: () => void,
    ) {
      if (ev.type === 'message_start') {
        this.onMessageStart(parentId);
      } else if (ev.type === 'content_block_start' && typeof ev.index === 'number' && ev.content_block) {
        const key = parentId ?? '__main__';
        const state = getState(key);
        state.inStreamMessage = true;
        state.activeBlockIndex = ev.index;
        const cb = ev.content_block;
        if (cb.type === 'text' || cb.type === 'thinking') {
          state.blocksByIndex.set(ev.index, { type: cb.type, rawText: '', consumed: false });
        }
        if (cb.type === 'text' && cb.text) {
          onOutputDelta?.();
          this.onTextDelta(parentId, ev.index, cb.text);
        } else if (cb.type === 'thinking') {
          const t = cb.thinking ?? cb.text ?? '';
          if (t) {
            onOutputDelta?.();
            this.onThinkingDelta(parentId, ev.index, t);
          }
        }
      } else if (ev.type === 'content_block_delta') {
        if (ev.delta?.type === 'text_delta' && ev.delta.text) {
          onOutputDelta?.();
          this.onTextDelta(parentId, ev.index, ev.delta.text);
        } else if (ev.delta?.type === 'thinking_delta' && ev.delta.thinking) {
          onOutputDelta?.();
          this.onThinkingDelta(parentId, ev.index, ev.delta.thinking);
        }
      } else if (ev.type === 'content_block_stop') {
        this.flush(parentId);
        const state = statesByThread.get(parentId ?? '__main__');
        if (state && state.activeBlockIndex === ev.index) {
          state.activeBlockIndex = null;
        }
      } else if (ev.type === 'message_stop') {
        this.flush(parentId);
        const state = statesByThread.get(parentId ?? '__main__');
        if (state) {
          state.inStreamMessage = false;
          state.activeBlockIndex = null;
        }
      }
    },
  };
}
