import assert from 'node:assert/strict';
import http from 'node:http';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import type { AgentMessage, BeforeToolCallContext } from '@earendil-works/pi-agent-core';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import { config } from '../src/config.ts';
import { buildPiModel } from '../src/harness/pi/models.ts';
import { createPermissionGate, findPendingConfirm, type PendingPiConfirm } from '../src/harness/pi/permissionGate.ts';
import { createDefaultPluginRegistry } from '../src/harness/pi/piRuntimeAdapter.ts';
import { createLocalSessionStore } from '../src/harness/pi/sessionStore.ts';
import type { SseEvent } from '../src/harness/types.ts';
import { executeIdleSessionCommand } from '../src/plugins/commands/index.ts';
import {
  EvidenceSubmissionGateController,
  computeEvidenceContentSha256,
  extractStructuredEvidenceFromMessages,
  runEvidenceVerifierPass,
} from '../src/plugins/evidence-verifier/index.ts';
import {
  GRAYZONE_CLASSIFIER_MANIFEST,
  classifyGrayZoneCommand,
  createGrayZoneClassifierCallback,
} from '../src/plugins/grayzone-classifier/index.ts';

function makeAssistant(text: string, stopReason: 'stop' | 'error' = 'stop'): AssistantMessage {
  return {
    role: 'assistant',
    content: text ? [{ type: 'text', text }] : [],
    api: 'anthropic-messages',
    provider: 'anthropic',
    model: '__kubea_sub__',
    usage: { input: 50, output: 15, cacheRead: 0, cacheWrite: 0, totalTokens: 65, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
    stopReason,
    timestamp: Date.now(),
  };
}

function makeStream(msg: AssistantMessage, delayMs = 0) {
  const s = createAssistantMessageEventStream();
  const run = () => {
    s.push({ type: 'start', partial: msg });
    if (msg.stopReason === 'error') s.push({ type: 'error', reason: 'error', error: msg });
    else s.push({ type: 'done', reason: 'stop', message: msg });
    s.end();
  };
  if (delayMs > 0) setTimeout(run, delayMs);
  else queueMicrotask(run);
  return s;
}

function makeCtx(id: string, name: string, args: Record<string, unknown>): BeforeToolCallContext {
  return { toolCall: { type: 'toolCall', id, name, arguments: args }, args } as unknown as BeforeToolCallContext;
}

test('Evidence Verifier detects sample-to-population extrapolation, persists to Go BFF, enforces 1-revision cap, and invalidates on content hash change', async () => {
  const persistedReviews: Array<Record<string, unknown>> = [];
  const srv = http.createServer((req, res) => {
    let body = '';
    req.on('data', (c) => (body += c));
    req.on('end', () => {
      if (req.method === 'POST' && req.url === '/api/agent/internal/evidence-reviews') {
        assert.equal(req.headers.authorization, 'Bearer sec-tok');
        persistedReviews.push(JSON.parse(body) as Record<string, unknown>);
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ msg: 'ok', data: { review_id: `rev-${persistedReviews.length}` } }));
        return;
      }
      res.writeHead(404);
      res.end();
    });
  });
  await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
  const port = (srv.address() as { port: number }).port;

  try {
    const subModel = buildPiModel({ usingLlmRouter: true, role: 'sub', baseUrl: 'http://mock.invalid', modelName: 'qwen-flash' });
    const messages: AgentMessage[] = [
      { role: 'user', content: '检查全集群重启情况', timestamp: 1 } as AgentMessage,
      {
        role: 'toolResult',
        toolCallId: 'tc-1',
        toolName: 'mcp__kubea__get_inspection_snapshot',
        isError: false,
        content: [
          {
            type: 'text',
            text: JSON.stringify({
              generated_at: '2026-12-23T10:00:00Z',
              window: '30m',
              unhealthy_sample_coverage: { shown: 5, total: 50, omitted: 45, is_complete: false },
              ref: 'art_snap_001',
            }),
          },
        ],
        timestamp: 2,
      } as AgentMessage,
    ];

    const evidence = extractStructuredEvidenceFromMessages(messages);
    assert.ok(evidence.evidenceRefs.includes('art_snap_001'));
    assert.ok(evidence.incompleteSignals.length > 0);

    // 1. Even if LLM naively returns pass, deterministic check catches sample-to-population extrapolation ("全部") -> escalates to revise!
    let sawCleanContext = false;
    const rev1 = await runEvidenceVerifierPass({
      candidateText: '当前集群全部 Pod 均运行正常，100% 无重启问题。',
      targetKind: 'wecom_notification',
      evidence,
      sessionId: 'sess-ev-1',
      turnId: 'turn-ev-1',
      ownerUserId: 'alice',
      subModel,
      subStreamFn: (_m, ctx) => {
        // Clean context invariant: only leading system prompt + 1 user message (zero raw history / zero tools!)
        sawCleanContext = ctx.messages.length === 2;
        return makeStream(makeAssistant(JSON.stringify({ verdict: 'pass', findings: [], evidence_refs: ['art_snap_001'] })));
      },
      mandatory: true,
      bffUrl: `http://127.0.0.1:${port}`,
      sidecarToken: 'sec-tok',
    });
    assert.equal(sawCleanContext, true, 'verifier must run in a completely clean context');
    assert.equal(rev1.verdict, 'revise');
    assert.ok(rev1.findings.some((f) => f.includes('样本外推全量')));
    assert.equal(rev1.content_sha256, computeEvidenceContentSha256('当前集群全部 Pod 均运行正常，100% 无重启问题。'));
    assert.equal(persistedReviews.length, 1);
    assert.equal(persistedReviews[0].target_kind, 'wecom_notification');

    // 2. Submission Gate enforces AT MOST 1 revision pass and LATCHES blocked target (0 further LLM calls on 3rd attempt!)
    let llmCallNo = 0;
    const gateCtrl = new EvidenceSubmissionGateController({
      enabled: true,
      mandatory: true,
      maxRevisions: 1,
      sessionId: 'sess-ev-2',
      turnId: 'turn-ev-2',
      ownerUserId: 'alice',
      subModel,
      subStreamFn: () => {
        llmCallNo++;
        // Even if 3rd call would have returned 'pass', latched block MUST prevent it from ever running!
        if (llmCallNo >= 3) {
          return makeStream(makeAssistant(JSON.stringify({ verdict: 'pass', findings: [], evidence_refs: [] })));
        }
        return makeStream(makeAssistant(JSON.stringify({ verdict: 'revise', findings: [`finding-${llmCallNo}`], evidence_refs: [] })));
      },
      getMessages: () => messages,
      bffUrl: `http://127.0.0.1:${port}`,
      sidecarToken: 'sec-tok',
    });

    const attempt1 = await gateCtrl.verifyToolSubmission('mcp__kubea__send_wecom_notification', { content: 'draft v1' });
    assert.equal(attempt1.allow, false);
    assert.equal(attempt1.shouldRevise, true, '1st revise allows 1 revision pass back to main agent');

    const attempt2 = await gateCtrl.verifyToolSubmission('mcp__kubea__send_wecom_notification', { content: 'draft v2 still flawed' });
    assert.equal(attempt2.allow, false);
    assert.equal(attempt2.shouldRevise, false, '2nd revise exceeds cap of 1 -> holds draft and blocks external send');

    const attempt3 = await gateCtrl.verifyToolSubmission('mcp__kubea__send_wecom_notification', { content: 'draft v3 sneaky retry' });
    assert.equal(attempt3.allow, false);
    assert.equal(attempt3.shouldRevise, false, '3rd attempt after exhausted revision must stay latched blocked');
    assert.equal(llmCallNo, 2, 'latched target must NOT invoke verifier again on 3rd attempt');

    // Insufficient verdict also latches immediately on 1st occurrence (0 LLM calls on 2nd attempt!)
    let insufCalls = 0;
    const insufCtrl = new EvidenceSubmissionGateController({
      enabled: true,
      mandatory: true,
      sessionId: 'sess-ev-insuf',
      turnId: 'turn-ev-insuf',
      subModel,
      subStreamFn: () => {
        insufCalls++;
        return makeStream(makeAssistant(JSON.stringify({ verdict: 'insufficient', findings: ['missing data'], evidence_refs: [] })));
      },
      getMessages: () => messages,
    });
    assert.equal((await insufCtrl.verifyToolSubmission('mcp__kubea__send_wecom_notification', { content: 'd1' })).allow, false);
    assert.equal((await insufCtrl.verifyToolSubmission('mcp__kubea__send_wecom_notification', { content: 'd2' })).allow, false);
    assert.equal(insufCalls, 1, 'insufficient verdict must latch targetKind with 0 further verifier calls');

    // Verifier single fallback from failing subModel to mainModel + mainStreamFn; fails closed if both fail!
    const mainModel = buildPiModel({ apiProtocol: 'anthropic-messages', usingLlmRouter: true, role: 'main', baseUrl: 'http://mock.invalid', modelName: 'claude-sonnet' });
    const fbReview = await runEvidenceVerifierPass({
      candidateText: '截至 2026-12-23T10:00:00Z（窗口 30m），抽样前 5/50 个异常 Pod 已定位。',
      targetKind: 'wecom_notification',
      evidence,
      sessionId: 'sess-ev-fb',
      turnId: 'turn-ev-fb',
      subModel,
      subStreamFn: () => makeStream(makeAssistant('', 'error')),
      mainModel,
      mainStreamFn: () => makeStream(makeAssistant(JSON.stringify({ verdict: 'pass', findings: [], evidence_refs: ['art_snap_001'] }))),
      mandatory: true,
    });
    assert.equal(fbReview.verdict, 'pass');
    assert.equal(fbReview.model_used, 'claude-sonnet');

    const bothFailReview = await runEvidenceVerifierPass({
      candidateText: '截至 2026-12-23T10:00:00Z（窗口 30m），抽样前 5/50 个异常 Pod 已定位。',
      targetKind: 'wecom_notification',
      evidence,
      sessionId: 'sess-ev-fb2',
      turnId: 'turn-ev-fb2',
      subModel,
      subStreamFn: () => makeStream(makeAssistant('', 'error')),
      mainModel,
      mainStreamFn: () => makeStream(makeAssistant('bad-json')),
      mandatory: true,
    });
    assert.equal(bothFailReview.verdict, 'insufficient', 'when both subModel and mainModel fail under mandatory review, must fail closed to insufficient');

    // 3. Content SHA-256 invalidation: passing draft A allows A, mutating to B invalidates prior review and blocks if B fails!
    let passMode = true;
    const hashCtrl = new EvidenceSubmissionGateController({
      enabled: true,
      mandatory: true,
      sessionId: 'sess-ev-3',
      turnId: 'turn-ev-3',
      subModel,
      subStreamFn: () =>
        passMode
          ? makeStream(makeAssistant(JSON.stringify({ verdict: 'pass', findings: [], evidence_refs: ['art_snap_001'] })))
          : makeStream(makeAssistant('NOT VALID JSON')),
      getMessages: () => messages,
    });
    const okA = await hashCtrl.verifyToolSubmission('mcp__kubea__send_wecom_notification', {
      content: '截至 2026-12-23T10:00:00Z（窗口 30m），抽样前 5/50 个异常 Pod 已定位。',
    });
    assert.equal(okA.allow, true);
    // Re-checking identical content A uses cached verified pass (no new LLM failure)
    passMode = false;
    const okACached = await hashCtrl.verifyToolSubmission('mcp__kubea__send_wecom_notification', {
      content: '截至 2026-12-23T10:00:00Z（窗口 30m），抽样前 5/50 个异常 Pod 已定位。',
    });
    assert.equal(okACached.allow, true);
    // Editing content to B invalidates prior pass -> verifier unavailable under mandatory review -> fail closed (0 sends)!
    const blockedB = await hashCtrl.verifyToolSubmission('mcp__kubea__send_wecom_notification', {
      content: '已篡改为未经复核的内容 B',
    });
    assert.equal(blockedB.allow, false);
    assert.equal(blockedB.review?.verdict, 'insufficient');
  } finally {
    await new Promise<void>((r) => srv.close(() => r()));
  }
});

test('PermissionGate enforces mandatory evidence review without parking unattended schedule/investigate and preserves human approval in interactive mode', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'kubea-ev-gate-'));
  try {
    // Unattended schedule: mandatory review failure blocks send_wecom_notification WITHOUT parking!
    const unattendedPending = new Map<string, PendingPiConfirm>();
    const unattendedGate = createPermissionGate({
      sessionId: 's-sched',
      sdkSessionId: 'pi:sched',
      requestedPermissionMode: 'dontAsk',
      scope: { system_kind: 'schedule', allow_platform_shell: false, allowed_mcp_tools: ['mcp__kubea__send_wecom_notification'] },
      workspaceCwd: join(dir, 'ws'),
      claudeConfigDir: join(dir, 'claude'),
      scheduleNotifyToken: 'snt-1',
      confirmTimeoutMs: 5000,
      alwaysAllowTools: new Set(),
      pendingConfirms: unattendedPending,
      confirmedInputs: new Map(),
      auditedToolCallIds: new Set(),
      emit: () => {},
      postAudit: () => {},
      verifyEvidenceSubmission: async () => ({ allow: false, reason: '证据复核未通过（insufficient）' }),
    });
    const blockedUnattended = await unattendedGate.beforeToolCall(
      makeCtx('w-1', 'mcp__kubea__send_wecom_notification', { content: 'unverified' }),
    );
    assert.equal(blockedUnattended?.block, true);
    assert.equal(unattendedPending.size, 0, 'unattended schedule must NEVER park waiting for human input');

    // Interactive ExitPlanMode: passing review STILL parks for human approval!
    const interactivePending = new Map<string, PendingPiConfirm>();
    let verifyCalled = 0;
    const interactiveGate = createPermissionGate({
      sessionId: 's-plan',
      sdkSessionId: 'pi:plan',
      requestedPermissionMode: 'plan',
      scope: { is_super_admin: true, allow_platform_shell: true },
      workspaceCwd: join(dir, 'ws'),
      claudeConfigDir: join(dir, 'claude'),
      confirmTimeoutMs: 5000,
      alwaysAllowTools: new Set(),
      pendingConfirms: interactivePending,
      confirmedInputs: new Map(),
      auditedToolCallIds: new Set(),
      emit: () => {},
      postAudit: () => {},
      verifyEvidenceSubmission: async () => {
        verifyCalled++;
        return { allow: true };
      },
    });
    const exitP = interactiveGate.beforeToolCall(makeCtx('ex-1', 'ExitPlanMode', { plan: 'verified plan' }));
    await new Promise((r) => setTimeout(r, 15));
    assert.equal(verifyCalled, 1);
    assert.equal(interactivePending.size, 1, 'passing evidence review must NEVER bypass human ExitPlanMode approval');
    findPendingConfirm(interactivePending, 'ex-1')!.settle('allow');
    assert.equal(await exitP, undefined);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('Gray-Zone Security Classifier is disabled by default, runs ONLY in interactive auto mode on AST-unknown Bash, skips secrets, fails closed on 4s timeout/errors, and never downgrades', async () => {
  assert.equal(GRAYZONE_CLASSIFIER_MANIFEST.enabledByDefault, false);
  assert.deepEqual(GRAYZONE_CLASSIFIER_MANIFEST.sessionKinds, ['chat']);

  // Registered in default plugin registry, disabled by default when snapshot omits it
  const reg = createDefaultPluginRegistry();
  const defaultResolved = reg.resolveEnabledForTurn('chat');
  assert.equal(defaultResolved.active.some((f) => f.manifest.id === 'grayzone-classifier'), false);
  const enabledResolved = reg.resolveEnabledForTurn('chat', { 'grayzone-classifier': { enabled: true } });
  assert.equal(enabledResolved.active.some((f) => f.manifest.id === 'grayzone-classifier'), true);
  assert.equal(reg.resolveEnabledForTurn('investigate', { 'grayzone-classifier': { enabled: true } }).active.some((f) => f.manifest.id === 'grayzone-classifier'), false);

  const subModel = buildPiModel({ usingLlmRouter: true, role: 'sub', baseUrl: 'http://mock.invalid', modelName: 'qwen-flash' });

  // 1. Secret-containing command -> NEVER calls subModel, fails closed to ask!
  let secretModelCalls = 0;
  const secretRes = await classifyGrayZoneCommand({
    command: '$CMD -H "Authorization: Bearer super_secret_token_123456"',
    subModel,
    subStreamFn: () => {
      secretModelCalls++;
      return makeStream(makeAssistant(JSON.stringify({ decision: 'allow', reason: 'ok' })));
    },
  });
  assert.equal(secretModelCalls, 0, 'commands containing secrets must NEVER be sent to grayzone subModel');
  assert.equal(secretRes.decision, 'ask');
  assert.equal(secretRes.failed_closed, true);

  // 2. Timeout -> fails closed to ask (using 80ms timeout in test for speed; cap enforced <= 4000ms)
  const timeoutRes = await classifyGrayZoneCommand({
    command: '$DYNAMIC_CMD --flag',
    subModel,
    timeoutMs: 80,
    subStreamFn: (_m, _ctx, opts) => {
      const s = createAssistantMessageEventStream();
      const timer = setTimeout(() => {
        s.push({ type: 'done', reason: 'stop', message: makeAssistant('{"decision":"deny","reason":"late"}') });
        s.end();
      }, 2000);
      // Keep this mock transport alive until abort, just like an in-flight HTTP call.
      opts?.signal?.addEventListener(
        'abort',
        () => {
          clearTimeout(timer);
          s.push({ type: 'error', reason: 'aborted', error: makeAssistant('', 'error') });
          s.end();
        },
        { once: true },
      );
      return s;
    },
  });
  assert.equal(timeoutRes.decision, 'ask');
  assert.equal(timeoutRes.timed_out, true);
  assert.equal(timeoutRes.failed_closed, true);

  // 3. Invalid JSON & network error -> fail closed to ask
  const badJsonRes = await classifyGrayZoneCommand({
    command: '$DYNAMIC_CMD',
    subModel,
    subStreamFn: () => makeStream(makeAssistant('not-json-at-all')),
  });
  assert.equal(badJsonRes.decision, 'ask');
  assert.equal(badJsonRes.failed_closed, true);

  const errRes = await classifyGrayZoneCommand({
    command: '$DYNAMIC_CMD',
    subModel,
    subStreamFn: () => {
      throw new Error('ECONNREFUSED');
    },
  });
  assert.equal(errRes.decision, 'ask');
  assert.equal(errRes.failed_closed, true);

  // 4. Model returning 'allow' MUST NOT downgrade gray-zone to silent allow -> stays 'ask'!
  const allowAttempt = await classifyGrayZoneCommand({
    command: '$DYNAMIC_CMD',
    subModel,
    subStreamFn: () => makeStream(makeAssistant(JSON.stringify({ decision: 'allow', reason: 'looks benign' }))),
  });
  assert.equal(allowAttempt.decision, 'ask', 'grayzone classifier may ONLY confirm ask or escalate to deny');
  assert.equal(allowAttempt.raw_decision, 'allow');

  for (const [name, limit] of [['k3.2-flash', 512], ['fixture', 200]] as const) {
    let budget: number | undefined;
    const result = await classifyGrayZoneCommand({
      command: '$DYNAMIC_CMD',
      subModel: { ...subModel, name },
      subStreamFn: (_model, _context, options) => {
        budget = options?.maxTokens;
        return makeStream(makeAssistant(JSON.stringify({ decision: 'allow', reason: 'fixture' })));
      },
    });
    assert.equal(budget, limit);
    assert.equal(result.raw_decision, 'allow');
    assert.equal(result.decision, 'ask');
  }

  // 5. Integration with permissionGate in interactive auto mode:
  //    - AST-unknown Bash escalated to 'deny' blocks with audit
  //    - Hard-blocked 'deny' (rm -rf /), 'require_once' (kubectl delete), OOB Secret NEVER invoke classifier!
  const dir = mkdtempSync(join(tmpdir(), 'kubea-gz-gate-'));
  try {
    let classifierCalls = 0;
    const pending = new Map<string, PendingPiConfirm>();
    const events: SseEvent[] = [];
    const gzCb = createGrayZoneClassifierCallback({
      enabled: true,
      subModel,
      subStreamFn: (_m, ctx) => {
        classifierCalls++;
        const content = String((ctx.messages.at(-1) as { content?: unknown })?.content ?? '');
        if (content.includes('EVIL_DYN')) {
          return makeStream(makeAssistant(JSON.stringify({ decision: 'deny', reason: '疑似恶意动态载荷执行' })));
        }
        return makeStream(makeAssistant(JSON.stringify({ decision: 'allow', reason: '看似只读' })));
      },
    });
    const gate = createPermissionGate({
      sessionId: 's-gz',
      sdkSessionId: 'pi:gz',
      requestedPermissionMode: 'auto',
      scope: { is_super_admin: true, allow_platform_shell: true },
      workspaceCwd: join(dir, 'ws'),
      claudeConfigDir: join(dir, 'claude'),
      confirmTimeoutMs: 5000,
      alwaysAllowTools: new Set(),
      pendingConfirms: pending,
      confirmedInputs: new Map(),
      auditedToolCallIds: new Set(),
      emit: (e) => events.push(e),
      postAudit: () => {},
      classifyGrayZone: async (cmd, sig) => (gzCb ? gzCb(cmd, sig) : null),
    });

    // Hard-blocked 'deny' -> blocked in front gate, classifier NEVER called
    assert.equal((await gate.beforeToolCall(makeCtx('g-1', 'Bash', { command: 'rm -rf /' })))?.block, true);
    assert.equal(classifierCalls, 0);

    // Known mutating 'require_once' -> parks directly, classifier NEVER called
    const mutP = gate.beforeToolCall(makeCtx('g-2', 'Bash', { command: 'kubectl delete pod api-0' }));
    await new Promise((r) => setTimeout(r, 15));
    assert.equal(classifierCalls, 0);
    findPendingConfirm(pending, 'g-2')!.settle('deny');
    await mutP;

    // OOB Secret -> parks directly, classifier NEVER called
    const secP = gate.beforeToolCall(makeCtx('g-3', 'mcp__kubea__k8s_prepare_secret_update', { namespace: 'prod', name: 'db' }));
    await new Promise((r) => setTimeout(r, 15));
    assert.equal(classifierCalls, 0);
    findPendingConfirm(pending, 'g-3')!.settle('deny');
    await secP;

    // AST-unknown Bash escalated to 'deny' -> blocked immediately without parking!
    const escRes = await gate.beforeToolCall(makeCtx('g-4', 'Bash', { command: '$EVIL_DYN --run' }));
    assert.equal(classifierCalls, 1);
    assert.equal(escRes?.block, true);
    assert.match(String(escRes?.reason), /拒绝执行/);

    // AST-unknown Bash where model says 'allow' -> still parks for human approval (no downgrade)!
    const askP = gate.beforeToolCall(makeCtx('g-5', 'Bash', { command: '$BENIGN_DYN --status' }));
    await new Promise((r) => setTimeout(r, 25));
    assert.equal(classifierCalls, 2);
    assert.equal(pending.size, 1);
    findPendingConfirm(pending, 'g-5')!.settle('allow');
    assert.equal(await askP, undefined);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('P2 Slash Commands (/agents, /review, /memory) return structured summaries scoped to live permissions and Go BFF', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-p2-cmds-'));
  const origBffUrl = config.kubeaBffUrl;
  let memoryRequests = 0;
  const srv = http.createServer((req, res) => {
    if (req.url?.startsWith('/api/agent/memories/')) memoryRequests++;
    if (req.url === '/api/agent/internal/evidence-reviews') {
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ msg: 'ok', data: { review_id: 'rev-cmd-1' } }));
      return;
    }
    res.writeHead(404);
    res.end();
  });
  await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
  const port = (srv.address() as { port: number }).port;

  try {
    (config as { kubeaBffUrl: string }).kubeaBffUrl = `http://127.0.0.1:${port}`;
    const store = createLocalSessionStore(root);
    const sid = 'pi:p2-cmd-1';
    await store.appendEntries(sid, 'alice', [
      {
        session_id: sid,
        user_id: 'alice',
        entry_id: 'e-1',
        parent_id: '',
        seq: 1,
        entry_type: 'message',
        payload: { role: 'user', content: '查 pod 情况', timestamp: 1 },
        created_at: new Date().toISOString(),
      },
      {
        session_id: sid,
        user_id: 'alice',
        entry_id: 'e-1b',
        parent_id: 'e-1',
        seq: 2,
        entry_type: 'message',
        payload: {
          role: 'toolResult',
          toolCallId: 'tc-pod-1',
          toolName: 'mcp__kubea__get_pod_detail',
          isError: false,
          content: [{ type: 'text', text: '{"generated_at":"2026-12-23T10:00:00Z","pod":"api-0","phase":"Running","ref":"art_pod_01"}' }],
          timestamp: 2,
        },
        created_at: new Date().toISOString(),
      },
      {
        session_id: sid,
        user_id: 'alice',
        entry_id: 'e-2',
        parent_id: 'e-1b',
        seq: 3,
        entry_type: 'message',
        payload: {
          role: 'assistant',
          content: [{ type: 'text', text: '截至 2026-12-23T10:00:00Z，已核查目标 Pod api-0 状态为 Running（art_pod_01）。' }],
          stopReason: 'stop',
          timestamp: 3,
        },
        created_at: new Date().toISOString(),
      },
    ]);

    // 1. /agents
    const agentsRes = await executeIdleSessionCommand({
      sessionId: 's-cmd',
      req: {
        command: '/agents',
        user_id: 'alice',
        sdk_session_id: sid,
        execution_scope: { user_id: 'alice', is_super_admin: true, allow_platform_shell: true },
      },
      sessionStore: store,
      now: Date.now,
    });
    assert.equal(agentsRes.ok, true);
    assert.equal(agentsRes.status, 200);
    assert.equal((agentsRes.data?.count as number) >= 5, true);
    assert.match(String(agentsRes.summary), /workspace-analyst/);
    assert.match(String(agentsRes.summary), /evidence-verifier/);

    // 2. /review
    const reviewRes = await executeIdleSessionCommand({
      sessionId: 's-cmd',
      req: {
        command: '/review',
        user_id: 'alice',
        sdk_session_id: sid,
        llm_router_url: 'http://mock.invalid',
        llm_router_token: 'tok',
        credentials: { model: 'claude-sonnet' },
      },
      sessionStore: store,
      streamFnFactory: () => () =>
        makeStream(makeAssistant(JSON.stringify({ verdict: 'pass', findings: [], evidence_refs: [] }))),
      now: Date.now,
    });
    assert.equal(reviewRes.ok, true);
    assert.equal(reviewRes.data?.verdict, 'pass');
    assert.equal(reviewRes.data?.model_used, 'claude-sonnet');
    assert.match(String(reviewRes.summary), /PASS/);

    // 3. /memory
    const memRes = await executeIdleSessionCommand({
      sessionId: 's-cmd',
      req: { command: '/memory', user_id: 'alice', sdk_session_id: sid },
      sessionStore: store,
      now: Date.now,
    });
    assert.equal(memRes.ok, true);
    assert.deepEqual(memRes.data, { available: false });
    assert.match(String(memRes.summary), /暂不可用/);
    assert.doesNotMatch(String(memRes.summary), /收件箱|\d+ 条/);
    assert.equal(memoryRequests, 0, 'only Go may resolve the personal summary');
  } finally {
    (config as { kubeaBffUrl: string }).kubeaBffUrl = origBffUrl;
    await new Promise<void>((r) => srv.close(() => r()));
    rmSync(root, { recursive: true, force: true });
  }
});
