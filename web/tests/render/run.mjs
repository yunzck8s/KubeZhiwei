// 渲染级测试启动器：用 tsx 加载 .tsx，并指定专用 tsconfig（跨平台设置环境变量）。
// 用法：node tests/render/run.mjs [额外的 node --test 参数 / 文件]
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'

const here = dirname(fileURLToPath(import.meta.url))
const args = process.argv.slice(2)
const files = args.length ? args : [join(here, '*.test.tsx').replace(/\\/g, '/')]
const r = spawnSync(process.execPath, ['--import', 'tsx', '--test', ...files], {
  stdio: 'inherit',
  env: { ...process.env, TSX_TSCONFIG_PATH: join(here, 'tsconfig.json') },
  cwd: join(here, '..', '..'),
})
process.exit(r.status ?? 1)
