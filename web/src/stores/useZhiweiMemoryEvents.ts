// 知微台每回合记忆召回 / 自动写入事件与「本会话不使用记忆」开关状态（独立于满限的 useZhiweiStore.ts）。
import { create } from 'zustand'
import { loadDisabledMemorySessions, saveDisabledMemorySessions } from './zhiweiStorageModel.ts'
import type {
  MemoryRecalledItem,
  MemoryPolicy,
  MemorySavedItem,
  TurnMemoryRecord,
} from '../api/aiMemory.ts'

function savedItemKey(item: Pick<MemorySavedItem, 'id'>): string {
  return `mem:${item.id}`
}

function setPending(userId: string, sid: string, disabled: boolean) {
  if (sid === '__new__') return
  const pending = loadDisabledMemorySessions(userId)
  if (disabled) pending[sid] = true
  else delete pending[sid]
  saveDisabledMemorySessions(userId, pending)
}

function visibleRecalls(items: MemoryRecalledItem[], dismissed: Record<string, number>) {
  return items.filter((item) => item.layer !== 'personal' || (item.revision ?? 0) > (dismissed[savedItemKey(item)] ?? -1))
}

// 详情只覆盖已确认过的保存项。先于详情到达的 SSE 要等同一版本出现在详情中才算确认。
type MemoryTurn = TurnMemoryRecord & { pendingSaved?: MemorySavedItem[] }
type MemorySessions = Record<string, Record<string, MemoryTurn>>

function withSaved(turn: MemoryTurn, saved: MemorySavedItem[], pending = turn.pendingSaved ?? []): MemoryTurn {
  return { ...turn, saved, pendingSaved: pending.filter((item) => saved.includes(item)) }
}

// 版本按记忆 ID 递增，跨回合和会话共享。看到版本 N 后，所有低于 N 的保存记录都已失效。
function advanceRevisions(dismissed: Record<string, number>, incoming: MemorySavedItem[]) {
  for (const item of incoming) {
    if (!item.id || item.destination === 'inbox' || !item.revision || item.revision <= 0) continue
    const key = savedItemKey(item)
    dismissed[key] = Math.max(dismissed[key] ?? -1, item.revision - 1)
  }
}

function pruneDismissed(sessions: MemorySessions, dismissed: Record<string, number>) {
  const bySession = { ...sessions }
  for (const [sid, turns] of Object.entries(sessions)) {
    for (const [tid, rec] of Object.entries(turns)) {
      const saved = rec.saved.filter((item) => (item.revision ?? 0) > (dismissed[savedItemKey(item)] ?? -1))
      const recalls = visibleRecalls(rec.recalls, dismissed)
      if (saved.length === rec.saved.length && recalls.length === rec.recalls.length) continue
      if (bySession[sid] === turns) bySession[sid] = { ...turns }
      bySession[sid][tid] = withSaved({ ...rec, recalls }, saved)
    }
  }
  return { bySession, dismissed }
}

function mergeSavedLists(
  existing: MemorySavedItem[],
  incoming: MemorySavedItem[],
  dismissed: Record<string, number> = {},
): { merged: MemorySavedItem[]; added: MemorySavedItem[] } {
  const merged = [...existing]
  const added: MemorySavedItem[] = []
  const seen = new Map(existing.map((item, index) => [savedItemKey(item), index]))
  for (const item of incoming) {
    if (!item.id || item.destination === 'inbox') continue
    const key = savedItemKey(item)
    if ((item.revision ?? 0) <= (dismissed[key] ?? -1)) continue
    const index = seen.get(key)
    if (index !== undefined) {
      if ((item.revision ?? 0) <= (merged[index].revision ?? 0)) continue
      merged[index] = item
    } else {
      seen.set(key, merged.length)
      merged.push(item)
    }
    added.push(item)
  }
  return { merged, added }
}

export interface ZhiweiMemoryEventsState {
  userId: string
  refreshSeq: number
  refreshMemories: () => void
  policyRevisionBySession: Record<string, number>
  turnStatusBySession: Record<string, { warning: string; temporaryDisabled: boolean; fromDetail: boolean }>
  setMemoryTurnStatus: (sid: string, warning: string, temporaryDisabled: boolean, fromDetail?: boolean) => void
  applyPolicy: (sid: string, policy: MemoryPolicy) => void
  setCurrentUser: (userId: string) => void
  syncDisabledSessions: () => void
  dismissed: Record<string, number>
  bySession: MemorySessions
  memoryDisabledBySession: Record<string, boolean>
  setTurnRecalls: (sessionId: string, turnId: string, items: MemoryRecalledItem[]) => void
  appendTurnSaved: (sessionId: string, turnId: string, items: MemorySavedItem[]) => MemorySavedItem[]
  dismissSavedItem: (target: Pick<MemorySavedItem, 'id' | 'revision'>) => void
  hydrateSessionRecalls: (
    sessionId: string,
    records?: Record<string, TurnMemoryRecord> | null,
  ) => void
  setMemoryDisabled: (sessionId: string, disabled: boolean) => void
  migrateSessionKey: (fromSessionId: string, toSessionId: string) => void
  clearSession: (sessionId: string) => void
  resetAll: () => void
}

export const useZhiweiMemoryEvents = create<ZhiweiMemoryEventsState>()((set) => ({
  userId: '',
  refreshSeq: 0,
  refreshMemories: () => set((state) => ({ refreshSeq: state.refreshSeq + 1 })),
  policyRevisionBySession: {},
  turnStatusBySession: {},
  setMemoryTurnStatus: (sid, warning, temporaryDisabled, fromDetail = false) => set((state) => {
    const next = { ...state.turnStatusBySession }
    if (warning || temporaryDisabled) next[sid] = { warning, temporaryDisabled, fromDetail }
    else delete next[sid]
    return { turnStatusBySession: next }
  }),
  applyPolicy: (sid, policy) => set((state) => {
    if (!sid || !Number.isSafeInteger(policy.policy_revision) || policy.policy_revision < (state.policyRevisionBySession[sid] ?? 0)) return state
    const disabled = { ...state.memoryDisabledBySession }
    if (policy.memory_disabled) disabled[sid] = true
    else delete disabled[sid]
    const turnStatusBySession = { ...state.turnStatusBySession }
    if (turnStatusBySession[sid]?.fromDetail) delete turnStatusBySession[sid]
    setPending(state.userId, sid, false)
    return {
      turnStatusBySession,
      memoryDisabledBySession: disabled,
      policyRevisionBySession: { ...state.policyRevisionBySession, [sid]: policy.policy_revision },
    }
  }),
  dismissed: {},
  bySession: {},
  memoryDisabledBySession: {},

  setCurrentUser: (userId) => set((state) => state.userId === userId ? state : {
    userId, dismissed: {}, bySession: {}, refreshSeq: 0, policyRevisionBySession: {}, turnStatusBySession: {},
    memoryDisabledBySession: loadDisabledMemorySessions(userId),
  }),

  syncDisabledSessions: () => set((state) => {
    const next = loadDisabledMemorySessions(state.userId)
    for (const sid of Object.keys(state.policyRevisionBySession)) {
      if (state.memoryDisabledBySession[sid]) next[sid] = true
    }
    if (state.memoryDisabledBySession.__new__) next.__new__ = true
    return { memoryDisabledBySession: next }
  }),

  setTurnRecalls: (sessionId, turnId, items) => {
    if (!sessionId || !turnId) return
    set((state) => {
      const sessMap = state.bySession[sessionId] ?? {}
      const prev = sessMap[turnId] ?? {
        session_id: sessionId,
        turn_id: turnId,
        recalls: [],
        saved: [],
      }
      return {
        bySession: {
          ...state.bySession,
          [sessionId]: {
            ...sessMap,
            [turnId]: { ...prev, recalls: visibleRecalls(items, state.dismissed) },
          },
        },
      }
    })
  },

  appendTurnSaved: (sessionId, turnId, items) => {
    if (!sessionId || !turnId || !Array.isArray(items) || items.length === 0) return []
    let added: MemorySavedItem[] = []
    set((state) => {
      const sessMap = state.bySession[sessionId] ?? {}
      const prev = sessMap[turnId] ?? {
        session_id: sessionId,
        turn_id: turnId,
        recalls: [],
        saved: [],
      }
      const dismissed = { ...state.dismissed }
      advanceRevisions(dismissed, items)
      const res = mergeSavedLists(prev.saved, items, dismissed)
      added = res.added
      if (added.length === 0) return state
      const turn = withSaved(prev, res.merged, [...(prev.pendingSaved ?? []), ...added])
      return { refreshSeq: state.refreshSeq + 1, ...pruneDismissed({
        ...state.bySession,
        [sessionId]: { ...sessMap, [turnId]: turn },
      }, dismissed) }
    })
    return added
  },

  // 同一记忆可能出现在多轮对话中。保留已处理版本，拒绝迟到的回放、详情和双通道 SSE。
  dismissSavedItem: (target) => {
    if (!target.id) return
    const key = savedItemKey(target)
    set((state) => {
      let revision = Math.max(state.dismissed[key] ?? 0, target.revision ?? 0)
      if (target.revision == null) {
        for (const turns of Object.values(state.bySession)) {
          for (const rec of Object.values(turns)) {
            const item = rec.saved.find((item) => savedItemKey(item) === key)
            revision = Math.max(revision, item?.revision ?? 0)
          }
        }
      }
      return pruneDismissed(state.bySession, { ...state.dismissed, [key]: revision })
    })
  },

  hydrateSessionRecalls: (sessionId, records) => {
    if (!sessionId || !records || typeof records !== 'object') return
    set((state) => {
      const existingSess = state.bySession[sessionId] ?? {}
      const nextSess = { ...existingSess }
      const dismissed = { ...state.dismissed }
      for (const [key, rec] of Object.entries(records)) {
        const turnId = rec?.turn_id || key
        if (!turnId) continue
        const existingTurn = existingSess[turnId]
        const recalls = Array.isArray(rec.recalls) ? rec.recalls : existingTurn?.recalls ?? []
        const turn: MemoryTurn = {
          ...existingTurn,
          session_id: rec.session_id || sessionId,
          turn_id: turnId,
          recalls,
          saved: existingTurn?.saved ?? [],
        }
        nextSess[turnId] = turn
        if (!Array.isArray(rec.saved)) continue
        advanceRevisions(dismissed, rec.saved)
        const incoming = new Map(rec.saved.map((item) => [savedItemKey(item), item.revision ?? 0]))
        for (const item of turn.saved) {
          const key = savedItemKey(item)
          if (incoming.has(key) || turn.pendingSaved?.includes(item)) continue
          dismissed[key] = Math.max(dismissed[key] ?? -1, item.revision ?? 0)
        }
        const pending = turn.pendingSaved?.filter((item) =>
          (incoming.get(savedItemKey(item)) ?? -1) < (item.revision ?? 0))
        const saved = mergeSavedLists(turn.saved, rec.saved, dismissed).merged
        nextSess[turnId] = withSaved(turn, saved, pending)
      }
      return pruneDismissed({ ...state.bySession, [sessionId]: nextSess }, dismissed)
    })
  },

  setMemoryDisabled: (sessionId, disabled) => {
    if (!sessionId) return
    set((state) => {
      const next = { ...state.memoryDisabledBySession }
      if (disabled) next[sessionId] = true
      else delete next[sessionId]
      setPending(state.userId, sessionId, disabled)
      const policyRevisionBySession = { ...state.policyRevisionBySession }
      delete policyRevisionBySession[sessionId]
      return { memoryDisabledBySession: next, policyRevisionBySession }
    })
  },

  migrateSessionKey: (fromSessionId, toSessionId) => {
    if (!fromSessionId || !toSessionId || fromSessionId === toSessionId) return
    set((state) => {
      const hasFromRecords = fromSessionId in state.bySession
      const hasFromDisabled = fromSessionId in state.memoryDisabledBySession
      if (!hasFromRecords && !hasFromDisabled) return state

      const nextBySession = { ...state.bySession }
      if (hasFromRecords) {
        const fromMap = nextBySession[fromSessionId] ?? {}
        const toMap = { ...(nextBySession[toSessionId] ?? {}) }
        for (const [turnId, rec] of Object.entries(fromMap)) {
          const existing = toMap[turnId]
          toMap[turnId] = existing
            ? withSaved({
                ...existing,
                session_id: toSessionId,
                turn_id: turnId,
                recalls: existing.recalls.length > 0 ? existing.recalls : rec.recalls,
              }, mergeSavedLists(existing.saved, rec.saved).merged, [
                ...(existing.pendingSaved ?? []), ...(rec.pendingSaved ?? []),
              ])
            : { ...rec, session_id: toSessionId }
        }
        nextBySession[toSessionId] = toMap
        delete nextBySession[fromSessionId]
      }

      const nextDisabled = { ...state.memoryDisabledBySession }
      if (hasFromDisabled) {
        if (!(toSessionId in nextDisabled)) {
          nextDisabled[toSessionId] = nextDisabled[fromSessionId]
        }
        delete nextDisabled[fromSessionId]
        setPending(state.userId, toSessionId, nextDisabled[toSessionId])
      }

      return {
        bySession: nextBySession,
        memoryDisabledBySession: nextDisabled,
      }
    })
  },

  clearSession: (sessionId) => {
    if (!sessionId) return
    set((state) => {
      const nextBySession = { ...state.bySession }
      const nextDisabled = { ...state.memoryDisabledBySession }
      delete nextBySession[sessionId]
      delete nextDisabled[sessionId]
      setPending(state.userId, sessionId, false)
      const turnStatusBySession = { ...state.turnStatusBySession }
      delete turnStatusBySession[sessionId]
      const policyRevisionBySession = { ...state.policyRevisionBySession }
      delete policyRevisionBySession[sessionId]
      return {
        turnStatusBySession,
        policyRevisionBySession,
        bySession: nextBySession,
        memoryDisabledBySession: nextDisabled,
      }
    })
  },

  resetAll: () => set({ userId: '', dismissed: {}, bySession: {}, refreshSeq: 0, policyRevisionBySession: {}, turnStatusBySession: {}, memoryDisabledBySession: {} }),
}))
