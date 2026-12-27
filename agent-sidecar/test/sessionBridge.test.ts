import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import http from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import type { AgentHarnessEngine, SseEvent } from '../src/harness/types.ts';
import { createSidecarTurnManager, handleGetSessionMessages } from '../src/sessionBridge.ts';
import { escapeProjectDirSlug } from '../src/userConfigDir.ts';

function makeStubEngine(): AgentHarnessEngine {
  const id = 'pi';
  return {
    id,
    runTurn: async (_req, emit) => {
      emit({ event: 'init', data: { engine: id } });
    },
    abortSession: () => false,
    settleConfirm: () => false,
    steerSession: () => ({ ok: false, status: 409, error: 'harness_unsupported' }),
    readSessionMessages: async (sid) => [{ role: 'user', text: `${id}:${sid}`, tools: [], results: [] }],
    readSessionMessagesDetailed: async (sid) => ({ messages: [{ role: 'user', text: `pi:${sid}`, tools: [], results: [] }], status: 'ok' }),
    activeSessionCount: () => 0,
  };
}

function deferred() {
  let resolve!: () => void;
  const promise = new Promise<void>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

test('sessionBridge: createSidecarTurnManager routes ! through directShell with readonly guard, shared cap, and allowLegacyRoot:false', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-bridge-tm-'));
  const workspaceBase = join(root, 'workspaces');
  const claudeConfigDir = join(root, 'claude');
  mkdirSync(join(workspaceBase, 'legacy-ws'), { recursive: true });
  mkdirSync(claudeConfigDir, { recursive: true });

  const piHold = deferred();
  const shellHold = deferred();
  const piEngine: AgentHarnessEngine = {
    ...makeStubEngine(),
    runTurn: async (_req, emit, signal) => {
      emit({ event: 'init', data: { engine: 'pi' } });
      await new Promise<void>((res) => {
        signal.addEventListener('abort', () => res(), { once: true });
        void piHold.promise.then(res);
      });
    },
  };
  const tm = createSidecarTurnManager({
    piHarness: piEngine,
    workspaceBase,
    claudeConfigDir,
    getSettings: () => ({ maxConcurrentSessions: 1, piDisabled: false }),
  });

  try {
    // 1. Legacy Claude UUID with `!` rejected BEFORE init / shell execution
    const roEvents: SseEvent[] = [];
    await tm.runTurn(
      {
        session_id: 'ro-1',
        sdk_session_id: '550e8400-e29b-41d4-a716-446655440000',
        message: '!echo forbidden',
        execution_scope: { allow_platform_shell: true },
      },
      (e) => roEvents.push(e),
      new AbortController().signal,
    );
    assert.equal(roEvents.length, 1);
    assert.equal(roEvents[0].event, 'error');
    assert.equal((roEvents[0].data as { code?: string }).code, 'legacy_session_readonly');

    // 2. Real runDirectShellTurn denies missing execution_scope fail-closed
    const noScopeEvents: SseEvent[] = [];
    await tm.runTurn(
      {
        session_id: 'sh-deny',
        workspace_id: 'legacy-ws',
        user_id: 'u-alice',
        message: '!echo should-not-run',
      },
      (e) => noScopeEvents.push(e),
      new AbortController().signal,
    );
    assert.equal(noScopeEvents.some((e) => e.event === 'tool_call_start'), false);
    const errEv = noScopeEvents.find((e) => e.event === 'error');
    assert.equal((errEv?.data as { code?: string }).code, 'permission_denied');

    // 3. Shared concurrency cap blocks `!` while Pi holds the only slot
    const piTurn = tm.runTurn(
      { session_id: 'pi-1', message: 'hello' },
      () => {},
      new AbortController().signal,
    );
    assert.equal(tm.activeSessionCount(), 1);
    const capEvents: SseEvent[] = [];
    await tm.runTurn(
      { session_id: 'sh-2', message: '!uptime', execution_scope: { allow_platform_shell: true } },
      (e) => capEvents.push(e),
      new AbortController().signal,
    );
    assert.equal((capEvents[0]?.data as { code?: string }).code, 'too_many_sessions');
    assert.equal(tm.steerSession('idle-missing', 'x', 'steer', 't-missing').status, 404);
    piHold.resolve();
    shellHold.resolve();
    await piTurn;
    assert.equal(tm.activeSessionCount(), 0);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('sessionBridge: GET /session/:id/messages enforces bearer-only allow_legacy_root, explicit {allowLegacyRoot}, and detailed metadata', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-bridge-msg-'));
  const workspaceBase = join(root, 'workspaces');
  const claudeConfigDir = join(root, 'claude');
  const outsideDir = join(root, 'outside');
  const legacyWid = 'ws-legacy-1';
  const legacySid = '550e8400-e29b-41d4-a716-446655440000';
  const legacyWsDir = join(workspaceBase, legacyWid);
  const slug = escapeProjectDirSlug(legacyWsDir);
  const legacyProjDir = join(claudeConfigDir, 'projects', slug);

  mkdirSync(legacyWsDir, { recursive: true });
  mkdirSync(legacyProjDir, { recursive: true });
  mkdirSync(outsideDir, { recursive: true });
  // Shell history lives only in legacy root workspace
  writeFileSync(
    join(legacyWsDir, '.kubea-shell-history.jsonl'),
    JSON.stringify({
      id: 'sh-1',
      command: 'echo legacy-shell',
      rawMessage: '!echo legacy-shell',
      output: 'legacy-shell',
      exitCode: 0,
      durationMs: 5,
      createdAt: '2026-01-01T00:00:00Z',
      injectedToAi: false,
    }) + '\n',
    'utf8',
  );
  // Legacy Claude transcript with 1 valid line + 1 corrupt line
  writeFileSync(
    join(legacyProjDir, `${legacySid}.jsonl`),
    JSON.stringify({
      type: 'user',
      uuid: 'u1',
      parentUuid: null,
      message: { role: 'user', content: 'legacy question' },
    }) + '\n{not-valid-json\n',
    'utf8',
  );

  // Also test truncated file response
  const bigSid = '660e8400-e29b-41d4-a716-446655440000';
  writeFileSync(
    join(legacyProjDir, `${bigSid}.jsonl`),
    JSON.stringify({
      type: 'user',
      uuid: 'u1',
      parentUuid: null,
      message: { role: 'user', content: 'x'.repeat(300) },
    }) + '\n',
    'utf8',
  );

  // Symlink escape workspace for forbidden check
  symlinkSync(outsideDir, join(workspaceBase, 'ws-sym'), process.platform === 'win32' ? 'junction' : 'dir');

  const piHarness = makeStubEngine();

  let serverToken = 'secret-internal-token';
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url ?? '/', `http://${req.headers.host ?? 'localhost'}`);
    await handleGetSessionMessages(req, res, url, {
      token: serverToken,
      workspaceBase,
      claudeConfigDir,
      piHarness,
      legacyMaxBytes: 200,
    });
  });

  await new Promise<void>((res) => server.listen(0, '127.0.0.1', res));
  const addr = server.address();
  assert.ok(addr && typeof addr === 'object');
  const baseUrl = `http://127.0.0.1:${addr.port}`;

  try {
    // 1. allow_legacy_root=1 rejected 403 without valid bearer (even on loopback)
    const unauthLegacy = await fetch(`${baseUrl}/session/${legacySid}/messages?workspace_id=${legacyWid}&user_id=u-alice&allow_legacy_root=1`);
    assert.equal(unauthLegacy.status, 403);
    const unauthBody = await unauthLegacy.json() as Record<string, unknown>;
    assert.equal(unauthBody.status, 'forbidden');
    assert.ok(unauthBody.history_error);

    // 2. Empty server token still refuses allow_legacy_root=1 even on loopback
    serverToken = '';
    const emptyTokLegacy = await fetch(`${baseUrl}/session/${legacySid}/messages?workspace_id=${legacyWid}&user_id=u-alice&allow_legacy_root=1`, {
      headers: { Authorization: 'Bearer anything' },
    });
    assert.equal(emptyTokLegacy.status, 403);
    serverToken = 'secret-internal-token';

    // 3. Without allow_legacy_root=1, resolveUserWorkspacePath receives allowLegacyRoot:false (does NOT read legacy shell history)
    const noLegacyFlag = await fetch(`${baseUrl}/session/_shell_only_/messages?workspace_id=${legacyWid}&user_id=u-alice`, {
      headers: { Authorization: `Bearer ${serverToken}` },
    });
    assert.equal(noLegacyFlag.status, 200);
    const noLegacyBody = await noLegacyFlag.json() as { messages: unknown[]; status: string };
    assert.equal(noLegacyBody.status, 'ok');
    assert.equal(noLegacyBody.messages.length, 0);

    // 4. Valid Bearer + allow_legacy_root=1 reads transcript AND reports corruptLines / corrupt_lines / history_error
    const corruptResp = await fetch(`${baseUrl}/session/${legacySid}/messages?workspace_id=${legacyWid}&user_id=u-alice&allow_legacy_root=1`, {
      headers: { Authorization: `Bearer ${serverToken}` },
    });
    assert.equal(corruptResp.status, 200);
    const corruptBody = await corruptResp.json() as Record<string, unknown>;
    assert.equal(corruptBody.status, 'corrupt');
    assert.equal(corruptBody.corruptLines, 1);
    assert.equal(corruptBody.corrupt_lines, 1);
    assert.ok(typeof corruptBody.history_error === 'string' && corruptBody.history_error.length > 0);
    assert.ok(Array.isArray(corruptBody.messages) && corruptBody.messages.length >= 1);

    // 5. Truncated transcript reports truncated + messages_truncated + history_error
    const truncResp = await fetch(`${baseUrl}/session/${bigSid}/messages?workspace_id=${legacyWid}&user_id=u-alice&allow_legacy_root=1`, {
      headers: { Authorization: `Bearer ${serverToken}` },
    });
    assert.equal(truncResp.status, 200);
    const truncBody = await truncResp.json() as Record<string, unknown>;
    assert.equal(truncBody.status, 'truncated');
    assert.equal(truncBody.truncated, true);
    assert.equal(truncBody.messages_truncated, true);
    assert.ok(truncBody.history_error);

    // 6. Symlink workspace escape fails closed 403
    const symResp = await fetch(`${baseUrl}/session/_shell_only_/messages?workspace_id=ws-sym&allow_legacy_root=1`, {
      headers: { Authorization: `Bearer ${serverToken}` },
    });
    assert.equal(symResp.status, 403);
    assert.equal(((await symResp.json()) as Record<string, unknown>).status, 'forbidden');

    // 7. pi: session routes through piHarness and forces allowLegacyRoot:false
    let seenPiAllowLegacy: boolean | undefined;
    const origPiReadDetailed = piHarness.readSessionMessagesDetailed.bind(piHarness);
    piHarness.readSessionMessagesDetailed = async (sid, opts) => {
      seenPiAllowLegacy = opts.allowLegacyRoot;
      return origPiReadDetailed(sid, opts);
    };
    const piResp = await fetch(`${baseUrl}/session/pi:demo-1/messages?user_id=u-alice&allow_legacy_root=1`, {
      headers: { Authorization: `Bearer ${serverToken}` },
    });
    assert.equal(piResp.status, 200);
    assert.equal(seenPiAllowLegacy, false);
    const piBody = await piResp.json() as { messages: Array<{ text: string }>; status: string };
    assert.equal(piBody.status, 'ok');
    assert.equal(piBody.messages[0]?.text, 'pi:pi:demo-1');
  } finally {
    await new Promise<void>((res) => server.close(() => res()));
    rmSync(root, { recursive: true, force: true });
  }
});
