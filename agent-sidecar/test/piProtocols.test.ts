import assert from 'node:assert/strict';
import { test } from 'node:test';
import { buildPiModel, createProtocolStreamFn } from '../src/harness/pi/models.ts';
import { createTurnManager } from '../src/turnManager.ts';
import type { ChatRequest, SseEvent } from '../src/harness/types.ts';

test('Main and subagent protocols never replace a persisted Claude binding or bypass the Pi breaker', async () => {
  let piDisabled = false;
  const manager = createTurnManager({
    getSettings: () => ({ piDisabled, maxConcurrentSessions: 1 }),
    runPiTurn: async (_req, emit) => emit({ event: 'init', data: { engine: 'pi' } }),
    runDirectShellTurn: async () => assert.fail('model request routed to shell'),
  });
  const run = async (req: Partial<ChatRequest>) => {
    const events: SseEvent[] = [];
    await manager.runTurn({ message: 'hi', ...req }, (e) => events.push(e), new AbortController().signal);
    assert.equal(events.length, 1);
    return events[0].data as { engine?: string; code?: string };
  };
  const main = { credentials: { model: 'main', api_protocol: 'openai-completions' } } as const;
  const sub = { subagent_config: { enabled: true, api_protocol: 'google-generative-ai' } } as const;
  for (const req of [main, sub, { subagent_config: { ...sub.subagent_config, enabled: false } }]) {
    piDisabled = false;
    assert.equal((await run(req)).engine, 'pi');
    assert.equal((await run({ ...req, sdk_session_id: 'claude-uuid' })).code, 'legacy_session_readonly');
    piDisabled = true;
    assert.equal((await run(req)).code, 'pi_disabled');
  }
});

test('real Pi SDK sends each protocol to the Go router with its expected auth and sentinel', async (t) => {
  const root = 'http://127.0.0.1:1/api/agent/internal/llm-router/test';
  const requests: Request[] = [];
  t.mock.method(globalThis, 'fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
    requests.push(new Request(input, init));
    return Response.json({ error: { message: 'mock upstream' } }, { status: 400 });
  });
  const stream = createProtocolStreamFn({ apiKey: 'test-token', maxRetries: 0 });
  for (const [apiProtocol, role, path, header, value] of [
    ['anthropic-messages', 'main', '/v1/messages', 'x-api-key', 'test-token'],
    ['openai-completions', 'sub', '/v1/chat/completions', 'authorization', 'Bearer test-token'],
    ['openai-responses', 'main', '/v1/responses', 'authorization', 'Bearer test-token'],
    ['google-generative-ai', 'sub', '/v1beta/models/__kubea_sub__:streamGenerateContent', 'x-goog-api-key', 'test-token'],
  ] as const) {
    const model = buildPiModel({ apiProtocol, role, usingLlmRouter: true, baseUrl: root + '/' });
    const output = await stream(model, { messages: [{ role: 'user', content: 'ping', timestamp: Date.now() }] }, {});
    await output.result();
    assert.equal(requests.length, 1, apiProtocol);
    const req = requests.shift()!;
    const url = new URL(req.url);
    assert.equal(url.origin + url.pathname, root + path);
    assert.equal(req.method, 'POST');
    assert.equal(req.headers.get(header), value);
    assert.ok(!url.search.includes('test-token'));
    if (apiProtocol === 'google-generative-ai') {
      assert.equal(url.searchParams.get('alt'), 'sse');
    } else {
      assert.equal((await req.json() as { model: string }).model, `__kubea_${role}__`);
    }
  }
});
