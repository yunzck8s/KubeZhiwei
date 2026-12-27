// FIX-INT：iam/NamespaceInput 改用 components/ui/auto-complete 后，提交时机与迁移前一致。
// 先在旧实现（在文件内组合 Base UI Combobox）上跑绿，再换成原语复跑，两次都绿才算等价。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { useState } from 'react'
import { act, cleanupDom, click, flush, key, mount, q, qa } from './harness.tsx'
import { ReadonlyContext } from '../../src/components/ui/readonly-context.ts'
import { NamespaceInput } from '../../src/views/iam/NamespaceInput.tsx'

afterEach(() => cleanupDom())

function typeInto(el: HTMLInputElement, text: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  setter.call(el, text)
  el.dispatchEvent(new Event('input', { bubbles: true }))
}
const input = () => q('input[data-slot="input-group-control"]') as HTMLInputElement
const itemTexts = () => qa('[data-slot="combobox-item"]').map((e) => e.textContent)
/** happy-dom 里敲字不会自动展开弹层，按 ArrowDown 展开 */
async function openPopup() {
  await key(input(), 'ArrowDown')
  await flush(20)
}

function NsHarness({ log, options = ['prod', 'Staging', 'kube-system'], disabled }: { log: string[]; options?: string[]; disabled?: boolean }) {
  const [v, setV] = useState('')
  return (
    <NamespaceInput
      ariaLabel="目标命名空间 1"
      value={v}
      options={options}
      disabled={disabled}
      onChange={(x) => {
        log.push(`change:${x}`)
        setV(x)
      }}
      onFocus={() => log.push('focus')}
    />
  )
}

test('NamespaceInput：aria-label；每敲一字回写；聚焦通知外层', async () => {
  const log: string[] = []
  await mount(<NsHarness log={log} />)
  assert.equal(input().getAttribute('aria-label'), '目标命名空间 1')
  await act(async () => input().dispatchEvent(new FocusEvent('focus')))
  await act(async () => input().focus())
  assert.ok(log.includes('focus'), `聚焦应通知外层，实际 ${JSON.stringify(log)}`)
  log.length = 0
  await act(async () => typeInto(input(), 'p'))
  await act(async () => typeInto(input(), 'pr'))
  assert.deepEqual(log, ['change:p', 'change:pr'])
})

test('NamespaceInput：候选按 trim、大小写不敏感的「包含」过滤；点候选回写候选值', async () => {
  const log: string[] = []
  await mount(<NsHarness log={log} />)
  await act(async () => typeInto(input(), ' STAG '))
  await openPopup()
  assert.deepEqual(itemTexts(), ['Staging'])
  log.length = 0
  await click(q('[data-slot="combobox-item"]'))
  assert.equal(log[log.length - 1], 'change:Staging')
  assert.equal(input().value, 'Staging')
})

test('NamespaceInput：点输入框就展开候选（openOnInputClick，happy-dom 里有没有这个属性点击都会展开，只能锁源码）', async () => {
  const src = readFileSync(new URL('../../src/views/iam/NamespaceInput.tsx', import.meta.url), 'utf8')
  assert.match(src, /^\s*openOnInputClick\s*$/m)
})

test('NamespaceInput：无匹配时没有候选；disabled 时输入框不可编辑', async () => {
  await mount(<NsHarness log={[]} />)
  await act(async () => typeInto(input(), 'zzz'))
  await openPopup()
  assert.deepEqual(itemTexts(), [])
  cleanupDom()
  await mount(<NsHarness log={[]} disabled />)
  assert.equal(input().disabled, true)
})

// 换成原语后新增的行为（旧实现不读 ReadonlyContext）：ReadonlyDisabled 子树内一律禁用。
test('NamespaceInput：只读上下文下输入框不可编辑（原语统一兜底）', async () => {
  await mount(
    <ReadonlyContext.Provider value>
      <NsHarness log={[]} />
    </ReadonlyContext.Provider>,
  )
  assert.equal(input().disabled, true)
})
