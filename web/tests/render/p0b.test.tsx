import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { z } from 'zod'
import { act, cleanupDom, click, flush, key, mount, q, qa } from './harness.tsx'
import { Combobox } from '../../src/components/ui/combobox.tsx'
import { Form, FormField, useZodForm } from '../../src/components/ui/form.tsx'
import { Input } from '../../src/components/ui/input.tsx'
import { Select } from '../../src/components/ui/select.tsx'
import { ProgressBar } from '../../src/components/ui/index.tsx'
import { RowActions, ResourceToolbar, type RowAction } from '../../src/components/list.tsx'
import { ConfirmationDialog } from '../../src/components/cds/ConfirmationDialog.tsx'

// R4-P0b：R3b 审查 J-3 / J-4 / J-5 / J-7 / J-12 / J-13 / J-16、M-3 的 IME 用例。

afterEach(() => cleanupDom())

const NS = [
  { value: 'default', label: 'default' },
  { value: 'kube-system', label: 'kube-system' },
]

function typeInto(el: HTMLInputElement, text: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, text)
  el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertText', data: text.slice(-1) }))
}
async function press(el: Element, k: string, init: KeyboardEventInit & { keyCode?: number } = {}): Promise<KeyboardEvent> {
  const ev = new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, ...init })
  if (init.keyCode !== undefined) Object.defineProperty(ev, 'keyCode', { value: init.keyCode })
  await act(async () => {
    el.dispatchEvent(ev)
  })
  await flush(10)
  return ev
}

// ───────── M-3：IME 回车由 <Form> 的捕获拦截挡住（普通 Input，不经 Combobox 的 blockEnterSubmit） ─────────
test('M-3: <Form> blocks Enter while an IME is composing on a plain Input, and lets a normal Enter through', async () => {
  const schema = z.object({ name: z.string() })
  function H() {
    const form = useZodForm(schema, { defaultValues: { name: '' }, mode: 'onSubmit' })
    return (
      <Form form={form} onSubmit={() => {}}>
        <FormField<{ name: string }, 'name'> name="name" render={({ field }) => <Input aria-label="名称" {...field} />} />
      </Form>
    )
  }
  const m = await mount(<H />)
  await flush()
  const input = q('input[aria-label="名称"]')!
  const composing = await press(input, 'Enter', { keyCode: 229, isComposing: true })
  assert.equal(composing.defaultPrevented, true, 'composition-confirm Enter must not submit (only <Form> can have prevented it here)')
  const normal = await press(input, 'Enter', { keyCode: 13 })
  assert.equal(normal.defaultPrevented, false, 'a normal Enter on a plain Input is left to the browser (implicit submission)')
  m.unmount()
})

// ───────── J-7：Combobox ─────────
test('J-7: Enter on the clear button keeps its default action (only INPUT targets are blocked); the text input never submits', async () => {
  const m = await mount(<Combobox aria-label="命名空间" options={NS} defaultValue="default" allowClear />)
  await flush()
  const clear = q('[data-slot="combobox-clear"]')!
  assert.ok(clear, 'clear button rendered for a non-empty value')
  const ev = await press(clear, 'Enter', { keyCode: 13 })
  assert.equal(ev.defaultPrevented, false, 'button Enter default action (click) is preserved')
  const input = q('[data-slot="input-group-control"]')!
  const ev2 = await press(input, 'Enter', { keyCode: 13 })
  assert.equal(ev2.defaultPrevented, true, 'but the text input still never submits the form')
  m.unmount()
})

test('J-7: Esc on a closed Combobox keeps the selected value and lets the event reach an outer dialog (like antd Select)', async () => {
  const changes: Array<string | number | null> = []
  let docEsc = 0
  const onDoc = (e: KeyboardEvent) => {
    if (e.key === 'Escape') docEsc += 1
  }
  document.addEventListener('keydown', onDoc)
  const m = await mount(<Combobox aria-label="命名空间" options={NS} defaultValue="default" onValueChange={(x) => changes.push(x)} />)
  await flush()
  const input = q('[data-slot="input-group-control"]') as HTMLInputElement
  await act(async () => input.focus())
  assert.equal(input.getAttribute('aria-expanded'), 'false', 'popup is closed')
  await press(input, 'Escape')
  assert.deepEqual(changes, [], 'Esc does not clear the selection')
  assert.equal(input.value, 'default', 'nor the input text')
  assert.ok(docEsc >= 1, 'the event is not swallowed, an outer Dialog still gets its Esc')
  document.removeEventListener('keydown', onDoc)
  m.unmount()
})

// ───────── J-3：RowActions 菜单里的点击不落到所在行 ─────────
test('J-3: clicking the submenu trigger or the menu chrome does not bubble to the row onClick', async () => {
  const row: string[] = []
  const items: RowAction[] = [
    { key: 'detail', label: '详情', onClick: () => {} },
    { key: 'copy-group', label: '复制', children: [{ key: 'external', label: '复制名称', onClick: () => {} }] },
  ]
  const m = await mount(
    <div onClick={() => row.push('row')}>
      <RowActions items={items} />
    </div>,
  )
  await click(q('[aria-label="更多操作"]'))
  await flush(30)
  const sub = q('[data-slot="dropdown-menu-sub-trigger"]')
  assert.ok(sub, 'submenu trigger rendered')
  assert.match(sub.getAttribute('class') ?? '', /data-\[popup-open\]:bg-/, 'J-12: the open submenu trigger keeps a highlight')
  await click(sub)
  await flush(30)
  await click(q('[data-slot="dropdown-menu-content"]'))
  await flush(30)
  assert.equal(row.length, 0, 'portal events follow the React tree: the menu must stop them')
  m.unmount()
})

// ───────── P0c 审查应改 1：RowActions 本体不再套 1lh 容器，触发钮带 data-row-actions 供 DataTable 数据格收回行高 ─────────
test('RowActions renders the bare trigger (no 1lh clipping box) and marks it for DataTable cells', async () => {
  const m = await mount(
    <div id="host">
      <RowActions items={[{ key: 'detail', label: '详情', onClick: () => {} }]} />
    </div>,
  )
  const trigger = q('[aria-label="更多操作"]')
  assert.ok(trigger, 'trigger rendered')
  assert.equal(trigger.getAttribute('data-row-actions'), 'trigger')
  assert.ok((trigger.getAttribute('class') ?? '').split(/\s+/).includes('align-middle'), 'outside tables the trigger keeps vertical-align: middle')
  assert.equal(trigger.parentElement?.id, 'host', 'no wrapper box between the trigger and its container')
  assert.doesNotMatch(trigger.parentElement?.getAttribute('class') ?? '', /1lh/)
  m.unmount()
})

// ───────── J-4 / J-5：ConfirmationDialog 的 Esc ─────────
test('J-4: Esc while an IME is composing neither closes the dialog nor is swallowed', async () => {
  const calls: string[] = []
  let docEsc = 0
  const onDoc = (e: KeyboardEvent) => {
    if (e.key === 'Escape') docEsc += 1
  }
  document.addEventListener('keydown', onDoc)
  const m = await mount(<ConfirmationDialog open title="新建" onClose={() => calls.push('close')} onConfirm={() => {}} />)
  await flush(30)
  await key(document, 'Escape', { isComposing: true })
  await flush(20)
  assert.deepEqual(calls, [], 'composition-cancel Esc must not close the dialog')
  assert.ok(docEsc >= 1, 'and the input still receives it')
  document.removeEventListener('keydown', onDoc)
  m.unmount()
})

test('J-5: Esc on a busy dialog is swallowed (does not reach the Sheet / Drawer below) but does not close it', async () => {
  const calls: string[] = []
  let docEsc = 0
  const onDoc = (e: KeyboardEvent) => {
    if (e.key === 'Escape') docEsc += 1
  }
  document.addEventListener('keydown', onDoc)
  const m = await mount(<ConfirmationDialog open confirmLoading title="回滚" onClose={() => calls.push('close')} onConfirm={() => {}} />)
  await flush(30)
  await key(document, 'Escape')
  await flush(20)
  assert.deepEqual(calls, [], 'busy dialog does not close')
  assert.equal(docEsc, 0, 'the Esc is swallowed so the layer below stays open while the request is in flight')
  document.removeEventListener('keydown', onDoc)
  m.unmount()
})

// ───────── Y1（P0b 审查）：弹窗里的下拉开着时，Esc 先关下拉，再按一次才关弹窗 ─────────
test('Y1: Esc with an expanded Combobox inside ConfirmationDialog closes only the popup; a second Esc closes the dialog', async () => {
  const calls: string[] = []
  const m = await mount(
    <ConfirmationDialog open title="新建" onClose={() => calls.push('close')} onConfirm={() => {}}>
      <Combobox aria-label="命名空间" options={NS} />
    </ConfirmationDialog>,
  )
  await flush(30)
  const input = q('[data-slot="input-group-control"]') as HTMLInputElement
  await act(async () => input.focus())
  await press(input, 'ArrowDown')
  assert.equal(input.getAttribute('aria-expanded'), 'true', 'popup is open')
  await press(input, 'Escape')
  assert.deepEqual(calls, [], 'the first Esc must not close the dialog')
  assert.equal(input.getAttribute('aria-expanded'), 'false', 'it closes the popup (Base UI got the event)')
  assert.equal(document.activeElement, input, 'focus stays on the input after the popup closes')
  await press((document.activeElement as Element | null) ?? input, 'Escape')
  assert.deepEqual(calls, ['close'], 'the second Esc closes the dialog')
  m.unmount()
})

test('Y1: Esc inside an open Select popup (portal listbox) closes only the popup; a second Esc closes the dialog', async () => {
  const calls: string[] = []
  const m = await mount(
    <ConfirmationDialog open title="新建" onClose={() => calls.push('close')} onConfirm={() => {}}>
      <Select aria-label="选项" options={NS} />
    </ConfirmationDialog>,
  )
  await flush(30)
  const trigger = q('[data-slot="select-trigger"]') as HTMLElement
  await click(trigger)
  await flush(30)
  const list = q('[role="listbox"]')
  assert.ok(list, 'select popup is open')
  assert.equal(trigger.getAttribute('aria-expanded'), 'true')
  await press((document.activeElement as Element | null) ?? list!, 'Escape')
  assert.deepEqual(calls, [], 'the first Esc must not close the dialog')
  assert.equal(trigger.getAttribute('aria-expanded'), 'false', 'the select popup is closed (Base UI got the event)')
  assert.equal(document.activeElement, trigger, 'focus returns to the trigger after the popup closes')
  await press((document.activeElement as Element | null) ?? trigger, 'Escape')
  assert.deepEqual(calls, ['close'], 'the second Esc closes the dialog')
  m.unmount()
})

// ───────── J-16：ResourceToolbar 搜索框的输入法组词 ─────────
test('J-16: ResourceToolbar search reports once on compositionend, not on every composing keystroke', async () => {
  const seen: string[] = []
  function H() {
    const [s, setS] = useState('')
    return (
      <ResourceToolbar
        search={s}
        onSearchChange={(v) => {
          seen.push(v)
          setS(v)
        }}
      />
    )
  }
  const m = await mount(<H />)
  await flush()
  const input = q('input[aria-label="搜索名称…"]') as HTMLInputElement
  assert.ok(input, 'search input found')
  await act(async () => typeInto(input, 'a'))
  assert.deepEqual(seen, ['a'], 'plain typing reports each keystroke')
  await act(async () => input.dispatchEvent(new Event('compositionstart', { bubbles: true })))
  await act(async () => typeInto(input, 'an'))
  await act(async () => typeInto(input, 'ang'))
  assert.deepEqual(seen, ['a'], 'nothing is reported while composing')
  assert.equal(input.value, 'ang', 'but the box keeps showing the draft')
  await act(async () => {
    typeInto(input, '安')
    input.dispatchEvent(new Event('compositionend', { bubbles: true }))
  })
  await flush()
  assert.deepEqual(seen, ['a', '安'], 'the final text is reported once')
  assert.equal(input.value, '安')
  m.unmount()
})

// ───────── J-13：ProgressBar ─────────
test('J-13: ProgressBar has an accessible name, treats NaN as 0, keeps round ends when scaled', async () => {
  const m = await mount(
    <div>
      <ProgressBar pct={Number.NaN} />
      <ProgressBar pct={5} height={8} aria-label="CPU 使用率" />
    </div>,
  )
  await flush()
  const bars = qa('[role="progressbar"]')
  assert.equal(bars[0].getAttribute('aria-label'), '进度', 'default name')
  assert.equal(bars[0].getAttribute('aria-valuenow'), '0', 'NaN -> 0')
  assert.equal(bars[1].getAttribute('aria-label'), 'CPU 使用率')
  const ind = bars[1].querySelector('[style*="scaleX"]') as HTMLElement
  assert.match(ind.getAttribute('style') ?? '', /scaleX\(0\.05\)/)
  // 圆角数值见 tests/progressBarModel.test.ts（happy-dom 的 CSS 解析器不认「a / b」写法的 border-radius，这里看不到）
  assert.match(ind.getAttribute('class') ?? '', /motion-reduce:transition-none/)
  m.unmount()
})
