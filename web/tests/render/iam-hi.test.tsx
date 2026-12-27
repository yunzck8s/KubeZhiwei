import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { MemoryRouter } from 'react-router-dom'
import { act, cleanupDom, click, flush, key, mount, q, qa } from './harness.tsx'
import { AuthProvider } from '../../src/context/AuthContext.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'
import { UsersView } from '../../src/views/iam/UsersView.tsx'
import { UserBindingsDrawer } from '../../src/views/iam/UserBindingsDrawer.tsx'
import { ProfileView } from '../../src/views/iam/ProfileView.tsx'
import { SCOPE_META } from '../../src/api/iam.ts'
import type { RoleItem, UserItem } from '../../src/api/iam.ts'
import { SCOPE_TONE } from '../../src/views/iam/iamTone.ts'

// R11 FIX-HI（RV-4 S1/S2/S4、RV-SEC R-4）：IAM 读屏名字、+N 标签、令牌明文弹窗、改密码防连发。

const realFetch = globalThis.fetch
let calls: { method: string; path: string; body: string }[] = []
beforeEach(() => {
  localStorage.clear()
  calls = []
})
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
const ME = {
  user: { id: 'u1', username: 'admin', display_name: 'admin', status: 'active' },
  is_super_admin: true,
  breakglass: false,
  platform_permissions: ['*'],
  roles: [],
  cluster_grants: {},
}
const ROLE = (id: string, scope: 'platform' | 'cluster' | 'namespace'): RoleItem => ({ id, code: id, name: `角色-${id}`, scope_level: scope, is_builtin: false, permissions: [] })
const BIND = (n: number) => ({ id: `b${n}`, role_id: `r${n}`, role_name: `角色-r${n}`, scope_type: 'platform' as const })
const USER: UserItem = {
  id: 'u2',
  username: 'dev',
  display_name: 'dev',
  status: 'active',
  roles: [BIND(1), BIND(2), BIND(3), BIND(4)],
  bindings_count: 4,
}

function installFetch(handlers: Record<string, (init?: RequestInit) => Response | Promise<Response>> = {}) {
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    const method = (init?.method ?? 'GET').toUpperCase()
    calls.push({ method, path: url.pathname, body: typeof init?.body === 'string' ? init.body : '' })
    const h = handlers[`${method} ${url.pathname}`]
    if (h) return h(init)
    if (url.pathname === '/api/auth/me') return json(ME)
    if (url.pathname === '/api/iam/users') return json({ items: [USER], total: 1 })
    if (url.pathname === '/api/iam/roles') return json([ROLE('r1', 'platform'), ROLE('r2', 'cluster'), ROLE('r3', 'namespace')])
    if (url.pathname === '/api/iam/clusters') return json([{ name: 'c1' }])
    if (url.pathname === '/api/auth/tokens' || url.pathname === '/api/auth/sessions') return json([])
    if (url.pathname.endsWith('/bindings')) return json([])
    return json({ msg: 'ok', data: { items: [], total: 0 } })
  }) as typeof fetch
}

async function mountWith(ui: React.ReactElement, handlers?: Parameters<typeof installFetch>[0], settle = 200) {
  installFetch(handlers)
  localStorage.setItem('kubea-token', 'not-a-real-token')
  await mount(
    <AuthProvider>
      <AppProvider>
        <MemoryRouter>{ui}</MemoryRouter>
      </AppProvider>
    </AuthProvider>,
  )
  await flush(settle)
}

const btns = () => qa('button') as HTMLButtonElement[]
const byText = (t: string) => btns().find((b) => b.textContent?.trim() === t)

// ---- S1：「+N」标签不是 Tab 停靠点 / 手形 ----
test('S1 用户页「+N」标签：无 role=button、无 tabindex，读屏文本带完整清单', async () => {
  await mountWith(<UsersView />)
  const tag = qa('span').find((s) => /^\+2$/.test(s.textContent?.trim() ?? ''))
  assert.ok(tag, '找到「+2」标签')
  const chain: Element[] = []
  for (let el: Element | null = tag; el && el.tagName !== 'TD'; el = el.parentElement) chain.push(el)
  for (const el of chain) {
    assert.notEqual(el.getAttribute('role'), 'button', `${el.tagName}.${el.className} 不应是 role=button`)
    assert.equal(el.hasAttribute('tabindex'), false, `${el.tagName}.${el.className} 不应有 tabindex`)
  }
  const cell = tag.closest('td')!
  assert.match(cell.textContent ?? '', /另有授权：.*角色-r3.*角色-r4/, '完整清单留给读屏')
})

// ---- S3：作用域色调只有 iamTone.ts 一份来源 ----
test('S3 SCOPE_META 每项只有 label；SCOPE_TONE 覆盖同一组作用域', () => {
  for (const scope of ['platform', 'cluster', 'namespace'] as const) {
    assert.deepEqual(Object.keys(SCOPE_META[scope]), ['label'])
  }
  assert.deepEqual(Object.keys(SCOPE_TONE).sort(), Object.keys(SCOPE_META).sort())
})

// ---- S2：授权抽屉每行读屏名字带行号 ----
test('S2 授权抽屉：每行「覆盖全部命名空间」开关与作用域按钮组的名字带行号', async () => {
  const bindings = [
    { id: 'b1', role_id: 'r2', role_name: '角色-r2', scope_type: 'cluster', cluster: 'c1', all_namespaces: true },
    { id: 'b2', role_id: 'r3', role_name: '角色-r3', scope_type: 'namespace', cluster: 'c1', namespace: 'prod', all_namespaces: false },
  ]
  await mountWith(
    <UserBindingsDrawer user={USER} open roles={[ROLE('r1', 'platform'), ROLE('r2', 'cluster'), ROLE('r3', 'namespace')]} onClose={() => {}} onSaved={() => {}} />,
    { 'GET /api/iam/users/u2/bindings': () => json(bindings) },
    300,
  )
  const switches = qa('[role="switch"]')
  assert.equal(switches.length, 2)
  assert.deepEqual(
    switches.map((s) => s.getAttribute('aria-label')),
    ['覆盖全部命名空间 1', '覆盖全部命名空间 2'],
  )
  const groups = qa('[data-cds="SegmentedControl"]')
  assert.deepEqual(
    groups.map((g) => g.getAttribute('aria-label')),
    ['作用域类型 1', '作用域类型 2'],
  )
})

// ---- S4：令牌明文弹窗只有「我已妥善保存」能关 ----
async function issueToken() {
  await mountWith(<ProfileView />, {
    'POST /api/auth/tokens': () => json({ token: 'FAKE-PAT-SECRET-1234567890', item: { id: 't1', name: 'ci' } }),
  })
  // 个人令牌在页签里；直接找「创建令牌」，找不到先切页签
  let open = byText('创建令牌')
  if (!open) {
    const tab = qa('[role="tab"]').find((t) => /令牌/.test(t.textContent ?? ''))
    assert.ok(tab, '令牌页签')
    await click(tab!)
    await flush(100)
    open = byText('创建令牌')
  }
  assert.ok(open, '创建令牌按钮')
  await click(open!)
  await flush(100)
  const nameInput = q('input[placeholder="如 gitlab-ci-deploy"]') as HTMLInputElement
  assert.ok(nameInput, '令牌名称输入框')
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
    setter.call(nameInput, 'ci')
    nameInput.dispatchEvent(new Event('input', { bubbles: true }))
  })
  await click(byText('签发令牌')!)
  await flush(150)
}

test('S4 令牌明文弹窗：Esc 与点遮罩都不关，点「我已妥善保存」才关', async () => {
  await issueToken()
  const shown = () => (document.body.textContent ?? '').includes('FAKE-PAT-SECRET-1234567890')
  assert.ok(shown(), '明文已显示')
  await key(window as unknown as Document, 'Escape')
  await flush(50)
  assert.ok(shown(), 'Esc 后仍显示')
  const overlay = q('[data-slot="dialog-overlay"]')
  assert.ok(overlay, '遮罩')
  await click(overlay)
  await flush(50)
  assert.ok(shown(), '点遮罩后仍显示')
  await click(byText('我已妥善保存')!)
  await flush(320)
  assert.equal(shown(), false, '点「我已妥善保存」后关闭')
})

// ---- R-4：改密码回车连发只发一次 PUT ----
test('R-4 改密码：同一帧内连续提交两次，只发一次 PUT /api/auth/password', async () => {
  let release: (() => void) | undefined
  const gate = new Promise<void>((r) => (release = r))
  await mountWith(<ProfileView />, {
    'PUT /api/auth/password': async () => {
      await gate
      return json({ ok: true })
    },
  })
  const pwdTab = qa('[role="tab"]').find((t) => /密码/.test(t.textContent ?? ''))
  assert.ok(pwdTab, '修改密码页签')
  await click(pwdTab!)
  await flush(100)
  const setValue = async (el: HTMLInputElement, v: string) =>
    act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, v)
      el.dispatchEvent(new Event('input', { bubbles: true }))
    })
  const inputs = qa('form input') as HTMLInputElement[]
  assert.equal(inputs.length >= 3, true, '三个密码框')
  await setValue(inputs[0], 'old-password-1')
  await setValue(inputs[1], 'new-password-2')
  await setValue(inputs[2], 'new-password-2')
  const form = q('form') as HTMLFormElement
  // 同一个 act 里连提交两次：模拟回车连发（第二次发生时 React 还没重渲染，state 里的 pwdSubmitting 仍是 false）
  await act(async () => {
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  })
  assert.equal(calls.filter((c) => c.method === 'PUT' && c.path === '/api/auth/password').length, 1)
  release?.()
  await flush(100)
  // 放行后再提交一次是允许的（标志已复位）
  await setValue(inputs[0], 'new-password-2')
  await setValue(inputs[1], 'new-password-3')
  await setValue(inputs[2], 'new-password-3')
  await act(async () => {
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  })
  await flush(50)
  assert.equal(calls.filter((c) => c.method === 'PUT' && c.path === '/api/auth/password').length, 2)
})
