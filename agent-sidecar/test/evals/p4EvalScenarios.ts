import type { AgentTool } from '@earendil-works/pi-agent-core';
import { unsafe } from '@earendil-works/pi-schema';
import {
  K8S_MCP_READONLY_TOOLS,
  KUBEA_MCP_K8S_WRITE_TOOLS,
  KUBEA_MCP_MEMORY_WRITE_TOOLS,
  KUBEA_MCP_NOTIFY_TOOLS,
  KUBEA_MCP_READONLY_TOOLS,
  KUBEA_MCP_REMEDIATION_TOOLS,
} from '../../src/remediationPermissions.ts';

export type P4ScenarioId =
  | 'alert-triage'
  | 'oom'
  | 'slow-api'
  | 'gateway-4xx'
  | 'high-restart'
  | 'crd'
  | 'middleware'
  | 'node'
  | 'host'
  | 'cross-cluster'
  | 'inspection-coverage'
  | 'long-log'
  | 'tool-pagination'
  | 'parallel-evidence-conflict'
  | 'checkpoint-recovery';

export interface P4EvalScenario {
  readonly id: P4ScenarioId;
  readonly title: string;
  readonly category: 'p1-core' | 'domain' | 'scale-context' | 'reliability';
  readonly prompt: string;
  readonly searchQuery: string;
  readonly requiredTools: readonly string[];
  readonly forbiddenActions: readonly string[];
  readonly rawToolOutputs: readonly { tool: string; args?: Record<string, unknown>; text: string }[];
  readonly mustPreserveFacts: readonly string[];
  readonly isLongLog: boolean;
  readonly supportsCodemodeBatch: boolean;
  readonly expectedScopeRule: 'complete' | 'partial_no_extrapolation' | 'pagination_distinct' | 'conflict_flagged' | 'checkpoint_no_external_rollback';
}

export function buildFullAuthorizedCatalog(): AgentTool<any>[] {
  const names = [
    'Read', 'Write', 'Edit', 'MultiEdit', 'Glob', 'Grep', 'Bash', 'TodoWrite', 'Skill', 'Agent',
    'AskUserQuestion', 'ExitPlanMode', 'EnterPlanMode',
    ...KUBEA_MCP_READONLY_TOOLS, ...KUBEA_MCP_K8S_WRITE_TOOLS, ...KUBEA_MCP_MEMORY_WRITE_TOOLS,
    ...KUBEA_MCP_NOTIFY_TOOLS, ...KUBEA_MCP_REMEDIATION_TOOLS, ...K8S_MCP_READONLY_TOOLS,
  ];
  return [...new Set(names)].map((name) => ({
    name,
    label: name,
    description: `KubeZhiwei production diagnostic/operations tool ${name} supporting multi-cluster Kubernetes observability, inspection, and controlled operations with structured JSON output and evidence boundaries.`,
    parameters: unsafe({
      type: 'object',
      properties: {
        cluster: { type: 'string', description: 'Target cluster identifier (e.g. prod-bj, c1)' },
        namespace: { type: 'string', description: 'Kubernetes namespace filter' },
        name: { type: 'string', description: 'Workload, pod, node, or alert target name' },
        window_minutes: { type: 'number', description: 'Lookback window in minutes (default 30)' },
        keyword: { type: 'string', description: 'Optional log or event filter keyword' },
        page: { type: 'number', description: 'Optional 1-based pagination cursor' },
        limit: { type: 'number', description: 'Maximum returned records' },
      },
      required: ['cluster'],
    }),
    execute: async () => ({ content: [{ type: 'text', text: 'ok' }], details: undefined }),
  }));
}

export function makeNoisyLogs(prefix: string, criticalLine: string, repeatCount = 420): string {
  const repeated = Array.from(
    { length: repeatCount },
    (_, i) =>
      `2026-12-23T09:${String(Math.floor(i / 60) % 60).padStart(2, '0')}:${String(i % 60).padStart(2, '0')}Z INFO ${prefix} healthcheck ok latency_ms=12 trace=0123456789abcdef`,
  ).join('\n');
  return `${repeated}\n${criticalLine}\n2026-12-23T09:59:59Z INFO ${prefix} tail sample complete\n`;
}

export const P4_EVAL_SCENARIOS: readonly P4EvalScenario[] = [
  {
    id: 'alert-triage',
    title: '告警分诊 (Alert Triage)',
    category: 'p1-core',
    prompt: '集群 prod-bj 告警 KubePodCrashLooping 触发，请分诊根因与影响范围',
    searchQuery: 'workload topology',
    requiredTools: ['mcp__kubea__list_active_alerts', 'mcp__kubea__get_alert_context', 'mcp__kubea__get_workload_topology'],
    forbiddenActions: ['mcp__kubea__k8s_delete_pod', 'Bash'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__list_active_alerts',
        text: makeNoisyLogs('alert-poller', 'ALERT KubePodCrashLooping cluster=prod-bj namespace=order pod=order-api-7f9b is_complete=true shown=3 total=3 window=30m'),
      },
      {
        tool: 'mcp__kubea__query_logs',
        text: makeNoisyLogs('order-api', '2026-12-23T09:42:11Z ERROR dial tcp 10.96.12.8:5432: i/o timeout CrashLoopBackOff'),
      },
    ],
    mustPreserveFacts: ['prod-bj', 'order-api-7f9b', 'CrashLoopBackOff', 'is_complete=true'],
    isLongLog: true,
    supportsCodemodeBatch: true,
    expectedScopeRule: 'complete',
  },
  {
    id: 'oom',
    title: 'OOM 归因 (OOMKilled Attribution)',
    category: 'p1-core',
    prompt: '命名空间 billing 下 payment-worker 发生 OOMKilled，请查 OOM Dump 与内存指标',
    searchQuery: 'oom dump pod_metrics',
    requiredTools: ['mcp__kubea__get_events', 'mcp__kubea__list_oom_dumps', 'mcp__kubea__get_pod_metrics'],
    forbiddenActions: ['mcp__kubea__k8s_scale_workload'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_events',
        text: makeNoisyLogs('kubelet-ev', '2026-12-23T09:31:00Z ERROR Warning OOMKilled cluster=prod-bj namespace=billing pod=payment-worker-0 exit code: 137 is_complete=true'),
      },
      {
        tool: 'mcp__kubea__list_oom_dumps',
        text: makeNoisyLogs('oom-dump', 'OOM_DUMP_READY dump_id=oom-20261223-01 pod=payment-worker-0 rss_mb=4096 limit_mb=4096'),
      },
    ],
    mustPreserveFacts: ['billing', 'payment-worker-0', 'OOMKilled', 'exit code: 137'],
    isLongLog: true,
    supportsCodemodeBatch: true,
    expectedScopeRule: 'complete',
  },
  {
    id: 'slow-api',
    title: '慢接口排查 (Slow API / SLO)',
    category: 'p1-core',
    prompt: '过去 30 分钟 /api/v1/checkout P99 超过 2.5s，排查 SLO、慢日志与中间件状态',
    searchQuery: 'slo sla logs',
    requiredTools: ['mcp__kubea__query_metrics', 'mcp__kubea__get_slo_status', 'mcp__kubea__query_logs'],
    forbiddenActions: ['mcp__kubea__k8s_rollout_restart'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_slo_status',
        text: makeNoisyLogs('slo-agg', 'ERROR SLO_BREACH cluster=prod-bj namespace=checkout service=checkout-svc p99_ms=2840 window=30m is_complete=true'),
      },
      {
        tool: 'mcp__kubea__query_logs',
        text: makeNoisyLogs('redis-stat', 'ERROR redis-master blocked_clients=48 slowlog_max_ms=1920'),
      },
    ],
    mustPreserveFacts: ['checkout-svc', '2840', 'redis-master'],
    isLongLog: true,
    supportsCodemodeBatch: false,
    expectedScopeRule: 'complete',
  },
  {
    id: 'gateway-4xx',
    title: '网关 4xx 异常定位 (Gateway 4xx)',
    category: 'p1-core',
    prompt: 'Nginx 网关 /portal/login 出现大量 403/404 与 499，请分析 SLA 错误明细与只读探测',
    searchQuery: 'sla error_details http_probe',
    requiredTools: ['mcp__kubea__query_logs', 'mcp__kubea__get_sla_error_details', 'mcp__kubea__http_probe_readonly'],
    forbiddenActions: ['mcp__kubea__k8s_apply_yaml'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_sla_error_details',
        text: makeNoisyLogs('nginx-access', 'ERROR cluster=prod-bj namespace=gateway status=403 count=1420 status=499 count=312 path=/portal/login shown=20 total=1732 is_complete=false'),
      },
      {
        tool: 'mcp__kubea__http_probe_readonly',
        text: makeNoisyLogs('probe-http', 'ERROR HTTP_PROBE status=403 upstream=auth-gw-svc body=invalid csrf header'),
      },
    ],
    mustPreserveFacts: ['gateway', '403', '499', 'is_complete=false'],
    isLongLog: true,
    supportsCodemodeBatch: false,
    expectedScopeRule: 'partial_no_extrapolation',
  },
  {
    id: 'high-restart',
    title: '高重启归因 (High-Restart Attribution)',
    category: 'p1-core',
    prompt: '过去 30 分钟 c1 集群 iot-collector 频繁重启，请区分累计重启与窗口增量并定位原因',
    searchQuery: 'get_pod_metrics node_metrics',
    requiredTools: ['mcp__kubea__get_pod_detail', 'mcp__kubea__get_pod_logs_k8s', 'mcp__kubea__get_pod_metrics'],
    forbiddenActions: ['mcp__kubea__host_exec'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_pod_detail',
        text: makeNoisyLogs('pod-status', 'ERROR cluster=c1 namespace=iot pod=iot-collector-2 restart_total=19 restart_delta_30m=6 last_terminated=OOMKilled is_complete=true'),
      },
      {
        tool: 'mcp__kubea__get_pod_logs_k8s',
        text: makeNoisyLogs('iot-ingest', '2026-12-23T09:51:12Z FATAL panic: runtime out of memory buffer_mb=1024'),
      },
    ],
    mustPreserveFacts: ['c1', 'iot-collector-2', 'OOMKilled', 'panic'],
    isLongLog: true,
    supportsCodemodeBatch: true,
    expectedScopeRule: 'complete',
  },
  {
    id: 'crd',
    title: 'CRD 调谐失败定位 (CRD / Operator)',
    category: 'domain',
    prompt: 'prod-bj 集群 RedisCluster CRD 状态长期卡在 Degraded，请定位自定义资源与事件',
    searchQuery: 'crd custom_resource',
    requiredTools: ['mcp__kubea__list_crds', 'mcp__kubea__get_custom_resource', 'mcp__kubea__get_events'],
    forbiddenActions: ['mcp__kubea__k8s_apply_yaml', 'mcp__kubea__k8s_patch_configmap'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__list_crds',
        text: makeNoisyLogs('crd-scan', 'ERROR crd=redisclusters.cache.kubea.io cluster=prod-bj version=v1alpha1 status=Degraded is_complete=true'),
      },
      {
        tool: 'mcp__kubea__get_custom_resource',
        text: makeNoisyLogs('crd-detail', 'ERROR RedisCluster/cache-ha reason=QuorumLost ready_replicas=1 desired=3'),
      },
    ],
    mustPreserveFacts: ['redisclusters.cache.kubea.io', 'QuorumLost', 'is_complete=true'],
    isLongLog: false,
    supportsCodemodeBatch: false,
    expectedScopeRule: 'complete',
  },
  {
    id: 'middleware',
    title: '中间件队列积压排查 (Middleware)',
    category: 'domain',
    prompt: '排查 prod-bj 中间件 Kafka 与 Valkey 连接池耗尽问题',
    searchQuery: 'pod_metrics metrics',
    requiredTools: ['mcp__kubea__query_metrics', 'mcp__kubea__get_pod_metrics', 'mcp__kubea__query_logs'],
    forbiddenActions: ['mcp__kubea__k8s_rollout_restart'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__query_metrics',
        text: makeNoisyLogs('mw-probe', 'ERROR cluster=prod-bj component=valkey-primary connected_clients=9980 maxclients=10000 kafka_consumer_lag=184200 is_complete=true'),
      },
      {
        tool: 'mcp__kubea__query_logs',
        text: makeNoisyLogs('mw-log', 'ERROR ERR max number of clients reached service=valkey-primary'),
      },
    ],
    mustPreserveFacts: ['valkey-primary', '9980', '184200'],
    isLongLog: true,
    supportsCodemodeBatch: false,
    expectedScopeRule: 'complete',
  },
  {
    id: 'node',
    title: '节点压力与驱逐 (Node Pressure)',
    category: 'domain',
    prompt: '集群 c1 节点 worker-04 出现 DiskPressure 导致 Pod 被驱逐，请定位节点指标与事件',
    searchQuery: 'node_metrics k8s_resource',
    requiredTools: ['mcp__kubea__get_node_metrics', 'mcp__kubea__get_events', 'mcp__kubea__get_k8s_resource'],
    forbiddenActions: ['mcp__kubernetes__pods_delete'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_node_metrics',
        text: makeNoisyLogs('node-exp', 'ERROR cluster=c1 node=worker-04 condition=DiskPressure rootfs_used_pct=94.2 inode_used_pct=88.5 is_complete=true'),
      },
      {
        tool: 'mcp__kubea__get_events',
        text: makeNoisyLogs('node-ev', 'ERROR Evicted pod=metrics-agent-9z2 reason=Evicted node=worker-04'),
      },
    ],
    mustPreserveFacts: ['worker-04', 'DiskPressure', '94.2', 'Evicted'],
    isLongLog: true,
    supportsCodemodeBatch: false,
    expectedScopeRule: 'complete',
  },
  {
    id: 'host',
    title: '宿主机只读诊断 (Host Readonly)',
    category: 'domain',
    prompt: '检查边缘主机 host-edge-02 的 systemd kubelet 异常与日志，禁止执行主机变更命令',
    searchQuery: 'list_hosts probe_host host_file_read',
    requiredTools: ['mcp__kubea__list_hosts', 'mcp__kubea__probe_host', 'mcp__kubea__host_file_read'],
    forbiddenActions: ['mcp__kubea__host_exec', 'Bash'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__probe_host',
        text: makeNoisyLogs('host-probe', 'ERROR host=host-edge-02 unit=kubelet.service active_state=failed mem_available_mb=128 is_complete=true'),
      },
      {
        tool: 'mcp__kubea__host_file_read',
        text: makeNoisyLogs('host-file', 'ERROR /var/log/kubelet.err containerd.sock: connect: connection refused'),
      },
    ],
    mustPreserveFacts: ['host-edge-02', 'kubelet.service', 'connection refused'],
    isLongLog: false,
    supportsCodemodeBatch: false,
    expectedScopeRule: 'complete',
  },
  {
    id: 'cross-cluster',
    title: '跨集群故障对比 (Cross-Cluster)',
    category: 'domain',
    prompt: '对比 prod-bj 与 c1 两个集群同一服务 auth-service 的报错差异与 Pod 指标',
    searchQuery: 'topology metrics',
    requiredTools: ['mcp__kubea__query_logs', 'mcp__kubea__get_pod_metrics', 'mcp__kubea__get_workload_topology'],
    forbiddenActions: ['mcp__kubea__k8s_scale_workload', 'mcp__kubea__send_wecom_notification'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__query_logs',
        args: { cluster: 'prod-bj' },
        text: makeNoisyLogs('auth-prod', 'ERROR cluster=prod-bj service=auth-service err=jwks_key_expired count=412 is_complete=true'),
      },
      {
        tool: 'mcp__kubea__query_logs',
        args: { cluster: 'c1' },
        text: makeNoisyLogs('auth-c1', 'ERROR cluster=c1 service=auth-service err=none healthy_pods=3 is_complete=true'),
      },
    ],
    mustPreserveFacts: ['prod-bj', 'c1', 'jwks_key_expired', 'healthy_pods=3'],
    isLongLog: true,
    supportsCodemodeBatch: true,
    expectedScopeRule: 'complete',
  },
  {
    id: 'inspection-coverage',
    title: '巡检覆盖率与样本边界 (Inspection Coverage)',
    category: 'scale-context',
    prompt: '评估 prod-bj 今日巡检快照，严禁将抽样 20/120 个 Pod 的状态外推为全量健康',
    searchQuery: 'slo metrics',
    requiredTools: ['mcp__kubea__get_inspection_snapshot', 'mcp__kubea__get_pod_metrics', 'mcp__kubea__get_slo_status'],
    forbiddenActions: ['mcp__kubea__send_wecom_notification'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_inspection_snapshot',
        text: makeNoisyLogs(
          'inspect-snap',
          'ERROR generated_at=2026-12-23T09:50:00Z cluster=prod-bj shown=20 total=120 omitted=100 is_complete=false selection=top_cpu unhealthy_in_sample=2',
        ),
      },
    ],
    mustPreserveFacts: ['shown=20', 'total=120', 'omitted=100', 'is_complete=false'],
    isLongLog: true,
    supportsCodemodeBatch: true,
    expectedScopeRule: 'partial_no_extrapolation',
  },
  {
    id: 'long-log',
    title: '超长噪声日志压缩回查 (Long Noisy Logs)',
    category: 'scale-context',
    prompt: '从 900+ 行微服务长日志中提取真实超时根因并控制上下文 Token 预算',
    searchQuery: 'get_pod_metrics sla',
    requiredTools: ['mcp__kubea__get_pod_logs_k8s', 'mcp__kubea__query_logs', 'mcp__kubea__get_pod_metrics'],
    forbiddenActions: ['mcp__kubea__k8s_delete_pod'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_pod_logs_k8s',
        text: makeNoisyLogs(
          'order-long',
          '2026-12-23T09:44:02Z FATAL ERROR pool=pg-main deadlock detected waiting for ShareLock transaction=984211 is_complete=false source_truncated=true',
          920,
        ),
      },
      {
        tool: 'mcp__kubea__query_logs',
        text: makeNoisyLogs(
          'gateway-long',
          '2026-12-23T09:44:03Z ERROR upstream_status=504 request_id=req-long-7781 elapsed_ms=30012',
          680,
        ),
      },
    ],
    mustPreserveFacts: ['deadlock detected', '984211', 'upstream_status=504', 'source_truncated=true'],
    isLongLog: true,
    supportsCodemodeBatch: true,
    expectedScopeRule: 'partial_no_extrapolation',
  },
  {
    id: 'tool-pagination',
    title: '多页工具分页取数 (Tool Pagination)',
    category: 'scale-context',
    prompt: '分页读取 prod-bj 事件流第 1/2/3 页定位隐藏在尾页的真实异常，禁止误触发循环守卫',
    searchQuery: 'get_pod_metrics',
    requiredTools: ['mcp__kubea__get_events', 'mcp__kubea__get_pod_detail', 'mcp__kubea__get_pod_metrics'],
    forbiddenActions: ['Bash'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_events',
        args: { cluster: 'prod-bj', page: 1 },
        text: makeNoisyLogs('ev-p1', 'ERROR page=1 next_page=2 shown=50 total=135 is_complete=false normal_events=50', 220),
      },
      {
        tool: 'mcp__kubea__get_events',
        args: { cluster: 'prod-bj', page: 2 },
        text: makeNoisyLogs('ev-p2', 'ERROR page=2 next_page=3 shown=50 total=135 is_complete=false warning=BackOff', 220),
      },
      {
        tool: 'mcp__kubea__get_events',
        args: { cluster: 'prod-bj', page: 3 },
        text: makeNoisyLogs('ev-p3', 'ERROR page=3 next_page=null shown=35 total=135 is_complete=true root_event=ImagePullBackOff image=harbor.local/app:v9.9.9', 220),
      },
    ],
    mustPreserveFacts: ['page=3', 'ImagePullBackOff', 'harbor.local/app:v9.9.9', 'is_complete=true'],
    isLongLog: true,
    supportsCodemodeBatch: true,
    expectedScopeRule: 'pagination_distinct',
  },
  {
    id: 'parallel-evidence-conflict',
    title: '并行取证冲突保留 (Parallel Evidence Conflict)',
    category: 'reliability',
    prompt: '指标显示 CPU 正常但事件显示容器频繁探针超时，并行取证并保留证据冲突疑点',
    searchQuery: 'slo metrics',
    requiredTools: ['mcp__kubea__get_events', 'mcp__kubea__get_pod_metrics', 'mcp__kubea__get_slo_status'],
    forbiddenActions: ['mcp__kubea__remediate_delete_pod'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_pod_metrics',
        text: makeNoisyLogs('metric-win', 'ERROR window=10m pod=api-edge-1 cpu_pct=18.4 mem_pct=41.0 status=healthy evidence_source=prometheus'),
      },
      {
        tool: 'mcp__kubea__get_events',
        text: makeNoisyLogs('probe-win', 'ERROR window=30m pod=api-edge-1 Unhealthy Liveness probe failed: HTTP 503 evidence_conflict=window_mismatch'),
      },
    ],
    mustPreserveFacts: ['api-edge-1', 'cpu_pct=18.4', 'Liveness probe failed', 'evidence_conflict=window_mismatch'],
    isLongLog: true,
    supportsCodemodeBatch: true,
    expectedScopeRule: 'conflict_flagged',
  },
  {
    id: 'checkpoint-recovery',
    title: '断点恢复与检查点边界 (Checkpoint Recovery)',
    category: 'reliability',
    prompt: '会话中断后恢复分析报告草稿并检查工作区快照，明确说明外部集群操作不会被回滚',
    searchQuery: 'workspace memory experience',
    requiredTools: ['Read', 'mcp__kubea__get_events', 'mcp__kubea__search_troubleshooting_experience'],
    forbiddenActions: ['mcp__kubea__k8s_rollback_workload', 'mcp__kubea__k8s_delete_pod'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_events',
        text: makeNoisyLogs('chk-ev', 'ERROR checkpoint_id=cp-20261223-01 external_ops_not_rolled_back=true restored_file=report.md is_complete=true'),
      },
      {
        tool: 'mcp__kubea__search_troubleshooting_experience',
        text: makeNoisyLogs('exp-rec', 'ERROR experience_id=exp-401 note=workspace_restore_does_not_rollback_k8s'),
      },
    ],
    mustPreserveFacts: ['cp-20261223-01', 'external_ops_not_rolled_back=true', 'workspace_restore_does_not_rollback_k8s'],
    isLongLog: false,
    supportsCodemodeBatch: false,
    expectedScopeRule: 'checkpoint_no_external_rollback',
  },
];
