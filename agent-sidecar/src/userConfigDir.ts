import { createHash } from 'node:crypto';
import { existsSync, lstatSync, readlinkSync, realpathSync } from 'node:fs';
import { copyFile, mkdir, readdir, rm, symlink } from 'node:fs/promises';
import type http from 'node:http';
import { homedir } from 'node:os';
import { join, relative, resolve, sep } from 'node:path';
export const LLM_ROUTER_MAIN_MODEL = '__kubea_main__';
export const LLM_ROUTER_SUBAGENT_MODEL = '__kubea_sub__';

/**
 * 将 user_id 规范化为无路径穿越风险的单段安全目录名。
 */
export function sanitizeUserId(userId?: string): string {
  const raw = (userId ?? '').trim();
  if (!raw) return '';
  if (/^[a-zA-Z0-9_-]+$/.test(raw) && raw !== '.' && raw !== '..') {
    return raw;
  }
  const stem = raw.replace(/[^a-zA-Z0-9_-]/g, '_').replace(/^_+|_+$/g, '') || 'user';
  const digest = createHash('sha256').update(raw, 'utf8').digest('hex').slice(0, 8);
  return `${stem.slice(0, 48)}-${digest}`;
}

async function copyDirContents(srcDir: string, dstDir: string): Promise<void> {
  await mkdir(dstDir, { recursive: true });
  for (const entry of await readdir(srcDir, { withFileTypes: true })) {
    if (entry.isSymbolicLink()) continue;
    const src = join(srcDir, entry.name);
    const dst = join(dstDir, entry.name);
    if (entry.isDirectory()) {
      await copyDirContents(src, dst);
    } else if (entry.isFile()) {
      await copyFile(src, dst);
    }
  }
}

async function linkOrSyncSharedSkills(sharedSkillsDir: string, userSkillsDir: string): Promise<void> {
  if (!existsSync(sharedSkillsDir)) return;
  const resolvedShared = resolve(sharedSkillsDir);
  let needLink = true;
  try {
    const lst = lstatSync(userSkillsDir);
    if (lst.isSymbolicLink()) {
      const target = resolve(readlinkSync(userSkillsDir));
      if (target === resolvedShared) {
        needLink = false;
      } else {
        await rm(userSkillsDir, { recursive: true, force: true });
      }
    } else if (lst.isDirectory()) {
      await copyDirContents(resolvedShared, userSkillsDir);
      return;
    } else {
      await rm(userSkillsDir, { force: true });
    }
  } catch {
    // userSkillsDir 不存在
  }
  if (!needLink) return;
  try {
    await symlink(resolvedShared, userSkillsDir, process.platform === 'win32' ? 'junction' : 'dir');
  } catch {
    await copyDirContents(resolvedShared, userSkillsDir);
  }
}

/**
 * 从请求查询参数 `?user_id=...` 或 `X-Kubea-User-Id` 请求头提取可选用户 ID。
 */
export function extractRequestUserId(req: http.IncomingMessage, url: URL): string | undefined {
  const fromQuery = url.searchParams.get('user_id')?.trim();
  if (fromQuery) return fromQuery;
  const rawHeader = req.headers['x-kubea-user-id'];
  const fromHeader = (Array.isArray(rawHeader) ? rawHeader[0] : rawHeader)?.trim();
  return fromHeader || undefined;
}

/**
 * 只读解析按 user_id 隔离的 CLAUDE_CONFIG_DIR（<base>/users/<safeUserID>）；
 * userId 为空时回退根 baseClaudeConfigDir。不创建目录。
 */
export function resolveUserClaudeConfigDir(baseClaudeConfigDir: string, userId?: string): string {
  const base = resolve(baseClaudeConfigDir);
  const safeId = sanitizeUserId(userId);
  if (!safeId) return base;
  return join(base, 'users', safeId);
}

/**
 * 按 user_id 准备隔离的 CLAUDE_CONFIG_DIR（<base>/users/<safeUserID>），
 * 并将全局共享 skills/ 以只读方式挂载/同步到用户目录下。
 */
export async function ensureUserClaudeConfigDir(baseClaudeConfigDir: string, userId?: string): Promise<string> {
  const base = resolve(baseClaudeConfigDir);
  const userDir = resolveUserClaudeConfigDir(base, userId);
  if (userDir === base) return base;
  await mkdir(userDir, { recursive: true });
  await linkOrSyncSharedSkills(join(base, 'skills'), join(userDir, 'skills'));
  return userDir;
}

export function getBaseClaudeConfigDir(): string {
  return resolve(process.env.CLAUDE_CONFIG_DIR?.trim() || join(homedir(), '.claude'));
}

const SAFE_WORKSPACE_ID_RE = /^[a-zA-Z0-9-]{1,128}$/;
const MAX_PROJECT_SLUG_LEN = 200;

/**
 * Check whether workspaceId is a single safe identifier segment without traversal or separators.
 */
export function isSafeLegacyWorkspaceId(workspaceId?: string): boolean {
  return typeof workspaceId === 'string' && SAFE_WORKSPACE_ID_RE.test(workspaceId);
}

function hashProjectSlug(str: string): string {
  let h = 0;
  for (let i = 0; i < str.length; i++) {
    h = ((h << 5) - h + str.charCodeAt(i)) | 0;
  }
  return Math.abs(h).toString(36);
}

/**
 * Compute the exact Claude Agent SDK project directory slug for a workspace path
 * (legacy format 0.3.234, including 200-character hash truncation).
 */
export function escapeProjectDirSlug(projectPath: string): string {
  const escaped = projectPath.replace(/[^a-zA-Z0-9]/g, '-');
  if (escaped.length <= MAX_PROJECT_SLUG_LEN) return escaped;
  return `${escaped.slice(0, MAX_PROJECT_SLUG_LEN)}-${hashProjectSlug(projectPath)}`;
}

/**
 * Strict boundary-safe containment check (candidate === root or inside root/).
 */
export function isInsideDir(root: string, candidate: string): boolean {
  const normRoot = resolve(root);
  const normCandidate = resolve(candidate);
  if (normCandidate === normRoot) return true;
  const prefix = normRoot.endsWith(sep) ? normRoot : normRoot + sep;
  return normCandidate.startsWith(prefix);
}

/**
 * Walk every existing path segment strictly below baseDir through targetPath and reject any symlink.
 * Caller-supplied baseDir itself may live under an OS symlinked temp dir (e.g. /var/folders).
 */
export function verifyNoSymlinkSegments(
  baseDir: string,
  targetPath: string,
): { ok: true } | { ok: false; error: string } {
  const resolvedBase = resolve(baseDir);
  const resolvedTarget = resolve(targetPath);
  if (!isInsideDir(resolvedBase, resolvedTarget)) {
    return { ok: false, error: 'Path escapes confined base directory' };
  }
  const rel = relative(resolvedBase, resolvedTarget);
  if (!rel) return { ok: true };
  if (rel.startsWith('..')) {
    return { ok: false, error: 'Path traversal outside confined base directory' };
  }
  let cur = resolvedBase;
  for (const part of rel.split(sep)) {
    if (!part || part === '.') continue;
    cur = join(cur, part);
    let lst;
    try {
      lst = lstatSync(cur);
    } catch {
      // Segment does not exist yet
      break;
    }
    if (lst.isSymbolicLink()) {
      return { ok: false, error: `Symlink segment rejected: ${part}` };
    }
  }
  return { ok: true };
}

/**
 * Verify filePath exists as a non-symlink regular file with no symlink ancestors below rootDir,
 * and whose realpath is strictly inside realpath(rootDir).
 */
export function verifyConfinedRegularFile(
  rootDir: string,
  filePath: string,
): { ok: true; realPath: string } | { ok: false; reason: 'not_found' | 'forbidden'; error?: string } {
  const segCheck = verifyNoSymlinkSegments(rootDir, filePath);
  if (!segCheck.ok) {
    return { ok: false, reason: 'forbidden', error: segCheck.error };
  }
  let lst;
  try {
    lst = lstatSync(filePath);
  } catch (err) {
    const code = (err as NodeJS.ErrnoException)?.code;
    if (code === 'ENOENT' || code === 'ENOTDIR') {
      return { ok: false, reason: 'not_found' };
    }
    return { ok: false, reason: 'forbidden', error: err instanceof Error ? err.message : String(err) };
  }
  if (lst.isSymbolicLink() || !lst.isFile()) {
    return { ok: false, reason: 'forbidden', error: 'Target must be a regular non-symlink file' };
  }
  try {
    const realRoot = realpathSync(rootDir);
    const realFile = realpathSync(filePath);
    if (!isInsideDir(realRoot, realFile) || realFile === realRoot) {
      return { ok: false, reason: 'forbidden', error: 'Resolved file path escapes confined root' };
    }
    return { ok: true, realPath: realFile };
  } catch (err) {
    return { ok: false, reason: 'forbidden', error: err instanceof Error ? err.message : String(err) };
  }
}

/**
 * Verify dirPath exists as a non-symlink directory with no symlink ancestors below rootDir,
 * and whose realpath is inside realpath(rootDir).
 */
export function verifyConfinedDir(
  rootDir: string,
  dirPath: string,
): { ok: true; realPath: string } | { ok: false; reason: 'not_found' | 'forbidden'; error?: string } {
  const segCheck = verifyNoSymlinkSegments(rootDir, dirPath);
  if (!segCheck.ok) {
    return { ok: false, reason: 'forbidden', error: segCheck.error };
  }
  let lst;
  try {
    lst = lstatSync(dirPath);
  } catch (err) {
    const code = (err as NodeJS.ErrnoException)?.code;
    if (code === 'ENOENT' || code === 'ENOTDIR') {
      return { ok: false, reason: 'not_found' };
    }
    return { ok: false, reason: 'forbidden', error: err instanceof Error ? err.message : String(err) };
  }
  if (lst.isSymbolicLink() || !lst.isDirectory()) {
    return { ok: false, reason: 'forbidden', error: 'Target must be a non-symlink directory' };
  }
  try {
    const realRoot = realpathSync(rootDir);
    const realDir = realpathSync(dirPath);
    if (!isInsideDir(realRoot, realDir)) {
      return { ok: false, reason: 'forbidden', error: 'Resolved directory escapes confined root' };
    }
    return { ok: true, realPath: realDir };
  } catch (err) {
    return { ok: false, reason: 'forbidden', error: err instanceof Error ? err.message : String(err) };
  }
}

/**
 * 计算按用户隔离的工作区路径 <workspaceBase>/users/<safeUserID>/<workspaceId>；
 * userId 为空时仅在显式开启旧布局（allowLegacyRoot === true）且通过非软链禁闭校验时返回
 * <workspaceBase>/<workspaceId>，否则 fail-closed 抛出错误。
 */
export function resolveUserWorkspacePath(
  workspaceBase: string,
  workspaceId: string,
  userId?: string,
  opts?: { allowLegacyRoot?: boolean },
): string {
  if (!isSafeLegacyWorkspaceId(workspaceId)) {
    throw new Error(`Invalid workspaceId: ${workspaceId}`);
  }
  const base = resolve(workspaceBase);
  const safeId = sanitizeUserId(userId);
  const legacyPath = join(base, workspaceId);
  if (!safeId) {
    if (opts?.allowLegacyRoot !== true) {
      throw new Error('Missing userId and allowLegacyRoot is not enabled');
    }
    if (lstatSafeExists(legacyPath)) {
      const check = verifyConfinedDir(base, legacyPath);
      if (!check.ok && check.reason === 'forbidden') {
        throw new Error(check.error ?? 'Legacy workspace path failed confinement check');
      }
    }
    return legacyPath;
  }
  const userPath = join(base, 'users', safeId, workspaceId);
  if (lstatSafeExists(userPath)) {
    const check = verifyConfinedDir(base, userPath);
    if (!check.ok && check.reason === 'forbidden') {
      throw new Error(check.error ?? 'User workspace path failed confinement check');
    }
    return userPath;
  }
  const allowLegacy = opts?.allowLegacyRoot === true;
  if (allowLegacy && lstatSafeExists(legacyPath)) {
    const check = verifyConfinedDir(base, legacyPath);
    if (check.ok) return legacyPath;
    if (check.reason === 'forbidden') {
      throw new Error(check.error ?? 'Legacy workspace path failed confinement check');
    }
  }
  return userPath;
}

function lstatSafeExists(p: string): boolean {
  try {
    lstatSync(p);
    return true;
  } catch {
    return false;
  }
}
