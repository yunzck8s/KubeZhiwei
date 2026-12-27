import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test, type TestContext } from 'node:test';
import { config } from '../src/config.ts';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import { buildTurnPersistEntries, createLocalSessionStore, type SessionStore } from '../src/harness/pi/sessionStore.ts';
import { resolveUserWorkspacePath } from '../src/userConfigDir.ts';

// Two valid 2x2 PNGs, plus the first 72 bytes of a synthetic screenshot truncated inside IDAT.
const prior = 'iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAIAAAD91JpzAAAACXBIWXMAAAPoAAAD6AG1e1JrAAAAE0lEQVQImWP4z8DwnwGM/zMwAAAf7gP9qS/A4gAAAABJRU5ErkJggg==';
const fresh = 'iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAIAAAD91JpzAAAACXBIWXMAAAPoAAAD6AG1e1JrAAAAD0lEQVQImWNgaGAAIQgFAA4OAgHj5clFAAAAAElFTkSuQmCC';
const broken = 'iVBORw0KGgoAAAANSUhEUgAAA+gAAAIcCAYAAABl14RfAAAQAElEQVR4AezdB4AURb7H8f/onRgRw2HOeuZ8Zj3zneE8PXPG';
const sdkSessionId = 'pi:vision-history';
const user = 'alice';
const image = (data: string) => ({ type: 'image', mimeType: 'image/png', data });

function success() {
  const frames = [
    { type: 'message_start', message: { id: 'msg_test', type: 'message', role: 'assistant', model: 'vision',
      content: [], usage: { input_tokens: 10, output_tokens: 0 } } },
    { type: 'content_block_start', index: 0, content_block: { type: 'text', text: '' } },
    { type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: 'OK' } },
    { type: 'content_block_stop', index: 0 },
    { type: 'message_delta', delta: { stop_reason: 'end_turn' }, usage: { output_tokens: 1 } },
    { type: 'message_stop' },
  ];
  return new Response(frames.map(f => 'event: ' + f.type + '\ndata: ' + JSON.stringify(f) + '\n\n').join(''),
    { headers: { 'content-type': 'text/event-stream' } });
}

function setup(t: TestContext, rejected = broken, reason = 'image data is invalid', api: 'anthropic-messages' | 'openai-completions' = 'anthropic-messages') {
  const root = mkdtempSync(join(tmpdir(), 'pi-vision-history-'));
  const prev = { workspaceBase: config.workspaceBase, claudeConfigDir: config.claudeConfigDir };
  config.workspaceBase = join(root, 'ws');
  config.claudeConfigDir = join(root, 'config');
  t.after(() => {
    Object.assign(config, prev);
    rmSync(root, { recursive: true, force: true, maxRetries: 3 });
  });
  const ws = resolveUserWorkspacePath(config.workspaceBase, 'w1', user, { allowLegacyRoot: false });
  mkdirSync(join(ws, 'uploads'), { recursive: true });
  const store = createLocalSessionStore(join(root, 'sessions'));
  const requests: string[] = [];
  t.mock.method(globalThis, 'fetch', async (url: unknown, init: RequestInit) => {
    if (String(url).includes('/chat/completions')) {
      const { messages } = JSON.parse(String(init.body));
      requests.push(JSON.stringify(messages));
      if (messages.some((m: { role: string; content: unknown }) => m.role === 'user' && typeof m.content !== 'string')) {
        return Response.json({ error: { type: 'invalid_request_error', message: 'expected a string' } }, { status: 400 });
      }
      const chunks = [
        { index: 0, delta: { role: 'assistant', content: 'OK' }, finish_reason: null },
        { index: 0, delta: {}, finish_reason: 'stop' },
      ].map(choice => 'data: ' + JSON.stringify({ id: 'cmpl_test', choices: [choice] }));
      return new Response([...chunks, 'data: [DONE]', '', ''].join('\n\n'), { headers: { 'content-type': 'text/event-stream' } });
    }
    if (!String(url).includes('/messages')) return Response.json({ data: {} });
    const body = JSON.stringify(JSON.parse(String(init.body)).messages);
    requests.push(body);
    if (body.includes(rejected) && JSON.parse(String(init.body)).model === 'vision') {
      return Response.json({ type: 'error', error: { type: 'invalid_request_error', message: reason } }, { status: 400 });
    }
    return success();
  });
  const harness = createPiHarness({
    sessionStore: store,
    resolveK8sMcp: async () => null,
    postAudit: () => {},
    mcpBridge: {
      prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
      clearCache: () => {}, cachedEntryCount: () => 0, pooledClientCount: () => 0, closePool: async () => {},
    },
  });
  const send = async (turn: string, png?: string | string[], model = 'vision') => {
    const attachments = (Array.isArray(png) ? png : png ? [png] : []).map((data, i) => {
      const path = 'uploads/' + turn + i + '.png';
      writeFileSync(join(ws, path), Buffer.from(data, 'base64'));
      return { path, mime: 'image/png', size: Buffer.byteLength(data, 'base64') };
    });
    const terminal: string[] = [];
    await harness.runTurn({
      session_id: 's-history', sdk_session_id: sdkSessionId, turn_id: turn, user_id: user, workspace_id: 'w1', message: turn,
      execution_scope: { user_id: user, allow_platform_shell: false, is_super_admin: false },
      attachments,
      credentials: { model, api_protocol: api, base_url: 'http://mock.invalid', api_key: 'test' },
    }, ({ event }) => {
      if (event === 'done' || event === 'error') terminal.push(event);
    }, new AbortController().signal);
    assert.deepEqual(terminal, ['done']);
  };
  return { store, send, requests };
}

async function seedHistory(store: SessionStore, newMessages: unknown[]) {
  const entries = buildTurnPersistEntries({
    sdkSessionId, effectiveUserId: user, turnId: 'old', prevEntries: [], contextLength: 0,
    mainModel: { name: 'vision', api: 'anthropic-messages', provider: 'anthropic' }, thinkingDisplay: 'summarized', nowMs: 1,
    newMessages,
  });
  await store.appendEntries(sdkSessionId, user, entries);
}

const assistant = {
  role: 'assistant', api: 'anthropic-messages', provider: 'anthropic', model: 'vision',
  usage: { input: 10, output: 1, cacheRead: 0, cacheWrite: 0, totalTokens: 11, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
};

test('an upstream image decoding failure is scoped to the rejected image and model on replay', async (t) => {
  const { store, send, requests } = setup(t, prior);
  await send('provider-rejected', prior);
  assert.equal(requests.length, 2);
  assert.match(requests[1], /重新上传/);
  assert.doesNotMatch(requests[1], /不支持视觉|切换模型|图片内容已随本轮消息附带/);
  await send('replacement', fresh);
  await send('text-only');
  assert.equal(requests.length, 4);
  for (const body of requests.slice(2)) {
    assert.ok(!body.includes(prior) && body.includes(fresh));
    assert.match(body, /provider-rejected.*replacement/);
  }
  await send('switch', undefined, 'another-model');
  assert.ok(requests[4].includes(prior) && requests[4].includes(fresh));
  assert.equal((await store.listEntries(sdkSessionId, user)).filter(e => e.entry_type === 'turn_terminal').length, 4);
});

test('a legacy truncated PNG cannot downgrade a fresh attachment or a subsequent text turn', async (t) => {
  const { store, send, requests } = setup(t);
  await seedHistory(store, [
    { role: 'user', timestamp: 1, content: [{ type: 'text', text: 'prior question' }, image(prior), image(broken)] },
    { ...assistant, timestamp: 2, content: [{ type: 'text', text: 'prior answer' }], stopReason: 'stop' },
  ]);
  const original = await store.listEntries(sdkSessionId, user);
  await send('fresh-picture', fresh);
  await send('text-only');
  assert.equal(requests.length, 2, 'each turn must succeed on the first provider request');
  for (const body of requests) {
    assert.ok(!body.includes(broken));
    assert.ok(body.includes(prior) && body.includes(fresh), 'keep the valid historical and current pictures');
    assert.match(body, /prior question.*prior answer.*fresh-picture/);
    assert.doesNotMatch(body, /模型.{0,20}不支持视觉/);
  }
  assert.match(requests[1], /text-only/);
  const saved = await store.listEntries(sdkSessionId, user);
  assert.deepEqual(saved.slice(0, original.length), original);
  assert.equal(saved.filter(e => e.entry_type === 'turn_terminal').length, 2);
});

test('a provider content index identifies only the rejected image in a multi-image turn', async t => {
  const { send, requests } = setup(t, prior, 'messages.0.content.1.source: invalid image data');
  await send('two-images', [prior, fresh]);
  assert.equal(requests.length, 2);
  await send('text-only');
  assert.equal(requests.length, 3);
  assert.ok(!requests[2].includes(prior) && requests[2].includes(fresh));
  assert.doesNotMatch(requests[2], /图片内容已随本轮消息附带/);
});

test('string-only Completions accepts a text follow-up after a rejected image', async t => {
  const { send, requests } = setup(t, prior, 'expected a string', 'openai-completions');
  await send('first-picture', prior);
  assert.equal(requests.length, 2);
  assert.ok(requests[0].includes(prior));
  await send('text-only');
  assert.equal(requests.length, 3);
  assert.ok(!requests[2].includes(prior));
  assert.match(requests[2], /first-picture.*text-only/);
});

async function seedRead(store: SessionStore, data: string) {
  await seedHistory(store, [
    { role: 'user', timestamp: 1, content: 'check screenshot' },
    { ...assistant, timestamp: 2, stopReason: 'toolUse',
      content: [{ type: 'toolCall', id: 'call_read', name: 'Read', arguments: { file_path: 'shot.png' } }] },
    { role: 'toolResult', timestamp: 3, toolCallId: 'call_read', toolName: 'Read', isError: false,
      content: [{ type: 'text', text: 'original caption' }, image(data)] },
    { ...assistant, timestamp: 4, stopReason: 'stop', content: [{ type: 'text', text: 'acknowledged' }] },
  ]);
}

test('an indexed rejection inside a historical Read does not quarantine the newest attachment', async t => {
  const { store, send, requests } = setup(t, prior, 'messages.2.content.0.content.1.source: invalid image data');
  await seedRead(store, prior);
  await send('replacement', fresh);
  assert.equal(JSON.parse(requests[0])[2].content[0].content[1].source.data, prior);
  assert.equal(requests.length, 2);
  await send('text-only');
  assert.equal(requests.length, 3);
  assert.ok(!requests[2].includes(prior) && requests[2].includes(fresh));
  assert.match(requests[2], /tool_result.*original caption/);
});

test('a rejection without an index cannot resend an old Read image from a mixed request', async t => {
  const { store, send, requests } = setup(t, prior);
  await seedRead(store, prior);
  await send('mixed', fresh);
  assert.equal(requests.length, 2);
  await send('text-only');
  assert.equal(requests.length, 3);
  assert.ok(!requests[2].includes(prior) && !requests[2].includes(fresh));
  assert.match(requests[2], /original caption.*mixed.*text-only/);
  await send('explicit-reupload', fresh);
  assert.equal(requests.length, 4);
  assert.ok(!requests[3].includes(prior) && requests[3].includes(fresh));
});

test('a legacy Read result retains its tool pairing and caption while omitting the broken image', async (t) => {
  const { store, send, requests } = setup(t);
  await seedRead(store, broken);
  await send('text-only');
  assert.equal(requests.length, 1);
  assert.match(requests[0], /tool_use.*call_read.*tool_result.*original caption/);
  assert.ok(!requests[0].includes(broken));
});

test('a new truncated upload gives actionable file guidance without blaming the model or poisoning history', async (t) => {
  const { store, send, requests } = setup(t);
  await send('bad-upload', broken);
  await send('replacement', fresh);
  assert.equal(requests.length, 2);
  assert.ok(requests.every(body => !body.includes(broken)));
  assert.match(requests[0], /损坏|不完整|截断/);
  assert.match(requests[0], /重新上传|重传/);
  assert.doesNotMatch(requests[0], /不支持视觉|切换模型/);
  assert.ok(requests[1].includes(fresh));
  assert.ok(!JSON.stringify(await store.listEntries(sdkSessionId, user)).includes(broken));
});
