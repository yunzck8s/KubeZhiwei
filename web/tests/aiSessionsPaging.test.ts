import { afterEach, describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { dirname, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import type { AiSession } from '../src/api/ai.ts'

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (
      (specifier.startsWith('./') || specifier.startsWith('../')) &&
      !/\.[a-z]+$/i.test(specifier) &&
      context.parentURL?.startsWith('file://')
    ) {
      const parentDir = dirname(fileURLToPath(context.parentURL))
      const candidate = resolve(parentDir, `${specifier}.ts`)
      if (existsSync(candidate)) {
        return nextResolve(pathToFileURL(candidate).href, context)
      }
    }
    return nextResolve(specifier, context)
  },
})

const { listAiSessionsPage } = await import('../src/api/ai.ts')
const {
  createTroubleshootingExperience,
  deleteTroubleshootingExperience,
  deprecateTroubleshootingExperience,
  publishTroubleshootingExperience,
  updateTroubleshootingExperience,
} = await import('../src/api/aiExperiences.ts')
const {
  appendNextSessionsPage,
  createEmptyAiSessionPagingState,
  isOpaqueSessionCursor,
  markFirstPageRefreshFailed,
  markLoadMoreFailed,
  markOpaqueCursorExpired,
  mergeFirstPageRefresh,
  removeSessionFromPagingState,
} = await import('../src/lib/aiSessionPaging.ts')

const origFetch = globalThis.fetch
const origLocalStorage = globalThis.localStorage

function makeSession(id: string, updatedAt: string): AiSession {
  return {
    id,
    sdk_session_id: `sdk-${id}`,
    title: `Session ${id}`,
    provider_id: 'p1',
    provider_name: 'Provider',
    model_id: 'm1',
    effort: 'high',
    created_at: updatedAt,
    updated_at: updatedAt,
    total_input_tokens: 10,
    total_output_tokens: 20,
    total_cost_usd: 0.01,
  }
}

function installStubs(responder: (url: string, init?: RequestInit) => Response) {
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: {
      getItem: () => null,
      setItem: () => {},
      removeItem: () => {},
    },
  })
  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
    return responder(url, init)
  }) as typeof fetch
}

afterEach(() => {
  globalThis.fetch = origFetch
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: origLocalStorage,
  })
})

it('sends the displayed review revision for experience mutations and creates drafts without a status', async () => {
  const requests: Array<{ url: string; method?: string; body: unknown }> = []
  installStubs((url, init) => {
    requests.push({
      url,
      method: init?.method,
      body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined,
    })
    return Response.json({ data: { id: 'draft-1', revision: 8, status: 'draft' } })
  })
  const content = { title: 'Diagnosis', category: 'network', symptoms: '', root_cause: '', resolution: '', cluster_scope: '', tags: [] }
  assert.equal((await createTroubleshootingExperience(content)).revision, 8)
  await updateTroubleshootingExperience('draft-1', { title: 'Edited', expected_revision: 8 })
  await publishTroubleshootingExperience('draft-1', 9)
  await deprecateTroubleshootingExperience('draft-1', 10)
  await deleteTroubleshootingExperience('draft-1', 11)
  assert.deepEqual(requests, [
    { url: '/api/agent/experiences', method: 'POST', body: content },
    { url: '/api/agent/experiences/draft-1', method: 'PUT', body: { title: 'Edited', expected_revision: 8 } },
    { url: '/api/agent/experiences/draft-1/publish', method: 'POST', body: { expected_revision: 9 } },
    { url: '/api/agent/experiences/draft-1/deprecate', method: 'POST', body: { expected_revision: 10 } },
    { url: '/api/agent/experiences/draft-1?expected_revision=11', method: 'DELETE', body: undefined },
  ])
})

describe('listAiSessionsPage header & cursor parsing', () => {
  it('parses X-Has-More, X-Next-Before, and X-Next-Before-Id headers and forwards query params', async () => {
    const requestedUrls: string[] = []
    const items = [makeSession('s2', '2026-11-25T10:00:00Z'), makeSession('s1', '2026-11-25T09:00:00Z')]

    installStubs((url) => {
      requestedUrls.push(url)
      return new Response(JSON.stringify({ msg: 'ok', data: items }), {
        status: 200,
        headers: {
          'Content-Type': 'application/json',
          'X-Has-More': 'true',
          'X-Next-Before': '2026-11-25T08:59:59Z',
          'X-Next-Before-Id': 'cursor-id-1',
        },
      })
    })

    const page = await listAiSessionsPage({
      limit: 200,
      before: '2026-11-25T11:00:00Z',
      before_id: 's3',
    })

    assert.equal(
      requestedUrls[0],
      '/api/agent/sessions?limit=200&before=2026-11-25T11%3A00%3A00Z&before_id=s3',
    )
    assert.equal(page.items.length, 2)
    assert.equal(page.hasMore, true)
    assert.equal(page.nextBefore, '2026-11-25T08:59:59Z')
    assert.equal(page.nextBeforeId, 'cursor-id-1')
  })

  it('falls back to last item updated_at/id when X-Has-More is true and cursor headers are absent', async () => {
    const items = [makeSession('s10', '2026-11-25T12:00:00Z'), makeSession('s9', '2026-11-25T11:30:00Z')]

    installStubs(
      () =>
        new Response(JSON.stringify({ msg: 'ok', data: items }), {
          status: 200,
          headers: {
            'Content-Type': 'application/json',
            'X-Has-More': 'true',
          },
        }),
    )

    const page = await listAiSessionsPage({ limit: 200 })
    assert.equal(page.hasMore, true)
    assert.equal(page.nextBefore, '2026-11-25T11:30:00Z')
    assert.equal(page.nextBeforeId, 's9')
  })

  it('returns hasMore=false and undefined cursors when X-Has-More is false or missing', async () => {
    const items = [makeSession('s1', '2026-11-25T09:00:00Z')]

    installStubs(
      () =>
        new Response(JSON.stringify({ msg: 'ok', data: items }), {
          status: 200,
          headers: {
            'Content-Type': 'application/json',
            'X-Has-More': 'false',
          },
        }),
    )

    const page = await listAiSessionsPage()
    assert.equal(page.items.length, 1)
    assert.equal(page.hasMore, false)
    assert.equal(page.nextBefore, undefined)
    assert.equal(page.nextBeforeId, undefined)
  })

  it('handles empty list safely when X-Has-More is true without cursor headers', async () => {
    installStubs(
      () =>
        new Response(JSON.stringify({ msg: 'ok', data: [] }), {
          status: 200,
          headers: {
            'Content-Type': 'application/json',
            'X-Has-More': 'true',
          },
        }),
    )

    const page = await listAiSessionsPage({ limit: 200 })
    assert.deepEqual(page.items, [])
    assert.equal(page.hasMore, true)
    assert.equal(page.nextBefore, undefined)
    assert.equal(page.nextBeforeId, undefined)
  })
})

describe('aiSessionPaging background refresh & out-of-order cursor protection', () => {
  it('preserves loaded extra pages and page-2 cursor across background first-page refresh', () => {
    const s4 = makeSession('s4', '2026-11-26T10:04:00Z')
    const s3 = makeSession('s3', '2026-11-26T10:03:00Z')
    const s2 = makeSession('s2', '2026-11-26T10:02:00Z')
    const s1 = makeSession('s1', '2026-11-26T10:01:00Z')

    let state = createEmptyAiSessionPagingState()
    state = mergeFirstPageRefresh(
      state,
      { items: [s4, s3], hasMore: true, nextBefore: s3.updated_at, nextBeforeId: s3.id },
      { cursorAdvancedDuringRefresh: false },
    ).next
    state = appendNextSessionsPage(state, {
      items: [s2, s1],
      hasMore: true,
      nextBefore: s1.updated_at,
      nextBeforeId: s1.id,
    })

    // Background refresh sees s5 created at top (pushing s3 out of page 1) and s4 title updated;
    // s3 is strictly older than new page-1 anchor s4, so it stays in the retained tail instead of vanishing.
    const s5 = makeSession('s5', '2026-11-26T10:05:00Z')
    const s4Updated = { ...s4, title: 'AI Summarized', title_source: 'ai' }
    const res = mergeFirstPageRefresh(
      state,
      { items: [s5, s4Updated], hasMore: true, nextBefore: s4Updated.updated_at, nextBeforeId: s4Updated.id },
      { cursorAdvancedDuringRefresh: false },
    )

    assert.equal(res.cursorChanged, false)
    assert.deepEqual(
      res.next.items.map((x) => x.id),
      ['s5', 's4', 's3', 's2', 's1'],
    )
    assert.equal(res.next.items[1].title, 'AI Summarized')
    assert.equal(res.next.hasMore, true)
    assert.deepEqual(res.next.nextCursor, { before: s1.updated_at, beforeId: s1.id })

    // Verify a session deleted on page 1 (strictly newer than new anchor and absent from extraPageIds) is dropped
    const resDeletedTop = mergeFirstPageRefresh(
      res.next,
      { items: [s4Updated, s3], hasMore: true, nextBefore: s3.updated_at, nextBeforeId: s3.id },
      { cursorAdvancedDuringRefresh: false },
    )
    assert.deepEqual(
      resDeletedTop.next.items.map((x) => x.id),
      ['s4', 's3', 's2', 's1'],
    )
  })

  it('keeps page-2 items and cursor when loadMore completes while an earlier first-page refresh is in flight', () => {
    const s4 = makeSession('s4', '2026-11-26T10:04:00Z')
    const s3 = makeSession('s3', '2026-11-26T10:03:00Z')
    const s2 = makeSession('s2', '2026-11-26T10:02:00Z')

    let state = mergeFirstPageRefresh(
      createEmptyAiSessionPagingState(),
      { items: [s4, s3], hasMore: true, nextBefore: s3.updated_at, nextBeforeId: s3.id },
      { cursorAdvancedDuringRefresh: false },
    ).next

    // First-page refresh started at cursorGen=0, then loadMore resolved first (advancing cursorGen -> 1)
    let cursorGen = 0
    const cursorGenAtRefreshStart = cursorGen
    state = appendNextSessionsPage(state, {
      items: [s2],
      hasMore: false,
      nextBefore: undefined,
      nextBeforeId: undefined,
    })
    cursorGen += 1

    const lateFirstPage = mergeFirstPageRefresh(
      state,
      { items: [s4, s3], hasMore: true, nextBefore: s3.updated_at, nextBeforeId: s3.id },
      { cursorAdvancedDuringRefresh: cursorGen !== cursorGenAtRefreshStart },
    )
    assert.deepEqual(
      lateFirstPage.next.items.map((x) => x.id),
      ['s4', 's3', 's2'],
    )
    assert.equal(lateFirstPage.next.hasMore, false)
    assert.equal(lateFirstPage.next.nextCursor, null)
    assert.equal(lateFirstPage.cursorChanged, false)
  })

  it('drops stale loadMoreSessions and stale loadSessions via cursorGen and refreshSeq guards', () => {
    let refreshSeq = 0
    let cursorGen = 0
    let state = createEmptyAiSessionPagingState()

    // Two concurrent first-page refreshes: req1 started first, req2 finished first
    const req1Seq = ++refreshSeq
    const req2Seq = ++refreshSeq
    const sNew = makeSession('s-new', '2026-11-26T12:00:00Z')
    const sOld = makeSession('s-old', '2026-11-26T11:00:00Z')

    if (req2Seq === refreshSeq) {
      const m = mergeFirstPageRefresh(
        state,
        { items: [sNew], hasMore: true, nextBefore: sNew.updated_at, nextBeforeId: sNew.id },
        { cursorAdvancedDuringRefresh: false },
      )
      if (m.cursorChanged) cursorGen += 1
      state = m.next
    }
    // req1 arrives late and is dropped
    assert.notEqual(req1Seq, refreshSeq)

    // loadMore starts with cursorGen=1, then a newer first-page refresh changes cursorGen -> 2 before loadMore returns
    const loadMoreCursorGen = cursorGen
    const sNewer = makeSession('s-newer', '2026-11-26T13:00:00Z')
    const m2 = mergeFirstPageRefresh(
      state,
      { items: [sNewer], hasMore: true, nextBefore: sNewer.updated_at, nextBeforeId: sNewer.id },
      { cursorAdvancedDuringRefresh: false },
    )
    if (m2.cursorChanged) cursorGen += 1
    state = m2.next

    // Stale loadMore response for old cursor must be ignored because cursorGen changed (1 !== 2)
    assert.notEqual(loadMoreCursorGen, cursorGen)
    assert.deepEqual(
      state.items.map((x) => x.id),
      ['s-newer'],
    )
    assert.deepEqual(state.nextCursor, { before: sNewer.updated_at, beforeId: sNewer.id })
    assert.notEqual(sOld.id, state.items[0].id)
  })

  it('retains remaining extra-page sessions after deleting one item on page 2', () => {
    const s3 = makeSession('s3', '2026-11-26T10:03:00Z')
    const s2 = makeSession('s2', '2026-11-26T10:02:00Z')
    const s1 = makeSession('s1', '2026-11-26T10:01:00Z')

    let state = mergeFirstPageRefresh(
      createEmptyAiSessionPagingState(),
      { items: [s3], hasMore: true, nextBefore: s3.updated_at, nextBeforeId: s3.id },
      { cursorAdvancedDuringRefresh: false },
    ).next
    state = appendNextSessionsPage(state, {
      items: [s2, s1],
      hasMore: false,
    })

    state = removeSessionFromPagingState(state, 's2')
    const afterRefresh = mergeFirstPageRefresh(
      state,
      { items: [s3], hasMore: true, nextBefore: s3.updated_at, nextBeforeId: s3.id },
      { cursorAdvancedDuringRefresh: false },
    ).next

    assert.deepEqual(
      afterRefresh.items.map((x) => x.id),
      ['s3', 's1'],
    )
  })

  it('retains same-second and sub-millisecond displaced sessions on background refresh using updated_at_sort_key', () => {
    // Reproduces exact bug: A(10:00:00.000900Z, id="s-z") and B(10:00:00.000200Z, id="s-a")
    // share identical whole-second updated_at AND identical millisecond in Date.parse,
    // with id "s-a" < "s-z" (reverse of id ASC tie-break).
    const sA: AiSession = {
      ...makeSession('s-z', '2026-11-26T10:00:00Z'),
      updated_at_sort_key: '2026-11-26T10:00:00.000900000Z',
    }
    const sB: AiSession = {
      ...makeSession('s-a', '2026-11-26T10:00:00Z'),
      updated_at_sort_key: '2026-11-26T10:00:00.000200000Z',
    }
    const sC: AiSession = {
      ...makeSession('s-c', '2026-11-26T09:59:00Z'),
      updated_at_sort_key: '2026-11-26T09:59:00.000000000Z',
    }
    const sNew: AiSession = {
      ...makeSession('s-new', '2026-11-26T10:01:00Z'),
      updated_at_sort_key: '2026-11-26T10:01:00.000000000Z',
    }

    let state = mergeFirstPageRefresh(
      createEmptyAiSessionPagingState(),
      {
        items: [sA, sB],
        hasMore: true,
        nextBefore: sB.updated_at_sort_key,
        nextBeforeId: sB.id,
      },
      { cursorAdvancedDuringRefresh: false },
    ).next
    state = appendNextSessionsPage(state, {
      items: [sC],
      hasMore: false,
    })

    // Background refresh sees sNew at top, pushing sB off page 1.
    const refreshed = mergeFirstPageRefresh(
      state,
      {
        items: [sNew, sA],
        hasMore: true,
        nextBefore: sA.updated_at_sort_key,
        nextBeforeId: sA.id,
      },
      { cursorAdvancedDuringRefresh: false },
    ).next

    assert.deepEqual(
      refreshed.items.map((x) => x.id),
      ['s-new', 's-z', 's-a', 's-c'],
    )
  })

  it('keeps the first continuation failure until its cursor moves or the continuation succeeds', () => {
    const s3 = makeSession('s3', '2026-11-26T10:03:00Z')
    const s2 = makeSession('s2', '2026-11-26T10:02:00Z')
    const firstPage = { items: [s3], hasMore: true, nextBefore: s3.updated_at, nextBeforeId: s3.id }
    const opts = { cursorAdvancedDuringRefresh: false }
    const first = mergeFirstPageRefresh(createEmptyAiSessionPagingState(), firstPage, opts).next
    const failed = markLoadMoreFailed(first, '加载更多会话失败')

    const same = mergeFirstPageRefresh(failed, { ...firstPage, items: [{ ...s3, title: '更新后的标题' }] }, opts)
    assert.equal(same.cursorChanged, false)
    assert.equal(same.next.items[0]?.title, '更新后的标题')
    assert.equal(same.next.loadMoreError, '加载更多会话失败')

    const moved = mergeFirstPageRefresh(failed, { items: [s2], hasMore: true, nextBefore: s2.updated_at, nextBeforeId: s2.id }, opts)
    assert.equal(moved.cursorChanged, true)
    assert.equal(moved.next.loadMoreError, null)

    const firstPageFailed = markFirstPageRefreshFailed(failed, '会话列表刷新失败')
    const appended = appendNextSessionsPage(firstPageFailed, { items: [s2], hasMore: false })
    assert.equal(appended.loadMoreError, null)
    assert.equal(appended.loadError, '会话列表刷新失败')
  })

  it('preserves cursor, extra pages, and items across transient loadMore/refresh DB errors and allows retry after recovery', () => {
    const s4 = makeSession('s4', '2026-11-26T10:04:00Z')
    const s3 = makeSession('s3', '2026-11-26T10:03:00Z')
    const s2 = makeSession('s2', '2026-11-26T10:02:00Z')
    const s1 = makeSession('s1', '2026-11-26T10:01:00Z')

    let state = mergeFirstPageRefresh(
      createEmptyAiSessionPagingState(),
      { items: [s4, s3], hasMore: true, nextBefore: s3.updated_at, nextBeforeId: s3.id },
      { cursorAdvancedDuringRefresh: false },
    ).next
    state = appendNextSessionsPage(state, {
      items: [s2],
      hasMore: true,
      nextBefore: s2.updated_at,
      nextBeforeId: s2.id,
    })

    // 1. Transient DB failure during loadMore must NOT clear hasMore or nextCursor
    state = markLoadMoreFailed(state, '500 Internal Server Error')
    assert.equal(state.hasMore, true)
    assert.deepEqual(state.nextCursor, { before: s2.updated_at, beforeId: s2.id })
    assert.equal(state.loadMoreError, '500 Internal Server Error')

    // 2. Transient DB failure during background first-page refresh must NOT wipe existing items/cursor
    state = markFirstPageRefreshFailed(state, '500 DB timeout')
    assert.deepEqual(
      state.items.map((x) => x.id),
      ['s4', 's3', 's2'],
    )
    assert.equal(state.hasMore, true)
    assert.deepEqual(state.nextCursor, { before: s2.updated_at, beforeId: s2.id })
    assert.equal(state.loadError, '500 DB timeout')

    // 3. DB recovers and background first-page refresh succeeds: clears loadError while keeping loadMore cursor
    state = mergeFirstPageRefresh(
      state,
      { items: [s4, s3], hasMore: true, nextBefore: s3.updated_at, nextBeforeId: s3.id },
      { cursorAdvancedDuringRefresh: false },
    ).next
    assert.equal(state.loadError, null)
    assert.equal(state.hasMore, true)
    assert.deepEqual(state.nextCursor, { before: s2.updated_at, beforeId: s2.id })

    // 4. User retries loadMore and fetches s1, clearing loadMoreError
    state = appendNextSessionsPage(state, {
      items: [s1],
      hasMore: false,
    })
    assert.equal(state.loadMoreError, null)
    assert.equal(state.hasMore, false)
    assert.equal(state.nextCursor, null)
    assert.deepEqual(
      state.items.map((x) => x.id),
      ['s4', 's3', 's2', 's1'],
    )
  })
})

it('preserves an opaque continuation across an empty page and subsequent background refreshes', async () => {
  const opaque1 = 'asp1.opaque-session-cursor-1'
  const opaque2 = 'asp1.opaque-session-cursor-2'
  assert.equal(isOpaqueSessionCursor(opaque1), true)
  assert.equal(isOpaqueSessionCursor('2026-11-26T10:00:00Z'), false)

  const initial = createEmptyAiSessionPagingState()
  const page = { items: [], hasMore: true, nextBefore: opaque1 }
  let state = mergeFirstPageRefresh(initial, page, { cursorAdvancedDuringRefresh: false }).next
  assert.equal(state.hasMore, true)
  assert.deepEqual(state.nextCursor, { before: opaque1, beforeId: undefined })

  state = appendNextSessionsPage(state, { items: [], hasMore: true, nextBefore: opaque2 })
  assert.deepEqual(state.nextCursor, { before: opaque2, beforeId: undefined })
  assert.equal(state.hasMore, true)
  assert.equal(state.hasPagedBeyondFirstPage, true)

  // Background refresh returning an empty first-page opaque cursor must NOT reset page-2 progress.
  const refreshed = mergeFirstPageRefresh(
    state,
    { items: [], hasMore: true, nextBefore: opaque1 },
    { cursorAdvancedDuringRefresh: false },
  ).next
  assert.equal(refreshed.hasMore, true)
  assert.deepEqual(refreshed.nextCursor, { before: opaque2, beforeId: undefined })
})

it('preserves already-loaded page-1 and extra-page items when background refresh returns an empty opaque page', () => {
  const s4 = makeSession('s4', '2026-11-26T10:04:00Z')
  const s3 = makeSession('s3', '2026-11-26T10:03:00Z')
  const s2 = makeSession('s2', '2026-11-26T10:02:00Z')

  let state = createEmptyAiSessionPagingState()
  state = mergeFirstPageRefresh(
    state,
    { items: [s4, s3], hasMore: true, nextBefore: s3.updated_at, nextBeforeId: s3.id },
    { cursorAdvancedDuringRefresh: false },
  ).next
  state = appendNextSessionsPage(state, {
    items: [s2],
    hasMore: true,
    nextBefore: s2.updated_at,
    nextBeforeId: s2.id,
  })

  const afterEmptyOpaque = mergeFirstPageRefresh(
    state,
    { items: [], hasMore: true, nextBefore: 'asp1.filtered-out-page1' },
    { cursorAdvancedDuringRefresh: false },
  ).next
  assert.deepEqual(afterEmptyOpaque.items.map((x) => x.id), ['s4', 's3', 's2'])
  assert.equal(afterEmptyOpaque.hasMore, true)
  assert.deepEqual(afterEmptyOpaque.nextCursor, { before: s2.updated_at, beforeId: s2.id })
})

it('drops hasMore when nextBefore is missing and clears expired opaque cursors cleanly', () => {
  const s4 = makeSession('s4', '2026-11-26T10:04:00Z')
  const missingCursorState = mergeFirstPageRefresh(
    createEmptyAiSessionPagingState(),
    { items: [], hasMore: true },
    { cursorAdvancedDuringRefresh: false },
  ).next
  assert.equal(missingCursorState.hasMore, false)
  assert.equal(missingCursorState.nextCursor, null)

  let paged = mergeFirstPageRefresh(
    createEmptyAiSessionPagingState(),
    { items: [s4], hasMore: true, nextBefore: s4.updated_at, nextBeforeId: s4.id },
    { cursorAdvancedDuringRefresh: false },
  ).next
  paged = appendNextSessionsPage(paged, { items: [], hasMore: true, nextBefore: 'asp1.expired-token' })
  const expired = markOpaqueCursorExpired(paged, '续页游标已失效，请重新加载')
  assert.deepEqual(expired.items.map((x) => x.id), ['s4'])
  assert.equal(expired.hasMore, false)
  assert.equal(expired.nextCursor, null)
  assert.equal(expired.loadMoreError, null)
  assert.equal(expired.loadError, '续页游标已失效，请重新加载')

  const afterExpiredConcurrent = mergeFirstPageRefresh(
    expired,
    { items: [s4], hasMore: true, nextBefore: s4.updated_at, nextBeforeId: s4.id },
    { cursorAdvancedDuringRefresh: true },
  ).next
  assert.equal(afterExpiredConcurrent.hasMore, true)
  assert.deepEqual(afterExpiredConcurrent.nextCursor, { before: s4.updated_at, beforeId: s4.id })
  assert.equal(afterExpiredConcurrent.loadError, null)

  const hookSrc = readFileSync(resolve(dirname(fileURLToPath(import.meta.url)), '../src/hooks/useAiSessionPaging.ts'), 'utf8')
  assert.match(hookSrc, /if \(err instanceof ApiError && err\.status === 400 && isOpaqueSessionCursor\(sentBefore\)\)\s*\{\s*refreshSeqRef\.current \+= 1\s*cursorGenRef\.current \+= 1/)
  assert.match(hookSrc, /if \(!nextPaging\.hasPagedBeyondFirstPage\)\s*\{\s*refreshSeqRef\.current \+= 1\s*\}/)
})

it('does not trap future refreshes after an empty terminal continuation page even if cursorAdvancedDuringRefresh is true', () => {
  const sNew = makeSession('s-new', '2026-11-26T10:05:00Z')
  let state = mergeFirstPageRefresh(
    createEmptyAiSessionPagingState(),
    { items: [], hasMore: true, nextBefore: 'asp1.empty-page1' },
    { cursorAdvancedDuringRefresh: false },
  ).next
  state = appendNextSessionsPage(state, { items: [], hasMore: false })
  assert.equal(state.hasMore, false)
  assert.equal(state.hasPagedBeyondFirstPage, false)

  for (const cursorAdvancedDuringRefresh of [false, true]) {
    const refreshed = mergeFirstPageRefresh(
      state,
      { items: [sNew], hasMore: true, nextBefore: sNew.updated_at, nextBeforeId: sNew.id },
      { cursorAdvancedDuringRefresh },
    ).next
    assert.equal(refreshed.hasMore, true)
    assert.equal(refreshed.hasPagedBeyondFirstPage, false)
    assert.deepEqual(refreshed.nextCursor, { before: sNew.updated_at, beforeId: sNew.id })
  }
})
