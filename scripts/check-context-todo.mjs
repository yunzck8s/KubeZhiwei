#!/usr/bin/env node
/**
 * Ratchet check for context.TODO() in non-test Go source files.
 * New files must contain 0 occurrences; legacy files listed in
 * scripts/context-todo-baseline.json may only stay equal or decrease.
 */
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { basename, join, resolve } from 'node:path'

const ROOTS = [
  'main.go',
  'config',
  'controller',
  'middle',
  'model',
  'service',
  'store',
  'third',
  'utils',
  'internal',
  'cmd',
]

const repoRoot = resolve(import.meta.dirname, '..')
const baselinePath = resolve(import.meta.dirname, 'context-todo-baseline.json')
const baseline = existsSync(baselinePath)
  ? JSON.parse(readFileSync(baselinePath, 'utf8'))
  : {}

function collectGoFiles(absPath, relPath, out) {
  const st = statSync(absPath)
  if (st.isDirectory()) {
    const name = basename(absPath)
    if (name === 'node_modules' || name === 'dist' || name === '.git') return
    for (const child of readdirSync(absPath)) {
      collectGoFiles(join(absPath, child), `${relPath}/${child}`, out)
    }
    return
  }
  const normRel = relPath.replace(/\\/g, '/')
  if (!normRel.endsWith('.go') || normRel.endsWith('_test.go')) return
  out.push({ absPath, relPath: normRel })
}

const files = []
for (const r of ROOTS) {
  const abs = join(repoRoot, r)
  if (existsSync(abs)) collectGoFiles(abs, r, files)
}

const violations = []
const slack = []
let total = 0

for (const { absPath, relPath } of files) {
  const matches = readFileSync(absPath, 'utf8').match(/context\.TODO\(/g)
  const count = matches ? matches.length : 0
  total += count
  const limit = Object.prototype.hasOwnProperty.call(baseline, relPath) ? baseline[relPath] : 0
  if (count > limit) {
    violations.push(`${relPath}: ${count} > baseline ${limit}`)
  } else if (count < limit) {
    slack.push(`${relPath}: ${count} < baseline ${limit} (-${limit - count})`)
  }
}

for (const [relPath, limit] of Object.entries(baseline)) {
  if (!existsSync(join(repoRoot, relPath))) {
    slack.push(`${relPath}: deleted (was baseline ${limit})`)
  }
}

if (slack.length > 0) {
  console.log('[check-context-todo] Slack available to ratchet down:\n' + slack.map((s) => `  - ${s}`).join('\n'))
}
if (violations.length > 0) {
  console.error('[check-context-todo] New context.TODO() violations:\n' + violations.map((v) => `  - ${v}`).join('\n'))
  process.exit(1)
}
console.log(`[check-context-todo] PASSED (${files.length} Go files, ${total} legacy occurrences within baseline).`)
