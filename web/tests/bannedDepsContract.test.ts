import test from 'node:test'
import assert from 'node:assert/strict'
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'

const webRoot = new URL('..', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')

const BANNED_DEP_PATTERNS: Array<{ label: string; test: (name: string) => boolean }> = [
  { label: '@radix-ui/*', test: (n) => n.startsWith('@radix-ui/') },
  { label: '@base-ui-components/*', test: (n) => n.startsWith('@base-ui-components/') },
  { label: 'three', test: (n) => n === 'three' || n.startsWith('@three/') || n.startsWith('@types/three') },
  { label: 'gsap', test: (n) => n === 'gsap' || n.startsWith('gsap/') },
  { label: '@tsparticles/*', test: (n) => n.startsWith('@tsparticles/') || n === 'tsparticles' },
  { label: '@hugeicons/*', test: (n) => n.startsWith('@hugeicons/') },
  { label: '@tabler/*', test: (n) => n.startsWith('@tabler/') },
  { label: 'noto-sans-sc', test: (n) => n.includes('noto-sans-sc') },
]

// Non-Radix banned packages must not appear even transitively in package-lock.json.
// @radix-ui/* currently exists solely as transitive deps of pre-existing @assistant-ui/react & cmdk
// (never as a direct dependency and never imported anywhere in web/src/**).
const TRANSITIVE_BANNED_PATTERNS = BANNED_DEP_PATTERNS.filter((r) => r.label !== '@radix-ui/*')

const BANNED_IMPORT_RE =
  /(?:from\s+['"]|import\s*\(\s*['"]|require\s*\(\s*['"])(@radix-ui\/|@base-ui-components\/|three(?:\/|['"])|gsap(?:\/|['"])|@tsparticles\/|tsparticles['"]|@hugeicons\/|@tabler\/|@fontsource(?:-variable)?\/noto-sans-sc)/g

function walkSourceFiles(dir: string): string[] {
  if (!existsSync(dir)) return []
  const out: string[] = []
  for (const entry of readdirSync(dir)) {
    const full = join(dir, entry)
    const st = statSync(full)
    if (st.isDirectory()) out.push(...walkSourceFiles(full))
    else if (/\.(ts|tsx|js|jsx|mjs|css)$/.test(entry)) out.push(full)
  }
  return out
}

test('web/package.json contains zero banned dependencies', () => {
  const pkg = JSON.parse(readFileSync(join(webRoot, 'package.json'), 'utf8')) as {
    dependencies?: Record<string, string>
    devDependencies?: Record<string, string>
    optionalDependencies?: Record<string, string>
  }
  const allDeps = [
    ...Object.keys(pkg.dependencies ?? {}),
    ...Object.keys(pkg.devDependencies ?? {}),
    ...Object.keys(pkg.optionalDependencies ?? {}),
  ]
  const offenders: string[] = []
  for (const dep of allDeps) {
    for (const rule of BANNED_DEP_PATTERNS) {
      if (rule.test(dep)) offenders.push(`${dep} (banned: ${rule.label})`)
    }
  }
  assert.deepEqual(offenders, [], `Banned dependencies found in web/package.json:\n${offenders.join('\n')}`)
})

test('web/package-lock.json contains zero banned direct or non-Radix transitive packages', () => {
  const lockPath = join(webRoot, 'package-lock.json')
  if (!existsSync(lockPath)) return
  const lock = JSON.parse(readFileSync(lockPath, 'utf8')) as {
    packages?: Record<string, { dependencies?: Record<string, string>; devDependencies?: Record<string, string> }>
  }
  const rootPkg = lock.packages?.['']
  const rootDeps = [
    ...Object.keys(rootPkg?.dependencies ?? {}),
    ...Object.keys(rootPkg?.devDependencies ?? {}),
  ]
  const offenders: string[] = []
  for (const dep of rootDeps) {
    for (const rule of BANNED_DEP_PATTERNS) {
      if (rule.test(dep)) offenders.push(`root:${dep} (banned: ${rule.label})`)
    }
  }
  for (const pkgPath of Object.keys(lock.packages ?? {})) {
    const m = /node_modules\/((?:@[^/]+\/)?[^/]+)$/.exec(pkgPath)
    if (!m) continue
    const pkgName = m[1]
    for (const rule of TRANSITIVE_BANNED_PATTERNS) {
      if (rule.test(pkgName)) offenders.push(`${pkgPath} (banned: ${rule.label})`)
    }
  }
  assert.deepEqual(offenders, [], `Banned packages resolved in web/package-lock.json:\n${offenders.join('\n')}`)
})

test('web/src/** contains zero imports of banned packages', () => {
  const offenders: string[] = []
  for (const file of walkSourceFiles(join(webRoot, 'src'))) {
    const src = readFileSync(file, 'utf8')
    BANNED_IMPORT_RE.lastIndex = 0
    const match = BANNED_IMPORT_RE.exec(src)
    if (match) offenders.push(`${file}: ${match[0]}`)
  }
  assert.deepEqual(offenders, [], `Banned imports found in web/src:\n${offenders.join('\n')}`)
})
