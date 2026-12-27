import { createHash } from 'node:crypto';
import { memoryReceipt } from './memoryHistory.ts';
import type {
  DrainAndFlushResult,
  ReplayEventRecord,
  ReplayResponse,
  SseEvent,
  TurnTerminalPayload,
  TurnTerminalStatus,
} from '../types.ts';
import { fitPersistedImages } from './sessionImageBudget.ts';
import {
  SessionEntryConflictError,
  attachPayloadProvenance,
  computeStablePayloadSha256,
  isSyntheticToolSystemPayload,
  stripNulCharsDeep,
  type PiSessionEntry,
  type SessionStore,
} from './sessionStore.ts';

export { STEP_COMMIT_PERSIST_SOFT_LIMIT_BYTES } from './sessionImageBudget.ts';
export const DEFAULT_MAX_REPLAY_EVENTS = 512;
export const DEFAULT_REPLAY_RETENTION_MS = 5 * 60_000;
export const DEFAULT_MAX_RETAINED_REPLAYS = 64;

/** Bounded per-turn SSE event replay ring buffer (`turn_id`, monotonic `event_seq`, max 512). */
export class TurnReplayBuffer {
  readonly sessionId: string;
  readonly turnId: string;
  private readonly maxEvents: number;
  private readonly now: () => number;
  private readonly events: ReplayEventRecord[] = [];
  private latestSeq = 0;
  private lastUpdatedAt: number;

  constructor(opts: { sessionId: string; turnId: string; maxEvents?: number; now?: () => number }) {
    this.sessionId = opts.sessionId;
    this.turnId = opts.turnId;
    this.maxEvents = Math.max(1, Math.floor(opts.maxEvents ?? DEFAULT_MAX_REPLAY_EVENTS));
    this.now = opts.now ?? Date.now;
    this.lastUpdatedAt = this.now();
  }

  get updatedAt(): number { return this.lastUpdatedAt; }

  record(ev: SseEvent): ReplayEventRecord {
    const seq = ++this.latestSeq;
    const ts = this.now();
    this.lastUpdatedAt = ts;
    const rec: ReplayEventRecord = { seq, turn_id: this.turnId, event: ev.event, data: ev.data, timestamp: ts };
    this.events.push(rec);
    if (this.events.length > this.maxEvents) this.events.splice(0, this.events.length - this.maxEvents);
    return rec;
  }

  recordForDelivery(event: SseEvent, fenced: boolean): SseEvent {
    const { seq } = this.record(event);
    const data = event.data;
    return fenced && data && typeof data === 'object' && !Array.isArray(data)
      ? { ...event, data: { ...data, _kubea_replay_seq: seq } } : event;
  }

  replay(afterSeq = 0): ReplayResponse {
    const after = Math.max(0, Math.floor(Number.isFinite(afterSeq) ? afterSeq : 0));
    if (this.events.length === 0) {
      return { session_id: this.sessionId, turn_id: this.turnId, events: [], truncated: false, oldest_seq: 0, latest_seq: this.latestSeq };
    }
    const oldestSeq = this.events[0].seq;
    return {
      session_id: this.sessionId,
      turn_id: this.turnId,
      events: this.events.filter((e) => e.seq > after),
      truncated: after + 1 < oldestSeq,
      oldest_seq: oldestSeq,
      latest_seq: this.latestSeq,
    };
  }
}

export class SessionReplayRegistry {
  private readonly buffers = new Map<string, TurnReplayBuffer>();
  private readonly maxEventsPerTurn: number;
  private readonly maxBuffers: number;
  private readonly retentionMs: number;
  private readonly now: () => number;

  constructor(opts?: { maxEventsPerTurn?: number; maxBuffers?: number; retentionMs?: number; now?: () => number }) {
    this.maxEventsPerTurn = opts?.maxEventsPerTurn ?? DEFAULT_MAX_REPLAY_EVENTS;
    this.maxBuffers = Math.max(4, opts?.maxBuffers ?? DEFAULT_MAX_RETAINED_REPLAYS);
    this.retentionMs = Math.max(1000, opts?.retentionMs ?? DEFAULT_REPLAY_RETENTION_MS);
    this.now = opts?.now ?? Date.now;
  }

  private key(sessionId: string, turnId: string): string { return `${sessionId}\0${turnId}`; }

  createForTurn(sessionId: string, turnId: string): TurnReplayBuffer {
    this.prune();
    const buf = new TurnReplayBuffer({ sessionId, turnId, maxEvents: this.maxEventsPerTurn, now: this.now });
    const k = this.key(sessionId, turnId);
    this.buffers.delete(k);
    this.buffers.set(k, buf);
    while (this.buffers.size > this.maxBuffers) {
      const oldest = this.buffers.keys().next().value;
      if (!oldest) break;
      this.buffers.delete(oldest);
    }
    return buf;
  }

  getReplay(sessionId: string, turnId: string, afterSeq = 0): ReplayResponse | null {
    this.prune();
    return this.buffers.get(this.key(sessionId, turnId))?.replay(afterSeq) ?? null;
  }

  prune(): void {
    const cutoff = this.now() - this.retentionMs;
    for (const [k, buf] of this.buffers) {
      if (buf.updatedAt < cutoff) this.buffers.delete(k);
    }
  }
}

/** Deterministic step entry ID: `step-${turnId}-${stepId}-${entryOrdinal}` (<= 128 chars). */
export function formatStepEntryId(turnId: string, stepId: string, entryOrdinal: number): string {
  const cleanTurn = turnId.trim().replace(/[^a-zA-Z0-9_-]/g, '_');
  const cleanStep = stepId.trim().replace(/[^a-zA-Z0-9_-]/g, '_');
  const raw = `step-${cleanTurn}-${cleanStep}-${entryOrdinal}`;
  if (raw.length <= 128) return raw;
  const suffix = `-${cleanStep}-${entryOrdinal}`;
  const hash = createHash('sha256').update(raw, 'utf8').digest('hex').slice(0, 12);
  const maxTurn = Math.max(8, 128 - 6 - hash.length - suffix.length);
  return `step-${cleanTurn.slice(0, maxTurn)}-${hash}${suffix}`;
}

export function resolveTurnTerminalStatus(stopReason?: string, aborted?: boolean, hitMax?: boolean): TurnTerminalStatus {
  if (aborted || hitMax || stopReason === 'aborted' || stopReason === 'length') return 'interrupted';
  return stopReason === 'error' ? 'error' : 'completed';
}

export interface StepCommitNotification {
  entries: PiSessionEntry[];
  session_id: string;
  sdk_session_id: string;
  turn_id: string;
  step_id: string;
  owner_user_id: string;
  lease_generation: number;
  status: 'committed' | 'interrupted' | 'final';
  final_entry_id: string;
  last_entry_seq: number;
  payload_sha256: string;
}

export async function postStepCommitToGo(opts: {
  bffUrl: string;
  sidecarToken: string;
  mcpScopeToken?: string;
  payload: StepCommitNotification;
  fetchFn?: typeof fetch;
  timeoutMs?: number;
}): Promise<void> {
  const base = opts.bffUrl.trim().replace(/\/+$/, '');
  if (!base) throw new Error('step-commit requires a BFF endpoint');
  const scopeTok = opts.mcpScopeToken?.trim() ?? '';
  const res = await (opts.fetchFn ?? globalThis.fetch)(`${base}/api/agent/internal/turns/step-commit`, {
    method: 'POST',
    headers: {
      'content-type': 'application/json',
      ...(opts.sidecarToken ? { authorization: `Bearer ${opts.sidecarToken}` } : {}),
      ...(scopeTok ? { 'X-Kubea-MCP-Scope': scopeTok } : {}),
    },
    body: JSON.stringify(opts.payload),
    signal: AbortSignal.timeout(opts.timeoutMs ?? 8000),
  });
  if (res.status === 409) {
    const text = await res.text().catch(() => '');
    throw new SessionEntryConflictError(opts.payload.step_id, `step commit conflict or stale lease generation (409): ${text.slice(0, 200)}`);
  }
  await res.body?.cancel().catch(() => {});
  if (!res.ok) throw new Error(`remote step-commit failed (${res.status})`);
}

export interface StepCommitCursorSnapshot {
  committedMsgCount: number;
  lastEntryId: string;
  lastMessageEntryId: string;
  lastSeq: number;
  stepSeq: number;
  terminalCommitted: boolean;
  storageError: Error | null;
}

export interface StepCommitterOptions {
  sessionStore: SessionStore;
  sessionId: string;
  sdkSessionId: string;
  effectiveUserId?: string;
  turnId: string;
  initialParentId: string;
  initialMaxSeq: number;
  contextLength: number;
  mainModel: { name: string; provider: string; api: string };
  thinkingDisplay: 'summarized' | 'omitted';
  leaseGeneration?: number;
  mcpScopeToken?: string;
  notifyStepCommit?: (payload: StepCommitNotification) => Promise<void>;
  rejectedImageHashes?: () => string[];
  now?: () => number;
}

export interface CommitStepParams {
  allTurnMessages: readonly unknown[];
  pendingCompaction?: unknown;
  stepId?: string;
  finalize?: { status: TurnTerminalStatus; reason?: string; unconsumedQueued?: readonly unknown[] };
}

export interface CommitStepResult {
  committed: PiSessionEntry[];
  stepId: string;
  finalEntryId: string;
  terminalWritten: boolean;
}

interface CachedStepPlan {
  entries: PiSessionEntry[];
  nextMsgCount: number;
  nextCompactionDigest: string | null;
  lastMsgId: string;
  lastId: string;
  nextSeq: number;
  terminal: boolean;
}

/**
 * Shared incremental step persistence engine with one serialized `commitCursor`
 * shared across `finishTurn`, normal turn exit, and `SIGTERM`/`SIGINT` `drainAndFlush()`.
 * Retries send byte-identical payloads, and timeout NEVER advances cursor or fakes success.
 */
export class StepCommitter {
  advanceLeaseGeneration(generation: number): void {
    if (Number.isSafeInteger(generation) && generation > (this.opts.leaseGeneration ?? 0)) {
      this.opts.leaseGeneration = generation;
    }
  }

  private readonly opts: StepCommitterOptions;
  private readonly now: () => number;
  private committedMsgCount = 0;
  private lastEntryId: string;
  private lastMessageEntryId = '';
  private lastSeq: number;
  private stepSeq = 0;
  private lastCompactionDigest: string | null = null;
  private terminalCommitted = false;
  private storageError: Error | null = null;
  private readonly stepCache = new Map<string, CachedStepPlan>();
  private queue: Promise<unknown> = Promise.resolve();

  constructor(opts: StepCommitterOptions) {
    this.opts = opts;
    this.now = opts.now ?? Date.now;
    this.lastEntryId = opts.initialParentId;
    this.lastSeq = opts.initialMaxSeq;
  }

  getCursor(): StepCommitCursorSnapshot {
    return {
      committedMsgCount: this.committedMsgCount, lastEntryId: this.lastEntryId, lastMessageEntryId: this.lastMessageEntryId,
      lastSeq: this.lastSeq, stepSeq: this.stepSeq, terminalCommitted: this.terminalCommitted, storageError: this.storageError,
    };
  }

  hasCommittedAnything(): boolean { return this.committedMsgCount > 0 || this.stepSeq > 0 || this.terminalCommitted; }
  getStorageError(): Error | null { return this.storageError; }

  private enqueue<T>(fn: () => Promise<T>): Promise<T> {
    const run = this.queue.then(fn, fn);
    this.queue = run.then(() => undefined, () => undefined);
    return run;
  }

  private buildPayloadForMessage(m: unknown, isFirstTurnMsg: boolean, stepId: string): Record<string, unknown> {
    const anyMsg = m as { role?: string; provider?: string; api?: string; model?: string };
    let base: Record<string, unknown>;
    if (anyMsg.role === 'user') {
      base = { ...(m as Record<string, unknown>), _kubea_context_length: isFirstTurnMsg ? this.opts.contextLength : 0 };
    } else if (anyMsg.role === 'assistant') {
      const realModel = anyMsg.model && anyMsg.model !== '__kubea_main__' && anyMsg.model !== '__kubea_sub__' ? anyMsg.model : this.opts.mainModel.name;
      base = attachPayloadProvenance(m, {
        provider: anyMsg.provider || this.opts.mainModel.provider,
        api: anyMsg.api || this.opts.mainModel.api,
        model: realModel,
        thinking_display: this.opts.thinkingDisplay,
      }) as Record<string, unknown>;
    } else {
      base = { ...(m as Record<string, unknown>) };
    }
    const withMeta: Record<string, unknown> = stripNulCharsDeep({ ...memoryReceipt(base), _kubea_turn_id: this.opts.turnId, _kubea_step_id: stepId });
    withMeta._kubea_payload_sha256 = computeStablePayloadSha256('message', withMeta);
    return withMeta;
  }

  commitStep(params: CommitStepParams): Promise<CommitStepResult> {
    return this.enqueue(async () => {
      if (this.terminalCommitted) {
        return { committed: [], stepId: `s${this.stepSeq}`, finalEntryId: this.lastMessageEntryId, terminalWritten: false };
      }
      const cleanAll = params.allTurnMessages.filter((m) => !isSyntheticToolSystemPayload(m));
      const newSlice = cleanAll.slice(this.committedMsgCount);
      const unconsumed = (params.finalize?.unconsumedQueued ?? []).filter((m) => !isSyntheticToolSystemPayload(m));
      const cleanCompaction = params.pendingCompaction !== undefined ? stripNulCharsDeep(params.pendingCompaction) : undefined;
      const compDigest = cleanCompaction ? computeStablePayloadSha256('compaction', cleanCompaction) : null;
      const hasNewComp = Boolean(compDigest && compDigest !== this.lastCompactionDigest);
      const wantTerminal = Boolean(params.finalize && (newSlice.length > 0 || unconsumed.length > 0 || hasNewComp || this.hasCommittedAnything()));

      if (newSlice.length === 0 && unconsumed.length === 0 && !hasNewComp && !wantTerminal) {
        return { committed: [], stepId: `s${this.stepSeq}`, finalEntryId: this.lastMessageEntryId, terminalWritten: false };
      }

      const stepId = params.stepId?.trim() || (newSlice.length > 0 || hasNewComp || unconsumed.length > 0 ? `s${this.stepSeq + 1}` : 'terminal');
      let plan = this.stepCache.get(stepId);
      if (!plan) {
        const tsIso = new Date(this.now()).toISOString();
        let parentId = this.lastEntryId, seq = this.lastSeq + 1, lastMsgId = this.lastMessageEntryId, ordinal = 0;
        const entries: PiSessionEntry[] = [];
        const pushEntry = (type: string, payload: unknown, forcedStep = stepId, forcedOrd?: number) => {
          const entryId = formatStepEntryId(this.opts.turnId, forcedStep, forcedOrd ?? ordinal++);
          entries.push({ session_id: this.opts.sdkSessionId, user_id: this.opts.effectiveUserId ?? '', entry_id: entryId, parent_id: parentId, seq: seq++, entry_type: type, payload, created_at: tsIso });
          parentId = entryId;
          if (type === 'message') lastMsgId = entryId;
        };

        for (let i = 0; i < newSlice.length; i++) {
          pushEntry('message', this.buildPayloadForMessage(newSlice[i], this.committedMsgCount === 0 && i === 0, stepId));
        }
        for (const qm of unconsumed) {
          const qPayload = this.buildPayloadForMessage(qm, false, stepId);
          qPayload._kubea_queue_status = 'unconsumed';
          qPayload._kubea_payload_sha256 = computeStablePayloadSha256('message', qPayload);
          pushEntry('message', qPayload);
        }
        if (hasNewComp && cleanCompaction) {
          const compPayload = typeof cleanCompaction === 'object' && cleanCompaction !== null && !Array.isArray(cleanCompaction)
            ? { ...(cleanCompaction as Record<string, unknown>), _kubea_turn_id: this.opts.turnId, _kubea_step_id: stepId, _kubea_payload_sha256: compDigest }
            : cleanCompaction;
          pushEntry('compaction', compPayload);
        }
        if (wantTerminal && params.finalize) {
          const hashes = this.opts.rejectedImageHashes?.();
          const termPayload: TurnTerminalPayload & { _kubea_payload_sha256?: string } = stripNulCharsDeep({
            turn_id: this.opts.turnId, status: params.finalize.status, final_entry_id: lastMsgId,
            ...(hashes?.length ? { rejected_images: { api: this.opts.mainModel.api, model: this.opts.mainModel.name, hashes } } : {}),
            ...(this.opts.leaseGeneration !== undefined ? { lease_generation: this.opts.leaseGeneration } : {}),
            ...(params.finalize.reason ? { reason: params.finalize.reason } : {}),
          });
          termPayload._kubea_payload_sha256 = computeStablePayloadSha256('turn_terminal', termPayload);
          pushEntry('turn_terminal', termPayload, 'terminal', 0);
        }
        const fittedEntries = fitPersistedImages(entries);
        plan = { entries: fittedEntries, nextMsgCount: cleanAll.length, nextCompactionDigest: hasNewComp ? compDigest : this.lastCompactionDigest, lastMsgId, lastId: parentId, nextSeq: seq - 1, terminal: wantTerminal };
        this.stepCache.set(stepId, plan);
      }

      try {
        if (this.opts.notifyStepCommit) {
          const batchDigest = computeStablePayloadSha256('step_batch', plan.entries.map((e) => ({ entry_id: e.entry_id, entry_type: e.entry_type, payload: e.payload })));
          await this.opts.notifyStepCommit({
            entries: plan.entries,
            session_id: this.opts.sessionId, sdk_session_id: this.opts.sdkSessionId, turn_id: this.opts.turnId, step_id: stepId,
            owner_user_id: this.opts.effectiveUserId ?? '', lease_generation: this.opts.leaseGeneration ?? 1,
            status: plan.terminal ? (params.finalize?.status === 'completed' ? 'final' : 'interrupted') : 'committed',
            final_entry_id: plan.lastMsgId, last_entry_seq: plan.nextSeq, payload_sha256: batchDigest,
          });
        } else {
          await this.opts.sessionStore.appendEntries(
            this.opts.sdkSessionId,
            this.opts.effectiveUserId,
            plan.entries,
            this.opts.mcpScopeToken ? { mcpScopeToken: this.opts.mcpScopeToken } : undefined,
          );
        }
      } catch (err) {
        this.storageError = err instanceof Error ? err : new Error(String(err));
        throw this.storageError;
      }

      this.committedMsgCount = plan.nextMsgCount;
      this.lastEntryId = plan.lastId;
      this.lastMessageEntryId = plan.lastMsgId;
      this.lastSeq = plan.nextSeq;
      if (stepId !== 'terminal') this.stepSeq += 1;
      this.lastCompactionDigest = plan.nextCompactionDigest;
      if (plan.terminal) this.terminalCommitted = true;
      this.storageError = null;
      this.stepCache.delete(stepId);
      return { committed: plan.entries, stepId, finalEntryId: plan.lastMsgId, terminalWritten: plan.terminal };
    });
  }

  async drainAndFlush(opts: {
    getMessages: () => readonly unknown[];
    getPendingCompaction?: () => unknown;
    reason?: string;
    timeoutMs: number;
  }): Promise<{ ok: boolean; timedOut: boolean; error?: string }> {
    const flushPromise = this.commitStep({
      allTurnMessages: opts.getMessages(),
      pendingCompaction: opts.getPendingCompaction?.(),
      finalize: { status: 'interrupted', reason: opts.reason ?? 'sidecar_shutdown' },
    }).then(
      () => ({ ok: true as const, timedOut: false as const }),
      (err) => ({ ok: false as const, timedOut: false as const, error: err instanceof Error ? err.message : String(err) }),
    );
    let timer: ReturnType<typeof setTimeout> | undefined;
    const timeoutPromise = new Promise<{ ok: false; timedOut: true; error: string }>((resolve) => {
      timer = setTimeout(() => resolve({ ok: false, timedOut: true, error: 'drain_flush_timeout' }), Math.max(1, Math.floor(opts.timeoutMs)));
      // During shutdown this deadline may be the last handle keeping Node alive.
    });
    try { return await Promise.race([flushPromise, timeoutPromise]); } finally { if (timer) clearTimeout(timer); }
  }
}

export async function drainActiveCommitters(
  sessions: ReadonlyArray<{
    committer: StepCommitter | null;
    getTurnMessages: () => readonly unknown[];
    getPendingCompaction: () => unknown;
    abort: () => void;
  }>,
  timeoutMs: number,
  now: () => number = Date.now,
): Promise<DrainAndFlushResult> {
  if (sessions.length === 0) return { drained: true, flushed: 0, failed: 0, timedOut: false };
  let flushed = 0, failed = 0, timedOut = false;
  const deadline = now() + Math.max(1, timeoutMs);
  for (const s of sessions) s.abort();
  await Promise.all(
    sessions.map(async (s) => {
      if (!s.committer) return;
      const res = await s.committer.drainAndFlush({
        getMessages: s.getTurnMessages, getPendingCompaction: s.getPendingCompaction,
        reason: 'sidecar_shutdown', timeoutMs: Math.max(1, deadline - now()),
      });
      if (res.timedOut) { timedOut = true; failed += 1; }
      else if (!res.ok) { failed += 1; }
      else { flushed += 1; }
    }),
  );
  return { drained: !timedOut && failed === 0, flushed, failed, timedOut };
}
