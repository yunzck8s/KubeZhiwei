import test from 'node:test'
import assert from 'node:assert/strict'
import {
  detectClientHostK8sBypass,
  evaluateClientDecisionRisk,
  extractHostExecCardMeta,
  extractTargetNamespace,
  isK8sWriteTool,
  isPreviewableDecisionTool,
  isSecretOobTool,
  isSingleApprovalOnlyTool,
  resolveDecisionReadonlyPerm,
} from '../src/lib/toolDecisionPolicy.ts'

test('classifies K8s write tools, OOB secret tool, and previewable tools', () => {
  const k8sWriteTools = [
    'k8s_rollout_restart',
    'k8s_scale_workload',
    'k8s_rollback_workload',
    'k8s_delete_pod',
    'k8s_patch_configmap',
    'k8s_apply_yaml',
    'k8s_prepare_secret_update',
    'k8s_delete_resource',
    'k8s_node_operate',
    'k8s_helm_rollback',
    'k8s_velero_backup',
  ]
  for (const name of k8sWriteTools) {
    assert.equal(isK8sWriteTool(name), true, name)
    assert.equal(isK8sWriteTool(`mcp__kubea__${name}`), true, `mcp__kubea__${name}`)
    assert.equal(isSingleApprovalOnlyTool(`mcp__kubea__${name}`, {}), true, `single approval ${name}`)
  }

  assert.equal(isSecretOobTool('k8s_prepare_secret_update'), true)
  assert.equal(isSecretOobTool('mcp__kubea__k8s_prepare_secret_update'), true)
  assert.equal(isSecretOobTool('mcp__kubea__k8s_apply_yaml'), false)

  assert.equal(isPreviewableDecisionTool('mcp__kubea__k8s_prepare_secret_update'), false)
  assert.equal(isPreviewableDecisionTool('mcp__kubea__k8s_apply_yaml'), true)
  assert.equal(isPreviewableDecisionTool('mcp__kubea__k8s_patch_configmap'), true)
  assert.equal(isPreviewableDecisionTool('mcp__kubea__k8s_delete_resource'), true)
  assert.equal(isPreviewableDecisionTool('mcp__kubea__k8s_node_operate'), true)
  assert.equal(isPreviewableDecisionTool('mcp__kubea__k8s_helm_rollback'), true)
  assert.equal(isPreviewableDecisionTool('mcp__kubea__k8s_velero_backup'), true)
  assert.equal(isPreviewableDecisionTool('mcp__kubea__host_exec'), true)
  assert.equal(isPreviewableDecisionTool('mcp__kubea__get_secret_metadata'), false)

  assert.equal(isK8sWriteTool('mcp__kubea__get_secret_metadata'), false)
  assert.equal(isSingleApprovalOnlyTool('mcp__kubea__get_secret_metadata', {}), false)
})

test('isSingleApprovalOnlyTool enforces single approval on host_exec (except Tier 0 session_once), wecom, mutating k8s MCP & mutating Bash', () => {
  assert.equal(isSingleApprovalOnlyTool('mcp__kubea__host_exec', { command: 'systemctl status nginx' }), true)
  // Tier 0 host_exec under session_once allows session-scoped approval ONLY when both item and preview permit and tier === 0
  assert.equal(
    isSingleApprovalOnlyTool(
      'mcp__kubea__host_exec',
      { command: 'systemctl status nginx' },
      { itemSingleApprovalOnly: false, previewSingleApprovalOnly: false, hostExecTierNum: 0 },
    ),
    false,
  )
  assert.equal(
    isSingleApprovalOnlyTool(
      'mcp__kubea__host_exec',
      { command: 'systemctl status nginx' },
      { itemSingleApprovalOnly: false, previewSingleApprovalOnly: undefined, hostExecTierNum: 0 },
    ),
    false,
  )
  // Fail-closed whenever preview says single_approval_only=true, item says true, tier > 0, tier unknown, or K8s bypass command
  assert.equal(
    isSingleApprovalOnlyTool(
      'mcp__kubea__host_exec',
      { command: 'systemctl status nginx' },
      { itemSingleApprovalOnly: false, previewSingleApprovalOnly: true, hostExecTierNum: 0 },
    ),
    true,
  )
  assert.equal(
    isSingleApprovalOnlyTool(
      'mcp__kubea__host_exec',
      { command: 'systemctl status nginx' },
      { itemSingleApprovalOnly: true, previewSingleApprovalOnly: false, hostExecTierNum: 0 },
    ),
    true,
  )
  assert.equal(
    isSingleApprovalOnlyTool(
      'mcp__kubea__host_exec',
      { command: 'systemctl restart nginx' },
      { itemSingleApprovalOnly: false, previewSingleApprovalOnly: false, hostExecTierNum: 1 },
    ),
    true,
  )
  assert.equal(
    isSingleApprovalOnlyTool(
      'mcp__kubea__host_exec',
      { command: 'systemctl status nginx' },
      { itemSingleApprovalOnly: false, previewSingleApprovalOnly: false, hostExecTierNum: null },
    ),
    true,
  )
  assert.equal(
    isSingleApprovalOnlyTool(
      'mcp__kubea__host_exec',
      { command: 'kubectl delete pod foo -n prod' },
      { itemSingleApprovalOnly: false, previewSingleApprovalOnly: false, hostExecTierNum: 0 },
    ),
    true,
  )
  assert.equal(isSingleApprovalOnlyTool('mcp__kubea__send_wecom_notification', {}), true)
  assert.equal(isSingleApprovalOnlyTool('mcp__kubernetes__pods_delete', {}), true)
  assert.equal(isSingleApprovalOnlyTool('mcp__kubernetes__pods_list', {}), false)
  assert.equal(isSingleApprovalOnlyTool('Bash', { command: 'kubectl apply -f deploy.yaml' }), true)
  assert.equal(isSingleApprovalOnlyTool('Bash', { command: 'kubectl --context=prod apply -f x.yaml' }), true)
  assert.equal(isSingleApprovalOnlyTool('Bash', { command: 'kubectl --all-namespaces delete pod foo' }), true)
  assert.equal(isSingleApprovalOnlyTool('Bash', { command: 'helm --kube-context=prod upgrade app ./chart' }), true)
  assert.equal(isSingleApprovalOnlyTool('Bash', { command: 'kubectl get pods -A' }), false)
  assert.equal(isSingleApprovalOnlyTool('Bash', { command: 'kubectl --all-namespaces get pods' }), false)
})

test('detectClientHostK8sBypass flags mutating kubectl/helm and admin.conf reads without blocking reads', () => {
  assert.ok(detectClientHostK8sBypass('kubectl apply -f foo.yaml'))
  assert.ok(detectClientHostK8sBypass('kubectl --context=prod apply -f x.yaml'))
  assert.ok(detectClientHostK8sBypass('kubectl --all-namespaces delete pod foo'))
  assert.ok(detectClientHostK8sBypass('kubectl -n prod rollout restart deploy/web'))
  assert.ok(detectClientHostK8sBypass('kubectl --context=prod rollout undo deploy/web'))
  assert.ok(detectClientHostK8sBypass('helm upgrade app ./chart'))
  assert.ok(detectClientHostK8sBypass('helm --kube-context=prod upgrade app ./chart'))
  assert.ok(detectClientHostK8sBypass('cat /etc/kubernetes/admin.conf'))
  assert.ok(detectClientHostK8sBypass('KUBECONFIG=/etc/kubernetes/super-admin.conf kubectl get nodes'))

  assert.equal(detectClientHostK8sBypass('kubectl get pods -n kube-system'), null)
  assert.equal(detectClientHostK8sBypass('kubectl --context=prod get pods -A'), null)
  assert.equal(detectClientHostK8sBypass('kubectl --all-namespaces get pods'), null)
  assert.equal(detectClientHostK8sBypass('kubectl rollout status deploy/web -n prod'), null)
  assert.equal(detectClientHostK8sBypass('helm list -A'), null)
  assert.equal(detectClientHostK8sBypass('systemctl status kubelet'), null)
})

test('extractTargetNamespace extracts from explicit namespace, multi-doc YAML, and command flags', () => {
  assert.equal(extractTargetNamespace({ namespace: 'prod' }), 'prod')
  assert.equal(
    extractTargetNamespace({
      yaml: 'apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\n  namespace: app-prod\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: b\n  namespace: kube-system\n',
    }),
    'kube-system',
  )
  assert.equal(extractTargetNamespace({ command: 'kubectl delete pod foo -n monitoring' }), 'monitoring')
  assert.equal(extractTargetNamespace({}), '')
})

test('evaluateClientDecisionRisk marks system namespaces and host_exec K8s bypass as high risk', () => {
  const sysRisk = evaluateClientDecisionRisk('mcp__kubea__k8s_rollout_restart', {
    namespace: 'kube-system',
    kind: 'Deployment',
    name: 'coredns',
  })
  assert.equal(sysRisk.riskLevel, 'high')
  assert.equal(sysRisk.systemNamespace, true)
  assert.equal(sysRisk.singleApprovalOnly, true)
  assert.equal(sysRisk.previewable, true)

  const bizRisk = evaluateClientDecisionRisk('mcp__kubea__k8s_rollout_restart', {
    namespace: 'default',
    kind: 'Deployment',
    name: 'order-svc',
  })
  assert.equal(bizRisk.riskLevel, 'medium')
  assert.equal(bizRisk.systemNamespace, false)
  assert.equal(bizRisk.singleApprovalOnly, true)

  const bypassRisk = evaluateClientDecisionRisk('mcp__kubea__host_exec', {
    host: 'node-1',
    command: 'kubectl delete pod web-0 -n prod',
  })
  assert.equal(bypassRisk.riskLevel, 'high')
  assert.ok(bypassRisk.hostK8sBypassWarning)
  assert.equal(bypassRisk.singleApprovalOnly, true)

  const secretRisk = evaluateClientDecisionRisk('mcp__kubea__k8s_prepare_secret_update', {
    namespace: 'kubea-system',
    name: 'kubea-secret',
    keys: ['DB_PASS'],
  })
  assert.equal(secretRisk.riskLevel, 'high')
  assert.equal(secretRisk.isSecretOob, true)
  assert.equal(secretRisk.previewable, false)
  assert.equal(secretRisk.singleApprovalOnly, true)
})

test('resolveDecisionReadonlyPerm maps interactive, host_exec, wecom, and all k8s write tools properly', () => {
  assert.deepEqual(resolveDecisionReadonlyPerm('AskUserQuestion'), { perm: 'agent.chat' })
  assert.deepEqual(resolveDecisionReadonlyPerm('ExitPlanMode'), { perm: 'agent.chat' })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__host_exec'), {
    perm: ['host.exec.readonly', 'host.exec.operate', 'host.ssh.exec'],
    scopeLevel: 'platform',
  })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__send_wecom_notification'), {
    perm: 'platform.notifier.write',
    scopeLevel: 'platform',
  })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__k8s_rollout_restart'), { perm: 'workload.write' })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__k8s_scale_workload'), { perm: 'workload.write' })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__k8s_rollback_workload'), { perm: 'workload.write' })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__k8s_delete_pod'), { perm: 'pod.write' })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__k8s_patch_configmap'), { perm: 'configmap.write' })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__k8s_apply_yaml'), { perm: 'apply.yaml' })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__k8s_prepare_secret_update'), { perm: 'secret.write' })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__k8s_node_operate'), {
    perm: 'cluster.node.write',
    scopeLevel: 'cluster',
  })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__k8s_helm_rollback'), { perm: 'helm.write' })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__k8s_velero_backup'), { perm: 'velero.write' })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__k8s_delete_resource', { kind: 'service' }), { perm: 'service.write' })
  assert.deepEqual(resolveDecisionReadonlyPerm('mcp__kubea__k8s_delete_resource', { kind: 'pvc' }), { perm: 'pvc.write' })
  assert.deepEqual(resolveDecisionReadonlyPerm('Bash'), {})
})

test('extractHostExecCardMeta combines tool input, shell_inspection, Go preview, and top-level SSE grayzoneReason', () => {
  const meta = extractHostExecCardMeta(
    { host: 'worker-01', command: 'sed -i s/a/b/ /etc/nginx/nginx.conf' },
    {
      tier: 2,
      isGrayzone: true,
      binaries: ['sed'],
      touchedPaths: ['/etc/nginx/nginx.conf'],
      reason: '修改配置文件',
    },
    {
      host_target: {
        host_id: 'h-1',
        host_name: 'worker-01',
        ip: '10.0.0.11',
        ssh_user: 'root',
        sensitivity: 'control_plane',
        cluster_name: 'TST-1',
      },
      shell_inspection: {
        tier: 2,
        binaries: ['sed'],
        touched_paths: ['/etc/nginx/nginx.conf'],
        require_hold_confirm: true,
      },
    },
    '涉及 nginx 主配置就地写入',
  )
  assert.equal(meta.hostLabel, 'worker-01 · 10.0.0.11 · root')
  assert.equal(meta.isRootUser, true)
  assert.equal(meta.isControlPlane, true)
  assert.equal(meta.tierNum, 2)
  assert.equal(meta.requireHoldConfirm, true)
  assert.deepEqual(meta.binaries, ['sed'])
  assert.deepEqual(meta.touchedPaths, ['/etc/nginx/nginx.conf'])
  assert.equal(meta.reason, '修改配置文件')
  assert.equal(meta.grayzoneReason, '涉及 nginx 主配置就地写入')
})
