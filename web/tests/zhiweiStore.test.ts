import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import type { AiProvider, AiSession, StreamHandlers } from '../src/api/ai.ts'
import {
  MAX_CONCURRENT_SSE,
  NEW_SESSION_ID,
  PINNED_SESSIONS_KEY_PREFIX,
  SIDEBAR_COLLAPSED_KEY_PREFIX,
  STICKY_MODEL_KEY_PREFIX,
  applyGlobalAgentEventState,
  applySessionLifecycleEventState,
  createInitialZhiweiState,
  createNewBlankSessionState,
  createZhiweiStore,
  derivePinnedSubagentFromSession,
  getActiveStreamSessionIds,
  getUserStorageKey,
  hydrateHistoricalSessionState,
  mergeUserAiPreferencesPayload,
  needsReattachOnSwitch,
  openHistoricalSessionState,
  promoteNewSessionState,
  registerStreamSubscriptionState,
  resolveBlankSessionModel,
  setSessionModelSelectionState,
  setSessionSubagentSelectionState,
  syncUserPreferencesState,
} from '../src/stores/useZhiweiStore.ts'
import type { StorageLike } from '../src/stores/useZhiweiStore.ts'

function createMemoryStorage(): StorageLike & { map: Map<string, string> } {
  const map = new Map<string, string>()
  return {
    map,
    getItem: (k: string) => map.get(k) ?? null,
    setItem: (k: string, v: string) => {
      map.set(k, v)
    },
    removeItem: (k: string) => {
      map.delete(k)
    },
  }
}

function makeProviders(): AiProvider[] {
  return [
    {
      id: 'prov-claude',
      name: 'Claude Corp',
      template: 'anthropic',
      base_url: 'https://api.anthropic.com',
      auth_style: 'x-api-key',
      api_key: '',
      enabled: true,
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
      models: [
        {
          id: 'claude-sonnet-4-5',
          label: 'Claude Sonnet 4.5',
          context_window: 200000,
          effort_levels: ['low', 'medium', 'high', 'max'],
        },
      ],
    },
    {
      id: 'prov-deepseek',
      name: 'DeepSeek',
      template: 'deepseek',
      base_url: 'https://api.deepseek.com',
      auth_style: 'bearer',
      api_key: '',
      enabled: true,
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
      models: [
        {
          id: 'deepseek-reasoner',
          label: 'DeepSeek Reasoner',
          context_window: 128000,
          effort_levels: ['medium', 'high'],
        },
      ],
    },
  ]
}

function makeSession(overrides: Partial<AiSession> = {}): AiSession {
  return {
    id: 'sess-hist-1',
    sdk_session_id: 'sdk-1',
    title: '历史排查会话',
    provider_id: 'prov-deepseek',
    provider_name: 'DeepSeek',
    model_id: 'deepseek-reasoner',
    effort: 'high',
    subagent_provider_id: 'prov-claude',
    subagent_model_id: 'claude-sonnet-4-5',
    subagent_effort: 'low',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T01:00:00Z',
    total_input_tokens: 100,
    total_output_tokens: 50,
    total_cost_usd: 0.01,
    ...overrides,
  }
}

describe('useZhiweiStore user-scoped localStorage isolation', () => {
  it('isolates sticky model, pinned sessions, and sidebar collapse keys by userId', () => {
    const storage = createMemoryStorage()
    const storeA = createZhiweiStore('user-alice', storage)
    storeA.getState().setSessionModelSelection(NEW_SESSION_ID, {
      provider_id: 'prov-claude',
      model_id: 'claude-sonnet-4-5',
      effort: 'high',
    })
    storeA.getState().togglePinnedSession('sess-a1')
    storeA.getState().setSidebarCollapsed(true)

    assert.equal(
      storage.getItem(getUserStorageKey(STICKY_MODEL_KEY_PREFIX, 'user-alice')) !== null,
      true,
    )
    assert.equal(
      storage.getItem(getUserStorageKey(PINNED_SESSIONS_KEY_PREFIX, 'user-alice')),
      JSON.stringify(['sess-a1']),
    )
    assert.equal(
      storage.getItem(getUserStorageKey(SIDEBAR_COLLAPSED_KEY_PREFIX, 'user-alice')),
      'true',
    )

    // Switch user login on the same store instance -> Alice's state must not bleed into Bob
    storeA.getState().setCurrentUser('user-bob', storage)
    const bobState = storeA.getState()
    assert.equal(bobState.userId, 'user-bob')
    assert.equal(bobState.stickyPref.main, null)
    assert.deepEqual(bobState.pinnedSessionIds, [])
    assert.equal(bobState.sidebarCollapsed, false)

    bobState.setSessionModelSelection(NEW_SESSION_ID, {
      provider_id: 'prov-deepseek',
      model_id: 'deepseek-reasoner',
      effort: 'medium',
    })
    bobState.togglePinnedSession('sess-b9')

    // Re-open Alice -> Alice's original preferences are intact
    storeA.getState().setCurrentUser('user-alice', storage)
    const aliceRestored = storeA.getState()
    assert.deepEqual(aliceRestored.stickyPref.main, {
      provider_id: 'prov-claude',
      model_id: 'claude-sonnet-4-5',
      effort: 'high',
    })
    assert.deepEqual(aliceRestored.pinnedSessionIds, ['sess-a1'])
    assert.equal(aliceRestored.sidebarCollapsed, true)
  })
})

describe('useZhiweiStore sticky model & historical session-locking invariants', () => {
  it('locks model selector on historical session S without overwriting stickyPref, and new blank session inherits stickyPref', () => {
    const storage = createMemoryStorage()
    const providers = makeProviders()
    let state = createInitialZhiweiState('user-alice', storage, 1000)

    // User picks Claude Sonnet 4.5 (high) on a blank session -> saved to stickyPref
    state = setSessionModelSelectionState(
      state,
      NEW_SESSION_ID,
      {
        provider_id: 'prov-claude',
        model_id: 'claude-sonnet-4-5',
        effort: 'high',
      },
      storage,
    )
    assert.deepEqual(state.stickyPref.main, {
      provider_id: 'prov-claude',
      model_id: 'claude-sonnet-4-5',
      effort: 'high',
    })

    // User opens historical session S that used DeepSeek Reasoner
    const histSession = makeSession({
      id: 'sess-hist-ds',
      provider_id: 'prov-deepseek',
      model_id: 'deepseek-reasoner',
      effort: 'medium',
    })
    state = openHistoricalSessionState(state, histSession, 2000)
    assert.equal(state.activeSessionId, 'sess-hist-ds')
    assert.equal(state.sessionsById['sess-hist-ds'].modelLocked, true)
    assert.deepEqual(state.sessionsById['sess-hist-ds'].pinnedModel, {
      provider_id: 'prov-deepseek',
      model_id: 'deepseek-reasoner',
      effort: 'medium',
    })

    // CRITICAL: viewing historical session S MUST NOT overwrite stickyPref
    assert.deepEqual(state.stickyPref.main, {
      provider_id: 'prov-claude',
      model_id: 'claude-sonnet-4-5',
      effort: 'high',
    })

    // Attempting to mutate model while historical session is locked must be a no-op
    const afterAttempt = setSessionModelSelectionState(
      state,
      'sess-hist-ds',
      {
        provider_id: 'prov-claude',
        model_id: 'claude-sonnet-4-5',
        effort: 'low',
      },
      storage,
    )
    assert.deepEqual(afterAttempt.sessionsById['sess-hist-ds'].pinnedModel, {
      provider_id: 'prov-deepseek',
      model_id: 'deepseek-reasoner',
      effort: 'medium',
    })
    assert.deepEqual(afterAttempt.stickyPref.main, {
      provider_id: 'prov-claude',
      model_id: 'claude-sonnet-4-5',
      effort: 'high',
    })

    // Creating a new blank session MUST inherit stickyPref (Claude), NOT S's DeepSeek or any global chat_default
    const blankNext = createNewBlankSessionState(afterAttempt, providers, 3000)
    assert.equal(blankNext.activeSessionId, NEW_SESSION_ID)
    assert.equal(blankNext.sessionsById[NEW_SESSION_ID].modelLocked, false)
    assert.deepEqual(blankNext.sessionsById[NEW_SESSION_ID].pinnedModel, {
      provider_id: 'prov-claude',
      model_id: 'claude-sonnet-4-5',
      effort: 'high',
    })
  })

  it('resolveBlankSessionModel ignores global defaults and uses stickyPref when valid, else first enabled model', () => {
    const providers = makeProviders()
    // Sticky points to second provider -> strictly honored
    const resolvedSticky = resolveBlankSessionModel(
      {
        main: { provider_id: 'prov-deepseek', model_id: 'deepseek-reasoner', effort: 'high' },
        subagent: { enabled: true, provider_id: '', model_id: '', effort: 'medium' },
      },
      providers,
    )
    assert.deepEqual(resolvedSticky, {
      provider_id: 'prov-deepseek',
      model_id: 'deepseek-reasoner',
      effort: 'high',
    })

    // Missing/unknown sticky falls back to first enabled provider model
    const resolvedFallback = resolveBlankSessionModel(
      {
        main: { provider_id: 'prov-deleted', model_id: 'gone', effort: 'max' },
        subagent: { enabled: false, provider_id: '', model_id: '', effort: 'medium' },
      },
      providers,
    )
    assert.deepEqual(resolvedFallback, {
      provider_id: 'prov-claude',
      model_id: 'claude-sonnet-4-5',
      effort: 'medium',
    })
  })

  it('promotes __new__ draft to real sessionId and locks model selection', () => {
    const storage = createMemoryStorage()
    let state = createInitialZhiweiState('user-alice', storage, 1000)
    state = setSessionModelSelectionState(
      state,
      NEW_SESSION_ID,
      { provider_id: 'prov-claude', model_id: 'claude-sonnet-4-5', effort: 'max' },
      storage,
    )
    state = promoteNewSessionState(state, 'sess-real-42', 2000)
    assert.equal(state.activeSessionId, 'sess-real-42')
    assert.equal(state.sessionsById[NEW_SESSION_ID], undefined)
    assert.equal(state.sessionsById['sess-real-42'].modelLocked, true)
    assert.deepEqual(state.sessionsById['sess-real-42'].pinnedModel, {
      provider_id: 'prov-claude',
      model_id: 'claude-sonnet-4-5',
      effort: 'max',
    })
  })
})

describe('useZhiweiStore multi-session parallel SSE & re-attach semantics', () => {
  it('settles a live stream while its workbench is absent and drops obsolete callbacks', () => {
    const store = createZhiweiStore('alice', createMemoryStorage())
    const sid = { current: 's-off-route' }
    let response: StreamHandlers | undefined
    let mounted = true
    let uiUpdates = 0
    store.getState().bindSessionStream(sid, (wire) => {
      response = wire
      return () => {}
    }, {
      onEvent: (event, data, ts) => {
        if (mounted) uiUpdates++
        store.getState().applySessionLifecycleEvent(sid.current, event, data, ts)
      },
    })
    assert.equal(store.getState().sessionsById[sid.current].streaming, true)
    mounted = false
    assert.ok(response)
    response.onEvent('done', {}, 2000)
    assert.equal(store.getState().sessionsById[sid.current].streaming, false)
    assert.equal(store.getState().sessionsById[sid.current].abortFn, null)
    assert.equal(uiUpdates, 0)
    store.getState().setCurrentUser('bob')
    response.onEvent('turn_start', {}, 3000)
    assert.equal(store.getState().sessionsById[sid.current], undefined)
  })

  it('keeps the original model after a failed switch and only adopts the committed binding', () => {
    const store = createZhiweiStore('alice', createMemoryStorage())
    const session = makeSession({ id: 's-switch', provider_id: 'old', model_id: 'original', effort: 'medium', updated_at: '1970-01-01T00:00:01Z' })
    const target = {
      session_id: session.id,
      provider_id: 'new',
      model: 'replacement',
      effort: 'high',
      subagent_enabled: true,
      subagent_provider_id: 'sub',
      subagent_model_id: 'inspector',
      subagent_effort: 'low',
    }
    const sticky = store.getState().stickyPref
    store.getState().openHistoricalSession(session)
    store.getState().applySessionLifecycleEvent(session.id, 'resolved', target, 2000)
    store.getState().applySessionLifecycleEvent(session.id, 'error', {}, 3000)
    assert.equal(store.getState().sessionsById[session.id].pinnedModel?.model_id, 'original')

    store.getState().applySessionLifecycleEvent(session.id, 'resolved', target, 4000)
    store.getState().applySessionLifecycleEvent(session.id, 'model_binding_committed', target, 5000)
    store.getState().applySessionLifecycleEvent(session.id, 'done', {}, 6000)
    store.getState().hydrateHistoricalSession(session)
    const runtime = store.getState().sessionsById[session.id]
    assert.deepEqual(runtime.pinnedModel, { provider_id: 'new', model_id: 'replacement', effort: 'high' })
    assert.deepEqual(runtime.pinnedSubagent, { enabled: true, provider_id: 'sub', model_id: 'inspector', effort: 'low' })
    assert.equal(store.getState().stickyPref, sticky)
  })

  it('keeps active SSE streams alive across session switches and caps concurrent SSE at 4 with LRU eviction & re-attach', () => {
    const storage = createMemoryStorage()
    const store = createZhiweiStore('user-alice', storage)
    const aborted: string[] = []

    // Start 4 concurrent streams (s1..s4)
    for (let i = 1; i <= MAX_CONCURRENT_SSE; i++) {
      const sid = `sess-${i}`
      store.getState().openHistoricalSession(makeSession({ id: sid }))
      store.getState().registerStreamSubscription(sid, () => aborted.push(sid))
    }
    assert.deepEqual(aborted, [] as string[])
    assert.equal(getActiveStreamSessionIds(store.getState().sessionsById).length, 4)

    // Switch back to sess-1 -> no stream is aborted and needsReattachOnSwitch is false
    store.getState().switchSession('sess-1')
    assert.deepEqual(aborted, [] as string[])
    assert.equal(needsReattachOnSwitch(store.getState(), 'sess-1'), false)

    // Start a 5th concurrent stream (sess-5) while viewing sess-5 -> oldest non-active (sess-2) is evicted
    store.getState().openHistoricalSession(makeSession({ id: 'sess-5' }))
    store.getState().registerStreamSubscription('sess-5', () => aborted.push('sess-5'))

    assert.deepEqual(aborted, ['sess-2'])
    assert.equal(getActiveStreamSessionIds(store.getState().sessionsById).length, 4)
    assert.equal(store.getState().sessionsById['sess-2'].abortFn, null)
    // sess-2 is still streaming in the Go turn broker, so switching back triggers seamless re-attach
    assert.equal(store.getState().sessionsById['sess-2'].streaming, true)
    assert.equal(needsReattachOnSwitch(store.getState(), 'sess-2'), true)
    // sess-1 was kept alive and does NOT need re-attach
    assert.equal(needsReattachOnSwitch(store.getState(), 'sess-1'), false)
  })

  it('settles pending subagents when a parent is interrupted without subagent_done', () => {
    for (const event of ['stopped', 'error', 'quota_exhausted', 'max_turns_paused']) {
      let state = createInitialZhiweiState('alice', createMemoryStorage(), 1000)
      state = applySessionLifecycleEventState(state, 's', 'subagent_done', { subagent_id: 'a' }, 1020)
      state = applySessionLifecycleEventState(state, 's', 'subagent_start', { subagent_id: 'b' }, 1030)
      state = applySessionLifecycleEventState(state, 's', event, {}, 1200)
      state = applySessionLifecycleEventState(state, 's', 'subagent_progress', { subagent_id: 'b', step: 3 }, 1220)
      const { a, b } = state.sessionsById.s.subagents
      assert.equal(a.status, 'done')
      assert.equal(a.endedAt, 1020)
      assert.equal(b.raw_status, event === 'error' ? 'failed' : 'stopped')
      assert.equal(b.endedAt, 1200)
    }
  })

  it('tracks isolated subagent, max_turns_paused, quota_exhausted, and experience_proposed events per session', () => {
    const storage = createMemoryStorage()
    let state = createInitialZhiweiState('user-alice', storage, 1000)
    state = openHistoricalSessionState(state, makeSession({ id: 'sess-a' }), 1001)
    state = openHistoricalSessionState(state, makeSession({ id: 'sess-b' }), 1002)

    state = applySessionLifecycleEventState(
      state,
      'sess-a',
      'subagent_start',
      {
        subagent_id: 'sub-1',
        subagent_name: '日志检索代理',
        subagent_model: 'qwen-plus',
        summary: '扫描 ingress-nginx 502 错误',
      },
      1010,
    )
    state = applySessionLifecycleEventState(
      state,
      'sess-a',
      'subagent_progress',
      { subagent_id: 'sub-1', step: 2, summary: '发现 upstream 超时' },
      1020,
    )
    state = applySessionLifecycleEventState(
      state,
      'sess-a',
      'subagent_done',
      { subagent_id: 'sub-1', elapsed_ms: 1840 },
      1030,
    )

    assert.equal(state.sessionsById['sess-a'].subagents['sub-1'].status, 'done')
    assert.equal(state.sessionsById['sess-a'].subagents['sub-1'].step, 2)
    assert.deepEqual(state.sessionsById['sess-b'].subagents, {})

    state = applySessionLifecycleEventState(
      state,
      'sess-b',
      'max_turns_paused',
      { max_turns: 25, current_turns: 25, can_resume: true, message: '已达单轮最大步数' },
      1040,
    )
    assert.equal(state.sessionsById['sess-b'].maxTurnsPaused?.paused, true)
    assert.equal(state.sessionsById['sess-b'].maxTurnsPaused?.max_turns, 25)
    assert.equal(state.sessionsById['sess-a'].maxTurnsPaused, null)

    state = applySessionLifecycleEventState(
      state,
      'sess-b',
      'quota_exhausted',
      { quota_mode: 'cost', quota_limit: 10, quota_used: 10.02, message: '本月配额已用尽' },
      1050,
    )
    assert.equal(state.sessionsById['sess-b'].quotaAlert?.quota_mode, 'cost')
    assert.equal(state.sessionsById['sess-a'].quotaAlert, null)
  })

  it('maintains activeRuns from global events and supports splitSessionId toggling', () => {
    const storage = createMemoryStorage()
    const store = createZhiweiStore('user-alice', storage)

    const nextRuns = applyGlobalAgentEventState({}, 'runs_snapshot', {
      runs: [
        {
          session_id: 's1',
          title: '排查 Redis OOM',
          status: 'running',
          started_at: '2026-01-01T00:00:00Z',
          pending_confirms: 0,
        },
      ],
    })
    store.getState().setActiveRuns(nextRuns)
    assert.equal(store.getState().activeRuns['s1']?.title, '排查 Redis OOM')

    store.getState().applyGlobalEvent('run_updated', {
      run: {
        session_id: 's1',
        title: '排查 Redis OOM',
        status: 'waiting_confirm',
        started_at: '2026-01-01T00:00:00Z',
        pending_confirms: 1,
      },
    })
    assert.equal(store.getState().activeRuns['s1']?.pending_confirms, 1)

    store.getState().toggleSplitSession('s1')
    assert.equal(store.getState().splitSessionId, 's1')
    store.getState().toggleSplitSession('s1')
    assert.equal(store.getState().splitSessionId, null)

    store.getState().applyGlobalEvent('run_done', { session_id: 's1', status: 'done' })
    assert.equal(store.getState().activeRuns['s1'], undefined)
  })

  it('supports canonical SubagentSsePayload fields, step_usage main/subagent split, and num_turns in max_turns_paused', () => {
    const storage = createMemoryStorage()
    let state = createInitialZhiweiState('user-alice', storage, 1000)
    state = openHistoricalSessionState(state, makeSession({ id: 'sess-sub' }), 1001)
    state = applySessionLifecycleEventState(state, 'sess-sub', 'turn_start', { message: '排查集群异常' }, 1005)

    state = applySessionLifecycleEventState(
      state,
      'sess-sub',
      'subagent_start',
      {
        task_id: 'task-k8s-1',
        tool_use_id: 'tu-1',
        subagent_type: 'k8s-inspector',
        description: '排查 prod 命名空间 CrashLoopBackOff Pod',
        last_tool_name: null,
        summary: null,
        usage: null,
        model_label: 'DeepSeek V4',
        status: 'running',
      },
      1010,
    )
    assert.equal(state.sessionsById['sess-sub'].subagents['task-k8s-1']?.status, 'running')
    assert.equal(state.sessionsById['sess-sub'].subagents['task-k8s-1']?.name, 'k8s-inspector')
    assert.equal(state.sessionsById['sess-sub'].subagents['task-k8s-1']?.model, 'DeepSeek V4')

    state = applySessionLifecycleEventState(
      state,
      'sess-sub',
      'subagent_progress',
      {
        task_id: 'task-k8s-1',
        tool_use_id: 'tu-1',
        subagent_type: 'k8s-inspector',
        description: '排查 prod 命名空间 CrashLoopBackOff Pod',
        last_tool_name: 'mcp__kubea__get_pod_detail',
        summary: '正在拉取 Pod 事件与退出码',
        usage: { total_tokens: 1450, tool_uses: 3, duration_ms: 2100 },
        model_label: 'DeepSeek V4',
        status: 'running',
      },
      1020,
    )
    const prog = state.sessionsById['sess-sub'].subagents['task-k8s-1']
    assert.equal(prog?.last_tool_name, 'mcp__kubea__get_pod_detail')
    assert.equal(prog?.step, 3)
    assert.equal(prog?.usage?.total_tokens, 1450)
    assert.equal(prog?.elapsed_ms, 2100)

    state = applySessionLifecycleEventState(
      state,
      'sess-sub',
      'subagent_done',
      {
        task_id: 'task-k8s-1',
        tool_use_id: 'tu-1',
        subagent_type: 'k8s-inspector',
        description: '排查 prod 命名空间 CrashLoopBackOff Pod',
        last_tool_name: 'mcp__kubea__get_pod_logs_k8s',
        summary: '定位到 order-svc OOMKilled (Exit 137)',
        usage: { total_tokens: 2800, tool_uses: 5, duration_ms: 4200 },
        model_label: 'DeepSeek V4',
        status: 'completed',
      },
      1030,
    )
    const doneSub = state.sessionsById['sess-sub'].subagents['task-k8s-1']
    assert.equal(doneSub?.status, 'done')
    assert.equal(doneSub?.raw_status, 'completed')
    assert.equal(doneSub?.elapsed_ms, 4200)
    assert.equal(doneSub?.usage?.tool_uses, 5)

    // Stopped/failed status maps to error state while preserving raw_status
    state = applySessionLifecycleEventState(
      state,
      'sess-sub',
      'subagent_done',
      {
        task_id: 'task-obs-2',
        subagent_type: 'obs-investigator',
        description: '日志检索超时',
        status: 'failed',
      },
      1035,
    )
    assert.equal(state.sessionsById['sess-sub'].subagents['task-obs-2']?.status, 'error')
    assert.equal(state.sessionsById['sess-sub'].subagents['task-obs-2']?.raw_status, 'failed')

    // step_usage splits main vs subagent
    state = applySessionLifecycleEventState(
      state,
      'sess-sub',
      'step_usage',
      { role_kind: 'main', input_tokens: 800, output_tokens: 200, cost_amount: 0.02, cost_currency: 'CNY' },
      1040,
    )
    state = applySessionLifecycleEventState(
      state,
      'sess-sub',
      'step_usage',
      { parent_id: 'tu-1', role_kind: 'subagent', input_tokens: 500, output_tokens: 100, cost_amount: 0.01, cost_currency: 'CNY' },
      1041,
    )
    assert.equal(state.sessionsById['sess-sub'].usageBreakdown?.main.steps, 1)
    assert.equal(state.sessionsById['sess-sub'].usageBreakdown?.main.input_tokens, 800)
    assert.equal(state.sessionsById['sess-sub'].usageBreakdown?.subagent.steps, 1)
    assert.equal(state.sessionsById['sess-sub'].usageBreakdown?.subagent.output_tokens, 100)

    // max_turns_paused supports num_turns alias from sidecar
    state = applySessionLifecycleEventState(
      state,
      'sess-sub',
      'max_turns_paused',
      { max_turns: 150, num_turns: 150 },
      1050,
    )
    assert.equal(state.sessionsById['sess-sub'].maxTurnsPaused?.current_turns, 150)
  })

  it('verify registerStreamSubscriptionState handles eviction cleanly', () => {
    const storage = createMemoryStorage()
    let state = createInitialZhiweiState('user-alice', storage, 1)
    for (let i = 1; i <= 4; i++) {
      const res = registerStreamSubscriptionState(state, `s${i}`, () => {}, 10 + i, 4)
      state = res.nextState
      assert.equal(res.evictedAborts.length, 0)
    }
    state = { ...state, activeSessionId: 's5' }
    const fifth = registerStreamSubscriptionState(state, 's5', () => {}, 20, 4)
    assert.equal(fifth.evictedAborts.length, 1)
    assert.equal(fifth.evictedAborts[0].sessionId, 's1')
  })

  it('handles global SSE snapshot, run_finished, and quota_alert (scoped and global)', () => {
    const storage = createMemoryStorage()
    const store = createZhiweiStore('user-alice', storage)
    let emitted: ((event: string, data: Record<string, unknown>, ts?: number) => void) | null = null

    const disconnect = store.getState().connectAgentEvents({
      subscribe: (handlers) => {
        emitted = handlers.onEvent as (event: string, data: Record<string, unknown>, ts?: number) => void
        return () => {}
      },
      fetchRunningTurns: async () => [],
    })

    // 1. Canonical 'snapshot' event replaces activeRuns
    emitted!('snapshot', {
      runs: [
        {
          session_id: 'sess-snap-1',
          title: '网关 502 排查',
          status: 'running',
          started_at: '2026-12-09T01:00:00Z',
          pending_confirms: 0,
        },
      ],
    })
    assert.equal(store.getState().eventsConnected, true)
    assert.equal(store.getState().activeRuns['sess-snap-1']?.title, '网关 502 排查')

    // 2. Canonical 'run_finished' event removes finished run
    emitted!('run_finished', {
      run: {
        session_id: 'sess-snap-1',
        title: '网关 502 排查',
        status: 'done',
        started_at: '2026-12-09T01:00:00Z',
        pending_confirms: 0,
      },
    })
    assert.equal(store.getState().activeRuns['sess-snap-1'], undefined)

    // 3. quota_alert with explicit session_id (without run) updates that session before !run?.session_id
    emitted!('quota_alert', {
      session_id: 'sess-q-target',
      quota_alert: {
        code: 'quota_exhausted',
        message: '指定会话配额已耗尽',
        quota_mode: 'cost',
        quota_limit: 50,
        quota_used: 50.1,
        quota_scope: 'pool',
      },
    }, 5000)
    assert.equal(store.getState().sessionsById['sess-q-target']?.quotaAlert?.message, '指定会话配额已耗尽')
    assert.equal(store.getState().sessionsById['sess-q-target']?.quotaAlert?.quota_scope, 'pool')
    assert.equal(store.getState().globalQuotaAlert, null)

    // 4. quota_alert without session_id (backend /api/agent/events shape) updates globalQuotaAlert and active session
    emitted!('quota_alert', {
      quota_alert: {
        quota_mode: 'turns',
        limit: 20,
        used: 20,
        pool_exhausted: true,
        reason: 'turns_limit_reached',
      },
    }, 6000)
    assert.equal(store.getState().globalQuotaAlert?.quota_mode, 'turns')
    assert.equal(store.getState().globalQuotaAlert?.quota_limit, 20)
    assert.equal(store.getState().globalQuotaAlert?.quota_used, 20)
    assert.equal(store.getState().globalQuotaAlert?.quota_scope, 'pool')
    assert.equal(store.getState().sessionsById[NEW_SESSION_ID]?.quotaAlert?.quota_limit, 20)

    // 5. Flat quota_alert payload without nested quota_alert key also works
    store.getState().applyGlobalEvent('quota_alert', {
      code: 'quota_exhausted',
      message: '个人月度额度耗尽',
      quota_mode: 'weighted_tokens',
      quota_limit: 100000,
      quota_used: 100500,
    }, 7000)
    assert.equal(store.getState().globalQuotaAlert?.message, '个人月度额度耗尽')
    assert.equal(store.getState().globalQuotaAlert?.quota_mode, 'weighted_tokens')

    disconnect()
  })

  it('tracks subagent_fallback in session runtime and clears on turn_start', () => {
    const storage = createMemoryStorage()
    let state = createInitialZhiweiState('user-alice', storage, 1000)
    state = openHistoricalSessionState(state, makeSession({ id: 'sess-fb' }), 1001)
    state = applySessionLifecycleEventState(state, 'sess-fb', 'turn_start', { message: '排查集群' }, 1005)
    state = applySessionLifecycleEventState(
      state,
      'sess-fb',
      'subagent_start',
      {
        task_id: 'sub-task-1',
        subagent_type: 'k8s-inspector',
        description: '排查 Pod 状态',
        model_label: 'qwen-plus',
        status: 'running',
      },
      1010,
    )

    state = applySessionLifecycleEventState(
      state,
      'sess-fb',
      'subagent_fallback',
      {
        subagent_status: 'fallback',
        from_model: 'qwen-plus',
        subagent_model: 'deepseek-chat',
        subagent_provider: 'prov-main',
        reason: '子模型调用异常（HTTP 429），已自动回退主模型 deepseek-chat',
      },
      1020,
    )
    const rt = state.sessionsById['sess-fb']
    assert.equal(rt.subagentFallback?.to_model, 'deepseek-chat')
    assert.equal(rt.subagentFallback?.from_model, 'qwen-plus')
    assert.match(rt.subagentFallback?.reason ?? '', /429/)
    assert.equal(rt.subagents['sub-task-1']?.fallbackReason, rt.subagentFallback?.reason)
    assert.equal(rt.subagents['sub-task-1']?.model, 'deepseek-chat')

    // Subsequent subagent_done preserves fallback metadata
    state = applySessionLifecycleEventState(
      state,
      'sess-fb',
      'subagent_done',
      { task_id: 'sub-task-1', status: 'completed', summary: '已完成' },
      1030,
    )
    assert.equal(
      state.sessionsById['sess-fb'].subagents['sub-task-1']?.fallbackReason,
      rt.subagentFallback?.reason,
    )

    // Next turn clears subagentFallback
    state = applySessionLifecycleEventState(state, 'sess-fb', 'turn_start', { message: '下一轮' }, 2000)
    assert.equal(state.sessionsById['sess-fb'].subagentFallback, null)
  })

  it('merges partial user preference updates with existing stickyPref so subagent and main fields are preserved', () => {
    const storage = createMemoryStorage()
    let state = createInitialZhiweiState('user-alice', storage, 1000)
    state = setSessionModelSelectionState(
      state,
      NEW_SESSION_ID,
      { provider_id: 'prov-main', model_id: 'claude-sonnet-4-5', effort: 'high' },
      storage,
    )
    state = setSessionSubagentSelectionState(
      state,
      NEW_SESSION_ID,
      { enabled: false, provider_id: 'prov-sub', model_id: 'deepseek-chat', effort: 'low' },
      storage,
    )

    const afterMainChange = mergeUserAiPreferencesPayload(state.stickyPref, {
      last_provider_id: 'prov-other',
      last_model_id: 'gpt-5',
      last_effort: 'max',
    })
    assert.deepEqual(afterMainChange, {
      last_provider_id: 'prov-other',
      last_model_id: 'gpt-5',
      last_effort: 'max',
      subagent_enabled: false,
      subagent_provider_id: 'prov-sub',
      subagent_model_id: 'deepseek-chat',
      subagent_effort: 'low',
    })

    const afterSubChange = mergeUserAiPreferencesPayload(state.stickyPref, {
      subagent_enabled: true,
      subagent_provider_id: 'prov-sub-2',
      subagent_model_id: 'qwen-max',
      subagent_effort: 'medium',
    })
    assert.deepEqual(afterSubChange, {
      last_provider_id: 'prov-main',
      last_model_id: 'claude-sonnet-4-5',
      last_effort: 'high',
      subagent_enabled: true,
      subagent_provider_id: 'prov-sub-2',
      subagent_model_id: 'qwen-max',
      subagent_effort: 'medium',
    })
  })

  it('hydrateHistoricalSessionState populates runtime without changing activeSessionId and quota preserves currency', () => {
    const storage = createMemoryStorage()
    let state = createInitialZhiweiState('user-alice', storage, 1000)
    const splitTarget: AiSession = {
      id: 'sess-split',
      sdk_session_id: 'sdk-split',
      title: 'Split Session',
      provider_id: 'p-1',
      provider_name: 'DeepSeek',
      model_id: 'deepseek-v4-pro',
      effort: 'high',
      created_at: '',
      updated_at: '',
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cost_usd: 0,
    }
    state = hydrateHistoricalSessionState(state, splitTarget, 2000)
    assert.equal(state.activeSessionId, NEW_SESSION_ID)
    assert.equal(state.sessionsById['sess-split']?.pinnedModel?.model_id, 'deepseek-v4-pro')
    assert.equal(state.sessionsById['sess-split']?.modelLocked, true)

    state = applySessionLifecycleEventState(
      state,
      'sess-split',
      'quota_exhausted',
      { quota_mode: 'cost', currency: 'USD', quota_limit: 5, quota_used: 5.01, message: 'USD quota exceeded' },
      3000,
    )
    assert.equal(state.sessionsById['sess-split'].quotaAlert?.currency, 'USD')
  })

  it('allows force model/subagent override on quota-unlocked historical session without mutating stickyPref, and keeps forked session unlocked', () => {
    const storage = createMemoryStorage()
    let state = createInitialZhiweiState('user-alice', storage, 1000)
    state = setSessionModelSelectionState(
      state,
      NEW_SESSION_ID,
      { provider_id: 'prov-sticky', model_id: 'model-sticky', effort: 'medium' },
      storage,
    )

    // Locked historical session ignores normal setSessionModelSelection, but updates in-place with { force: true } without touching stickyPref
    const lockedSess = makeSession({
      id: 'sess-locked',
      provider_id: 'prov-old',
      model_id: 'model-old',
      effort: 'low',
    })
    state = openHistoricalSessionState(state, lockedSess, 2000)
    assert.equal(state.sessionsById['sess-locked']?.modelLocked, true)

    state = setSessionModelSelectionState(
      state,
      'sess-locked',
      { provider_id: 'prov-new', model_id: 'model-new', effort: 'high' },
      storage,
    )
    assert.equal(state.sessionsById['sess-locked']?.pinnedModel?.model_id, 'model-old')

    state = setSessionModelSelectionState(
      state,
      'sess-locked',
      { provider_id: 'prov-new', model_id: 'model-new', effort: 'high' },
      storage,
      { force: true },
    )
    assert.deepEqual(state.sessionsById['sess-locked']?.pinnedModel, {
      provider_id: 'prov-new',
      model_id: 'model-new',
      effort: 'high',
    })
    assert.deepEqual(state.stickyPref.main, {
      provider_id: 'prov-sticky',
      model_id: 'model-sticky',
      effort: 'medium',
    })

    state = setSessionSubagentSelectionState(
      state,
      'sess-locked',
      { enabled: true, provider_id: 'prov-sub', model_id: 'sub-model', effort: 'low' },
      storage,
      { force: true },
    )
    assert.equal(state.sessionsById['sess-locked']?.pinnedSubagent.model_id, 'sub-model')
    assert.equal(state.stickyPref.subagent.model_id, '')

    // Forked system session with empty provider_id/model_id must open unlocked and inherit stickyPref.main
    const forkedSess = makeSession({
      id: 'sess-forked',
      provider_id: '',
      provider_name: '',
      model_id: '',
      effort: '',
    })
    state = openHistoricalSessionState(state, forkedSess, 3000)
    assert.equal(state.sessionsById['sess-forked']?.modelLocked, false)
    assert.deepEqual(state.sessionsById['sess-forked']?.pinnedModel, {
      provider_id: 'prov-sticky',
      model_id: 'model-sticky',
      effort: 'medium',
    })
  })

  it('skips quota-exhausted providers in resolveBlankSessionModel, supports 3-state derivePinnedSubagentFromSession, and syncs preferences', () => {
    const providers = makeProviders().map((p) =>
      p.id === 'prov-claude'
        ? {
            ...p,
            my_quota: {
              allowed: false,
              reason: 'pool_quota_exceeded',
              quota_mode: 'cost' as const,
              currency: 'CNY' as const,
              limit: 100,
              used: 100,
              remaining: 0,
              period: 'monthly' as const,
            },
          }
        : p,
    )
    const picked = resolveBlankSessionModel(
      { main: null, subagent: { enabled: true, provider_id: '', model_id: '', effort: 'medium' } },
      providers,
    )
    assert.equal(picked?.provider_id, 'prov-deepseek')

    // 3-state subagent derivation
    const fallbackSub = { enabled: true, provider_id: '', model_id: '', effort: 'low' as const }
    const followMainSess = makeSession({ subagent_enabled: true, subagent_provider_id: '', subagent_model_id: '', subagent_effort: '' })
    assert.deepEqual(derivePinnedSubagentFromSession(followMainSess, fallbackSub), {
      enabled: true,
      provider_id: '',
      model_id: '',
      effort: 'low',
    })
    const explicitOffSess = makeSession({ subagent_enabled: false, subagent_provider_id: 'prov-claude', subagent_model_id: 'claude-sonnet-4-5', subagent_effort: 'high' })
    assert.equal(derivePinnedSubagentFromSession(explicitOffSess, fallbackSub).enabled, false)

    // syncUserPreferencesState always syncs stickyPref.subagent (even when NEW_SESSION_ID is absent or locked)
    const storage = createMemoryStorage()
    let state = createInitialZhiweiState('user-alice', storage, 1000)
    state = openHistoricalSessionState(state, makeSession({ id: 'sess-locked' }), 2000)
    state = syncUserPreferencesState(
      state,
      {
        last_provider_id: 'prov-deepseek',
        last_model_id: 'deepseek-reasoner',
        last_effort: 'high',
        subagent_enabled: true,
        subagent_provider_id: '',
        subagent_model_id: '',
        subagent_effort: 'low',
      },
      storage,
    )
    assert.deepEqual(state.stickyPref.subagent, {
      enabled: true,
      provider_id: '',
      model_id: '',
      effort: 'low',
    })
    assert.equal(state.stickyPref.main?.model_id, 'deepseek-reasoner')
  })
})
