import test from 'node:test';
import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import type { ChildProcess } from 'node:child_process';
import { buildK8sMcpArgs, createK8sMcpDaemonManager } from '../src/k8sMcpDaemon.ts';

function makeFakeChild() {
  const ee = new EventEmitter() as EventEmitter & {
    killed: boolean;
    kill: () => boolean;
    unref: () => void;
    stderr: EventEmitter;
  };
  ee.killed = false;
  ee.stderr = new EventEmitter();
  ee.unref = () => {};
  ee.kill = () => {
    ee.killed = true;
    ee.emit('exit', 0, null);
    return true;
  };
  return ee as unknown as ChildProcess & { killed: boolean };
}

test('createK8sMcpDaemonManager spawns a single persistent HTTP daemon shared across concurrent turns and restarts on access change', async () => {
  const spawned: Array<{ args: string[]; child: ReturnType<typeof makeFakeChild> }> = [];
  let portSeq = 41000;
  let healthReady = false;

  const mgr = createK8sMcpDaemonManager({
    hasCredentials: () => true,
    isTestEnv: () => false,
    allocatePort: async () => ++portSeq,
    spawnFn: ((_cmd: string, args: string[]) => {
      const child = makeFakeChild();
      spawned.push({ args, child });
      setTimeout(() => {
        healthReady = true;
      }, 15);
      return child;
    }) as never,
    checkHealth: async () => healthReady,
    pollIntervalMs: 5,
    startupTimeoutMs: 500,
  });

  // Concurrent requests share a single daemon spawn
  const [c1, c2, c3] = await Promise.all([
    mgr.getServerConfig({ enabled: true, access: 'full' }),
    mgr.getServerConfig({ enabled: true, access: 'full' }),
    mgr.getServerConfig({ enabled: true, access: 'full' }),
  ]);

  assert.equal(spawned.length, 1);
  assert.deepEqual(c1, { type: 'http', url: 'http://127.0.0.1:41001/mcp' });
  assert.deepEqual(c2, c1);
  assert.deepEqual(c3, c1);
  assert.ok(spawned[0].args.includes('--port'));
  assert.ok(spawned[0].args.includes('41001'));
  assert.ok(spawned[0].args.includes('--bind-address'));
  assert.ok(spawned[0].args.includes('127.0.0.1'));

  // Subsequent turn reuses running daemon without spawning
  const c4 = await mgr.getServerConfig({ enabled: true, access: 'full' });
  assert.equal(spawned.length, 1);
  assert.deepEqual(c4, c1);

  // Changing access mode stops old daemon and starts a new one with updated flags
  healthReady = false;
  const cReadonly = await mgr.getServerConfig({ enabled: true, access: 'readonly' });
  assert.equal(spawned.length, 2);
  assert.equal(spawned[0].child.killed, true);
  assert.ok(spawned[1].args.includes('--read-only'));
  assert.deepEqual(cReadonly, { type: 'http', url: 'http://127.0.0.1:41002/mcp' });

  await mgr.stop();
  assert.equal(spawned[1].child.killed, true);
  assert.equal(mgr.isRunning(), false);
});

test('createK8sMcpDaemonManager falls back cleanly to stdio on HTTP startup failure or in test mode', async () => {
  const failingChild = makeFakeChild();
  const mgrFail = createK8sMcpDaemonManager({
    hasCredentials: () => true,
    isTestEnv: () => false,
    allocatePort: async () => 42001,
    spawnFn: (() => failingChild) as never,
    checkHealth: async () => false,
    pollIntervalMs: 5,
    startupTimeoutMs: 30,
    stdioBin: '/usr/local/bin/kubernetes-mcp-server',
  });

  const fallback = await mgrFail.getServerConfig({ enabled: true, access: 'no-destructive', kubeconfigPath: '/tmp/kc' });
  assert.equal(failingChild.killed, true);
  assert.deepEqual(fallback, {
    type: 'stdio',
    command: '/usr/local/bin/kubernetes-mcp-server',
    args: buildK8sMcpArgs('no-destructive', '/tmp/kc'),
  });

  let spawnCalled = false;
  const mgrTest = createK8sMcpDaemonManager({
    hasCredentials: () => true,
    isTestEnv: () => true,
    spawnFn: (() => {
      spawnCalled = true;
      return makeFakeChild();
    }) as never,
    stdioBin: '/usr/local/bin/kubernetes-mcp-server',
  });
  const testCfg = await mgrTest.getServerConfig({ enabled: true, access: 'readonly' });
  assert.equal(spawnCalled, false);
  assert.equal(testCfg?.type, 'stdio');

  const disabledCfg = await mgrTest.getServerConfig({ enabled: false, access: 'full' });
  assert.equal(disabledCfg, null);
});
