import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { act, cleanupDom, click, flush, key, mount, q, qa } from './harness.tsx'

afterEach(() => cleanupDom())
import { Dialog, DialogContent, DialogTitle } from '../../src/components/ui/dialog.tsx'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '../../src/components/ui/dropdown-menu.tsx'
import { DataTable } from '../../src/components/ui/data-table.tsx'
import { Combobox } from '../../src/components/ui/combobox.tsx'
import { DateRangePicker } from '../../src/components/ui/date-range-picker.tsx'
import { ReadonlyContext } from '../../src/components/ui/readonly-context.ts'
import { Input } from '../../src/components/ui/input.tsx'
import { Textarea } from '../../src/components/ui/textarea.tsx'
import { NumberInput } from '../../src/components/ui/number-input.tsx'
import { Switch } from '../../src/components/ui/switch.tsx'
import { Checkbox } from '../../src/components/ui/checkbox.tsx'
import { Select } from '../../src/components/ui/select.tsx'
import { Form } from '../../src/components/ui/form.tsx'
import { useZodForm } from '../../src/components/ui/form.tsx'
import { z } from 'zod'
import type { DateRangeValue } from '../../src/components/ui/date-range-model.ts'

const isDisabled = (el: Element | null) =>
  Boolean(el && (el.hasAttribute('disabled') || el.getAttribute('aria-disabled') === 'true' || el.hasAttribute('data-disabled')))

// ───────── Dialog：遮罩半透明 + Esc 关闭 ─────────
test('Dialog: overlay is translucent (not raw --cds-overlay) and Escape closes it', async () => {
  const closed: boolean[] = []
  const m = await mount(
    <Dialog open onOpenChange={(o) => closed.push(o)}>
      <DialogContent>
        <DialogTitle>标题</DialogTitle>
        内容
      </DialogContent>
    </Dialog>,
  )
  await flush(20)
  const overlay = q('[data-slot="dialog-overlay"]')
  assert.ok(overlay, 'overlay must render')
  const cls = overlay!.getAttribute('class') ?? ''
  assert.match(cls, /color-mix/)
  assert.doesNotMatch(cls, /bg-\[var\(--cds-overlay\)\]/)
  assert.ok(q('[data-slot="dialog-content"]'))
  assert.equal(q('[data-slot="dialog-close"]')?.tagName, 'BUTTON', 'close × is a real button with a data-slot (base reset applies)')
  await key(document, 'Escape')
  await flush(20)
  assert.deepEqual(closed.at(-1), false, 'Escape must request close')
  m.unmount()
})

// ───────── DropdownMenu：只读默认锁定 ─────────
test('DropdownMenu: items are locked by default under ReadonlyContext; ignoreReadonly opts a non-write item out', async () => {
  const fired: string[] = []
  const m = await mount(
    <ReadonlyContext.Provider value>
      <DropdownMenu open>
        <DropdownMenuTrigger>菜单</DropdownMenuTrigger>
        <DropdownMenuContent>
          <DropdownMenuItem onClick={() => fired.push('delete')}>删除</DropdownMenuItem>
          <DropdownMenuItem ignoreReadonly onClick={() => fired.push('detail')}>详情</DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
    </ReadonlyContext.Provider>,
  )
  await flush(30)
  const items = qa('[data-slot="dropdown-menu-item"]')
  assert.equal(items.length, 2)
  assert.ok(isDisabled(items[0]), 'write item must be disabled by default in readonly')
  assert.ok(!isDisabled(items[1]), 'ignoreReadonly item stays enabled')
  m.unmount()
  // 非只读：两项都可用
  const m2 = await mount(
    <DropdownMenu open>
      <DropdownMenuTrigger>菜单</DropdownMenuTrigger>
      <DropdownMenuContent>
        <DropdownMenuItem>删除</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>,
  )
  await flush(30)
  assert.ok(!isDisabled(q('[data-slot="dropdown-menu-item"]')))
  m2.unmount()
})

// ───────── DataTable：全选跳过禁用行 ─────────
interface Row {
  id: string
  name: string
}
test('DataTable: select-all skips rows disabled by getCheckboxProps', async () => {
  const picked: string[][] = []
  const data: Row[] = [
    { id: 'r1', name: 'a' },
    { id: 'r2', name: 'b' },
    { id: 'r3', name: 'c' },
  ]
  function Harness() {
    const [keys, setKeys] = useState<string[]>([])
    return (
      <DataTable<Row>
        rowKey="id"
        data={data}
        columns={[{ key: 'name', title: '名称', dataIndex: 'name' }]}
        pagination={false}
        rowSelection={{
          selectedRowKeys: keys,
          onChange: (k) => {
            picked.push(k)
            setKeys(k)
          },
          getCheckboxProps: (r) => ({ disabled: r.id === 'r2' }),
        }}
      />
    )
  }
  const m = await mount(<Harness />)
  await flush()
  await click(q('[aria-label="全选当前页"]'))
  await flush()
  assert.deepEqual(picked.at(-1)?.toSorted(), ['r1', 'r3'], 'disabled row r2 must not be selected by select-all')
  m.unmount()
})

// ───────── Combobox：远程搜索后已选项标签还在 ─────────
function typeInto(el: HTMLInputElement, text: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  setter.call(el, text)
  el.dispatchEvent(new Event('input', { bubbles: true }))
}
test('Combobox: remote search keeps the selected chip label even when results no longer contain it', async () => {
  const calls: string[] = []
  const m = await mount(
    <Combobox
      multiple
      value={['a']}
      options={[{ value: 'a', label: 'Alpha' }]}
      debounceMs={5}
      onSearch={async (query) => {
        calls.push(query)
        return [{ value: 'b', label: 'Beta' }]
      }}
    />,
  )
  await flush()
  assert.match(m.container.textContent ?? '', /Alpha/, 'initial selected label resolved from initial options')
  const input = m.container.querySelector('[data-slot="combobox-chip-input"]') as HTMLInputElement
  assert.ok(input)
  await act(async () => {
    input.focus()
    typeInto(input, 'be')
  })
  await flush(40)
  assert.deepEqual(calls, ['be'], 'one debounced remote call')
  assert.match(m.container.textContent ?? '', /Alpha/, 'selected chip survives a result list that no longer contains it')
  m.unmount()
})

// ───────── DateRangePicker：点两次才提交 ─────────
test('DateRangePicker: the first click only sets the start; the second click commits once', async () => {
  const commits: DateRangeValue[] = []
  const m = await mount(<DateRangePicker onChange={(v) => commits.push(v)} />)
  await flush()
  await click(q('[data-slot="date-range-trigger"]'))
  await flush(30)
  const days = qa('td[data-day] button').filter((b) => !b.closest('[data-outside="true"]'))
  assert.ok(days.length > 20, 'calendar days render')
  await click(days[3])
  await flush()
  assert.equal(commits.length, 0, 'first click must not commit')
  await click(days[6])
  await flush()
  assert.equal(commits.length, 1, 'second click commits exactly once')
  assert.ok(commits[0].from && commits[0].to && commits[0].from.getTime() < commits[0].to.getTime())
  m.unmount()
})

test('DateRangePicker: locked (readonly) pickers never open or commit', async () => {
  const commits: DateRangeValue[] = []
  const m = await mount(
    <ReadonlyContext.Provider value>
      <DateRangePicker onChange={(v) => commits.push(v)} />
    </ReadonlyContext.Provider>,
  )
  await flush()
  const trigger = q('[data-slot="date-range-trigger"]')
  assert.ok(isDisabled(trigger))
  await click(trigger)
  await flush(30)
  assert.equal(qa('td[data-day]').length, 0, 'calendar must not open when readonly')
  assert.equal(commits.length, 0)
  m.unmount()
})

// ───────── 只读：所有写控件一次遍历 ─────────
test('Readonly: every write control renders disabled under ReadonlyContext', async () => {
  const submitted: unknown[] = []
  const schema = z.object({ name: z.string() })
  function FormHarness() {
    const form = useZodForm(schema, { defaultValues: { name: 'x' } })
    return (
      <Form form={form} onSubmit={(v) => submitted.push(v)}>
        <button type="submit" data-testid="submit">提交</button>
      </Form>
    )
  }
  const m = await mount(
    <ReadonlyContext.Provider value>
      <Input aria-label="i" />
      <Textarea aria-label="t" />
      <NumberInput aria-label="n" />
      <Switch aria-label="s" />
      <Checkbox aria-label="c" />
      <Select aria-label="sel" options={[{ value: 'a', label: 'A' }]} />
      <FormHarness />
    </ReadonlyContext.Provider>,
  )
  await flush()
  assert.ok(isDisabled(q('input[aria-label="i"]')), 'Input')
  assert.ok(isDisabled(q('textarea[aria-label="t"]')), 'Textarea')
  assert.ok(isDisabled(q('[data-slot="number-input-step"]')) && isDisabled(q('[role="spinbutton"]')), 'NumberInput')
  assert.ok(isDisabled(q('[aria-label="s"]')) || isDisabled(q('[data-slot="switch"]')), 'Switch')
  assert.ok(isDisabled(q('[data-slot="checkbox"]')), 'Checkbox')
  assert.ok(isDisabled(q('[data-slot="select-trigger"]')), 'Select')
  const form = q('form[data-slot="form"]') as HTMLFormElement
  await act(async () => {
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  })
  await flush(20)
  assert.equal(submitted.length, 0, 'Form must not submit under readonly')
  m.unmount()
})
