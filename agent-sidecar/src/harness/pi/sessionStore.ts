import { randomUUID } from 'node:crypto';
import { memoryReceipt } from './memoryHistory.ts';
import { constants } from 'node:fs';
import { mkdir, open } from 'node:fs/promises';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { sanitizeUserId, verifyConfinedDir, verifyConfinedRegularFile, verifyNoSymlinkSegments } from '../../userConfigDir.ts';
import { PI_SESSION_PREFIX, stripPiPrefix, type SessionReadStatus } from '../types.ts';
import { fitPersistedImages, STEP_COMMIT_PERSIST_SOFT_LIMIT_BYTES } from './sessionImageBudget.ts';
import {
  SessionEntryConflictError,
  SessionTreeError,
  computeStablePayloadSha256,
  detectBranchedSession,
  entriesToHistoryMessages,
  isStrictConflictEntry,
  traverseSessionTree,
} from './sessionTree.ts';

export {
  SessionEntryConflictError,
  SessionTreeError,
  computeStablePayloadSha256,
  detectBranchedSession,
  entriesToHistoryMessages,
  traverseSessionTree,
};

const O_NOFOLLOW_FLAG = constants.O_NOFOLLOW ?? 0;

export interface PiModelProvenance {
  provider: string;
  api: string;
  model: string;
  thinking_display?: 'summarized' | 'omitted';
}

export interface PiSessionEntry {
  session_id: string;
  user_id: string;
  entry_id: string;
  parent_id: string;
  seq: number;
  entry_type: string;
  payload: unknown;
  created_at: string;
}

export interface PiSessionEntriesReadResult {
  entries: PiSessionEntry[];
  status: SessionReadStatus;
  error?: string;
  truncated?: boolean;
  corruptLines?: number;
  recoveredTrailingLine?: boolean;
  activeLeafEntryId?: string;
  branched?: boolean;
  maxSeq?: number;
}

export interface ListEntriesOptions {
  activeLeafEntryId?: string;
  branched?: boolean;
  mcpScopeToken?: string;
}

export interface AppendEntriesOptions {
  mcpScopeToken?: string;
}

export interface SessionStore {
  readonly mode: 'local' | 'remote';
  listEntries(sessionId: string, userId?: string, opts?: ListEntriesOptions): Promise<PiSessionEntry[]>;
  listEntriesDetailed?(sessionId: string, userId?: string, opts?: ListEntriesOptions): Promise<PiSessionEntriesReadResult>;
  appendEntries(sessionId: string, userId: string | undefined, entries: PiSessionEntry[], opts?: AppendEntriesOptions): Promise<number>;
}

/**
 * Detect SDK synthetic `role: 'system'` entries emitted by Pi 1.10.0 `declareToolChanges`
 * (`toolsAdded` / `toolsRemoved` or empty synthetic system markers).
 * These MUST NEVER be persisted into `agent_session_entries` or replayed across turns
 * so cross-turn replay cannot inherit stale tool declarations or permissions.
 */
export function isSyntheticToolSystemPayload(payload: unknown): boolean {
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

export function filterSyntheticToolSystemEntries(entries: readonly PiSessionEntry[]): PiSessionEntry[] {
  return entries.filter((e) => !(e.entry_type === 'message' && isSyntheticToolSystemPayload(e.payload)));
}

/**
 * Recursively strip NUL (`\0`) chars from JSON-like payloads before persistence so PostgreSQL
 * `jsonb` never rejects entries with SQLSTATE 22P05. Zero-allocation fast path when clean.
 */
export function stripNulCharsDeep<T>(value: T): T {
  if (typeof value === 'string') {
    return (value.includes('\0') ? value.replaceAll('\0', '') : value) as T;
  }
  if (Array.isArray(value)) {
    let out: unknown[] | null = null;
    for (let i = 0; i < value.length; i++) {
      const cleaned = stripNulCharsDeep(value[i]);
      if (cleaned !== value[i] && !out) out = value.slice(0, i);
      if (out) out.push(cleaned);
    }
    return (out ?? value) as T;
  }
  if (value && typeof value === 'object') {
    const proto = Object.getPrototypeOf(value);
    if (proto !== Object.prototype && proto !== null) return value;
    const src = value as Record<string, unknown>;
    let out: Record<string, unknown> | null = null;
    for (const key of Object.keys(src)) {
      const cleanKey = key.includes('\0') ? key.replaceAll('\0', '') : key;
      const cleaned = stripNulCharsDeep(src[key]);
      if ((cleanKey !== key || cleaned !== src[key]) && !out) {
        out = {};
        for (const prev of Object.keys(src)) {
          if (prev === key) break;
          out[prev] = src[prev];
        }
      }
      if (out) out[cleanKey] = cleaned;
    }
    return (out ?? value) as T;
  }
  return value;
}

export function buildTurnPersistEntries(opts: {
  sdkSessionId: string;
  effectiveUserId?: string;
  turnId: string;
  prevEntries: readonly PiSessionEntry[];
  newMessages: readonly unknown[];
  contextLength: number;
  mainModel: { name: string; provider: string; api: string };
  thinkingDisplay: 'summarized' | 'omitted';
  pendingCompaction?: unknown;
  nowMs: number;
}): PiSessionEntry[] {
  let seq = opts.prevEntries.length > 0 ? opts.prevEntries[opts.prevEntries.length - 1].seq + 1 : 1;
  let parentId = opts.prevEntries.length > 0 ? opts.prevEntries[opts.prevEntries.length - 1].entry_id : '';
  const tsIso = new Date(opts.nowMs).toISOString();
  const makeEntry = (type: string, payload: unknown): PiSessionEntry => {
    const entryId = `ent-${randomUUID().slice(0, 12)}`;
    const cleaned = stripNulCharsDeep(type === 'message' ? memoryReceipt(payload) : payload);
    const entry: PiSessionEntry = {
      session_id: opts.sdkSessionId,
      user_id: opts.effectiveUserId ?? '',
      entry_id: entryId,
      parent_id: parentId,
      seq: seq++,
      entry_type: type,
      payload: type === 'message' && cleaned && typeof cleaned === 'object' ? { ...(cleaned as Record<string, unknown>), _kubea_turn_id: opts.turnId } : cleaned,
      created_at: tsIso,
    };
    parentId = entryId;
    return entry;
  };
  const out = opts.newMessages
    .filter((m) => !isSyntheticToolSystemPayload(m))
    .map((m, index) => {
      const anyMsg = m as { role?: string; provider?: string; api?: string; model?: string };
      if (anyMsg.role === 'user') {
        return makeEntry('message', { ...(m as Record<string, unknown>), _kubea_context_length: index === 0 ? opts.contextLength : 0 });
      }
      if (anyMsg.role === 'assistant') {
        const realModel =
          anyMsg.model && anyMsg.model !== '__kubea_main__' && anyMsg.model !== '__kubea_sub__'
            ? anyMsg.model
            : opts.mainModel.name;
        return makeEntry(
          'message',
          attachPayloadProvenance(m, {
            provider: anyMsg.provider || opts.mainModel.provider,
            api: anyMsg.api || opts.mainModel.api,
            model: realModel,
            thinking_display: opts.thinkingDisplay,
          }),
        );
      }
      return makeEntry('message', m);
    });
  if (opts.pendingCompaction) out.push(makeEntry('compaction', opts.pendingCompaction));
  return out;
}

export function createPiSessionId(): string {
  return `${PI_SESSION_PREFIX}${randomUUID()}`;
}

export function validatePiSessionKey(sessionId: string): string {
  const bare = stripPiPrefix(sessionId.trim());
  if (!bare || !/^[a-zA-Z0-9_-]{1,120}$/.test(bare)) {
    throw new Error(`invalid Pi session id: ${sessionId}`);
  }
  return bare;
}

// Per-session in-process async mutex preventing concurrent JSONL truncation or duplicate seq numbers.
const sessionMutexes = new Map<string, Promise<void>>();

export async function withSessionMutex<T>(key: string, fn: () => Promise<T>): Promise<T> {
  const prev = sessionMutexes.get(key) ?? Promise.resolve();
  let release!: () => void;
  const next = new Promise<void>((res) => {
    release = res;
  });
  const tail = prev.then(() => next, () => next);
  sessionMutexes.set(key, tail);
  await prev;
  try {
    return await fn();
  } finally {
    release();
    if (sessionMutexes.get(key) === tail) {
      sessionMutexes.delete(key);
    }
  }
}

export function createLocalSessionStore(baseDir: string, storeOpts?: { strictConflict?: boolean }): SessionStore {
  return {
    mode: 'local',

    async listEntriesDetailed(
      sessionId: string,
      userId?: string,
      opts?: ListEntriesOptions,
    ): Promise<PiSessionEntriesReadResult> {
      let bare: string;
      try {
        bare = validatePiSessionKey(sessionId);
      } catch (err) {
        return {
          entries: [],
          status: 'forbidden',
          error: err instanceof Error ? err.message : String(err),
        };
      }
      const safeUser = sanitizeUserId(userId) || '_default_';
      const key = `${safeUser}:${bare}`;
      return withSessionMutex(key, async () => {
        const userDir = join(baseDir, 'users', safeUser);
        const file = join(userDir, `${bare}.jsonl`);
        const segCheck = verifyNoSymlinkSegments(baseDir, file);
        if (!segCheck.ok) {
          return { entries: [], status: 'forbidden', error: segCheck.error };
        }
        const dirCheck = verifyConfinedDir(baseDir, userDir);
        if (!dirCheck.ok) {
          return {
            entries: [],
            status: dirCheck.reason,
            ...(dirCheck.error ? { error: dirCheck.error } : {}),
          };
        }
        const fileCheck = verifyConfinedRegularFile(userDir, file);
        if (!fileCheck.ok) {
          return {
            entries: [],
            status: fileCheck.reason,
            ...(fileCheck.error ? { error: fileCheck.error } : {}),
          };
        }

        let handle;
        let raw = '';
        let truncated = false;
        try {
          handle = await open(fileCheck.realPath, constants.O_RDONLY | O_NOFOLLOW_FLAG);
          const st = await handle.stat();
          const toRead = Math.min(st.size, MAX_BODY_BYTES + 1);
          const buf = Buffer.allocUnsafe(toRead);
          let totalRead = 0;
          while (totalRead < toRead) {
            const { bytesRead } = await handle.read(buf, totalRead, toRead - totalRead, totalRead);
            if (bytesRead === 0) throw new Error('incomplete Pi session transcript read');
            totalRead += bytesRead;
          }
          truncated = totalRead > MAX_BODY_BYTES;
          let slice = buf.subarray(0, Math.min(totalRead, MAX_BODY_BYTES));
          if (truncated) {
            const lastNl = slice.lastIndexOf(10);
            if (lastNl >= 0) slice = slice.subarray(0, lastNl);
          }
          raw = slice.toString('utf8');
        } catch (err) {
          const code = (err as NodeJS.ErrnoException)?.code;
          if (code === 'ENOENT') {
            return { entries: [], status: 'not_found' };
          }
          return {
            entries: [],
            status: code === 'EACCES' || code === 'EPERM' ? 'forbidden' : 'error',
            error: err instanceof Error ? err.message : String(err),
          };
        } finally {
          await handle?.close();
        }

        const nonEmptyLines = raw
          .split(/\r?\n/)
          .map((l) => l.trim())
          .filter(Boolean);
        const entries: PiSessionEntry[] = [];
        const seen = new Set<string>();
        let corruptLines = 0;
        let hasMidFileCorrupt = false;
        let recoveredTrailingLine = false;

        for (let i = 0; i < nonEmptyLines.length; i++) {
          const trimmed = nonEmptyLines[i];
          const isLastLine = i === nonEmptyLines.length - 1;
          let parsed: unknown;
          let valid = true;
          try {
            parsed = JSON.parse(trimmed);
            if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
              valid = false;
            }
          } catch {
            valid = false;
          }
          if (!valid) {
            corruptLines++;
            if (isLastLine && !truncated && corruptLines === 1) {
              recoveredTrailingLine = true;
            } else {
              hasMidFileCorrupt = true;
            }
            continue;
          }
          const rec = parsed as PiSessionEntry;
          if (rec.entry_type === 'message' && isSyntheticToolSystemPayload(rec.payload)) continue;
          if (rec.entry_id && seen.has(rec.entry_id)) continue;
          if (rec.entry_id) seen.add(rec.entry_id);
          entries.push(rec);
        }

        entries.sort((a, b) => a.seq - b.seq);
        const maxSeq = entries.reduce((m, e) => (e.seq > m ? e.seq : m), 0);
        let projectedEntries = entries;
        let branched = Boolean(opts?.branched || detectBranchedSession(entries));
        let activeLeaf = opts?.activeLeafEntryId?.trim() || entries.at(-1)?.entry_id || '';
        if (opts?.activeLeafEntryId?.trim()) {
          try {
            const walked = traverseSessionTree(entries, {
              activeLeafEntryId: opts.activeLeafEntryId,
              expectedSessionId: sessionId,
              expectedUserId: userId,
            });
            projectedEntries = walked.entries;
            branched = branched || walked.branched;
            activeLeaf = walked.activeLeafEntryId;
          } catch (err) {
            return {
              entries: [],
              status: err instanceof SessionTreeError && err.code === 'owner_mismatch' ? 'forbidden' : 'corrupt',
              error: err instanceof Error ? err.message : String(err),
            };
          }
        }

        if (truncated) {
          return {
            entries: projectedEntries,
            status: 'truncated',
            truncated: true,
            ...(corruptLines > 0 ? { corruptLines } : {}),
            ...(recoveredTrailingLine ? { recoveredTrailingLine: true } : {}),
            activeLeafEntryId: activeLeaf,
            branched,
            maxSeq,
            error: `Pi session transcript exceeded ${MAX_BODY_BYTES} bytes limit`,
          };
        }
        if (hasMidFileCorrupt) {
          return {
            entries: projectedEntries,
            status: 'corrupt',
            corruptLines,
            activeLeafEntryId: activeLeaf,
            branched,
            maxSeq,
            error: `${corruptLines} malformed Pi session transcript line(s)`,
          };
        }
        if (recoveredTrailingLine) {
          return {
            entries: projectedEntries,
            status: 'ok',
            corruptLines: 1,
            recoveredTrailingLine: true,
            activeLeafEntryId: activeLeaf,
            branched,
            maxSeq,
          };
        }
        return { entries: projectedEntries, status: 'ok', activeLeafEntryId: activeLeaf, branched, maxSeq };
      });
    },

    async listEntries(sessionId: string, userId?: string, opts?: ListEntriesOptions): Promise<PiSessionEntry[]> {
      const res = await this.listEntriesDetailed!(sessionId, userId, opts);
      if (res.status === 'not_found') return [];
      if (res.status === 'forbidden' || res.status === 'error') {
        throw new Error(res.error ?? `session read failed (${res.status})`);
      }
      if (opts?.activeLeafEntryId?.trim() && res.status === 'corrupt') {
        throw new Error(res.error ?? 'corrupt session tree');
      }
      return res.entries;
    },

    async appendEntries(sessionId: string, userId: string | undefined, rawEntries: PiSessionEntry[]): Promise<number> {
      const entries = filterSyntheticToolSystemEntries(rawEntries);
      if (entries.length === 0) return 0;
      const safeUser = sanitizeUserId(userId) || '_default_';
      const bare = validatePiSessionKey(sessionId);
      const key = `${safeUser}:${bare}`;
      return withSessionMutex(key, async () => {
        const dir = join(baseDir, 'users', safeUser);
        const file = join(dir, `${bare}.jsonl`);
        const segCheck = verifyNoSymlinkSegments(baseDir, file);
        if (!segCheck.ok) {
          throw new Error(segCheck.error);
        }
        await mkdir(dir, { recursive: true });
        const dirCheck = verifyConfinedDir(baseDir, dir);
        if (!dirCheck.ok) {
          throw new Error(dirCheck.error ?? `session dir access denied (${dirCheck.reason})`);
        }
        const postSegCheck = verifyNoSymlinkSegments(baseDir, file);
        if (!postSegCheck.ok) {
          throw new Error(postSegCheck.error);
        }
        const preFileCheck = verifyConfinedRegularFile(dir, file);
        if (!preFileCheck.ok && preFileCheck.reason !== 'not_found') {
          throw new Error(preFileCheck.error ?? `session transcript access denied (${preFileCheck.reason})`);
        }

        type EntryDigest = { digest: string; strict: boolean; sourceDigest?: string };
        const existingById = new Map<string, EntryDigest>();
        let fileExists = false;
        let fileBytes = 0;
        let corruptCount = 0;
        let hasMidFileCorrupt = false;
        let recoverableTrailingLine = false;
        let lastValidLineEnd = 0;
        let lastValidHasNewline = true;
        let tailNeedsNewline = false;

        let readHandle;
        try {
          readHandle = await open(
            preFileCheck.ok ? preFileCheck.realPath : file,
            constants.O_RDONLY | O_NOFOLLOW_FLAG,
          );
          fileExists = true;
          const st = await readHandle.stat();
          if (!st.isFile()) {
            throw new Error('session transcript path is not a regular file');
          }
          if (st.size > MAX_BODY_BYTES) {
            throw new Error(`Pi session transcript exceeded ${MAX_BODY_BYTES} bytes limit`);
          }
          fileBytes = st.size;
          const buf = Buffer.allocUnsafe(st.size);
          let totalRead = 0;
          while (totalRead < st.size) {
            const { bytesRead } = await readHandle.read(buf, totalRead, st.size - totalRead, totalRead);
            if (bytesRead === 0) throw new Error('incomplete Pi session transcript read');
            totalRead += bytesRead;
          }
          const slice = totalRead === buf.length ? buf : buf.subarray(0, totalRead);

          const nonEmptyLines: Array<{ lineEnd: number; hasNewline: boolean; trimmed: string }> = [];
          let pos = 0;
          while (pos < slice.length) {
            const nlIdx = slice.indexOf(10, pos);
            const contentStart = pos;
            let contentEnd: number;
            let lineEnd: number;
            let hasNewline: boolean;
            if (nlIdx === -1) {
              hasNewline = false;
              lineEnd = slice.length;
              contentEnd = slice.length > pos && slice[slice.length - 1] === 13 ? slice.length - 1 : slice.length;
              pos = slice.length;
            } else {
              hasNewline = true;
              lineEnd = nlIdx + 1;
              contentEnd = nlIdx > pos && slice[nlIdx - 1] === 13 ? nlIdx - 1 : nlIdx;
              pos = nlIdx + 1;
            }
            const trimmed = slice.subarray(contentStart, contentEnd).toString('utf8').trim();
            if (trimmed.length > 0) {
              nonEmptyLines.push({ lineEnd, hasNewline, trimmed });
            }
          }

          for (let i = 0; i < nonEmptyLines.length; i++) {
            const line = nonEmptyLines[i];
            const isLast = i === nonEmptyLines.length - 1;
            let parsed: unknown;
            let valid = true;
            try {
              parsed = JSON.parse(line.trimmed);
              if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
                valid = false;
              }
            } catch {
              valid = false;
            }
            if (!valid) {
              corruptCount++;
              if (isLast && corruptCount === 1) {
                recoverableTrailingLine = true;
              } else {
                hasMidFileCorrupt = true;
              }
              continue;
            }
            const rec = parsed as PiSessionEntry;
            if (rec.entry_id) {
              const digest = computeStablePayloadSha256(rec.entry_type ?? '', rec.payload);
              const payload = rec.payload as Record<string, unknown> | null;
              // A lost acknowledgement retries the original bytes even if images were omitted on disk.
              const source = rec.entry_type === 'message' && payload?._kubea_payload_sha256 === digest
                ? payload._kubea_image_source_sha256 : undefined;
              existingById.set(rec.entry_id, {
                digest, sourceDigest: typeof source === 'string' ? source : undefined,
                strict: isStrictConflictEntry(rec),
              });
            }
            lastValidLineEnd = line.lineEnd;
            lastValidHasNewline = line.hasNewline;
          }
          tailNeedsNewline = !recoverableTrailingLine && lastValidLineEnd > 0 && (!lastValidHasNewline || (slice.length > 0 && slice[slice.length - 1] !== 10));
        } catch (err) {
          if ((err as NodeJS.ErrnoException)?.code !== 'ENOENT') throw err;
        } finally {
          await readHandle?.close();
        }

        if (hasMidFileCorrupt) {
          throw new Error(`refusing to append to corrupt Pi session transcript (${corruptCount} malformed line(s))`);
        }

        const toWrite: PiSessionEntry[] = [];
        const batchById = new Map<string, EntryDigest>();
        for (const e of entries) {
          const digest = computeStablePayloadSha256(e.entry_type, e.payload);
          const strict = Boolean(storeOpts?.strictConflict || isStrictConflictEntry(e));
          const prior = existingById.get(e.entry_id) ?? batchById.get(e.entry_id);
          if (prior) {
            if ((prior.strict || strict) && prior.digest !== digest && prior.sourceDigest !== digest) {
              throw new SessionEntryConflictError(e.entry_id);
            }
            continue;
          }
          batchById.set(e.entry_id, { digest, strict });
          toWrite.push(e);
        }
        if (toWrite.length === 0) return 0;

        const prefixBytes = recoverableTrailingLine ? lastValidLineEnd : fileBytes;
        const needsNl = recoverableTrailingLine ? lastValidLineEnd > 0 && !lastValidHasNewline : tailNeedsNewline;
        // Under the session lock, charge only new JSONL rows against the actual valid prefix.
        const fitted = fitPersistedImages(toWrite, STEP_COMMIT_PERSIST_SOFT_LIMIT_BYTES - prefixBytes - Number(needsNl));
        const payload = (needsNl ? '\n' : '') + fitted.map((e) => JSON.stringify(e)).join('\n') + '\n';
        // Reject the entire batch before any destructive tail repair, even for a new file.
        if (prefixBytes + Buffer.byteLength(payload, 'utf8') > MAX_BODY_BYTES) {
          throw new Error(`Pi session transcript exceeded ${MAX_BODY_BYTES} bytes limit`);
        }
        if (fileExists && recoverableTrailingLine) {
          const postRepairSeg = verifyNoSymlinkSegments(baseDir, file);
          if (!postRepairSeg.ok) {
            throw new Error(postRepairSeg.error);
          }
          const repairFileCheck = verifyConfinedRegularFile(dir, file);
          if (!repairFileCheck.ok) {
            throw new Error(repairFileCheck.error ?? `session transcript access denied (${repairFileCheck.reason})`);
          }
          let repairHandle;
          try {
            repairHandle = await open(repairFileCheck.realPath, constants.O_RDWR | O_NOFOLLOW_FLAG);
            await repairHandle.truncate(lastValidLineEnd);
            await repairHandle.sync();
            const bufToWrite = Buffer.from(payload, 'utf8');
            let written = 0;
            while (written < bufToWrite.length) {
              const { bytesWritten } = await repairHandle.write(
                bufToWrite,
                written,
                bufToWrite.length - written,
                lastValidLineEnd + written,
              );
              if (bytesWritten === 0) throw new Error('incomplete Pi session transcript write');
              written += bytesWritten;
            }
            await repairHandle.sync();
          } finally {
            await repairHandle?.close();
          }
          return toWrite.length;
        }

        let writeHandle;
        try {
          writeHandle = await open(
            file,
            constants.O_WRONLY | constants.O_CREAT | constants.O_APPEND | O_NOFOLLOW_FLAG,
            0o644,
          );
          await writeHandle.writeFile(payload, 'utf8');
        } finally {
          await writeHandle?.close();
        }
        return toWrite.length;
      });
    },
  };
}

export interface RemoteSessionStoreOptions {
  bffUrl: string;
  sidecarToken: string;
  fetchFn?: typeof fetch;
  timeoutMs?: number;
}

// 与 Go maxInternalSessionEntriesBodyBytes 对齐。先校验整轮，避免超大单条在前几批已提交后才被拒绝。
const MAX_BODY_BYTES = 4 * 1024 * 1024;

function encodeEntryBatches(userId: string, entries: PiSessionEntry[]) {
  const prefix = '{"user_id":' + JSON.stringify(userId) + ',"entries":[';
  const budget = MAX_BODY_BYTES - Buffer.byteLength(prefix) - 2;
  const batches: { body: string; count: number }[] = [];
  let parts: string[] = [];
  let size = 0;
  for (const { entry_id, parent_id, seq, entry_type, payload, created_at } of entries) {
    const item = JSON.stringify({ entry_id, parent_id, seq, entry_type, payload, created_at });
    const bytes = Buffer.byteLength(item);
    if (bytes > budget) throw new Error('单条会话记录超过 4 MiB 写入限制');
    if (size + bytes + parts.length > budget) {
      batches.push({ body: prefix + parts.join(',') + ']}', count: parts.length });
      parts = [];
      size = 0;
    }
    size += bytes;
    parts.push(item);
  }
  if (parts.length) batches.push({ body: prefix + parts.join(',') + ']}', count: parts.length });
  return batches;
}

/**
 * Remote SessionStore matching Go's Phase 3 internal session-entries contract:
 * - GET  /api/agent/internal/sessions/:sdkSessionID/entries?user_id=<uid>
 * - POST /api/agent/internal/sessions/:sdkSessionID/entries
 * Zero PostgreSQL or S3/RustFS credentials in Sidecar.
 */
export function createRemoteSessionStore(opts: RemoteSessionStoreOptions): SessionStore {
  const bffUrl = opts.bffUrl.replace(/\/+$/, '');
  const fetchFn = opts.fetchFn ?? globalThis.fetch;
  const timeoutMs = opts.timeoutMs ?? 10_000;

  const authHeaders = (mcpScopeToken?: string): Record<string, string> => ({
    'content-type': 'application/json',
    ...(opts.sidecarToken ? { authorization: `Bearer ${opts.sidecarToken}` } : {}),
    ...(mcpScopeToken?.trim() ? { 'X-Kubea-MCP-Scope': mcpScopeToken.trim() } : {}),
  });

  return {
    mode: 'remote',

    async listEntriesDetailed(
      sessionId: string,
      userId?: string,
      opts?: ListEntriesOptions,
    ): Promise<PiSessionEntriesReadResult> {
      try {
        validatePiSessionKey(sessionId);
      } catch (err) {
        return {
          entries: [],
          status: 'forbidden',
          error: err instanceof Error ? err.message : String(err),
        };
      }
      const q = userId ? `?user_id=${encodeURIComponent(userId)}` : '';
      const url = `${bffUrl}/api/agent/internal/sessions/${encodeURIComponent(sessionId)}/entries${q}`;
      let res: Response;
      try {
        res = await fetchFn(url, {
          method: 'GET',
          headers: authHeaders(opts?.mcpScopeToken),
          signal: AbortSignal.timeout(timeoutMs),
        });
      } catch (err) {
        return {
          entries: [],
          status: 'error',
          error: err instanceof Error ? err.message : String(err),
        };
      }
      if (res.status === 403) {
        return { entries: [], status: 'forbidden', error: `remote session list failed (403)` };
      }
      if (res.status === 404) {
        return { entries: [], status: 'not_found', error: `remote session list failed (404)` };
      }
      if (!res.ok) {
        return { entries: [], status: 'error', error: `remote session list failed (${res.status})` };
      }
      try {
        const env = (await res.json()) as {
          data?: { entries?: PiSessionEntry[]; active_leaf_entry_id?: string; branched?: boolean };
          entries?: PiSessionEntry[];
          active_leaf_entry_id?: string;
          branched?: boolean;
        };
        const entries = env.data?.entries ?? env.entries;
        if (!Array.isArray(entries)) {
          return { entries: [], status: 'error', error: 'invalid session entries response' };
        }
        const cleaned = filterSyntheticToolSystemEntries(entries);
        const remoteLeaf = (env.data?.active_leaf_entry_id ?? env.active_leaf_entry_id ?? '').trim();
        const remoteBranched = Boolean(env.data?.branched ?? env.branched);
        if (remoteBranched && (!remoteLeaf || !cleaned.length || (opts?.activeLeafEntryId && opts.activeLeafEntryId !== remoteLeaf))) {
          return { entries: [], status: 'corrupt', branched: true, error: 'active branch changed or unavailable' };
        }
        if (cleaned.length === 0) {
          return { entries: [], status: 'not_found', branched: Boolean(opts?.branched || remoteBranched) };
        }
        const effectiveLeaf = opts?.activeLeafEntryId?.trim() || remoteLeaf;
        const maxSeq = cleaned.reduce((m, e) => (e.seq > m ? e.seq : m), 0);
        if (effectiveLeaf) {
          try {
            const walked = traverseSessionTree(cleaned, {
              activeLeafEntryId: effectiveLeaf,
              expectedSessionId: sessionId,
              expectedUserId: userId,
            });
            return {
              entries: walked.entries,
              status: 'ok',
              activeLeafEntryId: walked.activeLeafEntryId,
              branched: Boolean(opts?.branched || remoteBranched || walked.branched),
              maxSeq,
            };
          } catch (err) {
            return {
              entries: [],
              status: err instanceof SessionTreeError && err.code === 'owner_mismatch' ? 'forbidden' : 'corrupt',
              error: err instanceof Error ? err.message : String(err),
            };
          }
        }
        const sorted = [...cleaned].sort((a, b) => a.seq - b.seq);
        return {
          entries: sorted,
          status: 'ok',
          activeLeafEntryId: sorted.at(-1)?.entry_id ?? '',
          branched: Boolean(opts?.branched || remoteBranched || detectBranchedSession(sorted)),
          maxSeq,
        };
      } catch (err) {
        return {
          entries: [],
          status: 'error',
          error: err instanceof Error ? err.message : String(err),
        };
      }
    },

    async listEntries(sessionId: string, userId?: string, opts?: ListEntriesOptions): Promise<PiSessionEntry[]> {
      validatePiSessionKey(sessionId);
      const q = userId ? `?user_id=${encodeURIComponent(userId)}` : '';
      const url = `${bffUrl}/api/agent/internal/sessions/${encodeURIComponent(sessionId)}/entries${q}`;
      const res = await fetchFn(url, {
        method: 'GET',
        headers: authHeaders(opts?.mcpScopeToken),
        signal: AbortSignal.timeout(timeoutMs),
      });
      if (!res.ok) {
        throw new Error(`remote session list failed (${res.status})`);
      }
      const env = (await res.json()) as {
        data?: { entries?: PiSessionEntry[]; active_leaf_entry_id?: string; branched?: boolean };
        entries?: PiSessionEntry[];
        active_leaf_entry_id?: string;
        branched?: boolean;
      };
      const entries = env.data?.entries ?? env.entries;
      if (!Array.isArray(entries)) throw new Error('invalid session entries response');
      const cleaned = filterSyntheticToolSystemEntries(entries);
      const effectiveLeaf = opts?.activeLeafEntryId?.trim() || (env.data?.active_leaf_entry_id ?? env.active_leaf_entry_id ?? '').trim();
      if (effectiveLeaf) {
        return traverseSessionTree(cleaned, {
          activeLeafEntryId: effectiveLeaf,
          expectedSessionId: sessionId,
          expectedUserId: userId,
        }).entries;
      }
      return [...cleaned].sort((a, b) => a.seq - b.seq);
    },

    async appendEntries(sessionId: string, userId: string | undefined, rawEntries: PiSessionEntry[], appendOpts?: AppendEntriesOptions): Promise<number> {
      const entries = filterSyntheticToolSystemEntries(rawEntries);
      if (entries.length === 0) return 0;
      validatePiSessionKey(sessionId);
      const url = `${bffUrl}/api/agent/internal/sessions/${encodeURIComponent(sessionId)}/entries`;
      // 相同请求体重试，Go 按 (session_id, entry_id) 幂等写入，不重复执行模型或工具。
      for (const { body, count } of encodeEntryBatches(userId ?? '', entries)) {
        for (let attempt = 0; ; attempt++) {
          let res: Response | undefined;
          try {
            res = await fetchFn(url, {
              method: 'POST',
              headers: authHeaders(appendOpts?.mcpScopeToken),
              body,
              signal: AbortSignal.timeout(timeoutMs),
            });
            if (!res.ok) {
              if (res.status === 409) {
                const text = await res.text().catch(() => '');
                throw new SessionEntryConflictError(
                  entries[0]?.entry_id ?? 'batch',
                  `remote session append conflict (409): ${text.slice(0, 200)}`,
                );
              }
              await res.body?.cancel();
              throw new Error(`remote session append failed (${res.status})`);
            }
            const env = (await res.json()) as { data?: { count?: number }; count?: number };
            if ((env.data?.count ?? env.count) !== count) throw new Error('incomplete session append');
            break;
          } catch (err) {
            // 响应头到达后仍可能断流，未读到完整确认也用原 entry_id 重试。
            if (attempt >= 2 || (res && !res.ok && res.status < 500 && ![408, 429].includes(res.status))) throw err;
            await delay(100 * 2 ** attempt);
          }
        }
      }
      return entries.length;
    },
  };
}

export function createSessionStore(opts: RemoteSessionStoreOptions & {
  mode: 'local' | 'remote';
  baseDir: string;
}): SessionStore {
  const local = createLocalSessionStore(opts.baseDir);
  if (opts.mode === 'local') return local;
  const remote = createRemoteSessionStore(opts);
  return {
    ...remote,
    async listEntriesDetailed(sessionId, userId, listOpts) {
      const remoteRes = await remote.listEntriesDetailed!(sessionId, userId, listOpts);
      if (remoteRes.status === 'forbidden' || remoteRes.status === 'error' || remoteRes.status === 'corrupt') {
        return remoteRes;
      }
      // Once a session is branched (or explicitly traversed by activeLeafEntryId), disable legacy
      // linear prefix backfill from local JSONL so sibling/old linear entries never pollute the tree.
      if (listOpts?.branched || listOpts?.activeLeafEntryId?.trim() || remoteRes.branched) {
        return remoteRes;
      }
      const localRes = await local.listEntriesDetailed!(sessionId, userId);
      if (localRes.status === 'forbidden' || localRes.status === 'error') {
        return localRes;
      }
      if (localRes.status === 'corrupt' || localRes.status === 'truncated') {
        return {
          ...remoteRes,
          entries: remoteRes.entries.length > 0 ? remoteRes.entries : localRes.entries,
          status: localRes.status,
          error: localRes.error,
          ...(localRes.corruptLines !== undefined ? { corruptLines: localRes.corruptLines } : {}),
          ...(localRes.truncated !== undefined ? { truncated: localRes.truncated } : {}),
        };
      }
      if (localRes.status === 'not_found' || localRes.entries.length === 0) {
        return remoteRes;
      }
      const saved = remoteRes.entries;
      const legacy = localRes.entries;
      if (legacy.some((e) => e.session_id !== sessionId || e.user_id !== (userId ?? ''))) {
        return { entries: [], status: 'error', error: '本地会话归属不匹配，已停止自动迁移' };
      }
      const shared = Math.min(legacy.length, saved.length);
      for (let i = 0; i < shared; i++) {
        if (saved[i].entry_id === legacy[i].entry_id) continue;
        return { entries: [], status: 'error', error: '会话本地历史与远程记录不一致，已停止自动迁移' };
      }
      if (legacy.length <= saved.length) {
        return remoteRes;
      }
      try {
        await remote.appendEntries(sessionId, userId, legacy.slice(saved.length), listOpts?.mcpScopeToken ? { mcpScopeToken: listOpts.mcpScopeToken } : undefined);
      } catch (err) {
        return {
          entries: [],
          status: 'error',
          error: err instanceof Error ? err.message : String(err),
        };
      }
      return {
        ...localRes,
        entries: legacy,
      };
    },
    async listEntries(sessionId, userId, listOpts) {
      const remoteRes = await remote.listEntriesDetailed!(sessionId, userId, listOpts);
      if (remoteRes.status === 'forbidden' || remoteRes.status === 'error' || remoteRes.status === 'corrupt') {
        throw new Error(remoteRes.error ?? `remote session list failed (${remoteRes.status})`);
      }
      const saved = remoteRes.entries;
      if (listOpts?.branched || listOpts?.activeLeafEntryId?.trim() || remoteRes.branched) {
        return saved;
      }
      // 切换到共享卷时迁移旧 JSONL。中断后按已确认前缀续传，绝不拼接两条分叉历史。
      const localRes = await local.listEntriesDetailed!(sessionId, userId);
      if (
        localRes.status === 'corrupt' ||
        localRes.status === 'truncated' ||
        localRes.status === 'forbidden' ||
        localRes.status === 'error'
      ) {
        throw new Error(localRes.error ?? `本地会话读取异常 (${localRes.status})，已停止自动迁移`);
      }
      if (localRes.status === 'not_found' || localRes.entries.length === 0) return saved;
      const legacy = localRes.entries;
      if (legacy.some((e) => e.session_id !== sessionId || e.user_id !== (userId ?? ''))) {
        throw new Error('本地会话归属不匹配，已停止自动迁移');
      }
      const shared = Math.min(legacy.length, saved.length);
      for (let i = 0; i < shared; i++) {
        if (saved[i].entry_id === legacy[i].entry_id) continue;
        throw new Error('会话本地历史与远程记录不一致，已停止自动迁移');
      }
      if (legacy.length <= saved.length) return saved;
      await remote.appendEntries(sessionId, userId, legacy.slice(saved.length));
      return legacy;
    },
  };
}

/**
 * Attach trusted model provenance and display policy inside entry payload so both local JSONL
 * and Go's fixed-schema remote session-entries store preserve them without altering signatures.
 */
export function attachPayloadProvenance(payload: unknown, provenance: PiModelProvenance): unknown {
  if (!payload || typeof payload !== 'object' || Array.isArray(payload)) return payload;
  return { ...(payload as Record<string, unknown>), _kubea_provenance: provenance };
}

/**
 * Restore clean AgentMessage from a stored entry payload, applying ONLY persisted trusted provenance
 * (never blindly relabeling unknown legacy sentinel messages).
 */
export function restoreAgentMessageFromPayload(payload: unknown): unknown {
  if (!payload || typeof payload !== 'object' || Array.isArray(payload)) return payload;
  const obj = { ...(payload as Record<string, unknown>) };
  const prov = obj._kubea_provenance as Partial<PiModelProvenance> | undefined;
  delete obj._kubea_provenance;
  delete obj._kubea_turn_id;
  delete obj._kubea_step_id;
  delete obj._kubea_payload_sha256;
  delete obj._kubea_image_source_sha256;
  delete obj._kubea_queue_status;
  delete obj._kubea_context_length;
  if (
    obj.role === 'assistant' &&
    prov &&
    typeof prov.provider === 'string' && prov.provider.trim() &&
    typeof prov.api === 'string' && prov.api.trim() &&
    typeof prov.model === 'string' && prov.model.trim()
  ) {
    obj.provider = prov.provider.trim();
    obj.api = prov.api.trim();
    obj.model = prov.model.trim();
  }
  return obj;
}
