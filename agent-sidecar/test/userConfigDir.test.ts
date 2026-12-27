import test from 'node:test';
import assert from 'node:assert/strict';
import type http from 'node:http';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { config } from '../src/config.ts';
import { readLegacyClaudeTranscriptDetailed } from '../src/harness/pi/legacyClaudeReader.ts';
import { buildPiModel } from '../src/harness/pi/models.ts';
import {
  LLM_ROUTER_MAIN_MODEL,
  LLM_ROUTER_SUBAGENT_MODEL,
  escapeProjectDirSlug,
  ensureUserClaudeConfigDir,
  extractRequestUserId,
  getBaseClaudeConfigDir,
  resolveUserClaudeConfigDir,
  resolveUserWorkspacePath,
  sanitizeUserId,
} from '../src/userConfigDir.ts';

test('config defaults are updated to 150 maxTurns, 180s streamStallMs, and 12 maxConcurrentSessions', () => {
  assert.equal(config.maxTurns, 150);
  assert.equal(config.streamStallMs, 180_000);
  assert.equal(config.maxConcurrentSessions, 12);
});

test('sanitizeUserId, ensureUserClaudeConfigDir, and resolveUserWorkspacePath isolate per-user directories cleanly', async () => {
  assert.equal(sanitizeUserId('u-alice'), 'u-alice');
  assert.equal(sanitizeUserId(''), '');
  const safeTraversal = sanitizeUserId('../../etc/passwd');
  assert.match(safeTraversal, /^[a-zA-Z0-9_-]+$/);
  assert.notEqual(sanitizeUserId('alice:ops'), sanitizeUserId('alice_ops'));

  const root = mkdtempSync(join(tmpdir(), 'kubea-user-iso-'));
  try {
    const baseClaude = join(root, 'claude');
    const wsBase = join(root, 'workspaces');
    mkdirSync(join(baseClaude, 'skills', 'alert-triage'), { recursive: true });
    writeFileSync(join(baseClaude, 'skills', 'alert-triage', 'SKILL.md'), '# alert-triage', 'utf8');

    const aliceDir = await ensureUserClaudeConfigDir(baseClaude, 'u-alice');
    assert.equal(aliceDir, join(baseClaude, 'users', 'u-alice'));
    assert.equal(existsSync(join(aliceDir, 'skills', 'alert-triage', 'SKILL.md')), true);
    assert.equal(readFileSync(join(aliceDir, 'skills', 'alert-triage', 'SKILL.md'), 'utf8'), '# alert-triage');
    assert.equal(existsSync(join(aliceDir, 'settings.json')), false);

    // Existing copies of shared skills can still be refreshed without modifying legacy settings.
    const bobDir = resolveUserClaudeConfigDir(baseClaude, 'u-bob');
    mkdirSync(join(bobDir, 'skills'), { recursive: true });
    const priorSettings = '{"autoMemoryEnabled":true,"custom":"keep"}';
    writeFileSync(join(bobDir, 'settings.json'), priorSettings);
    await ensureUserClaudeConfigDir(baseClaude, 'u-bob');
    assert.equal(readFileSync(join(bobDir, 'settings.json'), 'utf8'), priorSettings);
    assert.equal(readFileSync(join(bobDir, 'skills', 'alert-triage', 'SKILL.md'), 'utf8'), '# alert-triage');

    // New workspace resolves under <workspaceBase>/users/<safeUserID>/<workspaceId>
    const newWs = resolveUserWorkspacePath(wsBase, 'ws-1234abcd', 'u-alice');
    assert.equal(newWs, join(wsBase, 'users', 'u-alice', 'ws-1234abcd'));

    // Existing legacy workspace <workspaceBase>/<workspaceId> is rejected by default
    const legacyWsDir = join(wsBase, 'ws-legacy99');
    mkdirSync(legacyWsDir, { recursive: true });
    assert.equal(
      resolveUserWorkspacePath(wsBase, 'ws-legacy99', 'u-alice'),
      join(wsBase, 'users', 'u-alice', 'ws-legacy99'),
    );
    // Only preserved when explicitly opted in with { allowLegacyRoot: true }
    assert.equal(
      resolveUserWorkspacePath(wsBase, 'ws-legacy99', 'u-alice', { allowLegacyRoot: true }),
      legacyWsDir,
    );

    // CR-03: Empty/missing userId fails closed unless allowLegacyRoot === true
    assert.throws(() => resolveUserWorkspacePath(wsBase, 'ws-legacy99'));
    assert.throws(() => resolveUserWorkspacePath(wsBase, 'ws-legacy99', ''));
    assert.throws(() => resolveUserWorkspacePath(wsBase, 'ws-legacy99', '   ', { allowLegacyRoot: false }));
    assert.equal(
      resolveUserWorkspacePath(wsBase, 'ws-legacy99', undefined, { allowLegacyRoot: true }),
      legacyWsDir,
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('Pi uses distinct router sentinel IDs and keeps the direct model ID outside router mode', () => {
  const opts = { usingLlmRouter: true, modelName: 'direct-model', contextWindow: 1000000 };
  const main = buildPiModel({ ...opts, role: 'main' });
  const sub = buildPiModel({ ...opts, role: 'sub' });
  assert.equal(main.id, LLM_ROUTER_MAIN_MODEL);
  assert.equal(sub.id, LLM_ROUTER_SUBAGENT_MODEL);
  assert.notEqual(main.id, sub.id);
  assert.equal(main.contextWindow, opts.contextWindow);
  assert.equal(buildPiModel({ ...opts, role: 'main', usingLlmRouter: false }).id, opts.modelName);
});

test('extractRequestUserId and resolveUserClaudeConfigDir resolve per-user config dirs without creating dirs', () => {
  const mkReq = (hdr?: string) => ({ headers: hdr !== undefined ? { 'x-kubea-user-id': hdr } : {} }) as unknown as http.IncomingMessage;

  assert.equal(extractRequestUserId(mkReq('u-header'), new URL('http://localhost/session/s1/messages?user_id=u-query')), 'u-query');
  assert.equal(extractRequestUserId(mkReq('u-header'), new URL('http://localhost/session/s1/messages?user_id=')), 'u-header');
  assert.equal(extractRequestUserId(mkReq('  '), new URL('http://localhost/session/s1/messages')), undefined);

  const root = mkdtempSync(join(tmpdir(), 'kubea-cfg-ro-'));
  try {
    const baseClaude = join(root, 'claude');
    assert.equal(resolveUserClaudeConfigDir(baseClaude, undefined), baseClaude);
    assert.equal(resolveUserClaudeConfigDir(baseClaude, ''), baseClaude);
    const aliceDir = resolveUserClaudeConfigDir(baseClaude, 'u-alice');
    assert.equal(aliceDir, join(baseClaude, 'users', 'u-alice'));
    assert.equal(existsSync(aliceDir), false, 'resolveUserClaudeConfigDir must be read-only');
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('concurrent legacy transcript and shell reads isolate users without changing the process config directory', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-sdk-hist-'));
  const prevEnv = process.env.CLAUDE_CONFIG_DIR;
  const priorBase = getBaseClaudeConfigDir();
  try {
    const baseClaude = join(root, 'claude');
    const wsBase = join(root, 'workspaces');

    const sid = '11111111-1111-4111-8111-111111111111';
    const userMsgUuid = '22222222-2222-4222-8222-222222222222';
    const aliceCfg = resolveUserClaudeConfigDir(baseClaude, 'u-alice');
    const bobCfg = resolveUserClaudeConfigDir(baseClaude, 'u-bob');
    const charlieCfg = resolveUserClaudeConfigDir(baseClaude, 'u-charlie');
    const aliceWs = resolveUserWorkspacePath(wsBase, 'ws-same', 'u-alice');
    const bobWs = resolveUserWorkspacePath(wsBase, 'ws-same', 'u-bob');

    const writeTranscript = (cfgDir: string, wsDir: string, text: string) => {
      const escaped = escapeProjectDirSlug(wsDir);
      const projDir = join(cfgDir, 'projects', escaped);
      mkdirSync(projDir, { recursive: true });
      writeFileSync(
        join(projDir, `${sid}.jsonl`),
        JSON.stringify({
          type: 'user',
          uuid: userMsgUuid,
          parentUuid: null,
          sessionId: sid,
          message: { role: 'user', content: [{ type: 'text', text }] },
        }) + '\n',
        'utf8',
      );
    };

    writeTranscript(baseClaude, join(wsBase, 'ws-root'), 'root transcript');
    writeTranscript(aliceCfg, aliceWs, 'alice transcript');
    writeTranscript(bobCfg, bobWs, 'bob transcript');

    const opts = { baseClaudeConfigDir: baseClaude, workspaceBase: wsBase };
    const reads = Promise.all([
      readLegacyClaudeTranscriptDetailed(sid, { ...opts, userId: 'u-alice', workspaceCwd: aliceWs }),
      readLegacyClaudeTranscriptDetailed(sid, { ...opts, userId: 'u-bob', workspaceCwd: bobWs }),
      readLegacyClaudeTranscriptDetailed(sid, { ...opts, userId: 'u-charlie' }),
      readLegacyClaudeTranscriptDetailed(sid, { ...opts, allowLegacyRoot: true, workspaceId: 'ws-root' }),
    ]);
    assert.equal(getBaseClaudeConfigDir(), priorBase);
    const [alice, bob, charlie, legacy] = await reads;
    assert.deepEqual([alice.status, bob.status, charlie.status, legacy.status], ['ok', 'ok', 'not_found', 'ok']);
    assert.deepEqual(alice.messages.map(m => m.text), ['alice transcript']);
    assert.deepEqual(bob.messages.map(m => m.text), ['bob transcript']);
    assert.deepEqual(charlie.messages, []);
    assert.equal(existsSync(charlieCfg), false);
    assert.deepEqual(legacy.messages.map(m => m.text), ['root transcript']);
    assert.equal(process.env.CLAUDE_CONFIG_DIR, prevEnv);

    // `!` direct shell history path resolution isolates per user while preserving legacy fallback
    mkdirSync(aliceWs, { recursive: true });
    mkdirSync(bobWs, { recursive: true });
    writeFileSync(join(aliceWs, '.kubea-shell-history.jsonl'), '{"id":"s-a","command":"id -u","rawMessage":"! id -u","output":"alice","exitCode":0,"durationMs":1,"createdAt":"2026-12-09T00:00:00Z"}\n');
    writeFileSync(join(bobWs, '.kubea-shell-history.jsonl'), '{"id":"s-b","command":"whoami","rawMessage":"! whoami","output":"bob","exitCode":0,"durationMs":1,"createdAt":"2026-12-09T00:00:00Z"}\n');
    assert.equal(
      JSON.parse(readFileSync(join(resolveUserWorkspacePath(wsBase, 'ws-same', 'u-alice'), '.kubea-shell-history.jsonl'), 'utf8')).output,
      'alice',
    );
    assert.equal(
      JSON.parse(readFileSync(join(resolveUserWorkspacePath(wsBase, 'ws-same', 'u-bob'), '.kubea-shell-history.jsonl'), 'utf8')).output,
      'bob',
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
