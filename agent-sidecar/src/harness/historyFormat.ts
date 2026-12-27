import { constants, lstatSync } from 'node:fs';
import { mkdir, open } from 'node:fs/promises';
import { join } from 'node:path';
import { splitThinkText } from '../thinking.ts';
import { normalizeUsageFields, totalContextTokensOf } from '../usage.ts';
import { verifyConfinedDir, verifyConfinedRegularFile, verifyNoSymlinkSegments } from '../userConfigDir.ts';
import type { HistoryMessage } from './types.ts';

export const TOOL_PREVIEW_MAX = 8000;
const DEFAULT_SHELL_HISTORY_MAX_BYTES = 4 * 1024 * 1024;
const O_NOFOLLOW_FLAG = constants.O_NOFOLLOW ?? 0;

export function toolPreview(text: string): { preview: string; truncated: boolean; full_len: number } {
  if (text.length <= TOOL_PREVIEW_MAX) return { preview: text, truncated: false, full_len: text.length };
  return { preview: text.slice(0, TOOL_PREVIEW_MAX) + '…', truncated: true, full_len: text.length };
}

export interface ShellHistoryEntry {
  id: string;
  command: string;
  rawMessage: string;
  output: string;
  exitCode: number;
  durationMs: number;
  createdAt: string;
  injectedToAi?: boolean;
}

export interface ShellHistoryPathOptions {
  workspaceBase?: string;
  maxBytes?: number;
}

export const SHELL_HISTORY_FILENAME = '.kubea-shell-history.jsonl';

export function withShellContext(prompt: string, uninjectedShell: ShellHistoryEntry[]): string {
  if (!uninjectedShell.length) return prompt;
  const idTag = uninjectedShell.map((s) => s.id).join(',');
  const blocks = uninjectedShell.slice(-5).map((s) => {
    const out = s.output.length > 4000 ? s.output.slice(0, 4000) + '\n...(truncated)' : s.output;
    return `$ ${s.command} (exit=${s.exitCode})\n${out || '(无输出)'}`;
  });
  return `[用户近期在当前工作区直连执行的终端命令（! 模式）及输出，供上下文参考]<!-- kubea-shell-ctx:${idTag} -->\n\`\`\`text\n${blocks.join('\n\n')}\n\`\`\`\n<!-- /kubea-shell-ctx -->\n\n${prompt}`;
}

export function shellContextIds(text: string): string[] {
  const tagMatch = /^\[用户近期在当前工作区直连执行的终端命令（! 模式）及输出，供上下文参考\]<!-- kubea-shell-ctx:([^>]+) -->/.exec(text);
  return tagMatch?.[1]?.split(',').map((s) => s.trim()).filter(Boolean) ?? [];
}

function assertWorkspaceConfined(workspaceCwd: string, workspaceBase?: string): void {
  if (!workspaceBase) return;
  const seg = verifyNoSymlinkSegments(workspaceBase, workspaceCwd);
  if (!seg.ok) {
    throw new Error(`Shell history workspace confinement rejected: ${seg.error}`);
  }
  try {
    lstatSync(workspaceCwd);
    const dirCheck = verifyConfinedDir(workspaceBase, workspaceCwd);
    if (!dirCheck.ok && dirCheck.reason === 'forbidden') {
      throw new Error(`Shell history workspace confinement rejected: ${dirCheck.error ?? 'forbidden'}`);
    }
  } catch (err) {
    if ((err as NodeJS.ErrnoException)?.code === 'ENOENT') return;
    throw err;
  }
}

export async function appendShellHistory(
  workspaceCwd: string,
  entry: ShellHistoryEntry,
  opts?: ShellHistoryPathOptions,
): Promise<void> {
  if (!workspaceCwd) return;
  assertWorkspaceConfined(workspaceCwd, opts?.workspaceBase);
  await mkdir(workspaceCwd, { recursive: true });
  assertWorkspaceConfined(workspaceCwd, opts?.workspaceBase);

  const file = join(workspaceCwd, SHELL_HISTORY_FILENAME);
  const existingCheck = verifyConfinedRegularFile(workspaceCwd, file);
  if (!existingCheck.ok && existingCheck.reason === 'forbidden') {
    throw new Error(`Shell history file rejected: ${existingCheck.error ?? 'forbidden'}`);
  }

  const handle = await open(
    file,
    constants.O_WRONLY | constants.O_CREAT | constants.O_APPEND | O_NOFOLLOW_FLAG,
    0o600,
  );
  try {
    await handle.writeFile(JSON.stringify(entry) + '\n', 'utf8');
  } finally {
    await handle.close();
  }
}

export async function readShellHistoryDetailed(
  workspaceCwd: string,
  opts?: ShellHistoryPathOptions,
): Promise<{
  entries: ShellHistoryEntry[];
  status: 'ok' | 'not_found' | 'forbidden' | 'truncated' | 'corrupt';
  corruptLines?: number;
  error?: string;
}> {
  if (!workspaceCwd) return { entries: [], status: 'not_found' };
  if (opts?.workspaceBase) {
    const dirCheck = verifyConfinedDir(opts.workspaceBase, workspaceCwd);
    if (!dirCheck.ok) {
      return { entries: [], status: dirCheck.reason, ...(dirCheck.error ? { error: dirCheck.error } : {}) };
    }
  }
  const file = join(workspaceCwd, SHELL_HISTORY_FILENAME);
  const fileCheck = verifyConfinedRegularFile(workspaceCwd, file);
  if (!fileCheck.ok) {
    return { entries: [], status: fileCheck.reason, ...(fileCheck.error ? { error: fileCheck.error } : {}) };
  }

  const maxBytes = opts?.maxBytes && opts.maxBytes > 0 ? opts.maxBytes : DEFAULT_SHELL_HISTORY_MAX_BYTES;
  let handle;
  try {
    handle = await open(fileCheck.realPath, constants.O_RDONLY | O_NOFOLLOW_FLAG);
    const stat = await handle.stat();
    const toRead = Math.min(stat.size, maxBytes + 1);
    const buf = Buffer.allocUnsafe(toRead);
    const { bytesRead } = await handle.read(buf, 0, toRead, 0);
    const truncated = bytesRead > maxBytes;
    let slice = buf.subarray(0, Math.min(bytesRead, maxBytes));
    if (truncated) {
      const lastNl = slice.lastIndexOf(10);
      if (lastNl >= 0) slice = slice.subarray(0, lastNl);
    }
    const raw = slice.toString('utf8');
    const entries: ShellHistoryEntry[] = [];
    let corruptLines = 0;
    for (const line of raw.split(/\r?\n/)) {
      const trimmed = line.trim();
      if (!trimmed) continue;
      try {
        entries.push(JSON.parse(trimmed) as ShellHistoryEntry);
      } catch {
        corruptLines++;
      }
    }
    if (truncated) {
      return {
        entries,
        status: 'truncated',
        ...(corruptLines > 0 ? { corruptLines } : {}),
        error: `Shell history exceeded maxBytes limit (${maxBytes})`,
      };
    }
    if (corruptLines > 0) {
      return {
        entries,
        status: 'corrupt',
        corruptLines,
        error: `${corruptLines} malformed shell history line(s) skipped`,
      };
    }
    return { entries, status: 'ok' };
  } catch (err) {
    return { entries: [], status: 'forbidden', error: err instanceof Error ? err.message : String(err) };
  } finally {
    await handle?.close();
  }
}

export async function readShellHistory(
  workspaceCwd: string,
  opts?: ShellHistoryPathOptions,
): Promise<ShellHistoryEntry[]> {
  const res = await readShellHistoryDetailed(workspaceCwd, opts);
  if (res.status === 'forbidden') return [];
  return res.entries;
}

export interface RawTranscriptMessageLike {
  type: string;
  parent_tool_use_id?: string | null;
  message?: {
    content?: unknown;
    usage?: unknown;
  };
}

export function simplifyTranscriptMessages(rawMsgs: readonly RawTranscriptMessageLike[]): HistoryMessage[] {
  return rawMsgs
    .map((m): HistoryMessage => {
      const parentId = m.parent_tool_use_id ?? null;
      const msgObj = m.message;
      const content = msgObj?.content;
      const blocks = Array.isArray(content) ? content : [];
      let text =
        typeof content === 'string'
          ? content
          : blocks
              .filter((b: { type?: string }) => b?.type === 'text')
              .map((b: { text?: string }) => b.text ?? '')
              .join('');
      let thinking = !parentId
        ? blocks
            .filter((b: { type?: string }) => b?.type === 'thinking')
            .map((b: { thinking?: string; text?: string }) => b.thinking ?? b.text ?? '')
            .filter(Boolean)
            .join('\n\n')
        : '';
      if (m.type === 'assistant' && !parentId && !thinking && text && /<think>/i.test(text)) {
        const split = splitThinkText(text);
        const thinkParts = split.filter((p) => p.kind === 'thinking').map((p) => p.text).filter(Boolean);
        const textParts = split.filter((p) => p.kind === 'text').map((p) => p.text);
        if (thinkParts.length > 0) {
          thinking = thinkParts.join('\n\n');
          text = textParts.join('');
        }
      }
      const rawUsage = m.type === 'assistant' && !parentId ? msgObj?.usage : undefined;
      const normalizedUsage = rawUsage && typeof rawUsage === 'object' ? normalizeUsageFields(rawUsage) : undefined;
      const usage = normalizedUsage && totalContextTokensOf(normalizedUsage) > 0 ? normalizedUsage : undefined;
      let injectedShellIds: string[] | undefined;
      if (m.type === 'user' && text.startsWith('[用户近期在当前工作区直连执行的终端命令（! 模式）及输出，供上下文参考]')) {
        injectedShellIds = shellContextIds(text);
        const endMarker = '<!-- /kubea-shell-ctx -->\n\n';
        const endIdx = text.indexOf(endMarker);
        if (endIdx >= 0) {
          text = text.slice(endIdx + endMarker.length);
        } else {
          text = text.replace(
            /^\[用户近期在当前工作区直连执行的终端命令（! 模式）及输出，供上下文参考\](?:<!-- kubea-shell-ctx:[^>]* -->)?\n```text\n[\s\S]*?\n```\n\n/,
            '',
          );
        }
      }
      const tools = blocks
        .filter((b: { type?: string }) => b?.type === 'tool_use')
        .map((b: { id?: string; name?: string; input?: unknown }) => ({
          id: b.id,
          name: b.name,
          input: b.input,
          parent_id: parentId,
        }));
      const results = blocks
        .filter((b: { type?: string }) => b?.type === 'tool_result')
        .map((b: { tool_use_id?: string; is_error?: boolean; content?: unknown }) => {
          const c = b.content;
          const t = Array.isArray(c)
            ? c.map((x: { type?: string; text?: string }) => (x?.type === 'text' ? x.text ?? '' : '')).join('')
            : String(c ?? '');
          return { tool_use_id: b.tool_use_id, is_error: b.is_error ?? false, ...toolPreview(t) };
        });
      return {
        role: m.type,
        text,
        ...(thinking ? { thinking } : {}),
        ...(usage ? { usage } : {}),
        tools,
        results,
        ...(injectedShellIds ? { _injectedShellIds: injectedShellIds } : {}),
      };
    })
    .filter((m) => m.text || m.thinking || m.tools.length > 0 || m.results.length > 0);
}

function shellEntryToTriplet(s: ShellHistoryEntry): HistoryMessage[] {
  const outText = s.output || '(无输出)';
  const exitSuffix = s.exitCode !== 0 ? `\n[exit code: ${s.exitCode}]` : '';
  const assistantText = `\`\`\`text\n$ ${s.command}\n${outText}${exitSuffix}\n\`\`\``;
  return [
    {
      role: 'user',
      text: s.rawMessage || `! ${s.command}`,
      tools: [],
      results: [],
    },
    {
      role: 'assistant',
      text: assistantText,
      tools: [
        {
          id: s.id,
          name: 'Bash',
          input: { command: s.command, description: '终端直连执行 (!)', _shell_mode: true },
          parent_id: null,
        },
      ],
      results: [],
    },
    {
      role: 'user',
      text: '',
      tools: [],
      results: [
        {
          tool_use_id: s.id,
          is_error: s.exitCode !== 0,
          ...toolPreview(s.output || `(exit code: ${s.exitCode})`),
        },
      ],
    },
  ];
}

export async function mergeShellHistoryMessages(
  simplified: readonly HistoryMessage[],
  workspaceCwd: string,
  opts?: ShellHistoryPathOptions,
): Promise<HistoryMessage[]> {
  const clean = (m: HistoryMessage): HistoryMessage => {
    const { _injectedShellIds: _, ...rest } = m;
    return rest;
  };
  if (!workspaceCwd) {
    return simplified.map(clean);
  }
  const shellEntries = await readShellHistory(workspaceCwd, opts);
  if (shellEntries.length === 0) {
    return simplified.map(clean);
  }
  const byId = new Map(shellEntries.map((s) => [s.id, s]));
  const placed = new Set<string>();
  const merged: HistoryMessage[] = [];
  let placedLegacyInjected = false;

  for (const msg of simplified) {
    if (msg.role === 'user' && msg.text && !placedLegacyInjected) {
      for (const s of shellEntries) {
        if (s.injectedToAi && !placed.has(s.id)) {
          const anchoredLater = simplified.some((m) => m._injectedShellIds?.includes(s.id));
          if (!anchoredLater) {
            merged.push(...shellEntryToTriplet(s));
            placed.add(s.id);
          }
        }
      }
      placedLegacyInjected = true;
    }
    if (msg._injectedShellIds?.length) {
      for (const sid of msg._injectedShellIds) {
        const entry = byId.get(sid);
        if (entry && !placed.has(sid)) {
          merged.push(...shellEntryToTriplet(entry));
          placed.add(sid);
        }
      }
    }
    merged.push(clean(msg));
  }

  for (const s of shellEntries) {
    if (!placed.has(s.id)) {
      merged.push(...shellEntryToTriplet(s));
      placed.add(s.id);
    }
  }
  return merged;
}
