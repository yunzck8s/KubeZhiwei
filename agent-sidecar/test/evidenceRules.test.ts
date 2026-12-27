import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { buildScopedSystemPrompt, type ExecutionScope } from '../src/chatScope.ts';
import { KUBEA_COMPACTION_SYSTEM_PROMPT } from '../src/harness/pi/compaction.ts';
import { buildPiSubagentSpecs } from '../src/harness/pi/subagentTool.ts';

function assertEvidenceRules(prompt: string) {
  assert.equal(prompt.split('证据范围与自检').length, 2);
  assert.match(prompt, /本轮重新调用.*禁止将旧会话/);
  assert.match(prompt, /generated_at.*window.*不代表各源采集时间/);
  assert.match(prompt, /_coverage.*total.*shown.*omitted.*is_complete.*selection.*null.*未知/);
  assert.match(prompt, /is_complete=false.*topk.*禁止.*样本.*推广/);
  assert.match(prompt, /空序列.*不能当作零/);
  assert.match(prompt, /输出前核对.*反例/);
}

test('shared system prompt preserves evidence limits with platform, restricted and unattended scopes', () => {
  const scopes: (ExecutionScope | undefined)[] = [
    undefined,
    { is_super_admin: true, allow_platform_shell: true },
    { user_id: 'restricted', allow_platform_shell: false },
    { system_kind: 'schedule', allow_platform_shell: false },
    { system_kind: 'investigate', allow_platform_shell: false },
  ];
  for (const scope of scopes) {
    assertEvidenceRules(buildScopedSystemPrompt(scope));
    const prompt = buildScopedSystemPrompt(scope, '附加任务说明', '平台覆盖提示');
    assertEvidenceRules(prompt);
    assert.ok(prompt.includes('附加任务说明'));
    assert.equal(prompt.includes('平台覆盖提示'), Boolean(scope && scope.allow_platform_shell));
  }
});

test('Pi read-only subagents preserve evidence boundaries during delegation and Pi compaction', () => {
  const scoped = { allow_platform_shell: false, allowed_mcp_tools: ['mcp__kubea__get_inspection_snapshot'] };
  assert.equal(buildPiSubagentSpecs({ scope: undefined }), undefined);
  const superScope: ExecutionScope = { is_super_admin: true, allow_platform_shell: true };
  for (const scope of [superScope, scoped]) {
    const pi = buildPiSubagentSpecs({ scope })!;
    assert.equal(Object.keys(pi).length, scope === superScope ? 3 : 1);
    for (const role of Object.keys(pi)) {
      assertEvidenceRules(pi[role].systemPrompt);
    }
  }
  assert.match(KUBEA_COMPACTION_SYSTEM_PROMPT, /统计范围.*抽样.*截断.*总数.*展示数/);
});

test('inspection handbook separates high-restart population, termination dates and restart deltas', () => {
  const skill = readFileSync(new URL('../../skills/cluster-inspection/SKILL.md', import.meta.url), 'utf8');
  assert.match(skill, /本轮须重新调用.*generated_at.*window.*不代表各源采集时间/);
  assert.match(skill, /_coverage.*is_complete=false.*不得推断未展示对象/);
  assert.match(skill, /workloads\.pods\.high_restart.*recent\/older\/unknown.*last_termination_date_distribution/);
  assert.match(skill, /不得把 .*unhealthy_sample.*当作高重启全集.*窗口内终止的 Pod 数当作重启次数/);
  assert.match(skill, /increase\(kube_pod_container_status_restarts_total/);
});
