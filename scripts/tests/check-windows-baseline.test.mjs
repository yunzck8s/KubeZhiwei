import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { spawnSync } from 'node:child_process'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { diffFailures, parseBaseline } from '../check-windows-baseline.mjs'

test('windows baseline: comments and blank lines are skipped, entries are kept verbatim', () => {
  const base = parseBaseline('# note\n\na.test.mjs\tcase 1\r\nb.test.mjs\tcase 2\n')
  assert.deepEqual([...base], ['a.test.mjs\tcase 1', 'b.test.mjs\tcase 2'])
})

test('windows baseline: a new failure and a fixed baseline entry are both reported', () => {
  const base = parseBaseline('a.test.mjs\tcase 1\nb.test.mjs\tcase 2\n')
  assert.deepEqual(diffFailures(['a.test.mjs\tcase 1', 'c.test.mjs\tcase 3'], base), {
    added: ['c.test.mjs\tcase 3'],
    removed: ['b.test.mjs\tcase 2'],
  })
  assert.deepEqual(diffFailures(['a.test.mjs\tcase 1', 'b.test.mjs\tcase 2'], base), { added: [], removed: [] })
})

// P0d A-2：下面这 1 行是 Windows 基线钉死的清单。提交的 windows-baseline.txt 只能是它的子集（只删不加、不换行），见下面两条测试。
const PINNED_BASELINE = [
  "scripts/tests/change-scope.test.mjs\tcollects committed (--base), staged, unstaged, and untracked paths with Chinese filenames",
]

test('windows baseline: the committed file has at most 1 tab-separated entry (entries are only ever deleted, never added)', () => {
  const base = parseBaseline(readFileSync(new URL('./windows-baseline.txt', import.meta.url), 'utf8'))
  assert.ok(base.size <= 1, `baseline grew to ${base.size}`)
  for (const line of base) assert.match(line, /^scripts\/tests\/[\w-]+\.test\.mjs\t\S/)
})

test('windows baseline: every committed entry is one of the pinned lines (replacing a line keeps the size but fails here; deleting one is fine)', () => {
  const base = parseBaseline(readFileSync(new URL('./windows-baseline.txt', import.meta.url), 'utf8'))
  assert.equal(new Set(PINNED_BASELINE).size, 1, 'the pinned list itself has 1 distinct line')
  const replaced = [...base].filter((line) => !PINNED_BASELINE.includes(line))
  assert.deepEqual(replaced, [], 'baseline entries that are not in the pinned list (a replaced or added line)')
})

// ───────── P0d：spawn CLI，用夹具目录钉住退出码 ─────────
const CLI = fileURLToPath(new URL('../check-windows-baseline.mjs', import.meta.url))
const PASS = "import test from 'node:test'\ntest('fine', () => {})\n"
const FAIL = "import test from 'node:test'\ntest('boom', () => { throw new Error('x') })\n"

/** 建一个夹具目录（测试文件）与基线文件，spawn CLI，返回 { status, stdout } */
function runCli(files, baselineLines) {
  const dir = mkdtempSync(join(tmpdir(), 'win-baseline-'))
  try {
    for (const [name, text] of Object.entries(files)) writeFileSync(join(dir, name), text)
    const baseline = join(dir, 'baseline.txt')
    writeFileSync(baseline, ['# fixture', ...baselineLines].join('\n') + '\n')
    // node --test 给子进程设了 NODE_TEST_CONTEXT：不去掉的话 CLI 里的 run() 会当成嵌套在测试里，收不到夹具测试的结果
    const env = { ...process.env }
    delete env.NODE_TEST_CONTEXT
    const r = spawnSync(process.execPath, [CLI, '--dir', dir, '--baseline', baseline], { encoding: 'utf8', env })
    return { status: r.status, stdout: r.stdout }
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
}

test('windows baseline CLI: the same failure set as the baseline exits 0 and prints nothing', () => {
  const r = runCli({ 'ok.test.mjs': PASS, 'bad.test.mjs': FAIL }, ['bad.test.mjs\tboom'])
  assert.equal(r.status, 0, r.stdout)
  assert.equal(r.stdout, '')
})

test('windows baseline CLI: a failure that is not in the baseline exits 1 and is named', () => {
  const r = runCli({ 'ok.test.mjs': PASS, 'bad.test.mjs': FAIL }, [])
  assert.equal(r.status, 1)
  assert.match(r.stdout, /新增失败（不在基线）: bad\.test\.mjs\tboom/)
})

test('windows baseline CLI: a baseline entry that no longer fails exits 1 and says so', () => {
  const r = runCli({ 'ok.test.mjs': PASS }, ['bad.test.mjs\tboom'])
  assert.equal(r.status, 1)
  assert.match(r.stdout, /基线里有、这次没失败: bad\.test\.mjs\tboom/)
})

test('windows baseline CLI: a test file that throws on load counts as a new failure; a skipped test does not', () => {
  const thrown = runCli({ 'ok.test.mjs': PASS, 'load.test.mjs': "throw new Error('cannot load')\n" }, [])
  assert.equal(thrown.status, 1, thrown.stdout)
  const skipped = runCli({ 'skip.test.mjs': "import test from 'node:test'\ntest('later', { skip: true }, () => { throw new Error('never runs') })\n" }, [])
  assert.equal(skipped.status, 0, skipped.stdout)
})

test('windows baseline CLI: only leaf tests are recorded (a suite failing because of its child is not a second entry)', () => {
  const suite = "import { describe, it } from 'node:test'\ndescribe('group', () => { it('inner', () => { throw new Error('x') }) })\n"
  const r = runCli({ 'suite.test.mjs': suite }, ['suite.test.mjs\tinner'])
  assert.equal(r.status, 0, r.stdout)
})