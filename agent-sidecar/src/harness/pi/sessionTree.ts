import { createHash } from 'node:crypto';
import { stripThinkTags } from '../../thinking.ts';
import { simplifyTranscriptMessages, toolPreview } from '../historyFormat.ts';
import { projectMemoryHistory } from './memoryHistory.ts';
import type { HistoryMessage, TurnTerminalStatus } from '../types.ts';
import type { PiModelProvenance, PiSessionEntry } from './sessionStore.ts';

export type SessionTreeErrorCode =
  | 'leaf_not_found'
  | 'missing_parent'
  | 'cycle_detected'
  | 'split_tool_batch'
  | 'owner_mismatch'
  | 'session_mismatch';

export class SessionTreeError extends Error {
  readonly code: SessionTreeErrorCode;
  readonly entryId?: string;
  readonly details?: Record<string, unknown>;

  constructor(
    code: SessionTreeErrorCode,
    message: string,
    opts?: { entryId?: string; details?: Record<string, unknown> },
  ) {
    super(message);
    this.name = 'SessionTreeError';
    this.code = code;
    this.entryId = opts?.entryId;
    this.details = opts?.details;
  }
}

export class SessionEntryConflictError extends Error {
  readonly status = 409;
  readonly code = 'entry_payload_conflict';
  readonly entryId: string;

  constructor(entryId: string, message?: string) {
    super(message ?? `session entry conflict for ${entryId}: payload mismatch (409)`);
    this.name = 'SessionEntryConflictError';
    this.entryId = entryId;
  }
}

/**
 * Produce a canonical JSON string with recursively sorted object keys so identical payloads
 * always yield identical SHA-256 digests regardless of key insertion order.
 */
export function canonicalJsonStringify(value: unknown): string {
  if (value === null || typeof value !== 'object') {
    return JSON.stringify(value);
  }
  if (Array.isArray(value)) {
    return `[${value.map((item) => (item === undefined ? 'null' : canonicalJsonStringify(item))).join(',')}]`;
  }
  const rec = value as Record<string, unknown>;
  const keys = Object.keys(rec)
    .filter((k) => rec[k] !== undefined)
    .sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
  return `{${keys.map((k) => `${JSON.stringify(k)}:${canonicalJsonStringify(rec[k])}`).join(',')}}`;
}

/**
 * Compute deterministic SHA-256 hex digest over `(entryType, payload)` excluding volatile digest metadata.
 */
export function computeStablePayloadSha256(entryType: string, payload: unknown): string {
  let normalized = payload;
  if (payload && typeof payload === 'object' && !Array.isArray(payload)) {
    const rec = { ...(payload as Record<string, unknown>) };
    delete rec._kubea_payload_sha256;
    normalized = rec;
  }
  return createHash('sha256')
    .update(`${entryType}\n${canonicalJsonStringify(normalized)}`, 'utf8')
    .digest('hex');
}

export function isStrictConflictEntry(entry: Pick<PiSessionEntry, 'entry_id' | 'entry_type' | 'payload'>): boolean {
  if (entry.entry_id.startsWith('step-')) return true;
  if (entry.entry_type === 'turn_terminal') return true;
  if (entry.payload && typeof entry.payload === 'object' && !Array.isArray(entry.payload)) {
    const rec = entry.payload as Record<string, unknown>;
    if (typeof rec._kubea_payload_sha256 === 'string' && rec._kubea_payload_sha256.length > 0) return true;
    if (typeof rec._kubea_step_id === 'string' && rec._kubea_step_id.length > 0) return true;
  }
  return false;
}

/**
 * Detect whether a session's entry graph contains any branching (two distinct entries sharing a parent_id).
 */
export function detectBranchedSession(entries: readonly PiSessionEntry[]): boolean {
  const seenParents = new Set<string>();
  let rootCount = 0;
  for (const e of entries) {
    if (!e.parent_id) {
      rootCount += 1;
      if (rootCount > 1) return true;
      continue;
    }
    if (seenParents.has(e.parent_id)) return true;
    seenParents.add(e.parent_id);
  }
  return false;
}

/**
 * Validate that a root-to-leaf entry chain never splits an assistant tool-call / tool-result batch in half
 * and never contains orphan tool results lacking their matching assistant toolCall.
 */
export function validateToolBatchesIntact(chain: readonly PiSessionEntry[]): void {
  let pendingCallIds: Set<string> | null = null;
  let pendingAssistantEntryId = '';

  const assertNoPending = (contextEntryId?: string) => {
    if (pendingCallIds && pendingCallIds.size > 0) {
      throw new SessionTreeError(
        'split_tool_batch',
        `Session branch splits tool-call batch from ${pendingAssistantEntryId}; missing tool results for: ${[...pendingCallIds].join(', ')}`,
        {
          entryId: contextEntryId ?? pendingAssistantEntryId,
          details: { assistant_entry_id: pendingAssistantEntryId, missing_tool_call_ids: [...pendingCallIds] },
        },
      );
    }
  };

  for (const e of chain) {
    if (e.entry_type !== 'message' || !e.payload || typeof e.payload !== 'object' || Array.isArray(e.payload)) {
      continue;
    }
    const msg = e.payload as {
      role?: string;
      content?: unknown;
      stopReason?: string;
      toolCallId?: string;
    };
    if (msg.role === 'assistant') {
      assertNoPending(e.entry_id);
      pendingCallIds = null;
      pendingAssistantEntryId = '';
      const blocks = Array.isArray(msg.content) ? msg.content : [];
      const callIds = blocks
        .filter((b): b is { type: string; id: string } => Boolean(b && typeof b === 'object' && (b as { type?: string }).type === 'toolCall' && typeof (b as { id?: string }).id === 'string'))
        .map((b) => b.id);
      if (callIds.length > 0 && msg.stopReason !== 'aborted' && msg.stopReason !== 'error') {
        pendingCallIds = new Set(callIds);
        pendingAssistantEntryId = e.entry_id;
      }
    } else if (msg.role === 'toolResult') {
      const tid = typeof msg.toolCallId === 'string' ? msg.toolCallId : '';
      if (!pendingCallIds || !tid || !pendingCallIds.has(tid)) {
        throw new SessionTreeError(
          'split_tool_batch',
          `Orphan or mismatched toolResult (${tid || 'unknown'}) in session branch at entry ${e.entry_id}`,
          { entryId: e.entry_id, details: { tool_call_id: tid } },
        );
      }
      pendingCallIds.delete(tid);
      if (pendingCallIds.size === 0) {
        pendingCallIds = null;
        pendingAssistantEntryId = '';
      }
    } else if (msg.role === 'user') {
      assertNoPending(e.entry_id);
    }
  }
  assertNoPending();
}

export interface TraverseSessionTreeOptions {
  activeLeafEntryId?: string;
  expectedSessionId?: string;
  expectedUserId?: string;
}

export interface TraverseSessionTreeResult {
  entries: PiSessionEntry[];
  branched: boolean;
  activeLeafEntryId: string;
  maxSeq: number;
}

/**
 * Reconstruct active session entries:
 * - When `activeLeafEntryId` is provided: walks strictly along `parent_id` ancestors from leaf to root,
 *   excluding sibling branches and compactions from other branches; rejects missing leaf, missing parent,
 *   cycles, owner/session mismatches, and split tool-call/tool-result batches with `SessionTreeError`.
 * - When `activeLeafEntryId` is omitted/empty: preserves linear `seq ASC` order 100%.
 */
export function traverseSessionTree(
  entries: readonly PiSessionEntry[],
  opts?: TraverseSessionTreeOptions,
): TraverseSessionTreeResult {
  const maxSeq = entries.reduce((m, e) => (e.seq > m ? e.seq : m), 0);
  const branched = detectBranchedSession(entries);
  const leafId = opts?.activeLeafEntryId?.trim() ?? '';

  if (!leafId) {
    const linear = [...entries].sort((a, b) => a.seq - b.seq);
    return {
      entries: linear,
      branched,
      activeLeafEntryId: linear.at(-1)?.entry_id ?? '',
      maxSeq,
    };
  }

  const byId = new Map<string, PiSessionEntry>();
  for (const e of entries) {
    if (e.entry_id) byId.set(e.entry_id, e);
  }

  const leaf = byId.get(leafId);
  if (!leaf) {
    throw new SessionTreeError('leaf_not_found', `Active leaf entry not found: ${leafId}`, { entryId: leafId });
  }

  const chainReversed: PiSessionEntry[] = [];
  const visited = new Set<string>();
  let cur: PiSessionEntry | undefined = leaf;

  while (cur) {
    if (visited.has(cur.entry_id)) {
      throw new SessionTreeError('cycle_detected', `Cycle detected in session tree at entry ${cur.entry_id}`, {
        entryId: cur.entry_id,
      });
    }
    if (opts?.expectedSessionId && cur.session_id && cur.session_id !== opts.expectedSessionId) {
      throw new SessionTreeError('session_mismatch', `Entry ${cur.entry_id} belongs to session ${cur.session_id}`, {
        entryId: cur.entry_id,
      });
    }
    if (opts?.expectedUserId && cur.user_id && cur.user_id !== opts.expectedUserId) {
      throw new SessionTreeError('owner_mismatch', `Entry ${cur.entry_id} belongs to a different user`, {
        entryId: cur.entry_id,
      });
    }
    visited.add(cur.entry_id);
    chainReversed.push(cur);

    if (!cur.parent_id) break;
    const parent = byId.get(cur.parent_id);
    if (!parent) {
      throw new SessionTreeError(
        'missing_parent',
        `Missing parent entry ${cur.parent_id} referenced by ${cur.entry_id}`,
        { entryId: cur.entry_id, details: { missing_parent_id: cur.parent_id } },
      );
    }
    cur = parent;
  }

  const chain = chainReversed.reverse();
  validateToolBatchesIntact(chain);
  return {
    entries: chain,
    branched: branched || chain.length < entries.length,
    activeLeafEntryId: leafId,
    maxSeq,
  };
}

function isSyntheticToolSystem(payload: unknown): boolean {
  if (!payload || typeof payload !== 'object' || Array.isArray(payload)) return false;
  const rec = payload as { role?: unknown; toolsAdded?: unknown; toolsRemoved?: unknown; content?: unknown };
  if (rec.role !== 'system') return false;
  return (
    Array.isArray(rec.toolsAdded) ||
    Array.isArray(rec.toolsRemoved) ||
    rec.content === '' ||
    rec.content === undefined
  );
}

// 旧 Pi 记录没有前缀长度，只匹配回合首条用户消息的完整上下文行。
const legacyContextHeader = /^\[当前上下文\] (?:(?:集群: [^，\s]+(?:，命名空间: [^，\s]+)?|命名空间: [^，\s]+)(?:，告警: [^\r\n]+)?|告警: [^\r\n]+)\n\n/;

function visibleUserText(text: string, contextLength: unknown, firstInTurn: boolean): string {
  if (!text.startsWith('[当前上下文] ')) return text;
  if (contextLength === undefined) return firstInTurn ? text.replace(legacyContextHeader, '') : text;
  if (typeof contextLength !== 'number' || !Number.isInteger(contextLength) ||
      contextLength <= 0 || contextLength > text.length || !text.startsWith('\n\n', contextLength - 2)) return text;
  return text.slice(contextLength);
}

/**
 * Convert stored Pi session entries into HistoryMessage[] for GET /session/:id/messages.
 * - Optional `activeLeafEntryId` traverses strictly along `parent_id` ancestors first.
 * - Old-Client Recovery Safety (§7.1, commit `710f241`): for turns using step-level commits
 *   (`turn_terminal` protocol or `step-*` entries), omits `stop_reason: 'stop'` from intermediate
 *   or interrupted assistant messages (preserving raw `stopReason` in storage) and ONLY exposes
 *   `stop_reason: 'stop'` on the `final_entry_id` of a `completed` turn.
 * - Legacy sessions without `turn_terminal` or `step-*` retain existing recovery rules verbatim.
 */
export function entriesToHistoryMessages(
  rawEntries: readonly PiSessionEntry[],
  opts?: { thinkingDisplay?: 'summarized' | 'omitted'; activeLeafEntryId?: string },
): HistoryMessage[] {
  const entries = projectMemoryHistory(opts?.activeLeafEntryId?.trim()
    ? traverseSessionTree(rawEntries, { activeLeafEntryId: opts.activeLeafEntryId }).entries
    : rawEntries);

  const terminalByTurn = new Map<string, { status: TurnTerminalStatus; finalEntryId: string }>();
  const stepProtocolTurns = new Set<string>();

  for (const e of entries) {
    if (e.entry_type === 'turn_terminal' && e.payload && typeof e.payload === 'object' && !Array.isArray(e.payload)) {
      const p = e.payload as { turn_id?: unknown; status?: unknown; final_entry_id?: unknown };
      const tid = typeof p.turn_id === 'string' ? p.turn_id.trim() : '';
      const status = p.status === 'completed' || p.status === 'interrupted' || p.status === 'error' ? p.status : undefined;
      const finalId = typeof p.final_entry_id === 'string' ? p.final_entry_id.trim() : '';
      if (tid && status) {
        stepProtocolTurns.add(tid);
        terminalByTurn.set(tid, { status, finalEntryId: finalId });
      }
      continue;
    }
    if (e.entry_type === 'message' && e.payload && typeof e.payload === 'object' && !Array.isArray(e.payload)) {
      const p = e.payload as { _kubea_turn_id?: unknown; _kubea_step_id?: unknown };
      const tid = typeof p._kubea_turn_id === 'string' ? p._kubea_turn_id.trim() : '';
      if (tid && (e.entry_id.startsWith('step-') || (typeof p._kubea_step_id === 'string' && p._kubea_step_id.length > 0))) {
        stepProtocolTurns.add(tid);
      }
    }
  }

  const out: HistoryMessage[] = [];
  let previousTurnId: string | undefined;
  for (const e of entries) {
    if (e.entry_type !== 'message') continue;
    if (isSyntheticToolSystem(e.payload)) continue;
    const msg = (e.payload ?? {}) as {
      role?: string;
      content?: unknown;
      stopReason?: unknown;
      toolCallId?: string;
      toolName?: string;
      isError?: boolean;
      thinking_display?: string;
      _kubea_provenance?: Partial<PiModelProvenance>;
      _kubea_turn_id?: string;
      _kubea_context_length?: number;
      usage?: { input?: number; output?: number; cacheRead?: number; cacheWrite?: number };
    };
    const identity = typeof msg._kubea_turn_id === 'string' && msg._kubea_turn_id
      ? { turn_id: msg._kubea_turn_id }
      : {};
    const firstInTurn = !identity.turn_id || identity.turn_id !== previousTurnId;
    previousTurnId = identity.turn_id;
    const isOmitted =
      opts?.thinkingDisplay === 'omitted' ||
      msg._kubea_provenance?.thinking_display === 'omitted' ||
      msg.thinking_display === 'omitted';
    if (msg.role === 'user') {
      for (const m of simplifyTranscriptMessages([{ type: 'user', message: msg }])) {
        out.push({ ...m, ...identity, text: visibleUserText(m.text, msg._kubea_context_length, firstInTurn) });
      }
    } else if (msg.role === 'assistant') {
      const blocks = Array.isArray(msg.content) ? msg.content : [];
      const rawText = blocks
        .filter((b: { type?: string }) => b?.type === 'text')
        .map((b: { text?: string }) => b.text ?? '')
        .join('');
      const text = isOmitted ? stripThinkTags(rawText) : rawText;
      const thinking = isOmitted
        ? ''
        : blocks
            .filter((b: { type?: string }) => b?.type === 'thinking')
            .map((b: { thinking?: string; text?: string }) => b.thinking ?? b.text ?? '')
            .filter(Boolean)
            .join('\n\n');
      const tools = blocks
        .filter((b: { type?: string }) => b?.type === 'toolCall')
        .map((b: { id?: string; name?: string; arguments?: unknown }) => ({
          id: b.id,
          name: b.name,
          input: b.arguments,
          parent_id: null,
        }));
      const u = msg.usage;
      const usage =
        u && ((u.input ?? 0) + (u.output ?? 0) + (u.cacheRead ?? 0) + (u.cacheWrite ?? 0)) > 0
          ? {
              input_tokens: u.input ?? 0,
              cache_read_input_tokens: u.cacheRead ?? 0,
              cache_creation_input_tokens: u.cacheWrite ?? 0,
              output_tokens: u.output ?? 0,
            }
          : undefined;
      const reason = msg.stopReason;
      let stopReason: HistoryMessage['stop_reason'] =
        reason === 'stop' || reason === 'error' || reason === 'aborted' ||
        reason === 'length' || reason === 'toolUse'
          ? reason
          : undefined;

      // Old-client recovery guard: step-committed turns expose `stop_reason: 'stop'` ONLY on the
      // `final_entry_id` of a `completed` turn; intermediate/unterminated stops omit `stop_reason`.
      if (stopReason === 'stop' && identity.turn_id && stepProtocolTurns.has(identity.turn_id)) {
        const term = terminalByTurn.get(identity.turn_id);
        if (!term || term.status !== 'completed' || term.finalEntryId !== e.entry_id) {
          stopReason = undefined;
        }
      }

      if (text || thinking || tools.length > 0 || stopReason || identity.turn_id) {
        out.push({
          ...identity,
          role: 'assistant',
          ...(stopReason ? { stop_reason: stopReason } : {}),
          text,
          ...(thinking ? { thinking } : {}),
          ...(usage ? { usage } : {}),
          tools,
          results: [],
        });
      }
    } else if (msg.role === 'toolResult') {
      const blocks = Array.isArray(msg.content) ? msg.content : [];
      const text =
        blocks
          .filter((b: { type?: string }) => b?.type === 'text')
          .map((b: { text?: string }) => b.text ?? '')
          .join('') ||
        (blocks.some((b: { type?: string }) => b?.type === 'image') ? '[图片内容]' : '');
      out.push({
        ...identity,
        role: 'user',
        text: '',
        tools: [],
        results: [
          {
            tool_use_id: msg.toolCallId,
            is_error: Boolean(msg.isError),
            ...toolPreview(text),
          },
        ],
      });
    }
  }
  return out;
}

export interface SessionTreeSummary {
  total_entries: number;
  active_entries: number;
  branched: boolean;
  active_leaf_entry_id: string;
  branch_points: string[];
  nodes: Array<{
    entry_id: string;
    parent_id: string;
    seq: number;
    entry_type: string;
    role?: string;
    turn_id?: string;
    created_at: string;
    on_active_branch: boolean;
  }>;
}

export function summarizeSessionTree(
  entries: readonly PiSessionEntry[],
  activeLeafEntryId?: string,
): SessionTreeSummary {
  const sorted = [...entries].sort((a, b) => a.seq - b.seq);
  const childCount = new Map<string, number>();
  for (const e of sorted) {
    if (e.parent_id) childCount.set(e.parent_id, (childCount.get(e.parent_id) ?? 0) + 1);
  }
  const branchPoints = [...childCount.entries()].filter(([, n]) => n > 1).map(([id]) => id);
  let activeSet = new Set<string>();
  let resolvedLeaf = activeLeafEntryId?.trim() || sorted.at(-1)?.entry_id || '';
  try {
    const res = traverseSessionTree(sorted, activeLeafEntryId ? { activeLeafEntryId } : undefined);
    activeSet = new Set(res.entries.map((e) => e.entry_id));
    resolvedLeaf = res.activeLeafEntryId;
  } catch {
    activeSet = new Set(sorted.map((e) => e.entry_id));
  }
  return {
    total_entries: sorted.length,
    active_entries: activeSet.size,
    branched: branchPoints.length > 0 || activeSet.size < sorted.length,
    active_leaf_entry_id: resolvedLeaf,
    branch_points: branchPoints,
    nodes: sorted.map((e) => {
      const p = e.payload && typeof e.payload === 'object' ? (e.payload as { role?: string; _kubea_turn_id?: string; turn_id?: string }) : undefined;
      return {
        entry_id: e.entry_id,
        parent_id: e.parent_id,
        seq: e.seq,
        entry_type: e.entry_type,
        ...(p?.role ? { role: p.role } : {}),
        ...(p?._kubea_turn_id || p?.turn_id ? { turn_id: p._kubea_turn_id ?? p.turn_id } : {}),
        created_at: e.created_at,
        on_active_branch: activeSet.has(e.entry_id),
      };
    }),
  };
}

export function createScopedSessionStoreView(
  sessionStore: {
    readonly mode: 'local' | 'remote';
    listEntries(sid: string, uid?: string, opts?: { activeLeafEntryId?: string; branched?: boolean; mcpScopeToken?: string }): Promise<PiSessionEntry[]>;
    listEntriesDetailed?(sid: string, uid?: string, opts?: { activeLeafEntryId?: string; branched?: boolean; mcpScopeToken?: string }): Promise<{ entries: PiSessionEntry[]; status: string; error?: string; truncated?: boolean; corruptLines?: number; recoveredTrailingLine?: boolean; activeLeafEntryId?: string; branched?: boolean; maxSeq?: number }>;
    appendEntries(sid: string, uid: string | undefined, entries: PiSessionEntry[], opts?: { mcpScopeToken?: string }): Promise<number>;
  },
  opts: { activeLeafEntryId?: string; branched?: boolean; mcpScopeToken?: string },
) {
  if (!opts.activeLeafEntryId?.trim() && !opts.branched && !opts.mcpScopeToken?.trim()) return sessionStore;
  const listOpts = { activeLeafEntryId: opts.activeLeafEntryId, branched: opts.branched, mcpScopeToken: opts.mcpScopeToken };
  return {
    mode: sessionStore.mode,
    listEntries: (sid: string, uid?: string) => sessionStore.listEntries(sid, uid, listOpts),
    ...(sessionStore.listEntriesDetailed
      ? { listEntriesDetailed: (sid: string, uid?: string) => sessionStore.listEntriesDetailed!(sid, uid, listOpts) }
      : {}),
    appendEntries: (sid: string, uid: string | undefined, entries: PiSessionEntry[]) =>
      sessionStore.appendEntries(sid, uid, entries, opts.mcpScopeToken ? { mcpScopeToken: opts.mcpScopeToken } : undefined),
  };
}

export async function loadTurnInitialEntries(
  sessionStore: {
    listEntries(sid: string, uid?: string, opts?: { activeLeafEntryId?: string; branched?: boolean; mcpScopeToken?: string }): Promise<PiSessionEntry[]>;
    listEntriesDetailed?(sid: string, uid?: string, opts?: { activeLeafEntryId?: string; branched?: boolean; mcpScopeToken?: string }): Promise<{ entries: PiSessionEntry[]; status: string; error?: string; activeLeafEntryId?: string; maxSeq?: number; truncated?: boolean; branched?: boolean }>;
  },
  sdkSessionId: string,
  userId: string | undefined,
  opts: { activeLeafEntryId?: string; branched?: boolean; mcpScopeToken?: string },
): Promise<{ entries: PiSessionEntry[]; initialParentId: string; initialMaxSeq: number; branched?: boolean }> {
  if (sessionStore.listEntriesDetailed) {
    const detailed = await sessionStore.listEntriesDetailed(sdkSessionId, userId, opts);
    if (detailed.status === 'forbidden' || detailed.status === 'error' || detailed.status === 'corrupt' ||
        detailed.status === 'truncated' || detailed.truncated || (detailed.status === 'not_found' && (opts.branched || opts.activeLeafEntryId))) {
      throw new Error(detailed.error ?? `session read failed (${detailed.status})`);
    }
    return {
      entries: detailed.entries,
      branched: detailed.branched,
      initialParentId: detailed.activeLeafEntryId ?? detailed.entries.at(-1)?.entry_id ?? '',
      initialMaxSeq: detailed.maxSeq ?? detailed.entries.reduce((m, e) => (e.seq > m ? e.seq : m), 0),
    };
  }
  const entries = await sessionStore.listEntries(sdkSessionId, userId, opts);
  return {
    entries,
    initialParentId: entries.at(-1)?.entry_id ?? '',
    initialMaxSeq: entries.reduce((m, e) => (e.seq > m ? e.seq : m), 0),
  };
}

// A branch can end on a user message before a later tool in that same turn.
// Only a completed terminal on the ancestor chain proves all its tasks are visible.
export function visibleArchiveTurns(current: string, ancestors: readonly PiSessionEntry[]): Set<string> {
  const visible = new Set([current]);
  for (const entry of ancestors) {
    if (entry.entry_type !== 'turn_terminal') continue;
    const term = entry.payload as { status?: string; turn_id?: string } | null;
    if (term?.status === 'completed' && term.turn_id) visible.add(term.turn_id);
  }
  return visible;
}
