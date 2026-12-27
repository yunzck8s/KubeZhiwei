import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { toast } from 'sonner'
import { act, cleanupDom, click, flush, key, mount, q, qa } from './harness.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'
import { ClusterNsPicker } from '../../src/components/layout/ClusterNsPicker.tsx'

// R3b 审查 M-1 / M-2：顶栏命名空间选择器的键盘逻辑与只读口径，原来只有一次性 CDP 脚本验证过，这里落进仓库。
// 数据来自真实 AppProvider（无 AuthProvider：走 localStorage 的 token / role 口径），fetch 换成桩。

const NS = ['default', 'kube-system', 'prod', 'prod-gateway', 'staging']
const realFetch = globalThis.fetch
const realToastError = toast.error
let writes: string[] = [] // 桩 fetch 收到的非 GET 请求（method + path）
let toasts: string[] = []

function installFetch() {
  const json = (data: unknown) => new Response(JSON.stringify({ msg: 'ok', data }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    if (init?.method && init.method !== 'GET') writes.push(`${init.method} ${url.pathname} ${String(init.body ?? '')}`)
    if (url.pathname === '/api/k8s/clusters') return json(['c1'])
    if (url.pathname === '/api/k8s/namespaces') return json({ items: NS.map((n) => ({ metadata: { name: n } })), total: NS.length })
    return json({ items: [], total: 0 })
  }) as typeof fetch
}

beforeEach(() => {
  localStorage.clear()
  localStorage.setItem('kubea-token', 'not-a-real-token')
  localStorage.setItem('kubea-cluster', 'c1')
  writes = []
  toasts = []
  toast.error = ((content: unknown) => {
    toasts.push(String(content))
    return 1
  }) as typeof toast.error
  installFetch()
})
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
  toast.error = realToastError
})

const trigger = () => q('.cds-ns-picker') as HTMLElement
const search = () => q('input[role="combobox"][aria-label="过滤命名空间"]') as HTMLInputElement
const rows = () => qa('#kubea-ns-listbox [role="option"]')
const valueText = () => trigger().querySelector('.cds-ns-picker-value')?.textContent
const activeId = () => search()?.getAttribute('aria-activedescendant')
const nameOf = (el: Element | null) => el?.querySelector('span')?.textContent

async function mountPicker() {
  const m = await mount(
    <AppProvider>
      <ClusterNsPicker />
    </AppProvider>,
  )
  await flush(20)
  return m
}
async function openPanel() {
  await click(trigger())
  await flush(40)
  assert.ok(search(), 'panel opened (search box present)')
}
function typeInto(el: HTMLInputElement, text: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, text)
  el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertText', data: text.slice(-1) }))
}
async function type(text: string) {
  await act(async () => typeInto(search(), text))
  await flush(10)
}
async function press(k: string, init: KeyboardEventInit & { keyCode?: number } = {}): Promise<KeyboardEvent> {
  const ev = new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, ...init })
  if (init.keyCode !== undefined) Object.defineProperty(ev, 'keyCode', { value: init.keyCode })
  await act(async () => {
    search().dispatchEvent(ev)
  })
  await flush(10)
  return ev
}

test('M-2 readonly account: panel has no create entry and no delete buttons, only star toggles', async () => {
  localStorage.setItem('kubea-role', 'readonly')
  const m = await mountPicker()
  await openPanel()
  assert.ok(rows().length >= NS.length, 'rows rendered')
  assert.ok(!(document.body.textContent ?? '').includes('新建命名空间'), 'no create entry for a readonly account')
  assert.equal(qa('button[aria-label^="删除命名空间"]').length, 0, 'no delete buttons')
  assert.ok(qa('button[aria-label^="设为常用"]').length > 0, 'favourite stars (personal, local) stay')
  m.unmount()
})

test('M-2 writable account: create entry is a keyboard-focusable button; delete only on non-system namespaces', async () => {
  const m = await mountPicker()
  await openPanel()
  const create = qa('[role="button"]').find((el) => el.textContent?.includes('新建命名空间'))
  assert.ok(create, 'create entry present')
  assert.equal(create.getAttribute('tabindex'), '0', 'reachable with Tab (审查 J-10)')
  assert.equal(create.getAttribute('aria-selected'), null, 'it is a button, not an option outside the listbox')
  const deletable = qa('button[aria-label^="删除命名空间"]').map((b) => b.getAttribute('aria-label'))
  assert.deepEqual(deletable.toSorted(), ['删除命名空间 prod', '删除命名空间 prod-gateway', '删除命名空间 staging'].toSorted(), 'default / kube-system have no delete button')
  m.unmount()
})

test('M-2 keyboard: filter, ArrowDown highlights (aria-activedescendant), Enter selects and closes the panel', async () => {
  const m = await mountPicker()
  await openPanel()
  await type('pr')
  assert.deepEqual(rows().map(nameOf), ['全部命名空间', 'prod', 'prod-gateway'])
  await press('ArrowDown')
  await press('ArrowDown')
  const id = activeId()
  assert.ok(id, 'aria-activedescendant set')
  assert.equal(nameOf(document.getElementById(id)), 'prod', 'ArrowDown x2 from nothing: 全部命名空间 -> prod')
  const ev = await press('Enter', { keyCode: 13 })
  assert.equal(ev.defaultPrevented, false)
  await flush(320)
  assert.equal(valueText(), 'prod', 'trigger shows the picked namespace')
  assert.equal(search(), null, 'panel closed')
  m.unmount()
})

test('M-2 keyboard: Enter with a filter and no highlight picks the first match, never the 全部 row', async () => {
  const m = await mountPicker()
  await openPanel()
  await type('stag')
  await press('Enter', { keyCode: 13 })
  await flush(30)
  assert.equal(valueText(), 'staging')
  m.unmount()
})

test('M-2 IME: Enter while composing does not pick anything', async () => {
  const m = await mountPicker()
  await openPanel()
  await type('pr')
  await press('ArrowDown')
  await press('ArrowDown')
  await press('Enter', { keyCode: 229, isComposing: true })
  assert.ok(search(), 'panel still open')
  assert.equal(valueText(), '全部', 'nothing selected')
  m.unmount()
})

test('M-1: closing the panel by mouse clears the keyboard highlight, so a later Enter cannot pick a stale row', async () => {
  const m = await mountPicker()
  await openPanel()
  await press('ArrowDown') // 全部
  await press('ArrowDown') // default
  assert.ok(activeId(), 'a row is highlighted')
  const staging = rows().find((r) => nameOf(r) === 'staging')!
  await click(staging) // 程序性关闭：受控 open=false，Popover 不会回调 onOpenChange
  await flush(320)
  assert.equal(valueText(), 'staging')
  await openPanel()
  assert.equal(activeId(), null, 'no stale aria-activedescendant after reopening')
  assert.equal(qa('#kubea-ns-listbox [data-active="true"]').length, 0, 'no stale highlighted row')
  await press('Enter', { keyCode: 13 })
  assert.equal(valueText(), 'staging', 'Enter with nothing highlighted and no query does nothing')
  assert.ok(search(), 'panel still open')
  m.unmount()
})

// 审查 Y9（J-10）：删除确认弹窗的两条保护。入口是面板里的删除钮，弹窗打开后面板已收起。
async function openDeleteDialog(ns: string) {
  await openPanel()
  await click(q(`button[aria-label="删除命名空间 ${ns}"]`))
  await flush(40)
  assert.ok(q('[data-cds="ConfirmationDialog"]'), 'delete confirmation is open')
}
const confirmButton = () => qa('[data-cds="ConfirmationDialog"] button').find((b) => b.textContent?.trim() === '删除') as HTMLElement

test('Y9 delete confirmation (writable account): confirming sends the DELETE', async () => {
  const m = await mountPicker()
  await openDeleteDialog('staging')
  await click(confirmButton())
  await flush(40)
  assert.equal(writes.length, 1)
  assert.match(writes[0], /^DELETE \/api\/k8s\/namespace\/del .*"staging"/)
  m.unmount()
})

test('Y9 delete confirmation: the account turning readonly while the dialog is open sends no request and says why', async () => {
  const m = await mountPicker()
  await openDeleteDialog('staging')
  localStorage.setItem('kubea-role', 'readonly')
  // 无 AuthProvider 时 canWriteNs 在渲染时读 localStorage：重渲染一次，等价于账号信息刷新
  await act(async () => m.root.render(<AppProvider><ClusterNsPicker /></AppProvider>))
  await click(confirmButton())
  await flush(40)
  assert.deepEqual(writes, [], 'no DELETE was sent')
  assert.deepEqual(toasts, ['当前账号没有该集群的命名空间写权限'])
  m.unmount()
})

test('Y9 delete confirmation: Esc closes it and focus goes back to the namespace trigger (the panel is already gone)', async () => {
  const m = await mountPicker()
  await openDeleteDialog('staging')
  await key(document, 'Escape')
  await flush(320)
  assert.equal(q('[data-cds="ConfirmationDialog"]'), null, 'dialog closed')
  assert.equal(document.activeElement, trigger(), 'focus is back on the namespace trigger, not body')
  assert.deepEqual(writes, [])
  m.unmount()
})
