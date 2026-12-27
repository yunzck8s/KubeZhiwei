// R4-P0f C 组：Select 的选项图标与 rootClassName。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, flush, mount, q, qa, act } from './harness.tsx'
import { Select } from '../../src/components/ui/select.tsx'

afterEach(() => cleanupDom())

const Logo = ({ id }: { id: string }) => <svg data-testid={`logo-${id}`} width="14" height="14" aria-hidden="true" />

test('P0f-C1: Select option icons show in the open list and in the trigger; label stays a plain string', async () => {
  const m = await mount(
    <Select
      aria-label="供应商"
      value="b"
      options={[
        { value: 'a', label: 'MiniMax', icon: <Logo id="a" /> },
        { value: 'b', label: 'DeepSeek', icon: <Logo id="b" /> },
        { value: 'c', label: '无图标' },
      ]}
    />,
  )
  const trigger = q('[data-slot="select-trigger"]') as HTMLElement
  assert.ok(trigger.querySelector('[data-testid="logo-b"]'), 'trigger shows the selected option icon')
  assert.match(trigger.textContent ?? '', /DeepSeek/)
  await act(async () => {
    trigger.click()
  })
  await flush(30)
  const items = qa('[data-slot="select-item"]')
  assert.equal(items.length, 3)
  assert.ok(items[0].querySelector('[data-testid="logo-a"]'))
  assert.ok(items[1].querySelector('[data-testid="logo-b"]'))
  assert.equal(items[2].querySelector('[data-testid^="logo-"], svg:not(.lucide)'), null, 'an option without icon gets no icon slot')
  m.unmount()
})

test('P0f-C2: Select without any option icon renders the trigger exactly as before (placeholder kept)', async () => {
  const m = await mount(<Select aria-label="无图标" placeholder="请选择" options={[{ value: 'a', label: 'A' }]} />)
  const trigger = q('[data-slot="select-trigger"]') as HTMLElement
  assert.match(trigger.textContent ?? '', /请选择/)
  assert.equal(trigger.querySelector('[data-placeholder]') !== null, true)
  m.unmount()
})

test('P0f-C3: Select with icons still shows the placeholder while nothing is selected', async () => {
  const m = await mount(<Select aria-label="占位" placeholder="请选择" options={[{ value: 'a', label: 'A', icon: <Logo id="a" /> }]} />)
  const trigger = q('[data-slot="select-trigger"]') as HTMLElement
  assert.match(trigger.textContent ?? '', /请选择/)
  assert.equal(trigger.querySelector('[data-testid="logo-a"]'), null)
  m.unmount()
})

test('P0f-C4: Select rootClassName lands on the root div, className stays on the trigger', async () => {
  const m = await mount(<Select aria-label="根" className="trigger-cls" rootClassName="root-cls" options={[{ value: 'a', label: 'A' }]} />)
  const root = q('[data-slot="select"]') as HTMLElement
  const trigger = q('[data-slot="select-trigger"]') as HTMLElement
  assert.ok(root.className.includes('root-cls'))
  assert.ok(!root.className.includes('trigger-cls'))
  assert.ok(trigger.className.includes('trigger-cls'))
  assert.ok(!trigger.className.includes('root-cls'))
  assert.ok(root.className.includes('relative'), 'the base root classes are kept')
  m.unmount()
})

test('P0g-S6: icon trigger text sits in a block-level flex row, so the label truncates with an ellipsis instead of being clipped', async () => {
  const m = await mount(<Select aria-label="图标" defaultValue="a" options={[{ value: 'a', label: '一个特别特别长的选项名称', icon: <Logo id="a" /> }]} />)
  try {
    const trigger = q('[data-slot="select-trigger"]') as HTMLElement
    const icon = trigger.querySelector('[data-testid="logo-a"]') as Element
    const row = icon.parentElement!.parentElement as HTMLElement
    const tokens = row.className.split(/\s+/)
    // jsdom 没有排版：inline-flex 的行宽 = 内容宽，里面的 truncate 永远不会收窄（窄宽度下文字被硬切，没有省略号）。
    assert.ok(tokens.includes('flex'), 'row is a block-level flex box')
    assert.ok(!tokens.includes('inline-flex'), 'row must not be inline-flex')
    assert.ok(tokens.includes('min-w-0'))
    const text = [...row.children].find((c) => c.textContent === '一个特别特别长的选项名称') as HTMLElement
    assert.ok(text.className.split(/\s+/).includes('truncate'), 'the label span truncates')
  } finally {
    m.unmount()
  }
})
