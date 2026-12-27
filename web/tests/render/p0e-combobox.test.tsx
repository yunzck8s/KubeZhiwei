// R4-P0e A 组：Combobox 回车两种模式（allowCreate 建原文 / 非 allowCreate 选首个匹配项）、多选 size、下拉最大宽。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { act, cleanupDom, flush, mount, q } from './harness.tsx'
import { Combobox } from '../../src/components/ui/combobox.tsx'

afterEach(() => cleanupDom())

const OPTS = [
  { value: 'registry-aliyun', label: 'registry-aliyun' },
  { value: 'registry-harbor', label: 'registry-harbor' },
  { value: 'prod', label: 'prod' },
]

function typeInto(el: HTMLInputElement, text: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, text)
  el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertText', data: text.slice(-1) }))
}

async function press(el: Element, k: string) {
  await act(async () => {
    el.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true }))
  })
  await flush(10)
}

async function typeInChips(text: string): Promise<HTMLInputElement> {
  const input = q('[data-slot="combobox-chip-input"]') as HTMLInputElement
  await act(async () => {
    input.focus()
    typeInto(input, text)
  })
  await flush(30)
  return input
}

function mountMulti(calls: string[][], allowCreate: boolean, size?: 'sm' | 'md' | 'lg') {
  function H() {
    const [v, setV] = useState<string[]>([])
    return (
      <Combobox
        multiple
        aria-label="多选"
        size={size}
        allowCreate={allowCreate}
        options={OPTS}
        value={v}
        onValueChange={(x) => {
          calls.push(x as string[])
          setV(x as string[])
        }}
      />
    )
  }
  return mount(<H />)
}

test('P0e-1a: allowCreate - Enter without arrow keys creates the typed text, not the first match', async () => {
  const calls: string[][] = []
  const m = await mountMulti(calls, true)
  await flush()
  const input = await typeInChips('regis')
  await press(input, 'Enter')
  assert.deepEqual(calls, [['regis']], 'creates `regis`, does not pick registry-aliyun')
  m.unmount()
})

test('P0e-1b: allowCreate - after ArrowDown, Enter picks the highlighted option', async () => {
  const calls: string[][] = []
  const m = await mountMulti(calls, true)
  await flush()
  const input = await typeInChips('regis')
  await press(input, 'ArrowDown')
  await press(input, 'Enter')
  assert.equal(calls.length, 1, 'one call')
  assert.match(calls[0][0], /^registry-/, 'picks an existing option instead of creating `regis`')
  m.unmount()
})

test('P0e-1c: allowCreate - typing text equal to an existing option and pressing Enter selects it once; new typing resets the arrow state', async () => {
  const calls: string[][] = []
  const m = await mountMulti(calls, true)
  await flush()
  let input = await typeInChips('prod')
  await press(input, 'Enter')
  assert.deepEqual(calls, [['prod']])
  // 上一轮用过方向键之后再输入新文字：回到「建原文」
  input = await typeInChips('regis')
  await press(input, 'ArrowDown')
  input = await typeInChips('reg')
  await press(input, 'Enter')
  assert.deepEqual(calls.at(-1), ['prod', 'reg'])
  m.unmount()
})

test('P0e-1e: allowCreate - typing an option label exactly and pressing Enter yields that option\'s value, not the label text', async () => {
  const calls: string[][] = []
  function H() {
    const [v, setV] = useState<string[]>([])
    return (
      <Combobox
        multiple
        allowCreate
        aria-label="多选"
        options={[{ value: 'cn-hz', label: '杭州' }]}
        value={v}
        onValueChange={(x) => {
          calls.push(x as string[])
          setV(x as string[])
        }}
      />
    )
  }
  const m = await mount(<H />)
  await flush()
  const input = await typeInChips('杭州')
  await press(input, 'Enter')
  assert.deepEqual(calls, [['cn-hz']])
  m.unmount()
})

test('P0e-1d: not allowCreate - Enter picks the first match (multi and single)', async () => {
  const calls: string[][] = []
  const m = await mountMulti(calls, false)
  await flush()
  const input = await typeInChips('regis')
  await press(input, 'Enter')
  assert.deepEqual(calls, [['registry-aliyun']])
  m.unmount()
  cleanupDom()

  const single: Array<string | number | null> = []
  const s = await mount(<Combobox aria-label="单选" options={OPTS} onValueChange={(v) => single.push(v)} />)
  const sIn = q('[data-slot="input-group-control"]') as HTMLInputElement
  await act(async () => {
    sIn.focus()
    typeInto(sIn, 'harb')
  })
  await flush(30)
  await press(sIn, 'Enter')
  assert.deepEqual(single, ['registry-harbor'])
  s.unmount()
})

test('P0e-2: multi Combobox honours size (sm: 28px shell + 20px tags/input; md default unchanged)', async () => {
  let m = await mountMulti([], false, 'sm')
  await flush()
  let chips = q('[data-slot="combobox-chips"]') as HTMLElement
  assert.ok(chips.className.includes('min-h-[var(--cds-h-control--sm)]'), chips.className)
  assert.ok(!chips.className.includes('min-h-[var(--cds-h-control)]'))
  assert.ok((q('[data-slot="combobox-chip-input"]') as HTMLElement).className.includes('h-[var(--cds-h-control-xxs)]'))
  m.unmount()
  cleanupDom()

  m = await mountMulti([], false)
  await flush()
  chips = q('[data-slot="combobox-chips"]') as HTMLElement
  assert.ok(chips.className.includes('min-h-[var(--cds-h-control)]'), chips.className)
  assert.ok((q('[data-slot="combobox-chip-input"]') as HTMLElement).className.includes('h-[var(--cds-h-control--xs)]'))
  m.unmount()
})

test('P0e-3: dropdown popup has a max width so long labels truncate instead of widening past the dialog', async () => {
  const long = 'x'.repeat(200)
  const m = await mount(<Combobox aria-label="长" options={[{ value: long, label: long }]} />)
  const input = q('[data-slot="input-group-control"]') as HTMLInputElement
  await act(async () => {
    input.focus()
    typeInto(input, 'x')
  })
  await flush(30)
  const popup = q('[data-slot="combobox-content"]') as HTMLElement
  assert.ok(popup, 'popup is open')
  assert.ok(popup.className.includes('max-w-[min(var(--available-width),max(var(--anchor-width),24rem))]'), popup.className)
  assert.ok((q('[data-slot="combobox-item"] span') as HTMLElement).className.includes('truncate'))
  m.unmount()
})
