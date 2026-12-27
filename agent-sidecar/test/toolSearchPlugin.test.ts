import assert from 'node:assert/strict';
import test from 'node:test';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import type { AgentMessage, AgentTool } from '@earendil-works/pi-agent-core';
import { createAssistantMessageEventStream, getCurrentTools, type AssistantMessage } from '@earendil-works/pi-ai';
import { unsafe } from '@earendil-works/pi-schema';
import { compactMessagesIfNeeded } from '../src/harness/pi/compaction.ts';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import { UNATTENDED_PHYSICALLY_REMOVED_TOOLS } from '../src/harness/pi/permissionGate.ts';
import { createLocalSessionStore, isSyntheticToolSystemPayload } from '../src/harness/pi/sessionStore.ts';
import { partitionAuthorizedTools } from '../src/plugins/tool-search/index.ts';
import { KUBEA_MCP_READONLY_TOOLS } from '../src/remediationPermissions.ts';
import type { SseEvent } from '../src/harness/types.ts';

function makeMockAssistant(opts: {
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
    model: '__kubea_main__',
    usage: {
      input: 120,
      output: 30,
      cacheRead: 0,
      cacheWrite: 0,
      totalTokens: 150,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    stopReason: opts.toolCalls?.length ? 'toolUse' : 'stop',
    timestamp: Date.now(),
  };
}

function makeFakeStream(msg: AssistantMessage) {
  const s = createAssistantMessageEventStream();
  queueMicrotask(() => {
    s.push({ type: 'start', partial: msg });
    s.push({ type: 'done', reason: msg.stopReason === 'toolUse' ? 'toolUse' : 'stop', message: msg });
    s.end();
  });
  return s;
}

function makeMockMcpTools(names: readonly string[]): AgentTool<any>[] {
  return names.map((name) => ({
    name,
    label: name,
    description: `Mock tool ${name} for cluster diagnostics and operations`,
    parameters: unsafe({
      type: 'object',
      properties: {
        cluster: { type: 'string', description: 'Target cluster name' },
        namespace: { type: 'string', description: 'Kubernetes namespace' },
        pod: { type: 'string', description: 'Pod name' },
      },
    }),
    execute: async (_id, params) => ({
      content: [{ type: 'text', text: JSON.stringify({ tool: name, ok: true, params }) }],
      details: undefined,
    }),
  }));
}

test('ToolSearch splits authorized catalog into Core/Deferred, unlocks full schema on next step, strips synthetic system entries on persist/reload, and blocks revoked tools', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-ts-plugin-'));
  try {
    const store = createLocalSessionStore(root);
    const fullKubeaTools = makeMockMcpTools([...KUBEA_MCP_READONLY_TOOLS]);

    // Verify Core/Deferred split reduces initial declared tools substantially
    const split = partitionAuthorizedTools(fullKubeaTools);
    assert.ok(split.coreNames.length < fullKubeaTools.length);
    assert.ok(split.deferredEntries.some((d) => d.name === 'mcp__kubea__list_oom_dumps'));

    const declaredPerRequest: string[][] = [];
    let callIdx = 0;
    let allowedToolsForTurn = [...fullKubeaTools];

    const harness = createPiHarness({
      sessionStore: store,
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      mcpBridge: {
        prepareTurn: async () => ({
          tools: allowedToolsForTurn,
          kubeaToolCount: allowedToolsForTurn.length,
          k8sToolCount: 0,
          close: async () => {},
        }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
        pooledClientCount: () => 0,
        closePool: async () => {},
      },
      streamFnFactory: () => (_model, context) => {
        declaredPerRequest.push(getCurrentTools(context.messages).map((t) => t.name));
        callIdx++;
        if (callIdx === 1) {
          return makeFakeStream(
            makeMockAssistant({
              toolCalls: [{ id: 'ts-1', name: 'ToolSearch', arguments: { query: 'oom dump' } }],
            }),
          );
        }
        if (callIdx === 2) {
          return makeFakeStream(
            makeMockAssistant({
              toolCalls: [{ id: 'oom-1', name: 'mcp__kubea__list_oom_dumps', arguments: { cluster: 'c1' } }],
            }),
          );
        }
        return makeFakeStream(makeMockAssistant({ text: 'OOM analysis complete' }));
      },
    });

    const sid = 'pi:toolsearch-test';
    const events: SseEvent[] = [];
    await harness.runTurn(
      {
        session_id: 's-ts',
        turn_id: 't-1',
        sdk_session_id: sid,
        user_id: 'alice',
        message: 'Check OOM dumps in c1',
        plugin_snapshot: { 'tool-search': { enabled: true } },
        execution_scope: {
          user_id: 'alice',
          is_super_admin: true,
          allow_platform_shell: false,
          allowed_mcp_tools: [...KUBEA_MCP_READONLY_TOOLS],
        },
        llm_router_url: 'http://mock.invalid',
        llm_router_token: 'tok',
      },
      (e) => events.push(e),
      new AbortController().signal,
    );

    assert.equal(declaredPerRequest.length, 3);
    // Request 1: Core + ToolSearch ONLY (list_oom_dumps NOT yet declared!)
    assert.equal(declaredPerRequest[0].includes('ToolSearch'), true);
    assert.equal(declaredPerRequest[0].includes('mcp__kubea__list_oom_dumps'), false);
    // Request 2: AFTER ToolSearch, prepareNextTurnWithContext -> declareToolChanges declared list_oom_dumps!
    assert.equal(declaredPerRequest[1].includes('mcp__kubea__list_oom_dumps'), true);
    // Verify persisted session entries contain ZERO synthetic system `toolsAdded`/`toolsRemoved` entries!
    const persisted = await store.listEntries(sid, 'alice');
    assert.ok(persisted.length >= 2);
    assert.equal(
      persisted.some((e) => isSyntheticToolSystemPayload(e.payload)),
      false,
      'synthetic role:system toolsAdded/toolsRemoved must NEVER be persisted',
    );

    // Manually inject a legacy synthetic system entry on disk and verify reload strips it too!
    await store.appendEntries(sid, 'alice', [
      {
        session_id: sid,
        user_id: 'alice',
        entry_id: 'syn-1',
        parent_id: persisted.at(-1)!.entry_id,
        seq: persisted.at(-1)!.seq + 1,
        entry_type: 'message',
        payload: { role: 'system', content: '', toolsAdded: [{ name: 'mcp__kubea__list_oom_dumps' }] },
        created_at: new Date().toISOString(),
      },
    ]);
    const reloaded = await store.listEntries(sid, 'alice');
    assert.equal(reloaded.some((e) => e.entry_id === 'syn-1'), false);

    // Turn 2: Revoke list_oom_dumps from allowed tools -> cross-turn resume MUST NOT inherit old tool declaration!
    allowedToolsForTurn = fullKubeaTools.filter((t) => t.name !== 'mcp__kubea__list_oom_dumps');
    const prevReqLen = declaredPerRequest.length;
    await harness.runTurn(
      {
        session_id: 's-ts',
        turn_id: 't-2',
        sdk_session_id: sid,
        user_id: 'alice',
        message: 'follow up',
        plugin_snapshot: { 'tool-search': { enabled: true } },
        execution_scope: {
          user_id: 'alice',
          allow_platform_shell: false,
          allowed_mcp_tools: allowedToolsForTurn.map((t) => t.name),
        },
        llm_router_url: 'http://mock.invalid',
        llm_router_token: 'tok',
      },
      () => {},
      new AbortController().signal,
    );
    assert.equal(declaredPerRequest[prevReqLen].includes('mcp__kubea__list_oom_dumps'), false);

    // Turn 3: Disable ToolSearch -> full authorized set declared immediately, ToolSearch NOT registered!
    const beforeDisableLen = declaredPerRequest.length;
    await harness.runTurn(
      {
        session_id: 's-ts-off',
        turn_id: 't-3',
        user_id: 'alice',
        message: 'with tool search off',
        plugin_snapshot: { 'tool-search': { enabled: false } },
        execution_scope: {
          user_id: 'alice',
          allow_platform_shell: false,
          allowed_mcp_tools: allowedToolsForTurn.map((t) => t.name),
        },
        llm_router_url: 'http://mock.invalid',
        llm_router_token: 'tok',
      },
      () => {},
      new AbortController().signal,
    );
    assert.equal(declaredPerRequest[beforeDisableLen].includes('ToolSearch'), false);
    assert.equal(declaredPerRequest[beforeDisableLen].includes('mcp__kubea__list_crds'), true);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('Unattended investigate/schedule physically removes all 6 denied tools from registration and ToolSearch', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-ts-unattended-'));
  try {
    const seenTools: string[][] = [];
    const harness = createPiHarness({
      sessionStore: createLocalSessionStore(root),
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      mcpBridge: {
        prepareTurn: async () => ({ tools: makeMockMcpTools(['mcp__kubea__get_events', 'mcp__kubea__list_oom_dumps']), kubeaToolCount: 2, k8sToolCount: 0, close: async () => {} }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
        pooledClientCount: () => 0,
        closePool: async () => {},
      },
      streamFnFactory: () => (_model, context) => {
        seenTools.push(getCurrentTools(context.messages).map((t) => t.name));
        return makeFakeStream(makeMockAssistant({ text: 'ok' }));
      },
    });

    for (const kind of ['investigate', 'schedule'] as const) {
      await harness.runTurn(
        {
          session_id: `unattended-${kind}`,
          turn_id: `t-${kind}`,
          message: 'triage',
          plugin_snapshot: { 'tool-search': { enabled: true } },
          execution_scope: {
            system_kind: kind,
            allow_platform_shell: false,
            allowed_mcp_tools: ['mcp__kubea__get_events', 'mcp__kubea__list_oom_dumps'],
          },
          llm_router_url: 'http://mock.invalid',
          llm_router_token: 'tok',
        },
        () => {},
        new AbortController().signal,
      );
      const declared = seenTools.at(-1)!;
      for (const denied of UNATTENDED_PHYSICALLY_REMOVED_TOOLS) {
        assert.equal(declared.includes(denied), false, `${denied} must be physically removed in ${kind}`);
      }
      assert.equal(declared.includes('Bash'), false);
    }
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('In-turn compaction preserves active authorized unlocked tools and drops revoked ones', async () => {
  const [coreTool, unlockedTool, revokedTool] = makeMockMcpTools([
    'mcp__kubea__get_events',
    'mcp__kubea__list_oom_dumps',
    'mcp__kubea__list_crds',
  ]);
  const filler = 'cluster=prod-1 ns=pay pod=order-0 err=OOMKilled '.repeat(260);
  const messages: AgentMessage[] = [
    { role: 'system', content: 'sys prompt', toolsAdded: [{ name: coreTool.name, description: coreTool.description, parameters: {} }], timestamp: 0 } as AgentMessage,
    { role: 'user', content: `step 1 ${filler}`, timestamp: 1 },
    { role: 'assistant', content: [{ type: 'text', text: `found ${filler}` }], timestamp: 2 } as AgentMessage,
    // Mid-transcript synthetic unlock inside summarized prefix
    { role: 'system', content: '', toolsAdded: [{ name: unlockedTool.name, description: unlockedTool.description, parameters: {} }, { name: revokedTool.name, description: revokedTool.description, parameters: {} }], timestamp: 3 } as AgentMessage,
    { role: 'user', content: 'step 2 continue', timestamp: 4 },
    { role: 'assistant', content: [{ type: 'text', text: 'checking oom' }], timestamp: 5 } as AgentMessage,
  ];

  const res = await compactMessagesIfNeeded(messages, {
    contextWindow: 9000,
    reserveTokens: 2048,
    keepRecentTokens: 2048,
    activeTools: [coreTool, unlockedTool],
    authorizedToolNames: new Set([coreTool.name, unlockedTool.name]),
    summarize: async () => 'prod-1 pay order-0 OOMKilled confirmed',
  });

  assert.equal(res.compacted, true);
  const currentNames = getCurrentTools(res.messages as never).map((t) => t.name);
  assert.deepEqual(currentNames, ['mcp__kubea__get_events', 'mcp__kubea__list_oom_dumps']);
  assert.equal(currentNames.includes('mcp__kubea__list_crds'), false, 'revoked tool must not survive compaction');
});

test('ToolSearch honors Go allowlisted config keys (core_tool_limit, max_search_results)', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-ts-gocfg-'));
  try {
    const fullKubeaTools = makeMockMcpTools([...KUBEA_MCP_READONLY_TOOLS]);
    const declaredFirst: string[][] = [];
    const harness = createPiHarness({
      sessionStore: createLocalSessionStore(root),
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      mcpBridge: {
        prepareTurn: async () => ({ tools: fullKubeaTools, kubeaToolCount: fullKubeaTools.length, k8sToolCount: 0, close: async () => {} }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
        pooledClientCount: () => 0,
        closePool: async () => {},
      },
      streamFnFactory: () => (_model, context) => {
        declaredFirst.push(getCurrentTools(context.messages).map((t) => t.name));
        return makeFakeStream(makeMockAssistant({ text: 'ok' }));
      },
    });
    await harness.runTurn(
      {
        session_id: 's-ts-cfg',
        turn_id: 't-ts-cfg',
        message: 'hi',
        plugin_snapshot: { 'tool-search': { enabled: true, config: { core_tool_limit: 5, max_search_results: 2 } } },
        execution_scope: { is_super_admin: true, allow_platform_shell: false, allowed_mcp_tools: [...KUBEA_MCP_READONLY_TOOLS] },
        llm_router_url: 'http://mock.invalid',
        llm_router_token: 'tok',
      },
      () => {},
      new AbortController().signal,
    );
    assert.equal(declaredFirst[0].length, 5, 'core_tool_limit=5 must cap initial Core tools + ToolSearch to 5');
    assert.equal(declaredFirst[0].includes('ToolSearch'), true);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
