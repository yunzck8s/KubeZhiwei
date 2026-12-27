import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import type { AgentTool } from '@earendil-works/pi-agent-core';
import { TurnBudgetController } from '../src/extensions/budget.ts';
import { createTurnExtensionRuntime } from '../src/extensions/lifecycle.ts';
import { PluginRegistry } from '../src/extensions/registry.ts';
import { createPluginStorage } from '../src/extensions/storage.ts';
import { createPiRuntimeAdapter, createDefaultPluginRegistry } from '../src/harness/pi/piRuntimeAdapter.ts';
import { buildExpertSpecs } from '../src/plugins/expert-registry/loader.ts';
import { createPermissionGate } from '../src/harness/pi/permissionGate.ts';
import { buildPiModel } from '../src/harness/pi/models.ts';
import { computeCatalogSchemaSha256, qualifyExternalMcpToolName } from '../src/plugins/external-mcp/index.ts';
import {
  CODEMODE_MANIFEST,
  CODEMODE_TOOL_NAME,
  CodemodeConcurrencyLimiter,
  createCodemodePluginFactory,
  executeCodemodeScript,
  filterCodemodeAllowedTools,
  isCodemodeAllowedReadonlyTool,
  type CodemodeHostCallAudit,
} from '../src/plugins/codemode/index.ts';

function makeTool(name: string, fn: (args: any, signal?: AbortSignal) => Promise<string> | string): AgentTool<any> {
  return {
    name,
    label: name,
    description: `Tool ${name}`,
    parameters: { type: 'object', properties: {} },
    execute: async (_id, args, signal) => ({
      content: [{ type: 'text', text: await fn(args, signal) }],
      details: undefined,
    }),
  };
}

test('P4-1 dependency verification: @earendil-works/pi-codemode@1.10.0 and quickjs-wasi@3.6.2 are MIT with zero duplicate versions', () => {
  const pkg = JSON.parse(readFileSync(new URL('../package.json', import.meta.url), 'utf8'));
  const lock = JSON.parse(readFileSync(new URL('../package-lock.json', import.meta.url), 'utf8'));
  assert.equal(pkg.dependencies['@earendil-works/pi-codemode'], '1.10.0');

  const cmLock = lock.packages['node_modules/@earendil-works/pi-codemode'];
  const qjLock = lock.packages['node_modules/quickjs-wasi'];
  assert.equal(cmLock?.version, '1.10.0');
  assert.equal(cmLock?.license, 'MIT');
  assert.equal(qjLock?.version, '3.6.2');
  assert.equal(qjLock?.license, 'MIT');

  // Verify zero duplicate versions for @earendil-works/pi-codemode or quickjs-wasi anywhere in lockfile
  const cmPaths = Object.keys(lock.packages).filter((p) => p.endsWith('node_modules/@earendil-works/pi-codemode'));
  const qjPaths = Object.keys(lock.packages).filter((p) => p.endsWith('node_modules/quickjs-wasi'));
  assert.deepEqual(cmPaths, ['node_modules/@earendil-works/pi-codemode']);
  assert.deepEqual(qjPaths, ['node_modules/quickjs-wasi']);
});

test('P4-1 Code Mode is disabled by default and physically filters out all non-readonly / secret / write / shell / Agent tools', () => {
  assert.equal(CODEMODE_MANIFEST.enabledByDefault, false);
  const reg = createDefaultPluginRegistry();
  assert.equal(reg.resolveEnabledForTurn('chat').active.some((f) => f.manifest.id === 'codemode'), false);
  assert.equal(
    reg.resolveEnabledForTurn('chat', { codemode: { enabled: true } }).active.some((f) => f.manifest.id === 'codemode'),
    true,
  );

  const mixed = [
    makeTool('mcp__kubea__get_events', () => '[]'),
    makeTool('mcp__kubea__query_logs', () => 'ok'),
    makeTool('mcp__kubernetes__pods_list', () => '[]'),
    makeTool('recall_archived_output', () => 'slice'),
    // All below MUST be physically excluded
    makeTool('Bash', () => 'pwn'),
    makeTool('Write', () => 'pwn'),
    makeTool('Agent', () => 'pwn'),
    makeTool('Task', () => 'pwn'),
    makeTool('run_analysis_script', () => 'pwn'),
    makeTool('mcp__kubea__host_exec', () => 'pwn'),
    makeTool('mcp__kubea__send_wecom_notification', () => 'pwn'),
    makeTool('mcp__kubea__personal_memory_write', () => 'pwn'),
    makeTool('mcp__kubea__k8s_delete_pod', () => 'pwn'),
    makeTool('mcp__kubea__k8s_prepare_secret_update', () => 'pwn'),
    makeTool('mcp__kubea__get_secret_metadata', () => 'pwn'),
    makeTool('mcp__kubea__remediate_delete_pod', () => 'pwn'),
    makeTool('mcp__kubernetes__pods_delete', () => 'pwn'),
  ];
  const allowed = filterCodemodeAllowedTools(mixed).map((t) => t.name).sort();
  assert.deepEqual(allowed, [
    'mcp__kubea__get_events',
    'mcp__kubea__query_logs',
    'mcp__kubernetes__pods_list',
    'recall_archived_output',
  ]);
  assert.equal(isCodemodeAllowedReadonlyTool('mcp__kubea__get_secret_metadata'), false);
  assert.equal(isCodemodeAllowedReadonlyTool('mcp__kubea__host_exec'), false);
  assert.equal(isCodemodeAllowedReadonlyTool('run_analysis_script'), false);
});

test('P4-1 QuickJS/WASI sandbox correlates read-only tools, has zero FS/network/env/process access, enforces live revocation + parent audit', async () => {
  const audits: CodemodeHostCallAudit[] = [];
  const authorizedNames = new Set(['mcp__kubea__get_events', 'mcp__kubea__get_pod_metrics']);
  let eventCalls = 0;

  const tools = [
    makeTool('mcp__kubea__get_events', (args) => {
      eventCalls += 1;
      if (eventCalls === 2) {
        // Revoke metrics right before the script tries it
        authorizedNames.delete('mcp__kubea__get_pod_metrics');
      }
      return JSON.stringify({ pod: args.pod, reason: 'OOMKilled', count: eventCalls });
    }),
    makeTool('mcp__kubea__get_pod_metrics', () => JSON.stringify({ rss_mb: 4096 })),
    makeTool('Bash', () => 'SHOULD_NEVER_EXIST'),
  ];

  const res = await executeCodemodeScript({
    code: `
      let bashDenied = false;
      try {
        void tools.Bash;
      } catch (e) {
        bashDenied = /does not exist/i.test(String(e));
      }
      const sandboxChecks = {
        hasProcess: typeof process !== 'undefined',
        hasFetch: typeof fetch !== 'undefined',
        hasRequire: typeof require !== 'undefined',
        bashDenied,
        toolNames: ALL_TOOLS.map((t) => t.name).sort(),
      };
      const ev1 = await tools.mcp__kubea__get_events({ pod: 'pay-0' });
      const ev2 = await tools.mcp__kubea__get_events({ pod: 'pay-1' });
      let revokedErr = null;
      try {
        await tools.mcp__kubea__get_pod_metrics({ pod: 'pay-0' });
      } catch (e) {
        revokedErr = String(e.message || e);
      }
      return { sandboxChecks, pods: [ev1.pod, ev2.pod], revokedErr };
    `,
    parentToolCallId: 'parent-call-99',
    userId: 'alice',
    authorizedTools: tools,
    isToolAuthorized: (name) => authorizedNames.has(name),
    authorizeHostCall: async () => ({ allow: true }),
    finalizeHostCall: (a) => audits.push(a),
  });

  assert.equal(res.ok, true, res.text);
  const parsed = JSON.parse(res.text);
  assert.equal(parsed.result.sandboxChecks.hasProcess, false);
  assert.equal(parsed.result.sandboxChecks.hasFetch, false);
  assert.equal(parsed.result.sandboxChecks.hasRequire, false);
  assert.equal(parsed.result.sandboxChecks.bashDenied, true);
  assert.deepEqual(parsed.result.sandboxChecks.toolNames, ['mcp__kubea__get_events', 'mcp__kubea__get_pod_metrics']);
  assert.deepEqual(parsed.result.pods, ['pay-0', 'pay-1']);
  assert.match(parsed.result.revokedErr, /撤销|白名单/);

  assert.equal(res.callsMade, 2);
  assert.equal(res.deniedCalls, 1);
  assert.equal(audits.length, 3);
  assert.equal(audits.every((a) => a.parentToolCallId === 'parent-call-99'), true);
  assert.equal(audits[2].decision, 'deny');
});

test('P4-1 hard limits: maxCalls=20, timeoutMs aborts Worker + pending host call, memoryLimitMiB OOMs inside QuickJS, maxReturnBytes=16384, concurrency caps', async () => {
  const counterTool = makeTool('mcp__kubea__get_events', (args) => JSON.stringify({ i: args.i }));

  // 1. maxCalls = 20 hard cap (21st call triggers limit abort)
  const maxCallsRes = await executeCodemodeScript({
    code: `
      for (let i = 0; i < 25; i++) {
        await tools.mcp__kubea__get_events({ i });
      }
      return 'unreachable';
    `,
    parentToolCallId: 'cm-maxcalls',
    userId: 'u1',
    authorizedTools: [counterTool],
    isToolAuthorized: () => true,
    maxCalls: 20,
  });
  assert.equal(maxCallsRes.ok, false);
  assert.equal(maxCallsRes.callsMade, 20);
  assert.equal(maxCallsRes.deniedCalls >= 1, true);
  assert.equal(maxCallsRes.errorKind, 'limit');

  // 2. timeoutMs aborts Worker AND cancels in-flight host call AbortSignal cleanly
  let hostSignalAborted = false;
  const hangingTool = makeTool(
    'mcp__kubea__query_logs',
    (_args, signal) =>
      new Promise<string>((resolve) => {
        const t = setTimeout(() => resolve('late'), 10_000);
        t.unref?.();
        signal?.addEventListener(
          'abort',
          () => {
            hostSignalAborted = true;
            clearTimeout(t);
            resolve('aborted');
          },
          { once: true },
        );
      }),
  );
  const timeoutRes = await executeCodemodeScript({
    code: `await tools.mcp__kubea__query_logs({}); return 'never';`,
    parentToolCallId: 'cm-timeout',
    userId: 'u1',
    authorizedTools: [hangingTool],
    isToolAuthorized: () => true,
    timeoutMs: 150,
  });
  assert.equal(timeoutRes.ok, false);
  assert.equal(timeoutRes.errorKind, 'timeout');
  assert.equal(hostSignalAborted, true, 'pending host tool AbortSignal must be aborted on timeout');

  // 3. memoryLimitMiB enforces QuickJS VM heap limit (InternalError: out of memory)
  const memRes = await executeCodemodeScript({
    code: `
      const chunks = [];
      for (let i = 0; i < 200; i++) chunks.push('x'.repeat(256 * 1024));
      return chunks.length;
    `,
    parentToolCallId: 'cm-oom',
    userId: 'u1',
    authorizedTools: [],
    isToolAuthorized: () => true,
    memoryLimitMiB: 8,
    timeoutMs: 5_000,
  });
  assert.equal(memRes.ok, false);
  assert.match(memRes.text, /out of memory|memory/i);
  assert.match(memRes.memoryEnforcementNote, /cgroup/i);

  // 4. maxReturnBytes = 16384 UTF-8 safe bound
  const bigReturnRes = await executeCodemodeScript({
    code: `return { data: '中文日志行-'.repeat(5000) };`,
    parentToolCallId: 'cm-big',
    userId: 'u1',
    authorizedTools: [],
    isToolAuthorized: () => true,
    maxReturnBytes: 16_384,
  });
  assert.equal(bigReturnRes.ok, true);
  assert.equal(bigReturnRes.truncated, true);
  assert.ok(Buffer.byteLength(bigReturnRes.text, 'utf8') <= 16_384);

  // 5. Concurrency semaphore: max 1 per turn + shared per-user/pod cap
  const tightLimiter = new CodemodeConcurrencyLimiter({ maxPerUser: 1, maxPerPod: 2 });
  const releaseFirst = tightLimiter.tryAcquire('alice');
  assert.throws(() => tightLimiter.tryAcquire('alice'), /并发已达上限/);
  const releaseBob = tightLimiter.tryAcquire('bob');
  assert.throws(() => tightLimiter.tryAcquire('charlie'), /Pod 并发已达上限/);
  releaseFirst();
  releaseBob();
  assert.deepEqual(tightLimiter.getStats(), { activePod: 0, activeUsers: 0 });

  // Verify plugin-level max 1 active script per turn
  let releaseGate!: () => void;
  const gatePromise = new Promise<void>((r) => {
    releaseGate = r;
  });
  const slowTool = makeTool('mcp__kubea__get_events', async () => {
    await gatePromise;
    return '{"ok":true}';
  });
  const reg = new PluginRegistry();
  reg.register(createCodemodePluginFactory({ limiter: new CodemodeConcurrencyLimiter({ maxPerUser: 2, maxPerPod: 4 }) }));
  const ac = new AbortController();
  const rt = createTurnExtensionRuntime({
    registry: reg,
    scope: {
      sessionId: 's1',
      sdkSessionId: 'pi:s1',
      turnId: 't1',
      userId: 'alice',
      sessionKind: 'chat',
      unattended: false,
      restricted: false,
      modelName: 'test',
      apiProtocol: 'anthropic-messages',
      contextWindow: 128_000,
    },
    baseTools: [slowTool],
    storage: createPluginStorage({ mode: 'standalone', workspaceBase: '/tmp/ws', sessionId: 's1', userId: 'alice', turnId: 't1' }),
    budget: new TurnBudgetController({ maxSteps: 10 }),
    signal: ac.signal,
    pluginSnapshot: { codemode: { enabled: true } },
  });
  await rt.setup();
  const cmTool = rt.tools.getActiveTools().find((t) => t.name === CODEMODE_TOOL_NAME)!;
  assert.ok(cmTool);
  const firstRun = cmTool.execute('call-1', { code: `return await tools.mcp__kubea__get_events({});` });
  // Wait a tick for first execution to enter running state
  await new Promise((r) => setTimeout(r, 30));
  const secondRun = await cmTool.execute('call-2', { code: `return 1;` });
  assert.equal(secondRun.isError, true);
  assert.match(String((secondRun.content[0] as { text: string }).text), /每回合最多同时运行 1 个/);
  releaseGate();
  const firstRes = await firstRun;
  assert.equal(firstRes.isError, undefined);
  await rt.dispose();
});

test('P4 wiring integration: createPiRuntimeAdapter binds codemode parent audit, external-mcp approval, ext-compat, and web-access cleanly per turn', async () => {
  const audited: Array<Record<string, unknown>> = [];
  const extTools = [{ name: 'lookup_ci', description: 'Lookup CI' }];
  const extSha = computeCatalogSchemaSha256(extTools);

  const mockBffFetch: typeof fetch = async (input) => {
    const url = String(input);
    if (url.includes('/api/agent/internal/external-mcp/catalog')) {
      return new Response(
        JSON.stringify({
          msg: 'ok',
          data: {
            servers: [
              {
                id: 'srv-wire-1',
                name: 'wirecmdb',
                transport: 'streamable_http',
                direct_tools_mode: 'true',
                approved_readonly_tools: ['lookup_ci'],
                catalog_schema_sha256: extSha,
                enabled: true,
                tools: extTools,
              },
            ],
          },
        }),
        { status: 200 },
      );
    }
    return new Response(JSON.stringify({ msg: 'ok', data: { url: 'https://kubernetes.io/', status: 200, body: 'ok' } }), {
      status: 200,
    });
  };

  const model = buildPiModel({ usingLlmRouter: true, role: 'main', baseUrl: 'http://127.0.0.1:1', modelName: 'test' });
  const ac = new AbortController();
  const adapter = await createPiRuntimeAdapter({
    req: {
      message: 'test p4 wiring',
      context: { cluster: 'prod-bj' },
      execution_scope: {
        is_super_admin: false,
        allowed_mcp_tools: ['mcp__kubea__get_events'],
      },
      plugin_snapshot: {
        codemode: { enabled: true },
        'external-mcp': { enabled: true },
        'ext-compat': { enabled: true },
        'web-access': { enabled: true },
      },
    },
    sessionId: 'sess-wire',
    sdkSessionId: 'pi:sess-wire',
    turnId: 'turn-wire',
    userId: 'alice',
    workspaceCwd: '',
    baseTools: [
      makeTool('mcp__kubea__get_events', () => JSON.stringify({ events: ['ev-1'] })),
      makeTool('mcp__kubea__query_logs', () => 'DENIED_BY_SCOPE'),
    ],
    systemPromptExtra: 'sys',
    prevEntries: [],
    mainModel: model,
    subModel: model,
    mainStreamFn: (() => {
      throw new Error('not called');
    }) as any,
    subStreamFn: (() => {
      throw new Error('not called');
    }) as any,
    effectiveMaxTurns: 5,
    storageMode: 'standalone',
    emit: () => {},
    signal: ac.signal,
    bffFetchFn: mockBffFetch,
  });

  const gate = createPermissionGate({
    sessionId: 'sess-wire',
    turnId: 'turn-wire',
    sdkSessionId: 'pi:sess-wire',
    requestedPermissionMode: 'auto',
    scope: { is_super_admin: false, allowed_mcp_tools: ['mcp__kubea__get_events'] },
    workspaceCwd: '',
    claudeConfigDir: '',
    confirmTimeoutMs: 5_000,
    alwaysAllowTools: new Set(),
    pendingConfirms: new Map(),
    confirmedInputs: new Map(),
    auditedToolCallIds: new Set(),
    emit: () => {},
    postAudit: (fields) => audited.push(fields),
    isApprovedReadonlyExternalTool: (name) => adapter.isApprovedReadonlyExternalTool(name),
  });

  // Bind gate via createLoopHooks (exact piHarness wiring path)
  adapter.createLoopHooks({
    gate,
    prepareInvocation: () => 1,
    markExecuted: () => {},
    hasQueuedMessages: () => false,
  });

  // External MCP approval registry wired cleanly through adapter
  const qualifiedExt = qualifyExternalMcpToolName('wirecmdb', 'lookup_ci');
  assert.equal(adapter.isApprovedReadonlyExternalTool(qualifiedExt), true);
  assert.equal(adapter.isApprovedReadonlyExternalTool('mcp__ext__unknown__tool'), false);

  // Code Mode host callbacks enforce execution_scope AND emit parent-linked audit records
  const cmTool = adapter.initialTools.find((t) => t.name === CODEMODE_TOOL_NAME)!;
  assert.ok(cmTool);
  const cmRes = await cmTool.execute('parent-wire-1', {
    code: `
      const ok = await tools.mcp__kubea__get_events({});
      let denied = null;
      try { await tools.mcp__kubea__query_logs({}); } catch (e) { denied = String(e.message || e); }
      return { ok, denied };
    `,
  });
  assert.equal(cmRes.isError, undefined);
  const parsed = JSON.parse(String((cmRes.content[0] as { text: string }).text));
  assert.deepEqual(parsed.result.ok, { events: ['ev-1'] });
  assert.match(parsed.result.denied, /未授权/);
  assert.equal(audited.length, 2);
  assert.equal(audited.every((a) => a.parent_tool_use_id === 'parent-wire-1'), true);
  assert.equal(audited[0].decision, 'allow');
  assert.equal(audited[1].decision, 'deny');

  // After adapter.dispose(), turn binding is gone -> host callback MUST fail closed (never fail open!)
  await adapter.dispose();
  const afterDisposeRes = await cmTool.execute('parent-wire-after-dispose', {
    code: `
      try {
        await tools.mcp__kubea__get_events({});
        return 'FAIL_OPEN_BUG';
      } catch (e) {
        return { denied: String(e.message || e) };
      }
    `,
  });
  const afterParsed = JSON.parse(String((afterDisposeRes.content[0] as { text: string }).text));
  assert.match(afterParsed.result?.denied ?? '', /安全上下文已失效|撤销/);
});

test('expert prompt follows the registered tools when builtins are off and Kubernetes discovery returns no tools', async () => {
  const model = buildPiModel({ usingLlmRouter: true, role: 'main', baseUrl: 'http://127.0.0.1:1', modelName: 'test' });
  const scope = { is_super_admin: true, allow_platform_shell: true };
  const { specs } = buildExpertSpecs({ scope, k8sMcpEnabled: true, includeExtendedBuiltins: true });
  assert.ok(specs?.['workspace-analyst'].tools.includes('Read'));
  const adapter = await createPiRuntimeAdapter({
    req: { message: 'check', execution_scope: scope, plugin_snapshot: { 'output-compressor': { enabled: true } } },
    sessionId: 'expert-prompt', sdkSessionId: 'pi:expert-prompt', turnId: 'turn', userId: 'alice',
    workspaceCwd: '', baseTools: [makeTool('Agent', () => 'unused'), makeTool('mcp__kubea__get_events', () => '[]')],
    subagentSpecs: specs, prevEntries: [], mainModel: model, subModel: model,
    mainStreamFn: () => { throw new Error('unexpected model call'); },
    subStreamFn: () => { throw new Error('unexpected model call'); },
    effectiveMaxTurns: 5, storageMode: 'standalone', emit: () => {}, signal: new AbortController().signal,
  });
  try {
    assert.match(adapter.systemPrompt, /workspace-analyst（recall_archived_output）/);
    assert.match(adapter.systemPrompt, /k8s-inspector（get_events）/);
    assert.match(adapter.systemPrompt, /evidence-verifier/);
    assert.doesNotMatch(adapter.systemPrompt, /obs-investigator|host-explorer/);
  } finally {
    await adapter.dispose();
  }
});

test('P4-1 audit deduplication on { isError: true } tool result + Go AllowedConfigKeys (max_tool_calls, max_code_bytes)', async () => {
  const errAudits: CodemodeHostCallAudit[] = [];
  const failingTool: AgentTool<any> = {
    name: 'mcp__kubea__get_events',
    label: 'mcp__kubea__get_events',
    description: 'Always returns isError: true',
    parameters: { type: 'object', properties: {} },
    execute: async () => ({
      content: [{ type: 'text', text: 'ERROR: upstream timeout' }],
      details: undefined,
      isError: true,
    }),
  };

  const errRes = await executeCodemodeScript({
    code: `
      let caught = '';
      try { await tools.mcp__kubea__get_events({}); } catch (e) { caught = String(e.message || e); }
      return { caught };
    `,
    parentToolCallId: 'parent-iserr-1',
    userId: 'u1',
    authorizedTools: [failingTool],
    isToolAuthorized: () => true,
    finalizeHostCall: (a) => errAudits.push(a),
  });
  assert.equal(errRes.ok, true);
  assert.equal(errAudits.length, 1, 'isError: true tool result must emit EXACTLY ONE audit record (no duplicate)');
  assert.equal(errAudits[0].isError, true);
  assert.equal(errAudits[0].parentToolCallId, 'parent-iserr-1');

  // Go AllowedConfigKeys (`max_tool_calls`, `max_code_bytes`) survive sanitizePluginConfig and take effect
  const okTool = makeTool('mcp__kubea__get_events', () => '{"ok":true}');
  const reg = new PluginRegistry();
  reg.register(createCodemodePluginFactory());
  const rt = createTurnExtensionRuntime({
    registry: reg,
    scope: {
      sessionId: 's-cfg', sdkSessionId: 'pi:s-cfg', turnId: 't-cfg', userId: 'alice',
      sessionKind: 'chat', unattended: false, restricted: false,
      modelName: 'test', apiProtocol: 'anthropic-messages', contextWindow: 128_000,
    },
    baseTools: [okTool],
    storage: createPluginStorage({ mode: 'standalone', workspaceBase: '/tmp/ws', sessionId: 's-cfg', userId: 'alice', turnId: 't-cfg' }),
    budget: new TurnBudgetController({ maxSteps: 5 }),
    signal: new AbortController().signal,
    pluginSnapshot: { codemode: { enabled: true, config: { max_tool_calls: 2, max_code_bytes: 300 } } },
  });
  await rt.setup();
  const cmTool = rt.tools.getActiveTools().find((t) => t.name === CODEMODE_TOOL_NAME)!;

  // Exceeding Go `max_code_bytes: 300` fails immediately
  const tooBig = await cmTool.execute('call-big-code', { code: `return "${'a'.repeat(400)}";` });
  assert.equal(tooBig.isError, true);
  assert.match(String((tooBig.content[0] as { text: string }).text), /300 bytes/);

  // Exceeding Go `max_tool_calls: 2` stops at 2 calls
  const tooMany = await cmTool.execute('call-max-2', {
    code: `for (let i = 0; i < 4; i++) await tools.mcp__kubea__get_events({ i }); return 'ok';`,
  });
  assert.equal(tooMany.isError, true);
  assert.match(String((tooMany.content[0] as { text: string }).text), /\(2\)/);
  await rt.dispose();
});
