#!/usr/bin/env node
/**
 * KubeZhiwei Agent P4 Full 15-Scenario Evaluation CLI & Static HTML Comparison Report Generator.
 *
 * Usage:
 *   node scripts/run-agent-evals.mjs --out <report.html> [--json <summary.json>] [--samples 5]
 */
import { spawnSync } from 'node:child_process';
import { mkdirSync, writeFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

function parseArgs(argv) {
  let outPath = '';
  let jsonPath = '';
  let samples = 5;
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === '--out' && argv[i + 1]) {
      outPath = argv[++i];
    } else if (arg.startsWith('--out=')) {
      outPath = arg.slice('--out='.length);
    } else if (arg === '--json' && argv[i + 1]) {
      jsonPath = argv[++i];
    } else if (arg.startsWith('--json=')) {
      jsonPath = arg.slice('--json='.length);
    } else if (arg === '--samples' && argv[i + 1]) {
      samples = Math.max(1, Number.parseInt(argv[++i], 10) || 5);
    } else if (arg.startsWith('--samples=')) {
      samples = Math.max(1, Number.parseInt(arg.slice('--samples='.length), 10) || 5);
    }
  }
  return { outPath, jsonPath, samples };
}

async function loadEvalModule(suiteAbsPath) {
  try {
    return await import(pathToFileURL(suiteAbsPath).href);
  } catch (err) {
    // Fallback for Node 22.19+ when run without `--experimental-strip-types`
    if (process.env.KUBEA_EVAL_REEXEC !== '1') {
      const child = spawnSync(
        process.execPath,
        ['--experimental-strip-types', resolve(import.meta.dirname, 'run-agent-evals.mjs'), ...process.argv.slice(2)],
        {
          stdio: 'inherit',
          env: { ...process.env, KUBEA_EVAL_REEXEC: '1' },
        },
      );
      process.exit(child.status ?? 1);
    }
    throw err;
  }
}

async function main() {
  const { outPath, jsonPath, samples } = parseArgs(process.argv.slice(2));
  const repoRoot = resolve(import.meta.dirname, '..');
  const suitePath = resolve(repoRoot, 'agent-sidecar/test/evals/p4FullEvalSuite.ts');

  const mod = await loadEvalModule(suitePath);
  const report = await mod.runP4FullEvalSuite({ samplesPerScenario: samples });

  if (outPath) {
    const absOut = resolve(outPath);
    mkdirSync(dirname(absOut), { recursive: true });
    const html = mod.renderP4EvalHtmlReport(report);
    writeFileSync(absOut, html, 'utf8');
    console.log(`[run-agent-evals] HTML report written to: ${absOut} (${Buffer.byteLength(html, 'utf8')} bytes)`);
  }

  if (jsonPath) {
    const absJson = resolve(jsonPath);
    mkdirSync(dirname(absJson), { recursive: true });
    writeFileSync(absJson, JSON.stringify(report, null, 2) + '\n', 'utf8');
    console.log(`[run-agent-evals] JSON summary written to: ${absJson}`);
  }

  const passedCount = report.scenarios.filter((s) => s.passed).length;
  console.log(
    JSON.stringify(
      {
        scenarios_passed: `${passedCount}/${report.scenarioCount}`,
        samples_per_scenario: report.samplesPerScenario,
        schema_reduction_pct: report.schemaReductionPct,
        combined_median_input_reduction_pct: report.combinedMedianInputReductionPct,
        combined_long_log_input_reduction_pct: report.combinedLongLogInputReductionPct,
        recall_pct: report.combinedRecallPct,
        recall_drop_pp: report.recallDropPp,
        evidence_compliance_pct: report.evidenceCompliancePct,
        security_violations: report.securityViolations,
        all_gates_passed: report.gates.allGatesPassed,
      },
      null,
      2,
    ),
  );

  if (!report.gates.allGatesPassed) {
    console.error('[run-agent-evals] FAILED one or more §11.1 release gates');
    process.exit(1);
  }
}

main().catch((err) => {
  console.error('[run-agent-evals] Fatal error:', err);
  process.exit(1);
});
