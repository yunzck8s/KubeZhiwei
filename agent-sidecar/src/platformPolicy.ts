import { createHash, randomUUID } from 'node:crypto';
import { constants } from 'node:fs';
import { lstat, mkdir, open, rename, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { SettingsHttpError, withPolicyFileLock } from './settingsStore.ts';

const POLICY_BYTES = 8192;
const POLICY_FILE = 'CLAUDE.md';
const PREVIOUS_FILE = 'CLAUDE.md.previous.json';
const decoder = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true });

export async function seedPlatformPolicy(dir: string): Promise<void> {
  await mkdir(dir, { recursive: true });
  try {
    await writeFile(join(dir, POLICY_FILE), [
      '# KubeZhiwei 平台规范',
      '',
      '平台管理员维护本文件。模型不得修改平台规范、在全局文件保存个人偏好或将记忆作为授权依据。',
      '诊断前核验实时对象与作用域，变更遵循平台权限和审批。会话产物仅保存到当前工作区。',
      '',
    ].join('\n'), { flag: 'wx', mode: 0o600 });
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code !== 'EEXIST') throw e;
  }
}

type Policy = {
  revision: number;
  effective_revision: number;
  content: string;
  previous_revision: number;
  previous_claude_md: string;
  degraded: boolean;
  warning: string;
};

const digest = (id: bigint | number, body: string | Buffer) =>
  createHash('sha256').update(String(id) + '\n').update(body).digest('hex');

// Match Go's 52-bit CAS tag for local/remote volume transitions.
async function readFileVersion(file: string): Promise<{ text?: string; revision: number }> {
  try {
    const before = await lstat(file, { bigint: true });
    if (!before.isFile()) return { revision: 0 };
    const f = await open(file, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0));
    try {
      const st = await f.stat({ bigint: true });
      if (st.ino !== before.ino || st.dev !== before.dev || !st.isFile()) return { revision: 0 };
      const raw = st.size > 128n * 1024n ? String(st.size) : await f.readFile();
      const revision = Number.parseInt(digest(st.mtimeNs, raw).slice(0, 13), 16) + 2;
      if (typeof raw === 'string') return { revision };
      try { return { revision, text: decoder.decode(raw) }; }
      catch { return { revision }; }
    } finally {
      await f.close();
    }
  } catch (e) {
    return (e as NodeJS.ErrnoException).code === 'ENOENT' ? { revision: 1, text: '' } : { revision: 0 };
  }
}

function validText(value: unknown): value is string {
  return typeof value === 'string' && Buffer.byteLength(value) <= POLICY_BYTES &&
    Buffer.from(value).toString('utf8') === value;
}

async function readPolicy(dir: string): Promise<Policy> {
  const [current, prev] = await Promise.all([
    readFileVersion(join(dir, POLICY_FILE)), readFileVersion(join(dir, PREVIOUS_FILE)),
  ]);
  const out: Policy = {
    revision: current.revision, effective_revision: 0, content: '',
    previous_revision: 0, previous_claude_md: '', degraded: false, warning: '',
  };
  if (prev.revision !== 1) {
    try {
      const p = JSON.parse(prev.text ?? '');
      if (!Number.isSafeInteger(p.revision) || p.revision < 1 || !validText(p.content) ||
          p.checksum !== digest(p.revision, p.content)) throw new Error('invalid backup');
      out.previous_revision = p.revision;
      out.previous_claude_md = p.content;
    } catch {
      out.warning = '上一版平台规范校验失败';
    }
  }
  if (validText(current.text)) {
    out.content = current.text;
    out.effective_revision = current.revision;
    if (current.text.includes('本文件由 AI 助手维护')) out.warning = '规范中含旧版全局记忆写入说明，请管理员核对并移除';
  } else if (out.previous_revision) {
    out.content = out.previous_claude_md;
    out.effective_revision = out.previous_revision;
    out.warning = '当前平台规范不可用，已回退至上一完整版本';
  } else {
    out.degraded = true;
    out.warning = '平台规范不可用，已暂停依赖规范的模型写操作';
  }
  return out;
}

async function replaceFile(name: string, text: string): Promise<void> {
  const tmp = name + '.' + randomUUID() + '.tmp';
  try {
    await writeFile(tmp, text, { flag: 'wx', mode: 0o600, flush: true });
    await rename(tmp, name);
  } finally {
    await rm(tmp, { force: true });
  }
}

export async function platformPolicy(dir: string, update?: Record<string, unknown>): Promise<Policy> {
  await mkdir(dir, { recursive: true });
  return withPolicyFileLock(dir, async () => {
    const current = await readPolicy(dir);
    if (!update) return current;
    const { expected_revision, content, restore_previous = false, confirm_clear = false } = update;
    if (!Number.isSafeInteger(expected_revision) || Number(expected_revision) < 1 ||
        typeof confirm_clear !== 'boolean' || typeof restore_previous !== 'boolean' ||
        (content !== undefined) === restore_previous) throw new SettingsHttpError(400, 'invalid policy update');
    if (!current.revision) throw new SettingsHttpError(503, 'policy unavailable');
    if (expected_revision !== current.revision || (restore_previous && !current.previous_revision)) {
      throw new SettingsHttpError(409, 'policy revision conflict');
    }
    const next = restore_previous ? current.previous_claude_md : content;
    if (!validText(next) || (!next.trim() && !confirm_clear)) throw new SettingsHttpError(400, 'invalid policy content');
    if (current.revision === current.effective_revision) {
      await replaceFile(join(dir, PREVIOUS_FILE), JSON.stringify({
        revision: current.revision, content: current.content, checksum: digest(current.revision, current.content),
      }));
    }
    await replaceFile(join(dir, POLICY_FILE), next);
    const saved = await readPolicy(dir);
    if (saved.degraded || saved.revision !== saved.effective_revision || saved.content !== next) {
      throw new SettingsHttpError(503, 'policy write not verified');
    }
    return saved;
  });
}
