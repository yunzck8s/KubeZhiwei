import type { AgentTool, AgentToolResult } from '@earendil-works/pi-agent-core';
import { unsafe } from '@earendil-works/pi-schema';
import { spawn, type ChildProcess } from 'node:child_process';
import { StringDecoder } from 'node:string_decoder';
import { existsSync } from 'node:fs';
import { mkdir, open, readdir, readFile, rename, writeFile } from 'node:fs/promises';
import { basename, dirname, join, relative, resolve, sep } from 'node:path';
import { isDestructiveOrMutatingBash } from '../../bashGuard.ts';
import { checkBashCommand } from '../../chatScope.ts';
import { buildSafeBashEnv, killProcessGroup, resolveBashSpawnSpec } from '../../directShell.ts';
import { resolveConfined } from '../../filesApi.ts';
import { isAllowedScopedWritePath, isAllowedWritePath } from '../../interactiveTools.ts';
import {
  MAX_IMAGE_DISK_BYTES,
  MEDIA_PEEK_BYTES,
  readFilePrefix,
  detectBinaryFile,
  detectImageMimeFromMagic,
  formatBinaryInterceptMessage,
  formatOversizedImageInterceptMessage,
  formatVisionInterceptMessage,
  parseImageDimensions,
  prepareImageBufferForVision,
  type ImageCompressorFn,
} from './readFileMedia.ts';

const MAX_READ_BYTES = 256 * 1024;
const MAX_TEXT_SCAN_BYTES = 20 * 1024 * 1024;
const MAX_LARGE_TEXT_READ_BYTES = 512 * 1024;
const MAX_BASH_OUTPUT = 256 * 1024;
const DEFAULT_BASH_TIMEOUT_MS = 120_000;
const MAX_GLOB_RESULTS = 500;
const MAX_GREP_RESULTS = 200;

export interface BuiltinToolsOptions {
  workspaceCwd: string;
  claudeConfigDir: string;
  allowPlatformShell: boolean;
  allowMemoryWrite: boolean;
  restricted: boolean;
  builtinToolsAccess: 'full' | 'off';
  isVisionAvailable?: () => boolean;
  compressImageFn?: ImageCompressorFn;
}

function textResult(text: string, isError = false): AgentToolResult<undefined> {
  return {
    content: [{ type: 'text', text }],
    details: undefined,
    ...(isError ? { isError: true } : {}),
  };
}

function resolveWriteTarget(
  rawPath: string,
  opts: BuiltinToolsOptions,
): { abs: string } | { error: string } {
  const cwd = opts.workspaceCwd?.trim() ?? '';
  if (!cwd) {
    return { error: 'ERROR: 缺少会话工作区目录（workspaceCwd），已按 fail-closed 策略拒绝写入' };
  }
  const allowed = opts.restricted
    ? isAllowedScopedWritePath(rawPath, cwd, opts.claudeConfigDir, opts.allowMemoryWrite)
    : isAllowedWritePath(rawPath, cwd, opts.claudeConfigDir, opts.allowMemoryWrite);
  if (!allowed) {
    return { error: `ERROR: 禁止写入工作区以外的路径 ${rawPath}` };
  }
  const abs = resolve(cwd, rawPath);
  // If target is inside workspaceCwd, double-check via shared resolveConfined() guard.
  const cwdPrefix = resolve(cwd).endsWith(sep) ? resolve(cwd) : resolve(cwd) + sep;
  if (abs === resolve(cwd) || abs.startsWith(cwdPrefix)) {
    const rel = relative(resolve(cwd), abs);
    try {
      const loc = resolveConfined(cwd, rel);
      return { abs: loc.realAbs };
    } catch (err) {
      return { error: `ERROR: ${err instanceof Error ? err.message : String(err)}` };
    }
  }
  // Memory dir target (CLAUDE.md / memory/ / plans/) verified by isAllowedWritePath above
  return { abs };
}

function resolveReadTarget(
  rawPath: string,
  opts: BuiltinToolsOptions,
): { abs: string } | { error: string } {
  const cwd = opts.workspaceCwd?.trim() ?? '';
  if (!cwd) {
    return { error: 'ERROR: 缺少会话工作区目录（workspaceCwd），已按 fail-closed 策略拒绝读取' };
  }
  if (!rawPath.trim()) {
    return { error: 'ERROR: file_path is required' };
  }
  if (!opts.restricted) {
    return { abs: resolve(cwd, rawPath) };
  }
  try {
    const rel = rawPath.startsWith(cwd) ? relative(resolve(cwd), resolve(rawPath)) : rawPath;
    const loc = resolveConfined(cwd, rel);
    return { abs: loc.realAbs };
  } catch (err) {
    return { error: `ERROR: ${err instanceof Error ? err.message : String(err)}` };
  }
}

async function atomicWriteFile(absPath: string, content: string): Promise<void> {
  await mkdir(dirname(absPath), { recursive: true });
  const tmp = `${absPath}.pi-tmp-${process.pid}-${Date.now()}`;
  await writeFile(tmp, content, 'utf8');
  await rename(tmp, absPath);
}

function globToRegex(pattern: string): RegExp {
  const norm = pattern.replace(/\\/g, '/').replace(/^\.\//, '');
  let out = '^';
  for (let i = 0; i < norm.length; i++) {
    const ch = norm[i];
    if (ch === '*') {
      if (norm[i + 1] === '*') {
        if (norm[i + 2] === '/') {
          out += '(?:.*/)?';
          i += 2;
        } else {
          out += '.*';
          i += 1;
        }
      } else {
        out += '[^/]*';
      }
    } else if (ch === '?') {
      out += '[^/]';
    } else if ('.+^${}()|[]\\'.includes(ch)) {
      out += '\\' + ch;
    } else {
      out += ch;
    }
  }
  return new RegExp(out + '$');
}

async function walkFiles(root: string, limit: number): Promise<string[]> {
  const results: string[] = [];
  const visit = async (dir: string) => {
    if (results.length >= limit) return;
    let entries;
    try {
      entries = await readdir(dir, { withFileTypes: true });
    } catch {
      return;
    }
    for (const entry of entries) {
      if (results.length >= limit) break;
      if (entry.isSymbolicLink()) continue;
      if (entry.name === 'node_modules' || entry.name === '.git') continue;
      const full = join(dir, entry.name);
      if (entry.isDirectory()) await visit(full);
      else if (entry.isFile()) results.push(full);
    }
  };
  await visit(root);
  return results;
}

export function createReadTool(opts: BuiltinToolsOptions): AgentTool<any> {
  return {
    name: 'Read',
    label: 'Read',
    description:
      'Read a text file with line numbers (supports optional 1-based offset and limit) or inspect an image file (PNG/JPEG/GIF/WebP). Binary non-image files are intercepted safely.',
    parameters: unsafe({
      type: 'object',
      properties: {
        file_path: { type: 'string', description: 'Path to the file to read' },
        offset: { type: 'number', description: '1-based start line' },
        limit: { type: 'number', description: 'Maximum number of lines to read' },
      },
      required: ['file_path'],
    }),
    execute: async (_id, params: { file_path: string; offset?: number; limit?: number }) => {
      const target = resolveReadTarget(params.file_path, opts);
      if ('error' in target) return textResult(target.error, true);
      if (!existsSync(target.abs)) return textResult(`ERROR: file not found: ${params.file_path}`, true);
      try {
        const handle = await open(target.abs, 'r');
        try {
          const st = await handle.stat();
          if (!st.isFile()) return textResult(`ERROR: not a regular file: ${params.file_path}`, true);

          const headBuf = await readFilePrefix(handle, Math.min(st.size, MEDIA_PEEK_BYTES));
          const imageMime = detectImageMimeFromMagic(headBuf);
          if (imageMime) {
            const visionAvailable = opts.isVisionAvailable ? opts.isVisionAvailable() : true;
            if (!visionAvailable) {
              const dims = parseImageDimensions(headBuf, imageMime);
              return textResult(formatVisionInterceptMessage(params.file_path, imageMime, st.size, dims));
            }
            if (st.size > MAX_IMAGE_DISK_BYTES) {
              return textResult(formatOversizedImageInterceptMessage(params.file_path, st.size));
            }
            const fullBuf = await readFilePrefix(handle, st.size, headBuf);
            const prepared = await prepareImageBufferForVision(fullBuf, imageMime, params.file_path, {
              visionAvailable: true,
              compressImageFn: opts.compressImageFn,
            });
            if (prepared.kind === 'image') {
              return {
                content: [
                  { type: 'text', text: prepared.caption },
                  { type: 'image', data: prepared.data, mimeType: prepared.mimeType },
                ],
                details: undefined,
              };
            }
            return textResult(prepared.text);
          }

          const binCheck = detectBinaryFile(headBuf, params.file_path);
          if (binCheck.isBinary) {
            return textResult(formatBinaryInterceptMessage(params.file_path, binCheck.detectedType, st.size));
          }

          const headCapped = st.size > MAX_TEXT_SCAN_BYTES;
          const buf = await readFilePrefix(handle, headCapped ? MAX_LARGE_TEXT_READ_BYTES : st.size, headBuf);
          if (buf.includes(0)) {
            return textResult(formatBinaryInterceptMessage(params.file_path, '二进制数据（含 NUL 字节）', st.size));
          }
          // A capped prefix may end partway through a UTF-8 character.
          const raw = headCapped ? new StringDecoder('utf8').write(buf) : buf.toString('utf8');
          const lines = raw.split(/\r?\n/);
          const startIdx = params.offset && params.offset > 0 ? Math.floor(params.offset) - 1 : 0;
          const count = params.limit && params.limit > 0 ? Math.floor(params.limit) : lines.length;
          const slice = lines.slice(startIdx, startIdx + count);
          let out = slice.map((line, i) => `${startIdx + i + 1}\t${line}`).join('\n');
          if (Buffer.byteLength(out) > MAX_READ_BYTES) {
            // Buffer.write only writes complete UTF-8 characters.
            const prefix = Buffer.alloc(MAX_READ_BYTES);
            const written = prefix.write(out);
            out = prefix.toString('utf8', 0, written) + '\n... (truncated at 256 KiB)';
          } else if (headCapped) {
            out += '\n... (file exceeds 20 MiB; read capped at first 512 KiB)';
          }
          return textResult(out);
        } finally {
          await handle.close();
        }
      } catch (err) {
        return textResult(`ERROR: ${err instanceof Error ? err.message : String(err)}`, true);
      }
    },
  };
}

export function createBuiltinTools(opts: BuiltinToolsOptions): AgentTool<any>[] {
  if (opts.builtinToolsAccess === 'off') return [];
  const cwd = opts.workspaceCwd?.trim() ?? '';
  const tools: AgentTool<any>[] = [createReadTool(opts)];

  tools.push({
    name: 'Write',
    label: 'Write',
    description: 'Write content to a file inside the session workspace (atomic write).',
    parameters: unsafe({
      type: 'object',
      properties: {
        file_path: { type: 'string', description: 'Relative path inside workspace' },
        content: { type: 'string', description: 'Full file content' },
      },
      required: ['file_path', 'content'],
    }),
    execute: async (_id, params: { file_path: string; content: string }) => {
      const target = resolveWriteTarget(params.file_path, opts);
      if ('error' in target) return textResult(target.error, true);
      try {
        await atomicWriteFile(target.abs, params.content);
        return textResult(`File written: ${params.file_path} (${Buffer.byteLength(params.content, 'utf8')} bytes)`);
      } catch (err) {
        return textResult(`ERROR: ${err instanceof Error ? err.message : String(err)}`, true);
      }
    },
  });

  tools.push({
    name: 'Edit',
    label: 'Edit',
    description: 'Replace old_string with new_string in an existing file.',
    parameters: unsafe({
      type: 'object',
      properties: {
        file_path: { type: 'string' },
        old_string: { type: 'string' },
        new_string: { type: 'string' },
        replace_all: { type: 'boolean' },
      },
      required: ['file_path', 'old_string', 'new_string'],
    }),
    execute: async (_id, params: { file_path: string; old_string: string; new_string: string; replace_all?: boolean }) => {
      const target = resolveWriteTarget(params.file_path, opts);
      if ('error' in target) return textResult(target.error, true);
      if (!existsSync(target.abs)) return textResult(`ERROR: file not found: ${params.file_path}`, true);
      try {
        const raw = await readFile(target.abs, 'utf8');
        if (!raw.includes(params.old_string)) {
          return textResult(`ERROR: old_string not found in ${params.file_path}`, true);
        }
        const updated = params.replace_all
          ? raw.split(params.old_string).join(params.new_string)
          : raw.replace(params.old_string, () => params.new_string);
        await atomicWriteFile(target.abs, updated);
        return textResult(`File updated: ${params.file_path}`);
      } catch (err) {
        return textResult(`ERROR: ${err instanceof Error ? err.message : String(err)}`, true);
      }
    },
  });

  tools.push({
    name: 'MultiEdit',
    label: 'MultiEdit',
    description: 'Apply multiple sequential exact string edits to one file atomically.',
    parameters: unsafe({
      type: 'object',
      properties: {
        file_path: { type: 'string' },
        edits: {
          type: 'array',
          items: {
            type: 'object',
            properties: {
              old_string: { type: 'string' },
              new_string: { type: 'string' },
              replace_all: { type: 'boolean' },
            },
            required: ['old_string', 'new_string'],
          },
        },
      },
      required: ['file_path', 'edits'],
    }),
    execute: async (
      _id,
      params: { file_path: string; edits: Array<{ old_string: string; new_string: string; replace_all?: boolean }> },
    ) => {
      const target = resolveWriteTarget(params.file_path, opts);
      if ('error' in target) return textResult(target.error, true);
      if (!existsSync(target.abs)) return textResult(`ERROR: file not found: ${params.file_path}`, true);
      try {
        let cur = await readFile(target.abs, 'utf8');
        for (let i = 0; i < params.edits.length; i++) {
          const e = params.edits[i];
          if (!cur.includes(e.old_string)) {
            return textResult(`ERROR: edit #${i + 1} old_string not found in ${params.file_path}`, true);
          }
          cur = e.replace_all ? cur.split(e.old_string).join(e.new_string) : cur.replace(e.old_string, () => e.new_string);
        }
        await atomicWriteFile(target.abs, cur);
        return textResult(`Applied ${params.edits.length} edits to ${params.file_path}`);
      } catch (err) {
        return textResult(`ERROR: ${err instanceof Error ? err.message : String(err)}`, true);
      }
    },
  });

  tools.push({
    name: 'Glob',
    label: 'Glob',
    description: 'Find files matching a glob pattern inside the workspace.',
    parameters: unsafe({
      type: 'object',
      properties: {
        pattern: { type: 'string' },
        path: { type: 'string' },
      },
      required: ['pattern'],
    }),
    execute: async (_id, params: { pattern: string; path?: string }) => {
      if (!cwd) return textResult('ERROR: 缺少会话工作区目录（workspaceCwd），已按 fail-closed 策略拒绝检索', true);
      const baseDir = params.path ? resolveReadTarget(params.path, opts) : { abs: resolve(cwd) };
      if ('error' in baseDir) return textResult(baseDir.error, true);
      const re = globToRegex(params.pattern);
      const files = await walkFiles(baseDir.abs, 5000);
      const matches: string[] = [];
      for (const f of files) {
        const rel = relative(baseDir.abs, f).split(sep).join('/');
        if (re.test(rel) || re.test(basename(f))) {
          matches.push(rel);
          if (matches.length >= MAX_GLOB_RESULTS) break;
        }
      }
      return textResult(matches.length > 0 ? matches.join('\n') : '(no matches)');
    },
  });

  tools.push({
    name: 'Grep',
    label: 'Grep',
    description: 'Search file contents by regex pattern inside the workspace.',
    parameters: unsafe({
      type: 'object',
      properties: {
        pattern: { type: 'string' },
        path: { type: 'string' },
        glob: { type: 'string' },
        '-i': { type: 'boolean' },
        head_limit: { type: 'number' },
      },
      required: ['pattern'],
    }),
    execute: async (
      _id,
      params: { pattern: string; path?: string; glob?: string; '-i'?: boolean; head_limit?: number },
    ) => {
      if (!cwd) return textResult('ERROR: 缺少会话工作区目录（workspaceCwd），已按 fail-closed 策略拒绝检索', true);
      const baseDir = params.path ? resolveReadTarget(params.path, opts) : { abs: resolve(cwd) };
      if ('error' in baseDir) return textResult(baseDir.error, true);
      let regex: RegExp;
      try {
        regex = new RegExp(params.pattern, params['-i'] ? 'i' : '');
      } catch (err) {
        return textResult(`ERROR: invalid regex: ${err instanceof Error ? err.message : String(err)}`, true);
      }
      const limit = Math.min(Math.max(1, params.head_limit ?? MAX_GREP_RESULTS), MAX_GREP_RESULTS);
      const fileFilter = params.glob ? globToRegex(params.glob) : null;
      const files = await walkFiles(baseDir.abs, 2000);
      const linesOut: string[] = [];
      let skippedLarge = 0;
      for (const f of files) {
        if (linesOut.length >= limit) break;
        const rel = relative(baseDir.abs, f).split(sep).join('/');
        if (fileFilter && !fileFilter.test(rel) && !fileFilter.test(basename(f))) continue;
        try {
          const fh = await open(f, 'r');
          let buf: Buffer;
          try {
            const st = await fh.stat();
            if (!st.isFile()) continue;
            if (st.size > MAX_TEXT_SCAN_BYTES) {
              skippedLarge++;
              continue;
            }
            const headBuf = await readFilePrefix(fh, Math.min(st.size, MEDIA_PEEK_BYTES));
            if (headBuf.includes(0)) continue;
            buf = await readFilePrefix(fh, st.size, headBuf);
          } finally {
            await fh.close();
          }
          if (buf.includes(0)) continue;
          const content = buf.toString('utf8');
          const lines = content.split(/\r?\n/);
          for (let i = 0; i < lines.length; i++) {
            if (regex.test(lines[i])) {
              linesOut.push(`${rel}:${i + 1}:${lines[i]}`);
              if (linesOut.length >= limit) break;
            }
          }
        } catch {
          // Skip unreadable files
        }
      }
      if (skippedLarge) linesOut.push(`[搜索范围受限：已跳过 ${skippedLarge} 个超过 ${MAX_TEXT_SCAN_BYTES / 1024 / 1024} MiB 的文件]`);
      return textResult(linesOut.length > 0 ? linesOut.join('\n') : '(no matches)');
    },
  });

  if (opts.allowPlatformShell && !opts.restricted) {
    tools.push({
      name: 'Bash',
      label: 'Bash',
      description: 'Execute a shell command in the session workspace (timeout & 256 KiB output cap).',
      parameters: unsafe({
        type: 'object',
        properties: {
          command: { type: 'string', description: 'Shell command to execute' },
          timeout: { type: 'number', description: 'Timeout in milliseconds' },
        },
        required: ['command'],
      }),
      execute: async (_id, params: { command: string; timeout?: number }, signal?: AbortSignal) => {
        if (!cwd) {
          return textResult('ERROR: 缺少会话工作区目录（workspaceCwd），已按 fail-closed 策略拒绝执行', true);
        }
        const check = checkBashCommand(params.command ?? '', isDestructiveOrMutatingBash);
        if (!check.allowed) {
          return textResult(`ERROR: ${check.reason ?? '安全策略拦截该命令'}`, true);
        }
        if (signal?.aborted) {
          return textResult('Operation aborted', true);
        }
        let spawnSpec;
        try {
          spawnSpec = resolveBashSpawnSpec(params.command);
        } catch (err) {
          return textResult(`ERROR: ${err instanceof Error ? err.message : String(err)}`, true);
        }
        const timeoutMs =
          typeof params.timeout === 'number' && Number.isFinite(params.timeout) && params.timeout > 0
            ? Math.min(params.timeout, 10 * 60_000)
            : DEFAULT_BASH_TIMEOUT_MS;
        const env = buildSafeBashEnv(process.env, {
          CLAUDE_CONFIG_DIR: opts.claudeConfigDir,
        });
        return await new Promise<AgentToolResult<undefined>>((resolveRes) => {
          // Declare timer before finish/onAbort so pre-cancel or synchronous abort never hits TDZ.
          let timer: ReturnType<typeof setTimeout> | undefined;
          let output = '';
          let truncated = false;
          let settled = false;
          let child: ChildProcess | undefined;

          const finish = (text: string, isError: boolean) => {
            if (settled) return;
            settled = true;
            if (timer) clearTimeout(timer);
            signal?.removeEventListener('abort', onAbort);
            resolveRes(textResult(text, isError));
          };

          const onAbort = () => {
            if (child) killProcessGroup(child, 'SIGKILL');
            finish('Operation aborted', true);
          };

          if (signal?.aborted) {
            onAbort();
            return;
          }

          try {
            child = spawn(spawnSpec.file, spawnSpec.args, {
              cwd,
              shell: spawnSpec.shell,
              detached: spawnSpec.detached,
              env,
            });
          } catch (err) {
            finish(`ERROR: ${err instanceof Error ? err.message : String(err)}`, true);
            return;
          }

          signal?.addEventListener('abort', onAbort, { once: true });

          timer = setTimeout(() => {
            if (child) killProcessGroup(child, 'SIGKILL');
            finish(`${output}\n[command timed out after ${timeoutMs}ms]`, true);
          }, timeoutMs);
          timer.unref?.();

          const append = (buf: Buffer) => {
            const chunk = buf.toString('utf8');
            if (output.length < MAX_BASH_OUTPUT) {
              const remain = MAX_BASH_OUTPUT - output.length;
              output += chunk.slice(0, remain);
              if (chunk.length > remain) truncated = true;
            } else {
              truncated = true;
            }
          };

          child.stdout?.on('data', append);
          child.stderr?.on('data', append);
          child.on('error', (err) => finish(`ERROR: ${err.message}`, true));
          child.on('close', (code, sig) => {
            const suffix = truncated ? '\n... (output truncated at 256 KiB)' : '';
            const body = (output || '(no output)') + suffix;
            if (sig) {
              finish(`${body}\n[terminated by signal: ${sig}]`, true);
              return;
            }
            if (code === null || code === undefined) {
              finish(`${body}\n[exit code: unknown]`, true);
              return;
            }
            if (code !== 0) {
              finish(`${body}\n[exit code: ${code}]`, true);
            } else {
              finish(body, false);
            }
          });
        });
      },
    });
  }

  return tools;
}
