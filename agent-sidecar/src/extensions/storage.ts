import { createHash, randomUUID } from 'node:crypto';
import { existsSync } from 'node:fs';
import { mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { isAbsolute, join, relative, resolve } from 'node:path';
import type {
  ArchiveOutputInput,
  ArchiveOutputResult,
  PluginStorageView,
  RecallArchivedInput,
  RecallArchivedResult,
} from './api.ts';

export const MAX_RECALL_BYTES = 8 * 1024;
export const DEFAULT_ARTIFACT_TTL_MS = 7 * 24 * 60 * 60 * 1000;
export const DEFAULT_SESSION_QUOTA_BYTES = 64 * 1024 * 1024;

const REF_ID_RE = /^[a-zA-Z0-9_-]{4,64}$/;
const SECRET_LINE_RE = /\b(?:Bearer\s+[A-Za-z0-9._~+/=-]{8,}|sk-[A-Za-z0-9_-]{12,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})\b/g;
const SECRET_ASSIGN_RE = /((?:api[_-]?key|password|passwd|secret|access[_-]?token|private[_-]?key)\s*[:=]\s*["']?)([^\s"',;}{]+)/gi;

export function sanitizeArchiveContent(text: string): string {
  return text
    .replace(SECRET_LINE_RE, '[REDACTED]')
    .replace(SECRET_ASSIGN_RE, '$1[REDACTED]');
}

export function clampUtf8Bytes(text: string, maxBytes: number): { text: string; truncated: boolean; bytes: number } {
  const buf = Buffer.from(text, 'utf8');
  if (buf.length <= maxBytes) {
    return { text, truncated: false, bytes: buf.length };
  }
  let end = maxBytes;
  while (end > 0 && (buf[end] & 0xc0) === 0x80) {
    end -= 1;
  }
  const sliced = buf.subarray(0, end).toString('utf8');
  return { text: sliced, truncated: true, bytes: end };
}

export function resolveManagedArtifactDir(workspaceBase: string, workspaceCwd?: string): string {
  const dir = resolve(workspaceBase, '..', 'agent-artifacts');
  assertOutsideWorkspace(dir, workspaceCwd);
  return dir;
}

export function assertOutsideWorkspace(artifactDir: string, workspaceCwd?: string): void {
  if (!workspaceCwd || !workspaceCwd.trim()) return;
  const normWs = resolve(workspaceCwd);
  const normArt = resolve(artifactDir);
  const rel = relative(normWs, normArt);
  if (rel === '' || (!rel.startsWith('..') && !isAbsolute(rel))) {
    throw new Error(`Managed artifact storage must NEVER reside inside user workspace: ${normArt}`);
  }
}

interface StandaloneIndexEntry {
  ref_id: string;
  owner_user_id: string;
  session_id: string;
  branch_id: string;
  turn_id: string;
  task_id: string;
  source_tool: string;
  kind: string;
  sha256: string;
  archived_bytes: number;
  original_bytes?: number;
  source_truncated: boolean;
  expires_at: string;
  revoked_at?: string;
  created_at: string;
}

export interface StandaloneArtifactStoreOptions {
  artifactDir: string;
  workspaceCwd?: string;
  ttlMs?: number;
  sessionQuotaBytes?: number;
  now?: () => number;
}

export class StandaloneArtifactStore {
  private readonly artifactDir: string;
  private readonly ttlMs: number;
  private readonly sessionQuotaBytes: number;
  private readonly now: () => number;

  constructor(opts: StandaloneArtifactStoreOptions) {
    assertOutsideWorkspace(opts.artifactDir, opts.workspaceCwd);
    this.artifactDir = resolve(opts.artifactDir);
    this.ttlMs = opts.ttlMs ?? DEFAULT_ARTIFACT_TTL_MS;
    this.sessionQuotaBytes = opts.sessionQuotaBytes ?? DEFAULT_SESSION_QUOTA_BYTES;
    this.now = opts.now ?? Date.now;
  }

  private indexPath(): string {
    return join(this.artifactDir, 'index.json');
  }

  private blobPath(refId: string): string {
    if (!REF_ID_RE.test(refId)) {
      throw new Error(`invalid artifact ref_id: ${refId}`);
    }
    return join(this.artifactDir, 'blobs', `${refId}.txt`);
  }

  private async loadIndex(): Promise<Record<string, StandaloneIndexEntry>> {
    const idxFile = this.indexPath();
    if (!existsSync(idxFile)) return {};
    try {
      const raw = await readFile(idxFile, 'utf8');
      const parsed = JSON.parse(raw);
      return parsed && typeof parsed === 'object' && !Array.isArray(parsed)
        ? (parsed as Record<string, StandaloneIndexEntry>)
        : {};
    } catch {
      return {};
    }
  }

  private async saveIndex(index: Record<string, StandaloneIndexEntry>): Promise<void> {
    await mkdir(join(this.artifactDir, 'blobs'), { recursive: true });
    await writeFile(this.indexPath(), JSON.stringify(index), 'utf8');
  }

  private static readonly indexWrites = new Map<string, Promise<unknown>>();

  async archive(
    owner: { userId?: string; sessionId: string; turnId: string },
    input: ArchiveOutputInput,
  ): Promise<ArchiveOutputResult> {
    const pending = StandaloneArtifactStore.indexWrites;
    const key = this.indexPath();
    const write = Promise.resolve(pending.get(key)).then(() => this.writeArchive(owner, input));
    pending.set(key, write);
    try {
      return await write;
    } finally {
      if (pending.get(key) === write) pending.delete(key);
    }
  }

  private async writeArchive(
    owner: { userId?: string; sessionId: string; turnId: string },
    input: ArchiveOutputInput,
  ): Promise<ArchiveOutputResult> {
    try {
      const sanitized = sanitizeArchiveContent(input.content);
      const buf = Buffer.from(sanitized, 'utf8');
      if (buf.length > this.sessionQuotaBytes) {
        return { ok: false, error: `artifact exceeds session quota (${this.sessionQuotaBytes} bytes)` };
      }
      const index = await this.loadIndex();
      const nowMs = this.now();

      // Evict expired or oldest entries for this session to stay within quota
      const sessionEntries = Object.values(index)
        .filter((e) => e.session_id === owner.sessionId && !e.revoked_at)
        .sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at));
      let used = sessionEntries.reduce((sum, e) => sum + e.archived_bytes, 0);
      for (const e of sessionEntries) {
        if (used + buf.length <= this.sessionQuotaBytes && Date.parse(e.expires_at) > nowMs) break;
        used -= e.archived_bytes;
        delete index[e.ref_id];
        await rm(this.blobPath(e.ref_id), { force: true }).catch(() => {});
      }

      const refId = `art_${randomUUID().replace(/-/g, '').slice(0, 20)}`;
      const sha256 = createHash('sha256').update(buf).digest('hex');
      const expiresAt = new Date(nowMs + this.ttlMs).toISOString();
      await mkdir(join(this.artifactDir, 'blobs'), { recursive: true });
      await writeFile(this.blobPath(refId), buf);

      index[refId] = {
        ref_id: refId,
        owner_user_id: owner.userId ?? '',
        session_id: owner.sessionId,
        branch_id: input.branchId ?? '',
        turn_id: owner.turnId,
        task_id: input.taskId ?? '',
        source_tool: input.sourceTool,
        kind: input.kind ?? 'tool_output',
        sha256,
        archived_bytes: buf.length,
        ...(input.originalBytes !== undefined ? { original_bytes: input.originalBytes } : {}),
        source_truncated: Boolean(input.sourceTruncated),
        expires_at: expiresAt,
        created_at: new Date(nowMs).toISOString(),
      };
      await this.saveIndex(index);
      return {
        ok: true,
        refId,
        archivedBytes: buf.length,
        ...(input.originalBytes !== undefined ? { originalBytes: input.originalBytes } : {}),
        sourceTruncated: Boolean(input.sourceTruncated),
        expiresAt,
      };
    } catch (err) {
      return { ok: false, error: err instanceof Error ? err.message : String(err) };
    }
  }

  async recall(
    owner: { userId?: string; sessionId: string; isToolAuthorized?: (toolName: string) => boolean; visibleTurns?: ReadonlySet<string> },
    input: RecallArchivedInput,
  ): Promise<RecallArchivedResult> {
    const refId = typeof input.refId === 'string' ? input.refId.trim() : '';
    if (!REF_ID_RE.test(refId)) {
      return { ok: false, status: 'invalid', error: 'invalid ref_id (arbitrary file paths are forbidden)' };
    }
    const index = await this.loadIndex();
    const meta = index[refId];
    if (!meta) {
      return { ok: false, status: 'not_found', error: 'artifact reference not found' };
    }
    if (meta.session_id !== owner.sessionId || (meta.owner_user_id && meta.owner_user_id !== (owner.userId ?? ''))) {
      return { ok: false, status: 'forbidden', error: 'artifact access denied for current user or session' };
    }
    if (meta.revoked_at || Date.parse(meta.expires_at) <= this.now()) {
      return { ok: false, status: 'expired', error: 'artifact reference has expired or been revoked' };
    }
    if (owner.visibleTurns && !owner.visibleTurns.has(meta.turn_id)) {
      return { ok: false, status: 'forbidden', error: 'task belongs to a different branch' };
    }
    if (owner.isToolAuthorized && !owner.isToolAuthorized(meta.source_tool)) {
      return { ok: false, status: 'forbidden', error: `source tool ${meta.source_tool} is no longer authorized` };
    }
    let buf: Buffer;
    try {
      buf = await readFile(this.blobPath(refId));
    } catch {
      return { ok: false, status: 'not_found', error: 'artifact blob missing' };
    }
    const actualHash = createHash('sha256').update(buf).digest('hex');
    if (actualHash !== meta.sha256) {
      return { ok: false, status: 'error', error: 'artifact integrity check failed' };
    }
    const fullText = buf.toString('utf8');
    const filtered = input.keyword?.trim()
      ? fullText
          .split(/\r?\n/)
          .filter((line) => line.toLowerCase().includes(input.keyword!.trim().toLowerCase()))
          .join('\n')
      : fullText;
    const filteredBuf = Buffer.from(filtered, 'utf8');
    const offset = Math.max(0, Math.min(filteredBuf.length, Math.floor(input.offset ?? 0)));
    const limit = Math.max(1, Math.min(MAX_RECALL_BYTES, Math.floor(input.limit ?? MAX_RECALL_BYTES)));
    const sliceRaw = filteredBuf.subarray(offset, offset + limit).toString('utf8');
    const clamped = clampUtf8Bytes(sliceRaw, MAX_RECALL_BYTES);
    const nextOffset = offset + clamped.bytes < filteredBuf.length ? offset + clamped.bytes : filteredBuf.length;

    return {
      ok: true,
      status: 'ok',
      text: clamped.text,
      nextOffset,
      totalBytes: filteredBuf.length,
      archivedBytes: meta.archived_bytes,
      ...(meta.original_bytes !== undefined ? { originalBytes: meta.original_bytes } : {}),
      sourceTruncated: meta.source_truncated,
    };
  }

  async revokeSession(sessionId: string): Promise<number> {
    const index = await this.loadIndex();
    const nowIso = new Date(this.now()).toISOString();
    let count = 0;
    for (const meta of Object.values(index)) {
      if (meta.session_id === sessionId && !meta.revoked_at) {
        meta.revoked_at = nowIso;
        count += 1;
        await rm(this.blobPath(meta.ref_id), { force: true }).catch(() => {});
      }
    }
    if (count > 0) await this.saveIndex(index);
    return count;
  }
}

export interface PluginStorageOptions {
  visibleTurns?: ReadonlySet<string>;
  mode: 'remote' | 'standalone';
  bffUrl?: string;
  sidecarToken?: string;
  mcpScopeToken?: string;
  workspaceBase: string;
  workspaceCwd?: string;
  artifactDir?: string;
  sessionId: string;
  userId?: string;
  turnId: string;
  isToolAuthorized?: (toolName: string) => boolean;
  fetchFn?: typeof fetch;
  timeoutMs?: number;
  now?: () => number;
}

export function createPluginStorage(opts: PluginStorageOptions): PluginStorageView {
  const fetchFn = opts.fetchFn ?? globalThis.fetch;
  const timeoutMs = opts.timeoutMs ?? 8000;
  const bffUrl = (opts.bffUrl ?? '').replace(/\/+$/, '');
  const useRemote = opts.mode === 'remote' && Boolean(bffUrl);
  const standalone = useRemote
    ? null
    : new StandaloneArtifactStore({
        artifactDir: opts.artifactDir ?? resolveManagedArtifactDir(opts.workspaceBase, opts.workspaceCwd),
        workspaceCwd: opts.workspaceCwd,
        now: opts.now,
      });
  const turnState = new Map<string, unknown>();

  const buildHeaders = (includeScope: boolean): Record<string, string> => {
    const scopeTok = opts.mcpScopeToken?.trim() ?? '';
    return {
      'content-type': 'application/json',
      ...(opts.sidecarToken ? { authorization: `Bearer ${opts.sidecarToken}` } : {}),
      ...(includeScope && scopeTok ? { 'X-Kubea-MCP-Scope': scopeTok } : {}),
    };
  };

  return {
    async archiveOutput(input: ArchiveOutputInput): Promise<ArchiveOutputResult> {
      if (!useRemote) {
        return standalone!.archive(
          { userId: opts.userId, sessionId: opts.sessionId, turnId: opts.turnId },
          input,
        );
      }
      try {
        const sanitized = sanitizeArchiveContent(input.content);
        const res = await fetchFn(`${bffUrl}/api/agent/internal/artifacts`, {
          method: 'POST',
          headers: buildHeaders(true),
          body: JSON.stringify({
            owner_user_id: opts.userId ?? '',
            session_id: opts.sessionId,
            branch_id: input.branchId ?? '',
            turn_id: opts.turnId,
            task_id: input.taskId ?? '',
            source_tool: input.sourceTool,
            kind: input.kind ?? 'tool_output',
            content: sanitized,
            ...(input.originalBytes !== undefined ? { original_bytes: input.originalBytes } : {}),
            source_truncated: Boolean(input.sourceTruncated),
          }),
          signal: AbortSignal.timeout(timeoutMs),
        });
        if (!res.ok) {
          return { ok: false, error: `remote artifact archive failed (${res.status})` };
        }
        const raw = (await res.json()) as { data?: Record<string, unknown> } & Record<string, unknown>;
        const data = (raw.data && typeof raw.data === 'object' ? raw.data : raw) as Record<string, unknown>;
        const refId = typeof data.ref_id === 'string' ? data.ref_id.trim() : '';
        if (!refId || !REF_ID_RE.test(refId)) {
          return { ok: false, error: 'remote artifact archive returned invalid ref_id' };
        }
        return {
          ok: true,
          refId,
          archivedBytes: typeof data.archived_bytes === 'number' ? data.archived_bytes : Buffer.byteLength(sanitized, 'utf8'),
          ...(typeof data.original_bytes === 'number'
            ? { originalBytes: data.original_bytes }
            : input.originalBytes !== undefined
              ? { originalBytes: input.originalBytes }
              : {}),
          sourceTruncated: typeof data.source_truncated === 'boolean' ? data.source_truncated : Boolean(input.sourceTruncated),
          ...(typeof data.expires_at === 'string' ? { expiresAt: data.expires_at } : {}),
        };
      } catch (err) {
        return { ok: false, error: err instanceof Error ? err.message : String(err) };
      }
    },

    async recallOutput(input: RecallArchivedInput): Promise<RecallArchivedResult> {
      const refId = typeof input.refId === 'string' ? input.refId.trim() : '';
      if (!REF_ID_RE.test(refId)) {
        return { ok: false, status: 'invalid', error: 'invalid ref_id (arbitrary file paths are forbidden)' };
      }
      const limit = Math.max(1, Math.min(MAX_RECALL_BYTES, Math.floor(input.limit ?? MAX_RECALL_BYTES)));
      const offset = Math.max(0, Math.floor(input.offset ?? 0));
      if (!useRemote) {
        return standalone!.recall(
          { userId: opts.userId, sessionId: opts.sessionId, isToolAuthorized: opts.isToolAuthorized, visibleTurns: opts.visibleTurns },
          { ...input, refId, offset, limit },
        );
      }
      try {
        const res = await fetchFn(`${bffUrl}/api/agent/internal/artifacts/recall`, {
          method: 'POST',
          headers: buildHeaders(true),
          body: JSON.stringify({
            session_id: opts.sessionId,
            owner_user_id: opts.userId ?? '',
            ref_id: refId,
            ...(input.keyword?.trim() ? { keyword: input.keyword.trim() } : {}),
            offset,
            limit,
          }),
          signal: AbortSignal.timeout(timeoutMs),
        });
        if (res.status === 403) return { ok: false, status: 'forbidden', error: 'artifact recall forbidden' };
        if (res.status === 404) return { ok: false, status: 'not_found', error: 'artifact not found' };
        if (res.status === 410) return { ok: false, status: 'expired', error: 'artifact expired or revoked' };
        if (!res.ok) return { ok: false, status: 'error', error: `remote artifact recall failed (${res.status})` };
        const raw = (await res.json()) as { data?: Record<string, unknown> } & Record<string, unknown>;
        const data = (raw.data && typeof raw.data === 'object' ? raw.data : raw) as Record<string, unknown>;
        const rawText =
          typeof data.content === 'string'
            ? data.content
            : typeof data.text === 'string'
              ? data.text
              : '';
        const clamped = clampUtf8Bytes(rawText, MAX_RECALL_BYTES);
        return {
          ok: true,
          status: 'ok',
          text: clamped.text,
          nextOffset: typeof data.next_offset === 'number' ? data.next_offset : offset + clamped.bytes,
          totalBytes: typeof data.total_bytes === 'number' ? data.total_bytes : clamped.bytes,
          archivedBytes:
            typeof data.archived_bytes === 'number'
              ? data.archived_bytes
              : typeof data.total_bytes === 'number'
                ? data.total_bytes
                : undefined,
          originalBytes: typeof data.original_bytes === 'number' ? data.original_bytes : undefined,
          sourceTruncated: Boolean(data.source_truncated),
        };
      } catch (err) {
        return { ok: false, status: 'error', error: err instanceof Error ? err.message : String(err) };
      }
    },

    getState<T = unknown>(key: string): T | undefined {
      return turnState.get(key) as T | undefined;
    },

    setState<T = unknown>(key: string, value: T): void {
      turnState.set(key, value);
    },
  };
}
