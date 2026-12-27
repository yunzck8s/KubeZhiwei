import assert from 'node:assert/strict';
import test from 'node:test';
import {
  buildToolCallSignature,
  createTurnGuard,
  normalizeThreadKey,
} from '../src/turnGuards.ts';

test('buildToolCallSignature strips volatile keys while preserving pagination and window progress', () => {
  // Volatile keys stripped
  assert.equal(
    buildToolCallSignature('mcp__kubea__query_logs', {
      namespace: 'prod',
      pod: 'api-0',
      query: 'timeout',
      since: '2026-12-23T00:00:00Z',
      timestamp: 1700000000,
      now: '2026-12-23T00:01:00Z',
      request_id: 'req-1',
    }),
    buildToolCallSignature('mcp__kubea__query_logs', {
      namespace: 'prod',
      pod: 'api-0',
      query: 'timeout',
      since: '2026-12-23T00:05:00Z',
      timestamp: 1700000999,
      now: '2026-12-23T00:06:00Z',
      request_id: 'req-2',
    }),
  );

  // Meaningful pagination/window keys preserved
  const progressPairs: Array<[Record<string, unknown>, Record<string, unknown>]> = [
    [{ offset: 0, limit: 50 }, { offset: 50, limit: 50 }],
    [{ page: 1, limit: 20 }, { page: 2, limit: 20 }],
    [{ cursor: 'c1' }, { cursor: 'c2' }],
    [{ start: 100, end: 200 }, { start: 200, end: 300 }],
    [{ namespace: 'ns-a', pod: 'p1' }, { namespace: 'ns-b', pod: 'p1' }],
    [{ namespace: 'ns-a', pod: 'p1' }, { namespace: 'ns-a', pod: 'p2' }],
    [{ query: 'err1' }, { query: 'err2' }],
  ];
  for (const [a, b] of progressPairs) {
    assert.notEqual(
      buildToolCallSignature('mcp__kubea__query_logs', a),
      buildToolCallSignature('mcp__kubea__query_logs', b),
      `must preserve difference between ${JSON.stringify(a)} and ${JSON.stringify(b)}`,
    );
  }
});

test('legitimate pagination walking offsets/pages/cursors is never falsely stopped', () => {
  const guard = createTurnGuard({ maxTurns: 30 });
  for (let i = 0; i < 8; i++) {
    guard.advanceStep();
    const res = guard.recordPostToolUse(
      'mcp__kubea__query_logs',
      { namespace: 'prod', pod: 'api-0', offset: i * 100, limit: 100, since: `t-${i}`, now: Date.now() + i },
      '[]',
    );
    assert.equal(res, null, `pagination offset ${i * 100} must not trip loop guard`);
    assert.equal(guard.isHardStopped(), false);
  }
});

test('consecutive loop warns at 3x (ignoring volatile timestamps), hard-blocks at 5x, and latches stop state', () => {
  const guard = createTurnGuard({ maxTurns: 20 });

  for (let i = 1; i <= 2; i++) {
    assert.equal(
      guard.recordPostToolUse('mcp__kubea__query_logs', { pod: 'api-0', timestamp: i }, 'ERROR: timeout'),
      null,
    );
  }
  const at3 = guard.recordPostToolUse('mcp__kubea__query_logs', { pod: 'api-0', timestamp: 3 }, 'ERROR: timeout');
  assert.ok(at3);
  assert.equal(at3.hardBlock, undefined);
  assert.equal(guard.isHardStopped(), false);

  const at4 = guard.recordPostToolUse('mcp__kubea__query_logs', { pod: 'api-0', timestamp: 4 }, 'ERROR: timeout');
  assert.ok(at4);
  assert.equal(at4.hardBlock, undefined);

  const at5 = guard.recordPostToolUse('mcp__kubea__query_logs', { pod: 'api-0', timestamp: 5 }, 'ERROR: timeout');
  assert.ok(at5);
  assert.equal(at5.hardBlock, true);
  assert.ok(at5.blockReason && at5.blockReason.includes('硬停止'));

  // Latch check: isHardStopped remains true even after consumePendingBlock clears pending once
  assert.equal(guard.isHardStopped(), true);
  assert.equal(guard.recordBeforeToolCall('mcp__kubea__get_events', {}).block, true);
  const consumed = guard.consumePendingBlock();
  assert.equal(consumed, at5.blockReason);
  assert.equal(guard.consumePendingBlock(), null);
  assert.equal(guard.isHardStopped(), true);
  assert.equal(guard.recordBeforeToolCall('mcp__kubea__get_events', {}).block, true);
});

test('A -> B -> A -> B oscillation without progress warns then hard-blocks; with progress does not', () => {
  const guard = createTurnGuard({ maxTurns: 20 });
  const aInput = { namespace: 'prod', pod: 'a' };
  const bInput = { namespace: 'prod', pod: 'b' };

  // Progressing A/B alternation must NOT trigger oscillation guard
  for (let i = 0; i < 4; i++) {
    assert.equal(guard.recordPostToolUse('mcp__kubea__get_pod_detail', aInput, `state-a-${i}`), null);
    assert.equal(guard.recordPostToolUse('mcp__kubea__get_pod_detail', bInput, `state-b-${i}`), null);
  }
  assert.equal(guard.isHardStopped(), false);

  // Now stuck A -> B -> A -> B without progress on subagent thread
  const sub = 'sub-osc';
  assert.equal(guard.recordPostToolUse('mcp__kubea__get_pod_detail', aInput, 'same-a', { agentId: sub }), null);
  assert.equal(guard.recordPostToolUse('mcp__kubea__get_pod_detail', bInput, 'same-b', { agentId: sub }), null);
  assert.equal(guard.recordPostToolUse('mcp__kubea__get_pod_detail', aInput, 'same-a', { agentId: sub }), null);

  const oscWarn = guard.recordPostToolUse('mcp__kubea__get_pod_detail', bInput, 'same-b', { agentId: sub });
  assert.ok(oscWarn);
  assert.match(oscWarn.additionalContext, /震荡/);
  assert.equal(oscWarn.hardBlock, undefined);
  assert.equal(guard.isHardStopped(sub), false);

  assert.ok(guard.recordPostToolUse('mcp__kubea__get_pod_detail', aInput, 'same-a', { agentId: sub }));
  const oscBlock = guard.recordPostToolUse('mcp__kubea__get_pod_detail', bInput, 'same-b', { agentId: sub });
  assert.ok(oscBlock);
  assert.equal(oscBlock.hardBlock, true);
  assert.equal(guard.isHardStopped(sub), true);
  assert.equal(guard.isHardStopped(), false);
  assert.equal(normalizeThreadKey(undefined), '__main__');
  assert.ok(guard.consumePendingBlock(sub));
  assert.equal(guard.consumePendingBlock(sub), null);
  assert.equal(guard.isHardStopped(sub), true);
});

test('per-thread counters and explicit subagent budget convergence are isolated', () => {
  const guard = createTurnGuard({ maxTurns: 10 });
  guard.registerThreadBudget('sub-1', 5);

  for (let i = 0; i < 3; i++) guard.advanceStep('sub-1');
  assert.equal(guard.getStep('sub-1'), 3);
  assert.equal(guard.getStep(), 0);
  assert.equal(guard.recordPostToolUse('mcp__kubea__get_events', { p: 1 }, 'ok-1', { agentId: 'sub-1' }), null);

  // Step 4/5 = 80% triggers convergence on sub-1 without affecting main
  guard.advanceStep('sub-1');
  const subHint = guard.recordPostToolUse('mcp__kubea__get_events', { p: 2 }, 'ok-2', { agentId: 'sub-1' });
  assert.ok(subHint);
  assert.match(subHint.additionalContext, /80%/);
  assert.equal(guard.getStep(), 0);
});

test('countConsecutiveNoProgress breaks cleanly on error->success recovery and success->single-error transitions', () => {
  // (a) 4 errors followed by a succeeding recovery call must NOT hard-block
  const g1 = createTurnGuard({ maxTurns: 20 });
  const input = { namespace: 'prod', pod: 'api-0' };
  for (let i = 0; i < 2; i++) assert.equal(g1.recordPostToolUse('mcp__kubea__get_pod_detail', input, 'ERROR: timeout'), null);
  assert.ok(g1.recordPostToolUse('mcp__kubea__get_pod_detail', input, 'ERROR: timeout'));
  assert.ok(g1.recordPostToolUse('mcp__kubea__get_pod_detail', input, 'ERROR: timeout'));
  assert.equal(g1.isHardStopped(), false);

  const recovered = g1.recordPostToolUse('mcp__kubea__get_pod_detail', input, 'Pod api-0 Running');
  assert.equal(recovered, null, 'recovery success after 4 errors must reset consecutive streak');
  assert.equal(g1.isHardStopped(), false);

  // (b) 4 progressing successes followed by a single transient error must NOT hard-block
  const g2 = createTurnGuard({ maxTurns: 20 });
  for (let i = 1; i <= 4; i++) {
    assert.equal(g2.recordPostToolUse('mcp__kubea__get_pod_detail', input, `seq:${i}`), null);
  }
  const singleErr = g2.recordPostToolUse('mcp__kubea__get_pod_detail', input, 'ERROR: transient 502');
  assert.equal(singleErr, null, 'single transient error after 4 successes must NOT trip hardBlock');
  assert.equal(g2.isHardStopped(), false);
});
