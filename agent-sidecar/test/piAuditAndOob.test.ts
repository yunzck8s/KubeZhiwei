import assert from 'node:assert/strict';
import test from 'node:test';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import type { BeforeToolCallContext } from '@earendil-works/pi-agent-core';
import { buildScopedSystemPrompt } from '../src/chatScope.ts';
import { evaluateAutoPreToolDecision } from '../src/confirmPolicy.ts';
import {
  SECRET_OOB_SAFE_ABORT_REASON,
  SECRET_OOB_SAFE_ALLOW_REASON,
  SECRET_OOB_SAFE_DENY_REASON,
  SECRET_OOB_SAFE_MISSING_TICKET_REASON,
  SECRET_OOB_SAFE_TIMEOUT_REASON,
  extractSecretTicketId,
  filterToolConfirmAnswers,
  resolveSafeConfirmReason,
  sanitizeAuditReason,
} from '../src/interactiveTools.ts';
import {
  auditIdentityKey,
  computeAuditEventId,
  createPermissionGate,
  findPendingConfirm,
  type PendingApprovedDecision,
  type PendingPiConfirm,
} from '../src/harness/pi/permissionGate.ts';
import { buildPiModel } from '../src/harness/pi/models.ts';
import { createSubagentTool, type SubagentExecutedToolAudit } from '../src/harness/pi/subagentTool.ts';
import type { ExecutionScope, SseEvent } from '../src/harness/types.ts';

function makeCtx(id: string, name: string, args: Record<string, unknown>): BeforeToolCallContext {
  return { toolCall: { type: 'toolCall', id, name, arguments: args }, args } as unknown as BeforeToolCallContext;
}

function makeGate(
  dir: string,
  scope: ExecutionScope | undefined = { is_super_admin: true, allow_platform_shell: true },
  mode = 'auto',
  turnId = 'turn-default',
) {
  const events: SseEvent[] = [];
  const audits: Array<Record<string, unknown>> = [];
  const pendingConfirms = new Map<string, PendingPiConfirm>();
  const confirmedInputs = new Map<string, Record<string, unknown>>();
  const auditedToolCallIds = new Set<string>();
  const pendingApprovedDecisions = new Map<string, PendingApprovedDecision>();
  const alwaysAllowTools = new Set<string>();
  const gate = createPermissionGate({
    sessionId: 'sess-oob',
    turnId,
    sdkSessionId: 'pi:oob-1',
    requestedPermissionMode: mode,
    scope,
    workspaceCwd: join(dir, 'ws'),
    claudeConfigDir: join(dir, 'claude'),
    confirmTimeoutMs: 5000,
    alwaysAllowTools,
    pendingConfirms,
    confirmedInputs,
    auditedToolCallIds,
    pendingApprovedDecisions,
    emit: (e) => events.push(e),
    postAudit: (fields) => audits.push(fields),
  });
  return { gate, events, audits, pendingConfirms, confirmedInputs, pendingApprovedDecisions };
}

test('export_logs success is audited by Go, errors and denials still carry the Pi call id', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'export-audit-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const { gate, audits } = makeGate(dir);
  const name = 'mcp__kubea__export_logs';
  gate.finalizeExecutedCall('ok', name, {}, { isError: false });
  gate.finalizeExecutedCall('failed', name, {}, { isError: true });
  gate.finalizeExecutedCall('denied', name, {}, { skipped: true, isError: true });
  gate.flushPendingAudits();
  assert.deepEqual(audits.map((a) => a.tool_use_id), ['failed', 'denied']);
  assert.equal(audits[0].is_error, true);
  assert.equal(audits[1].decision, 'deny');
});

test('C2: Secret OOB secondary ticket_id validation, SSE answer filtering, and reason sanitization', async () => {
  assert.equal(extractSecretTicketId(undefined), undefined);
  assert.equal(extractSecretTicketId({ ticket_id: '   ' }), undefined);
  assert.equal(extractSecretTicketId({ ticket_id: ' tkt-1 ' }), 'tkt-1');

  assert.deepEqual(
    filterToolConfirmAnswers('mcp__kubea__k8s_prepare_secret_update', 'allow', {
      ticket_id: 'tkt-1',
      secret_plaintext: 'SENTINEL_SECRET',
    }),
    { ticket_id: 'tkt-1' },
  );
  assert.equal(
    filterToolConfirmAnswers('mcp__kubea__k8s_prepare_secret_update', 'deny', { ticket_id: 'tkt-1' }),
    undefined,
  );
  assert.deepEqual(filterToolConfirmAnswers('AskUserQuestion', 'allow', {}), {});
  assert.equal(filterToolConfirmAnswers('Bash', 'allow', { extra: 'SENTINEL' }), undefined);
  assert.equal(sanitizeAuditReason('bad password=SUPER_SECRET Bearer abcdefghij1234')?.includes('SUPER_SECRET'), false);
  assert.equal(sanitizeAuditReason('bad password=SUPER_SECRET Bearer abcdefghij1234')?.includes('abcdefghij1234'), false);

  const dir = mkdtempSync(join(tmpdir(), 'kubea-c2-'));
  try {
    // 1) Missing ticket_id fails closed -> converted to deny, zero answers echoed
    const g1 = makeGate(dir);
    const p1 = g1.gate.beforeToolCall(makeCtx('sec-miss', 'mcp__kubea__k8s_prepare_secret_update', { name: 'db' }));
    g1.pendingConfirms.get(auditIdentityKey({ role: 'main', parentToolUseId: null, rawToolCallId: 'sec-miss', invocationSeq: 1 }))!.settle('allow', {
      reason: 'token=SENTINEL_TOK',
      answers: { secret_plaintext: 'SENTINEL_PLAIN' },
    });
    const r1 = await p1;
    assert.equal(r1?.block, true);
    const resolved1 = g1.events.find((e) => e.event === 'tool_confirm_resolved')?.data as Record<string, unknown>;
    assert.equal(resolved1.decision, 'deny');
    assert.equal('answers' in resolved1, false);
    assert.equal(JSON.stringify(g1.events).includes('SENTINEL_PLAIN'), false);
    assert.equal(JSON.stringify(g1.audits).includes('SENTINEL_TOK'), false);
    assert.equal(JSON.stringify(g1.audits).includes('SENTINEL_PLAIN'), false);

    // 2) Valid ticket_id drops extra keys AND replaces raw free-text reason with fixed safe constant
    const g2 = makeGate(dir);
    const p2 = g2.gate.beforeToolCall(makeCtx('sec-ok', 'mcp__kubea__k8s_prepare_secret_update', { name: 'db' }));
    findPendingConfirm(g2.pendingConfirms, 'sec-ok')!.settle('allow', {
      reason: 'raw-free-text-sentinel-no-kv',
      answers: { ticket_id: 'tkt-valid', secret_plaintext: 'SENTINEL_PLAIN' },
    });
    assert.equal(await p2, undefined);
    const resolved2 = g2.events.find((e) => e.event === 'tool_confirm_resolved')?.data as {
      answers?: Record<string, string>;
      reason?: string;
    };
    assert.deepEqual(resolved2.answers, { ticket_id: 'tkt-valid' });
    assert.equal(resolved2.reason, SECRET_OOB_SAFE_ALLOW_REASON);
    assert.equal(JSON.stringify(g2.events).includes('SENTINEL_PLAIN'), false);
    assert.equal(JSON.stringify(g2.events).includes('raw-free-text-sentinel-no-kv'), false);
    assert.deepEqual(g2.confirmedInputs.get(auditIdentityKey({ role: 'main', parentToolUseId: null, rawToolCallId: 'sec-ok', invocationSeq: 1 })), { name: 'db', ticket_id: 'tkt-valid' });
    g2.gate.finalizeExecutedCall('sec-ok', 'mcp__kubea__k8s_prepare_secret_update', { name: 'db' }, { isError: false, durationMs: 12 });
    assert.equal(g2.audits[0].reason, SECRET_OOB_SAFE_ALLOW_REASON);
    assert.equal(JSON.stringify(g2.audits).includes('raw-free-text-sentinel-no-kv'), false);

    // 3) CR-02: deny / timeout / abort on Secret OOB always emit fixed safe reason constants
    assert.equal(resolveSafeConfirmReason('mcp__kubea__k8s_prepare_secret_update', 'deny', 'free-text-pwd'), SECRET_OOB_SAFE_DENY_REASON);
    assert.equal(resolveSafeConfirmReason('mcp__kubea__k8s_prepare_secret_update', 'timeout', 'free-text-pwd'), SECRET_OOB_SAFE_TIMEOUT_REASON);
    assert.equal(resolveSafeConfirmReason('mcp__kubea__k8s_prepare_secret_update', 'cancelled', 'free-text-pwd'), SECRET_OOB_SAFE_ABORT_REASON);
    assert.equal(resolveSafeConfirmReason('mcp__kubea__k8s_prepare_secret_update', 'deny', 'free-text-pwd', { missingSecretTicket: true }), SECRET_OOB_SAFE_MISSING_TICKET_REASON);

    const g3 = makeGate(dir);
    const p3 = g3.gate.beforeToolCall(makeCtx('sec-deny', 'mcp__kubea__k8s_prepare_secret_update', { name: 'db' }));
    findPendingConfirm(g3.pendingConfirms, 'sec-deny')!.settle('deny', { reason: 'free-text-deny-secret-999' });
    const r3 = await p3;
    assert.equal(r3?.block, true);
    assert.equal(r3?.reason, SECRET_OOB_SAFE_DENY_REASON);
    assert.equal(JSON.stringify(g3.events).includes('free-text-deny-secret-999'), false);
    assert.equal(JSON.stringify(g3.audits).includes('free-text-deny-secret-999'), false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('H8: approval defers audit until tool_execution_end merging durationMs (incl. 0ms), finally sweeps leftovers, Bash hard-block & scope fail-closed', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'kubea-h8-'));
  try {
    // 1) Missing scope fails closed for Bash (pass null coerced to undefined so JS default arg isn't used)
    const noScope = makeGate(dir, null as unknown as ExecutionScope);
    const bashDenied = await noScope.gate.beforeToolCall(makeCtx('b-noscope', 'Bash', { command: 'ls' }));
    assert.equal(bashDenied?.block, true);
    assert.equal(noScope.audits.length, 1);

    // 2) Bash hard-block runs inside beforeToolCall (even in bypassPermissions)
    const bypass = makeGate(dir, { is_super_admin: true, allow_platform_shell: true }, 'bypassPermissions');
    const hardBlock = await bypass.gate.beforeToolCall(makeCtx('b-hard', 'Bash', { command: 'cat /proc/self/environ' }));
    assert.equal(hardBlock?.block, true);
    assert.equal(bypass.audits.length, 1);
    assert.equal(bypass.audits[0].decision, 'deny');
    assert.equal('duration_ms' in bypass.audits[0], false);

    // 3) Approval stores pendingApprovedDecisions instead of premature audit; finalizeExecutedCall preserves duration_ms: 0
    const g = makeGate(dir);
    const p = g.gate.beforeToolCall(makeCtx('k-1', 'mcp__kubea__k8s_delete_pod', { pod: 'p1' }));
    findPendingConfirm(g.pendingConfirms, 'k-1')!.settle('allow');
    assert.equal(await p, undefined);
    assert.equal(g.audits.length, 0, 'approval must not prematurely emit audit before execution');
    assert.equal(g.pendingApprovedDecisions.size, 1);

    g.gate.finalizeExecutedCall('k-1', 'mcp__kubea__k8s_delete_pod', { pod: 'p1' }, { isError: false, durationMs: 0 });
    assert.equal(g.audits.length, 1);
    assert.equal(g.audits[0].decision, 'allow');
    assert.equal(g.audits[0].is_error, false);
    assert.equal(g.audits[0].duration_ms, 0, 'legitimate 0ms must be preserved');

    // Duplicate finalize is ignored
    g.gate.finalizeExecutedCall('k-1', 'mcp__kubea__k8s_delete_pod', { pod: 'p1' }, { isError: true, durationMs: 55 });
    assert.equal(g.audits.length, 1);

    // 4) Leftover pending decision swept by flushPendingAudits (no duration_ms, is_error=true)
    const p2 = g.gate.beforeToolCall(makeCtx('k-2', 'mcp__kubea__k8s_delete_pod', { pod: 'p2' }));
    findPendingConfirm(g.pendingConfirms, 'k-2')!.settle('allow');
    await p2;
    g.gate.flushPendingAudits();
    assert.equal(g.audits.length, 2);
    assert.equal(g.audits[1].is_error, true);
    assert.equal('duration_ms' in g.audits[1], false);

    // 5) Subagent merges parentToolUseId + durationMs on tool_execution_end
    const subAudits: SubagentExecutedToolAudit[] = [];
    const subTool = createSubagentTool({
      specs: {
        'k8s-inspector': {
          name: 'k8s-inspector',
          description: 'inspect',
          systemPrompt: 'sys',
          maxTurns: 2,
          tools: ['mock_read'],
        },
      },
      subModel: buildPiModel({ apiProtocol: 'anthropic-messages', modelName: 'sub', usingLlmRouter: false, role: 'sub' }),
      streamFn: (() => {
        let step = 0;
        return () => {
          const s = createAssistantMessageEventStream();
          const msg: AssistantMessage = step++ === 0
            ? {
                role: 'assistant',
                content: [{ type: 'toolCall', id: 'inner-1', name: 'mock_read', arguments: { q: 'pods' } }],
                api: 'anthropic-messages',
                provider: 'anthropic',
                model: 'sub',
                usage: { input: 1, output: 1, cacheRead: 0, cacheWrite: 0, totalTokens: 2, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
                stopReason: 'toolUse',
                timestamp: Date.now(),
              }
            : {
                role: 'assistant',
                content: [{ type: 'text', text: 'done' }],
                api: 'anthropic-messages',
                provider: 'anthropic',
                model: 'sub',
                usage: { input: 1, output: 1, cacheRead: 0, cacheWrite: 0, totalTokens: 2, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
                stopReason: 'stop',
                timestamp: Date.now(),
              };
          queueMicrotask(() => {
            s.push({ type: 'start', partial: msg });
            s.push({ type: 'done', reason: msg.stopReason === 'toolUse' ? 'toolUse' : 'stop', message: msg });
            s.end();
          });
          return s;
        };
      })(),
      thinkingLevel: 'off',
      modelLabel: 'sub',
      allTools: [{
        name: 'mock_read',
        label: 'mock_read',
        description: 'read',
        parameters: { type: 'object', properties: {} } as never,
        execute: async () => ({ content: [{ type: 'text', text: 'ok' }], details: undefined }),
      }],
      emit: () => {},
      onExecutedTool: (audit) => subAudits.push(audit),
    });

    await subTool.execute('parent-call-9', { subagent_type: 'k8s-inspector', prompt: 'run' });
    assert.equal(subAudits.length, 1);
    assert.equal(subAudits[0].parentToolUseId, 'parent-call-9');
    assert.equal(subAudits[0].toolName, 'mock_read');
    assert.equal(typeof subAudits[0].durationMs, 'number');
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('H-05: bounded 52-char turn-scoped audit_event_id, auto-allowed pre-cancel vs mid-exec cancel, and parked abort', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'kubea-h05-'));
  try {
    const longParent = `parent_${'p'.repeat(160)}`;
    const idTurn1 = computeAuditEventId('sess-oob', 'turn-1', longParent, 'tc-1');
    const idTurn1Dup = computeAuditEventId('sess-oob', 'turn-1', longParent, 'tc-1');
    const idTurn2 = computeAuditEventId('sess-oob', 'turn-2', longParent, 'tc-1');
    assert.equal(idTurn1.length, 52);
    assert.ok(idTurn1.startsWith('evt_'));
    assert.equal(idTurn1, idTurn1Dup, 'same-event redelivery must produce identical audit_event_id');
    assert.notEqual(idTurn1, idTurn2, 'cross-turn reuse of same toolCallId must never collide');

    // Auto-allowed Read staged -> pre-exec cancel settles as decision:'cancelled' (no duration_ms, is_error:true)
    const g1 = makeGate(dir, { is_super_admin: true, allow_platform_shell: true }, 'auto', 'turn-1');
    assert.equal(await g1.gate.beforeToolCall(makeCtx('tc-auto', 'Read', { file_path: 'a.txt' })), undefined);
    assert.equal(g1.gate.hasPendingDecision('tc-auto'), true);
    g1.gate.cancelBeforeExecution('tc-auto', 'Read', { file_path: 'a.txt' });
    assert.equal(g1.audits.length, 1);
    assert.equal(g1.audits[0].decision, 'cancelled');
    assert.equal(g1.audits[0].is_error, true);
    assert.equal('duration_ms' in g1.audits[0], false);
    assert.equal(String(g1.audits[0].audit_event_id).length, 52);

    // Same toolCallId in turn-2 gets a DIFFERENT audit_event_id, and mid-exec cancel keeps decision:'allow' + duration_ms
    const g2 = makeGate(dir, { is_super_admin: true, allow_platform_shell: true }, 'auto', 'turn-2');
    assert.equal(await g2.gate.beforeToolCall(makeCtx('tc-auto', 'Read', { file_path: 'a.txt' })), undefined);
    g2.gate.finalizeExecutedCall('tc-auto', 'Read', { file_path: 'a.txt' }, { isError: true, durationMs: 17 });
    assert.equal(g2.audits.length, 1);
    assert.equal(g2.audits[0].decision, 'allow');
    assert.equal(g2.audits[0].is_error, true);
    assert.equal(g2.audits[0].duration_ms, 17);
    assert.notEqual(g1.audits[0].audit_event_id, g2.audits[0].audit_event_id);

    // Full long parent_tool_use_id preserved while audit_event_id stays bounded at 52 chars
    g2.gate.finalizeExecutedCall('inner-1', 'Read', {}, { isError: false, durationMs: 0, parentToolUseId: longParent, role: 'subagent', invocationSeq: 1 });
    assert.equal(g2.audits[1].parent_tool_use_id, longParent);
    assert.equal(g2.audits[1].audit_event_id, idTurn2.replace(computeAuditEventId('sess-oob', 'turn-2', longParent, 'tc-1'), computeAuditEventId('sess-oob', 'turn-2', longParent, 'inner-1')));
    assert.equal(String(g2.audits[1].audit_event_id).length, 52);

    // Parked approval aborted -> SSE decision:'deny' (Web compat) while audit decision:'cancelled' (no duration_ms)
    const ac = new AbortController();
    const g3 = makeGate(dir, { is_super_admin: true, allow_platform_shell: true }, 'auto', 'turn-3');
    const pAbort = g3.gate.beforeToolCall(makeCtx('tc-park', 'mcp__kubea__k8s_delete_pod', { pod: 'x' }), ac.signal);
    ac.abort('stop');
    const abRes = await pAbort;
    assert.equal(abRes?.block, true);
    const evResolved = g3.events.find((e) => e.event === 'tool_confirm_resolved')?.data as { decision?: string };
    assert.equal(evResolved.decision, 'deny');
    assert.equal(g3.audits[0].decision, 'cancelled');
    assert.equal(g3.audits[0].is_error, true);
    assert.equal('duration_ms' in g3.audits[0], false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('D2/M1: chatScope prompts use TodoWrite full snapshot and confirmPolicy narrows runtime task whitelist', () => {
  const prompt = buildScopedSystemPrompt({ is_super_admin: true, allow_platform_shell: true });
  assert.ok(prompt.includes('TodoWrite'));
  assert.ok(prompt.includes('todos'));
  assert.equal(prompt.includes('TaskCreate'), false);
  assert.equal(prompt.includes('TaskUpdate'), false);

  assert.equal(evaluateAutoPreToolDecision('TodoWrite').permissionDecision, 'allow');
  assert.equal(evaluateAutoPreToolDecision('TaskCreate').permissionDecision, 'ask');
  assert.equal(evaluateAutoPreToolDecision('TaskUpdate').permissionDecision, 'ask');
});
