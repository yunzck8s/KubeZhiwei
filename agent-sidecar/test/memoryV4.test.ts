import assert from 'node:assert/strict';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { buildScopedSystemPrompt, checkScopedToolDecision, filterMcpAllowedTools, type ExecutionScope } from '../src/chatScope.ts';
import { createCompactionTracker } from '../src/harness/pi/compaction.ts';
import { memoryReceipt, projectMemoryHistory, withoutMemoryTools } from '../src/harness/pi/memoryHistory.ts';
import { buildTurnAllowedKubeaToolSet } from '../src/harness/pi/mcpBridge.ts';
import { filterUnattendedRegisteredTools } from '../src/harness/pi/permissionGateShell.ts';
import { entriesToHistoryMessages } from '../src/harness/pi/sessionStore.ts';
import { platformPolicy, seedPlatformPolicy } from '../src/platformPolicy.ts';
import { KUBEA_MCP_MEMORY_TOOLS } from '../src/remediationPermissions.ts';

test('M01: platform policy storage enforces bytes, CAS, explicit clear, fallback and no-clobber seeds', async t => {
  const dir = await mkdtemp(join(tmpdir(), 'kubea-policy-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const empty = await platformPolicy(dir);
  assert.equal(empty.revision, 1);
  const exact = '中'.repeat(2730) + 'ab';
  const saved = await platformPolicy(dir, { expected_revision: empty.revision, content: exact });
  await seedPlatformPolicy(dir);
  assert.equal((await platformPolicy(dir)).content, exact);
  for (const request of [{ content: exact }, { expected_revision: saved.revision }, { content: '', expected_revision: saved.revision }, { content: exact + 'z', expected_revision: saved.revision }]) {
    await assert.rejects(platformPolicy(dir, request), { status: 400 });
  }
  const race = await Promise.allSettled(['one', 'two'].map(content => platformPolicy(dir, { content, expected_revision: saved.revision })));
  assert.equal(race.filter(r => r.status === 'fulfilled').length, 1);
  assert.equal(race.find(r => r.status === 'rejected')?.reason.status, 409);
  const winner = await platformPolicy(dir);
  assert.equal(winner.previous_claude_md, exact);
  const restored = await platformPolicy(dir, { expected_revision: winner.revision, restore_previous: true });
  assert.equal(restored.content, exact);
  assert.equal(await readFile(join(dir, 'CLAUDE.md'), 'utf8'), exact);
  await writeFile(join(dir, 'CLAUDE.md'), exact + 'x');
  const fallback = await platformPolicy(dir);
  assert.equal(fallback.effective_revision, winner.revision);
  assert.equal(fallback.content, winner.content);
  assert.ok(fallback.warning);
  await writeFile(join(dir, 'CLAUDE.md.previous.json'), '{}');
  assert.equal((await platformPolicy(dir)).degraded, true);
  const cleared = await platformPolicy(dir, { expected_revision: fallback.revision, content: '', confirm_clear: true });
  assert.equal(cleared.content, '');
  assert.equal(cleared.degraded, false);
});

test('M02: tool registration, discovery, prompts and invocation respect the same scope', () => {
  const all = [...KUBEA_MCP_MEMORY_TOOLS];
  const reads = all.slice(0, 3);
  const scope: ExecutionScope = { user_id: 'user', auth_mode: 'interactive', scope_version: 2,
    is_super_admin: true, allow_platform_shell: true, allowed_mcp_tools: all };
  for (const [override, expected] of [
    [{}, all],
    [{ memory_disabled: true }, []],
    [{ user_id: '' }, []],
    [{ personal_memory_disabled: true, system_kind: 'investigate' }, [reads[2]]],
    [{ personal_memory_disabled: true }, [reads[2]]],
    [{ memory_write_blocked: true }, reads],
    [{ auth_mode: 'watch' }, [reads[2]]],
    [{ auth_mode: 'schedule' }, [reads[2]]],
    [{ permission_mode: 'plan' }, reads],
    [{ read_only_ceiling: true }, all.slice(0, 5)],
    [{ allowed_mcp_tools: [reads[1]] }, [reads[1]]],
    [{ allowed_mcp_tools: [] }, []],
  ] as const) {
    const actual = { ...scope, ...override } as ExecutionScope;
    assert.deepEqual(filterMcpAllowedTools(all, actual), expected);
    assert.deepEqual(filterUnattendedRegisteredTools(all.map(name => ({ name })), actual).map(t => t.name), expected);
    const prompt = buildScopedSystemPrompt(actual);
    const registered = buildTurnAllowedKubeaToolSet({ scope: actual });
    for (const name of all) {
      const allowed = (expected as readonly string[]).includes(name);
      assert.equal(registered.has(name), allowed, name);
      assert.equal(!checkScopedToolDecision(name, actual).denyReason, allowed, name);
      assert.equal(prompt.includes(name.slice('mcp__kubea__'.length)), allowed, name);
    }
  }
  assert.match(buildScopedSystemPrompt(scope), /禁止自主写入/);
  assert.match(buildScopedSystemPrompt({ ...scope, auto_memory_enabled: true }), /tool_use_id/);
});

test('M03: old paired memory messages and untrusted summaries never reach model, compacted history or readback', async () => {
  const input = [
    { role: 'user', content: 'keep user history' },
    { role: 'assistant', content: [
      { type: 'toolCall', id: 'a', name: 'mcp__kubea__personal_memory_write', arguments: { content: 'private-marker' } },
      { type: 'toolCall', id: 'b', name: 'mcp__kubea__get_events', arguments: {} },
    ] },
    { role: 'toolResult', toolCallId: 'a', toolName: 'mcp__kubea__personal_memory_write', content: [{ type: 'text', text: 'private-marker' }], details: 'private-marker' },
    { role: 'toolResult', toolCallId: 'b', toolName: 'mcp__kubea__get_events', content: [{ type: 'text', text: 'keep result' }] },
    { role: 'assistant', content: [{ type: 'text', text: 'keep answer' }] },
    { role: 'user', content: 'next' },
    { role: 'assistant', content: [{ type: 'text', text: 'done' }] },
  ];
  const entries = input.map((payload, i) => ({ entry_type: 'message', payload, seq: i + 1, entry_id: String(i), parent_id: '', session_id: 'a', user_id: 'b', created_at: '' }));
  for (const value of [input.map(memoryReceipt), projectMemoryHistory(entries), entriesToHistoryMessages(entries), withoutMemoryTools(input)]) {
    const json = JSON.stringify(value);
    assert.doesNotMatch(json, /private-marker/);
    assert.match(json, /keep user history/);
    assert.match(json, /keep result/);
    assert.match(json, /keep answer/);
  }
  assert.match(JSON.stringify(input), /private-marker/);
  const reused = withoutMemoryTools([...input,
    { role: 'assistant', content: [{ type: 'toolCall', id: 'a', name: 'Read', arguments: {} }] },
    { role: 'toolResult', toolCallId: 'a', toolName: 'Read', content: [{ type: 'text', text: 'keep reused ID' }] },
  ]);
  assert.match(JSON.stringify(reused), /keep reused ID/);
  assert.doesNotMatch(JSON.stringify(reused), /private-marker/);
  const tracker = createCompactionTracker([{ ...entries[0], entry_type: 'compaction', payload: { covered: 1, message: { role: 'user', content: 'private-marker' } } }]);
  const scoped = withoutMemoryTools(input);
  assert.deepEqual(tracker.restoreContext(scoped), scoped);
  let seen = '';
  await tracker.transform(input, { force: true, contextWindow: 8000,
    mainSummarize: async text => { seen = text; return 'clean summary'; } });
  assert.ok(tracker.pending);
  const reopened = createCompactionTracker([{ ...entries[0], entry_type: 'compaction', payload: tracker.pending }]);
  assert.match(JSON.stringify(reopened.restoreContext(scoped)), /next/);
  assert.ok(seen);
  assert.doesNotMatch(seen, /private-marker/);
});
