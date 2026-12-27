import assert from 'node:assert/strict';
import test from 'node:test';
import { Agent, type AgentTool, type StreamFn } from '@earendil-works/pi-agent-core';
import { createAssistantMessageEventStream, getCurrentTools, type AssistantMessage, type Model, type Api } from '@earendil-works/pi-ai';
import { unsafe } from '@earendil-works/pi-schema';

const MOCK_MODEL: Model<Api> = {
  id: 'mock-model',
  name: 'mock-model',
  api: 'anthropic-messages',
  provider: 'anthropic',
  baseUrl: 'http://mock.invalid',
  input: ['text'],
  cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
  contextWindow: 128_000,
  maxTokens: 4096,
  reasoning: false,
};

function makeAssistant(opts: {
  text?: string;
  toolCalls?: Array<{ id: string; name: string; arguments: Record<string, unknown> }>;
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
    model: 'mock-model',
    usage: {
      input: 100,
      output: 20,
      cacheRead: 0,
      cacheWrite: 0,
      totalTokens: 120,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    stopReason: opts.toolCalls?.length ? 'toolUse' : 'stop',
    timestamp: Date.now(),
  };
}

function makeStream(msg: AssistantMessage) {
  const s = createAssistantMessageEventStream();
  queueMicrotask(() => {
    s.push({ type: 'start', partial: msg });
    s.push({ type: 'done', reason: msg.stopReason === 'toolUse' ? 'toolUse' : 'stop', message: msg });
    s.end();
  });
  return s;
}

function makeSimpleTool(name: string, onExec?: () => void): AgentTool<any> {
  return {
    name,
    label: name,
    description: `tool ${name}`,
    parameters: unsafe({ type: 'object', properties: { q: { type: 'string' } } }),
    execute: async () => {
      onExec?.();
      return { content: [{ type: 'text', text: `ok:${name}` }], details: undefined };
    },
  };
}

test('Pi 1.10.0 lock-version contract: prepareRequest alone does NOT declare unlocked tools, whereas prepareNextTurnWithContext BEFORE declareToolChanges DOES', async () => {
  const searchTool = makeSimpleTool('ToolSearch');
  const deferredTool = makeSimpleTool('mcp__kubea__list_oom_dumps');

  // (a) Updating context.tools ONLY inside prepareRequest runs AFTER declareToolChanges -> request #2 still lacks deferredTool!
  const declaredInPrepareRequest: string[][] = [];
  let stepA = 0;
  const streamA: StreamFn = (_model, context) => {
    declaredInPrepareRequest.push(getCurrentTools(context.messages).map((t) => t.name));
    stepA++;
    if (stepA === 1) {
      return makeStream(makeAssistant({ toolCalls: [{ id: 'tc-1', name: 'ToolSearch', arguments: { q: 'oom' } }] }));
    }
    return makeStream(makeAssistant({ text: 'done' }));
  };
  let unlockedA = false;
  const agentA = new Agent({
    initialState: {
      systemPrompt: 'sys',
      model: MOCK_MODEL,
      thinkingLevel: 'off',
      tools: [searchTool],
    },
    streamFn: streamA,
    afterToolCall: async ({ toolCall }) => {
      if (toolCall.name === 'ToolSearch') unlockedA = true;
      return undefined;
    },
    prepareRequest: (req) => {
      if (unlockedA) {
        return { context: { ...req.context, tools: [searchTool, deferredTool] } };
      }
      return undefined;
    },
  });
  await agentA.prompt('check oom');
  assert.deepEqual(declaredInPrepareRequest[0], ['ToolSearch']);
  assert.deepEqual(
    declaredInPrepareRequest[1],
    ['ToolSearch'],
    'prepareRequest runs AFTER declareToolChanges so deferredTool is NOT declared in transcript',
  );

  // (b) Updating context.tools inside prepareNextTurnWithContext runs BEFORE declareToolChanges -> request #2 declares BOTH!
  const declaredInPrepareNextTurn: string[][] = [];
  let stepB = 0;
  let deferredExecuted = false;
  const deferredExecTool = makeSimpleTool('mcp__kubea__list_oom_dumps', () => {
    deferredExecuted = true;
  });
  const streamB: StreamFn = (_model, context) => {
    declaredInPrepareNextTurn.push(getCurrentTools(context.messages).map((t) => t.name));
    stepB++;
    if (stepB === 1) {
      return makeStream(makeAssistant({ toolCalls: [{ id: 'tc-1', name: 'ToolSearch', arguments: { q: 'oom' } }] }));
    }
    if (stepB === 2) {
      return makeStream(
        makeAssistant({ toolCalls: [{ id: 'tc-2', name: 'mcp__kubea__list_oom_dumps', arguments: {} }] }),
      );
    }
    return makeStream(makeAssistant({ text: 'oom checked' }));
  };
  let unlockedB = false;
  const agentB = new Agent({
    initialState: {
      systemPrompt: 'sys',
      model: MOCK_MODEL,
      thinkingLevel: 'off',
      tools: [searchTool],
    },
    streamFn: streamB,
    afterToolCall: async ({ toolCall }) => {
      if (toolCall.name === 'ToolSearch') unlockedB = true;
      return undefined;
    },
    prepareNextTurnWithContext: (turnCtx) => {
      if (unlockedB && !turnCtx.context.tools?.some((t) => t.name === deferredExecTool.name)) {
        return { context: { ...turnCtx.context, tools: [searchTool, deferredExecTool] } };
      }
      return undefined;
    },
  });
  await agentB.prompt('check oom');
  assert.deepEqual(declaredInPrepareNextTurn[0], ['ToolSearch']);
  assert.deepEqual(declaredInPrepareNextTurn[1], ['ToolSearch', 'mcp__kubea__list_oom_dumps']);
  assert.equal(deferredExecuted, true, 'deferred tool must execute once declared via prepareNextTurnWithContext');
  // Verify SDK emitted a synthetic mid-transcript system message carrying toolsAdded
  const syntheticSystemMsgs = agentB.state.messages.filter(
    (m) => m.role === 'system' && Array.isArray((m as { toolsAdded?: unknown }).toolsAdded) && m.content === '',
  );
  assert.equal(syntheticSystemMsgs.length, 1, 'SDK declareToolChanges emits synthetic role:system toolsAdded entry');
});

test('Pi 1.10.0 lock-version contract: mixed parallel batch terminate requires latching + finishTurn action:end', async () => {
  const toolA = makeSimpleTool('tool_a');
  const toolB = makeSimpleTool('tool_b');
  const toolC = makeSimpleTool('tool_c');

  // Case 1: Raw mixed batch without latched finishTurn — `shouldTerminateToolBatch` requires EVERY call to set terminate:true,
  // so blocking only toolB with { block: true, terminate: true } still lets the loop send request #2!
  let rawRequests = 0;
  const rawAgent = new Agent({
    initialState: { systemPrompt: 'sys', model: MOCK_MODEL, thinkingLevel: 'off', tools: [toolA, toolB] },
    toolExecution: 'parallel',
    streamFn: () => {
      rawRequests++;
      if (rawRequests === 1) {
        return makeStream(
          makeAssistant({
            toolCalls: [
              { id: 'c-a', name: 'tool_a', arguments: {} },
              { id: 'c-b', name: 'tool_b', arguments: {} },
            ],
          }),
        );
      }
      return makeStream(makeAssistant({ text: 'continued despite partial terminate' }));
    },
    beforeToolCall: async ({ toolCall }) => {
      if (toolCall.name === 'tool_b') return { block: true, reason: 'loop detected', terminate: true };
      return undefined;
    },
  });
  await rawAgent.prompt('run batch');
  assert.equal(rawRequests, 2, 'without finishTurn latch, mixed parallel batch continues to request #2');

  // Case 2: KubeZhiwei latched hard-stop in beforeToolCall + finishTurn({ action: "end" })
  // blocks remaining calls in the batch AND stops the loop after request #1 while preserving toolA's executed result!
  let latchedRequests = 0;
  const executedNames: string[] = [];
  const blockedNames: string[] = [];
  let hardStopped = false;

  const latchedAgent = new Agent({
    initialState: {
      systemPrompt: 'sys',
      model: MOCK_MODEL,
      thinkingLevel: 'off',
      tools: [
        makeSimpleTool('tool_a', () => executedNames.push('tool_a')),
        makeSimpleTool('tool_b', () => executedNames.push('tool_b')),
        makeSimpleTool('tool_c', () => executedNames.push('tool_c')),
      ],
    },
    toolExecution: 'parallel',
    streamFn: () => {
      latchedRequests++;
      return makeStream(
        makeAssistant({
          toolCalls: [
            { id: 'l-a', name: 'tool_a', arguments: {} },
            { id: 'l-b', name: 'tool_b', arguments: {} },
            { id: 'l-c', name: 'tool_c', arguments: {} },
          ],
        }),
      );
    },
    beforeToolCall: async ({ toolCall }) => {
      if (hardStopped) {
        blockedNames.push(toolCall.name);
        return { block: true, reason: 'latched hard stop', terminate: true };
      }
      if (toolCall.name === 'tool_b') {
        hardStopped = true;
        blockedNames.push(toolCall.name);
        return { block: true, reason: '5x loop guard hard block', terminate: true };
      }
      return undefined;
    },
    finishTurn: () => (hardStopped ? { action: 'end' } : undefined),
  });
  await latchedAgent.prompt('run latched batch');
  assert.equal(latchedRequests, 1, 'finishTurn latch must halt after step 1 with zero second LLM request');
  assert.deepEqual(executedNames, ['tool_a'], 'already-approved tool_a executes cleanly; tool_b & tool_c do NOT execute');
  assert.deepEqual(blockedNames, ['tool_b', 'tool_c'], 'latched state immediately blocks subsequent tool_c in same batch');
});
