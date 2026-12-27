// Run by TestPiControlExternalGateways against an isolated Go gateway and HTTP/MCP server.
import assert from 'node:assert/strict';
import type { PluginEventEnvelope } from '../../src/extensions/api.ts';
import { TurnBudgetController } from '../../src/extensions/budget.ts';
import { createTurnExtensionRuntime } from '../../src/extensions/lifecycle.ts';
import { PluginRegistry } from '../../src/extensions/registry.ts';
import { createPluginStorage } from '../../src/extensions/storage.ts';
import {
  ExternalMcpApprovalRegistry,
  createExternalMcpPluginFactory,
  createGoExternalMcpTransport,
  qualifyExternalMcpToolName,
} from '../../src/plugins/external-mcp/index.ts';
import { createToolSearchPluginFactory } from '../../src/plugins/tool-search/index.ts';
import { WEB_ACCESS_TOOL_NAME, createWebAccessPluginFactory } from '../../src/plugins/web-access/index.ts';

const [bffUrl, origin, workspaceBase] = process.argv.slice(2);
const sidecarToken = process.env.KUBEA_FIXTURE_TOKEN;
assert.ok(sidecarToken);
assert.equal(new URL(bffUrl).hostname, '127.0.0.1');
assert.equal(new URL(origin).hostname, '127.0.0.1');
const mcpScopeToken = process.env.KUBEA_FIXTURE_ALICE;
assert.ok(mcpScopeToken && process.env.KUBEA_FIXTURE_BOB && process.env.KUBEA_FIXTURE_OTHER);
const catalog = (scope: string, userId: string, cluster: string) =>
  createGoExternalMcpTransport({ bffUrl, sidecarToken, mcpScopeToken: scope }).fetchCatalog({ userId, cluster });
assert.deepEqual(await catalog(process.env.KUBEA_FIXTURE_BOB, 'bob', 'c1'), []);
assert.deepEqual(await catalog(process.env.KUBEA_FIXTURE_OTHER, 'alice', 'other'), []);
assert.equal((await catalog(mcpScopeToken, 'alice', 'c1')).length, 1);
const approvalRegistry = new ExternalMcpApprovalRegistry();
const registry = new PluginRegistry();
registry.register(createExternalMcpPluginFactory({ bffUrl, sidecarToken, mcpScopeToken, cluster: 'c1', approvalRegistry }));
registry.register(createWebAccessPluginFactory({ bffUrl, sidecarToken, mcpScopeToken }));
registry.register(createToolSearchPluginFactory());
const events: PluginEventEnvelope[] = [];
const scope = {
  sessionId: 's', sdkSessionId: 'pi:s', turnId: 't', userId: 'alice', sessionKind: 'chat' as const,
  unattended: false, restricted: false, modelName: 'fixture', apiProtocol: 'anthropic-messages', contextWindow: 128_000,
};
const runtime = createTurnExtensionRuntime({
  registry, scope, baseTools: [],
  storage: createPluginStorage({ mode: 'standalone', workspaceBase, sessionId: 's', userId: 'alice', turnId: 't' }),
  budget: new TurnBudgetController({ maxSteps: 10 }),
  signal: new AbortController().signal,
  emitSse(event) {
    if (event.event === 'plugin_event') events.push(event.data as PluginEventEnvelope);
  },
  pluginSnapshot: { 'external-mcp': { enabled: true }, 'web-access': { enabled: true }, 'tool-search': { enabled: true } },
});
await runtime.setup();
try {
  const find = (name: string) => runtime.tools.getActiveTools().find((tool) => tool.name === name);
  const search = find('ToolSearch');
  assert.ok(search);
  const lookupName = qualifyExternalMcpToolName('fixture', 'lookup');
  assert.ok(events.some((e) => e.kind === 'external_mcp_catalog_loaded' && e.payload.servers === 1));
  assert.equal(find(lookupName), undefined);
  await search.execute('find-lookup', { query: lookupName });
  const lookup = find(lookupName);
  assert.ok(lookup);
  assert.equal((await lookup.execute('unapproved', { key: 'test' })).isError, true);
  approvalRegistry.confirmCall(lookupName, 'approved');
  const result = await lookup.execute('approved', { key: 'ci42' });
  const text = (result.content[0] as { text: string }).text;
  assert.ok(!result.isError, text);
  assert.match(text, /^\[external_mcp_source: server=fixture tool=lookup /);
  assert.match(text, /status-ci42/);
  assert.equal((await lookup.execute('approved', { key: 'duplicate' })).isError, true);
  const approvals = events.filter((e) => e.kind === 'external_mcp_invoked').map((e) => e.payload.ok);
  assert.deepEqual(approvals, [false, true, false]);

  await search.execute('find-web', { query: WEB_ACCESS_TOOL_NAME });
  const web = find(WEB_ACCESS_TOOL_NAME);
  assert.ok(web);
  const page = await web.execute('get', { url: origin + '/docs' });
  const body = (page.content[0] as { text: string }).text;
  assert.ok(!page.isError, body);
  assert.match(body, /status=200\]/);
  assert.match(body, /TESTDOC_42/);
  assert.doesNotMatch(body, /HIDE_ME|<script>/);
  assert.equal((await web.execute('denied', { url: 'https://blocked.invalid/' })).isError, true);
  const webStatuses = events.filter((e) => e.kind === 'web_access_fetched').map((e) => e.payload.status);
  assert.deepEqual(webStatuses, [200, 403]);
} finally {
  await runtime.dispose();
}
