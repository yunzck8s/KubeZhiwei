import { type UsageFields, mergeUsageFields, normalizeUsageFields } from './usage.ts';

/**
 * Noisy volatile parameter keys stripped when building loop-detection signatures.
 * Meaningful pagination / window / target keys (`offset`, `page`, `cursor`, `limit`,
 * `start`, `end`, `namespace`, `pod`, `query`, `keyword`, etc.) are ALWAYS preserved
 * so legitimate pagination or time-window walks are never falsely stopped.
 */
export const VOLATILE_SIGNATURE_KEYS: ReadonlySet<string> = new Set([
  'since',
  'timestamp',
  'ts',
  'now',
  'request_id',
  'requestid',
  'trace_id',
  'traceid',
  'nonce',
  '_t',
  '_ts',
  'cache_bust',
  'cachebust',
  'caller_time',
  'generated_at',
  'client_time',
]);

function normalizeSignatureValue(val: unknown): unknown {
  if (val === null || val === undefined || typeof val !== 'object') return val;
  if (Array.isArray(val)) return val.map((item) => normalizeSignatureValue(item));
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(val as Record<string, unknown>)) {
    if (VOLATILE_SIGNATURE_KEYS.has(k.toLowerCase())) continue;
    out[k] = normalizeSignatureValue(v);
  }
  return out;
}

function stableSerialize(val: unknown): string {
  if (val === null || val === undefined) return 'null';
  if (typeof val !== 'object') return JSON.stringify(val);
  if (Array.isArray(val)) return '[' + val.map((item) => stableSerialize(item)).join(',') + ']';
  const obj = val as Record<string, unknown>;
  const keys = Object.keys(obj).sort();
  return '{' + keys.map((k) => `${JSON.stringify(k)}:${stableSerialize(obj[k])}`).join(',') + '}';
}

export function buildToolCallSignature(toolName: string, toolInput: unknown): string {
  return `${toolName}::${stableSerialize(normalizeSignatureValue(toolInput ?? {}))}`;
}

export function extractToolResponseText(toolResponse: unknown): { text: string; hasErrorFlag: boolean } {
  if (toolResponse === null || toolResponse === undefined) {
    return { text: '', hasErrorFlag: false };
  }
  if (typeof toolResponse === 'string') {
    return { text: toolResponse, hasErrorFlag: false };
  }
  if (Array.isArray(toolResponse)) {
    const parts = toolResponse.map((item) => {
      if (typeof item === 'string') return item;
      if (item && typeof item === 'object' && typeof (item as { text?: unknown }).text === 'string') {
        return (item as { text: string }).text;
      }
      return JSON.stringify(item);
    });
    return { text: parts.join(''), hasErrorFlag: false };
  }
  if (typeof toolResponse === 'object') {
    const rec = toolResponse as { isError?: unknown; is_error?: unknown; content?: unknown; error?: unknown };
    const hasErrorFlag = rec.isError === true || rec.is_error === true;
    if (typeof rec.error === 'string' && rec.error.trim()) {
      return { text: rec.error, hasErrorFlag: true };
    }
    if (Array.isArray(rec.content)) {
      const inner = extractToolResponseText(rec.content);
      return { text: inner.text, hasErrorFlag: hasErrorFlag || inner.hasErrorFlag };
    }
    if (typeof rec.content === 'string') {
      return { text: rec.content, hasErrorFlag };
    }
    return { text: JSON.stringify(toolResponse), hasErrorFlag };
  }
  return { text: String(toolResponse), hasErrorFlag: false };
}

const EMPTY_RESPONSE_VALUES = new Set(['', '{}', '[]', 'null', 'undefined', '(no output)', '(无输出)']);
const ERROR_PREFIX_RE = /^(?:error|failed|exception)\s*:/i;
const EXIT_NONZERO_RE = /\[exit code:\s*[1-9]\d*\]|\bexit code\s*[:=]\s*[1-9]\d*\b/i;

export function isFailingOrEmptyToolResponse(toolResponse: unknown): boolean {
  const { text, hasErrorFlag } = extractToolResponseText(toolResponse);
  if (hasErrorFlag) return true;
  const trimmed = text.trim();
  if (EMPTY_RESPONSE_VALUES.has(trimmed)) return true;
  if (ERROR_PREFIX_RE.test(trimmed)) return true;
  if (EXIT_NONZERO_RE.test(trimmed)) return true;
  return false;
}

function normalizeResponseKey(toolResponse: unknown): string {
  const { text, hasErrorFlag } = extractToolResponseText(toolResponse);
  const trimmed = text.trim();
  const bounded = trimmed.length > 2048 ? `${trimmed.length}:${trimmed.slice(0, 1024)}:${trimmed.slice(-1024)}` : trimmed;
  return `${hasErrorFlag ? 'E' : 'O'}:${bounded}`;
}

interface ToolWindowEntry {
  signature: string;
  failedOrEmpty: boolean;
  resultKey: string;
  step: number;
}

interface ThreadGuardState {
  step: number;
  maxTurns?: number;
  convergenceWarned: boolean;
  window: ToolWindowEntry[];
  hardStopReason: string | null;
  pendingBlockReason: string | null;
}

export interface TurnGuardOptions {
  maxTurns: number;
  convergenceRatio?: number;
  repeatFailThreshold?: number;
  hardBlockThreshold?: number;
  oscillationWarnCycles?: number;
  oscillationBlockCycles?: number;
  windowSize?: number;
}

export interface TurnGuardPostResult {
  additionalContext: string;
  hardBlock?: boolean;
  blockReason?: string;
}

export interface TurnGuardBeforeResult {
  block: boolean;
  reason?: string;
}

export function normalizeThreadKey(threadKey?: string): string {
  return threadKey?.trim() || '__main__';
}

function countConsecutiveNoProgress(win: ToolWindowEntry[], sig: string, resultKey: string, failedOrEmpty: boolean): number {
  let count = 0;
  for (let i = win.length - 1; i >= 0; i--) {
    const e = win[i];
    if (e.signature !== sig) break;
    if (e.failedOrEmpty !== failedOrEmpty) break;
    if (!failedOrEmpty && e.resultKey !== resultKey) break;
    count++;
  }
  return count;
}

function countOscillationCycles(win: ToolWindowEntry[]): number {
  const len = win.length;
  if (len < 4) return 0;
  const b = win[len - 1];
  const a = win[len - 2];
  if (a.signature === b.signature) return 0;
  let cycles = 1;
  for (let i = len - 4; i >= 0; i -= 2) {
    const prevA = win[i];
    const prevB = win[i + 1];
    if (prevA.signature !== a.signature || prevB.signature !== b.signature) break;
    if (prevA.failedOrEmpty !== a.failedOrEmpty || prevB.failedOrEmpty !== b.failedOrEmpty) break;
    const aNoProgress = a.failedOrEmpty || a.resultKey === prevA.resultKey;
    const bNoProgress = b.failedOrEmpty || b.resultKey === prevB.resultKey;
    if (!aNoProgress || !bNoProgress) break;
    cycles++;
  }
  return cycles;
}

/**
 * 运行时轮次守卫（向后兼容 v2 §4.2 增强版）：
 * 1) 按线程（main 与各 subagent agentId）独立维护步数、滑动窗口与硬停止锁存；
 * 2) 主线程（或显式注册预算的子线程）步数达到 80% 时注入一次性软收敛提示；
 * 3) 参数归一化剥离易变噪声键（since/timestamp/now 等），保留 offset/page/cursor/limit/start/end/namespace/pod/query；
 * 4) 检测连续重复与 A->B->A->B 无进展震荡：3x 警告提示，5x 硬阻断并锁存 isHardStopped / consumePendingBlock。
 */
export function createTurnGuard(opts: TurnGuardOptions) {
  const mainMaxTurns = Math.max(1, Math.floor(opts.maxTurns));
  const convergenceRatio = opts.convergenceRatio ?? 0.8;
  const warnThreshold = Math.max(2, opts.repeatFailThreshold ?? 3);
  const hardBlockThreshold = Math.max(warnThreshold, opts.hardBlockThreshold ?? Math.max(5, warnThreshold));
  const oscWarnCycles = Math.max(2, opts.oscillationWarnCycles ?? 2);
  const oscBlockCycles = Math.max(oscWarnCycles, opts.oscillationBlockCycles ?? Math.max(3, oscWarnCycles));
  const windowSize = Math.max(hardBlockThreshold, oscBlockCycles * 2, opts.windowSize ?? 20);

  const threads = new Map<string, ThreadGuardState>();

  const getThread = (threadKey?: string): ThreadGuardState => {
    const key = normalizeThreadKey(threadKey);
    let state = threads.get(key);
    if (!state) {
      state = {
        step: 0,
        maxTurns: key === '__main__' ? mainMaxTurns : undefined,
        convergenceWarned: false,
        window: [],
        hardStopReason: null,
        pendingBlockReason: null,
      };
      threads.set(key, state);
    }
    return state;
  };

  const latchHardStop = (state: ThreadGuardState, reason: string): void => {
    if (!state.hardStopReason) {
      state.hardStopReason = reason;
      state.pendingBlockReason = reason;
    }
  };

  return {
    registerThreadBudget(threadKey: string, maxTurns: number): void {
      const state = getThread(threadKey);
      state.maxTurns = Math.max(1, Math.floor(maxTurns));
    },

    advanceStep(threadKey?: string): number {
      const state = getThread(threadKey);
      state.step += 1;
      return state.step;
    },

    getStep(threadKey?: string): number {
      return getThread(threadKey).step;
    },

    isHardStopped(threadKey?: string): boolean {
      return getThread(threadKey).hardStopReason !== null;
    },

    getHardStopReason(threadKey?: string): string | null {
      return getThread(threadKey).hardStopReason;
    },

    consumePendingBlock(threadKey?: string): string | null {
      const state = getThread(threadKey);
      const reason = state.pendingBlockReason;
      state.pendingBlockReason = null;
      return reason;
    },

    resetThread(threadKey?: string): void {
      threads.delete(normalizeThreadKey(threadKey));
    },

    recordBeforeToolCall(
      _toolName: string,
      _toolInput: unknown,
      meta?: { agentId?: string },
    ): TurnGuardBeforeResult {
      const state = getThread(meta?.agentId);
      if (state.hardStopReason) {
        return { block: true, reason: state.hardStopReason };
      }
      return { block: false };
    },

    recordPostToolUse(
      toolName: string,
      toolInput: unknown,
      toolResponse: unknown,
      meta?: { agentId?: string; isError?: boolean },
    ): TurnGuardPostResult | null {
      const key = normalizeThreadKey(meta?.agentId);
      const state = getThread(key);
      const signature = buildToolCallSignature(toolName, toolInput);
      const failedOrEmpty = Boolean(meta?.isError) || isFailingOrEmptyToolResponse(toolResponse);
      const resultKey = normalizeResponseKey(toolResponse);

      state.window.push({ signature, failedOrEmpty, resultKey, step: state.step });
      if (state.window.length > windowSize) {
        state.window.splice(0, state.window.length - windowSize);
      }

      const hints: string[] = [];
      let hardBlock = false;
      let blockReason: string | undefined;

      if (state.maxTurns !== undefined && !state.convergenceWarned) {
        const convergenceStep = Math.max(1, Math.ceil(state.maxTurns * convergenceRatio));
        if (state.step >= convergenceStep) {
          state.convergenceWarned = true;
          hints.push(
            `[Harness 收敛提醒] 当前已推进到第 ${state.step}/${state.maxTurns} 轮（已达 80% 预算上限）。请收敛排查分支，停止低收益探索，基于已掌握的事实及时整理【结论】【证据】【建议】。`,
          );
        }
      }

      const repeatCount = countConsecutiveNoProgress(state.window, signature, resultKey, failedOrEmpty);
      if (repeatCount >= hardBlockThreshold) {
        hardBlock = true;
        blockReason = `[Harness 硬停止] 工具 ${toolName} 已连续 ${repeatCount} 次重复相同参数且无进展，已触发死循环硬阻断并停止本线程后续工具调用。`;
        hints.push(blockReason);
        latchHardStop(state, blockReason);
      } else if (repeatCount >= warnThreshold) {
        hints.push(
          `[Harness 死循环阻断] 工具 ${toolName} 已连续 ${repeatCount} 次使用相同参数返回错误、空结果或无进展输出。禁止继续重复完全相同的调用！请立刻更换查询参数/时间范围、改用其他工具，或明确向用户说明当前受限边界。`,
        );
      }

      const oscCycles = countOscillationCycles(state.window);
      if (oscCycles >= oscBlockCycles) {
        hardBlock = true;
        const msg = `[Harness 硬停止] 检测到 A↔B 工具调用震荡已持续 ${oscCycles} 个周期且无进展，已触发死循环硬阻断并停止本线程后续工具调用。`;
        if (!blockReason) blockReason = msg;
        hints.push(msg);
        latchHardStop(state, blockReason);
      } else if (oscCycles >= oscWarnCycles) {
        hints.push(
          `[Harness 震荡提醒] 检测到工具调用在两个相同参数调用间往返震荡（A→B→A→B，已连续 ${oscCycles} 个周期无进展）。请停止往返重试，切换排查方向或总结当前受限边界。`,
        );
      }

      if (hints.length === 0) return null;
      return hardBlock
        ? { additionalContext: hints.join('\n'), hardBlock: true, blockReason }
        : { additionalContext: hints.join('\n') };
    },
  };
}

export interface StepUsageEventPayload extends UsageFields {
  parent_id: string | null;
  role_kind: 'main' | 'subagent';
}

/**
 * 按线程（main / subagent parent_tool_use_id）独立追踪单步 API 调用的 token 用量，
 * 在每个 message_stop 产出结构化 step_usage 载荷而不污染主线程 context_usage。
 */
export function createStepUsageTracker() {
  const activeByThread = new Map<string, UsageFields>();

  return {
    onMessageStart(parentId: string | null, rawUsage: unknown): void {
      const key = parentId ?? '__main__';
      activeByThread.set(key, normalizeUsageFields(rawUsage));
    },

    onMessageDelta(parentId: string | null, rawUsage: unknown): void {
      if (rawUsage === undefined) return;
      const key = parentId ?? '__main__';
      const prev = activeByThread.get(key) ?? normalizeUsageFields(null);
      activeByThread.set(key, mergeUsageFields(prev, rawUsage));
    },

    onMessageStop(parentId: string | null): StepUsageEventPayload {
      const key = parentId ?? '__main__';
      const current = activeByThread.get(key) ?? normalizeUsageFields(null);
      activeByThread.delete(key);
      return {
        parent_id: parentId,
        role_kind: parentId ? 'subagent' : 'main',
        ...current,
      };
    },
  };
}
