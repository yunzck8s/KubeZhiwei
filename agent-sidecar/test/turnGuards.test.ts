import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildToolCallSignature,
  createStepUsageTracker,
  createTurnGuard,
  isFailingOrEmptyToolResponse,
} from '../src/turnGuards.ts';

test('buildToolCallSignature normalizes key order and isFailingOrEmptyToolResponse detects errors/empty outputs', () => {
  assert.equal(
    buildToolCallSignature('mcp__kubea__query_logs', { namespace: 'prod', keyword: 'timeout' }),
    buildToolCallSignature('mcp__kubea__query_logs', { keyword: 'timeout', namespace: 'prod' }),
  );

  assert.equal(isFailingOrEmptyToolResponse(''), true);
  assert.equal(isFailingOrEmptyToolResponse('[]'), true);
  assert.equal(isFailingOrEmptyToolResponse('{}'), true);
  assert.equal(isFailingOrEmptyToolResponse({ content: [{ type: 'text', text: 'ERROR: pod not found' }] }), true);
  assert.equal(isFailingOrEmptyToolResponse({ isError: true, content: 'boom' }), true);
  assert.equal(isFailingOrEmptyToolResponse('Command output [exit code: 1]'), true);
  assert.equal(isFailingOrEmptyToolResponse({ content: [{ type: 'text', text: 'Pod api-0 Running' }] }), false);
});

test('createTurnGuard injects 80% convergence hint once on main thread and breaks 3x identical failing loops', () => {
  const guard = createTurnGuard({ maxTurns: 10 });

  for (let i = 0; i < 7; i++) {
    guard.advanceStep();
  }
  assert.equal(guard.getStep(), 7);
  assert.equal(
    guard.recordPostToolUse('mcp__kubea__get_events', { namespace: 'default' }, 'ok: 2 events'),
    null,
  );

  // Step 8 == 80% of 10 -> triggers convergence hint once
  guard.advanceStep();
  const at80 = guard.recordPostToolUse('mcp__kubea__get_events', { namespace: 'default' }, 'ok: 1 event');
  assert.ok(at80);
  assert.equal(typeof at80.additionalContext, 'string');
  assert.match(at80.additionalContext ?? '', /80%/);

  // Next main step does not re-emit 80% hint on healthy tool call
  guard.advanceStep();
  assert.equal(
    guard.recordPostToolUse('mcp__kubea__get_pod_detail', { name: 'api-0' }, 'Ready=True'),
    null,
  );

  // Subagent thread never triggers main-thread 80% convergence hint, but has isolated loop detection
  assert.equal(
    guard.recordPostToolUse('mcp__kubea__query_logs', { pod: 'api-0' }, 'ERROR: empty', { agentId: 'sub-a' }),
    null,
  );
  assert.equal(
    guard.recordPostToolUse('mcp__kubea__query_logs', { pod: 'api-0' }, 'ERROR: empty', { agentId: 'sub-a' }),
    null,
  );
  const subLoop = guard.recordPostToolUse(
    'mcp__kubea__query_logs',
    { pod: 'api-0' },
    '',
    { agentId: 'sub-a' },
  );
  assert.ok(subLoop);
  assert.match(subLoop.additionalContext ?? '', /连续 3 次/);

  // Main thread loop detection is independent of subagent failures
  assert.equal(
    guard.recordPostToolUse('mcp__kubea__query_logs', { pod: 'api-0' }, '[]'),
    null,
  );
  assert.equal(
    guard.recordPostToolUse('mcp__kubea__query_logs', { pod: 'api-0' }, '[]'),
    null,
  );
  const mainLoop = guard.recordPostToolUse('mcp__kubea__query_logs', { pod: 'api-0' }, 'ERROR: timeout');
  assert.ok(mainLoop);
  assert.match(mainLoop.additionalContext ?? '', /死循环阻断/);
});

test('createStepUsageTracker isolates main and subagent step_usage payloads', () => {
  const tracker = createStepUsageTracker();

  tracker.onMessageStart(null, {
    input_tokens: 1500,
    cache_read_input_tokens: 8000,
    cache_creation_input_tokens: 400,
    output_tokens: 1,
  });
  tracker.onMessageStart('sub-tool-1', {
    input_tokens: 300,
    cache_read_input_tokens: 0,
    cache_creation_input_tokens: 100,
    output_tokens: 1,
  });

  tracker.onMessageDelta('sub-tool-1', { output_tokens: 120 });
  const subStep = tracker.onMessageStop('sub-tool-1');
  assert.deepEqual(subStep, {
    parent_id: 'sub-tool-1',
    role_kind: 'subagent',
    input_tokens: 300,
    cache_read_input_tokens: 0,
    cache_creation_input_tokens: 100,
    output_tokens: 120,
  });

  tracker.onMessageDelta(null, { output_tokens: 260 });
  const mainStep = tracker.onMessageStop(null);
  assert.deepEqual(mainStep, {
    parent_id: null,
    role_kind: 'main',
    input_tokens: 1500,
    cache_read_input_tokens: 8000,
    cache_creation_input_tokens: 400,
    output_tokens: 260,
  });
});
