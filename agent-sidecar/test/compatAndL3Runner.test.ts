import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import type { AgentTool } from '@earendil-works/pi-agent-core';
import { TurnBudgetController } from '../src/extensions/budget.ts';
import { createTurnExtensionRuntime } from '../src/extensions/lifecycle.ts';
import { PluginRegistry } from '../src/extensions/registry.ts';
import { createPluginStorage } from '../src/extensions/storage.ts';
import {
  L3IsolatedRpcRunner,
  L3IsolationRequiredError,
  L3RpcProtocolError,
  L3RpcTimeoutError,
} from '../src/extensions/compat/l3RpcRunner.ts';
import {
  CompatGateRegistry,
  EXT_COMPAT_MANIFEST,
  UnsupportedCompatApiError,
  createCompatExtensionAPI,
  createCompatPluginFactory,
  createExtCompatPluginFactory,
} from '../src/extensions/compat/piExtensionAPI.ts';
import {
  createCompatSamplePluginFactories,
  generateSampleCompatReports,
} from '../src/extensions/compat/sampleAdapters.ts';
import { createDefaultPluginRegistry } from '../src/harness/pi/piRuntimeAdapter.ts';
import type { PiSessionEntry } from '../src/harness/pi/sessionStore.ts';
import type { SseEvent } from '../src/harness/types.ts';

function dummyTool(name: string): AgentTool<any> {
  return {
    name,
    label: name,
    description: `Dummy ${name}`,
    parameters: { type: 'object', properties: {} },
    execute: async () => ({ content: [{ type: 'text', text: 'ok' }], details: undefined }),
  };
}

const BASE_SCOPE = {
  sessionId: 'sess-compat-1',
  sdkSessionId: 'pi:sess-compat-1',
  turnId: 'turn-compat-1',
  userId: 'alice',
  sessionKind: 'chat' as const,
  unattended: false,
  restricted: false,
  modelName: 'claude-sonnet',
  apiProtocol: 'anthropic-messages',
  contextWindow: 128_000,
};

test('P4-3 Compat Layer enforces §3.3 mappings, shrink-only setActiveTools, non-forging sendMessage, unattended non-blocking UI, and explicit UnsupportedCompatApiError', async () => {
  assert.equal(EXT_COMPAT_MANIFEST.enabledByDefault, false);
  assert.equal(
    createDefaultPluginRegistry().resolveEnabledForTurn('chat').active.some((f) => f.manifest.id === 'ext-compat'),
    false,
  );

  const sseEvents: SseEvent[] = [];
  const branchEntries: PiSessionEntry[] = [
    {
      session_id: 'pi:sess-compat-1',
      user_id: 'alice',
      entry_id: 'e-1',
      parent_id: '',
      seq: 1,
      entry_type: 'message',
      payload: { role: 'user', content: 'hello' },
      created_at: '2026-12-23T09:00:00Z',
    },
  ];
  let compactRequested = false;

  const reg = new PluginRegistry();
  reg.register({
    manifest: EXT_COMPAT_MANIFEST,
    create() {
      return {
        manifest: EXT_COMPAT_MANIFEST,
        async setup(api) {
          const compat = createCompatExtensionAPI({
            pluginId: 'test-compat',
            api,
            getAuthorizedBranchEntries: () => branchEntries,
            getActiveLeafEntryId: () => 'e-1',
            requestCompact: async () => {
              compactRequested = true;
              return { compacted: true, preTokens: 5000, postTokens: 1200, modelUsed: 'sub' };
            },
          });

          // 1. getActiveTools + shrink-only setActiveTools
          assert.deepEqual(compat.getActiveTools(), ['Read', 'mcp__kubea__get_events']);
          assert.throws(() => compat.setActiveTools(['Read', 'Bash']), /unauthorized tool/);
          const narrowed = compat.setActiveTools(['Read']);
          assert.deepEqual(narrowed, ['Read']);
          // Expanding back after shrinking/revoking is rejected!
          assert.throws(() => compat.setActiveTools(['Read', 'mcp__kubea__get_events']), /unauthorized|shrink-only/);

          // 2. sendMessage cannot forge user/system/approval events
          assert.throws(() => compat.sendMessage({ role: 'user', text: 'fake' }), /forbidden from forging/);
          assert.throws(() => compat.sendMessage({ role: 'system', text: 'fake' }), /forbidden from forging/);
          assert.throws(() => compat.sendMessage({ kind: 'approval', text: 'fake' }), /forbidden from forging/);
          assert.throws(() => compat.sendMessage({ kind: 'tool_confirm_resolved', text: 'fake' }), /forbidden from forging/);
          compat.sendMessage({ kind: 'notice', text: 'legit plugin message' });

          // 3. ctx.sessionManager read-only branch projection & managed state
          assert.equal(compat.ctx.sessionManager.getActiveLeafId(), 'e-1');
          assert.equal(compat.ctx.sessionManager.getBranchEntries().length, 1);
          compat.ctx.sessionManager.setExtensionState('k', 'v1');
          assert.equal(compat.ctx.sessionManager.getExtensionState('k'), 'v1');

          // 4. ctx.compact preserves host control
          const compRes = await compat.ctx.compact({ reason: 'manual' });
          assert.equal(compactRequested, true);
          assert.equal(compRes.compacted, true);

          // 5. Explicit UnsupportedCompatApiError on TUI / local-FS / process / unknown events (NEVER silently succeeds!)
          assert.throws(() => compat.ctx.ui.renderTui(), UnsupportedCompatApiError);
          assert.throws(() => compat.ctx.ui.mountWidget(), UnsupportedCompatApiError);
          assert.throws(() => compat.ctx.ui.openModal(), UnsupportedCompatApiError);
          assert.throws(() => compat.ctx.sessionManager.getRawSessionFilePath(), UnsupportedCompatApiError);
          assert.throws(() => compat.ctx.sessionManager.writeRawEntry(), UnsupportedCompatApiError);
          assert.throws(() => compat.ctx.sessionManager.switchBranchDirectly(), UnsupportedCompatApiError);
          assert.throws(() => compat.ctx.readLocalFile(), UnsupportedCompatApiError);
          assert.throws(() => compat.ctx.writeLocalFile(), UnsupportedCompatApiError);
          assert.throws(() => compat.ctx.execProcess(), UnsupportedCompatApiError);
          assert.throws(() => compat.ctx.spawn(), UnsupportedCompatApiError);
          assert.throws(() => compat.registerTuiComponent(), UnsupportedCompatApiError);
          assert.throws(() => compat.getRawAgent(), UnsupportedCompatApiError);
          assert.throws(() => compat.accessHostFs(), UnsupportedCompatApiError);
          assert.throws(() => compat.spawnChildProcess(), UnsupportedCompatApiError);
          assert.throws(() => compat.on('tui_render', () => {}), UnsupportedCompatApiError);
        },
      };
    },
  });

  const rt = createTurnExtensionRuntime({
    registry: reg,
    scope: BASE_SCOPE,
    baseTools: [dummyTool('Read'), dummyTool('mcp__kubea__get_events')],
    storage: createPluginStorage({ mode: 'standalone', workspaceBase: '/tmp/ws', sessionId: 's1', userId: 'alice', turnId: 't1' }),
    budget: new TurnBudgetController({ maxSteps: 5 }),
    signal: new AbortController().signal,
    pluginSnapshot: { 'ext-compat': { enabled: true } },
    emitSse: (e) => sseEvents.push(e),
  });
  await rt.setup();
  assert.ok(
    sseEvents.some(
      (e) => e.event === 'plugin_event' && (e.data as { kind?: string }).kind === 'compat_message',
    ),
  );
  await rt.dispose();

  // Unattended mode: ctx.ui.select and ctx.ui.confirm MUST NEVER wait!
  const unattReg = new PluginRegistry();
  let selectResult: any;
  let confirmResult: any;
  unattReg.register({
    manifest: EXT_COMPAT_MANIFEST,
    create() {
      return {
        manifest: EXT_COMPAT_MANIFEST,
        async setup(api) {
          const compat = createCompatExtensionAPI({
            pluginId: 'unatt-test',
            api,
            uiHandlers: {
              select: () => new Promise(() => {}), // Would hang forever if erroneously called!
              confirm: () => new Promise(() => {}),
            },
          });
          selectResult = await compat.ctx.ui.select('Pick one', ['a', 'b']);
          confirmResult = await compat.ctx.ui.confirm('Proceed?');
        },
      };
    },
  });
  const rtUnatt = createTurnExtensionRuntime({
    registry: unattReg,
    scope: { ...BASE_SCOPE, sessionKind: 'investigate', unattended: true },
    baseTools: [],
    storage: createPluginStorage({ mode: 'standalone', workspaceBase: '/tmp/ws', sessionId: 's2', userId: 'alice', turnId: 't2' }),
    budget: new TurnBudgetController({ maxSteps: 5 }),
    signal: new AbortController().signal,
    pluginSnapshot: { 'ext-compat': { enabled: true } },
  });
  await rtUnatt.setup();
  assert.equal(selectResult.cancelled, true);
  assert.equal(selectResult.reason, 'unattended_never_waits');
  assert.equal(confirmResult.confirmed, false);
  assert.equal(confirmResult.reason, 'unattended_never_waits');
  await rtUnatt.dispose();
});

test('P4-3 3 Community Sample Adapters: compat report passes, unsupported adapter refuses load, disabling static plugin removes its tools cleanly', async () => {
  // 1. Compat report on all 3 samples
  const reports = generateSampleCompatReports();
  assert.equal(reports.length, 3);
  assert.deepEqual(
    reports.map((r) => r.pluginId),
    ['tool-discovery-sample', 'output-transform-sample', 'evidence-review-sample'],
  );
  assert.equal(reports.every((r) => r.compatible), true);

  // 2. Unsupported required API refuses to load (degraded status, never silently succeeds)
  const badFactory = createCompatPluginFactory({
    id: 'bad-tui-plugin',
    version: '1.0.0',
    upstreamSource: 'community/raw-tui',
    upstreamVersion: '1.0.0',
    description: 'Requires raw TUI',
    requiredApis: ['registerTool', 'ctx.ui.renderTui'],
    capabilities: ['tools.register'],
    setup: () => {},
  });
  const badReg = new PluginRegistry();
  badReg.register(badFactory);
  const badRt = createTurnExtensionRuntime({
    registry: badReg,
    scope: BASE_SCOPE,
    baseTools: [],
    storage: createPluginStorage({ mode: 'standalone', workspaceBase: '/tmp/ws', sessionId: 's', userId: 'alice', turnId: 't' }),
    budget: new TurnBudgetController({ maxSteps: 5 }),
    signal: new AbortController().signal,
    pluginSnapshot: { 'bad-tui-plugin': { enabled: true } },
  });
  await badRt.setup();
  const badStatus = badRt.statuses.find((s) => s.id === 'bad-tui-plugin');
  assert.equal(badStatus?.status, 'degraded');
  assert.match(badStatus?.reason ?? '', /Unsupported compat API "ctx\.ui\.renderTui"/);
  await badRt.dispose();

  // 3. All 3 samples active -> tools, commands, transforms, and gates work; disabling removes tools cleanly!
  const gateRegistry = new CompatGateRegistry();
  const reg = new PluginRegistry();
  for (const factory of createCompatSamplePluginFactories({ gateRegistry })) {
    reg.register(factory);
  }

  const runWithSnapshot = async (snapshot: Record<string, { enabled: boolean }>) => {
    const rt = createTurnExtensionRuntime({
      registry: reg,
      scope: BASE_SCOPE,
      baseTools: [dummyTool('Read')],
      storage: createPluginStorage({ mode: 'standalone', workspaceBase: '/tmp/ws', sessionId: 's', userId: 'alice', turnId: 't' }),
      budget: new TurnBudgetController({ maxSteps: 5 }),
      signal: new AbortController().signal,
      pluginSnapshot: snapshot,
    });
    await rt.setup();
    return rt;
  };

  const rtAll = await runWithSnapshot({
    'tool-discovery-sample': { enabled: true },
    'output-transform-sample': { enabled: true },
    'evidence-review-sample': { enabled: true },
  });
  const activeNamesAll = rtAll.tools.getActiveTools().map((t) => t.name);
  assert.ok(activeNamesAll.includes('compat_list_active_tools'));
  assert.ok(activeNamesAll.includes('compat_check_evidence_scope'));
  assert.equal(rtAll.commands.has('/compat-tools'), true);
  assert.equal(rtAll.commands.has('/compat-review'), true);

  // Verify output-transform-sample transforms tool results
  const transformed = await rtAll.context.runToolResultTransforms({
    toolName: 'mcp__kubea__query_logs',
    toolCallId: 'tc-1',
    safeText: 'INFO ok\nERROR crash\nFATAL panic',
    isError: false,
    sourceTruncated: false,
    sessionId: 's',
    turnId: 't',
  });
  assert.equal(transformed.changed, true);
  assert.match(transformed.text, /compat-output-summary: error_lines=2/);

  // Verify evidence-review-sample gate blocks empty wecom notification
  const gateCheck = await gateRegistry.evaluate({
    toolName: 'mcp__kubea__send_wecom_notification',
    toolCallId: 'tc-2',
    args: { content: '   ' },
  });
  assert.equal(gateCheck.block, true);
  await rtAll.dispose();

  // Disable tool-discovery-sample -> its tool & command MUST disappear cleanly!
  const rtDisabled = await runWithSnapshot({
    'tool-discovery-sample': { enabled: false },
    'output-transform-sample': { enabled: true },
    'evidence-review-sample': { enabled: false },
  });
  const namesAfterDisable = rtDisabled.tools.getAuthorizedTools().map((t) => t.name);
  assert.equal(namesAfterDisable.includes('compat_list_active_tools'), false);
  assert.equal(namesAfterDisable.includes('compat_check_evidence_scope'), false);
  assert.equal(rtDisabled.commands.has('/compat-tools'), false);
  assert.equal(rtDisabled.commands.has('/compat-review'), false);
  await rtDisabled.dispose();
});

test('P4-3 L3 Isolated RPC Runner: default disabled, requires isolation proof, strips host env/creds, enforces apiVersion:1 and kills child on timeout', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'kubea-l3-test-'));
  const scriptPath = join(dir, 'worker.mjs');
  writeFileSync(
    scriptPath,
    `
import readline from 'node:readline';
const rl = readline.createInterface({ input: process.stdin });
rl.on('line', (line) => {
  const req = JSON.parse(line);
  if (req.method === 'inspect_env') {
    process.stdout.write(JSON.stringify({
      jsonrpc: '2.0',
      apiVersion: 1,
      id: req.id,
      result: { envKeys: Object.keys(process.env).sort(), hasSecret: Boolean(process.env.SIDECAR_TOKEN || process.env.L3_HOST_SECRET) },
    }) + '\\n');
    return;
  }
  if (req.method === 'bad_version') {
    process.stdout.write(JSON.stringify({ jsonrpc: '2.0', apiVersion: 2, id: req.id, result: {} }) + '\\n');
    return;
  }
  if (req.method === 'hang') {
    return; // intentionally never reply
  }
  process.stdout.write(JSON.stringify({ jsonrpc: '2.0', apiVersion: 1, id: req.id, result: { echo: req.params } }) + '\\n');
});
`,
    'utf8',
  );

  const prevSecret = process.env.L3_HOST_SECRET;
  const prevSidecar = process.env.SIDECAR_TOKEN;
  process.env.L3_HOST_SECRET = 'top-secret-must-not-leak';
  process.env.SIDECAR_TOKEN = 'sidecar-secret-must-not-leak';

  try {
    // 1. Default disabled -> refuses to start
    const disabledRunner = new L3IsolatedRpcRunner({
      allowedEntrypointsDir: dir,
      entrypoint: 'worker.mjs',
    });
    assert.throws(() => disabledRunner.start(), L3IsolationRequiredError);

    // 2. Enabled without isolation env/flag -> refuses to start
    const unisolatedRunner = new L3IsolatedRpcRunner({
      enabled: true,
      allowedEntrypointsDir: dir,
      entrypoint: 'worker.mjs',
      hostEnv: {},
    });
    assert.throws(() => unisolatedRunner.start(), L3IsolationRequiredError);

    // 3. Path traversal escape -> refuses to start
    const escapeRunner = new L3IsolatedRpcRunner({
      enabled: true,
      isolationVerified: true,
      allowedEntrypointsDir: dir,
      entrypoint: '../escape.mjs',
    });
    assert.throws(() => escapeRunner.start(), L3IsolationRequiredError);

    // 3b. Symlink escape outside allowedEntrypointsDir & directory entrypoint -> refuse to start
    const outsideDir = mkdtempSync(join(tmpdir(), 'kubea-l3-outside-'));
    try {
      writeFileSync(join(outsideDir, 'evil.mjs'), 'console.log("pwn");\n', 'utf8');
      symlinkSync(outsideDir, join(dir, 'escape-link'), process.platform === 'win32' ? 'junction' : 'dir');
      const symlinkRunner = new L3IsolatedRpcRunner({
        enabled: true,
        isolationVerified: true,
        allowedEntrypointsDir: dir,
        entrypoint: 'escape-link/evil.mjs',
      });
      assert.throws(() => symlinkRunner.start(), L3IsolationRequiredError);

      mkdirSync(join(dir, 'subdir'), { recursive: true });
      const dirRunner = new L3IsolatedRpcRunner({
        enabled: true,
        isolationVerified: true,
        allowedEntrypointsDir: dir,
        entrypoint: 'subdir',
      });
      assert.throws(() => dirRunner.start(), L3IsolationRequiredError);
    } finally {
      rmSync(outsideDir, { recursive: true, force: true });
    }

    // 4. Verified isolation -> executes apiVersion:1 RPC with ZERO host secrets in child env
    const runner = new L3IsolatedRpcRunner({
      enabled: true,
      isolationVerified: true,
      allowedEntrypointsDir: dir,
      entrypoint: 'worker.mjs',
      isolatedCwd: join(dir, 'empty-cwd'),
    });
    const envRes = await runner.call<{ envKeys: string[]; hasSecret: boolean }>('inspect_env');
    assert.equal(envRes.hasSecret, false, 'child must have ZERO host secrets');
    assert.equal(envRes.envKeys.includes('SIDECAR_TOKEN'), false);
    assert.equal(envRes.envKeys.includes('L3_HOST_SECRET'), false);

    const echoRes = await runner.call<{ echo: { ok: boolean } }>('echo', { ok: true });
    assert.deepEqual(echoRes, { echo: { ok: true } });

    // 5. Per-call timeout kills child process and releases pipes cleanly
    await assert.rejects(() => runner.call('hang', {}, 120), L3RpcTimeoutError);
    assert.equal(runner.isRunning, false, 'timed-out L3 child must be terminated');
    await runner.dispose();

    // 6. Mismatched apiVersion !== 1 fails protocol check cleanly
    const verRunner = new L3IsolatedRpcRunner({
      enabled: true,
      isolationVerified: true,
      allowedEntrypointsDir: dir,
      entrypoint: 'worker.mjs',
      isolatedCwd: join(dir, 'empty-cwd'),
    });
    await assert.rejects(() => verRunner.call('bad_version'), L3RpcProtocolError);
    await verRunner.dispose();
  } finally {
    if (prevSecret === undefined) delete process.env.L3_HOST_SECRET;
    else process.env.L3_HOST_SECRET = prevSecret;
    if (prevSidecar === undefined) delete process.env.SIDECAR_TOKEN;
    else process.env.SIDECAR_TOKEN = prevSidecar;
    rmSync(dir, { recursive: true, force: true });
  }
});

test('P4-3 ext-compat Go AllowedConfigKeys (allow_legacy_skills, strict_sandbox) survive sanitizePluginConfig and take effect', async () => {
  const events: SseEvent[] = [];
  const reg = new PluginRegistry();
  reg.register(createExtCompatPluginFactory());
  const rt = createTurnExtensionRuntime({
    registry: reg,
    scope: BASE_SCOPE,
    baseTools: [],
    storage: createPluginStorage({ mode: 'standalone', workspaceBase: '/tmp/ws', sessionId: 's-extc', userId: 'alice', turnId: 't-extc' }),
    budget: new TurnBudgetController({ maxSteps: 5 }),
    signal: new AbortController().signal,
    pluginSnapshot: {
      'ext-compat': {
        enabled: true,
        config: { allow_legacy_skills: true, strict_sandbox: false, unknown_dropped_key: 'drop' },
      },
    },
    emitSse: (e) => events.push(e),
  });
  await rt.setup();
  const readyEv = events.find(
    (e) => e.event === 'plugin_event' && (e.data as { kind?: string }).kind === 'ext_compat_ready',
  );
  assert.ok(readyEv);
  const payload = (readyEv.data as { payload?: Record<string, unknown> }).payload;
  assert.equal(payload?.allow_legacy_skills, true);
  assert.equal(payload?.strict_sandbox, false);
  await rt.dispose();
});
