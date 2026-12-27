#!/usr/bin/env node
/**
 * 全栈非测试源码文件行数棘轮门禁（Ratchet Max-Lines Check）：
 * - 新文件及所有未豁免文件硬上限为 1,000 行；
 * - 存量历史超限文件仅按 scripts/max-lines-baseline.json 登记水位放行（只降不升）。
 */
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { basename, join, resolve } from 'node:path'

const DEFAULT_MAX_LINES = 1000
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
  'web/src',
  'agent-sidecar/src',
  'scripts',
]

const repoRoot = resolve(import.meta.dirname, '..')
const baselinePath = resolve(import.meta.dirname, 'max-lines-baseline.json')
const baseline = existsSync(baselinePath)
  ? JSON.parse(readFileSync(baselinePath, 'utf8'))
  : {}

function countLines(text) {
  const norm = text.replace(/\r\n/g, '\n')
  if (!norm) return 0
  return norm.endsWith('\n') ? norm.slice(0, -1).split('\n').length : norm.split('\n').length
}

function collectFiles(absPath, relPath, out) {
  const st = statSync(absPath)
  if (st.isDirectory()) {
    const dirName = basename(absPath)
    if (dirName === 'dist' || dirName === 'node_modules' || dirName === '.git') return
    for (const child of readdirSync(absPath)) {
      collectFiles(join(absPath, child), `${relPath}/${child}`, out)
    }
    return
  }
  const normRel = relPath.replace(/\\/g, '/')
  if (normRel.endsWith('_test.go') || normRel.endsWith('.d.ts') || normRel.endsWith('.test.ts') || normRel.endsWith('.test.mjs')) {
    return
  }
  if (!/\.(go|ts|tsx|mjs|css|sh|ps1)$/.test(normRel)) return
  out.push({ absPath, relPath: normRel })
}

const files = []
for (const r of ROOTS) {
  const abs = join(repoRoot, r)
  if (existsSync(abs)) collectFiles(abs, r, files)
}

const violations = []
const warnings = []
for (const { absPath, relPath } of files) {
  const lines = countLines(readFileSync(absPath, 'utf8'))
  const limit = Object.prototype.hasOwnProperty.call(baseline, relPath)
    ? baseline[relPath]
    : DEFAULT_MAX_LINES
  if (lines > limit) {
    violations.push(`${relPath}: ${lines} lines > limit ${limit}`)
  } else if (limit === DEFAULT_MAX_LINES && lines >= DEFAULT_MAX_LINES - 30) {
    warnings.push(`${relPath}: ${lines}/${limit} lines (headroom ${limit - lines})`)
  }
}

if (warnings.length > 0) {
  console.log('[check-file-lines] WARN headroom <=30:\n' + warnings.map((w) => `  - ${w}`).join('\n'))
}
if (violations.length > 0) {
  console.error('[check-file-lines] File line ratchet violations:\n' + violations.map((v) => `  - ${v}`).join('\n'))
  process.exit(1)
}
console.log(`[check-file-lines] PASSED (${files.length} source files within <=${DEFAULT_MAX_LINES} or ratcheted baseline).`)
