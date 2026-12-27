import assert from 'node:assert/strict';
import test from 'node:test';
import http from 'node:http';
import { once } from 'node:events';
import { spawn } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import { createLocalSessionStore } from '../src/harness/pi/sessionStore.ts';
import {
  BoundedOtlpHttpExporter,
  createTurnTelemetryRuntime,
  formatTraceparent,
  parseTraceparent,
  scrubTelemetryAttributes,
} from '../src/plugins/telemetry-otel/index.ts';

function makeOkStream(text: string) {
  const msg: AssistantMessage = {
    role: 'assistant',
    content: [{ type: 'text', text }],
    api: 'anthropic-messages',
    provider: 'anthropic',
    model: '__kubea_main__',
    usage: {
      input: 400,
      output: 60,
      cacheRead: 200,
      cacheWrite: 0,
      totalTokens: 660,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    stopReason: 'stop',
    timestamp: Date.now(),
  };
  const s = createAssistantMessageEventStream();
  queueMicrotask(() => {
    s.push({ type: 'start', partial: msg });
    s.push({ type: 'done', reason: 'stop', message: msg });
    s.end();
  });
  return s;
}

test('W3C traceparent parsing/propagation and strict attribute allowlist scrubbing drop prompts, headers, and secrets', async () => {
  const incoming = '00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01';
  const parsed = parseTraceparent(incoming);
  assert.deepEqual(parsed, {
    version: '00',
    traceId: '4bf92f3577b34da6a3ce929d0e0e4736',
    parentSpanId: '00f067aa0ba902b7',
    traceFlags: '01',
  });
  assert.equal(parseTraceparent('00-00000000000000000000000000000000-00f067aa0ba902b7-01'), null);
  assert.equal(parseTraceparent('invalid'), null);
  assert.equal(formatTraceparent(parsed!.traceId, '1122334455667788'), '00-4bf92f3577b34da6a3ce929d0e0e4736-1122334455667788-01');

  // Strict allowlist scrubbing: drops prompts, headers, tool args, tokens, and secret-like values
  const scrubbed = scrubTelemetryAttributes({
    'span.name': 'kubea.turn',
    stage: 'turn',
    model: 'claude-sonnet',
    protocol: 'anthropic-messages',
    'tool.name': 'mcp__kubea__get_events',
    duration_ms: 42,
    'tokens.input': 500,
    'tokens.output': 80,
    prompt: 'USER PRIVATE PROMPT MUST NEVER EXPORT',
    authorization: 'Bearer secret-token-123456',
    raw_headers: 'X-Kubea-MCP-Scope: hmac',
    tool_args: '{"secret":"pw"}',
    'error.code': 'Bearer leaked-in-error-value',
  });
  assert.deepEqual(scrubbed, {
    'span.name': 'kubea.turn',
    stage: 'turn',
    model: 'claude-sonnet',
    protocol: 'anthropic-messages',
    'tool.name': 'mcp__kubea__get_events',
    duration_ms: 42,
    'tokens.input': 500,
    'tokens.output': 80,
  });

  // Exporter captures OTLP/HTTP JSON payload with preserved traceId and zero sensitive fields
  const postedPayloads: string[] = [];
  const rt = createTurnTelemetryRuntime({
    traceparent: incoming,
    exportEnabled: true,
    otlpEndpoint: 'http://otel.mock/v1/traces',
    fetchFn: async (_url, init) => {
      postedPayloads.push(String(init?.body ?? ''));
      return new Response('{}', { status: 200 });
    },
  });
  assert.equal(rt.rootTraceId, '4bf92f3577b34da6a3ce929d0e0e4736');
  await rt.api.startSpan(
    'kubea.turn',
    {
      stage: 'turn',
      model: 'claude-sonnet',
      prompt: 'TOP_SECRET_PROMPT',
      authorization: 'Bearer xyz1234567890',
    },
    async (span) => {
      assert.equal(span.traceId, '4bf92f3577b34da6a3ce929d0e0e4736');
      assert.match(span.traceparent, /^00-4bf92f3577b34da6a3ce929d0e0e4736-[0-9a-f]{16}-01$/);
      span.setAttributes({ 'tokens.input': 123, secret_field: 'sk-1234567890abcdef' });
    },
  );
  await rt.flush();
  assert.equal(postedPayloads.length, 1);
  assert.match(postedPayloads[0], /4bf92f3577b34da6a3ce929d0e0e4736/);
  assert.equal(postedPayloads[0].includes('TOP_SECRET_PROMPT'), false);
  assert.equal(postedPayloads[0].includes('xyz1234567890'), false);
  assert.equal(postedPayloads[0].includes('sk-1234567890abcdef'), false);
});

test('OTLP HTTP receiver observes the forwarded turn parent, child span, scrubbed fields and completed flush', async (t) => {
  const received: Array<{ method?: string; url?: string; contentType?: string; body: string }> = [];
  const server = http.createServer(async (req, res) => {
    let body = '';
    req.setEncoding('utf8');
    for await (const part of req) body += part;
    received.push({ method: req.method, url: req.url, contentType: req.headers['content-type'], body });
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end('{}');
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => server.close());
  const address = server.address();
  assert.ok(address && typeof address !== 'string');
  const incoming = '00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01';
  const rt = createTurnTelemetryRuntime({
    traceparent: incoming,
    exportEnabled: true,
    otlpEndpoint: `http://127.0.0.1:${address.port}/v1/traces`,
    serviceName: 'kubea-local',
    maxBatchSize: 1,
  });
  await rt.api.startSpan('kubea.turn', { model: 'fixture-model', prompt: 'PRIVATE_DRAFT' }, async () => {
    await rt.api.startSpan('kubea.subagent', { stage: 'subagent', 'tool.name': 'Bearer PRIVATE_TOOL' }, async (span) => {
      span.setError('Bearer PRIVATE_ERROR');
    });
  });
  await rt.flush();
  assert.equal(rt.exporter.getStats().exportedCount, 2);
  assert.equal(received.length, 2);
  const [child, turn] = received.map(({ method, url, contentType, body }) => {
    assert.equal(method, 'POST');
    assert.equal(url, '/v1/traces');
    assert.equal(contentType, 'application/json');
    assert.doesNotMatch(body, /PRIVATE_|Bearer/);
    const resource = JSON.parse(body).resourceSpans[0];
    assert.deepEqual(resource.resource.attributes, [{ key: 'service.name', value: { stringValue: 'kubea-local' } }]);
    const span = resource.scopeSpans[0].spans[0];
    assert.equal(span.traceId, parseTraceparent(incoming)!.traceId);
    assert.ok(BigInt(span.endTimeUnixNano) >= BigInt(span.startTimeUnixNano));
    return span;
  });
  assert.equal(turn.name, 'kubea.turn');
  assert.equal(turn.spanId, parseTraceparent(rt.rootTraceparent)!.parentSpanId);
  assert.equal(turn.parentSpanId, parseTraceparent(incoming)!.parentSpanId);
  assert.ok(turn.attributes.some((attr: { key: string; value: { stringValue: string } }) =>
    attr.key === 'model' && attr.value.stringValue === 'fixture-model'));
  assert.equal(child.name, 'kubea.subagent');
  assert.equal(child.parentSpanId, turn.spanId);
  assert.deepEqual(child.status, { code: 2, message: 'internal' });
  // With just one automatically dispatched span the queue is empty, but flush must still await the response.
  const standalone = createTurnTelemetryRuntime({
    exportEnabled: true,
    otlpEndpoint: `http://127.0.0.1:${address.port}/v1/traces`,
    serviceName: 'Bearer PRIVATE_SERVICE',
    maxBatchSize: 1,
  });
  await standalone.api.startSpan('kubea.turn', {}, async () => {});
  await standalone.flush();
  assert.equal(standalone.exporter.getStats().exportedCount, 1);
  assert.equal(received.length, 3);
  assert.doesNotMatch(received[2].body, /PRIVATE_|Bearer|parentSpanId/);
});

test('OTLP exporter is off by default, bounds its queue, and when down NEVER blocks a Pi turn', async () => {
  // Default off does zero HTTP calls
  let calls = 0;
  const offExp = new BoundedOtlpHttpExporter({
    enabled: false,
    endpoint: 'http://otel.mock/v1/traces',
    fetchFn: async () => {
      calls++;
      return new Response('', { status: 200 });
    },
  });
  offExp.enqueue({
    traceId: '4bf92f3577b34da6a3ce929d0e0e4736',
    spanId: '00f067aa0ba902b7',
    name: 'test',
    startTimeUnixNano: '1000',
    endTimeUnixNano: '2000',
    attributes: {},
    status: 'ok',
  });
  await offExp.flush();
  assert.equal(calls, 0);

  // Bounded queue drops oldest spans cleanly
  const bounded = new BoundedOtlpHttpExporter({
    enabled: true,
    endpoint: 'http://otel.mock/v1/traces',
    maxQueueSize: 8,
    maxBatchSize: 64,
    fetchFn: async () => new Response('', { status: 200 }),
  });
  for (let i = 0; i < 15; i++) {
    bounded.enqueue({
      traceId: '4bf92f3577b34da6a3ce929d0e0e4736',
      spanId: `00000000000000${String(i).padStart(2, '0')}`,
      name: `span-${i}`,
      startTimeUnixNano: '1000',
      endTimeUnixNano: '2000',
      attributes: {},
      status: 'ok',
    });
  }
  assert.equal(bounded.getStats().queued, 8);
  assert.equal(bounded.getStats().droppedCount, 7);

  // Exporter down / throwing network error during real PiHarness turn must NOT fail or block the turn!
  const root = mkdtempSync(join(tmpdir(), 'kubea-otel-down-'));
  try {
    let exporterAttempts = 0;
    const harness = createPiHarness({
      sessionStore: createLocalSessionStore(root),
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      mcpBridge: {
        prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
        pooledClientCount: () => 0,
        closePool: async () => {},
      },
      telemetryFetchFn: async () => {
        exporterAttempts++;
        throw new Error('ECONNREFUSED otel collector down');
      },
      streamFnFactory: () => () => makeOkStream('diagnosis succeeded despite otel outage'),
    });

    const events: Array<{ event: string; data: unknown }> = [];
    await harness.runTurn(
      {
        session_id: 's-otel-down',
        turn_id: 't-otel-1',
        message: 'check cluster',
        traceparent: '00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01',
        plugin_snapshot: {
          'telemetry-otel': {
            enabled: true,
            config: { export_enabled: true, otlp_endpoint: 'http://127.0.0.1:1/v1/traces', timeout_ms: 500 },
          },
        },
        llm_router_url: 'http://mock.invalid',
        llm_router_token: 'tok',
      },
      (e) => events.push(e),
      new AbortController().signal,
    );

    assert.equal(events.at(-1)?.event, 'done', 'turn must succeed even when OTLP exporter is unreachable');
    assert.ok(exporterAttempts >= 1, 'exporter attempted async export');
    for (const enabled of [true, false]) {
      events.length = 0;
      await harness.runTurn({
        session_id: `s-otel-local-${enabled}`, turn_id: 't-otel-local', message: 'PRIVATE_DRAFT',
        traceparent: '00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01',
        plugin_snapshot: { 'telemetry-otel': { enabled } },
        llm_router_url: 'http://mock.invalid', llm_router_token: 'fixture',
      }, (e) => events.push(e), new AbortController().signal);
      assert.equal(events.at(-1)?.event, 'done');
      const summaries = events.filter((e) => e.event === 'plugin_event' && (e.data as { kind: string }).kind === 'telemetry_summary');
      assert.equal(summaries.length, enabled ? 1 : 0);
      if (!enabled) continue;
      const { plugin_id, payload } = summaries[0].data as { plugin_id: string; payload: Record<string, unknown> };
      assert.equal(plugin_id, 'telemetry-otel');
      assert.equal(payload.span_count, 1);
      assert.equal(payload.traceparent_continued, true);
      assert.equal(payload.export_enabled, false);
      assert.equal(payload.exported_count, 0);
      assert.ok(Number(payload.turn_duration_ms) >= 0);
      assert.doesNotMatch(JSON.stringify(payload), /PRIVATE_DRAFT|fixture|4bf92f35|00f067aa/);
    }
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('POST /session/:id/command enforces SIDECAR_TOKEN and executes P1 slash commands (/context, /cost, /tools, /compact)', async () => {
  const srv = http.createServer();
  await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
  const port = (srv.address() as { port: number }).port;
  await new Promise<void>((r) => srv.close(() => r()));

  const child = spawn(process.execPath, ['--import', 'tsx', 'src/index.ts'], {
    cwd: new URL('..', import.meta.url),
    env: {
      ...process.env,
      PORT: String(port),
      SIDECAR_TOKEN: 'cmd-secret-tok',
      K8S_MCP_ENABLED: 'false',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });

  try {
    let ready = false;
    for (let i = 0; i < 40; i++) {
      try {
        const res = await fetch(`http://127.0.0.1:${port}/readyz`);
        if (res.ok) {
          ready = true;
          break;
        }
      } catch {
        // retry
      }
      await new Promise((r) => setTimeout(r, 100));
    }
    assert.equal(ready, true);

    // Unauthenticated call -> 401
    const unauth = await fetch(`http://127.0.0.1:${port}/session/s-cmd/command`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ command: '/context' }),
    });
    assert.equal(unauth.status, 401);

    // Authorized /context, /cost, /tools, /compact
    for (const cmd of ['/context', '/cost', '/tools', '/compact']) {
      const res = await fetch(`http://127.0.0.1:${port}/session/s-cmd/command`, {
        method: 'POST',
        headers: {
          authorization: 'Bearer cmd-secret-tok',
          'content-type': 'application/json',
        },
        body: JSON.stringify({
          command: cmd,
          execution_scope: { allowed_mcp_tools: ['mcp__kubea__get_events', 'mcp__kubea__query_logs'] },
          plugin_snapshot: { 'tool-search': { enabled: true } },
        }),
      });
      assert.equal(res.status, 200, `${cmd} should return 200`);
      const body = (await res.json()) as { ok: boolean; command: string; summary?: string; text: string };
      assert.equal(body.ok, true);
      assert.equal(body.command, cmd);
      assert.ok(body.text.length > 0);
      assert.equal(body.summary, body.text, `${cmd} must populate summary alongside text for Go contract`);
    }

    // Unknown slash command -> 404
    const unknown = await fetch(`http://127.0.0.1:${port}/session/s-cmd/command`, {
      method: 'POST',
      headers: { authorization: 'Bearer cmd-secret-tok', 'content-type': 'application/json' },
      body: JSON.stringify({ command: '/nonexistent' }),
    });
    assert.equal(unknown.status, 404);
  } finally {
    child.kill('SIGTERM');
    await new Promise<void>((r) => child.once('exit', () => r()));
  }
});

test('Verifier regressions: Go telemetry-otel config keys, commands plugin toggleable, end-to-end traceparent across MCP & subagent, and idle /compact tracker checkpoint', async () => {
  const { TELEMETRY_OTEL_MANIFEST, resolveTelemetryRuntimeOptions } = await import('../src/plugins/telemetry-otel/index.ts');
  const { COMMANDS_MANIFEST } = await import('../src/plugins/commands/manifest.ts');
  const { createDefaultPluginRegistry } = await import('../src/harness/pi/piRuntimeAdapter.ts');

  // 1. Manifest defaults & admin toggleability
  assert.equal(TELEMETRY_OTEL_MANIFEST.enabledByDefault, false, 'telemetry-otel must default off per §8.2');
  assert.equal(COMMANDS_MANIFEST.core, undefined, 'commands plugin must not lock core:true so admin can disable it');
  const reg = createDefaultPluginRegistry();
  const disabledCmds = reg.resolveEnabledForTurn('chat', { commands: { enabled: false } });
  assert.equal(disabledCmds.active.some((f) => f.manifest.id === 'commands'), false);

  // 2. Go allowlisted telemetry keys (`endpoint`, `batch_size`, `sample_rate`, `timeout_ms`) + snapshot enabled toggle
  const incomingTp = '00-11223344556677889900aabbccddeeff-0102030405060708-01';
  const resolvedOn = resolveTelemetryRuntimeOptions(incomingTp, {
    'telemetry-otel': {
      enabled: true,
      config: { endpoint: 'http://otel.go/v1/traces', service_name: 'kubea-sidecar', batch_size: 16, sample_rate: 1, timeout_ms: 1500 },
    },
  });
  assert.equal(resolvedOn.exportEnabled, true);
  assert.equal(resolvedOn.otlpEndpoint, 'http://otel.go/v1/traces');
  assert.equal(resolvedOn.maxBatchSize, 16);
  const resolvedOff = resolveTelemetryRuntimeOptions(incomingTp, {
    'telemetry-otel': { enabled: false, config: { endpoint: 'http://otel.go/v1/traces' } },
  });
  assert.equal(resolvedOff.exportEnabled, false);

  // 3. End-to-end traceparent wiring into mcpBridge.prepareTurn AND subagent kubea.subagent span in createPiHarness
  const root = mkdtempSync(join(tmpdir(), 'kubea-e2e-trace-'));
  try {
    const store = createLocalSessionStore(root);
    let mcpSeenTraceparent = '';
    const exportedSpans: string[] = [];
    const summaries: unknown[] = [];
    let mainStep = 0;

    const harness = createPiHarness({
      sessionStore: store,
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      mcpBridge: {
        prepareTurn: async (opts) => {
          mcpSeenTraceparent = opts.traceparent ?? '';
          return {
            tools: [{
              name: 'mcp__kubea__get_events',
              label: 'get_events',
              description: 'events',
              parameters: { type: 'object', properties: {} } as never,
              execute: async () => ({ content: [{ type: 'text', text: 'events' }], details: undefined }),
            }],
            kubeaToolCount: 1,
            k8sToolCount: 0,
            close: async () => {},
          };
        },
        clearCache: () => {},
        cachedEntryCount: () => 0,
        pooledClientCount: () => 0,
        closePool: async () => {},
      },
      telemetryFetchFn: async (_url, init) => {
        exportedSpans.push(String(init?.body ?? ''));
        return new Response('{}', { status: 200 });
      },
      streamFnFactory: ({ role }) => () => {
        if (role === 'sub') return makeOkStream('subagent fact');
        mainStep++;
        if (mainStep === 1) {
          const msg: AssistantMessage = {
            role: 'assistant',
            content: [{ type: 'toolCall', id: 'ag-trace', name: 'Agent', arguments: { subagent_type: 'k8s-inspector', prompt: 'check' } }],
            api: 'anthropic-messages',
            provider: 'anthropic',
            model: '__kubea_main__',
            usage: { input: 100, output: 20, cacheRead: 0, cacheWrite: 0, totalTokens: 120, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
            stopReason: 'toolUse',
            timestamp: Date.now(),
          };
          const s = createAssistantMessageEventStream();
          queueMicrotask(() => {
            s.push({ type: 'start', partial: msg });
            s.push({ type: 'done', reason: 'toolUse', message: msg });
            s.end();
          });
          return s;
        }
        return makeOkStream('all done');
      },
    });

    await harness.runTurn(
      {
        session_id: 's-trace-e2e',
        turn_id: 't-trace-e2e',
        user_id: 'alice',
        message: 'run subagent trace test',
        traceparent: incomingTp,
        plugin_snapshot: {
          'telemetry-otel': { enabled: true, config: { endpoint: 'http://otel.mock/v1/traces', batch_size: 10 } },
        },
        execution_scope: { user_id: 'alice', is_super_admin: true, allow_platform_shell: true },
        llm_router_url: 'http://mock.invalid',
        llm_router_token: 'tok',
      },
      (event) => {
        if (event.event !== 'plugin_event') return;
        const { kind, payload } = event.data as { kind: string; payload: unknown };
        if (kind === 'telemetry_summary') summaries.push(payload);
      },
      new AbortController().signal,
    );

    // mcpBridge received turn's rootTraceparent (same traceId, child spanId != raw incoming parentSpanId)
    assert.match(mcpSeenTraceparent, /^00-11223344556677889900aabbccddeeff-[0-9a-f]{16}-01$/);
    assert.notEqual(mcpSeenTraceparent, incomingTp);
    const joinedSpans = exportedSpans.join('\n');
    assert.match(joinedSpans, /kubea\.turn/);
    assert.match(joinedSpans, /kubea\.subagent/);
    assert.match(joinedSpans, /11223344556677889900aabbccddeeff/);
    const traces = JSON.parse(exportedSpans[0]).resourceSpans[0].scopeSpans[0].spans;
    const turnSpan = traces.find((s: { name: string }) => s.name === 'kubea.turn');
    const subSpan = traces.find((s: { name: string }) => s.name === 'kubea.subagent');
    assert.equal(turnSpan.spanId, parseTraceparent(mcpSeenTraceparent)!.parentSpanId);
    assert.equal(subSpan.parentSpanId, turnSpan.spanId);
    assert.equal(summaries.length, 1);
    assert.equal((summaries[0] as { span_count: number }).span_count, 2);

    // 4. Idle /compact respects leading system message AND prior compaction checkpoint (never persists role:'system'!)
    const sid = 'pi:idle-compact-test';
    const filler = 'cluster=prod-bj namespace=ops pod=web-0 OOMKilled '.repeat(220);
    await store.appendEntries(sid, 'alice', [
      { session_id: sid, user_id: 'alice', entry_id: 'e1', parent_id: '', seq: 1, entry_type: 'message', payload: { role: 'system', content: 'persisted system note' }, created_at: new Date().toISOString() },
      { session_id: sid, user_id: 'alice', entry_id: 'e2', parent_id: 'e1', seq: 2, entry_type: 'message', payload: { role: 'user', content: `old turn 1 ${filler}` }, created_at: new Date().toISOString() },
      { session_id: sid, user_id: 'alice', entry_id: 'e3', parent_id: 'e2', seq: 3, entry_type: 'message', payload: { role: 'assistant', content: [{ type: 'text', text: `resp 1 ${filler}` }] }, created_at: new Date().toISOString() },
      { session_id: sid, user_id: 'alice', entry_id: 'e4', parent_id: 'e3', seq: 4, entry_type: 'compaction', payload: { covered: 2, message: { role: 'user', content: '[prior summary]', timestamp: 1 } }, created_at: new Date().toISOString() },
      { session_id: sid, user_id: 'alice', entry_id: 'e5', parent_id: 'e4', seq: 5, entry_type: 'message', payload: { role: 'user', content: `turn 2 ${filler}` }, created_at: new Date().toISOString() },
      { session_id: sid, user_id: 'alice', entry_id: 'e6', parent_id: 'e5', seq: 6, entry_type: 'message', payload: { role: 'assistant', content: [{ type: 'text', text: `resp 2 ${filler}` }] }, created_at: new Date().toISOString() },
      { session_id: sid, user_id: 'alice', entry_id: 'e7', parent_id: 'e6', seq: 7, entry_type: 'message', payload: { role: 'user', content: 'latest question' }, created_at: new Date().toISOString() },
      { session_id: sid, user_id: 'alice', entry_id: 'e8', parent_id: 'e7', seq: 8, entry_type: 'message', payload: { role: 'assistant', content: [{ type: 'text', text: 'latest answer' }] }, created_at: new Date().toISOString() },
    ]);

    const compactRes = await harness.executeCommand!('s-idle', {
      command: '/compact',
      user_id: 'alice',
      sdk_session_id: sid,
      credentials: { model: 'mock', context_window: 8500 },
    });
    assert.equal(compactRes.ok, true);
    assert.ok(compactRes.summary && compactRes.summary === compactRes.text);
    const updatedEntries = await store.listEntries(sid, 'alice');
    const lastCompaction = updatedEntries.findLast((e) => e.entry_type === 'compaction');
    assert.ok(lastCompaction && lastCompaction.entry_id !== 'e4', 'new compaction checkpoint must be appended');
    const cpPayload = lastCompaction!.payload as { covered: number; message: { role: string; content: string } };
    assert.equal(cpPayload.message.role, 'user', 'compaction checkpoint must store summary user message, NEVER leading system message');
    assert.ok(cpPayload.covered > 2, `covered count must advance past prior checkpoint (2), got ${cpPayload.covered}`);
    const context = await harness.executeCommand!('s-idle', {
      command: '/context', user_id: 'alice', sdk_session_id: sid,
      model_info: { model: 'test-model', context_window: 262144, api_protocol: 'openai-responses' },
    });
    assert.equal(context.data?.model, 'test-model');
    assert.equal(context.data?.context_window, 262144);
    assert.equal(context.data?.protocol, 'openai-responses');
    assert.ok(Number(compactRes.data?.post_tokens) < Number(compactRes.data?.pre_tokens));
    assert.equal(context.data?.estimated_tokens, compactRes.data?.post_tokens);
    assert.equal(context.data?.used_tokens, compactRes.data?.post_tokens);
    assert.equal(context.data?.compaction_count, 2);
    assert.equal((await store.listEntries(sid, 'alice')).length, updatedEntries.length);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
