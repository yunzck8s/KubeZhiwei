// 知微台回合后智能提示词建议状态（Ghost Text），独立于满限的 useZhiweiStore.ts。
import { create } from 'zustand'
import type { PromptSuggestionPayload } from '../api/ai.ts'

function suggestionKey(sessionId: string, turnId: string): string {
  return `${sessionId}:${turnId}`
}

function normalizeSuggestion(
  sessionId: string,
  payload?: Partial<PromptSuggestionPayload> | null,
): PromptSuggestionPayload | null {
  const sid = sessionId.trim()
  const turnId = typeof payload?.turn_id === 'string' ? payload.turn_id.trim() : ''
  const suggestion = typeof payload?.suggestion === 'string' ? payload.suggestion.trim() : ''
  if (!sid || !turnId || !suggestion) return null
  return { session_id: sid, turn_id: turnId, suggestion }
}

export interface ZhiweiPromptSuggestionsState {
  userId: string
  bySession: Record<string, PromptSuggestionPayload>
  dismissedKeys: Record<string, true>
  setCurrentUser: (userId: string) => void
  setSuggestion: (payload?: Partial<PromptSuggestionPayload> | null) => void
  hydrateSessionSuggestion: (
    sessionId: string,
    payload?: Partial<PromptSuggestionPayload> | null,
  ) => void
  dismissTurn: (sessionId: string, turnId: string) => void
  invalidateSession: (sessionId: string, priorTurnId?: string, excludeTurnId?: string) => void
  migrateSessionKey: (fromSid: string, toSid: string) => void
  resetAll: () => void
}

export const useZhiweiPromptSuggestions = create<ZhiweiPromptSuggestionsState>()((set) => ({
  userId: '',
  bySession: {},
  dismissedKeys: {},

  setCurrentUser: (userId) =>
    set((state) =>
      state.userId === userId ? state : { userId, bySession: {}, dismissedKeys: {} },
    ),

  setSuggestion: (payload) => {
    const normalized = normalizeSuggestion(payload?.session_id ?? '', payload)
    if (!normalized) return
    set((state) => {
      const key = suggestionKey(normalized.session_id, normalized.turn_id)
      if (state.dismissedKeys[key]) return state
      const prev = state.bySession[normalized.session_id]
      if (prev?.turn_id === normalized.turn_id && prev.suggestion === normalized.suggestion) {
        return state
      }
      return {
        bySession: { ...state.bySession, [normalized.session_id]: normalized },
      }
    })
  },

  hydrateSessionSuggestion: (sessionId, payload) => {
    const normalized = normalizeSuggestion(sessionId, payload)
    if (!normalized) return
    set((state) => {
      const key = suggestionKey(normalized.session_id, normalized.turn_id)
      if (state.dismissedKeys[key]) return state
      const prev = state.bySession[normalized.session_id]
      if (prev?.turn_id === normalized.turn_id && prev.suggestion === normalized.suggestion) {
        return state
      }
      return {
        bySession: { ...state.bySession, [normalized.session_id]: normalized },
      }
    })
  },

  dismissTurn: (sessionId, turnId) => {
    const sid = sessionId.trim()
    const tid = turnId.trim()
    if (!sid) return
    set((state) => {
      const key = tid ? suggestionKey(sid, tid) : ''
      const alreadyDismissed = !key || Boolean(state.dismissedKeys[key])
      const hasEntry = sid in state.bySession
      if (alreadyDismissed && !hasEntry) return state
      const nextBySession = hasEntry ? { ...state.bySession } : state.bySession
      if (hasEntry) delete nextBySession[sid]
      const nextDismissed =
        key && !state.dismissedKeys[key]
          ? { ...state.dismissedKeys, [key]: true as const }
          : state.dismissedKeys
      return { bySession: nextBySession, dismissedKeys: nextDismissed }
    })
  },

  invalidateSession: (sessionId, priorTurnId, excludeTurnId) => {
    const sid = sessionId.trim()
    const tid = typeof priorTurnId === 'string' ? priorTurnId.trim() : ''
    const excludeTid = typeof excludeTurnId === 'string' ? excludeTurnId.trim() : ''
    if (!sid) return
    set((state) => {
      const existingTid = state.bySession[sid]?.turn_id?.trim() ?? ''
      const shouldDeleteEntry = sid in state.bySession && (!excludeTid || existingTid !== excludeTid)
      const toDismiss = [tid, shouldDeleteEntry ? existingTid : '']
        .filter((t) => Boolean(t) && t !== excludeTid)
        .map((t) => suggestionKey(sid, t))
        .filter((k) => !state.dismissedKeys[k])
      if (!shouldDeleteEntry && toDismiss.length === 0) return state
      const nextBySession = shouldDeleteEntry ? { ...state.bySession } : state.bySession
      if (shouldDeleteEntry) delete nextBySession[sid]
      let nextDismissed = state.dismissedKeys
      if (toDismiss.length > 0) {
        nextDismissed = { ...state.dismissedKeys }
        for (const k of toDismiss) nextDismissed[k] = true
      }
      return { bySession: nextBySession, dismissedKeys: nextDismissed }
    })
  },

  migrateSessionKey: (fromSid, toSid) => {
    const from = fromSid.trim()
    const to = toSid.trim()
    if (!from || !to || from === to) return
    set((state) => {
      const fromPrefix = `${from}:`
      const hasEntry = from in state.bySession
      const matchingDismissed = Object.keys(state.dismissedKeys).filter((k) =>
        k.startsWith(fromPrefix),
      )
      if (!hasEntry && matchingDismissed.length === 0) return state

      const nextBySession = { ...state.bySession }
      if (hasEntry) {
        if (!(to in nextBySession)) {
          nextBySession[to] = { ...nextBySession[from], session_id: to }
        }
        delete nextBySession[from]
      }

      const nextDismissed = matchingDismissed.length > 0 ? { ...state.dismissedKeys } : state.dismissedKeys
      if (matchingDismissed.length > 0) {
        for (const k of matchingDismissed) {
          const turnId = k.slice(fromPrefix.length)
          nextDismissed[suggestionKey(to, turnId)] = true
          delete nextDismissed[k]
        }
      }

      return { bySession: nextBySession, dismissedKeys: nextDismissed }
    })
  },

  resetAll: () => set({ userId: '', bySession: {}, dismissedKeys: {} }),
}))
