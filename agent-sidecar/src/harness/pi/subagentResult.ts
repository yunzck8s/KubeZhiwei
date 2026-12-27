import type { PluginStorageView } from '../../extensions/api.ts';
import { clampUtf8Bytes } from '../../extensions/storage.ts';
import type { DagNodeOutcome } from '../../plugins/expert-registry/dagExecutor.ts';
import { stripThinkTags } from '../../thinking.ts';
import type { SseEmitter, SubagentTaskRecord, SubagentTaskStatus } from '../types.ts';

export const MAX_SUBAGENT_SINGLE_HANDOFF_BYTES = 10 * 1024;
export const MAX_SUBAGENT_DAG_TOTAL_HANDOFF_BYTES = 24 * 1024;
export const DEFAULT_SUBAGENT_TERMINAL_PERSIST_WAIT_MS = 3_000;

const PLACEHOLDER_OUTPUT_RE =
  /^(?:completed\s+in\s+\d+\s+turn\(s\)\.?|done|ok|okay|finished|success|completed|已完成|完成|未完成|无|暂无|n\/a|none|null|\.\.\.|…)[.。!！]*$/i;
const CLEAN_TERMINATOR_RE = /[.!?。！？；;）》」"'`\]）]$/;
const DANGLING_SUFFIX_RE = /[,:(\[{=\\/-]$/;
const MIN_USABLE_LENGTH_TRUNCATED_CHARS = 40;

export interface SubagentTerminalInput {
  aborted: boolean;
  timedOut: boolean;
  taskTimeoutMs?: number;
  errorMessage?: string;
  latchedStopReason: string | null;
  finalText: string;
  lastStopReason?: string;
  hadThinkingOnly?: boolean;
  turns: number;
  maxTurns: number;
}

export type SubagentTerminalClassification =
  | { ok: true; status: 'completed'; sseStatus: 'completed'; text: string }
  | {
      ok: false;
      status: 'failed' | 'cancelled';
      sseStatus: 'failed' | 'stopped';
      code: string;
      reason: string;
      partialText?: string;
    };

function isTruncatedMidOutput(text: string): boolean {
  if (text.length < MIN_USABLE_LENGTH_TRUNCATED_CHARS) return true;
  if (((text.match(/```/g)?.length ?? 0) % 2) === 1) return true;
  if (DANGLING_SUFFIX_RE.test(text)) return true;
  return !CLEAN_TERMINATOR_RE.test(text);
}

/**
 * Honest terminal-state classifier for subagent runs (~60 lines).
 * Rejects empty/thinking-only output, placeholder strings, guard hard-stops, `toolUse` exhaustion,
 * and `length` truncations without a complete conclusion — without brittle DIY JSON schema rules.
 */
export function classifySubagentTerminalResult(input: SubagentTerminalInput): SubagentTerminalClassification {
  const clean = stripThinkTags(input.finalText).trim();
  const cleanErr = input.errorMessage ? stripThinkTags(input.errorMessage).trim() : '';

  if (input.timedOut) {
    return {
      ok: false, status: 'failed', sseStatus: 'failed', code: 'task_timeout',
      reason: `子代理执行超时 (${input.taskTimeoutMs ?? 150_000}ms)`,
      ...(clean ? { partialText: clean } : {}),
    };
  }
  if (input.aborted) {
    return {
      ok: false, status: 'cancelled', sseStatus: 'stopped', code: 'aborted',
      reason: 'Operation aborted',
      ...(clean ? { partialText: clean } : {}),
    };
  }
  if (cleanErr || input.lastStopReason === 'error') {
    return { ok: false, status: 'failed', sseStatus: 'failed', code: 'provider_error', reason: cleanErr || '子代理模型请求异常' };
  }
  if (input.latchedStopReason) {
    return {
      ok: false, status: 'failed', sseStatus: 'failed', code: 'guard_hard_stop',
      reason: input.latchedStopReason,
      ...(clean ? { partialText: clean } : {}),
    };
  }
  if (!clean) {
    if (input.lastStopReason === 'length') {
      return { ok: false, status: 'failed', sseStatus: 'failed', code: 'output_truncated', reason: '子代理输出达到长度上限且未产出可见结论' };
    }
    if (input.lastStopReason === 'toolUse') {
      return {
        ok: false, status: 'failed', sseStatus: 'failed', code: 'tool_use_exhausted',
        reason: `子代理在达到轮次上限 (${input.turns}/${input.maxTurns}) 时仍停留在工具调用阶段，未产出最终结论`,
      };
    }
    if (input.hadThinkingOnly) {
      return { ok: false, status: 'failed', sseStatus: 'failed', code: 'thinking_only', reason: '子代理仅输出内部思考内容，未产出可见结论' };
    }
    return { ok: false, status: 'failed', sseStatus: 'failed', code: 'empty_output', reason: '子代理未产出有效可见结论' };
  }
  if (PLACEHOLDER_OUTPUT_RE.test(clean)) {
    return {
      ok: false, status: 'failed', sseStatus: 'failed', code: 'placeholder_output',
      reason: `子代理仅返回占位文本 ("${clean}")，未产出有效结论`,
    };
  }
  if (input.lastStopReason === 'toolUse') {
    return {
      ok: false, status: 'failed', sseStatus: 'failed', code: 'tool_use_exhausted',
      reason: `子代理在达到轮次上限 (${input.turns}/${input.maxTurns}) 时仍停留在工具调用阶段，未产出最终结论`,
      partialText: clean,
    };
  }
  if (input.lastStopReason === 'length') {
    if (isTruncatedMidOutput(clean)) {
      return {
        ok: false, status: 'failed', sseStatus: 'failed', code: 'output_truncated',
        reason: '子代理输出因达到长度上限被中途截断，未形成完整结论',
        partialText: clean,
      };
    }
    return {
      ok: true, status: 'completed', sseStatus: 'completed',
      text: `${clean}\n\n[注：模型输出触及长度上限，以上为已生成的完整段落]`,
    };
  }
  return { ok: true, status: 'completed', sseStatus: 'completed', text: clean };
}

export interface TruncatedHandoffResult {
  text: string;
  truncated: boolean;
  originalBytes: number;
  refId?: string;
}

/**
 * UTF-8 safe boundary-only handoff truncation (single task default 10 KiB).
 * Archives full output via managed storage with `ref_id` whenever truncated so the main agent
 * can selectively inspect details using `recall_archived_output`.
 */
export async function truncateSubagentHandoff(opts: {
  text: string;
  maxBytes?: number;
  storage?: PluginStorageView;
  taskId: string;
  branchId?: string;
  kind?: string;
}): Promise<TruncatedHandoffResult> {
  const maxBytes = Math.max(512, opts.maxBytes ?? MAX_SUBAGENT_SINGLE_HANDOFF_BYTES);
  const fullBytes = Buffer.byteLength(opts.text, 'utf8');
  if (fullBytes <= maxBytes) {
    return { text: opts.text, truncated: false, originalBytes: fullBytes };
  }

  let refId: string | undefined;
  if (opts.storage) {
    const archived = await opts.storage.archiveOutput({
      sourceTool: 'Agent',
      kind: opts.kind ?? 'subagent_handoff',
      taskId: opts.taskId,
      branchId: opts.branchId,
      content: opts.text,
      originalBytes: fullBytes,
      sourceTruncated: false,
    });
    if (archived.ok && archived.refId) refId = archived.refId;
  }

  const footer = refId
    ? `\n\n[已按交接边界裁剪：原文 ${fullBytes} B，已归档 ref_id=${refId}，可按需调用 recall_archived_output({ref_id: "${refId}"}) 查阅]`
    : `\n\n[已按交接边界裁剪：原文 ${fullBytes} B，仅返回前部内容]`;
  const footerBytes = Buffer.byteLength(footer, 'utf8');
  const prefixBudget = Math.max(128, maxBytes - footerBytes);
  const clamped = clampUtf8Bytes(opts.text, prefixBudget);
  return {
    text: clamped.text + footer,
    truncated: true,
    originalBytes: fullBytes,
    refId,
  };
}

/**
 * Format and bound combined DAG batch handoff output to `24 KiB` total (UTF-8 safe).
 * Preserves every node's header/status and archives the full combined batch when truncated.
 */
export async function formatDagBatchHandoff(opts: {
  outcomes: readonly DagNodeOutcome[];
  maxTotalBytes?: number;
  storage?: PluginStorageView;
  parentTaskId: string;
  branchId?: string;
}): Promise<TruncatedHandoffResult> {
  const maxTotalBytes = Math.max(1024, opts.maxTotalBytes ?? MAX_SUBAGENT_DAG_TOTAL_HANDOFF_BYTES);
  const blocks = opts.outcomes.map((o) => ({
    header: `[${o.id} | ${o.subagent_type} | ${o.status}${o.artifact_key ? ` | key=${o.artifact_key}` : ''}]`,
    body: o.summary,
  }));
  const fullCombined = blocks.map((b) => `${b.header}\n${b.body}`).join('\n\n');
  const fullBytes = Buffer.byteLength(fullCombined, 'utf8');
  if (fullBytes <= maxTotalBytes) {
    return { text: fullCombined, truncated: false, originalBytes: fullBytes };
  }

  let refId: string | undefined;
  if (opts.storage) {
    const archived = await opts.storage.archiveOutput({
      sourceTool: 'Agent',
      kind: 'subagent_dag_handoff',
      taskId: opts.parentTaskId,
      branchId: opts.branchId,
      content: fullCombined,
      originalBytes: fullBytes,
      sourceTruncated: false,
    });
    if (archived.ok && archived.refId) refId = archived.refId;
  }

  const footer = refId
    ? `\n\n[DAG 批次交接已按 ${Math.round(maxTotalBytes / 1024)} KiB 上限裁剪：原文 ${fullBytes} B，完整汇总已归档 ref_id=${refId}，可调用 recall_archived_output({ref_id: "${refId}"}) 查阅]`
    : `\n\n[DAG 批次交接已按 ${Math.round(maxTotalBytes / 1024)} KiB 上限裁剪：原文 ${fullBytes} B]`;
  const footerBytes = Buffer.byteLength(footer, 'utf8');
  const bodyPool = Math.max(256, maxTotalBytes - footerBytes);
  const sepBytes = 2;
  const overhead = blocks.reduce((sum, b, idx) => sum + Buffer.byteLength(b.header, 'utf8') + 1 + (idx > 0 ? sepBytes : 0), 0);
  const perNodeBodyBudget = Math.max(64, Math.floor(Math.max(0, bodyPool - overhead) / Math.max(1, blocks.length)));

  const fitted = blocks
    .map((b) => {
      const clamped = clampUtf8Bytes(b.body, perNodeBodyBudget);
      return `${b.header}\n${clamped.text}${clamped.truncated ? '…' : ''}`;
    })
    .join('\n\n');
  const finalClamped = clampUtf8Bytes(fitted, bodyPool);
  return {
    text: finalClamped.text + footer,
    truncated: true,
    originalBytes: fullBytes,
    refId,
  };
}

function isTerminalStatus(status: SubagentTaskStatus): boolean {
  return status === 'completed' || status === 'failed' || status === 'cancelled';
}

/**
 * Per-task ordered persistence queue:
 * - Serializes `queued -> running -> completed|failed|cancelled` per `task_id` so out-of-order
 *   progress writes never race past a terminal status (preserving Go/PG conflict guards).
 * - Awaits terminal writes up to `terminalWaitMs` (default 3,000ms) and emits `subagent_persist_failed`
 *   warning ONLY on real timeout or persistence failure.
 */
export function createOrderedTaskPersister(opts: {
  persistTask?: (record: SubagentTaskRecord) => Promise<boolean | void> | boolean | void;
  emit: SseEmitter;
  terminalWaitMs?: number;
}) {
  const chains = new Map<string, Promise<void>>();
  const terminalWaitMs = Math.max(50, opts.terminalWaitMs ?? DEFAULT_SUBAGENT_TERMINAL_PERSIST_WAIT_MS);

  return async (record: SubagentTaskRecord): Promise<void> => {
    if (!opts.persistTask) return;
    const prev = chains.get(record.task_id) ?? Promise.resolve();
    const stepPromise = prev
      .catch(() => {})
      .then(async () => {
        const res = await opts.persistTask!(record);
        if (res === false) {
          throw new Error('persistTask returned false');
        }
      });
    const tail = stepPromise.catch(() => {});
    chains.set(record.task_id, tail);
    void tail.finally(() => {
      if (chains.get(record.task_id) === tail) chains.delete(record.task_id);
    });

    if (!isTerminalStatus(record.status)) return;

    let timer: ReturnType<typeof setTimeout> | undefined;
    try {
      await Promise.race([
        stepPromise,
        new Promise<never>((_, reject) => {
          timer = setTimeout(() => reject(new Error(`timeout after ${terminalWaitMs}ms`)), terminalWaitMs);
          timer.unref?.();
        }),
      ]);
    } catch (err) {
      const reason = err instanceof Error ? err.message : String(err);
      opts.emit({
        event: 'warning',
        data: {
          code: 'subagent_persist_failed',
          task_id: record.task_id,
          status: record.status,
          message: `子代理任务终态持久化失败 (${record.task_id}): ${reason}`,
        },
      });
    } finally {
      if (timer) clearTimeout(timer);
    }
  };
}
