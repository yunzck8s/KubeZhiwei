import assert from 'node:assert/strict';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import type { BeforeToolCallContext } from '@earendil-works/pi-agent-core';
import { createAssistantMessageEventStream, type AssistantMessage } from '@earendil-works/pi-ai';
import {
  buildScopedSystemPrompt,
  postAgentAuditRecord,
  shouldEnableKubernetesMcp,
  type ExecutionScope,
} from '../src/chatScope.ts';
import { HOST_EXEC_TIER0_SESSION_ALLOW_KEY } from '../src/confirmPolicy.ts';
import { createPluginStorage } from '../src/extensions/storage.ts';
import { createBuiltinTools } from '../src/harness/pi/builtinTools.ts';
import { buildPiModel } from '../src/harness/pi/models.ts';
import { createPermissionGate, findPendingConfirm, type PendingPiConfirm } from '../src/harness/pi/permissionGate.ts';
import { createRemoteSessionStore } from '../src/harness/pi/sessionStore.ts';
import type { SseEvent } from '../src/harness/types.ts';
import { checkToolPathScope, isAllowedWritePath } from '../src/interactiveTools.ts';
import { classifyShellCommand } from '../src/plugins/bash-ast-guard/index.ts';
import { isCodemodeAllowedReadonlyTool } from '../src/plugins/codemode/manifest.ts';
import { createGoExternalMcpTransport } from '../src/plugins/external-mcp/index.ts';
import {
  classifyGrayZoneCommand,
  createGrayZoneClassifierCallback,
  isGrayZoneClassifierEligible,
} from '../src/plugins/grayzone-classifier/index.ts';
import { fetchViaGoWebAccessGateway } from '../src/plugins/web-access/index.ts';
import { notifyCheckpointToGo } from '../src/plugins/workspace-checkpoints/index.ts';
import { PREFERRED_CORE_TOOLS } from '../src/plugins/tool-search/catalog.ts';

function makeCtx(id: string, name: string, args: Record<string, unknown>): BeforeToolCallContext {
  return { toolCall: { type: 'toolCall', id, name, arguments: args }, args } as unknown as BeforeToolCallContext;
}

function makeAssistant(text: string): AssistantMessage {
  return {
    role: 'assistant',
    content: [{ type: 'text', text }],
    api: 'anthropic-messages',
    provider: 'anthropic',
    model: 'qwen-flash',
    usage: { input: 20, output: 10, cacheRead: 0, cacheWrite: 0, totalTokens: 30, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
    stopReason: 'stop',
    timestamp: Date.now(),
  };
}

function makeStream(msg: AssistantMessage) {
  const s = createAssistantMessageEventStream();
  queueMicrotask(() => {
    s.push({ type: 'start', partial: msg });
    s.push({ type: 'done', reason: 'stop', message: msg });
    s.end();
  });
  return s;
}

test('G6: plan mode and read_only_ceiling hard-block mutating tools BEFORE memory-write / ext-mcp / bypassPermissions', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'kubea-g6-'));
  try {
    const makeGate = (mode: string, scope: ExecutionScope) => {
      const pending = new Map<string, PendingPiConfirm>();
      const events: SseEvent[] = [];
      const gate = createPermissionGate({
        sessionId: 's-g6',
        sdkSessionId: 'pi:g6',
        requestedPermissionMode: mode,
        scope,
        workspaceCwd: join(dir, 'ws'),
        claudeConfigDir: join(dir, 'claude'),
        confirmTimeoutMs: 5000,
        alwaysAllowTools: new Set(),
        pendingConfirms: pending,
        confirmedInputs: new Map(),
        auditedToolCallIds: new Set(),
        emit: (e) => events.push(e),
        postAudit: () => {},
        isApprovedReadonlyExternalTool: (name) => name === 'mcp__ext__cmdb__get_ci',
      });
      return { gate, pending, events };
    };

    // 1. plan mode hard-blocks memory writes, unapproved ext MCP, K8s writes (incl. OOB secret), Write/Edit/MultiEdit, mutating Bash, Tier 1 host_exec
    const planGate = makeGate('plan', {
      is_super_admin: true,
      allow_platform_shell: true,
      host_exec_policy: 'operate',
      host_exec_tier0_policy: 'auto_approve',
    });
    for (const [id, name, args] of [
      ['p-1', 'mcp__kubea__personal_memory_write', { title: 't', content: 'c' }],
      ['p-1b', 'mcp__kubea__personal_memory_delete', { id: 'm1' }],
      ['p-2', 'mcp__kubea__propose_troubleshooting_experience', { title: 't' }],
      ['p-3', 'mcp__ext__cmdb__update_ci', { id: '1' }],
      ['p-4', 'mcp__kubea__k8s_delete_pod', { pod: 'x' }],
      ['p-5', 'mcp__kubea__k8s_prepare_secret_update', { namespace: 'prod', name: 'db' }],
      ['p-6', 'Write', { file_path: './plan.md', content: 'hi' }],
      ['p-7', 'Edit', { file_path: './plan.md', old_string: 'a', new_string: 'b' }],
      ['p-8', 'MultiEdit', { file_path: './plan.md', edits: [] }],
      ['p-9', 'mcp__kubea__host_exec', { host_id: 'h1', command: 'systemctl restart nginx' }],
      ['p-10', 'Bash', { command: 'rm /tmp/foo' }],
    ] as const) {
      const res = await planGate.gate.beforeToolCall(makeCtx(id, name, args as Record<string, unknown>));
      assert.equal(res?.block, true, `plan mode must hard-block ${name} without parking`);
    }
    assert.equal(planGate.pending.size, 0, 'hard-blocked plan tools must never park');

    // Read-only tools (incl. export_logs, approved ext readonly, Tier 0 host_exec) allowed in plan mode
    assert.equal(await planGate.gate.beforeToolCall(makeCtx('p-ok1', 'mcp__kubea__export_logs', { source: 'unified' })), undefined);
    assert.equal(await planGate.gate.beforeToolCall(makeCtx('p-ok2', 'mcp__ext__cmdb__get_ci', {})), undefined);
    assert.equal(await planGate.gate.beforeToolCall(makeCtx('p-ok3', 'mcp__kubea__host_exec', { host_id: 'h1', command: 'df -h' })), undefined);

    // ExitPlanMode still parks and flips plan -> auto upon approval
    const exitP = planGate.gate.beforeToolCall(makeCtx('p-exit', 'ExitPlanMode', { plan: 'step 1' }));
    assert.equal(planGate.pending.size, 1);
    findPendingConfirm(planGate.pending, 'p-exit')!.settle('allow');
    assert.equal(await exitP, undefined);
    assert.equal(planGate.gate.getEffectiveMode(), 'auto');

    // 2. read_only_ceiling allows interactive personal_memory_write/delete ONLY, keeps propose/K8s/notify/ext hard-blocked even if mode=bypassPermissions
    const roGate = makeGate('bypassPermissions', {
      user_id: 'u-viewer',
      auth_mode: 'interactive',
      read_only_ceiling: true,
      allow_platform_shell: false,
      host_exec_policy: 'readonly',
      host_exec_tier0_policy: 'auto_approve',
      allowed_mcp_tools: [
        'mcp__kubea__get_events',
        'mcp__kubea__export_logs',
        'mcp__kubea__host_exec',
        'mcp__kubea__personal_memory_write',
        'mcp__kubea__personal_memory_delete',
        'mcp__kubea__propose_troubleshooting_experience',
        'mcp__kubea__k8s_delete_pod',
        'mcp__kubea__send_wecom_notification',
      ],
    });
    assert.equal(roGate.gate.getEffectiveMode(), 'default');
    assert.equal(await roGate.gate.beforeToolCall(makeCtx('r-1', 'mcp__kubea__personal_memory_write', {})), undefined);
    assert.equal(await roGate.gate.beforeToolCall(makeCtx('r-1b', 'mcp__kubea__personal_memory_delete', {})), undefined);
    assert.equal((await roGate.gate.beforeToolCall(makeCtx('r-1c', 'mcp__kubea__propose_troubleshooting_experience', {})))?.block, true);
    assert.equal((await roGate.gate.beforeToolCall(makeCtx('r-1d', 'mcp__kubea__send_wecom_notification', {})))?.block, true);
    assert.equal((await roGate.gate.beforeToolCall(makeCtx('r-2', 'mcp__kubea__k8s_delete_pod', {})))?.block, true);
    assert.equal((await roGate.gate.beforeToolCall(makeCtx('r-3', 'mcp__ext__cmdb__update_ci', {})))?.block, true);
    assert.equal(await roGate.gate.beforeToolCall(makeCtx('r-4', 'mcp__kubea__export_logs', {})), undefined);
    // Interactive read_only_ceiling viewer with host_exec_policy=readonly + auto_approve gets Tier 0 auto-approved even when effectiveMode is default
    assert.equal(await roGate.gate.beforeToolCall(makeCtx('r-5', 'mcp__kubea__host_exec', { host_id: 'h1', command: 'df -h' })), undefined);
    assert.equal(roGate.events.some((e) => e.event === 'host_exec_tier0_auto_approved'), true);
    assert.equal((await roGate.gate.beforeToolCall(makeCtx('r-6', 'mcp__kubea__host_exec', { host_id: 'h1', command: 'systemctl restart nginx' })))?.block, true);

    // 2b. Non-interactive, anonymous, /watch, and memory_disabled read_only_ceiling STILL hard-block personal_memory_write/delete
    for (const [label, blockedScope] of [
      ['watch', { auth_mode: 'watch' as const, user_id: 'u-viewer', read_only_ceiling: true, allow_platform_shell: false, allowed_mcp_tools: ['mcp__kubea__personal_memory_write', 'mcp__kubea__personal_memory_delete'] }],
      ['anonymous', { auth_mode: 'interactive' as const, user_id: '', read_only_ceiling: true, allow_platform_shell: false, allowed_mcp_tools: ['mcp__kubea__personal_memory_write', 'mcp__kubea__personal_memory_delete'] }],
      ['missing-auth-mode', { user_id: 'u-viewer', read_only_ceiling: true, allow_platform_shell: false, allowed_mcp_tools: ['mcp__kubea__personal_memory_write', 'mcp__kubea__personal_memory_delete'] }],
      ['memory-disabled', { auth_mode: 'interactive' as const, user_id: 'u-viewer', read_only_ceiling: true, allow_platform_shell: false, allowed_mcp_tools: ['mcp__kubea__get_events'] }],
    ] as const) {
      const blockedGate = makeGate('auto', blockedScope);
      assert.equal((await blockedGate.gate.beforeToolCall(makeCtx(`b-${label}-w`, 'mcp__kubea__personal_memory_write', {})))?.block, true, `${label} must block personal_memory_write`);
      assert.equal((await blockedGate.gate.beforeToolCall(makeCtx(`b-${label}-d`, 'mcp__kubea__personal_memory_delete', {})))?.block, true, `${label} must block personal_memory_delete`);
      assert.equal(blockedGate.pending.size, 0, `${label} must never park`);
    }

    assert.equal(PREFERRED_CORE_TOOLS.has('mcp__kubea__personal_memory_write'), true);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('host_exec session_once refreshes Tier 0 from Go on each turn, including a new Pi replica', async () => {
  const tools = new Set(['Read']);
  const pending = new Map<string, PendingPiConfirm>();
  const gateForTurn = (granted?: boolean) => createPermissionGate({
    sessionId: 's-session', sdkSessionId: 'pi:session', requestedPermissionMode: 'auto',
    scope: {
      user_id: 'alice', session_id: 's-session', auth_mode: 'interactive', host_exec_policy: 'operate',
      allowed_mcp_tools: ['mcp__kubea__host_exec'], host_exec_tier0_policy: 'session_once',
      host_exec_tier0_session_granted: granted,
    },
    workspaceCwd: tmpdir(), claudeConfigDir: tmpdir(), confirmTimeoutMs: 1000,
    alwaysAllowTools: tools, pendingConfirms: pending, confirmedInputs: new Map(), auditedToolCallIds: new Set(),
    emit: () => {}, postAudit: () => {},
  });
  const call = (id: string) => makeCtx(id, 'mcp__kubea__host_exec', { command: 'df -h' });
  const fresh = gateForTurn(true);
  assert.equal(await fresh.beforeToolCall(call('first')), undefined);
  assert.equal(pending.size, 0);
  const next = gateForTurn();
  assert.deepEqual([...tools], ['Read']);
  const parked = next.beforeToolCall(call('second'));
  await new Promise<void>((resolve) => setImmediate(resolve));
  assert.equal(pending.size, 1);
  findPendingConfirm(pending, 'second')!.settle('deny');
  assert.equal((await parked)?.block, true);
});

test('Unified host_exec AST front gate, tier0 policies (auto_approve / session_once / always_ask), and grayzone-classifier integration', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'kubea-host-exec-gate-'));
  const subModel = buildPiModel({ usingLlmRouter: true, role: 'sub', baseUrl: 'http://mock.invalid', modelName: 'qwen-flash' });

  try {
    // 1. Tier 3 hard-blocked EVEN under bypassPermissions + super-admin
    const bypassGate = createPermissionGate({
      sessionId: 's-bypass',
      sdkSessionId: 'pi:bypass',
      requestedPermissionMode: 'bypassPermissions',
      scope: { is_super_admin: true, allow_platform_shell: true, host_exec_policy: 'operate' },
      workspaceCwd: join(dir, 'ws'),
      claudeConfigDir: join(dir, 'claude'),
      confirmTimeoutMs: 5000,
      alwaysAllowTools: new Set(),
      pendingConfirms: new Map(),
      confirmedInputs: new Map(),
      auditedToolCallIds: new Set(),
      emit: () => {},
      postAudit: () => {},
    });
    assert.equal((await bypassGate.beforeToolCall(makeCtx('b-t3', 'mcp__kubea__host_exec', { command: 'cat /etc/shadow' })))?.block, true);
    assert.equal((await bypassGate.beforeToolCall(makeCtx('b-t3b', 'Bash', { command: 'rm -rf /' })))?.block, true);

    // 2. host_exec_policy enforcement: none -> -1, readonly -> 0, operate -> 2
    const roHostGate = createPermissionGate({
      sessionId: 's-ro-host',
      sdkSessionId: 'pi:ro-host',
      requestedPermissionMode: 'auto',
      scope: {
        user_id: 'u-ops',
        allow_platform_shell: false,
        host_exec_policy: 'readonly',
        host_exec_tier0_policy: 'auto_approve',
        allowed_mcp_tools: ['mcp__kubea__host_exec'],
      },
      workspaceCwd: join(dir, 'ws'),
      claudeConfigDir: join(dir, 'claude'),
      confirmTimeoutMs: 5000,
      alwaysAllowTools: new Set(),
      pendingConfirms: new Map(),
      confirmedInputs: new Map(),
      auditedToolCallIds: new Set(),
      emit: () => {},
      postAudit: () => {},
    });
    assert.equal(await roHostGate.beforeToolCall(makeCtx('h-t0', 'mcp__kubea__host_exec', { command: 'df -h' })), undefined);
    assert.equal((await roHostGate.beforeToolCall(makeCtx('h-t1', 'mcp__kubea__host_exec', { command: 'systemctl restart nginx' })))?.block, true);
    assert.equal((await roHostGate.beforeToolCall(makeCtx('h-t2', 'mcp__kubea__host_exec', { command: 'rm /tmp/foo' })))?.block, true);

    // 3. host_exec_tier0_policy = session_once grants ONLY Tier 0, NEVER Tier 1/2
    const sessionAllow = new Set<string>();
    const sessionPending = new Map<string, PendingPiConfirm>();
    const sessionEvents: SseEvent[] = [];
    const sessionGate = createPermissionGate({
      sessionId: 's-so',
      sdkSessionId: 'pi:so',
      requestedPermissionMode: 'auto',
      scope: {
        user_id: 'u-ops',
        allow_platform_shell: false,
        host_exec_policy: 'operate',
        host_exec_tier0_policy: 'session_once',
        allowed_mcp_tools: ['mcp__kubea__host_exec'],
      },
      workspaceCwd: join(dir, 'ws'),
      claudeConfigDir: join(dir, 'claude'),
      confirmTimeoutMs: 5000,
      alwaysAllowTools: sessionAllow,
      pendingConfirms: sessionPending,
      confirmedInputs: new Map(),
      auditedToolCallIds: new Set(),
      emit: (e) => sessionEvents.push(e),
      postAudit: () => {},
    });
    const firstT0 = sessionGate.beforeToolCall(makeCtx('so-1', 'mcp__kubea__host_exec', { command: 'ps aux' }));
    await new Promise((r) => setTimeout(r, 10));
    const req1 = sessionEvents.find((e) => e.event === 'tool_confirm_request')?.data as Record<string, unknown>;
    assert.equal(req1.single_approval_only, false);
    assert.equal(req1.risk_tier, 'tier0');
    findPendingConfirm(sessionPending, 'so-1')!.settle('allow_always');
    assert.equal(await firstT0, undefined);
    assert.equal(sessionAllow.has(HOST_EXEC_TIER0_SESSION_ALLOW_KEY), true);
    assert.equal(sessionAllow.has('mcp__kubea__host_exec'), false, 'must NEVER grant bare host_exec');

    // Second Tier 0 runs without popup
    assert.equal(await sessionGate.beforeToolCall(makeCtx('so-2', 'mcp__kubea__host_exec', { command: 'free -m' })), undefined);
    // Tier 1 STILL parks with single_approval_only = true!
    const t1P = sessionGate.beforeToolCall(makeCtx('so-3', 'mcp__kubea__host_exec', { command: 'systemctl restart nginx' }));
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(sessionPending.size, 1);
    const reqT1 = sessionEvents.filter((e) => e.event === 'tool_confirm_request').at(-1)?.data as Record<string, unknown>;
    assert.equal(reqT1.single_approval_only, true);
    assert.equal(reqT1.risk_tier, 'tier1');
    findPendingConfirm(sessionPending, 'so-3')!.settle('deny');
    await t1P;

    // 4. grayzone-classifier enabled for host_exec Tier 2: passes target='remote_host' + astSummary, attaches grayzone_reason, escalates deny
    assert.equal(
      isGrayZoneClassifierEligible({
        enabled: true,
        effectiveMode: 'auto',
        unattended: false,
        toolName: 'mcp__kubea__host_exec',
        tier: 2,
      }),
      true,
    );
    const seenPrompts: string[] = [];
    const gzCb = createGrayZoneClassifierCallback({
      enabled: true,
      subModel,
      subStreamFn: (_m, ctx) => {
        const promptText = String((ctx.messages.at(-1) as { content?: unknown })?.content ?? '');
        seenPrompts.push(promptText);
        if (promptText.includes('evil_custom_dropper')) {
          return makeStream(makeAssistant(JSON.stringify({ decision: 'deny', reason: '疑似恶意落盘脚本' })));
        }
        return makeStream(makeAssistant(JSON.stringify({ decision: 'allow', reason: '自定义只读脚本风险较低' })));
      },
    });

    const gzPending = new Map<string, PendingPiConfirm>();
    const gzEvents: SseEvent[] = [];
    const gzGate = createPermissionGate({
      sessionId: 's-gz-host',
      sdkSessionId: 'pi:gz-host',
      requestedPermissionMode: 'auto',
      scope: {
        user_id: 'u-ops',
        allow_platform_shell: false,
        host_exec_policy: 'operate',
        allowed_mcp_tools: ['mcp__kubea__host_exec'],
      },
      workspaceCwd: join(dir, 'ws'),
      claudeConfigDir: join(dir, 'claude'),
      confirmTimeoutMs: 5000,
      alwaysAllowTools: new Set(),
      pendingConfirms: gzPending,
      confirmedInputs: new Map(),
      auditedToolCallIds: new Set(),
      emit: (e) => gzEvents.push(e),
      postAudit: () => {},
      classifyGrayZone: async (cmd, sig, meta) => (gzCb ? gzCb(cmd, sig, meta) : null),
    });

    // Classifier escalates to deny -> blocked without parking
    const gzDeny = await gzGate.beforeToolCall(makeCtx('gz-1', 'mcp__kubea__host_exec', { command: 'evil_custom_dropper --run' }));
    assert.equal(gzDeny?.block, true);
    assert.match(seenPrompts[0], /远程宿主机/);
    assert.match(seenPrompts[0], /静态 AST 摘要/);

    // Classifier returns allow -> monotonic: STILL parks with grayzone_reason + shell_inspection + single_approval_only=true
    const gzAskP = gzGate.beforeToolCall(makeCtx('gz-2', 'mcp__kubea__host_exec', { command: 'unknown_custom_bin --check' }));
    await new Promise((r) => setTimeout(r, 20));
    const gzReq = gzEvents.find((e) => e.event === 'tool_confirm_request')?.data as Record<string, unknown>;
    assert.equal(gzReq.single_approval_only, true);
    assert.equal(gzReq.risk_tier, 'tier2');
    assert.ok(typeof gzReq.grayzone_reason === 'string' && gzReq.grayzone_reason.includes('自定义只读脚本'));
    assert.ok(gzReq.shell_inspection && (gzReq.shell_inspection as { tier: number }).tier === 2);
    findPendingConfirm(gzPending, 'gz-2')!.settle('allow');
    assert.equal(await gzAskP, undefined);

    // Secret skip preserved in classifyGrayZoneCommand
    let calledOnSecret = false;
    const secRes = await classifyGrayZoneCommand({
      command: 'custom_bin /etc/shadow',
      target: 'remote_host',
      subModel,
      subStreamFn: () => {
        calledOnSecret = true;
        return makeStream(makeAssistant('{"decision":"allow","reason":"ok"}'));
      },
    });
    assert.equal(calledOnSecret, false);
    assert.equal(secRes.decision, 'ask');
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('G7: empty workspaceCwd fails closed in isAllowedWritePath, checkToolPathScope, and builtinTools (never falls back to process.cwd)', async () => {
  assert.equal(isAllowedWritePath('./report.md', ''), false);
  assert.equal(isAllowedWritePath('./report.md', '   '), false);
  assert.equal(
    checkToolPathScope('Write', { file_path: './out.md' }, {
      workspaceCwd: '',
      claudeConfigDir: '',
      restricted: false,
      allowMemoryWrite: true,
    }).allowed,
    false,
  );

  const tools = createBuiltinTools({
    workspaceCwd: '',
    claudeConfigDir: '',
    allowPlatformShell: true,
    allowMemoryWrite: true,
    restricted: false,
    builtinToolsAccess: 'full',
  });
  const byName = new Map(tools.map((t) => [t.name, t]));
  assert.equal((await byName.get('Read')!.execute('1', { file_path: 'package.json' })).isError, true);
  assert.equal((await byName.get('Write')!.execute('2', { file_path: './should-not-write.txt', content: 'x' })).isError, true);
  assert.equal((await byName.get('Edit')!.execute('3', { file_path: 'package.json', old_string: 'a', new_string: 'b' })).isError, true);
  assert.equal((await byName.get('Glob')!.execute('4', { pattern: '*.json' })).isError, true);
  assert.equal((await byName.get('Grep')!.execute('5', { pattern: 'kubea' })).isError, true);
  assert.equal((await byName.get('Bash')!.execute('6', { command: 'echo hi' })).isError, true);
});

test('G9: Code Mode excludes host_file_read, probe_host, and export_logs', () => {
  assert.equal(isCodemodeAllowedReadonlyTool('mcp__kubea__host_file_read'), false);
  assert.equal(isCodemodeAllowedReadonlyTool('mcp__kubea__probe_host'), false);
  assert.equal(isCodemodeAllowedReadonlyTool('mcp__kubea__export_logs'), false);
  assert.equal(isCodemodeAllowedReadonlyTool('mcp__kubea__get_events'), true);
});

test('Capability-composed prompts, non-local kubernetes-mcp-server hiding, and X-Kubea-MCP-Scope forwarding across internal Go calls', async () => {
  // 1. Hide kubernetes-mcp-server when targeting non-local cluster
  assert.equal(shouldEnableKubernetesMcp({ allow_platform_shell: true }), true);
  assert.equal(shouldEnableKubernetesMcp({ allow_platform_shell: true, target_cluster: 'default' }), true);
  assert.equal(shouldEnableKubernetesMcp({ allow_platform_shell: true, target_cluster: 'c1', local_cluster: 'c1' }), true);
  assert.equal(shouldEnableKubernetesMcp({ allow_platform_shell: true, target_cluster: 'prod-bj', local_cluster: 'c1' }), false);
  assert.equal(shouldEnableKubernetesMcp({ allow_platform_shell: true, target_cluster: 'prod-bj' }), false);
  assert.equal(shouldEnableKubernetesMcp({ allow_platform_shell: false, target_cluster: 'c1', local_cluster: 'c1' }), false);

  // 2. Capability-composed prompt sections
  const nsOpPrompt = buildScopedSystemPrompt({
    user_id: 'u-ns-op',
    allow_platform_shell: false,
    allow_memory_write: false, // Even when allow_memory_write is false, interactive users get memory MCP guidance!
    host_exec_policy: 'readonly',
    allowed_mcp_tools: [
      'mcp__kubea__get_events',
      'mcp__kubea__query_logs',
      'mcp__kubea__export_logs',
      'mcp__kubea__k8s_rollout_restart',
      'mcp__kubea__host_exec',
      'mcp__kubea__personal_memory_write',
      'mcp__kubea__personal_memory_delete',
    ],
  });
  assert.ok(nsOpPrompt.includes('export_logs'), 'must guide AI to use export_logs');
  assert.ok(nsOpPrompt.includes('k8s_prepare_secret_update'), 'must include K8s write section when >=1 k8s_* write tool authorized');
  assert.ok(nsOpPrompt.includes('host_exec'), 'must include Host section when host_exec authorized');
  assert.ok(nsOpPrompt.includes('personal_memory_write'), 'must include interactive memory section without misusing allow_memory_write');
  assert.equal(nsOpPrompt.includes('Debian bookworm'), false, 'must NOT include platform shell section when allow_platform_shell=false');

  const pureViewerPrompt = buildScopedSystemPrompt({
    user_id: 'u-viewer',
    allow_platform_shell: false,
    read_only_ceiling: true,
    allowed_mcp_tools: ['mcp__kubea__get_events', 'mcp__kubea__query_logs', 'mcp__kubea__export_logs'],
  });
  assert.ok(pureViewerPrompt.includes('export_logs'));
  assert.equal(pureViewerPrompt.includes('k8s_rollout_restart'), false);
  assert.equal(pureViewerPrompt.includes('host_exec'), false);
  assert.equal(pureViewerPrompt.includes('personal_memory_write'), false);

  const interactiveViewerPrompt = buildScopedSystemPrompt({
    user_id: 'u-viewer',
    auth_mode: 'interactive',
    allow_platform_shell: false,
    read_only_ceiling: true,
    allowed_mcp_tools: [
      'mcp__kubea__get_events',
      'mcp__kubea__personal_memory_write',
      'mcp__kubea__personal_memory_delete',
    ],
  });
  assert.ok(interactiveViewerPrompt.includes('personal_memory_write'));
  assert.equal(interactiveViewerPrompt.includes('propose_troubleshooting_experience'), false);

  // 3. X-Kubea-MCP-Scope & X-Kubea-Tool-Use-Id header forwarding across internal Go calls
  const seenScopeHeaders: Array<{ url: string; scope: string | null; toolUseId: string | null; body?: string }> = [];
  const captureFetch: typeof fetch = async (input, init) => {
    const hdrs = new Headers(init?.headers);
    const url = String(input);
    seenScopeHeaders.push({
      url,
      scope: hdrs.get('x-kubea-mcp-scope'),
      toolUseId: hdrs.get('x-kubea-tool-use-id'),
      body: typeof init?.body === 'string' ? init.body : undefined,
    });
    if (url.includes('/external-mcp/catalog')) {
      return new Response(JSON.stringify({ msg: 'ok', data: { plugin_enabled: true, servers: [] } }), { status: 200 });
    }
    if (url.includes('/internal/artifacts/recall')) {
      return new Response(JSON.stringify({ msg: 'ok', data: { ref_id: 'art_1234', content: 'ok', offset: 0, next_offset: 2, total_bytes: 2 } }), { status: 200 });
    }
    if (url.includes('/internal/artifacts')) {
      return new Response(JSON.stringify({ msg: 'ok', data: { ref_id: 'art_1234', archived_bytes: 2 } }), { status: 200 });
    }
    if (url.includes('/entries') && init?.method === 'GET') {
      return new Response(JSON.stringify({ msg: 'ok', data: { entries: [] } }), { status: 200 });
    }
    if (url.includes('/entries') && init?.method === 'POST') {
      return new Response(JSON.stringify({ msg: 'ok', data: { count: 1 } }), { status: 200 });
    }
    return new Response(JSON.stringify({ msg: 'ok', data: { url: 'https://kubernetes.io/', status: 200, body: 'ok', raw_text: 'ok' } }), { status: 200 });
  };

  const tok = 'v2.scope.hmac';
  const extTransport = createGoExternalMcpTransport({ bffUrl: 'http://bff.local', sidecarToken: 'st', mcpScopeToken: tok, fetchFn: captureFetch });
  await extTransport.fetchCatalog({ userId: 'alice' });
  await extTransport.invokeTool({ server_id: 's1', tool_name: 't1', tool_use_id: 'call_ext_42', arguments: {} });
  const remoteArtifactStorage = createPluginStorage({
    mode: 'remote', bffUrl: 'http://bff.local', sidecarToken: 'st', mcpScopeToken: ` ${tok} `,
    workspaceBase: '/tmp/ws', sessionId: 's1', userId: 'alice', turnId: 't1', fetchFn: captureFetch,
  });
  await remoteArtifactStorage.archiveOutput({ sourceTool: 'Bash', content: 'ok' });
  await remoteArtifactStorage.recallOutput({ refId: 'art_1234' });
  await fetchViaGoWebAccessGateway({ bffUrl: 'http://bff.local', sidecarToken: 'st', mcpScopeToken: tok, url: 'https://kubernetes.io/', fetchFn: captureFetch });
  await notifyCheckpointToGo({
    bffUrl: 'http://bff.local', sidecarToken: 'st', mcpScopeToken: tok, fetchFn: captureFetch,
    record: { checkpoint_id: 'cp1', session_id: 's1', source_tool: 'Write', partial: false, manifest: [], skipped: [], total_bytes: 0, created_at: new Date().toISOString() },
  });
  const remoteStore = createRemoteSessionStore({ bffUrl: 'http://bff.local', sidecarToken: 'st', fetchFn: captureFetch });
  await remoteStore.listEntriesDetailed!('pi:s1', 'alice', { mcpScopeToken: tok });
  await remoteStore.appendEntries('pi:s1', 'alice', [{
    session_id: 'pi:s1', user_id: 'alice', entry_id: 'e1', parent_id: '', seq: 1, entry_type: 'message', payload: { role: 'user', content: 'hi' }, created_at: new Date().toISOString(),
  }], { mcpScopeToken: tok });

  // Also test postAgentAuditRecord forwarding X-Kubea-MCP-Scope
  const origFetch = globalThis.fetch;
  globalThis.fetch = captureFetch;
  try {
    postAgentAuditRecord('http://bff.local', 'st', 's1', { tool_name: 'Bash' }, { user_id: 'alice' }, tok);
    await new Promise((r) => setTimeout(r, 15));
  } finally {
    globalThis.fetch = origFetch;
  }

  assert.equal(seenScopeHeaders.length, 9);
  for (const call of seenScopeHeaders) {
    assert.equal(call.scope, tok, `expected X-Kubea-MCP-Scope on ${call.url}`);
  }
  const extInvokeCall = seenScopeHeaders.find((c) => c.url.includes('/external-mcp/invoke'));
  assert.equal(extInvokeCall?.toolUseId, 'call_ext_42');
  assert.ok(extInvokeCall?.body && JSON.parse(extInvokeCall.body).tool_use_id === 'call_ext_42');

  // Sanity check cd-tracking & structured metadata on classifyShellCommand
  const cdReport = classifyShellCommand('cd /etc && cd kubernetes && cat ./admin.conf', { target: 'host_exec', isSuperAdmin: true });
  assert.equal(cdReport.tier, 3);
  assert.equal(cdReport.hardBlocked, true);
  assert.equal(cdReport.hostK8sBypass, true);
  assert.ok(cdReport.binaries.includes('cd') && cdReport.binaries.includes('cat'));
  assert.ok(cdReport.touchedPaths.includes('/etc/kubernetes/admin.conf'));
});
