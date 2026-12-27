import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import {
  type ExecutionScope,
  STRIPPED_CHILD_ENV_KEYS,
  buildAuditPayload,
  buildScopedSystemPrompt,
  canInteractiveReadOnlyPersonalMemory,
  checkBashCommand,
  checkScopedToolDecision,
  checkScopedToolUse,
  filterMcpAllowedTools,
  isUnattendedSystemScope,
  resolveEffectivePermissionMode,
  sanitizeChildProcessEnv,
  shouldEnableKubernetesMcp,
} from '../src/chatScope.ts';
import { buildSafeBashEnv } from '../src/directShell.ts';
import { isDestructiveOrMutatingBash } from '../src/bashGuard.ts';
import { checkToolPathScope } from '../src/interactiveTools.ts';
import { buildPiSubagentSpecs } from '../src/harness/pi/subagentTool.ts';

function withTempWorkspace(fn: (ctx: { root: string; ws: string; otherWs: string; claudeDir: string }) => void): void {
  const root = mkdtempSync(join(tmpdir(), 'kubea-chat-scope-'));
  const ws = join(root, 'workspaces', 'ws-alice');
  const otherWs = join(root, 'workspaces', 'ws-bob');
  const claudeDir = join(root, 'claude');
  mkdirSync(join(ws, 'sub'), { recursive: true });
  mkdirSync(otherWs, { recursive: true });
  mkdirSync(join(claudeDir, 'memory'), { recursive: true });
  mkdirSync(join(claudeDir, 'plans'), { recursive: true });
  writeFileSync(join(ws, 'sub', 'notes.md'), 'hello', 'utf8');
  writeFileSync(join(otherWs, 'bob-secret.txt'), 'BOB_SECRET', 'utf8');
  try {
    fn({ root, ws, otherWs, claudeDir });
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}

test('sanitizeChildProcessEnv and buildSafeBashEnv strip Sidecar/MCP internal bearer secrets', () => {
  const dirty: Record<string, string | undefined> = {
    PATH: '/usr/bin',
    SIDECAR_TOKEN: 'sec-sidecar',
    KUBEA_MCP_TOKEN: 'sec-mcp',
    KUBEA_AGENT_SIDECAR_TOKEN: 'sec-agent-sidecar',
    KUBEA_AGENT_MCP_TOKEN: 'sec-agent-mcp',
    KUBEA_AGENT_SECRET: 'sec-agent',
  };
  const clean = sanitizeChildProcessEnv(dirty);
  assert.equal(clean.PATH, '/usr/bin');
  assert.equal(clean.KUBEA_AGENT_SECRET, undefined);
  for (const key of STRIPPED_CHILD_ENV_KEYS) {
    assert.equal(key in clean, false, `${key} must be stripped from child env`);
  }

  const savedSidecar = process.env.SIDECAR_TOKEN;
  const savedMcp = process.env.KUBEA_MCP_TOKEN;
  process.env.SIDECAR_TOKEN = 'leak-me';
  process.env.KUBEA_MCP_TOKEN = 'leak-mcp';
  try {
    const shellEnv = buildSafeBashEnv();
    assert.equal('SIDECAR_TOKEN' in shellEnv, false);
    assert.equal('KUBEA_MCP_TOKEN' in shellEnv, false);
    assert.equal(shellEnv.TERM, 'dumb');
  } finally {
    if (savedSidecar === undefined) delete process.env.SIDECAR_TOKEN;
    else process.env.SIDECAR_TOKEN = savedSidecar;
    if (savedMcp === undefined) delete process.env.KUBEA_MCP_TOKEN;
    else process.env.KUBEA_MCP_TOKEN = savedMcp;
  }
});

test('scoped non-admin execution disables k8s MCP, disallows Bash, filters MCP tools fail-closed, and downgrades bypassPermissions', () => {
  const scopedEmpty: ExecutionScope = {
    user_id: 'u-alice',
    actor: 'alice',
    target_cluster: 'TST-1',
    allow_platform_shell: false,
    allow_memory_write: false,
    // undefined simulates Go omitempty omitting an empty allowed_mcp_tools slice
  };
  assert.equal(shouldEnableKubernetesMcp(scopedEmpty), false);
  assert.ok(checkScopedToolDecision('Bash', scopedEmpty).denyReason);
  assert.equal(resolveEffectivePermissionMode('bypassPermissions', scopedEmpty), 'default');
  assert.equal(resolveEffectivePermissionMode('dontAsk', scopedEmpty), 'default');
  assert.equal(resolveEffectivePermissionMode('ask', scopedEmpty), 'default');
  assert.equal(resolveEffectivePermissionMode('auto', scopedEmpty), 'auto');

  const systemInvestigateScope: ExecutionScope = {
    user_id: 'system:investigate',
    actor: 'system:investigate',
    system_kind: 'investigate',
    target_cluster: 'TST-1',
    allow_platform_shell: false,
    allow_memory_write: false,
  };
  assert.equal(resolveEffectivePermissionMode('dontAsk', systemInvestigateScope), 'dontAsk');
  assert.equal(resolveEffectivePermissionMode('bypassPermissions', systemInvestigateScope), 'default');

  const baseTools = [
    'TodoWrite',
    'mcp__kubea__get_events',
    'mcp__kubea__host_exec',
    'mcp__kubernetes__pods_list',
  ];
  assert.deepEqual(filterMcpAllowedTools(baseTools, scopedEmpty), ['TodoWrite']);

  const scopedEvents: ExecutionScope = {
    ...scopedEmpty,
    allowed_mcp_tools: ['mcp__kubea__get_events'],
  };
  assert.deepEqual(filterMcpAllowedTools(baseTools, scopedEvents), ['TodoWrite', 'mcp__kubea__get_events']);

  const prompt = buildScopedSystemPrompt(scopedEvents);
  assert.equal(prompt.includes('cluster-admin'), false);
  assert.equal(prompt.includes('kubeconfig'), false);

  const superScope: ExecutionScope = {
    user_id: 'u-root',
    actor: 'admin',
    is_super_admin: true,
    allow_platform_shell: true,
    allow_memory_write: true,
  };
  assert.equal(shouldEnableKubernetesMcp(superScope), true);
  assert.equal(checkScopedToolDecision('Bash', superScope).denyReason, undefined);
  assert.equal(resolveEffectivePermissionMode('bypassPermissions', superScope), 'bypassPermissions');
  assert.deepEqual(filterMcpAllowedTools(baseTools, superScope), baseTools);
});

test('checkScopedToolUse confines Read/Glob/Grep/Write/Edit inside workspace and gates CLAUDE_CONFIG_DIR writes', () => {
  withTempWorkspace(({ ws, otherWs, claudeDir }) => {
    const scopeNoMem: ExecutionScope = {
      user_id: 'u-alice',
      actor: 'alice',
      allow_platform_shell: false,
      allow_memory_write: false,
      allowed_mcp_tools: ['mcp__kubea__get_events'],
    };

    const checkTool = (toolName: string, input: Record<string, unknown>, scope: ExecutionScope) =>
      checkScopedToolUse(toolName, input, { workspaceCwd: ws, claudeConfigDir: claudeDir, scope, checkPath: checkToolPathScope });

    // Blocks Bash, k8s MCP, and unauthorized kubea MCP tools
    assert.ok(checkTool('Bash', { command: 'id' }, scopeNoMem).denyReason);
    assert.ok(checkTool('mcp__kubernetes__pods_list', {}, scopeNoMem).denyReason);
    assert.ok(checkTool('mcp__kubea__host_exec', {}, scopeNoMem).denyReason);
    assert.equal(checkTool('mcp__kubea__get_events', {}, scopeNoMem).denyReason, undefined);

    // Allows workspace read/write/glob/grep
    assert.equal(checkTool('Read', { file_path: 'sub/notes.md' }, scopeNoMem).denyReason, undefined);
    assert.equal(checkTool('Write', { file_path: './out.md', content: 'ok' }, scopeNoMem).denyReason, undefined);
    assert.equal(checkTool('Glob', { pattern: '**/*.md' }, scopeNoMem).denyReason, undefined);

    // Blocks sensitive host paths, cross-workspace traversal, and symlink escape
    for (const badRead of [
      '/var/run/secrets/kubernetes.io/serviceaccount/token',
      '/proc/1/environ',
      '../ws-bob/bob-secret.txt',
      join(otherWs, 'bob-secret.txt'),
      join(claudeDir, 'memory', 'secret.md'),
    ]) {
      assert.ok(
        checkTool('Read', { file_path: badRead }, scopeNoMem).denyReason,
        `expected Read(${badRead}) to be blocked`,
      );
      assert.ok(
        checkTool('Grep', { path: badRead, pattern: 'TOKEN' }, scopeNoMem).denyReason,
        `expected Grep(${badRead}) to be blocked`,
      );
    }
    assert.ok(checkTool('Glob', { pattern: '/var/run/secrets/**' }, scopeNoMem).denyReason);

    const escapeLink = join(ws, 'escape-bob');
    symlinkSync(otherWs, escapeLink, process.platform === 'win32' ? 'junction' : 'dir');
    assert.ok(checkTool('Read', { file_path: 'escape-bob/bob-secret.txt' }, scopeNoMem).denyReason);

    // Blocks CLAUDE_CONFIG_DIR writes unless allow_memory_write === true
    const claudeMd = join(claudeDir, 'CLAUDE.md');
    assert.ok(checkTool('Write', { file_path: claudeMd, content: 'pwn' }, scopeNoMem).denyReason);
    const scopeWithMem: ExecutionScope = { ...scopeNoMem, allow_memory_write: true };
    assert.equal(checkTool('Write', { file_path: claudeMd, content: 'ok' }, scopeWithMem).denyReason, undefined);
  });
});

test('checkBashCommand blocks secret exfiltration and buildAuditPayload propagates actor identity', () => {
  assert.equal(checkBashCommand('kubectl get pods -A', isDestructiveOrMutatingBash).allowed, true);
  assert.equal(checkBashCommand('kubectl get pods -A', isDestructiveOrMutatingBash).destructive, false);
  assert.equal(checkBashCommand('kubectl delete pod foo', isDestructiveOrMutatingBash).allowed, true);
  assert.equal(checkBashCommand('kubectl delete pod foo', isDestructiveOrMutatingBash).destructive, true);

  assert.equal(checkBashCommand('printenv SIDECAR_TOKEN', isDestructiveOrMutatingBash).allowed, false);
  assert.equal(checkBashCommand('cat /proc/1/environ', isDestructiveOrMutatingBash).allowed, false);
  assert.equal(
    checkBashCommand('cat /var/run/secrets/kubernetes.io/serviceaccount/token', isDestructiveOrMutatingBash).allowed,
    false,
  );
  assert.equal(checkBashCommand('rm -rf /', isDestructiveOrMutatingBash).allowed, false);

  const audit = buildAuditPayload('s-1', { tool_name: 'DirectShell' }, { user_id: 'u-1', actor: 'alice' });
  assert.equal(audit.session_id, 's-1');
  assert.equal(audit.user_id, 'u-1');
  assert.equal(audit.actor, 'alice');
});

test('unattended scopes exclude memory-write MCP tools and prompts align with TodoWrite/subagents/3-layer memory', () => {
  const investigateScope: ExecutionScope = {
    user_id: 'system:investigate',
    system_kind: 'investigate',
    allow_platform_shell: false,
    allow_memory_write: false,
    allowed_mcp_tools: [
      'mcp__kubea__get_events',
      'mcp__kubea__personal_memory_write',
      'mcp__kubea__propose_troubleshooting_experience',
    ],
  };
  assert.equal(isUnattendedSystemScope(investigateScope), true);
  assert.ok(checkScopedToolDecision('Bash', investigateScope).denyReason);
  assert.ok(checkScopedToolDecision('mcp__kubea__personal_memory_delete', investigateScope).denyReason);

  assert.deepEqual(
    filterMcpAllowedTools(
      ['mcp__kubea__get_events', 'mcp__kubea__personal_memory_write', 'mcp__kubea__propose_troubleshooting_experience'],
      investigateScope,
    ),
    ['mcp__kubea__get_events'],
  );
  assert.ok(checkScopedToolDecision('mcp__kubea__personal_memory_write', investigateScope).denyReason);
  assert.ok(checkScopedToolDecision('mcp__kubea__propose_troubleshooting_experience', investigateScope).denyReason);

  const experts = [
    { name: 'k8s-inspector', tools: ['mcp__kubea__get_events'] },
    { name: 'obs-investigator', tools: ['mcp__kubea__query_metrics'] },
    { name: 'evidence-verifier', tools: [] },
  ];
  const platformPrompt = buildScopedSystemPrompt({ user_id: 'u-admin', auth_mode: 'interactive', is_super_admin: true, allow_platform_shell: true }, undefined, undefined, experts);
  assert.ok(platformPrompt.includes('仅在阶段切换时'));
  assert.ok(platformPrompt.includes('k8s-inspector'));
  assert.ok(platformPrompt.includes('obs-investigator'));
  assert.ok(platformPrompt.includes('search_troubleshooting_experience'));
  assert.ok(platformPrompt.includes('personal_memory_write'));
  assert.equal(platformPrompt.includes('全局记忆文件位于'), false);

  const scopedInteractivePrompt = buildScopedSystemPrompt({
    user_id: 'u-alice',
    allow_platform_shell: false,
    allow_memory_write: true,
  }, undefined, undefined, experts);
  assert.ok(scopedInteractivePrompt.includes('personal_memory_write'));
  for (const prompt of [platformPrompt, scopedInteractivePrompt, buildScopedSystemPrompt(investigateScope, undefined, undefined, experts)]) {
    assert.match(prompt, /evidence-verifier.*depends_on/);
    assert.ok(!prompt.includes('host-explorer'));
    assert.match(prompt, /同一批.*等待.*补查/);
    assert.match(prompt, /每条证据只分配给一个任务/);
  }
  assert.equal(scopedInteractivePrompt.includes('/app/data/claude/CLAUDE.md'), false);
});

test('expert instructions follow the available roster and omit unavailable reviewers', () => {
  const scopedEvents: ExecutionScope = { allow_platform_shell: false, allowed_mcp_tools: ['mcp__kubea__get_events'] };
  const disabled = buildScopedSystemPrompt(scopedEvents);
  assert.doesNotMatch(disabled, /k8s-inspector|evidence-verifier|同一批并行/);
  const scopedPrompt = (scope: ExecutionScope) => {
    const specs = buildPiSubagentSpecs({ scope, k8sMcpEnabled: false });
    return buildScopedSystemPrompt(scope, undefined, undefined, Object.values(specs ?? {}));
  };
  const limited = scopedPrompt(scopedEvents);
  assert.match(limited, /k8s-inspector（get_events）/);
  assert.doesNotMatch(limited, /get_secret_metadata|Pod\/Deployment\/Event|query_metrics/);
  assert.doesNotMatch(limited, /obs-investigator|evidence-verifier|depends_on/);
  const metrics = scopedPrompt({ allow_platform_shell: false, allowed_mcp_tools: ['mcp__kubea__query_metrics'] });
  assert.match(metrics, /obs-investigator（query_metrics）/);
  assert.doesNotMatch(metrics, /k8s-inspector|资源专家|get_events|query_logs/);
});

test('platform, scoped and unattended prompts share the diagram rule limited to the MermaidDiagram subset', () => {
  const platform = buildScopedSystemPrompt({ is_super_admin: true, allow_platform_shell: true });
  const scoped = buildScopedSystemPrompt({ user_id: 'u-1', allow_platform_shell: false });
  const unattended = buildScopedSystemPrompt({ user_id: 'system:schedule', system_kind: 'schedule', allow_platform_shell: false });
  assert.notEqual(platform, scoped);
  for (const prompt of [platform, scoped, unattended]) {
    assert.match(prompt, /图示约定：流程、调用链路与拓扑用 ```mermaid 代码块绘制/);
    for (const syntax of ['A((文本))', '-.->', '==>', '-->|标签|', 'subgraph', 'sequenceDiagram', 'stateDiagram-v2']) {
      assert.ok(prompt.includes(syntax), `diagram rule must list ${syntax}`);
    }
    assert.match(prompt, /分层清单、组件与端口对照用 Markdown 表格/);
    assert.match(prompt, /不要用 ├ └ │ ─ 等字符拼框线图/);
    assert.match(prompt, /【结论】根因判断/);
  }
});

test('plan mode leaves memory reads available without suggesting or exposing writes', () => {
  const read = 'mcp__kubea__personal_memory_read';
  const writes = ['personal_memory_write', 'personal_memory_delete', 'propose_troubleshooting_experience'];
  const tools = [read, ...writes.map((name) => 'mcp__kubea__' + name)];
  for (const readOnly of [true, false]) {
    const scope: ExecutionScope = {
      user_id: 'u-plan',
      auth_mode: 'interactive',
      permission_mode: 'plan',
      read_only_ceiling: readOnly,
      allow_platform_shell: !readOnly,
      allowed_mcp_tools: tools,
    };
    const prompt = buildScopedSystemPrompt(scope);
    assert.ok(prompt.includes('personal_memory_read'));
    assert.equal(canInteractiveReadOnlyPersonalMemory(scope), false);
    assert.deepEqual(filterMcpAllowedTools(tools, scope), [read]);
    for (const name of writes) {
      assert.equal(prompt.includes(name), false, name);
      assert.ok(checkScopedToolDecision('mcp__kubea__' + name, scope).denyReason);
    }
  }
});

test('Memory V3: interactive read_only_ceiling unlocks Layer 3 personal memory only and honors memory_disabled', () => {
  // Helper matrix
  assert.equal(canInteractiveReadOnlyPersonalMemory({ auth_mode: 'interactive', user_id: 'u-viewer' }), true);
  assert.equal(canInteractiveReadOnlyPersonalMemory(undefined), false);
  assert.equal(canInteractiveReadOnlyPersonalMemory({ auth_mode: 'interactive', user_id: '   ' }), false);
  assert.equal(canInteractiveReadOnlyPersonalMemory({ user_id: 'u-viewer' }), false);
  assert.equal(canInteractiveReadOnlyPersonalMemory({ auth_mode: 'watch', user_id: 'u-viewer' }), false);
  assert.equal(canInteractiveReadOnlyPersonalMemory({ auth_mode: 'investigate', user_id: 'u-viewer' }), false);
  assert.equal(canInteractiveReadOnlyPersonalMemory({ auth_mode: 'schedule', user_id: 'u-viewer' }), false);
  assert.equal(canInteractiveReadOnlyPersonalMemory({ auth_mode: 'interactive', user_id: 'u-viewer', system_kind: 'investigate' }), false);

  const interactiveRoScope: ExecutionScope = {
    user_id: 'u-viewer',
    auth_mode: 'interactive',
    read_only_ceiling: true,
    allow_platform_shell: false,
    allowed_mcp_tools: [
      'mcp__kubea__personal_memory_list',
      'mcp__kubea__personal_memory_read',
      'mcp__kubea__search_troubleshooting_experience',
      'mcp__kubea__get_events',
      'mcp__kubea__personal_memory_write',
      'mcp__kubea__personal_memory_delete',
      'mcp__kubea__propose_troubleshooting_experience',
      'mcp__kubea__k8s_delete_pod',
      'mcp__kubea__send_wecom_notification',
    ],
  };

  // Interactive read_only_ceiling allows personal_memory_write/delete ONLY
  assert.equal(checkScopedToolDecision('mcp__kubea__personal_memory_write', interactiveRoScope).denyReason, undefined);
  assert.equal(checkScopedToolDecision('mcp__kubea__personal_memory_delete', interactiveRoScope).denyReason, undefined);
  assert.ok(checkScopedToolDecision('mcp__kubea__propose_troubleshooting_experience', interactiveRoScope).denyReason);
  assert.ok(checkScopedToolDecision('mcp__kubea__k8s_delete_pod', interactiveRoScope).denyReason);
  assert.ok(checkScopedToolDecision('mcp__kubea__send_wecom_notification', interactiveRoScope).denyReason);

  // Prompt uses PERSONAL_INTERACTIVE_MEMORY_SECTION (includes personal memory write/delete + V3 guardrails, omits propose)
  const roPrompt = buildScopedSystemPrompt(interactiveRoScope);
  for (const expected of [
    'personal_memory_list',
    'personal_memory_read',
    'personal_memory_write',
    'personal_memory_delete',
    'search_troubleshooting_experience',
    '用户本轮最新指令 > 本会话上下文 > Layer 3 个人记忆 > Layer 2 全局排障经验',
    '仅作待核验线索/假设',
    '严禁写入敏感凭证或临时一次性 Pod 名',
  ]) {
    assert.ok(roPrompt.includes(expected), `PERSONAL_INTERACTIVE_MEMORY_SECTION missing: ${expected}`);
  }
  assert.equal(roPrompt.includes('propose_troubleshooting_experience'), false);

  // Full interactive prompt includes all V3 guardrails AND propose_troubleshooting_experience
  const fullPrompt = buildScopedSystemPrompt({ auth_mode: 'interactive', user_id: 'u-op', allow_platform_shell: false });
  assert.ok(fullPrompt.includes('用户本轮最新指令 > 本会话上下文 > Layer 3 个人记忆 > Layer 2 全局排障经验'));
  assert.ok(fullPrompt.includes('仅作待核验线索/假设'));
  assert.ok(fullPrompt.includes('propose_troubleshooting_experience'));

  // Non-interactive / anonymous / watch read_only_ceiling still block personal_memory_write & fall back to READONLY_MEMORY_SECTION
  for (const blockedScope of [
    { ...interactiveRoScope, user_id: '' },
    { ...interactiveRoScope, auth_mode: undefined },
    { ...interactiveRoScope, auth_mode: 'watch' as const },
    { ...interactiveRoScope, auth_mode: 'schedule' as const },
  ]) {
    assert.ok(checkScopedToolDecision('mcp__kubea__personal_memory_write', blockedScope).denyReason);
    assert.ok(checkScopedToolDecision('mcp__kubea__personal_memory_delete', blockedScope).denyReason);
    const p = buildScopedSystemPrompt(blockedScope);
    assert.equal(p.includes('personal_memory_write'), false);
    assert.equal(p.includes('propose_troubleshooting_experience'), false);
  }

  // memory_disabled (allowed_mcp_tools omits personal_memory_write/delete) denies writes & falls back to READONLY_MEMORY_SECTION
  const roMemoryDisabled: ExecutionScope = {
    user_id: 'u-viewer',
    auth_mode: 'interactive',
    read_only_ceiling: true,
    allow_platform_shell: false,
    allowed_mcp_tools: ['mcp__kubea__get_events'],
  };
  assert.ok(checkScopedToolDecision('mcp__kubea__personal_memory_write', roMemoryDisabled).denyReason);
  assert.ok(checkScopedToolDecision('mcp__kubea__personal_memory_delete', roMemoryDisabled).denyReason);
  assert.equal(buildScopedSystemPrompt(roMemoryDisabled).includes('personal_memory_write'), false);

  const rwMemoryDisabled: ExecutionScope = {
    user_id: 'u-op',
    auth_mode: 'interactive',
    allow_platform_shell: false,
    allowed_mcp_tools: ['mcp__kubea__get_events'],
  };
  assert.ok(checkScopedToolDecision('mcp__kubea__personal_memory_write', rwMemoryDisabled).denyReason);
  const rwDisabledPrompt = buildScopedSystemPrompt(rwMemoryDisabled);
  assert.equal(rwDisabledPrompt.includes('personal_memory_write'), false);
  assert.equal(rwDisabledPrompt.includes('propose_troubleshooting_experience'), false);

  const rwMemoryDisabledProposeOnly: ExecutionScope = {
    user_id: 'u-op',
    auth_mode: 'interactive',
    allow_platform_shell: false,
    allowed_mcp_tools: ['mcp__kubea__get_events', 'mcp__kubea__propose_troubleshooting_experience'],
  };
  const proposeOnlyPrompt = buildScopedSystemPrompt(rwMemoryDisabledProposeOnly);
  assert.equal(proposeOnlyPrompt.includes('personal_memory_write'), false);
  assert.equal(proposeOnlyPrompt.includes('personal_memory_delete'), false);
  assert.ok(proposeOnlyPrompt.includes('propose_troubleshooting_experience'));
  assert.ok(proposeOnlyPrompt.includes('仅作待核验线索/假设'));

  // SuperAdmin / platform shell user with memory_disabled (explicit allowed_mcp_tools omitting personal_memory_write/delete)
  const superMemoryDisabled: ExecutionScope = {
    user_id: 'u-root',
    actor: 'admin',
    auth_mode: 'interactive',
    is_super_admin: true,
    allow_platform_shell: true,
    allowed_mcp_tools: [
      'mcp__kubea__get_events',
      'mcp__kubea__propose_troubleshooting_experience',
    ],
  };
  const candidateTools = [
    'mcp__kubea__get_events',
    'mcp__kubea__personal_memory_write',
    'mcp__kubea__personal_memory_delete',
    'mcp__kubea__propose_troubleshooting_experience',
    'mcp__kubernetes__pods_list',
  ];
  assert.deepEqual(filterMcpAllowedTools(candidateTools, superMemoryDisabled), [
    'mcp__kubea__get_events',
    'mcp__kubea__propose_troubleshooting_experience',
    'mcp__kubernetes__pods_list',
  ]);
  assert.ok(checkScopedToolDecision('mcp__kubea__personal_memory_write', superMemoryDisabled).denyReason);
  assert.ok(checkScopedToolDecision('mcp__kubea__personal_memory_delete', superMemoryDisabled).denyReason);
  assert.equal(checkScopedToolDecision('mcp__kubea__get_events', superMemoryDisabled).denyReason, undefined);
  assert.equal(checkScopedToolDecision('mcp__kubea__propose_troubleshooting_experience', superMemoryDisabled).denyReason, undefined);
  assert.equal(checkScopedToolDecision('Bash', superMemoryDisabled).denyReason, undefined);

  // SuperAdmin with allowed_mcp_tools === undefined keeps existing behavior (all allowed)
  const superUndefinedTools: ExecutionScope = {
    user_id: 'u-root',
    actor: 'admin',
    auth_mode: 'interactive',
    is_super_admin: true,
    allow_platform_shell: true,
  };
  assert.deepEqual(filterMcpAllowedTools(candidateTools, superUndefinedTools), candidateTools);
  assert.equal(checkScopedToolDecision('mcp__kubea__personal_memory_write', superUndefinedTools).denyReason, undefined);
  assert.equal(checkScopedToolDecision('mcp__kubea__personal_memory_delete', superUndefinedTools).denyReason, undefined);
});
