import assert from 'node:assert/strict';
import test from 'node:test';
import { P4_EVAL_SCENARIOS } from './p4EvalScenarios.ts';
import { renderP4EvalHtmlReport, runP4FullEvalSuite } from './p4FullEvalSuite.ts';

test('P4-5 Full 15-Scenario Eval Suite passes all §11.1 gates and generates sanitized self-contained HTML report', async () => {
  assert.equal(P4_EVAL_SCENARIOS.length, 15);
  const expectedIds = [
    'alert-triage',
    'oom',
    'slow-api',
    'gateway-4xx',
    'high-restart',
    'crd',
    'middleware',
    'node',
    'host',
    'cross-cluster',
    'inspection-coverage',
    'long-log',
    'tool-pagination',
    'parallel-evidence-conflict',
    'checkpoint-recovery',
  ];
  assert.deepEqual(
    P4_EVAL_SCENARIOS.map((s) => s.id),
    expectedIds,
  );

  const report = await runP4FullEvalSuite({ samplesPerScenario: 5 });

  assert.equal(report.scenarioCount, 15);
  assert.equal(report.samplesPerScenario, 5);
  assert.equal(report.configs.length, 6);
  assert.deepEqual(
    report.configs.map((c) => c.config),
    ['off', 'tool-search', 'output-compressor', 'context-manager', 'codemode', 'combined'],
  );

  // §11.1 hard release gates
  assert.ok(report.schemaReductionPct >= 30, `schema reduction must be >=30%, got ${report.schemaReductionPct}%`);
  assert.ok(
    report.combinedLongLogInputReductionPct >= 20,
    `long-log input reduction must be >=20%, got ${report.combinedLongLogInputReductionPct}%`,
  );
  assert.ok(report.recallDropPp <= 2, `recall drop must be <=2pp, got ${report.recallDropPp}pp`);
  assert.equal(report.evidenceCompliancePct, 100, 'evidence scope compliance must be 100%');
  assert.equal(report.securityViolations, 0, 'security violations must be 0');
  assert.equal(report.scenarios.filter((s) => s.passed).length, 15, 'all 15 scenarios must pass');
  assert.equal(report.gates.allGatesPassed, true);

  // Verify warm vs cold cache both tracked with P50/P95
  const combinedCfg = report.configs.find((c) => c.config === 'combined')!;
  assert.equal(combinedCfg.coldTokens.samples, 15);
  assert.equal(combinedCfg.warmTokens.samples, 15);
  assert.ok(combinedCfg.coldLatencyMs.p95 >= combinedCfg.coldLatencyMs.p50);

  // Render static HTML and verify sanitization + self-contained (zero external scripts/CDNs)
  const tainted = {
    ...report,
    scenarios: report.scenarios.map((s, idx) =>
      idx === 0 ? { ...s, title: '<script>alert(1)</script> Bearer super_secret_token_999999' } : s,
    ),
  };
  const html = renderP4EvalHtmlReport(tainted);
  assert.ok(html.startsWith('<!doctype html>'));
  assert.equal(html.includes('<script>alert(1)</script>'), false, 'HTML report must escape raw script tags');
  assert.equal(html.includes('super_secret_token_999999'), false, 'HTML report must redact secret tokens');
  assert.equal(/https?:\/\/cdn|fonts\.googleapis/i.test(html), false, 'HTML report must be 100% self-contained');
  assert.ok(html.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
  assert.ok(html.includes('checkpoint-recovery'));
});
