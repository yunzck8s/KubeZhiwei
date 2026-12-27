import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

import type { AiSession } from '../src/api/ai.ts'
import { isTurnIdRequiredError, SteerChatError } from '../src/api/aiHarness.ts'
import {
  canSendTurnControl,
  isMatchingTurnGeneration,
} from '../src/features/zhiwei/zhiweiTurnGuard.ts'
import {
  executeSteerMessageAction,
  executeStopSessionAction,
} from '../src/features/zhiwei/zhiweiTurnActions.ts'
import {
  computeMainSubagentSummary,
  formatRoleCostLabel,
} from '../src/features/zhiwei/workbenchModel.ts'
import { formatAssistantCostMetric } from '../src/lib/assistantCostFormat.ts'
import { formatAssistantTurnMetrics } from '../src/lib/sessionListModel.ts'
import {
  applySessionLifecycleEventState,
  createZhiweiStore,
  NEW_SESSION_ID,
} from '../src/stores/useZhiweiStore.ts'
import {
  applyGlobalAgentEventState,
  syncActiveRunsTurnIdsToSessions,
} from '../src/stores/zhiweiLifecycleModel.ts'

const WEB_ROOT = resolve(import.meta.dirname, '..')
const readWeb = (rel: string) => readFileSync(resolve(WEB_ROOT, rel), 'utf8')

function makeSession(overrides: Partial<AiSession> = {}): AiSession {
  return {
    id: 'sess-r3',
    sdk_session_id: 'pi:sess-r3',
    title: 'Round-3 Session',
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

describe('R2-CR-01: strict turn_id, generation guards, activeRuns sync, and F5 race fallback', () => {
  it('enforces canSendTurnControl and isMatchingTurnGeneration across turnSeq even when Turn B activeTurnId is null', () => {
    assert.equal(canSendTurnControl(undefined), false)
    assert.equal(canSendTurnControl(null), false)
    assert.equal(canSendTurnControl(''), false)
    assert.equal(canSendTurnControl('   '), false)
    assert.equal(canSendTurnControl('turn-A'), true)

    // Empty expectedTurnId always rejected
    assert.equal(
      isMatchingTurnGeneration({
        activeTurnId: 'turn-A',
        expectedTurnId: '',
        activeTurnSeq: 1,
        expectedTurnSeq: 1,
      }),
      false,
    )
    // Mismatched turnSeq rejected even while Turn B activeTurnId is still null
    assert.equal(
      isMatchingTurnGeneration({
        activeTurnId: null,
        expectedTurnId: 'turn-A',
        activeTurnSeq: 2,
        expectedTurnSeq: 1,
      }),
      false,
    )
    // Mismatched activeTurnId rejected even if turnSeq happens to match
    assert.equal(
      isMatchingTurnGeneration({
        activeTurnId: 'turn-B',
        expectedTurnId: 'turn-A',
        activeTurnSeq: 1,
        expectedTurnSeq: 1,
      }),
      false,
    )
    // Matching id + seq accepted
    assert.equal(
      isMatchingTurnGeneration({
        activeTurnId: 'turn-A',
        expectedTurnId: 'turn-A',
        activeTurnSeq: 1,
        expectedTurnSeq: 1,
      }),
      true,
    )
    assert.equal(isTurnIdRequiredError(new SteerChatError('missing', 400, 'turn_id_required')), true)
  })

  it('guards run_done deletion by turn_id and syncs activeRuns turn_id into sessionsById', () => {
    const initial = applyGlobalAgentEventState({}, 'run_started', {
      run: {
        session_id: 's1',
        turn_id: 'turn-B',
        title: 'Turn B',
        status: 'running',
        started_at: '2026-12-22T00:00:00Z',
        pending_confirms: 0,
      },
    })
    assert.equal(initial.s1.turn_id, 'turn-B')

    // Stale run_done for Turn A or missing turn_id must NOT delete Turn B
    const afterStale = applyGlobalAgentEventState(initial, 'run_done', {
      session_id: 's1',
      turn_id: 'turn-A',
      status: 'done',
    })
    assert.equal(afterStale.s1?.turn_id, 'turn-B')

    const afterEmpty = applyGlobalAgentEventState(initial, 'run_done', {
      session_id: 's1',
      status: 'done',
    })
    assert.equal(afterEmpty.s1?.turn_id, 'turn-B')

    // Matching Turn B run_done deletes it
    const afterMatch = applyGlobalAgentEventState(initial, 'run_done', {
      session_id: 's1',
      turn_id: 'turn-B',
      status: 'done',
    })
    assert.equal(afterMatch.s1, undefined)

    // Stale run_updated for Turn A must NOT overwrite Turn B
    const afterStaleUpdate = applyGlobalAgentEventState(initial, 'run_updated', {
      run: {
        session_id: 's1',
        turn_id: 'turn-A',
        title: 'Old Turn A',
        status: 'waiting_confirm',
        started_at: '2026-12-21T00:00:00Z',
        pending_confirms: 2,
      },
    })
    assert.equal(afterStaleUpdate.s1?.turn_id, 'turn-B')
    assert.equal(afterStaleUpdate.s1?.pending_confirms, 0)

    // Sync into sessionsById on snapshot / run_started / run_updated
    const store = createZhiweiStore('alice', null)
    store.getState().openHistoricalSession(makeSession({ id: 's1' }))
    assert.equal(store.getState().sessionsById.s1.activeTurnId ?? null, null)
    store.getState().applyGlobalEvent('run_updated', {
      run: {
        session_id: 's1',
        turn_id: 'turn-B',
        title: 'Turn B',
        status: 'running',
        started_at: '2026-12-22T00:00:00Z',
        pending_confirms: 0,
      },
    })
    assert.equal(store.getState().sessionsById.s1.activeTurnId, 'turn-B')

    // Pure sync helper does not overwrite existing activeTurnId
    const synced = syncActiveRunsTurnIdsToSessions(store.getState().sessionsById, {
      s1: {
        session_id: 's1',
        turn_id: 'turn-A',
        title: 'Old',
        status: 'running',
        started_at: '2026-12-21T00:00:00Z',
        pending_confirms: 0,
      },
    })
    assert.equal(synced.s1.activeTurnId, 'turn-B')
  })

  it('eagerly calls listRunningTurns on connectAgentEvents without clobbering faster SSE snapshot', async () => {
    const store = createZhiweiStore('alice', null)
    let resolveFallback: ((turns: Array<{ session_id: string; turn_id?: string; title: string; started_at: string; pending_confirms: number }>) => void) | undefined
    let emitted: ((event: string, data: Record<string, unknown>) => void) | undefined
    let fetchCalls = 0

    const disconnect = store.getState().connectAgentEvents({
      subscribe: (handlers) => {
        emitted = handlers.onEvent as (event: string, data: Record<string, unknown>) => void
        return () => {}
      },
      fetchRunningTurns: () => {
        fetchCalls++
        return new Promise((r) => {
          resolveFallback = r
        })
      },
    })

    await Promise.resolve()
    assert.equal(fetchCalls, 1, 'should eagerly trigger listRunningTurns fallback on startup')

    // SSE snapshot arrives first with newer Turn B
    emitted!('snapshot', {
      runs: [
        {
          session_id: 's-fast',
          turn_id: 'turn-B',
          title: 'New Turn B',
          status: 'running',
          started_at: '2026-12-22T00:01:00Z',
          pending_confirms: 0,
        },
      ],
    })
    assert.equal(store.getState().activeRuns['s-fast']?.turn_id, 'turn-B')

    // Slower fallback resolves with stale Turn A -> must NOT overwrite SSE snapshot
    resolveFallback!([
      {
        session_id: 's-fast',
        turn_id: 'turn-A',
        title: 'Stale Turn A',
        started_at: '2026-12-22T00:00:00Z',
        pending_confirms: 0,
      },
    ])
    await new Promise((r) => setTimeout(r, 10))
    assert.equal(store.getState().activeRuns['s-fast']?.turn_id, 'turn-B')
    disconnect()
  })

  it('executeStopSessionAction and executeSteerMessageAction bail on missing turn_id and guard async draft clear/stop by turnSeq + turnId', async () => {
    const store = createZhiweiStore('alice', null)
    const sid = 'sess-ctrl'
    const sess = makeSession({ id: sid })
    store.getState().openHistoricalSession(sess)
    store.getState().updateSessionRuntime(sid, (prev) => ({ ...prev, streaming: true, turnSeq: 1, activeTurnId: null }))
    store.getState().setSessionDraftInput(sid, '纠偏内容')

    const warnings: string[] = []
    const errors: string[] = []
    let stopCalls = 0
    let finishCalls = 0
    let steerCalls = 0

    // Missing turn_id -> bail without network call
    const stopNoId = await executeStopSessionAction(
      {
        getState: store.getState,
        newSessionId: NEW_SESSION_ID,
        stopChatFn: async () => {
          stopCalls++
        },
        finishTurn: () => {
          finishCalls++
        },
        message: { warning: (m) => warnings.push(m), error: (m) => errors.push(m) },
      },
      sid,
    )
    assert.equal(stopNoId, false)
    assert.equal(stopCalls, 0)

    const steerNoId = await executeSteerMessageAction(
      {
        getState: store.getState,
        newSessionId: NEW_SESSION_ID,
        steerChatFn: async () => {
          steerCalls++
        },
        resolveSessionMeta: () => sess,
        isSessionReadonlyLegacy: () => false,
        message: { warning: (m) => warnings.push(m), error: (m) => errors.push(m) },
      },
      sid,
      '纠偏内容',
      'steer',
    )
    assert.equal(steerNoId, false)
    assert.equal(steerCalls, 0)
    assert.equal(store.getState().draftsById[sid], '纠偏内容')

    // Async race: Turn A steer resolves AFTER Turn B started (turnSeq=2, activeTurnId=null) -> MUST preserve draft!
    store.getState().updateSessionRuntime(sid, (prev) => ({ ...prev, activeTurnId: 'turn-A', turnSeq: 1 }))
    const steerRace = await executeSteerMessageAction(
      {
        getState: store.getState,
        newSessionId: NEW_SESSION_ID,
        steerChatFn: async (body) => {
          steerCalls++
          assert.equal(body.turn_id, 'turn-A')
          store.getState().updateSessionRuntime(sid, (prev) => ({ ...prev, turnSeq: 2, activeTurnId: null }))
        },
        resolveSessionMeta: () => sess,
        isSessionReadonlyLegacy: () => false,
        message: { warning: (m) => warnings.push(m), error: (m) => errors.push(m) },
      },
      sid,
      '纠偏内容',
      'steer',
      'turn-A',
    )
    assert.equal(steerRace, true)
    assert.equal(store.getState().draftsById[sid], '纠偏内容', 'Turn B started mid-flight so Turn A draft clear must abort')

    // Async race: user edited draft mid-flight during same turn -> MUST preserve edited draft!
    store.getState().updateSessionRuntime(sid, (prev) => ({ ...prev, activeTurnId: 'turn-B', turnSeq: 2 }))
    await executeSteerMessageAction(
      {
        getState: store.getState,
        newSessionId: NEW_SESSION_ID,
        steerChatFn: async () => {
          store.getState().setSessionDraftInput(sid, '纠偏内容 + 新补充')
        },
        resolveSessionMeta: () => sess,
        isSessionReadonlyLegacy: () => false,
        message: { warning: (m) => warnings.push(m), error: (m) => errors.push(m) },
      },
      sid,
      '纠偏内容',
      'steer',
      'turn-B',
    )
    assert.equal(store.getState().draftsById[sid], '纠偏内容 + 新补充')

    // Same turn + unchanged draft -> clears ONLY targetSid draft
    store.getState().setSessionDraftInput(sid, '待清空草稿')
    store.getState().setSessionDraftInput('other-sess', '别的会话草稿')
    await executeSteerMessageAction(
      {
        getState: store.getState,
        newSessionId: NEW_SESSION_ID,
        steerChatFn: async () => {},
        resolveSessionMeta: () => sess,
        isSessionReadonlyLegacy: () => false,
        message: { warning: (m) => warnings.push(m), error: (m) => errors.push(m) },
      },
      sid,
      '待清空草稿',
      'follow_up',
      'turn-B',
    )
    assert.equal(store.getState().draftsById[sid], '')
    assert.equal(store.getState().draftsById['other-sess'], '别的会话草稿')

    // Async race: stopChat for Turn A resolves after Turn B started (turnSeq=3, activeTurnId=null) -> MUST NOT finish Turn B!
    const stopRace = await executeStopSessionAction(
      {
        getState: store.getState,
        newSessionId: NEW_SESSION_ID,
        stopChatFn: async (_s, tid) => {
          assert.equal(tid, 'turn-B')
          store.getState().updateSessionRuntime(sid, (prev) => ({ ...prev, turnSeq: 3, activeTurnId: null, streaming: true }))
        },
        finishTurn: () => {
          finishCalls++
        },
        message: { warning: (m) => warnings.push(m), error: (m) => errors.push(m) },
      },
      sid,
      'turn-B',
    )
    assert.equal(stopRace, false)
    assert.equal(finishCalls, 0)
    assert.equal(store.getState().sessionsById[sid].streaming, true)
  })
})

describe('R2-H-02: persistent sessionMetaById cache lifetime & fail-closed send', () => {
  it('stores sessionMetaById in Zustand store, clears on user switch, and requires meta in lifecycle cache return', () => {
    const store = createZhiweiStore('alice', null)
    const legacy = makeSession({ id: 'legacy-1', sdk_session_id: 'claude-uuid-999' })
    store.getState().openHistoricalSession(legacy)
    assert.equal(store.getState().sessionMetaById['legacy-1']?.sdk_session_id, 'claude-uuid-999')

    store.getState().removeSessionMeta('legacy-1')
    assert.equal(store.getState().sessionMetaById['legacy-1'], undefined)

    store.getState().upsertSessionMeta([legacy])
    assert.equal(store.getState().sessionMetaById['legacy-1']?.id, 'legacy-1')

    store.getState().setCurrentUser('bob', null)
    assert.deepEqual(store.getState().sessionMetaById, {})

    const lifecycle = readWeb('src/features/zhiwei/useZhiweiSessionLifecycle.ts')
    assert.match(lifecycle, /const hasMeta = Boolean\(useZhiweiStore\.getState\(\)\.sessionMetaById\[sid\]\)/)
    assert.match(lifecycle, /!force && existingRt\?\.loaded && !existingRt\.historyError && hasMeta/)

    const ctrl = readWeb('src/features/zhiwei/useZhiweiChatController.ts')
    assert.match(ctrl, /if \(targetSid !== NEW_SESSION_ID && !resolveSessionMeta\(targetSid\)\)/)
  })
})

describe('R2-H-04: free vs unpriced vs incomplete vs write_failed cost tracking', () => {
  it('tracks priced_steps, free_steps, unpriced_steps, and write_failed_steps separately', () => {
    const store = createZhiweiStore('alice', null)
    const sid = 'sess-cost-r3'
    store.getState().applySessionLifecycleEvent(sid, 'turn_start', { turn_id: 'turn-1' }, 1000)
    // Genuinely free priced step (priced: true, cost_amount: 0)
    let state = applySessionLifecycleEventState(
      store.getState(),
      sid,
      'step_usage',
      { turn_id: 'turn-1', ledger_id: 'l-free', role_kind: 'main', input_tokens: 100, output_tokens: 20, priced: true, cost_amount: 0, cost_currency: 'USD' },
      1001,
    )
    // Unpriced step (priced: false)
    state = applySessionLifecycleEventState(
      state,
      sid,
      'step_usage',
      { turn_id: 'turn-1', ledger_id: 'l-unpriced', role_kind: 'main', input_tokens: 50, output_tokens: 10, priced: false },
      1002,
    )
    // Write-failed step (even with recorded: false!)
    state = applySessionLifecycleEventState(
      state,
      sid,
      'step_usage',
      { turn_id: 'turn-1', ledger_id: 'l-fail', role_kind: 'subagent', input_tokens: 30, output_tokens: 5, recorded: false, write_failed: true },
      1003,
    )
    const bd = state.sessionsById[sid].usageBreakdown!
    assert.equal(bd.main.free_steps, 1)
    assert.equal(bd.main.unpriced_steps, 1)
    assert.equal(bd.main.priced_steps, 0)
    assert.equal(bd.subagent.write_failed_steps, 1)

    const summary = computeMainSubagentSummary(bd)
    assert.equal(summary.mainFreeSteps, 1)
    assert.equal(summary.mainUnpricedSteps, 1)
    assert.equal(summary.writeFailedSteps, 1)

    // Distinct formatted labels
    assert.deepEqual(formatRoleCostLabel({ costs: { USD: 0 }, freeSteps: 1 }), { text: '免费 ($0)', tone: 'muted' })
    assert.deepEqual(formatRoleCostLabel({ costs: {}, unpricedSteps: 2 }), { text: '未定价 (2 步)', tone: 'muted' })
    assert.deepEqual(formatRoleCostLabel({ costs: { USD: 0.05 }, unpricedSteps: 1 }), { text: '$0.050 +1 步未定价', tone: 'muted' })
    assert.deepEqual(formatRoleCostLabel({ costs: {}, costStatus: 'incomplete', costIncomplete: true }), { text: '费用对账中', tone: 'warning' })
    assert.deepEqual(formatRoleCostLabel({ costs: {}, writeFailedSteps: 1, costStatus: 'write_failed' }), { text: '部分步骤未入账', tone: 'error' })

    // Assistant footer formatter
    assert.equal(formatAssistantCostMetric({ costStatus: 'free', costUSD: 0 }).summaryLabel, '免费 ($0)')
    assert.equal(formatAssistantCostMetric({ costStatus: 'unpriced' }).summaryLabel, '未定价')
    assert.equal(formatAssistantCostMetric({ costStatus: 'incomplete', costIncomplete: true }).summaryLabel, '费用对账中')
    assert.equal(formatAssistantCostMetric({ costStatus: 'write_failed', writeFailedSteps: 2 }).tooltipRow?.value, '部分步骤未入账（2 步）')
    assert.ok(formatAssistantTurnMetrics({ durationMs: 1200, costStatus: 'incomplete', costIncomplete: true }).summaryText.includes('费用对账中'))

    // Stream processor preserves terminal cost metadata on all 5 terminal events (max_turns_paused & quota_exhausted share one branch)
    const proc = readWeb('src/features/zhiwei/zhiweiStreamProcessor.ts')
    const matches = proc.match(/terminalCost\((?:settled|settleTurnEnd\(m, at\))\)/g) ?? []
    assert.ok(matches.length >= 4, `expected terminalCost on all terminal branches, got ${matches.length}`)
    assert.ok(proc.includes("case 'max_turns_paused':"))
    assert.ok(proc.includes("case 'quota_exhausted':"))
  })
})

describe('R2-H-06: transcript error handling, reactive re-attach, and deduplicated retry UI', () => {
  it('keeps loaded:false, clears todos on catch, re-attaches on historyError/catch, and deduplicates alerts', () => {
    const lifecycle = readWeb('src/features/zhiwei/useZhiweiSessionLifecycle.ts')
    assert.match(lifecycle, /if \(!staleActivate && needsReattachOnSwitch\(useZhiweiStore\.getState\(\), sid\)\) \{\s*attachToSession\(sid\)\s*\}/)
    const reattachMatches = lifecycle.match(/needsReattachOnSwitch\(useZhiweiStore\.getState\(\), sid\)/g) ?? []
    assert.ok(reattachMatches.length >= 3, 'must run reattach check on cache-hit, historyError, ok, and catch')
    assert.match(lifecycle, /const activeRunTurnId = useZhiweiStore/)

    const ws = readWeb('src/features/zhiwei/ZhiweiWorkspace.tsx')
    const splitCol = readWeb('src/features/zhiwei/ZhiweiSplitColumn.tsx')
    assert.ok(ws.includes('hideHistoryReadFailedAlert={Boolean(activeRuntime.historyError)}'))
    assert.ok(splitCol.includes('data-cds="SplitHistoryErrorBanner"'))
    assert.ok(ws.includes('ctrl.retryLoadSession(ctrl.splitSessionId!)'))

    const thread = readWeb('src/features/zhiwei/ZhiweiThread.tsx')
    assert.ok(thread.includes("!(hideHistoryReadFailedAlert && m.error.code === 'history_read_failed')"))
  })
})
