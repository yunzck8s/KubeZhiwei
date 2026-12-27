import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { mkdtempSync, mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import http from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import type { BeforeToolCallContext } from '@earendil-works/pi-agent-core';
import {
  DEFAULT_READONLY_DIAGNOSTIC_MCP_TOOLS,
  buildScopedSystemPrompt,
  checkScopedToolDecision,
  checkScopedToolUse,
  filterMcpAllowedTools,
  isScopedRestricted,
  shouldEnableKubernetesMcp,
} from '../src/chatScope.ts';
import { applyRuntimeOverrides, effectiveSettings, resetRuntimeOverridesForTest } from '../src/config.ts';
import { createFilesApiHandler, seedSettingsFile } from '../src/filesApi.ts';
import { buildTurnAllowedK8sToolSet, buildTurnAllowedKubeaToolSet } from '../src/harness/pi/mcpBridge.ts';
import { buildPiModel } from '../src/harness/pi/models.ts';
import {
  createPermissionGate,
  type PendingApprovedDecision,
  type PendingPiConfirm,
} from '../src/harness/pi/permissionGate.ts';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import {
  createLocalSessionStore,
  createRemoteSessionStore,
  createSessionStore,
  type PiSessionEntry,
} from '../src/harness/pi/sessionStore.ts';
import { createSubagentTool } from '../src/harness/pi/subagentTool.ts';
import type { SseEvent } from '../src/harness/types.ts';
import { checkToolPathScope } from '../src/interactiveTools.ts';
import { createSidecarTurnManager, handleGetSessionMessages } from '../src/sessionBridge.ts';
import { createTurnManager } from '../src/turnManager.ts';

function deferred() {
  let resolve!: () => void;
  const promise = new Promise<void>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

function makeCtx(id: string, name: string, args: Record<string, unknown>): BeforeToolCallContext {
  return { toolCall: { type: 'toolCall', id, name, arguments: args }, args } as unknown as BeforeToolCallContext;
}

function makeMockAssistantMsg(content: AssistantMessage['content']): AssistantMessage {
  return {
    role: 'assistant',
    content,
    api: 'anthropic-messages',
    provider: 'anthropic',
    model: 'claude-haiku-4-5',
    usage: {
      input: 1,
      output: 1,
      cacheRead: 0,
      cacheWrite: 0,
      totalTokens: 2,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    stopReason: content.some((c) => c.type === 'toolCall') ? 'toolUse' : 'stop',
    timestamp: Date.now(),
  };
}

function makeFakeStream(msg: AssistantMessage) {
  const s = createAssistantMessageEventStream();
  queueMicrotask(() => {
    s.push({ type: 'start', partial: msg });
    s.push({ type: 'done', reason: msg.stopReason === 'toolUse' ? 'toolUse' : 'stop', message: msg });
    s.end();
  });
  return s;
}

test('R2-CR-01: turnManager, sessionBridge, and piHarness strictly reject missing turn_id with 400 and never disrupt Turn B', async () => {
  const holdB = deferred();
  let aborted = false;
  let confirmed = false;
  let steered = false;
  let legacyAbortCalls = 0;
  let legacyConfirmCalls = 0;

  const tm = createTurnManager({
    runPiTurn: async (_req, _emit, signal) => {
      signal.addEventListener('abort', () => {
        aborted = true;
      }, { once: true });
      await holdB.promise;
    },
    runDirectShellTurn: async () => {},
    abortPiSession: (_sid, _reason, tid) => {
      if (!tid) legacyAbortCalls++;
      return true;
    },
    settlePiConfirm: (_sid, body) => {
      if (!body.turn_id) legacyConfirmCalls++;
      confirmed = true;
      return true;
    },
    steerPiSession: (_sid, _msg, _mode, tid) => {
      if (!tid) return { ok: false, status: 400, error: 'turn_id_required' };
      steered = true;
      return { ok: true, status: 200 };
    },
    getSettings: () => ({ maxConcurrentSessions: 2, piDisabled: false }),
  });

  // Idle session without turn_id MUST return 400, NEVER fall back to legacy callbacks
  assert.deepEqual(tm.abortSessionDetailed('idle', 'stop'), { ok: false, status: 400, error: 'turn_id_required' });
  assert.deepEqual(tm.abortSessionDetailed('idle', 'stop', '   '), { ok: false, status: 400, error: 'turn_id_required' });
  assert.deepEqual(
    tm.settleConfirmDetailed('idle', { tool_use_id: 'tc-1', decision: 'allow' }),
    { ok: false, status: 400, error: 'turn_id_required' },
  );
  assert.deepEqual(tm.steerSession('idle', 'hi', 'steer'), { ok: false, status: 400, error: 'turn_id_required' });
  assert.equal(legacyAbortCalls, 0);
  assert.equal(legacyConfirmCalls, 0);

  // Active Turn B stays intact across missing turn_id confirm/steer/follow_up/abort
  const turnB = tm.runTurn(
    { session_id: 's-r2', turn_id: 'turn-B', message: 'working' },
    () => {},
    new AbortController().signal,
  );
  assert.deepEqual(tm.abortSessionDetailed('s-r2', 'stop'), { ok: false, status: 400, error: 'turn_id_required' });
  assert.deepEqual(
    tm.settleConfirmDetailed('s-r2', { tool_use_id: 'tc-1', decision: 'allow' }),
    { ok: false, status: 400, error: 'turn_id_required' },
  );
  assert.deepEqual(tm.steerSession('s-r2', 'hi', 'steer'), { ok: false, status: 400, error: 'turn_id_required' });
  assert.deepEqual(tm.steerSession('s-r2', 'hi', 'follow_up'), { ok: false, status: 400, error: 'turn_id_required' });
  assert.equal(aborted, false);
  assert.equal(confirmed, false);
  assert.equal(steered, false);

  // Matching Turn B works
  assert.deepEqual(
    tm.settleConfirmDetailed('s-r2', { tool_use_id: 'tc-1', turn_id: 'turn-B', decision: 'allow' }),
    { ok: true, status: 200 },
  );
  assert.deepEqual(tm.steerSession('s-r2', 'hi', 'steer', 'turn-B'), { ok: true, status: 200 });
  assert.deepEqual(tm.abortSessionDetailed('s-r2', 'stop', 'turn-B'), { ok: true, status: 200 });
  assert.equal(aborted, true);
  assert.equal(confirmed, true);
  assert.equal(steered, true);
  holdB.resolve();
  await turnB;

  // Check strict turn identity on the HTTP bridge before any turn exists.
  const bridge = createSidecarTurnManager({ piHarness: createPiHarness(), workspaceBase: tmpdir(), claudeConfigDir: tmpdir() });
  assert.deepEqual(bridge.abortSessionDetailed('s', 'stop'), { ok: false, status: 400, error: 'turn_id_required' });
  assert.deepEqual(
    bridge.settleConfirmDetailed('s', { tool_use_id: 'tc', decision: 'allow' }),
    { ok: false, status: 400, error: 'turn_id_required' },
  );
  assert.deepEqual(bridge.steerSession('s', 'hi', 'steer'), { ok: false, status: 400, error: 'turn_id_required' });

  // PiHarness rejects empty turn_id directly
  const pi = createPiHarness({
    sessionStore: { mode: 'remote', listEntries: async () => [], appendEntries: async () => 0 },
    resolveK8sMcp: async () => null,
    mcpBridge: {
      prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
      clearCache: () => {},
      cachedEntryCount: () => 0,
    },
    streamFnFactory: () => () => makeFakeStream(makeMockAssistantMsg([{ type: 'text', text: 'ok' }])),
  });
  assert.equal(pi.abortSession('x', 'stop'), false);
  assert.equal(pi.settleConfirm('x', { tool_use_id: 'tc', decision: 'allow' }), false);
  assert.deepEqual(pi.steerSession('x', 'hi', 'steer'), { ok: false, status: 400, error: 'turn_id_required' });
});

test('R2-CR-01: HTTP control routes (/steer, /confirm, DELETE /session/:id) return 400 turn_id_required when missing', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'kubea-r3-http-'));
  const port = 19200 + Math.floor(Math.random() * 500);
  const child = spawn(process.execPath, ['--import', 'tsx', 'src/index.ts'], {
    cwd: join(import.meta.dirname, '..'),
    env: {
      ...process.env,
      PORT: String(port),
      SIDECAR_TOKEN: 'r3-tok',
      WORKSPACE_BASE: join(dir, 'ws'),
      CLAUDE_CONFIG_DIR: join(dir, 'claude'),
      PI_SESSIONS_BASE: join(dir, 'pi'),
      K8S_MCP_ENABLED: 'false',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  try {
    await new Promise<void>((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error('sidecar startup timeout')), 10_000);
      child.stdout.on('data', (chunk: Buffer) => {
        if (chunk.toString('utf8').includes('listening')) {
          clearTimeout(timer);
          resolve();
        }
      });
      child.once('exit', (code) => {
        clearTimeout(timer);
        reject(new Error(`sidecar exited early (${code})`));
      });
    });

    const headers = { authorization: 'Bearer r3-tok', 'content-type': 'application/json' };
    const base = `http://127.0.0.1:${port}`;

    for (const mode of ['steer', 'follow_up'] as const) {
      const res = await fetch(`${base}/session/s-1/steer`, {
        method: 'POST',
        headers,
        body: JSON.stringify({ message: 'hi', mode }),
      });
      assert.equal(res.status, 400);
      assert.deepEqual(await res.json(), { error: 'turn_id_required' });
    }

    const delRes = await fetch(`${base}/session/s-1`, { method: 'DELETE', headers });
    assert.equal(delRes.status, 400);
    assert.deepEqual(await delRes.json(), { ok: false, error: 'turn_id_required' });

    const confirmRes = await fetch(`${base}/session/s-1/confirm`, {
      method: 'POST',
      headers,
      body: JSON.stringify({ tool_use_id: 'tc-1', decision: 'allow' }),
    });
    assert.equal(confirmRes.status, 400);
    assert.deepEqual(await confirmRes.json(), { error: 'turn_id_required' });

    // Query/body mismatch stays 409 turn_mismatch
    const mismatchRes = await fetch(`${base}/session/s-1/confirm?turn_id=turn-Q`, {
      method: 'POST',
      headers,
      body: JSON.stringify({ tool_use_id: 'tc-1', turn_id: 'turn-B', decision: 'allow' }),
    });
    assert.equal(mismatchRes.status, 409);
    assert.deepEqual(await mismatchRes.json(), { error: 'turn_mismatch' });
  } finally {
    child.kill('SIGTERM');
    await new Promise<void>((r) => child.once('exit', () => r()));
    rmSync(dir, { recursive: true, force: true });
  }
});

test('R2-H-03: monotonic settings_version in config.ts, strict filesApi settings-toggles, and safe seedSettingsFile', async () => {
  resetRuntimeOverridesForTest();
  try {
    applyRuntimeOverrides({ settings_version: 2, pi_disabled: true, max_retries: 4 });
    assert.equal(effectiveSettings().piDisabled, true);
    assert.equal(effectiveSettings().maxRetries, 4);

    // Stale v1 snapshot ignored completely
    applyRuntimeOverrides({ settings_version: 1, pi_disabled: false, max_retries: 1 });
    assert.equal(effectiveSettings().piDisabled, true);
    assert.equal(effectiveSettings().maxRetries, 4);

    // Same-version or unversioned false cannot clear breaker armed at v2
    applyRuntimeOverrides({ settings_version: 2, pi_disabled: false });
    assert.equal(effectiveSettings().piDisabled, true);
    applyRuntimeOverrides({ pi_disabled: false });
    assert.equal(effectiveSettings().piDisabled, true);

    // Strictly newer v3 false clears breaker
    applyRuntimeOverrides({ settings_version: 3, pi_disabled: false });
    assert.equal(effectiveSettings().piDisabled, false);
  } finally {
    resetRuntimeOverridesForTest();
  }

  const root = mkdtempSync(join(tmpdir(), 'kubea-r3-files-'));
  const claudeDir = join(root, 'claude');
  const wsDir = join(root, 'ws');
  mkdirSync(claudeDir, { recursive: true });
  mkdirSync(wsDir, { recursive: true });

  const handler = createFilesApiHandler({ workspaceBase: wsDir, claudeConfigDir: claudeDir });
  const srv = http.createServer(async (req, res) => {
    const url = new URL(req.url ?? '/', 'http://127.0.0.1');
    if (!(await handler(req, res, url))) {
      res.writeHead(404);
      res.end();
    }
  });
  await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
  const baseUrl = `http://127.0.0.1:${(srv.address() as { port: number }).port}`;

  try {
    // 1. Missing settings.json -> exists: false
    const missing = await (await fetch(`${baseUrl}/internal/memory/settings-toggles`)).json() as Record<string, unknown>;
    assert.equal(missing.exists, false);
    assert.equal(missing.auto_memory_enabled, true);
    assert.equal(missing.auto_dream_enabled, false);

    // 2. seedSettingsFile leaves corrupt JSON untouched
    const settingsPath = join(claudeDir, 'settings.json');
    writeFileSync(settingsPath, '{corrupt', 'utf8');
    await seedSettingsFile(claudeDir);
    assert.equal(readFileSync(settingsPath, 'utf8'), '{corrupt');

    // 3. GET settings-toggles -> 422 on corrupt JSON, summary surfaces settings_toggles_error
    const corruptGet = await fetch(`${baseUrl}/internal/memory/settings-toggles`);
    assert.equal(corruptGet.status, 422);
    const corruptPut = await fetch(`${baseUrl}/internal/memory/settings-toggles`, {
      method: 'PUT',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ auto_memory_enabled: false }),
    });
    assert.equal(corruptPut.status, 422);
    const corruptSum = await (await fetch(`${baseUrl}/internal/memory/summary`)).json() as Record<string, unknown>;
    assert.equal(corruptSum.settings_toggles, null);
    assert.ok(typeof corruptSum.settings_toggles_error === 'string' && corruptSum.settings_toggles_error.length > 0);

    // 4. Dangling symlink (junction on win32 requires no admin) -> 500 fail closed
    rmSync(settingsPath, { force: true });
    if (process.platform === 'win32') {
      const danglingTarget = join(root, 'dangling-settings-dir');
      mkdirSync(danglingTarget, { recursive: true });
      symlinkSync(danglingTarget, settingsPath, 'junction');
      rmSync(danglingTarget, { recursive: true, force: true });
    } else {
      symlinkSync(join(root, 'does-not-exist.json'), settingsPath);
    }
    assert.equal((await fetch(`${baseUrl}/internal/memory/settings-toggles`)).status, 500);
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/memory/settings-toggles`, {
          method: 'PUT',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ auto_memory_enabled: false }),
        })
      ).status,
      500,
    );

    // 5. Monotonic settings_version preserves unknown keys and rejects stale writes with 409
    rmSync(settingsPath, { force: true });
    writeFileSync(settingsPath, JSON.stringify({ customKey: 'keep-me' }), 'utf8');
    const v2 = await fetch(`${baseUrl}/internal/memory/settings-toggles`, {
      method: 'PUT',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ auto_dream_enabled: true, settings_version: 2 }),
    });
    assert.equal(v2.status, 200);
    const v1 = await fetch(`${baseUrl}/internal/memory/settings-toggles`, {
      method: 'PUT',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ auto_dream_enabled: false, settings_version: 1 }),
    });
    assert.equal(v1.status, 409);
    const after = JSON.parse(readFileSync(settingsPath, 'utf8')) as Record<string, unknown>;
    assert.equal(after.customKey, 'keep-me');
    assert.equal(after.autoDreamEnabled, true);
    assert.equal(after._kubea_settings_version, 2);
  } finally {
    await new Promise<void>((r) => srv.close(() => r()));
    rmSync(root, { recursive: true, force: true });
  }
});

test('R2-H-05: composite audit keys isolate parent Agent(call_1) from subagent get_events(call_1) and avoid multi-turn reuse collision', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'kubea-r3-audit-'));
  try {
    const audits: Array<Record<string, unknown>> = [];
    const pendingApprovedDecisions = new Map<string, PendingApprovedDecision>();
    const gate = createPermissionGate({
      sessionId: 's-comp',
      turnId: 't-comp',
      sdkSessionId: 'pi:comp',
      requestedPermissionMode: 'auto',
      scope: { is_super_admin: true, allow_platform_shell: true },
      workspaceCwd: join(dir, 'ws'),
      claudeConfigDir: join(dir, 'claude'),
      allowedAgents: { 'k8s-inspector': {} },
      confirmTimeoutMs: 5000,
      alwaysAllowTools: new Set(),
      pendingConfirms: new Map<string, PendingPiConfirm>(),
      confirmedInputs: new Map(),
      auditedToolCallIds: new Set(),
      pendingApprovedDecisions,
      emit: () => {},
      postAudit: (fields) => audits.push(fields),
    });

    // Parent Agent staged under bare key `call_1`
    const block = await gate.beforeToolCall(
      makeCtx('call_1', 'Agent', { subagent_type: 'k8s-inspector', prompt: 'check' }),
    );
    assert.equal(block, undefined);
    assert.equal(gate.hasPendingDecision('call_1'), true);
    assert.equal(gate.hasPendingDecision('call_1', 'call_1'), false);

    // Subagent tool with SAME raw ID `call_1` finishes FIRST -> must NOT clobber parent `call_1`
    gate.finalizeExecutedCall('call_1', 'mcp__kubea__get_events', { namespace: 'default' }, {
      isError: false,
      durationMs: 12,
      parentToolUseId: 'call_1',
    });
    assert.equal(gate.hasPendingDecision('call_1'), true);

    // Subagent cancelBeforeExecution with SAME raw ID `call_1` must NOT delete parent `call_1`
    gate.cancelBeforeExecution('call_1', 'mcp__kubea__get_events', {}, 'call_1');
    assert.equal(gate.hasPendingDecision('call_1'), true);

    // Parent Agent finishes
    gate.finalizeExecutedCall('call_1', 'Agent', { subagent_type: 'k8s-inspector', prompt: 'check' }, {
      isError: false,
      durationMs: 40,
    });

    assert.equal(audits.length, 2);
    assert.equal(audits[0].tool_name, 'mcp__kubea__get_events');
    assert.equal(audits[0].parent_tool_use_id, 'call_1');
    assert.equal(audits[1].tool_name, 'Agent');
    assert.equal(audits[1].parent_tool_use_id, undefined);
    assert.notEqual(audits[0].audit_event_id, audits[1].audit_event_id);

    // Multi-turn reuse of same inner `toolCall.id` inside ONE subagent run produces 2 distinct audits
    let turn = 0;
    const subAudits: Array<{ rawToolCallId: string; parentToolUseId: string; invocationSeq: number; toolName: string; auditEventId?: string }> = [];
    const subTool = createSubagentTool({
      specs: {
        'k8s-inspector': {
          name: 'k8s-inspector',
          description: 'inspect',
          systemPrompt: 'sys',
          maxTurns: 3,
          tools: ['mcp__kubea__get_events'],
        },
      },
      subModel: buildPiModel({ apiProtocol: 'anthropic-messages', modelName: 'claude-haiku-4-5', usingLlmRouter: false, role: 'sub' }),
      streamFn: () => {
        turn++;
        if (turn <= 2) {
          return makeFakeStream(
            makeMockAssistantMsg([{ type: 'toolCall', id: 'dup-id', name: 'mcp__kubea__get_events', arguments: { step: turn } }]),
          );
        }
        return makeFakeStream(makeMockAssistantMsg([{ type: 'text', text: 'done' }]));
      },
      thinkingLevel: 'off',
      modelLabel: 'haiku',
      sessionId: 's-dup',
      turnId: 't-dup',
      allTools: [
        {
          name: 'mcp__kubea__get_events',
          label: 'get_events',
          description: 'events',
          parameters: { type: 'object', properties: {} } as never,
          execute: async () => ({ content: [{ type: 'text', text: 'ok' }], details: undefined }),
        },
      ],
      emit: () => {},
      onExecutedTool: (a) => subAudits.push(a),
    });
    await subTool.execute('parent-dup', { subagent_type: 'k8s-inspector', prompt: 'run' });
    assert.equal(subAudits.length, 2);
    assert.equal(subAudits[0].parentToolUseId, 'parent-dup');
    assert.equal(subAudits[1].parentToolUseId, 'parent-dup');
    assert.equal(subAudits[0].rawToolCallId, 'dup-id');
    assert.equal(subAudits[1].rawToolCallId, 'dup-id');
    assert.equal(subAudits[0].invocationSeq, 1);
    assert.equal(subAudits[1].invocationSeq, 2);
    assert.notEqual(subAudits[0].auditEventId, subAudits[1].auditEventId);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('R2-H-06: structured Pi transcript read status across local, remote, hybrid, and HTTP bridge', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-r3-pi-read-'));
  const piBase = join(root, 'pi');
  const wsBase = join(root, 'ws');
  const claudeDir = join(root, 'claude');
  mkdirSync(join(piBase, 'users', 'u1'), { recursive: true });
  mkdirSync(wsBase, { recursive: true });
  mkdirSync(claudeDir, { recursive: true });

  const local = createLocalSessionStore(piBase);
  const validEntry = (seq: number): PiSessionEntry => ({
    session_id: 'pi:ok',
    user_id: 'u1',
    entry_id: `e${seq}`,
    parent_id: seq === 1 ? '' : `e${seq - 1}`,
    seq,
    entry_type: 'message',
    payload: { role: 'user', content: `msg-${seq}` },
    created_at: new Date().toISOString(),
  });

  try {
    // 1. Missing -> not_found
    assert.equal((await local.listEntriesDetailed!('pi:missing', 'u1')).status, 'not_found');

    // 2. Recoverable torn trailing line -> ok + recoveredTrailingLine: true
    writeFileSync(
      join(piBase, 'users', 'u1', 'tail.jsonl'),
      `${JSON.stringify(validEntry(1))}\n{"broken_tail`,
      'utf8',
    );
    const tailRes = await local.listEntriesDetailed!('pi:tail', 'u1');
    assert.equal(tailRes.status, 'ok');
    assert.equal(tailRes.recoveredTrailingLine, true);
    assert.equal(tailRes.corruptLines, 1);
    assert.equal(tailRes.entries.length, 1);

    // 3. Mid-file corrupt JSON -> corrupt
    writeFileSync(
      join(piBase, 'users', 'u1', 'mid.jsonl'),
      `${JSON.stringify(validEntry(1))}\n{broken\n${JSON.stringify(validEntry(2))}\n`,
      'utf8',
    );
    const midRes = await local.listEntriesDetailed!('pi:mid', 'u1');
    assert.equal(midRes.status, 'corrupt');
    assert.equal(midRes.corruptLines, 1);

    // 4. Remote status mapping
    const makeRemote = (status: number, body: unknown, throwNet = false) =>
      createRemoteSessionStore({
        bffUrl: 'http://mock.invalid',
        sidecarToken: 'tok',
        fetchFn: async () => {
          if (throwNet) throw new Error('network down');
          return Response.json(body, { status });
        },
      });
    assert.equal((await makeRemote(403, {}).listEntriesDetailed!('pi:r', 'u1')).status, 'forbidden');
    assert.equal((await makeRemote(404, {}).listEntriesDetailed!('pi:r', 'u1')).status, 'not_found');
    assert.equal((await makeRemote(500, {}).listEntriesDetailed!('pi:r', 'u1')).status, 'error');
    assert.equal((await makeRemote(200, {}, true).listEntriesDetailed!('pi:r', 'u1')).status, 'error');
    assert.equal((await makeRemote(200, { data: { entries: [] } }).listEntriesDetailed!('pi:r', 'u1')).status, 'not_found');

    // 5. Hybrid propagates remote 500 instead of swallowing
    const hybrid = createSessionStore({
      mode: 'remote',
      baseDir: piBase,
      bffUrl: 'http://mock.invalid',
      sidecarToken: 'tok',
      fetchFn: async () => Response.json({ error: 'boom' }, { status: 500 }),
    });
    assert.equal((await hybrid.listEntriesDetailed!('pi:tail', 'u1')).status, 'error');

    // 6. Symlink escape (directory junction on win32 requires no admin) -> forbidden
    const outsideDir = join(root, 'outside-dir');
    mkdirSync(outsideDir, { recursive: true });
    writeFileSync(join(outsideDir, 'sym.jsonl'), JSON.stringify(validEntry(1)) + '\n', 'utf8');
    const symUserDir = join(piBase, 'users', 'u_sym');
    symlinkSync(outsideDir, symUserDir, process.platform === 'win32' ? 'junction' : 'dir');
    assert.equal((await local.listEntriesDetailed!('pi:sym', 'u_sym')).status, 'forbidden');

    // 7. HTTP bridge returns accurate HTTP status codes & metadata
    const piEngine = createPiHarness({ sessionStore: local });
    const srv = http.createServer(async (req, res) => {
      const url = new URL(req.url ?? '/', 'http://127.0.0.1');
      await handleGetSessionMessages(req, res, url, {
        token: 'tok',
        workspaceBase: wsBase,
        claudeConfigDir: claudeDir,
        piHarness: piEngine,
      });
    });
    await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
    const base = `http://127.0.0.1:${(srv.address() as { port: number }).port}`;
    try {
      const rMissing = await fetch(`${base}/session/pi:missing/messages?user_id=u1`);
      assert.equal(rMissing.status, 404);
      assert.equal(((await rMissing.json()) as { status: string }).status, 'not_found');

      const rSym = await fetch(`${base}/session/pi:sym/messages?user_id=u_sym`);
      assert.equal(rSym.status, 403);
      assert.equal(((await rSym.json()) as { status: string }).status, 'forbidden');

      const rMid = await fetch(`${base}/session/pi:mid/messages?user_id=u1`);
      assert.equal(rMid.status, 200);
      const midBody = (await rMid.json()) as Record<string, unknown>;
      assert.equal(midBody.status, 'corrupt');
      assert.equal(midBody.corrupt_lines, 1);
      assert.ok(midBody.history_error);

      const rTail = await fetch(`${base}/session/pi:tail/messages?user_id=u1`);
      assert.equal(rTail.status, 200);
      const tailBody = (await rTail.json()) as Record<string, unknown>;
      assert.equal(tailBody.status, 'ok');
      assert.equal(tailBody.recoveredTrailingLine, true);
    } finally {
      await new Promise<void>((r) => srv.close(() => r()));
    }
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('R2-H-07: execution_scope === undefined fails closed to 20 readonly diagnostic Go MCP tools and empty k8s Set', () => {
  assert.equal(isScopedRestricted(undefined), true);
  assert.equal(shouldEnableKubernetesMcp(undefined), false);
  assert.equal(DEFAULT_READONLY_DIAGNOSTIC_MCP_TOOLS.length, 20);
  assert.ok(!DEFAULT_READONLY_DIAGNOSTIC_MCP_TOOLS.some((tool) => /memory|experience/.test(tool)));

  const prompt = buildScopedSystemPrompt(undefined, undefined, 'PLATFORM_OVERRIDE');
  assert.equal(prompt.includes('PLATFORM_OVERRIDE'), false);
  assert.equal(prompt.includes('personal_memory_write'), false);

  const k8sSet = buildTurnAllowedK8sToolSet(undefined);
  assert.ok(k8sSet instanceof Set);
  assert.equal(k8sSet.size, 0);

  const kubeaSet = buildTurnAllowedKubeaToolSet({ scope: undefined });
  assert.deepEqual([...kubeaSet].sort(), [...DEFAULT_READONLY_DIAGNOSTIC_MCP_TOOLS].sort());

  const filtered = filterMcpAllowedTools(
    [
      'mcp__kubea__get_events',
      'mcp__kubea__host_exec',
      'mcp__kubea__k8s_delete_pod',
      'mcp__kubea__personal_memory_write',
      'mcp__kubea__send_wecom_notification',
      'mcp__kubea__remediate_delete_pod',
      'mcp__kubernetes__pods_list',
    ],
    undefined,
  );
  assert.deepEqual(filtered, ['mcp__kubea__get_events']);

  for (const denied of [
    'Bash',
    'Write',
    'Edit',
    'MultiEdit',
    'NotebookEdit',
    'mcp__kubea__host_exec',
    'mcp__kubea__k8s_delete_pod',
    'mcp__kubea__personal_memory_write',
    'mcp__kubea__send_wecom_notification',
    'mcp__kubea__remediate_delete_pod',
    'mcp__kubernetes__pods_list',
  ]) {
    assert.ok(checkScopedToolDecision(denied, undefined).denyReason, `${denied} must be denied when scope is undefined`);
  }
  assert.equal(checkScopedToolDecision('mcp__kubea__get_events', undefined).denyReason, undefined);

  const root = mkdtempSync(join(tmpdir(), 'kubea-r3-scope-'));
  try {
    const ws = join(root, 'ws');
    const claudeDir = join(root, 'claude');
    mkdirSync(ws, { recursive: true });
    mkdirSync(claudeDir, { recursive: true });
    assert.ok(
      checkScopedToolUse('Write', { file_path: join(claudeDir, 'CLAUDE.md') }, {
        workspaceCwd: ws,
        claudeConfigDir: claudeDir,
        scope: undefined,
        checkPath: checkToolPathScope,
      }).denyReason,
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('R3-FIX: settingsStore symlink confinement, unversioned guards, and sessionStore appendEntries symlink check', async () => {
  // 1. config.ts ignores entire unversioned snapshot once appliedSettingsVersion >= 0
  resetRuntimeOverridesForTest();
  try {
    applyRuntimeOverrides({
      settings_version: 2,
      k8s_mcp_access: 'readonly',
      builtin_tools_access: 'off',
      max_retries: 4,
    });
    assert.equal(effectiveSettings().k8sMcpAccess, 'readonly');
    assert.equal(effectiveSettings().builtinToolsAccess, 'off');
    assert.equal(effectiveSettings().maxRetries, 4);

    applyRuntimeOverrides({
      k8s_mcp_access: 'full',
      builtin_tools_access: 'full',
      max_retries: 0,
    });
    assert.equal(effectiveSettings().k8sMcpAccess, 'readonly');
    assert.equal(effectiveSettings().builtinToolsAccess, 'off');
    assert.equal(effectiveSettings().maxRetries, 4);
  } finally {
    resetRuntimeOverridesForTest();
  }

  const root = mkdtempSync(join(tmpdir(), 'kubea-r3-fix-'));
  const claudeDir = join(root, 'claude');
  const outsideDir = join(root, 'outside');
  const wsDir = join(root, 'ws');
  const piBase = join(root, 'pi-sessions');
  mkdirSync(claudeDir, { recursive: true });
  mkdirSync(outsideDir, { recursive: true });
  mkdirSync(wsDir, { recursive: true });
  mkdirSync(piBase, { recursive: true });

  const handler = createFilesApiHandler({ workspaceBase: wsDir, claudeConfigDir: claudeDir });
  const srv = http.createServer(async (req, res) => {
    const url = new URL(req.url ?? '/', 'http://127.0.0.1');
    if (!(await handler(req, res, url))) {
      res.writeHead(404);
      res.end();
    }
  });
  await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
  const baseUrl = `http://127.0.0.1:${(srv.address() as { port: number }).port}`;

  try {
    const settingsPath = join(claudeDir, 'settings.json');
    const outsideFile = join(outsideDir, 'secret.json');
    writeFileSync(outsideFile, JSON.stringify({ autoMemoryEnabled: false, leaked: 'nope' }), 'utf8');

    // 2. Escaping symlink rejected with 500 on GET and PUT; in-dir symlink allowed
    let fileSymlinkSupported = true;
    try {
      symlinkSync(outsideFile, settingsPath, 'file');
    } catch {
      fileSymlinkSupported = false;
    }
    if (fileSymlinkSupported) {
      const escGet = await fetch(`${baseUrl}/internal/memory/settings-toggles`);
      assert.equal(escGet.status, 500);
      assert.equal(
        (
          await fetch(`${baseUrl}/internal/memory/settings-toggles`, {
            method: 'PUT',
            headers: { 'content-type': 'application/json' },
            body: JSON.stringify({ auto_memory_enabled: true }),
          })
        ).status,
        500,
      );

      // In-dir ConfigMap ..data style symlink allowed
      rmSync(settingsPath, { force: true });
      const dataDir = join(claudeDir, '..data');
      mkdirSync(dataDir, { recursive: true });
      const inDirTarget = join(dataDir, 'settings.json');
      writeFileSync(inDirTarget, JSON.stringify({ autoMemoryEnabled: false, autoDreamEnabled: true }), 'utf8');
      symlinkSync(inDirTarget, settingsPath, 'file');
      const okGet = await fetch(`${baseUrl}/internal/memory/settings-toggles`);
      assert.equal(okGet.status, 200);
      const okBody = (await okGet.json()) as Record<string, unknown>;
      assert.equal(okBody.auto_memory_enabled, false);
      assert.equal(okBody.auto_dream_enabled, true);
    }

    // 3. Unversioned PUT rejected with 409 once versioned highWater >= 0
    rmSync(settingsPath, { force: true });
    writeFileSync(settingsPath, JSON.stringify({ autoMemoryEnabled: true, autoDreamEnabled: false }), 'utf8');
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/memory/settings-toggles`, {
          method: 'PUT',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ auto_dream_enabled: true, settings_version: 0 }),
        })
      ).status,
      200,
    );
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/memory/settings-toggles`, {
          method: 'PUT',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ auto_dream_enabled: false }),
        })
      ).status,
      409,
    );

    // 4. Local sessionStore.appendEntries rejects symlinked user dir / file
    const localStore = createLocalSessionStore(piBase);
    const usersDir = join(piBase, 'users');
    mkdirSync(usersDir, { recursive: true });
    const symUserDir = join(usersDir, 'symuser');
    symlinkSync(outsideDir, symUserDir, process.platform === 'win32' ? 'junction' : 'dir');
    await assert.rejects(
      localStore.appendEntries('pi:sym-1', 'symuser', [
        {
          session_id: 'pi:sym-1',
          user_id: 'symuser',
          entry_id: 'e1',
          parent_id: '',
          seq: 1,
          entry_type: 'message',
          payload: { role: 'user', content: 'hi' },
          created_at: new Date().toISOString(),
        },
      ]),
      /symlink|escapes/i,
    );
  } finally {
    await new Promise<void>((r) => srv.close(() => r()));
    rmSync(root, { recursive: true, force: true });
  }
});
