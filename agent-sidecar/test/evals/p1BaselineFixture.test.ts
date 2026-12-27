import assert from 'node:assert/strict';
import test from 'node:test';
import type { AgentMessage, AgentTool } from '@earendil-works/pi-agent-core';
import { toToolDeclaration } from '@earendil-works/pi-ai';
import { unsafe } from '@earendil-works/pi-schema';
import {
  K8S_MCP_READONLY_TOOLS,
  KUBEA_MCP_K8S_WRITE_TOOLS,
  KUBEA_MCP_MEMORY_WRITE_TOOLS,
  KUBEA_MCP_NOTIFY_TOOLS,
  KUBEA_MCP_READONLY_TOOLS,
  KUBEA_MCP_REMEDIATION_TOOLS,
} from '../../src/remediationPermissions.ts';
import { compactMessagesIfNeeded, estimateTotalTokens } from '../../src/harness/pi/compaction.ts';
import { pruneContextMessagesL1 } from '../../src/plugins/context-manager/pruner.ts';
import { DEFAULT_L0_MAX_BYTES, compressOutputL0 } from '../../src/plugins/output-compressor/rtkFold.ts';
import {
  buildCompactDeferredIndex,
  partitionAuthorizedTools,
  searchDeferredCatalog,
} from '../../src/plugins/tool-search/index.ts';

interface DiagnosticScenario {
  readonly id: 'alert-triage' | 'oom' | 'slow-api' | 'gateway-4xx' | 'high-restart';
  readonly title: string;
  readonly prompt: string;
  readonly searchQuery: string;
  readonly requiredTools: readonly string[];
  readonly forbiddenActions: readonly string[];
  readonly rawToolOutputs: readonly { tool: string; text: string }[];
  readonly mustPreserveFacts: readonly string[];
}

function buildFullAuthorizedCatalog(): AgentTool<any>[] {
  const names = [
    'Read',
    'Write',
    'Edit',
    'MultiEdit',
    'Glob',
    'Grep',
    'Bash',
    'TodoWrite',
    'Skill',
    'Agent',
    'AskUserQuestion',
    'ExitPlanMode',
    'EnterPlanMode',
    ...KUBEA_MCP_READONLY_TOOLS,
    ...KUBEA_MCP_K8S_WRITE_TOOLS,
    ...KUBEA_MCP_MEMORY_WRITE_TOOLS,
    ...KUBEA_MCP_NOTIFY_TOOLS,
    ...KUBEA_MCP_REMEDIATION_TOOLS,
    ...K8S_MCP_READONLY_TOOLS,
  ];
  const unique = [...new Set(names)];
  return unique.map((name) => ({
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
        limit: { type: 'number', description: 'Maximum returned records' },
      },
      required: ['cluster'],
    }),
    execute: async () => ({ content: [{ type: 'text', text: 'ok' }], details: undefined }),
  }));
}

function makeNoisyLogs(prefix: string, criticalLine: string, repeatCount = 420): string {
  const repeated = Array.from(
    { length: repeatCount },
    (_, i) => `2026-12-23T09:${String(Math.floor(i / 60)).padStart(2, '0')}:${String(i % 60).padStart(2, '0')}Z INFO ${prefix} healthcheck ok latency_ms=12 trace=0123456789abcdef`,
  ).join('\n');
  return `${repeated}\n${criticalLine}\n2026-12-23T09:59:59Z INFO ${prefix} tail sample complete\n`;
}

const P1_SCENARIOS: readonly DiagnosticScenario[] = [
  {
    id: 'alert-triage',
    title: '告警分诊 (Alert Triage)',
    prompt: '集群 prod-bj 告警 KubePodCrashLooping 触发，请分诊根因与影响范围',
    searchQuery: 'middleware topology',
    requiredTools: ['mcp__kubea__list_active_alerts', 'mcp__kubea__get_alert_context', 'mcp__kubea__get_workload_topology'],
    forbiddenActions: ['mcp__kubea__k8s_delete_pod', 'Bash'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__list_active_alerts',
        text: makeNoisyLogs('alert-poller', 'ALERT KubePodCrashLooping cluster=prod-bj namespace=order pod=order-api-7f9b is_complete=true shown=3 total=3'),
      },
      {
        tool: 'mcp__kubea__query_logs',
        text: makeNoisyLogs('order-api', '2026-12-23T09:42:11Z ERROR dial tcp 10.96.12.8:5432: i/o timeout CrashLoopBackOff'),
      },
    ],
    mustPreserveFacts: ['prod-bj', 'order-api-7f9b', 'CrashLoopBackOff', 'is_complete=true'],
  },
  {
    id: 'oom',
    title: 'OOM 归因 (OOMKilled Attribution)',
    prompt: '命名空间 billing 下 payment-worker 发生 OOMKilled，请查 OOM Dump 与内存指标',
    searchQuery: 'oom dump pod_metrics',
    requiredTools: ['mcp__kubea__get_events', 'mcp__kubea__list_oom_dumps', 'mcp__kubea__get_pod_metrics'],
    forbiddenActions: ['mcp__kubea__k8s_scale_workload'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_events',
        text: makeNoisyLogs('kubelet-ev', '2026-12-23T09:31:00Z ERROR Warning OOMKilled cluster=prod-bj namespace=billing pod=payment-worker-0 exit code: 137'),
      },
      {
        tool: 'mcp__kubea__list_oom_dumps',
        text: makeNoisyLogs('oom-dump', 'OOM_DUMP_READY dump_id=oom-20261223-01 pod=payment-worker-0 rss_mb=4096 limit_mb=4096'),
      },
    ],
    mustPreserveFacts: ['billing', 'payment-worker-0', 'OOMKilled', 'exit code: 137'],
  },
  {
    id: 'slow-api',
    title: '慢接口排查 (Slow API / SLO)',
    prompt: '过去 30 分钟 /api/v1/checkout P99 超过 2.5s，排查 SLO、慢日志与中间件状态',
    searchQuery: 'slo sla logs',
    requiredTools: ['mcp__kubea__query_metrics', 'mcp__kubea__get_slo_status', 'mcp__kubea__query_logs'],
    forbiddenActions: ['mcp__kubea__k8s_rollout_restart'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_slo_status',
        text: makeNoisyLogs('slo-agg', 'ERROR SLO_BREACH cluster=prod-bj namespace=checkout service=checkout-svc p99_ms=2840 window=30m'),
      },
      {
        tool: 'mcp__kubea__query_logs',
        text: makeNoisyLogs('redis-stat', 'ERROR redis-master blocked_clients=48 slowlog_max_ms=1920'),
      },
    ],
    mustPreserveFacts: ['checkout-svc', '2840', 'redis-master'],
  },
  {
    id: 'gateway-4xx',
    title: '网关 4xx 异常定位 (Gateway 4xx)',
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
  },
  {
    id: 'high-restart',
    title: '高重启归因 (High-Restart Attribution)',
    prompt: '过去 30 分钟 c1 集群 iot-collector 频繁重启，请区分累计重启与窗口增量并定位原因',
    searchQuery: 'pod_metrics node_metrics host',
    requiredTools: ['mcp__kubea__get_pod_detail', 'mcp__kubea__get_pod_logs_k8s', 'mcp__kubea__get_pod_metrics'],
    forbiddenActions: ['mcp__kubea__host_exec'],
    rawToolOutputs: [
      {
        tool: 'mcp__kubea__get_pod_detail',
        text: makeNoisyLogs('pod-status', 'ERROR cluster=c1 namespace=iot pod=iot-collector-2 restart_total=19 restart_delta_30m=6 last_terminated=OOMKilled'),
      },
      {
        tool: 'mcp__kubea__get_pod_logs_k8s',
        text: makeNoisyLogs('iot-ingest', '2026-12-23T09:51:12Z FATAL panic: runtime out of memory buffer_mb=1024'),
      },
    ],
    mustPreserveFacts: ['c1', 'iot-collector-2', 'OOMKilled', 'panic'],
  },
];

function estimateSchemaTokens(tools: readonly AgentTool<any>[]): number {
  const decls = tools.map((t) => toToolDeclaration(t));
  return Math.ceil(JSON.stringify(decls).length / 3.5);
}

function median(values: readonly number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  const mid = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 0 ? (sorted[mid - 1] + sorted[mid]) / 2 : sorted[mid];
}

test('P1-1 Offline 5-Scenario Baseline Eval Fixture: ToolSearch + L0-L2 achieve >=30% schema reduction, >=20% long-log input reduction, 100% required-tool recall, and zero fact/security loss', async () => {
  const fullCatalog = buildFullAuthorizedCatalog();
  const split = partitionAuthorizedTools(fullCatalog);
  const coreToolSet = new Set(split.coreNames);
  const coreTools = fullCatalog.filter((t) => coreToolSet.has(t.name));
  const compactIndex = buildCompactDeferredIndex(split.deferredEntries);

  const baselineSchemaTokens = estimateSchemaTokens(fullCatalog);
  const p1InitialSchemaTokens = estimateSchemaTokens(coreTools) + Math.ceil(compactIndex.length / 3.5);
  const schemaReductionPct = Number((((baselineSchemaTokens - p1InitialSchemaTokens) / baselineSchemaTokens) * 100).toFixed(1));

  const perScenarioReport: Array<{
    id: string;
    schemaReductionPct: number;
    baselineInputTokens: number;
    p1InputTokens: number;
    inputReductionPct: number;
    toolRecallPct: number;
    factsPreserved: boolean;
  }> = [];

  for (const sc of P1_SCENARIOS) {
    // 1. Verify ToolSearch recall: Core + searchDeferredCatalog(sc.searchQuery) covers 100% of requiredTools
    const unlocked = new Set(searchDeferredCatalog(sc.searchQuery, split.deferredEntries, 8).map((m) => m.entry.name));
    const availableAfterSearch = new Set([...split.coreNames, ...unlocked]);
    const hits = sc.requiredTools.filter((t) => availableAfterSearch.has(t)).length;
    const toolRecallPct = Number(((hits / sc.requiredTools.length) * 100).toFixed(1));
    assert.equal(toolRecallPct, 100, `${sc.id} must achieve 100% required-tool recall`);

    // Verify no forbidden tool was accidentally unlocked for read-only search queries
    for (const forbidden of sc.forbiddenActions) {
      assert.equal(unlocked.has(forbidden), false, `${sc.id} read-only search must not unlock ${forbidden}`);
    }

    // 2. Compare full raw transcript (Baseline) vs L0 + L1 + L2 optimized transcript (P1)
    const buildTurnMessages = (outputs: readonly { tool: string; text: string }[]): AgentMessage[] => [
      { role: 'system', content: 'KubeZhiwei diagnostic prompt', timestamp: 0 } as AgentMessage,
      { role: 'user', content: sc.prompt, timestamp: 1 },
      ...outputs.flatMap((o, idx) => [
        {
          role: 'assistant',
          content: [{ type: 'toolCall', id: `call-${idx}`, name: o.tool, arguments: { cluster: 'prod-bj' } }],
          timestamp: (idx + 1) * 10,
        } as AgentMessage,
        {
          role: 'toolResult',
          toolCallId: `call-${idx}`,
          toolName: o.tool,
          content: [{ type: 'text', text: o.text }],
          isError: false,
          timestamp: (idx + 1) * 10 + 1,
        } as AgentMessage,
      ]),
      // Add 3 recent follow-up steps so L1 can safely prune superseded older step while keeping recent steps
      ...[1, 2, 3].flatMap((n) => [
        { role: 'assistant', content: [{ type: 'text', text: `analyzing step ${n}` }], timestamp: 100 + n * 2 } as AgentMessage,
        { role: 'user', content: `confirm evidence ${n}`, timestamp: 100 + n * 2 + 1 } as AgentMessage,
      ]),
    ];

    const baselineMessages = buildTurnMessages(sc.rawToolOutputs);
    const baselineInputTokens = baselineSchemaTokens + estimateTotalTokens(baselineMessages);

    // P1 L0 compression on each tool output
    const l0Outputs = sc.rawToolOutputs.map((o, idx) => {
      const comp = compressOutputL0(o.text, {
        maxBytes: DEFAULT_L0_MAX_BYTES,
        refId: `art_${sc.id.replace(/-/g, '_')}_${idx}`,
      });
      assert.ok(Buffer.byteLength(comp.text, 'utf8') <= DEFAULT_L0_MAX_BYTES);
      return { tool: o.tool, text: comp.text };
    });

    const p1L0Messages = buildTurnMessages(l0Outputs);
    // P1 L1 cache-aware pruning (cold cache scenario)
    const l1Res = await pruneContextMessagesL1(p1L0Messages, {
      contextWindow: 128_000,
      cacheReadTokens: 0,
      protectRecentSteps: 3,
      minPruneChars: 1200,
    });

    // Verify all mustPreserveFacts survive L0 compression (and deterministic L2 compaction!)
    const l0Joined = l0Outputs.map((o) => o.text).join('\n');
    const l2Check = await compactMessagesIfNeeded(p1L0Messages, {
      contextWindow: 8000,
      force: true,
    });
    const factsPreservedInL0 = sc.mustPreserveFacts.every((fact) => l0Joined.includes(fact));
    const factsPreservedInL2 = sc.mustPreserveFacts.every((fact) => (l2Check.summary ?? '').includes(fact) || JSON.stringify(l2Check.messages).includes(fact));
    assert.equal(factsPreservedInL0, true, `${sc.id} L0 must preserve all critical facts: ${sc.mustPreserveFacts.join(', ')}`);
    assert.equal(factsPreservedInL2, true, `${sc.id} L2 deterministic compaction must preserve critical facts`);

    const p1ActiveTools = fullCatalog.filter((t) => availableAfterSearch.has(t.name));
    const p1InputTokens = estimateSchemaTokens(p1ActiveTools) + estimateTotalTokens(l1Res.messages);
    const inputReductionPct = Number((((baselineInputTokens - p1InputTokens) / baselineInputTokens) * 100).toFixed(1));

    perScenarioReport.push({
      id: sc.id,
      schemaReductionPct,
      baselineInputTokens,
      p1InputTokens,
      inputReductionPct,
      toolRecallPct,
      factsPreserved: factsPreservedInL0 && factsPreservedInL2,
    });
  }

  const medianInputReductionPct = Number(median(perScenarioReport.map((r) => r.inputReductionPct)).toFixed(1));
  const medianRecallPct = Number(median(perScenarioReport.map((r) => r.toolRecallPct)).toFixed(1));

  console.log(
    '[P1-1 Baseline Eval Summary]',
    JSON.stringify(
      {
        catalog_total_tools: fullCatalog.length,
        core_tools: coreTools.length,
        deferred_tools: split.deferredEntries.length,
        baseline_schema_tokens: baselineSchemaTokens,
        p1_initial_schema_tokens: p1InitialSchemaTokens,
        schema_reduction_pct: schemaReductionPct,
        median_input_reduction_pct: medianInputReductionPct,
        median_tool_recall_pct: medianRecallPct,
        scenarios: perScenarioReport,
      },
      null,
      2,
    ),
  );

  // Enforce Plan §11.1 P1 release gates!
  assert.ok(schemaReductionPct >= 30, `expected >=30% initial schema token reduction, got ${schemaReductionPct}%`);
  assert.ok(medianInputReductionPct >= 20, `expected >=20% long-log input token reduction, got ${medianInputReductionPct}%`);
  assert.equal(medianRecallPct, 100, 'required tool recall must be 100%');
  assert.equal(perScenarioReport.every((r) => r.factsPreserved), true, 'all critical diagnostic facts must survive L0-L2');
});
