import type { BudgetSnapshot, PluginBudgetView } from './api.ts';

export interface TurnBudgetOptions {
  maxSteps: number;
  maxTokens?: number | null;
  maxCostUsd?: number | null;
  maxWallMs?: number | null;
  maxSubagentCalls?: number | null;
  now?: () => number;
}

export interface BudgetReservation {
  readonly id: string;
  readonly estimatedTokens: number;
  readonly estimatedCostUsd: number | null;
  readonly isSubagent: boolean;
}

export interface BudgetUsageSettlement {
  inputTokens?: number;
  outputTokens?: number;
  cacheReadTokens?: number;
  cacheWriteTokens?: number;
  costUsd?: number | null;
}

/**
 * Unified root-turn budget accounting across main model steps, subagents, compaction, and retries.
 * Supports atomic reservation before calls and accurate settlement afterward; unknown costs stay null.
 */
export class TurnBudgetController {
  private readonly maxSteps: number;
  private readonly maxTokens: number | null;
  private readonly maxCostUsd: number | null;
  private readonly maxWallMs: number | null;
  private readonly maxSubagentCalls: number | null;
  private readonly now: () => number;
  private readonly startedAt: number;

  private steps = 0;
  private inputTokens = 0;
  private outputTokens = 0;
  private cacheReadTokens = 0;
  private cacheWriteTokens = 0;
  private knownCostUsd = 0;
  private costUnknown = false;
  private subagentCalls = 0;
  private reservedTokens = 0;
  private reservedCostUsd = 0;
  private reservationSeq = 0;
  private readonly activeReservations = new Map<string, BudgetReservation>();

  constructor(opts: TurnBudgetOptions) {
    this.maxSteps = Math.max(1, Math.floor(opts.maxSteps));
    this.maxTokens = typeof opts.maxTokens === 'number' && opts.maxTokens > 0 ? Math.floor(opts.maxTokens) : null;
    this.maxCostUsd = typeof opts.maxCostUsd === 'number' && opts.maxCostUsd > 0 ? opts.maxCostUsd : null;
    this.maxWallMs = typeof opts.maxWallMs === 'number' && opts.maxWallMs > 0 ? Math.floor(opts.maxWallMs) : null;
    this.maxSubagentCalls =
      typeof opts.maxSubagentCalls === 'number' && opts.maxSubagentCalls > 0
        ? Math.floor(opts.maxSubagentCalls)
        : null;
    this.now = opts.now ?? Date.now;
    this.startedAt = this.now();
  }

  recordStep(): void {
    this.steps += 1;
  }

  /**
   * Settled-only subagent call circuit-breaker check & increment (no token holding or byte guessing).
   */
  recordSubagentCall(): { allowed: boolean; reason?: string } {
    const check = this.isExhausted();
    if (check.exhausted) {
      return { allowed: false, reason: check.reason ?? '当前回合预算已耗尽' };
    }
    if (this.maxSubagentCalls !== null && this.subagentCalls >= this.maxSubagentCalls) {
      return { allowed: false, reason: `子代理调用次数已达上限 (${this.maxSubagentCalls})` };
    }
    this.subagentCalls += 1;
    return { allowed: true };
  }

  reserve(opts: { estimatedTokens?: number; estimatedCostUsd?: number | null; isSubagent?: boolean }):
    | { ok: true; reservation: BudgetReservation }
    | { ok: false; reason: string } {
    const check = this.isExhausted();
    if (check.exhausted) {
      return { ok: false, reason: check.reason ?? '回合预算已耗尽' };
    }
    const estTokens = Math.max(0, Math.round(opts.estimatedTokens ?? 0));
    const estCost = opts.estimatedCostUsd ?? null;
    const isSubagent = Boolean(opts.isSubagent);

    if (isSubagent && this.maxSubagentCalls !== null && this.subagentCalls >= this.maxSubagentCalls) {
      return { ok: false, reason: `子代理调用次数已达上限 (${this.maxSubagentCalls})` };
    }
    const currentTokens = this.totalTokens() + this.reservedTokens;
    if (this.maxTokens !== null && currentTokens + estTokens > this.maxTokens) {
      return { ok: false, reason: `Token 预算不足 (已用+预占 ${currentTokens}, 上限 ${this.maxTokens})` };
    }
    if (this.maxCostUsd !== null) {
      if (estCost === null || this.costUnknown) {
        return { ok: false, reason: '模型单价未知且配置了金额上限，已拒绝启动新调用' };
      }
      if (this.knownCostUsd + this.reservedCostUsd + estCost > this.maxCostUsd) {
        return { ok: false, reason: `费用预算不足 (上限 $${this.maxCostUsd.toFixed(4)})` };
      }
    }

    const id = `res-${++this.reservationSeq}`;
    const reservation: BudgetReservation = {
      id,
      estimatedTokens: estTokens,
      estimatedCostUsd: estCost,
      isSubagent,
    };
    this.activeReservations.set(id, reservation);
    this.reservedTokens += estTokens;
    if (estCost !== null) this.reservedCostUsd += estCost;
    if (isSubagent) this.subagentCalls += 1;
    return { ok: true, reservation };
  }

  settle(reservationId: string | null, usage: BudgetUsageSettlement): void {
    if (reservationId) {
      const r = this.activeReservations.get(reservationId);
      if (!r) return;
      if (r) {
        this.activeReservations.delete(reservationId);
        this.reservedTokens = Math.max(0, this.reservedTokens - r.estimatedTokens);
        if (r.estimatedCostUsd !== null) {
          this.reservedCostUsd = Math.max(0, this.reservedCostUsd - r.estimatedCostUsd);
        }
      }
    }
    this.recordUsage(usage);
  }

  recordUsage(usage: BudgetUsageSettlement): void {
    const add = (v?: number) => (typeof v === 'number' && Number.isFinite(v) && v > 0 ? Math.round(v) : 0);
    this.inputTokens += add(usage.inputTokens);
    this.outputTokens += add(usage.outputTokens);
    this.cacheReadTokens += add(usage.cacheReadTokens);
    this.cacheWriteTokens += add(usage.cacheWriteTokens);
    if (usage.costUsd === null) {
      this.costUnknown = true;
    } else if (typeof usage.costUsd === 'number' && Number.isFinite(usage.costUsd) && usage.costUsd >= 0) {
      this.knownCostUsd += usage.costUsd;
    }
  }

  private totalTokens(): number {
    return this.inputTokens + this.outputTokens + this.cacheReadTokens + this.cacheWriteTokens;
  }

  /**
   * Check non-step settled resource limits (tokens, cost, wall clock) without conflating with `maxSteps`.
   */
  isResourceExhausted(): { exhausted: boolean; reason?: string } {
    if (this.maxTokens !== null && this.totalTokens() >= this.maxTokens) {
      return { exhausted: true, reason: `已达到 Token 上限 (${this.maxTokens})` };
    }
    if (this.maxCostUsd !== null && !this.costUnknown && this.knownCostUsd >= this.maxCostUsd) {
      return { exhausted: true, reason: `已达到费用上限 ($${this.maxCostUsd.toFixed(4)})` };
    }
    if (this.maxWallMs !== null && this.now() - this.startedAt >= this.maxWallMs) {
      return { exhausted: true, reason: `已达到墙钟时长上限 (${this.maxWallMs}ms)` };
    }
    return { exhausted: false };
  }

  isExhausted(): { exhausted: boolean; reason?: string } {
    if (this.steps >= this.maxSteps) {
      return { exhausted: true, reason: `已达到步骤上限 (${this.maxSteps})` };
    }
    return this.isResourceExhausted();
  }

  getSnapshot(): BudgetSnapshot {
    const hasKnownCost = !this.costUnknown && this.knownCostUsd > 0;
    return Object.freeze({
      steps: this.steps,
      maxSteps: this.maxSteps,
      inputTokens: this.inputTokens,
      outputTokens: this.outputTokens,
      cacheReadTokens: this.cacheReadTokens,
      cacheWriteTokens: this.cacheWriteTokens,
      totalTokens: this.totalTokens(),
      maxTokens: this.maxTokens,
      costUsd: hasKnownCost ? Number(this.knownCostUsd.toFixed(6)) : null,
      maxCostUsd: this.maxCostUsd,
      elapsedMs: Math.max(0, this.now() - this.startedAt),
      maxWallMs: this.maxWallMs,
      subagentCalls: this.subagentCalls,
      maxSubagentCalls: this.maxSubagentCalls,
    });
  }

  createView(): PluginBudgetView {
    return {
      getSnapshot: () => this.getSnapshot(),
      isExhausted: () => this.isExhausted(),
    };
  }
}
