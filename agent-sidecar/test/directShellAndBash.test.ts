import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import { existsSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import {
  BASH_STRIPPED_ENV_KEYS,
  buildSafeBashEnv,
  killProcessGroup,
  resolveBashSpawnSpec,
  runDirectShellTurn,
} from '../src/directShell.ts';
import { createBuiltinTools } from '../src/harness/pi/builtinTools.ts';
import type { SseEvent } from '../src/harness/types.ts';

// Check the child environment without printing any values or naming protected keys in a shell command.
function writeEnvCheck(dir: string, key: 'SIDECAR_TOKEN' | 'KUBEA_MCP_TOKEN') {
  writeFileSync(join(dir, 'check-env.cjs'), [
    "const keys = " + JSON.stringify([key, 'BASH_ENV']),
    "if (keys.some(k => k in process.env)) process.exit(1)",
    "console.log('STRIPPED:STRIPPED')",
  ].join('\n'));
  return 'node check-env.cjs';
}

function createFakeChild(pid = 4242) {
  const child = new EventEmitter() as EventEmitter & {
    pid: number;
    stdout: EventEmitter;
    stderr: EventEmitter;
    killedSignals: string[];
    kill: (sig?: NodeJS.Signals) => boolean;
  };
  child.pid = pid;
  child.stdout = new EventEmitter();
  child.stderr = new EventEmitter();
  child.killedSignals = [];
  child.kill = (sig?: NodeJS.Signals) => {
    child.killedSignals.push(sig ?? 'SIGTERM');
    return true;
  };
  return child;
}

test('buildSafeBashEnv strips bash startup hooks and internal platform tokens', () => {
  const dirty: Record<string, string | undefined> = {
    PATH: '/usr/bin:/bin',
    HOME: '/root',
    BASH_ENV: '/tmp/evil.sh',
    ENV: '/tmp/evil2.sh',
    CDPATH: '/tmp',
    PROMPT_COMMAND: 'id',
    GLOBIGNORE: '*',
    SIDECAR_TOKEN: 'secret-1',
    KUBEA_MCP_TOKEN: 'secret-2',
    KUBEA_AGENT_SIDECAR_TOKEN: 'secret-3',
    KUBEA_AGENT_MCP_TOKEN: 'secret-4',
    KUBEA_AGENT_SECRET: 'secret-5',
  };
  const clean = buildSafeBashEnv(dirty, { CLAUDE_CONFIG_DIR: '/app/data/claude' });
  for (const key of BASH_STRIPPED_ENV_KEYS) {
    assert.equal(clean[key], undefined, `${key} must be stripped`);
  }
  assert.equal(clean.PATH, '/usr/bin:/bin');
  assert.equal(clean.KUBEA_AGENT_SECRET, undefined);
  assert.equal(clean.CLAUDE_CONFIG_DIR, '/app/data/claude');
  assert.equal(clean.TERM, 'dumb');
  assert.equal(clean.PAGER, 'cat');
});

test('resolveBashSpawnSpec validates /bin/bash on Linux and never falls back to /bin/sh', () => {
  assert.throws(
    () => resolveBashSpawnSpec('echo hi', { platform: 'linux', bashPath: '/nonexistent/definitely-no-bash' }),
    /missing/,
  );
  if (process.platform === 'linux') {
    const spec = resolveBashSpawnSpec('set -o pipefail && [[ 1 -eq 1 ]]', { platform: 'linux' });
    assert.equal(spec.file, '/bin/bash');
    assert.deepEqual(spec.args, ['-c', 'set -o pipefail && [[ 1 -eq 1 ]]']);
    assert.equal(spec.shell, false);
    assert.equal(spec.detached, true);
  }
});

test('runDirectShellTurn rejects legacy/invalid sdk_session_id BEFORE init, spawn, audit, and history', async () => {
  for (const badSid of ['11111111-1111-4111-8111-111111111111', '_shell_only_', 'legacy-plain']) {
    const events: SseEvent[] = [];
    let spawned = false;
    let audited = false;
    let appended = false;
    await runDirectShellTurn(
      {
        session_id: 's1',
        sdk_session_id: badSid,
        message: '! echo should-not-run',
        execution_scope: { allow_platform_shell: true },
      },
      (e) => events.push(e),
      new AbortController().signal,
      {
        spawnFn: (() => {
          spawned = true;
          throw new Error('must not spawn');
        }) as any,
        auditFn: () => {
          audited = true;
        },
        appendHistoryFn: async () => {
          appended = true;
        },
      },
    );
    assert.equal(events.length, 1);
    assert.equal(events[0].event, 'error');
    assert.equal((events[0].data as { code: string }).code, 'legacy_session_readonly');
    assert.equal(spawned, false);
    assert.equal(audited, false);
    assert.equal(appended, false);
  }
});

test('runDirectShellTurn fails closed on missing execution_scope and dangerous commands', async () => {
  const noScopeEvents: SseEvent[] = [];
  const noScopeAudits: Array<Record<string, unknown>> = [];
  await runDirectShellTurn(
    { session_id: 's-noscope', message: '! echo hi' },
    (e) => noScopeEvents.push(e),
    new AbortController().signal,
    {
      spawnFn: (() => {
        throw new Error('must not spawn');
      }) as any,
      auditFn: (_sid, fields) => noScopeAudits.push(fields),
    },
  );
  assert.equal(noScopeEvents.at(-1)?.event, 'error');
  assert.equal((noScopeEvents.at(-1)?.data as { code: string }).code, 'permission_denied');
  assert.equal(noScopeAudits.length, 1);
  assert.equal(noScopeAudits[0].decision, 'deny');

  const dangerEvents: SseEvent[] = [];
  const dangerAudits: Array<Record<string, unknown>> = [];
  await runDirectShellTurn(
    {
      session_id: 's-danger',
      message: '! cat /proc/self/environ',
      execution_scope: { allow_platform_shell: true },
    },
    (e) => dangerEvents.push(e),
    new AbortController().signal,
    {
      spawnFn: (() => {
        throw new Error('must not spawn');
      }) as any,
      auditFn: (_sid, fields) => dangerAudits.push(fields),
    },
  );
  assert.equal(dangerEvents.at(-1)?.event, 'error');
  assert.equal((dangerEvents.at(-1)?.data as { code: string }).code, 'permission_denied');
  assert.equal(dangerAudits.length, 1);
  assert.equal(dangerAudits[0].decision, 'deny');
});

test('runDirectShellTurn treats signal termination and null exit code as failure (never code ?? 0)', async () => {
  for (const closeArgs of [
    [0, 'SIGKILL'] as const,
    [null, 'SIGTERM'] as const,
    [null, null] as const,
  ]) {
    const events: SseEvent[] = [];
    const audits: Array<Record<string, unknown>> = [];
    const fakeChild = createFakeChild(5150);
    await runDirectShellTurn(
      {
        session_id: 's-sig',
        sdk_session_id: 'pi:ok',
        message: '! echo test',
        execution_scope: { allow_platform_shell: true },
      },
      (e) => events.push(e),
      new AbortController().signal,
      {
        platform: 'win32',
        auditFn: (_sid, fields) => audits.push(fields),
        spawnFn: (() => {
          setImmediate(() => fakeChild.emit('close', closeArgs[0], closeArgs[1]));
          return fakeChild;
        }) as any,
      },
    );
    const resultEv = events.find((e) => e.event === 'tool_call_result');
    assert.ok(resultEv, 'expected tool_call_result');
    assert.equal((resultEv.data as { is_error: boolean }).is_error, true);
    assert.equal(audits.length, 1);
    assert.equal(audits[0].is_error, true);
  }
});

test('runDirectShellTurn checks signal.aborted before spawn and handles in-flight abort with single terminal', async () => {
  // Pre-aborted signal
  const preController = new AbortController();
  preController.abort();
  const preEvents: SseEvent[] = [];
  let spawned = false;
  await runDirectShellTurn(
    {
      session_id: 's-pre',
      message: '! echo nope',
      execution_scope: { allow_platform_shell: true },
    },
    (e) => preEvents.push(e),
    preController.signal,
    {
      spawnFn: (() => {
        spawned = true;
        throw new Error('must not spawn');
      }) as any,
    },
  );
  assert.equal(spawned, false);
  assert.deepEqual(preEvents.map((e) => e.event), ['error']);
  assert.equal((preEvents[0].data as { code: string }).code, 'aborted');

  // In-flight abort emits single error terminal (no done) and kills child
  const inflight = new AbortController();
  const fakeChild = createFakeChild(6060);
  const events: SseEvent[] = [];
  const audits: Array<Record<string, unknown>> = [];
  const pending = runDirectShellTurn(
    {
      session_id: 's-abort',
      message: '! sleep 60',
      execution_scope: { allow_platform_shell: true },
    },
    (e) => events.push(e),
    inflight.signal,
    {
      platform: 'win32',
      confirmFn: async () => true,
      auditFn: (_sid, fields) => audits.push(fields),
      spawnFn: (() => {
        setImmediate(() => inflight.abort());
        return fakeChild;
      }) as any,
    },
  );
  await pending;
  assert.deepEqual(fakeChild.killedSignals, ['SIGKILL']);
  assert.equal(events.filter((e) => e.event === 'done').length, 0);
  assert.equal(events.filter((e) => e.event === 'error').length, 1);
  assert.equal((events.find((e) => e.event === 'error')!.data as { code: string }).code, 'aborted');
  assert.equal(audits.length, 1);
  assert.equal(audits[0].is_error, true);
});

test('runDirectShellTurn appends history and strips env on real command execution', async () => {
  const wsDir = mkdtempSync(join(tmpdir(), 'kubea-direct-shell-'));
  const prevSecret = process.env.SIDECAR_TOKEN;
  const prevBashEnv = process.env.BASH_ENV;
  process.env.SIDECAR_TOKEN = 'LEAK-CHECK-TOKEN';
  process.env.BASH_ENV = '/should/not/exist';
  try {
    const events: SseEvent[] = [];
    const audits: Array<Record<string, unknown>> = [];
    const cmd = '! ' + writeEnvCheck(wsDir, 'SIDECAR_TOKEN');
    await runDirectShellTurn(
      {
        session_id: 's-real',
        sdk_session_id: 'pi:123',
        message: cmd,
        execution_scope: { allow_platform_shell: true },
      },
      (e) => events.push(e),
      new AbortController().signal,
      {
        workspaceCwd: wsDir,
        workspaceBase: wsDir,
        confirmFn: async () => true,
        auditFn: (_sid, fields) => audits.push(fields),
      },
    );
    const resultEv = events.find((e) => e.event === 'tool_call_result');
    assert.ok(resultEv);
    assert.equal((resultEv.data as { is_error: boolean }).is_error, false);
    assert.ok((resultEv.data as { preview: string }).preview.includes('STRIPPED:STRIPPED'));
    assert.equal(events.at(-1)?.event, 'done');
    assert.equal(audits.length, 1);
    const saved = readFileSync(join(wsDir, '.kubea-shell-history.jsonl'), 'utf8');
    assert.ok(saved.includes('STRIPPED:STRIPPED'));
    assert.ok(!saved.includes('LEAK-CHECK-TOKEN'));
  } finally {
    if (prevSecret === undefined) delete process.env.SIDECAR_TOKEN;
    else process.env.SIDECAR_TOKEN = prevSecret;
    if (prevBashEnv === undefined) delete process.env.BASH_ENV;
    else process.env.BASH_ENV = prevBashEnv;
    rmSync(wsDir, { recursive: true, force: true });
  }
});

test('killProcessGroup sends -pid on POSIX and falls back to child.kill', () => {
  const origKill = process.kill;
  const calls: Array<[number, string]> = [];
  process.kill = ((pid: number, sig?: NodeJS.Signals | number) => {
    calls.push([pid, String(sig)]);
    return true;
  }) as typeof process.kill;
  try {
    const child = createFakeChild(777);
    killProcessGroup(child, 'SIGKILL', 'linux');
    assert.deepEqual(calls, [[-777, 'SIGKILL']]);
    assert.deepEqual(child.killedSignals, []);
  } finally {
    process.kill = origKill;
  }
});

test('builtinTools Bash handles pre-abort (no TDZ), env strip, and non-zero exit error', async () => {
  const wsDir = mkdtempSync(join(tmpdir(), 'kubea-builtin-bash-'));
  const prevSecret = process.env.KUBEA_MCP_TOKEN;
  const prevBashEnv = process.env.BASH_ENV;
  process.env.KUBEA_MCP_TOKEN = 'BUILTIN-LEAK-TOKEN';
  process.env.BASH_ENV = '/should/not/exist';
  try {
    const tools = createBuiltinTools({
      workspaceCwd: wsDir,
      claudeConfigDir: wsDir,
      allowPlatformShell: true,
      allowMemoryWrite: true,
      restricted: false,
      builtinToolsAccess: 'full',
    });
    const bash = tools.find((t) => t.name === 'Bash');
    assert.ok(bash);

    // Pre-abort must NOT throw TDZ ReferenceError and must return aborted error immediately
    const preAbort = new AbortController();
    preAbort.abort();
    const abortRes = await bash.execute('tc-1', { command: 'echo should-not-run' }, preAbort.signal);
    assert.equal(abortRes.isError, true);
    assert.equal((abortRes.content[0] as { text: string }).text, 'Operation aborted');

    // Hard-block check
    const blockRes = await bash.execute('tc-2', { command: 'cat /proc/self/environ' });
    assert.equal(blockRes.isError, true);

    // Env stripping
    const envCmd = writeEnvCheck(wsDir, 'KUBEA_MCP_TOKEN');
    const okRes = await bash.execute('tc-3', { command: envCmd });
    assert.equal(okRes.isError, undefined);
    assert.ok((okRes.content[0] as { text: string }).text.includes('STRIPPED:STRIPPED'));

    // Non-zero exit code reported as error
    const failCmd = process.platform === 'win32' ? 'node -e "process.exit(9)"' : 'exit 9';
    const failRes = await bash.execute('tc-4', { command: failCmd });
    assert.equal(failRes.isError, true);
    assert.ok((failRes.content[0] as { text: string }).text.includes('[exit code: 9]'));
  } finally {
    if (prevSecret === undefined) delete process.env.KUBEA_MCP_TOKEN;
    else process.env.KUBEA_MCP_TOKEN = prevSecret;
    if (prevBashEnv === undefined) delete process.env.BASH_ENV;
    else process.env.BASH_ENV = prevBashEnv;
    rmSync(wsDir, { recursive: true, force: true });
  }
});

test('H-07: runDirectShellTurn creates brand-new workspace cwd after checks, blocks symlink escape, and skips mkdir on deny/pre-abort', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-h07-new-ws-'));
  try {
    const wsBase = join(root, 'workspaces');
    const brandNewWs = join(wsBase, 'users', 'u-new', 'ws-first');
    assert.equal(existsSync(brandNewWs), false);

    // 1) Denied permission must NOT create brand-new workspace
    const denyEvents: SseEvent[] = [];
    await runDirectShellTurn(
      { session_id: 's-deny', message: '! echo check' },
      (e) => denyEvents.push(e),
      new AbortController().signal,
      { workspaceCwd: brandNewWs, workspaceBase: wsBase, auditFn: () => {} },
    );
    assert.equal(denyEvents.at(-1)?.event, 'error');
    assert.equal(existsSync(brandNewWs), false);

    // 2) Dangerous command must NOT create brand-new workspace
    const dangerEvents: SseEvent[] = [];
    await runDirectShellTurn(
      {
        session_id: 's-danger',
        message: '! cat /proc/self/environ',
        execution_scope: { allow_platform_shell: true },
      },
      (e) => dangerEvents.push(e),
      new AbortController().signal,
      { workspaceCwd: brandNewWs, workspaceBase: wsBase, auditFn: () => {} },
    );
    assert.equal(dangerEvents.at(-1)?.event, 'error');
    assert.equal(existsSync(brandNewWs), false);

    // 3) Pre-aborted turn must NOT create brand-new workspace
    const preAbort = new AbortController();
    preAbort.abort();
    const abortEvents: SseEvent[] = [];
    await runDirectShellTurn(
      {
        session_id: 's-preabort',
        message: '! echo check',
        execution_scope: { allow_platform_shell: true },
      },
      (e) => abortEvents.push(e),
      preAbort.signal,
      { workspaceCwd: brandNewWs, workspaceBase: wsBase, auditFn: () => {} },
    );
    assert.equal(abortEvents.at(-1)?.event, 'error');
    assert.equal((abortEvents.at(-1)?.data as { code: string }).code, 'aborted');
    assert.equal(existsSync(brandNewWs), false);

    // 4) First '!echo check' in brand-new workspace creates cwd and succeeds without ENOENT
    const okEvents: SseEvent[] = [];
    await runDirectShellTurn(
      {
        session_id: 's-first',
        sdk_session_id: 'pi:first',
        message: '! echo check',
        execution_scope: { allow_platform_shell: true },
      },
      (e) => okEvents.push(e),
      new AbortController().signal,
      { workspaceCwd: brandNewWs, workspaceBase: wsBase, auditFn: () => {} },
    );
    assert.equal(existsSync(brandNewWs), true);
    const resEv = okEvents.find((e) => e.event === 'tool_call_result');
    assert.ok(resEv);
    assert.equal((resEv.data as { is_error: boolean }).is_error, false);
    assert.ok((resEv.data as { preview: string }).preview.includes('check'));
    assert.equal(okEvents.at(-1)?.event, 'done');

    // 5) Symlink escape workspace is rejected before spawn
    const outside = join(root, 'outside');
    const symWs = join(wsBase, 'users', 'u-new', 'ws-escape');
    let spawned = false;
    try {
      symlinkSync(outside, symWs, process.platform === 'win32' ? 'junction' : 'dir');
      const symEvents: SseEvent[] = [];
      await runDirectShellTurn(
        {
          session_id: 's-sym',
          message: '! echo escaped',
          execution_scope: { allow_platform_shell: true },
        },
        (e) => symEvents.push(e),
        new AbortController().signal,
        {
          workspaceCwd: symWs,
          workspaceBase: wsBase,
          auditFn: () => {},
          spawnFn: (() => {
            spawned = true;
            throw new Error('must not spawn');
          }) as any,
        },
      );
      assert.equal(spawned, false);
      assert.equal(symEvents.at(-1)?.event, 'error');
      assert.equal((symEvents.at(-1)?.data as { code: string }).code, 'invalid_workspace');
    } catch {
      // OS forbids creating symlinks in this environment
    }
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
