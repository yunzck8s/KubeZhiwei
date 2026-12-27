#!/usr/bin/env node
/**
 * Classifies changed repository paths (committed since --base + staged + unstaged + untracked)
 * into KubeZhiwei engineering surfaces, recommended checks, required references, and review triggers.
 */
import { execFileSync } from 'node:child_process'
import { resolve } from 'node:path'
import { pathToFileURL } from 'node:url'

const SURFACE_ORDER = [
  'go-backend',
  'web-frontend',
  'agent-sidecar',
  'runtime-skills',
  'deploy-k8s',
  'agent-harness',
  'docs',
  'scripts',
]

const SOURCE_FILE_EXT_RE = /\.(go|ts|tsx|mts|cts|js|jsx|mjs|cjs|css|ps1|sh|sql)$/
const HELM_SOURCE_RE =
  /^deploy\/helm\/kubea\/(?:Chart\.yaml|values\.yaml|values\.schema\.json|templates\/.+\.(?:ya?ml|tpl)|charts\/[^/]+\/(?:Chart\.yaml|values\.yaml|templates\/.+\.(?:ya?ml|tpl))|examples\/.+\.ya?ml)$/
const TEST_OR_DECL_RE = /(?:_test\.go|\.test\.[cm]?[jt]sx?|\.spec\.[cm]?[jt]sx?|\.d\.ts)$/
const TEST_DIR_RE = /^(?:web\/tests|agent-sidecar\/test|scripts\/tests)\//
const AGENT_SECURITY_PATH_RE =
  /^(?:service\/(?:agent_tools_k8s_write.*|agent_secret_oob|agent_tools_authz|audit_sanitize|market_hooks.*)\.go|controller\/agent_k8s_ops\.go|agent-sidecar\/src\/(?:bashGuard|confirmPolicy)\.ts)$/

const SENSITIVE_PATH_RULES = [
  { label: 'middle/', match: (p) => p.startsWith('middle/') },
  {
    label: 'deploy/helm/kubea/templates/rbac.yaml',
    match: (p) => p === 'deploy/helm/kubea/templates/rbac.yaml',
  },
  {
    label: 'deploy/helm/kubea/templates/(secret|configmap|deployment|migration-job|_helpers)',
    match: (p) =>
      /^deploy\/helm\/kubea\/templates\/(?:secret\.yaml|configmap\.yaml|deployment\.yaml|migration-job\.yaml|_helpers\.tpl)$/.test(
        p,
      ),
  },
  {
    label: 'deploy/helm/kubea/charts/*/templates/',
    match: (p) =>
      /^deploy\/helm\/kubea\/charts\/[^/]+\/templates\/.+\.(?:ya?ml|tpl)$/.test(p),
  },
  { label: 'agent_remediation', match: (p) => p.includes('agent_remediation') },
  { label: 'remediationPermissions', match: (p) => p.includes('remediationPermissions') },
  { label: 'crd_redact', match: (p) => p.includes('crd_redact') },
  {
    label: 'agent-write/authz/oob/audit-sanitize/market-hooks/bashGuard/confirmPolicy',
    match: (p) => AGENT_SECURITY_PATH_RE.test(p),
  },
  {
    label: 'store/legacy_import|migrations|postgres',
    match: (p) =>
      /^store\/(?:legacy_import.*|migrations|postgres)\.go$/.test(p) ||
      /^store\/migrations\/.+\.sql$/.test(p),
  },
  { label: 'service/ha_*', match: (p) => /^service\/ha_.*\.go$/.test(p) },
  { label: 'service/query_cache*', match: (p) => /^service\/query_cache.*\.go$/.test(p) },
  {
    label: 'service/audit_async_ingester*',
    match: (p) => /^service\/audit_async_ingester.*\.go$/.test(p),
  },
  {
    label: 'service/market_helm_guard|nginx_gateway_validate',
    match: (p) =>
      p === 'service/market_helm_guard.go' || p === 'service/nginx_gateway_validate.go',
  },
  { label: 'web/src/views/', match: (p) => p.startsWith('web/src/views/') },
]

function normalizePath(p) {
  return p.replace(/\\/g, '/').replace(/^\.\//, '')
}

function compareLex(a, b) {
  return a < b ? -1 : a > b ? 1 : 0
}

function detectSurfacesForPath(p) {
  const hit = []

  if (
    p.endsWith('.go') ||
    p === 'go.mod' ||
    p === 'go.sum' ||
    p === 'config-monitor.yaml' ||
    p === 'config-dump.yaml' ||
    /^(?:config|controller|middle|model|service|store|third|utils|internal|cmd)\//.test(p)
  ) {
    hit.push('go-backend')
  }

  if (/^web\//.test(p) || /^docs\/design\//.test(p)) {
    hit.push('web-frontend')
  }

  if (/^agent-sidecar\//.test(p)) {
    hit.push('agent-sidecar')
  }

  if (/^skills\//.test(p)) {
    hit.push('runtime-skills')
  }

  if (/^(?:deploy\/|Dockerfile$|docker-compose\.yml$|\.dockerignore$)/.test(p)) {
    hit.push('deploy-k8s')
  }

  if (/^(?:\.agents\/|\.claude\/|\.githooks\/|AGENTS\.md$|CLAUDE\.md$|\.rgignore$)/.test(p)) {
    hit.push('agent-harness')
  }

  if (
    /^(?:docs\/|tasks\/|CODING_STANDARDS\.md$|CONTEXT\.md$|DESIGN\.md$|README\.md$|GLOSSARY\.md$|GLOSSARY-MAP\.md$)/.test(
      p,
    ) ||
    (/^[^/]+\.md$/i.test(p) && p !== 'AGENTS.md' && p !== 'CLAUDE.md')
  ) {
    hit.push('docs')
  }

  if (/^scripts\//.test(p)) {
    hit.push('scripts')
  }

  return hit
}

function isNonTestSourceFile(p) {
  return (
    p === '.githooks/pre-commit' ||
    (SOURCE_FILE_EXT_RE.test(p) && !TEST_OR_DECL_RE.test(p) && !TEST_DIR_RE.test(p)) ||
    HELM_SOURCE_RE.test(p)
  )
}

function isSensitivePath(p) {
  return SENSITIVE_PATH_RULES.some((rule) => rule.match(p))
}

export function classifyPaths(paths) {
  const uniquePaths = [...new Set(paths.map(normalizePath).filter(Boolean))].sort(compareLex)
  const surfaceSet = new Set()

  for (const p of uniquePaths) {
    for (const s of detectSurfacesForPath(p)) {
      surfaceSet.add(s)
    }
  }

  const surfaces = SURFACE_ORDER.filter((s) => surfaceSet.has(s))
  const nonTestSourceFiles = uniquePaths.filter(isNonTestSourceFile)
  const sensitivePathsTouched = uniquePaths.filter(isSensitivePath)

  const reasons = []
  if (nonTestSourceFiles.length >= 3) {
    reasons.push(`>= 3 non-test source files changed (${nonTestSourceFiles.length})`)
  }
  if (sensitivePathsTouched.length > 0) {
    reasons.push(`Sensitive path(s) touched: ${sensitivePathsTouched.join(', ')}`)
  }

  const dualAxisReviewRequired = reasons.length > 0

  // Both pre-commit and check.ps1 -Scope auto consume these ordered gate IDs.
  // Recommended commands are for display only, never interpreted by either shell.
  const gates = []
  const checks = new Set()
  const refs = new Set()
  function addGate(id, ...commands) {
    gates.push(id)
    for (const command of commands) checks.add(command)
  }

  const runtimeSkillsChanged = surfaceSet.has('runtime-skills')
  const aiChanged =
    runtimeSkillsChanged ||
    uniquePaths.includes('testdata/agent_authz_matrix.json') ||
    uniquePaths.some((p) => /^service\/agent_.*\.go$/.test(p))
  const openApiChanged = uniquePaths.includes('docs/openapi.yaml')
  const go = surfaceSet.has('go-backend') || aiChanged || openApiChanged

  if (go) {
    addGate(
      'go',
      'go vet ./config/... ./controller/... ./middle/... ./model/... ./service/... ./store/... ./third/... ./utils/... ./internal/... ./cmd/... ./web/... ./scripts/helmschema/... .',
      'go build ./...',
      'go test ./config/... ./controller/... ./middle/... ./model/... ./service/... ./store/... ./third/... ./utils/... ./internal/... ./cmd/... ./scripts/helmschema/... .',
    )
    refs.add('CONTEXT.md')
    refs.add('CODING_STANDARDS.md')
  }

  const haEvolutionChanged = uniquePaths.some(
    (p) =>
      /^store\/migrations\/.+\.sql$/.test(p) ||
      p === 'store/migrations.go' ||
      p === 'store/redis_keys.go' ||
      /^service\/(?:ha_.*|query_cache.*|audit_async_ingester.*|auth_session.*)\.go$/.test(p),
  )
  if (haEvolutionChanged) {
    refs.add('.agents/skills/kubea-ha-evolution/SKILL.md')
  }

  if (surfaceSet.has('web-frontend')) {
    addGate('web', 'npm --prefix web run lint', 'npm --prefix web run typecheck', 'npm --prefix web test')
    refs.add('DESIGN.md')
    refs.add('CODING_STANDARDS.md')
  } else if (aiChanged || openApiChanged) {
    addGate(
      'web-contracts',
      'node --test web/tests/remediationModel.test.ts web/tests/interactiveToolsContract.test.ts web/tests/toolDecisionPolicy.test.ts',
      'node --test web/tests/openapiWireContract.test.ts',
    )
  }

  if (surfaceSet.has('agent-sidecar')) {
    addGate('sidecar', 'npm --prefix agent-sidecar run typecheck', 'npm --prefix agent-sidecar test')
    refs.add('docs/ai-agent-design.md')
    refs.add('CODING_STANDARDS.md')
  } else if (aiChanged) {
    addGate('sidecar-contracts', 'npm --prefix agent-sidecar test')
  }

  if (runtimeSkillsChanged) checks.add('go test ./service/...')
  if (aiChanged) {
    refs.add('docs/ai-agent-design.md')
    refs.add('.agents/skills/kubea-agent-experience/SKILL.md')
  }

  if (
    surfaceSet.has('scripts') ||
    uniquePaths.some((p) => SOURCE_FILE_EXT_RE.test(p) || HELM_SOURCE_RE.test(p))
  ) {
    addGate('lines', 'node scripts/check-file-lines.mjs')
  }
  if (
    go ||
    uniquePaths.includes('scripts/check-context-todo.mjs') ||
    uniquePaths.includes('scripts/context-todo-baseline.json')
  ) {
    addGate('context-todo', 'node scripts/check-context-todo.mjs')
  }

  const harness = surfaceSet.has('agent-harness')
  const noteTree = uniquePaths.includes('scripts/agent-note-tree.mjs')
  if (harness) {
    refs.add('AGENTS.md')
    refs.add('.agents/notes/README.md')
  }
  if (
    harness || noteTree ||
    uniquePaths.includes('scripts/verify-agent-notes.mjs') ||
    uniquePaths.some((p) => /^docs\/(?:adr|rfcs?)\//.test(p))
  ) {
    addGate('notes', 'node scripts/verify-agent-notes.mjs')
  }
  if (harness || noteTree || uniquePaths.includes('scripts/verify-agent-skills.mjs')) {
    addGate('skills', 'node scripts/verify-agent-skills.mjs')
  }
  if (
    harness || noteTree || surfaceSet.has('docs') ||
    uniquePaths.includes('scripts/verify-doc-links.mjs') ||
    uniquePaths.includes('deploy/helm/kubea/AGENTS.md')
  ) {
    addGate('doc-links', 'node scripts/verify-doc-links.mjs')
  }
  if (
    uniquePaths.includes('.githooks/pre-commit') ||
    uniquePaths.includes('scripts/check.ps1') ||
    uniquePaths.some((p) => /^scripts\/.*\.mjs$/.test(p))
  ) {
    addGate('harness-tests', 'node --test "scripts/tests/*.test.mjs"')
  }

  const schema = uniquePaths.some((p) => p.startsWith('scripts/helmschema/'))
  const helmScript = uniquePaths.some((p) =>
    /^scripts\/(?:check-helm(?:-[a-z0-9-]+)?|helm-contract-lib|helm-images)\.mjs$/.test(p),
  )
  if (surfaceSet.has('deploy-k8s') || schema || helmScript) {
    if (!go) addGate('helm-schema', 'go test ./scripts/helmschema/...')
    else if (schema) checks.add('go test ./scripts/helmschema/...')
    addGate('helm', 'helm lint deploy/helm/kubea --with-subcharts', 'node scripts/check-helm.mjs')
  }
  if (surfaceSet.has('deploy-k8s')) {
    refs.add('.agents/skills/deploy/SKILL.md')
    refs.add('deploy/helm/kubea/AGENTS.md')
  }

  if (dualAxisReviewRequired) {
    checks.add('powershell -NoProfile -ExecutionPolicy Bypass -File scripts/check.ps1')
    refs.add('CODING_STANDARDS.md')
    if (surfaceSet.has('web-frontend')) {
      refs.add('.claude/agents/frontend-reviewer.md')
    }
    if (
      surfaceSet.has('go-backend') ||
      surfaceSet.has('agent-sidecar') ||
      sensitivePathsTouched.some(
        (p) =>
          p.startsWith('middle/') ||
          /^deploy\/helm\/kubea\/templates\/(?:rbac|secret|configmap)\.yaml$/.test(p) ||
          p.includes('agent_remediation') ||
          p.includes('remediationPermissions') ||
          p.includes('crd_redact') ||
          AGENT_SECURITY_PATH_RE.test(p),
      )
    ) {
      refs.add('.claude/agents/security-reviewer.md')
    }
    if (
      surfaceSet.has('deploy-k8s') ||
      uniquePaths.some(
        (p) =>
          p.startsWith('store/') ||
          /^service\/(?:ha_|query_cache|audit_async_ingester|agent_turn_broker|auth_session)/.test(
            p,
          ) ||
          /^scripts\/.*helm/.test(p),
      )
    ) {
      refs.add('.claude/agents/deploy-ha-reviewer.md')
    }
  }

  return {
    paths: uniquePaths,
    surfaces,
    gates,
    recommendedChecks: [...checks],
    requiredReferences: [...refs],
    reviewTriggers: {
      dualAxisReviewRequired,
      nonTestSourceCount: nonTestSourceFiles.length,
      nonTestSourceFiles,
      sensitivePathsTouched,
      reasons,
    },
  }
}

function runGit(repoRoot, args) {
  try {
    return execFileSync('git', ['-c', 'core.quotepath=false', ...args], {
      cwd: repoRoot,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
    })
  } catch (err) {
    const stderr = typeof err?.stderr === 'string' ? err.stderr.trim() : ''
    throw new Error(`git ${args.join(' ')} failed: ${stderr || err.message}`)
  }
}

const BLOCKED_STAGED_PATH =
  /^(?:config\.yaml$|\.env(?:$|\.)|(?:data|\.scratch|\.workbuddy)\/|kubea(?:-demo)?(?:\.exe)?$)|\.pyc$/

// --no-renames exposes both sides of a move as D + A, regardless of diff.renames.
// With -z, each status is followed by exactly one literal, unquoted Git path.
function diffPaths(repoRoot, args, guardWrites = false) {
  const fields = runGit(repoRoot, ['diff', '--no-renames', '--name-status', '-z', ...args]).split('\0')
  const paths = []
  for (let i = 0; i < fields.length - 1; i += 2) {
    const status = fields[i]
    const path = fields[i + 1]
    if (guardWrites && status !== 'D' && BLOCKED_STAGED_PATH.test(path)) {
      throw new Error('Blocked sensitive or generated file: ' + path)
    }
    paths.push(path)
  }
  return paths
}

export function getChangedPaths(repoRoot, { base, preCommit = false } = {}) {
  const staged = diffPaths(repoRoot, ['--cached'], preCommit)
  if (preCommit) return staged

  const collected = new Set(staged)
  if (base) {
    const mergeBase = runGit(repoRoot, ['merge-base', base, 'HEAD']).trim()
    for (const p of diffPaths(repoRoot, [mergeBase + '..HEAD'])) collected.add(p)
  }
  for (const p of diffPaths(repoRoot, [])) collected.add(p)
  const untracked = runGit(repoRoot, ['ls-files', '--others', '--exclude-standard', '-z'])
  for (const p of untracked.split('\0')) {
    if (p) collected.add(p)
  }

  return [...collected].sort(compareLex)
}

function parseCliArgs(argv) {
  let base
  let preCommit = false
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]
    if (arg === '--pre-commit') {
      preCommit = true
    } else if (arg === '--base') {
      const next = argv[i + 1]
      if (!next || next.startsWith('--')) {
        throw new Error('Missing value for --base')
      }
      base = next
      i++
    } else if (arg.startsWith('--base=')) {
      base = arg.slice('--base='.length)
      if (!base) {
        throw new Error('Missing value for --base=')
      }
    } else {
      throw new Error(`Unknown argument: ${arg}`)
    }
  }
  if (preCommit && base) throw new Error('--pre-commit cannot be combined with --base')
  return { base, preCommit }
}

function main() {
  const repoRoot = resolve(import.meta.dirname, '..')
  try {
    const options = parseCliArgs(process.argv.slice(2))
    const paths = getChangedPaths(repoRoot, options)
    const scope = classifyPaths(paths)
    const output = options.preCommit ? scope.gates.join('\n') : JSON.stringify(scope, null, 2)
    process.stdout.write(output + '\n')
  } catch (err) {
    console.error(`[change-scope] ${err.message}`)
    process.exit(1)
  }
}

const isMain =
  Boolean(process.argv[1]) && pathToFileURL(resolve(process.argv[1])).href === import.meta.url
if (isMain) {
  main()
}
