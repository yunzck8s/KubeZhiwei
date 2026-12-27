import { create } from 'zustand'
import type {
  AgentRunSummary,
  AiModel,
  AiProvider,
  AiSession,
  ChatEventData,
  Effort,
  QuotaCurrency,
  QuotaMode,
  RunningTurn,
  StreamHandlers,
  TodoItem,
  TroubleshootingExperience,
  UserAiPreferences,
} from '../api/ai.ts'
import type { PendingConfirmEntry, SettledToolEntry } from '../lib/aiInspectorModel.ts'
import type { ChatTurnMsg } from '../lib/sessionListModel.ts'
import type { TurnBaselineFile } from '../features/zhiwei/zhiweiHudModel.ts'
import {
  applyGlobalAgentEventState,
  applyGlobalUserEventState,
  applySessionLifecycleEventPure,
  isPlaceholderSession,
  isValidEffort,
  mergeUserAiPreferencesPayload,
  removeSessionMetaState,
  runsFromRunningTurns,
  syncActiveRunsTurnIdsToSessions,
  upsertSessionMetaState,
  upsertSubagentItem,
} from './zhiweiLifecycleModel.ts'
import type {
  GlobalAgentEventPayload,
  RoleUsageMetrics,
  SubagentFallbackState,
  SubagentLiveItem,
  TodoSource,
  TurnUsageBreakdown,
} from './zhiweiLifecycleModel.ts'

export { applyGlobalAgentEventState, mergeUserAiPreferencesPayload, runsFromRunningTurns, upsertSubagentItem }
export type {
  GlobalAgentEventPayload, RoleUsageMetrics, SubagentFallbackState,
  SubagentLiveItem, TodoSource, TurnUsageBreakdown,
}

import {
  DEFAULT_EFFORT,
  PINNED_SESSIONS_KEY_PREFIX,
  SIDEBAR_COLLAPSED_KEY_PREFIX,
  STICKY_MODEL_KEY_PREFIX,
  defaultStickyModelPref,
  defaultStorage,
  getUserStorageKey,
  loadPinnedSessionIds,
  loadStickyModelPref,
  loadZhiweiSidebarCollapsed,
  normalizeStorageUserId,
  savePinnedSessionIds,
  saveStickyModelPref,
  saveZhiweiSidebarCollapsed,
} from './zhiweiStorageModel.ts'
import type { PinnedModelRef, PinnedSubagentRef, StickyModelPref, StorageLike } from './zhiweiStorageModel.ts'

export {
  PINNED_SESSIONS_KEY_PREFIX,
  SIDEBAR_COLLAPSED_KEY_PREFIX,
  STICKY_MODEL_KEY_PREFIX,
  defaultStickyModelPref,
  getUserStorageKey,
  loadPinnedSessionIds,
  loadStickyModelPref,
  loadZhiweiSidebarCollapsed,
  normalizeStorageUserId,
  savePinnedSessionIds,
  saveStickyModelPref,
  saveZhiweiSidebarCollapsed,
}
export type { PinnedModelRef, PinnedSubagentRef, StickyModelPref, StorageLike }

export const NEW_SESSION_ID = '__new__'
export const MAX_CONCURRENT_SSE = 4

export interface LiveWriteBuffer {
  path: string; toolName: string; content?: string; oldString?: string; newString?: string; streaming: boolean; failed?: boolean
}
export interface MaxTurnsPausedState {
  paused: boolean; max_turns?: number; current_turns?: number; can_resume?: boolean; message?: string
}
export interface QuotaAlertState {
  code?: string; message: string; quota_mode?: QuotaMode; currency?: QuotaCurrency; quota_limit?: number
  quota_used?: number; quota_scope?: string; reset_at?: string; timestamp: number
}

export type ZhiweiChatMessage = ChatTurnMsg<SettledToolEntry, PendingConfirmEntry>

export interface SessionRuntimeState {
  sessionId: string; messages: ZhiweiChatMessage[]; streaming: boolean; todos: TodoItem[]
  todoSource?: TodoSource | null; todoTurnId?: string | null; activeTurnId?: string | null
  awaitingLocalTurnStart?: boolean; turnOrigin?: 'local' | 'attached' | null; lastClosedTurnId?: string | null
  reconciledCosts?: Record<string, GlobalAgentEventPayload>
  costsUnavailable?: boolean
  needsTakeover?: boolean; awaitingAttach?: boolean; retryCount?: number
  historyError?: string | null; historyTruncated?: boolean
  liveWrite: LiveWriteBuffer | null; subagents: Record<string, SubagentLiveItem>
  pinnedModel: PinnedModelRef | null; pinnedSubagent: PinnedSubagentRef
  maxTurnsPaused: MaxTurnsPausedState | null; quotaAlert: QuotaAlertState | null
  subagentFallback?: SubagentFallbackState | null
  abortFn: (() => void) | null; loaded: boolean
  /** True when viewing a persisted historical session; locks the model selector */
  modelLocked: boolean; lastTouchedAt: number; proposedExperiences: TroubleshootingExperience[]
  modelBindingCommittedAt?: number
  usageBreakdown?: TurnUsageBreakdown
  seenUsageLedgerIds?: Record<string, true>
  turnSeq: number
  turnBaselineFiles: Record<string, TurnBaselineFile> | null
  turnWritePaths: string[]
  turnDeliverablesByMsgIdx: Record<number, string[]>
  steerQueue: string[]
  followUpQueue: string[]
}

export interface ZhiweiCoreState {
  userId: string; activeSessionId: string; splitSessionId: string | null
  sessionsById: Record<string, SessionRuntimeState>; sessionMetaById: Record<string, AiSession>; sessionMetaVerifiedById: Record<string, boolean>; stickyPref: StickyModelPref
  // 独立订阅草稿，避免每次按键都刷新工作台和历史消息。
  draftsById: Record<string, string>
  pinnedSessionIds: string[]; sidebarCollapsed: boolean
  activeRuns: Record<string, AgentRunSummary>; eventsConnected: boolean; eventsError: string | null
  globalQuotaAlert: QuotaAlertState | null
}

export function createEmptySessionRuntime(
  sessionId: string,
  opts?: {
    pinnedModel?: PinnedModelRef | null
    pinnedSubagent?: PinnedSubagentRef
    modelLocked?: boolean
    loaded?: boolean
    now?: number
  },
): SessionRuntimeState {
  const fallbackSub = defaultStickyModelPref().subagent
  return {
    sessionId,
    messages: [],
    streaming: false,
    todos: [],
    awaitingLocalTurnStart: false,
    turnOrigin: null,
    lastClosedTurnId: null,
    liveWrite: null,
    subagents: {},
    pinnedModel: opts?.pinnedModel ? { ...opts.pinnedModel } : null,
    pinnedSubagent: opts?.pinnedSubagent ? { ...opts.pinnedSubagent } : { ...fallbackSub },
    maxTurnsPaused: null,
    quotaAlert: null,
    subagentFallback: null,
    abortFn: null,
    loaded: opts?.loaded ?? false,
    modelLocked: opts?.modelLocked ?? false,
    lastTouchedAt: opts?.now ?? Date.now(),
    proposedExperiences: [],
    turnSeq: 0,
    turnBaselineFiles: null,
    turnWritePaths: [],
    turnDeliverablesByMsgIdx: {},
    steerQueue: [],
    followUpQueue: [],
  }
}

/**
 * Resolve model selection for a newly created blank session.
 * Strictly inherits user sticky preference (`stickyPref.main`) first — never global `chat_default`.
 */
export function resolveBlankSessionModel(
  stickyPref: StickyModelPref,
  providers: ReadonlyArray<AiProvider>,
): PinnedModelRef | null {
  const enabledProviders = providers.filter((p) => p.enabled && (p.models ?? []).length > 0)
  const allowedProviders = enabledProviders.filter((p) => p.my_quota?.allowed !== false)
  const candidateProviders = allowedProviders.length > 0 ? allowedProviders : enabledProviders
  const pickEffort = (model: AiModel, preferred: Effort): Effort => {
    const levels: Effort[] =
      model.effort_levels && model.effort_levels.length > 0
        ? model.effort_levels
        : ['low', 'medium', 'high', 'max']
    return levels.includes(preferred) ? preferred : levels[0]
  }
  if (stickyPref.main) {
    const prov = candidateProviders.find((p) => p.id === stickyPref.main?.provider_id)
    const mod = (prov?.models ?? []).find((m) => m.id === stickyPref.main?.model_id)
    if (prov && mod) {
      return {
        provider_id: prov.id,
        model_id: mod.id,
        effort: pickEffort(mod, stickyPref.main.effort),
      }
    }
    if (enabledProviders.length === 0) return { ...stickyPref.main }
  }
  const firstProv = candidateProviders[0]
  const firstMod = firstProv?.models[0]
  if (!firstProv || !firstMod) return null
  return {
    provider_id: firstProv.id,
    model_id: firstMod.id,
    effort: pickEffort(firstMod, DEFAULT_EFFORT),
  }
}

export function createInitialZhiweiState(
  userId = '',
  storage: StorageLike | null = defaultStorage(),
  now = Date.now(),
): ZhiweiCoreState {
  const stickyPref = loadStickyModelPref(userId, storage)
  const blank = createEmptySessionRuntime(NEW_SESSION_ID, {
    pinnedModel: stickyPref.main,
    pinnedSubagent: stickyPref.subagent,
    modelLocked: false,
    loaded: true,
    now,
  })
  return {
    userId: normalizeStorageUserId(userId),
    activeSessionId: NEW_SESSION_ID,
    splitSessionId: null,
    sessionsById: { [NEW_SESSION_ID]: blank },
    sessionMetaById: {},
    sessionMetaVerifiedById: {},
    draftsById: {},
    stickyPref,
    pinnedSessionIds: loadPinnedSessionIds(userId, storage),
    sidebarCollapsed: loadZhiweiSidebarCollapsed(userId, storage),
    activeRuns: {},
    eventsConnected: false,
    eventsError: null,
    globalQuotaAlert: null,
  }
}

export function derivePinnedModelFromSession(session: AiSession): PinnedModelRef | null {
  if (!session.provider_id || !session.model_id) return null
  return {
    provider_id: session.provider_id,
    model_id: session.model_id,
    effort: isValidEffort(session.effort) ? session.effort : DEFAULT_EFFORT,
  }
}

export function derivePinnedSubagentFromSession(
  session: AiSession,
  fallback: PinnedSubagentRef,
): PinnedSubagentRef {
  const eff = isValidEffort(session.subagent_effort) ? session.subagent_effort : fallback.effort
  if (session.subagent_enabled === false) {
    return {
      enabled: false,
      provider_id: session.subagent_provider_id ?? '',
      model_id: session.subagent_model_id ?? '',
      effort: eff,
    }
  }
  if (!session.subagent_provider_id && !session.subagent_model_id) {
    return {
      ...fallback,
      enabled: session.subagent_enabled ?? fallback.enabled,
      provider_id: '',
      model_id: '',
      effort: eff,
    }
  }
  return {
    enabled: session.subagent_enabled ?? true,
    provider_id: session.subagent_provider_id ?? '',
    model_id: session.subagent_model_id ?? '',
    effort: isValidEffort(session.subagent_effort) ? session.subagent_effort : DEFAULT_EFFORT,
  }
}

function monotonicTouchAt(sessionsById: Record<string, SessionRuntimeState>, now: number): number {
  let max = 0
  for (const s of Object.values(sessionsById)) {
    if (s.lastTouchedAt > max) max = s.lastTouchedAt
  }
  return now > max ? now : max + 1
}

function upsertHistoricalSessionState(
  state: ZhiweiCoreState,
  session: AiSession,
  activate: boolean,
  now = Date.now(),
): ZhiweiCoreState {
  const touchedAt = monotonicTouchAt(state.sessionsById, now)
  const existing = state.sessionsById[session.id]
  const placeholder = isPlaceholderSession(session)
  const alreadyVerified = Boolean(state.sessionMetaVerifiedById[session.id])
  const bindingCommittedAt = existing?.modelBindingCommittedAt
  const preserveBinding =
    placeholder || (bindingCommittedAt !== undefined && !(Date.parse(session.updated_at) > bindingCommittedAt))
  const hasBoundModel = placeholder ? true : Boolean(session.provider_id && session.model_id)
  const pinnedFromSession = placeholder ? null : derivePinnedModelFromSession(session)
  const subagentFromSession = derivePinnedSubagentFromSession(session, state.stickyPref.subagent)
  const hasSubagentMeta =
    !placeholder &&
    Boolean(
      session.subagent_provider_id ||
        session.subagent_model_id ||
        (session.subagent_enabled !== undefined && session.subagent_enabled !== null),
    )
  const nextRuntime: SessionRuntimeState = existing
    ? {
        ...existing,
        ...(preserveBinding
          ? {}
          : {
              pinnedModel: pinnedFromSession ?? existing.pinnedModel ?? (hasBoundModel ? null : state.stickyPref.main),
              pinnedSubagent: hasSubagentMeta ? subagentFromSession : existing.pinnedSubagent,
              modelLocked: hasBoundModel,
            }),
        lastTouchedAt: touchedAt,
      }
    : createEmptySessionRuntime(session.id, {
        pinnedModel: pinnedFromSession ?? (hasBoundModel ? null : state.stickyPref.main),
        pinnedSubagent: hasSubagentMeta || hasBoundModel ? subagentFromSession : state.stickyPref.subagent,
        modelLocked: hasBoundModel,
        loaded: false,
        now: touchedAt,
      })

  const metaPatch = placeholder ? null : upsertSessionMetaState(state, session, { verified: true, authoritative: !alreadyVerified })
  return {
    ...state,
    ...(activate ? { activeSessionId: session.id } : {}),
    sessionsById: { ...state.sessionsById, [session.id]: nextRuntime },
    ...(metaPatch ?? {}),
  }
}

/**
 * Open/switch to historical session S: locks model selector to S and NEVER overwrites `stickyPref`.
 */
export function openHistoricalSessionState(
  state: ZhiweiCoreState,
  session: AiSession,
  now = Date.now(),
): ZhiweiCoreState {
  return upsertHistoricalSessionState(state, session, true, now)
}

/**
 * Hydrate historical session S into `sessionsById` without changing `activeSessionId`.
 */
export function hydrateHistoricalSessionState(
  state: ZhiweiCoreState,
  session: AiSession,
  now = Date.now(),
): ZhiweiCoreState {
  return upsertHistoricalSessionState(state, session, false, now)
}

export function switchActiveSessionState(
  state: ZhiweiCoreState,
  sessionId: string,
  now = Date.now(),
): ZhiweiCoreState {
  const touchedAt = monotonicTouchAt(state.sessionsById, now)
  const existing = state.sessionsById[sessionId]
  const runtime = existing
    ? { ...existing, lastTouchedAt: touchedAt }
    : createEmptySessionRuntime(sessionId, {
        pinnedModel: sessionId === NEW_SESSION_ID ? state.stickyPref.main : null,
        pinnedSubagent: state.stickyPref.subagent,
        modelLocked: sessionId !== NEW_SESSION_ID,
        loaded: sessionId === NEW_SESSION_ID,
        now: touchedAt,
      })

  return {
    ...state,
    activeSessionId: sessionId,
    sessionsById: { ...state.sessionsById, [sessionId]: runtime },
  }
}

/** Start a fresh blank session inheriting `stickyPref` (never global `chat_default`). */
export function createNewBlankSessionState(
  state: ZhiweiCoreState,
  providers?: ReadonlyArray<AiProvider>,
  now = Date.now(),
): ZhiweiCoreState {
  const inheritedModel = providers
    ? resolveBlankSessionModel(state.stickyPref, providers)
    : state.stickyPref.main
      ? { ...state.stickyPref.main }
      : null

  const blank = createEmptySessionRuntime(NEW_SESSION_ID, {
    pinnedModel: inheritedModel,
    pinnedSubagent: { ...state.stickyPref.subagent },
    modelLocked: false,
    loaded: true,
    now,
  })

  return {
    ...state,
    activeSessionId: NEW_SESSION_ID,
    globalQuotaAlert: null,
    sessionsById: { ...state.sessionsById, [NEW_SESSION_ID]: blank },
    draftsById: { ...state.draftsById, [NEW_SESSION_ID]: '' },
  }
}

export interface SessionSelectionOptions {
  /** Override historical session modelLocked in-place (e.g. quota exhaustion switch) without updating stickyPref. */
  force?: boolean
}

function updateUnlockedStickyPref(
  state: ZhiweiCoreState,
  sessionId: string,
  patchSticky: (prev: StickyModelPref) => StickyModelPref,
  patchRuntime: (prev: SessionRuntimeState) => SessionRuntimeState,
  storage: StorageLike | null,
  options?: SessionSelectionOptions,
): ZhiweiCoreState {
  const target = state.sessionsById[sessionId]
  if (!target) return state
  if (target.modelLocked) {
    if (!options?.force) return state
    return {
      ...state,
      sessionsById: { ...state.sessionsById, [sessionId]: patchRuntime(target) },
    }
  }
  const nextSticky = patchSticky(state.stickyPref)
  saveStickyModelPref(state.userId, nextSticky, storage)
  return {
    ...state,
    stickyPref: nextSticky,
    sessionsById: { ...state.sessionsById, [sessionId]: patchRuntime(target) },
  }
}

export function syncUserPreferencesState(
  state: ZhiweiCoreState,
  prefs: UserAiPreferences,
  storage: StorageLike | null = defaultStorage(),
): ZhiweiCoreState {
  const nextSub: PinnedSubagentRef = {
    enabled: prefs.subagent_enabled ?? true,
    provider_id: prefs.subagent_provider_id ?? '',
    model_id: prefs.subagent_model_id ?? '',
    effort: isValidEffort(prefs.subagent_effort) ? prefs.subagent_effort : DEFAULT_EFFORT,
  }
  const nextMain: PinnedModelRef | null =
    !state.stickyPref.main && prefs.last_provider_id && prefs.last_model_id
      ? {
          provider_id: prefs.last_provider_id,
          model_id: prefs.last_model_id,
          effort: isValidEffort(prefs.last_effort) ? prefs.last_effort : DEFAULT_EFFORT,
        }
      : state.stickyPref.main
  const nextSticky: StickyModelPref = { main: nextMain, subagent: nextSub }
  saveStickyModelPref(state.userId, nextSticky, storage)
  const blank = state.sessionsById[NEW_SESSION_ID]
  const nextSessions =
    blank && !blank.modelLocked
      ? {
          ...state.sessionsById,
          [NEW_SESSION_ID]: {
            ...blank,
            pinnedModel: blank.pinnedModel ?? nextMain,
            pinnedSubagent: nextSub,
          },
        }
      : state.sessionsById
  return { ...state, stickyPref: nextSticky, sessionsById: nextSessions }
}

/** Update model selection on unlocked sessions, or in-place via `options.force` (without mutating stickyPref). */
export function setSessionModelSelectionState(
  state: ZhiweiCoreState,
  sessionId: string,
  nextModel: PinnedModelRef,
  storage: StorageLike | null = defaultStorage(),
  options?: SessionSelectionOptions,
): ZhiweiCoreState {
  return updateUnlockedStickyPref(
    state,
    sessionId,
    (prev) => ({ ...prev, main: { ...nextModel } }),
    (target) => ({ ...target, pinnedModel: { ...nextModel } }),
    storage,
    options,
  )
}

export function setSessionSubagentSelectionState(
  state: ZhiweiCoreState,
  sessionId: string,
  nextSubagent: PinnedSubagentRef,
  storage: StorageLike | null = defaultStorage(),
  options?: SessionSelectionOptions,
): ZhiweiCoreState {
  return updateUnlockedStickyPref(
    state,
    sessionId,
    (prev) => ({ ...prev, subagent: { ...nextSubagent } }),
    (target) => ({ ...target, pinnedSubagent: { ...nextSubagent } }),
    storage,
    options,
  )
}

export function promoteNewSessionState(
  state: ZhiweiCoreState,
  realSessionId: string,
  now = Date.now(),
): ZhiweiCoreState {
  const draft = state.sessionsById[NEW_SESSION_ID]
  if (!draft || !realSessionId || realSessionId === NEW_SESSION_ID) return state
  const nextSessions = { ...state.sessionsById }
  delete nextSessions[NEW_SESSION_ID]
  const draftsById = { ...state.draftsById, [realSessionId]: state.draftsById[NEW_SESSION_ID] ?? '' }
  delete draftsById[NEW_SESSION_ID]
  nextSessions[realSessionId] = {
    ...draft,
    sessionId: realSessionId,
    modelLocked: true,
    lastTouchedAt: now,
  }
  return {
    ...state,
    activeSessionId: state.activeSessionId === NEW_SESSION_ID ? realSessionId : state.activeSessionId,
    splitSessionId: state.splitSessionId === NEW_SESSION_ID ? realSessionId : state.splitSessionId,
    sessionsById: nextSessions,
    draftsById,
  }
}

export function getActiveStreamSessionIds(sessionsById: Record<string, SessionRuntimeState>): string[] {
  return Object.values(sessionsById)
    .filter((s) => s.abortFn !== null)
    .toSorted((a, b) => a.lastTouchedAt - b.lastTouchedAt)
    .map((s) => s.sessionId)
}

/**
 * Register a live SSE subscription on `sessionId`, keeping up to `maxConcurrent` (4) live streams.
 * Evicts the oldest non-active background subscription when exceeded so Go turn broker keeps running.
 */
export function registerStreamSubscriptionState(
  state: ZhiweiCoreState,
  sessionId: string,
  abortFn: () => void,
  now = Date.now(),
  maxConcurrent = MAX_CONCURRENT_SSE,
): { nextState: ZhiweiCoreState; evictedAborts: Array<{ sessionId: string; abortFn: () => void }> } {
  const touchedAt = monotonicTouchAt(state.sessionsById, now)
  const existing =
    state.sessionsById[sessionId] ??
    createEmptySessionRuntime(sessionId, {
      pinnedModel: sessionId === NEW_SESSION_ID ? state.stickyPref.main : null,
      pinnedSubagent: state.stickyPref.subagent,
      modelLocked: sessionId !== NEW_SESSION_ID,
      now: touchedAt,
    })

  const evictedAborts: Array<{ sessionId: string; abortFn: () => void }> = []
  if (existing.abortFn && existing.abortFn !== abortFn) {
    evictedAborts.push({ sessionId, abortFn: existing.abortFn })
  }

  const nextSessions: Record<string, SessionRuntimeState> = {
    ...state.sessionsById,
    [sessionId]: {
      ...existing,
      streaming: true,
      abortFn,
      lastTouchedAt: touchedAt,
      maxTurnsPaused: null,
      quotaAlert: null,
    },
  }

  const activeOthers = Object.values(nextSessions)
    .filter((s) => s.sessionId !== sessionId && s.abortFn !== null)
    .toSorted((a, b) => {
      if (a.sessionId === state.activeSessionId) return 1
      if (b.sessionId === state.activeSessionId) return -1
      return a.lastTouchedAt - b.lastTouchedAt
    })

  const overflow = activeOthers.length + 1 - maxConcurrent
  for (let i = 0; i < overflow && i < activeOthers.length; i++) {
    const victim = activeOthers[i]
    if (victim.abortFn) evictedAborts.push({ sessionId: victim.sessionId, abortFn: victim.abortFn })
    nextSessions[victim.sessionId] = victim.awaitingLocalTurnStart
      ? { ...victim, abortFn: null, awaitingLocalTurnStart: false, needsTakeover: true, streaming: false, turnOrigin: null }
      : { ...victim, abortFn: null }
  }

  return { nextState: { ...state, sessionsById: nextSessions }, evictedAborts }
}

export function needsReattachOnSwitch(state: ZhiweiCoreState, sessionId: string): boolean {
  if (!sessionId || sessionId === NEW_SESSION_ID) return false
  const runtime = state.sessionsById[sessionId]
  if (runtime?.abortFn || runtime?.awaitingLocalTurnStart || runtime?.needsTakeover) return false
  const run = state.activeRuns[sessionId]
  const runTurnId = typeof run?.turn_id === 'string' && run.turn_id.trim() ? run.turn_id.trim() : null
  const runActive = Boolean(
    run &&
      (run.status === undefined ||
        run.status === 'running' ||
        (run.status as string | undefined) === 'queued' ||
        run.status === 'waiting_confirm'),
  )
  const isNewRemoteTurn = Boolean(
    runActive && (!runTurnId || !runtime?.lastClosedTurnId || runTurnId !== runtime.lastClosedTurnId),
  )
  // run_done may reach the global stream before the replay timer fires.
  const interrupted = runtime?.awaitingAttach && runtime.retryCount && runtime.activeTurnId &&
    runtime.activeTurnId !== runtime.lastClosedTurnId
  return Boolean(interrupted || runtime?.streaming || isNewRemoteTurn)
}

export function applySessionLifecycleEventState(
  state: ZhiweiCoreState,
  sessionId: string,
  event: string,
  data: ChatEventData,
  ts = Date.now(),
  opts?: { locallyStarted?: boolean },
): ZhiweiCoreState {
  return applySessionLifecycleEventPure(
    state,
    sessionId,
    event,
    data,
    ts,
    createEmptySessionRuntime,
    NEW_SESSION_ID,
    opts,
  )
}

export function abortAllSessionStreams(sessionsById: Record<string, SessionRuntimeState>): void {
  for (const s of Object.values(sessionsById)) {
    try {
      s.abortFn?.()
    } catch {
      // ignore abort errors
    }
  }
}

export interface EventsSubscriptionDeps {
  subscribe?: (handlers: {
    onEvent: (
      event: string,
      data: ChatEventData & { runs?: AgentRunSummary[]; run?: AgentRunSummary },
      ts?: number,
    ) => void
    onEnd?: () => void
  }) => () => void
  fetchRunningTurns?: () => Promise<RunningTurn[]>
}

export interface ZhiweiStore extends ZhiweiCoreState {
  setCurrentUser: (userId: string, storage?: StorageLike | null) => void
  startNewSession: (providers?: ReadonlyArray<AiProvider>) => void
  openHistoricalSession: (session: AiSession) => void
  hydrateHistoricalSession: (session: AiSession) => void
  switchSession: (sessionId: string) => void
  setSplitSessionId: (sessionId: string | null) => void
  toggleSplitSession: (sessionId: string) => void
  upsertSessionMeta: (sessions: AiSession | ReadonlyArray<AiSession>, opts?: { verified?: boolean; authoritative?: boolean }) => void
  removeSessionMeta: (sessionId: string) => void
  setSessionModelSelection: (sessionId: string, model: PinnedModelRef, options?: SessionSelectionOptions) => void
  setSessionSubagentSelection: (sessionId: string, subagent: PinnedSubagentRef, options?: SessionSelectionOptions) => void
  syncUserPreferences: (prefs: UserAiPreferences) => void
  promoteNewSession: (realSessionId: string) => void
  updateSessionRuntime: (
    sessionId: string,
    updater: (prev: SessionRuntimeState) => SessionRuntimeState,
  ) => void
  setSessionDraftInput: (sessionId: string, draftInput: string) => void
  registerStreamSubscription: (sessionId: string, abortFn: () => void) => void
  bindSessionStream: (
    sessionId: { current: string },
    subscribe: (handlers: StreamHandlers) => () => void,
    handlers: StreamHandlers,
  ) => void
  releaseStreamSubscription: (sessionId: string) => void
  stopAndClearSessionStream: (sessionId: string) => void
  applySessionLifecycleEvent: (
    sessionId: string,
    event: string,
    data: ChatEventData,
    ts?: number,
    opts?: { locallyStarted?: boolean },
  ) => void
  togglePinnedSession: (sessionId: string) => void
  setSidebarCollapsed: (collapsed: boolean) => void
  setActiveRuns: (runs: Record<string, AgentRunSummary>) => void
  clearGlobalQuotaAlert: () => void
  applyGlobalEvent: (event: string, data: GlobalAgentEventPayload, ts?: number) => void
  connectAgentEvents: (deps?: EventsSubscriptionDeps) => () => void
  disconnectAgentEvents: () => void
}

export function createZhiweiStore(
  initialUserId = '',
  storage: StorageLike | null = defaultStorage(),
) {
  let eventsUnsubscribe: (() => void) | null = null
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null
  let reconnectAttempt = 0
  let eventsGen = 0

  const clearReconnect = () => {
    if (reconnectTimer !== null) {
      clearTimeout(reconnectTimer)
      reconnectTimer = null
    }
  }

  return create<ZhiweiStore>((set, get) => ({
    ...createInitialZhiweiState(initialUserId, storage),

    setCurrentUser: (userId, overrideStorage = storage) => {
      const normalized = normalizeStorageUserId(userId)
      const prev = get()
      if (prev.userId === normalized && Object.keys(prev.sessionsById).length > 0) return
      abortAllSessionStreams(prev.sessionsById)
      eventsGen++
      clearReconnect()
      eventsUnsubscribe?.()
      eventsUnsubscribe = null
      set(createInitialZhiweiState(normalized, overrideStorage))
    },

    startNewSession: (providers) => set((state) => createNewBlankSessionState(state, providers)),
    openHistoricalSession: (session) => set((state) => openHistoricalSessionState(state, session)),
    hydrateHistoricalSession: (session) => set((state) => hydrateHistoricalSessionState(state, session)),
    switchSession: (sessionId) => set((state) => switchActiveSessionState(state, sessionId)),
    setSplitSessionId: (sessionId) => set({ splitSessionId: sessionId }),
    toggleSplitSession: (sessionId) =>
      set((state) => ({ splitSessionId: state.splitSessionId === sessionId ? null : sessionId })),

    upsertSessionMeta: (sessions, opts) =>
      set((state) => upsertSessionMetaState(state, sessions, opts) ?? state),

    removeSessionMeta: (sessionId) =>
      set((state) => removeSessionMetaState(state, sessionId) ?? state),

    setSessionModelSelection: (sessionId, model, options) =>
      set((state) => setSessionModelSelectionState(state, sessionId, model, storage, options)),
    setSessionSubagentSelection: (sessionId, subagent, options) =>
      set((state) => setSessionSubagentSelectionState(state, sessionId, subagent, storage, options)),
    syncUserPreferences: (prefs) => set((state) => syncUserPreferencesState(state, prefs, storage)),
    promoteNewSession: (realSessionId) => set((state) => promoteNewSessionState(state, realSessionId)),

    updateSessionRuntime: (sessionId, updater) =>
      set((state) => {
        const cur =
          state.sessionsById[sessionId] ??
          createEmptySessionRuntime(sessionId, {
            pinnedModel: sessionId === NEW_SESSION_ID ? state.stickyPref.main : null,
            pinnedSubagent: state.stickyPref.subagent,
            modelLocked: sessionId !== NEW_SESSION_ID,
          })
        const updated = updater(cur)
        if (updated === cur && state.sessionsById[sessionId]) return state
        return { sessionsById: { ...state.sessionsById, [sessionId]: updated } }
      }),

    setSessionDraftInput: (sessionId, draftInput) =>
      set((state) =>
        (state.draftsById[sessionId] ?? '') === draftInput
          ? state
          : { draftsById: { ...state.draftsById, [sessionId]: draftInput } },
      ),

    registerStreamSubscription: (sessionId, abortFn) => {
      let evicted: Array<{ sessionId: string; abortFn: () => void }> = []
      set((state) => {
        const res = registerStreamSubscriptionState(state, sessionId, abortFn)
        evicted = res.evictedAborts
        return res.nextState
      })
      for (const item of evicted) {
        try { item.abortFn() } catch { /* ignore */ }
      }
    },

    bindSessionStream: (sessionId, subscribe, handlers) => {
      const userId = get().userId
      const transport: { unsubscribe?: () => void } = {}
      let cancelled = false
      const cancel = () => {
        const rt = get().sessionsById[sessionId.current]
        if (!cancelled && get().userId === userId && rt?.needsTakeover && !rt.abortFn) {
          handlers.onEvent('error', { code: 'turn_in_progress', message: '连接中断，草稿已保留。请先确认当前会话的执行状态。' })
        }
        cancelled = true
        transport.unsubscribe?.()
      }
      const isCurrent = () => {
        const state = get()
        return !cancelled && state.userId === userId && state.sessionsById[sessionId.current]?.abortFn === cancel
      }
      get().registerStreamSubscription(sessionId.current, cancel)
      transport.unsubscribe = subscribe({
        onEvent: (event, data, ts) => {
          if (isCurrent()) handlers.onEvent(event, data, ts)
        },
        onEnd: () => {
          if (isCurrent()) handlers.onEnd?.()
        },
      })
      if (cancelled) transport.unsubscribe()
    },

    releaseStreamSubscription: (sessionId) =>
      set((state) => {
        const cur = state.sessionsById[sessionId]
        return cur
          ? {
              sessionsById: {
                ...state.sessionsById,
                [sessionId]: {
                  ...cur,
                  abortFn: null,
                  streaming: false,
                  awaitingLocalTurnStart: false,
                  turnOrigin: null,
                  lastClosedTurnId: cur.activeTurnId ?? cur.lastClosedTurnId ?? null,
                },
              },
            }
          : state
      }),

    stopAndClearSessionStream: (sessionId) => {
      try { get().sessionsById[sessionId]?.abortFn?.() } catch { /* ignore */ }
      get().releaseStreamSubscription(sessionId)
    },

    applySessionLifecycleEvent: (sessionId, event, data, ts, opts) =>
      set((state) => applySessionLifecycleEventState(state, sessionId, event, data, ts, opts)),

    togglePinnedSession: (sessionId) =>
      set((state) => {
        const nextIds = state.pinnedSessionIds.includes(sessionId)
          ? state.pinnedSessionIds.filter((id) => id !== sessionId)
          : [sessionId, ...state.pinnedSessionIds]
        savePinnedSessionIds(state.userId, nextIds, storage)
        return { pinnedSessionIds: nextIds }
      }),

    setSidebarCollapsed: (collapsed) =>
      set((state) => {
        saveZhiweiSidebarCollapsed(state.userId, collapsed, storage)
        return { sidebarCollapsed: collapsed }
      }),

    setActiveRuns: (runs) =>
      set((state) => {
        const nextSessions = syncActiveRunsTurnIdsToSessions(state.sessionsById, runs)
        return nextSessions === state.sessionsById
          ? { activeRuns: runs }
          : { activeRuns: runs, sessionsById: nextSessions }
      }),
    clearGlobalQuotaAlert: () => set({ globalQuotaAlert: null }),
    applyGlobalEvent: (event, data, ts = Date.now()) =>
      set((state) =>
        applyGlobalUserEventState(
          state,
          event,
          data,
          ts,
          createEmptySessionRuntime,
          NEW_SESSION_ID,
        ),
      ),

    connectAgentEvents: (deps) => {
      const myGen = ++eventsGen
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
          reconnectTimer = setTimeout(() => { void start() }, delayMs)
        }

        let snapshotReceived = false
        const fallbackSync = async (opts?: { skipIfSnapshotArrived?: boolean }) => {
          if (!fetchTurnsFn || myGen !== eventsGen) return
          try {
            const turns = await fetchTurnsFn()
            if (myGen !== eventsGen || !Array.isArray(turns)) return
            if (opts?.skipIfSnapshotArrived && snapshotReceived) return
            const nextRuns = runsFromRunningTurns(turns)
            set((state) => {
              const nextSessions = syncActiveRunsTurnIdsToSessions(state.sessionsById, nextRuns)
              return nextSessions === state.sessionsById
                ? { activeRuns: nextRuns }
                : { activeRuns: nextRuns, sessionsById: nextSessions }
            })
          } catch { /* silent fallback */ }
        }

        eventsUnsubscribe?.()
        eventsUnsubscribe = subscribeFn({
          onEvent: (event, data, ts) => {
            if (myGen !== eventsGen) return
            if (event === 'error') {
              const errMsg = data.message || '事件流连接中断'
              const isAuthErr =
                data.code === 'unauthorized' ||
                data.code === 'forbidden' ||
                /\b(401|403)\b/.test(errMsg)
              set({ eventsConnected: false, eventsError: errMsg })
              if (!isAuthErr) {
                void fallbackSync()
                eventsUnsubscribe?.()
                eventsUnsubscribe = null
                scheduleReconnect()
              }
              return
            }
            if (event === 'snapshot' || event === 'runs_snapshot' || event === 'running_turns') {
              snapshotReceived = true
            }
            reconnectAttempt = 0
            set((state) => ({
              ...applyGlobalUserEventState(
                state,
                event,
                data as GlobalAgentEventPayload,
                ts ?? Date.now(),
                createEmptySessionRuntime,
                NEW_SESSION_ID,
              ),
              eventsConnected: true,
              eventsError: null,
            }))
          },
          onEnd: () => {
            if (myGen !== eventsGen) return
            set({ eventsConnected: false })
            void fallbackSync()
            scheduleReconnect()
          },
        })
        // 避免 F5 首屏 SSE snapshot 慢到达导致的自动重接竞态；若 SSE snapshot 先到达则忽略较慢的兜底结果
        void fallbackSync({ skipIfSnapshotArrived: true })
      }

      void start()
      return () => {
        if (myGen === eventsGen) get().disconnectAgentEvents()
      }
    },

    disconnectAgentEvents: () => {
      eventsGen++
      clearReconnect()
      eventsUnsubscribe?.()
      eventsUnsubscribe = null
      set({ eventsConnected: false })
    },
  }))
}

export const useZhiweiStore = createZhiweiStore()
