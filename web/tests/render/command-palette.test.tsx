import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { MotionGlobalConfig } from 'motion/react'
import { act, cleanupDom, click, flush, mount, q } from './harness.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'
import { AuthProvider } from '../../src/context/AuthContext.tsx'
import { CommandPalette } from '../../src/components/layout/CommandPalette.tsx'

// 审查 Y9（J-11）：命令面板关闭后把焦点还给打开前的元素；焦点已被别处接走时不能再抢回来。
// 无 token：AuthProvider 不发请求，面板只用静态命令。

// happy-dom 没有真实的 Web Animations：motion 的进出场动画会被取消并抛 AbortError，甚至卡进死循环。测试里让动画直接跳到终态。
MotionGlobalConfig.skipAnimations = true

const realFetch = globalThis.fetch
beforeEach(() => {
  localStorage.clear()
  globalThis.fetch = (async () => new Response(JSON.stringify({ msg: 'ok', data: { items: [], total: 0 } }), { status: 200 })) as typeof fetch
})
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

function Host() {
  const [open, setOpen] = useState(false)
  return (
    <>
      <button id="opener" onClick={() => setOpen(true)}>
        打开
      </button>
      <button id="closer" onClick={() => setOpen(false)}>
        关闭
      </button>
      <input id="elsewhere" />
      <CommandPalette open={open} onClose={() => setOpen(false)} />
    </>
  )
}

async function mountHost() {
  const m = await mount(
    <MemoryRouter>
      <AppProvider>
        <AuthProvider>
          <Host />
        </AuthProvider>
      </AppProvider>
    </MemoryRouter>,
  )
  await flush(20)
  return m
}
const byId = (id: string) => document.getElementById(id) as HTMLElement

async function openFrom(opener: HTMLElement) {
  opener.focus()
  await click(opener)
  await flush(80) // 面板输入框 30ms 后取得焦点
  assert.ok(q('[role="dialog"][aria-label="全局命令与资源跳转中心"]'), 'palette is open')
  assert.equal(document.activeElement, q('[role="dialog"] input'), 'palette input took the focus')
}

test('输入法选词后的回车不会冒泡到 cmdk，Esc 在合成结束后关闭面板', async () => {
  await mountHost()
  await openFrom(byId('opener'))
  const input = q('[role="dialog"] input')!
  act(() => {
    input.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true }))
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
  })
  assert.ok(q('[role="dialog"]'))
  await flush(520)
  act(() => { input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })) })
  assert.equal(q('[role="dialog"]'), null)
})

test('J-11 closing the palette returns the focus to the element that opened it', async () => {
  const m = await mountHost()
  await openFrom(byId('opener'))
  await act(async () => byId('closer').click()) // 程序性关闭（真实场景是 Esc / 点遮罩 / 执行命令）
  await flush(80)
  assert.equal(q('[role="dialog"][aria-label="全局命令与资源跳转中心"]'), null, 'palette closed')
  assert.equal(document.activeElement, byId('opener'), 'focus is back on the opener')
  m.unmount()
})

test('J-11 if a command already moved the focus somewhere else, closing does not steal it back', async () => {
  const m = await mountHost()
  await openFrom(byId('opener'))
  byId('elsewhere').focus()
  // 命令执行后焦点交给了页面上的别处
  await act(async () => byId('closer').click())
  await flush(80)
  assert.equal(document.activeElement, byId('elsewhere'), 'focus stays where the command put it')
  m.unmount()
})
