import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import http from 'node:http';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import {
  KUBEA_REQUEST_ID_HEADER,
  buildPiModel,
  createProtocolStreamFn,
} from '../src/harness/pi/models.ts';
import {
  SessionEntryConflictError,
  computeStablePayloadSha256,
  createLocalSessionStore,
  createRemoteSessionStore,
  entriesToHistoryMessages,
  type PiSessionEntry,
} from '../src/harness/pi/sessionStore.ts';
import {
  StepCommitter,
  TurnReplayBuffer,
  formatStepEntryId,
  postStepCommitToGo,
} from '../src/harness/pi/stepCommitter.ts';
import type { SseEvent } from '../src/harness/types.ts';

function makeAssistantMsg(opts: {
  text?: string;
  toolCalls?: Array<{ id: string; name: string; arguments: Record<string, unknown> }>;
  stopReason?: 'stop' | 'toolUse' | 'error' | 'aborted' | 'length';
  errorMessage?: string;
}): AssistantMessage {
  const content: AssistantMessage['content'] = [];
  if (opts.text) content.push({ type: 'text', text: opts.text });
  for (const tc of opts.toolCalls ?? []) {
    content.push({ type: 'toolCall', id: tc.id, name: tc.name, arguments: tc.arguments });
  }
  return {
    role: 'assistant',
    content,
    api: 'anthropic-messages',
    provider: 'anthropic',
    model: '__kubea_main__',
    usage: {
      input: 120,
      output: 30,
      cacheRead: 0,
      cacheWrite: 0,
      totalTokens: 150,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    stopReason: opts.stopReason ?? (opts.toolCalls?.length ? 'toolUse' : 'stop'),
    ...(opts.errorMessage ? { errorMessage: opts.errorMessage } : {}),
    timestamp: Date.now(),
  };
}

function makeFakeStream(msg: AssistantMessage) {
  const s = createAssistantMessageEventStream();
  queueMicrotask(() => {
    s.push({ type: 'start', partial: msg });
    if (msg.stopReason === 'error' || msg.stopReason === 'aborted') {
      s.push({ type: 'error', reason: msg.stopReason, error: msg });
    } else {
      const tb = msg.content.find((b) => b.type === 'text') as { text?: string } | undefined;
      if (tb?.text) s.push({ type: 'text_delta', contentIndex: 0, delta: tb.text, partial: msg });
      s.push({ type: 'done', reason: msg.stopReason === 'toolUse' ? 'toolUse' : 'stop', message: msg });
    }
    s.end();
  });
  return s;
}

test('P3-1: deterministic step entry IDs, identical retries, and 409 payload conflict in local & remote SessionStore', async () => {
  assert.equal(formatStepEntryId('turn-42', 's1', 0), 'step-turn-42-s1-0');
  assert.equal(formatStepEntryId('turn-42', 'terminal', 0), 'step-turn-42-terminal-0');
  const longId = formatStepEntryId('t'.repeat(160), 's12', 3);
  assert.ok(longId.length <= 128 && longId.startsWith('step-'));
  assert.equal(longId, formatStepEntryId('t'.repeat(160), 's12', 3), 'oversized entry IDs must stay deterministic');

  const root = mkdtempSync(join(tmpdir(), 'kubea-p3-step-conflict-'));
  try {
    const local = createLocalSessionStore(root);
    const sid = 'pi:step-retry-1';
    const submittedBatches: PiSessionEntry[][] = [];
    let failFirst = true;

    const flakyStore = {
      mode: 'local' as const,
      listEntries: (s: string, u?: string) => local.listEntries(s, u),
      appendEntries: async (s: string, u: string | undefined, batch: PiSessionEntry[]) => {
        submittedBatches.push(structuredClone(batch));
        if (failFirst) {
          failFirst = false;
          throw new Error('simulated lost ack');
        }
        return local.appendEntries(s, u, batch);
      },
    };

    const committer = new StepCommitter({
      sessionStore: flakyStore,
      sessionId: 'sess-1',
      sdkSessionId: sid,
      effectiveUserId: 'alice',
      turnId: 'turn-1',
      initialParentId: '',
      initialMaxSeq: 0,
      contextLength: 0,
      mainModel: { name: 'claude-sonnet', provider: 'anthropic', api: 'anthropic-messages' },
      thinkingDisplay: 'summarized',
      now: () => 1_700_000_000_000,
    });

    const stepMsgs = [
      { role: 'user', content: 'check pod', timestamp: 1 },
      makeAssistantMsg({ text: 'done', stopReason: 'stop' }),
    ];

    await assert.rejects(() => committer.commitStep({ allTurnMessages: stepMsgs }), /simulated lost ack/);
    assert.equal(committer.getCursor().committedMsgCount, 0, 'failed commit must not advance cursor');

    const res = await committer.commitStep({ allTurnMessages: stepMsgs });
    assert.equal(res.committed.length, 2);
    assert.equal(submittedBatches.length, 2);
    assert.deepEqual(submittedBatches[0], submittedBatches[1], 'retry must send byte-identical entries and digests');
    assert.deepEqual(res.committed.map((e) => e.entry_id), ['step-turn-1-s1-0', 'step-turn-1-s1-1']);

    // Idempotent duplicate of identical payload succeeds with 0 new rows
    assert.equal(await local.appendEntries(sid, 'alice', res.committed), 0);

    // Same entry_id with DIFFERENT payload -> 409 SessionEntryConflictError
    const tampered: PiSessionEntry = {
      ...res.committed[0],
      payload: { ...(res.committed[0].payload as Record<string, unknown>), content: 'TAMPERED' },
    };
    await assert.rejects(
      () => local.appendEntries(sid, 'alice', [tampered]),
      (err: unknown) => err instanceof SessionEntryConflictError && err.status === 409,
    );

    // Remote SessionStore maps HTTP 409 to SessionEntryConflictError without retrying
    let remoteCalls = 0;
    const remoteStore = createRemoteSessionStore({
      bffUrl: 'http://mock.invalid',
      sidecarToken: 'tok',
      fetchFn: async () => {
        remoteCalls++;
        return new Response('entry_payload_conflict', { status: 409 });
      },
    });
    await assert.rejects(
      () => remoteStore.appendEntries(sid, 'alice', [tampered]),
      (err: unknown) => err instanceof SessionEntryConflictError && err.status === 409,
    );
    assert.equal(remoteCalls, 1, '409 conflict must not retry');
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('P3-1: finishTurn commits each step synchronously BEFORE next step starts, persists steer & compaction, and emits turn_terminal', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-p3-sync-step-'));
  try {
    const store = createLocalSessionStore(root);
    const sid = 'pi:sync-step';
    let llmCall = 0;
    let persistedCountBeforeStep2 = -1;
    let persistedCountBeforeStep3 = -1;

    const harness = createPiHarness({
      sessionStore: store,
      resolveK8sMcp: async () => null,
      mcpBridge: {
        prepareTurn: async () => ({
          tools: [
            {
              name: 'mcp__kubea__get_events',
              label: 'get_events',
              description: 'Read events',
              parameters: { type: 'object', properties: {} },
              execute: async () => ({ content: [{ type: 'text', text: 'Warning OOMKilled api-0' }], details: undefined }),
            },
          ],
          kubeaToolCount: 1,
          k8sToolCount: 0,
          close: async () => {},
        }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
      },
      postAudit: () => {},
      streamFnFactory: () => async () => {
        llmCall++;
        if (llmCall === 2) {
          persistedCountBeforeStep2 = (await store.listEntries(sid, 'alice')).length;
        } else if (llmCall === 3) {
          persistedCountBeforeStep3 = (await store.listEntries(sid, 'alice')).length;
        }
        if (llmCall === 1) {
          return makeFakeStream(
            makeAssistantMsg({
              text: 'Checking events...',
              toolCalls: [{ id: 'tc-1', name: 'mcp__kubea__get_events', arguments: {} }],
              stopReason: 'toolUse',
            }),
          );
        }
        if (llmCall === 2) {
          return makeFakeStream(makeAssistantMsg({ text: 'Intermediate answer before follow-up', stopReason: 'stop' }));
        }
        return makeFakeStream(makeAssistantMsg({ text: 'Final verified answer after follow-up', stopReason: 'stop' }));
      },
    });

    const events: SseEvent[] = [];
    let queuedFollowUp = false;
    await harness.runTurn(
      {
        session_id: 'sync-step-sess',
        sdk_session_id: sid,
        turn_id: 'turn-sync-1',
        user_id: 'alice',
        message: 'diagnose restart',
        execution_scope: { user_id: 'alice', allowed_mcp_tools: ['mcp__kubea__get_events'] },
      },
      (ev) => {
        events.push(ev);
        if (llmCall === 2 && !queuedFollowUp && ev.event === 'message_delta') {
          queuedFollowUp = true;
          assert.equal(harness.steerSession('sync-step-sess', 'also summarize root cause', 'follow_up', 'turn-sync-1').ok, true);
        }
      },
      new AbortController().signal,
    );

    assert.equal(llmCall, 3);
    assert.equal(persistedCountBeforeStep2, 3, 'step 1 [user, assistant(toolCall), toolResult] must be persisted BEFORE step 2 starts');
    assert.equal(persistedCountBeforeStep3, 4, 'step 2 intermediate assistant must be persisted BEFORE step 3 starts');

    const stored = await store.listEntries(sid, 'alice');
    const terminal = stored.find((e) => e.entry_type === 'turn_terminal');
    assert.ok(terminal, 'must persist explicit turn_terminal entry');
    const termPayload = terminal.payload as { turn_id: string; status: string; final_entry_id: string };
    assert.equal(termPayload.turn_id, 'turn-sync-1');
    assert.equal(termPayload.status, 'completed');
    assert.equal(termPayload.final_entry_id, 'step-turn-sync-1-s3-1');

    // Old-client recovery safety (§7.1): intermediate step 2 assistant MUST omit stop_reason='stop',
    // while raw stored entry retains stopReason='stop', and ONLY final_entry_id exposes stop_reason='stop'!
    const step2Raw = stored.find((e) => e.entry_id === 'step-turn-sync-1-s2-0');
    assert.equal((step2Raw?.payload as { stopReason?: string }).stopReason, 'stop', 'raw audit entry preserves stopReason');

    const projected = entriesToHistoryMessages(stored);
    const assistants = projected.filter((m) => m.role === 'assistant');
    assert.equal(assistants.length, 3);
    assert.equal(assistants[0].stop_reason, 'toolUse');
    assert.equal(assistants[1].stop_reason, undefined, 'intermediate non-terminal assistant must omit stop_reason=stop');
    assert.equal(assistants[2].stop_reason, 'stop', 'final_entry_id of completed turn exposes stop_reason=stop');
    assert.equal(events.at(-1)?.event, 'done');
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('P3-1: old-client recovery guard omits stop_reason on crashed/unterminated step turns while keeping legacy sessions verbatim', () => {
  const crashedStepEntries: PiSessionEntry[] = [
    {
      session_id: 'pi:crash',
      user_id: 'u1',
      entry_id: 'step-t1-s1-0',
      parent_id: '',
      seq: 1,
      entry_type: 'message',
      payload: { role: 'user', content: 'hi', _kubea_turn_id: 't1', _kubea_step_id: 's1' },
      created_at: new Date().toISOString(),
    },
    {
      session_id: 'pi:crash',
      user_id: 'u1',
      entry_id: 'step-t1-s1-1',
      parent_id: 'step-t1-s1-0',
      seq: 2,
      entry_type: 'message',
      payload: {
        role: 'assistant',
        content: [{ type: 'text', text: 'draft before crash' }],
        stopReason: 'stop',
        _kubea_turn_id: 't1',
        _kubea_step_id: 's1',
      },
      created_at: new Date().toISOString(),
    },
  ];
  const crashedMsgs = entriesToHistoryMessages(crashedStepEntries);
  assert.equal(crashedMsgs[1].role, 'assistant');
  assert.equal(crashedMsgs[1].stop_reason, undefined, 'unterminated step turn must NEVER expose stop_reason=stop');

  // Legacy turn without turn_terminal or step- protocol preserves stop_reason='stop' verbatim
  const legacyEntries: PiSessionEntry[] = [
    {
      session_id: 'pi:legacy',
      user_id: 'u1',
      entry_id: 'ent-abc123',
      parent_id: '',
      seq: 1,
      entry_type: 'message',
      payload: {
        role: 'assistant',
        content: [{ type: 'text', text: 'legacy final' }],
        stopReason: 'stop',
        _kubea_turn_id: 'legacy-t1',
      },
      created_at: new Date().toISOString(),
    },
  ];
  assert.equal(entriesToHistoryMessages(legacyEntries)[0].stop_reason, 'stop');
});

test('P3-1: drainAndFlush shares commitCursor with finishTurn and timeout NEVER fakes success', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-p3-drain-'));
  try {
    const local = createLocalSessionStore(root);
    let releaseSecondStep!: () => void;
    let step2Started!: () => void;
    const step2Ready = new Promise<void>((r) => { step2Started = r; });
    let calls = 0;

    const harness = createPiHarness({
      sessionStore: local,
      resolveK8sMcp: async () => null,
      mcpBridge: {
        prepareTurn: async () => ({
          tools: [
            {
              name: 'mcp__kubea__get_events',
              label: 'get_events',
              description: 'read events',
              parameters: { type: 'object', properties: {} },
              execute: async () => ({ content: [{ type: 'text', text: 'ok' }], details: undefined }),
            },
          ],
          kubeaToolCount: 1,
          k8sToolCount: 0,
          close: async () => {},
        }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
      },
      postAudit: () => {},
      streamFnFactory: () => (_model, _ctx, opts) => {
        calls++;
        if (calls === 1) {
          return makeFakeStream(
            makeAssistantMsg({
              toolCalls: [{ id: 'tc-d1', name: 'mcp__kubea__get_events', arguments: {} }],
              stopReason: 'toolUse',
            }),
          );
        }
        step2Started();
        const s = createAssistantMessageEventStream();
        const onAbort = () => {
          const abMsg = makeAssistantMsg({ text: 'partial', stopReason: 'aborted' });
          s.push({ type: 'error', reason: 'aborted', error: abMsg });
          s.end();
        };
        if (opts?.signal?.aborted) queueMicrotask(onAbort);
        else opts?.signal?.addEventListener('abort', onAbort, { once: true });
        releaseSecondStep = () => onAbort();
        return s;
      },
    });

    const sid = 'pi:drain-test';
    const turnPromise = harness.runTurn(
      {
        session_id: 'drain-sess',
        sdk_session_id: sid,
        turn_id: 'turn-drain-1',
        user_id: 'alice',
        message: 'run diagnostic',
        execution_scope: { user_id: 'alice', allowed_mcp_tools: ['mcp__kubea__get_events'] },
      },
      () => {},
      new AbortController().signal,
    );

    await step2Ready;
    const drainRes = await harness.drainAndFlush!(2000);
    await turnPromise;
    assert.equal(drainRes.drained, true);
    assert.equal(drainRes.timedOut, false);

    const saved = await local.listEntries(sid, 'alice');
    const uniqueIds = new Set(saved.map((e) => e.entry_id));
    assert.equal(uniqueIds.size, saved.length, 'shared commitCursor must produce zero duplicate entry IDs');
    const term = saved.find((e) => e.entry_type === 'turn_terminal');
    assert.ok(term);
    assert.equal((term.payload as { status: string }).status, 'interrupted');

    // Stuck storage timeout NEVER fakes success or advances cursor
    const stuckCommitter = new StepCommitter({
      sessionStore: {
        mode: 'remote',
        listEntries: async () => [],
        appendEntries: () => new Promise<number>(() => {}),
      },
      sessionId: 's-stuck',
      sdkSessionId: 'pi:stuck',
      effectiveUserId: 'alice',
      turnId: 'turn-stuck',
      initialParentId: '',
      initialMaxSeq: 0,
      contextLength: 0,
      mainModel: { name: 'm', provider: 'anthropic', api: 'anthropic-messages' },
      thinkingDisplay: 'summarized',
    });
    const timedOutRes = await stuckCommitter.drainAndFlush({
      getMessages: () => [{ role: 'user', content: 'hello' }],
      timeoutMs: 40,
    });
    assert.equal(timedOutRes.ok, false);
    assert.equal(timedOutRes.timedOut, true);
    assert.equal(stuckCommitter.getCursor().terminalCommitted, false, 'timeout must NEVER mark terminalCommitted=true');
    assert.equal(stuckCommitter.getCursor().committedMsgCount, 0, 'timeout must NEVER advance cursor');
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('HA step entries follow the new owner generation and never use unfenced history writes', async () => {
  const observed: number[] = [];
  const committer = new StepCommitter({
    sessionStore: { mode: 'remote', listEntries: async () => [], appendEntries: async () => assert.fail('unfenced append') },
    sessionId: 's1', sdkSessionId: 'pi:1', turnId: 't1', effectiveUserId: 'alice',
    initialParentId: '', initialMaxSeq: 0, contextLength: 0, leaseGeneration: 1,
    mainModel: { name: 'test', provider: 'test', api: 'anthropic-messages' }, thinkingDisplay: 'summarized',
    notifyStepCommit: async (payload) => {
      observed.push(payload.lease_generation);
      assert.ok(payload.entries.length);
      assert.equal(payload.entries.at(-1)?.seq, payload.last_entry_seq);
      if (payload.status === 'final') {
        assert.equal((payload.entries.at(-1)?.payload as { lease_generation: number }).lease_generation, 3);
      }
    },
  });
  const messages = [{ role: 'user', content: 'check', timestamp: 1 }];
  await committer.commitStep({ allTurnMessages: messages });
  committer.advanceLeaseGeneration(3);
  committer.advanceLeaseGeneration(2);
  await committer.commitStep({ allTurnMessages: messages, finalize: { status: 'completed' } });
  assert.deepEqual(observed, [1, 3]);
});

test('P3-3: Go step-commit 409 stale_generation fencing halts turn without advancing', async () => {
  let stepCommitCalls = 0;
  let historyWrites = 0;
  const mockGo = http.createServer((req, res) => {
    if (req.url === '/api/agent/internal/turns/step-commit') {
      stepCommitCalls++;
      res.writeHead(409, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'stale_generation' }));
      return;
    }
    res.writeHead(404);
    res.end();
  });
  await new Promise<void>((r) => mockGo.listen(0, '127.0.0.1', r));
  try {
    const port = (mockGo.address() as { port: number }).port;
    const bffUrl = `http://127.0.0.1:${port}`;
    let llmCalls = 0;
    const harness = createPiHarness({
      sessionStore: { mode: 'remote', listEntries: async () => [], appendEntries: async (_s, _u, batch) => { historyWrites++; return batch.length; } },
      resolveK8sMcp: async () => null,
      mcpBridge: {
        prepareTurn: async () => ({
          tools: [{ name: 'mcp__kubea__get_events', label: 'e', description: 'e', parameters: { type: 'object', properties: {} }, execute: async () => ({ content: [{ type: 'text', text: 'ok' }], details: undefined }) }],
          kubeaToolCount: 1,
          k8sToolCount: 0,
          close: async () => {},
        }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
      },
      notifyStepCommit: (payload) => postStepCommitToGo({ bffUrl, sidecarToken: 'sc-tok', payload }),
      streamFnFactory: () => () => {
        llmCalls++;
        return makeFakeStream(makeAssistantMsg({ toolCalls: [{ id: 'tc-f1', name: 'mcp__kubea__get_events', arguments: {} }], stopReason: 'toolUse' }));
      },
    });
    const terminals: string[] = [];
    await harness.runTurn(
      {
        session_id: 's-fence',
        turn_id: 't-fence',
        lease_generation: 1,
        message: 'check',
        execution_scope: { user_id: 'u1', allowed_mcp_tools: ['mcp__kubea__get_events'] },
      },
      (e) => {
        if (e.event === 'done' || e.event === 'error') terminals.push((e.data as { code?: string }).code ?? e.event);
      },
      new AbortController().signal,
    );
    assert.equal(stepCommitCalls, 1);
    assert.equal(historyWrites, 0, 'stale generation must be rejected before any history write');
    assert.equal(llmCalls, 1, 'stale_generation 409 must halt turn before step 2');
    assert.deepEqual(terminals, ['session_storage_failed']);
  } finally {
    await new Promise<void>((r) => mockGo.close(() => r()));
  }
});

test('P3-3: TurnReplayBuffer bounded 512 ring buffer, truncation semantics, and HTTP GET /session/:id/replay', async () => {
  const ring = new TurnReplayBuffer({ sessionId: 's1', turnId: 't1', maxEvents: 5 });
  for (let i = 1; i <= 7; i++) {
    ring.record({ event: 'message_delta', data: { text: `chunk-${i}` } });
  }
  const r0 = ring.replay(0);
  assert.equal(r0.truncated, true, 'after_seq=0 with oldest_seq=3 must report truncated=true');
  assert.equal(r0.oldest_seq, 3);
  assert.equal(r0.latest_seq, 7);
  assert.deepEqual(r0.events.map((e) => e.seq), [3, 4, 5, 6, 7]);

  const r2 = ring.replay(2);
  assert.equal(r2.truncated, false, 'after_seq=2 needs seq 3 which equals oldest_seq=3 (complete!)');
  assert.deepEqual(r2.events.map((e) => e.seq), [3, 4, 5, 6, 7]);

  const r5 = ring.replay(5);
  assert.equal(r5.truncated, false);
  assert.deepEqual(r5.events.map((e) => e.seq), [6, 7]);

  const r7 = ring.replay(7);
  assert.equal(r7.truncated, false);
  assert.deepEqual(r7.events, []);

  // Verify live HTTP GET /session/:id/replay enforces SIDECAR_TOKEN and returns valid replay payload
  const srv = http.createServer();
  await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
  const port = (srv.address() as { port: number }).port;
  await new Promise<void>((r) => srv.close(() => r()));

  const child = spawn(process.execPath, ['--import', 'tsx', 'src/index.ts'], {
    cwd: new URL('..', import.meta.url),
    env: { ...process.env, PORT: String(port), SIDECAR_TOKEN: 'p3-replay-tok', K8S_MCP_ENABLED: 'false' },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  try {
    let ready = false;
    // Cold tsx startup in the Linux image can take six seconds before listening.
    const startup = AbortSignal.timeout(10_000);
    while (!startup.aborted && child.exitCode === null && child.signalCode === null) {
      try { if ((await fetch(`http://127.0.0.1:${port}/readyz`, { signal: startup })).ok) { ready = true; break; } } catch { /* wait */ }
      await new Promise((r) => setTimeout(r, 100));
    }
    assert.equal(ready, true, `sidecar not ready within 10s (exit=${child.exitCode}, signal=${child.signalCode})`);

    const unauth = await fetch(`http://127.0.0.1:${port}/session/s1/replay?turn_id=t1`);
    assert.equal(unauth.status, 401);

    const noTurn = await fetch(`http://127.0.0.1:${port}/session/s1/replay`, {
      headers: { authorization: 'Bearer p3-replay-tok' },
    });
    assert.equal(noTurn.status, 400);

    const missing = await fetch(`http://127.0.0.1:${port}/session/s1/replay?turn_id=t-missing`, {
      headers: { authorization: 'Bearer p3-replay-tok' },
    });
    assert.equal(missing.status, 404);

    // Trigger a Pi turn that immediately records `init` + `error` into the replay ring buffer
    const chatRes = await fetch(`http://127.0.0.1:${port}/chat`, {
      method: 'POST',
      headers: { authorization: 'Bearer p3-replay-tok', 'content-type': 'application/json' },
      body: JSON.stringify({
        session_id: 'replay-http-sess',
        turn_id: 'turn-http-1',
        message: 'hello',
        credentials: { base_url: 'http://127.0.0.1:1', api_key: 'k', model: 'claude-sonnet' },
        settings: { max_retries: 0 },
      }),
    });
    await chatRes.text();

    const replayRes = await fetch(
      `http://127.0.0.1:${port}/session/replay-http-sess/replay?turn_id=turn-http-1&after_seq=0`,
      { headers: { authorization: 'Bearer p3-replay-tok' } },
    );
    assert.equal(replayRes.status, 200);
    const replayBody = (await replayRes.json()) as { events: Array<{ seq: number; event: string }>; truncated: boolean; oldest_seq: number; latest_seq: number };
    assert.equal(replayBody.truncated, false);
    assert.equal(replayBody.oldest_seq, 1);
    assert.ok(replayBody.latest_seq >= 1);
    assert.equal(replayBody.events[0].event, 'init');

    const afterFirst = await fetch(
      `http://127.0.0.1:${port}/session/replay-http-sess/replay?turn_id=turn-http-1&after_seq=1`,
      { headers: { authorization: 'Bearer p3-replay-tok' } },
    );
    const afterBody = (await afterFirst.json()) as { events: Array<{ seq: number }> };
    assert.ok(afterBody.events.every((e) => e.seq > 1));
  } finally {
    if (child.exitCode === null && child.signalCode === null) {
      const exited = new Promise<void>((r) => child.once('exit', () => r()));
      child.kill('SIGTERM');
      await exited;
    }
  }
});

test('P3-2: createProtocolStreamFn attaches unique X-Kubea-Request-Id per call, per subagent, and per internal retry', async () => {
  const seenIds: string[] = [];
  let attempt = 0;
  const mockFetch: typeof fetch = async (_input, init) => {
    attempt++;
    const reqId = new Headers(init?.headers).get(KUBEA_REQUEST_ID_HEADER) ?? '';
    seenIds.push(reqId);
    if (attempt === 1) {
      // Retryable 500 triggers SDK retry with a brand-new X-Kubea-Request-Id!
      return new Response(JSON.stringify({ error: { message: 'transient 500' } }), {
        status: 500,
        headers: { 'content-type': 'application/json' },
      });
    }
    return new Response(JSON.stringify({ error: { message: 'terminal 400' } }), {
      status: 400,
      headers: { 'content-type': 'application/json' },
    });
  };

  const mainStream = createProtocolStreamFn({
    apiKey: 'tok',
    maxRetries: 1,
    requestIdPrefix: 'main',
    fetchFn: mockFetch,
  });
  const subStream = createProtocolStreamFn({
    apiKey: 'tok',
    maxRetries: 0,
    requestIdPrefix: 'sub',
    fetchFn: mockFetch,
  });

  const modelMain = buildPiModel({ apiProtocol: 'openai-completions', role: 'main', usingLlmRouter: true, baseUrl: 'http://127.0.0.1:1/router' });
  const modelSub = buildPiModel({ apiProtocol: 'anthropic-messages', role: 'sub', usingLlmRouter: true, baseUrl: 'http://127.0.0.1:1/router' });
  const ctx = { messages: [{ role: 'user' as const, content: 'ping', timestamp: Date.now() }] };

  const out1 = await mainStream(modelMain, ctx, {});
  await out1.result();
  const out2 = await subStream(modelSub, ctx, {});
  await out2.result();
  const out3 = await subStream(modelSub, ctx, {});
  await out3.result();

  assert.equal(seenIds.length, 4, 'attempt 1 (500) + retry attempt 2 (400) + 2 distinct subagent calls = 4 HTTP requests');
  assert.ok(seenIds.every((id) => id.length >= 16), 'every LLM HTTP request must carry X-Kubea-Request-Id');
  assert.equal(new Set(seenIds).size, 4, 'every retry and subagent request must have a globally distinct X-Kubea-Request-Id');
  assert.ok(seenIds[0].startsWith('main-') && seenIds[1].startsWith('main-'));
  assert.ok(seenIds[2].startsWith('sub-') && seenIds[3].startsWith('sub-'));
  assert.equal(
    computeStablePayloadSha256('message', { b: 2, a: 1 }),
    computeStablePayloadSha256('message', { a: 1, b: 2 }),
    'canonical SHA-256 digest must be key-order independent',
  );
});
