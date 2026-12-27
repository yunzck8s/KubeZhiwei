import http from 'node:http';
import { spawn } from 'node:child_process';
import { seedPlatformPolicy } from './platformPolicy.ts';
import { mkdir } from 'node:fs/promises';
import { homedir } from 'node:os';
import { join, resolve } from 'node:path';
import { warmupBashAstParser } from './bashGuard.js';
import { config, effectiveSettings } from './config.js';
import { createPiHarness } from './harness/pi/piHarness.js';
import type { ChatRequest, ReadSessionMessagesOptions, SessionCommandRequest, SseEvent, SteerMode } from './harness/types.js';
import { authorizeSidecarRequest, createFilesApiHandler, seedSettingsFile } from './filesApi.js';
import { sanitizeUserAnswers } from './interactiveTools.js';
import { stopK8sMcpDaemon, warmupK8sMcpDaemon } from './k8sMcpDaemon.js';
import { createPdfRenderHandler } from './pdfRenderer.js';
import { WorkspaceCheckpointManager } from './plugins/workspace-checkpoints/index.js';
import { createSidecarTurnManager, handleGetSessionMessages } from './sessionBridge.js';
import { extractRequestUserId, getBaseClaudeConfigDir, resolveUserWorkspacePath } from './userConfigDir.js';

const checkpointManager = new WorkspaceCheckpointManager({ workspaceBase: resolve(config.workspaceBase) });
const piHarness = createPiHarness({ checkpointManager });
let isDraining = false;

// 保留与旧版 Go 的记忆设置读写兼容。Pi 的记忆提示由 Go 注入。
async function seedSettings(): Promise<void> {
  try {
    await seedSettingsFile(getBaseClaudeConfigDir());
  } catch (err) {
    console.warn('[memory] auto-memory 设置写入失败（不影响启动）:', err);
  }
}

const claudeConfigDir = getBaseClaudeConfigDir();
const turnManager = createSidecarTurnManager({
  piHarness,
  workspaceBase: resolve(config.workspaceBase),
  claudeConfigDir,
});
const filesApiHandler = createFilesApiHandler({
  workspaceBase: resolve(config.workspaceBase),
  claudeConfigDir,
});
const pdfRenderHandler = createPdfRenderHandler();

function readBody(req: http.IncomingMessage): Promise<string> {
  return new Promise((resolve, reject) => {
    const chunks: Buffer[] = [];
    let size = 0;
    req.on('data', (c: Buffer) => {
      size += c.length;
      if (size > 4 * 1024 * 1024) {
        reject(new Error('body too large'));
        req.destroy();
        return;
      }
      chunks.push(c);
    });
    req.on('end', () => resolve(Buffer.concat(chunks).toString('utf8')));
    req.on('error', reject);
  });
}

function sseWrite(res: http.ServerResponse, e: SseEvent): void {
  res.write(`event: ${e.event}\ndata: ${JSON.stringify(e.data)}\n\n`);
}

const server = http.createServer(async (req, res) => {
  const url = new URL(req.url ?? '/', `http://${req.headers.host ?? 'localhost'}`);

  if (req.method === 'GET' && url.pathname === '/healthz') {
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ ok: true, active_sessions: turnManager.activeSessionCount(), draining: isDraining }));
    return;
  }

  if (req.method === 'GET' && url.pathname === '/readyz') {
    const status = isDraining ? 503 : 200;
    res.writeHead(status, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ ready: !isDraining, draining: isDraining, active_sessions: turnManager.activeSessionCount() }));
    return;
  }

  if (!authorizeSidecarRequest(req, res, config.token)) return;

  if (await filesApiHandler(req, res, url)) return;
  if (await pdfRenderHandler(req, res, url)) return;

  // skill 安装：在运行时 skill 目录下执行任意命令（npx / git clone / curl 等），输出逐行 SSE 回显。
  // 这确实是一个任意命令执行入口，但边际风险接近零：调用方是 Go BFF（共享 token），Go 侧受全局
  // TokenAuth 保护，而 agent 本身在同一容器里就有 Bash 全权限——真正的边界是登录态，不是这里。
  if (req.method === 'POST' && url.pathname === '/skills/install') {
    let body: { command?: string };
    try {
      body = JSON.parse(await readBody(req)) as { command?: string };
    } catch {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid JSON body' }));
      return;
    }
    const command = (body.command ?? '').trim();
    if (!command) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'command 为必填' }));
      return;
    }
    const cwd = join(claudeConfigDir, 'skills');
    await mkdir(cwd, { recursive: true });

    res.writeHead(200, {
      'content-type': 'text/event-stream',
      'cache-control': 'no-cache',
      connection: 'keep-alive',
    });
    res.write(': connected\n\n');
    sseWrite(res, { event: 'line', data: { text: `$ ${command}` } });
    sseWrite(res, { event: 'line', data: { text: `cwd: ${cwd}` } });

    // shell 执行：用户输入的就是一条完整命令行，管道/重定向都要能用，所以走 shell 而非 argv 数组
    const child = spawn(command, { cwd, shell: true, env: { ...process.env, CLAUDE_CONFIG_DIR: claudeConfigDir } });
    // 硬超时（界面可配）：npx 首次拉包可能很慢，但不能无限挂着占资源
    const timeoutMs = effectiveSettings().installTimeoutMs;
    const killTimer = setTimeout(() => {
      sseWrite(res, { event: 'line', data: { text: `[超时 ${Math.round(timeoutMs / 60_000)} 分钟，已终止]` } });
      child.kill('SIGKILL');
    }, timeoutMs);

    const pump = (buf: Buffer) => {
      for (const line of buf.toString('utf8').split(/\r?\n/)) {
        if (line.length > 0) sseWrite(res, { event: 'line', data: { text: line } });
      }
    };
    child.stdout.on('data', pump);
    child.stderr.on('data', pump);
    child.on('error', (err) => {
      clearTimeout(killTimer);
      sseWrite(res, { event: 'done', data: { code: -1, error: String(err) } });
      res.end();
    });
    child.on('close', (code) => {
      clearTimeout(killTimer);
      sseWrite(res, { event: 'done', data: { code: code ?? -1 } });
      res.end();
    });
    req.on('close', () => child.kill('SIGKILL'));
    return;
  }

  if (req.method === 'POST' && url.pathname === '/chat') {
    if (isDraining) {
      res.writeHead(503, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'sidecar is draining' }));
      return;
    }
    let body: ChatRequest;
    try {
      body = JSON.parse(await readBody(req)) as ChatRequest;
    } catch {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid JSON body' }));
      return;
    }
    const isDirectShell = typeof body.message === 'string' && body.message.trimStart().startsWith('!');
    const hasRouter = Boolean(body.llm_router_url?.trim() && body.llm_router_token?.trim());
    const hasCreds = Boolean(body.credentials?.base_url && body.credentials?.api_key && body.credentials?.model);
    if (!body.message || (!isDirectShell && !hasRouter && !hasCreds)) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'message 及凭据（llm_router 或 credentials）为必填' }));
      return;
    }
    // workspace_id 路径穿越防护：只允许字母/数字/连字符（工作区目录为 <WORKSPACE_BASE>/<workspace_id>）
    if (body.workspace_id !== undefined && (typeof body.workspace_id !== 'string' || !/^[a-zA-Z0-9-]+$/.test(body.workspace_id))) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'workspace_id 只能包含字母、数字和连字符' }));
      return;
    }

    const sseHeaders: Record<string, string> = {
      'content-type': 'text/event-stream',
      'cache-control': 'no-cache',
      connection: 'keep-alive',
    };
    if (config.sidecarAdvertiseUrl) {
      sseHeaders['X-Kubea-Sidecar-Url'] = config.sidecarAdvertiseUrl;
    }
    res.writeHead(200, sseHeaders);
    res.write(': connected\n\n');

    const abort = new AbortController();
    const isNamedSession = Boolean(body.session_id?.trim());
    // Anonymous sessions (no session_id) abort on client disconnect to prevent leaked turns.
    // Named sessions (Go agentTurnBroker managed) stay detached on SSE close; explicit DELETE /session/:id stops them.
    res.on('close', () => {
      if (!isNamedSession && !res.writableEnded) {
        abort.abort('client_disconnected');
      }
    });

    await turnManager.runTurn(body, (e) => {
      if (!res.writableEnded) sseWrite(res, e);
    }, abort.signal);
    if (!res.writableEnded) res.end();
    return;
  }

  // POST /session/:id/steer —— 运行中插话纠偏（steer）或排队追问（follow_up）
  if (req.method === 'POST' && url.pathname.startsWith('/session/') && url.pathname.endsWith('/steer')) {
    let id: string;
    try {
      id = decodeURIComponent(url.pathname.slice('/session/'.length, -'/steer'.length));
    } catch {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid session id encoding' }));
      return;
    }
    let body: { message?: string; mode?: string; turn_id?: string; target_task_id?: string };
    try {
      body = JSON.parse(await readBody(req)) as typeof body;
    } catch {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid JSON body' }));
      return;
    }
    if (!body || typeof body !== 'object') {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid JSON body' }));
      return;
    }
    const bodyTurnId = typeof body.turn_id === 'string' ? body.turn_id.trim() : '';
    const queryTurnId = url.searchParams.get('turn_id')?.trim() ?? '';
    if (bodyTurnId && queryTurnId && bodyTurnId !== queryTurnId) {
      res.writeHead(409, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'turn_mismatch' }));
      return;
    }
    const turnId = bodyTurnId || queryTurnId;
    if (!turnId) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'turn_id_required' }));
      return;
    }
    const bodyTargetTaskId = typeof body.target_task_id === 'string' ? body.target_task_id.trim() : '';
    const queryTargetTaskId = url.searchParams.get('target_task_id')?.trim() ?? '';
    if (bodyTargetTaskId && queryTargetTaskId && bodyTargetTaskId !== queryTargetTaskId) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'target_task_id_mismatch' }));
      return;
    }
    const targetTaskId = bodyTargetTaskId || queryTargetTaskId;
    const mode: SteerMode | null = body.mode === 'steer' || body.mode === 'follow_up' ? body.mode : null;
    if (typeof body.message !== 'string' || !body.message.trim() || !mode) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'message 及 mode(steer|follow_up) 为必填' }));
      return;
    }
    let result;
    if (targetTaskId) {
      const activeTurn = turnManager.getActiveTurn(id);
      if (!activeTurn) {
        result = { ok: false, status: 404, error: '无对应的活跃会话' };
      } else if (activeTurn.turnId !== turnId) {
        result = { ok: false, status: 409, error: 'turn_mismatch' };
      } else if (activeTurn.phase !== 'running' || activeTurn.controller.signal.aborted || activeTurn.kind !== 'pi') {
        result = { ok: false, status: 409, error: 'task_not_active' };
      } else {
        result = piHarness.steerSession(id, body.message, mode, turnId, targetTaskId);
      }
    } else {
      result = turnManager.steerSession(id, body.message, mode, turnId);
    }
    res.writeHead(result.status, { 'content-type': 'application/json' });
    res.end(
      JSON.stringify(
        result.ok
          ? { ok: true, ...(result.target_task_id ? { target_task_id: result.target_task_id } : {}) }
          : { error: result.error ?? 'steer failed' },
      ),
    );
    return;
  }

  // DELETE /session/:id —— 终止会话、回收子进程/代理（强制校验 turn_id：缺失返回 400，冲突返回 409 turn_mismatch，不存在返回 404）
  if (req.method === 'DELETE' && url.pathname.startsWith('/session/')) {
    let id: string;
    try {
      id = decodeURIComponent(url.pathname.slice('/session/'.length));
    } catch {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid session id encoding' }));
      return;
    }
    const turnId = url.searchParams.get('turn_id')?.trim() ?? '';
    if (!turnId) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ ok: false, error: 'turn_id_required' }));
      return;
    }
    const result = turnManager.abortSessionDetailed(id, 'API 终止', turnId);
    res.writeHead(result.status, { 'content-type': 'application/json' });
    res.end(JSON.stringify(result.ok ? { ok: true } : { ok: false, error: result.error ?? 'not_found' }));
    return;
  }

  // POST /session/:id/confirm —— 前端工具确认决策回传（允许一次 / 本会话总是允许 / 拒绝 / 提问回答）
  if (req.method === 'POST' && url.pathname.startsWith('/session/') && url.pathname.endsWith('/confirm')) {
    let id: string;
    try {
      id = decodeURIComponent(url.pathname.slice('/session/'.length, -'/confirm'.length));
    } catch {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid session id encoding' }));
      return;
    }
    let body: { tool_use_id?: string; turn_id?: string; decision?: string; reason?: string; answers?: unknown };
    try {
      body = JSON.parse(await readBody(req)) as typeof body;
    } catch {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid JSON body' }));
      return;
    }
    const decision = body.decision;
    if (!body.tool_use_id || (decision !== 'allow' && decision !== 'allow_always' && decision !== 'deny')) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'tool_use_id / decision(allow|allow_always|deny) 为必填' }));
      return;
    }
    const bodyTurnId = typeof body.turn_id === 'string' ? body.turn_id.trim() : '';
    const queryTurnId = url.searchParams.get('turn_id')?.trim() ?? '';
    if (bodyTurnId && queryTurnId && bodyTurnId !== queryTurnId) {
      res.writeHead(409, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'turn_mismatch' }));
      return;
    }
    const turnId = bodyTurnId || queryTurnId;
    if (!turnId) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'turn_id_required' }));
      return;
    }
    const result = turnManager.settleConfirmDetailed(id, {
      tool_use_id: body.tool_use_id,
      turn_id: turnId,
      decision,
      reason: typeof body.reason === 'string' ? body.reason : undefined,
      answers: sanitizeUserAnswers(body.answers),
    });
    res.writeHead(result.status, { 'content-type': 'application/json' });
    res.end(JSON.stringify(result.ok ? { ok: true } : { error: result.error ?? '无对应的挂起确认（可能已超时或会话已结束）' }));
    return;
  }

  // POST /session/:id/command —— 显式执行 P1 Slash 命令（/context, /cost, /tools, /compact），受 SIDECAR_TOKEN 保护
  if (req.method === 'POST' && url.pathname.startsWith('/session/') && url.pathname.endsWith('/command')) {
    let id: string;
    try {
      id = decodeURIComponent(url.pathname.slice('/session/'.length, -'/command'.length));
    } catch {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ ok: false, error: 'invalid session id encoding' }));
      return;
    }
    let body: SessionCommandRequest;
    try {
      body = JSON.parse(await readBody(req)) as SessionCommandRequest;
    } catch {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ ok: false, error: 'invalid JSON body' }));
      return;
    }
    const rawCmd = typeof body?.command === 'string' ? body.command.trim() : '';
    if (!rawCmd) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ ok: false, error: 'command 为必填' }));
      return;
    }
    const ac = new AbortController();
    res.once('close', () => {
      if (!res.writableEnded) ac.abort('client_disconnected');
    });
    if (!piHarness.executeCommand) {
      res.writeHead(501, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ ok: false, error: 'command execution not supported' }));
      return;
    }
    const result = await piHarness.executeCommand(id, body, ac.signal);
    res.writeHead(result.status, { 'content-type': 'application/json' });
    res.end(JSON.stringify(result));
    return;
  }

  // GET /session/:id/replay?turn_id=&after_seq= —— P3-3 受 SIDECAR_TOKEN 保护的回合 SSE 事件回放接口
  if (req.method === 'GET' && url.pathname.startsWith('/session/') && url.pathname.endsWith('/replay')) {
    let id: string;
    try {
      id = decodeURIComponent(url.pathname.slice('/session/'.length, -'/replay'.length));
    } catch {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid session id encoding' }));
      return;
    }
    const turnId = url.searchParams.get('turn_id')?.trim() ?? '';
    if (!turnId) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'turn_id_required' }));
      return;
    }
    const rawAfter = url.searchParams.get('after_seq');
    const afterSeq = rawAfter === null || rawAfter === '' ? 0 : Number(rawAfter);
    if (!Number.isFinite(afterSeq) || afterSeq < 0) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid after_seq' }));
      return;
    }
    const generation = Number(req.headers['x-kubea-lease-generation']);
    const replay = piHarness.getReplayEvents?.(id, turnId, afterSeq, generation) ?? null;
    if (!replay) {
      res.writeHead(404, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'replay_not_found' }));
      return;
    }
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify(replay));
    return;
  }

  // POST /session/:id/checkpoints/{snapshot,diff,restore} —— P3-5 工作区外置文件检查点接口（受 SIDECAR_TOKEN 保护）
  if (
    req.method === 'POST' &&
    url.pathname.startsWith('/session/') &&
    (url.pathname.endsWith('/checkpoints/snapshot') ||
      url.pathname.endsWith('/checkpoints/diff') ||
      url.pathname.endsWith('/checkpoints/restore'))
  ) {
    const suffix = url.pathname.endsWith('/checkpoints/snapshot')
      ? '/checkpoints/snapshot'
      : url.pathname.endsWith('/checkpoints/diff')
        ? '/checkpoints/diff'
        : '/checkpoints/restore';
    let id: string;
    try {
      id = decodeURIComponent(url.pathname.slice('/session/'.length, -suffix.length));
    } catch {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid session id encoding' }));
      return;
    }
    let body: Record<string, unknown>;
    try {
      body = JSON.parse(await readBody(req)) as Record<string, unknown>;
    } catch {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid JSON body' }));
      return;
    }
    const workspaceId = (typeof body.workspace_id === 'string' ? body.workspace_id.trim() : '') || (url.searchParams.get('workspace_id')?.trim() ?? '');
    const userId =
      (typeof body.user_id === 'string' ? body.user_id.trim() : '') ||
      (typeof body.owner_user_id === 'string' ? body.owner_user_id.trim() : '') ||
      extractRequestUserId(req, url);
    if (!workspaceId || !/^[a-zA-Z0-9-]+$/.test(workspaceId)) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'invalid or missing workspace_id' }));
      return;
    }
    let workspaceCwd: string;
    try {
      workspaceCwd = resolveUserWorkspacePath(resolve(config.workspaceBase), workspaceId, userId, { allowLegacyRoot: false });
    } catch (err) {
      res.writeHead(403, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: err instanceof Error ? err.message : String(err) }));
      return;
    }
    if (suffix === '/checkpoints/snapshot') {
      try {
        const checkpoint = await checkpointManager.createManualSnapshot({
          sessionId: id,
          ownerUserId: userId,
          workspaceCwd,
          entryId: typeof body.entry_id === 'string' ? body.entry_id.trim() : undefined,
          sourceTool: typeof body.source_tool === 'string' && body.source_tool.trim() ? body.source_tool.trim() : 'manual_checkpoint',
        });
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ ok: true, ...checkpoint, checkpoint }));
      } catch (err) {
        res.writeHead(500, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ ok: false, error: err instanceof Error ? err.message : String(err) }));
      }
      return;
    }
    const checkpointId = typeof body.checkpoint_id === 'string' ? body.checkpoint_id.trim() : '';
    if (!checkpointId) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ ok: false, error: 'checkpoint_id 为必填' }));
      return;
    }
    const mode = body.mode === 'after' ? 'after' : 'before';
    const paths = Array.isArray(body.paths) ? body.paths.filter((p): p is string => typeof p === 'string' && Boolean(p.trim())) : undefined;
    if (suffix === '/checkpoints/diff') {
      try {
        const diffRes = await checkpointManager.diffCheckpoint({ sessionId: id, checkpointId, workspaceCwd, mode, paths });
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify(diffRes));
      } catch (err) {
        const msg = err instanceof Error ? err.message : String(err);
        res.writeHead(msg.includes('not found') ? 404 : 400, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ error: msg }));
      }
      return;
    }
    if (body.confirm !== true && !(body.confirm !== false && body.take_pre_restore_snapshot === true)) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ ok: false, error: 'confirm_required', external_ops_not_rolled_back: true }));
      return;
    }
    const expectedHashes =
      body.expected_hashes && typeof body.expected_hashes === 'object' && !Array.isArray(body.expected_hashes)
        ? (body.expected_hashes as Record<string, string | null>)
        : undefined;
    const restoreRes = await checkpointManager.restoreCheckpoint({
      sessionId: id,
      checkpointId,
      workspaceCwd,
      ownerUserId: userId,
      expectedHashes,
      paths,
      mode,
      hasActiveModifyingTurn: () => Boolean(turnManager.getActiveTurn(id) || piHarness.hasActiveTurn?.(id)),
    });
    res.writeHead(restoreRes.status, { 'content-type': 'application/json' });
    res.end(JSON.stringify(restoreRes));
    return;
  }

  // GET /session/:id/messages —— 读取会话历史（按 pi: 前缀路由至 Pi 或纯 TS legacyClaudeReader）
  if (req.method === 'GET' && url.pathname.startsWith('/session/') && url.pathname.endsWith('/messages')) {
    const activeLeaf = url.searchParams.get('active_leaf_entry_id')?.trim() || undefined;
    const branchedParam = url.searchParams.get('branched') === '1' || url.searchParams.get('branched') === 'true';
    const effectiveHarness = activeLeaf || branchedParam
      ? {
          ...piHarness,
          readSessionMessagesDetailed: (sid: string, readOpts: ReadSessionMessagesOptions) =>
            piHarness.readSessionMessagesDetailed(sid, {
              ...readOpts,
              ...(activeLeaf ? { activeLeafEntryId: activeLeaf } : {}),
              ...(branchedParam ? { branched: true } : {}),
            }),
        }
      : piHarness;
    await handleGetSessionMessages(req, res, url, {
      token: config.token,
      workspaceBase: resolve(config.workspaceBase),
      claudeConfigDir,
      piHarness: effectiveHarness,
    });
    return;
  }

  res.writeHead(404, { 'content-type': 'application/json' });
  res.end(JSON.stringify({ error: 'not found' }));
});

await seedPlatformPolicy(claudeConfigDir).catch(() => console.warn('[memory] 平台规范初始化失败，请管理员核对文件权限'));
await seedSettings();
warmupBashAstParser();
void warmupK8sMcpDaemon({
  enabled: config.k8sMcpEnabled,
  access: config.k8sMcpAccess,
  kubeconfigPath: config.kubeconfigPath,
});
const DRAIN_TIMEOUT_MS = Number(process.env.SIDECAR_DRAIN_TIMEOUT_MS ?? 30_000);
const shutdown = () => {
  if (isDraining) return;
  isDraining = true;
  console.log(`[drain] 收到停机信号，停止接新回合，等待 ${turnManager.activeSessionCount()} 个活跃会话排空落库`);
  const deadline = Date.now() + DRAIN_TIMEOUT_MS;
  void (async () => {
    const drainRes = await piHarness.drainAndFlush?.(DRAIN_TIMEOUT_MS).catch((err) => {
      console.warn('[drain] drainAndFlush failed:', err);
      return { drained: false, flushed: 0, failed: 1, timedOut: false };
    });
    if (drainRes && !drainRes.drained) {
      console.warn(`[drain] 排空未完全成功 (flushed=${drainRes.flushed}, failed=${drainRes.failed}, timedOut=${drainRes.timedOut})`);
    }
    while (turnManager.activeSessionCount() > 0 && Date.now() < deadline) {
      await new Promise((r) => setTimeout(r, 100));
    }
    await stopK8sMcpDaemon().catch(() => {});
    server.close(() => process.exit(drainRes && !drainRes.drained ? 1 : 0));
  })();
};
process.once('SIGINT', shutdown);
process.once('SIGTERM', shutdown);
server.listen(config.port, () => {
  console.log(`kubea-agent-sidecar listening on :${config.port} (mcp: ${config.kubeaMcpUrl})`);
});
