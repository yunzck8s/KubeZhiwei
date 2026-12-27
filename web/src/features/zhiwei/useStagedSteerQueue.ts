// Dual-layer local staged steer queue state, strictly isolated per user and cleared
// on account switch or when entering a readonly legacy session.
import { useCallback, useRef, useState } from 'react'

export interface StagedQueueItem {
  id: string
  text: string
  mode: 'followUp' | 'steer'
  createdAt: number
  sending?: boolean
}

export interface UseStagedSteerQueueOptions {
  userId?: string | number | null
  sessionId: string
  readOnly?: boolean
}

let seq = 0
function nextId(): string {
  seq += 1
  return `staged-${Date.now()}-${seq}`
}

export function useStagedSteerQueue({
  userId,
  sessionId,
  readOnly = false,
}: UseStagedSteerQueueOptions) {
  const [bySession, setBySession] = useState<Record<string, StagedQueueItem[]>>({})
  const [prevUser, setPrevUser] = useState(userId)
  const inFlight = useRef(new Set<string>())

  // Isolate / clear local staged prompts on user switch
  if (prevUser !== userId) {
    setPrevUser(userId)
    setBySession({})
  } else if (readOnly && bySession[sessionId]?.length) {
    const next = { ...bySession }
    delete next[sessionId]
    setBySession(next)
  }

  const items = readOnly ? [] : (bySession[sessionId] ?? [])

  const enqueue = useCallback(
    (text: string, mode: 'followUp' | 'steer' = 'followUp') => {
      const clean = text.trim()
      if (!clean || readOnly) return null
      const entry: StagedQueueItem = { id: nextId(), text: clean, mode, createdAt: Date.now() }
      setBySession((prev) => ({
        ...prev,
        [sessionId]: [...(prev[sessionId] ?? []), entry],
      }))
      return entry
    },
    [readOnly, sessionId],
  )

  const updateText = useCallback(
    (id: string, nextText: string) => {
      if (readOnly || inFlight.current.has(id)) return
      setBySession((prev) => {
        const list = prev[sessionId] ?? []
        return {
          ...prev,
          [sessionId]: list.map((item) =>
            item.id === id ? { ...item, text: nextText } : item,
          ),
        }
      })
    },
    [readOnly, sessionId],
  )

  const remove = useCallback(
    (id: string) => {
      if (readOnly || inFlight.current.has(id)) return
      setBySession((prev) => {
        const list = prev[sessionId] ?? []
        return {
          ...prev,
          [sessionId]: list.filter((item) => item.id !== id),
        }
      })
    },
    [readOnly, sessionId],
  )

  const move = useCallback(
    (id: string, delta: -1 | 1) => {
      if (readOnly) return
      setBySession((prev) => {
        const list = [...(prev[sessionId] ?? [])]
        const idx = list.findIndex((item) => item.id === id)
        if (idx === -1) return prev
        const target = idx + delta
        if (target < 0 || target >= list.length) return prev
        const [picked] = list.splice(idx, 1)
        list.splice(target, 0, picked)
        return { ...prev, [sessionId]: list }
      })
    },
    [readOnly, sessionId],
  )

  const promoteToSteer = useCallback(
    async (id: string, send: (text: string) => Promise<boolean> | boolean | void) => {
      const entry = bySession[sessionId]?.find((item) => item.id === id)
      if (readOnly || !entry || entry.sending || inFlight.current.has(id)) return
      // Only a positive server acknowledgement consumes the staged message.
      const update = (sending: boolean, accepted = false) => {
        setBySession((prev) => {
          const list = prev[sessionId]
          if (!list?.some((item) => item.id === id)) return prev
          const next = accepted
            ? list.filter((item) => item.id !== id)
            : list.map((item) => item.id === id ? { ...item, sending } : item)
          return { ...prev, [sessionId]: next }
        })
      }
      inFlight.current.add(id)
      update(true)
      let accepted = false
      try {
        accepted = (await send(entry.text)) === true
      } finally {
        inFlight.current.delete(id)
        update(false, accepted)
      }
    },
    [bySession, readOnly, sessionId],
  )

  const clearSession = useCallback(() => {
    setBySession((prev) => {
      if (!prev[sessionId]) return prev
      const next = { ...prev }
      delete next[sessionId]
      return next
    })
  }, [sessionId])

  return {
    items,
    enqueue,
    updateText,
    remove,
    move,
    promoteToSteer,
    clearSession,
  }
}
