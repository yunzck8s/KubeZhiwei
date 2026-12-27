#!/usr/bin/env node
// 全仓禁止 antd 家族（DESIGN.md 门禁 N1，R5 之后生效）。没有名单、没有路径豁免。
//   node scripts/no-antd.mjs     列出所有违规项；有违规时退出码 1
// 本文件和 web/tests/noAntdContract.test.ts 里的夹具一律用字符串拼接，所以扫描器不会扫到自己，也不需要豁免。
import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { builtinModules } from 'node:module'
import { dirname, join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'

export const repoRoot = join(dirname(fileURLToPath(import.meta.url)), '..')
export const webRoot = join(repoRoot, 'web')

// 禁止的包族：antd、@ant-design/*、@rc-component/*、rc-*
export const FORBIDDEN_PKG = /^(?:antd|@ant-design\/|@rc-component\/|rc-)/
// 覆盖 import ... from / export ... from / import 'x' / import('x') / require('x')，含子路径
export const ANTD_IMPORT_RE =
  /(?:\bfrom\s*|\bimport\s*\(?\s*|\brequire\s*\(\s*)['"](?:antd|@ant-design\/[^'"]+|@rc-component\/[^'"]+|rc-[a-z0-9-]+)(?:\/[^'"]*)?['"]/
// .ant-xxx 或 ant-xxx 类名；lookbehind 避开 important-xxx / assistant-xxx，排除 ant-design 这个包名片段
export const ANT_CLASS_RE = /(?<![\w-])\.?ant-(?!design)[a-z]/

const CODE = /\.(?:ts|tsx|js|jsx|mjs|cjs)$/
const SKIP_DIRS = new Set(['node_modules', '.git', '.review', '.worktrees'])
const skipDir = (name) => SKIP_DIRS.has(name) || name === 'dist' || name.startsWith('dist-')

function walk(dir, accept, out = []) {
  if (!existsSync(dir)) return out
  for (const e of readdirSync(dir, { withFileTypes: true })) {
    const p = join(dir, e.name)
    if (e.isDirectory()) {
      if (!skipDir(e.name)) walk(p, accept, out)
    } else if (accept.test(e.name)) out.push(p)
  }
  return out
}

const rel = (p) => relative(repoRoot, p).split('\\').join('/')

/** (a) 导入 antd 家族的文件（相对仓库根的 POSIX 路径，已排序）。范围：web/、scripts/、agent-sidecar/ */
export function scanAntdImporters() {
  return ['web', 'scripts', 'agent-sidecar']
    .flatMap((d) => walk(join(repoRoot, d), CODE))
    .filter((f) => ANTD_IMPORT_RE.test(readFileSync(f, 'utf8')))
    .map(rel)
    .sort()
}

/** (b) package.json / package-lock.json 里的 antd 家族条目 */
export function scanAntdDependencies() {
  const found = []
  const pkg = JSON.parse(readFileSync(join(webRoot, 'package.json'), 'utf8'))
  for (const field of ['dependencies', 'devDependencies', 'peerDependencies', 'optionalDependencies', 'overrides']) {
    for (const name of Object.keys(pkg[field] ?? {})) if (FORBIDDEN_PKG.test(name)) found.push(`package.json ${field}.${name}`)
  }
  const lockFile = join(webRoot, 'package-lock.json')
  if (existsSync(lockFile)) {
    const lock = JSON.parse(readFileSync(lockFile, 'utf8'))
    for (const key of Object.keys(lock.packages ?? {})) {
      if (/(?:^|\/)node_modules\/(?:antd|@ant-design|@rc-component)(?:\/|$)/.test(key)) found.push(`package-lock.json ${key}`)
    }
  }
  return found.sort()
}

/** (c) web/src 下 CSS 与 ts/tsx、web/tests 下 ts/tsx 里的 .ant-* 类名，返回 `文件:行`。排除契约测试自身（夹具已拼接，但注释里要讲规则） */
export function scanAntClassNames() {
  const out = []
  const self = join(webRoot, 'tests', 'noAntdContract.test.ts')
  const files = [...walk(join(webRoot, 'src'), /\.(?:css|ts|tsx)$/), ...walk(join(webRoot, 'tests'), /\.(?:ts|tsx)$/)].filter((f) => f !== self)
  for (const f of files) {
    readFileSync(f, 'utf8')
      .split('\n')
      .forEach((line, i) => {
        if (ANT_CLASS_RE.test(line)) out.push(`${rel(f)}:${i + 1}`)
      })
  }
  return out.sort()
}

/** (d) 不得复活的名单文件 */
export function scanLegacyListFiles() {
  return ['legacy-antd-files.txt', 'legacy-antd-files.p0.txt'].map((n) => join(webRoot, n)).filter(existsSync).map(rel)
}

// (f) 裸模块导入 → 包名。只看行首的 import/export ... from 与 import 'x'，字符串夹具里的 from "x" 不算。
const STATIC_IMPORT = /^\s*(?:import\b[^'"\n]*?|export\b[^'"\n]*?|\})\s*from\s*['"]([^'"]+)['"]|^\s*import\s*['"]([^'"]+)['"]/gm
const DYNAMIC_IMPORT = /\bimport\(\s*['"]([^'"]+)['"]\s*\)/g
const NODE_BUILTINS = new Set(builtinModules)
function pkgName(spec) {
  const parts = spec.split('/')
  return spec.startsWith('@') ? parts.slice(0, 2).join('/') : parts[0]
}

/** (f) web/src、web/tests 里没在 package.json 声明的裸模块包名（dayjs 那类传递依赖） */
export function scanUndeclaredDependencies() {
  const pkg = JSON.parse(readFileSync(join(webRoot, 'package.json'), 'utf8'))
  const declared = new Set(['dependencies', 'devDependencies', 'peerDependencies', 'optionalDependencies'].flatMap((f) => Object.keys(pkg[f] ?? {})))
  const missing = new Map()
  for (const f of [...walk(join(webRoot, 'src'), CODE), ...walk(join(webRoot, 'tests'), CODE)]) {
    const text = readFileSync(f, 'utf8')
    for (const re of [STATIC_IMPORT, DYNAMIC_IMPORT]) {
      re.lastIndex = 0
      for (const m of text.matchAll(re)) {
        const spec = m[1] ?? m[2]
        if (!spec || !/^[@\w][\w.@/-]*$/.test(spec) || spec.startsWith('.') || spec.startsWith('/') || spec.startsWith('@/') || spec.startsWith('node:') || spec.startsWith('virtual:')) continue
        const name = pkgName(spec)
        if (NODE_BUILTINS.has(name) || declared.has(name)) continue
        if (!missing.has(name)) missing.set(name, new Set())
        missing.get(name).add(rel(f))
      }
    }
  }
  return [...missing].map(([name, files]) => `${name} <- ${[...files].sort().join(', ')}`).sort()
}

const isMain = process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]
if (isMain) {
  const report = {
    'imports (a)': scanAntdImporters(),
    'dependencies (b)': scanAntdDependencies(),
    'class names (c)': scanAntClassNames(),
    'legacy list files (d)': scanLegacyListFiles(),
    'undeclared packages (f)': scanUndeclaredDependencies(),
  }
  let bad = 0
  for (const [k, v] of Object.entries(report)) {
    if (v.length) console.log(`${k}: ${v.length}\n  ${v.join('\n  ')}`)
    bad += v.length
  }
  process.exit(bad ? 1 : 0)
}
