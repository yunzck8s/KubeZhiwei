import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { MotionGlobalConfig } from 'motion/react'
import { act, cleanupDom, click, flush, mount, q, qa } from './harness.tsx'
import { NotifierModal } from '../../src/views/Settings.tsx'

// R4-APM-ML2：添加通知地址弹窗。校验错误在字段下面并聚焦、不发请求；提交请求体 trim 后与迁移前相同
MotionGlobalConfig.skipAnimations = true

const realFetch = globalThis.fetch
let calls: { method: string; path: string; body?: string }[] = []

beforeEach(() => {
  calls = []
  localStorage.clear()
  localStorage.setItem('kubea-token', 'not-a-real-token')
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    calls.push({ method: (init?.method || 'GET').toUpperCase(), path: url.pathname + url.search, body: typeof init?.body === 'string' ? init.body : undefined })
    return new Response(JSON.stringify({ msg: 'ok', data: {} }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }) as typeof fetch
})
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

const button = (label: string) => qa('button').find((b) => (b.textContent ?? '').trim() === label) as HTMLButtonElement | undefined

async function typeInto(input: HTMLInputElement, value: string) {
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
    setter.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

test('通知地址弹窗：地址为空时错误显示在字段下面并聚焦它，不发写请求', async () => {
  await mount(<NotifierModal onClose={() => {}} onCreated={() => {}} />)
  await flush(40)
  const input = q('#notifier-url') as HTMLInputElement
  assert.ok(input)
  await click(button('添加') ?? null)
  await flush(30)
  const err = q('[role=alert]')
  assert.equal(err?.textContent, '请填写 Webhook 地址')
  assert.equal(input.getAttribute('aria-invalid'), 'true')
  assert.equal(err?.closest('[data-slot=field]')?.contains(input), true, '错误文字与输入框在同一个 Field 里')
  assert.equal(document.activeElement, input, '焦点落在出错的输入框')
  assert.equal(calls.filter((c) => c.method !== 'GET').length, 0)
})

test('通知地址弹窗：提交请求体为 {type,url,remark}，url 与备注先 trim', async () => {
  let created = 0
  await mount(<NotifierModal onClose={() => {}} onCreated={() => created++} />)
  await flush(40)
  await typeInto(q('#notifier-url') as HTMLInputElement, '  https://qyapi.weixin.qq.com/x  ')
  await typeInto(q('#notifier-remark') as HTMLInputElement, '  值班群 ')
  await click(button('添加') ?? null)
  await flush(40)
  const post = calls.find((c) => c.method === 'POST')
  assert.ok(post, '发出了 POST')
  assert.equal(post!.path, '/api/notifiers')
  assert.deepEqual(JSON.parse(post!.body ?? '{}'), { type: 'wechat', url: 'https://qyapi.weixin.qq.com/x', remark: '值班群' })
  assert.equal(created, 1)
})
