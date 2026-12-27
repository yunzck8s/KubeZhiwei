import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { z } from 'zod'
import { act, cleanupDom, flush, mount, q, qa } from './harness.tsx'
import { Combobox } from '../../src/components/ui/combobox.tsx'
import { Select } from '../../src/components/ui/select.tsx'
import { NumberInput } from '../../src/components/ui/number-input.tsx'
import { Form, FormField, useZodForm } from '../../src/components/ui/form.tsx'
import { Input } from '../../src/components/ui/input.tsx'
import { DataTable } from '../../src/components/ui/data-table.tsx'
import { FieldRow } from '../../src/views/nginx-gateway/FieldRow.tsx'

afterEach(() => cleanupDom())

const NS = [
  { value: 'default', label: 'default' },
  { value: 'kube-system', label: 'kube-system' },
  { value: 'kube-public', label: 'kube-public' },
]

function typeInto(el: HTMLInputElement, text: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  setter.call(el, text)
  // Base UI 只在 inputType 为键入类（非 autofill 的空 inputType）时才打开弹窗
  el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertText', data: text.slice(-1) }))
}

/** 派发 keydown 并返回事件本身：浏览器只有在 keydown 没被 preventDefault 时才会做隐式提交 */
async function press(el: Element, k: string, init: KeyboardEventInit & { keyCode?: number } = {}): Promise<KeyboardEvent> {
  const ev = new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, ...init })
  if (init.keyCode !== undefined) Object.defineProperty(ev, 'keyCode', { value: init.keyCode })
  await act(async () => {
    el.dispatchEvent(ev)
  })
  await flush(10)
  return ev
}

// ───────── R-1：Form 里的 Combobox，回车不隐式提交 ─────────
interface Probe {
  submits: number
  values: Array<string | null>
  multi: Array<string[]>
}
function mountForm(kind: 'single' | 'multi' | 'multi-create' | 'select', probe: Probe) {
  const schema = z.object({ name: z.string() })
  function Harness() {
    const form = useZodForm(schema, { defaultValues: { name: 'ok' }, mode: 'onSubmit' })
    const [v, setV] = useState<string | null>('default')
    const [mv, setMv] = useState<string[]>([])
    return (
      <Form form={form} onSubmit={() => (probe.submits += 1)}>
        <FormField<{ name: string }, 'name'> name="name" render={({ field }) => <Input aria-label="名称" {...field} />} />
        {kind === 'single' ? (
          <Combobox
            aria-label="命名空间"
            options={NS}
            value={v}
            onValueChange={(x) => {
              probe.values.push(x as string | null)
              setV(x as string | null)
            }}
          />
        ) : null}
        {kind === 'select' ? (
          <Select aria-label="选择" options={NS} value={v} onValueChange={(x) => setV(x as string | null)} />
        ) : null}
        {kind === 'multi' || kind === 'multi-create' ? (
          <Combobox
            multiple
            aria-label="多选"
            allowCreate={kind === 'multi-create'}
            options={NS}
            value={mv}
            onValueChange={(x) => {
              probe.multi.push(x as string[])
              setMv(x as string[])
            }}
          />
        ) : null}
      </Form>
    )
  }
  return mount(<Harness />)
}

async function focusAndType(sel: string, text: string): Promise<HTMLInputElement> {
  const input = q(sel) as HTMLInputElement
  await act(async () => {
    input.focus()
    typeInto(input, text)
  })
  await flush(30)
  return input
}

test('R-1: typing in a Form Combobox then Enter selects the first match (autoHighlight) and never submits the form', async () => {
  const probe: Probe = { submits: 0, values: [], multi: [] }
  const m = await mountForm('single', probe)
  await flush()
  const input = await focusAndType('[data-slot="input-group-control"]', 'kube')
  const ev = await press(input, 'Enter', { keyCode: 13 })
  assert.deepEqual(probe.values, ['kube-system'], 'first matching option is chosen without ArrowDown')
  assert.equal(ev.defaultPrevented, true, 'keydown default prevented -> the browser will not run implicit submission')
  assert.equal(probe.submits, 0)
  m.unmount()
})

test('R-1: Enter with no match neither submits nor changes the value', async () => {
  const probe: Probe = { submits: 0, values: [], multi: [] }
  const m = await mountForm('single', probe)
  await flush()
  const input = await focusAndType('[data-slot="input-group-control"]', 'zzz')
  const ev = await press(input, 'Enter', { keyCode: 13 })
  assert.deepEqual(probe.values, [], 'no onValueChange')
  assert.equal(ev.defaultPrevented, true)
  assert.equal(probe.submits, 0)
  m.unmount()
})

test('R-1: ArrowDown + Enter still selects the highlighted option and does not submit', async () => {
  const probe: Probe = { submits: 0, values: [], multi: [] }
  const m = await mountForm('single', probe)
  await flush()
  const input = await focusAndType('[data-slot="input-group-control"]', 'kube')
  await press(input, 'ArrowDown')
  const ev = await press(input, 'Enter', { keyCode: 13 })
  assert.equal(probe.values.length, 1, 'exactly one selection')
  assert.match(probe.values[0] ?? '', /^kube-/)
  assert.equal(ev.defaultPrevented, true)
  assert.equal(probe.submits, 0)
  m.unmount()
})

test('R-1 (same code path): multiple Combobox - Enter selects the first match; no match does not submit', async () => {
  const probe: Probe = { submits: 0, values: [], multi: [] }
  const m = await mountForm('multi', probe)
  await flush()
  let input = await focusAndType('[data-slot="combobox-chip-input"]', 'kube')
  let ev = await press(input, 'Enter', { keyCode: 13 })
  assert.deepEqual(probe.multi.at(-1), ['kube-system'])
  assert.equal(ev.defaultPrevented, true)
  input = await focusAndType('[data-slot="combobox-chip-input"]', 'zzz')
  ev = await press(input, 'Enter', { keyCode: 13 })
  assert.equal(ev.defaultPrevented, true)
  assert.equal(probe.submits, 0)
  assert.equal(probe.multi.length, 1, 'no match changes nothing')
  m.unmount()
})

test('R-1 (same code path): allowCreate - Enter creates exactly one tag and does not submit', async () => {
  const probe: Probe = { submits: 0, values: [], multi: [] }
  const m = await mountForm('multi-create', probe)
  await flush()
  const input = await focusAndType('[data-slot="combobox-chip-input"]', 'brand-new')
  const ev = await press(input, 'Enter', { keyCode: 13 })
  assert.deepEqual(probe.multi.at(-1), ['brand-new'], 'one tag, no duplicate')
  assert.equal(ev.defaultPrevented, true)
  assert.equal(probe.submits, 0)
  m.unmount()
})

test('R-1 (same code path): IME composing Enter neither creates a tag nor submits', async () => {
  const probe: Probe = { submits: 0, values: [], multi: [] }
  const m = await mountForm('multi-create', probe)
  await flush()
  const input = await focusAndType('[data-slot="combobox-chip-input"]', 'ni')
  const ev = await press(input, 'Enter', { keyCode: 229, isComposing: true })
  assert.equal(ev.defaultPrevented, true, 'blocked by <Form> capture')
  assert.equal(probe.multi.filter((x) => x.includes('ni')).length, 0, 'composition confirm must not create a tag')
  assert.equal(probe.submits, 0)
  m.unmount()
})

test('R-1 (same code path): Enter on a closed Select trigger does not submit the form', async () => {
  const probe: Probe = { submits: 0, values: [], multi: [] }
  const m = await mountForm('select', probe)
  await flush()
  const trigger = q('[data-slot="select-trigger"]')!
  await act(async () => (trigger as HTMLElement).focus())
  await press(trigger, 'Enter', { keyCode: 13 })
  assert.equal(probe.submits, 0)
  assert.equal((trigger as HTMLButtonElement).type, 'button', 'a type=button trigger cannot implicit-submit')
  m.unmount()
})

// ───────── R-3：NumberInput 每次输入就通知（草稿保留到失焦） ─────────
test('R-3: NumberInput emits onChange on every parseable in-range keystroke; the draft text stays until blur', async () => {
  const seen: Array<number | null> = []
  function H() {
    const [v, setV] = useState<number | null>(null)
    return (
      <NumberInput
        aria-label="n"
        min={1}
        max={65535}
        value={v}
        onChange={(x) => {
          seen.push(x)
          setV(x)
        }}
      />
    )
  }
  const m = await mount(<H />)
  await flush()
  const input = q('input[role="spinbutton"]') as HTMLInputElement
  await act(async () => input.focus())
  for (const t of ['8', '80', '808', '8080']) {
    await act(async () => typeInto(input, t))
  }
  assert.deepEqual(seen, [8, 80, 808, 8080], 'one onChange per parseable keystroke')
  assert.equal(input.value, '8080')
  // 中间态：解析不了 -> 不通知；越界 -> 不通知（也不夹取），草稿原样保留
  await act(async () => typeInto(input, '-'))
  await act(async () => typeInto(input, '99999'))
  assert.deepEqual(seen, [8, 80, 808, 8080], 'unparseable and out-of-range drafts do not emit')
  assert.equal(input.value, '99999', 'draft survives until blur')
  // 失焦照旧规整：越界夹到 max 并通知
  await act(async () => {
    input.blur()
  })
  await flush()
  assert.deepEqual(seen.at(-1), 65535)
  assert.equal(input.value, '65535')
  m.unmount()
})

test('R-3: clearing the text emits null on blur only; a typed value equal to the current one does not re-emit', async () => {
  const seen: Array<number | null> = []
  const m = await mount(<NumberInput aria-label="n" defaultValue={5} onChange={(x) => seen.push(x)} />)
  await flush()
  const input = q('input[role="spinbutton"]') as HTMLInputElement
  await act(async () => input.focus())
  await act(async () => typeInto(input, '5'))
  assert.deepEqual(seen, [], 'same value, no emit')
  await act(async () => typeInto(input, ''))
  assert.deepEqual(seen, [], 'empty is a draft until blur')
  await act(async () => input.blur())
  await flush()
  assert.deepEqual(seen, [null])
  m.unmount()
})

test('R-3: a derived UI (toggle enabled by port) follows the typing in real time', async () => {
  function H() {
    const [port, setPort] = useState<number | null>(null)
    return (
      <div>
        <NumberInput aria-label="port" min={1} max={65535} value={port} onChange={setPort} />
        <button type="button" data-testid="derived" disabled={!port}>
          hostPort
        </button>
      </div>
    )
  }
  const m = await mount(<H />)
  await flush()
  const input = q('input[role="spinbutton"]') as HTMLInputElement
  const derived = () => q('[data-testid="derived"]') as HTMLButtonElement
  assert.equal(derived().disabled, true)
  await act(async () => input.focus())
  await act(async () => typeInto(input, '8'))
  assert.equal(derived().disabled, false, 'enabled while still focused')
  await act(async () => typeInto(input, ''))
  assert.equal(derived().disabled, false, 'an empty draft is not a value yet: still the last emitted one')
  await act(async () => input.blur())
  await flush()
  assert.equal(derived().disabled, true, 'blur commits the empty value')
  m.unmount()
})


// ───────── R-5：FieldRow 给唯一子控件注入 aria-labelledby ─────────
test('R-5: FieldRow labels its only control through aria-labelledby (no <label> wrapper), groups a div child, and never overrides an existing name', async () => {
  const m = await mount(
    <div>
      <FieldRow label="名称">
        <Input />
      </FieldRow>
      <FieldRow label="端口">
        <NumberInput />
      </FieldRow>
      <FieldRow label="类型">
        <Select options={NS} />
      </FieldRow>
      <FieldRow label="地址">
        <Combobox multiple options={NS} />
      </FieldRow>
      <FieldRow label="CPU 请求 / 上限">
        <div data-testid="grp">
          <Input placeholder="a" />
          <Input placeholder="b" />
        </div>
      </FieldRow>
      <FieldRow label="已命名">
        <Input aria-label="自带名称" />
      </FieldRow>
    </div>,
  )
  await flush()
  const nameOf = (el: Element | null) => {
    const id = el?.getAttribute('aria-labelledby')
    assert.ok(id, 'aria-labelledby present')
    return document.getElementById(id!)?.textContent
  }
  assert.equal(nameOf(q('input:not([role])')), '名称')
  assert.equal(nameOf(q('input[role="spinbutton"]')), '端口')
  assert.equal(nameOf(q('[data-slot="select-trigger"]')), '类型')
  assert.equal(nameOf(q('[data-slot="combobox-chip-input"]')), '地址', 'Combobox forwards aria-labelledby to its input')
  const grp = q('[data-testid="grp"]')!
  assert.equal(grp.getAttribute('role'), 'group')
  assert.equal(nameOf(grp), 'CPU 请求 / 上限')
  const named = q('input[aria-label="自带名称"]')!
  assert.equal(named.getAttribute('aria-labelledby'), null, 'an existing aria-label is not overridden')
  assert.equal(qa('label').length, 0, 'still no <label> wrapper (it would forward clicks to Switch / remove buttons)')
  const ids = qa('span[id]').map((s) => s.id)
  assert.equal(new Set(ids).size, ids.length, 'every FieldRow gets its own id')
  m.unmount()
})

// ───────── B-6：DataTable 展开列表头 ─────────
test('B-6: DataTable expandable column header is the given columnTitle, or an sr-only 展开', async () => {
  const data = [{ id: 'a', v: '1' }]
  const cols = [{ key: 'v', title: '值', dataIndex: 'v' }]
  let m = await mount(<DataTable<{ id: string; v: string }> rowKey="id" data={data} columns={cols} pagination={false} expandable={{ columnTitle: '原始配置', expandedRowRender: () => <i /> }} />)
  await flush()
  assert.equal(qa('thead th')[0]?.textContent, '原始配置')
  m.unmount()
  m = await mount(<DataTable<{ id: string; v: string }> rowKey="id" data={data} columns={cols} pagination={false} expandable={{ expandedRowRender: () => <i /> }} />)
  await flush()
  const th = qa('thead th')[0]!
  assert.equal(th.textContent, '展开')
  assert.match(th.querySelector('span')?.getAttribute('class') ?? '', /sr-only/, 'visually hidden but read by screen readers')
  m.unmount()
})

// ───────── B-2：FormField 的 controlProps 出错时自带 status ─────────
test('B-2: FormField controlProps carries status="error" only while the field is invalid, so pages do not pass status themselves', async () => {
  const schema = z.object({ name: z.string().min(1, '必填') })
  // 探针控件：把收到的 status 写到 DOM 上，区分「页面传了 status」与「只有 aria-invalid」
  const Probe = ({ status }: { status?: string }) => <span data-testid="probe" data-got-status={status ?? ''} />
  function H() {
    const form = useZodForm(schema, { defaultValues: { name: '' }, mode: 'onSubmit' })
    return (
      <Form form={form} onSubmit={() => {}}>
        <FormField<{ name: string }, 'name'> name="name" render={({ controlProps }) => <Probe status={controlProps.status} />} />
        <button type="submit">go</button>
      </Form>
    )
  }
  const m = await mount(<H />)
  await flush()
  assert.equal(q('[data-testid="probe"]')!.getAttribute('data-got-status'), '')
  await act(async () => {
    ;(q('form') as HTMLFormElement).dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  })
  await flush(30)
  assert.equal(q('[data-testid="probe"]')!.getAttribute('data-got-status'), 'error', 'status="error" arrives through controlProps')
  m.unmount()
})