import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { MemoryRouter } from 'react-router-dom'
import { act, cleanupDom, click, flush, mount, q } from './harness.tsx'
import { MarketInstancesView } from '../../src/views/market/MarketInstancesView.tsx'

// R4-M-A 审查 Y1：待纳管行的默认 App ID（grafana，不在市场应用里）→ 曾经 ui/combobox 受控值不在 options 时吞键入、回车选中第一项，
// app_id 静默变成别的应用。P0f 之后共用下拉框自己处理（页面不再补一项 options，M-B 审查 S2）：键入留在输入框，无匹配回车不换应用，有匹配回车选中匹配项。

const realFetch = globalThis.fetch
let writes: string[] = []

beforeEach(() => {
  localStorage.clear()
  localStorage.setItem('kubea-token', 'not-a-real-token')
  writes = []
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    if (init?.method && init.method !== 'GET') writes.push(`${init.method} ${url.pathname} ${String(init.body ?? '')}`)
    return new Response(JSON.stringify({ msg: 'ok', data: {} }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }) as typeof fetch
})
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

const app = (id: string, name: string) => ({ id, display_name: name, category: 'middleware', app_type: 'helm', runtime_type: 'k8s' }) as never
const noop = () => {}

async function openAdopt() {
  await mount(
    <MemoryRouter>
      <MarketInstancesView
        cluster="c1"
        canMarketRead
        canHelmRead
        apps={[app('nginx-ingress', 'Nginx Ingress'), app('kafka', 'Kafka')]}
        stackInstances={[]}
        stacksLoading={false}
        stacksError={null}
        releases={[]}
        adoptable={[
          { cluster: 'c1', namespace: 'legacy', release_name: 'old-grafana', chart: 'grafana', chart_version: '7.3.0', revision: 4, status: 'deployed', suggested_app_id: 'grafana', updated: '2026-01-01T00:00:00Z' } as never,
        ]}
        releasesLoading={false}
        releasesError={null}
        onRefresh={noop}
        onUpgradeRelease={noop}
        onInspectStack={noop}
        onUpgradeStack={noop}
      />
    </MemoryRouter>,
  )
  await flush(20)
  const btn = [...document.querySelectorAll('button')].find((b) => b.textContent?.replace(/\s+/g, '').includes('纳管到应用市场'))
  assert.ok(btn, '待纳管行有「纳管到应用市场」按钮')
  await click(btn)
  await flush(40)
  const input = q('[role=dialog] input[role="combobox"]') as HTMLInputElement | null
  assert.ok(input, '纳管弹窗里有 App ID 下拉输入框')
  return input
}

function typeInto(el: HTMLInputElement, text: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, text)
  el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertText', data: text.slice(-1) }))
}

test('Y1：默认 App ID 不在市场应用里时，键入不被吞，无匹配回车 / 确认仍是默认值', async () => {
  const input = await openAdopt()
  assert.equal(input.value, 'grafana')

  await act(async () => typeInto(input, 'grafanazzz'))
  await flush(20)
  assert.equal(input.value, 'grafanazzz', '键入的字符留在输入框里（改回去前被还原成 grafana）')

  await act(async () => {
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
  })
  await flush(20)
  const confirm = [...document.querySelectorAll('[role=dialog] button')].find((b) => b.textContent?.replace(/\s+/g, '') === '确认纳管')
  assert.ok(confirm, '有「确认纳管」按钮')
  await click(confirm)
  await flush(40)
  assert.equal(writes.length, 1)
  assert.match(writes[0], /^POST \/api\/market\/releases\/adopt /)
  assert.match(writes[0], /"app_id":"grafana"/, '没有匹配项时 app_id 仍是默认值，不会变成第一个应用')
})

test('Y1：默认 App ID 不在市场应用里时，直接键入 kaf 回车，app_id 是 kafka 而不是第一个应用', async () => {
  const input = await openAdopt()
  assert.equal(input.value, 'grafana')

  await act(async () => typeInto(input, 'kaf'))
  await flush(20)
  assert.equal(input.value, 'kaf', '键入的字符留在输入框里')

  await act(async () => {
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
  })
  await flush(20)
  const confirm = [...document.querySelectorAll('[role=dialog] button')].find((b) => b.textContent?.replace(/\s+/g, '') === '确认纳管')
  assert.ok(confirm, '有「确认纳管」按钮')
  await click(confirm)
  await flush(40)
  assert.equal(writes.length, 1)
  assert.match(writes[0], /"app_id":"kafka"/, '回车选中匹配的 Kafka，不是列表第一项 nginx-ingress')
})
