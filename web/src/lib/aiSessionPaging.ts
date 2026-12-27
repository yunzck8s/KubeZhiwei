import type { AiSession, AiSessionPage } from '../api/ai'

export interface AiSessionCursor {
  before?: string
  beforeId?: string
}

export interface AiSessionPagingState {
  items: AiSession[]
  hasMore: boolean
  nextCursor: AiSessionCursor | null
  extraPageIds: ReadonlySet<string>
  hasPagedBeyondFirstPage: boolean
  loadError: string | null
  loadMoreError: string | null
}

export function createEmptyAiSessionPagingState(): AiSessionPagingState {
  return {
    items: [],
    hasMore: false,
    nextCursor: null,
    extraPageIds: new Set<string>(),
    hasPagedBeyondFirstPage: false,
    loadError: null,
    loadMoreError: null,
  }
}

export function isOpaqueSessionCursor(before?: string): boolean {
  return Boolean(before && before.startsWith('asp1.'))
}

function sameCursor(a: AiSessionCursor | null, b: AiSessionCursor | null): boolean {
  if (!a && !b) return true
  if (!a || !b) return false
  return a.before === b.before && a.beforeId === b.beforeId
}

function pageCursorFromPage(page: AiSessionPage): AiSessionCursor | null {
  const before = page.nextBefore?.trim()
  if (!page.hasMore || !before) return null
  return { before, beforeId: page.nextBeforeId?.trim() || undefined }
}

const ISO_TS_RE = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:?\d{2})$/i

function parseSortTimestamp(raw: string): { sec: number; nanos: number } | null {
  const s = raw.trim()
  if (!s) return null
  const m = ISO_TS_RE.exec(s)
  if (m) {
    const baseMs = Date.parse(`${m[1]}${m[3]}`)
    if (!Number.isNaN(baseMs)) {
      const nanos = Number((m[2] ?? '').padEnd(9, '0').slice(0, 9))
      return { sec: Math.floor(baseMs / 1000), nanos }
    }
  }
  const ms = Date.parse(s)
  if (Number.isNaN(ms)) return null
  const sec = Math.floor(ms / 1000)
  const nanos = (ms - sec * 1000) * 1_000_000
  return { sec, nanos }
}

function isStrictlyAfterCursorAnchor(
  candidate: AiSession,
  anchorTs: string,
  anchorId: string,
): boolean {
  const candidateTs = candidate.updated_at_sort_key || candidate.updated_at
  const cParsed = parseSortTimestamp(candidateTs)
  const aParsed = parseSortTimestamp(anchorTs)
  if (cParsed && aParsed) {
    if (cParsed.sec !== aParsed.sec) return cParsed.sec < aParsed.sec
    if (cParsed.nanos !== aParsed.nanos) return cParsed.nanos < aParsed.nanos
    return candidate.id > anchorId
  }
  if (candidateTs !== anchorTs) {
    return candidateTs < anchorTs
  }
  return candidate.id > anchorId
}

/**
 * 合并后台首屏刷新结果：
 * - 未翻页且并发期间无翻页推进时直接替换为最新首屏并同步游标；
 * - 已加载额外历史页或刷新期间发生过翻页时，保留已展开的历史尾部与翻页游标，避免后台轮询/标题回填抹掉历史页。
 */
export function mergeFirstPageRefresh(
  prev: AiSessionPagingState,
  page: AiSessionPage,
  opts: { cursorAdvancedDuringRefresh: boolean },
): { next: AiSessionPagingState; cursorChanged: boolean } {
  const pageCursor = pageCursorFromPage(page)
  const pageHasMore = pageCursor !== null

  if (!prev.hasPagedBeyondFirstPage && prev.extraPageIds.size === 0 && (!opts.cursorAdvancedDuringRefresh || !prev.hasMore)) {
    const cursorChanged = !sameCursor(prev.nextCursor, pageCursor)
    return {
      next: {
        items: page.items,
        hasMore: pageHasMore,
        nextCursor: pageCursor,
        extraPageIds: prev.extraPageIds,
        hasPagedBeyondFirstPage: false,
        loadError: null,
        loadMoreError: cursorChanged ? null : prev.loadMoreError,
      },
      cursorChanged,
    }
  }

  if (!pageHasMore && !opts.cursorAdvancedDuringRefresh) {
    return {
      next: {
        items: page.items,
        hasMore: false,
        nextCursor: null,
        extraPageIds: new Set<string>(),
        hasPagedBeyondFirstPage: false,
        loadError: null,
        loadMoreError: null,
      },
      cursorChanged: !sameCursor(prev.nextCursor, null),
    }
  }

  if (page.items.length === 0 && pageHasMore) {
    return {
      next: {
        items: prev.items,
        hasMore: prev.hasMore,
        nextCursor: prev.nextCursor,
        extraPageIds: prev.extraPageIds,
        hasPagedBeyondFirstPage: true,
        loadError: null,
        loadMoreError: prev.loadMoreError,
      },
      cursorChanged: false,
    }
  }

  const freshIds = new Set(page.items.map((item) => item.id))
  const anchor = page.items.length > 0 ? page.items[page.items.length - 1] : undefined
  const parsedPageBefore = page.nextBefore && parseSortTimestamp(page.nextBefore) !== null
  const anchorTs = anchor
    ? (parsedPageBefore ? page.nextBefore! : anchor.updated_at_sort_key || anchor.updated_at)
    : ''
  const anchorId = anchor
    ? (parsedPageBefore ? (page.nextBeforeId || anchor.id) : anchor.id)
    : ''
  const tail = prev.items.filter(
    (item) =>
      !freshIds.has(item.id) &&
      (prev.extraPageIds.has(item.id) || (anchor !== undefined && isStrictlyAfterCursorAnchor(item, anchorTs, anchorId))),
  )
  const nextExtraIds = new Set(tail.map((item) => item.id))

  return {
    next: {
      items: [...page.items, ...tail],
      hasMore: prev.hasMore,
      nextCursor: prev.nextCursor,
      extraPageIds: nextExtraIds,
      hasPagedBeyondFirstPage: prev.hasPagedBeyondFirstPage || opts.cursorAdvancedDuringRefresh,
      loadError: null,
      loadMoreError: prev.loadMoreError,
    },
    cursorChanged: false,
  }
}

export function appendNextSessionsPage(
  prev: AiSessionPagingState,
  page: AiSessionPage,
): AiSessionPagingState {
  const seen = new Set(prev.items.map((item) => item.id))
  const added = page.items.filter((item) => !seen.has(item.id))
  const nextExtraIds = new Set(prev.extraPageIds)
  for (const item of added) {
    nextExtraIds.add(item.id)
  }
  const nextCursor = pageCursorFromPage(page)
  const hasMore = nextCursor !== null
  return {
    items: added.length > 0 ? [...prev.items, ...added] : prev.items,
    hasMore,
    nextCursor,
    extraPageIds: nextExtraIds,
    hasPagedBeyondFirstPage: hasMore || nextExtraIds.size > 0,
    loadError: prev.loadError,
    loadMoreError: null,
  }
}

export function markOpaqueCursorExpired(
  prev: AiSessionPagingState,
  message?: string,
): AiSessionPagingState {
  return {
    items: prev.items,
    hasMore: false,
    nextCursor: null,
    extraPageIds: new Set<string>(),
    hasPagedBeyondFirstPage: false,
    loadError: message || '续页游标已失效，请重新加载',
    loadMoreError: null,
  }
}

export function markFirstPageRefreshFailed(
  prev: AiSessionPagingState,
  message: string,
): AiSessionPagingState {
  return {
    ...prev,
    loadError: message || '加载会话列表失败',
  }
}

export function markLoadMoreFailed(
  prev: AiSessionPagingState,
  message: string,
): AiSessionPagingState {
  return {
    ...prev,
    loadMoreError: message || '加载更多会话失败',
  }
}

export function removeSessionFromPagingState(
  prev: AiSessionPagingState,
  sessionId: string,
): AiSessionPagingState {
  const nextItems = prev.items.filter((item) => item.id !== sessionId)
  if (nextItems.length === prev.items.length && !prev.extraPageIds.has(sessionId)) {
    return prev
  }
  const nextExtraIds = new Set(prev.extraPageIds)
  nextExtraIds.delete(sessionId)
  return {
    items: nextItems,
    hasMore: prev.hasMore,
    nextCursor: prev.nextCursor,
    extraPageIds: nextExtraIds,
    hasPagedBeyondFirstPage: prev.hasPagedBeyondFirstPage,
    loadError: prev.loadError,
    loadMoreError: prev.loadMoreError,
  }
}
