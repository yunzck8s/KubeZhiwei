import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, cleanupDom, flush, mount, q } from './harness.tsx'
import { NameCombobox } from '../../src/components/stability.tsx'

afterEach(() => cleanupDom())

function setInput(el: HTMLInputElement, text: string, inputType: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  setter.call(el, text)
  el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType, data: null }))
}

// R4-WL-M1 Y1：输入框删空时 Base UI 会回传 null；旧版 Select showSearch 没有 allowClear，删空不改已选目标。
// 宿主用「选中值 || 第一个 Pod」派生目标，onChange('') 会让目标悄悄变回第 1 项。
test('Y1 NameCombobox: emptying the search text does not call onChange (selection stays), picking an option does', async () => {
  const calls: string[] = []
  const m = await mount(<NameCombobox names={['pod-a', 'pod-b', 'pod-c']} value="pod-b" onChange={(v) => calls.push(v)} label="Pod" />)
  await flush()
  const input = q('[data-slot="input-group-control"]') as HTMLInputElement
  assert.ok(input, 'combobox input rendered')
  assert.equal(input.value, 'pod-b', 'shows the selected name')

  await act(async () => {
    setInput(input, '', 'deleteContentBackward')
  })
  await flush(20)
  assert.deepEqual(calls, [], 'emptying the input must not report a selection change')

  await act(async () => {
    setInput(input, 'pod-c', 'insertText')
  })
  await flush(20)
  const option = [...document.querySelectorAll('[role="option"]')].find((el) => el.textContent === 'pod-c')
  assert.ok(option, 'filtered option rendered')
  await act(async () => {
    ;(option as HTMLElement).click()
  })
  await flush(20)
  assert.deepEqual(calls, ['pod-c'], 'selecting an option still reports it')
  m.unmount()
})
