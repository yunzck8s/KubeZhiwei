// 用户维度 localStorage 存储与粘性模型偏好序列化纯模型（从 useZhiweiStore.ts 拆分以满足单文件行数上限）。
import type { Effort } from '../api/ai.ts'
import { isValidEffort } from './zhiweiLifecycleModel.ts'

export const STICKY_MODEL_KEY_PREFIX = 'kubea_zhiwei_sticky_model'
export const PINNED_SESSIONS_KEY_PREFIX = 'kubea_zhiwei_pinned_sessions'
export const SIDEBAR_COLLAPSED_KEY_PREFIX = 'kubea_zhiwei_sidebar_collapsed'
export const MEMORY_DISABLED_KEY_PREFIX = 'kubea_zhiwei_memory_disabled'

export const DEFAULT_EFFORT: Effort = 'medium'

export interface StorageLike {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem?(key: string): void
}

export interface PinnedModelRef {
  provider_id: string
  model_id: string
  effort: Effort
}

export interface PinnedSubagentRef {
  enabled: boolean
  provider_id: string
  model_id: string
  effort: Effort
}

export interface StickyModelPref {
  main: PinnedModelRef | null
  subagent: PinnedSubagentRef
}

export function defaultStickyModelPref(): StickyModelPref {
  return {
    main: null,
    subagent: { enabled: true, provider_id: '', model_id: '', effort: DEFAULT_EFFORT },
  }
}

export function normalizeStorageUserId(userId: string): string {
  return userId.trim() || 'anonymous'
}

export function getUserStorageKey(prefix: string, userId: string): string {
  return `${prefix}:${normalizeStorageUserId(userId)}`
}

export function defaultStorage(): StorageLike | null {
  try {
    return typeof localStorage !== 'undefined' ? localStorage : null
  } catch {
    return null
  }
}

function normalizeModelRef(raw: unknown): PinnedModelRef | null {
  if (!raw || typeof raw !== 'object') return null
  const r = raw as Record<string, unknown>
  const provider_id = typeof r.provider_id === 'string' ? r.provider_id.trim() : ''
  const model_id = typeof r.model_id === 'string' ? r.model_id.trim() : ''
  if (!provider_id || !model_id) return null
  return { provider_id, model_id, effort: isValidEffort(r.effort) ? r.effort : DEFAULT_EFFORT }
}

function normalizeSubagentRef(raw: unknown): PinnedSubagentRef {
  if (!raw || typeof raw !== 'object') return defaultStickyModelPref().subagent
  const r = raw as Record<string, unknown>
  return {
    enabled: typeof r.enabled === 'boolean' ? r.enabled : true,
    provider_id: typeof r.provider_id === 'string' ? r.provider_id.trim() : '',
    model_id: typeof r.model_id === 'string' ? r.model_id.trim() : '',
    effort: isValidEffort(r.effort) ? r.effort : DEFAULT_EFFORT,
  }
}

function readUserStorage<T>(
  prefix: string,
  userId: string,
  parse: (raw: string) => T,
  fallback: T,
  storage: StorageLike | null = defaultStorage(),
): T {
  if (!storage) return fallback
  try {
    const raw = storage.getItem(getUserStorageKey(prefix, userId))
    return raw ? parse(raw) : fallback
  } catch {
    return fallback
  }
}

function writeUserStorage(
  prefix: string,
  userId: string,
  value: string,
  storage: StorageLike | null = defaultStorage(),
): void {
  if (!storage) return
  try {
    storage.setItem(getUserStorageKey(prefix, userId), value)
  } catch {
    // ignore storage quota errors
  }
}

export function loadStickyModelPref(
  userId: string,
  storage: StorageLike | null = defaultStorage(),
): StickyModelPref {
  return readUserStorage(
    STICKY_MODEL_KEY_PREFIX,
    userId,
    (raw) => {
      const parsed = JSON.parse(raw) as Record<string, unknown>
      return {
        main: normalizeModelRef(parsed.main),
        subagent: normalizeSubagentRef(parsed.subagent),
      }
    },
    defaultStickyModelPref(),
    storage,
  )
}

export function saveStickyModelPref(
  userId: string,
  pref: StickyModelPref,
  storage: StorageLike | null = defaultStorage(),
): void {
  writeUserStorage(STICKY_MODEL_KEY_PREFIX, userId, JSON.stringify(pref), storage)
}

// 仅持久化用户已停用记忆的正式会话 ID。消息、记忆内容及临时草稿开关不落浏览器存储。
export function loadDisabledMemorySessions(userId: string): Record<string, boolean> {
  if (!userId) return {}
  return readUserStorage(MEMORY_DISABLED_KEY_PREFIX, userId, (raw) => {
    const ids: unknown = JSON.parse(raw)
    return Array.isArray(ids)
      ? Object.fromEntries(ids.filter((id) => typeof id === 'string' && id && id !== '__new__').map((id) => [id, true]))
      : {}
  }, {})
}

export function saveDisabledMemorySessions(userId: string, sessions: Record<string, boolean>) {
  if (!userId) return
  const ids = Object.keys(sessions).filter((id) => id !== '__new__' && sessions[id])
  writeUserStorage(MEMORY_DISABLED_KEY_PREFIX, userId, JSON.stringify(ids))
}

export function loadPinnedSessionIds(
  userId: string,
  storage: StorageLike | null = defaultStorage(),
): string[] {
  return readUserStorage(
    PINNED_SESSIONS_KEY_PREFIX,
    userId,
    (raw) => {
      const parsed = JSON.parse(raw)
      return Array.isArray(parsed) ? parsed.filter((x): x is string => typeof x === 'string') : []
    },
    [],
    storage,
  )
}

export function savePinnedSessionIds(
  userId: string,
  ids: string[],
  storage: StorageLike | null = defaultStorage(),
): void {
  writeUserStorage(PINNED_SESSIONS_KEY_PREFIX, userId, JSON.stringify(ids), storage)
}

export function loadZhiweiSidebarCollapsed(
  userId: string,
  storage: StorageLike | null = defaultStorage(),
): boolean {
  return readUserStorage(
    SIDEBAR_COLLAPSED_KEY_PREFIX,
    userId,
    (raw) => raw === 'true',
    false,
    storage,
  )
}

export function saveZhiweiSidebarCollapsed(
  userId: string,
  collapsed: boolean,
  storage: StorageLike | null = defaultStorage(),
): void {
  writeUserStorage(SIDEBAR_COLLAPSED_KEY_PREFIX, userId, String(collapsed), storage)
}
