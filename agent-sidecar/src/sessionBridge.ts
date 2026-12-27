import type http from 'node:http';
import { resolve } from 'node:path';
import { runDirectShellTurn, type DirectShellOptions } from './directShell.ts';
import { hasValidBearerToken } from './filesApi.ts';
import { readLegacyClaudeTranscriptDetailed } from './harness/pi/legacyClaudeReader.ts';
import { isPiSessionId, type AgentHarnessEngine, type ChatRequest, type SessionMessagesReadResult, type SseEmitter } from './harness/types.ts';
import { createTurnManager, type TurnManager } from './turnManager.ts';
import {
  extractRequestUserId,
  resolveUserClaudeConfigDir,
  resolveUserWorkspacePath,
} from './userConfigDir.ts';

export interface SidecarTurnBridgeOptions {
  piHarness: AgentHarnessEngine;
  workspaceBase: string;
  claudeConfigDir: string;
  directShellRunner?: (
    req: ChatRequest,
    emit: SseEmitter,
    signal: AbortSignal,
    opts?: DirectShellOptions,
  ) => Promise<void>;
  getSettings?: () => { maxConcurrentSessions: number; piDisabled: boolean };
}

/**
 * Create the process-level TurnManager unifying Pi turns and DirectShell (`!`) turns
 * under one atomic shared concurrency cap and fail-closed readonly guard before `init`.
 */
export function createSidecarTurnManager(opts: SidecarTurnBridgeOptions): TurnManager {
  const workspaceBase = resolve(opts.workspaceBase);
  const runShell = opts.directShellRunner ?? runDirectShellTurn;
  return createTurnManager({
    runPiTurn: (req, emit, signal) => opts.piHarness.runTurn(req, emit, signal),
    runDirectShellTurn: async (req, emit, signal) => {
      // Reserve the slot synchronously, then let an immediate stop win before shell init.
      await Promise.resolve();
      if (signal.aborted) {
        emit({ event: 'error', data: { code: 'aborted', message: '操作已取消' } });
        return;
      }
      const effectiveUserId = req.user_id?.trim() || req.execution_scope?.user_id?.trim() || undefined;
      let workspaceCwd = '';
      if (req.workspace_id) {
        try {
          workspaceCwd = resolveUserWorkspacePath(workspaceBase, req.workspace_id, effectiveUserId, {
            allowLegacyRoot: false,
          });
        } catch (err) {
          emit({
            event: 'error',
            data: {
              code: 'invalid_workspace',
              message: err instanceof Error ? err.message : String(err),
            },
          });
          return;
        }
      }
      const userCfgDir = resolveUserClaudeConfigDir(opts.claudeConfigDir, effectiveUserId);
      await runShell(req, emit, signal, {
        workspaceCwd,
        workspaceBase,
        claudeConfigDir: userCfgDir,
      });
    },
    abortPiSession: (sessionId, reason, turnId) => opts.piHarness.abortSession(sessionId, reason, turnId),
    settlePiConfirm: (sessionId, body) => opts.piHarness.settleConfirm(sessionId, body),
    steerPiSession: (sessionId, message, mode, turnId) =>
      opts.piHarness.steerSession(sessionId, message, mode, turnId),
    getSettings: opts.getSettings,
  });
}

export interface SessionMessagesRouteOptions {
  token: string;
  workspaceBase: string;
  claudeConfigDir: string;
  piHarness: AgentHarnessEngine;
  legacyMaxBytes?: number;
}

/**
 * Format LegacyClaudeReadResult with both camelCase and snake_case metadata keys so Go BFF
 * (`service.ExtractSessionMessagesMeta`) reliably propagates `history_error` and `messages_truncated`.
 */
export function formatSessionMessagesResponse(result: SessionMessagesReadResult): Record<string, unknown> {
  const body: Record<string, unknown> = {
    messages: result.messages,
    status: result.status,
  };
  if (result.error) {
    body.error = result.error;
    body.history_error = result.error;
  }
  if (result.truncated) {
    body.truncated = true;
    body.messages_truncated = true;
  }
  if (result.corruptLines !== undefined && result.corruptLines > 0) {
    body.corruptLines = result.corruptLines;
    body.corrupt_lines = result.corruptLines;
  }
  if (result.recoveredTrailingLine) {
    body.recoveredTrailingLine = true;
    body.recovered_trailing_line = true;
  }
  return body;
}

/**
 * Handle `GET /session/:id/messages`:
 * - Strictly requires a verified Bearer token for `allow_legacy_root=1` (no loopback bypass).
 * - Always passes explicit `{ allowLegacyRoot }` to `resolveUserWorkspacePath`.
 * - Routes non-`pi:` sessions to pure-TS `readLegacyClaudeTranscriptDetailed`.
 */
export async function handleGetSessionMessages(
  req: http.IncomingMessage,
  res: http.ServerResponse,
  url: URL,
  opts: SessionMessagesRouteOptions,
): Promise<void> {
  let id: string;
  try {
    id = decodeURIComponent(url.pathname.slice('/session/'.length, -'/messages'.length));
  } catch {
    res.writeHead(400, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ messages: [], status: 'forbidden', error: 'invalid session id encoding' }));
    return;
  }

  const workspaceId = url.searchParams.get('workspace_id') ?? '';
  const userId = extractRequestUserId(req, url);
  if (userId?.includes('\0')) {
    res.writeHead(400, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ error: 'invalid user_id' }));
    return;
  }

  const rawAllowLegacyRoot = url.searchParams.get('allow_legacy_root') === '1';
  const bearerOk = hasValidBearerToken(req, opts.token);
  if (rawAllowLegacyRoot && !bearerOk) {
    const msg = 'allow_legacy_root requires verified internal bearer token';
    res.writeHead(403, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ messages: [], status: 'forbidden', error: msg, history_error: msg }));
    return;
  }
  const allowLegacyRoot = rawAllowLegacyRoot && bearerOk;

  const validWorkspace = /^[a-zA-Z0-9-]+$/.test(workspaceId);
  const workspaceBase = resolve(opts.workspaceBase);
  let workspaceCwd = '';
  if (validWorkspace) {
    try {
      workspaceCwd = resolveUserWorkspacePath(workspaceBase, workspaceId, userId, { allowLegacyRoot });
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      res.writeHead(403, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ messages: [], status: 'forbidden', error: msg, history_error: msg }));
      return;
    }
  }

  if (!isPiSessionId(id)) {
    const result = await readLegacyClaudeTranscriptDetailed(id, {
      baseClaudeConfigDir: opts.claudeConfigDir,
      userId,
      workspaceCwd,
      workspaceId: validWorkspace ? workspaceId : undefined,
      workspaceBase,
      allowLegacyRoot,
      maxBytes: opts.legacyMaxBytes,
    });
    const status = result.status === 'forbidden' ? 403 : 200;
    res.writeHead(status, { 'content-type': 'application/json' });
    res.end(JSON.stringify(formatSessionMessagesResponse(result)));
    return;
  }

  const userCfgDir = resolveUserClaudeConfigDir(opts.claudeConfigDir, userId);
  try {
    const result = await opts.piHarness.readSessionMessagesDetailed(id, {
      claudeConfigDir: userCfgDir,
      baseClaudeConfigDir: opts.claudeConfigDir,
      workspaceCwd,
      workspaceId: validWorkspace ? workspaceId : undefined,
      workspaceBase,
      userId,
      allowLegacyRoot: false,
    });
    const httpStatus =
      result.status === 'not_found'
        ? 404
        : result.status === 'forbidden'
          ? 403
          : result.status === 'error'
            ? 500
            : 200;
    res.writeHead(httpStatus, { 'content-type': 'application/json' });
    res.end(JSON.stringify(formatSessionMessagesResponse(result)));
  } catch (err) {
    const msg = '会话历史读取失败: ' + (err instanceof Error ? err.message : String(err));
    res.writeHead(500, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ messages: [], status: 'error', error: msg, history_error: msg }));
  }
}
