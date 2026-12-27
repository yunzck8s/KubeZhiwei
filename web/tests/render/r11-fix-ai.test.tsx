// R11-FIX-AI：Combobox 选项图标（RV-3 Y1）与工具审批卡的同步进行中守卫（RV-SEC R-4）。
import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { registerHooks } from 'node:module'
import { MemoryRouter } from 'react-router-dom'
import { act, cleanupDom, flush, key, mount, q, qa } from './harness.tsx'
import { Combobox } from '../../src/components/ui/combobox.tsx'
import { McpToolDecisionCard, type McpToolDecisionItem } from '../../src/components/ai/McpToolDecisionCard.tsx'
import { SecretUpdateDecisionForm } from '../../src/components/ai/SecretUpdateDecisionForm.tsx'
import { AuthProvider } from '../../src/context/AuthContext.tsx'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})

const { ModelsAndQuotaPanel } = await import('../../src/features/zhiwei/settings/ModelsAndQuotaPanel.tsx')
const { ModelSwitcherPopover } = await import('../../src/components/ai/ModelSwitcherPopover.tsx')

afterEach(() => cleanupDom())

const Logo = ({ id }: { id: string }) => <svg data-testid={`logo-${id}`} width="14" height="14" aria-hidden="true" />

test('R11-1: 单选 Combobox 选项图标：触发器显示已选项图标，下拉每行带图标，无图标项不占槽', async () => {
  const m = await mount(
    <Combobox
      aria-label="模型"
      value="b"
      options={[
        { value: 'a', label: 'MiniMax / M2', icon: <Logo id="a" /> },
        { value: 'b', label: 'DeepSeek / V4', icon: <Logo id="b" /> },
        { value: 'c', label: '无图标' },
      ]}
    />,
  )
  const group = q('[data-slot="input-group"]') as HTMLElement
  assert.ok(group.querySelector('[data-slot="combobox-icon"] [data-testid="logo-b"]'), '触发器显示已选项图标')
  assert.equal(group.querySelectorAll('[data-slot="combobox-icon"]').length, 1)
  const input = q('[data-slot="input-group-control"]') as HTMLInputElement
  assert.equal(input.value, 'DeepSeek / V4', '输入框里仍是纯文字标签')
  assert.ok(input.className.includes('text-ellipsis'), '有图标选项时文字窄宽省略')
  await act(async () => {
    ;(q('[data-slot="combobox-trigger"]') as HTMLElement).click()
  })
  await flush(30)
  const items = qa('[data-slot="combobox-item"]')
  assert.equal(items.length, 3)
  assert.ok(items[0].querySelector('[data-testid="logo-a"]'))
  assert.ok(items[1].querySelector('[data-testid="logo-b"]'))
  assert.equal(items[2].querySelector('[data-testid^="logo-"], svg:not(.lucide)'), null, '无图标项不带图标')
  m.unmount()
})

test('R11-2: 单选 Combobox 未选或选中项无图标时不渲染图标槽；没有任何图标的 Combobox 不加省略号类', async () => {
  const m = await mount(
    <Combobox aria-label="未选" value={null} options={[{ value: 'a', label: 'A', icon: <Logo id="a" /> }]} />,
  )
  assert.equal(q('[data-slot="combobox-icon"]'), null)
  m.unmount()
  const m2 = await mount(<Combobox aria-label="无图标" value="a" options={[{ value: 'a', label: 'A' }]} />)
  assert.equal(q('[data-slot="combobox-icon"]'), null)
  assert.ok(!(q('[data-slot="input-group-control"]') as HTMLElement).className.includes('text-ellipsis'))
  m2.unmount()
})

// ---------- McpToolDecisionCard 同步守卫 ----------
const realFetch = globalThis.fetch
let confirms: string[] = []
let releaseConfirm: (() => void) | null = null
let holdConfirm = false
beforeEach(() => {
  confirms = []
  holdConfirm = false
  releaseConfirm = null
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    if (url.split('?')[0] === '/api/agent/chat/confirm') {
      confirms.push(typeof init?.body === 'string' ? init.body : '')
      if (holdConfirm) await new Promise<void>((r) => (releaseConfirm = r))
    }
    return new Response(JSON.stringify({ msg: 'ok', data: {} }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }) as typeof fetch
})
afterEach(() => {
  releaseConfirm?.() // 断言失败时也放开挂起的请求，免得进程不退出
  globalThis.fetch = realFetch
})

const item: McpToolDecisionItem = {
  tool_use_id: 'tu-1',
  turnId: 'turn-1',
  name: 'mcp__kubea__restart_deployment',
  input: { cluster: 'c1', namespace: 'ns', deployment: 'api' },
  status: 'pending',
}
const card = (decided: unknown[] = []) => (
  <McpToolDecisionCard item={item} sessionId="sess-1" turnId="turn-1" onStale={() => {}} onDecided={(...a) => void decided.push(a)} />
)

test('R11-3: 快捷键 a 按一次发一次，请求体包含 turn_id', async () => {
  const decided: unknown[] = []
  const m = await mount(card(decided))
  await flush(10)
  await key(document.body, 'a')
  await flush(10)
  assert.deepEqual(confirms.map((b) => JSON.parse(b)), [{ session_id: 'sess-1', turn_id: 'turn-1', tool_use_id: 'tu-1', decision: 'allow' }])
  assert.equal(decided.length, 1)
  m.unmount()
})

test('R11-4: 按住 a / s 的自动重复（e.repeat）不再发第二次', async () => {
  const m = await mount(card())
  await flush(10)
  await key(document.body, 'a')
  await flush(10)
  await key(document.body, 'a', { repeat: true })
  await key(document.body, 's', { repeat: true })
  await flush(10)
  assert.equal(confirms.length, 1)
  m.unmount()
})

test('R11-5: 同一次渲染前连发两次 a（重渲染前 submitting 仍为 false），只发一次', async () => {
  holdConfirm = true
  const m = await mount(card())
  await flush(10)
  await act(async () => {
    for (let i = 0; i < 2; i++) document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', bubbles: true, cancelable: true }))
  })
  assert.equal(confirms.length, 1)
  releaseConfirm?.()
  await flush(10)
  assert.equal(confirms.length, 1)
  m.unmount()
})

test('R11-6: 拒绝框回车连按只发一次，请求体带原因；结束后可再次提交', async () => {
  holdConfirm = true
  const m = await mount(card())
  await flush(10)
  await key(document.body, 'd')
  const input = q('input') as HTMLInputElement
  assert.ok(input, '拒绝原因输入框已展开')
  await act(async () => {
    const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
    set.call(input, '不合适')
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
  await act(async () => {
    for (let i = 0; i < 2; i++) input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
  })
  assert.equal(confirms.length, 1)
  assert.deepEqual(JSON.parse(confirms[0]), { session_id: 'sess-1', turn_id: 'turn-1', tool_use_id: 'tu-1', decision: 'deny', reason: '不合适' })
  releaseConfirm?.()
  await flush(10)
  holdConfirm = false
  await act(async () => {
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
  })
  await flush(10)
  assert.equal(confirms.length, 2, '守卫在请求结束后复位')
  m.unmount()
})

test('应改-8 ModelsAndQuotaPanel / ModelSwitcherPopover：context_window 为 0 或负数时不渲染「0」', async () => {
  localStorage.setItem('kubea-token', 'not-a-real-token')
  const zeroProvider = {
    id: 'p1',
    name: 'Demo Provider',
    owner_scope: 'personal',
    enabled: true,
    base_url: 'https://example.invalid/v1',
    api_key: 'sk-***',
    quota_mode: 'unlimited',
    models: [
      { id: 'm-zero', label: 'ZeroCtxModel', context_window: 0, enabled: true },
      { id: 'm-ok', label: 'OkCtxModel', context_window: 128000, enabled: true },
    ],
  }
  const origFetch = globalThis.fetch
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    if (url.includes('/api/auth/me')) {
      return new Response(
        JSON.stringify({ user: { id: 'u1', username: 'dev', display_name: 'dev', status: 'active' }, is_super_admin: true, breakglass: false, platform_permissions: [], roles: [], cluster_grants: {} }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    }
    return new Response(JSON.stringify({ msg: 'ok', data: { items: [], providers: [zeroProvider] } }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }) as typeof fetch

  try {
    const m1 = await mount(
      <MemoryRouter>
        <AuthProvider>
          <ModelsAndQuotaPanel
            providers={[zeroProvider as never]}
            loading={false}
            templates={[]}
            myQuotaMap={new Map()}
            selectedModel="p1::m-zero"
            onSelectSubagent={() => {}}
            onReloadProviders={async () => {}}
          />
        </AuthProvider>
      </MemoryRouter>,
    )
    await flush(60)
    const chips = qa('.zw-model-chip')
    assert.equal(chips.length, 2)
    assert.equal(chips[0].querySelector('.zw-model-chip-ctx'), null, 'context_window === 0 不渲染 .zw-model-chip-ctx（避免显示 0）')
    assert.ok(chips[1].querySelector('.zw-model-chip-ctx')?.textContent, 'context_window > 0 正常渲染')
    m1.unmount()
    cleanupDom()

    const m2 = await mount(
      <ModelSwitcherPopover
        open
        providers={[zeroProvider as never]}
        selectedProviderId="p1"
        selectedModelId="m-zero"
        effort="medium"
        onSelectProviderModel={() => {}}
        onSelectEffort={() => {}}
        onOpenChange={() => {}}
      />,
    )
    await flush(30)
    assert.ok(document.body.textContent?.includes('选择模型即刻生效'), 'context_window === 0 时 ModelSwitcherPopover 显示兜底提示')
    m2.unmount()
  } finally {
    globalThis.fetch = origFetch
    localStorage.clear()
  }
})

test('应改-8 SecretUpdateDecisionForm：多行 Textarea、单行 PasswordInput、键名与新增键名均有带行号 aria-label 且不含明文', async () => {
  const origFetch = globalThis.fetch
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    if (url.includes('/secret-changes/prepare')) {
      return new Response(
        JSON.stringify({
          msg: 'ok',
          data: {
            ticket_id: 'tk-1',
            cluster: 'c1',
            namespace: 'prod',
            name: 'app-secret',
            operation: 'update',
            requested_keys: ['DB_PASS'],
          },
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    }
    return new Response(JSON.stringify({ msg: 'ok', data: {} }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }) as typeof fetch

  try {
    const m = await mount(
      <SecretUpdateDecisionForm
        sessionId="s1"
        turnId="turn-1"
        toolUseId="t1"
        input={{ cluster: 'c1', namespace: 'prod', name: 'app-secret', keys: ['DB_PASS'] }}
        onCommitted={() => {}}
      />,
    )
    await flush(60)
    assert.equal((q('input[aria-label="键名 1"]') as HTMLInputElement).value, 'DB_PASS')
    const pwdInput = q('input[aria-label="DB_PASS 的值"]') as HTMLInputElement
    assert.ok(pwdInput, '单行密码框有 DB_PASS 的值 aria-label')
    assert.equal(pwdInput.getAttribute('spellcheck'), 'false', '单行密码框关闭 spellCheck')
    assert.ok(q('input[aria-label="新增 Secret 键名"]'), '新增键名框有 aria-label')

    // 点「多行文本」切到 Textarea，应同样有带键名的 aria-label
    const toggleBtn = qa('button').find((b) => b.textContent?.trim() === '多行文本')
    assert.ok(toggleBtn)
    await act(async () => toggleBtn.click())
    const ta = q('textarea[aria-label="DB_PASS 的值"]') as HTMLTextAreaElement
    assert.ok(ta, '多行 Textarea 有 DB_PASS 的值 aria-label')

    // 点「添加键」新增一行空键名，值输入框应降级为「第 2 行的值」而不是「 的值」
    const addBtn = qa('button').find((b) => b.textContent?.trim() === '添加键')
    assert.ok(addBtn)
    await act(async () => addBtn.click())
    assert.ok(q('input[aria-label="键名 2"]'))
    assert.ok(q('input[aria-label="第 2 行的值"]'))
    m.unmount()
  } finally {
    globalThis.fetch = origFetch
  }
})
