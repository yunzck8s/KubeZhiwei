import type {
  AgentRunSummary,
  AiSession,
  ChatEventData,
  ChatUsage,
  Effort,
  QuotaCurrency,
  QuotaMode,
  PromptSuggestionPayload,
  RunningTurn,
  SubagentTaskUsage,
  TodoItem,
  UserAiPreferences,
} from '../api/ai.ts'
import type {
  QuotaAlertState,
  SessionRuntimeState,
  StickyModelPref,
  ZhiweiCoreState,
  ZhiweiChatMessage,
} from './useZhiweiStore.ts'

export function isValidEffort(v: unknown): v is Effort {
  return v === 'low' || v === 'medium' || v === 'high' || v === 'max'
}

export interface SubagentFallbackState {
  reason: string
  from_model?: string
  to_model?: string
  provider_id?: string
  timestamp: number
}

export interface SubagentLiveItem {
  id: string
  task_id?: string
  tool_use_id?: string | null
  subagent_type?: string | null
  name: string
  status: 'running' | 'done' | 'error'
  raw_status?: 'running' | 'completed' | 'failed' | 'stopped' | 'done' | 'error' | 'unknown'
  /** 刷新或打开历史后从持久化的 Agent/Task 调用重建，只有名称与最终状态。 */
  restored?: boolean
  model?: string
  model_label?: string | null
  provider_id?: string
  description?: string
  last_tool_name?: string | null
  recentTools?: Array<{ name: string; at: number }>
  step?: number
  summary?: string
  usage?: SubagentTaskUsage | null
  elapsed_ms?: number
  startedAt: number
  endedAt?: number
  fallbackReason?: string
  fallbackFromModel?: string
  fallbackToModel?: string
}

export type TodoSource = 'todo_write' | 'legacy_task'

export function resolveTodoSource(raw?: string | null): TodoSource | null {
  if (raw === 'todo_write' || raw === 'legacy_task') return raw
  return null
}

/** 回合终态时结算任务列表：显式 todo_write 快照原样保留；旧版 TaskCreate/TaskUpdate 保持原有收口与回退逻辑。 */
export function settleTodosOnTurnEnd(
  todos: TodoItem[],
  todoSource: TodoSource | null | undefined,
  outcome: 'done' | 'stopped' | 'error',
  turnHasDenial = false,
): TodoItem[] {
  if (todoSource === 'todo_write') return todos
  if (outcome === 'done' && !turnHasDenial) {
    return todos.map((t) => ({ ...t, status: 'completed' as const }))
  }
  return todos.map((t) => (t.status === 'in_progress' ? { ...t, status: 'pending' as const } : t))
}

export interface RoleUsageMetrics {
  steps: number
  priced_steps?: number
  free_steps?: number
  unpriced_steps?: number
  write_failed_steps?: number
  input_tokens: number
  output_tokens: number
  cache_read_tokens: number
  cache_write_tokens: number
  costs_by_currency: Record<string, number>
}

export interface TurnUsageBreakdown {
  main: RoleUsageMetrics
  subagent: RoleUsageMetrics
}

export function emptyRoleUsage(): RoleUsageMetrics {
  return {
    steps: 0,
    priced_steps: 0,
    free_steps: 0,
    unpriced_steps: 0,
    write_failed_steps: 0,
    input_tokens: 0,
    output_tokens: 0,
    cache_read_tokens: 0,
    cache_write_tokens: 0,
    costs_by_currency: {},
  }
}

function accumulateRoleUsage(prev: RoleUsageMetrics, data: ChatEventData): RoleUsageMetrics {
  const stepInc = typeof data.step_count === 'number' && data.step_count > 0 ? data.step_count : 1
  if (data.write_failed === true) {
    return {
      ...prev,
      steps: prev.steps + stepInc,
      write_failed_steps: (prev.write_failed_steps ?? 0) + stepInc,
      input_tokens: prev.input_tokens + (data.input_tokens ?? 0),
      output_tokens: prev.output_tokens + (data.output_tokens ?? 0),
      cache_read_tokens: prev.cache_read_tokens + (data.cache_read_input_tokens ?? 0),
      cache_write_tokens: prev.cache_write_tokens + (data.cache_creation_input_tokens ?? 0),
    }
  }
  if (data.recorded === false) return prev
  const nextCosts = { ...prev.costs_by_currency }
  const hasCostAmt = typeof data.cost_amount === 'number' && Number.isFinite(data.cost_amount)
  let pricedInc = 0
  let freeInc = 0
  let unpricedInc = 0
  if (data.priced === false) {
    unpricedInc = stepInc
  } else if (hasCostAmt) {
    const currency = (data.cost_currency || 'USD').trim().toUpperCase() || 'USD'
    nextCosts[currency] = (nextCosts[currency] ?? 0) + data.cost_amount!
    if (data.cost_amount === 0) freeInc = stepInc
    else pricedInc = stepInc
  } else {
    unpricedInc = stepInc
  }
  return {
    steps: prev.steps + stepInc,
    priced_steps: (prev.priced_steps ?? 0) + pricedInc,
    free_steps: (prev.free_steps ?? 0) + freeInc,
    unpriced_steps: (prev.unpriced_steps ?? 0) + unpricedInc,
    write_failed_steps: prev.write_failed_steps ?? 0,
    input_tokens: prev.input_tokens + (data.input_tokens ?? 0),
    output_tokens: prev.output_tokens + (data.output_tokens ?? 0),
    cache_read_tokens: prev.cache_read_tokens + (data.cache_read_input_tokens ?? 0),
    cache_write_tokens: prev.cache_write_tokens + (data.cache_creation_input_tokens ?? 0),
    costs_by_currency: nextCosts,
  }
}

export function upsertSubagentItem(
  subagents: Record<string, SubagentLiveItem>,
  event: 'subagent_start' | 'subagent_progress' | 'subagent_done',
  data: ChatEventData,
  ts: number,
): Record<string, SubagentLiveItem> {
  const sid = data.task_id || data.subagent_id || data.id || (event === 'subagent_start' ? `sub-${ts}` : '')
  if (!sid) return subagents
  const prev = subagents[sid]
  if (event === 'subagent_progress' && prev && prev.status !== 'running') return subagents
  const rawSt = (data.status || data.subagent_status) as SubagentLiveItem['raw_status'] | undefined
  const isDone =
    event === 'subagent_done' ||
    rawSt === 'completed' ||
    rawSt === 'failed' ||
    rawSt === 'stopped' ||
    rawSt === 'done' ||
    rawSt === 'error'
  const isErr =
    Boolean(data.is_error) ||
    rawSt === 'failed' ||
    rawSt === 'stopped' ||
    rawSt === 'error'
  const status: SubagentLiveItem['status'] = isDone ? (isErr ? 'error' : 'done') : 'running'
  const rawUsage = data.usage as Partial<SubagentTaskUsage> | undefined
  const parsedUsage: SubagentTaskUsage | null | undefined =
    rawUsage &&
    (typeof rawUsage.total_tokens === 'number' ||
      typeof rawUsage.tool_uses === 'number' ||
      typeof rawUsage.duration_ms === 'number')
      ? {
          total_tokens: rawUsage.total_tokens ?? prev?.usage?.total_tokens ?? 0,
          tool_uses: rawUsage.tool_uses ?? prev?.usage?.tool_uses ?? 0,
          duration_ms: rawUsage.duration_ms ?? prev?.usage?.duration_ms ?? 0,
        }
      : prev?.usage
  const resolvedModel = data.model_label || data.subagent_model || data.model || prev?.model
  const resolvedElapsed = isDone
    ? (data.elapsed_ms ?? parsedUsage?.duration_ms ?? prev?.elapsed_ms)
    : (parsedUsage?.duration_ms ?? prev?.elapsed_ms)
  const nextLastTool = data.last_tool_name !== undefined ? data.last_tool_name : prev?.last_tool_name
  const prevRecent = prev?.recentTools ?? []
  let nextRecent = prevRecent
  if (typeof data.last_tool_name === 'string' && data.last_tool_name.trim()) {
    const trimmedTool = data.last_tool_name.trim()
    const lastEntry = prevRecent[prevRecent.length - 1]
    if (!lastEntry || lastEntry.name !== trimmedTool) {
      nextRecent = [...prevRecent, { name: trimmedTool, at: ts }].slice(-12)
    }
  }
  return {
    ...subagents,
    [sid]: {
      id: sid,
      task_id: data.task_id || prev?.task_id || sid,
      tool_use_id: data.tool_use_id !== undefined ? data.tool_use_id : prev?.tool_use_id,
      subagent_type: data.subagent_type !== undefined ? data.subagent_type : prev?.subagent_type,
      name: data.subagent_name || data.subagent_type || prev?.name || '子代理',
      status,
      raw_status: rawSt ?? (isDone ? (isErr ? 'failed' : 'completed') : 'running'),
      model: resolvedModel || undefined,
      model_label: data.model_label !== undefined ? data.model_label : prev?.model_label,
      provider_id: data.subagent_provider_id || data.provider_id || prev?.provider_id,
      description: data.description || prev?.description,
      last_tool_name: nextLastTool,
      recentTools: nextRecent.length > 0 ? nextRecent : undefined,
      step: data.step ?? parsedUsage?.tool_uses ?? prev?.step ?? (event === 'subagent_start' ? 0 : undefined),
      summary: data.summary ?? prev?.summary ?? data.description ?? data.text ?? undefined,
      usage: parsedUsage ?? null,
      elapsed_ms: resolvedElapsed,
      startedAt: prev?.startedAt ?? ts,
      endedAt: isDone ? (prev?.endedAt ?? ts) : prev?.endedAt,
      fallbackReason: prev?.fallbackReason,
      fallbackFromModel: prev?.fallbackFromModel,
      fallbackToModel: prev?.fallbackToModel,
    },
  }
}

export function applySessionLifecycleEventPure(
  state: ZhiweiCoreState,
  sessionId: string,
  event: string,
  data: ChatEventData,
  ts: number,
  createEmptyRuntime: (id: string, opts?: { modelLocked?: boolean; now?: number }) => SessionRuntimeState,
  newSessionId: string,
  opts?: { locallyStarted?: boolean },
): ZhiweiCoreState {
  const cur =
    state.sessionsById[sessionId] ??
    createEmptyRuntime(sessionId, { modelLocked: sessionId !== newSessionId, now: ts })
  let next = cur

  const normTurnId = (raw?: string | null): string | null =>
    typeof raw === 'string' && raw.trim() ? raw.trim() : null
  const incomingTurnId = normTurnId(data.turn_id)

  if (event === 'turn_start') {
    next = {
      ...next,
      streaming: true,
      maxTurnsPaused: null,
      quotaAlert: null,
      subagentFallback: null,
      subagents: {},
      steerQueue: [],
      followUpQueue: [],
      activeTurnId: incomingTurnId,
      todoTurnId: incomingTurnId,
      awaitingLocalTurnStart: false,
      turnOrigin: opts?.locallyStarted ? 'local' : 'attached',
      awaitingAttach: false,
      usageBreakdown: { main: emptyRoleUsage(), subagent: emptyRoleUsage() },
      seenUsageLedgerIds: {},
      ...(opts?.locallyStarted
        ? {}
        : {
            todos: [],
            todoSource: null,
            turnSeq: next.turnSeq + 1,
            turnBaselineFiles: null,
            turnWritePaths: [],
          }),
    }
  } else if (event === 'model_binding_committed' && data.session_id === sessionId && data.provider_id && data.model) {
    const subagentProvider = data.subagent_provider_id
    const subagentModel = data.subagent_model_id
    const subagent = next.pinnedSubagent
    next = {
      ...next,
      modelLocked: true,
      modelBindingCommittedAt: ts,
      pinnedModel: {
        provider_id: data.provider_id,
        model_id: data.model,
        effort: isValidEffort(data.effort) ? data.effort : next.pinnedModel?.effort ?? 'medium',
      },
      pinnedSubagent: {
        enabled: data.subagent_enabled ?? subagent.enabled,
        provider_id: subagentProvider ?? subagent.provider_id,
        model_id: subagentModel ?? subagent.model_id,
        effort: isValidEffort(data.subagent_effort) ? data.subagent_effort : subagent.effort,
      },
    }
  } else if (event === 'todo_update' && Array.isArray(data.todos)) {
    const authoritativeTurnId = next.activeTurnId ?? next.todoTurnId ?? null
    if (authoritativeTurnId && incomingTurnId && incomingTurnId !== authoritativeTurnId) {
      return state
    }
    const nextSource = resolveTodoSource(data.source)
    next = {
      ...next,
      todos: data.todos,
      todoSource: nextSource ?? next.todoSource ?? null,
      todoTurnId: incomingTurnId ?? next.activeTurnId ?? next.todoTurnId ?? null,
    }
  } else if (event === 'queue_update') {
    const steering = Array.isArray(data.steering)
      ? data.steering.filter((s): s is string => typeof s === 'string')
      : []
    const followUp = Array.isArray(data.follow_up)
      ? data.follow_up.filter((s): s is string => typeof s === 'string')
      : []
    next = { ...next, steerQueue: steering, followUpQueue: followUp }
  } else if (
    event === 'subagent_start' ||
    event === 'subagent_progress' ||
    event === 'subagent_done'
  ) {
    next = { ...next, subagents: upsertSubagentItem(next.subagents, event, data, ts) }
  } else if (event === 'subagent_fallback') {
    const toModel = data.to_model || data.subagent_model || data.model_label || data.model || ''
    const fromModel = data.from_model || ''
    const providerId = data.subagent_provider || data.subagent_provider_id || data.provider_id || ''
    const reason =
      data.reason ||
      data.message ||
      (toModel ? `子代理模型不可用，已自动回退为主模型 ${toModel}` : '子代理模型不可用，已自动回退为主模型')
    const fallbackState: SubagentFallbackState = {
      reason,
      from_model: fromModel || undefined,
      to_model: toModel || undefined,
      provider_id: providerId || undefined,
      timestamp: ts,
    }
    const targetSubId = data.task_id || data.subagent_id || data.id || ''
    let nextSubagents = next.subagents
    const entries = Object.entries(next.subagents)
    if (entries.length > 0) {
      const hasRunning = entries.some(([, item]) => item.status === 'running')
      nextSubagents = {}
      for (const [k, item] of entries) {
        const shouldPatch = targetSubId ? k === targetSubId : hasRunning ? item.status === 'running' : true
        nextSubagents[k] = shouldPatch
          ? {
              ...item,
              model: toModel || item.model,
              model_label: toModel ? toModel : item.model_label,
              provider_id: providerId || item.provider_id,
              fallbackReason: reason,
              fallbackFromModel: fromModel || item.fallbackFromModel,
              fallbackToModel: toModel || item.fallbackToModel,
            }
          : item
      }
    }
    next = { ...next, subagentFallback: fallbackState, subagents: nextSubagents }
  } else if (event === 'step_usage') {
    if (data.recorded === false && data.write_failed !== true) return state
    if (next.activeTurnId && incomingTurnId && incomingTurnId !== next.activeTurnId) return state
    const ledgerId = typeof data.ledger_id === 'string' ? data.ledger_id.trim() : ''
    const seenIds = next.seenUsageLedgerIds ?? {}
    if (ledgerId && seenIds[ledgerId]) return state
    const curBreakdown = next.usageBreakdown ?? { main: emptyRoleUsage(), subagent: emptyRoleUsage() }
    const isSubagent = data.role_kind === 'subagent' || Boolean(data.parent_id)
    next = {
      ...next,
      seenUsageLedgerIds: ledgerId ? { ...seenIds, [ledgerId]: true } : next.seenUsageLedgerIds,
      usageBreakdown: isSubagent
        ? { ...curBreakdown, subagent: accumulateRoleUsage(curBreakdown.subagent, data) }
        : { ...curBreakdown, main: accumulateRoleUsage(curBreakdown.main, data) },
    }
  } else if (event === 'max_turns_paused') {
    if (next.activeTurnId && incomingTurnId && incomingTurnId !== next.activeTurnId) return state
    next = {
      ...next,
      streaming: false,
      abortFn: null,
      activeTurnId: null,
      awaitingLocalTurnStart: false,
      turnOrigin: null,
      lastClosedTurnId: incomingTurnId ?? next.activeTurnId ?? next.lastClosedTurnId ?? null,
      maxTurnsPaused: {
        paused: true,
        max_turns: data.max_turns,
        current_turns: data.current_turns ?? data.num_turns,
        can_resume: data.can_resume ?? true,
        message: data.message,
      },
    }
  } else if (event === 'quota_exhausted') {
    if (next.activeTurnId && incomingTurnId && incomingTurnId !== next.activeTurnId) return state
    const alert: QuotaAlertState = {
      code: data.code || 'quota_exhausted',
      message: data.message || '当前模型配额已用尽',
      quota_mode: data.quota_mode,
      currency: data.currency,
      quota_limit: data.quota_limit,
      quota_used: data.quota_used,
      quota_scope: data.quota_scope,
      reset_at: data.reset_at,
      timestamp: ts,
    }
    next = {
      ...next,
      streaming: false,
      abortFn: null,
      activeTurnId: null,
      awaitingLocalTurnStart: false,
      turnOrigin: null,
      lastClosedTurnId: incomingTurnId ?? next.activeTurnId ?? next.lastClosedTurnId ?? null,
      quotaAlert: alert,
    }
  } else if (event === 'experience_proposed' && data.experience) {
    if (!next.proposedExperiences.some((e) => e.id === data.experience?.id)) {
      next = { ...next, proposedExperiences: [...next.proposedExperiences, data.experience] }
    }
  } else if (event === 'done' || event === 'stopped') {
    if (next.activeTurnId && incomingTurnId && incomingTurnId !== next.activeTurnId) return state
    next = {
      ...next,
      streaming: false,
      abortFn: null,
      activeTurnId: null,
      awaitingLocalTurnStart: false,
      turnOrigin: null,
      lastClosedTurnId: incomingTurnId ?? next.activeTurnId ?? next.lastClosedTurnId ?? null,
      steerQueue: [],
      followUpQueue: [],
      liveWrite: next.liveWrite ? { ...next.liveWrite, streaming: false } : null,
    }
  } else if (event === 'error') {
    if (next.activeTurnId && incomingTurnId && incomingTurnId !== next.activeTurnId) return state
    next = {
      ...next,
      streaming: false,
      abortFn: null,
      activeTurnId: null,
      awaitingLocalTurnStart: false,
      turnOrigin: null,
      lastClosedTurnId: incomingTurnId ?? next.activeTurnId ?? next.lastClosedTurnId ?? null,
      steerQueue: [],
      followUpQueue: [],
    }
  }

  // 主轮中断可先于 SDK 的子任务结束通知，冻结仍在计时的任务。
  if (['stopped', 'error', 'quota_exhausted', 'max_turns_paused'].includes(event)) {
    const subagents = { ...next.subagents }
    for (const [id, item] of Object.entries(subagents)) {
      if (item.status !== 'running') continue
      subagents[id] = {
        ...item,
        status: 'error',
        raw_status: event === 'error' ? 'failed' : 'stopped',
        endedAt: ts,
        elapsed_ms: Math.max(0, ts - item.startedAt),
      }
    }
    next = { ...next, subagents }
  }

  if (next === cur && state.sessionsById[sessionId]) {
    return event === 'turn_start' && state.globalQuotaAlert ? { ...state, globalQuotaAlert: null } : state
  }
  if (!next.streaming && (next.awaitingAttach || next.retryCount)) next = { ...next, awaitingAttach: false, retryCount: 0 }
  return {
    ...state,
    ...(event === 'turn_start' ? { globalQuotaAlert: null } : {}),
    sessionsById: { ...state.sessionsById, [sessionId]: next },
  }
}

export type GlobalAgentEventPayload = {
  runs?: AgentRunSummary[]
  run?: AgentRunSummary
  quota_alert?: unknown
  session_id?: string
  turn_id?: string
  total_cost_usd?: number
  cost_usd?: number
  cost_version?: number
  cost_status?: string
  cost_incomplete?: boolean
  unpriced_steps?: number
  write_failed_steps?: number
  costs_by_currency?: Record<string, number>
  usage?: ChatUsage
  /** 会话详情 turn_costs：done 事件的回合耗时 */
  duration_ms?: number
  /** 会话详情 turn_costs：按回合账本还原的主/子代理用量，与直播 step_usage 累计同口径 */
  usage_breakdown?: TurnUsageBreakdown
  prompt_suggestion?: PromptSuggestionPayload
} & Omit<Partial<AgentRunSummary>, 'status'> &
  Partial<QuotaAlertState> & {
    status?: string
    reason?: string
    limit?: number
    used?: number
    pool_exhausted?: boolean
  }

export function isPlaceholderSession(session?: AiSession | null): boolean {
  return Boolean(session?._placeholder)
}

export function upsertSessionMetaState(
  state: Pick<ZhiweiCoreState, 'sessionMetaById' | 'sessionMetaVerifiedById'>,
  sessions: AiSession | ReadonlyArray<AiSession>,
  opts?: { verified?: boolean; authoritative?: boolean },
): { sessionMetaById: Record<string, AiSession>; sessionMetaVerifiedById: Record<string, boolean> } | null {
  const list = Array.isArray(sessions) ? sessions : [sessions]
  const verifiedFlag = opts?.verified !== false
  let nextMeta: Record<string, AiSession> | null = null
  let nextVerified: Record<string, boolean> | null = null
  for (const s of list) {
    if (!s?.id || isPlaceholderSession(s)) continue
    const alreadyVerified = Boolean(state.sessionMetaVerifiedById[s.id])
    const existing = state.sessionMetaById[s.id]
    if (!verifiedFlag && alreadyVerified) continue
    // 保护已核验的非空 sdk_session_id，避免部分字段列表项或慢响应将其降级为空绑定。
    if (
      alreadyVerified &&
      !opts?.authoritative &&
      existing?.sdk_session_id?.trim() &&
      !s.sdk_session_id?.trim()
    ) {
      continue
    }
    const metaChanged = existing !== s
    const verChanged = verifiedFlag && !alreadyVerified
    if (!metaChanged && !verChanged) continue
    if (metaChanged) {
      if (!nextMeta) nextMeta = { ...state.sessionMetaById }
      nextMeta[s.id] = s
    }
    if (verChanged) {
      if (!nextVerified) nextVerified = { ...state.sessionMetaVerifiedById }
      nextVerified[s.id] = true
    }
  }
  if (!nextMeta && !nextVerified) return null
  return {
    sessionMetaById: nextMeta ?? state.sessionMetaById,
    sessionMetaVerifiedById: nextVerified ?? state.sessionMetaVerifiedById,
  }
}

export function removeSessionMetaState(
  state: Pick<ZhiweiCoreState, 'sessionMetaById' | 'sessionMetaVerifiedById'>,
  sessionId: string,
): { sessionMetaById: Record<string, AiSession>; sessionMetaVerifiedById: Record<string, boolean> } | null {
  if (!(sessionId in state.sessionMetaById) && !(sessionId in state.sessionMetaVerifiedById)) return null
  const nextMeta = { ...state.sessionMetaById }
  const nextVerified = { ...state.sessionMetaVerifiedById }
  delete nextMeta[sessionId]
  delete nextVerified[sessionId]
  return { sessionMetaById: nextMeta, sessionMetaVerifiedById: nextVerified }
}

type CostData = Pick<GlobalAgentEventPayload, 'total_cost_usd' | 'cost_usd' | 'cost_version' | 'cost_incomplete' |
  'cost_status' | 'unpriced_steps' | 'write_failed_steps' | 'costs_by_currency' | 'usage' | 'duration_ms'>

function incomplete(data: CostData) {
  return data.cost_incomplete ?? (data.cost_status === 'incomplete' || data.cost_status === 'write_failed')
}

export function applyCostSnapshot(m: ZhiweiChatMessage, data: CostData, reconciled = true): ZhiweiChatMessage {
  const version = data.cost_version ?? 0
  if (version < (m.costVersion ?? 0) ||
    (version === (m.costVersion ?? 0) && m.reconciled && (!reconciled || (!m.costIncomplete && incomplete(data))))) return m
  const cost = data.total_cost_usd ?? data.cost_usd
  if (cost == null && !data.cost_status && data.cost_incomplete === undefined && !data.usage) return m
  return {
    ...m, costVersion: version, reconciled, costIncomplete: incomplete(data),
    ...(typeof cost === 'number' && Number.isFinite(cost) ? { costUSD: cost } : {}),
    ...(data.cost_status ? { costStatus: data.cost_status } : {}),
    ...(data.unpriced_steps !== undefined ? { unpricedSteps: data.unpriced_steps } : {}),
    ...(data.write_failed_steps !== undefined ? { writeFailedSteps: data.write_failed_steps } : {}),
    ...(data.costs_by_currency ? { costsByCurrency: { ...data.costs_by_currency } } : {}),
    ...(data.usage ? { usage: data.usage } : {}),
    // 直播耗时来自 done 事件；刷新后只能从持久化的回合耗时补上，已有值不覆盖。
    ...(!m.durationMs && typeof data.duration_ms === 'number' && data.duration_ms > 0 ? { durationMs: data.duration_ms } : {}),
  }
}

export function restoreTurnCosts(messages: ZhiweiChatMessage[], snapshots: GlobalAgentEventPayload[] = []) {
  const latest = new Map<string, number>()
  messages.forEach((m, i) => { if (m.turnId && m.role === 'assistant') latest.set(m.turnId, i) })
  const result = [...messages]
  for (const data of snapshots) {
    const idx = latest.get(data.turn_id ?? '')
    if (idx !== undefined) result[idx] = applyCostSnapshot(result[idx], data)
  }
  return result
}

/** 刷新后用最近一轮的回合账本还原主/子代理用量；页脚只对最后一条助手消息使用它，与直播 step_usage 累计同口径。 */
export function restoreLatestUsageBreakdown(
  messages: ZhiweiChatMessage[],
  snapshots: GlobalAgentEventPayload[] = [],
): TurnUsageBreakdown | undefined {
  const turnId = messages.findLast((m) => m.role === 'assistant')?.turnId
  const snap = turnId ? snapshots.find((s) => s.turn_id === turnId && s.usage_breakdown) : undefined
  if (!snap?.usage_breakdown) return undefined
  const role = (r?: Partial<RoleUsageMetrics>): RoleUsageMetrics => ({
    ...emptyRoleUsage(), ...r, costs_by_currency: { ...r?.costs_by_currency },
  })
  return { main: role(snap.usage_breakdown.main), subagent: role(snap.usage_breakdown.subagent) }
}

export function reconcileTurnCostInSession(state: ZhiweiCoreState, data: GlobalAgentEventPayload): ZhiweiCoreState {
  const sessionId = data.session_id?.trim()
  const turnId = normRunTurnId(data.turn_id)
  if (!sessionId || !turnId) return state
  const cur = state.sessionsById[sessionId]
  if (!cur) return state
  const old = cur.reconciledCosts?.[turnId]
  if (old && ((old.cost_version ?? 0) > (data.cost_version ?? 0) ||
    ((old.cost_version ?? 0) === (data.cost_version ?? 0) && !incomplete(old) && incomplete(data)))) return state
  const recent = Object.entries(cur.reconciledCosts ?? {}).filter(([key]) => key !== turnId).slice(-63)
  const reconciledCosts = { ...Object.fromEntries(recent), [turnId]: data }
  const messages = restoreTurnCosts(cur.messages, [data])
  return { ...state, sessionsById: { ...state.sessionsById, [sessionId]: { ...cur, messages, reconciledCosts } } }
}

function normRunTurnId(raw?: string | null): string | null {
  return typeof raw === 'string' && raw.trim() ? raw.trim() : null
}

export function applyGlobalAgentEventState(
  activeRuns: Record<string, AgentRunSummary>,
  event: string,
  data: GlobalAgentEventPayload,
): Record<string, AgentRunSummary> {
  if (event === 'snapshot' || event === 'runs_snapshot' || event === 'running_turns') {
    const next: Record<string, AgentRunSummary> = {}
    for (const r of Array.isArray(data.runs) ? data.runs : []) {
      if (r.session_id) next[r.session_id] = r
    }
    return next
  }
  const run = data.run ?? (data.session_id ? (data as AgentRunSummary) : undefined)
  if (!run?.session_id) return activeRuns
  const existing = activeRuns[run.session_id]
  const existingTurnId = normRunTurnId(existing?.turn_id)
  const incomingTurnId = normRunTurnId(run.turn_id)
  if (event === 'run_done' || event === 'run_finished' || run.status === 'done' || run.status === 'error') {
    if (!existing) return activeRuns
    if (existingTurnId && incomingTurnId !== existingTurnId) return activeRuns
    const next = { ...activeRuns }
    delete next[run.session_id]
    return next
  }
  if (
    event === 'run_started' ||
    event === 'run_updated' ||
    event === 'confirm_requested' ||
    event === 'confirm_resolved'
  ) {
    if (
      event !== 'run_started' &&
      existingTurnId &&
      incomingTurnId &&
      existingTurnId !== incomingTurnId
    ) {
      return activeRuns
    }
    const merged: AgentRunSummary = {
      ...existing,
      ...run,
      ...(incomingTurnId ? { turn_id: incomingTurnId } : existingTurnId && event !== 'run_started' ? { turn_id: existingTurnId } : {}),
    }
    return { ...activeRuns, [run.session_id]: merged }
  }
  return activeRuns
}

export function syncActiveRunsTurnIdsToSessions(
  sessionsById: Record<string, SessionRuntimeState>,
  activeRuns: Record<string, AgentRunSummary>,
): Record<string, SessionRuntimeState> {
  let nextSessions: Record<string, SessionRuntimeState> | null = null
  for (const [sid, run] of Object.entries(activeRuns)) {
    const rt = sessionsById[sid]
    const runTurnId = normRunTurnId(run.turn_id)
    if (!rt || !runTurnId) continue
    if (rt.needsTakeover || rt.awaitingAttach || rt.awaitingLocalTurnStart || (rt.turnOrigin === 'local' && !rt.activeTurnId)) continue
    if (rt.lastClosedTurnId && runTurnId === rt.lastClosedTurnId) continue
    if (!rt.activeTurnId) {
      if (!nextSessions) nextSessions = { ...sessionsById }
      nextSessions[sid] = { ...rt, activeTurnId: runTurnId }
    }
  }
  return nextSessions ?? sessionsById
}

function parseQuotaAlertPayload(data: GlobalAgentEventPayload, ts: number): QuotaAlertState {
  const raw = (
    data.quota_alert && typeof data.quota_alert === 'object' ? data.quota_alert : data
  ) as Record<string, unknown>
  const reasonStr = typeof raw.reason === 'string' ? raw.reason.trim() : ''
  const msgStr = typeof raw.message === 'string' ? raw.message.trim() : ''
  return {
    code: typeof raw.code === 'string' && raw.code ? raw.code : 'quota_exhausted',
    message: msgStr || (reasonStr ? `模型配额已用尽（${reasonStr}）` : '当前模型配额已用尽'),
    quota_mode: typeof raw.quota_mode === 'string' ? (raw.quota_mode as QuotaMode) : undefined,
    currency: typeof raw.currency === 'string' ? (raw.currency as QuotaCurrency) : undefined,
    quota_limit:
      typeof raw.quota_limit === 'number'
        ? raw.quota_limit
        : typeof raw.limit === 'number'
          ? raw.limit
          : undefined,
    quota_used:
      typeof raw.quota_used === 'number'
        ? raw.quota_used
        : typeof raw.used === 'number'
          ? raw.used
          : undefined,
    quota_scope:
      typeof raw.quota_scope === 'string'
        ? raw.quota_scope
        : raw.pool_exhausted === true
          ? 'pool'
          : undefined,
    reset_at: typeof raw.reset_at === 'string' ? raw.reset_at : undefined,
    timestamp: typeof raw.timestamp === 'number' ? raw.timestamp : ts,
  }
}

export function applyGlobalUserEventState(
  state: ZhiweiCoreState,
  event: string,
  data: GlobalAgentEventPayload,
  ts: number,
  createEmptyRuntime: (id: string, opts?: { modelLocked?: boolean; now?: number }) => SessionRuntimeState,
  newSessionId: string,
): ZhiweiCoreState {
  // quota_alert may arrive without run/session_id; handle BEFORE !run?.session_id
  if (event === 'turn_cost_reconciled') {
    return reconcileTurnCostInSession(state, data)
  }
  if (event === 'quota_alert') {
    const alert = parseQuotaAlertPayload(data, ts)
    const nested =
      data.quota_alert && typeof data.quota_alert === 'object'
        ? (data.quota_alert as Record<string, unknown>)
        : null
    const targetSid =
      (typeof data.session_id === 'string' ? data.session_id.trim() : '') ||
      (nested && typeof nested.session_id === 'string' ? nested.session_id.trim() : '')
    if (targetSid) {
      const cur =
        state.sessionsById[targetSid] ??
        createEmptyRuntime(targetSid, { modelLocked: targetSid !== newSessionId, now: alert.timestamp })
      return {
        ...state,
        sessionsById: { ...state.sessionsById, [targetSid]: { ...cur, quotaAlert: alert } },
      }
    }
    const activeSid = state.activeSessionId
    const activeCur = activeSid ? state.sessionsById[activeSid] : undefined
    return {
      ...state,
      globalQuotaAlert: alert,
      sessionsById: activeCur
        ? { ...state.sessionsById, [activeSid]: { ...activeCur, quotaAlert: alert } }
        : state.sessionsById,
    }
  }

  const nextRuns = applyGlobalAgentEventState(state.activeRuns, event, data)
  if (nextRuns === state.activeRuns) return state
  const shouldSyncTurnId =
    event === 'snapshot' ||
    event === 'runs_snapshot' ||
    event === 'running_turns' ||
    event === 'run_started' ||
    event === 'run_updated' ||
    event === 'confirm_requested' ||
    event === 'confirm_resolved'
  const nextSessions = shouldSyncTurnId
    ? syncActiveRunsTurnIdsToSessions(state.sessionsById, nextRuns)
    : state.sessionsById
  return nextSessions === state.sessionsById
    ? { ...state, activeRuns: nextRuns }
    : { ...state, activeRuns: nextRuns, sessionsById: nextSessions }
}

export function mergeUserAiPreferencesPayload(
  stickyPref: StickyModelPref,
  patch: Partial<UserAiPreferences> = {},
): Omit<UserAiPreferences, 'user_id' | 'updated_at'> {
  return {
    last_provider_id: patch.last_provider_id ?? stickyPref.main?.provider_id ?? '',
    last_model_id: patch.last_model_id ?? stickyPref.main?.model_id ?? '',
    last_effort: patch.last_effort ?? stickyPref.main?.effort ?? 'medium',
    subagent_enabled: patch.subagent_enabled ?? stickyPref.subagent.enabled,
    subagent_provider_id: patch.subagent_provider_id ?? stickyPref.subagent.provider_id,
    subagent_model_id: patch.subagent_model_id ?? stickyPref.subagent.model_id,
    subagent_effort: patch.subagent_effort ?? stickyPref.subagent.effort,
  }
}

export function runsFromRunningTurns(turns: ReadonlyArray<RunningTurn>): Record<string, AgentRunSummary> {
  const next: Record<string, AgentRunSummary> = {}
  for (const t of turns) {
    if (!t.session_id) continue
    next[t.session_id] = {
      session_id: t.session_id,
      ...(t.turn_id ? { turn_id: t.turn_id } : {}),
      title: t.title,
      status: t.pending_confirms > 0 ? 'waiting_confirm' : 'running',
      started_at: t.started_at,
      pending_confirms: t.pending_confirms,
    }
  }
  return next
}
