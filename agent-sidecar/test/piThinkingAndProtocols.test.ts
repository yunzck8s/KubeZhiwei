import assert from 'node:assert/strict';
import test from 'node:test';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import { compactMessagesIfNeeded } from '../src/harness/pi/compaction.ts';
import {
  buildPiModel,
  createProtocolStreamFn,
  readHttpStatus,
  resolvePiThinkingLevel,
} from '../src/harness/pi/models.ts';
import {
  MAX_THINKING_BUDGET_TOKENS,
  MIN_THINKING_BUDGET_TOKENS,
  resolveThinkingConfig,
  supportsAdaptiveThinking,
} from '../src/thinking.ts';
import { classifyPiError } from '../src/harness/pi/piHarness.ts';
import {
  attachPayloadProvenance,
  entriesToHistoryMessages,
  restoreAgentMessageFromPayload,
  type PiSessionEntry,
} from '../src/harness/pi/sessionStore.ts';
import { createPiStreamMapper } from '../src/harness/pi/streamMapper.ts';
import {
  computeSubagentAuditEventId,
  createSubagentTool,
  type SubagentExecutedToolAudit,
} from '../src/harness/pi/subagentTool.ts';
import type { SseEvent } from '../src/harness/types.ts';

function sseResponse(events: string[], status = 200): Response {
  return new Response(events.join(''), {
    status,
    headers: { 'content-type': 'text/event-stream' },
  });
}

test('H4: native adaptive Anthropic uses compat.forceAdaptiveThinking, top-level thinkingLevelMap, max=32768, and display=omitted', async (t) => {
  const captured: Array<Record<string, unknown>> = [];
  t.mock.method(globalThis, 'fetch', async (_input: RequestInfo | URL, init?: RequestInit) => {
    captured.push(JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>);
    return sseResponse([
      'event: message_start\ndata: {"type":"message_start","message":{"id":"m1","role":"assistant","content":[],"usage":{"input_tokens":10,"output_tokens":1}}}\n\n',
      'event: message_delta\ndata: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}\n\n',
      'event: message_stop\ndata: {"type":"message_stop"}\n\n',
    ]);
  });

  const model = buildPiModel({
    apiProtocol: 'anthropic-messages',
    baseUrl: 'https://api.anthropic.com',
    modelName: 'claude-sonnet-4-6',
    isNativeAnthropic: true,
    usingLlmRouter: false,
    role: 'main',
    effort: 'max',
    thinkingType: 'adaptive',
    thinkingDisplay: 'omitted',
  });
  const mAny = model as unknown as { compat?: { forceAdaptiveThinking?: boolean }; thinkingLevelMap?: Record<string, string> };
  assert.equal(mAny.compat?.forceAdaptiveThinking, true);
  assert.equal(mAny.thinkingLevelMap?.max, 'max');
  assert.equal(model.maxTokens, 32768);

  const thinking = resolvePiThinkingLevel({
    apiProtocol: 'anthropic-messages',
    model: 'claude-sonnet-4-6',
    baseUrl: 'https://api.anthropic.com',
    isNativeAnthropic: true,
    effort: 'max',
    thinkingType: 'adaptive',
    thinkingDisplay: 'omitted',
  });
  assert.equal(thinking.isAdaptive, true);
  assert.equal(thinking.level, 'max');
  assert.equal(thinking.budgets, undefined);

  const stream = createProtocolStreamFn({ apiKey: 'sk-test', maxRetries: 0, thinkingDisplay: 'omitted' });
  const out = await stream(
    model,
    { messages: [{ role: 'user', content: 'hi', timestamp: Date.now() }] },
    { reasoning: 'max' },
  );
  await out.result();

  assert.equal(captured.length, 1);
  assert.equal(captured[0].max_tokens, 32768);
  assert.deepEqual(captured[0].output_config, { effort: 'max' });
  assert.deepEqual(captured[0].thinking, { type: 'adaptive', display: 'omitted' });
});

test('H4: classic budget Anthropic handles max=24576, low+6000 custom budget, small window guard, and omitted display', async (t) => {
  const captured: Array<Record<string, unknown>> = [];
  t.mock.method(globalThis, 'fetch', async (_input: RequestInfo | URL, init?: RequestInit) => {
    captured.push(JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>);
    return sseResponse([
      'event: message_start\ndata: {"type":"message_start","message":{"id":"m1","role":"assistant","content":[],"usage":{"input_tokens":10,"output_tokens":1}}}\n\n',
      'event: message_delta\ndata: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}\n\n',
      'event: message_stop\ndata: {"type":"message_stop"}\n\n',
    ]);
  });

  // 1) max effort -> budgets.high = 24576, maxTokens = 32768, NO forceAdaptiveThinking/thinkingLevelMap
  const maxModel = buildPiModel({
    apiProtocol: 'anthropic-messages',
    baseUrl: 'https://gateway.example.com',
    modelName: 'deepseek-r1',
    isNativeAnthropic: false,
    usingLlmRouter: true,
    role: 'main',
    effort: 'max',
  });
  const maxAny = maxModel as unknown as { compat?: unknown; thinkingLevelMap?: unknown };
  assert.equal(maxAny.compat, undefined);
  assert.equal(maxAny.thinkingLevelMap, undefined);
  assert.equal(maxModel.maxTokens, 32768);

  const maxThinking = resolvePiThinkingLevel({
    apiProtocol: 'anthropic-messages',
    model: 'deepseek-r1',
    baseUrl: 'https://gateway.example.com',
    isNativeAnthropic: false,
    effort: 'max',
  });
  assert.equal(maxThinking.budgets?.high, 24576);

  const stream = createProtocolStreamFn({ apiKey: 'tok', maxRetries: 0, thinkingDisplay: 'omitted' });
  await (await stream(
    maxModel,
    { messages: [{ role: 'user', content: 'hi', timestamp: Date.now() }] },
    { reasoning: 'max', thinkingBudgets: maxThinking.budgets },
  )).result();

  // 2) low effort + custom 6000 budget -> sends 6000 (not 4096)
  const lowModel = buildPiModel({
    apiProtocol: 'anthropic-messages',
    baseUrl: 'https://gateway.example.com',
    modelName: 'deepseek-r1',
    isNativeAnthropic: false,
    usingLlmRouter: true,
    role: 'main',
    effort: 'low',
    thinkingBudgetTokens: 6000,
  });
  const lowThinking = resolvePiThinkingLevel({
    apiProtocol: 'anthropic-messages',
    model: 'deepseek-r1',
    baseUrl: 'https://gateway.example.com',
    isNativeAnthropic: false,
    effort: 'low',
    thinkingBudgetTokens: 6000,
  });
  assert.deepEqual(lowThinking.budgets, { low: 6000, medium: 6000, high: 6000 });
  await (await stream(
    lowModel,
    { messages: [{ role: 'user', content: 'hi', timestamp: Date.now() }] },
    { reasoning: 'low', thinkingBudgets: lowThinking.budgets },
  )).result();

  // 3) Small context window (5000) -> max_tokens <= 2048 disables thinking completely (no 902/1024 400)
  const smallModel = buildPiModel({
    apiProtocol: 'anthropic-messages',
    baseUrl: 'https://gateway.example.com',
    modelName: 'deepseek-r1',
    isNativeAnthropic: false,
    contextWindow: 5000,
    usingLlmRouter: true,
    role: 'main',
    effort: 'max',
  });
  await (await stream(
    smallModel,
    { messages: [{ role: 'user', content: 'hi', timestamp: Date.now() }] },
    { reasoning: 'max', thinkingBudgets: maxThinking.budgets },
  )).result();

  assert.equal(captured.length, 3);
  assert.equal(captured[0].max_tokens, 32768);
  assert.deepEqual(captured[0].thinking, { type: 'enabled', budget_tokens: 24576, display: 'omitted' });
  assert.deepEqual(captured[1].thinking, { type: 'enabled', budget_tokens: 6000, display: 'omitted' });
  assert.equal((captured[2].max_tokens as number) <= 2048, true);
  assert.equal('thinking' in captured[2], false);

  // Summary/review omit effort. Above 2048 the SDK sends an explicit disabled
  // flag which K3.2 Flash rejects even though the router hides the model ID.
  for (const name of ['k3.2-flash', 'deepseek-r1']) {
    const helper = buildPiModel({
      apiProtocol: 'anthropic-messages', modelName: name, role: 'main',
      baseUrl: 'https://gateway.example.com', usingLlmRouter: true,
    });
    await (await stream(helper, {
      messages: [{ role: 'user', content: 'fixture', timestamp: Date.now() }],
    }, { maxTokens: 3072 })).result();
  }
  assert.equal(captured[3].max_tokens, 3072);
  assert.equal('thinking' in captured[3], false);
  assert.equal((captured[4].thinking as { type: string }).type, 'disabled');
});

test('H4: OpenAI & Google use effort-appropriate maxTokens (16384/32768) with no thinkingLevelMap.max pollution; Google preserves signatures on same-model resume and rewrites sentinel', async (t) => {
  const captured: Array<{ url: string; body: Record<string, unknown> }> = [];
  t.mock.method(globalThis, 'fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
    captured.push({ url, body: JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown> });
    return Response.json({ error: { message: 'mock stop' } }, { status: 400 });
  });

  const oaiComp = buildPiModel({
    apiProtocol: 'openai-completions',
    baseUrl: 'http://127.0.0.1:1/router',
    modelName: 'gpt-4.1',
    usingLlmRouter: true,
    role: 'main',
    effort: 'max',
  });
  assert.equal(oaiComp.maxTokens, 32768);
  assert.equal((oaiComp as unknown as { thinkingLevelMap?: unknown }).thinkingLevelMap, undefined);

  const oaiResp = buildPiModel({
    apiProtocol: 'openai-responses',
    baseUrl: 'http://127.0.0.1:1/router',
    modelName: 'gpt-5',
    usingLlmRouter: true,
    role: 'main',
    effort: 'max',
  });
  assert.equal(oaiResp.maxTokens, 32768);
  assert.equal((oaiResp as unknown as { thinkingLevelMap?: unknown }).thinkingLevelMap, undefined);

  const googleModel = buildPiModel({
    apiProtocol: 'google-generative-ai',
    baseUrl: 'http://127.0.0.1:1/router',
    modelName: 'gemini-3-flash-preview',
    usingLlmRouter: true,
    role: 'sub',
    effort: 'high',
  });
  assert.equal(googleModel.maxTokens, 16384);
  assert.equal(googleModel.id, '__kubea_sub__');
  assert.equal((googleModel as unknown as { thinkingLevelMap?: unknown }).thinkingLevelMap, undefined);

  const zeroUsage = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } };
  const sigTextSame = Buffer.from('same-text-sig').toString('base64');
  const sigToolSame = Buffer.from('same-tool-sig').toString('base64');
  const sigTextOld = Buffer.from('old-text-sig').toString('base64');
  const sigToolOld = Buffer.from('old-tool-sig').toString('base64');
  const sigTextUnknown = Buffer.from('unknown-text-sig').toString('base64');
  // Trusted provenance same-model assistant message (textSignature + thoughtSignature)
  const sameModelStored = attachPayloadProvenance(
    {
      role: 'assistant',
      provider: 'google',
      api: 'google-generative-ai',
      model: '__kubea_sub__',
      content: [
        { type: 'text', text: 'checking', textSignature: sigTextSame },
        { type: 'toolCall', id: 'tc-1', name: 'get_events', arguments: {}, thoughtSignature: sigToolSame },
      ],
      usage: zeroUsage,
      stopReason: 'toolUse',
      timestamp: 1,
    },
    { provider: 'google', api: 'google-generative-ai', model: 'gemini-3-flash-preview', thinking_display: 'summarized' },
  );
  // Different model provenance
  const diffModelStored = attachPayloadProvenance(
    {
      role: 'assistant',
      provider: 'google',
      api: 'google-generative-ai',
      model: '__kubea_sub__',
      content: [
        { type: 'text', text: 'old-model', textSignature: sigTextOld },
        { type: 'toolCall', id: 'tc-2', name: 'get_events', arguments: {}, thoughtSignature: sigToolOld },
      ],
      usage: zeroUsage,
      stopReason: 'toolUse',
      timestamp: 2,
    },
    { provider: 'google', api: 'google-generative-ai', model: 'gemini-2.5-flash', thinking_display: 'summarized' },
  );
  // Unknown legacy sentinel without provenance (must NOT be blindly relabeled!)
  const unknownLegacy = {
    role: 'assistant',
    provider: 'google',
    api: 'google-generative-ai',
    model: '__kubea_sub__',
    content: [
      { type: 'text', text: 'legacy-unknown', textSignature: sigTextUnknown },
    ],
    usage: zeroUsage,
    stopReason: 'stop',
    timestamp: 3,
  };

  const stream = createProtocolStreamFn({ apiKey: 'tok', maxRetries: 0, thinkingDisplay: 'omitted' });
  await (await stream(
    googleModel,
    {
      messages: [
        { role: 'user', content: 'start', timestamp: 0 },
        restoreAgentMessageFromPayload(sameModelStored) as never,
        { role: 'toolResult', toolCallId: 'tc-1', toolName: 'get_events', content: [{ type: 'text', text: 'ok' }], isError: false, timestamp: 1 } as never,
        restoreAgentMessageFromPayload(diffModelStored) as never,
        { role: 'toolResult', toolCallId: 'tc-2', toolName: 'get_events', content: [{ type: 'text', text: 'ok2' }], isError: false, timestamp: 2 } as never,
        restoreAgentMessageFromPayload(unknownLegacy) as never,
        { role: 'user', content: 'continue', timestamp: 4 },
      ],
    },
    { reasoning: 'high' },
  )).result();

  assert.equal(captured.length, 1);
  assert.ok(captured[0].url.includes('/__kubea_sub__:streamGenerateContent'), 'sentinel URL rewrite failed');
  const genCfg = (captured[0].body.generationConfig ?? {}) as { thinkingConfig?: { includeThoughts?: boolean } };
  assert.equal(genCfg.thinkingConfig?.includeThoughts, false);
  const serialized = JSON.stringify(captured[0].body.contents);
  assert.equal(serialized.includes(sigTextSame), true, 'same-model textSignature must survive');
  assert.equal(serialized.includes(sigToolSame), true, 'same-model thoughtSignature must survive');
  assert.equal(serialized.includes(sigTextOld), false, 'cross-model textSignature must drop');
  assert.equal(serialized.includes(sigToolOld), false, 'cross-model thoughtSignature must drop');
  assert.equal(serialized.includes(sigTextUnknown), false, 'unknown provenance signature must drop');
});

test('M3: subagent strips <think> from deltas, finalText, summary, tool return, and aborted output; sessionStore respects omitted on readback', async () => {
  const events: SseEvent[] = [];
  const makeSubStream = (text: string) => () => {
    const s = createAssistantMessageEventStream();
    const msg: AssistantMessage = {
      role: 'assistant',
      content: [{ type: 'text', text }],
      api: 'anthropic-messages',
      provider: 'anthropic',
      model: 'sub-model',
      usage: { input: 5, output: 5, cacheRead: 0, cacheWrite: 0, totalTokens: 10, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
      stopReason: 'stop',
      timestamp: Date.now(),
    };
    queueMicrotask(() => {
      s.push({ type: 'start', partial: msg });
      // Split <think> across chunks
      s.push({ type: 'text_delta', contentIndex: 0, delta: '<thi', partial: msg });
      s.push({ type: 'text_delta', contentIndex: 0, delta: 'nk>SECRET_REASONING</thi', partial: msg });
      s.push({ type: 'text_delta', contentIndex: 0, delta: 'nk>VISIBLE_RESULT', partial: msg });
      s.push({ type: 'done', reason: 'stop', message: msg });
      s.end();
    });
    return s;
  };

  const tool = createSubagentTool({
    specs: {
      'k8s-inspector': {
        name: 'k8s-inspector',
        description: 'inspect',
        systemPrompt: 'sys',
        maxTurns: 2,
        tools: [],
      },
    },
    subModel: buildPiModel({ apiProtocol: 'anthropic-messages', modelName: 'sub-model', usingLlmRouter: false, role: 'sub' }),
    streamFn: makeSubStream('<think>SECRET_REASONING</think>VISIBLE_RESULT'),
    thinkingLevel: 'low',
    thinkingDisplay: 'omitted',
    modelLabel: 'sub-model',
    allTools: [],
    emit: (e) => events.push(e),
  });

  const res = await tool.execute('call-sub-1', { subagent_type: 'k8s-inspector', prompt: 'check pods' });
  const returnedText = (res.content[0] as { text: string }).text;
  assert.equal(returnedText, 'VISIBLE_RESULT');
  assert.equal(events.some((e) => e.event === 'thinking_delta'), false);
  const msgDeltas = events.filter((e) => e.event === 'message_delta').map((e) => (e.data as { text: string }).text).join('');
  assert.equal(msgDeltas, 'VISIBLE_RESULT');
  const doneEv = events.find((e) => e.event === 'subagent_done')?.data as { summary?: string };
  assert.equal(doneEv.summary, 'VISIBLE_RESULT');

  // sessionStore keeps signed thinking in raw payload, hides on omitted readback
  const rawPayload = attachPayloadProvenance(
    {
      role: 'assistant',
      content: [
        { type: 'thinking', thinking: 'INTERNAL_THOUGHT', thinkingSignature: 'sig-abc' },
        { type: 'text', text: '<think>INLINE</think>FINAL_ANSWER' },
      ],
    },
    { provider: 'anthropic', api: 'anthropic-messages', model: 'claude-sonnet-4-6', thinking_display: 'omitted' },
  );
  const entries: PiSessionEntry[] = [{
    session_id: 'pi:s1',
    user_id: 'u1',
    entry_id: 'e1',
    parent_id: '',
    seq: 1,
    entry_type: 'message',
    payload: rawPayload,
    created_at: new Date().toISOString(),
  }];
  // Raw payload preserved for resume
  assert.equal(((entries[0].payload as { content: Array<{ thinkingSignature?: string }> }).content[0]).thinkingSignature, 'sig-abc');
  const readback = entriesToHistoryMessages(entries);
  assert.equal(readback[0].thinking, undefined);
  assert.equal(readback[0].text, 'FINAL_ANSWER');
});

test('M4+M5: compaction emits {pre_tokens,post_tokens} once; injectable clock excludes tool wait from duration_api_ms; bare-text Google 503 classified via onResponse', async (t) => {
  // 1) Compaction -> mapper.onCompactBoundary -> single context_usage emission
  const events: SseEvent[] = [];
  const mapper = createPiStreamMapper({
    emit: (e) => events.push(e),
    sessionId: 's1',
    sdkSessionId: 'pi:s1',
    turnId: 't1',
    model: 'm1',
    contextWindow: 10000,
    workspaceCwd: '',
    startedAt: 0,
    getApiDurationMs: () => 250,
  });
  const longText = 'pod=api-0 ns=prod err=OOM '.repeat(300);
  const messages = Array.from({ length: 8 }, (_, i) =>
    i % 2 === 0
      ? { role: 'user' as const, content: `u ${i} ${longText}`, timestamp: i }
      : { role: 'assistant' as const, content: [{ type: 'text' as const, text: `a ${i} <think>drop</think> ${longText}` }], timestamp: i },
  );
  let boundaryCount = 0;
  await compactMessagesIfNeeded(messages as never, {
    contextWindow: 10000,
    reserveTokens: 2048,
    keepRecentTokens: 2048,
    summarize: async (txt) => {
      assert.equal(txt.includes('<think>drop</think>'), false);
      return '摘要';
    },
    onCompactBoundary: (meta) => {
      boundaryCount++;
      mapper.onCompactBoundary(meta);
    },
  });
  assert.equal(boundaryCount, 1);
  const cuEvents = events.filter((e) => e.event === 'context_usage');
  assert.equal(cuEvents.length, 1);
  assert.equal((cuEvents[0].data as { source?: string }).source, 'compact_boundary');

  mapper.emitDone(9000); // wall clock 9000ms including tool wait, API clock only 250ms
  const doneData = events.find((e) => e.event === 'done')?.data as { duration_ms: number; duration_api_ms: number };
  assert.equal(doneData.duration_ms, 9000);
  assert.equal(doneData.duration_api_ms, 250);

  // 2) Injectable clock + per-request isolated onResponse status for bare-text Google 503
  let fakeNow = 1000;
  const apiDurations: number[] = [];
  const httpErrors: Array<{ status: number; message?: string }> = [];
  t.mock.method(globalThis, 'fetch', async () => {
    fakeNow += 120;
    return Response.json({ error: { message: 'Service temporarily unavailable' } }, { status: 503 });
  });

  const stream = createProtocolStreamFn({
    apiKey: 'tok',
    maxRetries: 0,
    clock: () => fakeNow,
    onApiDuration: (d) => apiDurations.push(d),
    onHttpError: (info) => httpErrors.push(info),
  });
  const googleModel = buildPiModel({
    apiProtocol: 'google-generative-ai',
    baseUrl: 'http://127.0.0.1:1/router',
    modelName: 'gemini-3-flash-preview',
    usingLlmRouter: true,
    role: 'main',
  });
  const errMsg = await (await stream(googleModel, { messages: [{ role: 'user', content: 'hi', timestamp: 0 }] }, {})).result();
  assert.deepEqual(apiDurations, [120]);
  assert.equal(readHttpStatus(errMsg), 503);
  assert.equal(httpErrors[0]?.status, 503);
  const classified = classifyPiError(new Error(errMsg.errorMessage), readHttpStatus(errMsg));
  assert.equal(classified.code, 'provider_unavailable');
  assert.match(classified.message, /503/);
});

test('H-06: separates model capability from endpoint nativeness and clamps classic budget bounds (>=1024, <=ceiling)', async (t) => {
  assert.equal(supportsAdaptiveThinking('claude-haiku-4-5'), false);
  assert.equal(supportsAdaptiveThinking('claude-haiku-4-5-20251001'), false);
  assert.equal(supportsAdaptiveThinking('claude-opus-4-5'), false);
  assert.equal(supportsAdaptiveThinking('claude-sonnet-4-6'), true);
  assert.equal(supportsAdaptiveThinking('claude-opus-4-6'), true);
  assert.equal(supportsAdaptiveThinking('claude-opus-4-6-20260205'), true);

  const captured: Array<Record<string, unknown>> = [];
  t.mock.method(globalThis, 'fetch', async (_input: RequestInfo | URL, init?: RequestInit) => {
    captured.push(JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>);
    return sseResponse([
      'event: message_start\ndata: {"type":"message_start","message":{"id":"m1","role":"assistant","content":[],"usage":{"input_tokens":10,"output_tokens":1}}}\n\n',
      'event: message_delta\ndata: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}\n\n',
      'event: message_stop\ndata: {"type":"message_stop"}\n\n',
    ]);
  });

  // 1) claude-haiku-4-5 on native endpoint MUST NOT get adaptive or thinkingLevelMap.max
  const haikuModel = buildPiModel({
    apiProtocol: 'anthropic-messages',
    baseUrl: 'https://api.anthropic.com',
    modelName: 'claude-haiku-4-5',
    isNativeAnthropic: true,
    usingLlmRouter: false,
    role: 'sub',
    effort: 'max',
  });
  const haikuAny = haikuModel as unknown as { compat?: { forceAdaptiveThinking?: boolean }; thinkingLevelMap?: unknown };
  assert.equal(haikuAny.compat?.forceAdaptiveThinking, undefined);
  assert.equal(haikuAny.thinkingLevelMap, undefined);
  const haikuThinking = resolvePiThinkingLevel({
    apiProtocol: 'anthropic-messages',
    model: 'claude-haiku-4-5',
    baseUrl: 'https://api.anthropic.com',
    isNativeAnthropic: true,
    effort: 'max',
  });
  assert.equal(haikuThinking.isAdaptive, false);
  assert.equal(haikuThinking.budgets?.high, 24576);

  const stream = createProtocolStreamFn({ apiKey: 'sk-test', maxRetries: 0 });
  await (await stream(
    haikuModel,
    { messages: [{ role: 'user', content: 'hi', timestamp: Date.now() }] },
    { reasoning: 'max', thinkingBudgets: haikuThinking.budgets },
  )).result();

  // 2) claude-opus-4-6 on native endpoint DOES get adaptive + max
  const opusModel = buildPiModel({
    apiProtocol: 'anthropic-messages',
    baseUrl: 'https://api.anthropic.com',
    modelName: 'claude-opus-4-6',
    isNativeAnthropic: true,
    usingLlmRouter: false,
    role: 'main',
    effort: 'max',
  });
  assert.equal((opusModel as unknown as { compat?: { forceAdaptiveThinking?: boolean } }).compat?.forceAdaptiveThinking, true);
  assert.equal((opusModel as unknown as { thinkingLevelMap?: Record<string, string> }).thinkingLevelMap?.max, 'max');
  await (await stream(
    opusModel,
    { messages: [{ role: 'user', content: 'hi', timestamp: Date.now() }] },
    { reasoning: 'max' },
  )).result();

  // 3) Invalid budget_tokens = 1 is clamped to >= 1024 in BOTH resolver and onPayload (never sends 1!)
  const cfgOne = resolveThinkingConfig({
    model: 'claude-haiku-4-5',
    baseUrl: 'https://api.anthropic.com',
    isNativeAnthropic: true,
    effort: 'low',
    thinkingBudgetTokens: 1,
  });
  assert.deepEqual(cfgOne, { type: 'enabled', display: 'summarized', budgetTokens: MIN_THINKING_BUDGET_TOKENS });

  const piOne = resolvePiThinkingLevel({
    apiProtocol: 'anthropic-messages',
    model: 'claude-haiku-4-5',
    baseUrl: 'https://api.anthropic.com',
    isNativeAnthropic: true,
    effort: 'low',
    thinkingBudgetTokens: 1,
  });
  assert.deepEqual(piOne.budgets, {
    low: MIN_THINKING_BUDGET_TOKENS,
    medium: MIN_THINKING_BUDGET_TOKENS,
    high: MIN_THINKING_BUDGET_TOKENS,
  });

  // Even if caller bypasses resolvePiThinkingLevel and passes raw budget=1, onPayload clamps it >= 1024
  await (await stream(
    haikuModel,
    { messages: [{ role: 'user', content: 'hi', timestamp: Date.now() }] },
    { reasoning: 'low', thinkingBudgets: { low: 1, medium: 1, high: 1 } },
  )).result();

  // Over-ceiling budget is clamped to <= MAX_THINKING_BUDGET_TOKENS
  const piHuge = resolvePiThinkingLevel({
    apiProtocol: 'anthropic-messages',
    model: 'deepseek-r1',
    baseUrl: 'https://gateway.example.com',
    isNativeAnthropic: false,
    effort: 'high',
    thinkingBudgetTokens: 500_000,
  });
  assert.equal(piHuge.budgets?.high, MAX_THINKING_BUDGET_TOKENS);

  // Unknown non-catalog model on Pi path with isNativeAnthropic=true stays classic budget
  const unknownNative = resolvePiThinkingLevel({
    apiProtocol: 'anthropic-messages',
    model: 'custom-gateway-model',
    baseUrl: 'https://api.anthropic.com',
    isNativeAnthropic: true,
    effort: 'max',
  });
  assert.equal(unknownNative.isAdaptive, false);

  assert.equal(captured.length, 3);
  assert.deepEqual(captured[0].thinking, { type: 'enabled', budget_tokens: 24576, display: 'summarized' });
  assert.equal(captured[0].output_config, undefined);
  assert.deepEqual(captured[1].thinking, { type: 'adaptive', display: 'summarized' });
  assert.deepEqual(captured[1].output_config, { effort: 'max' });
  assert.deepEqual(captured[2].thinking, { type: 'enabled', budget_tokens: MIN_THINKING_BUDGET_TOKENS, display: 'summarized' });
});

test('H-06: compaction and subagent run one continuous think-tag splitter across consecutive text blocks', async () => {
  const secret = 'CROSS_BLOCK_SECRET_SENTINEL';
  const longPad = 'pod=api-0 ns=prod status=CrashLoop '.repeat(400);
  const messages = [
    { role: 'user' as const, content: `start ${longPad}`, timestamp: 1 },
    {
      role: 'assistant' as const,
      content: [
        { type: 'thinking' as const, thinking: 'SIGNED_NATIVE', thinkingSignature: 'sig-keep' },
        { type: 'text' as const, text: `before <thi` },
        { type: 'text' as const, text: `nk>${secret} ` },
        { type: 'text' as const, text: `more</thi` },
        { type: 'text' as const, text: `nk> after ${longPad}` },
      ],
      timestamp: 2,
    },
    {
      role: 'toolResult' as const,
      toolName: 'read_logs',
      content: [
        { type: 'text' as const, text: '<think>TOOL_' },
        { type: 'text' as const, text: `${secret}</think>CLEAN_TOOL_OUT` },
      ],
      timestamp: 3,
    },
    { role: 'user' as const, content: 'middle follow-up', timestamp: 4 },
    { role: 'assistant' as const, content: [{ type: 'text' as const, text: `mid reply ${longPad}` }], timestamp: 5 },
    { role: 'user' as const, content: 'recent question', timestamp: 6 },
  ];

  let capturedTranscript = '';
  const compactRes = await compactMessagesIfNeeded(messages as never, {
    contextWindow: 9000,
    reserveTokens: 2048,
    keepRecentTokens: 2048,
    summarize: async (txt) => {
      capturedTranscript = txt;
      return 'clean summary';
    },
  });
  assert.equal(compactRes.compacted, true, 'expected compaction to trigger');
  assert.equal(capturedTranscript.includes(secret), false, 'cross-block <think> leaked into compaction summary input');
  assert.equal(capturedTranscript.includes('CLEAN_TOOL_OUT'), true);
  // Original signed thinking block in storage untouched
  assert.equal(
    (messages[1].content[0] as { thinkingSignature?: string }).thinkingSignature,
    'sig-keep',
  );

  // Subagent message_end with <think> spanning consecutive content blocks
  const events: SseEvent[] = [];
  const subTool = createSubagentTool({
    specs: {
      'k8s-inspector': {
        name: 'k8s-inspector',
        description: 'inspect',
        systemPrompt: 'sys',
        maxTurns: 2,
        tools: [],
      },
    },
    subModel: buildPiModel({ apiProtocol: 'anthropic-messages', modelName: 'claude-haiku-4-5', usingLlmRouter: false, role: 'sub' }),
    streamFn: () => {
      const s = createAssistantMessageEventStream();
      const msg: AssistantMessage = {
        role: 'assistant',
        content: [
          { type: 'text', text: '<thi' },
          { type: 'text', text: `nk>${secret}` },
          { type: 'text', text: '</think>VISIBLE_MULTI_BLOCK' },
        ],
        api: 'anthropic-messages',
        provider: 'anthropic',
        model: 'claude-haiku-4-5',
        usage: { input: 2, output: 2, cacheRead: 0, cacheWrite: 0, totalTokens: 4, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
        stopReason: 'stop',
        timestamp: Date.now(),
      };
      queueMicrotask(() => {
        s.push({ type: 'start', partial: msg });
        s.push({ type: 'done', reason: 'stop', message: msg });
        s.end();
      });
      return s;
    },
    thinkingLevel: 'low',
    thinkingDisplay: 'omitted',
    modelLabel: 'haiku',
    allTools: [],
    emit: (e) => events.push(e),
  });
  const subRes = await subTool.execute('parent-multi', { subagent_type: 'k8s-inspector', prompt: 'go' });
  const returned = (subRes.content[0] as { text: string }).text;
  assert.equal(returned, 'VISIBLE_MULTI_BLOCK');
  assert.equal(returned.includes(secret), false);
  const doneSummary = (events.find((e) => e.event === 'subagent_done')?.data as { summary?: string }).summary ?? '';
  assert.equal(doneSummary.includes(secret), false);
});

test('H-05: subagent emits bounded 52-char turn-scoped auditEventId and settles pre-cancelled tools as decision=cancelled without durationMs', async () => {
  const idA1 = computeSubagentAuditEventId('sess-1', 'turn-A', 'parent-1', 'inner-1');
  const idA2 = computeSubagentAuditEventId('sess-1', 'turn-A', 'parent-1', 'inner-1');
  const idB1 = computeSubagentAuditEventId('sess-1', 'turn-B', 'parent-1', 'inner-1');
  assert.equal(idA1.length, 52);
  assert.match(idA1, /^evt_[0-9a-f]{48}$/);
  assert.equal(idA1, idA2);
  assert.notEqual(idA1, idB1);

  const ac = new AbortController();
  const audits: SubagentExecutedToolAudit[] = [];
  const subTool = createSubagentTool({
    specs: {
      'k8s-inspector': {
        name: 'k8s-inspector',
        description: 'inspect',
        systemPrompt: 'sys',
        maxTurns: 2,
        tools: ['slow_read'],
      },
    },
    subModel: buildPiModel({ apiProtocol: 'anthropic-messages', modelName: 'claude-haiku-4-5', usingLlmRouter: false, role: 'sub' }),
    streamFn: () => {
      const s = createAssistantMessageEventStream();
      const msg: AssistantMessage = {
        role: 'assistant',
        content: [{ type: 'toolCall', id: 'inner-cancel', name: 'slow_read', arguments: {} }],
        api: 'anthropic-messages',
        provider: 'anthropic',
        model: 'claude-haiku-4-5',
        usage: { input: 1, output: 1, cacheRead: 0, cacheWrite: 0, totalTokens: 2, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
        stopReason: 'toolUse',
        timestamp: Date.now(),
      };
      queueMicrotask(() => {
        s.push({ type: 'start', partial: msg });
        s.push({ type: 'done', reason: 'toolUse', message: msg });
        s.end();
      });
      return s;
    },
    thinkingLevel: 'off',
    modelLabel: 'haiku',
    sessionId: 'sess-1',
    turnId: 'turn-A',
    allTools: [{
      name: 'slow_read',
      label: 'slow_read',
      description: 'read',
      parameters: { type: 'object', properties: {} } as never,
      execute: async () => ({ content: [{ type: 'text', text: 'ok' }], details: undefined }),
    }],
    emit: (e) => {
      if (e.event === 'subagent_progress') ac.abort();
    },
    onExecutedTool: (a) => audits.push(a),
  });

  await subTool.execute('parent-cancel', { subagent_type: 'k8s-inspector', prompt: 'run' }, ac.signal);
  // Wait a microtask in case abort settles asynchronously
  assert.equal(audits.length, 1);
  assert.equal(audits[0].decision, 'cancelled');
  assert.equal(audits[0].cancelled, true);
  assert.equal(audits[0].isError, true);
  assert.equal(audits[0].durationMs, undefined);
  assert.equal(audits[0].auditEventId?.length, 52);
  assert.equal(
    audits[0].auditEventId,
    computeSubagentAuditEventId('sess-1', 'turn-A', 'parent-cancel', 'inner-cancel'),
  );
});
