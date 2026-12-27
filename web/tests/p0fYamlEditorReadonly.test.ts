// R4-P0f F：YamlEditor 在被 <ReadonlyDisabled> 锁住的子树里也是只读（Monaco 不读 antd 的 DisabledContext），只能读源码断言。
import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const root = new URL('..', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
const read = (p: string) => readFileSync(`${root}/${p}`, 'utf8')

test('P0f-F: YamlEditor is read-only when readOnly, the account is read-only, or the subtree is locked by ReadonlyContext', () => {
  const src = read('src/components/YamlEditor.tsx')
  assert.match(src, /import \{ useReadonly \} from '\.\/ui\/readonly-context'/)
  assert.match(src, /const scopedReadonly = useReadonly\(\)/)
  assert.match(src, /const locked = readOnly \|\| isReadonly\(\) \|\| scopedReadonly/)
  assert.match(src, /readOnly: locked,/, 'Monaco option uses the merged flag')
  assert.match(src, /label: locked \? '源码视图' : '编辑'/, 'the segmented label follows the same flag')
  assert.doesNotMatch(src, /readOnly: readOnly \|\| isReadonly\(\)/, 'no second, narrower read-only expression')
})
