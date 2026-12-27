import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import {
  McpHttpAuthError,
  createMcpBridgeManager,
} from '../src/harness/pi/mcpBridge.ts';
import type { ExecutionScope } from '../src/chatScope.ts';

interface CapturedRequest {
  method: string;
  rpcMethod?: string;
  toolName?: string;
  auth?: string;
  scope?: string;
  remToken?: string;
  notifyToken?: string;
  toolUseId?: string;
}

function startMockMcpServer(opts: {
  requireScope?: boolean;
  validScopes?: Set<string>;
  tools: Array<{ name: string; description: string; inputSchema: Record<string, unknown> }>;
  onCallTool?: (name: string, args: unknown, req: CapturedRequest) => { content: Array<{ type: 'text'; text: string }>; isError?: boolean };
}) {
  const captured: CapturedRequest[] = [];
  const server = http.createServer((req, res) => {
    const auth = typeof req.headers.authorization === 'string' ? req.headers.authorization : undefined;
    const scope = typeof req.headers['x-kubea-mcp-scope'] === 'string' ? req.headers['x-kubea-mcp-scope'] : undefined;
    const remToken = typeof req.headers['x-kubea-remediation-run'] === 'string' ? req.headers['x-kubea-remediation-run'] : undefined;
    const notifyToken = typeof req.headers['x-kubea-schedule-notify-run'] === 'string' ? req.headers['x-kubea-schedule-notify-run'] : undefined;
    const toolUseId = typeof req.headers['x-kubea-tool-use-id'] === 'string' ? req.headers['x-kubea-tool-use-id'] : undefined;

    if (opts.requireScope && (!scope || (opts.validScopes && !opts.validScopes.has(scope)))) {
      captured.push({ method: req.method ?? '', auth, scope, remToken, notifyToken });
      res.writeHead(403, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ error: 'forbidden: invalid or expired X-Kubea-MCP-Scope' }));
      return;
    }

    let body = '';
    req.on('data', (c) => (body += c));
    req.on('end', () => {
      if (!body.trim()) {
        res.writeHead(200);
        res.end();
        return;
      }
      const rpc = JSON.parse(body) as { id?: number | string; method?: string; params?: { name?: string; arguments?: unknown } };
      const cap: CapturedRequest = {
        method: req.method ?? '',
        rpcMethod: rpc.method,
        toolName: rpc.params?.name,
        auth,
        scope,
        remToken,
        notifyToken,
        toolUseId,
      };
      captured.push(cap);

      if (rpc.method === 'initialize') {
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(
          JSON.stringify({
            jsonrpc: '2.0',
            id: rpc.id,
            result: {
              protocolVersion: '2025-03-26',
              capabilities: { tools: {} },
              serverInfo: { name: 'mock-mcp', version: '1.0.0' },
            },
          }),
        );
        return;
      }
      if (rpc.method === 'notifications/initialized') {
        res.writeHead(202);
        res.end();
        return;
      }
      if (rpc.method === 'tools/list') {
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, result: { tools: opts.tools } }));
        return;
      }
      if (rpc.method === 'tools/call') {
        const result = opts.onCallTool
          ? opts.onCallTool(rpc.params?.name ?? '', rpc.params?.arguments ?? {}, cap)
          : { content: [{ type: 'text', text: JSON.stringify({ ok: true, tool: rpc.params?.name }) }] };
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, result }));
        return;
      }
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, result: {} }));
    });
  });

  return {
    captured,
    start: async () => {
      await new Promise<void>((r) => server.listen(0, '127.0.0.1', r));
      const addr = server.address() as { port: number };
      return `http://127.0.0.1:${addr.port}/mcp`;
    },
    close: () => new Promise<void>((r) => server.close(() => r())),
  };
}

test('export_logs gets the Go streaming budget plus cleanup time and still propagates cancellation', async (t) => {
  const srv = startMockMcpServer({
    tools: ['export_logs', 'get_events'].map((name) => ({ name, description: name, inputSchema: { type: 'object' } })),
    onCallTool: (name) => {
      // The SDK request timer is already armed when the server receives tools/call.
      if (name === 'export_logs') t.mock.timers.tick(61_000);
      return { content: [{ type: 'text', text: 'done' }] };
    },
  });
  t.after(() => srv.close());
  const turn = await createMcpBridgeManager().prepareTurn({
    kubeaMcpUrl: await srv.start(),
    kubeaMcpHeaders: { Authorization: 'Bearer fixture', 'X-Kubea-MCP-Scope': 'scope-test' },
    scope: { allowed_mcp_tools: ['mcp__kubea__export_logs', 'mcp__kubea__get_events'] },
  });
  t.after(() => turn.close());
  const call = t.mock.method(Client.prototype, 'callTool');
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const signal = new AbortController().signal;
  for (const name of ['export_logs', 'get_events']) {
    const tool = turn.tools.find((tool) => tool.name === 'mcp__kubea__' + name)!;
    const result = await tool.execute('test-' + name, {}, signal);
    assert.ok(!result.isError);
  }
  assert.equal(call.mock.calls.length, 2);
  const [exportOpts, normalOpts] = call.mock.calls.map((c) => c.arguments[2]);
  assert.equal(exportOpts?.timeout, 195_000);
  assert.equal(exportOpts?.signal, signal);
  assert.equal(normalOpts?.timeout, undefined);
  assert.equal(normalOpts?.signal, signal);
});

test('H1: lazy MCP discovery succeeds with valid Bearer+scope and fails closed 403 on missing/expired scope even with warm cache', async () => {
  const srv = startMockMcpServer({
    requireScope: true,
    validScopes: new Set(['scope-valid']),
    tools: [
      {
        name: 'get_events',
        description: 'Get K8s events',
        inputSchema: { type: 'object', properties: { cluster: { type: 'string' } }, additionalProperties: false },
      },
      {
        name: 'error_tool',
        description: 'Always errors',
        inputSchema: { type: 'object', properties: {} },
      },
    ],
    onCallTool: (name, args) => {
      if (name === 'error_tool') {
        return { isError: true, content: [{ type: 'text', text: 'ERROR: cluster not found' }] };
      }
      return { content: [{ type: 'text', text: JSON.stringify({ truncated: true, shown: 1, args }) }] };
    },
  });
  const url = await srv.start();
  const bridge = createMcpBridgeManager();
  try {
    assert.equal(bridge.cachedEntryCount(), 0, 'must NOT pre-fetch on cold start');

    // Missing scope fails closed 403 and must NOT populate cache
    await assert.rejects(
      () =>
        bridge.prepareTurn({
          kubeaMcpUrl: url,
          kubeaMcpHeaders: { Authorization: 'Bearer tok-1' },
        }),
      (err: unknown) => err instanceof McpHttpAuthError && err.status === 403,
    );
    assert.equal(bridge.cachedEntryCount(), 0);

    // Valid scope succeeds lazily and populates static tool definition cache
    const turn = await bridge.prepareTurn({
      kubeaMcpUrl: url,
      kubeaMcpHeaders: { Authorization: 'Bearer tok-1', 'X-Kubea-MCP-Scope': 'scope-valid' },
      scope: { is_super_admin: true, allow_platform_shell: true },
    });
    assert.equal(bridge.cachedEntryCount(), 1);
    const evTool = turn.tools.find((t) => t.name === 'mcp__kubea__get_events');
    assert.ok(evTool);
    const callRes = await evTool.execute('tc-1', { cluster: 'c1' });
    assert.equal(callRes.isError, undefined);
    assert.match(String((callRes.content[0] as { text: string }).text), /"cluster":"c1"/);

    // error_tool isn't in KUBEA_MCP_READONLY_TOOLS so it must be pruned out
    assert.equal(turn.tools.some((t) => t.name === 'mcp__kubea__error_tool'), false);
    await turn.close();

    // Expired/invalid scope MUST STILL fail closed 403 even though cache is warm!
    await assert.rejects(
      () =>
        bridge.prepareTurn({
          kubeaMcpUrl: url,
          kubeaMcpHeaders: { Authorization: 'Bearer tok-1', 'X-Kubea-MCP-Scope': 'scope-expired' },
        }),
      (err: unknown) => err instanceof McpHttpAuthError && err.status === 403,
    );
  } finally {
    await srv.close();
  }
});

test('H1: concurrent turns with distinct scopes & tokens never cross-contaminate and never leak headers to k8s MCP', async () => {
  const kubeaSrv = startMockMcpServer({
    requireScope: true,
    validScopes: new Set(['scope-a', 'scope-b']),
    tools: [
      { name: 'get_events', description: 'events', inputSchema: { type: 'object', properties: {} } },
      { name: 'remediate_rollout_restart', description: 'remediate', inputSchema: { type: 'object', properties: {} } },
      { name: 'send_wecom_notification', description: 'notify', inputSchema: { type: 'object', properties: {} } },
    ],
  });
  const k8sSrv = startMockMcpServer({
    requireScope: false,
    tools: [{ name: 'pods_list', description: 'list pods', inputSchema: { type: 'object', properties: {} } }],
  });

  const kubeaUrl = await kubeaSrv.start();
  const k8sUrl = await k8sSrv.start();
  const bridge = createMcpBridgeManager();

  const scopeA: ExecutionScope = {
    system_kind: 'investigate',
    allow_platform_shell: false,
    allowed_mcp_tools: ['mcp__kubea__get_events', 'mcp__kubea__remediate_rollout_restart'],
  };
  const scopeB: ExecutionScope = {
    system_kind: 'schedule',
    allow_platform_shell: false,
    allowed_mcp_tools: ['mcp__kubea__get_events', 'mcp__kubea__send_wecom_notification'],
  };
  const scopeSuper: ExecutionScope = {
    is_super_admin: true,
    allow_platform_shell: true,
  };

  try {
    const [turnA, turnB, turnSuper] = await Promise.all([
      bridge.prepareTurn({
        kubeaMcpUrl: kubeaUrl,
        kubeaMcpHeaders: {
          Authorization: 'Bearer tok-A',
          'X-Kubea-MCP-Scope': 'scope-a',
          'X-Kubea-Remediation-Run': 'rem-A',
        },
        k8sMcp: { type: 'http', url: k8sUrl },
        scope: scopeA,
        remediationRunToken: 'rem-A',
      }),
      bridge.prepareTurn({
        kubeaMcpUrl: kubeaUrl,
        kubeaMcpHeaders: {
          Authorization: 'Bearer tok-B',
          'X-Kubea-MCP-Scope': 'scope-b',
          'X-Kubea-Schedule-Notify-Run': 'snt-B',
        },
        k8sMcp: { type: 'http', url: k8sUrl },
        scope: scopeB,
        scheduleNotifyToken: 'snt-B',
      }),
      bridge.prepareTurn({
        kubeaMcpUrl: kubeaUrl,
        kubeaMcpHeaders: {
          Authorization: 'Bearer tok-A',
          'X-Kubea-MCP-Scope': 'scope-a',
        },
        k8sMcp: { type: 'http', url: k8sUrl },
        scope: scopeSuper,
      }),
    ]);

    // Pruning isolation: cache hit must NOT widen permissions
    assert.deepEqual(
      turnA.tools.map((t) => t.name).sort(),
      ['mcp__kubea__get_events', 'mcp__kubea__remediate_rollout_restart'],
    );
    assert.deepEqual(
      turnB.tools.map((t) => t.name).sort(),
      ['mcp__kubea__get_events', 'mcp__kubea__send_wecom_notification'],
    );
    assert.ok(turnSuper.tools.some((t) => t.name === 'mcp__kubernetes__pods_list'));

    // Concurrent calls preserve exact per-turn headers
    await Promise.all([
      turnA.tools.find((t) => t.name === 'mcp__kubea__remediate_rollout_restart')!.execute('a-1', {}),
      turnB.tools.find((t) => t.name === 'mcp__kubea__send_wecom_notification')!.execute('b-1', {}),
      turnSuper.tools.find((t) => t.name === 'mcp__kubernetes__pods_list')!.execute('s-1', {}),
    ]);

    const remCall = kubeaSrv.captured.find((c) => c.rpcMethod === 'tools/call' && c.toolName === 'remediate_rollout_restart');
    assert.equal(remCall?.scope, 'scope-a');
    assert.equal(remCall?.remToken, 'rem-A');
    assert.equal(remCall?.notifyToken, undefined);

    const notifyCall = kubeaSrv.captured.find((c) => c.rpcMethod === 'tools/call' && c.toolName === 'send_wecom_notification');
    assert.equal(notifyCall?.scope, 'scope-b');
    assert.equal(notifyCall?.notifyToken, 'snt-B');
    assert.equal(notifyCall?.remToken, undefined);

    // Physical dual-transport isolation: zero KubeZhiwei Bearer/Scope headers ever sent to k8s MCP!
    assert.ok(k8sSrv.captured.length > 0);
    for (const c of k8sSrv.captured) {
      assert.equal(c.auth, undefined, 'k8s MCP must never receive KubeZhiwei Authorization header');
      assert.equal(c.scope, undefined, 'k8s MCP must never receive X-Kubea-MCP-Scope header');
      assert.equal(c.remToken, undefined);
      assert.equal(c.notifyToken, undefined);
    }

    await Promise.all([turnA.close(), turnB.close(), turnSuper.close()]);
  } finally {
    await Promise.all([kubeaSrv.close(), k8sSrv.close()]);
  }
});

test('C2-b: concurrent Go MCP tool calls on the same turn forward distinct X-Kubea-Tool-Use-Id headers without leaking to k8s MCP', async () => {
  const kubeaSrv = startMockMcpServer({
    requireScope: true,
    validScopes: new Set(['scope-c2b']),
    tools: [
      { name: 'get_events', description: 'events', inputSchema: { type: 'object', properties: { tag: { type: 'string' } } } },
    ],
    onCallTool: (_name, args, req) => ({
      content: [{ type: 'text', text: JSON.stringify({ tag: (args as { tag?: string }).tag, toolUseId: req.toolUseId }) }],
    }),
  });
  const k8sSrv = startMockMcpServer({
    requireScope: false,
    tools: [{ name: 'pods_list', description: 'list pods', inputSchema: { type: 'object', properties: {} } }],
  });

  const kubeaUrl = await kubeaSrv.start();
  const k8sUrl = await k8sSrv.start();
  const bridge = createMcpBridgeManager();

  try {
    const turn = await bridge.prepareTurn({
      kubeaMcpUrl: kubeaUrl,
      kubeaMcpHeaders: { Authorization: 'Bearer tok-c2b', 'X-Kubea-MCP-Scope': 'scope-c2b' },
      k8sMcp: { type: 'http', url: k8sUrl },
      scope: { is_super_admin: true, allow_platform_shell: true },
    });

    const evTool = turn.tools.find((t) => t.name === 'mcp__kubea__get_events')!;
    const k8sTool = turn.tools.find((t) => t.name === 'mcp__kubernetes__pods_list')!;
    assert.ok(evTool);
    assert.ok(k8sTool);

    const [res1, res2] = await Promise.all([
      evTool.execute('call-alpha-111', { tag: 'alpha' }),
      evTool.execute('call-beta-222', { tag: 'beta' }),
      k8sTool.execute('call-k8s-333', {}),
    ]);

    const body1 = JSON.parse((res1.content[0] as { text: string }).text) as { tag: string; toolUseId: string };
    const body2 = JSON.parse((res2.content[0] as { text: string }).text) as { tag: string; toolUseId: string };
    assert.deepEqual(body1, { tag: 'alpha', toolUseId: 'call-alpha-111' });
    assert.deepEqual(body2, { tag: 'beta', toolUseId: 'call-beta-222' });

    const calls = kubeaSrv.captured.filter((c) => c.rpcMethod === 'tools/call');
    assert.equal(calls.length, 2);
    assert.deepEqual(
      calls.map((c) => c.toolUseId).sort(),
      ['call-alpha-111', 'call-beta-222'],
    );

    // k8s MCP must NEVER receive X-Kubea-Tool-Use-Id
    assert.ok(k8sSrv.captured.length > 0);
    for (const c of k8sSrv.captured) {
      assert.equal(c.toolUseId, undefined, 'k8s MCP must never receive X-Kubea-Tool-Use-Id');
    }

    await turn.close();
  } finally {
    await Promise.all([kubeaSrv.close(), k8sSrv.close()]);
  }
});
