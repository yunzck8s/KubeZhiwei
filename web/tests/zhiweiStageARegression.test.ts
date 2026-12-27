import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

import {
  isHarnessUnsupportedError,
  isSteerUnavailableError,
  isTurnMismatchError,
  steerChat,
  SteerChatError,
} from '../src/api/aiHarness.ts'
import {
  canForkSystemSession,
  extractSessionDetailHistoryError,
  isTurnIdConflict,
  mergeReloadedTodos,
  resolveSessionSourceCluster,
  resolveTargetTurnId,
} from '../src/features/zhiwei/zhiweiTurnGuard.ts'
import {
  computeMainSubagentSummary,
  formatCostsByCurrency,
  isLegacyReadonlySdkSessionId,
  isLegacyReadonlySession,
} from '../src/features/zhiwei/workbenchModel.ts'
import { restoreSessionTodosDetailed, settleConfirmInMessage } from '../src/lib/aiInspectorModel.ts'
import type { PendingConfirmEntry, SettledToolEntry } from '../src/lib/aiInspectorModel.ts'
import {
  applySessionLifecycleEventState,
  createInitialZhiweiState,
} from '../src/stores/useZhiweiStore.ts'
import { runsFromRunningTurns, settleTodosOnTurnEnd } from '../src/stores/zhiweiLifecycleModel.ts'

const WEB_ROOT = resolve(import.meta.dirname, '..')
const readWeb = (rel: string) => readFileSync(resolve(WEB_ROOT, rel), 'utf8')

describe('Stage A H1: legacy readonly non-pi: session enforcement', () => {
  it('classifies empty and pi: sdk_session_id as writable and any non-pi: non-empty id as readonly', () => {
    assert.equal(isLegacyReadonlySdkSessionId(''), false)
    assert.equal(isLegacyReadonlySdkSessionId('   '), false)
    assert.equal(isLegacyReadonlySdkSessionId(undefined), false)
    assert.equal(isLegacyReadonlySdkSessionId('pi:abc-123'), false)
    assert.equal(isLegacyReadonlySdkSessionId('550e8400-e29b-41d4-a716-446655440000'), true)
    assert.equal(isLegacyReadonlySdkSessionId('_shell_only_'), true)
    assert.equal(isLegacyReadonlySdkSessionId('legacy-unknown-id'), true)

    assert.equal(isLegacyReadonlySession(null), false)
    assert.equal(isLegacyReadonlySession({ sdk_session_id: '' }), false)
    assert.equal(isLegacyReadonlySession({ sdk_session_id: 'pi:sess-1' }), false)
    assert.equal(isLegacyReadonlySession({ sdk_session_id: 'claude-uuid-1' }), true)
  })

  it('guards controller mutations BEFORE upload & draft reset, and gates Fork by agent.chat', () => {
    const ctrl = readWeb('src/features/zhiwei/useZhiweiChatController.ts')
    const guardIdx = ctrl.indexOf('if (isSessionReadonlyLegacy(targetSid))')
    const uploadIdx = ctrl.indexOf('if (pendingFiles.length > 0)')
    const clearDraftIdx = ctrl.indexOf("store.setSessionDraftInput(realSid, '')")
    assert.ok(guardIdx > 0 && uploadIdx > guardIdx && clearDraftIdx > guardIdx)

    for (const fn of [
      'handlePickModel',
      'handlePickEffort',
      'confirmSwitch',
      'unlockSessionModelSwitch',
      'steerMessage',
    ]) {
      const idx = ctrl.indexOf(fn)
      assert.ok(idx > 0, `controller must define ${fn}`)
    }
    assert.match(ctrl, /auth\.canAccess\?\.\('agent\.chat'/)
    assert.match(ctrl, /isSessionReadonlyLegacy\(sid\)/)

    const header = readWeb('src/features/zhiwei/ZhiweiHeader.tsx')
    assert.match(header, /isSystemSess && canFork && onForkToPersonal/)

    const ws = readWeb('src/features/zhiwei/ZhiweiWorkspace.tsx')
    const chrome = readWeb('src/features/zhiwei/ZhiweiStageChrome.tsx')
    assert.ok(chrome.includes('data-cds="LegacyReadonlyBanner"'))
    assert.ok(chrome.includes('新建对话'))
    assert.ok(ws.includes('canFork={ctrl.canForkActiveSession}'))
    assert.ok(ws.includes('readOnly={ctrl.isActiveSessionReadonlyLegacy}'))
  })

  it('H-02: checks Fork permission against session source_cluster/context.cluster instead of current cluster', () => {
    const devOnlyAuth = (_p: string | string[], ctx?: { cluster?: string }) => ctx?.cluster === 'cluster-dev'
    const prodOnlyAuth = (_p: string | string[], ctx?: { cluster?: string }) => ctx?.cluster === 'cluster-prod'
    const prodSession = { source_cluster: 'cluster-prod' }
    const ctxProdSession = { context: { cluster: 'cluster-prod' } }
    const noSourceSession = {}

    assert.equal(resolveSessionSourceCluster(prodSession), 'cluster-prod')
    assert.equal(resolveSessionSourceCluster(ctxProdSession), 'cluster-prod')
    assert.equal(resolveSessionSourceCluster(noSourceSession), '')

    // Account A has current cluster (dev) permission only -> MUST NOT fork prod system session
    assert.equal(
      canForkSystemSession({ isSuperAdmin: false, canAccess: devOnlyAuth, session: prodSession, fallbackCluster: 'cluster-dev' }),
      false,
    )
    assert.equal(
      canForkSystemSession({ isSuperAdmin: false, canAccess: devOnlyAuth, session: ctxProdSession, fallbackCluster: 'cluster-dev' }),
      false,
    )
    // Account B has source cluster (prod) permission only -> MUST be allowed to fork even when viewing dev
    assert.equal(
      canForkSystemSession({ isSuperAdmin: false, canAccess: prodOnlyAuth, session: prodSession, fallbackCluster: 'cluster-dev' }),
      true,
    )
    assert.equal(
      canForkSystemSession({ isSuperAdmin: false, canAccess: prodOnlyAuth, session: ctxProdSession, fallbackCluster: 'cluster-dev' }),
      true,
    )
    // Fallback to current/URL cluster only when session carries no source_cluster or context.cluster
    assert.equal(
      canForkSystemSession({ isSuperAdmin: false, canAccess: devOnlyAuth, session: noSourceSession, fallbackCluster: 'cluster-dev' }),
      true,
    )
    assert.equal(
      canForkSystemSession({ isSuperAdmin: false, canAccess: prodOnlyAuth, session: noSourceSession, fallbackCluster: 'cluster-dev' }),
      false,
    )
  })
})

describe('Stage A H2: history_error and messages_truncated propagation', () => {
  it('propagates history_error/messages_truncated in api/ai.ts and never marks failed reads loaded', () => {
    const aiApi = readWeb('src/api/ai.ts')
    const lineCount = aiApi.split(/\r?\n/).length
    assert.ok(lineCount <= 990, `web/src/api/ai.ts must stay <= 990 lines, got ${lineCount}`)
    assert.match(aiApi, /history_error\?: string;\s*messages_truncated\?: boolean/)

    const lifecycle = readWeb('src/features/zhiwei/useZhiweiSessionLifecycle.ts')
    assert.match(lifecycle, /loaded:\s*false[\s\S]{0,120}historyError/)
    assert.match(lifecycle, /existingRt\?\.loaded && !existingRt\.historyError/)
    assert.match(lifecycle, /code: 'history_read_failed'/)

    const ws = readWeb('src/features/zhiwei/ZhiweiWorkspace.tsx')
    const chrome = readWeb('src/features/zhiwei/ZhiweiStageChrome.tsx')
    assert.ok(chrome.includes('data-cds="HistoryErrorBanner"'))
    assert.ok(chrome.includes('data-cds="HistoryTruncatedBanner"'))
    assert.ok(ws.includes('ctrl.retryLoadSession(activeSessionId)'))

    // H2: missing messages, messages:null, non-array messages, and history_error/error must fail load
    assert.notEqual(extractSessionDetailHistoryError({}), '')
    assert.notEqual(extractSessionDetailHistoryError({ messages: null }), '')
    assert.notEqual(extractSessionDetailHistoryError({ messages: undefined }), '')
    assert.notEqual(extractSessionDetailHistoryError({ messages: 'bad' }), '')
    assert.equal(
      extractSessionDetailHistoryError({ messages: [], history_error: 'not_found: 转录文件不存在' }),
      'not_found: 转录文件不存在',
    )
    assert.equal(
      extractSessionDetailHistoryError({ messages: [], error: 'not_found' }),
      'not_found',
    )
    assert.equal(extractSessionDetailHistoryError({ messages: [] }), '')
  })
})

describe('Stage A M1: explicit TodoWrite snapshots vs legacy TaskCreate/TaskUpdate', () => {
  it('never auto-completes pending or synthesizes in_progress for explicit TodoWrite history', () => {
    const res = restoreSessionTodosDetailed([
      { role: 'user', text: '排查集群异常' },
      {
        role: 'assistant',
        tools: [
          {
            id: 'td-1',
            name: 'TodoWrite',
            input: {
              todos: [
                { content: '检查 Pod 状态', status: 'completed' },
                { content: '分析日志根因', status: 'pending' },
              ],
            },
          },
          { id: 'sh-1', name: 'Bash', input: { command: 'kubectl get pods' } },
        ],
      },
      {
        role: 'user',
        text: '',
        results: [{ tool_use_id: 'sh-1', preview: 'ok' }],
      },
      { role: 'assistant', text: '已完成初步检查，待确认下一步。' },
    ])
    assert.equal(res.source, 'todo_write')
    assert.deepEqual(res.todos, [
      { content: '检查 Pod 状态', status: 'completed' },
      { content: '分析日志根因', status: 'pending' },
    ])

    // Empty TodoWrite snapshot clears prior todos while preserving todo_write source
    const cleared = restoreSessionTodosDetailed([
      { role: 'user', text: '任务' },
      {
        role: 'assistant',
        tools: [
          { id: 't1', name: 'TodoWrite', input: { todos: [{ content: 'A', status: 'pending' }] } },
          { id: 't2', name: 'TodoWrite', input: { todos: [] } },
        ],
      },
    ])
    assert.equal(cleared.source, 'todo_write')
    assert.deepEqual(cleared.todos, [])

    // Legacy TaskCreate/TaskUpdate still reports legacy_task and auto-completes on finished turn
    const legacy = restoreSessionTodosDetailed([
      { role: 'user', text: '旧会话任务' },
      {
        role: 'assistant',
        tools: [
          { id: 'c1', name: 'TaskCreate', input: { subject: '步骤 1' } },
          { id: 'x1', name: 'host_exec', input: { command: 'ls' } },
        ],
      },
      { role: 'assistant', text: '已完成。' },
    ])
    assert.equal(legacy.source, 'legacy_task')
    assert.deepEqual(legacy.todos, [{ content: '步骤 1', status: 'completed' }])
  })

  it('isolates todo_update across turn_id and preserves explicit TodoWrite snapshots on done/stopped/error', () => {
    let state = createInitialZhiweiState('alice', null, 1000)
    const sid = 'sess-m1'
    state = applySessionLifecycleEventState(state, sid, 'turn_start', { turn_id: 'turn-2' }, 1001)
    state = applySessionLifecycleEventState(
      state,
      sid,
      'todo_update',
      {
        turn_id: 'turn-2',
        source: 'todo_write',
        todos: [
          { content: '步骤一', status: 'completed' },
          { content: '步骤二', status: 'pending' },
        ],
      },
      1002,
    )
    assert.equal(state.sessionsById[sid].todoSource, 'todo_write')
    assert.equal(state.sessionsById[sid].todos.length, 2)

    // Stale cross-turn update must be ignored
    state = applySessionLifecycleEventState(
      state,
      sid,
      'todo_update',
      {
        turn_id: 'turn-1',
        source: 'todo_write',
        todos: [{ content: '过期任务', status: 'in_progress' }],
      },
      1003,
    )
    assert.equal(state.sessionsById[sid].todos[0].content, '步骤一')

    // Explicit TodoWrite snapshot is preserved verbatim across done/stopped/error
    const snapshot = [
      { content: '已完成', status: 'completed' as const },
      { content: '进行中', status: 'in_progress' as const },
      { content: '待办', status: 'pending' as const },
    ]
    for (const term of ['done', 'stopped', 'error'] as const) {
      assert.deepEqual(settleTodosOnTurnEnd(snapshot, 'todo_write', term, false), snapshot)
      assert.deepEqual(settleTodosOnTurnEnd(snapshot, 'todo_write', term, true), snapshot)
    }

    // Legacy task list keeps auto-complete on done (no denial) and rollback on denial/stopped/error
    assert.deepEqual(settleTodosOnTurnEnd(snapshot, 'legacy_task', 'done', false), [
      { content: '已完成', status: 'completed' },
      { content: '进行中', status: 'completed' },
      { content: '待办', status: 'completed' },
    ])
    assert.deepEqual(settleTodosOnTurnEnd(snapshot, 'legacy_task', 'done', true), [
      { content: '已完成', status: 'completed' },
      { content: '进行中', status: 'pending' },
      { content: '待办', status: 'pending' },
    ])
    assert.deepEqual(settleTodosOnTurnEnd(snapshot, 'legacy_task', 'stopped'), [
      { content: '已完成', status: 'completed' },
      { content: '进行中', status: 'pending' },
      { content: '待办', status: 'pending' },
    ])

    // Empty todo_update clears prior todos
    state = applySessionLifecycleEventState(
      state,
      sid,
      'todo_update',
      { turn_id: 'turn-2', source: 'todo_write', todos: [] },
      1004,
    )
    assert.deepEqual(state.sessionsById[sid].todos, [])
    assert.equal(state.sessionsById[sid].todoSource, 'todo_write')

    // Stream processor delegates all three terminal branches to settleTodosOnTurnEnd
    const procSrc = readWeb('src/features/zhiwei/zhiweiStreamProcessor.ts')
    assert.match(procSrc, /settleTodosOnTurnEnd\(prev\.todos,\s*prev\.todoSource,\s*'done'/)
    assert.match(procSrc, /settleTodosOnTurnEnd\(prev\.todos,\s*prev\.todoSource,\s*'stopped'\)/)
    assert.match(procSrc, /settleTodosOnTurnEnd\(prev\.todos,\s*prev\.todoSource,\s*'error'\)/)

    // Non-streaming reload honors explicit empty TodoWrite snapshot (clears prior tasks)
    const reloadedEmpty = mergeReloadedTodos(
      {
        streaming: false,
        todos: [{ content: '旧任务', status: 'in_progress' }],
        todoSource: 'todo_write',
        todoTurnId: 'turn-1',
      },
      { todos: [], source: 'todo_write' },
    )
    assert.deepEqual(reloadedEmpty, { todos: [], todoSource: 'todo_write', todoTurnId: null })

    // Streaming session keeps live todos untouched on reload
    const keptStreaming = mergeReloadedTodos(
      {
        streaming: true,
        todos: [{ content: '实时任务', status: 'in_progress' }],
        todoSource: 'todo_write',
        todoTurnId: 'turn-2',
      },
      { todos: [], source: 'todo_write' },
    )
    assert.deepEqual(keptStreaming, {
      todos: [{ content: '实时任务', status: 'in_progress' }],
      todoSource: 'todo_write',
      todoTurnId: 'turn-2',
    })

    // Late stale todo_update after turn ended must NOT overwrite finished turn's todoTurnId snapshot
    state = applySessionLifecycleEventState(
      state,
      sid,
      'todo_update',
      { turn_id: 'turn-2', source: 'todo_write', todos: [{ content: '新轮终态', status: 'pending' }] },
      1005,
    )
    state = applySessionLifecycleEventState(state, sid, 'done', { turn_id: 'turn-2' }, 1006)
    assert.equal(state.sessionsById[sid].activeTurnId, null)
    state = applySessionLifecycleEventState(
      state,
      sid,
      'todo_update',
      { turn_id: 'turn-1', source: 'todo_write', todos: [{ content: '迟到旧任务', status: 'in_progress' }] },
      1007,
    )
    assert.deepEqual(state.sessionsById[sid].todos, [{ content: '新轮终态', status: 'pending' }])
  })
})

describe('Round-2 CR-01: authoritative turn_id propagation & 409 turn_mismatch isolation', () => {
  it('captures turn_id from turn_start and RunningTurn, ignores stale turn events, and isolates reused tool_use_id', async () => {
    const runs = runsFromRunningTurns([
      { session_id: 's1', turn_id: 'turn-B', title: 't', started_at: '2026-12-21T00:00:00Z', pending_confirms: 1 },
    ])
    assert.equal(runs.s1.turn_id, 'turn-B')
    assert.equal(resolveTargetTurnId(undefined, 'turn-B', 'turn-A'), 'turn-B')
    assert.equal(isTurnIdConflict('turn-B', 'turn-A'), true)
    assert.equal(isTurnIdConflict('turn-B', 'turn-B'), false)
    assert.equal(isTurnMismatchError(new SteerChatError('mismatch', 409, 'turn_mismatch')), true)
    assert.equal(isHarnessUnsupportedError(new SteerChatError('mismatch', 409, 'turn_mismatch')), false)

    let state = createInitialZhiweiState('alice', null, 1000)
    state = applySessionLifecycleEventState(state, 's1', 'turn_start', { turn_id: 'turn-B' }, 1001, { locallyStarted: true })
    assert.equal(state.sessionsById.s1.activeTurnId, 'turn-B')
    assert.equal(state.sessionsById.s1.todoTurnId, 'turn-B')

    // Stale terminal event for turn-A must not stop turn-B
    state = applySessionLifecycleEventState(state, 's1', 'stopped', { turn_id: 'turn-A' }, 1002)
    assert.equal(state.sessionsById.s1.streaming, true)
    assert.equal(state.sessionsById.s1.activeTurnId, 'turn-B')

    // Reused tool_use_id on turn-B must not be settled by delayed decision for turn-A
    const msg: { tools: SettledToolEntry[]; confirms: PendingConfirmEntry[] } = {
      tools: [],
      confirms: [{ tool_use_id: 'tu-reused', turnId: 'turn-B', name: 'Bash', input: {}, status: 'pending' }],
    }
    const unchanged = settleConfirmInMessage(msg, 'tu-reused', 'deny', 1003, 'stale', undefined, 'turn-A')
    assert.equal(unchanged.confirms.length, 1)
    assert.equal(unchanged.confirms[0].status, 'pending')

    const settled = settleConfirmInMessage(msg, 'tu-reused', 'allow', 1004, undefined, undefined, 'turn-B')
    assert.equal(settled.confirms.length, 0)
    assert.equal(settled.tools[0].status, 'running')

    // steerChat includes turn_id in request body and surfaces turn_mismatch cleanly
    const origFetch = globalThis.fetch
    const origStorage = globalThis.localStorage
    const bodies: string[] = []
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      value: { getItem: () => 'tok-test', setItem: () => {}, removeItem: () => {} },
    })
    globalThis.fetch = (async (_url: RequestInfo | URL, init?: RequestInit) => {
      bodies.push(typeof init?.body === 'string' ? init.body : '')
      return new Response(JSON.stringify({ error: 'turn_mismatch', msg: '回合不匹配' }), {
        status: 409,
        headers: { 'Content-Type': 'application/json' },
      })
    }) as typeof fetch
    try {
      await assert.rejects(
        () => steerChat({ session_id: 's1', turn_id: 'turn-A', message: '纠偏', mode: 'steer' }),
        (err: unknown) => err instanceof SteerChatError && err.status === 409 && err.code === 'turn_mismatch',
      )
      assert.deepEqual(JSON.parse(bodies[0]), { session_id: 's1', turn_id: 'turn-A', message: '纠偏', mode: 'steer' })
    } finally {
      globalThis.fetch = origFetch
      Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: origStorage })
    }
  })
})

describe('Stage A M5: steer_unavailable vs harness_unsupported & error code labels', () => {
  it('splits steer_unavailable from harness_unsupported and preserves draft semantics', async () => {
    const steerUnavail = new SteerChatError('busy', 409, 'steer_unavailable')
    const harnessUnsup = new SteerChatError('old', 409, 'harness_unsupported')
    const bare409 = new SteerChatError('old', 409)
    const server500 = new SteerChatError('boom', 500, 'internal')

    assert.equal(isSteerUnavailableError(steerUnavail), true)
    assert.equal(isHarnessUnsupportedError(steerUnavail), false)

    assert.equal(isSteerUnavailableError(harnessUnsup), false)
    assert.equal(isHarnessUnsupportedError(harnessUnsup), true)

    assert.equal(isSteerUnavailableError(bare409), false)
    assert.equal(isHarnessUnsupportedError(bare409), true)

    assert.equal(isSteerUnavailableError(server500), false)
    assert.equal(isHarnessUnsupportedError(server500), false)

    const origFetch = globalThis.fetch
    const origStorage = globalThis.localStorage
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      value: { getItem: () => 'tok-test', setItem: () => {}, removeItem: () => {} },
    })
    globalThis.fetch = (async () =>
      new Response(JSON.stringify({ code: 'steer_unavailable' }), {
        status: 409,
        headers: { 'Content-Type': 'application/json' },
      })) as typeof fetch
    try {
      await assert.rejects(
        () => steerChat({ session_id: 's1', message: 'hi', mode: 'steer' }),
        (err: unknown) => err instanceof SteerChatError && err.code === 'steer_unavailable' && err.status === 409,
      )
    } finally {
      globalThis.fetch = origFetch
      Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: origStorage })
    }

    const alertSrc = readWeb('src/components/ai/AiInlineErrorAlert.tsx')
    for (const code of [
      'legacy_session_readonly',
      'session_storage_failed',
      'pi_disabled',
      'protocol_unsupported',
      'history_read_failed',
    ]) {
      assert.ok(alertSrc.includes(code), `AiInlineErrorAlert must label ${code}`)
    }
  })
})

describe('Stage A M6: currency-isolated RoleUsageMetrics & no misleading backfill', () => {
  it('accumulates step_usage by currency without summing USD and CNY', () => {
    let state = createInitialZhiweiState('alice', null, 1000)
    const sid = 'sess-cost'
    state = applySessionLifecycleEventState(
      state,
      sid,
      'step_usage',
      { role_kind: 'main', input_tokens: 100, output_tokens: 20, cost_amount: 0.05, cost_currency: 'USD' },
      1001,
    )
    state = applySessionLifecycleEventState(
      state,
      sid,
      'step_usage',
      { role_kind: 'main', input_tokens: 50, output_tokens: 10, cost_amount: 0.12, cost_currency: 'cny' },
      1002,
    )
    state = applySessionLifecycleEventState(
      state,
      sid,
      'step_usage',
      { role_kind: 'subagent', input_tokens: 80, output_tokens: 30, cost_amount: 0.3, cost_currency: 'CNY' },
      1003,
    )

    const summary = computeMainSubagentSummary(state.sessionsById[sid].usageBreakdown, undefined, 0.99)
    assert.deepEqual(summary.mainCostsByCurrency, { USD: 0.05, CNY: 0.12 })
    assert.deepEqual(summary.subCostsByCurrency, { CNY: 0.3 })
    assert.equal(formatCostsByCurrency(summary.mainCostsByCurrency), '¥0.120 + $0.050')
    assert.equal(formatCostsByCurrency(summary.subCostsByCurrency), '¥0.300')
  })

  it('never backfills mainCost from done.total_cost_usd when hasSubagent or m.steps > 0 (including 0 cost)', () => {
    // Main genuinely free (0 USD), subagent cost $0.05, done.total_cost_usd = $0.05
    const freeMainWithSub = computeMainSubagentSummary(
      {
        main: { steps: 2, input_tokens: 100, output_tokens: 20, cache_read_tokens: 0, cache_write_tokens: 0, costs_by_currency: { USD: 0 } },
        subagent: { steps: 1, input_tokens: 50, output_tokens: 10, cache_read_tokens: 0, cache_write_tokens: 0, costs_by_currency: { USD: 0.05 } },
      },
      undefined,
      0.05,
    )
    assert.deepEqual(freeMainWithSub.mainCostsByCurrency, { USD: 0 })
    assert.equal(formatCostsByCurrency(freeMainWithSub.mainCostsByCurrency), '')
    assert.equal(formatCostsByCurrency(freeMainWithSub.subCostsByCurrency), '$0.050')

    // Main has steps recorded with unpriced empty map, no subagent
    const unpricedMain = computeMainSubagentSummary(
      {
        main: { steps: 2, input_tokens: 100, output_tokens: 20, cache_read_tokens: 0, cache_write_tokens: 0, costs_by_currency: {} },
        subagent: { steps: 0, input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0, costs_by_currency: {} },
      },
      undefined,
      0.08,
    )
    assert.deepEqual(unpricedMain.mainCostsByCurrency, {})
    assert.equal(unpricedMain.totalFallbackCostUsd, 0.08)

    // Legacy pure-total fallback with tokens (no steps, no subagent)
    const pureTotal = computeMainSubagentSummary(undefined, { input_tokens: 100, output_tokens: 50 }, 0.04)
    assert.deepEqual(pureTotal.mainCostsByCurrency, { USD: 0.04 })
    assert.equal(pureTotal.hasData, true)

    // M6: true zero-token aggregate-only cost must set hasData=true without attributing to main
    const zeroTokenAggregate = computeMainSubagentSummary(undefined, undefined, 0.07)
    assert.equal(zeroTokenAggregate.hasData, true)
    assert.equal(zeroTokenAggregate.totalFallbackCostUsd, 0.07)
    assert.equal(zeroTokenAggregate.mainSteps, 0)
    assert.equal(zeroTokenAggregate.mainTokens, 0)
    assert.deepEqual(zeroTokenAggregate.mainCostsByCurrency, {})

    const explicitZeroTokens = computeMainSubagentSummary(
      undefined,
      { input_tokens: 0, output_tokens: 0, cache_read_input_tokens: 0, cache_creation_input_tokens: 0 },
      0.03,
    )
    assert.equal(explicitZeroTokens.hasData, true)
    assert.equal(explicitZeroTokens.totalFallbackCostUsd, 0.03)
    assert.deepEqual(explicitZeroTokens.mainCostsByCurrency, {})
  })

  it('H-04: ignores unrecorded (recorded===false) and duplicate ledger_id step_usage events', () => {
    let state = createInitialZhiweiState('alice', null, 1000)
    const sid = 'sess-h04'
    state = applySessionLifecycleEventState(state, sid, 'turn_start', { turn_id: 'turn-1' }, 1001)
    state = applySessionLifecycleEventState(
      state,
      sid,
      'step_usage',
      { turn_id: 'turn-1', ledger_id: 'led-unrec', recorded: false, role_kind: 'main', input_tokens: 500, cost_amount: 0.5, cost_currency: 'USD' },
      1002,
    )
    state = applySessionLifecycleEventState(
      state,
      sid,
      'step_usage',
      { turn_id: 'turn-1', ledger_id: 'led-1', recorded: true, role_kind: 'main', input_tokens: 100, cost_amount: 0.1, cost_currency: 'USD' },
      1003,
    )
    // Duplicate ledger_id must be ignored
    state = applySessionLifecycleEventState(
      state,
      sid,
      'step_usage',
      { turn_id: 'turn-1', ledger_id: 'led-1', recorded: true, role_kind: 'main', input_tokens: 100, cost_amount: 0.1, cost_currency: 'USD' },
      1004,
    )
    // Stale turn_id must be ignored
    state = applySessionLifecycleEventState(
      state,
      sid,
      'step_usage',
      { turn_id: 'turn-0', ledger_id: 'led-old', recorded: true, role_kind: 'main', input_tokens: 999, cost_amount: 9.9, cost_currency: 'USD' },
      1005,
    )
    // Legacy omitted recorded without ledger_id still accepted
    state = applySessionLifecycleEventState(
      state,
      sid,
      'step_usage',
      { role_kind: 'subagent', input_tokens: 40, cost_amount: 0.08, cost_currency: 'CNY' },
      1006,
    )

    const summary = computeMainSubagentSummary(state.sessionsById[sid].usageBreakdown)
    assert.equal(summary.mainSteps, 1)
    assert.equal(summary.mainTokens, 100)
    assert.deepEqual(summary.mainCostsByCurrency, { USD: 0.1 })
    assert.equal(summary.subSteps, 1)
    assert.equal(summary.subTokens, 40)
    assert.deepEqual(summary.subCostsByCurrency, { CNY: 0.08 })
  })
})

describe('Stage A Stage-1 bridge: SidecarCard circuit breaker & save verification', () => {
  it('shows pi_disabled breaker & deprecated engine notice, verifies readback, and preserves breaker on reset', () => {
    const src = readWeb('src/views/ai-settings/SidecarCard.tsx')
    assert.ok(src.includes('Pi 引擎紧急熔断已开启'))
    assert.ok(src.includes('Claude SDK 过渡值'))
    assert.ok(src.includes('const persisted = await getSidecarSettings()'))
    assert.ok(src.includes('mismatchPi || mismatchEngine'))
    assert.ok(src.includes('keepCircuitBreaker ? { pi_disabled: true } : {}'))
  })

  it('declares CAS/clear fields in api/ai.ts, sends expected_version & clear_pi_disabled, and disables interactive claude selection', () => {
    const aiApi = readWeb('src/api/ai.ts')
    assert.match(aiApi, /settings_version\?: number/)
    assert.match(aiApi, /expected_version\?: number/)
    assert.match(aiApi, /clear_pi_disabled\?: boolean/)

    const src = readWeb('src/views/ai-settings/SidecarCard.tsx')
    assert.match(src, /typeof settings\.settings_version === 'number'.*expected_version/)
    assert.match(src, /loadedPiDisabled && settings\.pi_disabled === false\) body\.clear_pi_disabled = true/)
    assert.doesNotMatch(src, /value=\{toOpt\(settings\.harness_engine\)\}/)
    assert.ok(src.includes("body.harness_engine = 'pi'"))
  })
})

describe('McpToolDecisionCard stale-confirm contract', () => {
  it('treats Go 409 confirm_not_pending and Sidecar 404 wording as stale while keeping 409 turn_mismatch separate', () => {
    const src = readWeb('src/components/ai/McpToolDecisionCard.tsx')
    const mismatchIdx = src.indexOf('if (isTurnMismatchError(e))')
    const returnIdx = src.indexOf('return', mismatchIdx)
    const staleIdx = src.indexOf('onStale(item.tool_use_id, targetTurnId)')
    assert.ok(mismatchIdx > 0 && returnIdx > mismatchIdx && staleIdx > returnIdx)
    assert.ok(src.includes("err.code === 'confirm_not_pending'"))
    assert.ok(src.includes("msg.includes('未找到对应的待确认工具调用')"))
    assert.ok(src.includes("msg.includes('无对应的挂起确认')"))
  })
})
