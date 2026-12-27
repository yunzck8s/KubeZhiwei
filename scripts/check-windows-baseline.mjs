#!/usr/bin/env node
// 没有 bash 的 Windows 开发机专用：跑 scripts/tests/*.test.mjs，把失败的测试逐条与 scripts/tests/windows-baseline.txt 比对。
//   node scripts/check-windows-baseline.mjs           差集为空且退出码 0 = 与基线逐条相同；否则打印差集并退出 1
//   node scripts/check-windows-baseline.mjs --print   只打印本机失败集（基线文件的格式），用来生成 / 更新基线
//   --dir <目录> --baseline <文件>                    换成别的测试目录与基线文件（测试里用夹具 spawn 本脚本；失败测试的路径相对 --dir 给出）
// 有 bash 的环境（CI、Linux、装了 Git Bash 的机器）不要用它：直接跑 scripts/check.ps1，必须全绿。
// 基线文件一行一个失败测试，格式「<相对仓库根的测试文件>\t<测试名>」；空行与 # 开头的行是注释。
import { readFileSync } from 'node:fs'
import { readdir } from 'node:fs/promises'
import { dirname, join, relative, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { run } from 'node:test'

const root = join(dirname(fileURLToPath(import.meta.url)), '..')
const argOf = (name) => {
  const i = process.argv.indexOf(name)
  return i >= 0 ? process.argv[i + 1] : undefined
}
const customDir = argOf('--dir')
const TESTS_DIR = customDir ? resolve(customDir) : join(root, 'scripts', 'tests')
// 默认时路径相对仓库根（基线文件的格式）；传了 --dir 时相对该目录
const NAME_BASE = customDir ? TESTS_DIR : root
const BASELINE = argOf('--baseline') ? resolve(argOf('--baseline')) : join(root, 'scripts', 'tests', 'windows-baseline.txt')

export const parseBaseline = (text) =>
  new Set(text.split(/\r?\n/).map((l) => l.trimEnd()).filter((l) => l && !l.startsWith('#')))

/** 逐条比对：`added` 是基线里没有的失败，`removed` 是基线里有、这次却没失败的 */
export function diffFailures(failed, baseline) {
  const now = new Set(failed)
  return { added: [...now].filter((x) => !baseline.has(x)).sort(), removed: [...baseline].filter((x) => !now.has(x)).sort() }
}

// 只记叶子测试：父测试 / 套件因子测试失败而失败时 failureType 是 subtestsFailed，不重复记
async function collectFailures() {
  const dir = TESTS_DIR
  const files = (await readdir(dir)).filter((f) => f.endsWith('.test.mjs')).map((f) => join(dir, f))
  const failed = []
  for await (const ev of run({ files })) {
    if (ev.type !== 'test:fail' || ev.data.details?.error?.failureType === 'subtestsFailed') continue
    failed.push(`${relative(NAME_BASE, ev.data.file).split('\\').join('/')}\t${ev.data.name}`)
  }
  return failed
}

const isMain = process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]
if (isMain) {
  const failed = await collectFailures()
  if (process.argv.includes('--print')) {
    console.log([...new Set(failed)].sort().join('\n'))
  } else {
    const { added, removed } = diffFailures(failed, parseBaseline(readFileSync(BASELINE, 'utf8')))
    for (const t of added) console.log(`新增失败（不在基线）: ${t}`)
    for (const t of removed) console.log(`基线里有、这次没失败: ${t}`)
    if (removed.length > 0 && added.length === 0) console.log('基线里的测试已通过：这台机器多半已有 bash，直接跑 scripts/check.ps1 要求全绿，并从基线文件里删掉这些行。')
    process.exit(added.length + removed.length > 0 ? 1 : 0)
  }
}
