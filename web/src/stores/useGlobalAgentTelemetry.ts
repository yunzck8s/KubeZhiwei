import { useCallback, useEffect } from 'react'
import { create } from 'zustand'
import type { AgentEventsHandlers, AgentRunSummary, RunningTurn } from '../api/ai.ts'
import {
  applyGlobalAgentEventState,
  runsFromRunningTurns,
  type GlobalAgentEventPayload,
} from './zhiweiLifecycleModel.ts'
import { summarizeScheduleCounts } from '../lib/scheduleModel.ts'
import { startVisibilityPoll } from '../hooks/useVisibilityPoll.ts'
import { useSyncChannel } from '../lib/broadcast.ts'

export interface ScheduleCounts {
  running: number
  enabled: number
  total: number
}

export interface GlobalAgentTelemetryDeps {
  subscribe?: (handlers: AgentEventsHandlers) => () => void
  fetchRunningTurns?: () => Promise<RunningTurn[]>
}

export interface GlobalAgentTelemetryState {
  activeRuns: Record<string, AgentRunSummary>
  bridgeActive: boolean
  eventsConnected: boolean
  eventsError: string | null
  scheduleCounts: ScheduleCounts
  backgroundPendingConfirms: number
  focusedSessionId: string | null
  lastSyncedAt: number | null
  acquireBridge: () => () => void
  subscribeEvents: (listener: (event: string, data: GlobalAgentEventPayload, ts?: number) => void) => () => void
  connect: (deps?: GlobalAgentTelemetryDeps) => () => void
  disconnect: () => void
  refreshSchedules: () => Promise<void>
  setFocusedSessionId: (sessionId: string | null) => void
  setActiveRuns: (runs: Record<string, AgentRunSummary>) => void
  setScheduleCounts: (counts: ScheduleCounts) => void
  applyEvent: (event: string, data: GlobalAgentEventPayload) => void
}

const EMPTY_SCHEDULE_COUNTS: ScheduleCounts = { running: 0, enabled: 0, total: 0 }

export function countPendingConfirms(
  runs: Record<string, AgentRunSummary>,
  excludeSessionId?: string | null,
): number {
  let total = 0
  for (const [sid, run] of Object.entries(runs)) {
    if (excludeSessionId && sid === excludeSessionId) continue
    total += run.pending_confirms ?? 0
  }
  return total
}

export function selectActiveRunList(state: Pick<GlobalAgentTelemetryState, 'activeRuns'>): AgentRunSummary[] {
  return Object.values(state.activeRuns)
}

export function selectBackgroundRuns(
  state: Pick<GlobalAgentTelemetryState, 'activeRuns' | 'focusedSessionId'>,
): AgentRunSummary[] {
  const excluded = state.focusedSessionId
  return Object.values(state.activeRuns).filter((r) => !excluded || r.session_id !== excluded)
}

export function selectTotalPendingConfirms(state: Pick<GlobalAgentTelemetryState, 'activeRuns'>): number {
  return countPendingConfirms(state.activeRuns)
}

export function selectBackgroundPendingConfirms(
  state: Pick<GlobalAgentTelemetryState, 'activeRuns' | 'focusedSessionId'>,
): number {
  return countPendingConfirms(state.activeRuns, state.focusedSessionId)
}

/**
 * Global cross-route Zhiwei agent & schedule telemetry store.
 * Intentionally decoupled from `useZhiweiStore.ts` (at 1,000/1,000L ratchet ceiling).
 * Holds the singleton `/api/agent/events` SSE connection and visibility-aware schedule counts.
 */
export function createGlobalAgentTelemetryStore() {
  let eventsGen = 0
  let bridgeRefCount = 0
  let eventsUnsubscribe: (() => void) | null = null
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null
  let reconnectAttempt = 0
  let schedulesInFlight: Promise<void> | null = null
  const eventListeners = new Set<(event: string, data: GlobalAgentEventPayload, ts?: number) => void>()

  const clearReconnect = () => {
    if (reconnectTimer !== null) {
      clearTimeout(reconnectTimer)
      reconnectTimer = null
    }
  }

  return create<GlobalAgentTelemetryState>()((set, get) => ({
    activeRuns: {},
    bridgeActive: false,
    eventsConnected: false,
    eventsError: null,
    scheduleCounts: EMPTY_SCHEDULE_COUNTS,
    backgroundPendingConfirms: 0,
    focusedSessionId: null,
    lastSyncedAt: null,

    acquireBridge: () => {
      bridgeRefCount += 1
      if (!get().bridgeActive) set({ bridgeActive: true })
      let released = false
      return () => {
        if (released) return
        released = true
        bridgeRefCount = Math.max(0, bridgeRefCount - 1)
        if (bridgeRefCount === 0) set({ bridgeActive: false })
      }
    },

    subscribeEvents: (listener) => {
      eventListeners.add(listener)
      return () => {
        eventListeners.delete(listener)
      }
    },

    setFocusedSessionId: (sessionId) =>
      set((state) => {
        if (state.focusedSessionId === sessionId) return state
        return {
          focusedSessionId: sessionId,
          backgroundPendingConfirms: countPendingConfirms(state.activeRuns, sessionId),
        }
      }),

    setActiveRuns: (runs) =>
      set((state) => ({
        activeRuns: runs,
        backgroundPendingConfirms: countPendingConfirms(runs, state.focusedSessionId),
        lastSyncedAt: Date.now(),
      })),

    setScheduleCounts: (counts) =>
      set((state) => {
        if (
          state.scheduleCounts.running === counts.running &&
          state.scheduleCounts.enabled === counts.enabled &&
          state.scheduleCounts.total === counts.total
        ) {
          return state
        }
        return { scheduleCounts: counts }
      }),

    applyEvent: (event, data) =>
      set((state) => {
        const nextRuns = applyGlobalAgentEventState(state.activeRuns, event, data)
        if (nextRuns === state.activeRuns) return state
        return {
          activeRuns: nextRuns,
          backgroundPendingConfirms: countPendingConfirms(nextRuns, state.focusedSessionId),
          lastSyncedAt: Date.now(),
        }
      }),

    refreshSchedules: async () => {
      if (schedulesInFlight) return schedulesInFlight
      const generation = eventsGen
      schedulesInFlight = (async () => {
        try {
          const mod = await import('../api/aiSchedules.ts')
          const res = await mod.listAgentSchedules()
          const counts = summarizeScheduleCounts(res.schedules ?? [])
          if (generation === eventsGen) get().setScheduleCounts(counts)
        } catch {
          // silent fallback when schedules endpoint is unavailable or unauthorized
        } finally {
          if (generation === eventsGen) schedulesInFlight = null
        }
      })()
      return schedulesInFlight
    },

    connect: (deps) => {
      const myGen = ++eventsGen
      schedulesInFlight = null
      let revision = 0
      clearReconnect()
      eventsUnsubscribe?.()
      eventsUnsubscribe = null

      const start = async () => {
        if (myGen !== eventsGen) return
        let subscribeFn = deps?.subscribe
        let fetchTurnsFn = deps?.fetchRunningTurns
        if (!subscribeFn || !fetchTurnsFn) {
          const aiMod = await import('../api/ai.ts')
          subscribeFn = subscribeFn ?? aiMod.subscribeAgentEvents
          fetchTurnsFn = fetchTurnsFn ?? aiMod.listRunningTurns
        }
        if (myGen !== eventsGen) return

        const scheduleReconnect = () => {
          if (myGen !== eventsGen) return
          clearReconnect()
          const delayMs = Math.min(30_000, 1000 * 2 ** reconnectAttempt)
          reconnectAttempt = Math.min(reconnectAttempt + 1, 5)
          reconnectTimer = setTimeout(() => {
            void start()
          }, delayMs)
        }

        let ended = false
        ++revision
        const fallbackSync = async () => {
          const requestedAt = ++revision
          if (!fetchTurnsFn || myGen !== eventsGen) return
          try {
            const turns = await fetchTurnsFn()
            if (myGen !== eventsGen || !Array.isArray(turns)) return
            if (requestedAt !== revision) return
            const nextRuns = runsFromRunningTurns(turns)
            get().setActiveRuns(nextRuns)
            const snapshot = { runs: Object.values(nextRuns) }
            for (const listener of eventListeners) listener('snapshot', snapshot)
          } catch {
            // silent fallback
          }
        }

        eventsUnsubscribe?.()
        void fallbackSync()
        eventsUnsubscribe = subscribeFn({
          onEvent: (event, data, ts) => {
            if (myGen !== eventsGen || ended) return
            if (event === 'error') {
              ended = true
              ++revision
              const errMsg = data.message || '事件流连接中断'
              const isAuthErr =
                data.http_status === 401 ||
                data.http_status === 403 ||
                data.code === 'unauthorized' ||
                data.code === 'forbidden' ||
                /\b(401|403)\b/.test(errMsg)
              set({ eventsConnected: false, eventsError: errMsg })
              if (isAuthErr) {
                get().setActiveRuns({})
              } else {
                void fallbackSync()
                eventsUnsubscribe?.()
                eventsUnsubscribe = null
                scheduleReconnect()
              }
              return
            }
            if (event === 'snapshot' || event === 'runs_snapshot' || event === 'running_turns' || data.run || data.session_id) ++revision
            reconnectAttempt = 0
            set((state) => {
              const nextRuns = applyGlobalAgentEventState(
                state.activeRuns,
                event,
                data as GlobalAgentEventPayload,
              )
              return {
                activeRuns: nextRuns,
                backgroundPendingConfirms: countPendingConfirms(nextRuns, state.focusedSessionId),
                eventsConnected: true,
                eventsError: null,
                lastSyncedAt: Date.now(),
              }
            })
            for (const listener of eventListeners) {
              listener(event, data as GlobalAgentEventPayload, ts)
            }
          },
          onEnd: () => {
            if (myGen !== eventsGen || ended) return
            ended = true
            set({ eventsConnected: false })
            void fallbackSync()
            scheduleReconnect()
          },
        })
      }

      void start()
      return () => {
        if (myGen === eventsGen) get().disconnect()
      }
    },

    disconnect: () => {
      eventsGen++
      schedulesInFlight = null
      reconnectAttempt = 0
      clearReconnect()
      eventsUnsubscribe?.()
      eventsUnsubscribe = null
      set({
        eventsConnected: false, activeRuns: {}, backgroundPendingConfirms: 0,
        scheduleCounts: EMPTY_SCHEDULE_COUNTS, eventsError: null, lastSyncedAt: null,
      })
    },
  }))
}

export const useGlobalAgentTelemetry = createGlobalAgentTelemetryStore()

/**
 * Mount once inside `AppLayout.tsx` so navigating away from `/ai-assistant`
 * keeps `DynamicIslandStatus` live. Strictly gated by `auth.canAccess('agent.chat')`.
 */
export function useGlobalAgentTelemetryBridge(options: { enabled: boolean; cluster?: string; userId?: string; canReadSchedules: boolean }): void {
  const { enabled, cluster, userId, canReadSchedules } = options
  const acquireBridge = useGlobalAgentTelemetry((s) => s.acquireBridge)
  const connect = useGlobalAgentTelemetry((s) => s.connect)
  const disconnect = useGlobalAgentTelemetry((s) => s.disconnect)
  const refreshSchedules = useGlobalAgentTelemetry((s) => s.refreshSchedules)
  const scheduleRunning = useGlobalAgentTelemetry((s) => s.scheduleCounts.running)

  useEffect(() => {
    if (!enabled) {
      disconnect()
      return
    }
    const releaseBridge = acquireBridge()
    const dispose = connect()
    if (canReadSchedules) void refreshSchedules()
    return () => {
      dispose()
      releaseBridge()
    }
  }, [enabled, cluster, userId, canReadSchedules, acquireBridge, connect, disconnect, refreshSchedules])

  useEffect(() => {
    if (!enabled || !canReadSchedules) return
    const intervalMs = scheduleRunning > 0 ? 5_000 : 30_000
    return startVisibilityPoll({
      intervalMs,
      onTick: () => {
        void refreshSchedules()
      },
    })
  }, [enabled, canReadSchedules, scheduleRunning, refreshSchedules])

  useSyncChannel(
    useCallback(
      (evt) => {
        if (!enabled || !canReadSchedules) return
        if (evt.type === 'ai_confirm_resolved' || evt.type === 'ai_session_updated') {
          void refreshSchedules()
        }
      },
      [enabled, canReadSchedules, refreshSchedules],
    ),
  )
}
