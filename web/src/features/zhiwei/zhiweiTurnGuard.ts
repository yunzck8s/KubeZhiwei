// 知微台回合身份、源集群 Fork 授权与历史重载纯函数守卫。
// 保持零 React / DOM 依赖，供 controller、lifecycle 与 node:test 单测共用。
import type { AiSession, TodoItem } from '../../api/ai.ts'
import { isTurnIdRequiredError, isTurnMismatchError } from '../../api/aiHarness.ts'
import type { TodoSource } from '../../stores/zhiweiLifecycleModel.ts'

export { isTurnIdRequiredError, isTurnMismatchError }

export function normalizeTurnId(raw?: string | null): string | null {
  if (typeof raw !== 'string') return null
  const trimmed = raw.trim()
  return trimmed ? trimmed : null
}

export function canSendTurnControl(turnId?: string | null): boolean {
  return normalizeTurnId(turnId) !== null
}

export function isMatchingTurnGeneration(args: {
  activeTurnId?: string | null
  expectedTurnId?: string | null
  activeTurnSeq?: number
  expectedTurnSeq?: number
  hadLocalStream?: boolean
  afterHasLocalStream?: boolean
  afterAwaitingLocalTurnStart?: boolean
  requireTurnSeq?: boolean
}): boolean {
  const expectedId = normalizeTurnId(args.expectedTurnId)
  if (!expectedId) return false
  if (args.afterAwaitingLocalTurnStart) return false
  if (args.expectedTurnSeq === undefined) {
    // 摘要触发的停止操作若发起时无本地运行态，迟到回包严禁清理后续新建的本地回合或订阅。
    if (args.requireTurnSeq || args.hadLocalStream === false) return false
    if (args.afterHasLocalStream) return false
  } else if (
    typeof args.activeTurnSeq === 'number' &&
    args.activeTurnSeq !== args.expectedTurnSeq
  ) {
    return false
  }
  const activeId = normalizeTurnId(args.activeTurnId)
  if (activeId && activeId !== expectedId) return false
  return true
}

export function resolveTargetTurnId(...candidates: Array<string | null | undefined>): string | undefined {
  for (const c of candidates) {
    const norm = normalizeTurnId(c)
    if (norm) return norm
  }
  return undefined
}

export function resolveEffectiveControlTurnId(
  runtime?: {
    activeTurnId?: string | null
    needsTakeover?: boolean
    awaitingAttach?: boolean
    awaitingLocalTurnStart?: boolean
    turnOrigin?: 'local' | 'attached' | null
    lastClosedTurnId?: string | null
    streaming?: boolean
  } | null,
  activeRun?: { turn_id?: string | null } | null,
  explicitTurnId?: string | null,
): string | undefined {
  // 本地发起但尚未收到自身 turn_start 首帧期间，禁止从远端摘要推断或回退控制目标。
  if (
    runtime?.needsTakeover || runtime?.awaitingAttach ||
    runtime?.awaitingLocalTurnStart ||
    (runtime?.turnOrigin === 'local' && !normalizeTurnId(runtime.activeTurnId))
  ) {
    return undefined
  }
  const candidate = resolveTargetTurnId(explicitTurnId, runtime?.activeTurnId, activeRun?.turn_id)
  if (
    candidate &&
    runtime?.lastClosedTurnId &&
    candidate === runtime.lastClosedTurnId &&
    !runtime.streaming
  ) {
    return undefined
  }
  return candidate
}

export function mergeHistoryWithLiveMessages<T extends { role: string; text: string; turnId?: string; streaming?: boolean }>(
  historyMsgs: readonly T[],
  liveMsgs: readonly T[],
): T[] {
  if (liveMsgs.length === 0) return [...historyMsgs]
  if (historyMsgs.length === 0) return [...liveMsgs]
  // Stable turn IDs take precedence. Repeating a question does not identify a turn.
  const sameMsg = (a: T, b: T) => a.role === b.role && (a.turnId && b.turnId
    ? a.turnId === b.turnId : a.text.trim() === b.text.trim())
  const firstLive = liveMsgs[0]
  if (firstLive.turnId) {
    const overlap = historyMsgs.findIndex((m) => m.turnId === firstLive.turnId && m.role === firstLive.role)
    if (overlap >= 0) return [...historyMsgs.slice(0, overlap), ...liveMsgs]
  }
  const lastHist = historyMsgs[historyMsgs.length - 1]
  if (firstLive.role === 'user' && lastHist.role === 'user' && sameMsg(lastHist, firstLive)) {
    return [...historyMsgs.slice(0, -1), ...liveMsgs]
  }
  let common = 0
  while (common < Math.min(historyMsgs.length, liveMsgs.length) && sameMsg(historyMsgs[common], liveMsgs[common])) common++
  if (common === historyMsgs.length) return [...liveMsgs]
  if (common >= 2 && common === historyMsgs.length - 1 &&
    lastHist.role === 'assistant' && liveMsgs[common]?.role === 'assistant' &&
    !isTurnIdConflict(lastHist.turnId, liveMsgs[common]?.turnId)) return [...liveMsgs]
  if (lastHist.streaming && lastHist.role === 'assistant' && historyMsgs.length >= 2 &&
    firstLive.role === 'user' && sameMsg(historyMsgs[historyMsgs.length - 2], firstLive)) {
    return [...historyMsgs.slice(0, -2), ...liveMsgs]
  }
  return [...historyMsgs, ...liveMsgs]
}

export function isTurnIdConflict(
  activeTurnId?: string | null,
  incomingTurnId?: string | null,
): boolean {
  const active = normalizeTurnId(activeTurnId)
  const incoming = normalizeTurnId(incomingTurnId)
  return Boolean(active && incoming && active !== incoming)
}

export function resolveSessionSourceCluster(
  session?: Pick<AiSession, 'source_cluster' | 'context'> | null,
): string {
  const raw = session?.source_cluster || session?.context?.cluster || ''
  return raw.trim()
}

export function canForkSystemSession(args: {
  isSuperAdmin?: boolean
  canAccess?: (
    perms: string | string[],
    ctx?: { cluster?: string; scopeLevel?: 'platform' | 'cluster' | 'namespace' },
  ) => boolean
  session?: Pick<AiSession, 'source_cluster' | 'context'> | null
  fallbackCluster?: string
}): boolean {
  if (args.isSuperAdmin) return true
  const sourceCluster = resolveSessionSourceCluster(args.session)
  const targetCluster = sourceCluster || (args.fallbackCluster ?? '').trim()
  return Boolean(args.canAccess?.('agent.chat', { cluster: targetCluster }))
}

export function extractSessionDetailHistoryError(
  detail: {
    history_error?: unknown
    error?: unknown
    messages?: unknown
  } | null | undefined,
): string {
  if (!detail || typeof detail !== 'object') {
    return '会话历史响应异常，无法解析'
  }
  if (typeof detail.history_error === 'string' && detail.history_error.trim()) {
    return detail.history_error.trim()
  }
  if (typeof detail.error === 'string' && detail.error.trim()) {
    return detail.error.trim()
  }
  if (!Array.isArray(detail.messages)) {
    return '会话历史数据缺失或格式异常，无法解析'
  }
  return ''
}

export function hasProtectedLiveTurn(prev: {
  streaming: boolean
  lastClosedTurnId?: string | null
  messages?: readonly unknown[]
}): boolean {
  return Boolean(prev.streaming || (prev.lastClosedTurnId && (prev.messages?.length ?? 0) > 0))
}

export function stripRejectedOptimisticTurn<T extends { role: string; text?: string; streaming?: boolean }>(
  messages: readonly T[],
  expectedUserText?: string,
): T[] {
  if (messages.length < 2) return [...messages]
  const last = messages[messages.length - 1]
  const prevUser = messages[messages.length - 2]
  if (last.role !== 'assistant' || !last.streaming || prevUser.role !== 'user') {
    return [...messages]
  }
  if (expectedUserText && (prevUser.text ?? '') !== expectedUserText) {
    return [...messages]
  }
  return messages.slice(0, -2)
}

export function mergeReloadedTodos(
  prev: {
    streaming: boolean
    lastClosedTurnId?: string | null
    messages?: readonly unknown[]
    todos: TodoItem[]
    todoSource?: TodoSource | null
    todoTurnId?: string | null
  },
  restored: { todos: TodoItem[]; source: TodoSource | null },
): { todos: TodoItem[]; todoSource: TodoSource | null; todoTurnId: string | null } {
  if (hasProtectedLiveTurn(prev)) {
    return {
      todos: prev.todos,
      todoSource: prev.todoSource ?? null,
      todoTurnId: prev.todoTurnId ?? null,
    }
  }
  return {
    todos: restored.todos,
    todoSource: restored.source,
    todoTurnId: null,
  }
}

export function computeHistoricalDeliverablesUpdate<T extends { role: string }>(
  messages: readonly T[],
  existingMap: Record<number, string[]>,
  changed: readonly string[],
): Record<number, string[]> | null {
  if (changed.length === 0) return null
  let lastIdx = -1
  for (let i = messages.length - 1; i >= 0; i--) {
    if (messages[i].role === 'assistant') {
      lastIdx = i
      break
    }
  }
  if (lastIdx < 0) return null
  const existing = existingMap[lastIdx] ?? []
  const merged = [...new Set([...existing, ...changed])]
  if (merged.length === existing.length && merged.every((p, idx) => p === existing[idx])) {
    return null
  }
  return { ...existingMap, [lastIdx]: merged }
}
