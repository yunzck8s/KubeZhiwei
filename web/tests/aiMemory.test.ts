import { describe, it, beforeEach, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import {
  getPersonalMemoryPreferences,
  listMemoryDreamRuns,
  quarantineTroubleshootingExperience,
  recordExperienceFeedback,
  setPersonalMemoryPreferences,
  triggerMemoryDreamRun,
  undoMemory,
} from '../src/api/aiMemory.ts'
import { useZhiweiMemoryEvents } from '../src/stores/useZhiweiMemoryEvents.ts'

beforeEach(() => {
  if (!('localStorage' in globalThis)) {
    const store = new Map<string, string>()
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      value: {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => { store.set(k, v) },
        removeItem: (k: string) => { store.delete(k) },
        clear: () => { store.clear() },
      },
    })
  }
})

afterEach(() => {
  useZhiweiMemoryEvents.getState().resetAll()
})

describe('aiMemory API wire contracts', () => {
  it('undo posts the originating session, turn and exact stored revision', async (t) => {
    const body = { session_id: 's', turn_id: 't', id: 'm', expected_revision: 3 }
    t.mock.method(globalThis, 'fetch', async (url: string, init: RequestInit) => {
      assert.equal(url, '/api/agent/memories/undo')
      assert.equal(init.method, 'POST')
      assert.deepEqual(JSON.parse(String(init.body)), body)
      return Response.json({ data: { undone: true } })
    })
    assert.deepEqual(await undoMemory(body), { undone: true })
  })

  it('calls preference GET/PUT with partial bodies', async (t) => {
    const calls: Array<{ url: string; method: string; body?: unknown }> = []
    t.mock.method(globalThis, 'fetch', async (url: string | URL, init?: RequestInit) => {
      calls.push({
        url: String(url),
        method: init?.method ?? 'GET',
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      })
      return Response.json({
        data: {
          hygiene_enabled: true,
          revision: 4,
          auto_memory_enabled: true,
        },
      })
    })

    const prefs = await getPersonalMemoryPreferences()
    assert.equal(prefs.hygiene_enabled, true)
    assert.equal(prefs.auto_memory_enabled, true)

    await setPersonalMemoryPreferences({ auto_memory_enabled: false, expected_revision: 4 })
    assert.deepEqual(calls, [
      { url: '/api/agent/memories/dream/preference', method: 'GET', body: undefined },
      {
        url: '/api/agent/memories/dream/preference',
        method: 'PUT',
        body: { auto_memory_enabled: false, expected_revision: 4 },
      },
    ])
  })

  it('calls dream run POST and normalizes dream runs GET responses', async (t) => {
    const calls: Array<{ url: string; method: string; body?: unknown }> = []
    let mode: 'array' | 'items' = 'array'
    t.mock.method(globalThis, 'fetch', async (url: string | URL, init?: RequestInit) => {
      const u = String(url)
      calls.push({
        url: u,
        method: init?.method ?? 'GET',
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      })
      if (init?.method === 'POST') {
        return Response.json({
          data: {
            run_id: 'run-1',
            scope: 'personal',
            status: 'succeeded',
            scanned_sessions: 3,
            proposed_count: 2,
            deduped_count: 1,
            started_at: '2026-12-26T05:00:00Z',
            finished_at: '2026-12-26T05:00:02Z',
          },
        })
      }
      if (mode === 'array') {
        return Response.json({
          data: [
            {
              run_id: 'run-1',
              scope: 'personal',
              status: 'succeeded',
              scanned_sessions: 3,
              proposed_count: 2,
              deduped_count: 1,
              started_at: '2026-12-26T05:00:00Z',
            },
          ],
        })
      }
      return Response.json({
        data: {
          items: [
            {
              run_id: 'run-2',
              scope: 'personal',
              status: 'failed',
              scanned_sessions: 0,
              proposed_count: 0,
              deduped_count: 0,
              started_at: '2026-12-26T05:01:00Z',
              error_msg: 'lock busy',
            },
          ],
        },
      })
    })

    const run = await triggerMemoryDreamRun({ scope: 'personal', force: true })
    assert.equal(run.run_id, 'run-1')
    assert.equal(run.status, 'succeeded')
    assert.equal(run.proposed_count, 2)

    const list1 = await listMemoryDreamRuns({ scope: 'personal', limit: 10 })
    assert.equal(list1.length, 1)
    assert.equal(list1[0].run_id, 'run-1')

    mode = 'items'
    const list2 = await listMemoryDreamRuns({ scope: 'personal', limit: 10 })
    assert.equal(list2.length, 1)
    assert.equal(list2[0].run_id, 'run-2')
    assert.equal(list2[0].error_msg, 'lock busy')

    assert.equal(calls[0].url, '/api/agent/memories/dream/run')
    assert.deepEqual(calls[0].body, { scope: 'personal', force: true })
    assert.match(calls[1].url, /\/api\/agent\/memories\/dream\/runs\?/)
    assert.match(calls[1].url, /scope=personal/)
    assert.match(calls[1].url, /limit=10/)
  })

  it('calls quarantine and feedback endpoints with frozen payload shapes', async (t) => {
    const calls: Array<{ url: string; method: string; body?: unknown }> = []
    t.mock.method(globalThis, 'fetch', async (url: string | URL, init?: RequestInit) => {
      calls.push({
        url: String(url),
        method: init?.method ?? 'GET',
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      })
      return Response.json({ data: { id: 'exp-1', status: 'quarantined', recorded: true } })
    })

    await quarantineTroubleshootingExperience('exp/1', { expected_revision: 3, reason: '过时步骤' })
    await recordExperienceFeedback('exp/1', {
      session_id: 's-1',
      turn_id: 't-1',
      event_type: 'irrelevant', expected_revision: 3,
    })

    assert.deepEqual(calls, [
      {
        url: '/api/agent/experiences/exp%2F1/quarantine',
        method: 'POST',
        body: { expected_revision: 3, reason: '过时步骤' },
      },
      {
        url: '/api/agent/experiences/exp%2F1/reference',
        method: 'POST',
        body: { session_id: 's-1', turn_id: 't-1', event_type: 'irrelevant', expected_revision: 3 },
      },
    ])
  })
})

describe('useZhiweiMemoryEvents store', () => {
  const create = { id: 'm', destination: 'memory', kind: 'note', title: '新建', revision: 1, operation: 'create' } as const
  const update = { ...create, title: '修改', revision: 2, operation: 'update' } as const
  const t1 = { session_id: 's', turn_id: 't1', recalls: [], saved: [create] }
  const t2 = { session_id: 's', turn_id: 't2', recalls: [], saved: [update] }
  const saved = (turn: string, session = 's') => useZhiweiMemoryEvents.getState().bySession[session]?.[turn]?.saved ?? []

  it('removes the old create when a newer SSE arrives in another turn, even across sessions', () => {
    const store = useZhiweiMemoryEvents.getState()
    const other = { ...create, id: 'other' }
    store.appendTurnSaved('s', 't1', [create, other])
    assert.deepEqual(store.appendTurnSaved('other-session', 't2', [update]), [update])
    assert.deepEqual(saved('t1'), [other])
    store.dismissSavedItem(create)
    store.hydrateSessionRecalls('s', { t1: { ...t1, saved: [create, other] } })
    assert.deepEqual(saved('t1'), [other])
    assert.deepEqual(saved('t2', 'other-session'), [update])
  })

  it('rejects both late creates and older detail after a live update', () => {
    const store = useZhiweiMemoryEvents.getState()
    store.appendTurnSaved('s', 't2', [update])
    assert.deepEqual(store.appendTurnSaved('s', 't1', [create]), [])
    store.hydrateSessionRecalls('s', { t1, t2: { ...t2, saved: [] } })
    assert.deepEqual(saved('t1'), [])
    assert.deepEqual(saved('t2'), [update])
  })

  it('takes the highest revision across history turns regardless of order and suppresses SSE replay', () => {
    const store = useZhiweiMemoryEvents.getState()
    for (const records of [{ t1, t2 }, { t2, t1 }]) {
      store.resetAll()
      store.appendTurnSaved('s', 't1', [create])
      store.hydrateSessionRecalls('s', records)
      assert.deepEqual(saved('t1'), [])
      assert.deepEqual(saved('t2'), [update])
      assert.deepEqual(store.appendTurnSaved('s', 't1', [create]), [])
      assert.deepEqual(store.appendTurnSaved('s', 't2', [update]), [])
    }
  })

  it('clears confirmed history on an explicit empty list but retains unconfirmed live saves', () => {
    const store = useZhiweiMemoryEvents.getState()
    const live = { ...create, id: 'other' }
    store.hydrateSessionRecalls('s', { t1 })
    assert.deepEqual(store.appendTurnSaved('s', 't1', [create, live]), [live])
    const empty = { t1: { ...t1, saved: [] } }
    store.hydrateSessionRecalls('s', empty)
    assert.deepEqual(saved('t1'), [live])
    assert.deepEqual(store.appendTurnSaved('s', 't1', [create]), [])
    store.hydrateSessionRecalls('s', { t1: { ...t1, saved: [live] } })
    store.hydrateSessionRecalls('s', empty)
    assert.deepEqual(saved('t1'), [])
    assert.deepEqual(store.appendTurnSaved('s', 't2', [update]), [update])
  })

  it('persists only disabled real sessions, scopes them to the user and clears a discarded blank draft', () => {
    const store = useZhiweiMemoryEvents.getState()
    store.setCurrentUser('memory-alice')
    store.setMemoryDisabled('__new__', true)
    store.clearSession('__new__')
    assert.deepEqual(useZhiweiMemoryEvents.getState().memoryDisabledBySession, {})
    store.setMemoryDisabled('__new__', true)
    store.migrateSessionKey('__new__', 'session-1')
    store.setMemoryDisabled('__new__', true)
    store.setTurnRecalls('session-1', 't', [{ id: 'm', kind: 'note', layer: 'personal', title: 'private' }])
    store.setCurrentUser('memory-bob')
    assert.deepEqual(useZhiweiMemoryEvents.getState().bySession, {})
    assert.deepEqual(useZhiweiMemoryEvents.getState().memoryDisabledBySession, {})
    store.resetAll()
    store.setCurrentUser('memory-alice')
    assert.deepEqual(useZhiweiMemoryEvents.getState().bySession, {})
    assert.deepEqual(useZhiweiMemoryEvents.getState().memoryDisabledBySession, { 'session-1': true })
    store.clearSession('session-1')
    store.resetAll()
    store.setCurrentUser('memory-alice')
    assert.deepEqual(useZhiweiMemoryEvents.getState().memoryDisabledBySession, {})
  })

  it('deduplicates updates and suppresses undone records on history hydration and SSE replay', () => {
    const store = useZhiweiMemoryEvents.getState()
    const first = { id: 'm', destination: 'memory', kind: 'note', title: '新建', revision: 1, operation: 'create' } as const
    const next = { ...first, title: '修改', revision: 2, operation: 'update' } as const
    const pending = { inbox_id: 'i', destination: 'inbox', kind: 'note', title: '建议', revision: 1 } as const
    assert.deepEqual(store.appendTurnSaved('s', 't', [first, pending]), [first])
    store.dismissSavedItem(first)
    store.hydrateSessionRecalls('s', { t: { session_id: 's', turn_id: 't', recalls: [], saved: [pending, first] } })
    assert.deepEqual(store.appendTurnSaved('s', 't', [pending, first]), [])
    assert.deepEqual(useZhiweiMemoryEvents.getState().bySession.s.t.saved, [])
    assert.deepEqual(store.appendTurnSaved('s', 't', [next]), [next])
    assert.deepEqual(store.appendTurnSaved('s', 't', [next, first]), [])
    assert.deepEqual(useZhiweiMemoryEvents.getState().bySession.s.t.saved, [next])
  })

  it('respects server revision, drops stale replies, isolates policy across accounts', () => {
    const store = useZhiweiMemoryEvents.getState()
    store.setCurrentUser('policy-alice')
    store.setMemoryDisabled('s', true)
    store.applyPolicy('s', { policy_revision: 4, memory_disabled: true })
    store.applyPolicy('s', { policy_revision: 3, memory_disabled: false })
    store.syncDisabledSessions()
    assert.equal(useZhiweiMemoryEvents.getState().memoryDisabledBySession.s, true)
    store.applyPolicy('s', { policy_revision: 5, memory_disabled: false })
    assert.equal(useZhiweiMemoryEvents.getState().memoryDisabledBySession.s, undefined)
    assert.equal(useZhiweiMemoryEvents.getState().policyRevisionBySession.s, 5)
    store.setCurrentUser('policy-bob')
    assert.deepEqual(useZhiweiMemoryEvents.getState().policyRevisionBySession, {})
  })

  it('tracks recalls, deduplicates saved items, removes undone items, and migrates session keys', () => {
    const store = useZhiweiMemoryEvents.getState()
    store.setMemoryDisabled('__new__', true)
    store.setTurnRecalls('__new__', 't-1', [
      { id: 'm-1', layer: 'personal', kind: 'note', title: 'prod-cluster 域名' },
    ])
    const added1 = store.appendTurnSaved('__new__', 't-1', [
      { id: 'm-2', destination: 'memory', kind: 'note', title: '优先看网关日志' },
      { id: 'm-2', destination: 'memory', kind: 'note', title: '优先看网关日志' },
      { id: 'inb-1', destination: 'inbox', kind: 'instruction', title: '输出中文表格', revision: 1 },
    ])
    assert.deepEqual(added1.map((item) => item.id), ['m-2'])
    const addedDup = store.appendTurnSaved('__new__', 't-1', [
      { id: 'm-2', destination: 'memory', kind: 'note', title: '优先看网关日志' },
    ])
    assert.equal(addedDup.length, 0)

    store.migrateSessionKey('__new__', 'sess-real')
    const afterMigrate = useZhiweiMemoryEvents.getState()
    assert.equal(afterMigrate.bySession['__new__'], undefined)
    assert.equal(afterMigrate.memoryDisabledBySession['__new__'], undefined)
    assert.equal(afterMigrate.memoryDisabledBySession['sess-real'], true)
    assert.equal(afterMigrate.bySession['sess-real']['t-1'].recalls.length, 1)
    assert.equal(afterMigrate.bySession['sess-real']['t-1'].saved.length, 1)

    assert.deepEqual(afterMigrate.appendTurnSaved('sess-real', 't-1', [{ destination: 'inbox', revision: 2 }]), [])
    assert.equal(useZhiweiMemoryEvents.getState().bySession['sess-real']['t-1'].saved.length, 1)

    afterMigrate.hydrateSessionRecalls('sess-real', {
      't-1': {
        session_id: 'sess-real',
        turn_id: 't-1',
        recalls: [{ id: 'exp-9', layer: 'experience', kind: 'experience', title: 'OOM 排查手册' }],
        saved: [{ id: 'm-9', destination: 'memory', kind: 'note', title: '历史写入' }],
      },
    })
    const hydrated = useZhiweiMemoryEvents.getState().bySession['sess-real']['t-1']
    assert.equal(hydrated.recalls[0].id, 'exp-9')
    // Live saved item m-2 is preserved alongside hydrated m-9
    assert.equal(hydrated.saved.length, 2)

    useZhiweiMemoryEvents.getState().clearSession('sess-real')
    assert.equal(useZhiweiMemoryEvents.getState().bySession['sess-real'], undefined)
    assert.equal(useZhiweiMemoryEvents.getState().memoryDisabledBySession['sess-real'], undefined)
  })
})
