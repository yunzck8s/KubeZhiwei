import assert from 'node:assert/strict';
import { mkdtemp, rm, stat } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import {
  computeStablePayloadSha256, createLocalSessionStore, restoreAgentMessageFromPayload, SessionEntryConflictError,
  type PiSessionEntry,
} from '../src/harness/pi/sessionStore.ts';
import { StepCommitter } from '../src/harness/pi/stepCommitter.ts';
import { fitPersistedImages } from '../src/harness/pi/sessionImageBudget.ts';

const MiB = 1024 * 1024;
const sid = 'pi:local-images';
const user = 'alice';
const image = (size: number) => ({ type: 'image', mimeType: 'image/png', data: 'A'.repeat(size) });
function message(entry: PiSessionEntry) {
  return entry.payload as {
    content: { type: string; text: string; data: string }[];
    _kubea_payload_sha256: string;
  };
}

test('image fitting retains smaller blocks and recalculates digests after multiple omissions', () => {
  const entry: PiSessionEntry = {
    session_id: sid, user_id: user, seq: 1, entry_id: 'step-multiple', parent_id: '',
    entry_type: 'message', created_at: new Date().toISOString(),
    payload: { role: 'user', content: [image(2048), image(12000), image(8192)] },
  };
  const fitted = fitPersistedImages([entry], 4096);
  assert.ok(Buffer.byteLength(JSON.stringify(fitted)) <= 4096);
  assert.deepEqual(message(fitted[0]).content.map((b) => b.type), ['image', 'text', 'text']);
  assert.equal(message(fitted[0])._kubea_payload_sha256, computeStablePayloadSha256('message', fitted[0].payload));
  assert.deepEqual(message(entry).content.map((b) => b.type), ['image', 'image', 'image']);
});

test('local JSONL budgets images across steps and preserves retries, text and terminal entries', async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'pi-images-'));
  t.after(() => rm(dir, { recursive: true, force: true, maxRetries: 3 }));
  const local = createLocalSessionStore(dir);
  const committer = new StepCommitter({
    sessionStore: local, sessionId: 'local-images', sdkSessionId: sid, effectiveUserId: user, turnId: 'turn-1',
    initialParentId: '', initialMaxSeq: 0, contextLength: 0,
    mainModel: { name: 'm', provider: 'anthropic', api: 'anthropic-messages' }, thinkingDisplay: 'summarized',
  });
  const messages = [];
  const submitted: PiSessionEntry[] = [];
  for (let i = 0; i < 4; i++) {
    const block = image(MiB);
    messages.push({ role: 'user', content: [{ type: 'text', text: '截图' + i }, block] });
    const result = await committer.commitStep({ allTurnMessages: messages });
    submitted.push(...result.committed);
    assert.equal(block.data.length, MiB);
    assert.equal(messages[i].content[1], block);
  }
  const final = await committer.commitStep({
    allTurnMessages: [...messages, { role: 'assistant', content: [{ type: 'text', text: '已完成' }] }],
    finalize: { status: 'completed' },
  });
  const reopened = createLocalSessionStore(dir);
  const entries = await reopened.listEntries(sid, user);
  assert.equal(entries.length, 6);
  assert.equal(message(entries[0]).content[1].type, 'image');
  const omitted = message(entries[3]);
  assert.equal(omitted.content[0].text, '截图3');
  assert.match(omitted.content[1].text, /图片数据已省略持久化/);
  assert.equal(omitted._kubea_payload_sha256, computeStablePayloadSha256('message', omitted));
  assert.deepEqual(restoreAgentMessageFromPayload(omitted), { role: 'user', content: omitted.content });
  assert.equal(message(entries[4]).content[0].text, '已完成');
  assert.equal(entries[5].entry_type, 'turn_terminal');
  assert.equal((entries[5].payload as { final_entry_id: string }).final_entry_id, final.finalEntryId);
  assert.equal(await reopened.appendEntries(sid, user, submitted), 0);
  assert.equal(await reopened.appendEntries(sid, user, entries), 0);
  const changed = structuredClone(submitted[3]);
  message(changed).content[1].data = 'B'.repeat(MiB);
  await assert.rejects(reopened.appendEntries(sid, user, [changed]), SessionEntryConflictError);
  assert.ok((await stat(join(dir, 'users', user, 'local-images.jsonl'))).size < 4 * MiB);
});

test('images cannot exhaust space needed by subsequent text, and text-only overflow stays atomic', async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'pi-images-'));
  t.after(() => rm(dir, { recursive: true, force: true, maxRetries: 3 }));
  const local = createLocalSessionStore(dir);
  const entry = (seq: number, content: unknown): PiSessionEntry => ({
    session_id: sid, user_id: user, seq, entry_id: 'step-' + seq, parent_id: seq > 1 ? 'step-' + (seq - 1) : '',
    entry_type: 'message', payload: { role: 'user', content }, created_at: new Date().toISOString(),
  });
  await local.appendEntries(sid, user, [entry(1, '中'.repeat(MiB))]);
  await local.appendEntries(sid, user, [entry(2, [image(900 * 1024)])]);
  await local.appendEntries(sid, user, [entry(3, 'x'.repeat(256 * 1024))]);
  await assert.rejects(local.appendEntries(sid, user, [entry(4, 'x'.repeat(MiB))]), /exceeded/);
  const saved = await local.listEntries(sid, user);
  assert.equal(saved.length, 3);
  assert.match(message(saved[1]).content[0].text, /图片数据已省略持久化/);
  assert.equal((saved[2].payload as { content: string }).content.length, 256 * 1024);
});
