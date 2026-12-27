import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import http from 'node:http';
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import test from 'node:test';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import { config } from '../src/config.ts';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import {
  SessionTreeError,
  createLocalSessionStore,
  createSessionStore,
  entriesToHistoryMessages,
  traverseSessionTree,
  type PiSessionEntry,
} from '../src/harness/pi/sessionStore.ts';
import { executeIdleSessionCommand, P3_SLASH_COMMANDS } from '../src/plugins/commands/index.ts';
import { parseWatchCommandArgs } from '../src/plugins/commands/p3Commands.ts';
import {
  WORKSPACE_CHECKPOINTS_MANIFEST,
  WorkspaceCheckpointManager,
  resolveCheckpointsRoot,
  sha256Buffer,
} from '../src/plugins/workspace-checkpoints/index.ts';

function makeEntry(
  id: string,
  parentId: string,
  seq: number,
  payload: unknown,
  entryType = 'message',
  userId = 'alice',
  sessionId = 'pi:tree-1',
): PiSessionEntry {
  return {
    session_id: sessionId,
    user_id: userId,
    entry_id: id,
    parent_id: parentId,
    seq,
    entry_type: entryType,
    payload,
    created_at: new Date(1_700_000_000_000 + seq * 1000).toISOString(),
  };
}

function makeAssistantMsg(opts: {
  text?: string;
  toolCalls?: Array<{ id: string; name: string; arguments: Record<string, unknown> }>;
  stopReason?: 'stop' | 'toolUse';
}): AssistantMessage {
  const content: AssistantMessage['content'] = [];
  if (opts.text) content.push({ type: 'text', text: opts.text });
  for (const tc of opts.toolCalls ?? []) {
    content.push({ type: 'toolCall', id: tc.id, name: tc.name, arguments: tc.arguments });
  }
  return {
    role: 'assistant',
    content,
    api: 'anthropic-messages',
    provider: 'anthropic',
    model: '__kubea_main__',
    usage: { input: 50, output: 10, cacheRead: 0, cacheWrite: 0, totalTokens: 60, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
    stopReason: opts.stopReason ?? (opts.toolCalls?.length ? 'toolUse' : 'stop'),
    timestamp: Date.now(),
  };
}

function makeFakeStream(msg: AssistantMessage) {
  const s = createAssistantMessageEventStream();
  queueMicrotask(() => {
    s.push({ type: 'start', partial: msg });
    const tb = msg.content.find((b) => b.type === 'text') as { text?: string } | undefined;
    if (tb?.text) s.push({ type: 'text_delta', contentIndex: 0, delta: tb.text, partial: msg });
    s.push({ type: 'done', reason: msg.stopReason === 'toolUse' ? 'toolUse' : 'stop', message: msg });
    s.end();
  });
  return s;
}

test('P3-4: traverseSessionTree walks parent_id ancestors only, excludes sibling branches/compactions, and rejects invalid trees', () => {
  const root = makeEntry('e1', '', 1, { role: 'user', content: 'root question' });
  const a1 = makeEntry('e2', 'e1', 2, { role: 'assistant', content: [{ type: 'text', text: 'branch A reply' }], stopReason: 'stop' });
  const aComp = makeEntry('e3', 'e2', 3, { covered: 2, message: { role: 'user', content: 'COMPACTION_BRANCH_A' } }, 'compaction');
  const a2 = makeEntry('e4', 'e3', 4, { role: 'user', content: 'branch A follow-up' });
  const b1 = makeEntry('e5', 'e1', 5, { role: 'assistant', content: [{ type: 'text', text: 'branch B reply' }], stopReason: 'stop' });
  const bComp = makeEntry('e6', 'e5', 6, { covered: 2, message: { role: 'user', content: 'COMPACTION_BRANCH_B' } }, 'compaction');
  const b2 = makeEntry('e7', 'e6', 7, { role: 'user', content: 'branch B follow-up' });

  const all = [root, a1, aComp, a2, b1, bComp, b2];

  // Active leaf on branch B excludes branch A messages AND branch A compaction!
  const walkedB = traverseSessionTree(all, { activeLeafEntryId: 'e7', expectedSessionId: 'pi:tree-1', expectedUserId: 'alice' });
  assert.deepEqual(walkedB.entries.map((e) => e.entry_id), ['e1', 'e5', 'e6', 'e7']);
  assert.equal(walkedB.branched, true);
  assert.equal(walkedB.maxSeq, 7);
  const histB = entriesToHistoryMessages(all, { activeLeafEntryId: 'e7' });
  assert.ok(!JSON.stringify(histB).includes('branch A'));
  assert.ok(JSON.stringify(histB).includes('branch B follow-up'));

  // Omitted activeLeafEntryId on linear session preserves seq ASC 100%
  const linear = [root, a1, a2];
  const walkedLinear = traverseSessionTree(linear);
  assert.deepEqual(walkedLinear.entries.map((e) => e.entry_id), ['e1', 'e2', 'e4']);
  assert.equal(walkedLinear.branched, false);

  // Missing leaf
  assert.throws(
    () => traverseSessionTree(all, { activeLeafEntryId: 'ghost' }),
    (err: unknown) => err instanceof SessionTreeError && err.code === 'leaf_not_found',
  );

  // Missing parent
  assert.throws(
    () => traverseSessionTree([makeEntry('orphan', 'missing-p', 1, { role: 'user', content: 'x' })], { activeLeafEntryId: 'orphan' }),
    (err: unknown) => err instanceof SessionTreeError && err.code === 'missing_parent',
  );

  // Cycle detection
  const cyc1 = makeEntry('c1', 'c2', 1, { role: 'user', content: 'x' });
  const cyc2 = makeEntry('c2', 'c1', 2, { role: 'user', content: 'y' });
  assert.throws(
    () => traverseSessionTree([cyc1, cyc2], { activeLeafEntryId: 'c2' }),
    (err: unknown) => err instanceof SessionTreeError && err.code === 'cycle_detected',
  );

  // Split tool-call / tool-result batch validation
  const u = makeEntry('t1', '', 1, { role: 'user', content: 'run' });
  const asst = makeEntry('t2', 't1', 2, {
    role: 'assistant',
    stopReason: 'toolUse',
    content: [
      { type: 'toolCall', id: 'call-a', name: 'Read', arguments: {} },
      { type: 'toolCall', id: 'call-b', name: 'Read', arguments: {} },
    ],
  });
  const resA = makeEntry('t3', 't2', 3, { role: 'toolResult', toolCallId: 'call-a', content: [{ type: 'text', text: 'A' }] });
  const resB = makeEntry('t4', 't3', 4, { role: 'toolResult', toolCallId: 'call-b', content: [{ type: 'text', text: 'B' }] });

  // Complete batch at t4 succeeds
  assert.equal(traverseSessionTree([u, asst, resA, resB], { activeLeafEntryId: 't4' }).entries.length, 4);
  // Leaf at t2 (0 tool results) or t3 (only 1 of 2 tool results) MUST fail loudly
  assert.throws(
    () => traverseSessionTree([u, asst, resA, resB], { activeLeafEntryId: 't2' }),
    (err: unknown) => err instanceof SessionTreeError && err.code === 'split_tool_batch',
  );
  assert.throws(
    () => traverseSessionTree([u, asst, resA, resB], { activeLeafEntryId: 't3' }),
    (err: unknown) => err instanceof SessionTreeError && err.code === 'split_tool_batch',
  );
});

test('P3-4: branched remote session disables legacy JSONL backfill, and Pi turn appends under active_leaf_entry_id with global seq', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-p3-branch-'));
  try {
    const sid = 'pi:branched-1';
    const local = createLocalSessionStore(root);
    // Legacy local JSONL has extra linear entries that MUST NOT be backfilled once branched=true!
    await local.appendEntries(sid, 'alice', [
      makeEntry('e1', '', 1, { role: 'user', content: 'root' }, 'message', 'alice', sid),
      makeEntry('e2', 'e1', 2, { role: 'assistant', content: [{ type: 'text', text: 'legacy-extra' }] }, 'message', 'alice', sid),
      makeEntry('e3', 'e2', 3, { role: 'user', content: 'legacy-tail' }, 'message', 'alice', sid),
    ]);

    const remoteEntries: PiSessionEntry[] = [
      makeEntry('e1', '', 1, { role: 'user', content: 'root' }, 'message', 'alice', sid),
      makeEntry('e2', 'e1', 2, { role: 'assistant', content: [{ type: 'text', text: 'branch-A' }], stopReason: 'stop' }, 'message', 'alice', sid),
      makeEntry('e4', 'e1', 3, { role: 'assistant', content: [{ type: 'text', text: 'branch-B' }], stopReason: 'stop' }, 'message', 'alice', sid),
    ];
    let remotePosts = 0;
    const hybrid = createSessionStore({
      mode: 'remote',
      baseDir: root,
      bffUrl: 'http://mock.invalid',
      sidecarToken: 'tok',
      fetchFn: async (_url, init) => {
        if (init?.method === 'POST') {
          remotePosts++;
          const batch = (JSON.parse(String(init.body)) as { entries: PiSessionEntry[] }).entries;
          remoteEntries.push(...batch);
          return Response.json({ data: { count: batch.length } });
        }
        return Response.json({ data: { entries: remoteEntries, active_leaf_entry_id: 'e4', branched: true } });
      },
    });

    const loaded = await hybrid.listEntries(sid, 'alice', { branched: true });
    assert.equal(remotePosts, 0, 'branched session must disable automatic linear JSONL backfill');
    assert.deepEqual(loaded.map((e) => e.entry_id), ['e1', 'e4']);

    // Run a Pi turn with active_leaf_entry_id='e4'; verify context excludes branch-A & new entries attach to parent='e4', seq=4+
    let seenPromptJson = '';
    const harness = createPiHarness({
      sessionStore: hybrid,
      resolveK8sMcp: async () => null,
      mcpBridge: { prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }), clearCache: () => {}, cachedEntryCount: () => 0 },
      postAudit: () => {},
      streamFnFactory: () => (_m, ctx) => {
        seenPromptJson = JSON.stringify(ctx.messages);
        return makeFakeStream(makeAssistantMsg({ text: 'branch-B continued', stopReason: 'stop' }));
      },
    });

    await harness.runTurn(
      {
        session_id: 'sess-b',
        sdk_session_id: sid,
        turn_id: 'turn-b2',
        user_id: 'alice',
        active_leaf_entry_id: 'e4',
        branched: true,
        message: 'continue on B',
      },
      () => {},
      new AbortController().signal,
    );
    assert.ok(seenPromptJson.includes('branch-B'));
    assert.ok(!seenPromptJson.includes('branch-A'));
    assert.ok(!seenPromptJson.includes('legacy-tail'));
    const appendedUser = remoteEntries.find((e) => e.entry_id === 'step-turn-b2-s1-0');
    assert.ok(appendedUser);
    assert.equal(appendedUser.parent_id, 'e4', 'new branch entry must attach to active_leaf_entry_id');
    assert.equal(appendedUser.seq, 4, 'seq must increment monotonically from session-wide maxSeq');
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('restore at capacity retains the oldest source until the protected restore completes', async (t) => {
  const workspaceBase = mkdtempSync(join(tmpdir(), 'restore-cap-'));
  t.after(() => rmSync(workspaceBase, { recursive: true, force: true }));
  const workspaceCwd = join(workspaceBase, 'users', 'alice', 'ws');
  mkdirSync(workspaceCwd, { recursive: true });
  const file = join(workspaceCwd, 'a.txt');
  writeFileSync(file, 'original');
  const mgr = new WorkspaceCheckpointManager({
    workspaceBase, caps: { maxCheckpoints: 3, maxTotalBytes: 2048, maxFileBytes: 1024, maxScanFiles: 50 },
  });
  const req = { sessionId: 'fixture', workspaceCwd, ownerUserId: 'fixture' };
  const ids: string[] = [];
  for (const content of ['edit1', 'edit2', 'edit3']) {
    const capture = await mgr.captureBeforeTool({ ...req, toolName: 'Edit', args: { file_path: 'a.txt' } });
    writeFileSync(file, content);
    const cp = await mgr.captureAfterTool({ ...req, capture: capture! });
    ids.push(cp!.checkpoint_id);
  }
  const r = await mgr.restoreCheckpoint({ ...req, checkpointId: ids[0]! });
  assert.equal(r.ok, true);
  assert.equal(readFileSync(file, 'utf8'), 'original');
  assert.ok(r.protection_checkpoint_id);
  const undo = await mgr.restoreCheckpoint({ ...req, checkpointId: r.protection_checkpoint_id });
  assert.equal(undo.ok, true);
  assert.equal(readFileSync(file, 'utf8'), 'edit3');
});

test('P3-5: WorkspaceCheckpointManager stores blobs OUTSIDE workspace, hooks Write/Edit/Bash, enforces skip/retention caps, redacts diffs, and protects restore', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-p3-chk-'));
  const wsBase = join(root, 'workspaces');
  const wsCwd = join(wsBase, 'users', 'alice', 'ws-1');
  const outsideDir = join(root, 'outside-dir');
  mkdirSync(join(wsCwd, 'node_modules', 'pkg'), { recursive: true });
  mkdirSync(outsideDir, { recursive: true });
  writeFileSync(join(wsCwd, 'node_modules', 'pkg', 'index.js'), 'module.exports = 1;');
  writeFileSync(join(wsCwd, '.kubea-shell-history.jsonl'), '{"cmd":"pwd"}\n');
  writeFileSync(join(wsCwd, 'big.bin'), Buffer.alloc(4096, 0x61));
  writeFileSync(join(outsideDir, 'outside.txt'), 'outside secret');
  symlinkSync(outsideDir, join(wsCwd, 'linkdir'), process.platform === 'win32' ? 'junction' : 'dir');
  writeFileSync(join(wsCwd, 'app.ts'), 'const token = "Bearer super_secret_token_987654321";\nexport const v = 1;\n');

  try {
    assert.equal(WORKSPACE_CHECKPOINTS_MANIFEST.id, 'workspace-checkpoints');
    const mgr = new WorkspaceCheckpointManager({
      workspaceBase: wsBase,
      caps: { maxCheckpoints: 3, maxTotalBytes: 2048, maxFileBytes: 1024, maxScanFiles: 50 },
    });

    // 1. Out-of-workspace invariant
    const cpRoot = resolveCheckpointsRoot(wsBase, 'sess-cp-1', wsCwd);
    assert.ok(cpRoot.startsWith(resolve(wsBase, '..', 'agent-checkpoints')));
    assert.equal(existsSync(join(wsCwd, '.kubea-checkpoints')), false);

    // 2. Hook Write (new file) & Edit (existing file)
    const beforeWrite = await mgr.captureBeforeTool({ sessionId: 'sess-cp-1', workspaceCwd: wsCwd, toolName: 'Write', args: { file_path: 'created.txt' } });
    writeFileSync(join(wsCwd, 'created.txt'), 'brand new file');
    const cpWrite = await mgr.captureAfterTool({ sessionId: 'sess-cp-1', ownerUserId: 'alice', workspaceCwd: wsCwd, capture: beforeWrite! });
    assert.ok(cpWrite);
    assert.equal(cpWrite.manifest[0].kind, 'created');
    assert.equal(existsSync(join(wsCwd, '.kubea-checkpoints')), false, 'NEVER create .kubea-checkpoints inside workspace');

    const beforeEdit = await mgr.captureBeforeTool({ sessionId: 'sess-cp-1', workspaceCwd: wsCwd, toolName: 'Edit', args: { file_path: 'app.ts' } });
    writeFileSync(join(wsCwd, 'app.ts'), 'const token = "Bearer super_secret_token_987654321";\nexport const v = 2;\n');
    const cpEdit = await mgr.captureAfterTool({ sessionId: 'sess-cp-1', ownerUserId: 'alice', workspaceCwd: wsCwd, capture: beforeEdit! });
    assert.ok(cpEdit);
    assert.equal(cpEdit.manifest[0].kind, 'modified');

    // 3. Diff redacts sensitive Bearer token and includes external_ops_not_rolled_back: true
    const diffRes = await mgr.diffCheckpoint({ sessionId: 'sess-cp-1', checkpointId: cpEdit.checkpoint_id, workspaceCwd: wsCwd });
    assert.equal(diffRes.external_ops_not_rolled_back, true);
    assert.equal(diffRes.diffs.length, 1);
    assert.equal(diffRes.diffs[0].redacted, true);
    assert.equal(diffRes.expected_hashes['app.ts'], sha256Buffer(readFileSync(join(wsCwd, 'app.ts'))));
    assert.ok(!diffRes.diffs[0].diff.includes('super_secret_token_987654321'));
    assert.ok(diffRes.diffs[0].diff.includes('[REDACTED]'));

    // 4. Restore rejects active turn (409 turn_active) and expected hash mismatch (409 hash_conflict)
    const activeConflict = await mgr.restoreCheckpoint({
      sessionId: 'sess-cp-1', checkpointId: cpEdit.checkpoint_id, workspaceCwd: wsCwd, hasActiveModifyingTurn: () => true,
    });
    assert.equal(activeConflict.ok, false);
    assert.equal(activeConflict.status, 409);
    assert.equal(activeConflict.error, 'turn_active');

    const hashConflict = await mgr.restoreCheckpoint({
      sessionId: 'sess-cp-1', checkpointId: cpEdit.checkpoint_id, workspaceCwd: wsCwd, expectedHashes: { 'app.ts': '0'.repeat(64) },
    });
    assert.equal(hashConflict.ok, false);
    assert.equal(hashConflict.status, 409);
    assert.equal(hashConflict.error, 'hash_conflict');
    assert.equal(hashConflict.conflicts.length, 1);

    // 5. Restore succeeds with matching hash, creates pre-restore protection snapshot FIRST, restores app.ts to v=1
    const curHash = sha256Buffer(readFileSync(join(wsCwd, 'app.ts')));
    const restoreOk = await mgr.restoreCheckpoint({
      sessionId: 'sess-cp-1', checkpointId: cpEdit.checkpoint_id, workspaceCwd: wsCwd, ownerUserId: 'alice',
      expectedHashes: { 'app.ts': curHash },
    });
    assert.equal(restoreOk.ok, true);
    assert.equal(restoreOk.external_ops_not_rolled_back, true);
    assert.deepEqual(restoreOk.restored, ['app.ts']);
    assert.ok(restoreOk.protection_checkpoint_id, 'must create automatic pre-restore protection snapshot');
    assert.match(readFileSync(join(wsCwd, 'app.ts'), 'utf8'), /export const v = 1;/);

    // Restoring the Write checkpoint deletes created.txt
    const restoreWrite = await mgr.restoreCheckpoint({
      sessionId: 'sess-cp-1', checkpointId: cpWrite.checkpoint_id, workspaceCwd: wsCwd, ownerUserId: 'alice',
    });
    assert.equal(restoreWrite.ok, true);
    assert.deepEqual(restoreWrite.deleted, ['created.txt']);
    assert.equal(existsSync(join(wsCwd, 'created.txt')), false);

    // 6. Bash hook skips node_modules, .kubea-*, symlinks, > maxFileBytes (recording EVERY skipped path/reason) & sets partial=true
    const beforeBash = await mgr.captureBeforeTool({
      sessionId: 'sess-cp-bash', workspaceCwd: wsCwd, toolName: 'Bash', args: { command: 'echo x > bash_new.txt && ls /tmp' },
    });
    writeFileSync(join(wsCwd, 'bash_new.txt'), 'from bash');
    const cpBash = await mgr.captureAfterTool({
      sessionId: 'sess-cp-bash', ownerUserId: 'alice', workspaceCwd: wsCwd, capture: beforeBash!,
    });
    assert.ok(cpBash);
    assert.equal(cpBash.partial, true, 'Bash touching external path /tmp must mark partial=true');
    assert.ok(cpBash.manifest.some((m) => m.path === 'bash_new.txt' && m.kind === 'created'));
    const skipReasons = new Map(cpBash.skipped.map((s) => [s.path, s.reason]));
    assert.equal(skipReasons.get('node_modules'), 'node_modules');
    assert.equal(skipReasons.get('.kubea-shell-history.jsonl'), 'kubea_internal');
    assert.equal(skipReasons.get('linkdir'), 'symlink');
    assert.equal(skipReasons.get('big.bin'), 'too_large');

    // 7. Retention cap enforcement (max 3 checkpoints + evict unreferenced blobs on disk)
    const capMgr = new WorkspaceCheckpointManager({
      workspaceBase: wsBase,
      caps: { maxCheckpoints: 3, maxTotalBytes: 64 * 1024, maxFileBytes: 1024, maxScanFiles: 50 },
    });
    const capWs = join(wsBase, 'users', 'alice', 'ws-cap');
    mkdirSync(capWs, { recursive: true });
    for (let i = 1; i <= 5; i++) {
      writeFileSync(join(capWs, 'f.txt'), `version-${i}`);
      await capMgr.createManualSnapshot({ sessionId: 'sess-cap', workspaceCwd: capWs });
    }
    const retained = await capMgr.listCheckpoints('sess-cap', capWs);
    assert.equal(retained.length, 3, 'retention cap must keep only newest 3 checkpoints');
    const blobsOnDisk = readdirSync(join(resolveCheckpointsRoot(wsBase, 'sess-cap', capWs), 'blobs'));
    assert.equal(blobsOnDisk.length, 3, 'evicted unreferenced blobs must be garbage-collected');

    // 8. Deduped byte cap eviction (identical content shares 1 blob; distinct blobs exceeding maxTotalBytes evict oldest)
    const byteMgr = new WorkspaceCheckpointManager({
      workspaceBase: wsBase,
      caps: { maxCheckpoints: 30, maxTotalBytes: 1500, maxFileBytes: 1024, maxScanFiles: 50 },
    });
    const byteWs = join(wsBase, 'users', 'alice', 'ws-bytes');
    mkdirSync(byteWs, { recursive: true });
    writeFileSync(join(byteWs, 'data.txt'), 'A'.repeat(600));
    await byteMgr.createManualSnapshot({ sessionId: 'sess-bytes', workspaceCwd: byteWs });
    await byteMgr.createManualSnapshot({ sessionId: 'sess-bytes', workspaceCwd: byteWs }); // duplicate content -> 1 blob (600B)
    assert.equal(readdirSync(join(resolveCheckpointsRoot(wsBase, 'sess-bytes', byteWs), 'blobs')).length, 1);
    writeFileSync(join(byteWs, 'data.txt'), 'B'.repeat(600));
    await byteMgr.createManualSnapshot({ sessionId: 'sess-bytes', workspaceCwd: byteWs }); // 1200B deduped
    writeFileSync(join(byteWs, 'data.txt'), 'C'.repeat(600));
    await byteMgr.createManualSnapshot({ sessionId: 'sess-bytes', workspaceCwd: byteWs }); // 1800B > 1500B -> evicts oldest A!
    const byteBlobs = readdirSync(join(resolveCheckpointsRoot(wsBase, 'sess-bytes', byteWs), 'blobs'));
    assert.equal(byteBlobs.length, 2, 'deduped byte cap must evict oldest unreferenced blob');

    // 9. Deleted file restore with Go map[string]string empty-string expected_hashes ('' == null) & sensitive filename redaction
    const sensWs = join(wsBase, 'users', 'alice', 'ws-sens');
    mkdirSync(join(sensWs, 'certs'), { recursive: true });
    writeFileSync(join(sensWs, '.env.prod'), 'DB_URL=postgres://plain-user:plain-pass@db/app\n');
    writeFileSync(join(sensWs, 'certs', 'tls.key'), 'RAW_KEY_LINE_SHOULD_NEVER_APPEAR\n');
    writeFileSync(join(sensWs, 'kubeconfig'), 'clusters:\n  - name: prod-secret-cluster\n');
    writeFileSync(join(sensWs, 'gone.txt'), 'original-before-delete');
    const sensSnap = await capMgr.createManualSnapshot({ sessionId: 'sess-sens', workspaceCwd: sensWs });
    writeFileSync(join(sensWs, '.env.prod'), 'DB_URL=postgres://new-user:new-pass@db/app\n');
    writeFileSync(join(sensWs, 'certs', 'tls.key'), 'NEW_RAW_KEY_LINE\n');
    writeFileSync(join(sensWs, 'kubeconfig'), 'clusters:\n  - name: changed-cluster\n');
    rmSync(join(sensWs, 'gone.txt'));

    const sensDiff = await capMgr.diffCheckpoint({ sessionId: 'sess-sens', checkpointId: sensSnap.checkpoint_id, workspaceCwd: sensWs });
    assert.equal(sensDiff.redacted, true);
    assert.equal(sensDiff.expected_hashes['gone.txt'], null);
    for (const p of ['.env.prod', 'certs/tls.key', 'kubeconfig']) {
      const entry = sensDiff.diffs.find((d) => d.path === p);
      assert.ok(entry, `expected diff entry for ${p}`);
      assert.equal(entry.redacted, true);
      assert.equal(entry.sensitive_redacted, true);
      assert.match(entry.diff, /\[REDACTED: sensitive file path\]/);
      assert.ok(!entry.diff.includes('plain-pass') && !entry.diff.includes('RAW_KEY_LINE') && !entry.diff.includes('prod-secret-cluster'));
    }

    // Wrong non-empty expected hash for deleted file STILL fails 409 hash_conflict
    const badDeletedHash = await capMgr.restoreCheckpoint({
      sessionId: 'sess-sens', checkpointId: sensSnap.checkpoint_id, workspaceCwd: sensWs,
      paths: ['gone.txt'], expectedHashes: { 'gone.txt': 'f'.repeat(64) },
    });
    assert.equal(badDeletedHash.ok, false);
    assert.equal(badDeletedHash.status, 409);

    // Go map[string]string round-tripped '' for absent/deleted file restores cleanly!
    const okDeletedHash = await capMgr.restoreCheckpoint({
      sessionId: 'sess-sens', checkpointId: sensSnap.checkpoint_id, workspaceCwd: sensWs,
      paths: ['gone.txt'], expectedHashes: { 'gone.txt': '' },
    });
    assert.equal(okDeletedHash.ok, true);
    assert.deepEqual(okDeletedHash.restored, ['gone.txt']);
    assert.equal(readFileSync(join(sensWs, 'gone.txt'), 'utf8'), 'original-before-delete');
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('P3-5 & P3-6: Pi turn hooks Write checkpoints + notifies Go, P3 slash commands work explicitly, and model text NEVER triggers commands', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-p3-cmd-'));
  const wsBase = join(root, 'workspaces');
  const wsCwd = join(wsBase, 'users', 'alice', 'ws-cmd');
  mkdirSync(wsCwd, { recursive: true });
  const origWsBase = config.workspaceBase;
  (config as { workspaceBase: string }).workspaceBase = wsBase;

  const notifiedCheckpoints: unknown[] = [];
  try {
    const store = createLocalSessionStore(root);
    const sid = 'pi:cmd-test';
    let llmCall = 0;
    const harness = createPiHarness({
      sessionStore: store,
      resolveK8sMcp: async () => null,
      mcpBridge: { prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }), clearCache: () => {}, cachedEntryCount: () => 0 },
      postAudit: () => {},
      bffFetchFn: async (input, init) => {
        if (String(input).includes('/api/agent/internal/checkpoints')) {
          notifiedCheckpoints.push(JSON.parse(String(init?.body)));
        }
        return Response.json({ ok: true });
      },
      streamFnFactory: () => () => {
        llmCall++;
        if (llmCall === 1) {
          return makeFakeStream(
            makeAssistantMsg({
              toolCalls: [{ id: 'tc-w1', name: 'Write', arguments: { file_path: 'hello.txt', content: 'v1-content' } }],
              stopReason: 'toolUse',
            }),
          );
        }
        // Model outputs slash command strings in assistant text — MUST NEVER trigger commands or restore!
        return makeFakeStream(
          makeAssistantMsg({
            text: '/tree\n/checkpoint\n/rewind restore chk_fake --confirm\n/watch restart --interval 60 --rounds 3',
            stopReason: 'stop',
          }),
        );
      },
    });

    const events: SseEvent[] = [];
    await harness.runTurn(
      {
        session_id: 'sess-p3-cmd',
        sdk_session_id: sid,
        turn_id: 'turn-cmd-1',
        user_id: 'alice',
        workspace_id: 'ws-cmd',
        permission_mode: 'acceptEdits',
        execution_scope: { user_id: 'alice', allow_platform_shell: true },
        message: 'write hello.txt',
      },
      (e) => events.push(e),
      new AbortController().signal,
    );

    // File still exists (model text `/rewind` was NOT executed!) and checkpoint plugin fired!
    assert.equal(readFileSync(join(wsCwd, 'hello.txt'), 'utf8'), 'v1-content');
    assert.ok(events.some((e) => e.event === 'plugin_event' && (e.data as { kind?: string }).kind === 'checkpoint_created'));

    // Explicit user-invoked P3 slash commands via executeIdleSessionCommand
    assert.deepEqual(P3_SLASH_COMMANDS, ['/tree', '/checkpoint', '/rewind', '/watch']);

    const treeRes = await executeIdleSessionCommand({
      sessionId: 'sess-p3-cmd',
      req: { command: '/tree', user_id: 'alice', sdk_session_id: sid, workspace_id: 'ws-cmd' },
      sessionStore: store,
      now: Date.now,
    });
    assert.equal(treeRes.ok, true);
    assert.equal(treeRes.command, '/tree');
    assert.ok(Number(treeRes.data?.total_entries) >= 3);

    const cpRes = await executeIdleSessionCommand({
      sessionId: 'sess-p3-cmd',
      req: { command: '/checkpoint', user_id: 'alice', sdk_session_id: sid, workspace_id: 'ws-cmd' },
      sessionStore: store,
      now: Date.now,
    });
    assert.equal(cpRes.ok, true);
    const createdCid = (cpRes.data?.checkpoint as { checkpoint_id: string }).checkpoint_id;
    assert.ok(createdCid.startsWith('chk_'));

    // Mutate file, preview /rewind diff, verify restore without --confirm is rejected (409), then restore with --confirm!
    writeFileSync(join(wsCwd, 'hello.txt'), 'v2-mutated');
    const diffCmd = await executeIdleSessionCommand({
      sessionId: 'sess-p3-cmd',
      req: { command: '/rewind', args: `diff ${createdCid}`, user_id: 'alice', sdk_session_id: sid, workspace_id: 'ws-cmd' },
      sessionStore: store,
      now: Date.now,
    });
    assert.equal(diffCmd.ok, true);
    assert.equal(diffCmd.data?.requires_confirmation, true);
    assert.equal(diffCmd.data?.external_ops_not_rolled_back, true);

    const unconfirmedRewind = await executeIdleSessionCommand({
      sessionId: 'sess-p3-cmd',
      req: { command: '/rewind', args: `restore ${createdCid}`, user_id: 'alice', sdk_session_id: sid, workspace_id: 'ws-cmd' },
      sessionStore: store,
      now: Date.now,
    });
    assert.equal(unconfirmedRewind.ok, false);
    assert.equal(unconfirmedRewind.status, 409);

    const confirmedRewind = await executeIdleSessionCommand({
      sessionId: 'sess-p3-cmd',
      req: { command: '/rewind', args: `restore ${createdCid} --confirm`, user_id: 'alice', sdk_session_id: sid, workspace_id: 'ws-cmd' },
      sessionStore: store,
      now: Date.now,
    });
    assert.equal(confirmedRewind.ok, true);
    assert.equal(readFileSync(join(wsCwd, 'hello.txt'), 'utf8'), 'v1-content');
    assert.ok(confirmedRewind.data?.protection_checkpoint_id);

    // /watch argument validation & explicit parsing
    const badWatch = parseWatchCommandArgs('check pods --interval 5');
    assert.equal(badWatch.ok, false);
    const okWatch = parseWatchCommandArgs('监控支付服务重启 --interval 120 --rounds 5 --max-cost 0.5 --stop "restarts == 0"');
    assert.equal(okWatch.ok, true);
    if (okWatch.ok && okWatch.parsed.kind === 'create') {
      assert.equal(okWatch.parsed.intervalSec, 120);
      assert.equal(okWatch.parsed.maxRounds, 5);
      assert.equal(okWatch.parsed.maxCostUsd, 0.5);
      assert.equal(okWatch.parsed.stopCondition, 'restarts == 0');
    }
    const watchCmd = await executeIdleSessionCommand({
      sessionId: 'sess-p3-cmd',
      req: { command: '/watch', args: '检查 API 5xx --interval 120 --rounds 3', user_id: 'alice', sdk_session_id: sid },
      sessionStore: store,
      now: Date.now,
    });
    assert.equal(watchCmd.ok, true);
    assert.equal(watchCmd.command, '/watch');
    await new Promise((r) => setTimeout(r, 20));
    assert.equal(notifiedCheckpoints.length, 1, 'Write tool checkpoint must notify Go POST /api/agent/internal/checkpoints');
  } finally {
    (config as { workspaceBase: string }).workspaceBase = origWsBase;
    rmSync(root, { recursive: true, force: true });
  }
});

test('P3-5 HTTP: SIDECAR_TOKEN-protected /checkpoints/{snapshot,diff,restore} internal routes', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-p3-http-cp-'));
  const wsBase = join(root, 'workspaces');
  const wsCwd = join(wsBase, 'users', 'alice', 'ws-http');
  mkdirSync(wsCwd, { recursive: true });
  writeFileSync(join(wsCwd, 'cfg.yaml'), 'replicas: 2\n');

  let bffCheckpointPosts = 0;
  const mockBff = http.createServer((req, res) => {
    if (req.url === '/api/agent/internal/checkpoints') bffCheckpointPosts++;
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ ok: true }));
  });
  await new Promise<void>((r) => mockBff.listen(0, '127.0.0.1', r));
  const bffPort = (mockBff.address() as { port: number }).port;

  const srv = http.createServer();
  await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
  const port = (srv.address() as { port: number }).port;
  await new Promise<void>((r) => srv.close(() => r()));

  const child = spawn(process.execPath, ['--import', 'tsx', 'src/index.ts'], {
    cwd: new URL('..', import.meta.url),
    env: {
      ...process.env,
      PORT: String(port),
      SIDECAR_TOKEN: 'cp-tok',
      WORKSPACE_BASE: wsBase,
      KUBEA_BFF_URL: `http://127.0.0.1:${bffPort}`,
      K8S_MCP_ENABLED: 'false',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  try {
    let ready = false;
    for (let i = 0; i < 40; i++) {
      try { if ((await fetch(`http://127.0.0.1:${port}/readyz`)).ok) { ready = true; break; } } catch { /* wait */ }
      await new Promise((r) => setTimeout(r, 100));
    }
    assert.equal(ready, true);

    const headers = { authorization: 'Bearer cp-tok', 'content-type': 'application/json' };
    const noAuth = await fetch(`http://127.0.0.1:${port}/session/s-http/checkpoints/snapshot`, { method: 'POST', body: '{}' });
    assert.equal(noAuth.status, 401);

    // Go sends owner_user_id (without user_id) and expects top-level checkpoint fields AND no double-notify
    const snapRes = await fetch(`http://127.0.0.1:${port}/session/s-http/checkpoints/snapshot`, {
      method: 'POST',
      headers,
      body: JSON.stringify({ workspace_id: 'ws-http', owner_user_id: 'alice' }),
    });
    assert.equal(snapRes.status, 200);
    const snapBody = (await snapRes.json()) as {
      ok: boolean;
      checkpoint_id: string;
      manifest: unknown[];
      skipped: unknown[];
      total_bytes: number;
      checkpoint: { checkpoint_id: string };
    };
    assert.equal(snapBody.ok, true);
    assert.equal(snapBody.checkpoint_id, snapBody.checkpoint.checkpoint_id);
    assert.ok(Array.isArray(snapBody.manifest) && snapBody.manifest.length === 1);
    assert.ok(Array.isArray(snapBody.skipped));
    assert.ok(snapBody.total_bytes > 0);
    const cid = snapBody.checkpoint_id;

    writeFileSync(join(wsCwd, 'cfg.yaml'), 'replicas: 9\n');

    const diffRes = await fetch(`http://127.0.0.1:${port}/session/s-http/checkpoints/diff`, {
      method: 'POST',
      headers,
      body: JSON.stringify({ checkpoint_id: cid, workspace_id: 'ws-http', owner_user_id: 'alice' }),
    });
    assert.equal(diffRes.status, 200);
    const diffBody = (await diffRes.json()) as { diffs: Array<{ path: string; diff: string }>; external_ops_not_rolled_back: boolean };
    assert.equal(diffBody.external_ops_not_rolled_back, true);
    assert.equal(diffBody.diffs.length, 1);

    const restoreNoConfirm = await fetch(`http://127.0.0.1:${port}/session/s-http/checkpoints/restore`, {
      method: 'POST',
      headers,
      body: JSON.stringify({ checkpoint_id: cid, workspace_id: 'ws-http', owner_user_id: 'alice' }),
    });
    assert.equal(restoreNoConfirm.status, 400);

    const restoreOk = await fetch(`http://127.0.0.1:${port}/session/s-http/checkpoints/restore`, {
      method: 'POST',
      headers,
      body: JSON.stringify({ checkpoint_id: cid, workspace_id: 'ws-http', owner_user_id: 'alice', take_pre_restore_snapshot: true }),
    });
    assert.equal(restoreOk.status, 200);
    const restoreBody = (await restoreOk.json()) as { ok: boolean; restored: string[]; protection_checkpoint_id: string; external_ops_not_rolled_back: boolean };
    assert.equal(restoreBody.ok, true);
    assert.deepEqual(restoreBody.restored, ['cfg.yaml']);
    assert.ok(restoreBody.protection_checkpoint_id);
    assert.equal(restoreBody.external_ops_not_rolled_back, true);
    assert.equal(readFileSync(join(wsCwd, 'cfg.yaml'), 'utf8'), 'replicas: 2\n');
    await new Promise((r) => setTimeout(r, 30));
    assert.equal(bffCheckpointPosts, 0, 'HTTP /checkpoints/snapshot must not double-notify Go /api/agent/internal/checkpoints');
  } finally {
    child.kill('SIGTERM');
    await new Promise<void>((r) => child.once('exit', () => r()));
    await new Promise<void>((r) => mockBff.close(() => r()));
    rmSync(root, { recursive: true, force: true });
  }
});
