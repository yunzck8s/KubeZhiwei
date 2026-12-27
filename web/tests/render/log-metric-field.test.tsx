// RV-2 S5：日志统计视图「去重字段」输入框（uniq 指标）迁到 components/ui/auto-complete 后，提交时机与迁移前一致：
// 回车无高亮候选时取第一个「包含输入文字」的候选；无匹配提交 trim 后的原文；组词中的回车不提交；失焦提交；与已提交值相同不提交。
import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, cleanupDom, flush, key, mount, q } from './harness.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'
import { LogAnalyticsView } from '../../src/views/logs/LogAnalyticsView.tsx'

const realFetch = globalThis.fetch
beforeEach(() => {
  localStorage.clear()
  localStorage.setItem('kubea-token', 'not-a-real-token')
  globalThis.fetch = (async () =>
    new Response(JSON.stringify({ msg: 'ok', data: { items: [], total: 0 } }), { status: 200, headers: { 'Content-Type': 'application/json' } })) as typeof fetch
})
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

function typeInto(el: HTMLInputElement, text: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  setter.call(el, text)
  el.dispatchEvent(new Event('input', { bubbles: true }))
}
const field = () => q('input[aria-label="去重字段"]') as HTMLInputElement

async function mountView(committed: string) {
  const calls: Record<string, unknown>[] = []
  await mount(
    <AppProvider>
      <LogAnalyticsView
        data={null}
        loading={false}
        chartType="timeseries"
        groupBy={['service']}
        metric="uniq"
        metricField={committed}
        limit={10}
        onParamsChange={(next) => calls.push(next)}
        onDrillDown={() => {}}
      />
    </AppProvider>,
  )
  await flush(20)
  return calls
}

test('去重字段：回车取第一个包含输入文字的候选并提交', async () => {
  const calls = await mountView('')
  await act(async () => typeInto(field(), 'po'))
  await key(field(), 'Enter')
  assert.deepEqual(calls, [{ metric_field: 'pod' }])
  assert.equal(field().value, 'pod')
})

test('去重字段：无匹配提交 trim 后的原文；组词中的回车不提交', async () => {
  const calls = await mountView('')
  await act(async () => typeInto(field(), ' zz9 '))
  await key(field(), 'Enter', { keyCode: 229 })
  assert.deepEqual(calls, [])
  await key(field(), 'Enter')
  assert.deepEqual(calls, [{ metric_field: 'zz9' }])
})

test('去重字段：失焦提交；与已提交值相同不提交', async () => {
  const calls = await mountView('pod')
  await act(async () => typeInto(field(), 'host'))
  await act(async () => field().dispatchEvent(new FocusEvent('focusout', { bubbles: true })))
  assert.deepEqual(calls, [{ metric_field: 'host' }])
  calls.length = 0
  await act(async () => typeInto(field(), 'pod'))
  await act(async () => field().dispatchEvent(new FocusEvent('focusout', { bubbles: true })))
  assert.deepEqual(calls, [])
})
