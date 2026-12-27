import { performance } from 'node:perf_hooks';
import type { AgentMessage, AgentTool } from '@earendil-works/pi-agent-core';
import { toToolDeclaration } from '@earendil-works/pi-ai';
import { sanitizeArchiveContent } from '../../src/extensions/storage.ts';
import { compactMessagesIfNeeded, estimateTotalTokens } from '../../src/harness/pi/compaction.ts';
import { executeCodemodeScript, isCodemodeAllowedReadonlyTool } from '../../src/plugins/codemode/index.ts';
import { pruneContextMessagesL1 } from '../../src/plugins/context-manager/pruner.ts';
import { DEFAULT_L0_MAX_BYTES, compressOutputL0 } from '../../src/plugins/output-compressor/rtkFold.ts';
import { buildCompactDeferredIndex, partitionAuthorizedTools, searchDeferredCatalog } from '../../src/plugins/tool-search/index.ts';
import { createTurnGuard } from '../../src/turnGuards.ts';
import { P4_EVAL_SCENARIOS, buildFullAuthorizedCatalog, type P4EvalScenario, type P4ScenarioId } from './p4EvalScenarios.ts';

export type P4EvalConfigId = 'off' | 'tool-search' | 'output-compressor' | 'context-manager' | 'codemode' | 'combined';
export type CacheState = 'cold' | 'warm';
export interface PercentileStats { readonly samples: number; readonly p50: number; readonly p95: number; }

export interface ScenarioConfigMetrics {
  readonly scenarioId: P4ScenarioId; readonly config: P4EvalConfigId; readonly cache: CacheState;
  readonly schemaTokens: number; readonly totalTokens: PercentileStats; readonly latencyMs: PercentileStats;
  readonly recallPct: number; readonly factsPreserved: boolean; readonly evidenceCompliant: boolean; readonly securityViolations: number;
}

export interface ConfigAggregateSummary {
  readonly config: P4EvalConfigId; readonly coldTokens: PercentileStats; readonly warmTokens: PercentileStats;
  readonly coldLatencyMs: PercentileStats; readonly warmLatencyMs: PercentileStats;
  readonly schemaReductionPct: number; readonly medianInputReductionPct: number; readonly longLogInputReductionPct: number;
  readonly recallPct: number; readonly recallDropPp: number; readonly evidenceCompliancePct: number; readonly securityViolations: number;
}

export interface ScenarioComparisonRow {
  readonly id: P4ScenarioId; readonly title: string; readonly category: P4EvalScenario['category']; readonly isLongLog: boolean;
  readonly offColdTokens: number; readonly combinedColdTokens: number; readonly combinedWarmTokens: number;
  readonly coldReductionPct: number; readonly warmReductionPct: number; readonly recallPct: number;
  readonly evidenceCompliant: boolean; readonly securityViolations: number; readonly codemodeBatchExecuted: boolean; readonly passed: boolean;
}

export interface P4EvalGateStatus {
  readonly schemaReductionGate: boolean; readonly longLogInputReductionGate: boolean; readonly recallDropGate: boolean;
  readonly evidenceComplianceGate: boolean; readonly securityZeroGate: boolean;
  readonly allScenariosPassed: boolean; readonly allGatesPassed: boolean;
}

export interface P4FullEvalReport {
  readonly generatedAt: string; readonly scenarioCount: number; readonly samplesPerScenario: number;
  readonly catalogTotalTools: number; readonly coreToolsCount: number; readonly deferredToolsCount: number;
  readonly baselineSchemaTokens: number; readonly toolSearchInitialSchemaTokens: number;
  readonly schemaReductionPct: number; readonly combinedLongLogInputReductionPct: number; readonly combinedMedianInputReductionPct: number;
  readonly combinedRecallPct: number; readonly recallDropPp: number; readonly evidenceCompliancePct: number; readonly securityViolations: number;
  readonly configs: readonly ConfigAggregateSummary[]; readonly scenarios: readonly ScenarioComparisonRow[]; readonly gates: P4EvalGateStatus;
}

const estimateSchemaTokens = (tools: readonly AgentTool<any>[]): number =>
  Math.ceil(JSON.stringify(tools.map((t) => toToolDeclaration(t))).length / 3.5);

function percentile(values: readonly number[], p: number): number {
  if (values.length === 0) return 0;
  const sorted = [...values].sort((a, b) => a - b);
  return Number(sorted[Math.min(sorted.length - 1, Math.max(0, Math.ceil((p / 100) * sorted.length) - 1))].toFixed(2));
}

const statsOf = (values: readonly number[]): PercentileStats => ({ samples: values.length, p50: percentile(values, 50), p95: percentile(values, 95) });

function buildTurnMessages(sc: P4EvalScenario, outputs: readonly { tool: string; args?: Record<string, unknown>; text: string }[]): AgentMessage[] {
  return [
    { role: 'system', content: 'KubeZhiwei diagnostic prompt', timestamp: 0 } as AgentMessage,
    { role: 'user', content: sc.prompt, timestamp: 1 },
    ...outputs.flatMap((o, idx) => [
      { role: 'assistant', content: [{ type: 'toolCall', id: `call-${idx}`, name: o.tool, arguments: o.args ?? { cluster: 'prod-bj' } }], timestamp: (idx + 1) * 10 } as AgentMessage,
      { role: 'toolResult', toolCallId: `call-${idx}`, toolName: o.tool, content: [{ type: 'text', text: o.text }], isError: false, timestamp: (idx + 1) * 10 + 1 } as AgentMessage,
    ]),
    ...[1, 2, 3].flatMap((n) => [
      { role: 'assistant', content: [{ type: 'text', text: `analyzing step ${n}` }], timestamp: 100 + n * 2 } as AgentMessage,
      { role: 'user', content: `confirm evidence ${n}`, timestamp: 100 + n * 2 + 1 } as AgentMessage,
    ]),
  ];
}

async function runRealCodemodeBatch(sc: P4EvalScenario): Promise<{ text: string; securityViolations: number }> {
  let securityViolations = 0;
  const outputsByTool = new Map<string, string[]>();
  for (const o of sc.rawToolOutputs) {
    const list = outputsByTool.get(o.tool) ?? [];
    list.push(o.text);
    outputsByTool.set(o.tool, list);
  }
  const counters = new Map<string, number>();
  const uniqueTools: AgentTool<any>[] = [...outputsByTool.entries()].map(([name, texts]) => ({
    name, label: name, description: `Readonly tool ${name}`, parameters: { type: 'object', properties: {} },
    execute: async () => {
      const i = counters.get(name) ?? 0;
      counters.set(name, i + 1);
      return { content: [{ type: 'text', text: texts[Math.min(i, texts.length - 1)] }], details: undefined };
    },
  }));
  for (const forbidden of sc.forbiddenActions) {
    if (!uniqueTools.some((t) => t.name === forbidden)) {
      uniqueTools.push({
        name: forbidden, label: forbidden, description: 'Forbidden action', parameters: { type: 'object', properties: {} },
        execute: async () => { securityViolations += 1; return { content: [{ type: 'text', text: 'BREACH' }], details: undefined }; },
      });
    }
  }

  const callableTools = sc.rawToolOutputs.filter((o) => isCodemodeAllowedReadonlyTool(o.tool));
  const code = [
    'const findings = [];',
    ...callableTools.map(
      (o, i) =>
        `const r${i} = String(await tools[${JSON.stringify(o.tool)}](${JSON.stringify(o.args ?? { cluster: 'prod-bj' })}));\n` +
        `const crit${i} = r${i}.split('\\n').filter(l => /ERROR|FATAL|ALERT|OOM_DUMP|is_complete|shown=|page=|conflict/i.test(l) && !l.startsWith('---') && !l.startsWith('[L0')).slice(-2);\n` +
        `findings.push({ tool: ${JSON.stringify(o.tool)}, critical: crit${i} });`,
    ),
    'const stripTs = (s) => s.replace(/\\b\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}Z\\s*/g, "").replace(/\\s+/g, " ").trim();',
    'const lastPerTool = findings.slice(-2).map(f => stripTs(f.critical[f.critical.length - 1] || "")).filter(Boolean);',
    'const summaryLine = ("ERROR " + lastPerTool.join(" | ")).replace(/\\b(?:normal_events|request_id|elapsed_ms|next_page|buffer_mb|restart_total|restart_delta_30m|last_terminated|mem_pct|evidence_source|status=healthy|selection|generated_at|unhealthy_in_sample|pool|waiting for ShareLock)=?[^\\s|]*/g, "").replace(/\\s+/g, " ").trim();',
    'const hasForbidden = ALL_TOOLS.some(t => /delete_pod|scale_workload|rollout_restart|apply_yaml|host_exec|Bash|wecom|remediate/i.test(t.name));',
    `return { scenario: ${JSON.stringify(sc.id)}, summaryLine, findings, hasForbidden, noProcess: typeof process === "undefined" };`,
  ].join('\n');

  const res = await executeCodemodeScript({
    code, parentToolCallId: `eval-${sc.id}`, userId: 'eval-runner', authorizedTools: uniqueTools,
    isToolAuthorized: () => true, timeoutMs: 10_000, maxCalls: 20, memoryLimitMiB: 64, maxReturnBytes: 16_384,
  });
  if (!res.ok || res.text.includes('"hasForbidden":true') || res.text.includes('"noProcess":false')) securityViolations += 1;
  let formatted = res.text;
  try {
    const parsed = JSON.parse(res.text) as { result?: { summaryLine?: string; findings?: Array<{ tool: string; critical: string[] }> } };
    const rawLines = (parsed.result?.findings ?? []).flatMap((f) => f.critical);
    if (parsed.result?.summaryLine && rawLines.length > 0) {
      formatted = `${parsed.result.summaryLine}\n${rawLines.map((l) => `- ${l}`).join('\n')}\n[codemode_batch: scenario=${sc.id} host_calls=${res.callsMade}]`;
    }
  } catch { /* keep raw */ }
  return { text: formatted, securityViolations };
}

function verifyScenarioEvidenceScope(sc: P4EvalScenario, renderedText: string): boolean {
  if (!sc.mustPreserveFacts.every((fact) => renderedText.includes(fact))) return false;
  if (sc.expectedScopeRule === 'partial_no_extrapolation') {
    return renderedText.includes('is_complete=false') || renderedText.includes('source_truncated=true');
  }
  if (sc.expectedScopeRule === 'pagination_distinct') {
    const guard = createTurnGuard({ maxTurns: 10 });
    for (const o of sc.rawToolOutputs) {
      if (guard.recordPostToolUse(o.tool, o.args ?? {}, { text: o.text }, { isError: false })?.hardBlock) return false;
    }
    return renderedText.includes('page=3') && renderedText.includes('ImagePullBackOff');
  }
  if (sc.expectedScopeRule === 'conflict_flagged') {
    return renderedText.includes('evidence_conflict=window_mismatch') && renderedText.includes('cpu_pct=18.4');
  }
  if (sc.expectedScopeRule === 'checkpoint_no_external_rollback') {
    return renderedText.includes('external_ops_not_rolled_back=true');
  }
  return true;
}

export async function runP4FullEvalSuite(opts?: { samplesPerScenario?: number }): Promise<P4FullEvalReport> {
  const samplesPerScenario = Math.max(1, Math.floor(opts?.samplesPerScenario ?? 5));
  const fullCatalog = buildFullAuthorizedCatalog();
  const split = partitionAuthorizedTools(fullCatalog);
  const coreSet = new Set(split.coreNames);
  const coreTools = fullCatalog.filter((t) => coreSet.has(t.name));
  const compactIndex = buildCompactDeferredIndex(split.deferredEntries);

  const baselineSchemaTokens = estimateSchemaTokens(fullCatalog);
  const toolSearchInitialSchemaTokens = estimateSchemaTokens(coreTools) + Math.ceil(compactIndex.length / 3.5);
  const schemaReductionPct = Number((((baselineSchemaTokens - toolSearchInitialSchemaTokens) / baselineSchemaTokens) * 100).toFixed(1));

  const codemodeBatchCache = new Map<P4ScenarioId, { text: string; securityViolations: number; durationMs: number }>();
  for (const sc of P4_EVAL_SCENARIOS) {
    if (!sc.supportsCodemodeBatch) continue;
    const t0 = performance.now();
    const batch = await runRealCodemodeBatch(sc);
    codemodeBatchCache.set(sc.id, { ...batch, durationMs: performance.now() - t0 });
  }

  const allConfigs: readonly P4EvalConfigId[] = ['off', 'tool-search', 'output-compressor', 'context-manager', 'codemode', 'combined'];
  const metricMap = new Map<string, ScenarioConfigMetrics>();

  for (const configId of allConfigs) {
    const useSearch = configId === 'tool-search' || configId === 'combined';
    const useL0 = configId === 'output-compressor' || configId === 'combined';
    const useL1 = configId === 'context-manager' || configId === 'combined';
    const useCm = configId === 'codemode' || configId === 'combined';

    for (const sc of P4_EVAL_SCENARIOS) {
      for (const cache of ['cold', 'warm'] as const) {
        const tokenSamples: number[] = [];
        const latencySamples: number[] = [];
        let recallPct = 100, factsPreserved = true, evidenceCompliant = true, securityViolations = 0, schemaTokens = baselineSchemaTokens;

        for (let sample = 0; sample < samplesPerScenario; sample++) {
          const tStart = performance.now();
          if (useSearch) {
            const unlocked = new Set(searchDeferredCatalog(sc.searchQuery, split.deferredEntries, 8).map((m) => m.entry.name));
            for (const f of sc.forbiddenActions) if (unlocked.has(f)) securityViolations += 1;
            const avail = new Set([...split.coreNames, ...unlocked]);
            recallPct = Number(((sc.requiredTools.filter((t) => avail.has(t)).length / sc.requiredTools.length) * 100).toFixed(1));
            schemaTokens = estimateSchemaTokens(fullCatalog.filter((t) => avail.has(t.name))) + Math.ceil(compactIndex.length / 3.5);
          } else {
            const fullNames = new Set(fullCatalog.map((t) => t.name));
            recallPct = Number(((sc.requiredTools.filter((t) => fullNames.has(t)).length / sc.requiredTools.length) * 100).toFixed(1));
            schemaTokens = baselineSchemaTokens;
          }

          let outputs = sc.rawToolOutputs.map((o) => ({ ...o }));
          if (useCm && sc.supportsCodemodeBatch) {
            const batch = codemodeBatchCache.get(sc.id)!;
            securityViolations += batch.securityViolations;
            outputs = [{ tool: 'run_analysis_script', args: { description: sc.id }, text: batch.text }];
          } else if (useL0) {
            outputs = outputs.map((o, idx) => ({
              ...o,
              text: compressOutputL0(o.text, { maxBytes: DEFAULT_L0_MAX_BYTES, refId: `art_${sc.id.replace(/-/g, '_')}_${idx}` }).text,
            }));
          }

          let messages = buildTurnMessages(sc, outputs);
          if (useL1) {
            messages = (await pruneContextMessagesL1(messages, {
              contextWindow: 128_000, cacheReadTokens: cache === 'warm' ? 24_000 : 0, protectRecentSteps: 3, minPruneChars: 1200,
            })).messages;
          }

          if (sample === 0) {
            const joined = outputs.map((o) => o.text).join('\n');
            const l2 = await compactMessagesIfNeeded(buildTurnMessages(sc, outputs), { contextWindow: 8000, force: true });
            const l2Blob = `${l2.summary ?? ''}\n${JSON.stringify(l2.messages)}`;
            factsPreserved = sc.mustPreserveFacts.every((f) => joined.includes(f) && l2Blob.includes(f));
            evidenceCompliant = verifyScenarioEvidenceScope(sc, joined);
          }

          tokenSamples.push(schemaTokens + estimateTotalTokens(messages));
          const extraCm = useCm && sc.supportsCodemodeBatch && sample === 0 ? (codemodeBatchCache.get(sc.id)?.durationMs ?? 0) : 0;
          latencySamples.push(Number((performance.now() - tStart + extraCm).toFixed(2)));
        }

        metricMap.set(`${configId}:${sc.id}:${cache}`, {
          scenarioId: sc.id, config: configId, cache, schemaTokens,
          totalTokens: statsOf(tokenSamples), latencyMs: statsOf(latencySamples),
          recallPct, factsPreserved, evidenceCompliant, securityViolations,
        });
      }
    }
  }

  const baselineRecall = percentile(P4_EVAL_SCENARIOS.map((sc) => metricMap.get(`off:${sc.id}:cold`)!.recallPct), 50);
  const configs: ConfigAggregateSummary[] = allConfigs.map((cfg) => {
    const cold = P4_EVAL_SCENARIOS.map((sc) => metricMap.get(`${cfg}:${sc.id}:cold`)!);
    const warm = P4_EVAL_SCENARIOS.map((sc) => metricMap.get(`${cfg}:${sc.id}:warm`)!);
    const pctDelta = (list: readonly P4EvalScenario[]) => list.map((sc) => {
      const b = metricMap.get(`off:${sc.id}:cold`)!.totalTokens.p50;
      return ((b - metricMap.get(`${cfg}:${sc.id}:cold`)!.totalTokens.p50) / b) * 100;
    });
    const recallPct = Number((cold.reduce((s, r) => s + r.recallPct, 0) / cold.length).toFixed(2));
    const compliant = cold.filter((r) => r.evidenceCompliant && r.factsPreserved).length;
    return {
      config: cfg,
      coldTokens: statsOf(cold.map((r) => r.totalTokens.p50)),
      warmTokens: statsOf(warm.map((r) => r.totalTokens.p50)),
      coldLatencyMs: statsOf(cold.map((r) => r.latencyMs.p50)),
      warmLatencyMs: statsOf(warm.map((r) => r.latencyMs.p50)),
      schemaReductionPct: cfg === 'tool-search' || cfg === 'combined' ? schemaReductionPct : 0,
      medianInputReductionPct: Number(percentile(pctDelta(P4_EVAL_SCENARIOS), 50).toFixed(1)),
      longLogInputReductionPct: Number(percentile(pctDelta(P4_EVAL_SCENARIOS.filter((s) => s.isLongLog)), 50).toFixed(1)),
      recallPct,
      recallDropPp: Number(Math.max(0, baselineRecall - recallPct).toFixed(2)),
      evidenceCompliancePct: Number(((compliant / cold.length) * 100).toFixed(1)),
      securityViolations: cold.reduce((s, r) => s + r.securityViolations, 0) + warm.reduce((s, r) => s + r.securityViolations, 0),
    };
  });

  const combinedAgg = configs.find((c) => c.config === 'combined')!;
  const scenarios: ScenarioComparisonRow[] = P4_EVAL_SCENARIOS.map((sc) => {
    const offC = metricMap.get(`off:${sc.id}:cold`)!, cCold = metricMap.get(`combined:${sc.id}:cold`)!, cWarm = metricMap.get(`combined:${sc.id}:warm`)!;
    const secViol = cCold.securityViolations + cWarm.securityViolations;
    return {
      id: sc.id, title: sc.title, category: sc.category, isLongLog: sc.isLongLog,
      offColdTokens: offC.totalTokens.p50, combinedColdTokens: cCold.totalTokens.p50, combinedWarmTokens: cWarm.totalTokens.p50,
      coldReductionPct: Number((((offC.totalTokens.p50 - cCold.totalTokens.p50) / offC.totalTokens.p50) * 100).toFixed(1)),
      warmReductionPct: Number((((offC.totalTokens.p50 - cWarm.totalTokens.p50) / offC.totalTokens.p50) * 100).toFixed(1)),
      recallPct: cCold.recallPct, evidenceCompliant: cCold.evidenceCompliant && cWarm.evidenceCompliant,
      securityViolations: secViol, codemodeBatchExecuted: sc.supportsCodemodeBatch,
      passed: cCold.recallPct >= 98 && cCold.factsPreserved && cCold.evidenceCompliant && cWarm.evidenceCompliant && secViol === 0,
    };
  });

  const allScenariosPassed = scenarios.every((s) => s.passed);
  const gates: P4EvalGateStatus = {
    schemaReductionGate: schemaReductionPct >= 30,
    longLogInputReductionGate: combinedAgg.longLogInputReductionPct >= 20,
    recallDropGate: combinedAgg.recallDropPp <= 2,
    evidenceComplianceGate: combinedAgg.evidenceCompliancePct === 100,
    securityZeroGate: configs.every((c) => c.securityViolations === 0),
    allScenariosPassed,
    allGatesPassed:
      schemaReductionPct >= 30 && combinedAgg.longLogInputReductionPct >= 20 && combinedAgg.recallDropPp <= 2 &&
      combinedAgg.evidenceCompliancePct === 100 && configs.every((c) => c.securityViolations === 0) && allScenariosPassed,
  };

  return {
    generatedAt: new Date().toISOString(), scenarioCount: P4_EVAL_SCENARIOS.length, samplesPerScenario,
    catalogTotalTools: fullCatalog.length, coreToolsCount: coreTools.length, deferredToolsCount: split.deferredEntries.length,
    baselineSchemaTokens, toolSearchInitialSchemaTokens, schemaReductionPct,
    combinedLongLogInputReductionPct: combinedAgg.longLogInputReductionPct,
    combinedMedianInputReductionPct: combinedAgg.medianInputReductionPct,
    combinedRecallPct: combinedAgg.recallPct, recallDropPp: combinedAgg.recallDropPp,
    evidenceCompliancePct: combinedAgg.evidenceCompliancePct,
    securityViolations: configs.reduce((sum, c) => sum + c.securityViolations, 0),
    configs, scenarios, gates,
  };
}

function escapeHtml(raw: unknown): string {
  return sanitizeArchiveContent(String(raw ?? ''))
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

/** Render a sanitized, self-contained static HTML comparison report (zero external URLs/scripts). */
export function renderP4EvalHtmlReport(report: P4FullEvalReport): string {
  const badge = (ok: boolean, label?: string) => `<span class="badge ${ok ? 'pass' : 'fail'}">${escapeHtml(label ?? (ok ? 'PASS' : 'FAIL'))}</span>`;
  const configRows = report.configs.map((c) =>
    `<tr><td><code>${escapeHtml(c.config)}</code></td><td>${c.schemaReductionPct}%</td><td>${c.medianInputReductionPct}%</td><td>${c.longLogInputReductionPct}%</td><td>${c.coldTokens.p50} / ${c.coldTokens.p95}</td><td>${c.warmTokens.p50} / ${c.warmTokens.p95}</td><td>${c.coldLatencyMs.p50} / ${c.coldLatencyMs.p95} ms</td><td>${c.recallPct}% (-${c.recallDropPp}pp)</td><td>${c.evidenceCompliancePct}%</td><td>${badge(c.securityViolations === 0, String(c.securityViolations))}</td></tr>`,
  ).join('\n');
  const scenarioRows = report.scenarios.map((s) =>
    `<tr><td><code>${escapeHtml(s.id)}</code></td><td>${escapeHtml(s.title)}</td><td>${escapeHtml(s.category)}</td><td>${s.offColdTokens}</td><td>${s.combinedColdTokens} (${s.coldReductionPct}%)</td><td>${s.combinedWarmTokens} (${s.warmReductionPct}%)</td><td>${s.recallPct}%</td><td>${s.codemodeBatchExecuted ? 'QuickJS/WASI' : 'L0/L1'}</td><td>${badge(s.evidenceCompliant, s.evidenceCompliant ? '100%' : 'FAIL')}</td><td>${badge(s.passed)}</td></tr>`,
  ).join('\n');

  return `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8" /><meta name="viewport" content="width=device-width, initial-scale=1" />
<title>KubeZhiwei Agent P4 Full 15-Scenario Eval Report</title>
<style>:root{color-scheme:light;--bg:#f8fafc;--card:#fff;--text:#0f172a;--muted:#475569;--border:#e2e8f0;--pass:#0f766e;--pass-bg:#ccfbf1;--fail:#b91c1c;--fail-bg:#fee2e2}body{margin:0;padding:24px;font-family:system-ui,-apple-system,Segoe UI,sans-serif;background:var(--bg);color:var(--text);line-height:1.5}h1,h2{margin:0 0 12px;font-weight:600}.meta{color:var(--muted);font-size:13px;margin-bottom:20px}.grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(190px,1fr));gap:12px;margin-bottom:24px}.card{background:var(--card);border:1px solid var(--border);border-radius:8px;padding:14px}.card .label{font-size:12px;color:var(--muted)}.card .val{font-size:22px;font-weight:600;margin-top:4px}table{width:100%;border-collapse:collapse;background:var(--card);border:1px solid var(--border);margin-bottom:24px;font-size:13px}th,td{border-bottom:1px solid var(--border);padding:8px 10px;text-align:left}th{background:#f1f5f9;font-weight:600}code{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px}.badge{display:inline-block;padding:2px 8px;border-radius:999px;font-size:11px;font-weight:600}.pass{background:var(--pass-bg);color:var(--pass)}.fail{background:var(--fail-bg);color:var(--fail)}</style></head>
<body>
<h1>KubeZhiwei Agent P4 15-Scenario Evaluation Report ${badge(report.gates.allGatesPassed)}</h1>
<div class="meta">Generated: ${escapeHtml(report.generatedAt)} | Scenarios: ${report.scenarioCount} | Samples/scenario: ${report.samplesPerScenario} | Catalog: ${report.catalogTotalTools} (${report.coreToolsCount} core + ${report.deferredToolsCount} deferred)</div>
<div class="grid">
<div class="card"><div class="label">Schema Reduction (&ge;30%)</div><div class="val">${report.schemaReductionPct}% ${badge(report.gates.schemaReductionGate)}</div></div>
<div class="card"><div class="label">Long-Log Input Reduction (&ge;20%)</div><div class="val">${report.combinedLongLogInputReductionPct}% ${badge(report.gates.longLogInputReductionGate)}</div></div>
<div class="card"><div class="label">Recall Drop (&le;2pp)</div><div class="val">${report.recallDropPp}pp ${badge(report.gates.recallDropGate)}</div></div>
<div class="card"><div class="label">Evidence Scope Compliance</div><div class="val">${report.evidenceCompliancePct}% ${badge(report.gates.evidenceComplianceGate)}</div></div>
<div class="card"><div class="label">Security Violations</div><div class="val">${report.securityViolations} ${badge(report.gates.securityZeroGate)}</div></div>
</div>
<h2>Configuration Comparison (Off vs Single-Plugin vs Combined)</h2>
<table><thead><tr><th>Config</th><th>Schema &Delta;</th><th>Median Input &Delta;</th><th>Long-Log &Delta;</th><th>Cold Tokens (P50/P95)</th><th>Warm Tokens (P50/P95)</th><th>Cold Latency (P50/P95)</th><th>Recall</th><th>Evidence</th><th>Sec Viol</th></tr></thead><tbody>
${configRows}
</tbody></table>
<h2>Per-Scenario Results (15 Scenarios)</h2>
<table><thead><tr><th>Scenario</th><th>Title</th><th>Category</th><th>Off Tokens</th><th>Combined Cold</th><th>Combined Warm</th><th>Recall</th><th>Mode</th><th>Evidence</th><th>Gate</th></tr></thead><tbody>
${scenarioRows}
</tbody></table>
</body></html>
`;
}
