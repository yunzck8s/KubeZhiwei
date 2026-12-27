import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import { copyFileSync, mkdirSync, mkdtempSync, writeFileSync } from 'node:fs'
import { rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'

import { classifyPaths, getChangedPaths } from '../change-scope.mjs'

function makeTempRepo() {
  return mkdtempSync(join(tmpdir(), 'kubea-scope-test-'))
}

function writeRel(root, relPath, content) {
  const abs = join(root, relPath)
  mkdirSync(dirname(abs), { recursive: true })
  writeFileSync(abs, content, 'utf8')
  return abs
}

const GIT_ENV_OVERRIDES = [
  'GIT_DIR',
  'GIT_WORK_TREE',
  'GIT_INDEX_FILE',
  'GIT_OBJECT_DIRECTORY',
  'GIT_ALTERNATE_OBJECT_DIRECTORIES',
  'GIT_COMMON_DIR',
  'GIT_PREFIX',
]

function withoutGitEnv(baseEnv = process.env) {
  const env = { ...baseEnv }
  for (const key of GIT_ENV_OVERRIDES) {
    delete env[key]
  }
  return env
}

function git(cwd, ...args) {
  return execFileSync('git', ['-c', 'core.quotepath=false', ...args], {
    cwd,
    env: withoutGitEnv(),
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim()
}

describe('classifyPaths', () => {
  it('selects the same gates for the hook and auto checks, including cross-stack inputs', () => {
    const cases = [
      ['service/a.go', ['go', 'lines', 'context-todo']],
      ['web/src/foo.tsx', ['web', 'lines']],
      ['web/ui_embed.go', ['go', 'web', 'lines', 'context-todo']],
      ['agent-sidecar/src/a.ts', ['sidecar', 'lines']],
      ['service/agent_a.go', ['go', 'web-contracts', 'sidecar-contracts', 'lines', 'context-todo']],
      ['skills/a/SKILL.md', ['go', 'web-contracts', 'sidecar-contracts', 'context-todo']],
      ['testdata/agent_authz_matrix.json', ['go', 'web-contracts', 'sidecar-contracts', 'context-todo']],
      ['docs/openapi.yaml', ['go', 'web-contracts', 'context-todo', 'doc-links']],
      ['scripts/context-todo-baseline.json', ['lines', 'context-todo']],
      ['docs/agents/local-development.md', ['doc-links']],
      ['docs/adr/old.md', ['notes', 'doc-links']],
      ['deploy/helm/kubea/AGENTS.md', ['doc-links', 'helm-schema', 'helm']],
      ['scripts/check-helm.mjs', ['lines', 'harness-tests', 'helm-schema', 'helm']],
      ['scripts/agent-note-tree.mjs', ['lines', 'notes', 'skills', 'doc-links', 'harness-tests']],
      ['.githooks/pre-commit', ['notes', 'skills', 'doc-links', 'harness-tests']],
      ['scripts/check.ps1', ['lines', 'harness-tests']],
      ['unrelated.txt', []],
    ]
    for (const [path, expected] of cases) {
      assert.deepEqual(classifyPaths([path]).gates, expected, path)
    }
  })

  it('runs full module checks only once when they cover narrower contracts', () => {
    const { gates } = classifyPaths([
      'web/src/a.ts', 'service/agent_a.go', 'skills/a/SKILL.md',
      'agent-sidecar/src/b.ts', 'deploy/helm/kubea/values.yaml',
    ])
    assert.deepEqual(gates, ['go', 'web', 'sidecar', 'lines', 'context-todo', 'helm'])
  })

  it('maps all 8 surfaces accurately and normalizes/deduplicates paths', () => {
    const res = classifyPaths([
      'service\\deployment.go',
      './web/ui_embed.go',
      'web/src/lib/format.ts',
      'agent-sidecar/src/harness/pi/piHarness.ts',
      'skills/alert-triage/SKILL.md',
      'deploy/helm/kubea/templates/deployment.yaml',
      '.agents/notes/README.md',
      'CODING_STANDARDS.md',
      'scripts/verify-doc-links.mjs',
      'service/deployment.go',
    ])

    assert.deepEqual(res.surfaces, [
      'go-backend',
      'web-frontend',
      'agent-sidecar',
      'runtime-skills',
      'deploy-k8s',
      'agent-harness',
      'docs',
      'scripts',
    ])
    assert.ok(res.recommendedChecks.includes('go build ./...'))
    assert.ok(res.recommendedChecks.includes('npm --prefix web run lint'))
    assert.ok(res.recommendedChecks.includes('npm --prefix agent-sidecar run typecheck'))
    assert.ok(res.recommendedChecks.includes('node scripts/verify-agent-notes.mjs'))
    assert.ok(res.recommendedChecks.includes('node scripts/verify-doc-links.mjs'))
    assert.ok(res.recommendedChecks.includes('node --test "scripts/tests/*.test.mjs"'))
    assert.ok(res.recommendedChecks.includes('node scripts/check-file-lines.mjs'))
    assert.ok(res.requiredReferences.includes('CONTEXT.md'))
    assert.ok(res.requiredReferences.includes('DESIGN.md'))
    assert.ok(res.requiredReferences.includes('docs/ai-agent-design.md'))
    assert.ok(res.requiredReferences.includes('.agents/skills/deploy/SKILL.md'))
    assert.ok(res.requiredReferences.includes('.agents/skills/kubea-agent-experience/SKILL.md'))
  })

  it('adds cross-stack AI contract tests when service/agent_*.go or skills/ change', () => {
    const goAgent = classifyPaths(['service/agent_tools.go'])
    assert.ok(
      goAgent.recommendedChecks.includes(
        'node --test web/tests/remediationModel.test.ts web/tests/interactiveToolsContract.test.ts web/tests/toolDecisionPolicy.test.ts',
      ),
    )
    assert.ok(goAgent.recommendedChecks.includes('npm --prefix agent-sidecar test'))
    assert.ok(goAgent.requiredReferences.includes('docs/ai-agent-design.md'))
    assert.ok(
      goAgent.requiredReferences.includes('.agents/skills/kubea-agent-experience/SKILL.md'),
    )

    const runtimeSkill = classifyPaths(['skills/alert-triage/SKILL.md'])
    assert.ok(
      runtimeSkill.recommendedChecks.includes(
        'node --test web/tests/remediationModel.test.ts web/tests/interactiveToolsContract.test.ts web/tests/toolDecisionPolicy.test.ts',
      ),
    )
    assert.ok(runtimeSkill.recommendedChecks.includes('go test ./service/...'))
    assert.ok(runtimeSkill.recommendedChecks.includes('npm --prefix agent-sidecar test'))
    assert.ok(
      runtimeSkill.requiredReferences.includes('.agents/skills/kubea-agent-experience/SKILL.md'),
    )
  })

  it('triggers all three harness verifiers when scripts/agent-note-tree.mjs changes', () => {
    const res = classifyPaths(['scripts/agent-note-tree.mjs'])
    assert.ok(res.recommendedChecks.includes('node scripts/verify-agent-notes.mjs'))
    assert.ok(res.recommendedChecks.includes('node scripts/verify-agent-skills.mjs'))
    assert.ok(res.recommendedChecks.includes('node scripts/verify-doc-links.mjs'))
  })

  it('covers internal/cmd, docs/design, authz matrix, openapi, and check-helm-* scripts', () => {
    const internalRes = classifyPaths(['internal/hprof/check.go', 'cmd/kubea-oom-collector/main.go'])
    assert.ok(internalRes.surfaces.includes('go-backend'))
    assert.ok(internalRes.recommendedChecks.some((c) => c.includes('./internal/... ./cmd/...')))
    assert.ok(internalRes.recommendedChecks.includes('node scripts/check-context-todo.mjs'))

    const designRes = classifyPaths(['docs/design/zhiwei-ui.md'])
    assert.ok(designRes.surfaces.includes('web-frontend'))
    assert.ok(designRes.surfaces.includes('docs'))

    const matrixRes = classifyPaths(['testdata/agent_authz_matrix.json'])
    assert.ok(matrixRes.recommendedChecks.includes('npm --prefix agent-sidecar test'))
    assert.ok(matrixRes.recommendedChecks.some((c) => c.startsWith('go test ')))

    const openApiRes = classifyPaths(['docs/openapi.yaml'])
    assert.ok(openApiRes.recommendedChecks.includes('node --test web/tests/openapiWireContract.test.ts'))

    const helmSubRes = classifyPaths(['scripts/check-helm-p3-router.mjs'])
    assert.ok(helmSubRes.recommendedChecks.includes('node scripts/check-helm.mjs'))
  })

  it('does not trigger dualAxisReviewRequired for < 3 non-test source files without sensitive paths', () => {
    const res = classifyPaths([
      'service/deployment.go',
      'service/deployment_test.go',
      'web/src/lib/format.ts',
      'web/tests/clientPaging.test.ts',
      'scripts/tests/change-scope.test.mjs',
      'docs/api-pod-online-status.md',
    ])
    assert.equal(res.reviewTriggers.nonTestSourceCount, 2)
    assert.equal(res.reviewTriggers.dualAxisReviewRequired, false)
    assert.deepEqual(res.reviewTriggers.sensitivePathsTouched, [])
  })

  it('triggers dualAxisReviewRequired when >= 3 non-test source files or any sensitive path changes', () => {
    const gates = classifyPaths(['.githooks/pre-commit', 'scripts/change-scope.mjs', 'scripts/check.ps1'])
    assert.equal(gates.reviewTriggers.nonTestSourceCount, 3)
    assert.equal(gates.reviewTriggers.dualAxisReviewRequired, true)

    const threeFiles = classifyPaths([
      'service/a.go',
      'controller/b.go',
      'web/src/lib/c.ts',
    ])
    assert.equal(threeFiles.reviewTriggers.nonTestSourceCount, 3)
    assert.equal(threeFiles.reviewTriggers.dualAxisReviewRequired, true)
    assert.ok(
      threeFiles.recommendedChecks.includes(
        'powershell -NoProfile -ExecutionPolicy Bypass -File scripts/check.ps1',
      ),
    )

    const sensitiveSamples = [
      'middle/token_auth.go',
      'deploy/helm/kubea/templates/rbac.yaml',
      'deploy/helm/kubea/templates/secret.yaml',
      'deploy/helm/kubea/charts/valkey/templates/statefulset.yaml',
      'service/agent_remediation.go',
      'agent-sidecar/src/remediationPermissions.ts',
      'service/crd_redact.go',
      'store/legacy_import.go',
      'service/ha_leader.go',
      'web/src/views/Sla.tsx',
    ]
    for (const sample of sensitiveSamples) {
      const res = classifyPaths([sample])
      assert.equal(res.reviewTriggers.dualAxisReviewRequired, true, `${sample} must trigger`)
      assert.deepEqual(res.reviewTriggers.sensitivePathsTouched, [sample])
    }
  })

  it('routes store/, Helm charts, and helmschema changes to corresponding checks and deploy-ha-reviewer', () => {
    const storeRes = classifyPaths(['store/postgres.go'])
    assert.deepEqual(storeRes.surfaces, ['go-backend'])
    assert.ok(storeRes.recommendedChecks.some((c) => c.includes('./store/...') && c.startsWith('go test')))
    assert.ok(storeRes.recommendedChecks.some((c) => c.includes('./store/...') && c.startsWith('go vet')))
    assert.ok(storeRes.requiredReferences.includes('.claude/agents/deploy-ha-reviewer.md'))

    const helmRes = classifyPaths([
      'deploy/helm/kubea/values.yaml',
      'deploy/helm/kubea/charts/valkey/templates/statefulset.yaml',
    ])
    assert.equal(helmRes.reviewTriggers.nonTestSourceCount, 2)
    assert.equal(helmRes.reviewTriggers.dualAxisReviewRequired, true)
    assert.ok(helmRes.recommendedChecks.includes('helm lint deploy/helm/kubea --with-subcharts'))
    assert.ok(helmRes.recommendedChecks.includes('node scripts/check-helm.mjs'))
    assert.ok(helmRes.requiredReferences.includes('deploy/helm/kubea/AGENTS.md'))
    assert.ok(helmRes.requiredReferences.includes('.claude/agents/deploy-ha-reviewer.md'))

    const schemaScriptRes = classifyPaths([
      'scripts/helmschema/main.go',
      'scripts/check-helm.mjs',
      'scripts/helm-contract-lib.mjs',
    ])
    assert.equal(schemaScriptRes.reviewTriggers.dualAxisReviewRequired, true)
    assert.ok(schemaScriptRes.recommendedChecks.includes('go test ./scripts/helmschema/...'))
    assert.ok(schemaScriptRes.recommendedChecks.includes('node scripts/check-helm.mjs'))
    assert.ok(schemaScriptRes.requiredReferences.includes('.claude/agents/deploy-ha-reviewer.md'))

    const migRes = classifyPaths(['store/migrations/009_test.sql'])
    assert.deepEqual(migRes.surfaces, ['go-backend'])
    assert.equal(migRes.reviewTriggers.nonTestSourceCount, 1)
    assert.equal(migRes.reviewTriggers.dualAxisReviewRequired, true)
    assert.ok(migRes.requiredReferences.includes('.agents/skills/kubea-ha-evolution/SKILL.md'))
    assert.ok(migRes.requiredReferences.includes('.claude/agents/deploy-ha-reviewer.md'))

    const cacheRes = classifyPaths(['service/query_cache.go'])
    assert.equal(cacheRes.reviewTriggers.dualAxisReviewRequired, true)
    assert.ok(cacheRes.requiredReferences.includes('.agents/skills/kubea-ha-evolution/SKILL.md'))
    assert.ok(cacheRes.requiredReferences.includes('.claude/agents/deploy-ha-reviewer.md'))
  })

  it('tests gate entry points while excluding unrelated shell/ps1 scripts', () => {
    const positiveSamples = [
      'scripts/check.ps1',
      '.githooks/pre-commit',
      'scripts/check-helm.mjs',
    ]
    for (const sample of positiveSamples) {
      const res = classifyPaths([sample])
      assert.ok(
        res.recommendedChecks.includes('node --test "scripts/tests/*.test.mjs"'),
        `${sample} must trigger harness tests`,
      )
    }

    const negativeSamples = [
      'scripts/smoke-local.ps1',
      'scripts/build-images.sh',
      'scripts/max-lines-baseline.json',
    ]
    for (const sample of negativeSamples) {
      const res = classifyPaths([sample])
      assert.equal(
        res.recommendedChecks.includes('node --test "scripts/tests/*.test.mjs"'),
        false,
        `${sample} must not trigger harness tests`,
      )
    }
  })

  it('routes agent write/authz/oob/audit-sanitize/market-hooks/bashGuard/confirmPolicy sensitive paths to security-reviewer.md', () => {
    const securitySensitiveSamples = [
      'service/agent_tools_k8s_write.go',
      'service/agent_tools_k8s_write_authz.go',
      'service/agent_secret_oob.go',
      'service/agent_tools_authz.go',
      'service/audit_sanitize.go',
      'controller/agent_k8s_ops.go',
      'agent-sidecar/src/bashGuard.ts',
      'agent-sidecar/src/confirmPolicy.ts',
      'service/market_hooks.go',
      'service/market_hooks_nacos.go',
    ]
    for (const sample of securitySensitiveSamples) {
      const res = classifyPaths([sample])
      assert.equal(res.reviewTriggers.dualAxisReviewRequired, true, `${sample} must trigger review`)
      assert.deepEqual(res.reviewTriggers.sensitivePathsTouched, [sample])
      assert.ok(
        res.requiredReferences.includes('.claude/agents/security-reviewer.md'),
        `${sample} must route to security-reviewer.md`,
      )
    }

    const nonSensitiveSamples = [
      'service/agent_tools.go',
      'service/market_registry.go',
      'controller/deployment.go',
      'agent-sidecar/src/harness/pi/piHarness.ts',
    ]
    for (const sample of nonSensitiveSamples) {
      const res = classifyPaths([sample])
      assert.equal(res.reviewTriggers.dualAxisReviewRequired, false, `${sample} must not trigger`)
      assert.deepEqual(res.reviewTriggers.sensitivePathsTouched, [])
      assert.equal(res.requiredReferences.includes('.claude/agents/security-reviewer.md'), false)
    }

    const frontendSensitive = classifyPaths(['web/src/views/Sla.tsx'])
    assert.equal(frontendSensitive.reviewTriggers.dualAxisReviewRequired, true)
    assert.ok(frontendSensitive.requiredReferences.includes('.claude/agents/frontend-reviewer.md'))
    assert.equal(
      frontendSensitive.requiredReferences.includes('.claude/agents/security-reviewer.md'),
      false,
    )
  })
})

describe('getChangedPaths', () => {
  it('collects committed (--base), staged, unstaged, and untracked paths with Chinese filenames', async () => {
    const root = makeTempRepo()
    const savedEnv = {}
    for (const key of GIT_ENV_OVERRIDES) {
      if (Object.prototype.hasOwnProperty.call(process.env, key)) {
        savedEnv[key] = process.env[key]
        delete process.env[key]
      }
    }
    try {
      git(root, 'init', '-b', 'main')
      git(root, 'config', 'user.email', 'test@kubea.local')
      git(root, 'config', 'user.name', 'KubeZhiwei Test')

      writeRel(root, '.gitignore', 'ignored.log\n')
      writeRel(root, 'main.go', 'package main\n')
      writeRel(root, 'service/tracked.go', 'package service\n')
      git(root, 'add', '.')
      git(root, 'commit', '-m', 'init')

      git(root, 'checkout', '-b', 'feat')
      writeRel(root, 'controller/committed.go', 'package controller\n')
      git(root, 'mv', 'main.go', 'controller/old main.go')
      git(root, 'add', 'controller/committed.go')
      git(root, 'commit', '-m', 'committed change')

      // Staged change
      writeRel(root, 'web/src/lib/staged.ts', 'export const x = 1\n')
      git(root, 'add', 'web/src/lib/staged.ts')

      // Unstaged modification to tracked file
      writeRel(root, 'service/tracked.go', 'package service\n// modified\n')

      // Untracked non-ignored file (including non-ASCII path) and ignored file
      writeRel(root, 'docs/说明文档.md', '# 说明\n')
      writeRel(root, 'ignored.log', 'skip me\n')

      const withoutBase = getChangedPaths(root)
      assert.deepEqual(withoutBase, [
        'docs/说明文档.md',
        'service/tracked.go',
        'web/src/lib/staged.ts',
      ])

      const withBase = getChangedPaths(root, { base: 'main' })
      assert.deepEqual(withBase, [
        'controller/committed.go',
        'controller/old main.go',
        'docs/说明文档.md',
        'main.go',
        'service/tracked.go',
        'web/src/lib/staged.ts',
      ])
    } finally {
      for (const [key, val] of Object.entries(savedEnv)) {
        process.env[key] = val
      }
      // Windows 下 Git 对象可能带有只读属性，异步 rm 能处理 EPERM 并重试临时占用。
      await rm(root, { recursive: true, force: true, maxRetries: 3 })
    }
  })

  it('reports clean CLI error with exit code 1 when --base ref is invalid', () => {
    const scriptPath = resolve(import.meta.dirname, '..', 'change-scope.mjs')
    const proc = spawnSync(process.execPath, [scriptPath, '--base', 'nonexistent-ref-xyz'], {
      encoding: 'utf8',
    })
    assert.equal(proc.status, 1)
    assert.match(proc.stderr, /^\[change-scope\] /)
    assert.equal(proc.stderr.includes('at ChildProcess'), false)
  })

  it('rejects a base ref in staged-only mode', () => {
    const script = resolve(import.meta.dirname, '..', 'change-scope.mjs')
    const proc = spawnSync(process.execPath, [script, '--pre-commit', '--base', 'HEAD'], { encoding: 'utf8' })
    assert.equal(proc.status, 1)
    assert.match(proc.stderr, /--pre-commit cannot be combined with --base/)
  })
})

describe('check.ps1 auto dispatch', { skip: process.platform !== 'win32' }, () => {
  it('uses the supplied gate list without reclassifying paths and rejects unknown gates', async () => {
    const root = makeTempRepo()
    try {
      const script = writeRel(root, 'scripts/check.ps1', '')
      copyFileSync(new URL('../check.ps1', import.meta.url), script)
      writeRel(root, 'scripts/verify-doc-links.mjs', "console.log('doc-links invoked')")
      function run(gates) {
        const scope = { paths: ['unrelated.txt'], surfaces: [], gates }
        writeRel(root, 'scripts/change-scope.mjs', `console.log(JSON.stringify(${JSON.stringify(scope)}))`)
        return spawnSync('powershell.exe', [
          '-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', script, '-Scope', 'auto',
        ], { cwd: root, encoding: 'utf8', env: withoutGitEnv() })
      }
      const targeted = run(['doc-links'])
      assert.equal(targeted.status, 0, targeted.stderr)
      assert.match(targeted.stdout, /doc-links invoked/)
      const unknown = run(['unknown-test-gate'])
      assert.equal(unknown.status, 1)
      assert.match(unknown.stderr, /Unknown gate: unknown-test-gate/)
    } finally {
      await rm(root, { recursive: true, force: true, maxRetries: 3 })
    }
  })
})
