import test from 'node:test';
import assert from 'node:assert/strict';
import { detectHostK8sBypassCommand } from '../src/bashGuard.ts';
import {
  buildToolConfirmMeta,
  canAutoApproveHostExecTier0,
  evaluateAutoPreToolDecision,
  interactiveToolAskReason,
  isSingleApprovalOnlyTool,
  mustApproveThisCall,
} from '../src/confirmPolicy.ts';
import { buildScopedSystemPrompt } from '../src/chatScope.ts';
import { KUBEA_MCP_K8S_WRITE_TOOLS } from '../src/remediationPermissions.ts';

test('detectHostK8sBypassCommand warns on mutating kubectl/helm and admin.conf reads without blocking', () => {
  assert.equal(detectHostK8sBypassCommand(''), null);
  assert.equal(detectHostK8sBypassCommand('systemctl status nginx'), null);
  assert.equal(detectHostK8sBypassCommand('kubectl get pods -A'), null);
  assert.equal(detectHostK8sBypassCommand('kubectl -n prod rollout status deploy/api'), null);
  assert.equal(detectHostK8sBypassCommand('helm list -A'), null);

  const mutKubectl = detectHostK8sBypassCommand('kubectl -n prod delete pod web-0');
  assert.ok(mutKubectl && mutKubectl.includes('kubectl/helm'));

  const mutRollout = detectHostK8sBypassCommand('kubectl --context=prod rollout restart deploy/api');
  assert.ok(mutRollout && mutRollout.includes('kubectl/helm'));

  const mutHelm = detectHostK8sBypassCommand('helm upgrade --install app ./chart -n prod');
  assert.ok(mutHelm && mutHelm.includes('kubectl/helm'));

  const adminConf = detectHostK8sBypassCommand('cat /etc/kubernetes/admin.conf');
  assert.ok(adminConf && adminConf.includes('admin.conf'));

  const superAdminConf = detectHostK8sBypassCommand('kubectl --kubeconfig=/etc/kubernetes/super-admin.conf apply -f x.yaml');
  assert.ok(superAdminConf && superAdminConf.includes('admin.conf'));
});

test('isSingleApprovalOnlyTool enforces single approval for k8s writes, host_exec, wecom, non-readonly k8s MCP, and mutating Bash', () => {
  for (const tool of KUBEA_MCP_K8S_WRITE_TOOLS) {
    assert.equal(isSingleApprovalOnlyTool(tool), true, `${tool} must be single-approval-only`);
  }
  assert.equal(isSingleApprovalOnlyTool('mcp__kubea__host_exec', { command: 'uptime' }), true);
  assert.equal(isSingleApprovalOnlyTool('mcp__kubea__send_wecom_notification'), true);
  assert.equal(isSingleApprovalOnlyTool('mcp__kubernetes__pods_delete'), true);
  assert.equal(isSingleApprovalOnlyTool('mcp__kubernetes__resources_create_or_update'), true);
  assert.equal(isSingleApprovalOnlyTool('Bash', { command: 'kubectl delete pod x -n prod' }), true);

  assert.equal(isSingleApprovalOnlyTool('Bash', { command: 'kubectl get pods -A' }), false);
  assert.equal(isSingleApprovalOnlyTool('Bash'), false);
  assert.equal(isSingleApprovalOnlyTool('mcp__kubernetes__pods_list'), false);
  assert.equal(isSingleApprovalOnlyTool('mcp__kubea__get_secret_metadata'), false);
  assert.equal(isSingleApprovalOnlyTool('Write', { file_path: './report.md' }), false);
});

test('buildToolConfirmMeta sets single_approval_only and populates risk_warning only on host_exec K8s bypass', () => {
  const hostSafe = buildToolConfirmMeta('mcp__kubea__host_exec', { command: 'systemctl status kubelet' });
  assert.deepEqual(hostSafe, { single_approval_only: true });

  const hostBypass = buildToolConfirmMeta('mcp__kubea__host_exec', { command: 'kubectl apply -f /tmp/x.yaml' });
  assert.equal(hostBypass.single_approval_only, true);
  assert.ok(hostBypass.risk_warning && hostBypass.risk_warning.includes('kubectl/helm'));

  const bashBypass = buildToolConfirmMeta('Bash', { command: 'kubectl apply -f /tmp/x.yaml' });
  assert.deepEqual(bashBypass, { single_approval_only: true });

  const readonlyMeta = buildToolConfirmMeta('Bash', { command: 'ls -la' });
  assert.deepEqual(readonlyMeta, { single_approval_only: false });
});

test('evaluateAutoPreToolDecision routes readonly, safe/mutating Bash/host_exec, k8s writes, kubernetes MCP, and wecom cleanly', () => {
  const alwaysAllow = new Set<string>([
    'WebSearch',
    'mcp__kubea__host_exec',
    'mcp__kubea__k8s_delete_pod',
    'mcp__kubea__k8s_prepare_secret_update',
  ]);

  assert.equal(evaluateAutoPreToolDecision('mcp__kubea__get_secret_metadata').permissionDecision, 'allow');
  assert.equal(evaluateAutoPreToolDecision('mcp__kubernetes__pods_list').permissionDecision, 'allow');
  assert.equal(evaluateAutoPreToolDecision('Read').permissionDecision, 'allow');
  assert.equal(evaluateAutoPreToolDecision('Write').permissionDecision, 'allow');
  assert.equal(evaluateAutoPreToolDecision('WebSearch', {}, alwaysAllow).permissionDecision, 'allow');

  assert.equal(evaluateAutoPreToolDecision('Bash', { command: 'kubectl get pods -A' }).permissionDecision, 'allow');
  // Tier 0 host_exec defaults to auto_approve in auto mode; always_ask asks; session_once asks until tier0 grant
  const hostSafeAuto = evaluateAutoPreToolDecision('mcp__kubea__host_exec', { command: 'df -h' }, alwaysAllow, {
    host_exec_policy: 'readonly',
    host_exec_tier0_policy: 'auto_approve',
  });
  assert.equal(hostSafeAuto.permissionDecision, 'allow');
  assert.equal(hostSafeAuto.shellInspection?.tier, 0);

  const hostSafeAlwaysAsk = evaluateAutoPreToolDecision('mcp__kubea__host_exec', { command: 'df -h' }, alwaysAllow, {
    host_exec_policy: 'readonly',
    host_exec_tier0_policy: 'always_ask',
  });
  assert.equal(hostSafeAlwaysAsk.permissionDecision, 'ask');

  const bashWrite = evaluateAutoPreToolDecision('Bash', { command: 'kubectl rollout restart deploy/app' });
  assert.equal(bashWrite.permissionDecision, 'ask');

  const bashUnknown = evaluateAutoPreToolDecision('Bash', { command: '$dynamic_cmd arg' });
  assert.equal(bashUnknown.permissionDecision, 'ask');

  // Reading /etc/kubernetes/admin.conf is Tier 3 hard-blocked (deny) with admin.conf warning!
  const hostAdminConf = evaluateAutoPreToolDecision(
    'mcp__kubea__host_exec',
    { command: 'cat /etc/kubernetes/admin.conf' },
    alwaysAllow,
    { is_super_admin: true, host_exec_policy: 'operate' },
  );
  assert.equal(hostAdminConf.permissionDecision, 'deny');
  assert.equal(hostAdminConf.shellInspection?.tier, 3);
  assert.equal(hostAdminConf.shellInspection?.hostK8sBypass, true);

  // Super-admin kubectl mutation on host_exec is Tier 2 ask with bypass warning
  const hostSuperK8s = evaluateAutoPreToolDecision(
    'mcp__kubea__host_exec',
    { command: 'kubectl delete pod foo' },
    alwaysAllow,
    { is_super_admin: true, host_exec_policy: 'operate' },
  );
  assert.equal(hostSuperK8s.permissionDecision, 'ask');
  assert.equal(hostSuperK8s.shellInspection?.tier, 2);
  assert.ok(hostSuperK8s.permissionDecisionReason?.includes('kubectl/helm'));

  const hostMut = evaluateAutoPreToolDecision('mcp__kubea__host_exec', { command: 'systemctl restart nginx' }, alwaysAllow, {
    host_exec_policy: 'operate',
  });
  assert.equal(hostMut.permissionDecision, 'ask');
  assert.equal(hostMut.shellInspection?.tier, 1);
  assert.ok(hostMut.permissionDecisionReason?.includes('远程主机'));

  for (const tool of KUBEA_MCP_K8S_WRITE_TOOLS) {
    const dec = evaluateAutoPreToolDecision(tool, {}, alwaysAllow);
    assert.equal(dec.permissionDecision, 'ask', `${tool} must always ask in auto mode`);
  }

  assert.equal(evaluateAutoPreToolDecision('mcp__kubernetes__pods_delete').permissionDecision, 'ask');
  assert.equal(evaluateAutoPreToolDecision('mcp__kubea__send_wecom_notification').permissionDecision, 'ask');
  assert.ok(interactiveToolAskReason('mcp__kubea__k8s_prepare_secret_update').includes('Secret'));
});

test('mustApproveThisCall separates per-call parking from single_approval_only across all modes (§4.1)', () => {
  // 3 strong interactive tools always park in every interactive mode (including bypassPermissions), never in dontAsk
  for (const tool of ['AskUserQuestion', 'ExitPlanMode', 'mcp__kubea__k8s_prepare_secret_update']) {
    for (const mode of ['auto', 'default', 'acceptEdits', 'plan', 'bypassPermissions'] as const) {
      assert.equal(mustApproveThisCall(tool, {}, mode), true, `${tool} must park in ${mode}`);
      assert.equal(isSingleApprovalOnlyTool(tool, {}), true, `${tool} cannot enter alwaysAllowTools`);
    }
    assert.equal(mustApproveThisCall(tool, {}, 'dontAsk'), false, `${tool} must not park in dontAsk`);
  }

  // High-risk ops always park in auto/default/acceptEdits and never enter alwaysAllowTools
  const highRiskCalls: Array<[string, Record<string, unknown>]> = [
    ...KUBEA_MCP_K8S_WRITE_TOOLS.map((t): [string, Record<string, unknown>] => [t, {}]),
    ['mcp__kubea__host_exec', { command: 'uptime' }],
    ['mcp__kubea__send_wecom_notification', {}],
    ['mcp__kubernetes__pods_delete', {}],
    ['mcp__kubernetes__pods_exec', {}],
    ['mcp__kubernetes__pods_run', {}],
    ['mcp__kubernetes__resources_create_or_update', {}],
    ['mcp__kubernetes__resources_delete', {}],
    ['mcp__kubernetes__resources_scale', {}],
    ['Bash', { command: 'kubectl -n kube-system delete pod foo' }],
    ['Bash', { command: '$unknown_cmd' }],
  ];
  for (const [tool, input] of highRiskCalls) {
    assert.equal(isSingleApprovalOnlyTool(tool, input), true, `${tool} must be single_approval_only`);
    for (const mode of ['auto', 'default', 'acceptEdits'] as const) {
      assert.equal(mustApproveThisCall(tool, input, mode), true, `${tool} must require approval in ${mode}`);
    }
    assert.equal(mustApproveThisCall(tool, input, 'dontAsk'), false, `${tool} must not park in dontAsk`);
  }

  // Readonly Bash does not require per-call approval or single_approval_only
  assert.equal(isSingleApprovalOnlyTool('Bash', { command: 'grep "kubectl delete" audit.log' }), false);
  assert.equal(mustApproveThisCall('Bash', { command: 'grep "kubectl delete" audit.log' }, 'auto'), false);

  // Tier 0 host_exec auto_approve aligns across auto, plan, and interactive read_only_ceiling scopes
  const roInteractiveScope = {
    auth_mode: 'interactive' as const,
    read_only_ceiling: true,
    host_exec_policy: 'readonly' as const,
    host_exec_tier0_policy: 'auto_approve' as const,
  };
  const opScope = {
    auth_mode: 'interactive' as const,
    read_only_ceiling: false,
    host_exec_policy: 'operate' as const,
    host_exec_tier0_policy: 'auto_approve' as const,
  };
  assert.equal(canAutoApproveHostExecTier0('auto', opScope), true);
  assert.equal(canAutoApproveHostExecTier0('plan', opScope), true);
  assert.equal(canAutoApproveHostExecTier0('default', opScope), false);
  assert.equal(canAutoApproveHostExecTier0('default', roInteractiveScope), true);
  assert.equal(canAutoApproveHostExecTier0('default', { ...roInteractiveScope, auth_mode: 'watch' }), false);
  assert.equal(mustApproveThisCall('mcp__kubea__host_exec', { command: 'df -h' }, 'plan', opScope), false);
  assert.equal(mustApproveThisCall('mcp__kubea__host_exec', { command: 'df -h' }, 'default', roInteractiveScope), false);
  assert.equal(mustApproveThisCall('mcp__kubea__host_exec', { command: 'df -h' }, 'default', opScope), true);
});

test('PLATFORM_SYSTEM_PROMPT documents structured K8s tools, OOB secret rule, sidecar RBAC boundaries, and host_exec warning', () => {
  const prompt = buildScopedSystemPrompt({ is_super_admin: true, allow_platform_shell: true });
  assert.ok(prompt.includes('get_secret_metadata'));
  assert.ok(prompt.includes('k8s_prepare_secret_update'));
  assert.ok(prompt.includes('k8s_delete_resource'));
  assert.ok(prompt.includes('k8s_node_operate'));
  assert.ok(prompt.includes('k8s_helm_rollback'));
  assert.ok(prompt.includes('k8s_velero_backup'));
  assert.ok(prompt.includes('kubea-sidecar-sa'));
  assert.ok(prompt.includes('host_exec'));
  assert.ok(prompt.includes('/etc/kubernetes/admin.conf'));
});
