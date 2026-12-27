import test from 'node:test'
import assert from 'node:assert/strict'
import { act } from 'react'
import { registerHooks } from 'node:module'
import { cleanupDom, mount } from './harness.tsx'
import { useZhiweiStore as useStore } from '../../src/stores/useZhiweiStore.ts'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})

const { ZhiweiComposer } = await import('../../src/features/zhiwei/ZhiweiComposer.tsx')
const { McpToolDecisionCard } = await import('../../src/components/ai/McpToolDecisionCard.tsx')
const { SecretUpdateDecisionForm } = await import('../../src/components/ai/SecretUpdateDecisionForm.tsx')
const { SidecarCard } = await import('../../src/views/ai-settings/SidecarCard.tsx')
const { Toaster } = await import('../../src/components/ui/sonner.tsx')

const flush = (ms = 25) => act(() => new Promise<void>((r) => setTimeout(r, ms)))

const setTextareaValue = (el: HTMLTextAreaElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')!.set!.call(el, value)
  el.dispatchEvent(new Event('input', { bubbles: true }))
}

test('R2-CR-01: ZhiweiComposer disables Stop, Steer, and FollowUp when turn_id is empty during streaming', async () => {
  useStore.getState().setCurrentUser('alice', null)
  const sid = 'sess-no-tid'
  useStore.getState().setSessionDraftInput(sid, '测试草稿')
  const noop = () => {}
  const view = await mount(
    <ZhiweiComposer
      sessionId={sid}
      streaming
      turnId={null}
      providers={[]}
      providerId=""
      modelId=""
      effort="medium"
      effortPulseNonce={0}
      modelLocked={false}
      permissionMode="default"
      canBypassPermissions={false}
      usageMetrics={{ inputTokens: 0, outputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0 }}
      attachments={[]}
      uploading={false}
      onSteer={async () => true}
      onAddFiles={noop}
      onRemoveAttachment={noop}
      onSubmit={noop}
      onCancel={noop}
      onPickModel={noop}
      onPickEffort={noop}
      onChangePermissionMode={noop}
    />,
  )
  try {
    const stopBtn = view.container.querySelector<HTMLButtonElement>('button[aria-label="停止生成"]')!
    const steerBtn = view.container.querySelector<HTMLButtonElement>('button[aria-label="插话纠偏"]')!
    const followBtn = view.container.querySelector<HTMLButtonElement>('button[aria-label="排队追问"]')!
    assert.equal(stopBtn.disabled, true, '缺少 turn_id 时停止按钮必须禁用')
    assert.equal(steerBtn.disabled, true, '缺少 turn_id 时插话纠偏必须禁用')
    assert.equal(followBtn.disabled, true, '缺少 turn_id 时排队追问必须禁用')
    const textarea = view.container.querySelector('textarea')!
    await act(async () => setTextareaValue(textarea, '修改后草稿'))
    assert.equal(steerBtn.disabled, true)
  } finally {
    view.unmount()
    cleanupDom()
  }
})

test('R2-CR-01 & R2-CR-02: McpToolDecisionCard disables buttons/hotkeys without turnId, and SecretUpdateDecisionForm sends turn_id on prepare & commit', async () => {
  const origFetch = globalThis.fetch
  const calls: Array<{ url: string; body: Record<string, unknown> }> = []
  globalThis.fetch = (async (url: string | URL | Request, init?: RequestInit) => {
    const u = String(url)
    const body = typeof init?.body === 'string' ? JSON.parse(init.body) : {}
    calls.push({ url: u, body })
    if (u.includes('/secret-changes/prepare')) {
      return new Response(
        JSON.stringify({
          msg: 'ok',
          data: {
            ticket_id: 'tk-oob-1',
            expires_in_seconds: 300,
            cluster: 'c1',
            namespace: 'prod',
            name: 'db-secret',
            exists: true,
            immutable: false,
            secret_type: 'Opaque',
            existing_keys: ['PASSWORD'],
            requested_keys: ['PASSWORD'],
            format_hint: '',
            system_namespace: false,
            risk_level: 'low',
            risk_reasons: [],
          },
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    }
    if (u.includes('/commit')) {
      return new Response(
        JSON.stringify({
          msg: 'ok',
          data: {
            ticket_id: 'tk-oob-1',
            committed: true,
            cluster: 'c1',
            namespace: 'prod',
            name: 'db-secret',
            keys_updated: ['PASSWORD'],
            keys_deleted: [],
            sha256_prefix: 'abcd1234',
          },
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    }
    return new Response(JSON.stringify({ msg: 'ok', data: {} }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }) as typeof fetch

  try {
    // 1. McpToolDecisionCard without turnId: buttons disabled & A/S/D hotkeys do not call fetch
    const m1 = await mount(
      <McpToolDecisionCard
        item={{ tool_use_id: 'tu-no-tid', name: 'mcp__kubea__restart_deployment', input: { cluster: 'c1', namespace: 'ns', deployment: 'api' }, status: 'pending' }}
        sessionId="s1"
        onStale={() => {}}
      />,
    )
    await flush()
    const btns = Array.from(m1.container.querySelectorAll('button')).filter((b) =>
      /(拒绝|本会话放行|单次批准)/.test(b.textContent ?? ''),
    )
    assert.ok(btns.length >= 2)
    for (const b of btns) assert.equal((b as HTMLButtonElement).disabled, true)
    await act(async () => {
      document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', bubbles: true, cancelable: true }))
      document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 's', bubbles: true, cancelable: true }))
      document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'd', bubbles: true, cancelable: true }))
    })
    await flush()
    assert.equal(calls.filter((c) => c.url.includes('/confirm')).length, 0)
    m1.unmount()

    // 2. SecretUpdateDecisionForm without turnId: does not call prepare
    const m2 = await mount(
      <SecretUpdateDecisionForm
        sessionId="s1"
        toolUseId="tu-sec-0"
        input={{ cluster: 'c1', namespace: 'prod', name: 'db-secret', keys: ['PASSWORD'] }}
        onCommitted={() => {}}
      />,
    )
    await flush()
    assert.ok(m2.container.textContent?.includes('turn_id'))
    assert.equal(calls.filter((c) => c.url.includes('/prepare')).length, 0)
    m2.unmount()

    // 3. SecretUpdateDecisionForm WITH turnId: sends turn_id on BOTH prepare and commit
    let committedTicket = ''
    const m3 = await mount(
      <SecretUpdateDecisionForm
        sessionId="s1"
        turnId="turn-oob-9"
        toolUseId="tu-sec-1"
        input={{ cluster: 'c1', namespace: 'prod', name: 'db-secret', keys: ['PASSWORD'] }}
        onCommitted={(tk) => {
          committedTicket = tk
        }}
      />,
    )
    await flush(50)
    const pwdInput = m3.container.querySelector<HTMLInputElement>('input[aria-label="PASSWORD 的值"]')!
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(pwdInput, 's3cr3t!')
      pwdInput.dispatchEvent(new Event('input', { bubbles: true }))
    })
    const commitBtn = Array.from(m3.container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('安全写入 Secret 并批准'),
    )!
    await act(async () => {
      commitBtn.click()
    })
    await flush(40)
    const prepCall = calls.find((c) => c.url.includes('/secret-changes/prepare'))
    const commitCall = calls.find((c) => c.url.includes('/secret-changes/tk-oob-1/commit'))
    assert.equal(prepCall?.body.turn_id, 'turn-oob-9')
    assert.equal(commitCall?.body.turn_id, 'turn-oob-9')
    assert.equal(committedTicket, 'tk-oob-1')
    m3.unmount()
  } finally {
    globalThis.fetch = origFetch
    cleanupDom()
  }
})

test('R2-H-03: SidecarCard sends expected_version:0, migrates legacy claude->pi, fixes pi_disabled reset, and keeps loadedPiDisabled on resetAll', async () => {
  const origFetch = globalThis.fetch
  const putBodies: Array<Record<string, unknown>> = []
  let getPayload: Record<string, unknown> = {
    settings_version: 0,
    harness_engine: 'claude',
    pi_disabled: true,
  }
  globalThis.fetch = (async (url: string | URL | Request, init?: RequestInit) => {
    if (String(url).includes('/api/agent/sidecar-settings') && (!init?.method || init.method === 'GET')) {
      return new Response(JSON.stringify({ msg: 'ok', data: getPayload }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    if (String(url).includes('/api/agent/sidecar-settings') && init?.method === 'PUT') {
      putBodies.push(JSON.parse(String(init.body)))
      getPayload = { ...getPayload, ...JSON.parse(String(init.body)), settings_version: 1 }
      return new Response(JSON.stringify({ msg: 'ok', data: null }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    return new Response(JSON.stringify({ msg: 'ok', data: null }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })
  }) as typeof fetch

  const view = await mount(
    <>
      <Toaster />
      <SidecarCard />
    </>,
  )
  try {
    await flush(40)
    assert.ok(view.container.textContent?.includes('自动迁移为 Pi Agent'))

    // Toggle UI switch OFF without saving, then click "重置为默认" -> must still keep loadedPiDisabled (true)!
    const killSwitch = view.container.querySelector<HTMLButtonElement>('[aria-label="紧急禁用 Pi 引擎"]')!
    await act(async () => killSwitch.click())
    const resetAllBtn = Array.from(view.container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('重置为默认'),
    )!
    await act(async () => resetAllBtn.click())
    await flush(40)
    assert.equal(putBodies[0].expected_version, 0, 'settings_version === 0 必须显式发送 expected_version: 0')
    assert.equal(putBodies[0].pi_disabled, true, 'resetAll 必须依据已加载的 loadedPiDisabled 保留熔断')

    // Now simulate clicking per-field reset on pi_disabled when loadedPiDisabled === true, then Save -> must send clear_pi_disabled: true & migrate claude -> pi
    const perFieldResetBtn = Array.from(view.container.querySelectorAll('button')).find((b) =>
      b.textContent?.trim() === '重置',
    )!
    await act(async () => perFieldResetBtn.click())
    await flush(20)
    assert.ok(view.container.textContent?.includes('clear_pi_disabled'))

    const saveBtn = Array.from(view.container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('保存参数'),
    )!
    await act(async () => saveBtn.click())
    await flush(40)
    assert.equal(putBodies[1].expected_version, 1)
    assert.equal(putBodies[1].harness_engine, 'pi', '保存时必须将旧 claude 迁移为 pi')
    assert.equal(putBodies[1].pi_disabled, false)
    assert.equal(putBodies[1].clear_pi_disabled, true)
  } finally {
    globalThis.fetch = origFetch
    view.unmount()
    cleanupDom()
  }
})
