import { hydrateMemoryPolicy, refreshMemoryPolicy } from './useSessionMemoryPolicy'
import { useCallback, useEffect, useEffectEvent, useRef, useState } from 'react'
import { attachChat, getAiSessionDetail, listAgentWorkspaceFilesFlat } from '../../api/ai'
import type { AgentFileEntry, AiSession, ChatEventData } from '../../api/ai'
import type { TimelineToolItem } from '../../components/ai/TurnProcessTimeline'
import { restoreSessionTodosDetailed } from '../../lib/aiInspectorModel'
import { buildHistoryChatMessages } from '../../lib/sessionListModel'
import { isConfirmedHistoryAnswer } from '../../lib/turnCompletion'
import { NEW_SESSION_ID, needsReattachOnSwitch, useZhiweiStore } from '../../stores/useZhiweiStore'
import { useZhiweiMemoryEvents } from '../../stores/useZhiweiMemoryEvents.ts'
import { useZhiweiPromptSuggestions } from '../../stores/useZhiweiPromptSuggestions.ts'
import { restoreLatestUsageBreakdown, restoreTurnCosts } from '../../stores/zhiweiLifecycleModel'
import { diffChangedDeliverables } from './zhiweiHudModel'
import {
  emptyBuffers,
  flushSessionDeltaBuffer,
  isTaskTool,
  processZhiweiSseEvent,
  toolShortName,
} from './zhiweiStreamProcessor'
import type { SessionBuffers } from './zhiweiStreamProcessor'
import {
  computeHistoricalDeliverablesUpdate,
  extractSessionDetailHistoryError,
  hasProtectedLiveTurn,
  mergeHistoryWithLiveMessages,
  mergeReloadedTodos,
  normalizeTurnId,
  resolveEffectiveControlTurnId,
} from './zhiweiTurnGuard'

// 回放缺失或被截断时，只有同一代回合的完整历史才能替换本地片段。
async function recoverIncompleteReplay(sid: string, turnId: string) {
  const { userId, sessionsById } = useZhiweiStore.getState()
  const rt = sessionsById[sid]
  const interruption = rt?.messages.at(-1)?.error
  if (!interruption) return
  try {
    const detail = await getAiSessionDetail(sid)
    const store = useZhiweiStore.getState()
    const current = store.sessionsById[sid]
    if (store.userId !== userId || current?.turnSeq !== rt.turnSeq ||
      current.streaming || current.lastClosedTurnId !== turnId ||
      current.messages.at(-1)?.error !== interruption) return
    if (extractSessionDetailHistoryError(detail) || detail.truncated || detail.messages_truncated || detail.session?.id !== sid) return
    // Pi 可能持久化中止前的部分正文，或在轮次上限后追加排队的用户消息。
    const turn = detail.messages.filter((m) => m.turn_id === turnId)
    if (!isConfirmedHistoryAnswer(turn.at(-1))) return
    const history = buildHistoryChatMessages(turn, isTaskTool)
    const restored = history.at(-1)
    if (restored?.role !== 'assistant') return
    const prefix = current.messages.slice(0, -1)
    // 同一回合可能多次插话。历史包含原始问题时替换本轮后缀，保留工具过程和已消费的追问。
    if (history[0].role === 'user') {
      while (prefix.at(-1)?.turnId === turnId) prefix.pop()
    }
    const recoveredAt = Date.now()
    prefix.push(...history.slice(0, -1))
    store.updateSessionRuntime(sid, (prev) => ({
      ...prev,
      messages: restoreTurnCosts(
        [...prefix, {
          ...prev.messages[prev.messages.length - 1], ...restored,
          error: undefined, segs: undefined, replayTruncated: false, recoveredAt,
        }],
        [...(detail.turn_costs ?? []), ...Object.values(prev.reconciledCosts ?? {})],
      ),
    }))
  } catch {
    // Keep the visible interruption and all buffered output on a failed history read.
  }
}

export interface UseZhiweiSessionLifecycleOptions {
  activeSessionId: string
  loadSessions: () => void
  setSessions: (updater: (prev: AiSession[]) => AiSession[]) => void
  onEffortNote: (note: string) => void
  onModelBindingCommitted?: (sessionId: string) => void
  onTurnRejected?: (msg: string) => void
}

export function useZhiweiSessionLifecycle({
  activeSessionId,
  loadSessions,
  setSessions,
  onEffortNote,
  onModelBindingCommitted,
  onTurnRejected,
}: UseZhiweiSessionLifecycleOptions) {
  const [historyLoadingIds, setHistoryLoadingIds] = useState<Record<string, boolean>>({})
  const loadedSessionMeta = useZhiweiStore((s) => s.sessionMetaById)
  const [diskEntriesBySession, setDiskEntriesBySession] = useState<Record<string, AgentFileEntry[]>>({})
  const [artifactNonceBySession, setArtifactNonceBySession] = useState<Record<string, number>>({})

  const setLoadedSessionMeta = useCallback(
    (updater: (prev: Record<string, AiSession>) => Record<string, AiSession>) => {
      const store = useZhiweiStore.getState()
      const next = updater(store.sessionMetaById)
      const list = Object.values(next)
      if (list.length > 0) store.upsertSessionMeta(list)
    },
    [],
  )

  const isMountedRef = useRef(true)
  const activeLoadSeqRef = useRef(0)
  const pendingLoads = useRef(new Map<string, symbol>())
  const buffersRef = useRef<Map<string, SessionBuffers>>(new Map())

  useEffect(() => {
    isMountedRef.current = true
    return () => {
      isMountedRef.current = false
    }
  }, [])

  const getBuf = useCallback((sid: string): SessionBuffers => {
    let b = buffersRef.current.get(sid)
    if (!b) {
      b = emptyBuffers()
      buffersRef.current.set(sid, b)
    }
    return b
  }, [])

  const scheduleSessionFlush = useCallback(
    (sid: string) => {
      const b = getBuf(sid)
      if (b.flushScheduled) return
      b.flushScheduled = true
      const userId = useZhiweiStore.getState().userId
      window.setTimeout(() => {
        b.flushScheduled = false
        if (useZhiweiStore.getState().userId !== userId) return
        flushSessionDeltaBuffer(sid, b)
      }, 50)
    },
    [getBuf],
  )

  const bumpArtifactNonce = useCallback((sid: string) => {
    if (!isMountedRef.current) return
    setArtifactNonceBySession((prev) => ({ ...prev, [sid]: (prev[sid] ?? 0) + 1 }))
  }, [])

  const createEventHandler = useCallback(
    (initialSidRef: { current: string }) =>
      (event: string, data: ChatEventData, ts?: number) => {
        processZhiweiSseEvent(initialSidRef, event, data, ts, {
          buffersMap: buffersRef.current,
          getBuf,
          scheduleFlush: scheduleSessionFlush,
          onLoadSessions: () => {
            if (isMountedRef.current) loadSessions()
          },
          onUpdateSessionTitle: (sid, title) => {
            if (!isMountedRef.current) return
            setSessions((prev) =>
              prev.map((s) => (s.id === sid ? { ...s, title, title_source: 'ai' } : s)),
            )
          },
          onEffortNote: (note) => {
            if (isMountedRef.current) onEffortNote(note)
          },
          onBumpArtifactNonce: bumpArtifactNonce,
          onIncompleteReplay: recoverIncompleteReplay,
          onTurnRejected: (_sid, msg) => {
            if (isMountedRef.current) onTurnRejected?.(msg)
          },
        })
        if (event === 'model_binding_committed' && data.session_id) {
          onModelBindingCommitted?.(data.session_id)
        }
      },
    [getBuf, scheduleSessionFlush, loadSessions, setSessions, onEffortNote, bumpArtifactNonce, onModelBindingCommitted, onTurnRejected],
  )

  // 停止请求可能先于 stopped 帧完成。订阅已释放时复用同一套消息、队列和子任务收尾逻辑。
  const finishTurn = useCallback((sid: string) => {
    const b = getBuf(sid)
    b.turnStartedLocally = false
    if (b.rejectedTurnInProgress) {
      b.rejectedTurnInProgress = false
      return
    }
    const rt = useZhiweiStore.getState().sessionsById[sid]
    if (rt?.messages.at(-1)?.streaming) createEventHandler({ current: sid })('stopped', {})
  }, [createEventHandler, getBuf])

  const onTransportEnd = useCallback((sid: string) => {
    const store = useZhiweiStore.getState()
    const rt = store.sessionsById[sid]
    // Business terminal frames already release abortFn. EOF alone does not close the turn.
    if (!rt?.abortFn) return
    if (rt.awaitingLocalTurnStart) {
      createEventHandler({ current: sid })('error', { code: 'turn_in_progress', message: '连接已中断，请先核对当前会话，草稿已保留。' })
      return
    }
    flushSessionDeltaBuffer(sid, getBuf(sid))
    store.updateSessionRuntime(sid, (prev) => ({
      ...prev, abortFn: null, streaming: false, turnOrigin: null,
      awaitingAttach: true, retryCount: (prev.retryCount ?? 0) + 1,
    }))
  }, [createEventHandler, getBuf])

  const attachToSession = useCallback(
    (sid: string) => {
      if (!sid || sid === NEW_SESSION_ID || !isMountedRef.current) return
      const store = useZhiweiStore.getState()
      const rt = store.sessionsById[sid]
      if (rt?.needsTakeover || rt?.abortFn || rt?.awaitingLocalTurnStart || (rt?.turnOrigin === 'local' && !normalizeTurnId(rt.activeTurnId))) return
      // Keep the interrupted generation pinned until the replay confirms it.
      const interrupted = rt?.awaitingAttach && rt.retryCount ? normalizeTurnId(rt.activeTurnId) : null
      const runTurnId = interrupted ?? normalizeTurnId(store.activeRuns[sid]?.turn_id)
      if (runTurnId && rt?.lastClosedTurnId && runTurnId === rt.lastClosedTurnId) return
      store.updateSessionRuntime(sid, (prev) => ({
        ...prev,
        awaitingLocalTurnStart: false,
        turnOrigin: 'attached',
        awaitingAttach: true,
        activeTurnId: runTurnId ?? prev.activeTurnId,
      }))
      const sidRef = { current: sid }
      const b = getBuf(sid)
      b.turnStartedLocally = false
      b.rejectedTurnInProgress = false
      store.bindSessionStream(sidRef, (handlers) => attachChat(sid, handlers), {
        onEvent: createEventHandler(sidRef),
        onEnd: () => onTransportEnd(sidRef.current),
      })
    },
    [getBuf, createEventHandler, onTransportEnd],
  )

  const loadSession = useCallback(
    async (sid: string, sessionObj?: AiSession, opts?: { activate?: boolean; force?: boolean }) => {
      if (!sid || sid === NEW_SESSION_ID) return
      const activate = opts?.activate !== false
      const force = Boolean(opts?.force)
      const seq = activate ? ++activeLoadSeqRef.current : activeLoadSeqRef.current
      const store = useZhiweiStore.getState()
      const existingRt = store.sessionsById[sid]
      if (activate) {
        if (sessionObj && !existingRt?.loaded) store.openHistoricalSession(sessionObj)
        else store.switchSession(sid)
      } else if (sessionObj && !existingRt?.loaded) {
        store.hydrateHistoricalSession(sessionObj)
      }

      const hasMeta = Boolean(useZhiweiStore.getState().sessionMetaById[sid]) && Boolean(useZhiweiStore.getState().sessionMetaVerifiedById[sid])
      if (!force && existingRt?.loaded && !existingRt.historyError && hasMeta) {
        void refreshMemoryPolicy(sid)
        if (needsReattachOnSwitch(useZhiweiStore.getState(), sid)) attachToSession(sid)
        return
      }

      const request = Symbol()
      pendingLoads.current.set(sid, request)
      const current = () => isMountedRef.current && useZhiweiStore.getState().userId === store.userId &&
        pendingLoads.current.get(sid) === request
      setHistoryLoadingIds((prev) => ({ ...prev, [sid]: true }))
      try {
        const d = await getAiSessionDetail(sid)
        if (!current()) return
        hydrateMemoryPolicy(sid, d)
        const sess = d.session
        const staleActivate = activate && seq !== activeLoadSeqRef.current
        if (sess) {
          useZhiweiStore.getState().upsertSessionMeta(sess, { verified: true, authoritative: true })
          if (activate && !staleActivate) {
            useZhiweiStore.getState().openHistoricalSession(sess)
          } else {
            useZhiweiStore.getState().hydrateHistoricalSession(sess)
          }
        }
        const historyError = extractSessionDetailHistoryError(d)
        const messagesTruncated = Boolean(d.messages_truncated)
        if (historyError) {
          useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => ({
            ...prev,
            loaded: false,
            historyError,
            historyTruncated: messagesTruncated,
            ...(hasProtectedLiveTurn(prev)
              ? {}
              : {
                  todos: [],
                  todoSource: null,
                  todoTurnId: null,
                  messages: [
                    {
                      role: 'assistant',
                      text: '',
                      tools: [],
                      confirms: [],
                      error: { code: 'history_read_failed', message: historyError },
                    },
                  ],
                }),
          }))
          if (!staleActivate && needsReattachOnSwitch(useZhiweiStore.getState(), sid)) {
            attachToSession(sid)
          }
          return
        }
        const rawMessages = d.messages
        useZhiweiMemoryEvents.getState().hydrateSessionRecalls(sid, d.turn_memory_recalls)
        useZhiweiPromptSuggestions.getState().hydrateSessionSuggestion(sid, d.prompt_suggestion)
        const restored = restoreSessionTodosDetailed(
          rawMessages.map((m) => ({
            role: m.role,
            text: m.text,
            tools: (m.tools ?? []).map((t) => ({
              id: t.id,
              name: toolShortName(t.name),
              input: t.input,
            })),
            results: m.results,
          })),
        )
        const merged = buildHistoryChatMessages<TimelineToolItem, never>(rawMessages, isTaskTool)
        useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => {
          const protectedLive = hasProtectedLiveTurn(prev)
          const messages = restoreTurnCosts(
            prev.messages.length > 0 && protectedLive ? mergeHistoryWithLiveMessages(merged, prev.messages) : merged,
            [...(d.turn_costs ?? []), ...Object.values(prev.reconciledCosts ?? {})],
          )
          return {
            ...prev,
            ...mergeReloadedTodos(prev, restored),
            costsUnavailable: Boolean(d.turn_costs_unavailable),
            messages,
            // 直播回合仍在进行时保留 step_usage 累计；否则按最近一轮的回合账本还原页脚的主/子代理口径。
            usageBreakdown: protectedLive
              ? prev.usageBreakdown
              : restoreLatestUsageBreakdown(messages, d.turn_costs) ?? prev.usageBreakdown,
            loaded: true,
            historyError: null,
            historyTruncated: messagesTruncated,
          }
        })
        if (!staleActivate) {
          bumpArtifactNonce(sid)
          if (needsReattachOnSwitch(useZhiweiStore.getState(), sid)) {
            attachToSession(sid)
          }
        }
      } catch (e) {
        if (!current()) return
        const staleActivate = activate && seq !== activeLoadSeqRef.current
        const errMsg = (e as Error).message || '读取会话历史失败'
        useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => ({
          ...prev,
          loaded: false,
          historyError: errMsg,
          historyTruncated: false,
          ...(hasProtectedLiveTurn(prev)
            ? {}
            : {
                todos: [],
                todoSource: null,
                todoTurnId: null,
              }),
          messages:
            prev.messages.length > 0 && hasProtectedLiveTurn(prev)
              ? prev.messages
              : [
                  {
                    role: 'assistant',
                    text: '',
                    tools: [],
                    confirms: [],
                    error: { code: 'history_read_failed', message: errMsg },
                  },
                ],
        }))
        if (!staleActivate && needsReattachOnSwitch(useZhiweiStore.getState(), sid)) {
          attachToSession(sid)
        }
      } finally {
        if (isMountedRef.current && pendingLoads.current.get(sid) === request) {
          pendingLoads.current.delete(sid)
          setHistoryLoadingIds((prev) => ({ ...prev, [sid]: false }))
        }
      }
    },
    [attachToSession, bumpArtifactNonce],
  )

  const invalidatePendingLoads = useCallback(() => {
    activeLoadSeqRef.current++
  }, [])

  // F5 重连竞态兜底：若活跃会话的 activeRuns 在 getAiSessionDetail 之后才到达，立即同步 turn_id 并自动重接 SSE
  const activeRunTurnId = useZhiweiStore((s) =>
    activeSessionId && activeSessionId !== NEW_SESSION_ID ? s.activeRuns[activeSessionId]?.turn_id ?? '' : '',
  )
  const activeRunStatus = useZhiweiStore((s) =>
    activeSessionId && activeSessionId !== NEW_SESSION_ID ? s.activeRuns[activeSessionId]?.status ?? '' : '',
  )
  const hasActiveStream = useZhiweiStore((s) =>
    activeSessionId && activeSessionId !== NEW_SESSION_ID ? Boolean(s.sessionsById[activeSessionId]?.abortFn) : false,
  )
  const lastClosedTurnId = useZhiweiStore((s) =>
    activeSessionId && activeSessionId !== NEW_SESSION_ID ? s.sessionsById[activeSessionId]?.lastClosedTurnId ?? '' : '',
  )
  const awaitingLocalTurnStart = useZhiweiStore((s) =>
    activeSessionId && activeSessionId !== NEW_SESSION_ID ? Boolean(s.sessionsById[activeSessionId]?.awaitingLocalTurnStart) : false,
  )
  const needsTakeover = useZhiweiStore((s) => s.sessionsById[activeSessionId]?.needsTakeover)
  const retries = useZhiweiStore((s) => s.sessionsById[activeSessionId]?.retryCount ?? 0)
  const reattach = useEffectEvent((sid: string) => {
    if (needsReattachOnSwitch(useZhiweiStore.getState(), sid)) attachToSession(sid)
  })
  useEffect(() => {
    if (!activeSessionId || activeSessionId === NEW_SESSION_ID || needsTakeover) return
    const st = useZhiweiStore.getState()
    const rt = st.sessionsById[activeSessionId]
    const normTurnId = resolveEffectiveControlTurnId(rt, st.activeRuns[activeSessionId])
    if (normTurnId && rt && !rt.activeTurnId) {
      st.updateSessionRuntime(activeSessionId, (prev) =>
        prev.activeTurnId || prev.awaitingLocalTurnStart ? prev : { ...prev, activeTurnId: normTurnId },
      )
    }
    if (needsReattachOnSwitch(useZhiweiStore.getState(), activeSessionId)) {
      if (!retries) reattach(activeSessionId)
      else {
        const timer = window.setTimeout(() => reattach(activeSessionId), Math.min(15000, 250 * 2 ** Math.min(6, retries - 1)))
        return () => window.clearTimeout(timer)
      }
    }
  }, [activeSessionId, activeRunTurnId, activeRunStatus, hasActiveStream, lastClosedTurnId, awaitingLocalTurnStart, needsTakeover, retries])

  const pendingCost = useZhiweiStore((s) => {
    const session = s.sessionsById[activeSessionId]
    return session?.costsUnavailable || session?.messages.some((m) =>
      m.turnId && m.costIncomplete && m.costStatus !== 'write_failed')
  })
  useEffect(() => {
    if (!pendingCost || activeSessionId === NEW_SESSION_ID) return
    let cancelled = false
    let delay = 3000
    const userId = useZhiweiStore.getState().userId
    const refresh = async () => {
      try {
        const detail = await getAiSessionDetail(activeSessionId)
        const store = useZhiweiStore.getState()
        if (cancelled || userId !== store.userId || !store.sessionsById[activeSessionId]) return
        if (!detail.turn_costs_unavailable) {
          store.updateSessionRuntime(activeSessionId, (prev) => {
            const messages = restoreTurnCosts(prev.messages, detail.turn_costs)
            return {
              ...prev, costsUnavailable: false, messages,
              usageBreakdown: hasProtectedLiveTurn(prev)
                ? prev.usageBreakdown
                : restoreLatestUsageBreakdown(messages, detail.turn_costs) ?? prev.usageBreakdown,
            }
          })
        }
      } catch { /* Keep the incomplete status visible until a successful read. */ }
      delay = Math.min(60000, delay * 2)
      if (!cancelled) timer = window.setTimeout(refresh, delay)
    }
    let timer = window.setTimeout(refresh, delay)
    return () => { cancelled = true; window.clearTimeout(timer) }
  }, [activeSessionId, pendingCost])

  const activeArtifactNonce = artifactNonceBySession[activeSessionId] ?? 0
  useEffect(() => {
    if (!activeSessionId || activeSessionId === NEW_SESSION_ID) return
    let alive = true
    listAgentWorkspaceFilesFlat(activeSessionId)
      .then((entries) => {
        if (alive && isMountedRef.current) {
          setDiskEntriesBySession((prev) => ({ ...prev, [activeSessionId]: entries }))
          useZhiweiStore.getState().updateSessionRuntime(activeSessionId, (prev) => {
            if (prev.turnBaselineFiles === null) return prev
            const changed = diffChangedDeliverables(entries, prev.turnBaselineFiles, prev.turnWritePaths)
            const nextDeliverables = computeHistoricalDeliverablesUpdate(
              prev.messages,
              prev.turnDeliverablesByMsgIdx,
              changed,
            )
            return nextDeliverables ? { ...prev, turnDeliverablesByMsgIdx: nextDeliverables } : prev
          })
        }
      })
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [activeSessionId, activeArtifactNonce])

  return {
    historyLoadingIds,
    loadedSessionMeta,
    setLoadedSessionMeta,
    diskEntriesBySession,
    activeArtifactNonce,
    bumpArtifactNonce,
    getBuf,
    finishTurn, onTransportEnd,
    createEventHandler,
    loadSession,
    invalidatePendingLoads,
  }
}
