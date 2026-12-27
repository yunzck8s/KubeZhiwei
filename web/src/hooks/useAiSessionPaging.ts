import { useCallback, useRef, useState } from 'react'
import { listAiSessionsPage, type AiSession } from '../api/ai'
import { ApiError } from '../api/client'
import {
  appendNextSessionsPage,
  createEmptyAiSessionPagingState,
  isOpaqueSessionCursor,
  markFirstPageRefreshFailed,
  markLoadMoreFailed,
  markOpaqueCursorExpired,
  mergeFirstPageRefresh,
  removeSessionFromPagingState,
  type AiSessionPagingState,
} from '../lib/aiSessionPaging'

/**
 * 管理 AI 会话侧边栏分页状态：
 * - 后台首屏刷新保留已展开的额外历史页与翻页游标；
 * - 失败时保留既有列表与末次成功游标，并记录可重试错误状态；
 * - 通过请求代次与游标代次在状态提交前丢弃乱序过期结果，且保持状态提交与 ref 更新严格在 updater 外完成（StrictMode 安全）。
 */
export function useAiSessionPaging() {
  const [paging, setPaging] = useState<AiSessionPagingState>(createEmptyAiSessionPagingState)
  const pagingRef = useRef(paging)
  const [loadingMoreSessions, setLoadingMoreSessions] = useState(false)
  const loadingMoreRef = useRef(false)
  const refreshSeqRef = useRef(0)
  const cursorGenRef = useRef(0)

  const commitPaging = useCallback((next: AiSessionPagingState) => {
    pagingRef.current = next
    setPaging(next)
  }, [])

  const setSessions = useCallback(
    (updater: (prev: AiSession[]) => AiSession[]) => {
      const cur = pagingRef.current
      commitPaging({ ...cur, items: updater(cur.items) })
    },
    [commitPaging],
  )

  const removeSessionLocal = useCallback(
    (sessionId: string) => {
      commitPaging(removeSessionFromPagingState(pagingRef.current, sessionId))
    },
    [commitPaging],
  )

  const loadSessions = useCallback(() => {
    const seq = ++refreshSeqRef.current
    const cursorGenAtStart = cursorGenRef.current
    listAiSessionsPage({ limit: 200 })
      .then((page) => {
        if (seq !== refreshSeqRef.current) return
        const { next, cursorChanged } = mergeFirstPageRefresh(pagingRef.current, page, {
          cursorAdvancedDuringRefresh: cursorGenRef.current !== cursorGenAtStart,
        })
        if (cursorChanged) {
          cursorGenRef.current += 1
        }
        commitPaging(next)
      })
      .catch((err: unknown) => {
        if (seq !== refreshSeqRef.current) return
        const msg = err instanceof Error ? err.message : String(err || '加载会话列表失败')
        commitPaging(markFirstPageRefreshFailed(pagingRef.current, msg))
      })
  }, [commitPaging])

  const loadMoreSessions = useCallback(() => {
    const cur = pagingRef.current
    if (loadingMoreRef.current || !cur.hasMore || !cur.nextCursor) return
    const cursorGenAtStart = cursorGenRef.current
    const sentBefore = cur.nextCursor.before
    loadingMoreRef.current = true
    setLoadingMoreSessions(true)
    if (cur.loadMoreError) {
      commitPaging({ ...cur, loadMoreError: null })
    }
    listAiSessionsPage({
      limit: 200,
      before: sentBefore,
      before_id: cur.nextCursor.beforeId,
    })
      .then((page) => {
        if (cursorGenAtStart !== cursorGenRef.current) return
        const nextPaging = appendNextSessionsPage(pagingRef.current, page)
        if (!nextPaging.hasPagedBeyondFirstPage) {
          refreshSeqRef.current += 1
        }
        cursorGenRef.current += 1
        commitPaging(nextPaging)
      })
      .catch((err: unknown) => {
        if (cursorGenAtStart !== cursorGenRef.current) return
        if (err instanceof ApiError && err.status === 400 && isOpaqueSessionCursor(sentBefore)) {
          refreshSeqRef.current += 1
          cursorGenRef.current += 1
          commitPaging(markOpaqueCursorExpired(pagingRef.current, '续页游标已失效，请重新加载'))
          return
        }
        const msg = err instanceof Error ? err.message : String(err || '加载更多会话失败')
        commitPaging(markLoadMoreFailed(pagingRef.current, msg))
      })
      .finally(() => {
        loadingMoreRef.current = false
        setLoadingMoreSessions(false)
      })
  }, [commitPaging])

  return {
    sessions: paging.items,
    hasMoreSessions: paging.hasMore,
    loadingMoreSessions,
    sessionsLoadError: paging.loadError,
    loadMoreError: paging.loadMoreError,
    setSessions,
    loadSessions,
    loadMoreSessions,
    removeSessionLocal,
  }
}
