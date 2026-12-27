import assert from 'node:assert/strict';
import { test } from 'node:test';
import { mkdtemp, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import type { AgentMessage } from '@earendil-works/pi-agent-core';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import { createCompactionTracker } from '../src/harness/pi/compaction.ts';
import { readPiSessionMessagesDetailed } from '../src/harness/pi/sessionReadback.ts';
import {
  createLocalSessionStore, createRemoteSessionStore, createSessionStore, entriesToHistoryMessages,
  type PiSessionEntry,
} from '../src/harness/pi/sessionStore.ts';

const remote = { bffUrl: 'http://mock.invalid', sidecarToken: '' };
const sid = 'pi:recovery';
function entry(seq: number, content: string): PiSessionEntry {
  return {
    session_id: sid, user_id: '用户', entry_id: 'e' + seq, parent_id: seq === 1 ? '' : 'e' + (seq - 1),
    seq, entry_type: 'message', payload: { role: 'user', content }, created_at: new Date().toISOString(),
  };
}

test('Pi history exposes only known assistant stop reasons and never provider error details', () => {
  const reasons = ['stop', 'error', 'aborted', 'length', 'toolUse'];
  const entries = [...reasons, 'pending', 'deferred', 'unknown', undefined].map((stopReason, i) => ({
    ...entry(i + 1, ''),
    payload: {
      role: 'assistant', content: [{ type: 'text', text: 'partial' }],
      stopReason, errorMessage: 'private provider details',
    },
  }));
  const messages = entriesToHistoryMessages([
    ...entries,
    { ...entry(entries.length + 1, ''), payload: { role: 'user', content: 'next', stopReason: 'stop' } },
  ]);
  assert.deepEqual(messages.slice(0, reasons.length), reasons.map(stop_reason => ({
    role: 'assistant', text: 'partial', tools: [], results: [], stop_reason,
  })));
  assert.equal(messages.length, entries.length + 1);
  for (const msg of messages.slice(reasons.length)) assert.ok(!('stop_reason' in msg));
  assert.ok(!JSON.stringify(messages).includes('private provider details'));
});

test('Pi 历史仅移除旧回合开头的自动上下文，保留正文、附件、追问与模型输出', () => {
  const prefix = '[当前上下文] 集群: TST-1\n\n';
  const original = '请检查 TST-1\n\n---\n用户本轮上传了以下文件到当前工作目录：\n- ./a.txt';
  const literal = prefix + '这是追问引用的原文';
  const entries = [
    { role: 'user', _kubea_turn_id: 'one', content: [{ type: 'text', text: prefix + original }] },
    { role: 'assistant', _kubea_turn_id: 'one', content: [{ type: 'text', text: literal }] },
    { role: 'user', _kubea_turn_id: 'one', content: literal },
    { role: 'user', _kubea_turn_id: 'two', content: '[当前上下文] 集群: TST-1，命名空间: ops，告警: {"title":"a，b"}\n\n' + literal },
    { role: 'user', content: prefix + '旧版无回合 ID' },
    { role: 'user', content: '用户手写的 ' + prefix + '说明' },
    { role: 'user', content: '[当前上下文] 集群: TST-1 这只是标题\n\n不要删' },
  ].map((payload, i) => ({ ...entry(i + 1, ''), payload }));
  const messages = entriesToHistoryMessages(entries);
  assert.deepEqual(messages.map(m => m.text), [
    original, literal, literal, literal, '旧版无回合 ID',
    '用户手写的 ' + prefix + '说明', '[当前上下文] 集群: TST-1 这只是标题\n\n不要删',
  ]);
});

test('Pi history keeps an empty failure after a same-turn stop when reloading JSONL', async (t) => {
  const baseDir = await mkdtemp(join(tmpdir(), 'pi-recovery-'));
  t.after(() => rm(baseDir, { recursive: true, force: true, maxRetries: 3 }));
  const store = createLocalSessionStore(baseDir);
  const entries = [
    ['t1', 'stop', 'first'], ['t1', 'error', ''],
    ['t2', 'stop', 'second'], ['t2', 'aborted', ''],
    ['t3', 'stop', 'third'], ['t3', 'deferred', ''],
  ].map(([turnId, stopReason, text], i) => ({
    ...entry(i + 1, ''),
    payload: {
      role: 'assistant', _kubea_turn_id: turnId, stopReason,
      content: text ? [{ type: 'text', text }] : [],
    },
  }));
  await store.appendEntries(sid, '用户', entries);
  const { messages } = await readPiSessionMessagesDetailed(store, sid, {
    userId: '用户', workspaceCwd: '', claudeConfigDir: '',
  });
  assert.deepEqual(messages.map(m => [m.turn_id, m.stop_reason, m.text]), [
    ['t1', 'stop', 'first'], ['t1', 'error', ''],
    ['t2', 'stop', 'second'], ['t2', 'aborted', ''],
    ['t3', 'stop', 'third'], ['t3', undefined, ''],
  ]);
});

test('remote history batches by serialized bytes and retries a lost acknowledgement with identical entry IDs', async () => {
  const bodies: string[] = [];
  const store = createRemoteSessionStore({
    ...remote, fetchFn: async (_, init) => {
      const raw = String(init?.body);
      bodies.push(raw);
      const { entries } = JSON.parse(raw);
      if (bodies.length === 2) throw new Error('connection lost after commit');
      if (bodies.length === 3) return new Response('{"data":');
      return Response.json({ data: { count: entries.length } });
    },
  });
  const large = '数'.repeat(750_000);
  assert.equal(await store.appendEntries(sid, '用户', [entry(1, large), entry(2, large), entry(3, 'end')]), 3);
  assert.equal(bodies.length, 4);
  assert.ok(bodies.every((body) => Buffer.byteLength(body) <= 4 * 1024 * 1024));
  assert.equal(bodies[1] === bodies[2], true);
  assert.equal(bodies[2] === bodies[3], true);
  assert.deepEqual(JSON.parse(bodies[1]).entries.map((e: PiSessionEntry) => e.entry_id), ['e2', 'e3']);
  await assert.rejects(store.appendEntries(sid, '用户', [entry(4, 'abc'), entry(5, large + large)]), /4 MiB/);
  assert.equal(bodies.length, 4, 'preflight rejects an oversized item before the first POST');
});

test('Pi does not emit done or replay a model request on a failed history write', async () => {
  let calls = 0;
  let writes = 0;
  const harness = createPiHarness({
    sessionStore: createRemoteSessionStore({
      ...remote, fetchFn: async () => {
        writes++;
        return new Response('denied', { status: 413 });
      },
    }),
    mcpBridge: {
      prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
      clearCache: () => {}, cachedEntryCount: () => 0,
    },
    resolveK8sMcp: async () => null,
    streamFnFactory: () => () => {
      calls++;
      const stream = createAssistantMessageEventStream();
      const message: AssistantMessage = {
        role: 'assistant', content: [{ type: 'text', text: 'ok' }], stopReason: 'stop', timestamp: Date.now(),
        api: 'anthropic-messages', provider: 'anthropic', model: '__kubea_main__',
        usage: { input: 1, output: 1, totalTokens: 2, cacheRead: 0, cacheWrite: 0,
          cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
      };
      stream.push({ type: 'start', partial: message });
      stream.push({ type: 'done', reason: 'stop', message });
      stream.end();
      return stream;
    },
  });
  const terminal: string[] = [];
  await harness.runTurn({
    session_id: 'test-recovery', message: 'hello', llm_router_url: remote.bffUrl, llm_router_token: 'test',
  }, (event) => {
    if (['done', 'error', 'max_turns_paused'].includes(event.event)) {
      terminal.push((event.data as { code?: string }).code ?? event.event);
    }
  }, new AbortController().signal);
  assert.equal(writes, 1);
  assert.equal(calls, 1);
  assert.deepEqual(terminal, ['session_storage_failed']);
  assert.equal(harness.activeSessionCount(), 0);
});

for (const reason of ['stop', 'length', 'error', 'aborted'] as const) {
  test(`Pi 按已消费追问的最后一次模型结束原因收口：${reason}`, async () => {
    const entries: PiSessionEntry[] = [];
    const terminals: string[] = [];
    let calls = 0;
    const harness = createPiHarness({
      sessionStore: { mode: 'local', listEntries: async () => [], appendEntries: async (_, __, batch) => entries.push(...batch) },
      resolveK8sMcp: async () => null,
      mcpBridge: {
        prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
        clearCache: () => {}, cachedEntryCount: () => 0,
      },
      streamFnFactory: () => () => {
        const stream = createAssistantMessageEventStream();
        const stopReason = ++calls === 1 ? (reason === 'stop' ? 'length' : 'stop') : reason;
        const message: AssistantMessage = {
          role: 'assistant', content: [{ type: 'text', text: '部分正文' }], stopReason, timestamp: Date.now(),
          api: 'anthropic-messages', provider: 'anthropic', model: '__kubea_main__',
          usage: { input: 1, output: 1, totalTokens: 2, cacheRead: 0, cacheWrite: 0,
            cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
        };
        stream.push({ type: 'start', partial: message });
        stream.push({ type: 'text_delta', contentIndex: 0, delta: '部分正文', partial: message });
        if (stopReason === 'error' || stopReason === 'aborted') {
          stream.push({ type: 'error', reason: stopReason, error: message });
        } else {
          stream.push({ type: 'done', reason: stopReason, message });
        }
        stream.end();
        return stream;
      },
    });
    const req = { session_id: 'recovery', turn_id: 'turn', message: '检查', max_turns: 4 };
    await harness.runTurn(req, e => {
      if (e.event === 'message_delta' && calls === 1) {
        assert.ok(harness.steerSession(req.session_id, '继续', 'follow_up', req.turn_id).ok);
      }
      if (['error', 'done', 'max_turns_paused'].includes(e.event)) {
        terminals.push((e.data as { code?: string }).code ?? e.event);
      }
    }, new AbortController().signal);
    assert.equal(calls, 2);
    assert.equal(entriesToHistoryMessages(entries).at(-1)?.stop_reason, reason);
    assert.deepEqual(terminals, [{ stop: 'done', length: 'output_truncated', error: 'stream_error', aborted: 'aborted' }[reason]]);
  });
}

test('compaction and resume retain complete parallel tool batches and keep original history', async () => {
  const old = [
    { role: 'user', content: 'x'.repeat(28000) },
    { role: 'assistant', content: [{ type: 'text', text: 'done' }] },
  ];
  const recent = [
    { role: 'user', content: 'diagnose' },
    { role: 'assistant', content: ['a', 'b'].map(id => ({ type: 'toolCall', name: 'test', arguments: {}, id })) },
    ...['a', 'b'].map(toolCallId => ({
      role: 'toolResult', toolName: 'test', toolCallId, content: [{ type: 'text', text: 'r'.repeat(5000) }],
    })),
    { role: 'user', content: 'continue' },
  ];
  const messages = [{ role: 'system', content: 'prompt' }, ...old, ...recent] as AgentMessage[];
  const history: PiSessionEntry[] = [...old, ...recent].map((payload, i) => ({ ...entry(i + 1, ''), payload }));
  let summaries = 0;
  const opts = { contextWindow: 8000, keepRecentTokens: 3200, summarize: async () => { summaries++; return 'summary'; } };
  const tracker = createCompactionTracker([]);
  const compressed = await tracker.transform(messages, opts);
  assert.equal(compressed[0].role, 'system');
  assert.deepEqual(compressed.slice(2), recent);
  assert.ok(tracker.pending);
  history.push({ ...entry(8, ''), entry_type: 'compaction', payload: tracker.pending });
  const restored = createCompactionTracker(history);
  assert.deepEqual(await restored.transform(messages, opts), compressed);
  assert.equal(summaries, 1);
  assert.equal(restored.pending, undefined);
  assert.equal(entriesToHistoryMessages(history)[0].text, old[0].content);
});

test('one long diagnostic turn preserves the last complete tool batch and never emits an orphan result', async () => {
  const messages = [
    { role: 'user', content: 'diagnose' },
    { role: 'assistant', content: [{ type: 'toolCall', name: 'test', arguments: {}, id: 'old' }] },
    { role: 'toolResult', toolCallId: 'old', content: [{ type: 'text', text: 'a'.repeat(28000) }] },
    { role: 'assistant', content: ['a', 'b'].map(id => ({ type: 'toolCall', name: 'test', arguments: {}, id })) },
    ...['a', 'b'].map(toolCallId => ({
      role: 'toolResult', toolName: 'test', toolCallId, content: [{ type: 'text', text: 'r'.repeat(5500) }],
    })),
  ] as AgentMessage[];
  const tracker = createCompactionTracker([]);
  const out = await tracker.transform(messages, { contextWindow: 8000 });
  assert.deepEqual(out.slice(1), messages.slice(3));
});

test('remote mode migrates the missing JSONL suffix and keeps the source intact', async (t) => {
  const baseDir = await mkdtemp(join(tmpdir(), 'pi-recovery-'));
  t.after(() => rm(baseDir, { recursive: true, force: true, maxRetries: 3 }));
  const local = createLocalSessionStore(baseDir);
  const entries = [entry(1, 'old'), entry(2, 'new')];
  await local.appendEntries(sid, '用户', entries);
  const stored = [entries[0]];
  let posts = 0;
  const fetchFn = async (_: unknown, init?: RequestInit) => {
    if (init?.method === 'POST') {
      const batch = JSON.parse(String(init.body)).entries;
      stored.push(...batch);
      posts++;
      return Response.json({ data: { count: batch.length } });
    }
    return Response.json({ data: { entries: stored } });
  };
  const store = createSessionStore({ ...remote, mode: 'remote', baseDir, fetchFn });
  assert.equal((await store.listEntries(sid, '用户')).length, 2);
  assert.equal((await store.listEntries(sid, '用户')).length, 2);
  assert.equal(posts, 1);
  assert.deepEqual(await local.listEntries(sid, '用户'), entries);
  stored[1].entry_id = 'other-branch';
  await assert.rejects(store.listEntries(sid, '用户'), /不一致/);
  stored.push(entry(3, 'extra'));
  await assert.rejects(store.listEntries(sid, '用户'), /不一致/);
  stored[1].entry_id = entries[1].entry_id;
  assert.equal((await store.listEntries(sid, '用户')).length, 3);
  await local.appendEntries(sid, '用户', [{ ...entry(3, 'private'), user_id: 'other' }]);
  await assert.rejects(store.listEntries(sid, '用户'), /归属不匹配/);
  assert.equal(posts, 1);
});
