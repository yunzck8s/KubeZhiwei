import { randomUUID } from 'node:crypto';
import { projectLegacyMemory } from './memoryHistory.ts';
import { constants, lstatSync } from 'node:fs';
import { open, readdir } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import {
  escapeProjectDirSlug,
  isSafeLegacyWorkspaceId,
  resolveUserClaudeConfigDir,
  resolveUserWorkspacePath,
  sanitizeUserId,
  verifyConfinedDir,
  verifyConfinedRegularFile,
  verifyNoSymlinkSegments,
} from '../../userConfigDir.ts';
import {
  mergeShellHistoryMessages,
  readShellHistoryDetailed,
  simplifyTranscriptMessages,
  type RawTranscriptMessageLike,
} from '../historyFormat.ts';
import type { HistoryMessage } from '../types.ts';
import type { PiSessionEntry } from './sessionStore.ts';

const DEFAULT_MAX_BYTES = 4 * 1024 * 1024;
const O_NOFOLLOW_FLAG = constants.O_NOFOLLOW ?? 0;

export type LegacyClaudeReadStatus = 'ok' | 'not_found' | 'forbidden' | 'truncated' | 'corrupt';

export interface LegacyClaudeReadOptions {
  baseClaudeConfigDir: string;
  userId?: string;
  workspaceCwd?: string;
  workspaceId?: string;
  workspaceBase?: string;
  allowLegacyRoot?: boolean;
  maxBytes?: number;
}

export interface LegacyClaudeReadResult {
  messages: HistoryMessage[];
  status: LegacyClaudeReadStatus;
  error?: string;
  truncated?: boolean;
  corruptLines?: number;
}

interface RawDagEntry {
  type: string;
  subtype?: string;
  uuid: string;
  parentUuid?: string | null;
  sessionId?: string;
  timestamp?: string;
  isMeta?: boolean;
  isSidechain?: boolean;
  teamName?: string;
  parent_tool_use_id?: string | null;
  message?: {
    id?: string;
    role?: string;
    content?: unknown;
    usage?: unknown;
  };
  compactMetadata?: {
    preservedMessages?: { anchorUuid?: string; uuids?: string[] };
    preservedSegment?: { anchorUuid?: string; headUuid?: string; tailUuid?: string };
  };
  compact_metadata?: {
    preserved_messages?: { anchor_uuid?: string; uuids?: string[] };
    preserved_segment?: { anchor_uuid?: string; head_uuid?: string; tail_uuid?: string };
    preservedMessages?: { anchorUuid?: string; uuids?: string[] };
    preservedSegment?: { anchorUuid?: string; headUuid?: string; tailUuid?: string };
  };
}

function isSafeSessionId(id: string): boolean {
  return Boolean(id) && /^[a-zA-Z0-9_-]{1,128}$/.test(id);
}

function getAssistantMessageId(entry: RawDagEntry): string | undefined {
  if (entry.type !== 'assistant') return undefined;
  if (!entry.message || typeof entry.message !== 'object') return undefined;
  return typeof entry.message.id === 'string' ? entry.message.id : undefined;
}

function isToolResultUser(entry: RawDagEntry): boolean {
  if (entry.type !== 'user' || !entry.parentUuid) return false;
  if (!entry.message || typeof entry.message !== 'object') return false;
  const content = entry.message.content;
  if (!Array.isArray(content)) return false;
  return content.some((b) => typeof b === 'object' && b !== null && (b as { type?: string }).type === 'tool_result');
}

function extractCompactMeta(entry: RawDagEntry): {
  preservedMessages?: { anchorUuid: string; uuids: string[] };
  preservedSegment?: { anchorUuid: string; headUuid: string; tailUuid: string };
} {
  const cm = entry.compactMetadata;
  const cmSnake = entry.compact_metadata;
  const pmCamel = cm?.preservedMessages ?? cmSnake?.preservedMessages;
  const pmSnake = cmSnake?.preserved_messages;
  const psCamel = cm?.preservedSegment ?? cmSnake?.preservedSegment;
  const psSnake = cmSnake?.preserved_segment;

  const out: {
    preservedMessages?: { anchorUuid: string; uuids: string[] };
    preservedSegment?: { anchorUuid: string; headUuid: string; tailUuid: string };
  } = {};

  if (pmCamel && typeof pmCamel.anchorUuid === 'string' && Array.isArray(pmCamel.uuids)) {
    out.preservedMessages = { anchorUuid: pmCamel.anchorUuid, uuids: pmCamel.uuids };
  } else if (pmSnake && typeof pmSnake.anchor_uuid === 'string' && Array.isArray(pmSnake.uuids)) {
    out.preservedMessages = { anchorUuid: pmSnake.anchor_uuid, uuids: pmSnake.uuids };
  }

  if (
    psCamel &&
    typeof psCamel.anchorUuid === 'string' &&
    typeof psCamel.headUuid === 'string' &&
    typeof psCamel.tailUuid === 'string'
  ) {
    out.preservedSegment = {
      anchorUuid: psCamel.anchorUuid,
      headUuid: psCamel.headUuid,
      tailUuid: psCamel.tailUuid,
    };
  } else if (
    psSnake &&
    typeof psSnake.anchor_uuid === 'string' &&
    typeof psSnake.head_uuid === 'string' &&
    typeof psSnake.tail_uuid === 'string'
  ) {
    out.preservedSegment = {
      anchorUuid: psSnake.anchor_uuid,
      headUuid: psSnake.head_uuid,
      tailUuid: psSnake.tail_uuid,
    };
  }
  return out;
}

function spliceSiblingAssistantAndResults(
  byUuid: Map<string, RawDagEntry>,
  chain: RawDagEntry[],
  chainSet: Set<string>,
): RawDagEntry[] {
  const assistants = chain.filter((e) => e.type === 'assistant');
  if (assistants.length === 0) return chain;

  // Map message.id -> LAST on-chain assistant entry with that id (matches SDK PIe).
  const anchorByMsgId = new Map<string, RawDagEntry>();
  for (const a of assistants) {
    const msgId = getAssistantMessageId(a);
    if (msgId) anchorByMsgId.set(msgId, a);
  }

  const allByMsgId = new Map<string, RawDagEntry[]>();
  const toolResultsByParent = new Map<string, RawDagEntry[]>();
  for (const entry of byUuid.values()) {
    const msgId = getAssistantMessageId(entry);
    if (msgId) {
      const list = allByMsgId.get(msgId);
      if (list) list.push(entry);
      else allByMsgId.set(msgId, [entry]);
    } else if (isToolResultUser(entry) && entry.parentUuid) {
      const list = toolResultsByParent.get(entry.parentUuid);
      if (list) list.push(entry);
      else toolResultsByParent.set(entry.parentUuid, [entry]);
    }
  }

  const seenMsgIds = new Set<string>();
  const insertAfter = new Map<string, RawDagEntry[]>();
  let totalInserted = 0;

  const byTimestamp = (a: RawDagEntry, b: RawDagEntry) => (a.timestamp ?? '').localeCompare(b.timestamp ?? '');

  for (const a of assistants) {
    const msgId = getAssistantMessageId(a);
    if (!msgId || seenMsgIds.has(msgId)) continue;
    seenMsgIds.add(msgId);

    const siblings = allByMsgId.get(msgId) ?? [a];
    const offChainAssistants = siblings.filter((e) => !chainSet.has(e.uuid));
    const offChainResults: RawDagEntry[] = [];
    for (const sib of siblings) {
      const results = toolResultsByParent.get(sib.uuid);
      if (!results) continue;
      for (const r of results) {
        if (!chainSet.has(r.uuid)) offChainResults.push(r);
      }
    }
    if (offChainAssistants.length === 0 && offChainResults.length === 0) continue;

    // Group-level sorting preserves relative order and guarantees ALL off-chain assistant
    // siblings (including non-tool assistant notes) are spliced BEFORE tool_result users.
    offChainAssistants.sort(byTimestamp);
    offChainResults.sort(byTimestamp);

    const spliced = [...offChainAssistants, ...offChainResults];
    for (const s of spliced) chainSet.add(s.uuid);
    totalInserted += spliced.length;
    const anchor = anchorByMsgId.get(msgId)!;
    insertAfter.set(anchor.uuid, spliced);
  }

  if (totalInserted === 0) return chain;
  const out: RawDagEntry[] = [];
  for (const item of chain) {
    out.push(item);
    const extra = insertAfter.get(item.uuid);
    if (extra) out.push(...extra);
  }
  return out;
}

/**
 * Reconstruct the legacy transcript DAG using the order captured in the 0.3.234 golden fixture.
 * Exported for golden-fixture verification.
 */
export function reconstructClaudeTranscriptDag(
  entries: readonly RawDagEntry[],
  opts?: { includeSystemMessages?: boolean },
): RawDagEntry[] {
  const byUuid = new Map<string, RawDagEntry>();
  for (const entry of entries) {
    if (typeof entry.uuid !== 'string') continue;
    byUuid.set(entry.uuid, entry);
  }

  // Relink compact_boundary preservedMessages / preservedSegment
  for (const entry of byUuid.values()) {
    if (entry.type !== 'system' || entry.subtype !== 'compact_boundary') continue;
    const { preservedMessages, preservedSegment } = extractCompactMeta(entry);
    if (preservedMessages) {
      if (
        preservedMessages.uuids.length === 0 ||
        preservedMessages.uuids.some((id) => !byUuid.has(id))
      ) {
        continue;
      }
      let prev = preservedMessages.anchorUuid;
      for (const id of preservedMessages.uuids) {
        const node = byUuid.get(id)!;
        byUuid.set(id, { ...node, parentUuid: prev });
        prev = id;
      }
      const first = preservedMessages.uuids[0];
      const last = preservedMessages.uuids[preservedMessages.uuids.length - 1];
      for (const [id, node] of byUuid) {
        if (node.parentUuid === preservedMessages.anchorUuid && id !== first) {
          byUuid.set(id, { ...node, parentUuid: last });
        }
      }
    } else if (preservedSegment) {
      const headNode = byUuid.get(preservedSegment.headUuid);
      if (headNode) {
        byUuid.set(preservedSegment.headUuid, { ...headNode, parentUuid: preservedSegment.anchorUuid });
      }
      for (const [id, node] of byUuid) {
        if (node.parentUuid === preservedSegment.anchorUuid && id !== preservedSegment.headUuid) {
          byUuid.set(id, { ...node, parentUuid: preservedSegment.tailUuid });
        }
      }
    }
  }

  const indexByUuid = new Map<string, number>();
  for (let i = 0; i < entries.length; i++) {
    indexByUuid.set(entries[i].uuid, i);
  }

  const parentSet = new Set<string>();
  for (const entry of byUuid.values()) {
    if (entry.parentUuid) parentSet.add(entry.parentUuid);
  }

  const leaves = [...byUuid.values()].filter((e) => !parentSet.has(e.uuid));
  const candidateLeaves: RawDagEntry[] = [];
  for (const leaf of leaves) {
    let cur: RawDagEntry | undefined = leaf;
    const seen = new Set<string>();
    while (cur) {
      if (seen.has(cur.uuid)) break;
      seen.add(cur.uuid);
      if (cur.type === 'user' || cur.type === 'assistant') {
        candidateLeaves.push(cur);
        break;
      }
      cur = cur.parentUuid ? byUuid.get(cur.parentUuid) : undefined;
    }
  }
  if (candidateLeaves.length === 0) return [];

  const mainLeaves = candidateLeaves.filter((e) => !e.isSidechain && !e.teamName && !e.isMeta);
  const pickLatest = (list: RawDagEntry[]) =>
    list.reduce((best, cur) =>
      (indexByUuid.get(cur.uuid) ?? -1) > (indexByUuid.get(best.uuid) ?? -1) ? cur : best,
    );
  const chosenLeaf = mainLeaves.length > 0 ? pickLatest(mainLeaves) : pickLatest(candidateLeaves);

  const chain: RawDagEntry[] = [];
  const chainSet = new Set<string>();
  let cur: RawDagEntry | undefined = byUuid.get(chosenLeaf.uuid);
  while (cur) {
    if (chainSet.has(cur.uuid)) break;
    chainSet.add(cur.uuid);
    chain.push(cur);
    cur = cur.parentUuid ? byUuid.get(cur.parentUuid) : undefined;
  }
  chain.reverse();

  const spliced = spliceSiblingAssistantAndResults(byUuid, chain, chainSet);
  const includeSystem = opts?.includeSystemMessages ?? false;
  return spliced.filter((e) => {
    if (e.type === 'user' || e.type === 'assistant') {
      // ok
    } else if (e.type === 'system' && includeSystem) {
      // ok
    } else {
      return false;
    }
    if (e.isMeta || e.isSidechain || e.teamName) return false;
    return true;
  });
}

type LocateResult =
  | { ok: true; realPath: string }
  | { ok: false; reason: 'not_found' | 'forbidden'; error?: string };

function tryExactSlugFile(baseRoot: string, projectsDir: string, slug: string, targetName: string): LocateResult {
  const segBase = verifyNoSymlinkSegments(baseRoot, projectsDir);
  if (!segBase.ok) return { ok: false, reason: 'forbidden', error: segBase.error };
  const dirCheck = verifyConfinedDir(baseRoot, projectsDir);
  if (!dirCheck.ok) return dirCheck;
  const candidate = join(projectsDir, slug, targetName);
  return verifyConfinedRegularFile(projectsDir, candidate);
}

async function locateUserTranscript(
  baseDir: string,
  userDir: string,
  sessionId: string,
  opts?: { userId?: string; workspaceCwd?: string; workspaceId?: string; workspaceBase?: string },
): Promise<LocateResult> {
  const targetName = `${sessionId}.jsonl`;
  const projectsDir = join(userDir, 'projects');

  const segCheck = verifyNoSymlinkSegments(baseDir, projectsDir);
  if (!segCheck.ok) return { ok: false, reason: 'forbidden', error: segCheck.error };

  const projCheck = verifyConfinedDir(baseDir, projectsDir);
  if (!projCheck.ok) return projCheck;

  const explicitWorkspaceCwd = opts?.workspaceCwd?.trim() || '';
  const explicitWorkspaceId = opts?.workspaceId?.trim() || '';

  // When an explicit workspaceCwd or workspaceId is supplied, require an exact slug match.
  // Never fall back to scanning other workspaces inside the user's projects directory.
  if (explicitWorkspaceCwd || explicitWorkspaceId) {
    const slugs = new Set<string>();
    if (explicitWorkspaceCwd) {
      slugs.add(escapeProjectDirSlug(explicitWorkspaceCwd));
      slugs.add(escapeProjectDirSlug(resolve(explicitWorkspaceCwd)));
    } else if (explicitWorkspaceId && opts?.workspaceBase?.trim() && isSafeLegacyWorkspaceId(explicitWorkspaceId)) {
      const wsPath = resolveUserWorkspacePath(opts.workspaceBase, explicitWorkspaceId, opts.userId, {
        allowLegacyRoot: false,
      });
      slugs.add(escapeProjectDirSlug(wsPath));
      slugs.add(escapeProjectDirSlug(resolve(wsPath)));
    }
    for (const slug of slugs) {
      const hit = tryExactSlugFile(baseDir, projectsDir, slug, targetName);
      if (hit.ok) return hit;
      if (hit.reason === 'forbidden') return hit;
    }
    return { ok: false, reason: 'not_found' };
  }

  // Fallback within the same user's projects dir ONLY when no explicit workspace was supplied
  // AND there is a single unambiguous candidate.
  let entries;
  try {
    entries = await readdir(projCheck.realPath, { withFileTypes: true });
  } catch {
    return { ok: false, reason: 'not_found' };
  }

  const matches: string[] = [];
  let sawForbidden = false;
  let forbiddenErr: string | undefined;

  for (const entry of entries) {
    const entryPath = join(projectsDir, entry.name);
    const candidate = join(entryPath, targetName);
    if (entry.isSymbolicLink()) {
      try {
        lstatSync(candidate);
        sawForbidden = true;
        forbiddenErr = `Symlink project directory rejected: ${entry.name}`;
      } catch {
        // Ignore unrelated symlink dirs that do not match targetName
      }
      continue;
    }
    if (!entry.isDirectory()) continue;
    const check = verifyConfinedRegularFile(projectsDir, candidate);
    if (check.ok) {
      matches.push(check.realPath);
    } else if (check.reason === 'forbidden') {
      sawForbidden = true;
      forbiddenErr = check.error;
    }
  }

  if (matches.length > 1) {
    return { ok: false, reason: 'forbidden', error: 'Ambiguous legacy transcript matches inside user directory' };
  }
  if (sawForbidden) {
    return { ok: false, reason: 'forbidden', error: forbiddenErr ?? 'Transcript path failed confinement check' };
  }
  if (matches.length === 1) {
    return { ok: true, realPath: matches[0] };
  }
  return { ok: false, reason: 'not_found' };
}

function locateExactLegacyRootTranscript(
  baseDir: string,
  sessionId: string,
  workspaceId: string | undefined,
  workspaceBase: string | undefined,
): LocateResult {
  if (!isSafeLegacyWorkspaceId(workspaceId) || !workspaceBase?.trim()) {
    return { ok: false, reason: 'forbidden', error: 'Legacy root access requires valid workspaceId and workspaceBase' };
  }
  const legacyWsPath = join(resolve(workspaceBase), workspaceId!);
  const slug = escapeProjectDirSlug(legacyWsPath);
  const projectsDir = join(baseDir, 'projects');
  const targetName = `${sessionId}.jsonl`;
  return tryExactSlugFile(baseDir, projectsDir, slug, targetName);
}

/**
 * Pure-TS read-only parser for legacy Claude SDK JSONL transcripts.
 * The caller supplies the config directory explicitly for concurrent per-user reads.
 */
export async function readLegacyClaudeTranscriptDetailed(
  sessionId: string,
  opts: LegacyClaudeReadOptions,
): Promise<LegacyClaudeReadResult> {
  const maxBytes = opts.maxBytes && opts.maxBytes > 0 ? opts.maxBytes : DEFAULT_MAX_BYTES;
  const shellOpts = opts.workspaceBase ? { workspaceBase: opts.workspaceBase, maxBytes } : { maxBytes };
  const safeUser = sanitizeUserId(opts.userId);

  // Enforce user / legacy-root authorization BEFORE handling _shell_only_ or locating transcripts.
  if (!safeUser && opts.allowLegacyRoot !== true) {
    return { messages: [], status: 'forbidden', error: 'Missing userId and allowLegacyRoot is not enabled' };
  }

  if (!sessionId || sessionId === '_shell_only_') {
    if (!opts.workspaceCwd) {
      return { messages: [], status: 'ok' };
    }
    const shellRes = await readShellHistoryDetailed(opts.workspaceCwd, shellOpts);
    if (shellRes.status === 'forbidden') {
      return { messages: [], status: 'forbidden', error: shellRes.error };
    }
    const merged = shellRes.entries.length > 0
      ? await mergeShellHistoryMessages([], opts.workspaceCwd, shellOpts)
      : [];
    if (shellRes.status === 'truncated') {
      return {
        messages: merged,
        status: 'truncated',
        truncated: true,
        ...(shellRes.corruptLines ? { corruptLines: shellRes.corruptLines } : {}),
        error: shellRes.error,
      };
    }
    if (shellRes.status === 'corrupt') {
      return {
        messages: merged,
        status: 'corrupt',
        corruptLines: shellRes.corruptLines,
        error: shellRes.error,
      };
    }
    return { messages: merged, status: 'ok' };
  }

  if (!isSafeSessionId(sessionId)) {
    return { messages: [], status: 'forbidden', error: 'Invalid legacy session ID' };
  }

  const baseDir = resolve(opts.baseClaudeConfigDir);
  let located: LocateResult;

  if (safeUser) {
    const userDir = resolveUserClaudeConfigDir(baseDir, opts.userId);
    located = await locateUserTranscript(baseDir, userDir, sessionId, {
      userId: opts.userId,
      workspaceCwd: opts.workspaceCwd,
      workspaceId: opts.workspaceId,
      workspaceBase: opts.workspaceBase,
    });
    if (!located.ok && located.reason === 'not_found' && opts.allowLegacyRoot === true) {
      located = locateExactLegacyRootTranscript(baseDir, sessionId, opts.workspaceId, opts.workspaceBase);
    }
  } else {
    located = locateExactLegacyRootTranscript(baseDir, sessionId, opts.workspaceId, opts.workspaceBase);
  }

  if (!located.ok) {
    if (located.reason === 'forbidden') {
      return { messages: [], status: 'forbidden', error: located.error ?? 'Legacy transcript access forbidden' };
    }
    if (opts.workspaceCwd) {
      const shellRes = await readShellHistoryDetailed(opts.workspaceCwd, shellOpts);
      if (shellRes.status === 'forbidden') {
        return { messages: [], status: 'forbidden', error: shellRes.error };
      }
      const merged = shellRes.entries.length > 0
        ? await mergeShellHistoryMessages([], opts.workspaceCwd, shellOpts)
        : [];
      if (shellRes.status === 'truncated') {
        return {
          messages: merged,
          status: 'truncated',
          truncated: true,
          ...(shellRes.corruptLines ? { corruptLines: shellRes.corruptLines } : {}),
          error: shellRes.error,
        };
      }
      if (shellRes.status === 'corrupt') {
        return {
          messages: merged,
          status: 'corrupt',
          corruptLines: shellRes.corruptLines,
          error: shellRes.error,
        };
      }
      if (merged.length > 0) {
        return { messages: merged, status: 'not_found' };
      }
    }
    return { messages: [], status: 'not_found' };
  }

  let handle;
  let content = '';
  let truncated = false;
  try {
    handle = await open(located.realPath, constants.O_RDONLY | O_NOFOLLOW_FLAG);
    const st = await handle.stat();
    const toRead = Math.min(st.size, maxBytes + 1);
    const buf = Buffer.allocUnsafe(toRead);
    const { bytesRead } = await handle.read(buf, 0, toRead, 0);
    truncated = bytesRead > maxBytes;
    let slice = buf.subarray(0, Math.min(bytesRead, maxBytes));
    if (truncated) {
      const lastNl = slice.lastIndexOf(10);
      if (lastNl >= 0) slice = slice.subarray(0, lastNl);
    }
    content = slice.toString('utf8');
  } catch (err) {
    return { messages: [], status: 'forbidden', error: err instanceof Error ? err.message : String(err) };
  } finally {
    await handle?.close();
  }

  const dagEntries: RawDagEntry[] = [];
  const flatEntries: RawTranscriptMessageLike[] = [];
  let hasAnyUuid = false;
  let corruptLines = 0;

  for (const line of content.split(/\r?\n/)) {
    const trimmed = line.trim();
    if (!trimmed) continue;
    let parsed: Record<string, unknown>;
    try {
      parsed = JSON.parse(trimmed) as Record<string, unknown>;
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
        corruptLines++;
        continue;
      }
    } catch {
      corruptLines++;
      continue;
    }
    const type = typeof parsed.type === 'string' ? parsed.type : '';
    if (typeof parsed.uuid === 'string') {
      if (
        type === 'user' ||
        type === 'assistant' ||
        type === 'progress' ||
        type === 'system' ||
        type === 'attachment'
      ) {
        hasAnyUuid = true;
        dagEntries.push(parsed as unknown as RawDagEntry);
      }
    }
    if (type === 'user' || type === 'assistant') {
      flatEntries.push({
        type,
        parent_tool_use_id: (parsed.parent_tool_use_id as string | null | undefined) ?? null,
        message: parsed.message as { content?: unknown; usage?: unknown } | undefined,
      });
    }
  }

  const rawMsgs: RawTranscriptMessageLike[] = hasAnyUuid
    ? reconstructClaudeTranscriptDag(dagEntries).map((e) => ({
        type: e.type,
        parent_tool_use_id: e.parent_tool_use_id ?? null,
        message: e.message,
      }))
    : flatEntries;

  const simplified = projectLegacyMemory(simplifyTranscriptMessages(rawMsgs));
  let merged = simplified;
  let shellTruncated = false;
  let shellCorruptLines = 0;
  let shellError: string | undefined;
  if (opts.workspaceCwd) {
    const shellRes = await readShellHistoryDetailed(opts.workspaceCwd, shellOpts);
    if (shellRes.status === 'forbidden') {
      return { messages: [], status: 'forbidden', error: shellRes.error };
    }
    if (shellRes.status === 'truncated') {
      shellTruncated = true;
      shellError = shellRes.error;
    }
    if (shellRes.corruptLines && shellRes.corruptLines > 0) {
      shellCorruptLines = shellRes.corruptLines;
      shellError = shellError ?? shellRes.error;
    }
    merged = await mergeShellHistoryMessages(simplified, opts.workspaceCwd, shellOpts);
  }

  const totalCorruptLines = corruptLines + shellCorruptLines;
  if (truncated || shellTruncated) {
    return {
      messages: merged,
      status: 'truncated',
      truncated: true,
      ...(totalCorruptLines > 0 ? { corruptLines: totalCorruptLines } : {}),
      error: truncated ? `Transcript exceeded maxBytes limit (${maxBytes})` : (shellError ?? `Shell history exceeded maxBytes limit (${maxBytes})`),
    };
  }
  if (totalCorruptLines > 0) {
    return {
      messages: merged,
      status: 'corrupt',
      corruptLines: totalCorruptLines,
      error: corruptLines > 0
        ? `${totalCorruptLines} malformed transcript/shell line(s) skipped`
        : (shellError ?? `${totalCorruptLines} malformed shell history line(s) skipped`),
    };
  }
  return { messages: merged, status: 'ok' };
}

/**
 * Compatibility wrapper returning HistoryMessage[] directly.
 */
export async function readLegacyClaudeTranscript(
  sessionId: string,
  opts: LegacyClaudeReadOptions,
): Promise<HistoryMessage[]> {
  const res = await readLegacyClaudeTranscriptDetailed(sessionId, opts);
  return res.messages;
}

/**
 * Explicit controlled migration helper: converts read-only legacy history into Pi session entries
 * preserving text & tool receipts as historical context WITHOUT replaying any historical write operations.
 */
export function convertLegacyMessagesToPiEntries(
  piSessionId: string,
  userId: string,
  history: readonly HistoryMessage[],
  nowIso = new Date().toISOString(),
): PiSessionEntry[] {
  const entries: PiSessionEntry[] = [];
  let prevId = '';
  let seq = 1;

  for (const msg of projectLegacyMemory(history)) {
    const entryId = `mig-${randomUUID().slice(0, 12)}`;
    let payload: unknown;
    if (msg.role === 'assistant') {
      const content: Array<Record<string, unknown>> = [];
      if (msg.thinking) {
        content.push({ type: 'thinking', thinking: msg.thinking });
      }
      if (msg.text) {
        content.push({ type: 'text', text: msg.text });
      }
      if (msg.tools.length > 0) {
        const summary = msg.tools
          .map((t) => `[历史工具回执] ${t.name ?? 'tool'}(${JSON.stringify(t.input ?? {}).slice(0, 300)})`)
          .join('\n');
        content.push({ type: 'text', text: summary });
      }
      if (content.length === 0) continue;
      payload = { role: 'assistant', content, timestamp: Date.parse(nowIso) };
    } else {
      const parts: string[] = [];
      if (msg.text) parts.push(msg.text);
      for (const r of msg.results) {
        parts.push(`[历史工具结果 ${r.tool_use_id ?? ''}${r.is_error ? ' ERROR' : ''}] ${r.preview}`);
      }
      if (parts.length === 0) continue;
      payload = { role: 'user', content: parts.join('\n'), timestamp: Date.parse(nowIso) };
    }

    entries.push({
      session_id: piSessionId,
      user_id: userId,
      entry_id: entryId,
      parent_id: prevId,
      seq: seq++,
      entry_type: 'message',
      payload,
      created_at: nowIso,
    });
    prevId = entryId;
  }
  return entries;
}
