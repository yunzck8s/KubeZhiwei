import test from 'node:test';
import assert from 'node:assert/strict';
import { TurnUsageTracker } from '../src/usage.ts';
import {
  createThinkTagSplitter,
  createThreadOutputRouter,
  isNativeClaudeModel,
  resolveThinkingConfig,
  splitThinkText,
} from '../src/thinking.ts';
import { createPiStreamMapper } from '../src/harness/pi/streamMapper.ts';
import { buildScopedSystemPrompt } from '../src/chatScope.ts';

test('TurnUsageTracker merges message_start and message_end without zero overwrite', () => {
  const tracker = new TurnUsageTracker({ model: 'claude-sonnet-4-6', contextWindow: 200000, startedAt: 1000 });
  tracker.onMessageStart({
    id: 'msg-1',
    usage: {
      input_tokens: 1200,
      cache_read_input_tokens: 28000,
      cache_creation_input_tokens: 1500,
      output_tokens: 1,
    },
  });
  // message_end arrives with updated output_tokens and zeroed input_tokens
  tracker.onAssistantMessage({ usage: {
    input_tokens: 0,
    cache_read_input_tokens: 0,
    output_tokens: 420,
  } });
  // assistant message arrives with all-zero usage on quirky gateway: must not overwrite non-zero values
  tracker.onAssistantMessage({
    id: 'msg-1',
    usage: { input_tokens: 0, output_tokens: 0 },
  });

  const cu = tracker.buildStreamContextUsage();
  assert.ok(cu);
  assert.equal(cu.input_tokens, 1200);
  assert.equal(cu.cache_read_input_tokens, 28000);
  assert.equal(cu.cache_creation_input_tokens, 1500);
  assert.equal(cu.output_tokens, 420);
  assert.equal(cu.total_context_tokens, 31120);
  assert.equal(cu.context_window, 200000);
  assert.equal(cu.percentage, 15.6);
  assert.equal(cu.source, 'stream_usage');
});

test('TurnUsageTracker handles compact_boundary and excludes tool execution from decode_duration_ms', () => {
  const tracker = new TurnUsageTracker({ model: 'deepseek-v4-pro', contextWindow: 1000000, startedAt: 1000 });
  tracker.onMessageStart({ id: 'm1', usage: { input_tokens: 500, output_tokens: 0 } });
  tracker.onOutputDelta(1400); // ttft = 400ms
  tracker.onMessageStop(2400); // decode 1 = 1000ms
  tracker.onAssistantMessage({ usage: { output_tokens: 50 } });

  // Simulate 5000ms tool execution / approval gap before second API call
  tracker.onMessageStart({ id: 'm2', usage: { input_tokens: 1000, output_tokens: 0 } });
  tracker.onOutputDelta(7400);
  tracker.onMessageStop(8400); // decode 2 = 1000ms
  tracker.onAssistantMessage({ usage: { output_tokens: 67 } });

  const compact = tracker.onCompactBoundary({ trigger: 'auto', pre_tokens: 180000, post_tokens: 42000 } as {
    pre_tokens?: number;
    post_tokens?: number;
  });
  assert.ok(compact);
  assert.equal(compact.total_context_tokens, 42000);
  assert.equal(compact.source, 'compact_boundary');

  // Zero-token compact_boundary must return null and preserve prior latestUsage
  assert.equal(tracker.onCompactBoundary({ pre_tokens: 0, post_tokens: 0 }), null);
  assert.equal(tracker.getLatestUsage().input_tokens, 42000);

  const finalUsage = tracker.buildFinalUsage({ input_tokens: 0, output_tokens: 0 });
  assert.equal(finalUsage.output_tokens, 117);

  const timing = tracker.buildDoneTimingMetrics(
    { duration_api_ms: 3500 },
    finalUsage.output_tokens,
    8400,
  );
  assert.equal(timing.ttft_ms, 400);
  assert.equal(timing.decode_duration_ms, 2000);
  assert.equal(timing.tokens_per_sec, 58.5);
  assert.equal(compact.context_window, 1000000);

  // Fallback decode duration when no stream deltas occurred
  const fallbackTracker = new TurnUsageTracker({ model: 'deepseek-v4-pro', startedAt: 1000 });
  const fbTiming = fallbackTracker.buildDoneTimingMetrics({ duration_api_ms: 2500, ttft_ms: 500 }, 100);
  assert.equal(fbTiming.decode_duration_ms, 2000);
  assert.equal(fbTiming.tokens_per_sec, 50);
});

test('Pi context usage requires a sample and does not invent an unknown context window', () => {
  const tracker = new TurnUsageTracker({ model: 'unknown' });
  assert.equal(tracker.buildStreamContextUsage(), null);
  tracker.onMessageStart({ usage: { input_tokens: 42 } });
  const cu = tracker.buildStreamContextUsage();
  assert.equal(cu?.context_window, 0);
  assert.equal(cu?.total_context_tokens, 42);
  assert.equal(cu?.percentage, undefined);
});

test('isNativeClaudeModel and resolveThinkingConfig distinguish Claude vs third-party endpoints', () => {
  assert.equal(isNativeClaudeModel('claude-opus-4-6', 'https://api.anthropic.com'), true);
  assert.equal(isNativeClaudeModel('claude-sonnet-4-6', ''), true);
  assert.equal(isNativeClaudeModel('deepseek-v4-pro', 'https://api.deepseek.com/anthropic'), false);
  assert.equal(isNativeClaudeModel('claude-3-5-sonnet', 'https://api.deepseek.com/anthropic'), false);
  assert.equal(isNativeClaudeModel('qwen3-coder-plus', 'https://dashscope.aliyuncs.com/apps/anthropic'), false);
  assert.equal(isNativeClaudeModel('glm-5.3', 'https://open.bigmodel.cn/api/anthropic'), false);
  assert.equal(isNativeClaudeModel('kimi-k3[1m]', 'https://api.moonshot.cn/anthropic'), false);
  assert.equal(isNativeClaudeModel('MiniMax-M2.5', 'https://api.minimaxi.com/anthropic'), false);
  assert.equal(isNativeClaudeModel('qwen2.5:14b', 'http://localhost:11434'), false);

  assert.deepEqual(
    resolveThinkingConfig({ model: 'claude-opus-4-6', baseUrl: 'https://api.anthropic.com', effort: 'high' }),
    { type: 'adaptive', display: 'summarized' },
  );
  assert.deepEqual(
    resolveThinkingConfig({ model: 'claude-opus-4-6', baseUrl: 'https://api.anthropic.com', effort: 'medium' }),
    { type: 'adaptive', display: 'summarized' },
  );
  assert.deepEqual(
    resolveThinkingConfig({ model: 'qwen3-coder-plus', baseUrl: 'https://dashscope.aliyuncs.com/apps/anthropic', effort: 'low' }),
    { type: 'enabled', display: 'summarized', budgetTokens: 4096 },
  );
  assert.deepEqual(
    resolveThinkingConfig({ model: 'qwen3.8-max', baseUrl: 'https://dashscope.aliyuncs.com/apps/anthropic', effort: 'medium' }),
    { type: 'enabled', display: 'summarized', budgetTokens: 8192 },
  );
  assert.deepEqual(
    resolveThinkingConfig({ model: 'deepseek-v4-pro', baseUrl: 'https://api.deepseek.com/anthropic', effort: 'high' }),
    { type: 'enabled', display: 'summarized', budgetTokens: 12288 },
  );
  assert.deepEqual(
    resolveThinkingConfig({ model: 'MiniMax-M2.5', baseUrl: 'https://api.minimaxi.com/anthropic', effort: 'max' }),
    { type: 'enabled', display: 'summarized', budgetTokens: 24576 },
  );
  assert.deepEqual(
    resolveThinkingConfig({ model: 'deepseek-v4-pro', baseUrl: 'https://api.deepseek.com/anthropic', thinkingType: 'disabled' }),
    { type: 'disabled' },
  );

  // Explicit isNativeAnthropic flag overrides URL/model heuristics (Go LLM Router clears base_url)
  assert.equal(isNativeClaudeModel('claude-opus-4-6', '', false), false);
  assert.equal(isNativeClaudeModel('deepseek-v4-pro', 'http://10.0.0.1:19090/api/agent/internal/llm-router/tok', true), true);
  assert.deepEqual(
    resolveThinkingConfig({
      model: 'claude-opus-4-6',
      baseUrl: 'http://10.0.0.1:19090/api/agent/internal/llm-router/tok',
      isNativeAnthropic: false,
      effort: 'low',
    }),
    { type: 'enabled', display: 'summarized', budgetTokens: 4096 },
  );
  assert.deepEqual(
    resolveThinkingConfig({
      model: 'deepseek-v4-pro',
      baseUrl: 'http://10.0.0.1:19090/api/agent/internal/llm-router/tok',
      isNativeAnthropic: true,
      effort: 'high',
    }),
    { type: 'adaptive', display: 'summarized' },
  );
});

test('createThinkTagSplitter and createThreadOutputRouter handle chunked <think> tags and non-delta fallback', () => {
  const splitter = createThinkTagSplitter();
  const out = [
    ...splitter.push('前导<thi'),
    ...splitter.push('nk>推理一'),
    ...splitter.push('半</thi'),
    ...splitter.push('nk><td>正文</td>'),
    ...splitter.flush(),
  ];
  assert.deepEqual(out, [
    { kind: 'text', text: '前导' },
    { kind: 'thinking', text: '推理一' },
    { kind: 'thinking', text: '半' },
    { kind: 'text', text: '<td>正文</td>' },
  ]);

  assert.deepEqual(splitThinkText('<think>思考</think>结论'), [
    { kind: 'thinking', text: '思考' },
    { kind: 'text', text: '结论' },
  ]);

  const emitted: Array<{ event: string; data: { text: string; parent_id: string | null } }> = [];
  const router = createThreadOutputRouter((e) => emitted.push(e));
  // Case 1: content_block_start carries initial text/thinking, block 0+1 streamed -> assistant fallback skips them
  router.handleStreamTextAndThinking(null, { type: 'message_start' });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 0,
    content_block: { type: 'thinking', thinking: 'start-think' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 1,
    content_block: { type: 'text', text: 'start-text' },
  });
  router.consumeAssistantFallback(null, [
    { type: 'thinking', thinking: 'start-think' },
    { type: 'text', text: 'start-text' },
  ]);
  assert.deepEqual(emitted, [
    { event: 'thinking_delta', data: { text: 'start-think', parent_id: null } },
    { event: 'message_delta', data: { text: 'start-text', parent_id: null } },
  ]);

  // Case 2: non-streaming assistant message (no stream deltas) emits thinking + <think>-split text
  emitted.length = 0;
  router.consumeAssistantFallback(null, [
    { type: 'thinking', thinking: 'block-think' },
    { type: 'text', text: '<think>inline-think</think>final-answer' },
  ]);
  assert.deepEqual(emitted, [
    { event: 'thinking_delta', data: { text: 'block-think', parent_id: null } },
    { event: 'thinking_delta', data: { text: 'inline-think', parent_id: null } },
    { event: 'message_delta', data: { text: 'final-answer', parent_id: null } },
  ]);
});

test('system prompts instruct progressive Chinese narration before and between tool batches', () => {
  const fullPrompt = buildScopedSystemPrompt();
  const scopedPrompt = buildScopedSystemPrompt({ allow_platform_shell: false, allowed_mcp_tools: ['mcp__kubea__get_events'] });
  assert.ok(fullPrompt.includes('渐进式过程播报'));
  assert.ok(scopedPrompt.includes('渐进式过程播报'));
});

test('TurnUsageTracker migrates synthetic __msg_ key and preserves 1M configuredContextWindow', () => {
  const tracker = new TurnUsageTracker({ model: 'deepseek-v4-pro', contextWindow: 1000000, startedAt: 1000 });
  tracker.onMessageStart({});
  tracker.onAssistantMessage({ usage: { input_tokens: 1000, output_tokens: 50 } });
  tracker.onAssistantMessage({ id: 'real-msg-1', usage: { input_tokens: 1000, output_tokens: 80 } });
  const acc = tracker.getAccumulatedUsage();
  assert.equal(acc.input_tokens, 1000);
  assert.equal(acc.output_tokens, 80);

  // Tool-only step decode timing
  tracker.onOutputDelta(1500);
  tracker.onMessageStop(2500);
  const timing = tracker.buildDoneTimingMetrics({ duration_api_ms: 2000 }, 80, 2500);
  assert.equal(timing.ttft_ms, 500);
  assert.equal(timing.decode_duration_ms, 1000);

  tracker.onMessageStart({ usage: { input_tokens: 100000 } });
  const cu = tracker.buildStreamContextUsage();
  assert.ok(cu);
  assert.equal(cu.context_window, 1000000);
  assert.equal(cu.percentage, 10.0);
});

test('unclosed <think> tag resets on block/message flush without poisoning next message', () => {
  const emitted: Array<{ event: string; data: { text: string; parent_id: string | null } }> = [];
  const router = createThreadOutputRouter((e) => emitted.push(e));
  router.handleStreamTextAndThinking(null, { type: 'message_start' });
  // Emit text inside unclosed <think> so splitter buffer becomes empty while inThinking=true
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 0,
    delta: { type: 'text_delta', text: '<think>partial thought' },
  });
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 0 });
  router.handleStreamTextAndThinking(null, { type: 'message_start' });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 0,
    delta: { type: 'text_delta', text: '最终正常回答' },
  });
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 0 });
  assert.deepEqual(emitted, [
    { event: 'thinking_delta', data: { text: 'partial thought', parent_id: null } },
    { event: 'message_delta', data: { text: '最终正常回答', parent_id: null } },
  ]);
});

test('createThreadOutputRouter deduplicates SDK per-block assistant messages emitted before content_block_stop', () => {
  const emitted: Array<{ event: string; data: { text: string; parent_id: string | null } }> = [];
  const router = createThreadOutputRouter((e) => emitted.push(e));

  router.handleStreamTextAndThinking(null, { type: 'message_start' });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 0,
    content_block: { type: 'thinking', thinking: '' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 0,
    delta: { type: 'thinking_delta', thinking: '先检查 ' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 0,
    delta: { type: 'thinking_delta', thinking: 'Pod 状态。' },
  });
  // SDK 0.3.234 emits per-block assistant message (index 0 in content array) right before content_block_stop 0
  router.consumeAssistantFallback(null, [{ type: 'thinking', thinking: '先检查 Pod 状态。' }]);
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 0 });

  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 1,
    content_block: { type: 'text', text: '' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 1,
    delta: { type: 'text_delta', text: '正在查看 ' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 1,
    delta: { type: 'text_delta', text: 'Pod 列表。' },
  });
  // SDK emits per-block assistant message (local i = 0, SSE index = 1) right before content_block_stop 1
  router.consumeAssistantFallback(null, [{ type: 'text', text: '正在查看 Pod 列表。' }]);
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 1 });

  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 2,
    content_block: { type: 'tool_use' },
  });
  router.consumeAssistantFallback(null, [{ type: 'tool_use' }]);
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 2 });
  router.handleStreamTextAndThinking(null, { type: 'message_stop' });

  assert.deepEqual(emitted, [
    { event: 'thinking_delta', data: { text: '先检查 ', parent_id: null } },
    { event: 'thinking_delta', data: { text: 'Pod 状态。', parent_id: null } },
    { event: 'message_delta', data: { text: '正在查看 ', parent_id: null } },
    { event: 'message_delta', data: { text: 'Pod 列表。', parent_id: null } },
  ]);
});

test('createThreadOutputRouter deduplicates multi-step turns (thinking+text+tool_use then thinking+text)', () => {
  const emitted: Array<{ event: string; data: { text: string; parent_id: string | null } }> = [];
  const router = createThreadOutputRouter((e) => emitted.push(e));

  // Step 1: thinking + text + tool_use
  router.handleStreamTextAndThinking(null, { type: 'message_start' });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 0,
    content_block: { type: 'thinking', thinking: '' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 0,
    delta: { type: 'thinking_delta', thinking: 'step1-think' },
  });
  router.consumeAssistantFallback(null, [{ type: 'thinking', thinking: 'step1-think' }]);
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 0 });

  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 1,
    content_block: { type: 'text', text: '' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 1,
    delta: { type: 'text_delta', text: 'step1-text' },
  });
  router.consumeAssistantFallback(null, [{ type: 'text', text: 'step1-text' }]);
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 1 });

  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 2,
    content_block: { type: 'tool_use' },
  });
  router.consumeAssistantFallback(null, [{ type: 'tool_use' }]);
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 2 });
  router.handleStreamTextAndThinking(null, { type: 'message_stop' });

  // Step 2: thinking + text
  router.handleStreamTextAndThinking(null, { type: 'message_start' });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 0,
    content_block: { type: 'thinking', thinking: '' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 0,
    delta: { type: 'thinking_delta', thinking: 'step2-think' },
  });
  router.consumeAssistantFallback(null, [{ type: 'thinking', thinking: 'step2-think' }]);
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 0 });

  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 1,
    content_block: { type: 'text', text: '' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 1,
    delta: { type: 'text_delta', text: 'step2-text' },
  });
  router.consumeAssistantFallback(null, [{ type: 'text', text: 'step2-text' }]);
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 1 });
  router.handleStreamTextAndThinking(null, { type: 'message_stop' });

  assert.deepEqual(emitted, [
    { event: 'thinking_delta', data: { text: 'step1-think', parent_id: null } },
    { event: 'message_delta', data: { text: 'step1-text', parent_id: null } },
    { event: 'thinking_delta', data: { text: 'step2-think', parent_id: null } },
    { event: 'message_delta', data: { text: 'step2-text', parent_id: null } },
  ]);
});

test('createThreadOutputRouter deduplicates per-block assistant messages arriving after content_block_stop and message_stop', () => {
  const emitted: Array<{ event: string; data: { text: string; parent_id: string | null } }> = [];
  const router = createThreadOutputRouter((e) => emitted.push(e));

  router.handleStreamTextAndThinking(null, { type: 'message_start' });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 0,
    content_block: { type: 'thinking', thinking: '' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 0,
    delta: { type: 'thinking_delta', thinking: '思考片段' },
  });
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 0 });

  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 1,
    content_block: { type: 'text', text: '' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 1,
    delta: { type: 'text_delta', text: '  正文片段  ' },
  });
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 1 });
  router.handleStreamTextAndThinking(null, { type: 'message_stop' });

  // Both per-block assistant messages arrive after message_stop
  router.consumeAssistantFallback(null, [{ type: 'thinking', thinking: '思考片段' }]);
  router.consumeAssistantFallback(null, [{ type: 'text', text: '正文片段' }]);

  assert.deepEqual(emitted, [
    { event: 'thinking_delta', data: { text: '思考片段', parent_id: null } },
    { event: 'message_delta', data: { text: '  正文片段  ', parent_id: null } },
  ]);
});

test('createThreadOutputRouter emits non-streaming fallback and partial fallback when a block received zero deltas', () => {
  const emitted: Array<{ event: string; data: { text: string; parent_id: string | null } }> = [];
  const router = createThreadOutputRouter((e) => emitted.push(e));

  // Pure non-streaming fallback (no stream_events)
  router.consumeAssistantFallback(null, [
    { type: 'thinking', thinking: 'pure-think' },
    { type: 'text', text: 'pure-text' },
  ]);

  assert.deepEqual(emitted, [
    { event: 'thinking_delta', data: { text: 'pure-think', parent_id: null } },
    { event: 'message_delta', data: { text: 'pure-text', parent_id: null } },
  ]);

  // Partial fallback (per-block assistant): block 0 starts empty thinking with zero deltas, block 1 streams text
  emitted.length = 0;
  router.handleStreamTextAndThinking(null, { type: 'message_start' });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 0,
    content_block: { type: 'thinking', thinking: '' },
  });
  router.consumeAssistantFallback(null, [{ type: 'thinking', thinking: 'fallback-think' }]);
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 0 });

  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 1,
    content_block: { type: 'text', text: '' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 1,
    delta: { type: 'text_delta', text: 'streamed-answer' },
  });
  router.consumeAssistantFallback(null, [{ type: 'text', text: 'streamed-answer' }]);
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 1 });
  router.handleStreamTextAndThinking(null, { type: 'message_stop' });

  assert.deepEqual(emitted, [
    { event: 'thinking_delta', data: { text: 'fallback-think', parent_id: null } },
    { event: 'message_delta', data: { text: 'streamed-answer', parent_id: null } },
  ]);

  // Partial fallback (multi-block assistant at message_stop): block 0 empty thinking, block 1 streamed text
  emitted.length = 0;
  router.handleStreamTextAndThinking(null, { type: 'message_start' });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 0,
    content_block: { type: 'thinking', thinking: '' },
  });
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 0 });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 1,
    content_block: { type: 'text', text: '' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 1,
    delta: { type: 'text_delta', text: 'streamed-answer-2' },
  });
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 1 });
  router.handleStreamTextAndThinking(null, { type: 'message_stop' });
  router.consumeAssistantFallback(null, [
    { type: 'thinking', thinking: 'fallback-think-2' },
    { type: 'text', text: 'streamed-answer-2' },
  ]);

  assert.deepEqual(emitted, [
    { event: 'message_delta', data: { text: 'streamed-answer-2', parent_id: null } },
    { event: 'thinking_delta', data: { text: 'fallback-think-2', parent_id: null } },
  ]);
});

test('createThreadOutputRouter isolates subagent parentId interleaved with main thread', () => {
  const emitted: Array<{ event: string; data: { text: string; parent_id: string | null } }> = [];
  const router = createThreadOutputRouter((e) => emitted.push(e));

  router.handleStreamTextAndThinking(null, { type: 'message_start' });
  router.handleStreamTextAndThinking('sub-1', { type: 'message_start' });

  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 0,
    content_block: { type: 'thinking', thinking: '' },
  });
  router.handleStreamTextAndThinking('sub-1', {
    type: 'content_block_start',
    index: 0,
    content_block: { type: 'text', text: '' },
  });

  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 0,
    delta: { type: 'thinking_delta', thinking: 'main-think' },
  });
  router.handleStreamTextAndThinking('sub-1', {
    type: 'content_block_delta',
    index: 0,
    delta: { type: 'text_delta', text: 'sub-text' },
  });

  router.consumeAssistantFallback('sub-1', [{ type: 'text', text: 'sub-text' }]);
  router.handleStreamTextAndThinking('sub-1', { type: 'content_block_stop', index: 0 });
  router.handleStreamTextAndThinking('sub-1', { type: 'message_stop' });

  router.consumeAssistantFallback(null, [{ type: 'thinking', thinking: 'main-think' }]);
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 0 });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_start',
    index: 1,
    content_block: { type: 'text', text: '' },
  });
  router.handleStreamTextAndThinking(null, {
    type: 'content_block_delta',
    index: 1,
    delta: { type: 'text_delta', text: 'main-text' },
  });
  router.consumeAssistantFallback(null, [{ type: 'text', text: 'main-text' }]);
  router.handleStreamTextAndThinking(null, { type: 'content_block_stop', index: 1 });
  router.handleStreamTextAndThinking(null, { type: 'message_stop' });

  assert.deepEqual(emitted, [
    { event: 'thinking_delta', data: { text: 'main-think', parent_id: null } },
    { event: 'message_delta', data: { text: 'sub-text', parent_id: 'sub-1' } },
    { event: 'message_delta', data: { text: 'main-text', parent_id: null } },
  ]);
});

test('Pi emits max_turns_paused with accumulated usage and last step context', () => {
  const events: Array<{ event: string; data: unknown }> = [];
  const mapper = createPiStreamMapper({
    model: 'deepseek-v4-pro', contextWindow: 128000, sessionId: 'session', sdkSessionId: 'pi:session',
    workspaceCwd: '/work', emit: (e) => events.push(e),
  });
  const tracker = mapper.getUsageTracker();
  mapper.handleEvent({ type: 'turn_start' });
  tracker.onMessageStart({ id: 'm-1', usage: { input_tokens: 10000, cache_read_input_tokens: 20000, cache_creation_input_tokens: 500, output_tokens: 3200 } });
  mapper.handleEvent({ type: 'turn_start' });
  tracker.onMessageStart({ id: 'm-2', usage: { input_tokens: 2000, cache_read_input_tokens: 4000, cache_creation_input_tokens: 500, output_tokens: 300 } });
  mapper.emitMaxTurnsPaused(45210, 2);
  assert.equal(events.some((e) => e.event === 'error'), false);
  const paused = events.find((e) => e.event === 'max_turns_paused');
  assert.ok(paused, 'expected max_turns_paused event');
  assert.deepEqual(paused.data, {
    sdk_session_id: 'pi:session',
    num_turns: 2,
    max_turns: 2,
    usage: {
      input_tokens: 12000,
      cache_read_input_tokens: 24000,
      cache_creation_input_tokens: 1000,
      output_tokens: 3500,
    },
    context_usage: {
      input_tokens: 2000,
      cache_read_input_tokens: 4000,
      cache_creation_input_tokens: 500,
      output_tokens: 300,
      total_context_tokens: 6800,
      context_window: 128000,
      percentage: 5.3,
      source: 'stream_usage',
    },
    duration_ms: 45210,
  });
});
