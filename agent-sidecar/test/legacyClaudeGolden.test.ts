import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import {
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { test } from 'node:test';
import {
  appendShellHistory,
  readShellHistoryDetailed,
} from '../src/harness/historyFormat.ts';
import {
  readLegacyClaudeTranscript,
  readLegacyClaudeTranscriptDetailed,
  reconstructClaudeTranscriptDag,
} from '../src/harness/pi/legacyClaudeReader.ts';
import {
  escapeProjectDirSlug,
  resolveUserClaudeConfigDir,
  resolveUserWorkspacePath,
} from '../src/userConfigDir.ts';

interface GoldenCase {
  name: string;
  session_id: string;
  input_lines: Array<Record<string, unknown>>;
  expected_sdk_messages: Array<{
    type: string;
    uuid: string;
    session_id: string;
    message: unknown;
    parent_tool_use_id: string | null;
    parent_agent_id: string | null;
    timestamp: string;
  }>;
}

interface GoldenFixture {
  schema_version: number;
  sdk_package: string;
  sdk_version: string;
  cases_sha256: string;
  cases: GoldenCase[];
}

function trySymlink(target: string, path: string, type: 'file' | 'dir' | 'junction'): boolean {
  try {
    symlinkSync(target, path, process.platform === 'win32' && type === 'dir' ? 'junction' : type);
    return true;
  } catch {
    return false;
  }
}

test('golden fixture matches real @anthropic-ai/claude-agent-sdk@0.3.234 output and SHA-256', () => {
  const fixturePath = join(import.meta.dirname, 'fixtures', 'legacy-claude-golden.json');
  const fixture = JSON.parse(readFileSync(fixturePath, 'utf8')) as GoldenFixture;

  assert.equal(fixture.sdk_package, '@anthropic-ai/claude-agent-sdk');
  assert.equal(fixture.sdk_version, '0.3.234');
  const actualSha = createHash('sha256').update(JSON.stringify(fixture.cases), 'utf8').digest('hex');
  assert.equal(actualSha, fixture.cases_sha256);

  for (const c of fixture.cases) {
    const actual = reconstructClaudeTranscriptDag(c.input_lines as any);
    const normalized = actual.map((m) => ({
      type: m.type,
      uuid: m.uuid,
      session_id: m.sessionId ?? c.session_id,
      message: m.message,
      parent_tool_use_id: m.parent_tool_use_id ?? null,
      parent_agent_id: null,
      timestamp: m.timestamp,
    }));
    assert.deepEqual(
      normalized,
      c.expected_sdk_messages,
      `Full-object DAG mismatch for golden case "${c.name}"`,
    );
  }
});

test('reconstructClaudeTranscriptDag supports snake_case compact_metadata preserved_messages and preserved_segment', () => {
  const pmResult = reconstructClaudeTranscriptDag([
    { type: 'user', uuid: 'u0', parentUuid: null, message: { role: 'user', content: 'anchor' } },
    { type: 'assistant', uuid: 'drop', parentUuid: 'u0', message: { id: 'm0', role: 'assistant', content: 'drop' } },
    { type: 'user', uuid: 'keep1', parentUuid: 'drop', message: { role: 'user', content: 'keep1' } },
    { type: 'assistant', uuid: 'keep2', parentUuid: 'keep1', message: { id: 'm1', role: 'assistant', content: 'keep2' } },
    {
      type: 'system',
      subtype: 'compact_boundary',
      uuid: 'cb',
      parentUuid: 'keep2',
      compact_metadata: { preserved_messages: { anchor_uuid: 'u0', uuids: ['keep1', 'keep2'] } },
    },
    { type: 'user', uuid: 'after', parentUuid: 'u0', message: { role: 'user', content: 'after' } },
  ]);
  assert.deepEqual(pmResult.map((m) => m.uuid), ['u0', 'keep1', 'keep2', 'after']);

  const psResult = reconstructClaudeTranscriptDag([
    { type: 'user', uuid: 's0', parentUuid: null, message: { role: 'user', content: 'anchor' } },
    { type: 'assistant', uuid: 'sd', parentUuid: 's0', message: { id: 'ms0', role: 'assistant', content: 'drop' } },
    { type: 'user', uuid: 'sh', parentUuid: 'sd', message: { role: 'user', content: 'head' } },
    { type: 'assistant', uuid: 'st', parentUuid: 'sh', message: { id: 'ms1', role: 'assistant', content: 'tail' } },
    {
      type: 'system',
      subtype: 'compact_boundary',
      uuid: 'scb',
      parentUuid: 'st',
      compact_metadata: { preserved_segment: { anchor_uuid: 's0', head_uuid: 'sh', tail_uuid: 'st' } },
    },
    { type: 'user', uuid: 'sn', parentUuid: 's0', message: { role: 'user', content: 'next' } },
  ]);
  assert.deepEqual(psResult.map((m) => m.uuid), ['s0', 'sh', 'st', 'sn']);
});

test('escapeProjectDirSlug matches SDK 200-char hash truncation', () => {
  const longPath = '/app/data/workspaces/' + 'very-long-segment-'.repeat(20);
  const slug = escapeProjectDirSlug(longPath);
  assert.ok(slug.length > 200);
  assert.ok(slug.slice(0, 200).match(/^[a-zA-Z0-9-]+$/));
  assert.match(slug.slice(200), /^-[a-z0-9]+$/);
});

test('legacyClaudeReader enforces four-user isolation, exact legacy slug, and non-symlink confinement', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-c1-iso-'));
  const origEnv = process.env.CLAUDE_CONFIG_DIR;
  process.env.CLAUDE_CONFIG_DIR = '/sentinel/unchanged';
  try {
    const baseClaude = join(root, 'claude');
    const wsBase = join(root, 'workspaces');
    const sid = '11111111-1111-4111-8111-111111111111';
    const aliceCfg = resolveUserClaudeConfigDir(baseClaude, 'u-alice');
    const bobCfg = resolveUserClaudeConfigDir(baseClaude, 'u-bob');
    const aliceWs = resolveUserWorkspacePath(wsBase, 'ws-same', 'u-alice');
    const bobWs = resolveUserWorkspacePath(wsBase, 'ws-same', 'u-bob');
    const rootLegacyWs = join(resolve(wsBase), 'ws-root');

    const writeRecord = (cfgDir: string, wsDir: string, text: string) => {
      const projDir = join(cfgDir, 'projects', escapeProjectDirSlug(wsDir));
      mkdirSync(projDir, { recursive: true });
      writeFileSync(
        join(projDir, `${sid}.jsonl`),
        JSON.stringify({
          type: 'user',
          uuid: 'u1',
          parentUuid: null,
          sessionId: sid,
          message: { role: 'user', content: [{ type: 'text', text }] },
        }) + '\n',
        'utf8',
      );
    };

    writeRecord(baseClaude, rootLegacyWs, 'root transcript');
    writeRecord(aliceCfg, aliceWs, 'alice transcript');
    writeRecord(bobCfg, bobWs, 'bob transcript');

    // Alice and Bob each see ONLY their own transcript
    const aliceRes = await readLegacyClaudeTranscriptDetailed(sid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-alice',
      workspaceCwd: aliceWs,
      workspaceBase: wsBase,
    });
    assert.equal(aliceRes.status, 'ok');
    assert.equal(aliceRes.messages.length, 1);
    assert.equal(aliceRes.messages[0].text, 'alice transcript');

    const bobRes = await readLegacyClaudeTranscriptDetailed(sid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-bob',
      workspaceCwd: bobWs,
      workspaceBase: wsBase,
    });
    assert.equal(bobRes.status, 'ok');
    assert.equal(bobRes.messages.length, 1);
    assert.equal(bobRes.messages[0].text, 'bob transcript');

    // Charlie gets ZERO data (never falls back to root!)
    const charlieRes = await readLegacyClaudeTranscriptDetailed(sid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-charlie',
      workspaceBase: wsBase,
    });
    assert.equal(charlieRes.status, 'not_found');
    assert.deepEqual(charlieRes.messages, []);

    // Missing userId without allowLegacyRoot is forbidden with zero data
    const noOwnerRes = await readLegacyClaudeTranscriptDetailed(sid, {
      baseClaudeConfigDir: baseClaude,
      workspaceBase: wsBase,
    });
    assert.equal(noOwnerRes.status, 'forbidden');
    assert.deepEqual(noOwnerRes.messages, []);

    // allowLegacyRoot === true with WRONG workspaceId MUST NOT wildcard-scan root
    const wrongWsRes = await readLegacyClaudeTranscriptDetailed(sid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-charlie',
      workspaceId: 'ws-other',
      workspaceBase: wsBase,
      allowLegacyRoot: true,
    });
    assert.equal(wrongWsRes.status, 'not_found');
    assert.deepEqual(wrongWsRes.messages, []);

    // allowLegacyRoot === true without valid workspaceId/workspaceBase is forbidden
    const badMetaRes = await readLegacyClaudeTranscriptDetailed(sid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-charlie',
      workspaceId: '../escape',
      workspaceBase: wsBase,
      allowLegacyRoot: true,
    });
    assert.equal(badMetaRes.status, 'forbidden');
    assert.deepEqual(badMetaRes.messages, []);

    // allowLegacyRoot === true with EXACT legacy workspaceId reads root record
    const legacyOkRes = await readLegacyClaudeTranscriptDetailed(sid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-root-owner',
      workspaceId: 'ws-root',
      workspaceBase: wsBase,
      allowLegacyRoot: true,
    });
    assert.equal(legacyOkRes.status, 'ok');
    assert.equal(legacyOkRes.messages[0].text, 'root transcript');

    // Ambiguous duplicate matches inside same user directory are rejected
    const dupUserDir = resolveUserClaudeConfigDir(baseClaude, 'u-dup');
    mkdirSync(join(dupUserDir, 'projects', 'proj-1'), { recursive: true });
    mkdirSync(join(dupUserDir, 'projects', 'proj-2'), { recursive: true });
    const dupLine = JSON.stringify({
      type: 'user',
      uuid: 'u1',
      parentUuid: null,
      message: { role: 'user', content: [{ type: 'text', text: 'dup' }] },
    }) + '\n';
    writeFileSync(join(dupUserDir, 'projects', 'proj-1', `${sid}.jsonl`), dupLine, 'utf8');
    writeFileSync(join(dupUserDir, 'projects', 'proj-2', `${sid}.jsonl`), dupLine, 'utf8');
    const dupRes = await readLegacyClaudeTranscriptDetailed(sid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-dup',
    });
    assert.equal(dupRes.status, 'forbidden');
    assert.deepEqual(dupRes.messages, []);

    // Passing invalid sessionId traversal is forbidden
    const travRes = await readLegacyClaudeTranscriptDetailed('../secret', {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-alice',
    });
    assert.equal(travRes.status, 'forbidden');
    assert.deepEqual(travRes.messages, []);

    // Passing resolved userDir as baseClaudeConfigDir will NOT double-join users/u-alice/users/u-alice
    const doubleJoinRes = await readLegacyClaudeTranscript(sid, {
      baseClaudeConfigDir: aliceCfg,
      userId: 'u-alice',
    });
    assert.deepEqual(doubleJoinRes, []);

    // resolveUserWorkspacePath disables legacy fallback when allowLegacyRoot: false
    const legacyWsDir = join(wsBase, 'ws-legacy-only');
    mkdirSync(legacyWsDir, { recursive: true });
    assert.equal(
      resolveUserWorkspacePath(wsBase, 'ws-legacy-only', 'u-alice', { allowLegacyRoot: false }),
      join(resolve(wsBase), 'users', 'u-alice', 'ws-legacy-only'),
    );
    assert.throws(() => resolveUserWorkspacePath(wsBase, '../evil', 'u-alice'));

    assert.equal(process.env.CLAUDE_CONFIG_DIR, '/sentinel/unchanged');
  } finally {
    if (origEnv === undefined) delete process.env.CLAUDE_CONFIG_DIR;
    else process.env.CLAUDE_CONFIG_DIR = origEnv;
    rmSync(root, { recursive: true, force: true });
  }
});

test('legacyClaudeReader distinguishes truncated and corrupt transcripts and blocks symlink escapes', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-c1-edge-'));
  try {
    const baseClaude = join(root, 'claude');
    const userDir = resolveUserClaudeConfigDir(baseClaude, 'u-edge');
    const projDir = join(userDir, 'projects', 'proj-edge');
    mkdirSync(projDir, { recursive: true });

    // Corrupt tail line still returns valid message with status 'corrupt'
    const corruptSid = '22222222-2222-4222-8222-222222222222';
    writeFileSync(
      join(projDir, `${corruptSid}.jsonl`),
      [
        JSON.stringify({ type: 'user', uuid: 'u1', parentUuid: null, message: { role: 'user', content: 'valid msg' } }),
        '{broken json tail',
      ].join('\n') + '\n',
      'utf8',
    );
    const corruptRes = await readLegacyClaudeTranscriptDetailed(corruptSid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-edge',
    });
    assert.equal(corruptRes.status, 'corrupt');
    assert.equal(corruptRes.corruptLines, 1);
    assert.equal(corruptRes.messages.length, 1);
    assert.equal(corruptRes.messages[0].text, 'valid msg');

    // Oversized transcript returns status 'truncated' with truncated: true
    const bigSid = '33333333-3333-4333-8333-333333333333';
    const bigLines = [
      JSON.stringify({ type: 'user', uuid: 'u1', parentUuid: null, message: { role: 'user', content: 'first ' + 'x'.repeat(200) } }),
      JSON.stringify({ type: 'assistant', uuid: 'a1', parentUuid: 'u1', message: { id: 'm1', role: 'assistant', content: 'second ' + 'y'.repeat(500) } }),
    ].join('\n') + '\n';
    writeFileSync(join(projDir, `${bigSid}.jsonl`), bigLines, 'utf8');
    const truncRes = await readLegacyClaudeTranscriptDetailed(bigSid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-edge',
      maxBytes: 350,
    });
    assert.equal(truncRes.status, 'truncated');
    assert.equal(truncRes.truncated, true);
    assert.equal(truncRes.messages.length, 1);

    // Symlink escape on transcript file & shell history (skipped only if OS forbids symlinks)
    const outsideFile = join(root, 'outside.jsonl');
    writeFileSync(outsideFile, '{"type":"user","uuid":"x","parentUuid":null,"message":{"role":"user","content":"SECRET"}}\n', 'utf8');
    const symSid = '44444444-4444-4444-8444-444444444444';
    if (trySymlink(outsideFile, join(projDir, `${symSid}.jsonl`), 'file')) {
      const symRes = await readLegacyClaudeTranscriptDetailed(symSid, {
        baseClaudeConfigDir: baseClaude,
        userId: 'u-edge',
      });
      assert.equal(symRes.status, 'forbidden');
      assert.deepEqual(symRes.messages, []);
    }

    const wsDir = join(root, 'ws-sym');
    mkdirSync(wsDir, { recursive: true });
    const outsideHist = join(root, 'outside-hist.jsonl');
    writeFileSync(outsideHist, '{"id":"s1","command":"id","rawMessage":"! id","output":"root","exitCode":0,"durationMs":1,"createdAt":"2026-12-20T00:00:00Z"}\n', 'utf8');
    if (trySymlink(outsideHist, join(wsDir, '.kubea-shell-history.jsonl'), 'file')) {
      const histRead = await readShellHistoryDetailed(wsDir);
      assert.equal(histRead.status, 'forbidden');
      const shellOnly = await readLegacyClaudeTranscriptDetailed('_shell_only_', {
        baseClaudeConfigDir: baseClaude,
        userId: 'u-edge',
        workspaceCwd: wsDir,
      });
      assert.equal(shellOnly.status, 'forbidden');
      assert.deepEqual(shellOnly.messages, []);
      await assert.rejects(() =>
        appendShellHistory(wsDir, {
          id: 's2',
          command: 'echo hi',
          rawMessage: '! echo hi',
          output: 'hi',
          exitCode: 0,
          durationMs: 1,
          createdAt: new Date().toISOString(),
        }),
      );
    }

    // Valid appendShellHistory + _shell_only_ readback
    const cleanWs = join(root, 'ws-clean');
    await appendShellHistory(
      cleanWs,
      {
        id: 'sh-ok',
        command: 'echo clean',
        rawMessage: '! echo clean',
        output: 'clean',
        exitCode: 0,
        durationMs: 2,
        createdAt: new Date().toISOString(),
      },
      { workspaceBase: root },
    );
    const cleanShellRes = await readLegacyClaudeTranscriptDetailed('_shell_only_', {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-edge',
      workspaceCwd: cleanWs,
      workspaceBase: root,
    });
    assert.equal(cleanShellRes.status, 'ok');
    assert.ok(cleanShellRes.messages.some((m) => m.text.includes('echo clean')));

    // When main transcript is ok (exact workspace slug match), shell history truncation & corruption propagate to top-level status
    const okSid = '55555555-5555-4555-8555-555555555555';
    const wsTruncShell = join(root, 'ws-trunc-shell');
    mkdirSync(wsTruncShell, { recursive: true });
    const truncProjDir = join(userDir, 'projects', escapeProjectDirSlug(wsTruncShell));
    mkdirSync(truncProjDir, { recursive: true });
    writeFileSync(
      join(truncProjDir, `${okSid}.jsonl`),
      JSON.stringify({ type: 'user', uuid: 'u1', parentUuid: null, message: { role: 'user', content: 'ok main' } }) + '\n',
      'utf8',
    );
    writeFileSync(
      join(wsTruncShell, '.kubea-shell-history.jsonl'),
      [
        JSON.stringify({ id: 'sh-1', command: 'echo 1', rawMessage: '! echo 1', output: 'a'.repeat(180), exitCode: 0, durationMs: 1, createdAt: '2026-12-20T00:00:00Z' }),
        JSON.stringify({ id: 'sh-2', command: 'echo 2', rawMessage: '! echo 2', output: 'b'.repeat(250), exitCode: 0, durationMs: 1, createdAt: '2026-12-20T00:00:01Z' }),
      ].join('\n') + '\n',
      'utf8',
    );
    const mainOkShellTrunc = await readLegacyClaudeTranscriptDetailed(okSid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-edge',
      workspaceCwd: wsTruncShell,
      workspaceBase: root,
      maxBytes: 350,
    });
    assert.equal(mainOkShellTrunc.status, 'truncated');
    assert.equal(mainOkShellTrunc.truncated, true);
    assert.ok(mainOkShellTrunc.messages.some((m) => m.text === 'ok main'));

    const wsCorruptShell = join(root, 'ws-corrupt-shell');
    mkdirSync(wsCorruptShell, { recursive: true });
    const corruptProjDir = join(userDir, 'projects', escapeProjectDirSlug(wsCorruptShell));
    mkdirSync(corruptProjDir, { recursive: true });
    writeFileSync(
      join(corruptProjDir, `${okSid}.jsonl`),
      JSON.stringify({ type: 'user', uuid: 'u1', parentUuid: null, message: { role: 'user', content: 'ok main' } }) + '\n',
      'utf8',
    );
    writeFileSync(
      join(wsCorruptShell, '.kubea-shell-history.jsonl'),
      [
        JSON.stringify({ id: 'sh-c1', command: 'echo ok', rawMessage: '! echo ok', output: 'ok', exitCode: 0, durationMs: 1, createdAt: '2026-12-20T00:00:00Z' }),
        '{broken-shell-line',
      ].join('\n') + '\n',
      'utf8',
    );
    const mainOkShellCorrupt = await readLegacyClaudeTranscriptDetailed(okSid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-edge',
      workspaceCwd: wsCorruptShell,
      workspaceBase: root,
    });
    assert.equal(mainOkShellCorrupt.status, 'corrupt');
    assert.equal(mainOkShellCorrupt.corruptLines, 1);
    assert.ok(mainOkShellCorrupt.messages.some((m) => m.text === 'ok main'));

    // CR-03: _shell_only_ without userId and allowLegacyRoot !== true fails closed even if shell history exists
    const unauthShellOnly = await readLegacyClaudeTranscriptDetailed('_shell_only_', {
      baseClaudeConfigDir: baseClaude,
      workspaceCwd: cleanWs,
      workspaceBase: root,
    });
    assert.equal(unauthShellOnly.status, 'forbidden');
    assert.deepEqual(unauthShellOnly.messages, []);

    // CR-03: explicit workspaceCwd / workspaceId missing exact slug MUST NOT fall back to another workspace's unique candidate
    const wrongCwd = join(root, 'workspaces', 'users', 'u-edge', 'ws-different');
    const explicitMissCwd = await readLegacyClaudeTranscriptDetailed(okSid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-edge',
      workspaceCwd: wrongCwd,
      workspaceBase: root,
    });
    assert.equal(explicitMissCwd.status, 'not_found');
    assert.deepEqual(explicitMissCwd.messages, []);

    const explicitMissWsId = await readLegacyClaudeTranscriptDetailed(okSid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-edge',
      workspaceId: 'ws-different',
      workspaceBase: root,
    });
    assert.equal(explicitMissWsId.status, 'not_found');
    assert.deepEqual(explicitMissWsId.messages, []);

    // H2: when main Claude transcript is missing (not_found), shell corrupt / truncated / forbidden errors still propagate
    const missingSid = '66666666-6666-4666-8666-666666666666';
    const wsOnlyCorruptLine = join(root, 'ws-only-corrupt');
    mkdirSync(wsOnlyCorruptLine, { recursive: true });
    writeFileSync(join(wsOnlyCorruptLine, '.kubea-shell-history.jsonl'), '{broken-only-line\n', 'utf8');
    const missingMainCorruptShell = await readLegacyClaudeTranscriptDetailed(missingSid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-edge',
      workspaceCwd: wsOnlyCorruptLine,
      workspaceBase: root,
    });
    assert.equal(missingMainCorruptShell.status, 'corrupt');
    assert.equal(missingMainCorruptShell.corruptLines, 1);

    const missingMainTruncShell = await readLegacyClaudeTranscriptDetailed(missingSid, {
      baseClaudeConfigDir: baseClaude,
      userId: 'u-edge',
      workspaceCwd: wsTruncShell,
      workspaceBase: root,
      maxBytes: 350,
    });
    assert.equal(missingMainTruncShell.status, 'truncated');
    assert.equal(missingMainTruncShell.truncated, true);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
