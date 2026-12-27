import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

import type { AiSession, AiSessionMessage } from '../src/api/ai.ts'
import {
  groupSessionsForMissionRail,
  isLegacyReadonlySession,
} from '../src/features/zhiwei/workbenchModel.ts'
import {
  canSendTurnControl,
  hasProtectedLiveTurn,
  isMatchingTurnGeneration,
  mergeHistoryWithLiveMessages,
  mergeReloadedTodos,
  resolveEffectiveControlTurnId,
  stripRejectedOptimisticTurn,
} from '../src/features/zhiwei/zhiweiTurnGuard.ts'
import {
  createPendingSendSnapshot,
  executeSteerMessageAction,
  executeStopSessionAction,
} from '../src/features/zhiwei/zhiweiTurnActions.ts'
import { buildHistoryChatMessages } from '../src/lib/sessionListModel.ts'
import {
  createZhiweiStore,
  needsReattachOnSwitch,
  NEW_SESSION_ID,
} from '../src/stores/useZhiweiStore.ts'
import { restoreTurnCosts, syncActiveRunsTurnIdsToSessions } from '../src/stores/zhiweiLifecycleModel.ts'

const WEB_ROOT = resolve(import.meta.dirname, '..')
const readWeb = (rel: string) => readFileSync(resolve(WEB_ROOT, rel), 'utf8')

function makeSession(overrides: Partial<AiSession> = {}): AiSession {
  return {
    id: 'sess-r4',
    sdk_session_id: 'pi:sess-r4',
    title: 'Round-4 Session',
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

describe('R3-CR-03: dual-tab local pending-start isolation', () => {
  it('blocks control target inference from remote activeRuns while awaiting local turn_start', () => {
    const remoteRun = {
      session_id: 's1',
      turn_id: 'turn-B',
      title: 'Tab B',
      status: 'running' as const,
      started_at: '2026-12-22T00:00:00Z',
      pending_confirms: 0,
    }
    assert.equal(
      resolveEffectiveControlTurnId(
        { awaitingLocalTurnStart: true, turnOrigin: 'local', activeTurnId: null, streaming: true },
        remoteRun,
      ),
      undefined,
    )
    assert.equal(
      resolveEffectiveControlTurnId(
        { awaitingLocalTurnStart: true, turnOrigin: 'local', activeTurnId: null, streaming: true },
        remoteRun,
        'turn-B',
      ),
      undefined,
    )
    assert.equal(
      resolveEffectiveControlTurnId(
        { awaitingLocalTurnStart: false, turnOrigin: 'local', activeTurnId: null, streaming: true },
        remoteRun,
      ),
      undefined,
    )
    // Once local turn_start delivers turn-A, controls strictly target turn-A
    assert.equal(
      resolveEffectiveControlTurnId(
        { awaitingLocalTurnStart: false, turnOrigin: 'local', activeTurnId: 'turn-A', streaming: true },
        remoteRun,
      ),
      'turn-A',
    )
    // Attached remote session B can still be controlled
    assert.equal(
      resolveEffectiveControlTurnId(
        { awaitingLocalTurnStart: false, turnOrigin: 'attached', activeTurnId: null, streaming: true },
        remoteRun,
      ),
      'turn-B',
    )
    // Closed turn ID must not leak back from stale summary
    assert.equal(
      resolveEffectiveControlTurnId(
        { awaitingLocalTurnStart: false, turnOrigin: null, activeTurnId: null, lastClosedTurnId: 'turn-B', streaming: false },
        remoteRun,
      ),
      undefined,
    )
    assert.equal(canSendTurnControl(resolveEffectiveControlTurnId({ awaitingLocalTurnStart: true, turnOrigin: 'local' }, remoteRun)), false)
  })

  it('prevents syncActiveRunsTurnIdsToSessions, stop, and steer from touching Tab B before local turn_start', async () => {
    const store = createZhiweiStore('alice', null)
    const sid = 'sess-dual'
    const sess = makeSession({ id: sid })
    store.getState().openHistoricalSession(sess)
    store.getState().updateSessionRuntime(sid, (prev) => ({
      ...prev,
      streaming: true,
      awaitingLocalTurnStart: true,
      turnOrigin: 'local',
      activeTurnId: null,
      turnSeq: 1,
    }))
    store.getState().setSessionDraftInput(sid, 'Tab A draft')

    store.getState().applyGlobalEvent('run_started', {
      run: {
        session_id: sid,
        turn_id: 'turn-B',
        title: 'Tab B run',
        status: 'running',
        started_at: '2026-12-22T00:00:01Z',
        pending_confirms: 0,
      },
    })
    assert.equal(store.getState().activeRuns[sid]?.turn_id, 'turn-B')
    assert.equal(store.getState().sessionsById[sid].activeTurnId ?? null, null)

    const synced = syncActiveRunsTurnIdsToSessions(store.getState().sessionsById, store.getState().activeRuns)
    assert.equal(synced[sid].activeTurnId ?? null, null)

    let stopCalls = 0
    let steerCalls = 0
    const warnings: string[] = []
    const stopped = await executeStopSessionAction(
      {
        getState: store.getState,
        newSessionId: NEW_SESSION_ID,
        stopChatFn: async () => { stopCalls++ },
        finishTurn: () => {},
        message: { warning: (m) => warnings.push(m), error: () => {} },
      },
      sid,
      'turn-B',
    )
    const steered = await executeSteerMessageAction(
      {
        getState: store.getState,
        newSessionId: NEW_SESSION_ID,
        steerChatFn: async () => { steerCalls++ },
        resolveSessionMeta: () => sess,
        isSessionReadonlyLegacy: () => false,
        message: { warning: (m) => warnings.push(m), error: () => {} },
      },
      sid,
      'Tab A draft',
      'steer',
      'turn-B',
    )
    assert.equal(stopped, false)
    assert.equal(steered, false)
    assert.equal(stopCalls, 0)
    assert.equal(steerCalls, 0)
    assert.equal(store.getState().draftsById[sid], 'Tab A draft')

    // Local turn_start clears awaitingLocalTurnStart and binds turn-A
    store.getState().applySessionLifecycleEvent(sid, 'turn_start', { turn_id: 'turn-A' }, 2000, { locallyStarted: true })
    assert.equal(store.getState().sessionsById[sid].awaitingLocalTurnStart, false)
    assert.equal(store.getState().sessionsById[sid].turnOrigin, 'local')
    assert.equal(store.getState().sessionsById[sid].activeTurnId, 'turn-A')

    // Terminal event clears turnOrigin and records lastClosedTurnId
    store.getState().applySessionLifecycleEvent(sid, 'done', { turn_id: 'turn-A' }, 3000)
    assert.equal(store.getState().sessionsById[sid].turnOrigin, null)
    assert.equal(store.getState().sessionsById[sid].lastClosedTurnId, 'turn-A')
  })
})

describe('R3-H-07: history merge, reattach guard, and late summary stop guard', () => {
  it('merges prior history before live replay messages without duplication', () => {
    const hist = [
      { role: 'user', text: 'Q1' },
      { role: 'assistant', text: 'A1' },
    ]
    const live = [
      { role: 'user', text: 'Q2' },
      { role: 'assistant', text: 'A2 streaming...' },
    ]
    assert.deepEqual(mergeHistoryWithLiveMessages(hist, live), [...hist, ...live])

    // Trailing duplicate user prompt deduplicated
    const histWithQ2 = [...hist, { role: 'user', text: 'Q2' }]
    assert.deepEqual(mergeHistoryWithLiveMessages(histWithQ2, live), [...hist, ...live])

    // Trailing duplicate user+partial assistant replaced with live turn
    const repeated = [{ role: 'user', text: 'Q2' }, { role: 'assistant', text: 'previous answer' }]
    assert.deepEqual(mergeHistoryWithLiveMessages(repeated, live), [...repeated, ...live])
    const old = repeated.map(m => ({ ...m, turnId: 'old' }))
    const fresh = live.map(m => ({ ...m, turnId: 'new' }))
    assert.deepEqual(mergeHistoryWithLiveMessages(old, fresh), [...old, ...fresh])
    assert.deepEqual(mergeHistoryWithLiveMessages([...old, ...fresh], fresh), [...old, ...fresh])
    const histWithPartial = [...hist, { role: 'user', text: 'Q2' }, { role: 'assistant', text: 'partial', streaming: true }]
    assert.deepEqual(mergeHistoryWithLiveMessages(histWithPartial, live), [...hist, ...live])

    // Idempotent when live already begins with history
    const alreadyMerged = [...hist, ...live]
    assert.deepEqual(mergeHistoryWithLiveMessages(hist, alreadyMerged), alreadyMerged)
  })

  it('guards needsReattachOnSwitch against awaitingLocalTurnStart and stale lastClosedTurnId while reattaching newer Turn B', () => {
    const store = createZhiweiStore('alice', null)
    const sid = 'sess-reattach'
    store.getState().openHistoricalSession(makeSession({ id: sid }))
    store.getState().updateSessionRuntime(sid, (prev) => ({
      ...prev,
      abortFn: null,
      streaming: false,
      lastClosedTurnId: 'turn-A',
    }))
    // Stale Turn A still in activeRuns -> MUST NOT reattach (no terminal replay loop!)
    store.getState().setActiveRuns({
      [sid]: {
        session_id: sid,
        turn_id: 'turn-A',
        title: 'Turn A',
        status: 'running',
        started_at: '2026-12-22T00:00:00Z',
        pending_confirms: 0,
      },
    })
    assert.equal(needsReattachOnSwitch(store.getState(), sid), false)

    // Newer Turn B in activeRuns -> MUST reattach
    store.getState().setActiveRuns({
      [sid]: {
        session_id: sid,
        turn_id: 'turn-B',
        title: 'Turn B',
        status: 'running',
        started_at: '2026-12-22T00:01:00Z',
        pending_confirms: 0,
      },
    })
    assert.equal(needsReattachOnSwitch(store.getState(), sid), true)

    // While awaiting local turn_start -> MUST NOT reattach remote Turn B
    store.getState().updateSessionRuntime(sid, (prev) => ({
      ...prev,
      awaitingLocalTurnStart: true,
      turnOrigin: 'local',
    }))
    assert.equal(needsReattachOnSwitch(store.getState(), sid), false)
  })

  it('never allows a late summary-stop 200 from unopened Turn A to clear later local Turn B', async () => {
    const store = createZhiweiStore('alice', null)
    const sid = 'sess-late-stop'
    store.getState().setActiveRuns({
      [sid]: {
        session_id: sid,
        turn_id: 'turn-A',
        title: 'Unopened A',
        status: 'running',
        started_at: '2026-12-22T00:00:00Z',
        pending_confirms: 0,
      },
    })
    assert.equal(store.getState().sessionsById[sid], undefined)

    let resolveStop!: () => void
    let finishCalls = 0
    const stopPromise = executeStopSessionAction(
      {
        getState: store.getState,
        newSessionId: NEW_SESSION_ID,
        stopChatFn: async (_s, tid) => {
          assert.equal(tid, 'turn-A')
          await new Promise<void>((r) => { resolveStop = r })
        },
        finishTurn: () => { finishCalls++ },
        message: { warning: () => {}, error: () => {} },
      },
      sid,
      'turn-A',
    )

    // run_done arrives for A, user opens session and starts local Turn B (before first frame!)
    store.getState().applyGlobalEvent('run_done', { session_id: sid, turn_id: 'turn-A', status: 'done' })
    store.getState().openHistoricalSession(makeSession({ id: sid }))
    const bAbort = () => {}
    store.getState().updateSessionRuntime(sid, (prev) => ({
      ...prev,
      streaming: true,
      abortFn: bAbort,
      awaitingLocalTurnStart: true,
      turnOrigin: 'local',
      activeTurnId: null,
      turnSeq: 1,
    }))

    // Late stop 200 for A resolves
    resolveStop()
    const ok = await stopPromise
    assert.equal(ok, false)
    assert.equal(finishCalls, 0)
    assert.equal(store.getState().sessionsById[sid].streaming, true)
    assert.equal(store.getState().sessionsById[sid].abortFn, bAbort)
    assert.equal(store.getState().sessionsById[sid].awaitingLocalTurnStart, true)

    // Direct guard test: undefined expectedTurnSeq with requireTurnSeq always rejects
    assert.equal(
      isMatchingTurnGeneration({
        activeTurnId: 'turn-A',
        expectedTurnId: 'turn-A',
        expectedTurnSeq: undefined,
        hadLocalStream: false,
        afterHasLocalStream: true,
        requireTurnSeq: true,
      }),
      false,
    )
  })
})

describe('R3-H-08: verified vs placeholder sessionMetaById protection', () => {
  it('marks out-of-list running entries as _placeholder and never overwrites verified legacy bindings', () => {
    const groups = groupSessionsForMissionRail([], {
      activeRuns: {
        'run-ool': {
          session_id: 'run-ool',
          turn_id: 'turn-1',
          title: 'Out-of-list run',
          status: 'running',
          started_at: '2026-12-22T00:00:00Z',
          pending_confirms: 0,
        },
      },
      pinnedIds: [],
      query: '',
    })
    assert.equal(groups.running.length, 1)
    assert.equal(groups.running[0]._placeholder, true)

    const store = createZhiweiStore('alice', null)
    const legacy = makeSession({ id: 'legacy-1', sdk_session_id: 'claude-uuid-999' })
    store.getState().openHistoricalSession(legacy)
    assert.equal(store.getState().sessionMetaVerifiedById['legacy-1'], true)
    assert.equal(isLegacyReadonlySession(store.getState().sessionMetaById['legacy-1']), true)

    // Placeholder entry must NOT overwrite verified legacy binding or mark uncached session verified
    store.getState().openHistoricalSession({ ...legacy, sdk_session_id: '', _placeholder: true })
    assert.equal(store.getState().sessionMetaById['legacy-1']?.sdk_session_id, 'claude-uuid-999')
    assert.equal(isLegacyReadonlySession(store.getState().sessionMetaById['legacy-1']), true)

    store.getState().openHistoricalSession(groups.running[0])
    assert.equal(store.getState().sessionMetaById['run-ool'], undefined)
    assert.equal(store.getState().sessionMetaVerifiedById['run-ool'], undefined)

    // Non-authoritative partial update with empty sdk_session_id must NOT wipe verified legacy binding
    store.getState().upsertSessionMeta({ ...legacy, sdk_session_id: '' })
    assert.equal(store.getState().sessionMetaById['legacy-1']?.sdk_session_id, 'claude-uuid-999')

    // Authoritative update DOES update
    store.getState().upsertSessionMeta({ ...legacy, sdk_session_id: 'pi:migrated' }, { verified: true, authoritative: true })
    assert.equal(store.getState().sessionMetaById['legacy-1']?.sdk_session_id, 'pi:migrated')

    // Unverified upsert must NOT overwrite verified entry
    store.getState().upsertSessionMeta({ ...legacy, sdk_session_id: '' }, { verified: false })
    assert.equal(store.getState().sessionMetaById['legacy-1']?.sdk_session_id, 'pi:migrated')

    // Cleanup on removeSessionMeta & setCurrentUser
    store.getState().removeSessionMeta('legacy-1')
    assert.equal(store.getState().sessionMetaVerifiedById['legacy-1'], undefined)
    store.getState().upsertSessionMeta(legacy)
    store.getState().setCurrentUser('bob', null)
    assert.deepEqual(store.getState().sessionMetaVerifiedById, {})

    // Workspace schedules entry opens by ID without fake placeholder
    const ws = readWeb('src/features/zhiwei/ZhiweiWorkspace.tsx')
    assert.ok(ws.includes('ctrl.openSessionById(sid)'))
    assert.ok(!ws.includes("title: '定时巡检'"))
  })
})

describe('Interrupted streams and durable cost readback', () => {
  it('eviction before a local first frame unlocks the stream but blocks summary controls', () => {
    const store = createZhiweiStore('alice', null)
    const sid = 'evicted'
    store.getState().updateSessionRuntime(sid, (rt) => ({
      ...rt, awaitingLocalTurnStart: true, turnOrigin: 'local',
    }))
    store.getState().registerStreamSubscription(sid, () => {})
    for (let idx = 0; idx < 4; idx++) store.getState().registerStreamSubscription('other-' + idx, () => {})
    const rt = store.getState().sessionsById[sid]
    assert.equal(rt.awaitingLocalTurnStart, false)
    assert.equal(rt.streaming, false)
    assert.equal(rt.abortFn, null)
    assert.equal(resolveEffectiveControlTurnId(rt, { turn_id: 'remote' }, 'remote'), undefined)
    assert.equal(resolveEffectiveControlTurnId({ awaitingAttach: true }, { turn_id: 'remote' }), undefined)
  })

  it('restores newest per-turn costs after refresh and rejects late provisional events', () => {
    const messages = buildHistoryChatMessages([
      { role: 'user', text: 'repeat', turn_id: 'turn-1', tools: [] },
      { role: 'assistant', text: 'old', turn_id: 'turn-1', tools: [] },
      { role: 'user', text: 'repeat', turn_id: 'turn-2', tools: [] },
      { role: 'assistant', text: 'latest', turn_id: 'turn-2', tools: [] },
    ], () => false)
    const settled = restoreTurnCosts(messages, [
      { turn_id: 'turn-2', cost_version: 4, cost_status: 'priced', total_cost_usd: 0.35, cost_incomplete: false },
      { turn_id: 'turn-2', cost_version: 4, cost_status: 'incomplete', total_cost_usd: 0.10, cost_incomplete: true },
      { turn_id: 'turn-2', cost_version: 3, cost_status: 'priced', total_cost_usd: 0.11, cost_incomplete: false },
    ])
    assert.equal(settled[3].costUSD, 0.35)
    assert.equal(settled[3].costIncomplete, false)
    assert.equal(settled[1].costUSD, undefined)
  })
})

describe('R3-H-04 (Web): turnId stamping and turn_cost_reconciled late update', () => {
  it('reconciles only the matching assistant turn with final cost status, usage, and currency breakdown', () => {
    const store = createZhiweiStore('alice', null)
    const sid = 'sess-cost-r4'
    const procTest = readWeb('src/features/zhiwei/zhiweiStreamProcessor.ts')
    assert.ok(procTest.includes('turnId: normTid'))

    // Seed two assistant turns in isolated store
    store.getState().updateSessionRuntime(sid, (prev) => ({
      ...prev,
      messages: [
        { role: 'user', text: 'Q1', tools: [], confirms: [] },
        {
          role: 'assistant',
          text: 'A1',
          tools: [],
          confirms: [],
          turnId: 'turn-1',
          costUSD: 0,
          costStatus: 'incomplete',
          costIncomplete: true,
          unpricedSteps: 1,
        },
        { role: 'user', text: 'Q2', tools: [], confirms: [] },
        {
          role: 'assistant',
          text: 'A2',
          tools: [],
          confirms: [],
          turnId: 'turn-2',
          costUSD: 0.25,
          costStatus: 'priced',
        },
      ],
    }))

    // Reconcile turn-1 -> must update ONLY turn-1, leaving turn-2 intact
    store.getState().applyGlobalEvent('turn_cost_reconciled', {
      session_id: sid,
      turn_id: 'turn-1',
      total_cost_usd: 0.1234,
      cost_status: 'priced',
      cost_incomplete: false,
      unpriced_steps: 0,
      write_failed_steps: 0,
      costs_by_currency: { USD: 0.1234 },
      usage: { input_tokens: 1000, output_tokens: 200 },
    })

    const msgs = store.getState().sessionsById[sid].messages
    assert.equal(msgs[1].costUSD, 0.1234)
    assert.equal(msgs[1].costStatus, 'priced')
    assert.equal(msgs[1].costIncomplete, false)
    assert.equal(msgs[1].unpricedSteps, 0)
    assert.equal(msgs[1].writeFailedSteps, 0)
    assert.deepEqual(msgs[1].costsByCurrency, { USD: 0.1234 })
    assert.deepEqual(msgs[1].usage, { input_tokens: 1000, output_tokens: 200 })
    // turn-2 untouched
    assert.equal(msgs[3].costUSD, 0.25)
    assert.equal(msgs[3].costStatus, 'priced')
  })
})

describe('Medium #1 & #2: mkdir retry meta caching and per-turn history tool pairing', () => {
  it('Medium #1: caches verified created session meta immediately before promoteNewSession and allows attachment-only retry', () => {
    const ctrl = readWeb('src/features/zhiwei/useZhiweiChatController.ts')
    assert.match(
      ctrl,
      /const created = await createAiSession\(\)[\s\S]{0,160}store\.upsertSessionMeta\(created, \{ verified: true, authoritative: true \}\)[\s\S]{0,100}store\.promoteNewSession\(created\.id\)/,
    )
    const ws = readWeb('src/features/zhiwei/ZhiweiWorkspace.tsx')
    assert.ok(ws.includes('if (retryText || ctrl.pendingFiles.length > 0)'))
  })

  it('Medium #2: pairs reused call_1 tool cards per turn without cross-turn overwriting', () => {
    const raw: AiSessionMessage[] = [
      { role: 'user', text: 'turn 1', tools: [] },
      { role: 'assistant', text: 'try 1', tools: [{ id: 'call_1', name: 'Bash', input: { command: 'false' } }] },
      {
        role: 'user',
        text: '',
        tools: [],
        results: [{ tool_use_id: 'call_1', is_error: true, preview: 'turn1-boom' }],
      },
      { role: 'user', text: 'turn 2', tools: [] },
      { role: 'assistant', text: 'try 2', tools: [{ id: 'call_1', name: 'Bash', input: { command: 'true' } }] },
      {
        role: 'user',
        text: '',
        tools: [],
        results: [{ tool_use_id: 'call_1', is_error: false, preview: 'turn2-ok' }],
      },
    ]
    const built = buildHistoryChatMessages(raw, () => false)
    assert.equal(built.length, 4)
    assert.equal(built[1].tools[0].status, 'error')
    assert.equal(built[1].tools[0].preview, 'turn1-boom')
    assert.equal(built[3].tools[0].status, 'done')
    assert.equal(built[3].tools[0].preview, 'turn2-ok')

    // Same-turn consecutive assistant steps reusing call_1 also retain distinct results & keys
    const sameTurn: AiSessionMessage[] = [
      { role: 'assistant', text: 'step 1', tools: [{ id: 'call_1', name: 'Bash', input: { command: 'false' } }] },
      { role: 'user', text: '', tools: [], results: [{ tool_use_id: 'call_1', is_error: true, preview: 's1-err' }] },
      { role: 'assistant', text: 'step 2', tools: [{ id: 'call_1', name: 'Bash', input: { command: 'true' } }] },
      { role: 'user', text: '', tools: [], results: [{ tool_use_id: 'call_1', is_error: false, preview: 's2-ok' }] },
    ]
    const merged = buildHistoryChatMessages(sameTurn, () => false)
    assert.equal(merged.length, 1)
    assert.equal(merged[0].tools.length, 2)
    assert.equal(merged[0].tools[0].status, 'error')
    assert.equal(merged[0].tools[0].preview, 's1-err')
    assert.equal(merged[0].tools[1].status, 'done')
    assert.equal(merged[0].tools[1].preview, 's2-ok')
    assert.notEqual(merged[0].tools[0].id, merged[0].tools[1].id)
  })
})

describe('R4 Fix-All: late detail after done & turn_in_progress rollback', () => {
  it('preserves completed Turn 2 messages and todos when slow getAiSessionDetail lands after done', () => {
    const prev = {
      streaming: false,
      lastClosedTurnId: 'turn-2',
      todos: [{ content: 'Turn 2 task', status: 'completed' as const }],
      todoSource: 'todo_write' as const,
      todoTurnId: 'turn-2',
      messages: [
        { role: 'user', text: 'Q2' },
        { role: 'assistant', text: 'A2 complete' },
      ],
    }
    assert.equal(hasProtectedLiveTurn(prev), true)
    assert.deepEqual(mergeReloadedTodos(prev, { todos: [], source: null }), {
      todos: prev.todos,
      todoSource: 'todo_write',
      todoTurnId: 'turn-2',
    })
    const staleHist = [
      { role: 'user', text: 'Q1' },
      { role: 'assistant', text: 'A1' },
    ]
    assert.deepEqual(mergeHistoryWithLiveMessages(staleHist, prev.messages), [
      ...staleHist,
      ...prev.messages,
    ])
    const lifecycleSrc = readWeb('src/features/zhiwei/useZhiweiSessionLifecycle.ts')
    assert.match(lifecycleSrc, /hasProtectedLiveTurn\(prev\)/)
  })

  it('strips orphaned optimistic turn and restores draft/attachments on turn_in_progress rejection', () => {
    const existing = [
      { role: 'user', text: 'Q1', streaming: false },
      { role: 'assistant', text: 'A1', streaming: false },
    ]
    const optimistic = [
      ...existing,
      { role: 'user', text: 'Draft A', streaming: false },
      { role: 'assistant', text: '', streaming: true },
    ]
    assert.deepEqual(stripRejectedOptimisticTurn(optimistic, 'Draft A'), existing)

    let restoredFiles: string[] = []
    let attachedMap: Record<string, string[]> = { 's-dual': ['uploads/keep.txt', 'uploads/a.txt'] }
    const snap = createPendingSendSnapshot({
      draftText: 'Draft A',
      userMsgText: 'Draft A',
      pendingFiles: ['a.txt'],
      uploadedPaths: ['uploads/a.txt'],
      realSid: 's-dual',
      setPendingFiles: (updater) => { restoredFiles = updater(restoredFiles) },
      setAttachedPathsBySession: (updater) => { attachedMap = updater(attachedMap) },
    })
    snap.onRestore()
    assert.deepEqual(restoredFiles, ['a.txt'])
    assert.deepEqual(attachedMap['s-dual'], ['uploads/keep.txt'])

    const procSrc = readWeb('src/features/zhiwei/zhiweiStreamProcessor.ts')
    assert.match(procSrc, /data\.code === 'turn_in_progress'/)
    assert.match(procSrc, /stripRejectedOptimisticTurn/)
  })
})
