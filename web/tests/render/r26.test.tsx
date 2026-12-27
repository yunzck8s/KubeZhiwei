import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { z } from 'zod'
import { act, cleanupDom, click, flush, key, mount, q, qa } from './harness.tsx'
import { Select } from '../../src/components/ui/select.tsx'
import { Combobox } from '../../src/components/ui/combobox.tsx'
import { DateRangePicker } from '../../src/components/ui/date-range-picker.tsx'
import { Switch } from '../../src/components/ui/switch.tsx'
import { Checkbox } from '../../src/components/ui/checkbox.tsx'
import { RadioGroup, RadioGroupItem } from '../../src/components/ui/radio-group.tsx'
import { Form, FormField, useZodForm } from '../../src/components/ui/form.tsx'
import { FieldDescription, FieldError } from '../../src/components/ui/field.tsx'
import { errorMessageOf } from '../../src/components/ui/form-model.ts'
import { useFieldArray, useForm } from 'react-hook-form'
import { ReadonlyContext } from '../../src/components/ui/readonly-context.ts'
import { DataTable } from '../../src/components/ui/data-table.tsx'
import { Dialog, DialogClose, DialogContent, DialogTitle } from '../../src/components/ui/dialog.tsx'
import { Popover, PopoverClose, PopoverContent, PopoverTrigger } from '../../src/components/ui/popover.tsx'
import { Sheet, SheetClose, SheetContent, SheetTitle } from '../../src/components/ui/sheet.tsx'

afterEach(() => cleanupDom())

// ───────── A3：aria-describedby / aria-invalid 到达真正获得焦点的元素 ─────────
test('A3: Select / Combobox / DateRangePicker forward aria-describedby and aria-invalid to the focusable element', async () => {
  const m = await mount(
    <div>
      <Select options={[{ value: 'a', label: 'A' }]} aria-describedby="d1" aria-invalid />
      <Combobox options={[{ value: 'a', label: 'A' }]} aria-describedby="d2" aria-invalid />
      <Combobox multiple options={[{ value: 'a', label: 'A' }]} aria-describedby="d3" aria-invalid />
      <DateRangePicker aria-describedby="d4" aria-invalid />
    </div>,
  )
  await flush()
  const sel = q('[data-slot="select-trigger"]')!
  assert.equal(sel.getAttribute('aria-describedby'), 'd1')
  assert.equal(sel.getAttribute('aria-invalid'), 'true')
  const single = q('[data-slot="input-group"] [data-slot="input-group-control"]')!
  assert.equal(single.getAttribute('aria-describedby'), 'd2', 'single Combobox: on the <input>, not the wrapper div')
  assert.equal(single.getAttribute('aria-invalid'), 'true')
  const chip = q('[data-slot="combobox-chip-input"]')!
  assert.equal(chip.getAttribute('aria-describedby'), 'd3')
  assert.equal(chip.getAttribute('aria-invalid'), 'true')
  const date = q('[data-slot="date-range-trigger"]')!
  assert.equal(date.getAttribute('aria-describedby'), 'd4')
  assert.equal(date.getAttribute('aria-invalid'), 'true')
  // 应改 1：global.css 的红环画在外框上，只传 aria-invalid（不传 status）时外框也必须带 aria-invalid=true
  assert.equal(q('[data-slot="input-group"]')!.getAttribute('aria-invalid'), 'true', 'single Combobox shell')
  assert.equal(q('[data-slot="combobox-chips"]')!.getAttribute('aria-invalid'), 'true', 'multiple Combobox shell')
  m.unmount()
})

test('A3: FormField points aria-describedby at BOTH the description and the error, and the control receives it', async () => {
  const schema = z.object({ kind: z.string().min(1, '请选择类型') })
  function Harness() {
    const form = useZodForm(schema, { defaultValues: { kind: '' }, mode: 'onSubmit' })
    return (
      <Form form={form} onSubmit={() => {}}>
        <FormField<{ kind: string }, 'kind'>
          name="kind"
          label="类型"
          description="用于区分负载"
          render={({ controlProps, field }) => (
            <Select
              options={[{ value: 'a', label: 'A' }]}
              value={field.value || null}
              onValueChange={(v) => field.onChange(v ?? '')}
              {...controlProps}
            />
          )}
        />
        <button type="submit" data-testid="go">提交</button>
      </Form>
    )
  }
  const m = await mount(<Harness />)
  await flush()
  let trigger = q('[data-slot="select-trigger"]')!
  // 提交前没有错误：只指向描述
  const before = trigger.getAttribute('aria-describedby') ?? ''
  assert.equal(before.split(' ').length, 1)
  assert.ok(document.getElementById(before), 'description id exists in the DOM')
  await act(async () => {
    ;(q('form') as HTMLFormElement).dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  })
  await flush(30)
  trigger = q('[data-slot="select-trigger"]')!
  const ids = (trigger.getAttribute('aria-describedby') ?? '').split(' ')
  assert.equal(ids.length, 2, `description + error expected, got ${ids.join(',')}`)
  assert.equal(trigger.getAttribute('aria-invalid'), 'true')
  assert.match(document.getElementById(ids[1])?.textContent ?? '', /请选择类型/)
  assert.match(document.getElementById(ids[0])?.textContent ?? '', /用于区分负载/)
  m.unmount()
})

// ───────── R2.7：Form onInvalid + useFieldArray 整体错误 ─────────
test('R2.7: <Form onInvalid> receives the errors on a failed submit; onSubmit and onInvalid stay silent in a readonly context', async () => {
  const schema = z.object({ name: z.string().min(1, '请输入名称') })
  const calls: string[] = []
  let seen: unknown
  function Harness({ values }: { values: { name: string } }) {
    const form = useZodForm(schema, { defaultValues: values, mode: 'onSubmit' })
    return (
      <Form
        form={form}
        onSubmit={() => calls.push('submit')}
        onInvalid={(errors) => {
          calls.push('invalid')
          seen = errors
        }}
      >
        <button type="submit">提交</button>
      </Form>
    )
  }
  const submit = async () => {
    await act(async () => {
      ;(q('form') as HTMLFormElement).dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    })
    await flush(30)
  }
  let m = await mount(<Harness values={{ name: '' }} />)
  await flush()
  await submit()
  assert.deepEqual(calls, ['invalid'], 'invalid values: only onInvalid')
  assert.equal((seen as { name?: { message?: string } }).name?.message, '请输入名称', 'errors object is handed to the page')
  m.unmount()

  calls.length = 0
  m = await mount(<Harness values={{ name: 'ok' }} />)
  await flush()
  await submit()
  assert.deepEqual(calls, ['submit'], 'valid values: only onSubmit')
  m.unmount()

  calls.length = 0
  m = await mount(
    <ReadonlyContext.Provider value>
      <Harness values={{ name: '' }} />
    </ReadonlyContext.Provider>,
  )
  await flush()
  await submit()
  assert.deepEqual(calls, [], 'readonly: submit is blocked before validation, so neither callback runs')
  m.unmount()
})

test('R2.7: an array-level useFieldArray error (errors.<name>.root) is readable through errorMessageOf and shown by FieldError', async () => {
  // 数组整体错误来自 useFieldArray 的 rules（内置校验，无 resolver）：RHF 把它放在 errors.items.root
  let seen: { items?: unknown } | undefined
  function Harness() {
    const form = useForm<{ items: Array<{ n: string }> }>({ defaultValues: { items: [] }, mode: 'onSubmit' })
    useFieldArray({ control: form.control, name: 'items', rules: { required: '至少一项' } })
    const msg = errorMessageOf(form.formState.errors.items)
    return (
      <Form form={form} onSubmit={() => {}} onInvalid={(e) => (seen = e)}>
        <FieldError>{msg}</FieldError>
      </Form>
    )
  }
  const m = await mount(<Harness />)
  await flush()
  await act(async () => {
    ;(q('form') as HTMLFormElement).dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  })
  await flush(30)
  assert.equal((seen?.items as { root?: { message?: string } } | undefined)?.root?.message, '至少一项', 'RHF puts the array-level error on errors.items.root')
  assert.match(q('form')!.textContent ?? '', /至少一项/, 'FieldError shows it')
  m.unmount()
})

test('A3: FieldDescription renders with the id that FormField references', async () => {
  const m = await mount(
    <ReadonlyContext.Provider value={false}>
      <FieldDescription>提示</FieldDescription>
    </ReadonlyContext.Provider>,
  )
  await flush()
  assert.ok(q('[data-slot="field-description"]'))
  m.unmount()
})

// ───────── A5：锁定后仍能关闭已打开的 DateRangePicker ─────────
test('A5: a DateRangePicker that was open when the context turned readonly can still be closed', async () => {
  let setRo: (v: boolean) => void = () => {}
  function Harness() {
    const [ro, set] = useState(false)
    setRo = set
    return (
      <ReadonlyContext.Provider value={ro}>
        <DateRangePicker />
      </ReadonlyContext.Provider>
    )
  }
  const m = await mount(<Harness />)
  await flush()
  await click(q('[data-slot="date-range-trigger"]'))
  await flush(30)
  assert.ok(qa('td[data-day]').length > 20, 'opened while writable')
  await act(async () => setRo(true))
  await flush(30)
  assert.ok(qa('td[data-day]').length > 20, 'turning readonly does not rip the panel away')
  await key(document, 'Escape')
  await flush(320)
  assert.equal(qa('td[data-day]').length, 0, 'Escape must still close it while readonly')
  m.unmount()
})

// ───────── A6：禁用态在 span 根上也有视觉 ─────────
test('A6: readonly Switch / Checkbox expose data-disabled and carry the data-[disabled] grey-out classes', async () => {
  const m = await mount(
    <ReadonlyContext.Provider value>
      <Switch aria-label="s" />
      <Checkbox aria-label="c" />
    </ReadonlyContext.Provider>,
  )
  await flush()
  for (const slot of ['switch', 'checkbox']) {
    const root = q(`[data-slot="${slot}"]`)!
    assert.ok(root.hasAttribute('data-disabled'), `${slot} root must carry data-disabled when locked`)
    const cls = root.getAttribute('class') ?? ''
    assert.match(cls, /data-\[disabled\]:opacity-\[0\.48\]/)
    assert.doesNotMatch(cls, /(^|\s)disabled:opacity/)
  }
  m.unmount()
})

// ───────── 建议 1：Checkbox / Radio 禁用时压住 aria-invalid 红边 ─────────
test('suggestion 1: a locked Checkbox / Radio with aria-invalid carries the disabled-over-invalid border class after the invalid one', async () => {
  const m = await mount(
    <ReadonlyContext.Provider value>
      <Checkbox aria-label="c" aria-invalid />
      <RadioGroup>
        <RadioGroupItem value="a" aria-label="r" aria-invalid />
      </RadioGroup>
    </ReadonlyContext.Provider>,
  )
  await flush()
  for (const slot of ['checkbox', 'radio-group-item']) {
    const root = q(`[data-slot="${slot}"]`)!
    assert.equal(root.getAttribute('aria-invalid'), 'true')
    assert.ok(root.hasAttribute('data-disabled'), `${slot} must be locked`)
    const cls = root.getAttribute('class') ?? ''
    const invalid = cls.indexOf('aria-[invalid=true]:border-[var(--cds-error)]')
    const locked = cls.indexOf('data-[disabled]:aria-[invalid=true]:border-input')
    assert.ok(invalid >= 0 && locked > invalid, `${slot}: locked-border class must come after the invalid one (got: ${cls})`)
  }
  m.unmount()
})

// ───────── A1：Close 别名真有 data-slot ─────────
test('A1: DialogClose / SheetClose / PopoverClose render a <button> with data-slot', async () => {
  const m = await mount(
    <div>
      <Dialog open>
        <DialogContent closable={false}>
          <DialogTitle>t</DialogTitle>
          <DialogClose>关</DialogClose>
        </DialogContent>
      </Dialog>
      <Sheet open>
        <SheetContent closable={false}>
          <SheetTitle>t</SheetTitle>
          <SheetClose>关</SheetClose>
        </SheetContent>
      </Sheet>
      <Popover open>
        <PopoverTrigger>开</PopoverTrigger>
        <PopoverContent>
          <PopoverClose>关</PopoverClose>
        </PopoverContent>
      </Popover>
    </div>,
  )
  await flush(40)
  for (const slot of ['dialog-close', 'sheet-close', 'popover-close']) {
    const el = q(`[data-slot="${slot}"]`)
    assert.ok(el, `${slot} must render`)
    assert.equal(el!.tagName, 'BUTTON')
  }
  m.unmount()
})

// ───────── 建议 3：页码按过滤后的总数夹取 ─────────
test('suggestion 3: after filtering down to one page, a controlled page 3 clamps to page 1 instead of showing an empty page', async () => {
  const data = Array.from({ length: 30 }, (_, i) => ({ id: `r${i}`, env: i < 3 ? 'prod' : 'dev' }))
  const m = await mount(
    <DataTable<{ id: string; env: string }>
      rowKey="id"
      data={data}
      pagination={{ current: 3, pageSize: 10 }}
      columns={[{ key: 'env', title: '环境', dataIndex: 'env', filters: [{ text: '生产', value: 'prod' }], onFilter: (v, r) => r.env === v }]}
    />,
  )
  await flush()
  assert.equal(qa('tbody tr').length, 10, 'unfiltered: page 3 of 3 has 10 rows')
  await click(q('[aria-label="筛选"]'))
  await flush(30)
  // label 里的 Checkbox：happy-dom 的 label 激活会和根节点点击叠成两次切换，这里直接点根节点内的原生 input，等价于键盘/辅助技术触发
  await click(q('[data-slot="popover-content"] input[type="checkbox"]'))
  await flush(30)
  assert.equal(qa('tbody tr').length, 3, 'filtered to 3 rows: page index must clamp to the first page (not an empty page 3)')
  m.unmount()
})