import test from 'node:test'
import assert from 'node:assert/strict'
import { act } from 'react'
import { registerHooks } from 'node:module'
import { MemoryRouter } from 'react-router-dom'
import { cleanupDom, mount } from './harness.tsx'
import { useZhiweiStore as useStore } from '../../src/stores/useZhiweiStore.ts'
import type { AiSession } from '../../src/api/ai.ts'
import { loadPermissionMode } from '../../src/lib/permissionModes.ts'
import { resolveEffectiveControlTurnId } from '../../src/features/zhiwei/zhiweiTurnGuard.ts'
import { executeStopSessionAction } from '../../src/features/zhiwei/zhiweiTurnActions.ts'
import {
  emptyBuffers,
  processZhiweiSseEvent,
} from '../../src/features/zhiwei/zhiweiStreamProcessor.ts'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})

const { useZhiweiSessionLifecycle } = await import('../../src/features/zhiwei/useZhiweiSessionLifecycle.ts')
const { useZhiweiChatController } = await import('../../src/features/zhiwei/useZhiweiChatController.ts')
const { ZhiweiComposer } = await import('../../src/features/zhiwei/ZhiweiComposer.tsx')
const { McpToolDecisionCard } = await import('../../src/components/ai/McpToolDecisionCard.tsx')
const { MissionRail } = await import('../../src/features/zhiwei/MissionRail.tsx')
const { AuthProvider } = await import('../../src/context/AuthContext.tsx')
const { AppProvider } = await import('../../src/context/AppContext.tsx')
const { Toaster } = await import('../../src/components/ui/sonner.tsx')

const flush = (ms = 30) => act(() => new Promise<void>((r) => setTimeout(r, ms)))

function makeSession(overrides: Partial<AiSession> = {}): AiSession {
  return {
    id: 'sess-r4-dom',
    sdk_session_id: 'pi:sess-r4-dom',
    title: 'Round-4 DOM',
    provider_id: 'prov-1',
    provider_name: 'DeepSeek',
    model_id: 'deepseek-chat',
    effort: 'medium',
    created_at: '2026-12-22T00:00:00Z',
    updated_at: '2026-12-22T00:00:00Z',
    total_input_tokens: 0,
    total_output_tokens: 0,
    total_cost_usd: 0,
    ...overrides,
  }
}

function makeSseStream(chunks: string[], keepOpen = false): ReadableStream<Uint8Array> {
  const enc = new TextEncoder()
  return new ReadableStream({
    start(controller) {
      for (const c of chunks) controller.enqueue(enc.encode(c))
      if (!keepOpen) controller.close()
    },
  })
}

function sseFrame(event: string, data: Record<string, unknown>): string {
  return `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`
}

function jsonOk(data: unknown): Response {
  return new Response(JSON.stringify({ msg: 'ok', data }), {
    status: 200,
    headers: { 'Content-Type': 'application/json' },
  })
}

test('R3-H-07 Bug 1 & Bug 2: detail during live replay preserves history; Turn B attaches ONCE after Turn A closes; stale Turn A never loops', async () => {
  const origFetch = globalThis.fetch
  const sid = 'sess-r4-replay'
  let attachCalls = 0
  let resolveStale!: (res: Response) => void
  let detailCalls = 0
  const stale = new Promise<Response>((resolve) => { resolveStale = resolve })
  let resolveDetail!: (res: Response) => void
  const detailPromise = new Promise<Response>((r) => {
    resolveDetail = r
  })
  const streamControllers: ReadableStreamDefaultController<Uint8Array>[] = []
  const enc = new TextEncoder()

  globalThis.fetch = (async (url: string | URL | Request) => {
    const u = String(url)
    if (u.includes('/api/agent/session/detail')) {
      return ++detailCalls === 1 ? stale : detailPromise
    }
    if (u.includes('/api/agent/chat/attach')) {
      attachCalls++
      const idx = attachCalls
      const stream = new ReadableStream<Uint8Array>({
        start(ctrl) {
          streamControllers.push(ctrl)
          if (idx === 1) {
            ctrl.enqueue(enc.encode(sseFrame('turn_start', { turn_id: 'turn-A', message: 'Q2 live' })))
            ctrl.enqueue(enc.encode(sseFrame('message_delta', { text: 'A2 streaming' })))
          } else {
            ctrl.enqueue(enc.encode(sseFrame('turn_start', { turn_id: 'turn-B', message: 'Q3 B' })))
          }
        },
      })
      return new Response(stream, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    }
    if (u.includes('/files')) return jsonOk({ entries: [] })
    return jsonOk({})
  }) as typeof fetch

  useStore.getState().setCurrentUser('alice', null)
  useStore.getState().setActiveRuns({
    [sid]: {
      session_id: sid,
      turn_id: 'turn-A',
      title: 'Turn A',
      status: 'running',
      started_at: '2026-12-22T00:00:00Z',
      pending_confirms: 0,
    },
  })

  let lifecycle!: ReturnType<typeof useZhiweiSessionLifecycle>
  function Probe({ activeId }: { activeId: string }) {
    lifecycle = useZhiweiSessionLifecycle({
      activeSessionId: activeId,
      loadSessions: () => {},
      setSessions: () => {},
      onEffortNote: () => {},
    })
    return null
  }

  const view = await mount(<Probe activeId={sid} />)
  try {
    // Wait for attach to fire and emit turn-A live replay BEFORE detail resolves
    await flush(40)
    assert.equal(attachCalls, 1)
    assert.equal(useStore.getState().sessionsById[sid]?.streaming, true)

    // Start loading detail while live replay is active
    let loadP!: Promise<void>
    let staleP!: Promise<void>
    await act(async () => {
      staleP = lifecycle.loadSession(sid, undefined, { activate: true, force: true })
      loadP = lifecycle.loadSession(sid, undefined, { activate: true, force: true })
    })
    await flush(20)

    // Resolve detail with prior history [Q1, A1] AND already-flushed Q2 live
    resolveDetail(
      jsonOk({
        session: makeSession({ id: sid }),
        messages: [
          { role: 'user', text: 'Q1', tools: [] },
          { role: 'assistant', text: 'A1', tools: [] },
          { role: 'user', text: 'Q2 live', tools: [] },
        ],
      }),
    )
    await act(async () => {
      await loadP
    })
    await flush(60)

    await act(async () => {
      resolveStale(jsonOk({
        session: makeSession({ id: sid, title: 'stale' }),
        messages: [
          { role: 'user', text: 'Q1', tools: [] },
          { role: 'assistant', text: 'A1', tools: [] },
          { role: 'user', text: 'Q2 live', tools: [] },
          { role: 'assistant', text: 'A2 part', tools: [] },
        ],
      }))
      await staleP
    })
    assert.notEqual(useStore.getState().sessionMetaById[sid]?.title, 'stale')
    const mergedMsgs = useStore.getState().sessionsById[sid].messages
    assert.deepEqual(
      mergedMsgs.map((m) => [m.role, m.text]),
      [
        ['user', 'Q1'],
        ['assistant', 'A1'],
        ['user', 'Q2 live'],
        ['assistant', 'A2 streaming'],
      ],
      '历史消息必须保留在实时回放之前，且不能重复 Q2 live，不能丢弃 A2 streaming',
    )
    assert.equal(useStore.getState().sessionsById[sid].streaming, true)

    // Bug 2: Turn B summary arrives while Turn A stream is still open
    await act(async () => {
      useStore.getState().applyGlobalEvent('run_started', {
        run: {
          session_id: sid,
          turn_id: 'turn-B',
          title: 'Turn B',
          status: 'running',
          started_at: '2026-12-22T00:01:00Z',
          pending_confirms: 0,
        },
      })
    })
    await flush(20)
    assert.equal(attachCalls, 1, 'Turn A 仍打开时不应重复 attach')

    // Now Turn A closes with done -> reactive useEffect MUST attach ONCE to Turn B
    await act(async () => {
      streamControllers[0].enqueue(enc.encode(sseFrame('done', { turn_id: 'turn-A' })))
      streamControllers[0].close()
    })
    await flush(80)
    assert.equal(attachCalls, 2, 'Turn A 关闭后应立即且仅一次接管 Turn B')
    assert.equal(useStore.getState().sessionsById[sid].activeTurnId, 'turn-B')

    // Transport interruption must reattach to the same run awaiting approval.
    await act(async () => {
      streamControllers[1].close()
      useStore.getState().applyGlobalEvent('run_updated', {
        run: { ...useStore.getState().activeRuns[sid], status: 'waiting_confirm', pending_confirms: 1 },
      })
    })
    await flush(400)
    assert.equal(attachCalls, 3)
    assert.equal(useStore.getState().sessionsById[sid].activeTurnId, 'turn-B')
    assert.equal(useStore.getState().sessionsById[sid].messages.filter(m => m.text === 'Q3 B').length, 1)

    // Now Turn B closes while activeRuns STILL transiently holds stale turn-B -> NO replay loop!
    await act(async () => {
      streamControllers[2].enqueue(enc.encode(sseFrame('done', { turn_id: 'turn-B' })))
      streamControllers[2].close()
    })
    await flush(80)
    assert.equal(attachCalls, 3, '已关闭的 turn-B 残留摘要不得触发重放循环')
  } finally {
    view.unmount()
    globalThis.fetch = origFetch
    cleanupDom()
  }
})

test('attach retries 503 and an interrupted replay even when run_done arrives before the timer', async () => {
  const origFetch = globalThis.fetch
  const sid = 'sess-retry'
  const run = { session_id: sid, turn_id: 'same', title: 'retry', started_at: '2026-12-22T00:00:00Z', pending_confirms: 1 }
  useStore.getState().setCurrentUser('alice', null)
  useStore.getState().setActiveRuns({ [sid]: run })
  let attempts = 0
  globalThis.fetch = (async (url) => {
    if (!String(url).includes('/chat/attach')) return jsonOk({})
    if (++attempts === 1) return new Response('unavailable', { status: 503 })
    const frames = [sseFrame('turn_start', { turn_id: 'same', message: 'Q' })]
    if (attempts === 3) frames.push(sseFrame('done', { turn_id: 'same', total_cost_usd: 1 }))
    return new Response(makeSseStream(frames))
  }) as typeof fetch
  function Probe() {
    useZhiweiSessionLifecycle({
      activeSessionId: sid, loadSessions: () => {}, setSessions: () => {}, onEffortNote: () => {},
    })
    return null
  }
  const view = await mount(<Probe />)
  try {
    await flush(40)
    const rt = () => useStore.getState().sessionsById[sid]
    assert.equal(attempts, 1)
    assert.notEqual(rt().lastClosedTurnId, 'same')
    await flush(350)
    assert.equal(attempts, 2)
    await act(async () => useStore.getState().applyGlobalEvent('run_done', { run }))
    assert.equal(useStore.getState().activeRuns[sid], undefined)
    assert.equal(rt().activeTurnId, 'same')
    assert.equal(resolveEffectiveControlTurnId(rt(), undefined), undefined)
    await flush(650)
    assert.equal(attempts, 3)
    assert.equal(rt().lastClosedTurnId, 'same')
    assert.equal(rt().awaitingAttach, false)
    assert.equal(rt().messages.filter(m => m.text === 'Q').length, 1)
  } finally {
    view.unmount()
    globalThis.fetch = origFetch
    cleanupDom()
  }
})

test('R3-CR-03 UI: Composer, MissionRail, and McpToolDecisionCard disable controls and hotkeys during awaitingLocalTurnStart', async () => {
  useStore.getState().setCurrentUser('alice', null)
  const sid = 'sess-r4-ui-lock'
  const sess = makeSession({ id: sid })
  useStore.getState().openHistoricalSession(sess)
  useStore.getState().setActiveRuns({
    [sid]: {
      session_id: sid,
      turn_id: 'turn-B',
      title: 'Remote B',
      status: 'running',
      started_at: '2026-12-22T00:00:00Z',
      pending_confirms: 0,
    },
  })
  useStore.getState().updateSessionRuntime(sid, (prev) => ({
    ...prev,
    streaming: true,
    awaitingLocalTurnStart: true,
    turnOrigin: 'local',
    activeTurnId: null,
  }))
  useStore.getState().setSessionDraftInput(sid, 'Tab A 草稿')

  const rt = useStore.getState().sessionsById[sid]
  const effectiveTurnId = resolveEffectiveControlTurnId(rt, useStore.getState().activeRuns[sid])
  assert.equal(effectiveTurnId, undefined)

  const origFetch = globalThis.fetch
  const fetchUrls: string[] = []
  globalThis.fetch = (async (url: string | URL | Request) => {
    fetchUrls.push(String(url))
    return jsonOk({})
  }) as typeof fetch

  const noop = () => {}
  const view = await mount(
    <>
      <MissionRail
        sessions={[sess]}
        activeSessionId={sid}
        splitSessionId={null}
        activeRuns={useStore.getState().activeRuns}
        sessionsById={useStore.getState().sessionsById}
        pinnedSessionIds={[]}
        collapsed={false}
        mobileOpen={false}
        activeSection="chat"
        schedulesActive={false}
        canManageGovernance={false}
        hasMore={false}
        loadingMore={false}
        onToggleCollapse={noop}
        onMobileOpenChange={noop}
        onNewSession={noop}
        onSelectSession={noop}
        onTogglePin={noop}
        onToggleSplit={noop}
        onStopSession={() => { throw new Error('must not stop remote B') }}
        onDeleteSession={noop}
        onLoadMore={noop}
        onSelectSection={noop}
        onOpenSchedules={noop}
        onOpenGovernance={noop}
      />
      <ZhiweiComposer
        sessionId={sid}
        streaming
        turnId={effectiveTurnId}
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
        onSteer={async () => { throw new Error('must not steer remote B') }}
        onAddFiles={noop}
        onRemoveAttachment={noop}
        onSubmit={noop}
        onCancel={() => { throw new Error('must not cancel remote B') }}
        onPickModel={noop}
        onPickEffort={noop}
        onChangePermissionMode={noop}
      />
      <McpToolDecisionCard
        item={{ tool_use_id: 'tu-r4', name: 'mcp__kubea__delete_pod', input: { cluster: 'c1', namespace: 'ns', pod: 'p1' }, status: 'pending' }}
        sessionId={sid}
        turnId={effectiveTurnId}
        onStale={noop}
      />
    </>,
  )
  try {
    await flush(30)
    assert.equal(view.container.querySelector<HTMLButtonElement>('button[aria-label="停止运行中任务"]')!.disabled, true)
    assert.equal(view.container.querySelector<HTMLButtonElement>('button[aria-label="停止生成"]')!.disabled, true)
    assert.equal(view.container.querySelector<HTMLButtonElement>('button[aria-label="插话纠偏"]')!.disabled, true)
    assert.equal(view.container.querySelector<HTMLButtonElement>('button[aria-label="排队追问"]')!.disabled, true)
    await act(async () => {
      document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', bubbles: true, cancelable: true }))
      document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'd', bubbles: true, cancelable: true }))
    })
    await flush(20)
    assert.equal(fetchUrls.length, 0)
  } finally {
    view.unmount()
    globalThis.fetch = origFetch
    cleanupDom()
  }
})

test('R3-H-04 (Web): processZhiweiSseEvent stamps turnId on local & replayed turns and turn_cost_reconciled updates matching message', async () => {
  useStore.getState().setCurrentUser('alice', null)
  const sid = 'sess-r4-sse-cost'
  const buf = emptyBuffers()
  buf.turnStartedLocally = true
  useStore.getState().updateSessionRuntime(sid, (prev) => ({
    ...prev,
    messages: [
      { role: 'user', text: 'Q1', tools: [], confirms: [] },
      { role: 'assistant', text: 'working', tools: [], confirms: [], streaming: true },
    ],
  }))
  const deps = {
    buffersMap: new Map([[sid, buf]]),
    getBuf: () => buf,
    scheduleFlush: () => {},
    onLoadSessions: () => {},
    onUpdateSessionTitle: () => {},
    onEffortNote: () => {},
    onBumpArtifactNonce: () => {},
  }
  const sidRef = { current: sid }
  processZhiweiSseEvent(sidRef, 'turn_start', { turn_id: 'turn-local-1' }, 1000, deps)
  assert.equal(useStore.getState().sessionsById[sid].messages[1].turnId, 'turn-local-1')
  processZhiweiSseEvent(
    sidRef,
    'done',
    { turn_id: 'turn-local-1', total_cost_usd: 0, cost_status: 'incomplete', cost_incomplete: true },
    2000,
    deps,
  )
  assert.equal(useStore.getState().sessionsById[sid].messages[1].costIncomplete, true)

  useStore.getState().applyGlobalEvent('turn_cost_reconciled', {
    session_id: sid,
    turn_id: 'turn-local-1',
    total_cost_usd: 0.042,
    cost_status: 'priced',
    cost_incomplete: false,
    unpriced_steps: 0,
    write_failed_steps: 0,
    costs_by_currency: { USD: 0.042 },
  })
  const settled = useStore.getState().sessionsById[sid].messages[1]
  assert.equal(settled.costUSD, 0.042)
  assert.equal(settled.costStatus, 'priced')
  assert.equal(settled.costIncomplete, false)
  assert.equal(settled.unpricedSteps, 0)
  // A slower chat SSE connection can receive provisional done after global reconciliation.
  processZhiweiSseEvent(sidRef, 'done', {
    turn_id: 'turn-local-1', total_cost_usd: 0, cost_incomplete: true, cost_status: 'incomplete',
  }, 2400, deps)
  assert.equal(useStore.getState().sessionsById[sid].messages[1].costUSD, 0.042)
  assert.equal(useStore.getState().sessionsById[sid].messages[1].costIncomplete, false)
})

test('Real controller: R3-CR-03 dual-tab, R3-H-08 legacy placeholder protection, and Medium #1 mkdir 500 retry', async () => {
  const origFetch = globalThis.fetch
  const calls: Array<{ url: string; method: string; body?: Record<string, unknown> }> = []
  let createCount = 0
  let mkdirCount = 0
  let detailShouldFail = true
  const createdSess = makeSession({ id: 'new-sess-1', sdk_session_id: '' })
  const legacySess = makeSession({ id: 'legacy-insp-1', sdk_session_id: 'claude-legacy-uuid' })
  const tabASess = makeSession({ id: 'sess-tab-a', sdk_session_id: 'pi:sess-tab-a' })
  let resolveChatA!: (res: Response) => void

  globalThis.fetch = (async (url: string | URL | Request, init?: RequestInit) => {
    const u = String(url)
    const method = (init?.method ?? 'GET').toUpperCase()
    const body = typeof init?.body === 'string' ? (JSON.parse(init.body) as Record<string, unknown>) : undefined
    calls.push({ url: u, method, body })

    if (u.includes('/api/agent/providers')) {
      return jsonOk({
        providers: [
          {
            id: 'prov-1',
            name: 'DeepSeek',
            template: 'deepseek',
            base_url: 'https://example.invalid',
            auth_style: 'bearer',
            api_key: '',
            models: [{ id: 'deepseek-chat', label: 'DeepSeek', context_window: 64000, effort_levels: ['medium'] }],
            enabled: true,
            created_at: '',
            updated_at: '',
          },
        ],
        templates: [],
      })
    }
    if (u.includes('/api/agent/session/detail') && u.includes('legacy-insp-1')) {
      if (detailShouldFail) return new Response(JSON.stringify({ msg: 'boom' }), { status: 500 })
      return jsonOk({ session: legacySess, messages: [] })
    }
    if (u.includes('/api/agent/sessions') && method === 'POST') {
      createCount++
      return jsonOk(createdSess)
    }
    if (u.includes('/api/agent/sessions') && method === 'GET') {
      return jsonOk([tabASess])
    }
    if (u.includes('/files/mkdir')) {
      mkdirCount++
      if (mkdirCount === 1) return new Response(JSON.stringify({ msg: 'mkdir failed' }), { status: 500 })
      return jsonOk({ ok: true })
    }
    if (u.includes('/files/upload')) return jsonOk({ ok: true })
    if (u.includes('/api/agent/chat/running')) return jsonOk([])
    if (u.includes('/api/agent/chat') && method === 'POST' && !u.includes('/stop') && !u.includes('/steer')) {
      if (body?.session_id === 'sess-tab-a') {
        return new Promise<Response>((r) => { resolveChatA = r })
      }
      return new Response(makeSseStream([sseFrame('turn_start', { turn_id: 'turn-new-1' }), sseFrame('done', { turn_id: 'turn-new-1' })]), {
        status: 200,
        headers: { 'Content-Type': 'text/event-stream' },
      })
    }
    if (u.includes('/api/agent/preferences')) return jsonOk({})
    if (u.includes('/api/agent/schedules')) return jsonOk({ schedules: [] })
    if (u.includes('/files')) return jsonOk({ entries: [] })
    return jsonOk({})
  }) as typeof fetch

  useStore.getState().setCurrentUser('anonymous', null)
  useStore.getState().openHistoricalSession(legacySess)

  let ctrl!: ReturnType<typeof useZhiweiChatController>
  function Harness() {
    ctrl = useZhiweiChatController()
    return null
  }
  const view = await mount(
    <MemoryRouter initialEntries={['/ai-assistant']}>
      <AuthProvider>
        <AppProvider>
          <Toaster />
          <Harness />
        </AppProvider>
      </AuthProvider>
    </MemoryRouter>,
  )

  try {
    await flush(80)

    // 1. R3-H-08: open verified legacy session via openSessionById while detail fails -> stays readonly, 0 writes
    await act(async () => {
      ctrl.openSessionById('legacy-insp-1')
    })
    await flush(60)
    assert.equal(useStore.getState().sessionMetaById['legacy-insp-1']?.sdk_session_id, 'claude-legacy-uuid')
    assert.equal(ctrl.isSessionReadonlyLegacy('legacy-insp-1'), true)
    await act(async () => {
      await ctrl.sendMessage('legacy-insp-1', 'should block')
    })
    assert.equal(
      calls.filter((c) => (c.url.includes('/api/agent/chat') && c.method === 'POST') || c.url.includes('/files/mkdir') || c.url.includes('/files/upload')).length,
      0,
    )
    detailShouldFail = false

    // 2. R3-CR-03: dual-tab A POST hangs before first frame, B summary arrives -> zero control calls to B
    await act(async () => {
      useStore.getState().openHistoricalSession(tabASess)
      useStore.getState().setSessionDraftInput('sess-tab-a', 'draft A')
      ctrl.pickPermMode('plan')
    })
    await flush(20)
    assert.equal(ctrl.effectivePermMode, 'plan')
    assert.equal(loadPermissionMode(false), 'plan')
    let sendPromiseA!: Promise<void>
    await act(async () => {
      sendPromiseA = ctrl.sendMessage('sess-tab-a', 'question A')
    })
    await flush(20)
    assert.equal(calls.find(c => c.url.includes('/api/agent/chat') && c.method === 'POST')?.body?.permission_mode, 'plan')
    await act(async () => {
      useStore.getState().applyGlobalEvent('run_started', {
        run: {
          session_id: 'sess-tab-a',
          turn_id: 'turn-B',
          title: 'Tab B',
          status: 'running',
          started_at: '2026-12-22T00:00:01Z',
          pending_confirms: 0,
        },
      })
    })
    await flush(20)
    await act(async () => {
      await ctrl.stopSession('sess-tab-a', 'turn-B')
      await ctrl.steerMessage('sess-tab-a', 'draft A', 'steer', 'turn-B')
    })
    assert.equal(calls.filter((c) => c.url.includes('/chat/stop') || c.url.includes('/chat/steer')).length, 0)
    resolveChatA(
      new Response(makeSseStream([sseFrame('turn_start', { turn_id: 'turn-A' }), sseFrame('done', { turn_id: 'turn-A' })]), {
        status: 200,
        headers: { 'Content-Type': 'text/event-stream' },
      }),
    )
    await act(async () => { await sendPromiseA })
    await flush(40)

    // 3. R3-H-07 Bug 3: stop unopened A -> open A and start B -> late A stop 200 does not kill B
    const sidLate = 'sess-late-ctrl'
    let resolveStopLate!: () => void
    const lateStopPromise = executeStopSessionAction(
      {
        getState: useStore.getState,
        newSessionId: '__new__',
        stopChatFn: async () => { await new Promise<void>((r) => { resolveStopLate = r }) },
        finishTurn: () => { throw new Error('late stop must not finish Turn B') },
        message: { warning: () => {}, error: () => {} },
      },
      sidLate,
      'turn-A',
    )
    useStore.getState().openHistoricalSession(makeSession({ id: sidLate }))
    const bAbort = () => {}
    useStore.getState().updateSessionRuntime(sidLate, (prev) => ({
      ...prev,
      streaming: true,
      abortFn: bAbort,
      awaitingLocalTurnStart: true,
      turnOrigin: 'local',
      turnSeq: 1,
    }))
    resolveStopLate()
    assert.equal(await lateStopPromise, false)
    assert.equal(useStore.getState().sessionsById[sidLate].abortFn, bAbort)

    // 4. Medium #1: new session with attachment -> mkdir 500 -> retry calls second mkdir without re-creating session
    await act(async () => {
      ctrl.startNewSession()
      ctrl.setPendingFiles([{ key: 'f1', file: new File(['hello'], 'log.txt', { type: 'text/plain' }) }])
      ctrl.setDraftInput('__new__', 'analyze log')
    })
    await flush(20)
    await act(async () => {
      await ctrl.sendMessage('__new__', 'analyze log')
    })
    await flush(40)
    assert.equal(createCount, 1)
    assert.equal(mkdirCount, 1)
    assert.equal(useStore.getState().sessionMetaVerifiedById['new-sess-1'], true)
    assert.equal(useStore.getState().draftsById['new-sess-1'], 'analyze log')
    assert.equal(ctrl.pendingFiles.length, 1, '失败后必须保留待上传附件')

    await act(async () => {
      await ctrl.sendMessage('new-sess-1', 'analyze log')
    })
    await flush(40)
    assert.equal(createCount, 1, '重试不得重复创建会话')
    assert.equal(mkdirCount, 2, '重试必须再次调用 mkdir 并上传附件')
    assert.equal(ctrl.pendingFiles.length, 0)

    // Reject A while another composer is active. Neither the attachment nor the
    // control target belongs in C, even when B is already in activeRuns.
    const sid = tabASess.id
    const other = makeSession({ id: 'sess-tab-c' })
    await act(async () => {
      useStore.getState().openHistoricalSession(tabASess)
      useStore.getState().setActiveRuns({})
      ctrl.setPendingFiles([{ key: 'fa', file: new File(['a'], 'A.txt') }])
    })
    await act(async () => { await ctrl.sendMessage(sid, 'late A') })
    await act(async () => {
      useStore.getState().openHistoricalSession(other)
      useStore.getState().applyGlobalEvent('run_started', { run: {
        session_id: sid, turn_id: 'B2', title: 'Remote', status: 'running', started_at: '', pending_confirms: 0,
      } })
      resolveChatA(new Response(makeSseStream([sseFrame('error', { code: 'turn_in_progress' })])))
    })
    await flush(30)
    assert.equal(ctrl.pendingFiles.length, 0)
    const uploads = calls.filter(c => c.url.includes('/files/upload')).length
    await act(async () => { await ctrl.sendMessage(other.id, 'hello C') })
    assert.equal(calls.filter(c => c.url.includes('/files/upload')).length, uploads)
    const attachCount = calls.filter(c => c.url.includes('/chat/attach')).length
    await act(async () => { useStore.getState().switchSession(sid) })
    await flush(30)
    assert.equal(ctrl.pendingFiles[0]?.file.name, 'A.txt')
    assert.equal(useStore.getState().draftsById[sid], 'late A')
    assert.equal(calls.filter(c => c.url.includes('/chat/attach')).length, attachCount)
    await act(async () => {
      await ctrl.stopSession(sid, 'B2')
      await ctrl.steerMessage(sid, 'late A', 'steer', 'B2')
    })
    assert.equal(calls.filter((c) => c.url.includes('/chat/stop') || c.url.includes('/chat/steer')).length, 0)
  } finally {
    localStorage.removeItem('ai_chat_permission_mode')
    view.unmount()
    globalThis.fetch = origFetch
    cleanupDom()
  }
})
