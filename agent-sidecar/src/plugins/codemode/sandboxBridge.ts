import type { AgentTool } from '@earendil-works/pi-agent-core';
import type { CodemodeResult, CodemodeTool, CodemodeWasmModule } from '@earendil-works/pi-codemode';
import { clampUtf8Bytes } from '../../extensions/storage.ts';
import { compressOutputL0 } from '../output-compressor/rtkFold.ts';
import {
  CodemodeConcurrencyLimiter,
  DEFAULT_CODEMODE_MAX_CALLS,
  DEFAULT_CODEMODE_MAX_CONCURRENT_CALLBACKS,
  DEFAULT_CODEMODE_MAX_RETURN_BYTES,
  DEFAULT_CODEMODE_MEMORY_LIMIT_MIB,
  DEFAULT_CODEMODE_TIMEOUT_MS,
  defaultCodemodeLimiter,
  filterCodemodeAllowedTools,
  isCodemodeAllowedReadonlyTool,
} from './manifest.ts';

const MAX_INTERMEDIATE_RESULT_BYTES = 16_384;
const MAX_SCRIPT_CODE_BYTES = 64 * 1024;
const WORKER_EXIT_WAIT_MS = 500;

type PiCodemodeModule = typeof import('@earendil-works/pi-codemode');
let cachedCodemodeMod: Promise<PiCodemodeModule> | null = null;
let cachedWasmPromise: Promise<CodemodeWasmModule> | null = null;

function loadCodemodeOnDemand(): Promise<PiCodemodeModule> {
  if (!cachedCodemodeMod) {
    cachedCodemodeMod = import('@earendil-works/pi-codemode').catch((err) => {
      cachedCodemodeMod = null;
      throw err;
    });
  }
  return cachedCodemodeMod;
}

async function getCachedQuickJSWasm(mod: PiCodemodeModule): Promise<CodemodeWasmModule> {
  if (!cachedWasmPromise) {
    cachedWasmPromise = mod.loadQuickJSWasm().catch((err) => {
      cachedWasmPromise = null;
      throw err;
    });
  }
  return cachedWasmPromise;
}

export interface CodemodeHostCallAuthorization {
  allow: boolean;
  reason?: string;
}

export interface CodemodeHostCallContext {
  toolCallId: string;
  parentToolCallId: string;
  toolName: string;
  args: Record<string, unknown>;
  invocationSeq: number;
  signal: AbortSignal;
}

export interface CodemodeHostCallAudit {
  toolCallId: string;
  parentToolCallId: string;
  toolName: string;
  args: Record<string, unknown>;
  invocationSeq: number;
  isError: boolean;
  durationMs?: number;
  decision?: 'allow' | 'deny' | 'cancelled';
  reason?: string;
  skipped?: boolean;
}

export interface ExecuteCodemodeOptions {
  code: string;
  description?: string;
  parentToolCallId: string;
  userId?: string;
  authorizedTools: readonly AgentTool<any>[];
  isToolAuthorized: (toolName: string) => boolean;
  isBudgetExhausted?: () => { exhausted: boolean; reason?: string };
  authorizeHostCall?: (ctx: CodemodeHostCallContext) => Promise<CodemodeHostCallAuthorization>;
  finalizeHostCall?: (audit: CodemodeHostCallAudit) => void;
  limiter?: CodemodeConcurrencyLimiter;
  maxCalls?: number;
  maxCodeBytes?: number;
  timeoutMs?: number;
  memoryLimitMiB?: number;
  maxReturnBytes?: number;
  maxConcurrentCallbacks?: number;
  signal?: AbortSignal;
  now?: () => number;
}

export interface CodemodeExecutionSummary {
  ok: boolean;
  text: string;
  bytes: number;
  truncated: boolean;
  callsMade: number;
  deniedCalls: number;
  durationMs: number;
  errorKind?: 'script' | 'timeout' | 'aborted' | 'sandbox' | 'limit';
  errorMessage?: string;
  /** QuickJS `memoryLimitBytes` caps VM heap; strict Worker RSS enforcement requires process/container cgroups (§8.1). */
  memoryEnforcementNote: string;
}

function clampHardLimit(val: number | undefined, fallback: number, ceiling: number, min = 1): number {
  const num = typeof val === 'number' && Number.isFinite(val) ? Math.floor(val) : fallback;
  return Math.max(min, Math.min(ceiling, num));
}

function extractToolText(res: unknown): string {
  if (!res || typeof res !== 'object') return String(res ?? '');
  const content = (res as { content?: unknown }).content;
  if (Array.isArray(content)) {
    return content
      .map((item: { type?: string; text?: string }) => (item?.type === 'text' ? (item.text ?? '') : ''))
      .filter(Boolean)
      .join('\n');
  }
  return typeof content === 'string' ? content : JSON.stringify(res);
}

function normalizeHostResultForVm(rawText: string, maxBytes: number): unknown {
  if (Buffer.byteLength(rawText, 'utf8') <= maxBytes) {
    const trimmed = rawText.trim();
    if (trimmed.startsWith('{') || trimmed.startsWith('[')) {
      try {
        return JSON.parse(trimmed);
      } catch {
        // Fallback to raw text
      }
    }
    return rawText;
  }
  return compressOutputL0(rawText, { maxBytes }).text;
}

function combineAbortSignals(signals: readonly (AbortSignal | undefined)[]): { signal: AbortSignal; cleanup: () => void } {
  const ctrl = new AbortController();
  const listeners: Array<{ target: AbortSignal; fn: () => void }> = [];
  for (const s of signals) {
    if (!s) continue;
    if (s.aborted) {
      ctrl.abort(s.reason);
      return { signal: ctrl.signal, cleanup: () => {} };
    }
    const fn = () => ctrl.abort(s.reason);
    s.addEventListener('abort', fn, { once: true });
    listeners.push({ target: s, fn });
  }
  return {
    signal: ctrl.signal,
    cleanup: () => {
      for (const l of listeners) l.target.removeEventListener('abort', l.fn);
    },
  };
}

function formatCodemodePayload(opts: {
  result: CodemodeResult;
  callsMade: number;
  maxCalls: number;
  deniedCalls: number;
  durationMs: number;
  maxReturnBytes: number;
  limitError?: string;
}): { text: string; bytes: number; truncated: boolean } {
  const consoleLines = opts.result.output
    .filter((i): i is { type: 'text'; text: string; console?: true } => i.type === 'text')
    .map((i) => i.text);
  const meta = {
    host_calls: opts.callsMade,
    max_calls: opts.maxCalls,
    denied_calls: opts.deniedCalls,
    duration_ms: opts.durationMs,
  };
  const body: Record<string, unknown> =
    opts.result.ok && !opts.limitError
      ? { ok: true, result: opts.result.value ?? null, ...(consoleLines.length ? { output: consoleLines } : {}), meta }
      : {
          ok: false,
          error: {
            kind: opts.limitError ? 'limit' : !opts.result.ok ? opts.result.error.kind : 'limit',
            name: !opts.result.ok ? opts.result.error.name : 'LimitError',
            message: opts.limitError ?? (!opts.result.ok ? opts.result.error.message : 'Code Mode limit exceeded'),
          },
          ...(consoleLines.length ? { output: consoleLines } : {}),
          meta,
        };

  const serialized = JSON.stringify(body);
  const rawBytes = Buffer.byteLength(serialized, 'utf8');
  if (rawBytes <= opts.maxReturnBytes) {
    return { text: serialized, bytes: rawBytes, truncated: false };
  }
  const suffix = `\n[codemode_truncated: returned_cap=${opts.maxReturnBytes}B original_bytes=${rawBytes}B]`;
  const budget = Math.max(256, opts.maxReturnBytes - Buffer.byteLength(suffix, 'utf8'));
  const clamped = clampUtf8Bytes(serialized, budget);
  const text = `${clamped.text}${suffix}`;
  return { text, bytes: Buffer.byteLength(text, 'utf8'), truncated: true };
}

/**
 * Execute an untrusted analysis script inside `@earendil-works/pi-codemode@1.10.0` QuickJS/WASI Worker
 * (loaded lazily on demand per §2.2). Only explicitly allowed read-only MCP tools are injected.
 */
export async function executeCodemodeScript(opts: ExecuteCodemodeOptions): Promise<CodemodeExecutionSummary> {
  const now = opts.now ?? Date.now;
  const startedAt = now();
  const maxCalls = clampHardLimit(opts.maxCalls, DEFAULT_CODEMODE_MAX_CALLS, DEFAULT_CODEMODE_MAX_CALLS);
  const maxCodeBytes = clampHardLimit(opts.maxCodeBytes, MAX_SCRIPT_CODE_BYTES, MAX_SCRIPT_CODE_BYTES, 256);
  const timeoutMs = clampHardLimit(opts.timeoutMs, DEFAULT_CODEMODE_TIMEOUT_MS, DEFAULT_CODEMODE_TIMEOUT_MS, 50);
  const memoryLimitMiB = clampHardLimit(opts.memoryLimitMiB, DEFAULT_CODEMODE_MEMORY_LIMIT_MIB, DEFAULT_CODEMODE_MEMORY_LIMIT_MIB, 4);
  const maxReturnBytes = clampHardLimit(opts.maxReturnBytes, DEFAULT_CODEMODE_MAX_RETURN_BYTES, DEFAULT_CODEMODE_MAX_RETURN_BYTES, 512);
  const maxConcurrentCallbacks = clampHardLimit(opts.maxConcurrentCallbacks, DEFAULT_CODEMODE_MAX_CONCURRENT_CALLBACKS, 8, 1);
  const memoryNote = `QuickJS VM heap capped at ${memoryLimitMiB} MiB via memoryLimitBytes; strict OS-level Worker RSS enforcement requires container/process cgroup isolation.`;

  const code = typeof opts.code === 'string' ? opts.code : '';
  if (!code.trim()) {
    const msg = 'ERROR: run_analysis_script requires non-empty code';
    return { ok: false, text: msg, bytes: Buffer.byteLength(msg, 'utf8'), truncated: false, callsMade: 0, deniedCalls: 0, durationMs: 0, errorKind: 'script', errorMessage: 'empty script code', memoryEnforcementNote: memoryNote };
  }
  if (Buffer.byteLength(code, 'utf8') > maxCodeBytes) {
    const msg = `ERROR: script exceeds maximum size (${maxCodeBytes} bytes)`;
    return { ok: false, text: msg, bytes: Buffer.byteLength(msg, 'utf8'), truncated: false, callsMade: 0, deniedCalls: 0, durationMs: 0, errorKind: 'limit', errorMessage: msg, memoryEnforcementNote: memoryNote };
  }

  const allowedTools = filterCodemodeAllowedTools(opts.authorizedTools);
  const limiter = opts.limiter ?? defaultCodemodeLimiter;
  const userKey = opts.userId?.trim() || '__anonymous__';
  const scriptAbort = new AbortController();

  let callsMade = 0;
  let deniedCalls = 0;
  let inFlightCallbacks = 0;
  let seqCounter = 0;
  let limitError: string | undefined;
  let workerExited: Promise<void> | null = null;

  const wrappedTools: CodemodeTool[] = allowedTools.map((agentTool) => ({
    name: agentTool.name,
    description: agentTool.description,
    inputSchema: agentTool.parameters && typeof agentTool.parameters === 'object' ? (agentTool.parameters as Record<string, unknown>) : undefined,
    execute: async (rawArgs, toolCtx) => {
      const seq = ++seqCounter;
      const childCallId = `${opts.parentToolCallId}:cm:${seq}`;
      const argsObj = rawArgs && typeof rawArgs === 'object' && !Array.isArray(rawArgs) ? (rawArgs as Record<string, unknown>) : {};
      const recordDeny = (reason: string, decision: 'deny' | 'cancelled' = 'deny') => {
        deniedCalls += 1;
        opts.finalizeHostCall?.({
          toolCallId: childCallId, parentToolCallId: opts.parentToolCallId, toolName: agentTool.name,
          args: argsObj, invocationSeq: seq, isError: true, decision, reason, skipped: true,
        });
      };

      if (opts.signal?.aborted || scriptAbort.signal.aborted || toolCtx.signal.aborted) {
        recordDeny('Code Mode 脚本已取消或超时', 'cancelled');
        throw new Error('Code Mode execution aborted');
      }
      if (callsMade >= maxCalls) {
        limitError = `Code Mode 宿主工具调用次数已达上限 (${maxCalls})`;
        recordDeny(limitError);
        scriptAbort.abort(limitError);
        throw new Error(limitError);
      }
      if (inFlightCallbacks >= maxConcurrentCallbacks) {
        const msg = `Code Mode 单脚本并发回调数超过上限 (${maxConcurrentCallbacks})`;
        recordDeny(msg);
        throw new Error(msg);
      }
      if (!opts.isToolAuthorized(agentTool.name) || !isCodemodeAllowedReadonlyTool(agentTool.name)) {
        const msg = `工具 ${agentTool.name} 已被实时撤销或不在只读白名单内`;
        recordDeny(msg);
        throw new Error(msg);
      }
      const budgetCheck = opts.isBudgetExhausted?.();
      if (budgetCheck?.exhausted) {
        const msg = budgetCheck.reason ?? '回合预算已耗尽，拒绝继续执行 Code Mode 工具调用';
        recordDeny(msg);
        scriptAbort.abort(msg);
        throw new Error(msg);
      }

      const combined = combineAbortSignals([opts.signal, scriptAbort.signal, toolCtx.signal]);
      if (opts.authorizeHostCall) {
        let auth: CodemodeHostCallAuthorization;
        try {
          auth = await opts.authorizeHostCall({
            toolCallId: childCallId, parentToolCallId: opts.parentToolCallId, toolName: agentTool.name,
            args: argsObj, invocationSeq: seq, signal: combined.signal,
          });
        } catch (error) {
          combined.cleanup();
          recordDeny('宿主调用授权未完成', combined.signal.aborted ? 'cancelled' : 'deny');
          throw error;
        }
        if (!auth.allow) {
          combined.cleanup();
          const msg = auth.reason ?? `权限策略拒绝 Code Mode 调用 ${agentTool.name}`;
          recordDeny(msg);
          throw new Error(msg);
        }
      }

      if (combined.signal.aborted) {
        combined.cleanup();
        recordDeny('宿主调用已取消', 'cancelled');
        throw new Error('host call cancelled');
      }
      callsMade += 1;
      inFlightCallbacks += 1;
      const callStart = now();
      let finalized = false;
      const finalizeOnce = (audit: CodemodeHostCallAudit) => {
        if (finalized) return;
        finalized = true;
        opts.finalizeHostCall?.(audit);
      };
      try {
        const toolRes = await agentTool.execute(childCallId, argsObj, combined.signal);
        const rawText = extractToolText(toolRes);
        const isErr = Boolean((toolRes as { isError?: boolean })?.isError);
        if (isErr) {
          throw new Error(clampUtf8Bytes(rawText || 'tool execution error', 1024).text);
        }
        finalizeOnce({
          toolCallId: childCallId, parentToolCallId: opts.parentToolCallId, toolName: agentTool.name,
          args: argsObj, invocationSeq: seq, isError: false, durationMs: Math.max(0, now() - callStart), decision: 'allow',
        });
        return normalizeHostResultForVm(rawText, MAX_INTERMEDIATE_RESULT_BYTES);
      } catch (err) {
        const cancelled = combined.signal.aborted;
        const msg = err instanceof Error ? err.message : String(err);
        finalizeOnce({
          toolCallId: childCallId, parentToolCallId: opts.parentToolCallId, toolName: agentTool.name,
          args: argsObj, invocationSeq: seq, isError: true,
          durationMs: cancelled ? undefined : Math.max(0, now() - callStart),
          decision: cancelled ? 'cancelled' : 'allow', reason: msg,
        });
        throw err;
      } finally {
        inFlightCallbacks = Math.max(0, inFlightCallbacks - 1);
        combined.cleanup();
      }
    },
  }));

  const codemodeMod = await loadCodemodeOnDemand();
  const sandbox = new codemodeMod.CodemodeSandbox({
    wasm: getCachedQuickJSWasm(codemodeMod),
    tools: wrappedTools,
    timeoutMs,
    memoryLimitBytes: memoryLimitMiB * 1024 * 1024,
    acquireWorker: () => limiter.tryAcquire(userKey),
    onWorkerStarted: (exited) => {
      workerExited = exited;
    },
  });

  const execSignal = combineAbortSignals([opts.signal, scriptAbort.signal]);
  try {
    const result = await sandbox.execute(code, { timeoutMs, signal: execSignal.signal });
    const durationMs = Math.max(0, now() - startedAt);
    const formatted = formatCodemodePayload({ result, callsMade, maxCalls, deniedCalls, durationMs, maxReturnBytes, limitError });
    const failedErr = !result.ok ? result.error : undefined;
    return {
      ok: result.ok && !limitError,
      text: formatted.text,
      bytes: formatted.bytes,
      truncated: formatted.truncated,
      callsMade,
      deniedCalls,
      durationMs,
      ...(limitError || failedErr
        ? { errorKind: limitError ? 'limit' : failedErr!.kind, errorMessage: limitError ?? failedErr!.message }
        : {}),
      memoryEnforcementNote: memoryNote,
    };
  } finally {
    // Cancel any pending host callbacks even if the worker exited before
    // delivering its own abort notification.
    scriptAbort.abort('codemode_finished');
    execSignal.cleanup();
    await sandbox.close().catch(() => {});
    if (workerExited) {
      let exitTimer: ReturnType<typeof setTimeout> | null = null;
      await Promise.race([
        workerExited,
        new Promise<void>((r) => {
          exitTimer = setTimeout(r, WORKER_EXIT_WAIT_MS);
        }),
      ]).finally(() => {
        if (exitTimer) clearTimeout(exitTimer);
      });
    }
  }
}

export {
  CodemodeConcurrencyLimiter,
  defaultCodemodeLimiter,
  filterCodemodeAllowedTools,
  isCodemodeAllowedReadonlyTool,
};
