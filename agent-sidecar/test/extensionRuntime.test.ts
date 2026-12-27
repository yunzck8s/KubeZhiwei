import assert from 'node:assert/strict';
import test from 'node:test';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import type { KubeaPluginFactory, PluginManifest, TurnScopeInfo } from '../src/extensions/api.ts';
import { TurnBudgetController } from '../src/extensions/budget.ts';
import { PluginManifestError, validatePluginManifest } from '../src/extensions/capabilities.ts';
import { createTurnExtensionRuntime } from '../src/extensions/lifecycle.ts';
import { PluginRegistry } from '../src/extensions/registry.ts';
import { createPluginStorage } from '../src/extensions/storage.ts';

function makeManifest(overrides: Partial<PluginManifest> & { id: string }): PluginManifest {
  return {
    version: '1.0.0',
    apiVersion: 1,
    description: `Plugin ${overrides.id}`,
    capabilities: ['events.subscribe', 'events.emit', 'storage.state'],
    sessionKinds: ['chat', 'investigate', 'schedule'],
    requires: [],
    configSchema: {
      type: 'object',
      properties: {
        label: { type: 'string', default: 'default-label' },
        api_key: { type: 'string' },
      },
    },
    enabledByDefault: true,
    ...overrides,
  };
}

function makeScope(overrides: Partial<TurnScopeInfo> = {}): TurnScopeInfo {
  return {
    sessionId: 'sess-ext-1',
    sdkSessionId: 'pi:ext-1',
    turnId: 'turn-1',
    userId: 'alice',
    sessionKind: 'chat',
    unattended: false,
    restricted: false,
    modelName: 'claude-sonnet',
    apiProtocol: 'anthropic-messages',
    contextWindow: 128_000,
    ...overrides,
  };
}

test('PluginRegistry validates manifests, rejects duplicates, missing deps, and dependency cycles, and sorts deterministically', () => {
  assert.throws(() => validatePluginManifest({}), PluginManifestError);
  assert.throws(() => validatePluginManifest(makeManifest({ id: 'Bad_ID' })), PluginManifestError);
  assert.throws(
    () => validatePluginManifest({ ...makeManifest({ id: 'bad-ver' }), apiVersion: 2 as never }),
    PluginManifestError,
  );
  assert.throws(
    () => validatePluginManifest(makeManifest({ id: 'self-dep', requires: ['self-dep'] })),
    PluginManifestError,
  );

  // Duplicate ID rejection
  const dupReg = new PluginRegistry();
  const f1: KubeaPluginFactory = { manifest: makeManifest({ id: 'alpha' }), create: () => ({ manifest: f1.manifest, setup() {} }) };
  dupReg.register(f1);
  assert.throws(() => dupReg.register(f1), /duplicate plugin id/);

  // Missing dependency rejection
  const missReg = new PluginRegistry();
  const fm: KubeaPluginFactory = {
    manifest: makeManifest({ id: 'child', requires: ['ghost'] }),
    create: () => ({ manifest: fm.manifest, setup() {} }),
  };
  missReg.register(fm);
  assert.throws(() => missReg.resolveOrderedFactories(), /missing required dependency/);

  // Cycle rejection (a -> b -> c -> a)
  const cycReg = new PluginRegistry();
  for (const [id, req] of [
    ['mod-a', 'mod-c'],
    ['mod-b', 'mod-a'],
    ['mod-c', 'mod-b'],
  ] as const) {
    const m = makeManifest({ id, requires: [req] });
    cycReg.register({ manifest: m, create: () => ({ manifest: m, setup() {} }) });
  }
  assert.throws(() => cycReg.resolveOrderedFactories(), /dependency cycle/);

  // Deterministic topological + lexical ID ordering
  const orderReg = new PluginRegistry();
  for (const [id, reqs] of [
    ['zeta', ['beta']],
    ['beta', ['alpha']],
    ['gamma', []],
    ['alpha', []],
  ] as const) {
    const m = makeManifest({ id, requires: [...reqs] });
    orderReg.register({ manifest: m, create: () => ({ manifest: m, setup() {} }) });
  }
  assert.deepEqual(
    orderReg.resolveOrderedFactories().map((f) => f.manifest.id),
    ['alpha', 'beta', 'gamma', 'zeta'],
  );
});

test('TurnExtensionRuntime enforces per-turn isolated instances, setup freeze, capability checks, config scrubbing, and reverse dispose on partial failure', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-ext-life-'));
  try {
    const eventsLog: string[] = [];
    const seenConfigs: Array<Readonly<Record<string, unknown>>> = [];
    const registry = new PluginRegistry();

    const pA: KubeaPluginFactory = {
      manifest: makeManifest({ id: 'plug-a', core: true }),
      create: () => ({
        manifest: pA.manifest,
        setup(api) {
          eventsLog.push('setup:plug-a');
          seenConfigs.push(api.config);
          // Verify frozen config & secret key stripped
          assert.equal(Object.isFrozen(api.config), true);
          assert.equal('api_key' in api.config, false);
          assert.equal(api.config.label, 'custom-a');
          // Verify undeclared capability fails closed
          assert.throws(() => api.tools.registerTool({ name: 'x', label: 'x', description: 'x', parameters: {}, execute: async () => ({ content: [], details: undefined }) }), /lacks capability/);
          const t = setInterval(() => {}, 10_000);
          api.registerTimer(t);
          api.events.on('turn_start', () => eventsLog.push('ev:plug-a'));
        },
        async dispose() {
          eventsLog.push('dispose:plug-a');
        },
      }),
    };

    const pB: KubeaPluginFactory = {
      manifest: makeManifest({ id: 'plug-b', requires: ['plug-a'], core: true }),
      create: () => ({
        manifest: pB.manifest,
        setup() {
          eventsLog.push('setup:plug-b');
        },
        async dispose() {
          eventsLog.push('dispose:plug-b');
        },
      }),
    };

    const pCoreFail: KubeaPluginFactory = {
      manifest: makeManifest({ id: 'plug-c', requires: ['plug-b'], core: true }),
      create: () => ({
        manifest: pCoreFail.manifest,
        setup() {
          eventsLog.push('setup:plug-c-throw');
          throw new Error('core init failed');
        },
        async dispose() {
          eventsLog.push('dispose:plug-c-partial');
        },
      }),
    };

    registry.register(pA);
    registry.register(pB);
    registry.register(pCoreFail);

    const rt = createTurnExtensionRuntime({
      registry,
      scope: makeScope(),
      baseTools: [],
      storage: createPluginStorage({
        mode: 'standalone',
        workspaceBase: join(root, 'ws'),
        artifactDir: join(root, 'artifacts'),
        sessionId: 'sess-1',
        userId: 'alice',
        turnId: 't-1',
      }),
      budget: new TurnBudgetController({ maxSteps: 5 }),
      signal: new AbortController().signal,
      pluginSnapshot: {
        'plug-a': { enabled: true, config: { label: 'custom-a', api_key: 'sk-MUST-NOT-LEAK' } },
      },
    });

    await assert.rejects(() => rt.setup(), /core init failed/);
    assert.equal(rt.isDisposed(), true);
    assert.equal(rt.events.listenerCount(), 0, 'all listeners must be cleaned on partial init failure');
    assert.deepEqual(eventsLog, [
      'setup:plug-a',
      'setup:plug-b',
      'setup:plug-c-throw',
      'dispose:plug-c-partial',
      'dispose:plug-b',
      'dispose:plug-a',
    ]);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('TurnExtensionRuntime runs 100 consecutive turns with zero listener leak and isolates concurrent cross-user turns', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-ext-100-'));
  try {
    const registry = new PluginRegistry();
    let instanceCounter = 0;

    const fac: KubeaPluginFactory = {
      manifest: makeManifest({ id: 'counter-plug' }),
      create: () => {
        const myInstanceId = ++instanceCounter;
        return {
          manifest: fac.manifest,
          setup(api) {
            api.storage.setState('instance', myInstanceId);
            api.storage.setState('user', api.scope.userId ?? '');
            api.events.on('turn_start', () => {
              // Verify turn state belongs strictly to this user
              assert.equal(api.storage.getState('instance'), myInstanceId);
              assert.equal(api.storage.getState('user'), api.scope.userId ?? '');
            });
            const timer = setTimeout(() => {}, 60_000);
            api.registerTimer(timer);
          },
        };
      },
    };
    registry.register(fac);

    // 100 consecutive turns — zero listener leak
    for (let i = 0; i < 100; i++) {
      const rt = createTurnExtensionRuntime({
        registry,
        scope: makeScope({ turnId: `turn-${i}`, userId: `user-${i % 5}` }),
        baseTools: [],
        storage: createPluginStorage({
          mode: 'standalone',
          workspaceBase: join(root, 'ws'),
          artifactDir: join(root, 'artifacts'),
          sessionId: `sess-${i}`,
          userId: `user-${i % 5}`,
          turnId: `turn-${i}`,
        }),
        budget: new TurnBudgetController({ maxSteps: 10 }),
        signal: new AbortController().signal,
      });
      await rt.setup();
      assert.equal(rt.events.listenerCount(), 1);
      // Verify setup freeze rejects late subscription
      assert.throws(() => rt.tools.registerPluginTool('counter-plug', { name: 'late', label: 'late', description: 'late', parameters: {}, execute: async () => ({ content: [], details: undefined }) }), /after setup freeze/);
      rt.events.emit('turn_start', { turn: i });
      await rt.dispose();
      assert.equal(rt.events.listenerCount(), 0, `turn ${i} leaked listeners after dispose`);
    }
    assert.equal(instanceCounter, 100, 'each turn must instantiate a fresh plugin object');

    // Cross-user concurrent isolation (alice vs bob in flight simultaneously)
    const runUserTurn = async (userId: string, secretVal: string) => {
      const rt = createTurnExtensionRuntime({
        registry,
        scope: makeScope({ sessionId: `sess-${userId}`, turnId: `turn-${userId}`, userId }),
        baseTools: [],
        storage: createPluginStorage({
          mode: 'standalone',
          workspaceBase: join(root, 'ws'),
          artifactDir: join(root, 'artifacts'),
          sessionId: `sess-${userId}`,
          userId,
          turnId: `turn-${userId}`,
        }),
        budget: new TurnBudgetController({ maxSteps: 5 }),
        signal: new AbortController().signal,
      });
      await rt.setup();
      rt.storage.setState('private', secretVal);
      await new Promise((r) => setTimeout(r, 15));
      assert.equal(rt.storage.getState('private'), secretVal);
      rt.events.emit('turn_start', { token: 'Bearer secret-should-scrub' });
      await rt.dispose();
      assert.equal(rt.events.listenerCount(), 0);
    };

    await Promise.all([
      runUserTurn('alice', 'alice-only-state'),
      runUserTurn('bob', 'bob-only-state'),
      runUserTurn('carol', 'carol-only-state'),
    ]);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
