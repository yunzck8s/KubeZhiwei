// R4-P0d 原语修复的渲染级测试：Select 空态、Combobox 回车创建单次 / 弹层锚点、Slider 可访问名与气泡、
// SimpleTooltip 不盖掉 Badge 的 data-slot、CountBadge 暗色文字、CdsButton / Button 的 link 变体。
import test, { afterEach } from 'node:test'
import { readFileSync } from 'node:fs'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { act, cleanupDom, click, flush, mount, q, qa } from './harness.tsx'
import { Combobox } from '../../src/components/ui/combobox.tsx'
import { Select } from '../../src/components/ui/select.tsx'
import { Slider } from '../../src/components/ui/slider.tsx'
import { Badge, CountBadge } from '../../src/components/ui/badge.tsx'
import { SimpleTooltip, TooltipProvider } from '../../src/components/ui/tooltip.tsx'
import { DataTable } from '../../src/components/ui/data-table.tsx'
import { Button } from '../../src/components/ui/button.tsx'
import { buttonVariants } from '../../src/components/ui/button-variants.ts'
import { CdsButton } from '../../src/components/cds/CdsButton.tsx'

afterEach(() => cleanupDom())

const NS = [
  { value: 'prod', label: 'prod' },
  { value: 'staging', label: 'staging' },
]

function typeInto(el: HTMLInputElement, text: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  setter.call(el, text)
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

async function focusAndType(sel: string, text: string): Promise<HTMLInputElement> {
  const input = q(sel) as HTMLInputElement
  await act(async () => {
    input.focus()
    typeInto(input, text)
  })
  await flush(30)
  return input
}

// ───────── A1 Select 没有选项时显示「暂无数据」 ─────────
test('P0d-1: Select with no options shows 暂无数据 (or the given emptyText); with options there is no empty row', async () => {
  let m = await mount(<Select aria-label="s" options={[]} />)
  await click(q('[data-slot="select-trigger"]'))
  await flush(30)
  assert.equal(q('[data-slot="select-empty"]')?.textContent, '暂无数据')
  m.unmount()
  cleanupDom()

  m = await mount(<Select aria-label="s" options={[]} emptyText="没有可选模型" />)
  await click(q('[data-slot="select-trigger"]'))
  await flush(30)
  assert.equal(q('[data-slot="select-empty"]')?.textContent, '没有可选模型')
  m.unmount()
  cleanupDom()

  m = await mount(<Select aria-label="s" options={NS} />)
  await click(q('[data-slot="select-trigger"]'))
  await flush(30)
  assert.equal(q('[data-slot="select-empty"]'), null)
  assert.equal(qa('[data-slot="select-item"]').length, 2)
  m.unmount()
})

// ───────── A2 Combobox multiple allowCreate：回车创建只通知一次 ─────────
interface Probe {
  multi: Array<string[]>
  submitPrevented: boolean[]
}
function mountMulti(probe: Probe, allowCreate = true) {
  function H() {
    const [v, setV] = useState<string[]>([])
    return (
      <form onSubmit={(e) => e.preventDefault()}>
        <Combobox
          multiple
          aria-label="多选"
          allowCreate={allowCreate}
          options={NS}
          value={v}
          onValueChange={(x) => {
            probe.multi.push(x as string[])
            setV(x as string[])
          }}
        />
      </form>
    )
  }
  return mount(<H />)
}

test('P0d-2a: allowCreate - Enter creates one tag and onValueChange fires exactly once per Enter', async () => {
  const probe: Probe = { multi: [], submitPrevented: [] }
  const m = await mountMulti(probe)
  await flush()
  let input = await focusAndType('[data-slot="combobox-chip-input"]', 'dev')
  const ev = await press(input, 'Enter', { keyCode: 13 })
  assert.deepEqual(probe.multi, [['dev']], 'one call, not [[dev],[dev]]')
  assert.equal(ev.defaultPrevented, true, 'Enter does not implicitly submit the outer form')
  input = await focusAndType('[data-slot="combobox-chip-input"]', 'qa')
  await press(input, 'Enter', { keyCode: 13 })
  assert.deepEqual(probe.multi, [['dev'], ['dev', 'qa']])
  m.unmount()
})

test('P0d-2b: Enter on an existing match selects it once (not allowCreate: first match; allowCreate + typed text = existing option is covered in p0e-combobox)', async () => {
  const probe: Probe = { multi: [], submitPrevented: [] }
  const m = await mountMulti(probe, false)
  await flush()
  const input = await focusAndType('[data-slot="combobox-chip-input"]', 'pro')
  const ev = await press(input, 'Enter', { keyCode: 13 })
  assert.deepEqual(probe.multi, [['prod']])
  assert.equal(ev.defaultPrevented, true)
  m.unmount()
})

test('P0d-2c: clicking the 创建 item with the mouse adds the tag once', async () => {
  const probe: Probe = { multi: [], submitPrevented: [] }
  const m = await mountMulti(probe)
  await flush()
  await focusAndType('[data-slot="combobox-chip-input"]', 'brand-new')
  const items = qa('[data-slot="combobox-item"]')
  assert.equal(items.length, 1)
  assert.match(items[0].textContent ?? '', /创建/)
  await act(async () => (items[0] as HTMLElement).click())
  await flush(30)
  assert.deepEqual(probe.multi, [['brand-new']])
  m.unmount()
})

test('P0d-2d: IME composing Enter neither creates a tag nor changes the value', async () => {
  const probe: Probe = { multi: [], submitPrevented: [] }
  const m = await mountMulti(probe)
  await flush()
  const input = await focusAndType('[data-slot="combobox-chip-input"]', 'ni')
  const ev = await press(input, 'Enter', { keyCode: 229, isComposing: true })
  assert.deepEqual(probe.multi, [])
  assert.equal(ev.defaultPrevented, true, 'composition confirm must not implicitly submit the outer form')
  m.unmount()
})

// ───────── A3 多选弹层锚在 chips 外框上 ─────────
test('P0d-3: multiple Combobox popup is anchored to the chips frame, not the inner input', async () => {
  const rects = new Map<string, { x: number; y: number; width: number; height: number }>([
    ['combobox-chips', { x: 100, y: 100, width: 400, height: 32 }],
    ['combobox-chip-input', { x: 300, y: 104, width: 80, height: 24 }],
  ])
  const orig = Element.prototype.getBoundingClientRect
  Element.prototype.getBoundingClientRect = function (this: Element) {
    const r = rects.get(this.getAttribute('data-slot') ?? '') ?? { x: 0, y: 0, width: 0, height: 0 }
    return { ...r, top: r.y, left: r.x, right: r.x + r.width, bottom: r.y + r.height, toJSON() {} } as DOMRect
  }
  try {
    const probe: Probe = { multi: [], submitPrevented: [] }
    const m = await mountMulti(probe)
    await flush()
    await focusAndType('[data-slot="combobox-chip-input"]', 'p')
    await flush(50)
    const positioner = q('[data-slot="combobox-content"]')?.parentElement as HTMLElement
    assert.ok(positioner, 'popup is rendered')
    const w = positioner.style.getPropertyValue('--anchor-width')
    assert.equal(w, '400px', `--anchor-width should be the chips frame width (got "${w}")`)
    m.unmount()
  } finally {
    Element.prototype.getBoundingClientRect = orig
  }
})

// ───────── A4 Slider：getAriaLabel 与拖动气泡 ─────────
test('P0d-4: Slider forwards getAriaLabel to every thumb and renders the value tooltip when asked', async () => {
  const m = await mount(
    <Slider defaultValue={[20, 60]} min={0} max={100} getAriaLabel={(i) => (i === 0 ? '起点' : '终点')} valueTooltip={(v) => `${v}%`} />,
  )
  await flush()
  const inputs = qa('[data-slot="slider"] input[type="range"]')
  assert.deepEqual(
    inputs.map((i) => i.getAttribute('aria-label')),
    ['起点', '终点'],
  )
  const bubbles = qa('[data-slot="slider-value-tooltip"]')
  assert.deepEqual(
    bubbles.map((b) => b.textContent),
    ['20%', '60%'],
  )
  assert.ok(bubbles.every((b) => b.getAttribute('aria-hidden') === 'true'), 'the bubble is visual only; the input carries the accessible value')
  // A-4：气泡只在键盘焦点（:focus-visible）或「拖动中且持有焦点」时显示，不能再用裸 :focus（鼠标松开后会残留）
  for (const b of bubbles) {
    assert.match(b.className, /group-has-\[input:focus-visible\]\/thumb:opacity-100/)
    assert.match(b.className, /group-\[\[data-dragging\]:has\(input:focus\)\]\/thumb:opacity-100/)
    assert.doesNotMatch(b.className, /group-has-\[input:focus\]\/thumb/)
  }
  // A-5：把手填充用 ::after 盖在气泡阴影之上，聚焦时填充不被气泡的 shadow-popover 压灰
  assert.ok(
    qa('[data-slot="slider"] input[type="range"]').every((i) => /after:bg-\[var\(--cds-surface-2\)\]/.test(i.parentElement?.className ?? '')),
    'every thumb paints its fill in an ::after layer above the bubble shadow',
  )
  m.unmount()
  cleanupDom()

  const m2 = await mount(<Slider defaultValue={30} />)
  await flush()
  assert.equal(qa('[data-slot="slider-value-tooltip"]').length, 0, 'no bubble unless valueTooltip is set')
  m2.unmount()
})

// ───────── A5 SimpleTooltip 包 Badge：data-slot 仍是 badge ─────────
test('P0d-5: a Badge wrapped by SimpleTooltip keeps data-slot="badge" (DataTable CELL_BADGE_FIT depends on it)', async () => {
  const cols = [
    { key: 'a', title: 'a', render: () => <Badge>plain</Badge> },
    {
      key: 'b',
      title: 'b',
      render: () => (
        <SimpleTooltip title="提示">
          <Badge>wrapped</Badge>
        </SimpleTooltip>
      ),
    },
  ]
  const m = await mount(
    <TooltipProvider>
      <DataTable columns={cols} data={[{ id: '1' }]} rowKey="id" pagination={false} />
    </TooltipProvider>,
  )
  await flush()
  const cells = qa('tbody td')
  assert.equal(cells.length, 2)
  for (const td of cells) {
    const b = td.querySelector('[data-slot="badge"]')
    assert.ok(b, `badge is matched by the cell selector [&_[data-slot=badge]]: ${td.innerHTML}`)
  }
  assert.equal(qa('[data-slot="tooltip-trigger"]').length, 0, 'the trigger must not overwrite the Badge data-slot')
  m.unmount()
})

// ───────── A9 CountBadge 暗色数字用深色令牌 ─────────
test('P0d-9: CountBadge number uses constant --cds-on-dark, plus surface-0 in dark mode unless a custom color is given', async () => {
  const m = await mount(
    <div>
      <CountBadge count={3} />
      <CountBadge count={4} color="#dc2626" />
    </div>,
  )
  const marks = qa('[data-slot="count-badge"]')
  assert.match(marks[0].className, /text-\[var\(--cds-on-dark\)\]/)
  assert.match(marks[0].className, /dark:text-\[var\(--cds-surface-0\)\]/)
  assert.match(marks[1].className, /text-\[var\(--cds-on-dark\)\]/)
  assert.doesNotMatch(marks[1].className, /dark:text/, 'custom color: the caller owns the contrast')
  m.unmount()
})

// ───────── A10 link 变体 ─────────
test('P0d-10: CdsButton link - interact text colour, transparent paint, hover underline, no hover when disabled', async () => {
  const m = await mount(
    <div>
      <CdsButton variant="link" size="xs">
        详情
      </CdsButton>
      <CdsButton variant="link" size="xs" disabled>
        禁用
      </CdsButton>
    </div>,
  )
  const [on, off] = qa('button[data-cds="Button"][data-variant="link"]') as HTMLButtonElement[]
  assert.ok(on && off, 'both link buttons rendered with data-cds="Button" and data-variant="link"')
  assert.equal(on.disabled, false)
  assert.equal(on.style.opacity, '1')
  assert.equal(on.querySelector('[data-cds-part="paint"]'), null, 'unified CdsButton drops redundant paint span')
  assert.equal(off.disabled, true)
  assert.equal(off.style.opacity, '0.48')

  // CDS 4.0：CdsButton 统一消费 buttonVariants（单一事实源），不再在 cds-craft.css 重复维护变体规则
  assert.match(on.className, /bg-transparent/, 'link variant uses transparent background')
  assert.match(on.className, /text-\[var\(--cds-interact-text\)\]/, 'link variant uses --cds-interact-text')
  assert.match(on.className, /hover:underline/, 'link variant underlines on hover')
  assert.match(on.className, /hover:text-\[color-mix/, 'link variant shifts color on hover')
  const craftCss = readFileSync(new URL('../../src/styles/cds-craft.css', import.meta.url), 'utf8')
  assert.doesNotMatch(
    craftCss,
    /\[data-cds="Button"\]\[data-variant="link"\]/,
    'cds-craft.css must not duplicate button variant rules',
  )
  m.unmount()
})

test('P0d-10: Button link variant - interact text, hover colour + underline, disabled dims via the shared rule', async () => {
  const cls = buttonVariants({ variant: 'link' })
  assert.match(cls, /text-\[var\(--cds-interact-text\)\]/)
  assert.match(cls, /hover:underline/)
  assert.match(cls, /hover:text-\[color-mix/)
  const m = await mount(
    <Button variant="link" disabled>
      x
    </Button>,
  )
  const b = q('button') as HTMLButtonElement
  assert.equal(b.dataset.variant, 'link')
  assert.equal(b.disabled, true)
  assert.match(b.className, /disabled:opacity-\[0\.48\]/)
  m.unmount()
})
