import { createHash, randomUUID } from 'node:crypto';
import { existsSync, lstatSync } from 'node:fs';
import { mkdir, readdir, readFile, rename, rm, stat, writeFile } from 'node:fs/promises';
import { dirname, isAbsolute, join, relative, resolve, sep } from 'node:path';
import { assertOutsideWorkspace } from '../../extensions/storage.ts';
import { resolveConfined } from '../../filesApi.ts';
import type {
  CheckpointFileChange,
  CheckpointSkippedItem,
  WorkspaceCheckpointRecord,
} from '../../harness/types.ts';

export const DEFAULT_MAX_CHECKPOINTS = 30;
export const DEFAULT_MAX_TOTAL_BYTES = 256 * 1024 * 1024;
export const DEFAULT_MAX_FILE_BYTES = 10 * 1024 * 1024;
export const DEFAULT_MAX_SCAN_FILES = 2000;
const SHA256_RE = /^[a-f0-9]{64}$/;

const workspaceLocks = new Map<string, Promise<void>>();

export async function withCheckpointWorkspaceLock<T>(lockKey: string, fn: () => Promise<T>): Promise<T> {
  const prev = workspaceLocks.get(lockKey) ?? Promise.resolve();
  let release!: () => void;
  const next = new Promise<void>((r) => { release = r; });
  const tail = prev.then(() => next, () => next);
  workspaceLocks.set(lockKey, tail);
  await prev;
  try { return await fn(); } finally {
    release();
    if (workspaceLocks.get(lockKey) === tail) workspaceLocks.delete(lockKey);
  }
}

export function sanitizeCheckpointSessionId(sessionId: string): string {
  const raw = sessionId.trim();
  if (!raw) throw new Error('session_id is required for checkpoint storage');
  const stem = raw.replace(/[^a-zA-Z0-9_-]/g, '_').replace(/^_+|_+$/g, '') || 'sess';
  const digest = createHash('sha256').update(raw, 'utf8').digest('hex').slice(0, 12);
  return `${stem.slice(0, 48)}-${digest}`;
}

/** Resolve out-of-workspace checkpoint root: `path.resolve(workspaceBase, '..', 'agent-checkpoints', safeSessionId)`. */
export function resolveCheckpointsRoot(workspaceBase: string, sessionId: string, workspaceCwd?: string): string {
  const root = resolve(workspaceBase, '..', 'agent-checkpoints', sanitizeCheckpointSessionId(sessionId));
  assertOutsideWorkspace(root, workspaceBase);
  assertOutsideWorkspace(root, workspaceCwd);
  return root;
}

export function resolveCheckpointBlobPath(sessionRoot: string, sha256: string): string {
  if (!SHA256_RE.test(sha256)) throw new Error(`invalid checkpoint blob sha256: ${sha256}`);
  return join(sessionRoot, 'blobs', sha256);
}

export function sha256Buffer(buf: Buffer): string {
  return createHash('sha256').update(buf).digest('hex');
}

function classifySkippedSegment(relPath: string): 'node_modules' | 'kubea_internal' | null {
  for (const s of relPath.replace(/\\/g, '/').split('/').filter(Boolean)) {
    if (s === 'node_modules') return 'node_modules';
    if (s.startsWith('.kubea-')) return 'kubea_internal';
  }
  return null;
}

export interface CheckpointCaps {
  maxCheckpoints: number;
  maxTotalBytes: number;
  maxFileBytes: number;
  maxScanFiles: number;
}

export interface ScannedFile {
  relPath: string;
  sha256: string;
  size: number;
}

export interface StoredCheckpointIndex {
  checkpoints: WorkspaceCheckpointRecord[];
  blob_sizes: Record<string, number>;
}

export interface BeforeToolCapture {
  toolName: string;
  filePath?: string;
  beforeFile?: { relPath: string; exists: boolean; sha256?: string; size?: number; skipped?: CheckpointSkippedItem };
  beforeScan?: { files: Map<string, ScannedFile>; skipped: CheckpointSkippedItem[]; partial: boolean };
  bashMayEscapeWorkspace?: boolean;
}

export async function readCheckpointIndex(sessionRoot: string): Promise<StoredCheckpointIndex> {
  const p = join(sessionRoot, 'index.json');
  if (!existsSync(p)) return { checkpoints: [], blob_sizes: {} };
  try {
    const parsed = JSON.parse(await readFile(p, 'utf8')) as Partial<StoredCheckpointIndex>;
    return {
      checkpoints: Array.isArray(parsed.checkpoints) ? parsed.checkpoints : [],
      blob_sizes: parsed.blob_sizes && typeof parsed.blob_sizes === 'object' ? parsed.blob_sizes : {},
    };
  } catch {
    return { checkpoints: [], blob_sizes: {} };
  }
}

export async function writeCheckpointIndex(sessionRoot: string, idx: StoredCheckpointIndex): Promise<void> {
  await mkdir(join(sessionRoot, 'blobs'), { recursive: true });
  const target = join(sessionRoot, 'index.json');
  const tmp = `${target}.tmp-${process.pid}-${Date.now()}`;
  await writeFile(tmp, JSON.stringify(idx), 'utf8');
  await rename(tmp, target);
}

export async function storeCheckpointBlob(sessionRoot: string, buf: Buffer, blobSizes: Record<string, number>): Promise<string> {
  const digest = sha256Buffer(buf);
  const blobPath = resolveCheckpointBlobPath(sessionRoot, digest);
  blobSizes[digest] = buf.length;
  if (!existsSync(blobPath)) {
    await mkdir(dirname(blobPath), { recursive: true });
    const tmp = `${blobPath}.tmp-${process.pid}-${Date.now()}`;
    await writeFile(tmp, buf);
    await rename(tmp, blobPath);
  }
  return digest;
}

export async function readCheckpointBlob(sessionRoot: string, sha256: string): Promise<Buffer | null> {
  const blobPath = resolveCheckpointBlobPath(sessionRoot, sha256);
  return existsSync(blobPath) ? await readFile(blobPath) : null;
}

function collectReferencedBlobs(checkpoints: readonly WorkspaceCheckpointRecord[]): Set<string> {
  const refs = new Set<string>();
  for (const cp of checkpoints) {
    for (const item of cp.manifest) {
      if (item.before_sha256) refs.add(item.before_sha256);
      if (item.after_sha256) refs.add(item.after_sha256);
    }
  }
  return refs;
}

export async function enforceCheckpointRetention(sessionRoot: string, idx: StoredCheckpointIndex, caps: CheckpointCaps): Promise<number> {
  while (idx.checkpoints.length > caps.maxCheckpoints) idx.checkpoints.shift();
  const measure = async () => {
    const refs = collectReferencedBlobs(idx.checkpoints);
    let total = 0;
    for (const sha of refs) {
      if (typeof idx.blob_sizes[sha] === 'number' && idx.blob_sizes[sha] >= 0) total += idx.blob_sizes[sha];
      else {
        try { const sz = (await stat(resolveCheckpointBlobPath(sessionRoot, sha))).size; idx.blob_sizes[sha] = sz; total += sz; } catch { /* missing */ }
      }
    }
    return { refs, total };
  };
  let stats = await measure();
  while (stats.total > caps.maxTotalBytes && idx.checkpoints.length > 1) {
    idx.checkpoints.shift();
    stats = await measure();
  }
  const blobsDir = join(sessionRoot, 'blobs');
  if (existsSync(blobsDir)) {
    for (const entry of await readdir(blobsDir, { withFileTypes: true }).catch(() => [])) {
      if (entry.isFile() && SHA256_RE.test(entry.name) && !stats.refs.has(entry.name)) {
        await rm(join(blobsDir, entry.name), { force: true }).catch(() => {});
        delete idx.blob_sizes[entry.name];
      }
    }
  }
  for (const k of Object.keys(idx.blob_sizes)) {
    if (!stats.refs.has(k)) delete idx.blob_sizes[k];
  }
  return stats.total;
}

async function inspectSingleFile(workspaceCwd: string, rawRelPath: string, maxFileBytes: number) {
  let loc;
  try {
    const abs = resolve(workspaceCwd, rawRelPath);
    const rel = relative(resolve(workspaceCwd), abs).split(sep).join('/');
    if (!rel || rel.startsWith('..') || isAbsolute(rel)) {
      return { exists: false, skipped: { path: rawRelPath, reason: 'confined_error' as const } };
    }
    const segSkip = classifySkippedSegment(rel);
    if (segSkip) return { relPath: rel, exists: false, skipped: { path: rel, reason: segSkip } };
    loc = resolveConfined(workspaceCwd, rel);
  } catch {
    return { exists: false, skipped: { path: rawRelPath, reason: 'confined_error' as const } };
  }
  if (!existsSync(loc.abs)) return { relPath: loc.rel, exists: false };
  try {
    const lst = lstatSync(loc.abs);
    if (lst.isSymbolicLink()) return { relPath: loc.rel, exists: false, skipped: { path: loc.rel, reason: 'symlink' as const } };
    if (!lst.isFile()) return { relPath: loc.rel, exists: false };
    if (lst.size > maxFileBytes) return { relPath: loc.rel, exists: true, size: lst.size, skipped: { path: loc.rel, reason: 'too_large' as const, size: lst.size } };
    const buf = await readFile(loc.realAbs);
    return { relPath: loc.rel, exists: true, buf, sha256: sha256Buffer(buf), size: buf.length };
  } catch {
    return { relPath: loc.rel, exists: false, skipped: { path: loc.rel, reason: 'unreadable' as const } };
  }
}

export async function scanWorkspaceManifest(
  workspaceCwd: string,
  caps: CheckpointCaps,
  sessionRoot?: string,
  blobSizes?: Record<string, number>,
): Promise<{ files: Map<string, ScannedFile>; skipped: CheckpointSkippedItem[]; partial: boolean }> {
  const files = new Map<string, ScannedFile>();
  const skipped: CheckpointSkippedItem[] = [];
  let partial = false, scannedCount = 0, totalReadBytes = 0;
  if (!workspaceCwd || !existsSync(workspaceCwd)) return { files, skipped, partial };
  const rootAbs = resolve(workspaceCwd);

  const walk = async (dirAbs: string, relPrefix: string): Promise<void> => {
    let entries;
    try { entries = (await readdir(dirAbs, { withFileTypes: true })).sort((a, b) => a.name.localeCompare(b.name)); }
    catch { partial = true; return; }
    for (const d of entries) {
      const rel = relPrefix ? `${relPrefix}/${d.name}` : d.name;
      if (d.name === 'node_modules') { skipped.push({ path: rel, reason: 'node_modules' }); continue; }
      if (d.name.startsWith('.kubea-')) { skipped.push({ path: rel, reason: 'kubea_internal' }); continue; }
      if (d.isSymbolicLink()) { skipped.push({ path: rel, reason: 'symlink' }); continue; }
      const fullAbs = join(dirAbs, d.name);
      if (d.isDirectory()) { await walk(fullAbs, rel); continue; }
      if (!d.isFile()) continue;
      if (scannedCount >= caps.maxScanFiles) { partial = true; skipped.push({ path: rel, reason: 'scan_limit' }); continue; }
      scannedCount += 1;
      try {
        const loc = resolveConfined(rootAbs, rel);
        const st = lstatSync(loc.abs);
        if (st.isSymbolicLink()) { skipped.push({ path: rel, reason: 'symlink' }); continue; }
        if (st.size > caps.maxFileBytes) { skipped.push({ path: rel, reason: 'too_large', size: st.size }); continue; }
        if (totalReadBytes + st.size > caps.maxTotalBytes) { partial = true; skipped.push({ path: rel, reason: 'scan_limit', size: st.size }); continue; }
        const buf = await readFile(loc.realAbs);
        totalReadBytes += buf.length;
        const sha = sessionRoot && blobSizes ? await storeCheckpointBlob(sessionRoot, buf, blobSizes) : sha256Buffer(buf);
        files.set(loc.rel, { relPath: loc.rel, sha256: sha, size: buf.length });
      } catch { partial = true; skipped.push({ path: rel, reason: 'unreadable' }); }
    }
  };
  await walk(rootAbs, '');
  return { files, skipped, partial };
}

export async function createSnapshotUnlocked(
  root: string,
  idx: StoredCheckpointIndex,
  caps: CheckpointCaps,
  opts: { sessionId: string; ownerUserId?: string; workspaceCwd: string; entryId?: string; sourceTool: string; now: () => number; deferRetention?: boolean },
): Promise<WorkspaceCheckpointRecord> {
  const scan = await scanWorkspaceManifest(opts.workspaceCwd, caps, root, idx.blob_sizes);
  const manifest: CheckpointFileChange[] = [...scan.files.values()]
    .sort((a, b) => a.relPath.localeCompare(b.relPath))
    .map((f) => ({ path: f.relPath, kind: 'modified' as const, before_sha256: f.sha256, after_sha256: f.sha256, before_size: f.size, after_size: f.size }));
  const record: WorkspaceCheckpointRecord = {
    checkpoint_id: `chk_${randomUUID().replace(/-/g, '').slice(0, 16)}`,
    session_id: opts.sessionId,
    ...(opts.ownerUserId ? { owner_user_id: opts.ownerUserId } : {}),
    ...(opts.entryId ? { entry_id: opts.entryId } : {}),
    source_tool: opts.sourceTool,
    partial: scan.partial,
    manifest,
    skipped: scan.skipped,
    total_bytes: manifest.reduce((s, m) => s + (m.after_size ?? 0), 0),
    created_at: new Date(opts.now()).toISOString(),
  };
  idx.checkpoints.push(record);
  if (!opts.deferRetention) await enforceCheckpointRetention(root, idx, caps);
  await writeCheckpointIndex(root, idx);
  return record;
}

export async function captureBeforeToolCore(
  root: string,
  caps: CheckpointCaps,
  opts: { workspaceCwd: string; toolName: string; args: unknown },
): Promise<BeforeToolCapture | null> {
  if (!opts.workspaceCwd) return null;
  if (opts.toolName === 'Write' || opts.toolName === 'Edit' || opts.toolName === 'MultiEdit') {
    const filePath = typeof (opts.args as { file_path?: unknown })?.file_path === 'string' ? (opts.args as { file_path: string }).file_path : '';
    if (!filePath) return null;
    return withCheckpointWorkspaceLock(root, async () => {
      const idx = await readCheckpointIndex(root);
      const info = await inspectSingleFile(opts.workspaceCwd, filePath, caps.maxFileBytes);
      if (info.exists && info.buf) { await storeCheckpointBlob(root, info.buf, idx.blob_sizes); await writeCheckpointIndex(root, idx); }
      return {
        toolName: opts.toolName, filePath,
        beforeFile: { relPath: info.relPath ?? filePath, exists: info.exists, sha256: info.sha256, size: info.size, skipped: info.skipped },
      };
    });
  }
  if (opts.toolName === 'Bash') {
    const cmd = typeof (opts.args as { command?: unknown })?.command === 'string' ? (opts.args as { command: string }).command : '';
    const mayEscape = /(?:^|[\s;|&])(?:\/(?:tmp|var|etc|home|opt|usr)\b|\.\.\/)/.test(cmd);
    return withCheckpointWorkspaceLock(root, async () => {
      const idx = await readCheckpointIndex(root);
      const scan = await scanWorkspaceManifest(opts.workspaceCwd, caps, root, idx.blob_sizes);
      await writeCheckpointIndex(root, idx);
      return { toolName: 'Bash', beforeScan: scan, bashMayEscapeWorkspace: mayEscape };
    });
  }
  return null;
}

export async function captureAfterToolCore(
  root: string,
  caps: CheckpointCaps,
  opts: { sessionId: string; ownerUserId?: string; turnId?: string; entryId?: string; workspaceCwd: string; capture: BeforeToolCapture; now: () => number },
): Promise<WorkspaceCheckpointRecord | null> {
  return withCheckpointWorkspaceLock(root, async () => {
    const idx = await readCheckpointIndex(root);
    const manifest: CheckpointFileChange[] = [];
    const skipped: CheckpointSkippedItem[] = [];
    let partial = false;

    if (opts.capture.toolName === 'Bash' && opts.capture.beforeScan) {
      const afterScan = await scanWorkspaceManifest(opts.workspaceCwd, caps, root, idx.blob_sizes);
      partial = Boolean(opts.capture.beforeScan.partial || afterScan.partial || opts.capture.bashMayEscapeWorkspace);
      const skipMap = new Map<string, CheckpointSkippedItem>();
      for (const s of [...opts.capture.beforeScan.skipped, ...afterScan.skipped]) skipMap.set(`${s.path}:${s.reason}`, s);
      skipped.push(...skipMap.values());
      for (const [rel, af] of afterScan.files) {
        const bf = opts.capture.beforeScan.files.get(rel);
        if (!bf) manifest.push({ path: rel, kind: 'created', after_sha256: af.sha256, after_size: af.size });
        else if (bf.sha256 !== af.sha256) manifest.push({ path: rel, kind: 'modified', before_sha256: bf.sha256, after_sha256: af.sha256, before_size: bf.size, after_size: af.size });
      }
      for (const [rel, bf] of opts.capture.beforeScan.files) {
        if (!afterScan.files.has(rel)) manifest.push({ path: rel, kind: 'deleted', before_sha256: bf.sha256, before_size: bf.size });
      }
      if (manifest.length === 0 && skipped.length === 0 && !partial) {
        await enforceCheckpointRetention(root, idx, caps);
        await writeCheckpointIndex(root, idx);
        return null;
      }
    } else if (opts.capture.filePath && opts.capture.beforeFile) {
      const bf = opts.capture.beforeFile;
      if (bf.skipped) skipped.push(bf.skipped);
      const af = await inspectSingleFile(opts.workspaceCwd, opts.capture.filePath, caps.maxFileBytes);
      if (af.skipped) {
        if (!skipped.some((s) => s.path === af.skipped!.path && s.reason === af.skipped!.reason)) skipped.push(af.skipped);
        partial = true;
      } else if (af.exists && af.buf && af.relPath) {
        const afterSha = await storeCheckpointBlob(root, af.buf, idx.blob_sizes);
        if (!bf.exists) manifest.push({ path: af.relPath, kind: 'created', after_sha256: afterSha, after_size: af.size });
        else if (bf.sha256 !== afterSha) manifest.push({ path: af.relPath, kind: 'modified', before_sha256: bf.sha256, after_sha256: afterSha, before_size: bf.size, after_size: af.size });
      } else if (bf.exists && !af.exists && bf.sha256) {
        manifest.push({ path: bf.relPath, kind: 'deleted', before_sha256: bf.sha256, before_size: bf.size });
      }
      if (manifest.length === 0 && skipped.length === 0) return null;
    } else {
      return null;
    }

    const record: WorkspaceCheckpointRecord = {
      checkpoint_id: `chk_${randomUUID().replace(/-/g, '').slice(0, 16)}`,
      session_id: opts.sessionId,
      ...(opts.ownerUserId ? { owner_user_id: opts.ownerUserId } : {}),
      ...(opts.entryId ? { entry_id: opts.entryId } : {}),
      ...(opts.turnId ? { turn_id: opts.turnId } : {}),
      source_tool: opts.capture.toolName,
      partial,
      manifest: manifest.sort((a, b) => a.path.localeCompare(b.path)),
      skipped,
      total_bytes: manifest.reduce((acc, m) => acc + (m.after_size ?? m.before_size ?? 0), 0),
      created_at: new Date(opts.now()).toISOString(),
    };
    idx.checkpoints.push(record);
    await enforceCheckpointRetention(root, idx, caps);
    await writeCheckpointIndex(root, idx);
    return record;
  });
}
