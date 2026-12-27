import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import type { AssistantMessageEventStream, Context } from '@earendil-works/pi-ai';
import { config } from '../src/config.ts';
import { buildPiModel, createProtocolStreamFn } from '../src/harness/pi/models.ts';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import { createLocalSessionStore } from '../src/harness/pi/sessionStore.ts';
import { wrapStreamWithVisionFallback } from '../src/harness/pi/visionFallback.ts';
import { resolveUserWorkspacePath } from '../src/userConfigDir.ts';

const png = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==';
const image = { type: 'image', mimeType: 'image/png', data: png } as const;

function textOnlyError(message = 'Failed to deserialize: messages[0].content: invalid type: sequence, expected a string', status = 400, param?: string): Response {
  return Response.json({ error: {
    type: 'invalid_request_error',
    message, param,
  } }, { status });
}

function completion(tool?: { name: string; args: Record<string, unknown> }): Response {
  const delta = tool
    ? { tool_calls: [{ index: 0, id: 'call_' + tool.name, type: 'function', function: { name: tool.name, arguments: JSON.stringify(tool.args) } }] }
    : { content: 'Finished.' };
  const chunks = [
    { index: 0, delta: { role: 'assistant', ...delta }, finish_reason: null },
    { index: 0, delta: {}, finish_reason: tool ? 'tool_calls' : 'stop' },
  ].map((choice) => 'data: ' + JSON.stringify({ id: 'cmpl_test', choices: [choice] }));
  return new Response([...chunks, 'data: [DONE]', '', ''].join('\n\n'), { headers: { 'content-type': 'text/event-stream' } });
}

test('OpenAI Completions retries with string user messages, including older text blocks and later steps', async () => {
  const model = buildPiModel({ apiProtocol: 'openai-completions', usingLlmRouter: false, role: 'main', baseUrl: 'http://mock.invalid', modelName: 'text-model' });
  const history: Context['messages'] = [{ role: 'user', content: [{ type: 'text', text: 'history' }], timestamp: 1 }];
  const context: Context = { messages: [...history, {
    role: 'user', content: [{ type: 'text', text: 'before' }, image, { type: 'text', text: 'after' }], timestamp: 2,
  }] };
  const original = structuredClone(context);
  const requests: unknown[][] = [];
  let downgrades = 0;
  const stream = createProtocolStreamFn({
    apiKey: 'test', maxRetries: 0,
    fetchFn: async (_, init) => {
      const payload = JSON.parse(String(init?.body));
      const users = payload.messages.filter((m: { role: string }) => m.role === 'user').map((m: { content: unknown }) => m.content);
      requests.push(users);
      return users.every((m: unknown) => typeof m === 'string') ? completion() : textOnlyError();
    },
    isVisionDowngraded: () => downgrades > 0,
    onVisionDowngraded: () => { downgrades++; },
  });
  assert.equal((await stream(model, context, {}).result()).stopReason, 'stop');
  assert.equal((await stream(model, { messages: history }, {}).result()).stopReason, 'stop');
  assert.equal(downgrades, 1);
  assert.equal(requests.length, 3);
  assert.match(JSON.stringify(requests[0]), /image_url/);
  assert.equal(requests[1][0], 'history');
  assert.match(String(requests[1][1]), /before[\s\S]+图片拦截[\s\S]+after/);
  assert.deepEqual(requests[2], ['history']);
  assert.deepEqual(context, original);
});

test('Completions distinguishes bare and content string errors from unrelated fields on image requests', async () => {
  const model = buildPiModel({ apiProtocol: 'openai-completions', usingLlmRouter: false, role: 'main', baseUrl: 'http://mock.invalid', modelName: 'text-model' });
  for (const [status, message, hasImage, retry, param] of [
    [400, 'expected a string', true, true],
    [400, 'expected a string', true, false, 'tools[0].function.name'],
    [422, 'expected a string', true, false, 'tools[0].function.name'],
    [400, 'expected a string', true, true, 'messages[0].content'],
    [422, 'expected a string', true, true, 'messages[0].content'],
    [422, 'invalid type: sequence, expected a string', true, false, 'response_format.type'],
    [400, 'expected a string', true, false, 'messages[0].name'],
    [422, 'messages[0].content must be a string', true, true],
    [400, 'tools[0].function.name: expected a string', true, false],
    [400, 'Failed to deserialize: tools[0].function.name: invalid type: sequence, expected a string', true, false],
    [422, 'Failed to deserialize: response_format.type: invalid type: sequence, expected a string', true, false],
    [400, 'Failed to deserialize: messages[0].name: invalid type: sequence, expected a string', true, false],
    [422, 'Failed to deserialize: messages[0].content: invalid type: sequence, expected a string', true, true],
    [400, 'invalid type: sequence, expected a string', true, true],
    [400, 'expected a string', false, false],
    [500, 'expected a string', true, false],
  ] as const) {
    const requests: unknown[] = [];
    let downgrades = 0;
    const stream = createProtocolStreamFn({
      apiKey: 'test', maxRetries: 0,
      onVisionDowngraded: () => { downgrades++; },
      fetchFn: async (_, init) => {
        requests.push(JSON.parse(String(init?.body)).messages[0].content);
        return requests.length === 1 ? textOnlyError(message, status, param) : completion();
      },
    });
    const result = await stream(model, { messages: [{
      role: 'user', content: hasImage ? [image] : [{ type: 'text', text: 'hello' }], timestamp: 1,
    }] }, {}).result();
    assert.equal(requests.length, retry ? 2 : 1, JSON.stringify({ status, message, param, hasImage }));
    assert.equal(downgrades, Number(retry), param ?? message);
    assert.equal(result.stopReason, retry ? 'stop' : 'error');
    if (retry) assert.equal(typeof requests[1], 'string');
  }
});

test('a rejected fallback dispatch cannot re-enter the retry decision via result() or the iterator', async () => {
  let cleanups = 0;
  let attempts = 0;
  const stream = wrapStreamWithVisionFallback({
    attempt1: {
      async *[Symbol.asyncIterator]() {
        try {
          yield { type: 'start' };
          yield { type: 'error', error: { errorMessage: 'image not supported' } };
        } finally {
          cleanups++;
        }
      },
      result: async () => { throw new Error('image not supported'); },
    } as unknown as AssistantMessageEventStream,
    getAttempt1Status: () => 400,
    flushAttempt1HttpError: () => assert.fail('first error should stay suppressed'),
    onDowngrade: () => {},
    dispatchFallback: () => {
      attempts++;
      throw new Error('image not supported by fallback');
    },
  });
  await Promise.all([
    assert.rejects(stream.result(), /not supported by fallback/),
    assert.rejects(stream[Symbol.asyncIterator]().next(), /not supported by fallback/),
  ]);
  assert.equal(attempts, 1);
  assert.equal(cleanups, 1);
});

for (const protocolFallback of [false, true]) {
  test(`workspace-analyst Read follows the active model after main vision rejection (protocol fallback=${protocolFallback})`, async (t) => {
    const root = mkdtempSync(join(tmpdir(), 'pi-vision-roles-'));
    const previous = { workspaceBase: config.workspaceBase, claudeConfigDir: config.claudeConfigDir };
    config.workspaceBase = join(root, 'workspace');
    config.claudeConfigDir = join(root, 'config');
    t.after(() => {
      Object.assign(config, previous);
      rmSync(root, { recursive: true, force: true });
    });
    const ws = resolveUserWorkspacePath(config.workspaceBase, 'w1', 'alice', { allowLegacyRoot: false });
    mkdirSync(join(ws, 'uploads'), { recursive: true });
    const path = 'uploads/shot.png';
    writeFileSync(join(ws, path), Buffer.from(png, 'base64'));
    const main: string[] = [];
    const sub: string[] = [];
    t.mock.method(globalThis, 'fetch', async (input: unknown, init: RequestInit) => {
      if (!String(input).includes('/chat/completions')) return Response.json({ data: {} });
      const body = String(init.body);
      const isSubtask = new Headers(init.headers).has('X-Kubea-Subagent-Task-Id');
      if (isSubtask) {
        if (protocolFallback && JSON.parse(body).model === 'vision-sub') {
          return Response.json({ error: { message: 'protocol_mismatch_fallback' } }, { status: 424 });
        }
        sub.push(body);
        return sub.length === 1 ? completion({ name: 'Read', args: { file_path: path } }) : completion();
      }
      main.push(body);
      if (main.length === 1) return textOnlyError();
      if (main.length === 2) return completion({ name: 'Agent', args: { subagent_type: 'workspace-analyst', prompt: 'inspect shot.png' } });
      return completion();
    });
    const harness = createPiHarness({
      sessionStore: createLocalSessionStore(join(root, 'sessions')),
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      mcpBridge: {
        prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
        clearCache: () => {}, cachedEntryCount: () => 0, pooledClientCount: () => 0, closePool: async () => {},
      },
    });
    await harness.runTurn({
      session_id: 's-vision', turn_id: 't-vision', user_id: 'alice', workspace_id: 'w1', message: 'inspect',
      execution_scope: { user_id: 'alice', allow_platform_shell: true, is_super_admin: true },
      attachments: [{ path, mime: image.mimeType, size: Buffer.byteLength(png, 'base64') }],
      credentials: { model: 'text-main', api_protocol: 'openai-completions', base_url: 'http://mock.invalid', api_key: 'test' },
      subagent_config: { enabled: true, model_label: 'vision-sub', api_protocol: 'openai-completions' },
    }, () => {}, new AbortController().signal);
    assert.equal(main.length, 3);
    assert.ok(main[0].includes(png));
    assert.ok(main.slice(1).every((body) => !body.includes(png)));
    assert.equal(sub.length, 2);
    assert.equal(JSON.parse(sub[1]).model, protocolFallback ? 'text-main' : 'vision-sub');
    assert.equal(sub[1].includes(png), !protocolFallback);
    if (protocolFallback) assert.match(sub[1], /图片拦截/);
  });
}
