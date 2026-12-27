export interface UsageFields {
  input_tokens: number;
  cache_read_input_tokens: number;
  cache_creation_input_tokens: number;
  output_tokens: number;
}

export interface ContextUsagePayload {
  input_tokens: number;
  cache_read_input_tokens: number;
  cache_creation_input_tokens: number;
  output_tokens: number;
  total_context_tokens: number;
  context_window: number;
  percentage?: number;
  source: 'stream_usage' | 'compact_boundary';
}

export interface ResultMessageMetricsInput {
  duration_api_ms?: number;
  ttft_ms?: number;
}

function nonNegInt(v: unknown): number {
  return typeof v === 'number' && Number.isFinite(v) && v > 0 ? Math.round(v) : 0;
}

export function normalizeUsageFields(raw: unknown): UsageFields {
  if (!raw || typeof raw !== 'object') {
    return {
      input_tokens: 0,
      cache_read_input_tokens: 0,
      cache_creation_input_tokens: 0,
      output_tokens: 0,
    };
  }
  const u = raw as Record<string, unknown>;
  return {
    input_tokens: nonNegInt(u.input_tokens),
    cache_read_input_tokens: nonNegInt(u.cache_read_input_tokens),
    cache_creation_input_tokens: nonNegInt(u.cache_creation_input_tokens),
    output_tokens: nonNegInt(u.output_tokens),
  };
}

export function mergeUsageFields(prev: UsageFields, nextRaw: unknown): UsageFields {
  const next = normalizeUsageFields(nextRaw);
  return {
    input_tokens: next.input_tokens > 0 ? next.input_tokens : prev.input_tokens,
    cache_read_input_tokens:
      next.cache_read_input_tokens > 0 ? next.cache_read_input_tokens : prev.cache_read_input_tokens,
    cache_creation_input_tokens:
      next.cache_creation_input_tokens > 0 ? next.cache_creation_input_tokens : prev.cache_creation_input_tokens,
    output_tokens: next.output_tokens > 0 ? next.output_tokens : prev.output_tokens,
  };
}

export function totalContextTokensOf(u: UsageFields): number {
  return u.input_tokens + u.cache_read_input_tokens + u.cache_creation_input_tokens + u.output_tokens;
}

export class TurnUsageTracker {
  private readonly configuredContextWindow: number;
  private readonly turnStartedAt: number;
  private readonly msgUsages = new Map<string, UsageFields>();
  private currentMessageKey = '';
  private msgCounter = 0;
  private latestUsage: UsageFields = normalizeUsageFields(null);
  private latestSource: 'stream_usage' | 'compact_boundary' = 'stream_usage';
  private firstTurnOutputAt: number | null = null;
  private currentCallFirstDeltaAt: number | null = null;
  private decodeDurationMs = 0;

  constructor(opts: { model: string; contextWindow?: number; startedAt?: number }) {
    this.configuredContextWindow = nonNegInt(opts.contextWindow);
    this.turnStartedAt = opts.startedAt ?? Date.now();
  }

  private resolveKey(messageId?: string): string {
    const id = typeof messageId === 'string' ? messageId.trim() : '';
    if (id) {
      if (this.currentMessageKey.startsWith('__msg_') && this.currentMessageKey !== id) {
        const syn = this.msgUsages.get(this.currentMessageKey);
        if (syn) {
          const existing = this.msgUsages.get(id);
          this.msgUsages.set(id, existing ? mergeUsageFields(syn, existing) : syn);
          this.msgUsages.delete(this.currentMessageKey);
        }
      }
      this.currentMessageKey = id;
      return id;
    }
    if (!this.currentMessageKey) {
      this.msgCounter += 1;
      this.currentMessageKey = `__msg_${this.msgCounter}`;
    }
    return this.currentMessageKey;
  }

  private recordUsageForKey(key: string, rawUsage: unknown): void {
    const prev = this.msgUsages.get(key) ?? normalizeUsageFields(null);
    const merged = mergeUsageFields(prev, rawUsage);
    this.msgUsages.set(key, merged);
    if (totalContextTokensOf(merged) > 0) {
      this.latestUsage = merged;
      this.latestSource = 'stream_usage';
    }
  }

  onMessageStart(message: { id?: string; usage?: unknown } | undefined): void {
    this.msgCounter += 1;
    const id = typeof message?.id === 'string' ? message.id.trim() : '';
    const key = id || `__msg_${this.msgCounter}`;
    this.currentMessageKey = key;
    this.currentCallFirstDeltaAt = null;
    if (message?.usage !== undefined) {
      this.recordUsageForKey(key, message.usage);
    }
  }

  onAssistantMessage(message: { id?: string; usage?: unknown } | undefined): void {
    if (!message?.usage) return;
    const key = this.resolveKey(message.id);
    this.recordUsageForKey(key, message.usage);
  }

  onOutputDelta(now = Date.now()): void {
    if (this.firstTurnOutputAt === null) {
      this.firstTurnOutputAt = now;
    }
    if (this.currentCallFirstDeltaAt === null) {
      this.currentCallFirstDeltaAt = now;
    }
  }

  onMessageStop(now = Date.now()): void {
    if (this.currentCallFirstDeltaAt !== null) {
      this.decodeDurationMs += Math.max(0, now - this.currentCallFirstDeltaAt);
      this.currentCallFirstDeltaAt = null;
    }
  }

  onCompactBoundary(meta: { pre_tokens?: number; post_tokens?: number } | undefined): ContextUsagePayload | null {
    const post = nonNegInt(meta?.post_tokens);
    const pre = nonNegInt(meta?.pre_tokens);
    const total = post > 0 ? post : pre;
    if (total <= 0) {
      return null;
    }
    this.latestUsage = {
      input_tokens: total,
      cache_read_input_tokens: 0,
      cache_creation_input_tokens: 0,
      output_tokens: 0,
    };
    this.latestSource = 'compact_boundary';
    return this.buildContextUsageFromFields(this.latestUsage, 'compact_boundary');
  }

  getLatestUsage(): UsageFields {
    return { ...this.latestUsage };
  }

  buildStreamContextUsage(): ContextUsagePayload | null {
    const total = totalContextTokensOf(this.latestUsage);
    if (total <= 0) return null;
    return this.buildContextUsageFromFields(this.latestUsage, this.latestSource);
  }

  private buildContextUsageFromFields(
    fields: UsageFields,
    source: 'stream_usage' | 'compact_boundary',
  ): ContextUsagePayload {
    const total = totalContextTokensOf(fields);
    const contextWindow = this.configuredContextWindow;
    const percentage =
      contextWindow > 0 ? Number(((total / contextWindow) * 100).toFixed(1)) : undefined;
    return {
      ...fields,
      total_context_tokens: total,
      context_window: contextWindow,
      ...(percentage !== undefined ? { percentage } : {}),
      source,
    };
  }

  getAccumulatedUsage(): UsageFields {
    let input = 0;
    let cacheRead = 0;
    let cacheCreate = 0;
    let output = 0;
    for (const u of this.msgUsages.values()) {
      input += u.input_tokens;
      cacheRead += u.cache_read_input_tokens;
      cacheCreate += u.cache_creation_input_tokens;
      output += u.output_tokens;
    }
    return {
      input_tokens: input,
      cache_read_input_tokens: cacheRead,
      cache_creation_input_tokens: cacheCreate,
      output_tokens: output,
    };
  }

  buildFinalUsage(resultUsage: unknown): UsageFields {
    return mergeUsageFields(this.getAccumulatedUsage(), resultUsage);
  }

  buildDoneTimingMetrics(
    resultMessage: ResultMessageMetricsInput | null | undefined,
    finalOutputTokens: number,
    now = Date.now(),
  ): {
    duration_api_ms?: number;
    ttft_ms?: number;
    decode_duration_ms: number;
    tokens_per_sec?: number;
  } {
    if (this.currentCallFirstDeltaAt !== null) {
      this.decodeDurationMs += Math.max(0, now - this.currentCallFirstDeltaAt);
      this.currentCallFirstDeltaAt = null;
    }
    const durationApiMs =
      typeof resultMessage?.duration_api_ms === 'number' && Number.isFinite(resultMessage.duration_api_ms) && resultMessage.duration_api_ms >= 0
        ? Math.round(resultMessage.duration_api_ms)
        : undefined;
    const ttftMs =
      typeof resultMessage?.ttft_ms === 'number' && Number.isFinite(resultMessage.ttft_ms) && resultMessage.ttft_ms >= 0
        ? Math.round(resultMessage.ttft_ms)
        : this.firstTurnOutputAt !== null
          ? Math.max(0, Math.round(this.firstTurnOutputAt - this.turnStartedAt))
          : undefined;
    const decodeDurationMs =
      this.decodeDurationMs > 0
        ? Math.round(this.decodeDurationMs)
        : Math.max((durationApiMs ?? 0) - (ttftMs ?? 0), 0);
    const tokensPerSec =
      decodeDurationMs > 0 && finalOutputTokens > 0
        ? Number((finalOutputTokens / (decodeDurationMs / 1000)).toFixed(1))
        : undefined;
    return {
      ...(durationApiMs !== undefined ? { duration_api_ms: durationApiMs } : {}),
      ...(ttftMs !== undefined ? { ttft_ms: ttftMs } : {}),
      decode_duration_ms: decodeDurationMs,
      ...(tokensPerSec !== undefined ? { tokens_per_sec: tokensPerSec } : {}),
    };
  }
}
