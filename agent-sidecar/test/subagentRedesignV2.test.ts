import assert from 'node:assert/strict';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import type { AgentTool } from '@earendil-works/pi-agent-core';
import { createAssistantMessageEventStream, getCurrentSystemPrompt, type AssistantMessage } from '@earendil-works/pi-ai';
import { unsafe } from '@earendil-works/pi-schema';
import { TurnBudgetController } from '../src/extensions/budget.ts';
import { createPluginStorage } from '../src/extensions/storage.ts';
import { createSummarizer } from '../src/harness/pi/compaction.ts';
import {
  DEFAULT_CONTEXT_WINDOW,
  buildPiModel,
  resolveSubagentContextWindow,
} from '../src/harness/pi/models.ts';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import { resolveTurnBudgetEnvLimits } from '../src/harness/pi/piRuntimeAdapter.ts';
import { createLocalSessionStore } from '../src/harness/pi/sessionStore.ts';
import {
  DEFAULT_SUBAGENT_QUEUE_TIMEOUT_MS,
  DEFAULT_SUBAGENT_TASK_TIMEOUT_MS,
  MAX_SUBAGENT_DAG_TOTAL_HANDOFF_BYTES,
  MAX_SUBAGENT_SINGLE_HANDOFF_BYTES,
  buildPiSubagentSpecs,
  classifySubagentTerminalResult,
  createSubagentTool,
} from '../src/harness/pi/subagentTool.ts';
import type { SseEvent, SubagentTaskRecord } from '../src/harness/types.ts';
import { runEvidenceVerifierPass } from '../src/plugins/evidence-verifier/verifier.ts';
import { SubagentManagedStore, buildExpertSpecs } from '../src/plugins/expert-registry/index.ts';
import { classifyGrayZoneCommand } from '../src/plugins/grayzone-classifier/classifier.ts';
import { isUtilityReasoningModel, resolveUtilityMaxTokens } from '../src/thinking.ts';

function makeMsg(opts: {
  text?: string;
  thinking?: string;
  toolCalls?: Array<{ id: string; name: string; arguments: Record<string, unknown> }>;
  stopReason?: 'stop' | 'length' | 'toolUse' | 'error' | 'aborted';
  errorMessage?: string;
  usage?: { input?: number; output?: number; cacheRead?: number; cacheWrite?: number };
}): AssistantMessage {
  const content: AssistantMessage['content'] = [];
  if (opts.thinking) content.push({ type: 'thinking', thinking: opts.thinking });
  if (opts.text !== undefined && opts.text !== '') content.push({ type: 'text', text: opts.text });
  for (const tc of opts.toolCalls ?? []) {
    content.push({ type: 'toolCall', id: tc.id, name: tc.name, arguments: tc.arguments });
  }
  const input = opts.usage?.input ?? 50;
  const output = opts.usage?.output ?? 20;
  const cacheRead = opts.usage?.cacheRead ?? 0;
  const cacheWrite = opts.usage?.cacheWrite ?? 0;
  return {
    role: 'assistant',
    content,
    api: 'anthropic-messages',
    provider: 'anthropic',
    model: '__kubea_sub__',
    usage: {
      input,
      output,
      cacheRead,
      cacheWrite,
      totalTokens: input + output + cacheRead + cacheWrite,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    stopReason: opts.stopReason ?? (opts.toolCalls?.length ? 'toolUse' : 'stop'),
    ...(opts.errorMessage ? { errorMessage: opts.errorMessage } : {}),
    timestamp: Date.now(),
  };
}

function makeStream(msg: AssistantMessage, opts?: { emitTextDelta?: boolean; delayMs?: number }) {
  const s = createAssistantMessageEventStream();
  const run = () => {
    s.push({ type: 'start', partial: msg });
    if (opts?.emitTextDelta) {
      const txt = msg.content.find((b) => b.type === 'text') as { text?: string } | undefined;
      if (txt?.text) s.push({ type: 'text_delta', contentIndex: 0, delta: txt.text, partial: msg });
    }
    if (msg.stopReason === 'error' || msg.stopReason === 'aborted') {
      s.push({ type: 'error', reason: msg.stopReason, error: msg });
    } else {
      s.push({ type: 'done', reason: msg.stopReason, message: msg });
    }
    s.end();
  };
  if (opts?.delayMs) setTimeout(run, opts.delayMs);
  else queueMicrotask(run);
  return s;
}

test('buildPiModel gives non-Anthropic protocols effort-appropriate maxTokens (16384/32768), context cap, and explicit override', () => {
  for (const apiProtocol of ['openai-completions', 'openai-responses', 'google-generative-ai'] as const) {
    const def = buildPiModel({ apiProtocol, modelName: 'test-model', usingLlmRouter: true, role: 'main' });
    assert.equal(def.maxTokens, 16_384, `${apiProtocol} default maxTokens must be 16384`);

    const high = buildPiModel({ apiProtocol, modelName: 'test-model', usingLlmRouter: true, role: 'sub', effort: 'high' });
    assert.equal(high.maxTokens, 16_384, `${apiProtocol} high effort maxTokens must be 16384`);

    const maxEffort = buildPiModel({ apiProtocol, modelName: 'test-model', usingLlmRouter: true, role: 'main', effort: 'max' });
    assert.equal(maxEffort.maxTokens, 32_768, `${apiProtocol} max effort maxTokens must be 32768`);

    const capped = buildPiModel({ apiProtocol, modelName: 'test-model', contextWindow: 12_000, usingLlmRouter: true, role: 'sub', effort: 'max' });
    assert.equal(capped.maxTokens, 12_000, `${apiProtocol} maxTokens must cap at contextWindow`);

    const explicit = buildPiModel({ apiProtocol, modelName: 'test-model', maxTokens: 24_000, usingLlmRouter: true, role: 'sub', effort: 'low' });
    assert.equal(explicit.maxTokens, 24_000, `${apiProtocol} explicit maxTokens must be honored`);
  }
});

test('resolveUtilityMaxTokens adds reasoning buffer across reasoning models and eliminates 700-token verifier starvation on gated & 2nd-attempt calls', async () => {
  // Reasoning vs non-reasoning classification
  assert.equal(isUtilityReasoningModel({ name: 'k3.2-flash', reasoning: true }), true);
  assert.equal(isUtilityReasoningModel({ name: 'deepseek-r1', reasoning: true }), true);
  assert.equal(isUtilityReasoningModel({ name: 'gpt-5', reasoning: true }), true);
  assert.equal(isUtilityReasoningModel({ name: 'glm-5.3', reasoning: true }), true);
  assert.equal(isUtilityReasoningModel({ name: 'gemini-2.5-pro', reasoning: true }), true);
  assert.equal(isUtilityReasoningModel({ name: 'o3-mini', reasoning: true }), true);
  assert.equal(isUtilityReasoningModel({ name: 'gpt-4.1', reasoning: true }), false);
  assert.equal(isUtilityReasoningModel({ name: 'claude-sonnet-4-6', reasoning: true }), false);
  assert.equal(isUtilityReasoningModel({ name: 'deepseek-r1', reasoning: false }), false);
  assert.equal(isUtilityReasoningModel({ name: 'k3.2-flash', reasoning: false }), true); // K3.2 Flash always reasons

  assert.equal(resolveUtilityMaxTokens({ name: 'gpt-4.1', reasoning: true }, 1200), 1200);
  assert.equal(resolveUtilityMaxTokens({ name: 'deepseek-r1', reasoning: true }, 1200), 3248);
  assert.equal(resolveUtilityMaxTokens({ name: 'k3.2-flash', reasoning: true }, 1400), 3448);
  assert.equal(resolveUtilityMaxTokens({ name: 'glm-5.3', reasoning: true }, 200), 512);
  assert.equal(resolveUtilityMaxTokens({ name: 'gpt-5', reasoning: true, maxTokens: 2000 }, 1400), 2000);

  // Compaction summarizer uses resolveUtilityMaxTokens for all reasoning models (not just k3.2-flash)
  const seenCompactCaps: number[] = [];
  for (const name of ['deepseek-r1', 'gpt-4.1']) {
    const model = buildPiModel({ apiProtocol: 'openai-completions', modelName: name, usingLlmRouter: true, role: 'sub' });
    const summarize = createSummarizer((_m, _ctx, o) => {
      seenCompactCaps.push(o?.maxTokens ?? 0);
      return makeStream(makeMsg({ text: '简洁摘要' }));
    }, model);
    assert.equal(await summarize('history'), '简洁摘要');
  }
  assert.deepEqual(seenCompactCaps, [3248, 1200]);

  // Verifier gated call (`wecom_notification`) + 2nd-attempt fallback: NEVER starves at 700 tokens!
  const subReasoning = buildPiModel({ apiProtocol: 'openai-completions', modelName: 'deepseek-r1', usingLlmRouter: true, role: 'sub' });
  const mainReasoning = buildPiModel({ apiProtocol: 'anthropic-messages', modelName: 'k3.2-flash', usingLlmRouter: true, role: 'main' });
  const verifierCaps: number[] = [];
  const rev = await runEvidenceVerifierPass({
    candidateText: '截至 2026-12-24T08:00:00Z（窗口 15m），api-0 状态正常。',
    targetKind: 'wecom_notification',
    evidence: {
      evidenceRefs: ['art_ev1'],
      toolNames: ['mcp__kubea__get_pod_detail'],
      generatedAtValues: ['2026-12-24T08:00:00Z'],
      windowValues: ['15m'],
      timestamps: [],
      incompleteSignals: [],
      toolErrors: [],
      digestText: 'tools_called: mcp__kubea__get_pod_detail',
    },
    sessionId: 's-v',
    turnId: 't-v',
    subModel: subReasoning,
    subStreamFn: (_m, _ctx, o) => {
      verifierCaps.push(o?.maxTokens ?? 0);
      return makeStream(makeMsg({ stopReason: 'error', errorMessage: 'transient sub failure' }));
    },
    mainModel: mainReasoning,
    mainStreamFn: (_m, _ctx, o) => {
      verifierCaps.push(o?.maxTokens ?? 0);
      return makeStream(makeMsg({ text: JSON.stringify({ verdict: 'pass', findings: [], evidence_refs: ['art_ev1'] }) }));
    },
    mandatory: true,
  });
  assert.equal(rev.verdict, 'pass');
  assert.deepEqual(verifierCaps, [3448, 3448], 'both gated 1st attempt and fallback 2nd attempt must receive full reasoning budget (never 700)');

  // Grayzone classifier grants reasoning buffer to any reasoning model (not just k3.2-flash)
  let gzCap = 0;
  await classifyGrayZoneCommand({
    command: '$CMD --check',
    subModel: buildPiModel({ apiProtocol: 'openai-completions', modelName: 'glm-5.3', usingLlmRouter: true, role: 'sub' }),
    subStreamFn: (_m, _ctx, o) => {
      gzCap = o?.maxTokens ?? 0;
      return makeStream(makeMsg({ text: JSON.stringify({ decision: 'ask', reason: '需人工确认' }) }));
    },
  });
  assert.equal(gzCap, 512);
});

test('independent submodel omits context_window -> falls back to DEFAULT_CONTEXT_WINDOW instead of inheriting main 1M window', async () => {
  assert.equal(
    resolveSubagentContextWindow(
      { model: 'claude-sonnet-4-6', api_protocol: 'anthropic-messages', context_window: 1_000_000 },
      { model_label: 'qwen-flash', api_protocol: 'openai-completions' },
    ),
    DEFAULT_CONTEXT_WINDOW,
  );
  assert.equal(
    resolveSubagentContextWindow(
      { model: 'claude-sonnet-4-6', api_protocol: 'anthropic-messages', context_window: 1_000_000 },
      { model_label: 'qwen-flash', context_window: 32_768 },
    ),
    32_768,
  );
  assert.equal(
    resolveSubagentContextWindow(
      { model: 'claude-sonnet-4-6', api_protocol: 'anthropic-messages', context_window: 1_000_000 },
      { model_label: 'claude-sonnet-4-6' },
    ),
    1_000_000,
  );
  assert.equal(
    resolveSubagentContextWindow(
      { model: 'claude-sonnet-4-6', api_protocol: 'anthropic-messages', context_window: 1_000_000 },
      undefined,
    ),
    1_000_000,
  );

  // End-to-end verification in createPiHarness
  const root = mkdtempSync(join(tmpdir(), 'kubea-sub-ctx-'));
  try {
    const seenWindows: Record<string, number> = {};
    let mainStep = 0;
    const harness = createPiHarness({
      sessionStore: createLocalSessionStore(root),
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      mcpBridge: {
        prepareTurn: async () => ({
          tools: [{
            name: 'mcp__kubea__get_events',
            label: 'get_events',
            description: 'events',
            parameters: unsafe({ type: 'object', properties: {} }),
            execute: async () => ({ content: [{ type: 'text', text: 'events ok' }], details: undefined }),
          }],
          kubeaToolCount: 1,
          k8sToolCount: 0,
          close: async () => {},
        }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
        pooledClientCount: () => 0,
        closePool: async () => {},
      },
      streamFnFactory: ({ role }) => (model) => {
        seenWindows[role] = model.contextWindow;
        if (role === 'main') {
          mainStep++;
          if (mainStep === 1) {
            return makeStream(makeMsg({
              toolCalls: [{ id: 'c-sub', name: 'Agent', arguments: { subagent_type: 'k8s-inspector', prompt: 'check' } }],
            }));
          }
          return makeStream(makeMsg({ text: 'all checked' }));
        }
        return makeStream(makeMsg({ text: 'Pod api-0 is healthy with 0 restarts.' }));
      },
    });
    await harness.runTurn(
      {
        session_id: 's-subctx',
        turn_id: 't-subctx',
        user_id: 'alice',
        message: 'inspect',
        execution_scope: { user_id: 'alice', is_super_admin: true, allow_platform_shell: true },
        credentials: { model: 'claude-sonnet-4-6', api_protocol: 'anthropic-messages', context_window: 1_000_000, base_url: 'http://mock.invalid', api_key: 'k' },
        subagent_config: { enabled: true, model_label: 'qwen-flash', api_protocol: 'openai-completions' },
      },
      () => {},
      new AbortController().signal,
    );
    assert.equal(seenWindows.main, 1_000_000);
    assert.equal(seenWindows.sub, DEFAULT_CONTEXT_WINDOW, 'independent submodel omitting context_window must not inherit main 1M window');
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('piHarness builds subagentSpecs AFTER baseTools so system prompt, /agents, and runtime Agent share exact live authorized tools', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-live-tools-'));
  try {
    let capturedSystemPrompt = '';
    let releaseTurn!: () => void;
    const turnActive = new Promise<void>((r) => { releaseTurn = r; });
    let finishTurn!: () => void;
    const waitToFinish = new Promise<void>((r) => { finishTurn = r; });

    const harness = createPiHarness({
      sessionStore: createLocalSessionStore(root),
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      mcpBridge: {
        prepareTurn: async () => ({
          // Only ONE kubea tool is actually registered at runtime!
          tools: [{
            name: 'mcp__kubea__get_events',
            label: 'get_events',
            description: 'events',
            parameters: unsafe({ type: 'object', properties: {} }),
            execute: async () => ({ content: [{ type: 'text', text: 'events' }], details: undefined }),
          }],
          kubeaToolCount: 1,
          k8sToolCount: 0,
          close: async () => {},
        }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
        pooledClientCount: () => 0,
        closePool: async () => {},
      },
      streamFnFactory: () => (_model, context) => {
        capturedSystemPrompt = getCurrentSystemPrompt(context.messages) ?? '';
        releaseTurn();
        const s = createAssistantMessageEventStream();
        void waitToFinish.then(() => {
          const msg = makeMsg({ text: 'checked live tools' });
          s.push({ type: 'start', partial: msg });
          s.push({ type: 'done', reason: 'stop', message: msg });
          s.end();
        });
        return s;
      },
    });

    const runP = harness.runTurn(
      {
        session_id: 's-live-tools',
        turn_id: 't-live-tools',
        user_id: 'alice',
        message: 'check',
        execution_scope: { user_id: 'alice', is_super_admin: true, allow_platform_shell: true },
        credentials: { model: 'claude-sonnet-4-6', base_url: 'http://mock.invalid', api_key: 'k' },
      },
      () => {},
      new AbortController().signal,
    );
    await turnActive;
    const agentsCmd = await harness.executeCommand!('s-live-tools', { command: '/agents', user_id: 'alice' });
    finishTurn();
    await runP;

    const agents = (agentsCmd.data?.agents ?? []) as Array<{ name: string; tools: string[] }>;
    const byName = new Map(agents.map((a) => [a.name, a]));
    assert.deepEqual(byName.get('k8s-inspector')?.tools, ['mcp__kubea__get_events'], '/agents must list only live registered tools');
    assert.equal(byName.has('obs-investigator'), false, 'obs-investigator with zero live tools must be absent from /agents');
    assert.equal(byName.has('host-explorer'), false, 'host-explorer with zero live tools must be absent from /agents');
    assert.equal(byName.has('evidence-verifier'), true, 'zero-tool evidence-verifier stays authorized');
    assert.match(capturedSystemPrompt, /k8s-inspector（get_events）/);
    assert.doesNotMatch(capturedSystemPrompt, /obs-investigator/);
    assert.doesNotMatch(capturedSystemPrompt, /host-explorer/);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('honest terminal-state classifier rejects empty, thinking-only, placeholders, toolUse exhaustion, and mid-output length truncation while preserving valid outputs', async () => {
  // Pure unit checks
  assert.equal(classifySubagentTerminalResult({ aborted: false, timedOut: false, latchedStopReason: null, finalText: '', lastStopReason: 'stop', turns: 1, maxTurns: 15 }).ok, false);
  assert.equal(classifySubagentTerminalResult({ aborted: false, timedOut: false, latchedStopReason: null, finalText: '', hadThinkingOnly: true, lastStopReason: 'stop', turns: 1, maxTurns: 15 }).ok, false);
  for (const ph of ['Completed in 3 turn(s).', 'done', 'OK!', '未完成', '已完成。']) {
    const res = classifySubagentTerminalResult({ aborted: false, timedOut: false, latchedStopReason: null, finalText: ph, lastStopReason: 'stop', turns: 2, maxTurns: 15 });
    assert.equal(res.ok, false, `placeholder "${ph}" must be rejected`);
  }
  const toolUseRes = classifySubagentTerminalResult({ aborted: false, timedOut: false, latchedStopReason: null, finalText: '正在查看事件...', lastStopReason: 'toolUse', turns: 15, maxTurns: 15 });
  assert.equal(toolUseRes.ok, false);
  assert.equal(toolUseRes.status, 'failed');

  // stopReason=length: mid-output truncation fails; complete conclusion succeeds with notice
  const midCut = classifySubagentTerminalResult({ aborted: false, timedOut: false, latchedStopReason: null, finalText: 'Pod api-0 在 kubea-system 命名空间于 20:35 触发了 OOMKilled，容器退', lastStopReason: 'length', turns: 2, maxTurns: 15 });
  assert.equal(midCut.ok, false);
  const unclosedFence = classifySubagentTerminalResult({ aborted: false, timedOut: false, latchedStopReason: null, finalText: '检查结果如下，发现异常：\n```json\n{"pod":"api-0","status":"OOMKilled"}', lastStopReason: 'length', turns: 2, maxTurns: 15 });
  assert.equal(unclosedFence.ok, false);
  const completeCut = classifySubagentTerminalResult({
    aborted: false, timedOut: false, latchedStopReason: null,
    finalText: '【结论】kubea-system/api-0 因内存触及 512Mi limit 触发 OOMKilled（采样时间 2026-12-24T08:00:00Z，is_complete=false，对象 ev-worker-1 正常）。',
    lastStopReason: 'length', turns: 2, maxTurns: 15,
  });
  assert.equal(completeCut.ok, true);
  assert.match(completeCut.text, /触及长度上限/);

  // Live subagentTool: Turn 1 progress text must NOT bleed into empty/thinking-only Turn 2, and unvalidated deltas must NOT stream live!
  const specs = buildExpertSpecs({ scope: { is_super_admin: true, allow_platform_shell: true }, includeExtendedBuiltins: true }).specs!;
  assert.equal(specs['k8s-inspector'].maxTurns, 15);
  assert.equal(specs['obs-investigator'].maxTurns, 15);
  assert.equal(specs['host-explorer'].maxTurns, 12);
  assert.equal(specs['workspace-analyst'].maxTurns, 12);
  assert.equal(specs['evidence-verifier'].maxTurns, 4);

  const subModel = buildPiModel({ usingLlmRouter: true, role: 'sub', baseUrl: 'http://mock.invalid', modelName: 'k3.2-flash' });
  const events: SseEvent[] = [];
  let step = 0;
  const tool = createSubagentTool({
    specs,
    subModel,
    thinkingLevel: 'off',
    modelLabel: 'k3.2-flash',
    allTools: [{
      name: 'mcp__kubea__get_events',
      label: 'get_events',
      description: 'events',
      parameters: unsafe({ type: 'object', properties: {} }),
      execute: async () => ({ content: [{ type: 'text', text: '{"is_complete":false,"items":["ev-worker-1"]}' }], details: undefined }),
    }],
    emit: (e) => events.push(e),
    streamFn: () => {
      step++;
      if (step === 1) {
        return makeStream(makeMsg({
          text: 'Turn 1 interim progress text',
          toolCalls: [{ id: 'tc-1', name: 'mcp__kubea__get_events', arguments: {} }],
        }), { emitTextDelta: true });
      }
      // Turn 2 outputs ONLY thinking with empty visible text -> must FAIL honestly without carrying Turn 1 text!
      return makeStream(makeMsg({ thinking: 'internal thought only', text: '', stopReason: 'stop' }), { emitTextDelta: true });
    },
  });

  const failedRes = await tool.execute('call-empty-t2', { subagent_type: 'k8s-inspector', prompt: 'check' });
  assert.equal(failedRes.isError, true, 'empty/thinking-only Turn 2 must fail even when Turn 1 had progress text');
  assert.equal(events.filter((e) => e.event === 'message_delta').length, 0, 'unvalidated subagent tokens must NEVER stream live');
  assert.equal((events.find((e) => e.event === 'subagent_done')?.data as { status?: string }).status, 'failed');

  // Verify Agent schema removes run_in_background and distinguishes single-task vs DAG depends_on
  const props = (tool.parameters as { properties: Record<string, { description?: string; items?: { properties?: Record<string, { description?: string }> } }> }).properties;
  assert.equal('run_in_background' in props, false, 'run_in_background must be removed from Agent tool schema');
  assert.match(props.depends_on.description ?? '', /whiteboard/i);
  assert.match(props.tasks.items?.properties?.depends_on.description ?? '', /node IDs/i);

  // DAG mode guard hard-stop also unifies isError: true + status: 'failed' and cascades downstream nodes to cancelled
  let dagCalls = 0;
  const dagPersist: SubagentTaskRecord[] = [];
  const dagGuarded = createSubagentTool({
    specs,
    subModel,
    thinkingLevel: 'off',
    modelLabel: 'k3.2-flash',
    allTools: [{
      name: 'mcp__kubea__get_events',
      label: 'get_events',
      description: 'events',
      parameters: unsafe({ type: 'object', properties: {} }),
      execute: async () => ({ content: [{ type: 'text', text: 'ERROR: boom' }], details: undefined, isError: true }),
    }],
    emit: () => {},
    persistTask: (r) => { dagPersist.push(r); },
    createSubTurnGuard: () => {
      let stopped = false;
      let s = 0;
      return {
        advanceStep: () => ++s,
        getStep: () => s,
        isHardStopped: () => stopped,
        getHardStopReason: () => (stopped ? 'dag loop stop' : null),
        recordPostToolUse: () => {
          stopped = true;
          return { additionalContext: 'loop', hardBlock: true, blockReason: 'dag loop stop' };
        },
      };
    },
    streamFn: () => {
      dagCalls++;
      return makeStream(makeMsg({ toolCalls: [{ id: `d-${dagCalls}`, name: 'mcp__kubea__get_events', arguments: {} }] }));
    },
  });
  const dagHardRes = await dagGuarded.execute('dag-guard', {
    tasks: [
      { id: 'n1', subagent_type: 'k8s-inspector', prompt: 'loop' },
      { id: 'n2', subagent_type: 'evidence-verifier', prompt: 'verify', depends_on: ['n1'] },
    ],
  });
  assert.equal(dagHardRes.isError, true, 'DAG guard hard-stop must return isError: true');
  assert.equal(dagCalls, 1, 'downstream DAG node must not run when upstream guard hard-stops');
  assert.ok(dagPersist.some((r) => r.subagent_type === 'k8s-inspector' && r.status === 'failed'));
  assert.ok(dagPersist.some((r) => r.subagent_type === 'evidence-verifier' && r.status === 'cancelled'));
});

test('taskTimeoutMs aborts subagent cleanly and holds semaphore slot until settled; ordered persistTask waits up to 3000ms and emits subagent_persist_failed only on error/timeout', async () => {
  assert.equal(DEFAULT_SUBAGENT_QUEUE_TIMEOUT_MS, 60_000);
  assert.equal(DEFAULT_SUBAGENT_TASK_TIMEOUT_MS, 150_000);

  const specs = buildPiSubagentSpecs({ scope: { is_super_admin: true, allow_platform_shell: true }, includeExtendedBuiltins: true })!;
  const subModel = buildPiModel({ usingLlmRouter: true, role: 'sub', baseUrl: 'http://mock.invalid', modelName: 'qwen-flash' });

  let task1SettledAt = 0;
  let task2StartedAt = 0;
  const persistedOrder: string[] = [];
  const events: SseEvent[] = [];

  const subTool = createSubagentTool({
    specs,
    subModel,
    thinkingLevel: 'off',
    modelLabel: 'qwen-flash',
    allTools: [],
    maxConcurrent: 1,
    taskTimeoutMs: 40,
    terminalPersistWaitMs: 300,
    emit: (e) => events.push(e),
    persistTask: async (rec: SubagentTaskRecord) => {
      // Make `running` slower than `completed` to verify per-task strict ordering!
      if (rec.status === 'running') await new Promise((r) => setTimeout(r, 30));
      persistedOrder.push(`${rec.subagent_type}:${rec.status}`);
      return true;
    },
    streamFn: (_m, ctx, streamOpts) => {
      const txt = JSON.stringify(ctx.messages.at(-1) ?? '');
      if (txt.includes('SLOW_TIMEOUT_TASK')) {
        const s = createAssistantMessageEventStream();
        streamOpts?.signal?.addEventListener('abort', () => {
          // Simulate 50ms cleanup delay after abort BEFORE settling!
          setTimeout(() => {
            task1SettledAt = Date.now();
            s.push({ type: 'error', reason: 'aborted', error: makeMsg({ stopReason: 'aborted', errorMessage: 'aborted' }) });
            s.end();
          }, 50);
        }, { once: true });
        return s;
      }
      task2StartedAt = Date.now();
      return makeStream(makeMsg({ text: 'Second task succeeded cleanly after slot release.' }));
    },
  });

  const [r1, r2] = await Promise.all([
    subTool.execute('to-1', { subagent_type: 'k8s-inspector', prompt: 'SLOW_TIMEOUT_TASK' }),
    new Promise<Awaited<ReturnType<typeof subTool.execute>>>((resolve) =>
      setTimeout(() => resolve(subTool.execute('to-2', { subagent_type: 'obs-investigator', prompt: 'FAST_SECOND_TASK' })), 10),
    ),
  ]);

  assert.equal(r1.isError, true);
  assert.match((r1.content[0] as { text: string }).text, /执行超时/);
  assert.equal(r2.isError, undefined);
  assert.ok(task1SettledAt > 0 && task2StartedAt >= task1SettledAt, 'semaphore slot MUST NOT be released before aborted task settles');
  assert.deepEqual(
    persistedOrder.filter((x) => x.startsWith('obs-investigator:')),
    ['obs-investigator:queued', 'obs-investigator:running', 'obs-investigator:completed'],
    'per-task persistence must remain strictly ordered queued -> running -> terminal',
  );
  assert.equal(
    events.some((e) => e.event === 'warning' && (e.data as { code?: string }).code === 'subagent_persist_failed'),
    false,
    'successful ordered persistence must NOT emit subagent_persist_failed warning',
  );

  // Real persist timeout/failure emits `subagent_persist_failed` warning cleanly
  const warnEvents: SseEvent[] = [];
  const failPersistTool = createSubagentTool({
    specs,
    subModel,
    thinkingLevel: 'off',
    modelLabel: 'qwen-flash',
    allTools: [],
    terminalPersistWaitMs: 50,
    emit: (e) => warnEvents.push(e),
    persistTask: async (rec) => {
      if (rec.status === 'completed') {
        await new Promise((r) => setTimeout(r, 200));
      }
      return true;
    },
    streamFn: () => makeStream(makeMsg({ text: 'Valid diagnosis summary.' })),
  });
  const okDespitePersistTimeout = await failPersistTool.execute('pt-1', { subagent_type: 'k8s-inspector', prompt: 'check' });
  assert.equal(okDespitePersistTimeout.isError, undefined);
  assert.equal(
    warnEvents.some((e) => e.event === 'warning' && (e.data as { code?: string }).code === 'subagent_persist_failed'),
    true,
    'real terminal persistence timeout must emit subagent_persist_failed warning',
  );
});

test('boundary handoff truncation enforces 10 KiB single / 24 KiB DAG UTF-8 safe caps with archived ref_id + resume tool re-check & prune()', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-handoff-'));
  try {
    const storage = createPluginStorage({
      mode: 'standalone',
      workspaceBase: join(root, 'ws-base'),
      workspaceCwd: join(root, 'ws'),
      artifactDir: join(root, 'artifacts'),
      sessionId: 'sess-hf',
      userId: 'alice',
      turnId: 'turn-hf',
    });
    const specs = buildExpertSpecs({ scope: { is_super_admin: true, allow_platform_shell: true }, includeExtendedBuiltins: true }).specs!;
    const subModel = buildPiModel({ usingLlmRouter: true, role: 'sub', baseUrl: 'http://mock.invalid', modelName: 'qwen-flash' });

    // 1. Single task 18 KiB Chinese text -> truncated <= 10 KiB with recallable ref_id
    const hugeSingle = '集群故障诊断记录：Pod api-0 在 kubea-system 发生 OOMKilled，容器退出码 137。'.repeat(250);
    assert.ok(Buffer.byteLength(hugeSingle, 'utf8') > MAX_SUBAGENT_SINGLE_HANDOFF_BYTES);

    const singleTool = createSubagentTool({
      specs,
      subModel,
      thinkingLevel: 'off',
      modelLabel: 'qwen-flash',
      allTools: [],
      storage,
      emit: () => {},
      streamFn: () => makeStream(makeMsg({ text: hugeSingle })),
    });
    const singleRes = await singleTool.execute('hf-single', { subagent_type: 'k8s-inspector', prompt: 'inspect' });
    assert.equal(singleRes.isError, undefined);
    const singleText = (singleRes.content[0] as { text: string }).text;
    assert.ok(Buffer.byteLength(singleText, 'utf8') <= MAX_SUBAGENT_SINGLE_HANDOFF_BYTES, 'single handoff must be <= 10 KiB');
    const refMatch = /ref_id=(art_[a-zA-Z0-9_-]+)/.exec(singleText);
    assert.ok(refMatch, 'truncated single handoff must include archived ref_id');
    const recalled = await storage.recallOutput({ refId: refMatch[1], limit: 2048 });
    assert.equal(recalled.ok, true);
    assert.match(recalled.text ?? '', /OOMKilled/);

    // 2. DAG batch 4 nodes x 9 KiB (~36 KiB) -> combined handoff <= 24 KiB with archived batch ref_id & all 4 headers intact
    const nineKb = '节点检查明细：容器运行状态正常且无错误事件记录。'.repeat(130);
    const dagTool = createSubagentTool({
      specs,
      subModel,
      thinkingLevel: 'off',
      modelLabel: 'qwen-flash',
      allTools: [],
      storage,
      emit: () => {},
      streamFn: () => makeStream(makeMsg({ text: nineKb })),
    });
    const dagRes = await dagTool.execute('hf-dag', {
      tasks: [
        { id: 'n1', subagent_type: 'k8s-inspector', prompt: 'p1' },
        { id: 'n2', subagent_type: 'obs-investigator', prompt: 'p2' },
        { id: 'n3', subagent_type: 'host-explorer', prompt: 'p3' },
        { id: 'n4', subagent_type: 'workspace-analyst', prompt: 'p4' },
      ],
    });
    assert.equal(dagRes.isError, undefined);
    const dagText = (dagRes.content[0] as { text: string }).text;
    assert.ok(Buffer.byteLength(dagText, 'utf8') <= MAX_SUBAGENT_DAG_TOTAL_HANDOFF_BYTES, 'DAG handoff must be <= 24 KiB');
    for (const id of ['n1', 'n2', 'n3', 'n4']) {
      assert.match(dagText, new RegExp(`\\[${id} \\|`), `truncated DAG handoff must preserve header for ${id}`);
    }
    assert.match(dagText, /ref_id=art_[a-zA-Z0-9_-]+/);

    // 3. SubagentManagedStore.prune() evicts expired & overflow transcripts + resume re-checks live authorized tools
    let fakeNow = 1_000_000;
    const managedStore = new SubagentManagedStore(() => fakeNow, { maxTranscripts: 8, maxWhiteboardEntries: 8 });
    let savedTaskId = '';
    const eventsTool: AgentTool<any> = {
      name: 'mcp__kubea__get_events',
      label: 'get_events',
      description: 'events',
      parameters: unsafe({ type: 'object', properties: {} }),
      execute: async () => ({ content: [{ type: 'text', text: 'ok' }], details: undefined }),
    };
    let s1 = 0;
    const toolBeforeRevoke = createSubagentTool({
      specs,
      subModel,
      thinkingLevel: 'off',
      modelLabel: 'qwen-flash',
      allTools: [eventsTool],
      managedStore,
      sessionId: 's-res',
      userId: 'alice',
      branchId: 'b1',
      resumeTtlMs: 60_000,
      emit: (e) => {
        if (e.event === 'subagent_start') savedTaskId = (e.data as { task_id: string }).task_id;
      },
      streamFn: () => {
        s1++;
        return s1 === 1
          ? makeStream(makeMsg({ toolCalls: [{ id: 'ev1', name: 'mcp__kubea__get_events', arguments: {} }] }))
          : makeStream(makeMsg({ text: 'Phase 1 events collected cleanly.' }));
      },
    });
    assert.equal((await toolBeforeRevoke.execute('res-1', { subagent_type: 'k8s-inspector', prompt: 'phase1' })).isError, undefined);
    assert.ok(savedTaskId);

    // Revoke mcp__kubea__get_events from spec.tools -> resume MUST fail closed!
    const revokedSpecs = {
      ...specs,
      'k8s-inspector': { ...specs['k8s-inspector'], tools: ['mcp__kubea__get_pod_detail'] },
    };
    const toolAfterRevoke = createSubagentTool({
      specs: revokedSpecs,
      subModel,
      thinkingLevel: 'off',
      modelLabel: 'qwen-flash',
      allTools: [],
      managedStore,
      sessionId: 's-res',
      userId: 'alice',
      branchId: 'b1',
      emit: () => {},
      streamFn: () => makeStream(makeMsg({ text: 'should never run' })),
    });
    const revokedRes = await toolAfterRevoke.execute('res-2', {
      subagent_type: 'k8s-inspector',
      prompt: 'continue',
      resume_task_id: savedTaskId,
    });
    assert.equal(revokedRes.isError, true);
    assert.match((revokedRes.content[0] as { text: string }).text, /历史调用工具 mcp__kubea__get_events 当前未获授权/);

    fakeNow += 120_000;
    const pruned = managedStore.prune();
    assert.equal(pruned.removedTranscripts, 1);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('settled-usage-only TurnBudgetController env circuit breaker stays off when unset and halts cleanly on settled usage without mutating max_tokens', async () => {
  // Disabled when env vars unset
  assert.deepEqual(resolveTurnBudgetEnvLimits({}), { maxTokens: null, maxWallMs: null, maxSubagentCalls: null });
  assert.deepEqual(
    resolveTurnBudgetEnvLimits({
      KUBEA_TURN_MAX_TOKENS: '50000',
      KUBEA_TURN_MAX_WALL_MS: '120000',
      KUBEA_TURN_MAX_SUBAGENT_CALLS: '4',
    }),
    { maxTokens: 50_000, maxWallMs: 120_000, maxSubagentCalls: 4 },
  );

  // Unit check: settled subagent call cap & settled token cap
  const ctrl = new TurnBudgetController({ maxSteps: 20, maxTokens: 1000, maxSubagentCalls: 2 });
  assert.equal(ctrl.recordSubagentCall().allowed, true);
  assert.equal(ctrl.recordSubagentCall().allowed, true);
  assert.equal(ctrl.recordSubagentCall().allowed, false);
  ctrl.recordUsage({ inputTokens: 800, outputTokens: 250 });
  assert.equal(ctrl.isResourceExhausted().exhausted, true);

  // Live piHarness check with env vars set:
  // 1) Subagent 1 finishes naturally (`stop`, 0 tool results) while its settled usage crosses KUBEA_TURN_MAX_TOKENS
  //    -> MUST stay `completed` with its valid summary (never falsely failed!).
  // 2) Subagent 2 is blocked by KUBEA_TURN_MAX_SUBAGENT_CALLS=1 / settled budget.
  // 3) Main halts cleanly before step 2 without mutating per-request maxTokens.
  // 4) Subsequent confirmation-gated Bash tool in a budget-exhausted batch is blocked BEFORE prompting user (`confirm_request` count === 0).
  const root = mkdtempSync(join(tmpdir(), 'kubea-cb-'));
  const prevMaxSub = process.env.KUBEA_TURN_MAX_SUBAGENT_CALLS;
  const prevMaxTok = process.env.KUBEA_TURN_MAX_TOKENS;
  process.env.KUBEA_TURN_MAX_SUBAGENT_CALLS = '1';
  process.env.KUBEA_TURN_MAX_TOKENS = '500';
  try {
    let mainStep = 0;
    let subCalls = 0;
    const observedMaxTokens: number[] = [];
    const events: SseEvent[] = [];
    const harness = createPiHarness({
      sessionStore: createLocalSessionStore(root),
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      mcpBridge: {
        prepareTurn: async () => ({
          tools: [{
            name: 'mcp__kubea__get_events',
            label: 'get_events',
            description: 'events',
            parameters: unsafe({ type: 'object', properties: {} }),
            execute: async () => ({ content: [{ type: 'text', text: 'events' }], details: undefined }),
          }],
          kubeaToolCount: 1,
          k8sToolCount: 0,
          close: async () => {},
        }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
        pooledClientCount: () => 0,
        closePool: async () => {},
      },
      streamFnFactory: ({ role }) => (model, _ctx, streamOpts) => {
        observedMaxTokens.push(streamOpts?.maxTokens ?? model.maxTokens);
        if (role === 'sub') {
          subCalls++;
          return makeStream(makeMsg({ text: 'First subagent settled summary.', usage: { input: 350, output: 100 } }));
        }
        mainStep++;
        if (mainStep === 1) {
          // Dispatch 2 subagents in one batch: 1st completes naturally with settled usage pushing turn total (100+450=550 >= 500);
          // 2nd is rejected by KUBEA_TURN_MAX_SUBAGENT_CALLS=1 / settled budget; main halts before step 2!
          return makeStream(makeMsg({
            toolCalls: [
              { id: 'ag-1', name: 'Agent', arguments: { subagent_type: 'k8s-inspector', prompt: 'first' } },
              { id: 'ag-2', name: 'Agent', arguments: { subagent_type: 'k8s-inspector', prompt: 'second' } },
            ],
            usage: { input: 80, output: 20 },
          }));
        }
        return makeStream(makeMsg({ text: 'should not reach step 2 after settled budget exceeded' }));
      },
    });
    await harness.runTurn(
      {
        session_id: 's-cb',
        turn_id: 't-cb',
        user_id: 'alice',
        message: 'investigate',
        execution_scope: { user_id: 'alice', is_super_admin: true, allow_platform_shell: true },
        credentials: { model: 'gpt-4.1', api_protocol: 'openai-completions', base_url: 'http://mock.invalid', api_key: 'k' },
      },
      (e) => events.push(e),
      new AbortController().signal,
    );
    assert.equal(subCalls, 1, 'KUBEA_TURN_MAX_SUBAGENT_CALLS=1 must block 2nd subagent launch');
    assert.equal(mainStep, 1, 'settled usage >= KUBEA_TURN_MAX_TOKENS must stop turn cleanly between steps');
    assert.ok(observedMaxTokens.every((n) => n === 16_384), `circuit breaker must NEVER mutate per-request maxTokens, got ${observedMaxTokens.join(',')}`);
    const subDoneEvents = events.filter((e) => e.event === 'subagent_done').map((e) => e.data as { tool_use_id?: string; status?: string; summary?: string });
    const firstDone = subDoneEvents.find((d) => d.tool_use_id === 'ag-1');
    const secondDone = subDoneEvents.find((d) => d.tool_use_id === 'ag-2');
    assert.equal(firstDone?.status, 'completed', 'naturally completed subagent whose final usage crosses settled token cap must stay completed');
    assert.equal(firstDone?.summary, 'First subagent settled summary.');
    assert.equal(secondDone?.status, 'failed');

    // Interactive confirm-gated Bash tool must be blocked BEFORE prompting user when settled budget is already exhausted!
    const confirmEvents: SseEvent[] = [];
    const confirmHarness = createPiHarness({
      sessionStore: createLocalSessionStore(join(root, 'confirm-store')),
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      mcpBridge: {
        prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
        pooledClientCount: () => 0,
        closePool: async () => {},
      },
      streamFnFactory: () => () =>
        // Main step 1 itself settles 600 tokens (>= 500) AND emits a confirmation-gated mutating Bash call.
        makeStream(makeMsg({
          toolCalls: [{ id: 'bash-mut-1', name: 'Bash', arguments: { command: 'kubectl delete pod api-0' } }],
          usage: { input: 500, output: 100 },
        })),
    });
    await confirmHarness.runTurn(
      {
        session_id: 's-cb-confirm',
        turn_id: 't-cb-confirm',
        user_id: 'alice',
        message: 'delete pod',
        permission_mode: 'default',
        execution_scope: { user_id: 'alice', is_super_admin: true, allow_platform_shell: true },
        credentials: { model: 'gpt-4.1', api_protocol: 'openai-completions', base_url: 'http://mock.invalid', api_key: 'k' },
      },
      (e) => confirmEvents.push(e),
      new AbortController().signal,
    );
    assert.equal(
      confirmEvents.some((e) => e.event === 'confirm_request'),
      false,
      'settled budget exhaustion must block before permissionGate prompts the user for confirmation',
    );
  } finally {
    if (prevMaxSub === undefined) delete process.env.KUBEA_TURN_MAX_SUBAGENT_CALLS;
    else process.env.KUBEA_TURN_MAX_SUBAGENT_CALLS = prevMaxSub;
    if (prevMaxTok === undefined) delete process.env.KUBEA_TURN_MAX_TOKENS;
    else process.env.KUBEA_TURN_MAX_TOKENS = prevMaxTok;
    rmSync(root, { recursive: true, force: true });
  }
});
