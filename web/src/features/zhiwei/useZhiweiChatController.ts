import { chatMemoryChoice } from './useSessionMemoryPolicy'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useMessage } from '../../components/ui/use-message'
import {
  createAiSession,
  deleteAiSession,
  downloadAgentFile,
  forkAiSession,
  getUserAiPreferences,
  isInvestigateSession,
  isScheduleSession,
  listAiProviders,
  mkdirAgentFile,
  putUserAiPreferences,
  renameAiSession,
  steerChat,
  stopChat,
  streamChat,
  uploadAgentFile,
} from '../../api/ai'
import type {
  AiSession,
  Effort,
  PermissionMode,
  SteerMode,
  TroubleshootingExperience,
  UserAiPreferences,
} from '../../api/ai'
import { useApp } from '../../context/AppContext'
import { useAuth } from '../../context/AuthContext'
import { getAgentCapabilities } from '../../api/aiPlugins'
import { useApi } from '../../hooks/useApi'
import { useAiSessionPaging } from '../../hooks/useAiSessionPaging'
import { startVisibilityPoll } from '../../hooks/useVisibilityPoll'
import { useCdsConfirm } from '../../components/ui'
import { useSessionUploads } from './useSessionUploads'
import { settleConfirmInMessage } from '../../lib/aiInspectorModel'
import { normalizeWorkspacePath } from '../../lib/aiInspectorModel'
import { publishSyncEvent, useSyncChannel } from '../../lib/broadcast'
import { loadPermissionMode, normalizeUiPermissionMode, savePermissionMode } from '../../lib/permissionModes'
import type { UiPermissionMode } from '../../lib/permissionModes'
import { useGlobalAgentTelemetry } from '../../stores/useGlobalAgentTelemetry'
import { useZhiweiMemoryEvents } from '../../stores/useZhiweiMemoryEvents.ts'
import { useZhiweiPromptSuggestions } from '../../stores/useZhiweiPromptSuggestions.ts'
import {
  classifyAiSessions,
  computeSessionUsageMetrics,
  formatSessionDisplayTitle,
  resolveProviderAndModelSelection,
} from '../../lib/sessionListModel'
import {
  NEW_SESSION_ID,
  createEmptySessionRuntime,
  mergeUserAiPreferencesPayload,
  resolveBlankSessionModel,
  useZhiweiStore,
} from '../../stores/useZhiweiStore'
import type { PinnedModelRef } from '../../stores/useZhiweiStore'
import { isLegacyReadonlySession, parseWorkbenchUrlParams, withoutDraftCommands } from './workbenchModel'
import {
  classifyTurnOutputs,
  computeHistoricalTurnWriteSets,
  snapshotWorkspaceBaseline,
} from './zhiweiHudModel'
import { useZhiweiSessionLifecycle } from './useZhiweiSessionLifecycle'
import { applyConfirmSideEffectsOnBuf, buildSessionPanelData } from './zhiweiStreamProcessor'
import {
  canForkSystemSession,
  isMatchingTurnGeneration,
} from './zhiweiTurnGuard'
import { createPendingSendSnapshot, executeSteerMessageAction, executeStopSessionAction } from './zhiweiTurnActions'

const ATTACH_DIR = 'uploads'

type SessionModelSwitch = { model?: PinnedModelRef }

export function useZhiweiChatController() {
  const { cluster: selectedCluster, namespaceOptions } = useApp()
  const auth = useAuth()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const message = useMessage()
  const confirm = useCdsConfirm()

  const userId = auth.me?.user?.id || auth.me?.user?.username || 'anonymous'
  const canBypassPermissions = Boolean(auth.isSuperAdmin)
  const canManageGovernance = Boolean(
    auth.isSuperAdmin ||
      auth.canAccess?.(['agent.settings.manage', 'agent.skill.manage'], { scopeLevel: 'platform' }),
  )
  const urlInit = useMemo(() => parseWorkbenchUrlParams(searchParams), [searchParams])
  // 深链指定的集群优先，推荐提示、聊天上下文和权限判断使用同一目标。
  const cluster = urlInit.cluster.trim() || selectedCluster
  const canChatInCluster = Boolean(
    auth.isSuperAdmin ||
      auth.canAccess?.('agent.chat', { cluster }),
  )
  const capQ = useApi(() => getAgentCapabilities(cluster), [userId, cluster], { enabled: canChatInCluster, resetKey: `ai-cap:${userId}:${cluster}` })
  const aiCap = capQ.data
  const allowPlatformShell = aiCap?.allow_platform_shell ?? Boolean(auth.isSuperAdmin)
  const hasWriteTools = aiCap?.has_write_tools
  const allowedPermissionModes = aiCap?.allowed_permission_modes
  const effectiveRoleSummary = aiCap?.effective_role_summary
  const authorizedNamespaces = aiCap?.authorized_namespaces
  const allNamespaces = aiCap?.all_namespaces
  const hostExecPolicy = aiCap?.host_exec_policy
  const hostExecTier0Policy = aiCap?.host_exec_tier0_policy
  const activeView: 'chat' | 'schedules' | 'models' | 'memory' = urlInit.view
  const skipAutoClaimRef = useRef<boolean>(urlInit.skipAutoClaim)

  const activeSessionId = useZhiweiStore((s) => s.activeSessionId)
  const splitSessionId = useZhiweiStore((s) => s.splitSessionId)
  const sessionsById = useZhiweiStore((s) => s.sessionsById)
  const pinnedSessionIds = useZhiweiStore((s) => s.pinnedSessionIds)
  const sidebarCollapsed = useZhiweiStore((s) => s.sidebarCollapsed)
  const storeActiveRuns = useZhiweiStore((s) => s.activeRuns)
  const globalBridgeActive = useGlobalAgentTelemetry((s) => s.bridgeActive)
  const globalActiveRuns = useGlobalAgentTelemetry((s) => s.activeRuns)
  const activeRuns = globalBridgeActive ? globalActiveRuns : storeActiveRuns
  const globalQuotaAlert = useZhiweiStore((s) => s.globalQuotaAlert)

  useEffect(() => {
    const store = useZhiweiStore.getState()
    store.setCurrentUser(userId)
    if (globalBridgeActive) {
      const telemetry = useGlobalAgentTelemetry.getState()
      store.setActiveRuns(telemetry.activeRuns)
      return telemetry.subscribeEvents((event, data, ts) => {
        useZhiweiStore.getState().applyGlobalEvent(event, data, ts)
      })
    }
    const disconnect = store.connectAgentEvents()
    return () => disconnect()
  }, [userId, globalBridgeActive])

  const providersQ = useApi(() => listAiProviders({ include_platform: true }), [userId])
  const providers = useMemo(
    () => (providersQ.data?.providers ?? []).filter((p) => p.enabled && (p.models ?? []).length > 0),
    [providersQ.data],
  )
  const retryProviders = providersQ.retry

  const {
    sessions,
    hasMoreSessions,
    loadingMoreSessions,
    setSessions,
    loadSessions,
    loadMoreSessions,
    removeSessionLocal,
  } = useAiSessionPaging()
  useEffect(loadSessions, [loadSessions])
  useEffect(() => {
    if (sessions.length > 0) useZhiweiStore.getState().upsertSessionMeta(sessions)
  }, [sessions])

  const [syncedUserId, setSyncedUserId] = useState<string | null>(null)
  const prefsSynced = syncedUserId === userId
  const syncUserPreferences = useCallback(() => {
    const syncForUser = userId
    return getUserAiPreferences()
      .then((prefs) => {
        const st = useZhiweiStore.getState()
        if (st.userId !== syncForUser) return
        st.syncUserPreferences(prefs)
      })
      .catch(() => {})
      .finally(() => {
        setSyncedUserId(syncForUser)
      })
  }, [userId])

  const reloadProviders = useCallback(() => {
    retryProviders()
    void syncUserPreferences()
  }, [retryProviders, syncUserPreferences])

  const lastSyncedTriggerUserRef = useRef<string | null>(null)
  useEffect(() => {
    if (providersQ.loading || lastSyncedTriggerUserRef.current === userId) return
    lastSyncedTriggerUserRef.current = userId
    void syncUserPreferences()
  }, [providersQ.loading, syncUserPreferences, userId])

  useEffect(() => {
    if (providersQ.loading || !prefsSynced) return
    const st = useZhiweiStore.getState()
    const blank = st.sessionsById[NEW_SESSION_ID]
    if (!blank || blank.modelLocked) return
    const hasValidPinned = Boolean(
      blank.pinnedModel &&
        providers.some(
          (p) =>
            p.id === blank.pinnedModel?.provider_id &&
            (p.models ?? []).some((m) => m.id === blank.pinnedModel?.model_id),
        ),
    )
    if (!hasValidPinned) {
      if (providers.length > 0) {
        const resolved = resolveBlankSessionModel(st.stickyPref, providers)
        if (resolved) st.setSessionModelSelection(NEW_SESSION_ID, resolved)
      } else if (blank.pinnedModel) {
        st.updateSessionRuntime(NEW_SESSION_ID, (prev) => ({
          ...prev,
          pinnedModel: null,
        }))
      }
    }
  }, [providersQ.loading, prefsSynced, providers])

  const { pendingTitleCount } = useMemo(() => classifyAiSessions(sessions), [sessions])
  const backfillStallRef = useRef<{ prevCount: number; stalls: number }>({ prevCount: -1, stalls: 0 })
  useEffect(() => {
    if (pendingTitleCount === 0 || providers.length === 0) {
      backfillStallRef.current = { prevCount: 0, stalls: 0 }
      return
    }
    const state = backfillStallRef.current
    if (state.prevCount === pendingTitleCount) state.stalls += 1
    else {
      state.prevCount = pendingTitleCount
      state.stalls = 0
    }
    if (state.stalls >= 3) return
    return startVisibilityPoll({ intervalMs: 3500, onTick: loadSessions, once: true })
  }, [pendingTitleCount, providers.length, sessions, loadSessions])

  const scheduleCounts = useGlobalAgentTelemetry((s) => s.scheduleCounts)
  const globalBackgroundPendingConfirms = useGlobalAgentTelemetry((s) => s.backgroundPendingConfirms)
  const setGlobalFocusedSessionId = useGlobalAgentTelemetry((s) => s.setFocusedSessionId)

  useEffect(() => {
    const focused = activeView === 'chat' && activeSessionId && activeSessionId !== NEW_SESSION_ID ? activeSessionId : null
    setGlobalFocusedSessionId(focused)
    return () => {
      setGlobalFocusedSessionId(null)
    }
  }, [activeView, activeSessionId, setGlobalFocusedSessionId])

  const [permMode, setPermMode] = useState<UiPermissionMode>(() => loadPermissionMode())
  const effectivePermMode = useMemo(
    () => normalizeUiPermissionMode(permMode, canBypassPermissions),
    [permMode, canBypassPermissions],
  )
  const [effortPulseNonce, setEffortPulseNonce] = useState(0)
  const [editFocusNonce, setEditFocusNonce] = useState(0)
  const [effortNote, setEffortNote] = useState('')
  const { pendingFiles, setPendingFiles, queuedError, setQueuedError, uploading, forSession, promoteUploads,
    attachedPathsBySession, setAttachedPathsBySession } = useSessionUploads(userId, activeSessionId)
  const [modelSwitches, setModelSwitches] = useState<Partial<Record<string, SessionModelSwitch>>>({})
  const [switchFor, setSwitchFor] = useState<number | null>(null)
  const [switchPid, setSwitchPid] = useState('')
  const [forking, setForking] = useState(false)
  const [seenArtifactVersionsBySession, setSeenArtifactVersionsBySession] = useState<
    Record<string, Record<string, string>>
  >({})

  const markArtifactSeen = useCallback((sessionId: string, path: string, versionKey?: string) => {
    if (!sessionId || !path || !versionKey) return
    setSeenArtifactVersionsBySession((prev) =>
      prev[sessionId]?.[path] === versionKey
        ? prev
        : { ...prev, [sessionId]: { ...(prev[sessionId] ?? {}), [path]: versionKey } },
    )
  }, [])

  const clearModelSwitch = useCallback((sid: string) => {
    setModelSwitches((prev) => {
      if (!prev[sid]) return prev
      const next = { ...prev }
      delete next[sid]
      return next
    })
  }, [])

  const {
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
  } = useZhiweiSessionLifecycle({
    activeSessionId,
    loadSessions,
    setSessions,
    onEffortNote: setEffortNote,
    onModelBindingCommitted: clearModelSwitch,
    onTurnRejected: (msg) => message.warning(msg),
  })

  const handledSearchRef = useRef<string | null>(null)
  useEffect(() => {
    const raw = searchParams.toString()
    if (providersQ.loading || raw === handledSearchRef.current) return
    const initial = handledSearchRef.current === null
    handledSearchRef.current = raw

    if (urlInit.sessionId) {
      if (initial || urlInit.sessionId !== activeSessionId) void loadSession(urlInit.sessionId)
    } else if (urlInit.isNew || urlInit.prompt) {
      if (urlInit.isNew) {
        useZhiweiMemoryEvents.getState().clearSession(NEW_SESSION_ID)
        useZhiweiStore.getState().startNewSession(providers)
      }
      if (urlInit.prompt) {
        const target = initial || urlInit.isNew ? NEW_SESSION_ID : activeSessionId
        useZhiweiStore.getState().setSessionDraftInput(target, urlInit.prompt)
      }
      setSearchParams(withoutDraftCommands(searchParams), { replace: true })
    } else if (initial && !skipAutoClaimRef.current && !urlInit.skipAutoClaim) {
      const runningList = Object.values(useZhiweiStore.getState().activeRuns)
      if (runningList.length === 1) void loadSession(runningList[0].session_id)
    }
  }, [searchParams, urlInit, activeSessionId, providersQ.loading, providers, loadSession, setSearchParams])

  useSyncChannel(
    useCallback(
      (evt) => {
        if (evt.type === 'ai_session_updated' || evt.type === 'ai_confirm_resolved') loadSessions()
      },
      [loadSessions],
    ),
  )

  const leaveSchedulesToChat = useCallback(
    (targetSid?: string) => {
      const curView = searchParams.get('view')
      if ((!curView || curView === 'chat') && targetSid === undefined) return
      const next = new URLSearchParams(searchParams)
      next.delete('view')
      if (targetSid) next.set('session', targetSid)
      else next.delete('session')
      next.delete('session_id')
      setSearchParams(next, { replace: true })
    },
    [searchParams, setSearchParams],
  )

  const setWorkbenchView = useCallback(
    (view: 'chat' | 'schedules' | 'models' | 'memory') => {
      const next = new URLSearchParams(searchParams)
      if (view === 'chat') {
        if (!next.has('view')) return
        next.delete('view')
      } else {
        if (next.get('view') === view) return
        next.set('view', view)
      }
      setSearchParams(next, { replace: true })
    },
    [searchParams, setSearchParams],
  )

  const openSchedulesView = useCallback(() => {
    if (searchParams.get('view') === 'schedules') return
    const next = new URLSearchParams(searchParams)
    next.set('view', 'schedules')
    setSearchParams(next, { replace: false })
  }, [searchParams, setSearchParams])

  const startNewSession = useCallback(() => {
    skipAutoClaimRef.current = true
    invalidatePendingLoads()
    leaveSchedulesToChat('')
    forSession(NEW_SESSION_ID).reset()
    useZhiweiMemoryEvents.getState().clearSession(NEW_SESSION_ID)
    clearModelSwitch(NEW_SESSION_ID)
    setEffortNote('')
    setSwitchFor(null)
    useZhiweiStore.getState().startNewSession(providers)
  }, [clearModelSwitch, invalidatePendingLoads, leaveSchedulesToChat, providers, forSession])

  const openSession = useCallback(
    (s: AiSession) => {
      leaveSchedulesToChat(s.id)
      setEffortNote('')
      setSwitchFor(null)
      void loadSession(s.id, s)
    },
    [leaveSchedulesToChat, loadSession],
  )
  const openSessionById = useCallback(
    (sid: string) => {
      if (!sid) return
      leaveSchedulesToChat(sid)
      setEffortNote('')
      setSwitchFor(null)
      void loadSession(sid)
    },
    [leaveSchedulesToChat, loadSession],
  )

  const stopSession = useCallback(
    async (sid: string, explicitTurnId?: string) => {
      await executeStopSessionAction(
        {
          getState: useZhiweiStore.getState,
          newSessionId: NEW_SESSION_ID,
          stopChatFn: stopChat,
          finishTurn,
          message,
        },
        sid,
        explicitTurnId,
      )
    },
    [finishTurn, message],
  )

  const resolveSessionMeta = useCallback(
    (sid: string): AiSession | null => {
      if (!sid || sid === NEW_SESSION_ID) return null
      const st = useZhiweiStore.getState()
      const cached = st.sessionMetaById[sid]
      if (cached && !cached._placeholder && st.sessionMetaVerifiedById[sid]) return cached
      return sessions.find((s) => s.id === sid && !s._placeholder) ?? null
    },
    [sessions],
  )

  const isSessionReadonlyLegacy = useCallback(
    (sid: string) => Boolean(sid && sid !== NEW_SESSION_ID && isLegacyReadonlySession(resolveSessionMeta(sid))),
    [resolveSessionMeta],
  )

  const steerMessage = useCallback(
    (targetSid: string, text: string, mode: SteerMode, explicitTurnId?: string, source?: 'draft' | 'staged'): Promise<boolean> =>
      executeSteerMessageAction(
        {
          getState: useZhiweiStore.getState,
          newSessionId: NEW_SESSION_ID,
          steerChatFn: steerChat,
          resolveSessionMeta,
          isSessionReadonlyLegacy,
          message,
        },
        targetSid,
        text,
        mode,
        explicitTurnId,
        source,
      ),
    [isSessionReadonlyLegacy, message, resolveSessionMeta],
  )

  const sendMessage = useCallback(
    async (
      targetSid: string,
      text: string,
      opts?: { overrideModel?: PinnedModelRef; continueFromMaxTurns?: boolean; allowModelSwitch?: boolean },
    ) => {
      const store = useZhiweiStore.getState()
      const rt = store.sessionsById[targetSid] ?? createEmptySessionRuntime(targetSid)
      const upload = forSession(targetSid)
      const { pendingFiles, uploading } = upload
      const modelSwitch = modelSwitches[targetSid]
      let msg = text.trim()
      if (targetSid !== NEW_SESSION_ID && !resolveSessionMeta(targetSid)) {
        message.warning('正在加载会话元信息，请稍后再发送（草稿与待上传附件已保留）')
        return
      }
      if (isSessionReadonlyLegacy(targetSid)) {
        message.warning('该历史会话为旧版引擎记录，仅支持只读查看，草稿与待上传附件已保留')
        return
      }
      if ((!msg && pendingFiles.length === 0) || rt.streaming || uploading || (rt.needsTakeover && store.activeRuns[targetSid])) return

      const isDirectShell = msg.startsWith('!') && msg.slice(1).trim().length > 0
      const activeModel = opts?.overrideModel ?? modelSwitch?.model ?? rt.pinnedModel ?? store.stickyPref.main
      if (!isDirectShell && (!activeModel?.provider_id || !activeModel?.model_id)) {
        message.warning('请先在下方选择或配置可用模型')
        return
      }

      upload.setQueuedError(null)
      let attachments: { path: string; size?: number; mime?: string }[] | undefined
      let realSid = targetSid
      const draftSnapshot = store.draftsById[targetSid] || text
      const filesSnapshot = pendingFiles.length > 0 ? [...pendingFiles] : []
      let uploadedPaths: string[] = []

      if (pendingFiles.length > 0) {
        upload.setUploading(true)
        try {
          if (realSid === NEW_SESSION_ID) {
            const created = await createAiSession()
            if (useZhiweiStore.getState().userId !== store.userId) return
            realSid = created.id
            store.upsertSessionMeta(created, { verified: true, authoritative: true })
            store.promoteNewSession(created.id)
            useZhiweiMemoryEvents.getState().migrateSessionKey(targetSid, realSid)
            useZhiweiPromptSuggestions.getState().migrateSessionKey(targetSid, realSid)
            promoteUploads(targetSid, realSid)
          }
          await mkdirAgentFile(realSid, ATTACH_DIR)
          const uploaded: { path: string; size?: number; mime?: string }[] = []
          for (const a of pendingFiles) {
            if (useZhiweiStore.getState().userId !== store.userId) return
            await uploadAgentFile(realSid, ATTACH_DIR, a.file)
            uploaded.push({
              path: `${ATTACH_DIR}/${a.file.name}`,
              size: a.file.size,
              mime: a.file.type || undefined,
            })
          }
          if (useZhiweiStore.getState().userId !== store.userId) return
          attachments = uploaded
          uploadedPaths = uploaded.map((u) => u.path)
          setAttachedPathsBySession((prev) => ({
            ...prev,
            [realSid]: [...new Set([...(prev[realSid] ?? []), ...uploadedPaths])],
          }))
        } catch (e) {
          const errText = (e as Error).message
          message.error('附件上传失败：' + errText)
          forSession(realSid).setQueuedError({ text: msg, error: errText })
          return
        } finally {
          forSession(realSid).setUploading(false)
        }
        forSession(realSid).setPendingFiles((cur) => cur.filter((item) => !filesSnapshot.includes(item)))
        const uploadedNames = attachments.map((u) => u.path).join(', ')
        if (!msg) msg = '请查看我上传的文件。'
        if (uploadedNames) msg = `${msg}\n\n[已上传附件至工作区：${uploadedNames}]`
      }

      const b = getBuf(realSid)
      b.lastUserMsg = msg
      b.delta = ''
      b.think = ''
      b.child = {}
      b.turnHasDenial = false
      b.artifactWrites = {}
      b.succeededWritePaths = {}
      b.turnStartedLocally = true
      b.rejectedTurnInProgress = false
      b.pendingSendSnapshot = createPendingSendSnapshot({
        draftText: draftSnapshot, userMsgText: msg, pendingFiles: filesSnapshot, uploadedPaths, realSid, setPendingFiles: forSession(realSid).setPendingFiles, setAttachedPathsBySession,
      })

      const baseline = snapshotWorkspaceBaseline(diskEntriesBySession[realSid] ?? [])
      const sentAt = Date.now()
      store.clearGlobalQuotaAlert()
      const lastAssistantTurnId = rt.messages.findLast((m) => m.role === 'assistant')?.turnId
      useZhiweiPromptSuggestions
        .getState()
        .invalidateSession(realSid, lastAssistantTurnId ?? rt.lastClosedTurnId ?? undefined)
      store.setSessionDraftInput(realSid, '')
      store.updateSessionRuntime(realSid, (prev) => ({
        ...prev,
        streaming: true,
        todos: [],
        todoSource: null,
        todoTurnId: null,
        activeTurnId: null,
        awaitingLocalTurnStart: true, needsTakeover: false, awaitingAttach: false, retryCount: 0,
        turnOrigin: 'local',
        maxTurnsPaused: null,
        quotaAlert: null,
        subagentFallback: null,
        subagents: {},
        turnSeq: prev.turnSeq + 1,
        turnBaselineFiles: baseline,
        turnWritePaths: [],
        messages: [
          ...prev.messages,
          { role: 'user', text: msg, tools: [], confirms: [] },
          {
            role: 'assistant',
            text: '',
            tools: [],
            confirms: [],
            blocks: [],
            streaming: true,
            startedAt: sentAt,
          },
        ],
      }))
      setEffortNote('')
      setSwitchFor(null)

      const subagentCfg = rt.pinnedSubagent
      const allowModelSwitch = !isDirectShell && Boolean(opts?.allowModelSwitch || modelSwitch?.model)
      const sidRef = { current: realSid }
      store.bindSessionStream(
        sidRef,
        (handlers) => streamChat({
          session_id: realSid === NEW_SESSION_ID ? undefined : realSid,
          message: msg,
          provider_id: activeModel?.provider_id,
          model_id: activeModel?.model_id,
          effort: activeModel?.effort,
          subagent_enabled: subagentCfg.enabled,
          subagent_follow_main: subagentCfg.enabled && !subagentCfg.provider_id ? true : undefined,
          subagent_provider_id: subagentCfg.enabled && subagentCfg.provider_id ? subagentCfg.provider_id : undefined,
          subagent_model_id: subagentCfg.enabled && subagentCfg.model_id ? subagentCfg.model_id : undefined,
          subagent_effort: subagentCfg.enabled ? subagentCfg.effort : undefined,
          continue_from_max_turns: opts?.continueFromMaxTurns || undefined,
          allow_model_switch: allowModelSwitch || undefined,
          permission_mode: effectivePermMode,
          context: { cluster, namespace: urlInit.namespace || undefined },
          attachments,
          memory_disabled: chatMemoryChoice(realSid),
        }, handlers),
        {
          onEvent: createEventHandler(sidRef),
          onEnd: () => onTransportEnd(sidRef.current),
        },
      )
    },
    [
      forSession, promoteUploads, setAttachedPathsBySession,
      modelSwitches,
      effectivePermMode,
      cluster,
      urlInit.namespace,
      getBuf,
      createEventHandler,
      onTransportEnd,
      diskEntriesBySession,
      isSessionReadonlyLegacy,
      resolveSessionMeta,
      message,
    ],
  )

  const handleRenameSession = useCallback(
    async (s: AiSession, nextTitle: string) => {
      const prevTitle = s.title
      const prevSource = s.title_source
      setSessions((prev) =>
        prev.map((item) => (item.id === s.id ? { ...item, title: nextTitle, title_source: 'manual' } : item)),
      )
      try {
        const updated = await renameAiSession(s.id, nextTitle)
        setSessions((prev) => prev.map((item) => (item.id === s.id ? updated : item)))
        setLoadedSessionMeta((prev) => ({ ...prev, [s.id]: updated }))
        publishSyncEvent({ type: 'ai_session_updated', sessionId: s.id })
      } catch (e) {
        setSessions((prev) =>
          prev.map((item) =>
            item.id === s.id ? { ...item, title: prevTitle, title_source: prevSource } : item,
          ),
        )
        message.error('重命名失败：' + (e as Error).message)
      }
    },
    [message, setSessions, setLoadedSessionMeta],
  )

  const handleDeleteSession = useCallback(
    (s: AiSession) => {
      confirm({
        title: '删除诊断会话',
        description: `确认永久删除会话「${formatSessionDisplayTitle(s) || s.id}」及其工作区产物？已保存的个人记忆会保留。此操作不可撤销。`,
        confirmLabel: '删除',
        variant: 'danger',
        cancelLabel: '取消',
        onConfirm: async () => {
          try {
            await deleteAiSession(s.id)
            if (s.id === activeSessionId) startNewSession()
            if (s.id === splitSessionId) useZhiweiStore.getState().setSplitSessionId(null)
            useZhiweiStore.getState().removeSessionMeta(s.id)
            useZhiweiMemoryEvents.getState().clearSession(s.id)
            useZhiweiPromptSuggestions.getState().invalidateSession(s.id)
            removeSessionLocal(s.id)
            loadSessions()
          } catch (e) {
            message.error((e as Error).message)
          }
        },
      })
    },
    [confirm, activeSessionId, splitSessionId, startNewSession, removeSessionLocal, loadSessions, message],
  )

  const handleForkSession = useCallback(
    async (sid: string) => {
      if (!sid || sid === NEW_SESSION_ID || forking) return
      setForking(true)
      try {
        const forked = await forkAiSession(sid)
        message.success('已转存为个人诊断会话')
        loadSessions()
        openSession(forked)
      } catch (e) {
        message.error('转存失败：' + (e as Error).message)
      } finally {
        setForking(false)
      }
    },
    [forking, message, loadSessions, openSession],
  )

  const updateUserAiPreferences = useCallback(
    (patch: Partial<UserAiPreferences>, opts?: { onlyPatch?: boolean }) => {
      if (opts?.onlyPatch) {
        return putUserAiPreferences(patch)
      }
      const payload = mergeUserAiPreferencesPayload(useZhiweiStore.getState().stickyPref, patch)
      return putUserAiPreferences(payload)
    },
    [],
  )

  const handlePickModel = useCallback(
    (sid: string, pid: string, mid?: string, preferredEffort?: Effort) => {
      if (isSessionReadonlyLegacy(sid)) return
      const store = useZhiweiStore.getState()
      const rt = store.sessionsById[sid]
      const modelSwitch = modelSwitches[sid]
      if (!rt || rt.streaming || (rt.modelLocked && !modelSwitch)) return
      const curEff = modelSwitch?.model?.effort ?? rt.pinnedModel?.effort ?? store.stickyPref.main?.effort ?? 'medium'
      const resolved = resolveProviderAndModelSelection(
        providers,
        pid,
        mid,
        curEff,
        (m) => (m?.effort_levels && m.effort_levels.length > 0 ? m.effort_levels : ['low', 'medium', 'high', 'max']),
        preferredEffort,
      )
      if (!resolved) return
      const ref: PinnedModelRef = {
        provider_id: resolved.providerId,
        model_id: resolved.modelId,
        effort: resolved.effort,
      }
      if (modelSwitch) {
        setModelSwitches((prev) => ({ ...prev, [sid]: { ...prev[sid], model: ref } }))
        return
      }
      store.setSessionModelSelection(sid, ref)
      void updateUserAiPreferences(
        {
          last_provider_id: ref.provider_id,
          last_model_id: ref.model_id,
          last_effort: ref.effort,
        },
        { onlyPatch: true },
      ).catch(() => {})
    },
    [providers, modelSwitches, updateUserAiPreferences, isSessionReadonlyLegacy],
  )

  const handlePickEffort = useCallback(
    (sid: string, nextEffort: Effort) => {
      if (isSessionReadonlyLegacy(sid)) return
      const store = useZhiweiStore.getState()
      const rt = store.sessionsById[sid]
      const modelSwitch = modelSwitches[sid]
      const current = modelSwitch?.model ?? rt?.pinnedModel
      if (!rt || rt.streaming || !current || current.effort === nextEffort) return
      const nextRef: PinnedModelRef = { ...current, effort: nextEffort }
      setEffortPulseNonce((n) => n + 1)
      if (modelSwitch) {
        setModelSwitches((prev) => ({ ...prev, [sid]: { ...prev[sid], model: nextRef } }))
        return
      }
      if (rt.modelLocked) {
        store.setSessionModelSelection(sid, nextRef, { force: true })
        return
      }
      store.setSessionModelSelection(sid, nextRef)
      void updateUserAiPreferences(
        {
          last_provider_id: nextRef.provider_id,
          last_model_id: nextRef.model_id,
          last_effort: nextRef.effort,
        },
        { onlyPatch: true },
      ).catch(() => {})
    },
    [modelSwitches, updateUserAiPreferences, isSessionReadonlyLegacy],
  )

  const sessionMetaVerifiedById = useZhiweiStore((s) => s.sessionMetaVerifiedById)
  const activeSessionObj =
    (loadedSessionMeta[activeSessionId] && !loadedSessionMeta[activeSessionId]._placeholder && sessionMetaVerifiedById[activeSessionId]
      ? loadedSessionMeta[activeSessionId]
      : null) ??
    sessions.find((s) => s.id === activeSessionId && !s._placeholder) ??
    null
  const canForkActiveSession = canForkSystemSession({
    isSuperAdmin: auth.isSuperAdmin,
    canAccess: auth.canAccess,
    session: activeSessionObj,
    fallbackCluster: cluster,
  })
  const activeRuntime = sessionsById[activeSessionId] ?? createEmptySessionRuntime(activeSessionId)
  const attachedPaths = useMemo(() => attachedPathsBySession[activeSessionId] ?? [], [attachedPathsBySession, activeSessionId])
  const activeModelSwitch = modelSwitches[activeSessionId]
  const effectiveModelLocked = activeRuntime.modelLocked && !activeModelSwitch
  const selectedModel = activeModelSwitch?.model ?? activeRuntime.pinnedModel
  const activePanelData = useMemo(
    () => buildSessionPanelData(activeRuntime, diskEntriesBySession[activeSessionId] ?? [], attachedPaths),
    [activeRuntime, diskEntriesBySession, activeSessionId, attachedPaths],
  )
  const classifiedOutputs = useMemo(() => {
    const writeSet = new Set(activeRuntime.turnWritePaths)
    if (activeRuntime.liveWrite?.streaming && activeRuntime.liveWrite.path) {
      const rel = normalizeWorkspacePath(activeRuntime.liveWrite.path)
      if (rel && !rel.startsWith('uploads/')) writeSet.add(rel)
    }
    const historicalSets = activeRuntime.turnBaselineFiles === null
      ? computeHistoricalTurnWriteSets(activeRuntime.messages, activeRuntime.turnDeliverablesByMsgIdx)
      : null
    return classifyTurnOutputs({
      outputs: activePanelData.outputs, baseline: activeRuntime.turnBaselineFiles, currentTurnWritePaths: writeSet,
      seenVersions: seenArtifactVersionsBySession[activeSessionId] ?? {},
      latestTurnPaths: historicalSets?.latestTurnPaths, firstWriteInLatestTurnPaths: historicalSets?.firstWriteInLatestTurnPaths,
    })
  }, [activePanelData.outputs, activeRuntime.turnBaselineFiles, activeRuntime.turnWritePaths, activeRuntime.liveWrite, activeRuntime.messages, activeRuntime.turnDeliverablesByMsgIdx, seenArtifactVersionsBySession, activeSessionId])
  const usageMetrics = useMemo(
    () => computeSessionUsageMetrics(activeRuntime.messages, activeSessionId, sessions, activeSessionObj),
    [activeRuntime.messages, activeSessionId, sessions, activeSessionObj],
  )

  const confirmSwitch = useCallback(
    (sid: string) => {
      if (isSessionReadonlyLegacy(sid)) return
      const rt = useZhiweiStore.getState().sessionsById[sid]
      const curEff = rt?.pinnedModel?.effort ?? 'medium'
      const resolved = resolveProviderAndModelSelection(
        providers,
        switchPid,
        undefined,
        curEff,
        (m) => (m?.effort_levels && m.effort_levels.length > 0 ? m.effort_levels : ['low', 'medium', 'high', 'max']),
      )
      if (!resolved) return
      const b = getBuf(sid)
      const lastUserText = b.lastUserMsg || rt?.messages.findLast((entry) => entry.role === 'user')?.text || ''
      if (!lastUserText.trim() || rt?.streaming) return
      const replacement = {
        provider_id: resolved.providerId,
        model_id: resolved.modelId,
        effort: resolved.effort,
      }
      void sendMessage(sid, lastUserText, {
        overrideModel: replacement,
        allowModelSwitch: true,
      })
    },
    [providers, switchPid, getBuf, sendMessage, isSessionReadonlyLegacy],
  )

  const handleConfirmDecided = useCallback(
    (
      sid: string,
      tid: string,
      decision: 'allow' | 'allow_always' | 'deny',
      reason?: string,
      answers?: Record<string, string>,
      expectedTurnId?: string,
      expectedTurnSeq?: number,
    ) => {
      const store = useZhiweiStore.getState()
      const rt = store.sessionsById[sid]
      if (
        !isMatchingTurnGeneration({
          activeTurnId: rt?.activeTurnId,
          expectedTurnId,
          activeTurnSeq: rt?.turnSeq,
          expectedTurnSeq,
        })
      ) {
        return
      }
      applyConfirmSideEffectsOnBuf(sid, getBuf(sid), tid, decision)
      store.updateSessionRuntime(sid, (prev) => ({
        ...prev,
        messages: prev.messages.map((m) => settleConfirmInMessage(m, tid, decision, Date.now(), reason, answers, expectedTurnId)),
      }))
    },
    [getBuf],
  )

  const markConfirmStale = useCallback(
    (sid: string, tid: string, expectedTurnId?: string, expectedTurnSeq?: number) => {
      const store = useZhiweiStore.getState()
      const rt = store.sessionsById[sid]
      if (
        !isMatchingTurnGeneration({
          activeTurnId: rt?.activeTurnId,
          expectedTurnId,
          activeTurnSeq: rt?.turnSeq,
          expectedTurnSeq,
        })
      ) {
        return
      }
      applyConfirmSideEffectsOnBuf(sid, getBuf(sid), tid, 'timeout')
      store.updateSessionRuntime(sid, (prev) => ({
        ...prev,
        messages: prev.messages.map((m) => settleConfirmInMessage(m, tid, 'timeout', Date.now(), undefined, undefined, expectedTurnId)),
      }))
    },
    [getBuf],
  )

  const handleExperiencePublished = useCallback(
    (sid: string, updated: TroubleshootingExperience) => {
      useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => ({
        ...prev,
        proposedExperiences: prev.proposedExperiences.map((e) => (e.id === updated.id ? updated : e)),
      }))
      message.success('已发布到全局排障经验库')
    },
    [message],
  )

  const handleDownloadFile = useCallback(
    (sid: string, targetPath: string) => {
      if (!sid || sid === NEW_SESSION_ID || !targetPath) return
      const fileName = targetPath.split('/').pop() ?? targetPath
      downloadAgentFile(sid, targetPath, fileName, false).catch((e) => message.error((e as Error).message))
    },
    [message],
  )

  return {
    cluster, urlInit, namespaceOptions: namespaceOptions.map((o) => o.v).filter(Boolean),
    canBypassPermissions, canManageGovernance, canChatInCluster, canForkActiveSession,
    allowPlatformShell, hasWriteTools, allowedPermissionModes, effectiveRoleSummary, authorizedNamespaces, allNamespaces, hostExecPolicy, hostExecTier0Policy,
    isSessionReadonlyLegacy, isActiveSessionReadonlyLegacy: isSessionReadonlyLegacy(activeSessionId),
    activeView, switchSession: (sid: string) => useZhiweiStore.getState().switchSession(sid),
    providers, providersLoading: providersQ.loading, providersError: providersQ.error,
    sessions, hasMoreSessions, loadingMoreSessions,
    activeSessionId, activeSessionObj, activeRuntime, effectiveModelLocked, selectedModel,
    activePanelData, classifiedOutputs, markArtifactSeen,
    turnDeliverablesByMsgIdx: activeRuntime.turnDeliverablesByMsgIdx, activeArtifactNonce,
    splitSessionId, sessionsById, loadedSessionMeta, pinnedSessionIds, sidebarCollapsed,
    activeRuns, globalQuotaAlert, usageMetrics, effectivePermMode, effortNote, effortPulseNonce,
    editFocusNonce, setEditFocusNonce, pendingFiles, setPendingFiles, attachedPaths, uploading,
    queuedError, setQueuedError, historyLoading: Boolean(historyLoadingIds[activeSessionId]),
    scheduleCounts, globalBackgroundPendingConfirms, switchFor, setSwitchFor, switchPid, setSwitchPid, forking,
    isSystemActiveSession: Boolean(activeSessionObj && (isInvestigateSession(activeSessionObj) || isScheduleSession(activeSessionObj))),
    loadSessions,
    retryLoadSession: (sid: string) => {
      const sess = loadedSessionMeta[sid] ?? sessions.find((s) => s.id === sid)
      void loadSession(sid, sess, { force: true })
    },
    reloadProviders, loadMoreSessions, startNewSession, openSession, openSessionById, stopSession, steerMessage, sendMessage,
    handleRenameSession, handleDeleteSession, handleForkSession, handlePickModel, handlePickEffort,
    unlockSessionModelSwitch: (sid: string) => {
      if (!sid || isSessionReadonlyLegacy(sid)) return
      setModelSwitches((prev) => (prev[sid] ? prev : { ...prev, [sid]: {} }))
    },
    pickPermMode: (m: PermissionMode) => {
      const next = normalizeUiPermissionMode(m, canBypassPermissions)
      setPermMode(next)
      savePermissionMode(next)
    },
    confirmSwitch, handleConfirmDecided, markConfirmStale,
    handleExperiencePublished, handleDownloadFile, openSchedulesView,
    setWorkbenchView, bumpArtifactNonce,
    setSidebarCollapsed: (c: boolean) => useZhiweiStore.getState().setSidebarCollapsed(c),
    togglePinnedSession: (sid: string) => useZhiweiStore.getState().togglePinnedSession(sid),
    toggleSplitSession: (sid: string) => {
      const store = useZhiweiStore.getState()
      const opening = store.splitSessionId !== sid
      store.toggleSplitSession(sid)
      if (opening) void loadSession(sid, undefined, { activate: false })
    },
    setSplitSessionId: (sid: string | null) => useZhiweiStore.getState().setSplitSessionId(sid),
    setDraftInput: (sid: string, val: string) => useZhiweiStore.getState().setSessionDraftInput(sid, val),
    navigate,
  }
}
