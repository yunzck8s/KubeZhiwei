import { randomBytes } from 'node:crypto';
import { constants, realpathSync } from 'node:fs';
import { lstat, mkdir, open, rename, rm, stat, writeFile } from 'node:fs/promises';
import { dirname, join, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { isInsideDir } from './userConfigDir.ts';

export class SettingsHttpError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

export interface SettingsTogglesResult {
  exists: boolean;
  auto_memory_enabled: boolean;
  auto_dream_enabled: boolean;
  raw_json?: string;
  settings_version?: number;
}

const settingsVersionWatermarks = new Map<string, number>();
const settingsMutexes = new Map<string, Promise<void>>();

const SETTINGS_LOCK_NAME = '.settings.json.guard';
const SETTINGS_LOCK_STALE_MS = 10_000;
const SETTINGS_LOCK_TIMEOUT_MS = 15_000;
const SETTINGS_LOCK_INITIAL_BACKOFF_MS = 10;
const SETTINGS_LOCK_MAX_BACKOFF_MS = 100;

function getErrnoCode(err: unknown): string | undefined {
  return (err as NodeJS.ErrnoException | undefined)?.code;
}

function canonicalizePathForLock(targetPath: string): string {
  // Serialize the directory entry replaced by rename, even for a ConfigMap symlink.
  return join(realpathSync(dirname(resolve(targetPath))), 'settings.json');
}

async function readSettingsFile(file: string): Promise<string> {
  const handle = await open(file, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0));
  try {
    if (!(await handle.stat()).isFile()) throw new SettingsHttpError(500, 'invalid settings.json type');
    return await handle.readFile('utf8');
  } finally {
    await handle.close();
  }
}

async function withSettingsMutex<T>(canonicalKey: string, fn: () => Promise<T>): Promise<T> {
  const prev = settingsMutexes.get(canonicalKey) ?? Promise.resolve();
  let release!: () => void;
  const next = new Promise<void>((res) => {
    release = res;
  });
  const tail = prev.then(() => next, () => next);
  settingsMutexes.set(canonicalKey, tail);
  await prev;
  try {
    return await fn();
  } finally {
    release();
    if (settingsMutexes.get(canonicalKey) === tail) {
      settingsMutexes.delete(canonicalKey);
    }
  }
}

// Node >=22.19 ships SQLite. BEGIN EXCLUSIVE holds a process-scoped OS file
// lock on a stable, empty guard file. Never replace/unlink this file. The OS
// releases it on process death, not when the owner is merely slow or paused.
// No settings or application data are written into the guard file.
async function withSettingsFileLock<T>(lockPath: string, fn: () => Promise<T>, checkLegacy = true): Promise<T> {
  const { DatabaseSync } = await import('node:sqlite');
  const handle = await open(lockPath, constants.O_CREAT | constants.O_RDWR | (constants.O_NOFOLLOW ?? 0), 0o600);
  try {
    const st = await handle.stat();
    if (!st.isFile() || st.nlink !== 1 || (await lstat(lockPath)).isSymbolicLink()) {
      throw new SettingsHttpError(500, 'invalid settings guard');
    }
  } finally {
    await handle.close();
  }
  const guard = new DatabaseSync(lockPath);
  try {
    const deadline = Date.now() + SETTINGS_LOCK_TIMEOUT_MS;
    let backoffMs = SETTINGS_LOCK_INITIAL_BACKOFF_MS;
    for (;;) {
      try {
        guard.exec('BEGIN EXCLUSIVE');
        break;
      } catch (err) {
        if ((err as { errcode?: number }).errcode !== 5) throw err; // SQLITE_BUSY
        if (Date.now() >= deadline) throw new SettingsHttpError(500, 'timed out acquiring settings.json lock');
        await delay(backoffMs);
        backoffMs = Math.min(backoffMs * 2, SETTINGS_LOCK_MAX_BACKOFF_MS);
      }
    }
    if (!checkLegacy) return await fn();
    // Legacy writers must be drained before rollout. A well-formed owner
    // token cannot be declared dead by its timestamp alone.
    const legacy = join(dirname(lockPath), '.settings.json.lock');
    try {
      const st = await lstat(legacy);
      if (!st.isFile() || Date.now() - st.mtimeMs <= SETTINGS_LOCK_STALE_MS ||
          /^\d+:\d+:[a-f0-9]+$/.test(await readSettingsFile(legacy))) {
        throw new SettingsHttpError(409, 'legacy settings writer has not drained');
      }
      await rm(legacy);
    } catch (err) {
      if (getErrnoCode(err) !== 'ENOENT') throw err;
    }
    return await fn();
  } finally {
    guard.close();
  }
}

export async function withPolicyFileLock<T>(dir: string, fn: () => Promise<T>): Promise<T> {
  const guard = join(realpathSync(dir), '.platform-policy.guard');
  return withSettingsMutex(guard, () => withSettingsFileLock(guard, fn, false));
}

async function withSettingsLocks<T>(realTargetPath: string, fn: () => Promise<T>): Promise<T> {
  const canonicalKey = canonicalizePathForLock(realTargetPath);
  const lockPath = join(dirname(canonicalKey), SETTINGS_LOCK_NAME);
  return withSettingsMutex(canonicalKey, () =>
    withSettingsFileLock(lockPath, () => fn()),
  );
}

/**
 * Seed default auto-memory keys into `<dir>/settings.json` on startup without overwriting
 * existing user keys or clobbering corrupt/symlinked files.
 */
export async function seedSettingsFile(dir: string): Promise<void> {
  const file = join(dir, 'settings.json');
  try {
    const lst = await lstat(file);
    if (lst.isSymbolicLink() || !lst.isFile()) {
      console.warn(`[memory] ${file} 为符号链接或非常规文件，跳过启动种子写入（保留原文件）`);
      return;
    }
  } catch (err) {
    if (getErrnoCode(err) !== 'ENOENT') {
      console.warn(`[memory] ${file} 无法读取，跳过启动种子写入:`, err);
      return;
    }
  }
  await mkdir(dir, { recursive: true });
  const lockTarget = canonicalizePathForLock(file);
  await withSettingsLocks(lockTarget, async () => {
    let current: Record<string, unknown> = {};
    try {
      const lst = await lstat(file);
      if (lst.isSymbolicLink() || !lst.isFile()) {
        console.warn(`[memory] ${file} 为符号链接或非常规文件，跳过启动种子写入（保留原文件）`);
        return;
      }
      const raw = await readSettingsFile(file);
      let parsed: unknown;
      try {
        parsed = JSON.parse(raw);
      } catch {
        console.warn(`[memory] ${file} 解析失败，保持原文件不变（不覆盖为 {}）`);
        return;
      }
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
        console.warn(`[memory] ${file} 不是有效 JSON 对象，保持原文件不变（不覆盖为 {}）`);
        return;
      }
      current = parsed as Record<string, unknown>;
    } catch (err) {
      if (getErrnoCode(err) !== 'ENOENT') {
        console.warn(`[memory] ${file} 无法读取，跳过启动种子写入:`, err);
        return;
      }
    }
    const defaults: Record<string, unknown> = {
      autoMemoryEnabled: false,
      autoMemoryDirectory: join(dir, 'memory'),
      // 后台记忆固化会额外发起模型调用，按量计费下先关；需要时在界面打开
      autoDreamEnabled: false,
    };
    let changed = false;
    for (const [k, v] of Object.entries(defaults)) {
      if (!(k in current)) {
        current[k] = v;
        changed = true;
      }
    }
    if (!changed) return;
    const tmp = `${file}.tmp.${process.pid}.${randomBytes(6).toString('hex')}`;
    try {
      await writeFile(tmp, JSON.stringify(current, null, 2), 'utf8');
      await rename(tmp, file);
    } catch (err) {
      await rm(tmp, { force: true }).catch(() => {});
      throw err;
    }
    console.log(`[memory] 已补全 auto-memory 设置 ${file}（记忆目录 ${String(current.autoMemoryDirectory)}）`);
  });
}

async function inspectSettingsTarget(settingsPath: string): Promise<
  { exists: false } | { exists: true; realPath: string }
> {
  let lst;
  try {
    lst = await lstat(settingsPath);
  } catch (err) {
    const code = getErrnoCode(err);
    if (code === 'ENOENT') return { exists: false };
    throw new SettingsHttpError(
      500,
      `failed to inspect settings.json: ${err instanceof Error ? err.message : String(err)}`,
    );
  }
  if (lst.isSymbolicLink()) {
    let realTarget: string;
    try {
      realTarget = realpathSync(settingsPath);
    } catch (err) {
      throw new SettingsHttpError(
        500,
        `settings.json is a dangling symlink: ${err instanceof Error ? err.message : String(err)}`,
      );
    }
    const parentDir = dirname(settingsPath);
    let realParent: string;
    try {
      realParent = realpathSync(parentDir);
    } catch (err) {
      throw new SettingsHttpError(
        500,
        `failed to resolve settings.json directory: ${err instanceof Error ? err.message : String(err)}`,
      );
    }
    if (!isInsideDir(realParent, realTarget)) {
      throw new SettingsHttpError(500, 'settings.json symlink target escapes config directory');
    }
    let realStat;
    try {
      realStat = await stat(realTarget);
    } catch (err) {
      throw new SettingsHttpError(
        500,
        `failed to stat settings.json target: ${err instanceof Error ? err.message : String(err)}`,
      );
    }
    if (!realStat.isFile()) {
      throw new SettingsHttpError(500, 'settings.json symlink target is not a regular file');
    }
    return { exists: true, realPath: realTarget };
  }
  if (!lst.isFile()) {
    throw new SettingsHttpError(500, 'settings.json is not a regular file');
  }
  return { exists: true, realPath: settingsPath };
}

export async function readSettingsToggles(settingsPath: string): Promise<SettingsTogglesResult> {
  const inspected = await inspectSettingsTarget(settingsPath);
  if (!inspected.exists) {
    return { exists: false, auto_memory_enabled: true, auto_dream_enabled: false };
  }
  let raw: string;
  try {
    raw = await readSettingsFile(inspected.realPath);
  } catch (err) {
    throw new SettingsHttpError(
      500,
      `failed to read settings.json: ${err instanceof Error ? err.message : String(err)}`,
    );
  }
  if (!raw.trim()) {
    throw new SettingsHttpError(422, 'settings.json is empty or malformed');
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    throw new SettingsHttpError(422, 'settings.json is malformed JSON');
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new SettingsHttpError(422, 'settings.json must be a JSON object');
  }
  const p = parsed as Record<string, unknown>;
  const ver =
    typeof p._kubea_settings_version === 'number' &&
    Number.isFinite(p._kubea_settings_version) &&
    p._kubea_settings_version >= 0
      ? p._kubea_settings_version
      : undefined;
  return {
    exists: true,
    auto_memory_enabled: typeof p.autoMemoryEnabled === 'boolean' ? p.autoMemoryEnabled : true,
    auto_dream_enabled: typeof p.autoDreamEnabled === 'boolean' ? p.autoDreamEnabled : false,
    raw_json: raw,
    ...(ver !== undefined ? { settings_version: ver } : {}),
  };
}

export async function writeSettingsToggles(
  claudeDir: string,
  autoMemory?: boolean,
  autoDream?: boolean,
  settingsVersion?: number,
): Promise<SettingsTogglesResult> {
  if (settingsVersion !== undefined && (!Number.isFinite(settingsVersion) || settingsVersion < 0)) {
    throw new SettingsHttpError(400, 'settings_version must be a non-negative finite number');
  }
  const settingsPath = join(claudeDir, 'settings.json');
  if (autoMemory === undefined && autoDream === undefined) return readSettingsToggles(settingsPath);

  // Pre-inspect for dangling/escaping symlinks before creating directory or acquiring lockfile.
  const preInspect = await inspectSettingsTarget(settingsPath);
  if (!preInspect.exists) {
    await mkdir(claudeDir, { recursive: true });
  }
  const lockTarget = canonicalizePathForLock(settingsPath);

  return withSettingsLocks(lockTarget, async () => {
    const inspected = await inspectSettingsTarget(settingsPath);
    const watermarkKey = lockTarget;
    let cur: Record<string, unknown> = {};
    if (inspected.exists) {
      let raw: string;
      try {
        raw = await readSettingsFile(inspected.realPath);
      } catch (err) {
        throw new SettingsHttpError(
          500,
          `failed to read settings.json: ${err instanceof Error ? err.message : String(err)}`,
        );
      }
      if (!raw.trim()) {
        throw new SettingsHttpError(422, 'settings.json is empty or malformed; aborting update');
      }
      let parsed: unknown;
      try {
        parsed = JSON.parse(raw);
      } catch {
        throw new SettingsHttpError(422, 'settings.json is malformed; aborting update');
      }
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
        throw new SettingsHttpError(422, 'settings.json is not an object');
      }
      cur = parsed as Record<string, unknown>;
    }
    const fileVersion =
      typeof cur._kubea_settings_version === 'number' &&
      Number.isFinite(cur._kubea_settings_version) &&
      cur._kubea_settings_version >= 0
        ? cur._kubea_settings_version
        : -1;
    // Always read live watermark INSIDE both locks (never a pre-await snapshot).
    const memVersion = settingsVersionWatermarks.get(watermarkKey) ?? -1;
    if (memVersion >= 0 && fileVersion < memVersion) {
      throw new SettingsHttpError(
        409,
        `settings.json version regressed on disk (${fileVersion} < watermark ${memVersion})`,
      );
    }
    const highWater = Math.max(fileVersion, memVersion);
    const currentAutoMemory = typeof cur.autoMemoryEnabled === 'boolean' ? cur.autoMemoryEnabled : true;
    const currentAutoDream = typeof cur.autoDreamEnabled === 'boolean' ? cur.autoDreamEnabled : false;
    if (settingsVersion !== undefined) {
      if (highWater >= 0 && settingsVersion < highWater) {
        throw new SettingsHttpError(409, `stale settings_version (${settingsVersion} < ${highWater})`);
      }
      if (highWater >= 0 && settingsVersion === highWater) {
        const nextAutoMemory = autoMemory !== undefined ? autoMemory : currentAutoMemory;
        const nextAutoDream = autoDream !== undefined ? autoDream : currentAutoDream;
        const matches =
          inspected.exists &&
          fileVersion === settingsVersion &&
          nextAutoMemory === currentAutoMemory &&
          nextAutoDream === currentAutoDream;
        if (!matches) {
          throw new SettingsHttpError(
            409,
            `settings_version conflict (${settingsVersion} already applied with different toggles)`,
          );
        }
        settingsVersionWatermarks.set(watermarkKey, Math.max(memVersion, settingsVersion));
        return {
          exists: true,
          auto_memory_enabled: currentAutoMemory,
          auto_dream_enabled: currentAutoDream,
          settings_version: fileVersion,
        };
      }
      cur._kubea_settings_version = settingsVersion;
    } else if (highWater >= 0) {
      throw new SettingsHttpError(409, `missing settings_version for versioned settings (>= ${highWater})`);
    }
    if (autoMemory !== undefined) cur.autoMemoryEnabled = autoMemory;
    if (autoDream !== undefined) cur.autoDreamEnabled = autoDream;
    await mkdir(claudeDir, { recursive: true });
    const tmp = `${settingsPath}.tmp.${process.pid}.${randomBytes(6).toString('hex')}`;
    try {
      await writeFile(tmp, JSON.stringify(cur, null, 2), 'utf8');
      await rename(tmp, settingsPath);
    } catch (err) {
      await rm(tmp, { force: true }).catch(() => {});
      throw err;
    }
    if (settingsVersion !== undefined) {
      settingsVersionWatermarks.set(watermarkKey, Math.max(memVersion, settingsVersion));
    }
    const effectiveVersion =
      typeof cur._kubea_settings_version === 'number' &&
      Number.isFinite(cur._kubea_settings_version) &&
      cur._kubea_settings_version >= 0
        ? cur._kubea_settings_version
        : undefined;
    return {
      exists: true,
      auto_memory_enabled: typeof cur.autoMemoryEnabled === 'boolean' ? cur.autoMemoryEnabled : true,
      auto_dream_enabled: typeof cur.autoDreamEnabled === 'boolean' ? cur.autoDreamEnabled : false,
      ...(effectiveVersion !== undefined ? { settings_version: effectiveVersion } : {}),
    };
  });
}
