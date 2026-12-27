import test from 'node:test';
import assert from 'node:assert/strict';
import {
  HOST_EXPLORER_KUBEA_TOOLS,
  SUBAGENT_HARD_BANNED_TOOLS,
  SUBAGENT_HARD_BANNED_TOOL_SET,
  validateSubagentToolCall,
} from '../src/subagents.ts';
import { buildPiSubagentSpecs } from '../src/harness/pi/subagentTool.ts';
import { K8S_MCP_READONLY_TOOLS, KUBEA_MCP_K8S_WRITE_TOOLS } from '../src/remediationPermissions.ts';

test('buildPiSubagentSpecs registers 3 read-only subagents with strict write/Bash bans', () => {
  const agents = buildPiSubagentSpecs({
    scope: { is_super_admin: true, allow_platform_shell: true },
    k8sMcpEnabled: true,
    subagentConfig: { enabled: true, model_label: 'qwen-flash', effort: 'medium' },
  });

  assert.ok(agents);
  for (const spec of Object.values(agents)) {
    for (const banned of SUBAGENT_HARD_BANNED_TOOLS) {
      assert.ok(!spec.tools.includes(banned), spec.name + ' must exclude ' + banned);
    }
  }
  assert.deepEqual(Object.keys(agents).sort(), ['host-explorer', 'k8s-inspector', 'obs-investigator']);

  const k8s = agents['k8s-inspector'];
  assert.equal(k8s.maxTurns, 15);
  assert.ok(k8s.tools?.includes('mcp__kubea__get_events'));
  assert.ok(k8s.tools?.includes('mcp__kubea__get_k8s_resource'));
  for (const t of K8S_MCP_READONLY_TOOLS) {
    assert.equal(k8s.tools?.includes(t), true, `expected ${t} in k8s-inspector`);
  }
  for (const banned of ['Bash', 'Write', 'Edit', 'mcp__kubea__host_exec', ...KUBEA_MCP_K8S_WRITE_TOOLS]) {
    assert.equal(k8s.tools?.includes(banned), false);
    assert.equal(SUBAGENT_HARD_BANNED_TOOL_SET.has(banned), true);
  }

  const obs = agents['obs-investigator'];
  assert.equal(obs.maxTurns, 15);
  assert.ok(obs.tools?.includes('mcp__kubea__query_logs'));
  assert.ok(obs.tools?.includes('mcp__kubea__get_sla_error_details'));
  assert.ok(obs.tools?.includes('mcp__kubea__get_inspection_snapshot'));

  const host = agents['host-explorer'];
  assert.equal(host.maxTurns, 12);
  assert.deepEqual(host.tools, [...HOST_EXPLORER_KUBEA_TOOLS]);
});

test('buildPiSubagentSpecs intersects with execution_scope and omits host-explorer when unauthorized', () => {
  const scopedNoHost = buildPiSubagentSpecs({
    scope: {
      user_id: 'u-bob',
      allow_platform_shell: false,
      allowed_mcp_tools: ['mcp__kubea__get_events', 'mcp__kubea__query_logs', 'mcp__kubea__host_exec'],
    },
    k8sMcpEnabled: true,
    subagentConfig: { enabled: true },
  });

  assert.ok(scopedNoHost, 'expected subagents when enabled is true');
  assert.equal('host-explorer' in scopedNoHost, false, 'host-explorer must not be registered without host readonly tools');
  assert.deepEqual(scopedNoHost['k8s-inspector'].tools, ['mcp__kubea__get_events']);
  assert.deepEqual(scopedNoHost['obs-investigator'].tools, ['mcp__kubea__query_logs']);

  const scopedWithHost = buildPiSubagentSpecs({
    scope: {
      user_id: 'u-ops',
      allow_platform_shell: false,
      allowed_mcp_tools: ['mcp__kubea__list_hosts', 'mcp__kubea__probe_host'],
    },
  });
  assert.ok(scopedWithHost, 'expected subagents when enabled is omitted');
  assert.equal('host-explorer' in scopedWithHost, true);
  assert.deepEqual(scopedWithHost['host-explorer'].tools, ['mcp__kubea__list_hosts', 'mcp__kubea__probe_host']);
});

test('buildPiSubagentSpecs returns undefined and disables Agent/Task tools when subagentConfig.enabled is false', () => {
  const disabled = buildPiSubagentSpecs({
    scope: { is_super_admin: true, allow_platform_shell: true },
    k8sMcpEnabled: true,
    subagentConfig: { enabled: false, model_label: 'qwen-flash', effort: 'high' },
  });
  assert.equal(disabled, undefined);

  for (const name of ['Agent', 'Task']) {
    assert.equal(validateSubagentToolCall(name, { subagent_type: 'k8s-inspector' }, { allowedAgents: disabled }).allowed, false);
  }
});

test('diagnostic dispatch strips legacy run_in_background without changing other tools or bypassing checks', () => {
  const opts = { allowedAgents: { 'k8s-inspector': {} } };
  for (const name of ['Agent', 'Task']) {
    const cleanInput = Object.freeze({ subagent_type: 'k8s-inspector', prompt: '查事件' });
    assert.equal(validateSubagentToolCall(name, cleanInput, opts).updatedInput, undefined);
    for (const flag of [true, false]) {
      const input = Object.freeze({ subagent_type: 'k8s-inspector', prompt: '查事件', run_in_background: flag });
      assert.deepEqual(validateSubagentToolCall(name, input, opts).updatedInput, { subagent_type: 'k8s-inspector', prompt: '查事件' });
      assert.equal(validateSubagentToolCall(name, input, { ...opts, agentId: 'nested' }).allowed, false);
    }
    assert.equal(validateSubagentToolCall(name, { subagent_type: 'k8s-inspector', isolation: 'remote' }, opts).allowed, false);
  }
  assert.equal(validateSubagentToolCall('Bash', { run_in_background: true }, opts).updatedInput, undefined);
});

test('validateSubagentToolCall enforces registered agents and hard-banned tools in subagent context', () => {
  const agents = buildPiSubagentSpecs({
    scope: { is_super_admin: true, allow_platform_shell: true },
    k8sMcpEnabled: true,
    subagentConfig: { enabled: true },
  });

  assert.equal(validateSubagentToolCall('Agent', { subagent_type: 'general-purpose' }, { allowedAgents: agents }).allowed, false);
  assert.equal(validateSubagentToolCall('Task', { subagent_type: 'unknown-agent' }, { allowedAgents: agents }).allowed, false);
  assert.equal(validateSubagentToolCall('Agent', { subagent_type: 'k8s-inspector' }, { allowedAgents: undefined }).allowed, false);
  assert.equal(validateSubagentToolCall('Agent', { subagent_type: 'k8s-inspector' }, { allowedAgents: agents, subagentsDisabled: true }).allowed, false);
  assert.equal(validateSubagentToolCall('Agent', { subagent_type: 'k8s-inspector' }, { allowedAgents: agents }).allowed, true);

  assert.equal(SUBAGENT_HARD_BANNED_TOOL_SET.has('Bash'), true);
  assert.equal(validateSubagentToolCall('Bash', { command: 'ls' }, { agentId: 'sub-1', allowedAgents: agents }).allowed, false);
  assert.equal(validateSubagentToolCall('Write', { path: 'a.txt' }, { agentId: 'sub-1', allowedAgents: agents }).allowed, false);
  assert.equal(validateSubagentToolCall('mcp__kubea__k8s_delete_pod', {}, { agentId: 'sub-1', allowedAgents: agents }).allowed, false);
  assert.equal(validateSubagentToolCall('mcp__kubea__get_events', {}, { agentId: 'sub-1', allowedAgents: agents }).allowed, true);
});
