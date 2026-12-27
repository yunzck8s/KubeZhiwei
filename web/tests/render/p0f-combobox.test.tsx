// R4-P0f B 组：Combobox 的 disabled 完全匹配、选项 title、受控 value 不在 options 里时的输入。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { act, cleanupDom, flush, mount, q, qa } from './harness.tsx'
import { Combobox } from '../../src/components/ui/combobox.tsx'

afterEach(() => cleanupDom())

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

const APPS = [
  { value: 'kafka', label: 'Kafka (kafka)' },
  { value: 'nginx-ingress', label: 'Nginx Ingress (nginx-ingress)' },
  { value: 'redis', label: 'Redis (redis)' },
]
const itemTexts = () => qa('[data-slot="combobox-item"]').map((e) => e.textContent)

test('P0f-B1: multi allowCreate - Enter on text equal to a disabled option adds nothing', async () => {
  const calls: string[][] = []
  function H() {
    const [v, setV] = useState<string[]>([])
    return (
      <Combobox
        multiple
        allowCreate
        aria-label="多选"
        options={[
          { value: 'off', label: '停用项', disabled: true },
          { value: 'on', label: '启用项' },
        ]}
        value={v}
        onValueChange={(x) => {
          calls.push(x as string[])
          setV(x as string[])
        }}
      />
    )
  }
  const m = await mount(<H />)
  const input = q('[data-slot="combobox-chip-input"]') as HTMLInputElement
  for (const text of ['off', '停用项']) {
    await act(async () => {
      input.focus()
      typeInto(input, text)
    })
    await flush(30)
    await press(input, 'Enter')
  }
  assert.deepEqual(calls, [], 'a disabled option is never added, neither by value nor by label')
  // 同一输入框里，可用选项仍能按回车加入
  await act(async () => {
    typeInto(input, '启用项')
  })
  await flush(30)
  await press(input, 'Enter')
  assert.deepEqual(calls, [['on']])
  m.unmount()
})

test('P0f-B2: option rows carry a title so truncated labels can be read in full', async () => {
  const long = '全链路可观测性 Stack 套装（Prometheus + Loki + Tempo + Grafana）'
  const m = await mount(<Combobox aria-label="长" options={[{ value: 'obs', label: long }]} />)
  const input = q('[data-slot="input-group-control"]') as HTMLInputElement
  await act(async () => {
    input.focus()
    typeInto(input, 'obs')
  })
  await flush(30)
  const span = q('[data-slot="combobox-item"] span') as HTMLElement
  assert.equal(span.getAttribute('title'), long)
  m.unmount()
})

function mountOrphan(onChange: (v: string | number | null) => void = () => {}) {
  // 受控值 grafana 不在 options 里（MarketInstancesView 的待纳管行：suggested_app_id || chart）
  function H() {
    const [v, setV] = useState<string | number | null>('grafana')
    return (
      <Combobox
        aria-label="应用"
        options={APPS}
        value={v}
        onValueChange={(x) => {
          onChange(x)
          setV(x)
        }}
      />
    )
  }
  return mount(<H />)
}

test('P0f-B3a: focus selects the whole text, so typing replaces the shown value instead of appending', async () => {
  const m = await mountOrphan()
  const input = q('[data-slot="input-group-control"]') as HTMLInputElement
  assert.equal(input.value, 'grafana')
  await act(async () => {
    input.focus()
  })
  await flush(10)
  assert.equal(input.selectionStart, 0)
  assert.equal(input.selectionEnd, 'grafana'.length)
  m.unmount()
})

/** 一次鼠标点击：mousedown →（浏览器聚焦）→ mouseup，返回 mouseup 是否被 preventDefault。 */
async function mouseClick(input: HTMLInputElement): Promise<boolean> {
  let prevented = false
  await act(async () => {
    input.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true }))
    if (document.activeElement !== input) input.focus()
    const up = new MouseEvent('mouseup', { bubbles: true, cancelable: true })
    input.dispatchEvent(up)
    prevented = up.defaultPrevented
  })
  await flush(10)
  return prevented
}

test('P0g-Y1: mouse click that brings focus - its mouseup is cancelled once (keeps the full selection); the next click is not', async () => {
  const m = await mountOrphan()
  try {
    const input = q('[data-slot="input-group-control"]') as HTMLInputElement
    assert.equal(await mouseClick(input), true, 'first mouseup after a mouse focus is cancelled')
    assert.equal(await mouseClick(input), false, 'click on the already focused input places the caret')
  } finally {
    m.unmount()
  }
})

test('P0g-Y1: Tab / dialog auto focus (no mousedown) - the first mouse click is not swallowed', async () => {
  const m = await mountOrphan()
  try {
    const input = q('[data-slot="input-group-control"]') as HTMLInputElement
    await act(async () => {
      input.focus()
    })
    await flush(10)
    assert.equal(input.selectionEnd, 'grafana'.length)
    assert.equal(await mouseClick(input), false, 'mouseup after keyboard focus must keep its default (caret)')
  } finally {
    m.unmount()
  }
})

test('P0g-Y1: press on unfocused input, release elsewhere - the stale marker does not eat the next click', async () => {
  const m = await mountOrphan()
  try {
    const input = q('[data-slot="input-group-control"]') as HTMLInputElement
    await act(async () => {
      input.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true }))
      input.focus()
    })
    assert.equal(await mouseClick(input), false)
  } finally {
    m.unmount()
  }
})

test('P0f-B3b: controlled value not in options - typing is kept, the list filters on it, Enter picks the filtered match', async () => {
  const picked: Array<string | number | null> = []
  const m = await mountOrphan((v) => picked.push(v))
  const input = q('[data-slot="input-group-control"]') as HTMLInputElement
  await act(async () => {
    input.focus()
    typeInto(input, 'kaf')
  })
  await flush(40)
  assert.equal(input.value, 'kaf', 'the typed text is not reverted to the controlled value')
  assert.deepEqual(itemTexts(), ['Kafka (kafka)'])
  await press(input, 'Enter')
  assert.deepEqual(picked, ['kafka'])
  m.unmount()
})

test('P0f-B3c: controlled value not in options - opening the list shows every option, not a search for the current text', async () => {
  const m = await mountOrphan()
  const input = q('[data-slot="input-group-control"]') as HTMLInputElement
  await act(async () => {
    input.focus()
  })
  await act(async () => {
    ;(q('[data-slot="combobox-trigger"]') as HTMLElement).click()
  })
  await flush(30)
  assert.equal(itemTexts().length, APPS.length, itemTexts().join('|'))
  m.unmount()
})

test('P0f-B3d: value that is in options still behaves the same (type, filter, keep)', async () => {
  const m = await mount(<Combobox aria-label="应用" options={APPS} value="kafka" onValueChange={() => {}} />)
  const input = q('[data-slot="input-group-control"]') as HTMLInputElement
  assert.equal(input.value, 'Kafka (kafka)')
  await act(async () => {
    input.focus()
    typeInto(input, 'red')
  })
  await flush(40)
  assert.equal(input.value, 'red')
  assert.deepEqual(itemTexts(), ['Redis (redis)'])
  m.unmount()
})
