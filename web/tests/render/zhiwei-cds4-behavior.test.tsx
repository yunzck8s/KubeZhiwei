// Rendered behavioral tests for Phase 4 / CDS 4.0 Zhiwei remediation:
// (a) Readonly McpToolDecisionCard blocking A/S/D hotkeys, denyOpen, AskUserQuestion, high-risk HoldButton, and OOB allow button
// (b) SteerQueueDock single ComposerPendingQueues bar + staged enqueue / edit / reorder / userId-switch clear
// (c) # cluster mention popup (ClusterMentionPopover + MentionDeck) filtering & Enter insertion in ChatComposer
// (d) useGlobalAgentTelemetry HTTP 403 fail-closed (no infinite reconnect) + zhiweiClock 0->1 refresh
import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, useState } from 'react'
import { registerHooks } from 'node:module'
import { cleanupDom, mount } from './harness.tsx'
import { ReadonlyContext } from '../../src/components/ui/readonly-context.ts'
import { HoldButton } from '../../src/components/motion/HoldButton.tsx'
import { McpDecisionActionBar } from '../../src/components/ai/McpDecisionActionBar.tsx'
import { McpToolDecisionCard, type McpToolDecisionItem } from '../../src/components/ai/McpToolDecisionCard.tsx'
import { ChatComposer } from '../../src/components/ai/ChatComposer.tsx'
import { useZhiweiStore } from '../../src/stores/useZhiweiStore.ts'
import { createGlobalAgentTelemetryStore } from '../../src/stores/useGlobalAgentTelemetry.ts'
import { getZhiweiClockNow, subscribeZhiweiClock } from '../../src/lib/zhiweiClock.ts'
import { useStagedSteerQueue } from '../../src/features/zhiwei/useStagedSteerQueue.ts'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})

const { ZhiweiComposer } = await import('../../src/features/zhiwei/ZhiweiComposer.tsx')

const flush = (ms = 20) => act(() => new Promise<void>((r) => setTimeout(r, ms)))

function setInputValue(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype
  const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set
  setter?.call(el, value)
  el.dispatchEvent(new Event('input', { bubbles: true }))
  el.dispatchEvent(new Event('change', { bubbles: true }))
}

const origFetch = globalThis.fetch
let confirmCalls: string[] = []

beforeEach(() => {
  confirmCalls = []
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    if (url.includes('/api/agent/chat/confirm')) {
      confirmCalls.push(typeof init?.body === 'string' ? init.body : '')
    }
    return new Response(JSON.stringify({ msg: 'ok', data: {} }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })
  }) as typeof fetch
})

afterEach(() => {
  globalThis.fetch = origFetch
  cleanupDom()
})

test('(a) McpToolDecisionCard under ReadonlyContext blocks A/S/D hotkeys, denyOpen, AskUserQuestion, and high-risk HoldButton', async () => {
  const standardItem: McpToolDecisionItem = {
    tool_use_id: 'tu-ro-std',
    turnId: 'turn-1',
    name: 'mcp__kubea__restart_deployment',
    input: { cluster: 'c1', namespace: 'ns', deployment: 'api' },
    status: 'pending',
  }

  const m1 = await mount(
    <ReadonlyContext.Provider value={true}>
      <McpToolDecisionCard
        item={standardItem}
        sessionId="sess-ro"
        turnId="turn-1"
        readOnly={false}
        onStale={() => {}}
      />
    </ReadonlyContext.Provider>,
  )
  try {
    await flush(15)
    const bar = m1.container.querySelector('[data-cds="McpDecisionActionBar"]')
    assert.ok(bar)
    assert.equal(bar.getAttribute('data-readonly'), 'true')
    for (const btn of bar.querySelectorAll('button')) {
      assert.equal(btn.disabled, true, `Button ${btn.textContent} must be disabled in readonly context`)
    }
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', bubbles: true, cancelable: true }))
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 's', bubbles: true, cancelable: true }))
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'd', bubbles: true, cancelable: true }))
    })
    await flush(15)
    assert.equal(confirmCalls.length, 0, 'A/S/D must NOT fire confirm API under ReadonlyContext')
    assert.equal(m1.container.querySelector('input[placeholder*="拒绝"]'), null, 'D must NOT open deny input under ReadonlyContext')
  } finally {
    m1.unmount()
  }

  // High-risk HoldButton disabled under ReadonlyContext
  const highRiskItem: McpToolDecisionItem = {
    tool_use_id: 'tu-ro-hr',
    turnId: 'turn-1',
    name: 'mcp__kubea__delete_pod',
    input: { cluster: 'c1', namespace: 'kube-system', pod: 'coredns-1' },
    status: 'pending',
  }
  const m2 = await mount(
    <ReadonlyContext.Provider value={true}>
      <McpToolDecisionCard
        item={highRiskItem}
        sessionId="sess-ro"
        turnId="turn-1"
        readOnly={false}
        onStale={() => {}}
      />
    </ReadonlyContext.Provider>,
  )
  try {
    await flush(15)
    const holdBtn = m2.container.querySelector<HTMLButtonElement>('[data-cds="McpDecisionActionBar"] button')
    assert.ok(holdBtn)
    assert.equal(holdBtn.disabled, true, 'High-risk HoldButton must be disabled under ReadonlyContext')
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', bubbles: true, cancelable: true }))
    })
    await flush(15)
    assert.equal(confirmCalls.length, 0)
  } finally {
    m2.unmount()
  }

  // AskUserQuestion options & submit/skip buttons disabled under ReadonlyContext
  const askItem: McpToolDecisionItem = {
    tool_use_id: 'tu-ro-ask',
    turnId: 'turn-1',
    name: 'AskUserQuestion',
    input: {
      questions: [
        {
          question: '选择目标集群？',
          header: '集群',
          multiSelect: false,
          options: [
            { label: 'c1', description: '测试' },
            { label: 'prod-cluster', description: '生产' },
          ],
        },
      ],
    },
    status: 'pending',
  }
  const m3 = await mount(
    <ReadonlyContext.Provider value={true}>
      <McpToolDecisionCard
        item={askItem}
        sessionId="sess-ro"
        turnId="turn-1"
        readOnly={false}
        onStale={() => {}}
      />
    </ReadonlyContext.Provider>,
  )
  try {
    await flush(15)
    const buttons = Array.from(m3.container.querySelectorAll('button')).filter(
      (b) => b.textContent?.includes('c1') || b.textContent?.includes('跳过提问') || b.textContent?.includes('提交回答'),
    )
    assert.ok(buttons.length >= 3)
    for (const btn of buttons) {
      assert.equal(btn.disabled, true, `AskUserQuestion button ${btn.textContent} must be disabled in readonly context`)
    }
  } finally {
    m3.unmount()
  }

  // Secret OOB must NOT render an enabled no-op '待 OOB 完成' allow button
  const oobItem: McpToolDecisionItem = {
    tool_use_id: 'tu-oob',
    turnId: 'turn-1',
    name: 'mcp__kubea__update_secret_data',
    input: { cluster: 'c1', namespace: 'app', name: 'db-secret', keys: ['password'] },
    status: 'pending',
  }
  const m4 = await mount(
    <McpToolDecisionCard
      item={oobItem}
      sessionId="sess-oob"
      turnId="turn-1"
      onStale={() => {}}
    />,
  )
  try {
    await flush(15)
    assert.equal(m4.container.textContent?.includes('待 OOB 完成'), false, 'OOB must not render dead 待 OOB 完成 button')
  } finally {
    m4.unmount()
  }
})

test('(b) ZhiweiComposer renders single ComposerPendingQueues bar and supports staged enqueue/edit/reorder', async () => {
  const sid = 'sess-steer-single'
  useZhiweiStore.getState().setCurrentUser('alice', null)
  useZhiweiStore.getState().setSessionDraftInput(sid, '')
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
    await flush(15)
    const bars = view.container.querySelectorAll('[data-cds="ComposerPendingQueues"]')
    assert.equal(bars.length, 1, 'Must render exactly ONE ComposerPendingQueues bar (no duplicate from ComposerHeader)')
    assert.ok(bars[0].textContent?.includes('2 条待处理'))

    const textarea = view.container.querySelector('textarea')!
    const stageBtn = view.container.querySelector<HTMLButtonElement>('button[aria-label="暂存排队"]')!
    assert.ok(stageBtn)
    assert.equal(stageBtn.disabled, true)

    // Enqueue 1st item via button
    await act(async () => {
      setInputValue(textarea, '第一条暂存')
    })
    assert.equal(stageBtn.disabled, false)
    await act(async () => {
      stageBtn.click()
    })
    await flush(10)
    assert.ok(view.container.textContent?.includes('第一条暂存'))
    assert.ok(view.container.textContent?.includes('3 条待处理'))

    // Enqueue 2nd item via Alt+Enter
    await act(async () => {
      setInputValue(textarea, '第二条暂存')
    })
    await act(async () => {
      textarea.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', altKey: true, bubbles: true, cancelable: true }))
    })
    await flush(10)
    assert.ok(view.container.textContent?.includes('第二条暂存'))
    assert.ok(view.container.textContent?.includes('4 条待处理'))

    // Edit 1st item
    const editBtns = view.container.querySelectorAll<HTMLButtonElement>('button[aria-label="编辑"]')
    await act(async () => {
      editBtns[0].click()
    })
    const editInput = view.container.querySelector<HTMLInputElement>('input[aria-label="编辑待发指令"]')!
    await act(async () => {
      setInputValue(editInput, '已编辑暂存一')
    })
    await act(async () => {
      view.container.querySelector<HTMLButtonElement>('button[aria-label="保存修改"]')!.click()
    })
    await flush(10)
    assert.ok(view.container.textContent?.includes('已编辑暂存一'))

    // Reorder: move first item down
    const moveDownBtn = view.container.querySelector<HTMLButtonElement>('button[aria-label="下移"]')!
    await act(async () => {
      moveDownBtn.click()
    })
    await flush(10)
    const text = view.container.textContent ?? ''
    assert.ok(text.indexOf('第二条暂存') < text.indexOf('已编辑暂存一'), 'Reordering must swap staged item order')
  } finally {
    view.unmount()
  }
})

test('(b2) useStagedSteerQueue clears staged items on userId switch', async () => {
  let api!: ReturnType<typeof useStagedSteerQueue>
  let setUid!: (u: string) => void

  function Probe() {
    const [uid, _setUid] = useState('user-a')
    setUid = _setUid
    api = useStagedSteerQueue({ userId: uid, sessionId: 's1', readOnly: false })
    return <div data-count={api.items.length} />
  }

  const view = await mount(<Probe />)
  try {
    await act(async () => {
      api.enqueue('秘密指令 A')
    })
    assert.equal(api.items.length, 1)
    await act(async () => {
      setUid('user-b')
    })
    await flush(10)
    assert.equal(api.items.length, 0, 'Switching userId must wipe staged items immediately')
  } finally {
    view.unmount()
  }
})

test('(c) ChatComposer # cluster mention filters clusters via MentionDeck and inserts on Enter', async () => {
  let latestValue = '检查 #pro'
  function Harness() {
    const [val, setVal] = useState(latestValue)
    return (
      <ChatComposer
        value={val}
        onChange={(next) => {
          latestValue = next
          setVal(next)
        }}
        onSubmit={() => {}}
        loading={false}
        onCancel={() => {}}
        clusterOptions={['c1', 'prod-cluster', 'qatest']}
      />
    )
  }

  const view = await mount(<Harness />)
  try {
    await flush(15)
    const textarea = view.container.querySelector('textarea')!
    await act(async () => {
      textarea.setSelectionRange(latestValue.length, latestValue.length)
      textarea.dispatchEvent(new Event('select', { bubbles: true }))
    })
    await flush(10)
    const popover = view.container.querySelector('[data-cds="ClusterMentionPopover"]')
    assert.ok(popover, 'ClusterMentionPopover must render for # trigger')
    assert.ok(popover.querySelector('[data-cds="MentionDeck"]'), 'Must render inside MentionDeck')
    assert.ok(popover.textContent?.includes('#prod-cluster'))
    assert.equal(popover.textContent?.includes('#c1'), false)
    assert.equal(popover.textContent?.includes('#qatest'), false)

    await act(async () => {
      textarea.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
    })
    await flush(10)
    assert.equal(latestValue, '检查 #prod-cluster ')
    assert.equal(view.container.querySelector('[data-cds="ClusterMentionPopover"]'), null)
  } finally {
    view.unmount()
  }
})

test('长按过程中转为只读后取消提交，恢复可写时必须重新长按', async () => {
  let calls = 0
  const view = (locked: boolean) => (
    <ReadonlyContext.Provider value={locked}>
      <HoldButton durationMs={80} onConfirm={() => { calls++ }}>执行</HoldButton>
    </ReadonlyContext.Provider>
  )
  const m = await mount(view(false))
  const btn = m.container.querySelector('button')!
  const hold = () => act(() => { btn.dispatchEvent(new KeyboardEvent('keydown', { bubbles: true, key: 'Enter' })) })
  hold()
  assert.equal(btn.dataset.holding, 'true')
  act(() => m.root.render(view(true)))
  act(() => m.root.render(view(false)))
  await flush(120)
  assert.equal(calls, 0)
  hold()
  await flush(120)
  assert.equal(calls, 1)
})

test('预览阻止执行时仍能拒绝审批', async () => {
  let denied = false
  const m = await mount(<McpDecisionActionBar isHighRisk allowDisabled onAllow={assert.fail} onDeny={() => { denied = true }} />)
  const [allow, deny] = m.container.querySelectorAll('button')
  assert.ok(allow.disabled)
  act(() => deny.click())
  assert.equal(denied, true)
})

test('断线重连后旧 HTTP 响应不能覆盖 SSE 快照，补偿快照同步到工作台', async () => {
  const store = createGlobalAgentTelemetryStore()
  const run = { session_id: 'sid', turn_id: 'old', title: '任务', started_at: '2026-12-22', pending_confirms: 0 }
  const old = Promise.withResolvers<typeof run[]>()
  let requests = 0
  let end: (() => void) | undefined
  let lastTurn: string | undefined
  store.getState().subscribeEvents((_event, data) => { lastTurn = data.runs?.[0]?.turn_id })
  const dispose = store.getState().connect({
    fetchRunningTurns: async () => ++requests === 2 ? old.promise : [run],
    subscribe: (handlers) => {
      if (end) handlers.onEvent('snapshot', { runs: [{ ...run, turn_id: 'new', pending_confirms: 1 }] })
      end = handlers.onEnd
      return () => {}
    },
  })
  try {
    await flush()
    assert.equal(lastTurn, 'old')
    end?.()
    await flush(1150)
    old.resolve([run])
    await flush()
    assert.equal(lastTurn, 'new')
    assert.equal(store.getState().backgroundPendingConfirms, 1)
  } finally {
    dispose()
  }
})

test('(d) useGlobalAgentTelemetry stops reconnecting on HTTP 403 even without "403" in message', async () => {
  const store = createGlobalAgentTelemetryStore()
  let subscribeCount = 0
  const dispose = store.getState().connect({
    fetchRunningTurns: async () => [],
    subscribe: (handlers) => {
      subscribeCount += 1
      queueMicrotask(() => {
        handlers.onEvent('error', { code: 'http', message: '无权限访问事件流', http_status: 403 })
      })
      return () => {}
    },
  })
  try {
    await flush(40)
    assert.equal(subscribeCount, 1)
    assert.equal(store.getState().eventsConnected, false)
    assert.equal(store.getState().eventsError, '无权限访问事件流')
    await flush(1150)
    assert.equal(subscribeCount, 1, 'HTTP 403 must NOT trigger reconnect loop')
  } finally {
    dispose()
  }
})

test('(d2) subscribeZhiweiClock refreshes stale bucket timestamp on 0 -> 1 listener transition', async () => {
  const before = Date.now()
  const unsub = subscribeZhiweiClock(1000, () => {})
  try {
    const now = getZhiweiClockNow(1000)
    assert.ok(now >= before - 5, `expected refreshed clock >= ${before}, got ${now}`)
  } finally {
    unsub()
  }
})
