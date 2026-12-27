import test from 'node:test'
import assert from 'node:assert/strict'
import { ESLint } from 'eslint'
// @ts-expect-error 纯 .mjs 工具脚本，无类型声明
import * as noAntd from '../../scripts/no-antd.mjs'

// DESIGN.md §4.2 N1（R5 之后）：全仓禁止 antd 家族，没有名单、没有路径豁免。
// 本文件的夹具一律用字符串拼接，扫描器扫不到自己，不需要任何豁免。

const webRoot = new URL('..', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
const ANTD = 'an' + 'td'
const ICONS = '@ant-' + 'design/icons'
const RC = '@rc-' + 'component/table'

test('N1(a): no file under web/, scripts/, agent-sidecar/ imports antd / @ant-design/* / @rc-component/* / rc-*', () => {
  const found = noAntd.scanAntdImporters() as string[]
  assert.deepEqual(found, [], `antd family is banned repo-wide (use components/ui + lucide-react): ${found.join(', ')}`)
})

test('N1(b): package.json and package-lock.json carry no antd family package', () => {
  const found = noAntd.scanAntdDependencies() as string[]
  assert.deepEqual(found, [], `remove from package.json / regenerate the lock: ${found.join(', ')}`)
})

test('N1(c): web/src css and ts/tsx, plus web/tests ts/tsx (except this file), contain no .ant-* class name (ratchet is flat zero)', () => {
  const found = noAntd.scanAntClassNames() as string[]
  assert.deepEqual(found, [], `dead antd selectors / class strings: ${found.join(', ')}`)
})

test('N1(d): the legacy list files are gone and must not come back', () => {
  const found = noAntd.scanLegacyListFiles() as string[]
  assert.deepEqual(found, [], `never recreate an exemption list: ${found.join(', ')}`)
})

test('N1(e) counter-example: ESLint rejects every antd family import in src/views, src/components and tests', async () => {
  const eslint = new ESLint({ cwd: webRoot })
  const paths = ['src/views/__probe__.tsx', 'src/components/__probe__.tsx', 'tests/__probe__.ts']
  const specs = [ANTD, ICONS, `${ANTD}/es/table`, RC]
  for (const p of paths) {
    for (const spec of specs) {
      const [r] = await eslint.lintText(`import { A } from '${spec}'\nexport const x = A\n`, { filePath: `${webRoot}${p}` })
      assert.ok(r.messages.some((m) => m.ruleId === 'no-restricted-imports'), `${spec} must be rejected in ${p}`)
    }
  }
})

test('N1 scanner fixtures: the regexes catch what they should and nothing else', () => {
  const re = noAntd.ANTD_IMPORT_RE as RegExp
  for (const hit of [
    `import { A } from '${ANTD}'`,
    `import '${ANTD}/dist/reset.css'`,
    `const m = await import('${ICONS}')`,
    `const m = require('${RC}')`,
    `export { A } from "${ANTD}/es/table"`,
  ]) assert.ok(re.test(hit), `must match: ${hit}`)
  for (const miss of [`import { A } from 'react'`, `const s = '${ANTD}'`, `import { A } from 'dayjs'`]) assert.ok(!re.test(miss), `must not match: ${miss}`)
  const cls = noAntd.ANT_CLASS_RE as RegExp
  for (const hit of ['.ant-' + 'btn { color: red }', 'className="ant-' + 'table"', "querySelector('.ant-" + "select-item')"]) assert.ok(cls.test(hit), `must match: ${hit}`)
  for (const miss of ['important-foo', 'assistant-bar', '@ant-' + 'design/icons', 'ant']) assert.ok(!cls.test(miss), `must not match: ${miss}`)
})

test('N1(f): every bare module imported by web/src and web/tests is declared in package.json (no hidden transitive deps)', () => {
  const found = noAntd.scanUndeclaredDependencies() as string[]
  assert.deepEqual(found, [], `declare these in web/package.json before removing whatever dragged them in: ${found.join('; ')}`)
})
