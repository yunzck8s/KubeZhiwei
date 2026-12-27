// RV-2 M1：SLO 目标弹窗在配置没加载完或加载失败时，「保存配置」必须禁用，否则会把全部域名 SLO 覆盖成默认值（迁移前就有）。
// 加载成功后保存的请求体与迁移前（Sla.tsx 原 SloConfigModal）逐字一致：default_slo = pct/100（6 位小数），domain_slos 过滤空域名。
import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, click, flush, mount, qa } from './harness.tsx'
import { SloConfigDialog } from '../../src/views/sla/SloConfigDialog.tsx'

const realFetch = globalThis.fetch
let calls: { method: string; path: string; body?: string }[] = []
let getMode: 'ok' | 'fail' | 'pending' = 'ok'

beforeEach(() => {
  calls = []
  getMode = 'ok'
  localStorage.clear()
  localStorage.setItem('kubea-token', 'not-a-real-token')
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    const method = (init?.method || 'GET').toUpperCase()
    calls.push({ method, path: url.pathname + url.search, body: typeof init?.body === 'string' ? init.body : undefined })
    const json = (status: number, payload: unknown) =>
      new Response(JSON.stringify(payload), { status, headers: { 'Content-Type': 'application/json' } })
    if (method === 'GET' && url.pathname.endsWith('/monitor/slo-config')) {
      if (getMode === 'pending') return new Promise<Response>(() => {})
      if (getMode === 'fail') return json(500, { msg: '读取失败' })
      return json(200, { msg: 'ok', data: { default_slo: 0.995, domain_slos: { 'a.example.com': 0.9995 } } })
    }
    return json(200, { msg: 'ok', data: {} })
  }) as typeof fetch
})
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

const confirmBtn = () => qa('button').find((b) => (b.textContent ?? '').includes('保存配置')) as HTMLButtonElement | undefined
const mountDialog = () => mount(<SloConfigDialog availableDomains={['a.example.com', 'b.example.com']} onClose={() => {}} onSaved={() => {}} />)
const writes = () => calls.filter((c) => c.method !== 'GET')

test('M1：配置还在加载时，保存配置禁用，点击不发请求', async () => {
  getMode = 'pending'
  await mountDialog()
  await flush(30)
  const btn = confirmBtn()
  assert.ok(btn, '确认钮存在')
  assert.equal(btn.disabled, true)
  await click(btn)
  await flush(20)
  assert.equal(writes().length, 0)
})

test('M1：加载失败时，保存配置禁用，点击不发 PUT', async () => {
  getMode = 'fail'
  await mountDialog()
  await flush(60)
  const btn = confirmBtn()
  assert.ok(btn, '确认钮存在')
  assert.equal(btn.disabled, true)
  await click(btn)
  await flush(20)
  assert.equal(writes().length, 0)
})

test('M1：加载成功后保存，请求体与迁移前逐字一致', async () => {
  await mountDialog()
  await flush(60)
  const btn = confirmBtn()
  assert.ok(btn)
  assert.equal(btn.disabled, false)
  await click(btn)
  await flush(30)
  const w = writes()
  assert.equal(w.length, 1)
  assert.equal(w[0].method, 'PUT')
  assert.ok(w[0].path.endsWith('/monitor/slo-config'))
  assert.equal(w[0].body, '{"default_slo":0.995,"domain_slos":{"a.example.com":0.9995}}')
})
