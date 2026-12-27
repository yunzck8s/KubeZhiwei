import { existsSync, lstatSync } from 'node:fs';
import { mkdir, readFile, rename, rm, writeFile } from 'node:fs/promises';
import { dirname, resolve } from 'node:path';
import type { KubeaPlugin, KubeaPluginFactory } from '../../extensions/api.ts';
import { sanitizeArchiveContent } from '../../extensions/storage.ts';
import { resolveConfined } from '../../filesApi.ts';
import type {
  CheckpointDiffEntry,
  CheckpointDiffResult,
  CheckpointRestoreConflict,
  CheckpointRestoreResult,
  WorkspaceCheckpointRecord,
} from '../../harness/types.ts';
import { WORKSPACE_CHECKPOINTS_MANIFEST } from './manifest.ts';
import {
  DEFAULT_MAX_CHECKPOINTS,
  DEFAULT_MAX_FILE_BYTES,
  DEFAULT_MAX_SCAN_FILES,
  DEFAULT_MAX_TOTAL_BYTES,
  captureAfterToolCore,
  captureBeforeToolCore,
  createSnapshotUnlocked,
  enforceCheckpointRetention,
  writeCheckpointIndex,
  readCheckpointBlob,
  readCheckpointIndex,
  resolveCheckpointBlobPath,
  resolveCheckpointsRoot,
  sanitizeCheckpointSessionId,
  sha256Buffer,
  withCheckpointWorkspaceLock,
  type BeforeToolCapture,
  type CheckpointCaps,
} from './snapshotCore.ts';

const HOOKED_CHECKPOINT_TOOLS = new Set(['Write', 'Edit', 'MultiEdit', 'Bash']);
const MAX_DIFF_CHARS = 32 * 1024;
const SENSITIVE_BASENAME_RE = /^(?:\.env(?:\..+)?|kubeconfig(?:\.[^/]+)?|credentials(?:\.[^/]+)?|id_(?:rsa|ed25519|ecdsa|dsa)(?:\.pub)?|\.(?:npmrc|netrc))$/i;
const SENSITIVE_EXT_RE = /\.(?:pem|key|p12|pfx|kubeconfig)$/i;

export function isSensitiveCheckpointPath(relPath: string): boolean {
  const segs = relPath.replace(/\\/g, '/').split('/').filter(Boolean);
  if (segs.length === 0) return false;
  const base = segs[segs.length - 1];
  return SENSITIVE_BASENAME_RE.test(base) || SENSITIVE_EXT_RE.test(base) || segs.some((s) => s.toLowerCase() === 'credentials');
}

function normalizeExpectedSha(val: string | null | undefined): string | null {
  return typeof val === 'string' && val.trim() !== '' ? val.trim() : null;
}

export function isCheckpointHookedTool(toolName: string): boolean {
  return HOOKED_CHECKPOINT_TOOLS.has(toolName);
}

function buildUnifiedDiff(relPath: string, currentText: string, targetText: string): { diff: string; truncated: boolean; redacted: boolean } {
  const safeCur = sanitizeArchiveContent(currentText);
  const safeTarget = sanitizeArchiveContent(targetText);
  const redacted = safeCur !== currentText || safeTarget !== targetText;
  const aLines = safeCur === '' ? [] : safeCur.split(/\r?\n/);
  const bLines = safeTarget === '' ? [] : safeTarget.split(/\r?\n/);
  if (aLines.length === bLines.length && aLines.every((l, i) => l === bLines[i])) {
    return { diff: '', truncated: false, redacted };
  }
  const out = [`--- current/${relPath}`, `+++ checkpoint/${relPath}`, `@@ -1,${aLines.length} +1,${bLines.length} @@`];
  let i = 0, j = 0;
  while (i < aLines.length && j < bLines.length && aLines[i] === bLines[j]) { i++; j++; }
  let aEnd = aLines.length - 1, bEnd = bLines.length - 1;
  while (aEnd >= i && bEnd >= j && aLines[aEnd] === bLines[bEnd]) { aEnd--; bEnd--; }
  for (let k = Math.max(0, i - 2); k < i; k++) out.push(` ${aLines[k]}`);
  for (let k = i; k <= aEnd; k++) out.push(`-${aLines[k]}`);
  for (let k = j; k <= bEnd; k++) out.push(`+${bLines[k]}`);
  for (let k = aEnd + 1; k <= Math.min(aLines.length - 1, aEnd + 2); k++) out.push(` ${aLines[k]}`);
  let diff = out.join('\n');
  let truncated = false;
  if (diff.length > MAX_DIFF_CHARS) { diff = diff.slice(0, MAX_DIFF_CHARS) + '\n... [diff truncated]'; truncated = true; }
  return { diff, truncated, redacted };
}

export interface CheckpointManagerOptions {
  workspaceBase: string;
  caps?: Partial<CheckpointCaps>;
  now?: () => number;
}

export class WorkspaceCheckpointManager {
  private readonly workspaceBase: string;
  private readonly caps: CheckpointCaps;
  private readonly now: () => number;

  constructor(opts: CheckpointManagerOptions) {
    this.workspaceBase = resolve(opts.workspaceBase);
    this.caps = {
      maxCheckpoints: Math.max(1, Math.floor(opts.caps?.maxCheckpoints ?? DEFAULT_MAX_CHECKPOINTS)),
      maxTotalBytes: Math.max(1024, Math.floor(opts.caps?.maxTotalBytes ?? DEFAULT_MAX_TOTAL_BYTES)),
      maxFileBytes: Math.max(256, Math.floor(opts.caps?.maxFileBytes ?? DEFAULT_MAX_FILE_BYTES)),
      maxScanFiles: Math.max(1, Math.floor(opts.caps?.maxScanFiles ?? DEFAULT_MAX_SCAN_FILES)),
    };
    this.now = opts.now ?? Date.now;
  }

  getSessionRoot(sessionId: string, workspaceCwd?: string): string {
    return resolveCheckpointsRoot(this.workspaceBase, sessionId, workspaceCwd);
  }

  async listCheckpoints(sessionId: string, workspaceCwd?: string): Promise<WorkspaceCheckpointRecord[]> {
    const idx = await readCheckpointIndex(this.getSessionRoot(sessionId, workspaceCwd));
    return [...idx.checkpoints].reverse();
  }

  captureBeforeTool(opts: { sessionId: string; workspaceCwd: string; toolName: string; args: unknown }): Promise<BeforeToolCapture | null> {
    return captureBeforeToolCore(this.getSessionRoot(opts.sessionId, opts.workspaceCwd), this.caps, opts);
  }

  captureAfterTool(opts: { sessionId: string; ownerUserId?: string; turnId?: string; entryId?: string; workspaceCwd: string; capture: BeforeToolCapture }): Promise<WorkspaceCheckpointRecord | null> {
    return captureAfterToolCore(this.getSessionRoot(opts.sessionId, opts.workspaceCwd), this.caps, { ...opts, now: this.now });
  }

  createManualSnapshot(opts: { sessionId: string; ownerUserId?: string; workspaceCwd: string; entryId?: string; sourceTool?: string }): Promise<WorkspaceCheckpointRecord> {
    const root = this.getSessionRoot(opts.sessionId, opts.workspaceCwd);
    return withCheckpointWorkspaceLock(root, async () => {
      const idx = await readCheckpointIndex(root);
      return createSnapshotUnlocked(root, idx, this.caps, { ...opts, sourceTool: opts.sourceTool ?? 'manual_checkpoint', now: this.now });
    });
  }

  async diffCheckpoint(opts: { sessionId: string; checkpointId: string; workspaceCwd: string; mode?: 'before' | 'after'; paths?: string[] }): Promise<CheckpointDiffResult> {
    const root = this.getSessionRoot(opts.sessionId, opts.workspaceCwd);
    const idx = await readCheckpointIndex(root);
    const cp = idx.checkpoints.find((c) => c.checkpoint_id === opts.checkpointId);
    if (!cp) throw new Error(`checkpoint not found: ${opts.checkpointId}`);

    const useAfter = opts.mode === 'after';
    const pathFilter = opts.paths && opts.paths.length > 0 ? new Set(opts.paths.map((p) => p.replace(/\\/g, '/'))) : null;
    const diffs: CheckpointDiffEntry[] = [];
    const expectedHashes: Record<string, string | null> = {};
    let anyRedacted = false;
    for (const item of cp.manifest) {
      if (pathFilter && !pathFilter.has(item.path)) continue;
      const loc = resolveConfined(opts.workspaceCwd, item.path);
      const targetSha = useAfter ? item.after_sha256 : item.before_sha256;
      const curExists = existsSync(loc.abs) && !lstatSync(loc.abs).isSymbolicLink();
      const curBuf = curExists ? (await readFile(loc.realAbs).catch(() => null)) : null;
      const curSha = curBuf ? sha256Buffer(curBuf) : null;
      expectedHashes[loc.rel] = curSha;
      const sensitivePath = isSensitiveCheckpointPath(loc.rel);
      if (sensitivePath) {
        if (curSha !== (targetSha ?? null)) {
          anyRedacted = true;
          const kind = !targetSha ? 'deleted' : !curExists ? 'created' : 'modified';
          diffs.push({
            path: loc.rel, kind, action: kind,
            diff: `--- current/${loc.rel}\n+++ checkpoint/${loc.rel}\n[REDACTED: sensitive file path]`,
            current_sha256: curSha, target_sha256: targetSha ?? null,
            redacted: true, sensitive_redacted: true,
          });
        }
        continue;
      }
      const curText = curBuf ? curBuf.toString('utf8') : '';
      const blob = targetSha ? await readCheckpointBlob(root, targetSha) : null;
      const targetText = targetSha ? (blob ? blob.toString('utf8') : '[missing blob]') : '';
      const { diff, truncated, redacted } = buildUnifiedDiff(loc.rel, curText, targetText);
      if (redacted) anyRedacted = true;
      if (diff) {
        const kind = !targetSha ? 'deleted' : !curExists ? 'created' : 'modified';
        diffs.push({
          path: loc.rel, kind, action: kind, diff, current_sha256: curSha, target_sha256: targetSha ?? null,
          ...(truncated ? { truncated: true } : {}),
          ...(redacted ? { redacted: true, sensitive_redacted: true } : {}),
        });
      }
    }
    return {
      checkpoint_id: cp.checkpoint_id, session_id: opts.sessionId, partial: cp.partial, skipped: cp.skipped,
      diffs, files: diffs, expected_hashes: expectedHashes, redacted: anyRedacted, external_ops_not_rolled_back: true,
    };
  }

  restoreCheckpoint(opts: {
    sessionId: string;
    checkpointId: string;
    workspaceCwd: string;
    ownerUserId?: string;
    expectedHashes?: Record<string, string | null>;
    paths?: string[];
    mode?: 'before' | 'after';
    hasActiveModifyingTurn?: () => boolean;
  }): Promise<CheckpointRestoreResult> {
    const root = this.getSessionRoot(opts.sessionId, opts.workspaceCwd);
    return withCheckpointWorkspaceLock(root, async () => {
      if (opts.hasActiveModifyingTurn?.()) {
        return { ok: false, status: 409, checkpoint_id: opts.checkpointId, restored: [], deleted: [], conflicts: [], external_ops_not_rolled_back: true, error: 'turn_active' };
      }
      const idx = await readCheckpointIndex(root);
      const cp = idx.checkpoints.find((c) => c.checkpoint_id === opts.checkpointId);
      if (!cp) {
        return { ok: false, status: 404, checkpoint_id: opts.checkpointId, restored: [], deleted: [], conflicts: [], external_ops_not_rolled_back: true, error: 'checkpoint_not_found' };
      }
      const useAfter = opts.mode === 'after';
      const pathFilter = opts.paths && opts.paths.length > 0 ? new Set(opts.paths.map((p) => p.replace(/\\/g, '/'))) : null;
      const conflicts: CheckpointRestoreConflict[] = [];
      const resolvedItems: Array<{ rel: string; realAbs: string; targetSha?: string }> = [];
      const currentHashes = new Map<string, string | null>();

      for (const item of cp.manifest) {
        if (pathFilter && !pathFilter.has(item.path)) continue;
        const loc = resolveConfined(opts.workspaceCwd, item.path);
        const targetSha = useAfter ? item.after_sha256 : item.before_sha256;
        if (targetSha && !existsSync(resolveCheckpointBlobPath(root, targetSha))) {
          return {
            ok: false, status: 409, checkpoint_id: cp.checkpoint_id, restored: [], deleted: [],
            conflicts: [{ path: loc.rel, expected_sha256: targetSha, actual_sha256: null, reason: 'missing_blob' }],
            external_ops_not_rolled_back: true, error: 'checkpoint_blob_missing',
          };
        }
        let curSha: string | null = null;
        if (existsSync(loc.abs)) {
          if (lstatSync(loc.abs).isSymbolicLink()) {
            conflicts.push({ path: loc.rel, expected_sha256: opts.expectedHashes?.[loc.rel] ?? null, actual_sha256: null, reason: 'symlink_blocked' });
            continue;
          }
          curSha = sha256Buffer(await readFile(loc.realAbs));
        }
        currentHashes.set(loc.rel, curSha);
        if (opts.expectedHashes && Object.prototype.hasOwnProperty.call(opts.expectedHashes, loc.rel)) {
          const normExp = normalizeExpectedSha(opts.expectedHashes[loc.rel]);
          if (normExp !== curSha) {
            conflicts.push({ path: loc.rel, expected_sha256: normExp, actual_sha256: curSha, reason: 'hash_mismatch' });
          }
        }
        resolvedItems.push({ rel: loc.rel, realAbs: loc.realAbs, targetSha });
      }
      if (opts.expectedHashes) {
        for (const [rawPath, expSha] of Object.entries(opts.expectedHashes)) {
          if (currentHashes.has(rawPath)) continue;
          const loc = resolveConfined(opts.workspaceCwd, rawPath);
          if (currentHashes.has(loc.rel)) continue;
          const curSha = existsSync(loc.abs) && !lstatSync(loc.abs).isSymbolicLink() ? sha256Buffer(await readFile(loc.realAbs)) : null;
          const normExp = normalizeExpectedSha(expSha);
          if (curSha !== normExp) conflicts.push({ path: loc.rel, expected_sha256: normExp, actual_sha256: curSha, reason: 'hash_mismatch' });
        }
      }
      if (conflicts.length > 0) {
        return { ok: false, status: 409, checkpoint_id: cp.checkpoint_id, restored: [], deleted: [], conflicts, external_ops_not_rolled_back: true, error: 'hash_conflict' };
      }

      // ALWAYS create an automatic pre-restore protection snapshot FIRST.
      const protection = await createSnapshotUnlocked(root, idx, this.caps, {
        sessionId: opts.sessionId, ownerUserId: opts.ownerUserId, workspaceCwd: opts.workspaceCwd, sourceTool: 'pre_restore_protection', now: this.now, deferRetention: true,
      });

      // Keep the restore source pinned until every blob has been read.
      try {
        const restored: string[] = [];
        const deleted: string[] = [];
        for (const item of resolvedItems) {
          const expectedNow = currentHashes.get(item.rel) ?? null;
          const actualNow = existsSync(item.realAbs) ? sha256Buffer(await readFile(item.realAbs)) : null;
          if (actualNow !== expectedNow) {
            return {
              ok: false, status: 409, checkpoint_id: cp.checkpoint_id, restored, deleted,
              conflicts: [{ path: item.rel, expected_sha256: expectedNow, actual_sha256: actualNow, reason: 'concurrent_modification' }],
              protection_checkpoint_id: protection.checkpoint_id, external_ops_not_rolled_back: true, error: 'hash_conflict',
            };
          }
          if (item.targetSha) {
            const buf = await readCheckpointBlob(root, item.targetSha);
            if (!buf) {
              return {
                ok: false, status: 409, checkpoint_id: cp.checkpoint_id, restored, deleted,
                conflicts: [{ path: item.rel, expected_sha256: item.targetSha, actual_sha256: null, reason: 'missing_blob' }],
                protection_checkpoint_id: protection.checkpoint_id, external_ops_not_rolled_back: true, error: 'checkpoint_blob_missing',
              };
            }
            await mkdir(dirname(item.realAbs), { recursive: true });
            const tmp = `${item.realAbs}.chk-tmp-${process.pid}-${Date.now()}`;
            await writeFile(tmp, buf);
            await rename(tmp, item.realAbs);
            restored.push(item.rel);
          } else if (existsSync(item.realAbs)) {
            await rm(item.realAbs, { force: true });
            deleted.push(item.rel);
          }
        }
        return { ok: true, status: 200, checkpoint_id: cp.checkpoint_id, restored, restored_paths: [...restored, ...deleted], deleted, conflicts: [], protection_checkpoint_id: protection.checkpoint_id, external_ops_not_rolled_back: true };
      } finally {
        await enforceCheckpointRetention(root, idx, this.caps);
        await writeCheckpointIndex(root, idx);
      }
    });
  }
}

export async function notifyCheckpointToGo(opts: {
  bffUrl?: string;
  sidecarToken?: string;
  mcpScopeToken?: string;
  record: WorkspaceCheckpointRecord;
  fetchFn?: typeof fetch;
  timeoutMs?: number;
}): Promise<boolean> {
  const base = (opts.bffUrl ?? '').trim().replace(/\/+$/, '');
  if (!base) return false;
  const scopeTok = opts.mcpScopeToken?.trim() ?? '';
  try {
    const res = await (opts.fetchFn ?? globalThis.fetch)(`${base}/api/agent/internal/checkpoints`, {
      method: 'POST',
      headers: {
        'content-type': 'application/json',
        ...(opts.sidecarToken ? { authorization: `Bearer ${opts.sidecarToken}` } : {}),
        ...(scopeTok ? { 'X-Kubea-MCP-Scope': scopeTok } : {}),
      },
      body: JSON.stringify({
        checkpoint_id: opts.record.checkpoint_id, session_id: opts.record.session_id,
        owner_user_id: opts.record.owner_user_id ?? '', entry_id: opts.record.entry_id ?? '',
        source_tool: opts.record.source_tool, partial: opts.record.partial,
        manifest: opts.record.manifest, skipped: opts.record.skipped,
        total_bytes: opts.record.total_bytes, created_at: opts.record.created_at,
      }),
      signal: AbortSignal.timeout(opts.timeoutMs ?? 4000),
    });
    await res.body?.cancel().catch(() => {});
    return res.ok;
  } catch { return false; }
}

export interface TurnCheckpointHooks {
  beforeToolExecute(toolCallId: string, toolName: string, args: unknown): Promise<void>;
  afterToolExecute(toolCallId: string, toolName: string, entryId?: string): Promise<WorkspaceCheckpointRecord | null>;
  clearPending(): void;
}

export function resolveCheckpointCapsFromConfig(cfg?: Readonly<Record<string, unknown>>): Partial<CheckpointCaps> {
  if (!cfg) return {};
  const num = (k: string) => (typeof cfg[k] === 'number' && Number.isFinite(cfg[k]) && (cfg[k] as number) > 0 ? (cfg[k] as number) : undefined);
  return {
    ...(num('max_checkpoints') ? { maxCheckpoints: num('max_checkpoints') } : {}),
    ...(num('max_total_bytes') ? { maxTotalBytes: num('max_total_bytes') } : {}),
    ...(num('max_file_bytes') ? { maxFileBytes: num('max_file_bytes') } : {}),
    ...(num('max_scan_files') ? { maxScanFiles: num('max_scan_files') } : {}),
  };
}

export function createTurnCheckpointSetup(opts: {
  enabled: boolean;
  workspaceBase: string;
  pluginConfig?: Readonly<Record<string, unknown>>;
  checkpointManager?: WorkspaceCheckpointManager;
  sessionId: string;
  ownerUserId?: string;
  turnId: string;
  workspaceCwd: string;
  bffUrl?: string;
  sidecarToken?: string;
  mcpScopeToken?: string;
  notifyBff?: boolean;
  fetchFn?: typeof fetch;
  onCheckpointCreated?: (record: WorkspaceCheckpointRecord) => void;
  now?: () => number;
}): { manager: WorkspaceCheckpointManager; hooks: TurnCheckpointHooks } {
  const manager = opts.checkpointManager ?? new WorkspaceCheckpointManager({
    workspaceBase: opts.workspaceBase, caps: resolveCheckpointCapsFromConfig(opts.pluginConfig), now: opts.now,
  });
  const pending = new Map<string, BeforeToolCapture>();
  const hooks: TurnCheckpointHooks = {
    async beforeToolExecute(toolCallId, toolName, args) {
      if (!opts.enabled || !opts.workspaceCwd || !isCheckpointHookedTool(toolName)) return;
      try {
        const cap = await manager.captureBeforeTool({ sessionId: opts.sessionId, workspaceCwd: opts.workspaceCwd, toolName, args });
        if (cap) pending.set(toolCallId, cap);
      } catch { /* non-fatal */ }
    },
    async afterToolExecute(toolCallId, _toolName, entryId) {
      const cap = pending.get(toolCallId);
      pending.delete(toolCallId);
      if (!cap || !opts.enabled || !opts.workspaceCwd) return null;
      try {
        const record = await manager.captureAfterTool({ sessionId: opts.sessionId, ownerUserId: opts.ownerUserId, turnId: opts.turnId, entryId, workspaceCwd: opts.workspaceCwd, capture: cap });
        if (record) {
          opts.onCheckpointCreated?.(record);
          if (opts.notifyBff && opts.bffUrl) void notifyCheckpointToGo({ bffUrl: opts.bffUrl, sidecarToken: opts.sidecarToken, mcpScopeToken: opts.mcpScopeToken, record, fetchFn: opts.fetchFn });
        }
        return record;
      } catch { return null; }
    },
    clearPending() { pending.clear(); },
  };
  return { manager, hooks };
}

export function createWorkspaceCheckpointsPluginFactory(): KubeaPluginFactory {
  return {
    manifest: WORKSPACE_CHECKPOINTS_MANIFEST,
    create(): KubeaPlugin {
      return {
        manifest: WORKSPACE_CHECKPOINTS_MANIFEST,
        setup(api) {
          api.storage.setState('initialized', true);
          api.events.emitPluginEvent('workspace_checkpoints_ready', {
            max_checkpoints: typeof api.config.max_checkpoints === 'number' ? api.config.max_checkpoints : DEFAULT_MAX_CHECKPOINTS,
            max_total_bytes: typeof api.config.max_total_bytes === 'number' ? api.config.max_total_bytes : DEFAULT_MAX_TOTAL_BYTES,
          });
        },
      };
    },
  };
}

export {
  WORKSPACE_CHECKPOINTS_MANIFEST,
  DEFAULT_MAX_CHECKPOINTS,
  DEFAULT_MAX_TOTAL_BYTES,
  DEFAULT_MAX_FILE_BYTES,
  DEFAULT_MAX_SCAN_FILES,
  resolveCheckpointsRoot,
  resolveCheckpointBlobPath,
  sanitizeCheckpointSessionId,
  sha256Buffer,
  withCheckpointWorkspaceLock,
  type BeforeToolCapture,
  type CheckpointCaps,
};
