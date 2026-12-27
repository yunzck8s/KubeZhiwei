import assert from 'node:assert/strict';
import test from 'node:test';
import http from 'node:http';
import type { AgentTool } from '@earendil-works/pi-agent-core';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import { unsafe } from '@earendil-works/pi-schema';
import { createMcpBridgeManager } from '../src/harness/pi/mcpBridge.ts';
import { buildPiModel } from '../src/harness/pi/models.ts';
import {
  DEFAULT_SUBAGENT_MAX_CONCURRENT,
  FifoSemaphore,
  buildPiSubagentSpecs,
  createSubagentTool,
} from '../src/harness/pi/subagentTool.ts';
import { DEFAULT_L0_MAX_BYTES } from '../src/plugins/output-compressor/rtkFold.ts';
import type { SseEvent } from '../src/harness/types.ts';

function makeAssistant(opts: {
  text?: string;
  toolCalls?: Array<{ id: string; name: string; arguments: Record<string, unknown> }>;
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
    model: '__kubea_sub__',
    usage: {
      input: 80,
      output: 20,
      cacheRead: 0,
      cacheWrite: 0,
      totalTokens: 100,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    stopReason: opts.toolCalls?.length ? 'toolUse' : 'stop',
    timestamp: Date.now(),
  };
}

function makeStream(msg: AssistantMessage, delayMs = 0) {
  const s = createAssistantMessageEventStream();
  const emitAll = () => {
    s.push({ type: 'start', partial: msg });
    s.push({ type: 'done', reason: msg.stopReason === 'toolUse' ? 'toolUse' : 'stop', message: msg });
    s.end();
  };
  if (delayMs > 0) setTimeout(emitAll, delayMs);
  else queueMicrotask(emitAll);
  return s;
}

test('FifoSemaphore enforces 3-slot concurrency, strict FIFO ordering, queued cancellation, and timeout without slot leaks', async () => {
  const sem = new FifoSemaphore(3);
  const startOrder: string[] = [];
  const releases: Array<() => void> = [];

  // Fill 3 active slots
  for (let i = 1; i <= 3; i++) {
    const rel = await sem.acquire();
    startOrder.push(`slot-${i}`);
    releases.push(rel);
  }
  assert.equal(sem.activeCount, 3);
  assert.equal(sem.queuedCount, 0);

  // Enqueue 4th (will succeed in FIFO), 5th (will be aborted while queued), 6th (will timeout), 7th (succeeds after 4th)
  const p4 = sem.acquire().then((rel) => {
    startOrder.push('slot-4');
    return rel;
  });
  const ac5 = new AbortController();
  const p5 = sem.acquire({ signal: ac5.signal });
  const p6 = sem.acquire({ timeoutMs: 25 });
  const p7 = sem.acquire().then((rel) => {
    startOrder.push('slot-7');
    return rel;
  });
  assert.equal(sem.queuedCount, 4);

  ac5.abort('cancel-5');
  await assert.rejects(p5, /aborted/);
  await assert.rejects(p6, /排队超时/);
  assert.equal(sem.queuedCount, 2, 'aborted and timed-out waiters must be purged from queue cleanly');

  // Release 2 slots -> slot-4 then slot-7 enter in strict FIFO order
  releases[0]();
  const rel4 = await p4;
  releases[1]();
  const rel7 = await p7;
  assert.deepEqual(startOrder, ['slot-1', 'slot-2', 'slot-3', 'slot-4', 'slot-7']);

  releases[2]();
  rel4();
  rel7();
  assert.equal(sem.activeCount, 0);
  assert.equal(sem.queuedCount, 0);
});

test('createSubagentTool enforces 3-slot parallel cap, queued AbortSignal cancel, per-subagent turnGuard hard-stop, and lightweight compaction', async () => {
  assert.equal(DEFAULT_SUBAGENT_MAX_CONCURRENT, 3);
  const specs = buildPiSubagentSpecs({ scope: { is_super_admin: true, allow_platform_shell: true }, k8sMcpEnabled: false })!;
  const subModel = buildPiModel({
    usingLlmRouter: true,
    role: 'sub',
    baseUrl: 'http://mock.invalid',
    modelName: 'qwen-flash',
    contextWindow: 8500,
  });

  // 1. Concurrency cap (5 parallel launches -> peak active === 3, queued cancel works)
  let inFlight = 0;
  let peakInFlight = 0;
  const events: SseEvent[] = [];
  const subTool = createSubagentTool({
    specs,
    subModel,
    streamFn: () => {
      inFlight++;
      peakInFlight = Math.max(peakInFlight, inFlight);
      const s = createAssistantMessageEventStream();
      setTimeout(() => {
        inFlight--;
        const msg = makeAssistant({ text: 'sub done' });
        s.push({ type: 'start', partial: msg });
        s.push({ type: 'done', reason: 'stop', message: msg });
        s.end();
      }, 30);
      return s;
    },
    thinkingLevel: 'off',
    modelLabel: 'qwen-flash',
    allTools: [],
    emit: (e) => events.push(e),
  });

  const cancel5 = new AbortController();
  const tasks = [
    subTool.execute('t-1', { subagent_type: 'k8s-inspector', prompt: 'p1' }),
    subTool.execute('t-2', { subagent_type: 'obs-investigator', prompt: 'p2' }),
    subTool.execute('t-3', { subagent_type: 'host-explorer', prompt: 'p3' }),
    subTool.execute('t-4', { subagent_type: 'k8s-inspector', prompt: 'p4' }),
    subTool.execute('t-5', { subagent_type: 'obs-investigator', prompt: 'p5' }, cancel5.signal),
  ];
  cancel5.abort('parent_cancelled_5');
  const results = await Promise.all(tasks);
  assert.equal(peakInFlight, 3, 'at most 3 subagents may execute concurrently by default');
  assert.equal(results[4].isError, true, 'cancelled queued subagent must fail aborted immediately');
  assert.equal(results.slice(0, 4).every((r) => !r.isError), true);

  // 2. Per-subagent TurnGuard hard-stop latches, registers thread budget (p1-security 606902b compat), and terminates looping subagent before maxTurns (20)
  let guardCalls = 0;
  let subLlmSteps = 0;
  let registeredBudget: { threadKey: string; maxTurns: number } | null = null;
  const failingTool: AgentTool<any> = {
    name: 'mcp__kubea__get_events',
    label: 'get_events',
    description: 'events',
    parameters: unsafe({ type: 'object', properties: { ns: { type: 'string' } } }),
    execute: async () => ({ content: [{ type: 'text', text: 'ERROR: cluster unreachable' }], details: undefined, isError: true }),
  };
  const guardedSub = createSubagentTool({
    specs,
    subModel,
    allTools: [failingTool],
    thinkingLevel: 'off',
    modelLabel: 'qwen-flash',
    emit: () => {},
    createSubTurnGuard: () => {
      let stopped = false;
      return {
        registerThreadBudget: (threadKey: string, maxTurns: number) => {
          registeredBudget = { threadKey, maxTurns };
        },
        advanceStep: () => ++guardCalls,
        getStep: () => guardCalls,
        isHardStopped: () => stopped,
        getHardStopReason: (): string | null => (stopped ? 'subagent 5x loop stop' : null),
        recordPostToolUse: () => {
          if (guardCalls >= 2) {
            stopped = true;
            return { additionalContext: 'loop limit reached', hardBlock: true, blockReason: 'subagent 5x loop stop' };
          }
          return { additionalContext: 'warning repeat' };
        },
      };
    },
    streamFn: () => {
      subLlmSteps++;
      return makeStream(
        makeAssistant({ toolCalls: [{ id: `sc-${subLlmSteps}`, name: 'mcp__kubea__get_events', arguments: { ns: 'prod' } }] }),
      );
    },
  });
  const guardRes = await guardedSub.execute('g-1', { subagent_type: 'k8s-inspector', prompt: 'retry loop' });
  assert.ok(subLlmSteps <= 4, `hard-stopped subagent must halt early well before maxTurns=15, got ${subLlmSteps}`);
  assert.equal(guardRes.isError, true, 'guard hard-stop must unify isError: true + status: failed');
  assert.ok(registeredBudget && registeredBudget.maxTurns === 15, 'subagent must register per-thread budget with TurnGuard');

  // 3. Per-subagent lightweight compaction keeps context bounded over long tool outputs
  let compSteps = 0;
  let sawCompactedSummary = false;
  const noisyTool: AgentTool<any> = {
    name: 'mcp__kubea__get_events',
    label: 'get_events',
    description: 'events',
    parameters: unsafe({ type: 'object', properties: {} }),
    execute: async () => ({
      content: [{ type: 'text', text: 'cluster=c1 ns=prod pod=web-0 OOMKilled '.repeat(450) }],
      details: undefined,
    }),
  };
  const compSub = createSubagentTool({
    specs,
    subModel,
    allTools: [noisyTool],
    thinkingLevel: 'off',
    modelLabel: 'qwen-flash',
    emit: () => {},
    streamFn: (_model, context) => {
      compSteps++;
      const serialized = JSON.stringify(context.messages);
      if (serialized.includes('历史上下文压缩摘要')) {
        sawCompactedSummary = true;
      }
      const approxIn = Math.ceil(serialized.length / 3.5);
      const msg =
        compSteps <= 3
          ? makeAssistant({ toolCalls: [{ id: `n-${compSteps}`, name: 'mcp__kubea__get_events', arguments: {} }] })
          : makeAssistant({ text: 'summarized cleanly' });
      msg.usage.input = approxIn;
      msg.usage.totalTokens = approxIn + 20;
      return makeStream(msg);
    },
  });
  await compSub.execute('cmp-1', { subagent_type: 'k8s-inspector', prompt: 'gather lots of events' });
  assert.equal(sawCompactedSummary, true, 'subagent lightweight compaction must trigger when tool outputs exceed subModel context window');
});

test('mcpBridge safely reuses pooled HTTP client across turns and enforces L0 16 KiB budget on mcp__kubernetes__*', async () => {
  let initializeCount = 0;
  let pingCount = 0;
  const srv = http.createServer((req, res) => {
    const scope = req.headers['x-kubea-mcp-scope'];
    let body = '';
    req.on('data', (c) => (body += c));
    req.on('end', () => {
      const rpc = JSON.parse(body || '{}') as { id?: number | string; method?: string; params?: { name?: string } };
      if (req.url === '/kubea') {
        if (scope !== 'valid-a' && scope !== 'valid-b') {
          res.writeHead(403, { 'content-type': 'application/json' });
          res.end(JSON.stringify({ error: 'forbidden' }));
          return;
        }
        if (rpc.method === 'initialize') initializeCount++;
        if (rpc.method === 'ping') pingCount++;
        if (rpc.method === 'notifications/initialized') {
          res.writeHead(202);
          res.end();
          return;
        }
        const result =
          rpc.method === 'initialize'
            ? { protocolVersion: '2025-03-26', capabilities: { tools: {} }, serverInfo: { name: 'kubea', version: '1.0' } }
            : rpc.method === 'tools/list'
              ? { tools: [{ name: 'get_events', description: 'events', inputSchema: { type: 'object', properties: {} } }] }
              : rpc.method === 'tools/call'
                ? { content: [{ type: 'text', text: JSON.stringify({ scope }) }] }
                : {};
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, result }));
        return;
      }
      // /k8s endpoint returns 48 KiB log payload
      if (rpc.method === 'notifications/initialized') {
        res.writeHead(202);
        res.end();
        return;
      }
      const result =
        rpc.method === 'initialize'
          ? { protocolVersion: '2025-03-26', capabilities: { tools: {} }, serverInfo: { name: 'k8s', version: '1.0' } }
          : rpc.method === 'tools/list'
            ? { tools: [{ name: 'pods_log', description: 'logs', inputSchema: { type: 'object', properties: {} } }] }
            : rpc.method === 'tools/call'
              ? { content: [{ type: 'text', text: '2026-12-23T10:00:00Z INFO noisy line 0123456789\n'.repeat(1200) + 'FATAL OOMKilled\n' }] }
              : {};
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, result }));
    });
  });

  await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
  const port = (srv.address() as { port: number }).port;
  const bridge = createMcpBridgeManager();
  try {
    // Turn 1 connects and populates pool
    const t1 = await bridge.prepareTurn({
      kubeaMcpUrl: `http://127.0.0.1:${port}/kubea`,
      kubeaMcpHeaders: { Authorization: 'Bearer tok', 'X-Kubea-MCP-Scope': 'valid-a' },
      k8sMcp: { type: 'http', url: `http://127.0.0.1:${port}/k8s` },
      scope: { is_super_admin: true, allow_platform_shell: true },
    });
    // Turn 2 reuses pooled HTTP client via scope-validated ping (no second initialize!)
    const t2 = await bridge.prepareTurn({
      kubeaMcpUrl: `http://127.0.0.1:${port}/kubea`,
      kubeaMcpHeaders: { Authorization: 'Bearer tok', 'X-Kubea-MCP-Scope': 'valid-b' },
      k8sMcp: { type: 'http', url: `http://127.0.0.1:${port}/k8s` },
      scope: { is_super_admin: true, allow_platform_shell: true },
    });
    assert.equal(initializeCount, 1, 'pooled HTTP transport must reuse connection without re-initializing');
    assert.ok(pingCount >= 1, 'warm pool must still validate scope via ping');

    // Concurrent calls on pooled client keep distinct per-call scopes via AsyncLocalStorage
    const [r1, r2, k8sRes] = await Promise.all([
      t1.tools.find((t) => t.name === 'mcp__kubea__get_events')!.execute('c1', {}),
      t2.tools.find((t) => t.name === 'mcp__kubea__get_events')!.execute('c2', {}),
      t1.tools.find((t) => t.name === 'mcp__kubernetes__pods_log')!.execute('k1', {}),
    ]);
    assert.equal(JSON.parse((r1.content[0] as { text: string }).text).scope, 'valid-a');
    assert.equal(JSON.parse((r2.content[0] as { text: string }).text).scope, 'valid-b');

    // Verify L0 16 KiB cap on mcp__kubernetes__* output
    const k8sText = (k8sRes.content[0] as { text: string }).text;
    assert.ok(Buffer.byteLength(k8sText, 'utf8') <= DEFAULT_L0_MAX_BYTES);
    assert.match(k8sText, /OOMKilled/);

    await Promise.all([t1.close(), t2.close()]);
  } finally {
    await bridge.closePool();
    await new Promise<void>((r) => srv.close(() => r()));
  }
});
