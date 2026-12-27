import test from 'node:test'
import assert from 'node:assert/strict'
import { act } from 'react'
import { registerHooks } from 'node:module'
import { cleanupDom, mount } from './harness.tsx'
import { NEW_SESSION_ID, useZhiweiStore as useStore } from '../../src/stores/useZhiweiStore.ts'
import type { AiTemplate, SteerMode } from '../../src/api/ai.ts'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})

const { ZhiweiComposer } = await import('../../src/features/zhiwei/ZhiweiComposer.tsx')
const { ProviderModal } = await import('../../src/views/ai-settings/ProviderModal.tsx')
const { SidecarCard } = await import('../../src/views/ai-settings/SidecarCard.tsx')
const { Toaster } = await import('../../src/components/ui/sonner.tsx')
const { ThinkingAccordion } = await import('../../src/components/ai/ThinkingAccordion.tsx')
const { StreamdownMessage } = await import('../../src/features/zhiwei/StreamdownMessage.tsx')
const { MediaLightboxProvider } = await import('../../src/components/cds/MediaLightboxViewer.tsx')
const { emptyBuffers, flushSessionDeltaBuffer, processZhiweiSseEvent } = await import('../../src/features/zhiwei/zhiweiStreamProcessor.ts')
const { isHarnessUnsupportedError, steerChat, SteerChatError } = await import('../../src/api/ai.ts')

const setTextareaValue = (el: HTMLTextAreaElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')!.set!.call(el, value)
  el.dispatchEvent(new Event('input', { bubbles: true }))
}

test('ZhiweiComposer 流式期：显示队列胶囊，保留停止按钮，支持插话纠偏/排队追问并在 409/false 时保留草稿', async () => {
  useStore.getState().setCurrentUser('alice', null)
  const sid = 'sess-steer-ui'
  useStore.getState().setSessionDraftInput(sid, '')
  const calls: Array<{ text: string; mode: SteerMode }> = []
  let nextResult = true
  const noop = () => {}

  const view = await mount(
      <ZhiweiComposer
      sessionId={sid}
      streaming
      turnId="turn-1"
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
      steerQueue={['改查网关 502']}
      followUpQueue={['整理处置步骤']}
      onSteer={async (text, mode) => {
        calls.push({ text, mode })
        if (nextResult) useStore.getState().setSessionDraftInput(sid, '')
        return nextResult
      }}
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
    // 队列胶囊可见
    const queueBar = view.container.querySelector('[data-cds="ComposerPendingQueues"]')
    assert.ok(queueBar, '应渲染待处理队列胶囊栏')
    assert.ok(queueBar.textContent?.includes('改查网关 502'))
    assert.ok(queueBar.textContent?.includes('整理处置步骤'))
    assert.ok(queueBar.textContent?.includes('2 条待处理'))

    // 停止按钮保持可点击
    const stopBtn = view.container.querySelector<HTMLButtonElement>('button[aria-label="停止生成"]')
    assert.ok(stopBtn && !stopBtn.disabled, '流式期停止按钮必须保持可用')

    const steerBtn = view.container.querySelector<HTMLButtonElement>('button[aria-label="插话纠偏"]')!
    const followBtn = view.container.querySelector<HTMLButtonElement>('button[aria-label="排队追问"]')!
    assert.ok(steerBtn && followBtn)
    assert.equal(steerBtn.disabled, true, '空草稿时禁用插话纠偏')

    // 输入草稿并点击插话纠偏（成功 → 清空）
    const textarea = view.container.querySelector('textarea')!
    await act(async () => {
      setTextareaValue(textarea, '先看 ingress controller 事件')
    })
    assert.equal(steerBtn.disabled, false)
    await act(async () => {
      steerBtn.click()
      await Promise.resolve()
    })
    assert.deepEqual(calls, [{ text: '先看 ingress controller 事件', mode: 'steer' }])
    assert.equal(useStore.getState().draftsById[sid], '', '由调用方 steerMessage 校验代次后清空草稿')

    // 模拟 409 harness_unsupported（返回 false → 保留草稿）
    nextResult = false
    await act(async () => {
      setTextareaValue(textarea, '回合结束后请输出总结')
    })
    await act(async () => {
      followBtn.click()
      await Promise.resolve()
    })
    assert.deepEqual(calls[1], { text: '回合结束后请输出总结', mode: 'follow_up' })
    assert.equal(useStore.getState().draftsById[sid], '回合结束后请输出总结', '失败/409 时必须保留草稿')
    assert.equal(useStore.getState().draftsById[NEW_SESSION_ID] ?? '', '')
  } finally {
    view.unmount()
    cleanupDom()
  }
})

test('ProviderModal：选择 OpenAI 兼容快捷预设后锁定 Authorization: Bearer 并隐藏 x-api-key 下拉', async () => {
  const customTpl: AiTemplate = {
    template: 'custom',
    vendor: 'custom',
    vendor_name: '自定义',
    name: '自定义网关',
    base_url: 'https://api.example.com/anthropic',
    auth_style: 'api_key',
    api_protocol: 'anthropic-messages',
    editable_base_url: true,
    can_fetch_models: true,
    models: [],
    doc: '自定义兼容网关',
  }
  const view = await mount(
    <ProviderModal templates={[customTpl]} scope="platform" onClose={() => {}} onSaved={() => {}} />,
  )
  try {
    const body = document.body
    assert.ok(body.textContent?.includes('API 协议'), '应展示 API 协议选择器')
    assert.ok(body.querySelector('button[aria-label="鉴权方式"]'), 'Anthropic 协议下应展示鉴权方式选择器')
    assert.ok(!/azure/i.test(body.textContent ?? ''), 'Phase 2 不应包含 Azure OpenAI 预设')

    const vllmBtn = Array.from(body.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'vLLM')
    assert.ok(vllmBtn, '应渲染 vLLM 快捷预设按钮')
    await act(async () => {
      vllmBtn.click()
    })
    assert.equal(body.querySelector('button[aria-label="鉴权方式"]'), null, 'OpenAI 协议下应隐藏 x-api-key 选择器')
    assert.ok(
      body.textContent?.includes('OpenAI 协议固定使用 Authorization: Bearer 鉴权'),
      '应显示 Bearer 固定鉴权提示',
    )
    const baseUrlInput = body.querySelector<HTMLInputElement>('input[name="baseUrl"]')
    assert.equal(baseUrlInput?.value, 'http://localhost:8000/v1')
  } finally {
    view.unmount()
    cleanupDom()
  }
})

test('SidecarCard：展示并保存 harness_engine 与 pi_disabled 紧急熔断开关', async () => {
  const origFetch = globalThis.fetch
  const savedBodies: Array<Record<string, unknown>> = []
  globalThis.fetch = (async (url: string | URL | Request, init?: RequestInit) => {
    if (String(url).includes('/api/agent/sidecar-settings') && (!init?.method || init.method === 'GET')) {
      return new Response(
        JSON.stringify({ msg: 'ok', data: { harness_engine: 'pi', pi_disabled: true } }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    }
    if (String(url).includes('/api/agent/sidecar-settings') && init?.method === 'PUT') {
      savedBodies.push(JSON.parse(String(init.body)))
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
    await act(async () => {
      await new Promise((r) => setTimeout(r, 20))
    })
    assert.ok(
      view.container.textContent?.includes('会话统一使用 Pi Agent。紧急禁用后，历史会话仍可查看。'),
      '应渲染引擎路由与紧急禁用状态说明',
    )
    assert.equal(view.container.querySelector('[aria-label="新建会话默认引擎"]'), null)
    assert.equal(view.container.querySelector('strong')?.textContent, 'Pi Agent')
    const killSwitch = view.container.querySelector('[aria-label="紧急禁用 Pi 引擎"]')
    assert.ok(killSwitch)
    assert.equal(killSwitch.getAttribute('aria-checked'), 'true')
    const toolSearch = view.container.querySelector<HTMLButtonElement>('[aria-label="启用 Tool Search 按需检索"]')
    assert.ok(toolSearch)
    assert.equal(toolSearch.getAttribute('aria-checked'), 'true', '未设置时应默认开启 Tool Search')
    await act(async () => toolSearch.click())
    assert.equal(toolSearch.getAttribute('aria-checked'), 'false')

    const saveBtn = Array.from(view.container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('保存参数'),
    )
    assert.ok(saveBtn)
    await act(async () => {
      saveBtn.click()
      await new Promise((r) => setTimeout(r, 20))
    })
    assert.equal(savedBodies.length, 1)
    assert.equal(savedBodies[0].harness_engine, 'pi')
    assert.equal(savedBodies[0].pi_disabled, true)
    assert.equal(savedBodies[0].enable_tool_search, false, '必须保留显式关闭')
  } finally {
    globalThis.fetch = origFetch
    view.unmount()
    cleanupDom()
  }
})

test('processZhiweiSseEvent：处理 queue_update 并在 done 后清空队列', () => {
  useStore.getState().setCurrentUser('bob', null)
  const sid = 'sess-sse-q'
  const sidRef = { current: sid }
  const bufs = new Map([[sid, emptyBuffers()]])
  const deps = {
    buffersMap: bufs,
    getBuf: (id: string) => bufs.get(id) ?? emptyBuffers(),
    scheduleFlush: () => {},
    onLoadSessions: () => {},
    onUpdateSessionTitle: () => {},
    onEffortNote: () => {},
    onBumpArtifactNonce: () => {},
  }
  processZhiweiSseEvent(sidRef, 'queue_update', { steering: ['看 OOM'], follow_up: ['生成报告'] }, 2000, deps)
  const after = useStore.getState().sessionsById[sid]
  assert.deepEqual(after.steerQueue, ['看 OOM'])
  assert.deepEqual(after.followUpQueue, ['生成报告'])

  processZhiweiSseEvent(sidRef, 'done', {}, 2001, deps)
  const cleared = useStore.getState().sessionsById[sid]
  assert.deepEqual(cleared.steerQueue, [])
  assert.deepEqual(cleared.followUpQueue, [])
})

test('steerChat：POST 参数与 HTTP 409 harness_unsupported 状态码/code 保留', async () => {
  const calls: Array<{ url: string; init?: RequestInit }> = []
  const origFetch = globalThis.fetch
  const origStorage = globalThis.localStorage
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: { getItem: () => 'tok-test', setItem: () => {}, removeItem: () => {} },
  })
  globalThis.fetch = (async (url: string | URL | Request, init?: RequestInit) => {
    calls.push({ url: String(url), init })
    if (calls.length === 1) {
      return new Response(JSON.stringify({ msg: 'ok', data: null }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    return new Response(JSON.stringify({ error: 'harness_unsupported' }), {
      status: 409,
      headers: { 'Content-Type': 'application/json' },
    })
  }) as typeof fetch

  try {
    await steerChat({ session_id: 's-pi-1', message: '改查 ingress 日志', mode: 'steer' })
    assert.equal(calls[0].url, '/api/agent/chat/steer')
    assert.equal(calls[0].init?.method, 'POST')
    assert.deepEqual(JSON.parse(String(calls[0].init?.body)), {
      session_id: 's-pi-1',
      message: '改查 ingress 日志',
      mode: 'steer',
    })

    let caught: unknown
    try {
      await steerChat({ session_id: 's-claude-1', message: '追问', mode: 'follow_up' })
    } catch (e) {
      caught = e
    }
    assert.ok(caught instanceof SteerChatError)
    assert.equal(caught.status, 409)
    assert.equal(caught.code, 'harness_unsupported')
    assert.equal(isHarnessUnsupportedError(caught), true)
    assert.equal(isHarnessUnsupportedError(new SteerChatError('err', 500, 'internal')), false)
  } finally {
    globalThis.fetch = origFetch
    Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: origStorage })
  }
})

test('连续思考和正文增量仅在首字、阶段变化和批量刷新时通知订阅者', () => {
  const sid = 'sse-delta'
  useStore.getState().setCurrentUser('delta-user', null)
  useStore.getState().updateSessionRuntime(sid, (prev) => ({
    ...prev, messages: [{ role: 'assistant', text: '', tools: [], confirms: [], streaming: true }],
  }))
  const buf = emptyBuffers()
  const emit = (event: string, text: string, ts: number) =>
    processZhiweiSseEvent({ current: sid }, event, { text }, ts, {
      buffersMap: new Map([[sid, buf]]), getBuf: () => buf, scheduleFlush: () => {},
      onLoadSessions: () => {}, onUpdateSessionTitle: () => {}, onEffortNote: () => {}, onBumpArtifactNonce: () => {},
    })
  const runtime = () => useStore.getState().sessionsById[sid]
  emit('thinking_delta', '思', 1000)
  const thinking = runtime()
  emit('thinking_delta', '考', 1001)
  assert.equal(runtime(), thinking)
  emit('message_delta', '正', 1002)
  const writing = runtime()
  assert.equal(writing.messages[0].thinking, '思考')
  emit('message_delta', '文', 1003)
  assert.equal(runtime(), writing)
  flushSessionDeltaBuffer(sid, buf)
  assert.equal(runtime().messages[0].text, '正文')
  assert.equal(runtime().messages[0].firstDeltaAt, 1000)
})

test('思考区小幅上滚后，即使仍在距底 32px 内，紧随的增量也不得抢滚动', async () => {
  const ui = (text: string) => <ThinkingAccordion text={text} isThinkingLive thinkingSince={1000} />
  const view = await mount(ui('开始'))
  try {
    const el = view.container.querySelector<HTMLElement>('.zw-think-scroll')!
    Object.defineProperties(el, { scrollHeight: { value: 600 }, clientHeight: { value: 280 } })
    await act(async () => {
      const wheel = new Event('wheel', { bubbles: true })
      Object.defineProperty(wheel, 'deltaY', { value: -19 })
      el.dispatchEvent(wheel)
      el.scrollTop = 301
      el.dispatchEvent(new Event('scroll'))
    })
    await act(async () => view.root.render(ui('开始分析')))
    assert.equal(el.scrollTop, 301)
    assert.ok(el.textContent?.includes('开始分析'))
  } finally {
    view.unmount()
    cleanupDom()
  }
})

test('StreamdownMessage：Markdown 表格留在 720px zw-prose-measure 内轨道并保持横向滚动', async () => {
  const view = await mount(
    <MediaLightboxProvider>
      <StreamdownMessage text={'| Pod | 状态 |\n| --- | --- |\n| kubea-0 | Running |'} />
    </MediaLightboxProvider>,
  )
  try {
    const table = view.container.querySelector('table')
    assert.ok(table, '应渲染 Markdown 表格')
    const wrapper = table.parentElement
    assert.ok(wrapper, '表格应有包装容器')
    assert.equal(wrapper.classList.contains('zw-prose-measure'), true, '表格容器应位于 zw-prose-measure 内轨道')
    assert.equal(wrapper.classList.contains('overflow-x-auto'), true, '表格容器应保留横向滚动')
    assert.equal(wrapper.classList.contains('zw-prose-breakout'), false, '表格不应破格到 zw-prose-breakout')
  } finally {
    view.unmount()
    cleanupDom()
  }
})
