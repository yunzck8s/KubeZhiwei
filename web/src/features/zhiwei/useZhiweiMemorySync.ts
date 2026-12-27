import { useEffect, useLayoutEffect } from 'react'
import type { PromptSuggestionPayload } from '../../api/ai.ts'
import { memoryOperationLabel, type MemorySavedEventPayload } from '../../api/aiMemory.ts'
import { notify } from '../../lib/notify'
import { useGlobalAgentTelemetry } from '../../stores/useGlobalAgentTelemetry.ts'
import { useZhiweiMemoryEvents } from '../../stores/useZhiweiMemoryEvents.ts'
import { useZhiweiPromptSuggestions } from '../../stores/useZhiweiPromptSuggestions.ts'
import { useZhiweiStore } from '../../stores/useZhiweiStore.ts'
import { getUserStorageKey, MEMORY_DISABLED_KEY_PREFIX } from '../../stores/zhiweiStorageModel.ts'

// 用户级 SSE 使用嵌套记忆载荷，回合流（含重放）直接携带条目。先去重，再发出一次提示。
export function receiveMemorySaved(
  data: Partial<MemorySavedEventPayload> & { memory_saved?: MemorySavedEventPayload },
  fallbackSessionId?: string,
  fallbackTurnId?: string | null,
) {
  const payload = data.memory_saved ?? data
  const sessionId = payload.session_id || fallbackSessionId
  const turnId = payload.turn_id || fallbackTurnId
  if (!sessionId || !turnId) {
    useZhiweiMemoryEvents.getState().refreshMemories()
    return
  }
  if (!Array.isArray(payload.items)) return
  const added = useZhiweiMemoryEvents.getState().appendTurnSaved(sessionId, turnId, payload.items)
  if (!added.length) return
  const first = added[0]
  const suffix = added.length > 1 ? ` 等 ${added.length} 条` : ''
  const label = memoryOperationLabel(first)
  notify.info(`${label}${first.title ? '：' + first.title : ''}${suffix}`, {
    id: `memory-saved-${first.id}-${first.revision}`,
    toasterId: window.location.pathname.endsWith('/ai-assistant') ? 'ai' : undefined,
  })
}

// 接收用户级 SSE 推送的回合后提示词建议（兼容嵌套载荷与扁平字段）。
export function receivePromptSuggestion(
  data: Partial<PromptSuggestionPayload> & { prompt_suggestion?: PromptSuggestionPayload },
) {
  const payload = data.prompt_suggestion ?? data
  if (!payload?.session_id || !payload?.turn_id || !payload?.suggestion) return
  useZhiweiPromptSuggestions.getState().setSuggestion(payload)
}

// 订阅与 AppLayout 的全局事件桥同寿命。切换路由仍接收异步提炼结果，切换身份先释放旧回合。
export function useZhiweiMemorySync(userId: string): void {
  useLayoutEffect(() => {
    useZhiweiStore.getState().setCurrentUser(userId)
    useZhiweiMemoryEvents.getState().setCurrentUser(userId)
    useZhiweiPromptSuggestions.getState().setCurrentUser(userId)
    return () => {
      useZhiweiStore.getState().setCurrentUser('')
      useZhiweiMemoryEvents.getState().resetAll()
      useZhiweiPromptSuggestions.getState().resetAll()
    }
  }, [userId])

  useEffect(() => {
    if (!userId) return
    const key = getUserStorageKey(MEMORY_DISABLED_KEY_PREFIX, userId)
    const onStorage = (event: StorageEvent) => {
      if (event.key === key) useZhiweiMemoryEvents.getState().syncDisabledSessions()
    }
    window.addEventListener('storage', onStorage)
    const unsubscribe = useGlobalAgentTelemetry.getState().subscribeEvents((event, data) => {
      if (event === 'memory_saved' && useZhiweiMemoryEvents.getState().userId === userId) {
        receiveMemorySaved(data)
      } else if (
        event === 'prompt_suggestion' &&
        useZhiweiPromptSuggestions.getState().userId === userId
      ) {
        receivePromptSuggestion(data)
      }
    })
    return () => {
      unsubscribe()
      window.removeEventListener('storage', onStorage)
    }
  }, [userId])
}
