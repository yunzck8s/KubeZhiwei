import assert from 'node:assert/strict';
import test from 'node:test';
import { TurnBudgetController } from '../src/extensions/budget.ts';
import { createTurnExtensionRuntime } from '../src/extensions/lifecycle.ts';
import { PluginRegistry } from '../src/extensions/registry.ts';
import { createPluginStorage } from '../src/extensions/storage.ts';
import { createPermissionGate } from '../src/harness/pi/permissionGate.ts';
import { createDefaultPluginRegistry } from '../src/harness/pi/piRuntimeAdapter.ts';
import type { SseEvent } from '../src/harness/types.ts';
import {
  EXTERNAL_MCP_MANIFEST,
  ExternalMcpApprovalRegistry,
  ExternalMcpClientPool,
  computeCatalogSchemaSha256,
  createExternalMcpPluginFactory,
  createGoExternalMcpTransport,
  evaluateExternalMcpApprovalPolicy,
  qualifyExternalMcpToolName,
  stripKubeaInternalHeaders,
  type ExternalMcpServerCatalogEntry,
} from '../src/plugins/external-mcp/index.ts';
import { createToolSearchPluginFactory } from '../src/plugins/tool-search/index.ts';
import {
  WEB_ACCESS_MANIFEST,
  WEB_ACCESS_TOOL_NAME,
  createWebAccessPluginFactory,
} from '../src/plugins/web-access/index.ts';

const SCOPE_BASE = {
  sessionId: 'sess-ext-1',
  sdkSessionId: 'pi:sess-ext-1',
  turnId: 'turn-ext-1',
  userId: 'alice',
  sessionKind: 'chat' as const,
  unattended: false,
  restricted: false,
  modelName: 'claude-sonnet',
  apiProtocol: 'anthropic-messages',
  contextWindow: 128_000,
};

test('P4-2 External MCP: default disabled, zero KubeZhiwei internal headers forwarded, all 4 direct_tools_mode values, L0 16 KiB + source tagging', async () => {
  assert.equal(EXTERNAL_MCP_MANIFEST.enabledByDefault, false);
  assert.equal(
    createDefaultPluginRegistry().resolveEnabledForTurn('chat').active.some((f) => f.manifest.id === 'external-mcp'),
    false,
  );

  // Header scrubbing guarantees ZERO KubeZhiwei internal headers ever leave to external endpoints
  const scrubbed = stripKubeaInternalHeaders({
    Authorization: 'Bearer kubea-secret-token',
    'X-Kubea-MCP-Scope': 'scope-jwt',
    'X-Kubea-Tool-Use-Id': 'tu-123',
    'X-Kubea-Remediation-Run': 'rem-tok',
    'X-Kubea-Schedule-Notify-Run': 'sched-tok',
    'X-Kubea-Subagent-Task-Id': 'sub-1',
    Cookie: 'sid=abc',
    Accept: 'application/json',
    'Content-Type': 'application/json',
  });
  assert.deepEqual(scrubbed, { Accept: 'application/json', 'Content-Type': 'application/json' });

  const toolsCmdb = [
    { name: 'get_ci', description: 'Lookup CMDB CI', inputSchema: { type: 'object', properties: { id: { type: 'string' } } } },
    { name: 'update_ci', description: 'Mutate CMDB CI', inputSchema: { type: 'object', properties: { id: { type: 'string' } } } },
  ];
  const cmdbSha = computeCatalogSchemaSha256(toolsCmdb);
  const toolsGit = [{ name: 'list_commits', description: 'List git commits' }];
  const toolsDocs = [
    { name: 'search_docs', description: 'Search docs' },
    { name: 'admin_reindex', description: 'Reindex docs' },
  ];
  const toolsHidden = [{ name: 'secret_dump', description: 'Disabled direct tool' }];

  const servers: ExternalMcpServerCatalogEntry[] = [
    {
      id: 'srv-cmdb',
      name: 'cmdb',
      transport: 'streamable_http',
      direct_tools_mode: 'search',
      approved_readonly_tools: ['get_ci'],
      catalog_schema_sha256: cmdbSha,
      idle_timeout_sec: 600,
      enabled: true,
      tools: toolsCmdb,
    },
    {
      id: 'srv-git',
      name: 'git',
      transport: 'sse',
      direct_tools_mode: 'true',
      approved_readonly_tools: ['list_commits'],
      catalog_schema_sha256: computeCatalogSchemaSha256(toolsGit),
      enabled: true,
      tools: toolsGit,
    },
    {
      id: 'srv-docs',
      name: 'docs',
      transport: 'streamable_http',
      direct_tools_mode: 'allowlist',
      direct_tools: ['search_docs'],
      approved_readonly_tools: ['search_docs'],
      catalog_schema_sha256: computeCatalogSchemaSha256(toolsDocs),
      enabled: true,
      tools: toolsDocs,
    },
    {
      id: 'srv-hidden',
      name: 'hidden',
      transport: 'stdio',
      direct_tools_mode: 'false',
      approved_readonly_tools: [],
      catalog_schema_sha256: computeCatalogSchemaSha256(toolsHidden),
      enabled: true,
      tools: toolsHidden,
    },
  ];

  const seenRequests: Array<{ url: string; method: string; headers: Record<string, string>; body?: string }> = [];
  const mockFetch: typeof fetch = async (input, init) => {
    const url = String(input);
    const hdrs: Record<string, string> = {};
    new Headers(init?.headers).forEach((v, k) => {
      hdrs[k.toLowerCase()] = v;
    });
    seenRequests.push({ url, method: init?.method ?? 'GET', headers: hdrs, body: init?.body ? String(init.body) : undefined });

    if (url.includes('/api/agent/internal/external-mcp/catalog')) {
      return new Response(JSON.stringify({ msg: 'ok', data: { plugin_enabled: true, servers } }), { status: 200 });
    }
    if (url.includes('/api/agent/internal/external-mcp/invoke')) {
      const longPayload = 'INFO external line\n'.repeat(1200) + 'ERROR critical_ci=ci-42 status=degraded\n';
      return new Response(
        JSON.stringify({
          msg: 'ok',
          data: { server_id: 'srv-git', tool_name: 'list_commits', status_code: 200, content_type: 'text/plain', truncated: false, raw_text: longPayload },
        }),
        { status: 200 },
      );
    }
    return new Response('unexpected', { status: 404 });
  };

  const approvalRegistry = new ExternalMcpApprovalRegistry();
  let directResolved: readonly string[] = [];
  const reg = new PluginRegistry();
  reg.register(
    createExternalMcpPluginFactory({
      bffUrl: 'http://kubea-bff.internal:19090',
      sidecarToken: 'sc-tok-1',
      cluster: 'prod-bj',
      fetchFn: mockFetch,
      approvalRegistry,
      onDirectActiveToolsResolved: (names) => {
        directResolved = names;
      },
    }),
  );
  reg.register(createToolSearchPluginFactory());

  const ac = new AbortController();
  const rt = createTurnExtensionRuntime({
    registry: reg,
    scope: SCOPE_BASE,
    baseTools: [],
    storage: createPluginStorage({ mode: 'standalone', workspaceBase: '/tmp/kubea-ext-ws', sessionId: 's1', userId: 'alice', turnId: 't1' }),
    budget: new TurnBudgetController({ maxSteps: 10 }),
    signal: ac.signal,
    pluginSnapshot: { 'external-mcp': { enabled: true }, 'tool-search': { enabled: true } },
  });
  await rt.setup();
  if (directResolved.length > 0) rt.tools.unlockTools(directResolved);

  // Verify Go catalog request URL & SIDECAR_TOKEN auth (zero KubeZhiwei scope/remediation headers)
  assert.equal(seenRequests.length, 1);
  assert.match(seenRequests[0].url, /\/api\/agent\/internal\/external-mcp\/catalog\?user_id=alice&cluster=prod-bj/);
  assert.equal(seenRequests[0].headers.authorization, 'Bearer sc-tok-1');
  assert.equal(seenRequests[0].headers['x-kubea-mcp-scope'], undefined);

  const activeNames = rt.tools.getActiveTools().map((t) => t.name);
  const authorizedNames = rt.tools.getAuthorizedTools().map((t) => t.name);
  const deferredNames = rt.tools.getDeferredTools().map((t) => t.name);

  // mode="true" -> active; mode="allowlist" -> only search_docs active, admin_reindex deferred; mode="search" -> deferred; mode="false" -> hidden (not registered)
  assert.ok(activeNames.includes(qualifyExternalMcpToolName('git', 'list_commits')));
  assert.ok(activeNames.includes(qualifyExternalMcpToolName('docs', 'search_docs')));
  assert.ok(deferredNames.includes(qualifyExternalMcpToolName('docs', 'admin_reindex')));
  assert.ok(deferredNames.includes(qualifyExternalMcpToolName('cmdb', 'get_ci')));
  assert.equal(authorizedNames.includes(qualifyExternalMcpToolName('hidden', 'secret_dump')), false);

  // Execute external MCP tool -> invokes Go gateway + applies L0 16 KiB truncation + source tag
  const gitTool = rt.tools.getActiveTools().find((t) => t.name === qualifyExternalMcpToolName('git', 'list_commits'))!;
  const execRes = await gitTool.execute('call-ext-1', { repo: 'kubea' });
  assert.equal(execRes.isError, undefined);
  const outText = String((execRes.content[0] as { text: string }).text);
  assert.ok(outText.startsWith('[external_mcp_source: server=git tool=list_commits transport=sse]'));
  assert.ok(outText.includes('critical_ci=ci-42'));
  assert.ok(Buffer.byteLength(outText, 'utf8') <= 16_384);
  assert.equal(seenRequests[1].url, 'http://kubea-bff.internal:19090/api/agent/internal/external-mcp/invoke');
  assert.equal(seenRequests[1].headers['x-kubea-mcp-scope'], undefined);

  await rt.dispose();
});

test('P4-2 External MCP idle reaping evicts handles after short TTL and invokes transport closeServer', async () => {
  let fakeNow = 10_000;
  const closed: string[] = [];
  const reapedEvents: string[] = [];
  const pool = new ExternalMcpClientPool({
    transport: {
      fetchCatalog: async () => [],
      invokeTool: async () => ({ ok: true, text: 'ok' }),
      closeServer: (id) => {
        closed.push(id);
      },
    },
    defaultIdleTimeoutMs: 50,
    now: () => fakeNow,
    onServerReaped: (id) => reapedEvents.push(id),
  });

  const srv = { id: 'srv-short', name: 'short-ttl', idle_timeout_ms: 40 };
  await pool.invoke(srv, { server_id: 'srv-short', tool_name: 'ping', arguments: {} });
  assert.deepEqual(pool.activeServerIds(), ['srv-short']);

  // Before TTL -> not reaped
  fakeNow += 25;
  assert.deepEqual(await pool.reapIdle(), []);
  assert.deepEqual(pool.activeServerIds(), ['srv-short']);

  // After TTL -> reaped cleanly
  fakeNow += 20;
  assert.deepEqual(await pool.reapIdle(), ['srv-short']);
  assert.deepEqual(pool.activeServerIds(), []);
  assert.deepEqual(closed, ['srv-short']);
  assert.deepEqual(reapedEvents, ['srv-short']);

  await pool.dispose();
});

test('P4-2 permissionGate enforces fail-closed single-approval on external MCP unless approved_readonly_tools AND matching catalog_schema_sha256', async () => {
  const validSha = 'a'.repeat(64);
  const driftedSha = 'b'.repeat(64);
  const registry = new ExternalMcpApprovalRegistry();
  const readonlyName = qualifyExternalMcpToolName('cmdb', 'get_ci');
  const writeName = qualifyExternalMcpToolName('cmdb', 'update_ci');

  registry.register({
    qualifiedName: readonlyName,
    serverId: 'srv-1',
    serverName: 'cmdb',
    rawToolName: 'get_ci',
    transport: 'streamable_http',
    serverEnabled: true,
    approvedReadonlyTools: new Set(['get_ci']),
    catalogSchemaSha256: validSha,
    observedCatalogSchemaSha256: validSha,
  });
  registry.register({
    qualifiedName: writeName,
    serverId: 'srv-1',
    serverName: 'cmdb',
    rawToolName: 'update_ci',
    transport: 'streamable_http',
    serverEnabled: true,
    approvedReadonlyTools: new Set(['get_ci']),
    catalogSchemaSha256: validSha,
    observedCatalogSchemaSha256: validSha,
  });

  assert.equal(registry.isApprovedReadonly(readonlyName), true);
  assert.equal(registry.isApprovedReadonly(writeName), false);
  assert.equal(evaluateExternalMcpApprovalPolicy(undefined).requireSingleApproval, true);

  const events: SseEvent[] = [];
  const pendingConfirms = new Map();
  const alwaysAllow = new Set<string>([writeName]); // Even if pre-seeded, unapproved external MCP cannot auto-allow!
  const gate = createPermissionGate({
    sessionId: 's-ext',
    turnId: 't-ext',
    sdkSessionId: 'pi:s-ext',
    requestedPermissionMode: 'auto',
    workspaceCwd: '/tmp',
    claudeConfigDir: '/tmp',
    confirmTimeoutMs: 5_000,
    alwaysAllowTools: alwaysAllow,
    pendingConfirms,
    confirmedInputs: new Map(),
    auditedToolCallIds: new Set(),
    emit: (e) => events.push(e),
    postAudit: () => {},
    isApprovedReadonlyExternalTool: (name) => registry.isApprovedReadonly(name),
  });

  // 1. Approved readonly with matching SHA -> allowed directly without parking
  const okRes = await gate.beforeToolCall({
    toolCall: { type: 'toolCall', id: 'tc-ro', name: readonlyName, arguments: {} },
    args: {},
    context: {} as any,
  });
  assert.equal(okRes, undefined);

  // 2. Unapproved external tool -> parks with single_approval_only=true; allow_always MUST NOT persist
  const pendingPromise = gate.beforeToolCall({
    toolCall: { type: 'toolCall', id: 'tc-wr', name: writeName, arguments: {} },
    args: {},
    context: {} as any,
  });
  const reqEv = events.find((e) => e.event === 'tool_confirm_request');
  assert.ok(reqEv);
  assert.equal((reqEv.data as { single_approval_only?: boolean }).single_approval_only, true);
  alwaysAllow.clear();
  const pendingEntry = [...pendingConfirms.values()][0];
  pendingEntry.settle('allow_always');
  assert.equal(await pendingPromise, undefined);
  assert.equal(alwaysAllow.has(writeName), false, 'unapproved external MCP tool must NEVER enter alwaysAllowTools');

  // 3. Schema drift on previously approved readonly tool -> immediately fails closed back to single approval!
  registry.updateObservedSchemaSha256('srv-1', driftedSha);
  assert.equal(registry.isApprovedReadonly(readonlyName), false);
  const driftPromise = gate.beforeToolCall({
    toolCall: { type: 'toolCall', id: 'tc-drift', name: readonlyName, arguments: {} },
    args: {},
    context: {} as any,
  });
  const driftPending = [...pendingConfirms.values()][0];
  assert.ok(driftPending, 'drifted schema must park for single approval');
  driftPending.settle('deny', { reason: 'schema changed' });
  const driftRes = await driftPromise;
  assert.equal(driftRes?.block, true);

  // 4. Unattended mode denies unapproved/drifted external MCP tools without parking
  const unattendedGate = createPermissionGate({
    sessionId: 's-unatt',
    turnId: 't-unatt',
    sdkSessionId: 'pi:s-unatt',
    requestedPermissionMode: 'dontAsk',
    scope: { system_kind: 'investigate', is_super_admin: false },
    workspaceCwd: '/tmp',
    claudeConfigDir: '/tmp',
    confirmTimeoutMs: 5_000,
    alwaysAllowTools: new Set(),
    pendingConfirms: new Map(),
    confirmedInputs: new Map(),
    auditedToolCallIds: new Set(),
    emit: () => {},
    postAudit: () => {},
    isApprovedReadonlyExternalTool: (name) => registry.isApprovedReadonly(name),
  });
  const unattDeny = await unattendedGate.beforeToolCall({
    toolCall: { type: 'toolCall', id: 'tc-u1', name: readonlyName, arguments: {} },
    args: {},
    context: {} as any,
  });
  assert.equal(unattDeny?.block, true);
});

test('P4-4 Web Access: disabled by default offline, routes ONLY via Go internal gateway with SIDECAR_TOKEN, fails closed on 403/offline', async () => {
  assert.equal(WEB_ACCESS_MANIFEST.enabledByDefault, false);
  assert.equal(
    createDefaultPluginRegistry().resolveEnabledForTurn('chat').active.some((f) => f.manifest.id === 'web-access'),
    false,
  );

  // Offline / empty BFF fails closed cleanly
  const regOff = new PluginRegistry();
  regOff.register(createWebAccessPluginFactory({ bffUrl: '', sidecarToken: '' }));
  const rtOff = createTurnExtensionRuntime({
    registry: regOff,
    scope: SCOPE_BASE,
    baseTools: [],
    storage: createPluginStorage({ mode: 'standalone', workspaceBase: '/tmp/ws', sessionId: 's', userId: 'alice', turnId: 't' }),
    budget: new TurnBudgetController({ maxSteps: 5 }),
    signal: new AbortController().signal,
    pluginSnapshot: { 'web-access': { enabled: true } },
  });
  await rtOff.setup();
  const offlineTool = rtOff.tools.getActiveTools().find((t) => t.name === WEB_ACCESS_TOOL_NAME)!;
  const offlineRes = await offlineTool.execute('w-off', { url: 'https://kubernetes.io/docs/' });
  assert.equal(offlineRes.isError, true);
  assert.match(String((offlineRes.content[0] as { text: string }).text), /offline|unavailable/i);
  await rtOff.dispose();

  // Enabled with Go gateway: ONLY posts to /api/agent/internal/web-access/fetch, never calls target URL directly!
  const calls: Array<{ url: string; auth: string | null; body: any }> = [];
  const mockFetch: typeof fetch = async (input, init) => {
    const url = String(input);
    const hdrs = new Headers(init?.headers);
    const body = JSON.parse(String(init?.body ?? '{}'));
    calls.push({ url, auth: hdrs.get('authorization'), body });
    if (body.url.includes('evil.invalid')) {
      return new Response(JSON.stringify({ msg: 'domain not in allowed_domains' }), { status: 403 });
    }
    return new Response(
      JSON.stringify({
        msg: 'ok',
        data: {
          url: body.url,
          final_url: 'https://kubernetes.io/docs/concepts/workloads/pods/resolved',
          status_code: 200,
          content_type: 'text/plain',
          content: 'Kubernetes Pod Lifecycle docs ' + 'x'.repeat(70_000),
          bytes: 70_030,
          truncated: false,
        },
      }),
      { status: 200 },
    );
  };

  const regOn = new PluginRegistry();
  regOn.register(
    createWebAccessPluginFactory({
      bffUrl: 'http://kubea-bff.internal:19090',
      sidecarToken: 'sc-web-tok',
      fetchFn: mockFetch,
    }),
  );
  const rtOn = createTurnExtensionRuntime({
    registry: regOn,
    scope: SCOPE_BASE,
    baseTools: [],
    storage: createPluginStorage({ mode: 'standalone', workspaceBase: '/tmp/ws', sessionId: 's', userId: 'alice', turnId: 't' }),
    budget: new TurnBudgetController({ maxSteps: 5 }),
    signal: new AbortController().signal,
    pluginSnapshot: { 'web-access': { enabled: true, config: { allowed_domains: ['kubernetes.io'], max_bytes: 65536 } } },
  });
  await rtOn.setup();
  const webTool = rtOn.tools.getActiveTools().find((t) => t.name === WEB_ACCESS_TOOL_NAME)!;

  // Rejects non-http scheme locally without hitting network
  const badScheme = await webTool.execute('w-bad', { url: 'file:///etc/passwd' });
  assert.equal(badScheme.isError, true);
  assert.equal(calls.length, 0);

  // Disallowed domain fails closed on Go 403
  const forbiddenRes = await webTool.execute('w-403', { url: 'https://evil.invalid/secret' });
  assert.equal(forbiddenRes.isError, true);
  assert.match(String((forbiddenRes.content[0] as { text: string }).text), /403/);
  assert.equal(calls[0].url, 'http://kubea-bff.internal:19090/api/agent/internal/web-access/fetch');
  assert.equal(calls[0].auth, 'Bearer sc-web-tok');

  // Allowed domain succeeds & caps body <= 64 KiB (+ header)
  const okRes = await webTool.execute('w-ok', { url: 'https://kubernetes.io/docs/concepts/workloads/pods/', query: 'OOMKilled' });
  assert.equal(okRes.isError, undefined);
  const text = String((okRes.content[0] as { text: string }).text);
  assert.match(text, /\[web_access_readonly: url=https:\/\/kubernetes\.io\/docs\/concepts\/workloads\/pods\/resolved status=200/);
  assert.match(text, /truncated=true/);
  assert.ok(Buffer.byteLength(text, 'utf8') <= 66_000);
  assert.equal(calls.length, 2);

  await rtOn.dispose();
  // Verify Go `plugin_enabled: false` fails closed to empty catalog
  const disabledTransport = createGoExternalMcpTransport({
    bffUrl: 'http://kubea-bff.internal:19090',
    sidecarToken: 'tok',
    fetchFn: async () => new Response(JSON.stringify({ msg: 'ok', data: { plugin_enabled: false, servers: [{ id: 's1', name: 'x', transport: 'sse', direct_tools_mode: 'true', catalog_schema_sha256: '', enabled: true }] } }), { status: 200 }),
  });
  assert.deepEqual(await disabledTransport.fetchCatalog({}), []);
  // Quick sanity check that Go transport helper works cleanly with empty URL
  const emptyTransport = createGoExternalMcpTransport({ bffUrl: '', sidecarToken: '' });
  assert.deepEqual(await emptyTransport.fetchCatalog({}), []);
});

test('P4-2 Go exact ExternalMCPCatalogEntry shape (omits enabled/tools) + Go AllowedConfigKeys (max_servers, max_invoke_timeout_ms, default_direct_tools_mode) + invoke timeout_ms', async () => {
  const validSha = 'c'.repeat(64);
  const goCatalogServers = [
    {
      id: 'go-srv-1',
      name: 'gocmdb',
      transport: 'streamable_http' as const,
      // No `enabled` field, no `tools` field, no `direct_tools_mode` -> uses Go default_direct_tools_mode!
      direct_tools: ['query_asset', 'mutate_asset'],
      approved_readonly_tools: ['query_asset'],
      catalog_schema_sha256: validSha,
      observed_catalog_schema_sha256: validSha,
      idle_timeout_sec: 600,
    },
    {
      id: 'go-srv-2',
      name: 'should_be_capped',
      transport: 'sse' as const,
      direct_tools: ['ignored_tool'],
      approved_readonly_tools: ['ignored_tool'],
      catalog_schema_sha256: validSha,
    },
  ];

  const invokeBodies: Array<Record<string, unknown>> = [];
  const mockFetch: typeof fetch = async (input, init) => {
    const url = String(input);
    if (url.includes('/api/agent/internal/external-mcp/catalog')) {
      return new Response(JSON.stringify({ msg: 'ok', data: { plugin_enabled: true, servers: goCatalogServers } }), { status: 200 });
    }
    invokeBodies.push(JSON.parse(String(init?.body ?? '{}')));
    return new Response(
      JSON.stringify({ msg: 'ok', data: { server_id: 'go-srv-1', tool_name: 'query_asset', status_code: 200, raw_text: 'ci-ok' } }),
      { status: 200 },
    );
  };

  const approvalRegistry = new ExternalMcpApprovalRegistry();
  const reg = new PluginRegistry();
  reg.register(
    createExternalMcpPluginFactory({
      bffUrl: 'http://kubea-bff.internal:19090',
      sidecarToken: 'sc-go-tok',
      cluster: 'prod-bj',
      fetchFn: mockFetch,
      approvalRegistry,
    }),
  );

  const rt = createTurnExtensionRuntime({
    registry: reg,
    scope: SCOPE_BASE,
    baseTools: [],
    storage: createPluginStorage({ mode: 'standalone', workspaceBase: '/tmp/ws', sessionId: 's', userId: 'alice', turnId: 't' }),
    budget: new TurnBudgetController({ maxSteps: 5 }),
    signal: new AbortController().signal,
    pluginSnapshot: {
      'external-mcp': {
        enabled: true,
        config: {
          max_servers: 1,
          max_invoke_timeout_ms: 12_345,
          default_direct_tools_mode: 'allowlist',
        },
      },
    },
  });
  await rt.setup();

  const activeNames = rt.tools.getActiveTools().map((t) => t.name);
  const qQuery = qualifyExternalMcpToolName('gocmdb', 'query_asset');
  const qMutate = qualifyExternalMcpToolName('gocmdb', 'mutate_asset');
  const qCapped = qualifyExternalMcpToolName('should_be_capped', 'ignored_tool');

  assert.ok(activeNames.includes(qQuery), 'Go compact catalog server without enabled/tools must load');
  assert.ok(activeNames.includes(qMutate));
  assert.equal(rt.tools.getAuthorizedTools().some((t) => t.name === qCapped), false, 'max_servers=1 must cap loaded servers');

  // Approval semantics preserved: query_asset approved+valid SHA -> true; mutate_asset unapproved -> false
  assert.equal(approvalRegistry.isApprovedReadonly(qQuery), true);
  assert.equal(approvalRegistry.isApprovedReadonly(qMutate), false);

  // Invoke sends max_invoke_timeout_ms as timeout_ms in Go POST body
  const tool = rt.tools.getActiveTools().find((t) => t.name === qQuery)!;
  const res = await tool.execute('call-go-1', { id: 'ci-1' });
  assert.equal(res.isError, undefined);
  assert.equal(invokeBodies.length, 1);
  assert.equal(invokeBodies[0].timeout_ms, 12_345);
  await rt.dispose();
});
