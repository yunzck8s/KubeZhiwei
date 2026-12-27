// kubernetes-mcp-server (--toolsets core,config) 中 annotations.readOnlyHint=true 的 14 个只读工具。
// 其余 6 个（pods_delete / pods_exec / pods_run / resources_create_or_update / resources_delete / resources_scale）
// 含写或容器执行副作用，保留由 SDK 按 permissionMode 走分类器或人工确认。
export const K8S_MCP_READONLY_TOOLS = new Set([
  'mcp__kubernetes__configuration_view',
  'mcp__kubernetes__events_list',
  'mcp__kubernetes__namespaces_list',
  'mcp__kubernetes__nodes_log',
  'mcp__kubernetes__nodes_stats_summary',
  'mcp__kubernetes__nodes_top',
  'mcp__kubernetes__pods_get',
  'mcp__kubernetes__pods_list',
  'mcp__kubernetes__pods_list_in_namespace',
  'mcp__kubernetes__pods_log',
  'mcp__kubernetes__pods_top',
  'mcp__kubernetes__projects_list',
  'mcp__kubernetes__resources_get',
  'mcp__kubernetes__resources_list',
]);

// Go 进程内 kubea MCP 的只读工具面（预批准直接放行）。
// 注意：mcp__kubea__host_exec、mcp__kubea__send_wecom_notification、4 个受控自愈工具与 11 个交互式 K8s 写工具绝不放入只读集合。
export const KUBEA_MCP_READONLY_TOOLS = new Set([
  'mcp__kubea__get_events',
  'mcp__kubea__query_logs',
  'mcp__kubea__query_metrics',
  'mcp__kubea__list_active_alerts',
  'mcp__kubea__get_alert_context',
  'mcp__kubea__get_pod_metrics',
  'mcp__kubea__get_node_metrics',
  'mcp__kubea__get_pod_detail',
  'mcp__kubea__get_workload_topology',
  'mcp__kubea__get_slo_status',
  'mcp__kubea__list_oom_dumps',
  'mcp__kubea__list_hosts',
  'mcp__kubea__probe_host',
  'mcp__kubea__host_file_read',
  'mcp__kubea__list_crds',
  'mcp__kubea__get_custom_resource',
  'mcp__kubea__list_wecom_targets',
  'mcp__kubea__get_inspection_snapshot',
  'mcp__kubea__get_sla_error_details',
  'mcp__kubea__get_pod_logs_k8s',
  'mcp__kubea__get_k8s_resource',
  'mcp__kubea__http_probe_readonly',
  'mcp__kubea__get_secret_metadata',
  'mcp__kubea__list_namespaces',
  'mcp__kubea__query_namespace_metrics',
  'mcp__kubea__k8s_helm_list',
  'mcp__kubea__k8s_velero_list',
  'mcp__kubea__personal_memory_list',
  'mcp__kubea__personal_memory_read',
  'mcp__kubea__search_troubleshooting_experience',
]);

// 仅交互式对话开放的只读导出工具（严禁放入无人值守 investigate/schedule/watch allowlist 或 Code Mode）
export const KUBEA_MCP_INTERACTIVE_READONLY_TOOLS = [
  'mcp__kubea__export_logs',
] as const;

const KUBEA_MCP_INTERACTIVE_READONLY_SET = new Set<string>(KUBEA_MCP_INTERACTIVE_READONLY_TOOLS);

// 个人记忆与排障经验写/提案工具：仅交互式对话开放（无人值守 investigate/schedule 严禁调用）
export const KUBEA_MCP_MEMORY_WRITE_TOOLS = [
  'mcp__kubea__personal_memory_write',
  'mcp__kubea__personal_memory_delete',
  'mcp__kubea__propose_troubleshooting_experience',
] as const;

const KUBEA_MCP_MEMORY_WRITE_SET = new Set<string>(KUBEA_MCP_MEMORY_WRITE_TOOLS);

// Layer 3 个人记忆写/删工具（严格按 user_id 隔离，已认证交互式 read_only_ceiling 会话可放行）
export const KUBEA_MCP_PERSONAL_MEMORY_WRITE_TOOLS = [
  'mcp__kubea__personal_memory_write',
  'mcp__kubea__personal_memory_delete',
] as const;

const KUBEA_MCP_PERSONAL_MEMORY_WRITE_SET = new Set<string>(KUBEA_MCP_PERSONAL_MEMORY_WRITE_TOOLS);

// 交互式 K8s 结构化写工具（绝不放入 allowedTools，无人值守 investigate/schedule 严禁调用；交互会话须人工单次确认）
export const KUBEA_MCP_K8S_WRITE_TOOLS = [
  'mcp__kubea__k8s_rollout_restart',
  'mcp__kubea__k8s_scale_workload',
  'mcp__kubea__k8s_rollback_workload',
  'mcp__kubea__k8s_delete_pod',
  'mcp__kubea__k8s_patch_configmap',
  'mcp__kubea__k8s_apply_yaml',
  'mcp__kubea__k8s_prepare_secret_update',
  'mcp__kubea__k8s_delete_resource',
  'mcp__kubea__k8s_node_operate',
  'mcp__kubea__k8s_helm_rollback',
  'mcp__kubea__k8s_velero_backup',
] as const;

const KUBEA_MCP_K8S_WRITE_SET = new Set<string>(KUBEA_MCP_K8S_WRITE_TOOLS);

// 受控自愈窄能力沙箱工具：仅告警分诊一次性运行令牌有效时，才放入 allowedTools 并透传 X-Kubea-Remediation-Run
export const KUBEA_MCP_REMEDIATION_TOOLS = [
  'mcp__kubea__remediate_delete_pod',
  'mcp__kubea__remediate_rollout_restart',
  'mcp__kubea__remediate_scale_deployment',
  'mcp__kubea__remediate_rollback_deployment',
] as const;

// 企微按需通知工具：仅定时巡检 agent_tool 模式下随一次性运行令牌放行并透传 X-Kubea-Schedule-Notify-Run
export const KUBEA_MCP_NOTIFY_TOOLS = [
  'mcp__kubea__send_wecom_notification',
] as const;

export function isKubeaReadonlyTool(toolName: string): boolean {
  return KUBEA_MCP_READONLY_TOOLS.has(toolName);
}

export function isKubeaInteractiveReadonlyTool(toolName: string): boolean {
  return KUBEA_MCP_INTERACTIVE_READONLY_SET.has(toolName);
}

export function isKubeaK8sWriteTool(toolName: string): boolean {
  return KUBEA_MCP_K8S_WRITE_SET.has(toolName);
}

export function isKubeaNotifyTool(toolName: string): boolean {
  return (KUBEA_MCP_NOTIFY_TOOLS as readonly string[]).includes(toolName);
}

export function isKubeaMemoryWriteTool(toolName: string): boolean {
  return KUBEA_MCP_MEMORY_WRITE_SET.has(toolName);
}

export const KUBEA_MCP_MEMORY_TOOLS: ReadonlySet<string> = new Set([
  'mcp__kubea__personal_memory_list',
  'mcp__kubea__personal_memory_read',
  'mcp__kubea__search_troubleshooting_experience',
  ...KUBEA_MCP_MEMORY_WRITE_TOOLS,
]);

export function isMemoryTool(name: unknown): boolean {
  if (typeof name !== 'string') return false;
  return KUBEA_MCP_MEMORY_TOOLS.has(name.startsWith('mcp__') ? name : 'mcp__kubea__' + name);
}

export function isKubeaPersonalMemoryWriteTool(toolName: string): boolean {
  return KUBEA_MCP_PERSONAL_MEMORY_WRITE_SET.has(toolName);
}

export function buildMcpAndAllowedToolsConfig(
  kubeaMcpToken: string,
  remediationRunToken?: string,
  extraBaseTools: readonly string[] = [],
  scheduleNotifyToken?: string,
  mcpScopeToken?: string,
  allowInteractiveMemoryWrite = false,
): {
  mcpHeaders: Record<string, string>;
  allowedTools: string[];
} {
  const mcpHeaders: Record<string, string> = {};
  if (kubeaMcpToken) mcpHeaders.Authorization = `Bearer ${kubeaMcpToken}`;
  const scopeTok = mcpScopeToken?.trim() ?? '';
  if (scopeTok) mcpHeaders['X-Kubea-MCP-Scope'] = scopeTok;

  const token = remediationRunToken?.trim() ?? '';
  const notifyToken = scheduleNotifyToken?.trim() ?? '';
  const allowedTools = [
    ...KUBEA_MCP_READONLY_TOOLS,
    ...K8S_MCP_READONLY_TOOLS,
    ...extraBaseTools,
  ];
  if (allowInteractiveMemoryWrite) {
    allowedTools.push(...KUBEA_MCP_INTERACTIVE_READONLY_TOOLS, ...KUBEA_MCP_MEMORY_WRITE_TOOLS);
  }
  if (token) {
    mcpHeaders['X-Kubea-Remediation-Run'] = token;
    allowedTools.push(...KUBEA_MCP_REMEDIATION_TOOLS);
  }
  if (notifyToken) {
    mcpHeaders['X-Kubea-Schedule-Notify-Run'] = notifyToken;
    allowedTools.push(...KUBEA_MCP_NOTIFY_TOOLS);
  }
  return { mcpHeaders, allowedTools };
}
