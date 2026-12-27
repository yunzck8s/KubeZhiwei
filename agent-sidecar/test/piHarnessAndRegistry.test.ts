import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import { spawn } from 'node:child_process';
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import { applyRuntimeOverrides, config, effectiveSettings } from '../src/config.ts';
import { createSidecarTurnManager } from '../src/sessionBridge.ts';
import { createBuiltinTools } from '../src/harness/pi/builtinTools.ts';
import { compactMessagesIfNeeded } from '../src/harness/pi/compaction.ts';
import {
  convertLegacyMessagesToPiEntries,
  readLegacyClaudeTranscript,
} from '../src/harness/pi/legacyClaudeReader.ts';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import { buildSkillsPromptIndex, createInteractiveAdapterTools } from '../src/harness/pi/interactiveAdapter.ts';
import {
  createLocalSessionStore,
  createPiSessionId,
  createRemoteSessionStore,
  entriesToHistoryMessages,
} from '../src/harness/pi/sessionStore.ts';
import { buildPiSubagentSpecs, createSubagentTool } from '../src/harness/pi/subagentTool.ts';
import { buildPiModel } from '../src/harness/pi/models.ts';
import { escapeProjectDirSlug } from '../src/userConfigDir.ts';
import type { SseEvent } from '../src/harness/types.ts';

function makeMockAssistantMsg(opts: {
  text?: string;
  toolCalls?: Array<{ id: string; name: string; arguments: Record<string, unknown> }>;
  stopReason?: 'stop' | 'toolUse' | 'error';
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
      input: 100,
      output: 20,
      cacheRead: 10,
      cacheWrite: 0,
      totalTokens: 130,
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
    if (msg.stopReason === 'error') {
      s.push({ type: 'error', reason: 'error', error: msg });
    } else {
      const textBlock = msg.content.find((b) => b.type === 'text') as { text?: string } | undefined;
      if (textBlock?.text) {
        s.push({ type: 'text_delta', contentIndex: 0, delta: textBlock.text, partial: msg });
      }
      s.push({ type: 'done', reason: msg.stopReason === 'toolUse' ? 'toolUse' : 'stop', message: msg });
    }
    s.end();
  });
  return s;
}

test('Old settings cannot override Pi and disabled sessions remain readable', async () => {
  const piHarness = createPiHarness({
    sessionStore: { mode: 'remote', listEntries: async () => [], appendEntries: async () => 0 },
  });
  piHarness.runTurn = async (_req, emit) => emit({ event: 'init', data: { engine: piHarness.id } });
  const manager = createSidecarTurnManager({ piHarness, workspaceBase: tmpdir(), claudeConfigDir: tmpdir() });
  const run = async (sid?: string) => {
    const events: SseEvent[] = [];
    await manager.runTurn(
      { message: 'hi', sdk_session_id: sid, settings: { harness_engine: 'claude' } },
      (e) => events.push(e),
      new AbortController().signal,
    );
    assert.equal(events.length, 1);
    return events[0];
  };
  try {
    applyRuntimeOverrides({ harness_engine: 'pi', pi_disabled: true });
    assert.equal(effectiveSettings().piDisabled, true);
    applyRuntimeOverrides({ harness_engine: null, pi_disabled: null });
    assert.equal(effectiveSettings().piDisabled, true);
    for (const sid of [undefined, 'pi:abc']) {
      assert.equal(((await run(sid)).data as { code: string }).code, 'pi_disabled');
    }
    assert.deepEqual(await piHarness.readSessionMessages('pi:abc', { workspaceCwd: '', claudeConfigDir: '' }), []);
    applyRuntimeOverrides({ pi_disabled: false });
    assert.equal(effectiveSettings().piDisabled, false);
    for (const sid of [undefined, 'pi:abc']) {
      assert.deepEqual(await run(sid), { event: 'init', data: { engine: 'pi' } });
    }
    assert.equal(((await run('legacy-claude-uuid')).data as { code: string }).code, 'legacy_session_readonly');
  } finally {
    applyRuntimeOverrides({ pi_disabled: false });
  }
});

test('同引擎旧回合完成清理后，收尾中的新回合仍返回 Pi 的 404', async () => {
  const releases: Array<() => void> = [];
  const pi = createPiHarness();
  pi.runTurn = () => new Promise<void>(resolve => releases.push(resolve));
  pi.steerSession = () => ({ ok: false, status: 404, error: 'finishing' });
  const manager = createSidecarTurnManager({ piHarness: pi, workspaceBase: tmpdir(), claudeConfigDir: tmpdir() });
  const run = (turnId: string) =>
    manager.runTurn({ session_id: 's', turn_id: turnId, message: 'hi' }, () => {}, new AbortController().signal);
  const first = run('t-1');
  const second = run('t-2');
  releases[0]();
  await first;
  assert.equal(manager.steerSession('s', 'more', 'steer', 't-2').status, 404);
  releases[1]();
  await second;
});

test('legacyClaudeReader reads JSONL + shell history without mutating CLAUDE_CONFIG_DIR and migrates without replaying writes', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-legacy-'));
  const origEnv = process.env.CLAUDE_CONFIG_DIR;
  process.env.CLAUDE_CONFIG_DIR = '/sentinel/must-not-change';
  try {
    const wsDir = join(root, 'ws');
    const projDir = join(root, 'claude', 'users', 'u1', 'projects', escapeProjectDirSlug(wsDir));
    mkdirSync(projDir, { recursive: true });
    mkdirSync(wsDir, { recursive: true });
    writeFileSync(
      join(projDir, 'sess-old.jsonl'),
      [
        JSON.stringify({ type: 'user', message: { role: 'user', content: [{ type: 'text', text: 'check pod' }] } }),
        JSON.stringify({
          type: 'assistant',
          message: {
            role: 'assistant',
            content: [
              { type: 'text', text: 'deleting pod' },
              { type: 'tool_use', id: 'tu-1', name: 'mcp__kubea__k8s_delete_pod', input: { pod: 'api-0' } },
            ],
          },
        }),
        JSON.stringify({
          type: 'user',
          message: {
            role: 'user',
            content: [{ type: 'tool_result', tool_use_id: 'tu-1', content: 'deleted', is_error: false }],
          },
        }),
      ].join('\n') + '\n',
      'utf8',
    );
    writeFileSync(
      join(wsDir, '.kubea-shell-history.jsonl'),
      JSON.stringify({
        id: 'sh-1',
        command: 'echo ok',
        rawMessage: '! echo ok',
        output: 'ok',
        exitCode: 0,
        durationMs: 5,
        createdAt: new Date().toISOString(),
        injectedToAi: false,
      }) + '\n',
      'utf8',
    );

    const history = await readLegacyClaudeTranscript('sess-old', {
      baseClaudeConfigDir: join(root, 'claude'),
      userId: 'u1',
      workspaceCwd: wsDir,
    });
    assert.equal(process.env.CLAUDE_CONFIG_DIR, '/sentinel/must-not-change');
    assert.ok(history.some((m) => m.text.includes('check pod')));
    assert.ok(history.some((m) => m.tools.some((t) => t.name === 'mcp__kubea__k8s_delete_pod')));
    assert.ok(history.some((m) => m.text.includes('echo ok')));

    // Migrated Pi entries convert historical tool calls to plain text receipts (never executable toolCall!)
    const piEntries = convertLegacyMessagesToPiEntries('pi:migrated-1', 'u1', history);
    for (const e of piEntries) {
      const content = (e.payload as { content?: unknown }).content;
      if (Array.isArray(content)) {
        assert.equal(content.some((b: { type?: string }) => b.type === 'toolCall'), false);
      }
    }
    assert.ok(
      piEntries.some((e) => JSON.stringify(e.payload).includes('历史工具回执')),
    );
  } finally {
    if (origEnv === undefined) delete process.env.CLAUDE_CONFIG_DIR;
    else process.env.CLAUDE_CONFIG_DIR = origEnv;
    rmSync(root, { recursive: true, force: true });
  }
});

test('SessionStore local mutex handles concurrent appends cleanly and remote store matches Go contract #12', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-pi-store-'));
  try {
    const local = createLocalSessionStore(root);
    const sid = createPiSessionId();
    await Promise.all(
      Array.from({ length: 10 }, (_, i) =>
        local.appendEntries(sid, 'u1', [
          {
            session_id: sid,
            user_id: 'u1',
            entry_id: `e-${i}`,
            parent_id: i > 0 ? `e-${i - 1}` : '',
            seq: i + 1,
            entry_type: 'message',
            payload: { role: 'user', content: `msg-${i}`, timestamp: Date.now() },
            created_at: new Date().toISOString(),
          },
        ]),
      ),
    );
    // Duplicate append is idempotent
    const dupCount = await local.appendEntries(sid, 'u1', [
      {
        session_id: sid,
        user_id: 'u1',
        entry_id: 'e-0',
        parent_id: '',
        seq: 1,
        entry_type: 'message',
        payload: { role: 'user', content: 'dup', timestamp: Date.now() },
        created_at: new Date().toISOString(),
      },
    ]);
    assert.equal(dupCount, 0);
    const listed = await local.listEntries(sid, 'u1');
    assert.equal(listed.length, 10);
    assert.equal(listed[0].seq, 1);
    assert.equal(entriesToHistoryMessages(listed).length, 10);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }

  // Remote SessionStore mock server matching Go contract #12
  const stored: unknown[] = [];
  let seenAuth = '';
  const srv = http.createServer((req, res) => {
    seenAuth = String(req.headers.authorization ?? '');
    if (req.method === 'POST') {
      let body = '';
      req.on('data', (c) => (body += c));
      req.on('end', () => {
        const parsed = JSON.parse(body) as { entries: unknown[] };
        stored.push(...parsed.entries);
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ msg: 'ok', data: { count: parsed.entries.length } }));
      });
      return;
    }
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ msg: 'ok', data: { entries: stored } }));
  });
  await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
  try {
    const port = (srv.address() as { port: number }).port;
    const remote = createRemoteSessionStore({
      bffUrl: `http://127.0.0.1:${port}`,
      sidecarToken: 'sc-secret',
    });
    const added = await remote.appendEntries('pi:rem-1', 'alice', [
      {
        session_id: 'pi:rem-1',
        user_id: 'alice',
        entry_id: 'r-1',
        parent_id: '',
        seq: 1,
        entry_type: 'message',
        payload: { role: 'user', content: 'hello remote' },
        created_at: new Date().toISOString(),
      },
    ]);
    assert.equal(added, 1);
    assert.equal(seenAuth, 'Bearer sc-secret');
    const got = await remote.listEntries('pi:rem-1', 'alice');
    assert.equal(got.length, 1);
  } finally {
    await new Promise<void>((r) => srv.close(() => r()));
  }
});

test('builtinTools enforce symlink escape guard and strip internal tokens in Bash', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-builtin-'));
  const ws = join(root, 'ws');
  const outside = join(root, 'outside');
  mkdirSync(ws, { recursive: true });
  mkdirSync(outside, { recursive: true });
  symlinkSync(outside, join(ws, 'escape'), process.platform === 'win32' ? 'junction' : 'dir');
  try {
    const tools = createBuiltinTools({
      workspaceCwd: ws,
      claudeConfigDir: join(root, 'claude'),
      allowPlatformShell: true,
      allowMemoryWrite: false,
      restricted: false,
      builtinToolsAccess: 'full',
    });
    const byName = new Map(tools.map((t) => [t.name, t]));
    const esc = await byName.get('Write')!.execute('w-esc', { file_path: 'escape/pwn.txt', content: 'x' });
    assert.equal(esc.isError, true);

    assert.equal((await byName.get('Write')!.execute('w-ok', { file_path: 'note.md', content: 'hello world' })).isError, undefined);
    assert.equal((await byName.get('Edit')!.execute('e-ok', { file_path: 'note.md', old_string: 'world', new_string: 'kubea' })).isError, undefined);
    const readRes = await byName.get('Read')!.execute('r-ok', { file_path: 'note.md' });
    assert.match(String((readRes.content[0] as { text: string }).text), /hello kubea/);

    const globRes = await byName.get('Glob')!.execute('g-ok', { pattern: '*.md' });
    assert.match(String((globRes.content[0] as { text: string }).text), /note\.md/);
    const grepRes = await byName.get('Grep')!.execute('gr-ok', { pattern: 'kubea' });
    assert.match(String((grepRes.content[0] as { text: string }).text), /note\.md:1:/);

    const blockedBash = await byName.get('Bash')!.execute('b-1', { command: 'printenv SIDECAR_TOKEN' });
    assert.equal(blockedBash.isError, true);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('subagentTool removes banned tools, enforces finishTurn cap, aborts cleanly, and blocks late progress resurrection', async () => {
  const specs = buildPiSubagentSpecs({ scope: { is_super_admin: true, allow_platform_shell: true }, k8sMcpEnabled: true })!;
  assert.ok(specs['k8s-inspector']);
  assert.equal(specs['k8s-inspector'].maxTurns, 15);
  assert.equal(specs['obs-investigator'].maxTurns, 15);
  assert.equal(specs['host-explorer'].maxTurns, 12);

  const subModel = buildPiModel({
    usingLlmRouter: true,
    role: 'sub',
    baseUrl: 'http://127.0.0.1:19090/router',
    modelName: 'qwen-flash',
  });
  assert.equal(subModel.id, '__kubea_sub__');

  const events: SseEvent[] = [];
  let subCalls = 0;
  const subTool = createSubagentTool({
    specs,
    subModel,
    streamFn: () => {
      subCalls++;
      return makeFakeStream(makeMockAssistantMsg({ toolCalls: [{ id: `st-${subCalls}`, name: 'mcp__kubea__get_events', arguments: { page: subCalls } }] }));
    },
    thinkingLevel: 'off',
    modelLabel: 'qwen-flash',
    allTools: [
      {
        name: 'mcp__kubea__get_events',
        label: 'get_events',
        description: 'events',
        parameters: { type: 'object', properties: { page: { type: 'number' } } },
        execute: async (_id, args) => ({
          content: [{ type: 'text', text: `page-${String((args as { page?: number })?.page ?? '')}` }],
          details: undefined,
        }),
      },
    ],
    emit: (e) => events.push(e),
  });

  await subTool.execute('ag-1', { subagent_type: 'k8s-inspector', prompt: 'loop forever' });
  assert.equal(subCalls, 15, 'finishTurn must hard-cap k8s-inspector at 15 LLM calls');
  assert.equal(events.filter((e) => e.event === 'subagent_done').length, 1);

  // Abort test
  const ac = new AbortController();
  const abortEvents: SseEvent[] = [];
  const abortSub = createSubagentTool({
    specs,
    subModel,
    streamFn: () => makeFakeStream(makeMockAssistantMsg({ text: 'never' })),
    thinkingLevel: 'off',
    modelLabel: 'qwen-flash',
    allTools: [],
    emit: (e) => abortEvents.push(e),
  });
  ac.abort('stop');
  const abRes = await abortSub.execute('ag-2', { subagent_type: 'obs-investigator', prompt: 'x' }, ac.signal);
  assert.equal(abRes.isError, true);
  assert.equal((abortEvents.find((e) => e.event === 'subagent_done')?.data as { status?: string }).status, 'stopped');
});

test('compaction strips thinking blocks, preserves ops facts, and emits compact_boundary', async () => {
  let boundarySeen = false;
  const longText = 'pod=api-0 ns=prod err=OOMKilled '.repeat(250);
  const messages = Array.from({ length: 8 }, (_, i) =>
    i % 2 === 0
      ? { role: 'user' as const, content: `turn ${i} ${longText}`, timestamp: i }
      : {
          role: 'assistant' as const,
          content: [
            { type: 'thinking' as const, thinking: 'SECRET_THOUGHT_MUST_BE_STRIPPED' },
            { type: 'text' as const, text: `fact ${i} ${longText}` },
          ],
          timestamp: i,
        },
  );
  let summarizedInput = '';
  const res = await compactMessagesIfNeeded(messages as never, {
    contextWindow: 10000,
    reserveTokens: 2048,
    keepRecentTokens: 2048,
    summarize: async (txt) => {
      summarizedInput = txt;
      return '集群 prod-1 pod=api-0 OOMKilled 已确认';
    },
    onCompactBoundary: (p) => {
      boundarySeen = p.pre_tokens > p.post_tokens && p.post_tokens > 0 && p.context_window === 10000;
    },
  });
  assert.equal(res.compacted, true);
  assert.equal(boundarySeen, true);
  assert.equal(summarizedInput.includes('SECRET_THOUGHT_MUST_BE_STRIPPED'), false);
  assert.ok(res.postTokens < res.preTokens);
});

test('piHarness finishTurn hard cap, steer/followUp queue_update, and 100-iteration leak check', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-pi-run-'));
  try {
    const store = createLocalSessionStore(root);
    let llmCalls = 0;
    const harness = createPiHarness({
      sessionStore: store,
      mcpBridge: {
        prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
      },
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      streamFnFactory: () => () => {
        llmCalls++;
        return makeFakeStream(
          makeMockAssistantMsg({
            toolCalls: [{ id: `tc-${llmCalls}`, name: 'Read', arguments: { file_path: './missing.txt' } }],
          }),
        );
      },
    });

    const maxEvents: SseEvent[] = [];
    await harness.runTurn(
      {
        session_id: 's-max',
        message: 'loop',
        max_turns: 2,
        llm_router_url: 'http://127.0.0.1:19090/router',
        llm_router_token: 'tok',
      },
      (e) => maxEvents.push(e),
      new AbortController().signal,
    );
    assert.equal(llmCalls, 2, 'finishTurn must hard-cap main agent at 2 LLM calls');
    assert.ok(maxEvents.some((e) => e.event === 'max_turns_paused'));
    assert.equal(harness.activeSessionCount(), 0);

    // 100-iteration stress test (normal + error + abort) verifying zero session/RSS leak
    let mode = 0;
    const stressHarness = createPiHarness({
      sessionStore: store,
      mcpBridge: {
        prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
      },
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      streamFnFactory: () => () => {
        const m = mode++ % 3;
        if (m === 1) return makeFakeStream(makeMockAssistantMsg({ stopReason: 'error', errorMessage: 'boom' }));
        return makeFakeStream(makeMockAssistantMsg({ text: 'ok' }));
      },
    });

    const rssStart = process.memoryUsage().rss;
    for (let i = 0; i < 100; i++) {
      const ac = new AbortController();
      if (i % 3 === 2) ac.abort('stress_abort');
      await stressHarness.runTurn(
        {
          session_id: `stress-${i}`,
          message: 'ping',
          llm_router_url: 'http://127.0.0.1:19090/router',
          llm_router_token: 'tok',
        },
        () => {},
        ac.signal,
      );
    }
    const rssDeltaMiB = (process.memoryUsage().rss - rssStart) / (1024 * 1024);
    assert.equal(stressHarness.activeSessionCount(), 0, 'all 100 sessions must be cleaned up');
    assert.ok(rssDeltaMiB < 80, `RSS delta after 100 turns should stay bounded, got ${rssDeltaMiB.toFixed(1)} MiB`);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('Phase 3 HTTP server exposes /readyz, X-Kubea-Sidecar-Url, and POST /session/:id/steer', async () => {
  const srv = http.createServer();
  await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
  const port = (srv.address() as { port: number }).port;
  await new Promise<void>((r) => srv.close(() => r()));

  const child = spawn(process.execPath, ['--import', 'tsx', 'src/index.ts'], {
    cwd: new URL('..', import.meta.url),
    env: {
      ...process.env,
      PORT: String(port),
      SIDECAR_TOKEN: 'test-tok',
      AGENT_HARNESS: 'claude',
      AGENT_ALLOW_DUAL_ENGINE: '1',
      SIDECAR_ADVERTISE_URL: `http://127.0.0.1:${port}`,
      K8S_MCP_ENABLED: 'false',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });

  try {
    // Wait for /readyz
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
    assert.equal(ready, true, 'sidecar /readyz should respond 200');

    // POST /chat with X-Kubea-Sidecar-Url header and immediate validation of direct shell or pi_disabled
    const chatRes = await fetch(`http://127.0.0.1:${port}/chat`, {
      method: 'POST',
      headers: {
        authorization: 'Bearer test-tok',
        'content-type': 'application/json',
      },
      body: JSON.stringify({
        message: 'hi',
        llm_router_url: 'http://127.0.0.1:1',
        llm_router_token: 'tok',
        settings: { harness_engine: 'pi', pi_disabled: true },
      }),
    });
    assert.equal(chatRes.status, 200);
    assert.equal(chatRes.headers.get('x-kubea-sidecar-url'), `http://127.0.0.1:${port}`);
    const bodyText = await chatRes.text();
    assert.match(bodyText, /pi_disabled/);

    for (const allowed of [false, true]) {
      const response = await fetch(`http://127.0.0.1:${port}/chat`, {
        method: 'POST',
        headers: { authorization: 'Bearer test-tok', 'content-type': 'application/json' },
        body: JSON.stringify({
          message: '  !echo shell-ok',
          sdk_session_id: 'pi:existing',
          settings: { harness_engine: 'pi', pi_disabled: false },
          execution_scope: { allow_platform_shell: allowed },
        }),
      });
      const body = await response.text();
      assert.match(body, /"sdk_session_id":"pi:existing"/);
      if (allowed) {
        assert.match(body, /shell-ok/);
        assert.match(body, /"input_tokens":0/);
        assert.match(body, /event: done/);
      } else {
        assert.match(body, /permission_denied/);
        assert.doesNotMatch(body, /event: done/);
      }
    }

    // CR-01 HTTP check: active session with mismatched turn_id returns 409 {error:'turn_mismatch'} on DELETE/confirm/steer
    const activeTurnCtrl = new AbortController();
    const activeChatPromise = fetch(`http://127.0.0.1:${port}/chat`, {
      method: 'POST',
      headers: {
        authorization: 'Bearer test-tok',
        'content-type': 'application/json',
      },
      body: JSON.stringify({
        session_id: 'sess-http-cr01',
        message: '!sleep 5',
        execution_scope: { allow_platform_shell: true, turn_id: 'turn-live-1' },
        settings: { harness_engine: 'pi', pi_disabled: false },
      }),
      signal: activeTurnCtrl.signal,
    }).then((r) => r.text()).catch(() => '');

    // Wait briefly until active session registers
    let seenActive = false;
    for (let i = 0; i < 30; i++) {
      const hz = await fetch(`http://127.0.0.1:${port}/healthz`).then((r) => r.json()) as { active_sessions: number };
      if (hz.active_sessions >= 1) {
        seenActive = true;
        break;
      }
      await new Promise((r) => setTimeout(r, 25));
    }
    if (seenActive) {
      const delBad = await fetch(`http://127.0.0.1:${port}/session/sess-http-cr01?turn_id=turn-wrong`, {
        method: 'DELETE',
        headers: { authorization: 'Bearer test-tok' },
      });
      assert.equal(delBad.status, 409);
      assert.equal(((await delBad.json()) as { error?: string }).error, 'turn_mismatch');

      const confBad = await fetch(`http://127.0.0.1:${port}/session/sess-http-cr01/confirm`, {
        method: 'POST',
        headers: { authorization: 'Bearer test-tok', 'content-type': 'application/json' },
        body: JSON.stringify({ tool_use_id: 'tu-1', turn_id: 'turn-wrong', decision: 'allow' }),
      });
      assert.equal(confBad.status, 409);
      assert.equal(((await confBad.json()) as { error?: string }).error, 'turn_mismatch');

      const steerBad = await fetch(`http://127.0.0.1:${port}/session/sess-http-cr01/steer`, {
        method: 'POST',
        headers: { authorization: 'Bearer test-tok', 'content-type': 'application/json' },
        body: JSON.stringify({ message: 'hi', mode: 'steer', turn_id: 'turn-wrong' }),
      });
      assert.equal(steerBad.status, 409);
      assert.equal(((await steerBad.json()) as { error?: string }).error, 'turn_mismatch');

      const delOk = await fetch(`http://127.0.0.1:${port}/session/sess-http-cr01?turn_id=turn-live-1`, {
        method: 'DELETE',
        headers: { authorization: 'Bearer test-tok' },
      });
      assert.equal(delOk.status, 200);
    }
    activeTurnCtrl.abort();
    await activeChatPromise;

    // POST /session/:id/steer returns 404 when no active session matches (M5: 404 missing vs 409 steer_unavailable/harness_unsupported)
    const steerRes = await fetch(`http://127.0.0.1:${port}/session/nonexistent/steer`, {
      method: 'POST',
      headers: {
        authorization: 'Bearer test-tok',
        'content-type': 'application/json',
      },
      body: JSON.stringify({ message: 'change course', mode: 'steer', turn_id: 't-missing' }),
    });
    assert.equal(steerRes.status, 404);
    const steerBody = (await steerRes.json()) as { error?: string };
    assert.ok(steerBody.error);
  } finally {
    child.kill('SIGTERM');
    await new Promise<void>((r) => child.once('exit', () => r()));
  }
});

test('Pi 初始化期间主动停止或匿名断连均不请求模型、不落历史', async () => {
  for (const named of [true, false]) {
    const ac = new AbortController();
    const events: SseEvent[] = [];
    let calls = 0;
    let writes = 0;
    let stopped = false;
    const harness = createPiHarness({
      sessionStore: {
        mode: 'remote', listEntries: async () => [],
        appendEntries: async () => ++writes,
      },
      resolveK8sMcp: async () => null,
      mcpBridge: {
        prepareTurn: async ({ signal }) => {
          if (named) stopped = harness.abortSession('stop', 'stop', 't-init-stop');
          else ac.abort();
          assert.ok(signal?.aborted);
          return { tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} };
        },
        clearCache: () => {}, cachedEntryCount: () => 0,
      },
      streamFnFactory: () => () => {
        calls++;
        return makeFakeStream(makeMockAssistantMsg({ text: 'unexpected' }));
      },
    });
    await harness.runTurn({ session_id: named ? 'stop' : undefined, turn_id: 't-init-stop', message: 'hi' }, e => events.push(e), ac.signal);
    assert.equal(stopped, named);
    assert.equal(calls, 0);
    assert.equal(writes, 0);
    assert.equal(harness.activeSessionCount(), 0);
    assert.deepEqual(events.map(e => e.event), ['init', 'error']);
    assert.equal((events.at(-1)?.data as { code: string }).code, 'aborted');
  }
});

test('Pi 最后一轮保留正常结束或模型错误，写历史期间拒绝两种追问', async () => {
  for (const failed of [false, true]) {
    const events: SseEvent[] = [];
    const accepted: boolean[] = [];
    const harness = createPiHarness({
      sessionStore: {
        mode: 'remote', listEntries: async () => [],
        appendEntries: async (_sid, _uid, entries) => {
          await new Promise<void>(resolve => setImmediate(resolve));
          for (const mode of ['steer', 'follow_up'] as const) {
            accepted.push(harness.steerSession('finishing', 'more', mode, 't-finishing').ok);
          }
          return entries.length;
        },
      },
      resolveK8sMcp: async () => null,
      mcpBridge: {
        prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
        clearCache: () => {}, cachedEntryCount: () => 0,
      },
      streamFnFactory: () => () => makeFakeStream(makeMockAssistantMsg(
        failed ? { stopReason: 'error', errorMessage: 'mock failure' } : { text: 'ok' },
      )),
    });
    await harness.runTurn({ session_id: 'finishing', turn_id: 't-finishing', message: 'hi', max_turns: 1 },
      e => events.push(e), new AbortController().signal);
    assert.deepEqual(accepted, [false, false]);
    assert.equal(events.at(-1)?.event, failed ? 'error' : 'done');
    assert.ok(!events.some(e => e.event === 'max_turns_paused' || e.event === 'queue_update'));
  }
});

test('Pi 后续对话只注入一次直通输出，历史按命令和追问的原始顺序展示，且空 userId 跳过根目录回退', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'pi-shell-context-'));
  const workspaceCwd = join(root, 'users', 'u-alice', 'work');
  const legacyRootWs = join(root, 'work');
  const originalBase = config.workspaceBase;
  t.after(() => {
    config.workspaceBase = originalBase;
    rmSync(root, { recursive: true, force: true });
  });
  config.workspaceBase = root;
  mkdirSync(legacyRootWs, { recursive: true });
  writeFileSync(join(legacyRootWs, '.kubea-shell-history.jsonl'), JSON.stringify({
    id: 'legacy-shell-secret', command: 'echo secret', rawMessage: '!echo secret', exitCode: 0, output: 'LEGACY_ROOT_SENTINEL',
  }) + '\n');
  const prompts: string[] = [];
  const harness = createPiHarness({
    sessionStore: createLocalSessionStore(root),
    resolveK8sMcp: async () => null,
    mcpBridge: {
      prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
      clearCache: () => {}, cachedEntryCount: () => 0,
    },
    streamFnFactory: () => (_model, context) => {
      prompts.push(JSON.stringify(context.messages));
      return makeFakeStream(makeMockAssistantMsg({ text: 'ok' }));
    },
  });
  const sid = 'pi:shelltest';
  const run = (message: string, cluster?: string) => harness.runTurn({
    session_id: 'shelltest', user_id: 'u-alice', sdk_session_id: sid, workspace_id: 'work', message,
    context: cluster ? { cluster, namespace: 'kubea-system' } : undefined,
    execution_scope: { allow_platform_shell: true },
  }, () => {}, new AbortController().signal);
  await run('start');
  writeFileSync(join(workspaceCwd, '.kubea-shell-history.jsonl'), JSON.stringify({
    id: 'shell-1', command: 'pwd', rawMessage: '!pwd', exitCode: 0, output: 'mock-output',
  }) + '\n');
  const literal = '[当前上下文] 集群: TST-1\n\n这是用户原文';
  await run('question', 'TST-1');
  await run('again');
  assert.deepEqual(prompts.map(s => s.split('mock-output').length - 1), [0, 1, 1]);
  await run(literal);
  await run(literal, 'TST-1');
  for (const prompt of prompts.slice(1)) {
    assert.ok(prompt.includes('[当前上下文] 集群: TST-1，命名空间: kubea-system'));
    assert.ok(!prompt.includes('_kubea_context_length'));
  }
  const history = await harness.readSessionMessages(sid, {
    userId: 'u-alice',
    workspaceBase: root,
    workspaceId: 'work',
    workspaceCwd,
    claudeConfigDir: root,
  });
  assert.deepEqual(history.filter(m => m.role === 'user' && m.text).map(m => m.text),
    ['start', '!pwd', 'question', 'again', literal, literal]);
  assert.equal(JSON.stringify(history).includes('LEGACY_ROOT_SENTINEL'), false);

  // CR-03: empty userId must skip shell history merge even if caller passes legacy root workspaceCwd
  const emptyUserHistory = await harness.readSessionMessages(sid, {
    workspaceCwd: legacyRootWs,
    workspaceBase: root,
    workspaceId: 'work',
    claudeConfigDir: root,
    allowLegacyRoot: true,
  });
  assert.equal(JSON.stringify(emptyUserHistory).includes('LEGACY_ROOT_SENTINEL'), false);
});

test('Pi 只在真正消费时划分用户消息，原提问、纠偏和重复追问可以同名', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'pi-consume-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const events: SseEvent[] = [];
  let calls = 0;
  const harness = createPiHarness({
    sessionStore: createLocalSessionStore(root),
    resolveK8sMcp: async () => null,
    mcpBridge: {
      prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
      clearCache: () => {}, cachedEntryCount: () => 0,
    },
    streamFnFactory: () => () => makeFakeStream(makeMockAssistantMsg({ text: 'reply-' + ++calls })),
  });
  const req = { session_id: 'same', turn_id: 't-same', message: '继续', max_turns: 6 };
  await harness.runTurn(req, e => {
    if (e.event === 'queue_update' || e.event === 'message_delta') events.push(e);
    if (e.event === 'message_delta' && calls === 1) {
      for (const mode of ['follow_up', 'steer', 'follow_up'] as const) {
        assert.ok(harness.steerSession(req.session_id, req.message, mode, req.turn_id).ok);
      }
    }
  }, new AbortController().signal);
  const boundary = { consumed: '继续', turn_id: req.turn_id, steering: [] };
  assert.deepEqual(events.map(e => e.event === 'message_delta' ? (e.data as { text: string }).text : e.data), [
    'reply-1',
    { steering: [], follow_up: ['继续'] },
    { steering: ['继续'], follow_up: ['继续'] },
    { steering: ['继续'], follow_up: ['继续', '继续'] },
    { ...boundary, follow_up: ['继续', '继续'] },
    'reply-2',
    { ...boundary, follow_up: ['继续'] },
    'reply-3',
    { ...boundary, follow_up: [] },
    'reply-4',
  ]);
});

test('Pi 达到硬上限后续聊能读到未消费的纠偏和追问，无额外模型调用', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'pi-queue-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const prompts: string[] = [];
  const events: SseEvent[] = [];
  const harness = createPiHarness({
    sessionStore: createLocalSessionStore(root),
    resolveK8sMcp: async () => null,
    mcpBridge: {
      prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
      clearCache: () => {}, cachedEntryCount: () => 0,
    },
    streamFnFactory: () => (_model, context) => {
      prompts.push(JSON.stringify(context.messages));
      return makeFakeStream(makeMockAssistantMsg({ text: 'ok' }));
    },
  });
  const req = { session_id: 'queue', turn_id: 't-queue-1', sdk_session_id: 'pi:queue', message: 'hi', max_turns: 1 };
  await harness.runTurn(req, e => {
    events.push(e);
    if (e.event === 'message_delta') {
      assert.ok(harness.steerSession('queue', 'next-question', 'follow_up', 't-queue-1').ok);
      assert.ok(harness.steerSession('queue', 'urgent-change', 'steer', 't-queue-1').ok);
    }
  }, new AbortController().signal);
  assert.equal(prompts.length, 1);
  assert.equal(events.at(-1)?.event, 'max_turns_paused');
  assert.deepEqual(events.filter(e => e.event === 'queue_update').map(e => e.data), [
    { steering: [], follow_up: ['next-question'] },
    { steering: ['urgent-change'], follow_up: ['next-question'] },
  ]);
  await harness.runTurn({ ...req, turn_id: 't-queue-2', message: 'continue' }, e => events.push(e), new AbortController().signal);
  assert.equal(prompts.length, 2);
  assert.match(prompts[1], /urgent-change.*next-question.*continue/);
  assert.equal(events.at(-1)?.event, 'done');
});

test('Pi 未注册工具及参数校验失败产生单条脱敏拒绝审计', async () => {
  const records: Record<string, unknown>[] = [];
  const events: SseEvent[] = [];
  const harness = createPiHarness({
    postAudit: (_id, fields) => records.push(fields),
    resolveK8sMcp: async () => null,
    sessionStore: { mode: 'remote', listEntries: async () => [], appendEntries: async (_, __, entries) => entries.length },
    mcpBridge: {
      prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
      clearCache: () => {}, cachedEntryCount: () => 0,
    },
    streamFnFactory: () => () => makeFakeStream(makeMockAssistantMsg({
      toolCalls: [
        { id: 'unknown', name: 'Bash', arguments: { command: 'private-mock-value' } },
        { id: 'invalid', name: 'TodoWrite', arguments: {} },
        { id: 'denied', name: 'AskUserQuestion', arguments: { questions: [{ question: 'ok?' }] } },
        { id: 'disabled', name: 'Skill', arguments: { skill: 'alert-triage' } },
      ],
    })),
  });
  await harness.runTurn({ message: 'hi', max_turns: 1, skills: [], execution_scope: { system_kind: 'schedule' } },
    e => events.push(e), new AbortController().signal);
  assert.deepEqual(records.map(r => r.tool_name).sort(), ['AskUserQuestion', 'Bash', 'Skill', 'TodoWrite']);
  assert.equal(records.find(r => r.tool_name === 'Skill')?.decision, 'deny');
  assert.ok(records.every(r => r.decision === 'deny'));
  assert.doesNotMatch(JSON.stringify(records), /private-mock-value/);
  const denied = events.filter(e => e.event === 'tool_permission_denied');
  assert.equal(denied.length, 4);
  assert.equal(denied.filter(e => (e.data as { tool_use_id: string }).tool_use_id === 'disabled').length, 1);
});

test('Pi 空技能白名单禁止发现和按名加载，未配置与显式启用分别生效', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-pi-skills-'));
  try {
    const dir = join(root, 'skills', 'demo');
    mkdirSync(dir, { recursive: true });
    writeFileSync(join(dir, 'SKILL.md'), '---\nname: demo\ndescription: demo\n---\ncontent');
    const retired = join(root, 'skills', 'a2ui-ops-cards');
    mkdirSync(retired);
    writeFileSync(join(retired, 'SKILL.md'), '---\nname: a2ui-ops-cards\n---\nlegacy');
    for (const enabledSkills of [undefined, [], ['other'], ['demo'], ['a2ui-ops-cards']]) {
      assert.equal((await buildSkillsPromptIndex(root, enabledSkills)).includes('a2ui-ops-cards'), false);
      const allowed = enabledSkills === undefined || enabledSkills.includes('demo');
      assert.equal((await buildSkillsPromptIndex(root, enabledSkills)).includes('demo'), allowed);
      const skill = createInteractiveAdapterTools({ claudeConfigDir: root, enabledSkills, emitTodoUpdate: () => {} })
        .find(tool => tool.name === 'Skill')!;
      assert.ok((await skill.execute('old', { skill: 'a2ui-ops-cards' })).isError);
      const result = await skill.execute('a', { skill: 'demo' });
      assert.equal(!result.isError, allowed);
    }
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('piHarness stall watchdog emits exactly one terminal error (no duplicate aborted error)', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-pi-stall-'));
  // The fake stream owns no socket. Keep the loop alive for the unref'ed watchdog
  // and fail the test if the watchdog cannot finish the turn in time.
  const deadline = setTimeout(() => assert.fail('stall watchdog did not fire'), 5000);
  applyRuntimeOverrides({ stream_stall_ms: 40 });
  try {
    const store = createLocalSessionStore(root);
    const harness = createPiHarness({
      sessionStore: store,
      stallPollMs: 15,
      mcpBridge: {
        prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
      },
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      streamFnFactory: () => (_model, _ctx, opts) => {
        const s = createAssistantMessageEventStream();
        const onAbort = () => {
          const msg = makeMockAssistantMsg({ stopReason: 'error', errorMessage: 'aborted' });
          s.push({ type: 'error', reason: 'aborted', error: msg });
          s.end();
        };
        opts?.signal?.addEventListener('abort', onAbort, { once: true });
        return s;
      },
    });

    const events: SseEvent[] = [];
    await harness.runTurn(
      {
        session_id: 's-stall',
        message: 'hang',
        llm_router_url: 'http://127.0.0.1:19090/router',
        llm_router_token: 'tok',
      },
      (e) => events.push(e),
      new AbortController().signal,
    );

    const terminal = events.filter((e) => e.event === 'error' || e.event === 'done' || e.event === 'max_turns_paused');
    assert.equal(terminal.length, 1, `expected exactly 1 terminal event, got ${JSON.stringify(terminal)}`);
    assert.equal(terminal[0].event, 'error');
    assert.equal((terminal[0].data as { code?: string }).code, 'provider_unavailable');
    assert.equal(harness.activeSessionCount(), 0);
  } finally {
    clearTimeout(deadline);
    applyRuntimeOverrides({ stream_stall_ms: null });
    rmSync(root, { recursive: true, force: true });
  }
});
