import assert from 'node:assert/strict';
import test from 'node:test';
import http from 'node:http';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import type { AgentMessage } from '@earendil-works/pi-agent-core';
import {
  MAX_RECALL_BYTES,
  StandaloneArtifactStore,
  assertOutsideWorkspace,
  createPluginStorage,
} from '../src/extensions/storage.ts';
import {
  compactMessagesIfNeeded,
  estimateCalibratedContextTokens,
  estimateMessageTokens,
} from '../src/harness/pi/compaction.ts';
import { pruneContextMessagesL1 } from '../src/plugins/context-manager/pruner.ts';
import {
  DEFAULT_L0_MAX_BYTES,
  compressJsonPreservingStructure,
  compressOutputL0,
  foldRepeatedLines,
  groupGrepOutput,
  stripAnsi,
} from '../src/plugins/output-compressor/rtkFold.ts';

test('L0 rtkFold: strips ANSI, folds repeated lines while keeping errors, groups grep, preserves JSON metadata & 16 KiB UTF-8 cap + source_truncated', () => {
  // ANSI strip
  assert.equal(stripAnsi('\u001b[31mERROR\u001b[0m: pod \u001b[1;33mapi-0\u001b[0m failed'), 'ERROR: pod api-0 failed');

  // Repeated-line folding preserves error lines
  const repeated = [
    '2026-12-23T10:00:01Z INFO healthcheck ok request_id=abcdef1234567890',
    '2026-12-23T10:00:02Z INFO healthcheck ok request_id=fedcba0987654321',
    '2026-12-23T10:00:03Z INFO healthcheck ok request_id=1234567890abcdef',
    '2026-12-23T10:00:04Z ERROR OOMKilled container=app exit code: 137',
    '2026-12-23T10:00:05Z INFO healthcheck ok request_id=aaaaaaaaaaaaaaaa',
  ].join('\n');
  const folded = foldRepeatedLines(repeated);
  assert.equal(folded.repetitions, 2);
  assert.match(folded.text, /repeated 3 times/);
  assert.match(folded.text, /OOMKilled/);

  // Grep grouping
  const grepRaw = Array.from({ length: 10 }, (_, i) => `src/service/a.go:${i + 10}:matched line ${i}`).join('\n');
  const grouped = groupGrepOutput(grepRaw);
  assert.equal(grouped.grouped, true);
  assert.match(grouped.text, /src\/service\/a\.go \(10 matches\)/);

  // JSON structural preservation
  const bigJson = JSON.stringify({
    generated_at: '2026-12-23T10:00:00Z',
    is_complete: false,
    shown: 50,
    total: 500,
    items: Array.from({ length: 120 }, (_, i) => ({ pod: `pod-${i}`, msg: 'x'.repeat(200) })),
  });
  const jsonComp = compressJsonPreservingStructure(bigJson, 8192);
  assert.equal(jsonComp.compressed, true);
  const reparsed = JSON.parse(jsonComp.text) as Record<string, unknown>;
  assert.equal(reparsed.is_complete, false);
  assert.equal(reparsed.total, 500);
  assert.equal(reparsed.shown, 50);

  // 16 KiB UTF-8 cap (with Chinese multi-byte chars) + upstream source_truncated + archive failure fallback
  const hugeLogs =
    '2026-12-23T10:00:00Z 正常日志输出 '.repeat(900) +
    '\n2026-12-23T10:05:00Z FATAL CrashLoopBackOff exit code: 137\n' +
    '... (output truncated at 256 KiB)';
  const res = compressOutputL0(hugeLogs, { maxBytes: DEFAULT_L0_MAX_BYTES, archiveFailed: true });
  assert.ok(Buffer.byteLength(res.text, 'utf8') <= DEFAULT_L0_MAX_BYTES);
  assert.equal(res.sourceTruncated, true);
  assert.equal(res.originalBytes, undefined, 'upstream-truncated input must keep originalBytes unknown');
  assert.match(res.text, /source_truncated=true/);
  assert.match(res.text, /归档失败，无法回查原文/);
  assert.equal(/ref_id=/.test(res.text), false, 'archive failure must NEVER fabricate ref_id');
});

test('Managed artifact storage refuses inside-workspace path, enforces user/session isolation, <=8 KiB recall, keyword/offset, and remote Go internal contract', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-art-test-'));
  const ws = join(root, 'workspaces', 'users', 'alice', 'ws1');
  const outsideArtDir = join(root, 'agent-artifacts');
  try {
    // Reject inside-workspace storage strictly!
    assert.throws(() => assertOutsideWorkspace(join(ws, '.kubea-archive'), ws), /NEVER reside inside user workspace/);

    const store = new StandaloneArtifactStore({ artifactDir: outsideArtDir, workspaceCwd: ws });
    const rawContent =
      'Authorization: Bearer super-secret-token-9999\n' +
      Array.from({ length: 400 }, (_, i) => `line-${i}: ${i === 250 ? 'NEEDLE_OOM_EVENT' : 'normal log payload 0123456789'}`).join('\n');

    const archived = await store.archive(
      { userId: 'alice', sessionId: 'sess-1', turnId: 't-1' },
      { sourceTool: 'Bash', content: rawContent, originalBytes: Buffer.byteLength(rawContent, 'utf8') },
    );
    assert.equal(archived.ok, true);
    assert.ok(archived.refId);

    // Path traversal / arbitrary filesystem paths strictly rejected
    const badPath = await store.recall({ userId: 'alice', sessionId: 'sess-1' }, { refId: '../../etc/passwd' });
    assert.equal(badPath.ok, false);
    assert.equal(badPath.status, 'invalid');

    // Cross-user isolation
    const crossUser = await store.recall({ userId: 'bob', sessionId: 'sess-1' }, { refId: archived.refId! });
    assert.equal(crossUser.ok, false);
    assert.equal(crossUser.status, 'forbidden');

    // Authorized recall <= 8 KiB + secret scrubbed + keyword filter
    const recalled = await store.recall(
      { userId: 'alice', sessionId: 'sess-1' },
      { refId: archived.refId!, limit: 99_999 },
    );
    assert.equal(recalled.ok, true);
    assert.ok(Buffer.byteLength(recalled.text!, 'utf8') <= MAX_RECALL_BYTES);
    assert.equal(recalled.text!.includes('super-secret-token-9999'), false, 'secret must be redacted on archive');

    const kw = await store.recall(
      { userId: 'alice', sessionId: 'sess-1' },
      { refId: archived.refId!, keyword: 'NEEDLE_OOM_EVENT' },
    );
    assert.equal(kw.ok, true);
    assert.match(kw.text!, /NEEDLE_OOM_EVENT/);

    // Session revocation returns expired immediately
    await store.revokeSession('sess-1');
    const afterRevoke = await store.recall({ userId: 'alice', sessionId: 'sess-1' }, { refId: archived.refId! });
    assert.equal(afterRevoke.ok, false);
    assert.equal(afterRevoke.status, 'expired');

    // Remote Go internal endpoint contract test (POST /api/agent/internal/artifacts & /recall with SIDECAR_TOKEN + X-Kubea-MCP-Scope)
    const seenHeaders: Array<{ url: string; auth?: string; scope?: string }> = [];
    const srv = http.createServer((req, res) => {
      seenHeaders.push({
        url: req.url ?? '',
        auth: String(req.headers.authorization ?? ''),
        scope: String(req.headers['x-kubea-mcp-scope'] ?? ''),
      });
      let body = '';
      req.on('data', (c) => (body += c));
      req.on('end', () => {
        if (req.url === '/api/agent/internal/artifacts') {
          res.writeHead(200, { 'content-type': 'application/json' });
          res.end(JSON.stringify({ msg: 'ok', data: { ref_id: 'art_remote_1234', archived_bytes: 512, source_truncated: false } }));
          return;
        }
        if (req.url === '/api/agent/internal/artifacts/recall') {
          res.writeHead(200, { 'content-type': 'application/json' });
          res.end(JSON.stringify({ msg: 'ok', data: { ref_id: 'art_remote_1234', content: 'remote recalled slice', offset: 0, next_offset: 21, returned_bytes: 21, total_bytes: 21, source_truncated: false } }));
          return;
        }
        res.writeHead(404);
        res.end();
      });
    });
    await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
    try {
      const port = (srv.address() as { port: number }).port;
      const remoteStorage = createPluginStorage({
        mode: 'remote',
        bffUrl: `http://127.0.0.1:${port}`,
        sidecarToken: 'sc-tok-1',
        mcpScopeToken: 'scope-hmac-1',
        workspaceBase: join(root, 'workspaces'),
        sessionId: 'sess-rem',
        userId: 'alice',
        turnId: 't-rem',
      });
      const ar = await remoteStorage.archiveOutput({ sourceTool: 'Bash', content: 'hello remote' });
      assert.equal(ar.ok, true);
      assert.equal(ar.refId, 'art_remote_1234');
      const rec = await remoteStorage.recallOutput({ refId: 'art_remote_1234', keyword: 'remote' });
      assert.equal(rec.ok, true);
      assert.equal(rec.text, 'remote recalled slice');
      assert.equal(seenHeaders[0].auth, 'Bearer sc-tok-1');
      assert.equal(seenHeaders[0].scope, 'scope-hmac-1');
      assert.equal(seenHeaders[1].scope, 'scope-hmac-1');
    } finally {
      await new Promise<void>((r) => srv.close(() => r()));
    }
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('L1 cache-aware pruning emits prune_decision, protects recent 3 steps & write/OOB receipts, and respects warm-cache cost', async () => {
  const longReadonly = 'log line '.repeat(400);
  const messages: AgentMessage[] = [
    { role: 'system', content: 'sys', timestamp: 0 } as AgentMessage,
    { role: 'user', content: 'check pod', timestamp: 1 },
    // Old step 1: prunable readonly toolResult + protected OOB Secret receipt
    {
      role: 'assistant',
      content: [
        { type: 'toolCall', id: 'c1', name: 'mcp__kubea__query_logs', arguments: {} },
        { type: 'toolCall', id: 'c2', name: 'mcp__kubea__k8s_prepare_secret_update', arguments: {} },
      ],
      timestamp: 2,
    } as AgentMessage,
    { role: 'toolResult', toolCallId: 'c1', toolName: 'mcp__kubea__query_logs', content: [{ type: 'text', text: longReadonly }], isError: false, timestamp: 3 } as AgentMessage,
    { role: 'toolResult', toolCallId: 'c2', toolName: 'mcp__kubea__k8s_prepare_secret_update', content: [{ type: 'text', text: 'receipt ticket_id=tkt_999 ' + 'x'.repeat(2000) }], isError: false, timestamp: 4 } as AgentMessage,
    // Protected last 3 steps (steps 2, 3, 4)
    ...[2, 3, 4].flatMap((n) => [
      { role: 'assistant', content: [{ type: 'toolCall', id: `p${n}`, name: 'mcp__kubea__get_events', arguments: {} }], timestamp: n * 10 } as AgentMessage,
      { role: 'toolResult', toolCallId: `p${n}`, toolName: 'mcp__kubea__get_events', content: [{ type: 'text', text: 'recent '.repeat(300) }], isError: false, timestamp: n * 10 + 1 } as AgentMessage,
    ]),
  ];

  // Warm cache with tiny savings relative to huge suffix -> skip pruning!
  const warmSkip = await pruneContextMessagesL1(messages, {
    contextWindow: 128_000,
    cacheReadTokens: 60_000,
    expectedRemainingTurns: 1,
    protectRecentSteps: 3,
  });
  assert.equal(warmSkip.decision.triggered, false);
  assert.equal(warmSkip.decision.reason, 'cache_rebuild_exceeds_savings');

  // Cold cache (or positive benefit) -> prunes c1 ONLY, keeps OOB receipt c2 & recent 3 steps intact!
  const coldPruned = await pruneContextMessagesL1(messages, {
    contextWindow: 128_000,
    cacheReadTokens: 0,
    protectRecentSteps: 3,
    archiveBeforePrune: async () => 'art_pruned_c1',
  });
  assert.equal(coldPruned.decision.triggered, true);
  assert.equal(coldPruned.decision.pruned_count, 1);
  const c1Text = ((coldPruned.messages[3] as { content: Array<{ text: string }> }).content[0]).text;
  const c2Text = ((coldPruned.messages[4] as { content: Array<{ text: string }> }).content[0]).text;
  assert.match(c1Text, /ref_id=art_pruned_c1/);
  assert.match(c2Text, /ticket_id=tkt_999/, 'OOB secret receipt must NEVER be pruned');
  // Original array message must remain unmutated!
  assert.equal(((messages[3] as { content: Array<{ text: string }> }).content[0]).text, longReadonly);
});

test('L2 compaction strips thinking before estimation, calibrates via input+cacheRead+cacheWrite, and executes subModel -> mainModel -> deterministic fallback chain', async () => {
  // 1. Thinking blocks stripped BEFORE token estimation
  const heavyThinkingMsg = {
    role: 'assistant' as const,
    content: [
      { type: 'thinking' as const, thinking: 'T'.repeat(50_000) },
      { type: 'text' as const, text: 'short visible answer' },
    ],
    timestamp: 1,
  } as AgentMessage;
  assert.ok(estimateMessageTokens(heavyThinkingMsg) < 100, 'thinking blocks must be excluded before token estimation');

  // 2. Normalized real input calibration (`input + cacheRead + cacheWrite`, no output/double counting)
  const calMessages: AgentMessage[] = [
    { role: 'user', content: 'hi', timestamp: 1 },
    {
      role: 'assistant',
      content: [{ type: 'text', text: 'ok' }],
      stopReason: 'stop',
      usage: { input: 1000, cacheRead: 4000, cacheWrite: 500, output: 999, totalTokens: 6499 },
      timestamp: 2,
    } as AgentMessage,
    { role: 'user', content: 'next', timestamp: 3 },
  ];
  const cal = estimateCalibratedContextTokens(calMessages);
  assert.equal(cal.calibrated, true);
  assert.equal(cal.realInputTokens, 5500, 'must equal input(1000) + cacheRead(4000) + cacheWrite(500)');

  // 3. Fallback chain: subModel -> mainModel -> deterministic extractor
  const filler = 'cluster=prod-bj namespace=billing pod=pay-0 OOMKilled ticket_id=tkt_sec1 '.repeat(360);
  const longConv: AgentMessage[] = [
    { role: 'user', content: `investigate ${filler}`, timestamp: 1 },
    {
      role: 'assistant',
      content: [{ type: 'toolCall', id: 'w1', name: 'mcp__kubea__k8s_rollout_restart', arguments: { name: 'pay' } }],
      timestamp: 2,
    } as AgentMessage,
    {
      role: 'toolResult',
      toolCallId: 'w1',
      toolName: 'mcp__kubea__k8s_rollout_restart',
      content: [{ type: 'text', text: 'restarted deployment/pay ok ref_id=art_abc123 Bearer leaked-tok-999999' }],
      isError: false,
      timestamp: 3,
    } as AgentMessage,
    { role: 'user', content: 'next check', timestamp: 4 },
    { role: 'assistant', content: [{ type: 'text', text: 'checking' }], timestamp: 5 } as AgentMessage,
  ];

  // Sub succeeds
  const rSub = await compactMessagesIfNeeded(longConv, {
    contextWindow: 8500,
    subSummarize: async () => 'sub model summary',
    mainSummarize: async () => assert.fail('main must not be called when sub succeeds'),
  });
  assert.equal(rSub.compacted, true);
  assert.equal(rSub.modelUsed, 'sub');

  // Sub fails -> Main succeeds
  const rMain = await compactMessagesIfNeeded(longConv, {
    contextWindow: 8500,
    subSummarize: async () => {
      throw new Error('sub 429');
    },
    mainSummarize: async () => 'main model fallback summary',
  });
  assert.equal(rMain.compacted, true);
  assert.equal(rMain.modelUsed, 'main');

  // Both fail -> Deterministic extractor preserves coords, errors, write receipts, ticket_id, ref_id, and scrubs secrets
  const rDet = await compactMessagesIfNeeded(longConv, {
    contextWindow: 8500,
    subSummarize: async () => {
      throw new Error('sub down');
    },
    mainSummarize: async () => {
      throw new Error('main down');
    },
  });
  assert.equal(rDet.compacted, true);
  assert.equal(rDet.modelUsed, 'deterministic');
  assert.match(rDet.summary!, /prod-bj/);
  assert.match(rDet.summary!, /OOMKilled/);
  assert.match(rDet.summary!, /k8s_rollout_restart/);
  assert.match(rDet.summary!, /tkt_sec1/);
  assert.match(rDet.summary!, /art_abc123/);
  assert.equal(rDet.summary!.includes('leaked-tok-999999'), false, 'deterministic summary must scrub Bearer tokens');
});

test('piHarness wires archiveK8sOutput into mcpBridge so >16 KiB mcp__kubernetes__* results get a recallable ref_id and output-compressor honors Go config keys', async () => {
  const { createAssistantMessageEventStream } = await import('@earendil-works/pi-ai');
  const { createPiHarness } = await import('../src/harness/pi/piHarness.ts');
  const { createLocalSessionStore } = await import('../src/harness/pi/sessionStore.ts');
  const { createMcpBridgeManager } = await import('../src/harness/pi/mcpBridge.ts');

  // Verify fold_repeats: false and max_inline_bytes in rtkFold
  const noFold = compressOutputL0('line A\nline A\nline A\nline A\n', { foldRepeats: false, maxBytes: 4096 });
  assert.equal(noFold.repetitions, 0);

  // End-to-end >16 KiB mcp__kubernetes__pods_log archiving -> ref_id -> recall_archived_output in piHarness!
  const root = mkdtempSync(join(tmpdir(), 'kubea-k8s-archive-'));
  const mcpSrv = http.createServer((req, res) => {
    let body = '';
    req.on('data', (c) => (body += c));
    req.on('end', () => {
      const rpc = JSON.parse(body || '{}') as { id?: number | string; method?: string };
      if (rpc.method === 'notifications/initialized') {
        res.writeHead(202);
        res.end();
        return;
      }
      const isK8s = req.url === '/k8s';
      const result =
        rpc.method === 'initialize'
          ? { protocolVersion: '2025-03-26', capabilities: { tools: {} }, serverInfo: { name: isK8s ? 'k8s' : 'kubea', version: '1.0' } }
          : rpc.method === 'tools/list'
            ? { tools: isK8s ? [{ name: 'pods_log', description: 'logs', inputSchema: { type: 'object', properties: {} } }] : [{ name: 'get_events', description: 'ev', inputSchema: { type: 'object', properties: {} } }] }
            : rpc.method === 'tools/call'
              ? { content: [{ type: 'text', text: isK8s ? '2026-12-23T10:00:00Z INFO noisy line 0123456789\n'.repeat(1000) + 'UNIQUE_K8S_NEEDLE_98765\n' : 'ok' }] }
              : {};
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, result }));
    });
  });

  await new Promise<void>((r) => mcpSrv.listen(0, '127.0.0.1', r));
  const port = (mcpSrv.address() as { port: number }).port;
  const bridge = createMcpBridgeManager();
  const { config } = await import('../src/config.ts');
  const origMcpUrl = config.kubeaMcpUrl;
  const origWsBase = config.workspaceBase;
  (config as { kubeaMcpUrl: string }).kubeaMcpUrl = `http://127.0.0.1:${port}/kubea`;
  (config as { workspaceBase: string }).workspaceBase = join(root, 'workspaces');

  try {
    let step = 0;
    let capturedRefId = '';
    let recalledText = '';
    const harness = createPiHarness({
      sessionStore: createLocalSessionStore(join(root, 'sessions')),
      mcpBridge: bridge,
      resolveK8sMcp: async () => ({ type: 'http', url: `http://127.0.0.1:${port}/k8s` }),
      postAudit: () => {},
      streamFnFactory: () => (_model, context) => {
        step++;
        const lastMsg = context.messages.at(-1) as { role?: string; content?: Array<{ text?: string }> } | undefined;
        const lastTxt = Array.isArray(lastMsg?.content) ? lastMsg!.content.map((c) => c.text ?? '').join('') : '';
        if (step === 2) {
          const m = /ref_id=([a-zA-Z0-9_-]+)/.exec(lastTxt);
          capturedRefId = m?.[1] ?? '';
        }
        if (step === 3) {
          recalledText = lastTxt;
        }
        const toolCalls =
          step === 1
            ? [{ id: 'k-log-1', name: 'mcp__kubernetes__pods_log', arguments: {} }]
            : step === 2 && capturedRefId
              ? [{ id: 'rec-1', name: 'recall_archived_output', arguments: { ref_id: capturedRefId, keyword: 'UNIQUE_K8S_NEEDLE_98765' } }]
              : [];
        const msg = {
          role: 'assistant' as const,
          content: toolCalls.length
            ? toolCalls.map((tc) => ({ type: 'toolCall' as const, ...tc }))
            : [{ type: 'text' as const, text: 'recalled ok' }],
          api: 'anthropic-messages' as const,
          provider: 'anthropic' as const,
          model: '__kubea_main__',
          usage: { input: 100, output: 20, cacheRead: 0, cacheWrite: 0, totalTokens: 120, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
          stopReason: toolCalls.length ? ('toolUse' as const) : ('stop' as const),
          timestamp: Date.now(),
        };
        const s = createAssistantMessageEventStream();
        queueMicrotask(() => {
          s.push({ type: 'start', partial: msg });
          s.push({ type: 'done', reason: msg.stopReason, message: msg });
          s.end();
        });
        return s;
      },
    });

    await harness.runTurn(
      {
        session_id: 's-k8s-arch',
        turn_id: 't-k8s-arch',
        user_id: 'alice',
        message: 'check huge k8s logs',
        plugin_snapshot: { 'output-compressor': { enabled: true, config: { max_inline_bytes: 16384, fold_repeats: true } } },
        execution_scope: { user_id: 'alice', is_super_admin: true, allow_platform_shell: true },
        llm_router_url: 'http://mock.invalid',
        llm_router_token: 'tok',
      },
      () => {},
      new AbortController().signal,
    );

    assert.ok(capturedRefId.startsWith('art_'), `oversized mcp__kubernetes__* output must produce a managed ref_id, got "${capturedRefId}"`);
    assert.match(recalledText, /UNIQUE_K8S_NEEDLE_98765/, 'recall_archived_output must retrieve archived mcp__kubernetes__* needle');
  } finally {
    (config as { kubeaMcpUrl: string }).kubeaMcpUrl = origMcpUrl;
    (config as { workspaceBase: string }).workspaceBase = origWsBase;
    await bridge.closePool();
    await new Promise<void>((r) => mcpSrv.close(() => r()));
    rmSync(root, { recursive: true, force: true });
  }
});
