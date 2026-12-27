import assert from 'node:assert/strict';
import http from 'node:http';
import test from 'node:test';
import { applyRuntimeOverrides, effectiveSettings } from '../src/config.ts';
import { authorizeSidecarRequest, hasValidBearerToken } from '../src/filesApi.ts';
import type { AgentHarnessEngine, SseEvent } from '../src/harness/types.ts';
import { checkReadonlySdkSessionId, createTurnManager, resolveAuthoritativeTurnId } from '../src/turnManager.ts';
import { createSidecarTurnManager } from '../src/sessionBridge.ts';

function deferred() {
  let resolve!: () => void;
  const promise = new Promise<void>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

test('H6+H1: turnManager enforces atomic shared cap across Pi+DirectShell, cross-path takeover, turn_id-checked cancel, readonly guard, and steer 404/409', async () => {
  // 1) Readonly / invalid sdk_session_id rejected BEFORE !, concurrency slot, and init
  assert.equal(checkReadonlySdkSessionId('legacy-claude-uuid').refused, true);
  assert.equal(checkReadonlySdkSessionId('_shell_only_').refused, true);
  assert.equal(checkReadonlySdkSessionId('pi:valid-1').refused, false);
  assert.equal(checkReadonlySdkSessionId('').refused, false);

  let piCalls = 0;
  let shellCalls = 0;
  const piHold = deferred();
  const shellHold = deferred();
  let lastPiSignal: AbortSignal | undefined;

  let steeredCalls: Array<{ sid: string; msg: string; mode: string; turnId?: string }> = [];
  const tm = createTurnManager({
    getSettings: () => ({ maxConcurrentSessions: 1, piDisabled: false }),
    runPiTurn: async (req, emit, signal) => {
      piCalls++;
      lastPiSignal = signal;
      emit({ event: 'init', data: { turn_id: req.turn_id } });
      await piHold.promise;
    },
    runDirectShellTurn: async (req, emit) => {
      shellCalls++;
      emit({ event: 'init', data: { turn_id: req.turn_id } });
      await shellHold.promise;
    },
    steerPiSession: (sid, msg, mode, turnId) => {
      steeredCalls.push({ sid, msg, mode, turnId });
      return { ok: true, status: 200 };
    },
  });

  // Readonly legacy UUID with `!` and settings must NOT mutate process-level overrides
  const prevMaxRetries = effectiveSettings().maxRetries;
  const roEvents: SseEvent[] = [];
  await tm.runTurn(
    {
      session_id: 'ro-s',
      sdk_session_id: '550e8400-e29b-41d4-a716-446655440000',
      message: '!echo nope',
      settings: { max_retries: 9 },
    },
    (e) => roEvents.push(e),
    new AbortController().signal,
  );
  assert.equal(shellCalls, 0);
  assert.equal(roEvents.length, 1);
  assert.equal((roEvents[0].data as { code?: string }).code, 'legacy_session_readonly');
  assert.equal(effectiveSettings().maxRetries, prevMaxRetries);

  // 404 when no active turn exists
  assert.equal(tm.steerSession('missing', 'hi', 'steer', 't-missing').status, 404);

  // Start Pi turn (turn-A) — reserves the ONLY shared concurrency slot synchronously BEFORE first await
  const piDone = tm.runTurn(
    { session_id: 's1', turn_id: 'turn-A', message: 'diagnose' },
    () => {},
    new AbortController().signal,
  );
  assert.equal(tm.activeSessionCount(), 1);

  // Second distinct session hitting DirectShell is rejected by shared atomic cap
  const capEvents: SseEvent[] = [];
  await tm.runTurn(
    { session_id: 's2', message: '!ls' },
    (e) => capEvents.push(e),
    new AbortController().signal,
  );
  assert.equal((capEvents[0].data as { code?: string }).code, 'too_many_sessions');
  assert.equal(shellCalls, 0);

  // Stale turn_id abort does NOT kill active turn-A
  assert.equal(tm.abortSession('s1', 'stale stop', 'turn-OLD'), false);
  assert.equal(lastPiSignal?.aborted, false);

  // Cross-path takeover: DirectShell on same session s1 aborts Pi turn-A
  const shellDone = tm.runTurn(
    { session_id: 's1', turn_id: 'turn-B', message: '!uptime' },
    () => {},
    new AbortController().signal,
  );
  assert.equal(lastPiSignal?.aborted, true);
  assert.equal(tm.steerSession('s1', 'hi', 'steer', 'turn-B').status, 409);
  assert.equal(tm.steerSession('s1', 'hi', 'steer', 'turn-B').error, 'steer_unavailable');

  // Delayed cleanup of old turn-A does NOT evict turn-B
  piHold.resolve();
  await piDone;
  assert.equal(tm.activeSessionCount(), 1);
  assert.equal(tm.getActiveTurn('s1')?.turnId, 'turn-B');

  // Matching turn_id abort succeeds
  assert.equal(tm.abortSession('s1', 'stop B', 'turn-B'), true);
  shellHold.resolve();
  await shellDone;
  assert.equal(tm.activeSessionCount(), 0);
  assert.equal(piCalls, 1);
  assert.equal(shellCalls, 1);
  assert.equal(steeredCalls.length, 0);
});

test('H6: delayed steer for Turn A after Turn B takeover returns 409 turn_mismatch and does not inject into Turn B', async () => {
  const holdA = deferred();
  const holdB = deferred();
  const injected: Array<{ turnId?: string; message: string; mode: string }> = [];
  let activeTurnId: string | undefined;

  const tm = createTurnManager({
    getSettings: () => ({ maxConcurrentSessions: 2, piDisabled: false }),
    runPiTurn: async (req) => {
      const thisTurn = req.turn_id;
      activeTurnId = thisTurn;
      if (thisTurn === 'turn-A') await holdA.promise;
      else await holdB.promise;
    },
    runDirectShellTurn: async () => {},
    steerPiSession: (_sid, message, mode, turnId) => {
      if (turnId && activeTurnId !== turnId) {
        return { ok: false, status: 409, error: 'turn_mismatch' };
      }
      injected.push({ turnId, message, mode });
      return { ok: true, status: 200 };
    },
  });

  const turnA = tm.runTurn({ session_id: 's-takeover', turn_id: 'turn-A', message: 'first' }, () => {}, new AbortController().signal);
  const turnB = tm.runTurn({ session_id: 's-takeover', turn_id: 'turn-B', message: 'second' }, () => {}, new AbortController().signal);

  const staleRes = tm.steerSession('s-takeover', 'stale-for-A', 'steer', 'turn-A');
  assert.deepEqual(staleRes, { ok: false, status: 409, error: 'turn_mismatch' });
  assert.equal(injected.length, 0);

  const freshRes = tm.steerSession('s-takeover', 'fresh-for-B', 'follow_up', 'turn-B');
  assert.deepEqual(freshRes, { ok: true, status: 200 });
  assert.deepEqual(injected, [{ turnId: 'turn-B', message: 'fresh-for-B', mode: 'follow_up' }]);

  holdA.resolve();
  holdB.resolve();
  await Promise.all([turnA, turnB]);

  // Also verify the bridge enforces turn_id mismatch before forwarding to engine
  const regInjected: Array<{ message: string; turnId?: string }> = [];
  const regHoldA = deferred();
  const regHoldB = deferred();
  const piEngine: AgentHarnessEngine = {
    id: 'pi',
    runTurn: async (req) => {
      if (req.turn_id === 'reg-A') await regHoldA.promise;
      else await regHoldB.promise;
    },
    abortSession: () => true,
    settleConfirm: () => false,
    steerSession: (_sid, message, _mode, turnId) => {
      regInjected.push({ message, turnId });
      return { ok: true, status: 200 };
    },
    readSessionMessages: async () => [],
    readSessionMessagesDetailed: async () => ({ messages: [], status: 'ok' }),
    activeSessionCount: () => 0,
  };
  const reg = createSidecarTurnManager({ piHarness: piEngine, workspaceBase: '/tmp/ws', claudeConfigDir: '/tmp/claude' });
  const rA = reg.runTurn({ session_id: 'r1', turn_id: 'reg-A', message: 'a' }, () => {}, new AbortController().signal);
  const rB = reg.runTurn({ session_id: 'r1', turn_id: 'reg-B', message: 'b' }, () => {}, new AbortController().signal);

  assert.deepEqual(reg.steerSession('r1', 'stale', 'steer', 'reg-A'), {
    ok: false,
    status: 409,
    error: 'turn_mismatch',
  });
  assert.equal(regInjected.length, 0);
  assert.deepEqual(reg.steerSession('r1', 'valid', 'steer', 'reg-B'), { ok: true, status: 200 });
  assert.deepEqual(regInjected, [{ message: 'valid', turnId: 'reg-B' }]);

  regHoldA.resolve();
  regHoldB.resolve();
  await Promise.all([rA, rB]);
});

test('Legacy settings cannot route away from Pi or clear an active breaker implicitly', async () => {
  const piHarness: AgentHarnessEngine = {
    id: 'pi',
    runTurn: async (_req, emit) => {
      emit({ event: 'init', data: { engine: 'pi' } });
    },
    abortSession: () => false,
    settleConfirm: () => false,
    steerSession: () => ({ ok: false, status: 404, error: 'missing' }),
    readSessionMessages: async () => [],
    readSessionMessagesDetailed: async () => ({ messages: [], status: 'ok' }),
    activeSessionCount: () => 0,
  };
  const savedDual = process.env.AGENT_ALLOW_DUAL_ENGINE;
  delete process.env.AGENT_ALLOW_DUAL_ENGINE;
  try {
    const tm = createSidecarTurnManager({
      piHarness,
      workspaceBase: '/tmp/ws-h3',
      claudeConfigDir: '/tmp/claude-h3',
    });

    const run = async (settings?: Record<string, unknown>) => {
      const evs: SseEvent[] = [];
      await tm.runTurn(
        {
          session_id: 'h3-unbound',
          message: 'check cluster',
          credentials: { model: 'claude-sonnet-4-6', api_protocol: 'anthropic-messages' },
          ...(settings !== undefined ? { settings: settings as never } : {}),
        },
        (e) => evs.push(e),
        new AbortController().signal,
      );
      return evs[0];
    };

    // Row 1: harness_engine: 'claude', pi_disabled: false -> forced Pi (never Claude)
    const r1 = await run({ harness_engine: 'claude', pi_disabled: false });
    assert.equal(r1?.event, 'init');
    assert.equal((r1?.data as { engine?: string }).engine, 'pi');

    // Row 2: omit entire settings -> Pi (never Claude)
    const r2 = await run(undefined);
    assert.equal(r2?.event, 'init');
    assert.equal((r2?.data as { engine?: string }).engine, 'pi');

    // Row 3: settings: {} -> Pi (never Claude)
    const r3 = await run({});
    assert.equal(r3?.event, 'init');
    assert.equal((r3?.data as { engine?: string }).engine, 'pi');

    // Row 4: harness_engine: null, pi_disabled: null -> Pi (never Claude)
    const r4 = await run({ harness_engine: null, pi_disabled: null });
    assert.equal(r4?.event, 'init');
    assert.equal((r4?.data as { engine?: string }).engine, 'pi');

    // Row 5: harness_engine: 'pi', pi_disabled: true -> refused pi_disabled
    const r5 = await run({ harness_engine: 'pi', pi_disabled: true });
    assert.equal(r5?.event, 'error');
    assert.equal((r5?.data as { code?: string }).code, 'pi_disabled');

    // Row 6: harness_engine: 'pi', pi_disabled: null -> STILL refused pi_disabled (null must NOT clear breaker!)
    const r6 = await run({ harness_engine: 'pi', pi_disabled: null });
    assert.equal(r6?.event, 'error');
    assert.equal((r6?.data as { code?: string }).code, 'pi_disabled');

    // Omitted settings while breaker active -> STILL refused pi_disabled
    const r6b = await run(undefined);
    assert.equal(r6b?.event, 'error');
    assert.equal((r6b?.data as { code?: string }).code, 'pi_disabled');

    // Explicit pi_disabled: false clears breaker and resumes Pi
    const r7 = await run({ harness_engine: 'pi', pi_disabled: false });
    assert.equal(r7?.event, 'init');
    assert.equal((r7?.data as { engine?: string }).engine, 'pi');

    // Legacy environment flags and per-turn overrides cannot enable a removed engine.
    process.env.AGENT_ALLOW_DUAL_ENGINE = '1';
    applyRuntimeOverrides({ harness_engine: 'claude', pi_disabled: false });
    const evA = await run({ max_retries: 2 });
    assert.equal((evA?.data as { engine?: string }).engine, 'pi');
    const evB = await run({ harness_engine: 'claude' });
    assert.equal((evB?.data as { engine?: string }).engine, 'pi');
    // Breaker stays sticky on null even with legacy env flags
    applyRuntimeOverrides({ pi_disabled: true });
    applyRuntimeOverrides({ pi_disabled: null });
    assert.equal(effectiveSettings().piDisabled, true);
  } finally {
    applyRuntimeOverrides({ harness_engine: null, pi_disabled: false, max_retries: null });
    if (savedDual === undefined) delete process.env.AGENT_ALLOW_DUAL_ENGINE;
    else process.env.AGENT_ALLOW_DUAL_ENGINE = savedDual;
  }
});

test('CR-01: authoritative turn_id from execution_scope fallback, conflict rejection, and 409 turn_mismatch on DELETE/confirm/steer', async () => {
  // 1) resolveAuthoritativeTurnId rules
  assert.deepEqual(resolveAuthoritativeTurnId({ turn_id: 't-top' }), { ok: true, turnId: 't-top', provided: true });
  assert.deepEqual(
    resolveAuthoritativeTurnId({ execution_scope: { turn_id: 't-scope' } }),
    { ok: true, turnId: 't-scope', provided: true },
  );
  assert.deepEqual(
    resolveAuthoritativeTurnId({ turn_id: 't-same', execution_scope: { turn_id: 't-same' } }),
    { ok: true, turnId: 't-same', provided: true },
  );
  const conflict = resolveAuthoritativeTurnId({ turn_id: 't-1', execution_scope: { turn_id: 't-2' } });
  assert.equal(conflict.ok, false);
  if (!conflict.ok) assert.equal(conflict.code, 'turn_mismatch');

  // 2) End-to-end turnManager with ONLY execution_scope.turn_id (no top-level turn_id)
  const hold = deferred();
  let seenTurnId: string | undefined;
  let confirmCalls = 0;
  let abortCalls = 0;
  const tm = createTurnManager({
    getSettings: () => ({ maxConcurrentSessions: 2, piDisabled: false }),
    runPiTurn: async (req) => {
      seenTurnId = req.turn_id;
      await hold.promise;
    },
    runDirectShellTurn: async () => {},
    abortPiSession: () => {
      abortCalls++;
      return true;
    },
    settlePiConfirm: () => {
      confirmCalls++;
      return true;
    },
    steerPiSession: () => ({ ok: true, status: 200 }),
  });

  // Conflicting top-level vs scope turn_id is rejected BEFORE slot reservation
  const badEvents: SseEvent[] = [];
  await tm.runTurn(
    { session_id: 's-cr01', turn_id: 't-a', execution_scope: { turn_id: 't-b' }, message: 'hi' },
    (e) => badEvents.push(e),
    new AbortController().signal,
  );
  assert.equal((badEvents[0]?.data as { code?: string }).code, 'turn_mismatch');
  assert.equal(tm.activeSessionCount(), 0);

  // Missing session returns 404
  assert.equal(tm.abortSessionDetailed('nope', 'stop', 't-scope-1').status, 404);
  assert.equal(tm.settleConfirmDetailed('nope', { tool_use_id: 'tc1', turn_id: 't-scope-1', decision: 'allow' }).status, 404);
  assert.equal(tm.steerSession('nope', 'hi', 'steer', 't-scope-1').status, 404);

  // Named session providing ONLY execution_scope.turn_id uses it authoritatively
  const turnPromise = tm.runTurn(
    { session_id: 's-cr01', execution_scope: { turn_id: 't-scope-1' }, message: 'diagnose' },
    () => {},
    new AbortController().signal,
  );
  assert.equal(seenTurnId, 't-scope-1');
  assert.equal(tm.getActiveTurn('s-cr01')?.turnId, 't-scope-1');

  // Mismatched turn_id returns 409 { error: 'turn_mismatch' } (NEVER 404!)
  assert.deepEqual(tm.abortSessionDetailed('s-cr01', 'stale stop', 't-wrong'), {
    ok: false,
    status: 409,
    error: 'turn_mismatch',
  });
  assert.deepEqual(
    tm.settleConfirmDetailed('s-cr01', { tool_use_id: 'tc1', turn_id: 't-wrong', decision: 'allow' }),
    { ok: false, status: 409, error: 'turn_mismatch' },
  );
  assert.deepEqual(tm.steerSession('s-cr01', 'stale steer', 'steer', 't-wrong'), {
    ok: false,
    status: 409,
    error: 'turn_mismatch',
  });
  assert.equal(abortCalls, 0);
  assert.equal(confirmCalls, 0);

  // Matching turn_id succeeds with 200
  assert.equal(
    tm.settleConfirmDetailed('s-cr01', { tool_use_id: 'tc1', turn_id: 't-scope-1', decision: 'allow' }).status,
    200,
  );
  assert.equal(tm.steerSession('s-cr01', 'ok steer', 'steer', 't-scope-1').status, 200);
  assert.equal(tm.abortSessionDetailed('s-cr01', 'stop', 't-scope-1').status, 200);
  assert.equal(confirmCalls, 1);
  assert.equal(abortCalls, 1);

  hold.resolve();
  await turnPromise;
});

test('C1: hasValidBearerToken rejects empty token even on loopback (no loopback bypass for allow_legacy_root)', () => {
  const fakeReq = {
    headers: { authorization: 'Bearer wrong' },
    socket: { remoteAddress: '127.0.0.1' },
  } as unknown as http.IncomingMessage;
  assert.equal(hasValidBearerToken(fakeReq, ''), false);
  assert.equal(hasValidBearerToken(fakeReq, 'real-token'), false);
  const okReq = {
    headers: { authorization: 'Bearer real-token' },
    socket: { remoteAddress: '127.0.0.1' },
  } as unknown as http.IncomingMessage;
  assert.equal(hasValidBearerToken(okReq, 'real-token'), true);
  // Confirm authorizeSidecarRequest still allows valid bearer
  let status = 200;
  const fakeRes = {
    headersSent: false,
    writeHead: (s: number) => { status = s; },
    end: () => {},
  } as unknown as http.ServerResponse;
  assert.equal(authorizeSidecarRequest(okReq, fakeRes, 'real-token'), true);
  assert.equal(status, 200);
});
