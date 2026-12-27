import type { ApiProtocol } from './harness/types.ts';
import {
  KUBEA_MCP_K8S_WRITE_TOOLS,
  KUBEA_MCP_MEMORY_WRITE_TOOLS,
  KUBEA_MCP_NOTIFY_TOOLS,
  KUBEA_MCP_REMEDIATION_TOOLS,
} from './remediationPermissions.ts';

export interface SubagentConfig {
  enabled?: boolean;
  api_protocol?: ApiProtocol;
  context_window?: number;
  model_label?: string;
  is_native_anthropic?: boolean;
  effort?: 'low' | 'medium' | 'high' | 'max';
  fallback_reason?: string;
}

export const K8S_INSPECTOR_KUBEA_TOOLS = [
  'mcp__kubea__get_events',
  'mcp__kubea__get_pod_metrics',
  'mcp__kubea__get_node_metrics',
  'mcp__kubea__get_pod_detail',
  'mcp__kubea__get_workload_topology',
  'mcp__kubea__list_oom_dumps',
  'mcp__kubea__list_crds',
  'mcp__kubea__get_custom_resource',
  'mcp__kubea__get_pod_logs_k8s',
  'mcp__kubea__get_k8s_resource',
  'mcp__kubea__get_secret_metadata',
] as const;

export const OBS_INVESTIGATOR_KUBEA_TOOLS = [
  'mcp__kubea__list_active_alerts',
  'mcp__kubea__get_alert_context',
  'mcp__kubea__query_logs',
  'mcp__kubea__query_metrics',
  'mcp__kubea__get_pod_metrics',
  'mcp__kubea__get_node_metrics',
  'mcp__kubea__get_slo_status',
  'mcp__kubea__get_sla_error_details',
  'mcp__kubea__http_probe_readonly',
  'mcp__kubea__get_inspection_snapshot',
] as const;

export const HOST_EXPLORER_KUBEA_TOOLS = [
  'mcp__kubea__list_hosts',
  'mcp__kubea__probe_host',
  'mcp__kubea__host_file_read',
] as const;

export const SUBAGENT_HARD_BANNED_TOOLS = [
  'Bash',
  'Write',
  'Edit',
  'MultiEdit',
  'NotebookEdit',
  'Agent',
  'Task',
  'mcp__kubea__host_exec',
  ...KUBEA_MCP_NOTIFY_TOOLS,
  ...KUBEA_MCP_MEMORY_WRITE_TOOLS,
  ...KUBEA_MCP_K8S_WRITE_TOOLS,
  ...KUBEA_MCP_REMEDIATION_TOOLS,
  'mcp__kubernetes__pods_delete',
  'mcp__kubernetes__pods_exec',
  'mcp__kubernetes__pods_run',
  'mcp__kubernetes__resources_create_or_update',
  'mcp__kubernetes__resources_delete',
  'mcp__kubernetes__resources_scale',
] as const;

export const SUBAGENT_HARD_BANNED_TOOL_SET: ReadonlySet<string> = new Set(SUBAGENT_HARD_BANNED_TOOLS);

export interface SubagentToolValidationResult {
  allowed: boolean;
  reason?: string;
  updatedInput?: Record<string, unknown>;
}

/**
 * 确定性校验主对话派发 Agent/Task 及子代理内部工具调用权限。
 */
export function validateSubagentToolCall(
  toolName: string,
  toolInput: Record<string, unknown> | undefined,
  opts: {
    agentId?: string;
    allowedAgents?: Record<string, unknown>;
    subagentsDisabled?: boolean;
  },
): SubagentToolValidationResult {
  const agentId = opts.agentId?.trim();
  if (agentId && SUBAGENT_HARD_BANNED_TOOL_SET.has(toolName)) {
    return { allowed: false, reason: `子代理禁止调用高危或写操作工具: ${toolName}` };
  }
  if (toolName === 'Agent' || toolName === 'Task') {
    if (opts.subagentsDisabled) {
      return { allowed: false, reason: '当前设置已禁用子代理（subagent_enabled=false）' };
    }
    const allowedMap = opts.allowedAgents;
    const allowedNames = allowedMap ? Object.keys(allowedMap) : [];
    if (allowedNames.length === 0) {
      return { allowed: false, reason: '当前会话未开放任何可用子代理' };
    }
    const rawType = typeof toolInput?.subagent_type === 'string' ? toolInput.subagent_type.trim() : '';
    if (!rawType || rawType === 'general-purpose' || !Object.prototype.hasOwnProperty.call(allowedMap, rawType)) {
      return {
        allowed: false,
        reason: `仅允许调用已注册的只读调查子代理: ${allowedNames.join(', ')}`,
      };
    }
    // 只读调查子代理仅支持本地前台运行；忽略并剥离遗留 run_in_background 字段。
    if (toolInput?.isolation === 'remote') {
      return { allowed: false, reason: '只读调查子代理仅支持本地前台运行，请移除 remote 隔离参数' };
    }
    if (toolInput && Object.prototype.hasOwnProperty.call(toolInput, 'run_in_background')) {
      const { run_in_background: _ignored, ...rest } = toolInput;
      return { allowed: true, updatedInput: rest };
    }
    return { allowed: true };
  }
  return { allowed: true };
}

export interface SubagentTaskUsage {
  total_tokens: number;
  tool_uses: number;
  duration_ms: number;
}

export interface SubagentSsePayload {
  task_id: string;
  tool_use_id: string | null;
  subagent_type: string | null;
  description: string;
  last_tool_name: string | null;
  summary: string | null;
  usage: SubagentTaskUsage | null;
  model_label: string | null;
  status: 'running' | 'completed' | 'failed' | 'stopped';
}
