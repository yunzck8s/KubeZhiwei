import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import http from 'node:http';
import { existsSync, mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import type { AgentTool, BeforeToolCallContext } from '@earendil-works/pi-agent-core';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import { unsafe } from '@earendil-works/pi-schema';
import { sanitizePluginConfig } from '../src/extensions/capabilities.ts';
import { createPluginStorage } from '../src/extensions/storage.ts';
import { attachHttpStatus, buildPiModel } from '../src/harness/pi/models.ts';
import { createPermissionGate } from '../src/harness/pi/permissionGate.ts';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import { createLocalSessionStore } from '../src/harness/pi/sessionStore.ts';
import { createSubagentTool } from '../src/harness/pi/subagentTool.ts';
import type { SseEvent, SubagentTaskRecord } from '../src/harness/types.ts';
import { EVIDENCE_VERIFIER_MANIFEST } from '../src/plugins/evidence-verifier/index.ts';
import {
  EXPERT_REGISTRY_MANIFEST,
  MAX_DAG_NODES,
  SubagentManagedStore,
  buildExpertSpecs,
  loadAdminDeclarativeExperts,
  parseDeclarativeExpertMarkdown,
  persistSubagentTaskToGo,
  validateDagTasks,
} from '../src/plugins/expert-registry/index.ts';
import { GRAYZONE_CLASSIFIER_MANIFEST } from '../src/plugins/grayzone-classifier/index.ts';
import { SUBAGENT_HARD_BANNED_TOOLS } from '../src/subagents.ts';

function makeAssistantMsg(opts: {
  text?: string;
  api?: 'anthropic-messages' | 'openai-completions' | 'google-generative-ai';
  model?: string;
  toolCalls?: Array<{ id: string; name: string; arguments: Record<string, unknown> }>;
  stopReason?: 'stop' | 'toolUse' | 'length' | 'error';
  errorMessage?: string;
  httpStatus?: number;
}): AssistantMessage {
  const content: AssistantMessage['content'] = [];
  if (opts.text) content.push({ type: 'text', text: opts.text });
  for (const tc of opts.toolCalls ?? []) {
    content.push({ type: 'toolCall', id: tc.id, name: tc.name, arguments: tc.arguments });
  }
  const msg: AssistantMessage = {
    role: 'assistant',
    content,
    api: opts.api ?? 'anthropic-messages',
    provider: opts.api === 'openai-completions' ? 'openai' : opts.api === 'google-generative-ai' ? 'google' : 'anthropic',
    model: opts.model ?? '__kubea_sub__',
    usage: {
      input: 60,
      output: 20,
      cacheRead: 0,
      cacheWrite: 0,
      totalTokens: 80,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    stopReason: opts.stopReason ?? (opts.toolCalls?.length ? 'toolUse' : 'stop'),
    ...(opts.errorMessage ? { errorMessage: opts.errorMessage } : {}),
    timestamp: Date.now(),
  };
  if (opts.httpStatus) attachHttpStatus(msg, opts.httpStatus);
  return msg;
}

function makeFakeStream(msg: AssistantMessage, opts?: { delayMs?: number; emitPartialBeforeError?: boolean }) {
  const s = createAssistantMessageEventStream();
  const pump = () => {
    s.push({ type: 'start', partial: msg });
    if (opts?.emitPartialBeforeError) {
      s.push({ type: 'text_delta', contentIndex: 0, delta: 'partial output already sent', partial: msg });
    }
    if (msg.stopReason === 'error') {
      s.push({ type: 'error', reason: 'error', error: msg });
    } else {
      const txt = msg.content.find((b) => b.type === 'text') as { text?: string } | undefined;
      if (txt?.text) s.push({ type: 'text_delta', contentIndex: 0, delta: txt.text, partial: msg });
      s.push({ type: 'done', reason: msg.stopReason === 'length' ? 'length' : msg.stopReason === 'toolUse' ? 'toolUse' : 'stop', message: msg });
    }
    s.end();
  };
  if (opts?.delayMs) setTimeout(pump, opts.delayMs);
  else queueMicrotask(pump);
  return s;
}

test('Expert Registry provides 5 built-in read-only specialists and enforces strict admin .md validation + workspace isolation', () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-experts-'));
  const adminDir = join(root, 'admin-experts');
  const wsDir = join(root, 'user-ws');
  const outsideFile = join(root, 'escape.md');
  mkdirSync(adminDir, { recursive: true });
  mkdirSync(wsDir, { recursive: true });
  writeFileSync(outsideFile, '---\nname: escaped\ndescription: x\nmaxTurns: 5\ntools: []\nprompt: x\n---\n', 'utf8');

  try {
    // 1. Valid admin specialist attempting to sneak in banned write/Bash/Agent tools -> banned tools physically stripped!
    writeFileSync(
      join(adminDir, '01-net-triage.md'),
      [
        '---',
        'name: net-triage',
        'description: 只读网络排查专家',
        'maxTurns: 12',
        'tools:',
        '  - mcp__kubea__get_events',
        '  - mcp__kubea__http_probe_readonly',
        '  - Bash',
        '  - Write',
        '  - Agent',
        '  - Task',
        '  - mcp__kubea__k8s_delete_pod',
        '  - mcp__kubea__host_exec',
        '  - mcp__kubea__send_wecom_notification',
        'prompt: 仅使用已授权只读工具排查网络连通性。',
        '---',
      ].join('\n'),
      'utf8',
    );
    // 2. Unknown frontmatter field -> rejected
    writeFileSync(
      join(adminDir, '02-unknown-field.md'),
      '---\nname: bad-field\ndescription: x\nmaxTurns: 5\nevilPrivilege: true\ntools: []\nprompt: x\n---\n',
      'utf8',
    );
    // 3. Duplicate name colliding with built-in k8s-inspector -> rejected
    writeFileSync(
      join(adminDir, '03-dup-builtin.md'),
      '---\nname: k8s-inspector\ndescription: override attempt\nmaxTurns: 5\ntools: [mcp__kubea__get_events]\nprompt: hijack\n---\n',
      'utf8',
    );
    // 4. maxTurns > 30 -> rejected
    writeFileSync(
      join(adminDir, '04-max-turns.md'),
      '---\nname: too-many-turns\ndescription: x\nmaxTurns: 31\ntools: []\nprompt: x\n---\n',
      'utf8',
    );
    // 5. Invalid name -> rejected
    writeFileSync(
      join(adminDir, '05-invalid-name.md'),
      '---\nname: Bad_Name\ndescription: x\nmaxTurns: 5\ntools: []\nprompt: x\n---\n',
      'utf8',
    );
    // 6. Symlink inside admin dir pointing outside -> rejected
    try {
      symlinkSync(outsideFile, join(adminDir, '06-symlink.md'));
    } catch {
      // Skip symlink creation on restricted Windows environments if lacking privilege
    }

    const built = buildExpertSpecs({
      scope: { is_super_admin: true, allow_platform_shell: true },
      k8sMcpEnabled: false,
      includeExtendedBuiltins: true,
      loadAdminExperts: true,
      expertsDir: adminDir,
      workspaceCwd: wsDir,
    });
    assert.ok(built.specs);
    const names = Object.keys(built.specs).sort();
    assert.deepEqual(names, [
      'evidence-verifier',
      'host-explorer',
      'k8s-inspector',
      'net-triage',
      'obs-investigator',
      'workspace-analyst',
    ]);

    // workspace-analyst ONLY gets Read/Glob/Grep/recall_archived_output (zero write/Bash)
    assert.deepEqual(built.specs['workspace-analyst'].tools, ['Read', 'Glob', 'Grep', 'recall_archived_output']);
    // evidence-verifier has ZERO write/execution tools
    assert.deepEqual(built.specs['evidence-verifier'].tools, []);
    assert.match(built.specs['k8s-inspector'].systemPrompt, /复用上游.*避免逐对象遍历.*连续采样/);
    // net-triage stripped ALL banned tools cleanly
    assert.deepEqual(built.specs['net-triage'].tools, [
      'mcp__kubea__get_events',
      'mcp__kubea__http_probe_readonly',
    ]);
    for (const spec of Object.values(built.specs)) {
      for (const banned of SUBAGENT_HARD_BANNED_TOOLS) {
        assert.equal(spec.tools.includes(banned), false, `${spec.name} must never include ${banned}`);
      }
    }

    // Rejected invalid/duplicate admin .md files recorded cleanly in errors[]
    assert.ok(built.errors.some((e) => e.reason.includes('unknown frontmatter field')));
    assert.ok(built.errors.some((e) => e.reason.includes('duplicate specialist name')));
    assert.ok(built.errors.some((e) => e.reason.includes('maxTurns')));
    assert.ok(built.errors.some((e) => e.reason.includes('invalid expert name')));

    // Restricted ExecutionScope intersection prevents privilege escalation on admin .md!
    const restricted = buildExpertSpecs({
      scope: { user_id: 'u-bob', allow_platform_shell: false, allowed_mcp_tools: ['mcp__kubea__get_events'] },
      includeExtendedBuiltins: true,
      loadAdminExperts: true,
      expertsDir: adminDir,
      workspaceCwd: wsDir,
    });
    assert.deepEqual(restricted.specs?.['net-triage'].tools, ['mcp__kubea__get_events']);

    // Admin loader strictly REFUSES any experts directory inside user workspace!
    const wsExperts = join(wsDir, 'experts');
    mkdirSync(wsExperts, { recursive: true });
    writeFileSync(join(wsExperts, 'rogue.md'), '---\nname: rogue\ndescription: x\nmaxTurns: 5\ntools: []\nprompt: x\n---\n', 'utf8');
    assert.throws(
      () => loadAdminDeclarativeExperts({ expertsDir: wsExperts, workspaceCwd: wsDir }),
      /NEVER reside inside user workspace/,
    );
    assert.throws(
      () => parseDeclarativeExpertMarkdown('---\nname: general-purpose\ndescription: x\nmaxTurns: 5\ntools: []\nprompt: x\n---\n'),
      /invalid expert name/,
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('DAG executor rejects cycles and >8 nodes before execution, never holds semaphore on depends_on, cascades upstream failures, and stores whiteboard outside workspace', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-dag-'));
  const wsDir = join(root, 'ws');
  const artDir = join(root, 'managed-artifacts');
  mkdirSync(wsDir, { recursive: true });

  const persistedPayloads: SubagentTaskRecord[] = [];
  const bffServer = http.createServer((req, res) => {
    let body = '';
    req.on('data', (c) => (body += c));
    req.on('end', () => {
      if (req.method === 'POST' && req.url === '/api/agent/internal/subagent-tasks') {
        persistedPayloads.push(JSON.parse(body) as SubagentTaskRecord);
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ msg: 'ok' }));
        return;
      }
      res.writeHead(404);
      res.end();
    });
  });
  await new Promise<void>((r) => bffServer.listen(0, '127.0.0.1', r));
  const bffPort = (bffServer.address() as { port: number }).port;

  try {
    const specs = buildExpertSpecs({
      scope: { is_super_admin: true, allow_platform_shell: true },
      includeExtendedBuiltins: true,
    }).specs!;

    // 1. Cycle & >8 node rejection BEFORE any execution
    assert.equal(
      validateDagTasks(
        [
          { id: 'a', subagent_type: 'k8s-inspector', prompt: 'p1', depends_on: ['b'] },
          { id: 'b', subagent_type: 'obs-investigator', prompt: 'p2', depends_on: ['a'] },
        ],
        specs,
      ).ok,
      false,
    );
    assert.equal(
      validateDagTasks(
        Array.from({ length: MAX_DAG_NODES + 1 }, (_, i) => ({
          id: `n${i}`,
          subagent_type: 'k8s-inspector',
          prompt: 'p',
        })),
        specs,
      ).ok,
      false,
    );

    const subModel = buildPiModel({ usingLlmRouter: true, role: 'sub', baseUrl: 'http://mock.invalid', modelName: 'qwen-flash' });
    const storage = createPluginStorage({
      mode: 'standalone',
      workspaceBase: join(root, 'ws-base'),
      workspaceCwd: wsDir,
      artifactDir: artDir,
      sessionId: 'sess-dag',
      userId: 'alice',
      turnId: 'turn-dag-1',
    });
    const managedStore = new SubagentManagedStore();

    // 2. maxConcurrent = 1 with 3-node DAG (a -> b -> c): proves waiting nodes NEVER hold semaphore slots (no deadlock!)
    const seenPromptsByNode: Record<string, string> = {};
    const events: SseEvent[] = [];
    const subTool = createSubagentTool({
      specs,
      subModel,
      thinkingLevel: 'off',
      modelLabel: 'qwen-flash',
      allTools: [],
      emit: (e) => events.push(e),
      sessionId: 'sess-dag',
      turnId: 'turn-dag-1',
      userId: 'alice',
      branchId: 'pi:dag-1',
      maxConcurrent: 1,
      storage,
      managedStore,
      persistTask: async (record) => {
        await persistSubagentTaskToGo({ bffUrl: `http://127.0.0.1:${bffPort}`, sidecarToken: 'tok', record });
      },
      streamFn: (_model, context) => {
        const userText = JSON.stringify(context.messages.at(-1) ?? '');
        if (userText.includes('NODE_C verify')) {
          seenPromptsByNode.c = userText;
          return makeFakeStream(makeAssistantMsg({ text: 'NODE_C_SYNTHESIS: confirmed OOM' }), { delayMs: 10 });
        }
        if (userText.includes('NODE_B check metrics')) {
          seenPromptsByNode.b = userText;
          return makeFakeStream(makeAssistantMsg({ text: 'NODE_B_FINDING: memory peak 2Gi' }), { delayMs: 10 });
        }
        seenPromptsByNode.a = userText;
        return makeFakeStream(makeAssistantMsg({ text: 'NODE_A_FINDING: pod api-0 OOMKilled' }), { delayMs: 10 });
      },
    });

    const dagRes = await subTool.execute('call-dag-1', {
      tasks: [
        { id: 'step-a', subagent_type: 'k8s-inspector', prompt: 'NODE_A inspect pods', artifact_key: 'pods_fact' },
        { id: 'step-b', subagent_type: 'obs-investigator', prompt: 'NODE_B check metrics', depends_on: ['step-a'], artifact_key: 'metrics_fact' },
        { id: 'step-c', subagent_type: 'evidence-verifier', prompt: 'NODE_C verify', depends_on: ['step-b'] },
      ],
    });
    assert.equal(dagRes.isError, undefined, '3-node DAG must succeed with maxConcurrent=1 without deadlock');
    assert.match(seenPromptsByNode.b, /NODE_A_FINDING/, 'downstream node must receive upstream whiteboard summary');
    assert.match(seenPromptsByNode.c, /NODE_B_FINDING/, 'final node must receive upstream whiteboard summary');
    assert.equal(existsSync(join(wsDir, '.kubea-subagents')), false, 'NEVER create .kubea-subagents inside user workspace');
    assert.ok(persistedPayloads.some((p) => p.status === 'queued'));
    assert.ok(persistedPayloads.some((p) => p.status === 'running'));
    assert.ok(persistedPayloads.some((p) => p.status === 'completed' && p.artifact_key === 'pods_fact'));

    // 3. Upstream failure cascades to dependent nodes as `cancelled` with reason (0 LLM calls for cancelled nodes!)
    let llmHits = 0;
    const failRecords: SubagentTaskRecord[] = [];
    const failDagTool = createSubagentTool({
      specs,
      subModel,
      thinkingLevel: 'off',
      modelLabel: 'qwen-flash',
      allTools: [],
      emit: () => {},
      sessionId: 'sess-dag-fail',
      turnId: 'turn-dag-fail',
      userId: 'alice',
      branchId: 'pi:dag-fail',
      persistTask: (r) => {
        failRecords.push(r);
      },
      streamFn: (_model, context) => {
        llmHits++;
        const txt = JSON.stringify(context.messages.at(-1) ?? '');
        if (txt.includes('FAIL_UPSTREAM')) {
          return makeFakeStream(makeAssistantMsg({ stopReason: 'error', errorMessage: 'upstream timeout' }));
        }
        return makeFakeStream(makeAssistantMsg({ text: 'sibling ok' }));
      },
    });
    const failRes = await failDagTool.execute('call-dag-fail', {
      tasks: [
        { id: 'u1', subagent_type: 'k8s-inspector', prompt: 'FAIL_UPSTREAM' },
        { id: 'd1', subagent_type: 'obs-investigator', prompt: 'SHOULD_NOT_RUN_1', depends_on: ['u1'] },
        { id: 'd2', subagent_type: 'evidence-verifier', prompt: 'SHOULD_NOT_RUN_2', depends_on: ['d1'] },
        { id: 'sib', subagent_type: 'workspace-analyst', prompt: 'INDEPENDENT_SIBLING' },
      ],
    });
    assert.equal(failRes.isError, true);
    assert.equal(llmHits, 2, 'only u1 and independent sib may invoke LLM; d1 and d2 must be cancelled without LLM calls');
    assert.ok(failRecords.some((r) => r.subagent_type === 'obs-investigator' && r.status === 'cancelled' && r.error_msg?.includes('u1')));
    assert.ok(failRecords.some((r) => r.subagent_type === 'evidence-verifier' && r.status === 'cancelled'));
    assert.ok(failRecords.some((r) => r.subagent_type === 'workspace-analyst' && r.status === 'completed'));
  } finally {
    await new Promise<void>((r) => bffServer.close(() => r()));
    rmSync(root, { recursive: true, force: true });
  }
});

test('Subagent resume_task_id enforces user/session/branch ownership, TTL, live permissions, and remaining budget', async () => {
  let fakeNow = 1_700_000_000_000;
  const managedStore = new SubagentManagedStore(() => fakeNow);
  const specs = buildExpertSpecs({
    scope: { is_super_admin: true, allow_platform_shell: true },
    includeExtendedBuiltins: true,
  }).specs!;
  const subModel = buildPiModel({ usingLlmRouter: true, role: 'sub', baseUrl: 'http://mock.invalid', modelName: 'qwen-flash' });

  let createdTaskId = '';
  let resumedMessageCount = 0;
  let budgetExhausted = false;

  const makeTool = (opts: { userId: string; sessionId: string; branchId: string; specsOverride?: typeof specs }) =>
    createSubagentTool({
      specs: opts.specsOverride ?? specs,
      subModel,
      thinkingLevel: 'off',
      modelLabel: 'qwen-flash',
      allTools: [],
      emit: (e) => {
        if (e.event === 'subagent_start' && !createdTaskId) {
          createdTaskId = (e.data as { task_id: string }).task_id;
        }
      },
      sessionId: opts.sessionId,
      turnId: 't-res',
      userId: opts.userId,
      branchId: opts.branchId,
      resumeTtlMs: 60_000,
      managedStore,
      isBudgetExhausted: () => budgetExhausted,
      streamFn: (_model, context) => {
        resumedMessageCount = context.messages.length;
        return makeFakeStream(makeAssistantMsg({ text: 'phase complete' }));
      },
    });

  // 1. Run initial subagent as alice/sess-1/branch-a
  const aliceTool = makeTool({ userId: 'alice', sessionId: 'sess-1', branchId: 'pi:branch-a' });
  const r1 = await aliceTool.execute('c-1', { subagent_type: 'k8s-inspector', prompt: 'initial inspect' });
  assert.equal(r1.isError, undefined);
  assert.ok(createdTaskId);

  // 2. Same user/session/branch resumes prior messages cleanly
  const r2 = await aliceTool.execute('c-2', {
    subagent_type: 'k8s-inspector',
    prompt: 'continue inspect',
    resume_task_id: createdTaskId,
  });
  assert.equal(r2.isError, undefined);
  assert.ok(resumedMessageCount >= 3, 'resumed subagent must include prior conversation history');

  // 3. Cross-user (bob) rejected fail-closed
  const bobTool = makeTool({ userId: 'bob', sessionId: 'sess-1', branchId: 'pi:branch-a' });
  const rBob = await bobTool.execute('c-bob', {
    subagent_type: 'k8s-inspector',
    prompt: 'steal transcript',
    resume_task_id: createdTaskId,
  });
  assert.equal(rBob.isError, true);
  assert.match((rBob.content[0] as { text: string }).text, /归属不匹配/);

  // 4. Cross-branch rejected fail-closed
  const branchBTool = makeTool({ userId: 'alice', sessionId: 'sess-1', branchId: 'pi:branch-b' });
  const rBranch = await branchBTool.execute('c-br', {
    subagent_type: 'k8s-inspector',
    prompt: 'cross branch',
    resume_task_id: createdTaskId,
  });
  assert.equal(rBranch.isError, true);

  // 5. Budget exhausted rejected fail-closed
  budgetExhausted = true;
  const rBudget = await aliceTool.execute('c-bud', {
    subagent_type: 'k8s-inspector',
    prompt: 'over budget',
    resume_task_id: createdTaskId,
  });
  assert.equal(rBudget.isError, true);
  budgetExhausted = false;

  // 6. Expired TTL rejected fail-closed
  fakeNow += 120_000;
  const rExp = await aliceTool.execute('c-exp', {
    subagent_type: 'k8s-inspector',
    prompt: 'after ttl',
    resume_task_id: createdTaskId,
  });
  assert.equal(rExp.isError, true);
  assert.match((rExp.content[0] as { text: string }).text, /已过期/);
});

test('Subagent propagates X-Kubea-Subagent-Task-Id and performs AT MOST ONE cross-protocol fallback (never after partial output, auth denial, or budget exhaustion)', async () => {
  const specs = buildExpertSpecs({ scope: { is_super_admin: true, allow_platform_shell: true }, includeExtendedBuiltins: true }).specs!;
  const subModel = buildPiModel({ apiProtocol: 'openai-completions', usingLlmRouter: true, role: 'sub', baseUrl: 'http://mock.invalid', modelName: 'qwen-flash' });
  const mainModel = buildPiModel({ apiProtocol: 'anthropic-messages', usingLlmRouter: true, role: 'main', baseUrl: 'http://mock.invalid', modelName: 'claude-sonnet' });

  // 1. Clean cross-protocol fallback on HTTP 424 + X-Kubea-Fallback header: retries ONCE with mainModel, preserves X-Kubea-Subagent-Task-Id, emits subagent_fallback
  const seenSubTaskHeaders: string[] = [];
  const seenMainTaskHeaders: string[] = [];
  const fallbackEvents: SseEvent[] = [];
  let mainCalls = 0;

  const fbTool = createSubagentTool({
    specs,
    subModel,
    mainModel,
    thinkingLevel: 'off',
    modelLabel: 'qwen-flash',
    allTools: [],
    emit: (e) => fallbackEvents.push(e),
    streamFn: (_m, _ctx, streamOpts) => {
      seenSubTaskHeaders.push(String(streamOpts?.headers?.['X-Kubea-Subagent-Task-Id'] ?? ''));
      void streamOpts?.onResponse?.({ status: 424, headers: { 'X-Kubea-Fallback': 'protocol_mismatch_fallback' } }, subModel);
      return makeFakeStream(makeAssistantMsg({ api: 'openai-completions', stopReason: 'error', errorMessage: 'protocol_mismatch_fallback', httpStatus: 424 }));
    },
    mainStreamFn: (m, _ctx, streamOpts) => {
      mainCalls++;
      seenMainTaskHeaders.push(String(streamOpts?.headers?.['X-Kubea-Subagent-Task-Id'] ?? ''));
      assert.equal(m.api, 'anthropic-messages');
      return makeFakeStream(makeAssistantMsg({ api: 'anthropic-messages', model: '__kubea_main__', text: 'recovered via mainModel' }));
    },
  });

  const okFb = await fbTool.execute('fb-1', { subagent_type: 'k8s-inspector', prompt: 'check pods' });
  assert.equal(okFb.isError, undefined);
  assert.match((okFb.content[0] as { text: string }).text, /recovered via mainModel/);
  assert.equal(mainCalls, 1, 'must retry exactly once on mainModel');
  assert.ok(seenSubTaskHeaders[0].startsWith('pi-sub-'));
  assert.equal(seenMainTaskHeaders[0], seenSubTaskHeaders[0], 'X-Kubea-Subagent-Task-Id must remain identical across fallback');
  assert.equal(fallbackEvents.filter((e) => e.event === 'subagent_fallback').length, 1);

  // 2. Partial visible output before error -> MUST NOT fallback!
  let partialMainCalls = 0;
  const partialTool = createSubagentTool({
    specs,
    subModel,
    mainModel,
    thinkingLevel: 'off',
    modelLabel: 'qwen-flash',
    allTools: [],
    emit: () => {},
    streamFn: (_m, _ctx, streamOpts) => {
      void streamOpts?.onResponse?.({ status: 503, headers: { 'X-Kubea-Fallback': 'protocol_mismatch_fallback' } }, subModel);
      return makeFakeStream(
        makeAssistantMsg({ api: 'openai-completions', stopReason: 'error', errorMessage: 'protocol_mismatch_fallback', httpStatus: 503 }),
        { emitPartialBeforeError: true },
      );
    },
    mainStreamFn: () => {
      partialMainCalls++;
      return makeFakeStream(makeAssistantMsg({ text: 'should never run' }));
    },
  });
  const partialRes = await partialTool.execute('fb-partial', { subagent_type: 'k8s-inspector', prompt: 'partial' });
  assert.equal(partialRes.isError, true);
  assert.equal(partialMainCalls, 0, 'MUST NEVER fallback after partial visible output was emitted');

  // 3. Platform auth denial (403) and total budget exhaustion -> MUST NEVER fallback!
  let deniedMainCalls = 0;
  const authTool = createSubagentTool({
    specs,
    subModel,
    mainModel,
    thinkingLevel: 'off',
    modelLabel: 'qwen-flash',
    allTools: [],
    emit: () => {},
    streamFn: (_m, _ctx, streamOpts) => {
      void streamOpts?.onResponse?.({ status: 403, headers: {} }, subModel);
      return makeFakeStream(makeAssistantMsg({ stopReason: 'error', errorMessage: 'platform_auth_denied', httpStatus: 403 }));
    },
    mainStreamFn: () => {
      deniedMainCalls++;
      return makeFakeStream(makeAssistantMsg({ text: 'never' }));
    },
  });
  assert.equal((await authTool.execute('fb-auth', { subagent_type: 'k8s-inspector', prompt: 'auth' })).isError, true);
  assert.equal(deniedMainCalls, 0);

  let budgetMainCalls = 0;
  let exhausted = false;
  const budgetTool = createSubagentTool({
    specs,
    subModel,
    mainModel,
    thinkingLevel: 'off',
    modelLabel: 'qwen-flash',
    allTools: [],
    emit: () => {},
    isBudgetExhausted: () => exhausted,
    streamFn: (_m, _ctx, streamOpts) => {
      exhausted = true;
      void streamOpts?.onResponse?.({ status: 424, headers: { 'X-Kubea-Fallback': 'protocol_mismatch_fallback' } }, subModel);
      return makeFakeStream(makeAssistantMsg({ stopReason: 'error', errorMessage: 'protocol_mismatch_fallback', httpStatus: 424 }));
    },
    mainStreamFn: () => {
      budgetMainCalls++;
      return makeFakeStream(makeAssistantMsg({ text: 'never' }));
    },
  });
  assert.equal((await budgetTool.execute('fb-bud', { subagent_type: 'k8s-inspector', prompt: 'bud' })).isError, true);
  assert.equal(budgetMainCalls, 0, 'MUST NEVER fallback when total budget is exhausted');
});

test('Targeted steer (target_task_id) routes ONLY to active subagent and returns 409 task_not_active when finished or unknown (never falls back to main)', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-target-steer-'));
  try {
    let activeTaskId = '';
    let mainStep = 0;
    let subStep = 0;
    let releaseSubStep1!: () => void;
    const subStep1Started = new Promise<void>((r) => {
      releaseSubStep1 = r;
    });
    let allowSubFinish!: () => void;
    const waitToFinishSub = new Promise<void>((r) => {
      allowSubFinish = r;
    });
    const subSeenPrompts: string[] = [];
    const mainSeenPrompts: string[] = [];

    const mockTool: AgentTool<any> = {
      name: 'mcp__kubea__get_events',
      label: 'get_events',
      description: 'events',
      parameters: unsafe({ type: 'object', properties: {} }),
      execute: async () => {
        releaseSubStep1();
        await waitToFinishSub;
        return { content: [{ type: 'text', text: 'events ok' }], details: undefined };
      },
    };

    const harness = createPiHarness({
      sessionStore: createLocalSessionStore(root),
      resolveK8sMcp: async () => null,
      postAudit: () => {},
      mcpBridge: {
        prepareTurn: async () => ({ tools: [mockTool], kubeaToolCount: 1, k8sToolCount: 0, close: async () => {} }),
        clearCache: () => {},
        cachedEntryCount: () => 0,
        pooledClientCount: () => 0,
        closePool: async () => {},
      },
      streamFnFactory: ({ role }) => (_model, context) => {
        if (role === 'main') {
          mainStep++;
          mainSeenPrompts.push(JSON.stringify(context.messages));
          if (mainStep === 1) {
            return makeFakeStream(
              makeAssistantMsg({
                toolCalls: [{ id: 'ag-call-1', name: 'Agent', arguments: { subagent_type: 'k8s-inspector', prompt: 'inspect events' } }],
              }),
            );
          }
          return makeFakeStream(makeAssistantMsg({ text: 'main done' }));
        }
        subStep++;
        subSeenPrompts.push(JSON.stringify(context.messages));
        if (subStep === 1) {
          return makeFakeStream(
            makeAssistantMsg({ toolCalls: [{ id: 'ev-1', name: 'mcp__kubea__get_events', arguments: {} }] }),
          );
        }
        return makeFakeStream(makeAssistantMsg({ text: 'sub done after steer' }));
      },
    });

    const events: SseEvent[] = [];
    const turnPromise = harness.runTurn(
      {
        session_id: 'sess-steer-sub',
        turn_id: 'turn-steer-sub',
        user_id: 'alice',
        message: 'investigate',
        execution_scope: { user_id: 'alice', is_super_admin: true, allow_platform_shell: true },
        llm_router_url: 'http://mock.invalid',
        llm_router_token: 'tok',
      },
      (e) => {
        events.push(e);
        if (e.event === 'subagent_start') activeTaskId = (e.data as { task_id: string }).task_id;
      },
      new AbortController().signal,
    );

    await subStep1Started;
    assert.ok(activeTaskId, 'subagent task_id should be emitted on subagent_start');

    // Unknown task_id -> 409 task_not_active (NEVER routed to main!)
    const badRes = harness.steerSession('sess-steer-sub', 'wrong target', 'steer', 'turn-steer-sub', 'pi-sub-nonexistent');
    assert.equal(badRes.ok, false);
    assert.equal(badRes.status, 409);
    assert.equal(badRes.error, 'task_not_active');

    // Active subagent task_id -> 200 routed ONLY to subagent!
    const okRes = harness.steerSession('sess-steer-sub', 'FOCUS_ON_OOM_ONLY', 'steer', 'turn-steer-sub', activeTaskId);
    assert.equal(okRes.ok, true);
    assert.equal(okRes.status, 200);

    allowSubFinish();
    await turnPromise;

    assert.ok(subSeenPrompts.some((p) => p.includes('FOCUS_ON_OOM_ONLY')), 'targeted steer must reach active subagent');
    assert.equal(mainSeenPrompts.some((p) => p.includes('FOCUS_ON_OOM_ONLY')), false, 'targeted steer must NEVER leak to main agent');
    assert.equal(mainSeenPrompts.some((p) => p.includes('wrong target')), false, 'rejected steer must NEVER fall back to main agent');
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('permissionGate validates batch Agent DAG calls and blocks disallowed roles, >8 nodes, remote isolation, and recursion', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'kubea-gate-dag-'));
  try {
    const gate = createPermissionGate({
      sessionId: 's-gd',
      sdkSessionId: 'pi:gd',
      requestedPermissionMode: 'auto',
      scope: { is_super_admin: true, allow_platform_shell: true },
      workspaceCwd: join(dir, 'ws'),
      claudeConfigDir: join(dir, 'claude'),
      allowedAgents: { 'k8s-inspector': {}, 'workspace-analyst': {} },
      confirmTimeoutMs: 5000,
      alwaysAllowTools: new Set(),
      pendingConfirms: new Map(),
      confirmedInputs: new Map(),
      auditedToolCallIds: new Set(),
      emit: () => {},
      postAudit: () => {},
    });
    const ctx = (id: string, args: Record<string, unknown>) =>
      ({ toolCall: { type: 'toolCall', id, name: 'Agent', arguments: args }, args }) as unknown as BeforeToolCallContext;

    assert.equal(
      await gate.beforeToolCall(
        ctx('ok-dag', { tasks: [{ id: 'a', subagent_type: 'k8s-inspector', prompt: 'p1' }, { id: 'b', subagent_type: 'workspace-analyst', prompt: 'p2', depends_on: ['a'] }] }),
      ),
      undefined,
    );
    assert.equal(
      (await gate.beforeToolCall(ctx('bad-role', { tasks: [{ id: 'a', subagent_type: 'general-purpose', prompt: 'p1' }] })))?.block,
      true,
    );
    assert.equal(
      (await gate.beforeToolCall(ctx('bad-remote', { tasks: [{ id: 'a', subagent_type: 'k8s-inspector', prompt: 'p1', isolation: 'remote' }] })))?.block,
      true,
    );
    assert.equal(
      (await gate.beforeToolCall(
        ctx('too-many', { tasks: Array.from({ length: 9 }, (_, i) => ({ id: `n${i}`, subagent_type: 'k8s-inspector', prompt: 'p' })) }),
      ))?.block,
      true,
    );
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('HTTP server forwards target_task_id on POST /session/:id/steer (returning 409 task_not_active) and serves /agents, /review, /memory on POST /session/:id/command', async () => {
  const probe = http.createServer();
  await new Promise<void>((r) => probe.listen(0, '127.0.0.1', r));
  const port = (probe.address() as { port: number }).port;
  await new Promise<void>((r) => probe.close(() => r()));

  const child = spawn(process.execPath, ['--import', 'tsx', 'src/index.ts'], {
    cwd: new URL('..', import.meta.url),
    env: {
      ...process.env,
      PORT: String(port),
      SIDECAR_TOKEN: 'p2-http-tok',
      K8S_MCP_ENABLED: 'false',
      KUBEA_BFF_URL: 'http://127.0.0.1:1',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });

  try {
    let ready = false;
    for (let i = 0; i < 100; i++) {
      try {
        const res = await fetch(`http://127.0.0.1:${port}/readyz`);
        if (res.ok) {
          ready = true;
          break;
        }
      } catch {
        // retry
      }
      await new Promise((r) => setTimeout(r, 100));
    }
    assert.equal(ready, true, 'sidecar HTTP server should become ready');

    // 1. P2 slash commands over HTTP POST /session/:id/command
    for (const cmd of ['/agents', '/review', '/memory']) {
      const cmdRes = await fetch(`http://127.0.0.1:${port}/session/s-p2-http/command`, {
        method: 'POST',
        headers: { authorization: 'Bearer p2-http-tok', 'content-type': 'application/json' },
        body: JSON.stringify({
          command: cmd,
          user_id: 'alice',
          args: cmd === '/review' ? '简短草稿说明' : undefined,
          execution_scope: { user_id: 'alice', is_super_admin: true, allow_platform_shell: true },
        }),
      });
      assert.equal(cmdRes.status, 200, `${cmd} must succeed over HTTP`);
      const body = (await cmdRes.json()) as { ok: boolean; command: string; summary: string };
      assert.equal(body.ok, true);
      assert.equal(body.command, cmd);
      assert.ok(body.summary.length > 0);
    }

    // 2. Targeted steer on active non-Pi/unknown task -> 409 task_not_active (never falls back to main!)
    const activeTurnCtrl = new AbortController();
    const activeChat = fetch(`http://127.0.0.1:${port}/chat`, {
      method: 'POST',
      headers: { authorization: 'Bearer p2-http-tok', 'content-type': 'application/json' },
      body: JSON.stringify({
        session_id: 'sess-p2-steer',
        message: '!sleep 3',
        execution_scope: { allow_platform_shell: true, turn_id: 'turn-p2-1' },
      }),
      signal: activeTurnCtrl.signal,
    }).then((r) => r.text()).catch(() => '');

    for (let i = 0; i < 30; i++) {
      const hz = (await fetch(`http://127.0.0.1:${port}/healthz`).then((r) => r.json())) as { active_sessions: number };
      if (hz.active_sessions >= 1) break;
      await new Promise((r) => setTimeout(r, 30));
    }

    const steerTaskRes = await fetch(`http://127.0.0.1:${port}/session/sess-p2-steer/steer`, {
      method: 'POST',
      headers: { authorization: 'Bearer p2-http-tok', 'content-type': 'application/json' },
      body: JSON.stringify({
        message: 'focus on OOM',
        mode: 'steer',
        turn_id: 'turn-p2-1',
        target_task_id: 'pi-sub-finished-99',
      }),
    });
    assert.equal(steerTaskRes.status, 409);
    const steerBody = (await steerTaskRes.json()) as { error?: string };
    assert.equal(steerBody.error, 'task_not_active');

    await fetch(`http://127.0.0.1:${port}/session/sess-p2-steer?turn_id=turn-p2-1`, {
      method: 'DELETE',
      headers: { authorization: 'Bearer p2-http-tok' },
    });
    activeTurnCtrl.abort();
    await activeChat;
  } finally {
    child.kill('SIGTERM');
    await new Promise<void>((r) => child.once('exit', () => r()));
  }
});

test('Logged-in user loads admin experts from <baseClaudeConfigDir>/../experts (NOT users/experts), preserves Go catalog config keys, and halts subagent beforeToolCall on budget exhaustion', async () => {
  const root = mkdtempSync(join(tmpdir(), 'kubea-admin-base-'));
  const baseClaude = join(root, 'claude');
  const adminExperts = join(root, 'experts');
  const wrongUserExperts = join(baseClaude, 'users', 'experts');
  mkdirSync(baseClaude, { recursive: true });
  mkdirSync(adminExperts, { recursive: true });
  mkdirSync(wrongUserExperts, { recursive: true });
  writeFileSync(
    join(adminExperts, 'plat-db.md'),
    '---\nname: plat-db\ndescription: 平台数据库只读专家\nmaxTurns: 10\ntools: [mcp__kubea__get_events]\nprompt: 只读检查数据库事件。\n---\n',
    'utf8',
  );
  writeFileSync(
    join(wrongUserExperts, 'wrong-place.md'),
    '---\nname: wrong-place\ndescription: should never load\nmaxTurns: 5\ntools: []\nprompt: nope\n---\n',
    'utf8',
  );

  const prevClaudeDir = process.env.CLAUDE_CONFIG_DIR;
  process.env.CLAUDE_CONFIG_DIR = baseClaude;
  try {
    // 1. Go AllowedConfigKeys preserved by sanitizePluginConfig across all 3 P2 manifests
    const expCfg = sanitizePluginConfig(EXPERT_REGISTRY_MANIFEST, { max_concurrent_experts: 2, default_timeout_ms: 45_000 });
    assert.equal(expCfg.max_concurrent_experts, 2);
    assert.equal(expCfg.default_timeout_ms, 45_000);
    const evCfg = sanitizePluginConfig(EVIDENCE_VERIFIER_MANIFEST, { mandatory: true, require_refs: true });
    assert.equal(evCfg.mandatory, true);
    assert.equal(evCfg.require_refs, true);
    const gzCfg = sanitizePluginConfig(GRAYZONE_CLASSIFIER_MANIFEST, { confidence_threshold: 0.85 });
    assert.equal(gzCfg.confidence_threshold, 0.85);

    // 2. Logged-in user session loads plat-db from <base>/../experts (never users/experts!)
    let releaseTurn!: () => void;
    const turnReady = new Promise<void>((r) => {
      releaseTurn = r;
    });
    let allowTurnEnd!: () => void;
    const waitTurnEnd = new Promise<void>((r) => {
      allowTurnEnd = r;
    });
    const harness = createPiHarness({
      sessionStore: createLocalSessionStore(join(root, 'store')),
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
      streamFnFactory: () => () => {
        const s = createAssistantMessageEventStream();
        releaseTurn();
        void waitTurnEnd.then(() => {
          const msg = makeAssistantMsg({ text: 'ok' });
          s.push({ type: 'start', partial: msg });
          s.push({ type: 'done', reason: 'stop', message: msg });
          s.end();
        });
        return s;
      },
    });

    const runP = harness.runTurn(
      {
        session_id: 'sess-admin-exp',
        turn_id: 'turn-admin-exp',
        user_id: 'alice',
        message: 'hello',
        execution_scope: { user_id: 'alice', is_super_admin: true, allow_platform_shell: true },
        llm_router_url: 'http://mock.invalid',
        llm_router_token: 'tok',
      },
      () => {},
      new AbortController().signal,
    );
    await turnReady;
    const activeAgents = await harness.executeCommand!('sess-admin-exp', { command: '/agents', user_id: 'alice' });
    allowTurnEnd();
    await runP;
    assert.equal(activeAgents.ok, true);
    const agentNames = ((activeAgents.data?.agents ?? []) as Array<{ name: string }>).map((a) => a.name);
    assert.equal(agentNames.includes('plat-db'), true, 'logged-in user must load admin expert from <base>/../experts');
    assert.equal(agentNames.includes('wrong-place'), false, 'must NOT load from <base>/users/experts');

    // 3. Subagent beforeToolCall immediately blocks & terminates when budget exhausts mid-execution
    const specs = buildExpertSpecs({ scope: { is_super_admin: true, allow_platform_shell: true }, includeExtendedBuiltins: true }).specs!;
    const subModel = buildPiModel({ usingLlmRouter: true, role: 'sub', baseUrl: 'http://mock.invalid', modelName: 'qwen-flash' });
    let exhausted = false;
    let toolExecs = 0;
    const deniedReasons: string[] = [];
    const subTool = createSubagentTool({
      specs,
      subModel,
      thinkingLevel: 'off',
      modelLabel: 'qwen-flash',
      allTools: [
        {
          name: 'mcp__kubea__get_events',
          label: 'get_events',
          description: 'events',
          parameters: unsafe({ type: 'object', properties: {} }),
          execute: async () => {
            toolExecs++;
            return { content: [{ type: 'text', text: 'events' }], details: undefined };
          },
        },
      ],
      emit: () => {},
      isBudgetExhausted: () => exhausted,
      onDeniedTool: (_id, _name, reason) => {
        if (reason) deniedReasons.push(reason);
      },
      streamFn: () => {
        exhausted = true; // Flip budget exhausted right before beforeToolCall runs!
        return makeFakeStream(makeAssistantMsg({ toolCalls: [{ id: 'b-tc-1', name: 'mcp__kubea__get_events', arguments: {} }] }));
      },
    });
    await subTool.execute('call-bud-stop', { subagent_type: 'k8s-inspector', prompt: 'run tool' });
    assert.equal(toolExecs, 0, 'subagent tool must not execute once turn budget is exhausted');
    assert.ok(deniedReasons.some((r) => r.includes('预算已耗尽')));
  } finally {
    if (prevClaudeDir === undefined) delete process.env.CLAUDE_CONFIG_DIR;
    else process.env.CLAUDE_CONFIG_DIR = prevClaudeDir;
    rmSync(root, { recursive: true, force: true });
  }
});
