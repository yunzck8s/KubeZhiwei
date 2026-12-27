import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  KUBEA_MCP_INTERACTIVE_READONLY_TOOLS,
  KUBEA_MCP_K8S_WRITE_TOOLS,
  KUBEA_MCP_MEMORY_WRITE_TOOLS,
  KUBEA_MCP_NOTIFY_TOOLS,
  KUBEA_MCP_PERSONAL_MEMORY_WRITE_TOOLS,
  KUBEA_MCP_READONLY_TOOLS,
  KUBEA_MCP_REMEDIATION_TOOLS,
  buildMcpAndAllowedToolsConfig,
  isKubeaInteractiveReadonlyTool,
  isKubeaK8sWriteTool,
  isKubeaMemoryWriteTool,
  isKubeaNotifyTool,
  isKubeaPersonalMemoryWriteTool,
  isKubeaReadonlyTool,
} from '../src/remediationPermissions.ts';

test('isKubeaReadonlyTool allows known readonly kubea tools and rejects remediation/notify/k8s_write/memory_write/host_exec tools', () => {
  assert.equal(KUBEA_MCP_READONLY_TOOLS.size, 30);
  assert.equal(KUBEA_MCP_K8S_WRITE_TOOLS.length, 11);
  assert.equal(KUBEA_MCP_MEMORY_WRITE_TOOLS.length, 3);

  assert.equal(isKubeaReadonlyTool('mcp__kubea__get_events'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__get_alert_context'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__list_wecom_targets'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__get_inspection_snapshot'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__get_sla_error_details'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__get_pod_logs_k8s'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__get_k8s_resource'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__http_probe_readonly'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__get_secret_metadata'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__list_namespaces'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__query_namespace_metrics'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__k8s_helm_list'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__k8s_velero_list'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__personal_memory_list'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__personal_memory_read'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__search_troubleshooting_experience'), true);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__host_exec'), false);
  assert.equal(isKubeaReadonlyTool('mcp__kubea__export_logs'), false);
  assert.equal(isKubeaInteractiveReadonlyTool('mcp__kubea__export_logs'), true);
  assert.equal(KUBEA_MCP_INTERACTIVE_READONLY_TOOLS.length, 1);

  for (const tool of KUBEA_MCP_MEMORY_WRITE_TOOLS) {
    assert.equal(isKubeaReadonlyTool(tool), false, `${tool} must not be classified as readonly`);
    assert.equal(isKubeaMemoryWriteTool(tool), true, `${tool} must be classified as memory write`);
  }

  assert.deepEqual(KUBEA_MCP_PERSONAL_MEMORY_WRITE_TOOLS, [
    'mcp__kubea__personal_memory_write',
    'mcp__kubea__personal_memory_delete',
  ]);
  for (const tool of KUBEA_MCP_PERSONAL_MEMORY_WRITE_TOOLS) {
    assert.equal(isKubeaPersonalMemoryWriteTool(tool), true, `${tool} must be classified as personal memory write`);
  }
  for (const tool of [
    'mcp__kubea__propose_troubleshooting_experience',
    'mcp__kubea__personal_memory_list',
    'mcp__kubea__personal_memory_read',
    'mcp__kubea__search_troubleshooting_experience',
    'mcp__kubea__k8s_delete_pod',
  ]) {
    assert.equal(isKubeaPersonalMemoryWriteTool(tool), false, `${tool} must not be classified as personal memory write`);
  }

  for (const tool of KUBEA_MCP_REMEDIATION_TOOLS) {
    assert.equal(isKubeaReadonlyTool(tool), false, `${tool} must not be classified as readonly`);
    assert.equal(isKubeaK8sWriteTool(tool), false, `${tool} must not be classified as interactive k8s write`);
  }
  for (const tool of KUBEA_MCP_K8S_WRITE_TOOLS) {
    assert.equal(isKubeaReadonlyTool(tool), false, `${tool} must not be classified as readonly`);
    assert.equal(isKubeaK8sWriteTool(tool), true, `${tool} must be classified as interactive k8s write`);
  }
  for (const tool of KUBEA_MCP_NOTIFY_TOOLS) {
    assert.equal(isKubeaReadonlyTool(tool), false, `${tool} must not be classified as readonly`);
    assert.equal(isKubeaNotifyTool(tool), true);
  }
  assert.equal(isKubeaNotifyTool('mcp__kubea__list_wecom_targets'), false);
  assert.equal(isKubeaK8sWriteTool('mcp__kubea__get_secret_metadata'), false);
});

test('buildMcpAndAllowedToolsConfig omits remediation and notify headers/tools without tokens', () => {
  const { mcpHeaders, allowedTools } = buildMcpAndAllowedToolsConfig('mcp-secret', undefined, ['TaskCreate']);
  assert.equal(mcpHeaders.Authorization, 'Bearer mcp-secret');
  assert.equal('X-Kubea-Remediation-Run' in mcpHeaders, false);
  assert.equal('X-Kubea-Schedule-Notify-Run' in mcpHeaders, false);
  assert.equal(allowedTools.includes('TaskCreate'), true);
  assert.equal(allowedTools.includes('mcp__kubea__get_events'), true);
  assert.equal(allowedTools.includes('mcp__kubea__list_wecom_targets'), true);
  assert.equal(allowedTools.includes('mcp__kubea__get_inspection_snapshot'), true);
  for (const tool of KUBEA_MCP_REMEDIATION_TOOLS) {
    assert.equal(allowedTools.includes(tool), false);
  }
  for (const tool of KUBEA_MCP_NOTIFY_TOOLS) {
    assert.equal(allowedTools.includes(tool), false);
  }
  for (const tool of KUBEA_MCP_K8S_WRITE_TOOLS) {
    assert.equal(allowedTools.includes(tool), false, `${tool} must never be pre-approved in allowedTools`);
  }
  assert.equal(allowedTools.includes('mcp__kubea__get_secret_metadata'), true);
  assert.equal(allowedTools.includes('mcp__kubea__personal_memory_list'), true);
  assert.equal(allowedTools.includes('mcp__kubea__personal_memory_read'), true);
  assert.equal(allowedTools.includes('mcp__kubea__search_troubleshooting_experience'), true);
  for (const tool of KUBEA_MCP_MEMORY_WRITE_TOOLS) {
    assert.equal(allowedTools.includes(tool), false, `${tool} must be excluded unless interactive memory write is enabled`);
  }
  assert.equal(allowedTools.includes('mcp__kubea__host_exec'), false);
  assert.equal(allowedTools.includes('mcp__kubea__export_logs'), false);
  assert.equal(allowedTools.includes('Bash'), false);

  const interactive = buildMcpAndAllowedToolsConfig('mcp-secret', undefined, ['TaskCreate'], undefined, undefined, true);
  for (const tool of KUBEA_MCP_MEMORY_WRITE_TOOLS) {
    assert.equal(interactive.allowedTools.includes(tool), true, `${tool} must be included for interactive chat`);
  }
  assert.equal(interactive.allowedTools.includes('mcp__kubea__export_logs'), true);
});

test('buildMcpAndAllowedToolsConfig enables only the 4 narrow remediation tools when run token is set', () => {
  const { mcpHeaders, allowedTools } = buildMcpAndAllowedToolsConfig('mcp-secret', '  run-token-xyz  ', ['TaskCreate']);
  assert.equal(mcpHeaders.Authorization, 'Bearer mcp-secret');
  assert.equal(mcpHeaders['X-Kubea-Remediation-Run'], 'run-token-xyz');
  assert.equal('X-Kubea-Schedule-Notify-Run' in mcpHeaders, false);
  for (const tool of KUBEA_MCP_REMEDIATION_TOOLS) {
    assert.equal(allowedTools.includes(tool), true);
  }
  for (const tool of KUBEA_MCP_NOTIFY_TOOLS) {
    assert.equal(allowedTools.includes(tool), false);
  }
  for (const tool of KUBEA_MCP_K8S_WRITE_TOOLS) {
    assert.equal(allowedTools.includes(tool), false, `${tool} must remain excluded even with remediation token`);
  }
  // Never grants shell / generic write tools
  assert.equal(allowedTools.includes('mcp__kubea__host_exec'), false);
  assert.equal(allowedTools.includes('Bash'), false);
  assert.equal(allowedTools.includes('Write'), false);
  assert.equal(allowedTools.includes('Edit'), false);
  assert.equal(allowedTools.includes('mcp__kubernetes__pods_delete'), false);
});

test('buildMcpAndAllowedToolsConfig enables send_wecom_notification and header only when scheduleNotifyToken is set', () => {
  const { mcpHeaders, allowedTools } = buildMcpAndAllowedToolsConfig('mcp-secret', undefined, ['TaskCreate'], '  snt-run-99  ');
  assert.equal(mcpHeaders['X-Kubea-Schedule-Notify-Run'], 'snt-run-99');
  assert.equal('X-Kubea-Remediation-Run' in mcpHeaders, false);
  assert.equal(allowedTools.includes('mcp__kubea__send_wecom_notification'), true);
  for (const tool of KUBEA_MCP_REMEDIATION_TOOLS) {
    assert.equal(allowedTools.includes(tool), false);
  }
  for (const tool of KUBEA_MCP_K8S_WRITE_TOOLS) {
    assert.equal(allowedTools.includes(tool), false, `${tool} must remain excluded even with schedule notify token`);
  }
  assert.equal(allowedTools.includes('mcp__kubea__host_exec'), false);
});

test('Go MCP tool registry stays in exact 51-tool contract parity with Sidecar allowlists', () => {
  const goToolFiles = [
    '../../service/agent_tools.go',
    '../../service/agent_tools_extra.go',
    '../../service/agent_tools_deep_triage.go',
    '../../service/agent_tools_http_probe.go',
    '../../service/agent_tools_host.go',
    '../../service/agent_tools_notify.go',
    '../../service/agent_tools_inspection.go',
    '../../service/agent_tools_k8s_write.go',
    '../../service/agent_tools_memory.go',
    '../../service/agent_tools_log_export.go',
    '../../service/agent_tools_k8s_phase4.go',
  ];

  const goNames = new Set<string>();
  for (const rel of goToolFiles) {
    const src = readFileSync(new URL(rel, import.meta.url), 'utf8');
    for (const m of src.matchAll(/&mcp\.Tool\s*\{[\s\S]*?Name:\s*"([^"]+)"/g)) {
      goNames.add(m[1]);
    }
  }
  const remSrc = readFileSync(new URL('../../service/agent_remediation.go', import.meta.url), 'utf8');
  for (const m of remSrc.matchAll(/remediationTool[A-Za-z0-9_]+\s*=\s*"([^"]+)"/g)) {
    goNames.add(m[1]);
  }

  const sidecarCovered = new Set([
    ...KUBEA_MCP_READONLY_TOOLS,
    ...KUBEA_MCP_INTERACTIVE_READONLY_TOOLS,
    ...KUBEA_MCP_MEMORY_WRITE_TOOLS,
    ...KUBEA_MCP_K8S_WRITE_TOOLS,
    ...KUBEA_MCP_REMEDIATION_TOOLS,
    ...KUBEA_MCP_NOTIFY_TOOLS,
    'mcp__kubea__host_exec',
  ]);
  assert.equal(sidecarCovered.size, 51, `expected 51 Sidecar kubea MCP tools, got ${sidecarCovered.size}`);
  assert.equal(sidecarCovered.has('mcp__kubea__fetch_skill'), false);

  const memoryTools6 = [
    'mcp__kubea__personal_memory_list',
    'mcp__kubea__personal_memory_read',
    'mcp__kubea__search_troubleshooting_experience',
    ...KUBEA_MCP_MEMORY_WRITE_TOOLS,
  ];
  for (const tool of memoryTools6) {
    assert.equal(sidecarCovered.has(tool), true, `missing memory/experience tool ${tool}`);
  }

  const expectedPrefixed = new Set([...goNames].map((n) => `mcp__kubea__${n}`));
  assert.equal(goNames.has('fetch_skill'), false, 'retired fetch_skill must not be registered');
  assert.equal(goNames.size, 51, `expected 51 Go MCP tools, got ${goNames.size}: ${[...goNames].join(', ')}`);
  assert.deepEqual([...sidecarCovered].sort(), [...expectedPrefixed].sort());
});

test('buildMcpAndAllowedToolsConfig attaches X-Kubea-MCP-Scope header when provided and K8s Sidecar RBAC aligns with none/readonly/recovery split', () => {
  const { mcpHeaders } = buildMcpAndAllowedToolsConfig('mcp-secret', undefined, ['TaskCreate'], undefined, 'scope.hmac.sig');
  assert.equal(mcpHeaders['X-Kubea-MCP-Scope'], 'scope.hmac.sig');

  const rbacYaml = readFileSync(new URL('../../deploy/helm/kubea/templates/rbac.yaml', import.meta.url), 'utf8');
  const sidecarDeploy = readFileSync(new URL('../../deploy/helm/kubea/templates/sidecar-deployment.yaml', import.meta.url), 'utf8');
  const valuesYaml = readFileSync(new URL('../../deploy/helm/kubea/values.yaml', import.meta.url), 'utf8');
  assert.match(sidecarDeploy, /serviceAccountName:\s*\{\{\s*include\s+"kubea\.sidecarServiceAccountName"/);
  assert.match(valuesYaml, /serviceAccount:\r?\n\s+create:\s*true\r?\n\s+name:\s*"kubea-sidecar-sa"/);
  assert.match(valuesYaml, /rbac:\r?\n\s+mode:\s*"none"/);
  assert.match(valuesYaml, /k8sMcpEnabled:\s*false\b/);
  assert.match(sidecarDeploy, /name:\s*K8S_MCP_ACCESS[\s\S]*?\.Values\.sidecar\.settings\.k8sMcpAccess/);
  assert.match(valuesYaml, /k8sMcpAccess:\s*"(?:readonly|no-destructive|full)"/);
  assert.match(rbacYaml, /kubea\.sidecarClusterRoleName/);

  const sidecarRoleStart = rbacYaml.indexOf('name: {{ $sidecarClusterRoleName }}');
  assert.ok(sidecarRoleStart > 0, 'rbac.yaml must declare $sidecarClusterRoleName');
  const sidecarRoleEnd = rbacYaml.indexOf('kind: ClusterRoleBinding', sidecarRoleStart);
  assert.ok(sidecarRoleEnd > sidecarRoleStart, 'rbac.yaml must declare Sidecar ClusterRoleBinding after ClusterRole');
  const sidecarRoleSlice = rbacYaml.slice(sidecarRoleStart, sidecarRoleEnd);

  for (const forbidden of [
    'secrets',
    'serviceaccounts',
    'roles',
    'rolebindings',
    'clusterroles',
    'clusterrolebindings',
    'customresourcedefinitions',
    'mutatingwebhookconfigurations',
    'validatingwebhookconfigurations',
  ]) {
    assert.equal(
      new RegExp(`\\b${forbidden}\\b`).test(sidecarRoleSlice),
      false,
      `sidecar ClusterRole must strictly exclude ${forbidden} in all modes`,
    );
  }

  const readonlyBranchStart = sidecarRoleSlice.indexOf('{{- if eq $sidecarRbacMode "readonly" }}');
  const elseBranchStart = sidecarRoleSlice.indexOf('{{- else }}', readonlyBranchStart);
  const endBranch = sidecarRoleSlice.indexOf('{{- end }}', elseBranchStart);
  assert.ok(readonlyBranchStart >= 0 && elseBranchStart > readonlyBranchStart && endBranch > elseBranchStart);

  const readonlyBranch = sidecarRoleSlice.slice(readonlyBranchStart, elseBranchStart);
  const recoveryBranch = sidecarRoleSlice.slice(elseBranchStart, endBranch);

  assert.equal(/pods\/exec/.test(readonlyBranch), false, 'sidecar readonly mode must exclude pods/exec');
  for (const verb of ['create', 'update', 'patch', 'delete']) {
    assert.equal(new RegExp(`"${verb}"`).test(readonlyBranch), false, `sidecar readonly mode must not allow ${verb}`);
  }

  assert.match(recoveryBranch, /pods\/exec/);
  assert.match(recoveryBranch, /deployments\/scale/);
  assert.match(recoveryBranch, /velero\.io/);
  for (const verb of ['create', 'update', 'patch', 'delete']) {
    assert.equal(new RegExp(`"${verb}"`).test(recoveryBranch), true, `sidecar recovery mode should grant ${verb}`);
  }
});
