import { resolve } from 'node:path';
import { resolveUserWorkspacePath, verifyConfinedDir } from '../../userConfigDir.ts';
import { mergeShellHistoryMessages, readShellHistoryDetailed } from '../historyFormat.ts';
import type {
  HistoryMessage,
  ReadSessionMessagesOptions,
  SessionMessagesReadResult,
} from '../types.ts';
import { entriesToHistoryMessages, type SessionStore } from './sessionStore.ts';

/**
 * Read Pi session messages together with structured transcript and shell-history
 * health metadata (`not_found` / `forbidden` / `corrupt` / `truncated` / `error`).
 */
export async function readPiSessionMessagesDetailed(
  sessionStore: SessionStore,
  sessionId: string,
  opts: ReadSessionMessagesOptions,
): Promise<SessionMessagesReadResult> {
  const entryRes = sessionStore.listEntriesDetailed
    ? await sessionStore.listEntriesDetailed(sessionId, opts.userId)
    : { entries: await sessionStore.listEntries(sessionId, opts.userId), status: 'ok' as const };
  if (entryRes.status === 'forbidden' || entryRes.status === 'error') {
    return {
      messages: [],
      status: entryRes.status,
      ...(entryRes.error ? { error: entryRes.error } : {}),
    };
  }
  const msgs = entriesToHistoryMessages(entryRes.entries);
  const cleanMsgs = () => msgs.map(({ _injectedShellIds: _, ...rest }) => rest);
  const buildResult = (messages: HistoryMessage[]): SessionMessagesReadResult => ({
    messages,
    status: entryRes.status,
    ...(entryRes.error ? { error: entryRes.error } : {}),
    ...(entryRes.truncated ? { truncated: true } : {}),
    ...(entryRes.corruptLines !== undefined && entryRes.corruptLines > 0
      ? { corruptLines: entryRes.corruptLines }
      : {}),
    ...(entryRes.recoveredTrailingLine ? { recoveredTrailingLine: true } : {}),
  });

  const userId = opts.userId?.trim() ?? '';
  // Strict user/workspace auth (CR-03): skip shell history root fallback when userId is empty,
  // and always enforce explicit allowLegacyRoot: false for Pi session reads.
  if (!userId) {
    return buildResult(cleanMsgs());
  }
  const workspaceBase = opts.workspaceBase?.trim() ? resolve(opts.workspaceBase) : '';
  const workspaceId = opts.workspaceId?.trim() ?? '';
  let safeWorkspaceCwd = '';
  if (workspaceBase && workspaceId) {
    try {
      safeWorkspaceCwd = resolveUserWorkspacePath(workspaceBase, workspaceId, userId, {
        allowLegacyRoot: false,
      });
    } catch {
      return buildResult(cleanMsgs());
    }
  } else if (opts.workspaceCwd) {
    if (workspaceBase) {
      const check = verifyConfinedDir(workspaceBase, opts.workspaceCwd);
      if (!check.ok) return buildResult(cleanMsgs());
      safeWorkspaceCwd = check.realPath;
    } else {
      safeWorkspaceCwd = opts.workspaceCwd;
    }
  }
  if (!safeWorkspaceCwd) {
    return buildResult(cleanMsgs());
  }
  const shellOpts = workspaceBase ? { workspaceBase } : undefined;
  const shellRes = await readShellHistoryDetailed(safeWorkspaceCwd, shellOpts);
  if (shellRes.status === 'forbidden') {
    return {
      messages: [],
      status: 'forbidden',
      ...(shellRes.error ? { error: shellRes.error } : {}),
    };
  }
  const merged = shellRes.entries.length > 0
    ? await mergeShellHistoryMessages(msgs, safeWorkspaceCwd, shellOpts)
    : cleanMsgs();
  const totalCorruptLines = (entryRes.corruptLines ?? 0) + (shellRes.corruptLines ?? 0);
  const anyTruncated = Boolean(entryRes.truncated || shellRes.status === 'truncated');
  const shellCorrupt = shellRes.status === 'corrupt';
  const combinedError = entryRes.error ?? shellRes.error;
  if (entryRes.status === 'not_found') {
    if (shellRes.status === 'truncated') {
      return {
        messages: merged,
        status: 'truncated',
        truncated: true,
        ...(totalCorruptLines > 0 ? { corruptLines: totalCorruptLines } : {}),
        ...(shellRes.error ? { error: shellRes.error } : {}),
      };
    }
    if (shellCorrupt) {
      return {
        messages: merged,
        status: 'corrupt',
        ...(totalCorruptLines > 0 ? { corruptLines: totalCorruptLines } : {}),
        ...(shellRes.error ? { error: shellRes.error } : {}),
      };
    }
    return {
      messages: merged,
      status: 'not_found',
      ...(entryRes.error ? { error: entryRes.error } : {}),
    };
  }
  if (anyTruncated) {
    return {
      messages: merged,
      status: 'truncated',
      truncated: true,
      ...(totalCorruptLines > 0 ? { corruptLines: totalCorruptLines } : {}),
      ...(entryRes.recoveredTrailingLine ? { recoveredTrailingLine: true } : {}),
      ...(combinedError ? { error: combinedError } : {}),
    };
  }
  if (entryRes.status === 'corrupt' || shellCorrupt) {
    return {
      messages: merged,
      status: 'corrupt',
      ...(totalCorruptLines > 0 ? { corruptLines: totalCorruptLines } : {}),
      ...(combinedError ? { error: combinedError } : {}),
    };
  }
  return {
    messages: merged,
    status: 'ok',
    ...(totalCorruptLines > 0 ? { corruptLines: totalCorruptLines } : {}),
    ...(entryRes.recoveredTrailingLine ? { recoveredTrailingLine: true } : {}),
  };
}
