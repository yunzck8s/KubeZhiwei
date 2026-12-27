import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { createHash } from 'node:crypto';
import {
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  statSync,
  symlinkSync,
  utimesSync,
  writeFileSync,
  existsSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import type { BeforeToolCallContext } from '@earendil-works/pi-agent-core';
import {
  SettingsHttpError,
  readSettingsToggles,
  seedSettingsFile,
  writeSettingsToggles,
} from '../src/settingsStore.ts';
import {
  auditIdentityKey,
  computeAuditEventId,
  computeAuditEventIdFromIdentity,
  createPermissionGate,
  findPendingConfirm,
  type PendingApprovedDecision,
  type PendingPiConfirm,
} from '../src/harness/pi/permissionGate.ts';
import { buildPiModel } from '../src/harness/pi/models.ts';
import { createInvocationTracker } from '../src/harness/pi/invocations.ts';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import {
  computeSubagentAuditEventId,
  createSubagentTool,
  type SubagentExecutedToolAudit,
} from '../src/harness/pi/subagentTool.ts';
import {
  createLocalSessionStore,
  createSessionStore,
  entriesToHistoryMessages,
  restoreAgentMessageFromPayload,
  type PiSessionEntry,
} from '../src/harness/pi/sessionStore.ts';
import type { SseEvent } from '../src/harness/types.ts';

const MAX_BODY_BYTES = 4 * 1024 * 1024;

test('a replayed Pi result cannot consume another active invocation with the same raw ID', () => {
  let seq = 0;
  const calls = createInvocationTracker(() => ++seq);
  const active = { id: 'shared' };
  const denied = { id: 'shared' };
  const denyResult = {};
  const ok = {};
  calls.start(active.id);
  calls.prepare(active);
  calls.start(denied.id);
  calls.prepare(denied);
  assert.deepEqual(calls.end(denied.id, denyResult), { seq: 2, executed: false });
  assert.equal(calls.end(denied.id, denyResult), undefined);
  calls.executed(active, ok);
  assert.deepEqual(calls.end(active.id, ok), { seq: 1, executed: true });
  calls.start('shared');
  assert.equal(calls.end(active.id, ok), undefined);
  assert.deepEqual(calls.end('shared', {}), { seq: 3, executed: false });
});

test('a settings owner paused beyond the old lease stays exclusive; process death releases the guard', { timeout: 35000 }, async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-guard-'));
  const file = join(root, 'settings.json');
  const moduleUrl = new URL('../src/settingsStore.ts', import.meta.url).href;
  const pauseBeforeRename = async (version: number) => {
    const script = `
      import fs from 'node:fs/promises';
      import { syncBuiltinESMExports } from 'node:module';
      import { once } from 'node:events';
      const rename = fs.rename;
      fs.rename = async (...args) => {
        process.stdout.write("ready");
        await once(process.stdin, 'data');
        process.stdin.pause();
        await rename(...args);
      };
      syncBuiltinESMExports();
      const { writeSettingsToggles } = await import(${JSON.stringify(moduleUrl)});
      await writeSettingsToggles(${JSON.stringify(root)}, true, true, ${version});
    `;
    const child = spawn(process.execPath, ['--experimental-strip-types', '--input-type=module', '-e', script]);
    const closed = once(child, 'close');
    const [ready] = await Promise.race([once(child.stdout, 'data'), closed]);
    assert.equal(String(ready), 'ready');
    return { child, closed };
  };
  const delay = (ms: number) => new Promise(resolve => setTimeout(resolve, ms));
  try {
    const first = await pauseBeforeRename(1);
    try {
      await delay(10500);
      const next = writeSettingsToggles(root, false, false, 2);
      await delay(250);
      assert.equal(existsSync(file), false, 'a paused writer must not lose its lock');
      first.child.stdin.end('resume');
      assert.equal((await first.closed)[0], 0);
      assert.equal((await next).settings_version, 2);
      assert.equal(JSON.parse(readFileSync(file, 'utf8'))._kubea_settings_version, 2);
    } finally {
      if (first.child.exitCode === null) first.child.kill();
      await first.closed;
    }
    const lost = await pauseBeforeRename(3);
    lost.child.kill();
    await lost.closed;
    const recovered = await writeSettingsToggles(root, false, false, 4);
    assert.equal(recovered.settings_version, 4);
    assert.equal(JSON.parse(readFileSync(file, 'utf8'))._kubea_settings_version, 4);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('local JSONL measures the full UTF-8 batch, including a repaired separator, before opening for write', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-limit-'));
  try {
    const local = createLocalSessionStore(root);
    const sid = 'pi:limit';
    const userDir = join(root, 'users', 'u1');
    mkdirSync(userDir, { recursive: true });
    const path = join(userDir, 'limit.jsonl');
    const a = makeEntry(sid, 'u1', 1, 'first');
    const b = makeEntry(sid, 'u1', 2, '汉字');
    const extra = makeEntry(sid, 'u1', 3, 'overflow');
    const room = MAX_BODY_BYTES - Buffer.byteLength(JSON.stringify(a) + '\n' + JSON.stringify(b) + '\n');
    const prefix = JSON.stringify(a) + ' '.repeat(room);
    for (const suffix of ['', '\n', '\n{"broken']) {
      writeFileSync(path, prefix + suffix);
      await assert.rejects(local.appendEntries(sid, 'u1', [b, extra]), /exceeded/);
      assert.equal(readFileSync(path, 'utf8'), prefix + suffix);
      assert.equal(await local.appendEntries(sid, 'u1', [b]), 1);
      assert.equal(statSync(path).size, MAX_BODY_BYTES);
      const read = await createLocalSessionStore(root).listEntriesDetailed!(sid, 'u1');
      assert.equal(read.status, 'ok');
      assert.deepEqual(read.entries.map(e => e.entry_id), ['e1', 'e2']);
    }
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('parallel repeated raw IDs retain execution result, duration and turn identity on readback', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-parallel-'));
  try {
    const local = createLocalSessionStore(root);
    const audits: Record<string, unknown>[] = [];
    const finishes: number[] = [];
    const name = 'mcp__kubea__get_events';
    let step = 0;
    let sessionId = '';
    const harness = createPiHarness({
      sessionStore: local,
      mcpBridge: {
        prepareTurn: async () => ({
          kubeaToolCount: 1, k8sToolCount: 0, close: async () => {},
          tools: [{
            name, label: 'get_events', description: 'events',
            parameters: { type: 'object', properties: { s: { type: 'number' } } } as never,
            execute: async (_id: string, { s }: { s: number }) => {
              if (s === 1) await new Promise(r => setTimeout(r, 65));
              finishes.push(s);
              if (s === 2) throw new Error('second failed');
              return { content: [{ type: 'text', text: 'ok' }], details: undefined };
            },
          }],
        }),
        clearCache: () => {}, cachedEntryCount: () => 0,
      },
      resolveK8sMcp: async () => null,
      postAudit: (_sid, fields) => audits.push(fields),
      streamFnFactory: () => () => makeFakeStream(makeMockAssistantMsg(step++ === 0
        ? [1, 2].map(s => ({ type: 'toolCall' as const, id: 'same', name, arguments: { s } }))
        : [{ type: 'text', text: 'done' }])),
    });
    await harness.runTurn({
      session_id: 'sess-parallel', turn_id: 'turn-parallel', user_id: 'u1',
      message: 'check', permission_mode: 'auto',
      execution_scope: { is_super_admin: true, allowed_mcp_tools: [name] },
      credentials: { api_protocol: 'anthropic-messages', model: 'claude-sonnet-4-5', base_url: 'http://mock.invalid', api_key: 'k' },
    }, e => {
      if (e.event === 'init') sessionId = String(e.data.sdk_session_id);
    }, new AbortController().signal);
    assert.deepEqual(finishes, [2, 1]);
    assert.equal(audits.length, 2);
    assert.notEqual(audits[0].audit_event_id, audits[1].audit_event_id);
    assert.deepEqual(audits.map(a => [a.tool_input, a.is_error]), [[{ s: 2 }, true], [{ s: 1 }, false]]);
    assert.ok(Number(audits[1].duration_ms) >= 50);
    const stored = await local.listEntries(sessionId, 'u1');
    const history = entriesToHistoryMessages(stored);
    assert.ok(history.length >= 3);
    assert.ok(history.every(m => m.turn_id === 'turn-parallel'));
    for (const e of stored) {
      assert.equal('_kubea_turn_id' in (restoreAgentMessageFromPayload(e.payload) as object), false);
    }
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

function makeCtx(id: string, name: string, args: Record<string, unknown>): BeforeToolCallContext {
  return { toolCall: { type: 'toolCall', id, name, arguments: args }, args } as unknown as BeforeToolCallContext;
}

function makeMockAssistantMsg(content: AssistantMessage['content']): AssistantMessage {
  const hasToolUse = content.some((b) => b.type === 'toolCall');
  return {
    role: 'assistant',
    content,
    api: 'anthropic-messages',
    provider: 'anthropic',
    model: 'claude-sonnet-4-5',
    usage: {
      input: 10,
      output: 5,
      cacheRead: 0,
      cacheWrite: 0,
      totalTokens: 15,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    stopReason: hasToolUse ? 'toolUse' : 'stop',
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

function makeEntry(sessionId: string, userId: string, seq: number, text: string): PiSessionEntry {
  return {
    session_id: sessionId,
    user_id: userId,
    entry_id: `e${seq}`,
    parent_id: seq === 1 ? '' : `e${seq - 1}`,
    seq,
    entry_type: 'message',
    payload: { role: 'user', content: text },
    created_at: new Date().toISOString(),
  };
}

// =====================================================================
// R3-H-03: settingsStore serialization, same-version semantics, lockfile
// =====================================================================

test('R3-H-03: concurrent writeSettingsToggles serialize cleanly so v2 always wins; same-version idempotent 200 vs conflict 409', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-r4-settings-'));
  try {
    const dir = join(root, 'claude');
    mkdirSync(dir, { recursive: true });
    const file = join(dir, 'settings.json');
    writeFileSync(
      file,
      JSON.stringify({ custom: 'keep', autoMemoryEnabled: true, autoDreamEnabled: true, _kubea_settings_version: 0 }),
      'utf8',
    );

    // 1. Concurrent v1 (true, true) vs v2 (false, false) -> v2 always wins regardless of arrival order
    const outcomes = await Promise.allSettled([
      writeSettingsToggles(dir, true, true, 1),
      writeSettingsToggles(dir, false, false, 2),
    ]);
    // v2 MUST succeed; v1 either finished first (fulfilled) or ran second (rejected 409)
    assert.equal(outcomes[1].status, 'fulfilled');
    if (outcomes[0].status === 'rejected') {
      assert.ok(outcomes[0].reason instanceof SettingsHttpError);
      assert.equal(outcomes[0].reason.status, 409);
    }
    const after = JSON.parse(readFileSync(file, 'utf8')) as Record<string, unknown>;
    assert.equal(after._kubea_settings_version, 2);
    assert.equal(after.autoMemoryEnabled, false);
    assert.equal(after.autoDreamEnabled, false);
    assert.equal(after.custom, 'keep');
    assert.equal(existsSync(join(dir, '.settings.json.lock')), false);

    // 2. Same-version idempotent 200 WITHOUT rewriting file
    const beforeMtime = statSync(file).mtimeMs;
    const beforeRaw = readFileSync(file, 'utf8');
    await new Promise((r) => setTimeout(r, 25));
    const idem = await writeSettingsToggles(dir, false, false, 2);
    assert.equal(idem.settings_version, 2);
    assert.equal(idem.auto_memory_enabled, false);
    assert.equal(idem.auto_dream_enabled, false);
    assert.equal(statSync(file).mtimeMs, beforeMtime, 'idempotent same-version write must not rewrite file');
    assert.equal(readFileSync(file, 'utf8'), beforeRaw);

    // 3. Same-version partial toggle matching on-disk state -> idempotent 200
    const idemPartial = await writeSettingsToggles(dir, false, undefined, 2);
    assert.equal(idemPartial.settings_version, 2);
    assert.equal(statSync(file).mtimeMs, beforeMtime);

    // 4. Same-version content conflict -> 409 without altering file
    await assert.rejects(
      writeSettingsToggles(dir, true, false, 2),
      (err: unknown) => err instanceof SettingsHttpError && err.status === 409,
    );
    await assert.rejects(
      writeSettingsToggles(dir, undefined, true, 2),
      (err: unknown) => err instanceof SettingsHttpError && err.status === 409,
    );
    assert.equal(readFileSync(file, 'utf8'), beforeRaw);

    // 5. Unversioned PUT once versioned -> 409
    await assert.rejects(
      writeSettingsToggles(dir, true, true, undefined),
      (err: unknown) => err instanceof SettingsHttpError && err.status === 409,
    );

    // 6. On-disk regression behind in-process watermark (fileVersion < memVersion) -> 409
    writeFileSync(
      file,
      JSON.stringify({ autoMemoryEnabled: true, autoDreamEnabled: true, _kubea_settings_version: 1 }),
      'utf8',
    );
    await assert.rejects(
      writeSettingsToggles(dir, true, true, 2),
      (err: unknown) => err instanceof SettingsHttpError && err.status === 409,
    );
    await assert.rejects(
      writeSettingsToggles(dir, true, true, 3),
      (err: unknown) => err instanceof SettingsHttpError && err.status === 409,
    );

    // 7. Deleting file after watermark is set -> 409 (fileVersion -1 < memVersion 2)
    rmSync(file, { force: true });
    await assert.rejects(
      writeSettingsToggles(dir, true, true, 2),
      (err: unknown) => err instanceof SettingsHttpError && err.status === 409,
    );

    // 8. Corrupt JSON -> 422, symlink escape -> 500
    const dir2 = join(root, 'claude2');
    mkdirSync(dir2, { recursive: true });
    writeFileSync(join(dir2, 'settings.json'), '{bad', 'utf8');
    await assert.rejects(
      writeSettingsToggles(dir2, false, false, 1),
      (err: unknown) => err instanceof SettingsHttpError && err.status === 422,
    );
    await assert.rejects(
      readSettingsToggles(join(dir2, 'settings.json')),
      (err: unknown) => err instanceof SettingsHttpError && err.status === 422,
    );

    const dir3 = join(root, 'claude3');
    const outside = join(root, 'outside');
    mkdirSync(dir3, { recursive: true });
    mkdirSync(outside, { recursive: true });
    const symSettings = join(dir3, 'settings.json');
    if (process.platform === 'win32') {
      symlinkSync(outside, symSettings, 'junction');
    } else {
      const outsideFile = join(outside, 'settings.json');
      writeFileSync(outsideFile, '{}', 'utf8');
      symlinkSync(outsideFile, symSettings);
    }
    await assert.rejects(
      writeSettingsToggles(dir3, false, false, 1),
      (err: unknown) => err instanceof SettingsHttpError && err.status === 500,
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('R3-H-03: stale lockfile (>10s) cleanup, seedSettingsFile lock safety, and 2-process lockfile contention', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-r4-lock-'));
  try {
    const dir = join(root, 'claude');
    mkdirSync(dir, { recursive: true });
    const file = join(dir, 'settings.json');
    const lockFile = join(dir, '.settings.json.lock');

    // 1. Stale lockfile (>10s) is cleaned up and write succeeds
    writeFileSync(lockFile, 'stale-owner', 'utf8');
    const staleDate = new Date(Date.now() - 15_000);
    utimesSync(lockFile, staleDate, staleDate);
    const seeded = await writeSettingsToggles(dir, false, true, 1);
    assert.equal(seeded.settings_version, 1);
    assert.equal(seeded.auto_memory_enabled, false);
    assert.equal(seeded.auto_dream_enabled, true);
    assert.equal(existsSync(lockFile), false);

    // 2. seedSettingsFile preserves existing versioned keys and adds missing defaults
    await seedSettingsFile(dir);
    const afterSeed = JSON.parse(readFileSync(file, 'utf8')) as Record<string, unknown>;
    assert.equal(afterSeed._kubea_settings_version, 1);
    assert.equal(afterSeed.autoMemoryEnabled, false);
    assert.equal(afterSeed.autoDreamEnabled, true);
    assert.ok(typeof afterSeed.autoMemoryDirectory === 'string');
    assert.equal(existsSync(lockFile), false);

    // 3. Cross-process advisory lockfile contention (2 real child processes racing)
    const dirProc = join(root, 'proc');
    mkdirSync(dirProc, { recursive: true });
    writeFileSync(
      join(dirProc, 'settings.json'),
      JSON.stringify({ seed: 'yes', autoMemoryEnabled: true, autoDreamEnabled: true, _kubea_settings_version: 0 }),
      'utf8',
    );
    const moduleUrl = new URL('../src/settingsStore.ts', import.meta.url).href;
    const runChild = (version: number, mem: boolean, dream: boolean, delayMs: number) =>
      new Promise<{ code: number | null; stderr: string; stdout: string }>((resolve) => {
        const script = [
          `import { writeSettingsToggles } from ${JSON.stringify(moduleUrl)};`,
          `if (${delayMs} > 0) await new Promise(r => setTimeout(r, ${delayMs}));`,
          `try {`,
          `  const res = await writeSettingsToggles(${JSON.stringify(dirProc)}, ${mem}, ${dream}, ${version});`,
          `  console.log(JSON.stringify({ ok: true, res }));`,
          `} catch (err) {`,
          `  console.log(JSON.stringify({ ok: false, status: err?.status, msg: String(err) }));`,
          `}`,
        ].join('\n');
        const child = spawn(
          process.execPath,
          ['--experimental-strip-types', '--input-type=module', '-e', script],
          { stdio: ['ignore', 'pipe', 'pipe'] },
        );
        let stdout = '';
        let stderr = '';
        child.stdout.on('data', (c) => (stdout += c.toString()));
        child.stderr.on('data', (c) => (stderr += c.toString()));
        child.on('close', (code) => resolve({ code, stdout, stderr }));
      });

    const [c1, c2] = await Promise.all([
      runChild(1, true, false, 0),
      runChild(2, false, false, 0),
    ]);
    assert.equal(c1.code, 0, c1.stderr);
    assert.equal(c2.code, 0, c2.stderr);
    const r2 = JSON.parse(c2.stdout.trim()) as { ok: boolean };
    assert.equal(r2.ok, true);
    const r1 = JSON.parse(c1.stdout.trim()) as { ok: boolean; status?: number };
    if (!r1.ok) assert.equal(r1.status, 409);

    const finalObj = JSON.parse(readFileSync(join(dirProc, 'settings.json'), 'utf8')) as Record<string, unknown>;
    assert.equal(finalObj.seed, 'yes');
    assert.equal(finalObj._kubea_settings_version, 2);
    assert.equal(finalObj.autoMemoryEnabled, false);
    assert.equal(finalObj.autoDreamEnabled, false);
    assert.equal(existsSync(join(dirProc, '.settings.json.lock')), false);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

// =====================================================================
// R3-H-05: Unambiguous AuditCallIdentity & canonical JSON tuple keys
// =====================================================================

test('R3-H-05: main Agent("a/b") vs subagent(parent="a", raw="b"), separators, literal #2, re-execution vs redelivery', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'kubea-r4-audit-'));
  try {
    // 1. Canonical formula parity between computeAuditEventId, computeSubagentAuditEventId, and raw SHA-256
    const expected =
      'evt_' +
      createHash('sha256')
        .update(JSON.stringify(['sess', 'turn-1', 'subagent', 'a', 'b', 1]), 'utf8')
        .digest('hex')
        .slice(0, 48);
    assert.equal(expected.length, 52);
    assert.equal(computeAuditEventId('sess', 'turn-1', 'a', 'b'), expected);
    assert.equal(computeSubagentAuditEventId('sess', 'turn-1', 'a', 'b', 1), expected);
    assert.equal(
      computeAuditEventIdFromIdentity({
        sessionId: 'sess',
        turnId: 'turn-1',
        role: 'subagent',
        parentToolUseId: 'a',
        rawToolCallId: 'b',
        invocationSeq: 1,
      }),
      expected,
    );

    // Zero collision across '/', '|', literal '#2', cross-parent splits
    const distinctIds = new Set([
      computeAuditEventId('sess', 'turn-1', null, 'a/b', { role: 'main', invocationSeq: 1 }),
      computeAuditEventId('sess', 'turn-1', 'a', 'b', { role: 'subagent', invocationSeq: 1 }),
      computeAuditEventId('sess', 'turn-1', 'a/b', 'c', { role: 'subagent', invocationSeq: 1 }),
      computeAuditEventId('sess', 'turn-1', 'a', 'b/c', { role: 'subagent', invocationSeq: 1 }),
      computeAuditEventId('sess', 'turn-1', null, 'a|b', { role: 'main', invocationSeq: 1 }),
      computeAuditEventId('sess', 'turn-1', 'a|b', 'c', { role: 'subagent', invocationSeq: 1 }),
      computeAuditEventId('sess', 'turn-1', 'a', 'b|c', { role: 'subagent', invocationSeq: 1 }),
      computeAuditEventId('sess', 'turn-1', 'a', 'b#2', { role: 'subagent', invocationSeq: 1 }),
      computeAuditEventId('sess', 'turn-1', 'a', 'b', { role: 'subagent', invocationSeq: 2 }),
      computeAuditEventId('sess', 'turn-2', null, 'a/b', { role: 'main', invocationSeq: 1 }),
    ]);
    assert.equal(distinctIds.size, 10);

    // 2. Astra's exact repro: main Agent("a/b") staged, subagent (parent="a", raw="b") finishes FIRST
    const audits: Array<Record<string, unknown>> = [];
    const pendingConfirms = new Map<string, PendingPiConfirm>();
    const confirmedInputs = new Map<string, Record<string, unknown>>();
    const auditedToolCallIds = new Set<string>();
    const pendingApprovedDecisions = new Map<string, PendingApprovedDecision>();

    const gate = createPermissionGate({
      sessionId: 'sess',
      turnId: 'turn-1',
      sdkSessionId: 'pi:r4',
      requestedPermissionMode: 'auto',
      scope: { is_super_admin: true, allow_platform_shell: true },
      workspaceCwd: join(dir, 'ws'),
      claudeConfigDir: join(dir, 'claude'),
      allowedAgents: { 'k8s-inspector': {} },
      confirmTimeoutMs: 5000,
      alwaysAllowTools: new Set(),
      pendingConfirms,
      confirmedInputs,
      auditedToolCallIds,
      pendingApprovedDecisions,
      emit: () => {},
      postAudit: (fields) => audits.push(fields),
    });

    const mainKey = auditIdentityKey({ role: 'main', parentToolUseId: null, rawToolCallId: 'a/b', invocationSeq: 1 });
    assert.equal(
      await gate.beforeToolCall(makeCtx('a/b', 'Agent', { subagent_type: 'k8s-inspector', prompt: 'go' })),
      undefined,
    );
    assert.equal(pendingApprovedDecisions.has(mainKey), true);

    // Subagent (parent="a", raw="b") finishes FIRST with 34ms
    gate.finalizeExecutedCall('b', 'mcp__kubea__get_events', { ns: 'default' }, {
      parentToolUseId: 'a',
      role: 'subagent',
      invocationSeq: 1,
      isError: false,
      durationMs: 34,
    });
    // Main Agent("a/b") MUST remain staged untouched!
    assert.equal(pendingApprovedDecisions.has(mainKey), true);

    // Duplicate delivery of the same subagent seq=1 -> deduplicated!
    gate.finalizeExecutedCall('b', 'mcp__kubea__get_events', { ns: 'default' }, {
      parentToolUseId: 'a',
      role: 'subagent',
      invocationSeq: 1,
      isError: true,
      durationMs: 999,
    });

    // Main Agent("a/b") finishes SECOND with 466ms
    gate.finalizeExecutedCall('a/b', 'Agent', { subagent_type: 'k8s-inspector', prompt: 'go' }, {
      role: 'main',
      isError: false,
      durationMs: 466,
    });

    // Duplicate delivery of main tool_execution_end -> deduplicated!
    gate.finalizeExecutedCall('a/b', 'Agent', {}, {
      role: 'main',
      isError: true,
      durationMs: 777,
    });

    assert.equal(audits.length, 2);
    assert.equal(audits[0].tool_name, 'mcp__kubea__get_events');
    assert.equal(audits[0].parent_tool_use_id, 'a');
    assert.equal(audits[0].duration_ms, 34);
    assert.equal(audits[0].is_error, false);
    assert.equal(audits[1].tool_name, 'Agent');
    assert.equal(audits[1].parent_tool_use_id, undefined);
    assert.equal(audits[1].duration_ms, 466);
    assert.equal(audits[1].is_error, false);
    assert.notEqual(audits[0].audit_event_id, audits[1].audit_event_id);

    // Canonical map keys verified directly
    assert.equal(auditedToolCallIds.has(mainKey), true);
    assert.equal(
      auditedToolCallIds.has(auditIdentityKey({ role: 'subagent', parentToolUseId: 'a', rawToolCallId: 'b', invocationSeq: 1 })),
      true,
    );

    // 3. Re-execution of same main toolCallId allocates seq=2 (distinct from seq=1)
    assert.equal(await gate.beforeToolCall(makeCtx('a/b', 'Read', { file_path: 'x.txt' })), undefined);
    gate.finalizeExecutedCall('a/b', 'Read', { file_path: 'x.txt' }, { isError: false, durationMs: 0 });
    assert.equal(audits.length, 3);
    assert.equal(audits[2].tool_name, 'Read');
    assert.equal(audits[2].duration_ms, 0);
    assert.notEqual(audits[2].audit_event_id, audits[1].audit_event_id);
    assert.equal(
      auditedToolCallIds.has(auditIdentityKey({ role: 'main', parentToolUseId: null, rawToolCallId: 'a/b', invocationSeq: 2 })),
      true,
    );

    // 4. pendingConfirms & confirmedInputs strictly keyed by canonical JSON tuple
    const pConfirm = gate.beforeToolCall(makeCtx('a|b', 'mcp__kubea__k8s_delete_pod', { pod: 'p1' }));
    const confirmKey = auditIdentityKey({ role: 'main', parentToolUseId: null, rawToolCallId: 'a|b', invocationSeq: 1 });
    assert.equal(pendingConfirms.has(confirmKey), true);
    assert.equal(pendingConfirms.has('a|b'), false);
    findPendingConfirm(pendingConfirms, 'a|b')!.settle('allow');
    assert.equal(await pConfirm, undefined);
    assert.equal(confirmedInputs.has(confirmKey), true);
    assert.equal(confirmedInputs.has('a|b'), false);
    assert.deepEqual(gate.takeConfirmedInput('a|b'), { pod: 'p1' });
    gate.finalizeExecutedCall('a|b', 'mcp__kubea__k8s_delete_pod', { pod: 'p1' }, { isError: false, durationMs: 11 });
    assert.equal(audits.length, 4);

    // 5. Subagent tool emits unmodified rawToolCallId even for literal '#2' and multi-turn reuse
    let step = 0;
    const subAudits: SubagentExecutedToolAudit[] = [];
    const subTool = createSubagentTool({
      specs: {
        'k8s-inspector': {
          name: 'k8s-inspector',
          description: 'inspect',
          systemPrompt: 'sys',
          maxTurns: 4,
          tools: ['mcp__kubea__get_events'],
        },
      },
      subModel: buildPiModel({ apiProtocol: 'anthropic-messages', modelName: 'haiku', usingLlmRouter: false, role: 'sub' }),
      streamFn: () => {
        step++;
        if (step === 1) {
          return makeFakeStream(makeMockAssistantMsg([
            { type: 'toolCall', id: 'b', name: 'mcp__kubea__get_events', arguments: { s: 1 } },
          ]));
        }
        if (step === 2) {
          return makeFakeStream(makeMockAssistantMsg([
            { type: 'toolCall', id: 'b', name: 'mcp__kubea__get_events', arguments: { s: 2 } },
          ]));
        }
        if (step === 3) {
          return makeFakeStream(makeMockAssistantMsg([
            { type: 'toolCall', id: 'b#2', name: 'mcp__kubea__get_events', arguments: { s: 3 } },
          ]));
        }
        return makeFakeStream(makeMockAssistantMsg([{ type: 'text', text: 'done' }]));
      },
      thinkingLevel: 'off',
      modelLabel: 'haiku',
      sessionId: 'sess-sub',
      turnId: 'turn-sub',
      allTools: [{
        name: 'mcp__kubea__get_events',
        label: 'get_events',
        description: 'events',
        parameters: { type: 'object', properties: {} } as never,
        execute: async () => ({ content: [{ type: 'text', text: 'ok' }], details: undefined }),
      }],
      emit: () => {},
      onExecutedTool: (a) => subAudits.push(a),
    });
    await subTool.execute('a', { subagent_type: 'k8s-inspector', prompt: 'run' });
    assert.equal(subAudits.length, 3);
    assert.equal(subAudits[0].rawToolCallId, 'b');
    assert.equal(subAudits[0].invocationSeq, 1);
    assert.equal(subAudits[1].rawToolCallId, 'b');
    assert.equal(subAudits[1].invocationSeq, 2);
    assert.equal(subAudits[2].rawToolCallId, 'b#2');
    assert.equal(subAudits[2].invocationSeq, 1);
    assert.equal(new Set(subAudits.map((a) => a.auditEventId)).size, 3);
    // A second parent execution can legally reuse both parent and child IDs.
    step = 0;
    await subTool.execute('a', { subagent_type: 'k8s-inspector', prompt: 'repeat' });
    assert.deepEqual(subAudits.slice(3).map(a => a.invocationSeq), [3, 4, 2]);
    assert.equal(new Set(subAudits.map(a => a.auditEventId)).size, 6);

    // 6. Full piHarness integration: no activeSubagentAuditEventId side-channel, main & sub both audited accurately
    const harnessAudits: Array<Record<string, unknown>> = [];
    let mainStep = 0;
    let subStep = 0;
    const harness = createPiHarness({
      sessionStore: createLocalSessionStore(join(dir, 'pi-sessions')),
      mcpBridge: {
        prepareTurn: async () => ({
          kubeaToolCount: 1,
          k8sToolCount: 0,
          close: async () => {},
          tools: [{
            name: 'mcp__kubea__get_events',
            label: 'get_events',
            description: 'events',
            parameters: { type: 'object', properties: {} } as never,
            execute: async () => ({ content: [{ type: 'text', text: 'ev-ok' }], details: undefined }),
          }],
        }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
      },
      resolveK8sMcp: async () => null,
      postAudit: (_sid, fields) => harnessAudits.push(fields),
      streamFnFactory: ({ role }) => () => {
        if (role === 'main') {
          mainStep++;
          if (mainStep === 1) {
            return makeFakeStream(makeMockAssistantMsg([
              { type: 'toolCall', id: 'a/b', name: 'Agent', arguments: { subagent_type: 'k8s-inspector', prompt: 'check' } },
            ]));
          }
          return makeFakeStream(makeMockAssistantMsg([{ type: 'text', text: 'all done' }]));
        }
        subStep++;
        if (subStep === 1) {
          return makeFakeStream(makeMockAssistantMsg([
            { type: 'toolCall', id: 'b', name: 'mcp__kubea__get_events', arguments: {} },
          ]));
        }
        return makeFakeStream(makeMockAssistantMsg([{ type: 'text', text: 'sub done' }]));
      },
    });
    const events: SseEvent[] = [];
    await harness.runTurn(
      {
        session_id: 'sess-h',
        turn_id: 'turn-h',
        user_id: 'u1',
        message: 'check',
        permission_mode: 'auto',
        execution_scope: {
          is_super_admin: true,
          allow_platform_shell: false,
          allowed_mcp_tools: ['mcp__kubea__get_events'],
        },
        credentials: { api_protocol: 'anthropic-messages', model: 'claude-sonnet-4-5', base_url: 'http://mock.invalid', api_key: 'k' },
      },
      (e) => events.push(e),
      new AbortController().signal,
    );
    assert.ok(events.some((e) => e.event === 'done'));
    assert.equal(harnessAudits.length, 2);
    const subAudit = harnessAudits.find((a) => a.tool_name === 'mcp__kubea__get_events');
    const mainAudit = harnessAudits.find((a) => a.tool_name === 'Agent');
    assert.ok(subAudit);
    assert.ok(mainAudit);
    assert.equal(subAudit.parent_tool_use_id, 'a/b');
    assert.equal(mainAudit.parent_tool_use_id, undefined);
    assert.notEqual(subAudit.audit_event_id, mainAudit.audit_event_id);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// =====================================================================
// R3-H-06: Torn trailing JSONL repair before append & hybrid blocking
// =====================================================================

test('R3-H-06: appendEntries repairs torn trailing lines, handles missing newline, rejects mid-file corrupt & over-limit, and hybrid blocks migration', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-r4-jsonl-'));
  try {
    const baseDir = join(root, 'pi');
    const userDir = join(baseDir, 'users', 'u1');
    mkdirSync(userDir, { recursive: true });
    const local = createLocalSessionStore(baseDir);

    // 1. Astra's exact repro: A + torn tail (no \n) -> append B, C -> read back A, B, C, status: 'ok'
    const s1 = 'pi:torn-tail';
    const eA = makeEntry(s1, 'u1', 1, 'A');
    const eB = makeEntry(s1, 'u1', 2, 'B');
    const eC = makeEntry(s1, 'u1', 3, 'C');
    writeFileSync(join(userDir, 'torn-tail.jsonl'), `${JSON.stringify(eA)}\n{"broken_tail`, 'utf8');
    const preRead = await local.listEntriesDetailed!(s1, 'u1');
    assert.equal(preRead.status, 'ok');
    assert.equal(preRead.recoveredTrailingLine, true);
    assert.equal(await local.appendEntries(s1, 'u1', [eB, eC]), 2);
    const postRead = await local.listEntriesDetailed!(s1, 'u1');
    assert.equal(postRead.status, 'ok');
    assert.equal(postRead.recoveredTrailingLine, undefined);
    assert.deepEqual(postRead.entries.map((e) => e.entry_id), ['e1', 'e2', 'e3']);

    // 2. Corrupt trailing line WITH trailing \n -> truncated & append succeeds
    const s1b = 'pi:torn-nl';
    writeFileSync(
      join(userDir, 'torn-nl.jsonl'),
      `${JSON.stringify(makeEntry(s1b, 'u1', 1, 'A'))}\n{"broken_tail\n`,
      'utf8',
    );
    assert.equal(await local.appendEntries(s1b, 'u1', [makeEntry(s1b, 'u1', 2, 'B')]), 1);
    const post1b = await local.listEntriesDetailed!(s1b, 'u1');
    assert.equal(post1b.status, 'ok');
    assert.deepEqual(post1b.entries.map((e) => e.entry_id), ['e1', 'e2']);

    // 3. Valid last line WITHOUT trailing \n (with multi-byte UTF-8) -> prepend '\n', both valid
    const s2 = 'pi:no-nl';
    writeFileSync(
      join(userDir, 'no-nl.jsonl'),
      JSON.stringify(makeEntry(s2, 'u1', 1, '中文内容A')),
      'utf8',
    );
    assert.equal(await local.appendEntries(s2, 'u1', [makeEntry(s2, 'u1', 2, '中文内容B')]), 1);
    const post2 = await local.listEntriesDetailed!(s2, 'u1');
    assert.equal(post2.status, 'ok');
    assert.deepEqual(
      post2.entries.map((e) => (e.payload as { content: string }).content),
      ['中文内容A', '中文内容B'],
    );

    // 4. Sole corrupt line -> truncate to 0 & append B -> read back [B], status: 'ok'
    const s3 = 'pi:sole-corrupt';
    writeFileSync(join(userDir, 'sole-corrupt.jsonl'), '{"only_broken', 'utf8');
    assert.equal(await local.appendEntries(s3, 'u1', [makeEntry(s3, 'u1', 1, 'B')]), 1);
    const post3 = await local.listEntriesDetailed!(s3, 'u1');
    assert.equal(post3.status, 'ok');
    assert.deepEqual(post3.entries.map((e) => e.entry_id), ['e1']);

    // 5. Mid-file corrupt line -> append throws and file remains unmodified
    const s4 = 'pi:mid-corrupt';
    const midContent = `${JSON.stringify(makeEntry(s4, 'u1', 1, 'A'))}\n{corrupt_mid\n${JSON.stringify(makeEntry(s4, 'u1', 2, 'B'))}\n`;
    const midFile = join(userDir, 'mid-corrupt.jsonl');
    writeFileSync(midFile, midContent, 'utf8');
    await assert.rejects(local.appendEntries(s4, 'u1', [makeEntry(s4, 'u1', 3, 'C')]), /corrupt/i);
    assert.equal(readFileSync(midFile, 'utf8'), midContent);

    // 6. Two corrupt trailing lines -> treated as mid-file corrupt, append throws
    const s5 = 'pi:two-corrupt';
    const twoContent = `${JSON.stringify(makeEntry(s5, 'u1', 1, 'A'))}\n{bad1\n{bad2`;
    const twoFile = join(userDir, 'two-corrupt.jsonl');
    writeFileSync(twoFile, twoContent, 'utf8');
    await assert.rejects(local.appendEntries(s5, 'u1', [makeEntry(s5, 'u1', 2, 'B')]), /corrupt/i);
    assert.equal(readFileSync(twoFile, 'utf8'), twoContent);

    // 7. Over-limit (> MAX_BODY_BYTES) -> append throws
    const s6 = 'pi:over-limit';
    const overFile = join(userDir, 'over-limit.jsonl');
    const hugePayload = 'x'.repeat(MAX_BODY_BYTES + 128);
    writeFileSync(overFile, hugePayload, 'utf8');
    await assert.rejects(local.appendEntries(s6, 'u1', [makeEntry(s6, 'u1', 1, 'B')]), /exceeded/i);

    // 8. Hybrid createSessionStore blocks remote.appendEntries migration on corrupt & truncated
    let postCount = 0;
    const hybrid = createSessionStore({
      mode: 'remote',
      baseDir,
      bffUrl: 'http://mock.invalid',
      sidecarToken: 'tok',
      fetchFn: async (_url, init) => {
        if (init?.method === 'POST') {
          postCount++;
          const body = JSON.parse(String(init.body)) as { entries: PiSessionEntry[] };
          return Response.json({ data: { count: body.entries.length } });
        }
        return Response.json({ data: { entries: [] } });
      },
    });

    const dMid = await hybrid.listEntriesDetailed!(s4, 'u1');
    assert.equal(dMid.status, 'corrupt');
    assert.equal(postCount, 0);
    await assert.rejects(hybrid.listEntries(s4, 'u1'), /malformed|corrupt/i);
    assert.equal(postCount, 0);

    const dOver = await hybrid.listEntriesDetailed!(s6, 'u1');
    assert.equal(dOver.status, 'truncated');
    assert.equal(postCount, 0);
    await assert.rejects(hybrid.listEntries(s6, 'u1'), /exceeded|truncated|limit/i);
    assert.equal(postCount, 0);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
