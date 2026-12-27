import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, cleanupDom, flush, mount, q } from './harness.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'
import { LogAnalyticsView } from '../../src/views/logs/LogAnalyticsView.tsx'

// R4-L-B 审查 Y1：去重字段输入部分文字后直接回车，要选中第一个「包含输入文字」的候选（与迁移前 antd AutoComplete 一致）。

afterEach(() => {
  cleanupDom()
  localStorage.clear()
})

type Params = { metric_field?: string }

async function mountView(calls: Params[]) {
  await mount(
    <AppProvider>
      <LogAnalyticsView
        data={null}
        loading={false}
        chartType="table"
        groupBy={['service']}
        metric="uniq"
        metricField=""
        limit={10}
        onParamsChange={(p) => calls.push(p as Params)}
        onDrillDown={() => {}}
      />
    </AppProvider>,
  )
  await flush(20)
}

const input = () => q('input[aria-label="去重字段"]') as HTMLInputElement

function typeInto(el: HTMLInputElement, text: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, text)
  el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertText', data: text.slice(-1) }))
}

async function typeAndEnter(text: string) {
  await act(async () => typeInto(input(), text))
  await flush(10)
  await act(async () => {
    input().dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
  })
  await flush(10)
}

for (const [typed, expected] of [
  ['na', 'namespace'], // 部分文字：选中第一个包含它的候选
  ['NA', 'namespace'], // 大小写不敏感
  ['pod', 'pod'], // 完整输入
  ['zzz', 'zzz'], // 无匹配：提交原文
] as const) {
  test(`去重字段：键入 ${typed} 回车 -> metric_field=${expected}`, async () => {
    const calls: Params[] = []
    await mountView(calls)
    await typeAndEnter(typed)
    assert.deepEqual(calls, [{ metric_field: expected }])
  })
}
