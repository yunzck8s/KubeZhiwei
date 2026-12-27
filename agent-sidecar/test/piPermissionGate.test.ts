import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import type { BeforeToolCallContext } from '@earendil-works/pi-agent-core';
import {
  auditIdentityKey,
  createPermissionGate,
  findPendingConfirm,
  sanitizeAuditInput,
  type PendingPiConfirm,
} from '../src/harness/pi/permissionGate.ts';
import type { ExecutionScope, SseEvent } from '../src/harness/types.ts';

function makeCtx(toolCallId: string, toolName: string, args: Record<string, unknown>): BeforeToolCallContext {
  return {
    toolCall: { type: 'toolCall', id: toolCallId, name: toolName, arguments: args },
    args,
  } as unknown as BeforeToolCallContext;
}

function withTempDir(fn: (dir: string) => Promise<void> | void) {
  const dir = mkdtempSync(join(tmpdir(), 'kubea-pi-gate-'));
  return Promise.resolve()
    .then(() => fn(dir))
    .finally(() => rmSync(dir, { recursive: true, force: true }));
}

function makeGate(opts: {
  dir: string;
  mode?: string;
  scope?: ExecutionScope;
  remediationRunToken?: string;
  scheduleNotifyToken?: string;
}) {
  const events: SseEvent[] = [];
  const audits: Array<Record<string, unknown>> = [];
  const pendingConfirms = new Map<string, PendingPiConfirm>();
  const confirmedInputs = new Map<string, Record<string, unknown>>();
  const auditedToolCallIds = new Set<string>();
  const alwaysAllowTools = new Set<string>();

  const gate = createPermissionGate({
    sessionId: 'sess-1',
    sdkSessionId: 'pi:test-1',
    requestedPermissionMode: opts.mode ?? 'auto',
    scope: opts.scope,
    workspaceCwd: join(opts.dir, 'ws'),
    claudeConfigDir: join(opts.dir, 'claude'),
    remediationRunToken: opts.remediationRunToken,
    scheduleNotifyToken: opts.scheduleNotifyToken,
    allowedAgents: { 'k8s-inspector': {} },
    confirmTimeoutMs: 5000,
    alwaysAllowTools,
    pendingConfirms,
    confirmedInputs,
    auditedToolCallIds,
    emit: (e) => events.push(e),
    postAudit: (fields) => audits.push(fields),
  });
  return { gate, events, audits, pendingConfirms, confirmedInputs, alwaysAllowTools };
}

test('H2: unattended investigate allows matching remediate_*, denies Write/Edit/Bash/k8s_write/memory_write/notify, never parks', async () => {
  await withTempDir(async (dir) => {
    const scope: ExecutionScope = {
      system_kind: 'investigate',
      allow_platform_shell: false,
      allowed_mcp_tools: [
        'mcp__kubea__get_events',
        'mcp__kubea__remediate_rollout_restart',
        'mcp__kubea__send_wecom_notification',
        'mcp__kubea__k8s_delete_pod',
        'mcp__kubea__personal_memory_write',
      ],
    };
    const { gate, events, audits, pendingConfirms } = makeGate({
      dir,
      mode: 'dontAsk',
      scope,
      remediationRunToken: 'rem-valid-1',
    });

    // Allowed: readonly + matching remediation tool + workspace Read
    assert.equal(await gate.beforeToolCall(makeCtx('c-1', 'mcp__kubea__get_events', {})), undefined);
    assert.equal(await gate.beforeToolCall(makeCtx('c-2', 'mcp__kubea__remediate_rollout_restart', { namespace: 'prod', name: 'api' })), undefined);
    assert.equal(await gate.beforeToolCall(makeCtx('c-3', 'Read', { file_path: './notes.md' })), undefined);

    // Denied: workspace Write/Edit/Bash, notify (wrong token/kind), k8s_write, memory_write, AskUserQuestion
    for (const [id, name, args] of [
      ['d-1', 'Write', { file_path: './evil.txt', content: 'x', api_key: 'sk-1234567890abcdef' }],
      ['d-2', 'Edit', { file_path: './a.txt', old_string: 'a', new_string: 'b' }],
      ['d-3', 'Bash', { command: 'ls' }],
      ['d-4', 'mcp__kubea__send_wecom_notification', { message: 'hi' }],
      ['d-5', 'mcp__kubea__k8s_delete_pod', { pod: 'p1' }],
      ['d-6', 'mcp__kubea__personal_memory_write', { content: 'memo' }],
      ['d-7', 'AskUserQuestion', { questions: [] }],
    ] as const) {
      const res = await gate.beforeToolCall(makeCtx(id, name, args as Record<string, unknown>));
      assert.equal(res?.block, true, `${name} must be blocked in unattended mode`);
      // Simulate afterToolCall attempting duplicate audit — must be deduped!
      gate.recordAuditOnce(id, { tool_name: name, tool_input: args });
    }

    assert.equal(pendingConfirms.size, 0, 'unattended mode must NEVER park for approval');
    assert.equal(events.filter((e) => e.event === 'tool_confirm_request').length, 0);
    assert.equal(events.filter((e) => e.event === 'tool_permission_denied').length, 7);
    assert.equal(audits.length, 7, 'each blocked call must produce exactly ONE deduplicated audit');

    // Verify sanitization redacted api_key secret in d-1 audit
    const d1Audit = audits.find((a) => a.tool_name === 'Write');
    assert.equal((d1Audit?.tool_input as Record<string, unknown>)?.api_key, '[REDACTED]');
  });
});

test('H2: unattended schedule allows send_wecom_notification ONLY with matching scheduleNotifyToken and rejects mismatched remediation token', async () => {
  await withTempDir(async (dir) => {
    const scope: ExecutionScope = {
      system_kind: 'schedule',
      allow_platform_shell: false,
      allowed_mcp_tools: [
        'mcp__kubea__get_inspection_snapshot',
        'mcp__kubea__send_wecom_notification',
        'mcp__kubea__remediate_rollout_restart',
      ],
    };

    // With matching notify token + mismatched remediation token
    const { gate } = makeGate({
      dir,
      mode: 'dontAsk',
      scope,
      remediationRunToken: 'wrong-kind-token',
      scheduleNotifyToken: 'snt-valid-1',
    });
    assert.equal(await gate.beforeToolCall(makeCtx('s-1', 'mcp__kubea__send_wecom_notification', { message: 'report' })), undefined);
    assert.equal((await gate.beforeToolCall(makeCtx('s-2', 'mcp__kubea__remediate_rollout_restart', {})))?.block, true);

    // Without notify token -> denied!
    const missing = makeGate({ dir, mode: 'dontAsk', scope });
    assert.equal((await missing.gate.beforeToolCall(makeCtx('s-3', 'mcp__kubea__send_wecom_notification', {})))?.block, true);
  });
});

test('H2: interactive bypassPermissions STILL parks k8s_prepare_secret_update (OOB ticket_id only) and ExitPlanMode flips plan->auto', async () => {
  await withTempDir(async (dir) => {
    const { gate, events, audits, pendingConfirms, confirmedInputs, alwaysAllowTools } = makeGate({
      dir,
      mode: 'bypassPermissions',
      scope: { is_super_admin: true, allow_platform_shell: true },
    });

    // Normal write allowed in bypassPermissions
    assert.equal(await gate.beforeToolCall(makeCtx('b-1', 'mcp__kubea__k8s_delete_pod', { pod: 'x' })), undefined);

    // OOB Secret update MUST STILL park!
    const secretPromise = gate.beforeToolCall(
      makeCtx('sec-1', 'mcp__kubea__k8s_prepare_secret_update', { namespace: 'prod', name: 'db', keys: ['PW'] }),
    );
    assert.equal(pendingConfirms.size, 1);
    assert.ok(events.some((e) => e.event === 'tool_confirm_request' && (e.data as { tool_use_id?: string }).tool_use_id === 'sec-1'));

    findPendingConfirm(pendingConfirms, 'sec-1')!.settle('allow_always', {
      answers: { ticket_id: 'tkt-oob-99', secret_plaintext: 'MUST_NEVER_BE_INJECTED' },
    });
    const secretRes = await secretPromise;
    assert.equal(secretRes, undefined);
    assert.deepEqual(
      confirmedInputs.get(auditIdentityKey({ role: 'main', parentToolUseId: null, rawToolCallId: 'sec-1', invocationSeq: 1 })),
      {
        namespace: 'prod',
        name: 'db',
        keys: ['PW'],
        ticket_id: 'tkt-oob-99',
      },
    );
    assert.equal(alwaysAllowTools.has('mcp__kubea__k8s_prepare_secret_update'), false);

    // Duplicate audit check after execute
    gate.recordAuditOnce('sec-1', { tool_name: 'mcp__kubea__k8s_prepare_secret_update', tool_input: {} });
    assert.equal(audits.length, 1);

    // ExitPlanMode flips plan -> auto
    const plan = makeGate({ dir, mode: 'plan', scope: { is_super_admin: true, allow_platform_shell: true } });
    assert.equal(plan.gate.getEffectiveMode(), 'plan');
    const exitP = plan.gate.beforeToolCall(makeCtx('ex-1', 'ExitPlanMode', { plan: 'step 1' }));
    findPendingConfirm(plan.pendingConfirms, 'ex-1')!.settle('allow');
    assert.equal(await exitP, undefined);
    assert.equal(plan.gate.getEffectiveMode(), 'auto');
  });
});

test('sanitizeAuditInput redacts nested secrets and Bearer tokens', () => {
  const cleaned = sanitizeAuditInput({
    authorization: 'Bearer secret-token-123456',
    note: 'use Bearer abcdefghijkl123456 and sk-1234567890abcdef1234',
    nested: { db_password: 'pw', safe: 'ok' },
  });
  assert.equal(cleaned.authorization, '[REDACTED]');
  assert.equal(String(cleaned.note).includes('abcdefghijkl123456'), false);
  assert.equal(String(cleaned.note).includes('sk-1234567890abcdef1234'), false);
  assert.equal((cleaned.nested as Record<string, unknown>).db_password, '[REDACTED]');
  assert.equal((cleaned.nested as Record<string, unknown>).safe, 'ok');
});
