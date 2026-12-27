import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { LayoutGroup, motion } from 'motion/react'
import { normalizeWorkspacePath } from '../../lib/aiInspectorModel'
import { SPRING_PANEL } from '../../lib/motion'
import { describeTool } from '../../lib/toolLabel'
import { NEW_SESSION_ID, createEmptySessionRuntime, useZhiweiStore } from '../../stores/useZhiweiStore'
import { useSessionMemoryPolicy } from './useSessionMemoryPolicy'
import { ArtifactPanel } from '../../components/ai/ArtifactPanel'
import { ArtifactsSplitPaneResizer } from '../../components/ai/ArtifactsSplitPaneResizer'
import { SchedulesWorkbench } from '../../components/ai/schedules/SchedulesWorkbench'
import { ErrorState } from '../../components/ui'
import { Toaster } from '../../components/ui/sonner'
import { useMessage } from '../../components/ui/use-message'
import { MemoryAndExperiencePanel, ModelsAndQuotaPanel } from './settings'
import type { MemoryLayerTab } from './settings'
import { MissionRail } from './MissionRail'
import type { WorkbenchSection } from './MissionRail'
import { OpsBriefingHero, OpsBriefingTemplates } from './OpsBriefingEmptyState'
import { QuotaExhaustedBanner } from './QuotaExhaustedBanner'
import { ZhiweiComposer } from './ZhiweiComposer'
import { ZhiweiFloatingHud } from './ZhiweiFloatingHud'
import { ZhiweiHeader } from './ZhiweiHeader'
import type { InspectorTab } from './ZhiweiInspectorPanel'
import { ZhiweiShortcutsDialog } from './ZhiweiShortcutsDialog'
import { ZhiweiSplitColumn } from './ZhiweiSplitColumn'
import { ZhiweiStageBanners, EmbeddedSectionShell, PendingApprovalAnchor, SessionStageSkeleton } from './ZhiweiStageChrome'
import { ZhiweiThread } from './ZhiweiThread'
import { useZhiweiChatController } from './useZhiweiChatController'
import { canSendTurnControl, resolveEffectiveControlTurnId } from './zhiweiTurnGuard'
import { resolveInspectorSubagents } from './workbenchModel'
import { useInspectorDockPref } from './useInspectorDockPref'
import { ZhiweiLiveRunStrip } from './ZhiweiStatusPreview'
import {
  HUD_LAYOUT,
  deriveInspectorSignals,
  pickAutoPopDeliverable,
  resolveFloatingHudMode,
  resolveLiveFocusSummary,
} from './zhiweiHudModel'
import type { HudUserPref } from './zhiweiHudModel'

const SUMMARIZE_NOW_PROMPT =
  '请停止进一步工具探索，立刻基于目前已经收集到的线索和证据，给出根因分析与处置建议汇总。'

export interface ZhiweiWorkspaceProps {
  /** Optional embedded panel override for 「模型与额度」 */
  modelsPanel?: ReactNode
  /** Optional embedded panel override for 「记忆与经验」 */
  memoryPanel?: ReactNode
  /** Controlled active section ('chat' | 'models' | 'memory') */
  activeSection?: WorkbenchSection
  onActiveSectionChange?: (section: WorkbenchSection) => void
}

export function ZhiweiWorkspace({
  modelsPanel,
  memoryPanel,
  activeSection: controlledSection,
  onActiveSectionChange,
}: ZhiweiWorkspaceProps) {
  const message = useMessage()
  const ctrl = useZhiweiChatController()
  const { memoryDisabled, toggleMemory } = useSessionMemoryPolicy(ctrl.activeSessionId)

  const activeSection = controlledSection ?? (ctrl.activeView === 'schedules' ? 'chat' : ctrl.activeView)
  const setActiveSection = (next: WorkbenchSection) => {
    onActiveSectionChange?.(next)
    if (!controlledSection) {
      ctrl.setWorkbenchView(next)
    }
  }
  const [memoryInitialTab, setMemoryInitialTab] = useState<MemoryLayerTab>('personal')
  const openMemorySection = (tab: MemoryLayerTab = 'personal') => {
    setMemoryInitialTab(tab)
    setActiveSection('memory')
  }

  const [isCompactViewport, setIsCompactViewport] = useState<boolean>(() =>
    typeof window !== 'undefined' ? window.innerWidth < HUD_LAYOUT.COMPACT_BREAKPOINT : false,
  )
  const [mobileSidebarOpen, setMobileSidebarOpen] = useState(false)
  const stageAreaRef = useRef<HTMLDivElement | null>(null)
  const [stageWidth, setStageWidth] = useState<number>(() =>
    typeof window !== 'undefined'
      ? Math.max(360, window.innerWidth - (ctrl.sidebarCollapsed ? 0 : HUD_LAYOUT.RAIL_WIDTH))
      : 1280,
  )
  const [hudPref, setHudPref] = useState<HudUserPref>('auto')
  const [compactDrawerOpen, setCompactDrawerOpen] = useState(false)
  const [inspectorTab, setInspectorTab] = useState<InspectorTab>('situation')
  const [selectedArtifactPath, setSelectedArtifactPath] = useState<string | null>(null)
  const [previewExpanded, setPreviewExpanded] = useState(false)
  const [editingArtifact, setEditingArtifact] = useState(false)
  const [selectedByUser, setSelectedByUser] = useState(false)
  const [pendingSwitchNotice, setPendingSwitchNotice] = useState<{ path: string; label: string } | null>(
    null,
  )
  const [pillHintPath, setPillHintPath] = useState<string | null>(null)
  const [focusedSubagentId, setFocusedSubagentId] = useState<string | null>(null)
  const autoPoppedKeysRef = useRef<Set<string>>(new Set())
  const [modelPickerOpen, setModelPickerOpen] = useState(false)
  const [shortcutsOpen, setShortcutsOpen] = useState(false)

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      const target = e.target as HTMLElement | null
      const inEditable = Boolean(
        target &&
          (target.tagName === 'INPUT' ||
            target.tagName === 'TEXTAREA' ||
            target.tagName === 'SELECT' ||
            target.isContentEditable),
      )
      const isCmdShiftSlash = (e.metaKey || e.ctrlKey) && e.shiftKey && e.key === '/'
      const isPlainQuestion = !e.metaKey && !e.ctrlKey && !e.altKey && !inEditable && e.key === '?'
      if (isCmdShiftSlash || isPlainQuestion) {
        e.preventDefault()
        setShortcutsOpen((prev) => !prev)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])

  useEffect(() => {
    if (typeof window === 'undefined') return
    const onResize = () => setIsCompactViewport(window.innerWidth < HUD_LAYOUT.COMPACT_BREAKPOINT)
    window.addEventListener('resize', onResize, { passive: true })
    return () => window.removeEventListener('resize', onResize)
  }, [])

  const { activeSessionId, activeRuntime, activePanelData, activeView, classifiedOutputs, markArtifactSeen } = ctrl
  const [prevSessionId, setPrevSessionId] = useState(activeSessionId)
  if (prevSessionId !== activeSessionId) {
    setPrevSessionId(activeSessionId)
    setHudPref('auto')
    setCompactDrawerOpen(false)
    setPreviewExpanded(false)
    setEditingArtifact(false)
    setInspectorTab('situation')
    setSelectedArtifactPath(null)
    setSelectedByUser(false)
    setPendingSwitchNotice(null)
    setPillHintPath(null)
    setFocusedSubagentId(null)
  }

  useEffect(() => {
    autoPoppedKeysRef.current = new Set()
  }, [activeSessionId])

  useEffect(() => {
    const el = stageAreaRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const measure = () => {
      const w = el.getBoundingClientRect().width
      if (w > 0) setStageWidth(w)
    }
    measure()
    const ro = new ResizeObserver((entries) => {
      for (const entry of entries) {
        const w = entry.contentRect.width
        if (w > 0) setStageWidth(w)
      }
    })
    ro.observe(el)
    return () => ro.disconnect()
  }, [ctrl.activeView, activeSection])

  const activeQuotaAlert = activeRuntime.quotaAlert ?? ctrl.globalQuotaAlert
  const pendingConfirmCount = activeRuntime.messages.reduce((acc, m) => acc + m.confirms.filter((cf) => cf.status === 'pending').length, 0)
  const firstPendingConfirm = activeRuntime.messages.flatMap((m) => m.confirms).find((cf) => cf.status === 'pending')
  const pendingConfirmLabel = firstPendingConfirm ? describeTool(firstPendingConfirm.name, firstPendingConfirm.input).text : undefined

  // 右侧态势：刷新或打开历史后没有直播子代理时，按最近一轮持久化的 Agent/Task 调用重建。
  const { subagents: liveSubagents, messages: activeMessages, streaming: activeStreaming } = activeRuntime
  const inspectorSubagents = useMemo(() => resolveInspectorSubagents(liveSubagents, activeMessages, activeStreaming), [liveSubagents, activeMessages, activeStreaming])
  const signals = deriveInspectorSignals({
    streaming: activeStreaming, pendingConfirmCount, todos: activeRuntime.todos, subagents: inspectorSubagents,
    outputs: classifiedOutputs, liveWrite: activeRuntime.liveWrite, connectorCount: activePanelData.connectors.length, refCount: activePanelData.refs.length,
  })
  const focusSummary = resolveLiveFocusSummary({
    streaming: activeStreaming, pendingConfirmCount, pendingConfirmLabel, todos: activeRuntime.todos, subagents: inspectorSubagents,
    timeline: activePanelData.timeline, liveWrite: activeRuntime.liveWrite, outputs: classifiedOutputs, describeToolLabel: (name, input) => describeTool(name, input).text,
  })

  const splitSessionActive = Boolean(ctrl.splitSessionId && ctrl.splitSessionId !== activeSessionId)
  const hudState = resolveFloatingHudMode({
    stageWidth, isCompactViewport, splitSessionActive, hasSelectedArtifact: Boolean(selectedArtifactPath),
    hasInspectorData: signals.hasInspectorData, hasLivePillSignal: signals.statusCardSignal, drawerOpen: compactDrawerOpen, userPref: hudPref,
  })
  const isEmptyStage = !ctrl.providersLoading && !ctrl.providersError && !ctrl.historyLoading && activeRuntime.messages.length === 0
  const rightPaneOpen = hudState.mode === 'artifact-stage' || hudState.mode === 'floating-card'
  const sessionSynced = prevSessionId === activeSessionId

  const dock = useInspectorDockPref({
    sessionId: activeSessionId, turnSeq: activeRuntime.turnSeq, liveTurn: activeRuntime.turnBaselineFiles !== null,
    streaming: activeRuntime.streaming, enabled: sessionSynced && activeSection === 'chat' && activeView !== 'schedules',
    substantiveSignal: signals.substantiveSignal,
    hasTurnContent: activeRuntime.todos.length > 0 || Object.keys(activeRuntime.subagents).length > 0,
    stageWidth, isCompactViewport, splitSessionActive, rightPaneOpen: hudPref === 'expanded' || Boolean(selectedArtifactPath),
    inspectorVisible: sessionSynced && hudState.mode === 'floating-card', onAutoDock: () => setHudPref('expanded'),
  })
  const { markAutoShown, markDismissed, dismissedThisTurn } = dock

  // 用户显式固定/展开（expanded）后，切到非空会话或离开空态时自动恢复停靠。
  if (sessionSynced && activeSection === 'chat' && activeView !== 'schedules' && !isEmptyStage && activeRuntime.messages.length > 0 && hudState.canDock && dock.persistedPref === 'expanded' && hudPref === 'auto' && !selectedArtifactPath && !dismissedThisTurn) {
    setHudPref('expanded')
  }
  if (hudState.canDock && compactDrawerOpen) setCompactDrawerOpen(false)

  useEffect(() => {
    if (activeSection !== 'chat' || activeView === 'schedules') return
    if (activeRuntime.turnBaselineFiles === null && !activeRuntime.streaming) return
    const decision = pickAutoPopDeliverable({
      outputs: classifiedOutputs,
      stageWidth,
      isCompactViewport,
      splitSessionActive,
      selectedArtifactPath,
      selectedByUser,
      currentTurnSeq: activeRuntime.turnSeq,
      dismissedAutoPopTurnSeq: dismissedThisTurn ? activeRuntime.turnSeq : null,
      alreadyAutoPoppedKeys: autoPoppedKeysRef.current,
    })
    if (decision.action === 'none') return
    autoPoppedKeysRef.current.add(`${activeRuntime.turnSeq}:${decision.path}`)
    if (decision.action === 'open') {
      markAutoShown()
      setSelectedArtifactPath(decision.path)
      setSelectedByUser(false)
      setPendingSwitchNotice(null)
      setPillHintPath(null)
      markArtifactSeen(activeSessionId, decision.path, decision.versionKey)
    } else if (decision.action === 'notify-tab') {
      setPendingSwitchNotice({
        path: decision.path,
        label: decision.path.split('/').pop() ?? decision.path,
      })
    } else if (decision.action === 'pill-hint') {
      setPillHintPath(decision.path)
    }
  }, [
    activeSection,
    activeView,
    classifiedOutputs,
    markArtifactSeen,
    activeSessionId,
    activeRuntime.turnBaselineFiles,
    activeRuntime.streaming,
    activeRuntime.turnSeq,
    stageWidth,
    isCompactViewport,
    splitSessionActive,
    selectedArtifactPath,
    selectedByUser,
    dismissedThisTurn,
    markAutoShown,
  ])

  const closeArtifactPanel = () => {
    setPreviewExpanded(false)
    if (selectedByUser && selectedArtifactPath) {
      // 手选文件更新时不参与自动弹出。关闭后也不应在同一轮重新打开它。
      autoPoppedKeysRef.current.add(`${activeRuntime.turnSeq}:${selectedArtifactPath}`)
    } else {
      markDismissed()
    }
    setSelectedArtifactPath(null)
    setSelectedByUser(false)
    setPendingSwitchNotice(null)
  }

  // 正在查看的文件从流式内容切换到落盘版本时，沿用已读状态。
  useEffect(() => {
    if (!selectedArtifactPath || activeSection !== 'chat' || activeView === 'schedules') return
    const current = classifiedOutputs.find((file) => file.path === selectedArtifactPath)
    if (current?.unread && !current.streaming) {
      markArtifactSeen(activeSessionId, current.path, current.versionKey)
    }
  }, [selectedArtifactPath, activeSection, activeView, classifiedOutputs, activeSessionId, markArtifactSeen])

  const handleEditingChange = useCallback((editing: boolean) => {
    setEditingArtifact(editing)
    if (editing) setSelectedByUser(true)
  }, [])

  const canLeavePreview = () => {
    if (!editingArtifact) return true
    message.info('请先保存或取消当前文件的编辑')
    return false
  }

  const openArtifact = (rawPath: string, byUser = true) => {
    if (!canLeavePreview()) return
    const trimmed = rawPath.trim()
    if (!trimmed) {
      closeArtifactPanel()
      return
    }
    const norm = normalizeWorkspacePath(trimmed) || trimmed
    const matched = ctrl.classifiedOutputs.find(
      (o) => o.path === norm || o.path === trimmed || normalizeWorkspacePath(o.path) === norm,
    )
    const resolvedPath = matched?.path ?? norm
    setSelectedArtifactPath(resolvedPath)
    setSelectedByUser(byUser)
    setPendingSwitchNotice(null)
    setPillHintPath(null)
    if (matched) {
      ctrl.markArtifactSeen(activeSessionId, matched.path, matched.versionKey)
    }
  }

  const sessionIdProp = activeSessionId === NEW_SESSION_ID ? '' : activeSessionId
  const openSidebar = () =>
    isCompactViewport ? setMobileSidebarOpen(true) : ctrl.setSidebarCollapsed(false)
  const startNewChat = () => {
    setActiveSection('chat')
    ctrl.startNewSession()
  }
  // 用户收起右栏后，本轮不再自动停靠或自动弹出产物；按会话记录，切回来仍算数。
  const focusSplitTriggerIfLost = () => {
    requestAnimationFrame(() => {
      if (typeof document !== 'undefined' && (!document.activeElement || document.activeElement === document.body)) {
        stageAreaRef.current?.querySelector<HTMLElement>('[data-split-trigger]')?.focus({ preventScroll: true })
      }
    })
  }
  const collapseRightPanel = () => {
    setHudPref('auto')
    setCompactDrawerOpen(false)
    markDismissed()
    focusSplitTriggerIfLost()
  }

  const showInspector = (manual = false) => {
    if (hudState.canDock) {
      setHudPref('expanded')
      if (manual) dock.rememberPref('expanded')
    } else {
      setCompactDrawerOpen(true)
    }
  }
  // manual：头部开关或检视台收起写入持久偏好；抽屉开关与 /workspace 命令不写。
  const handleToggleRight = (manual = false) => {
    if (hudState.mode === 'artifact-stage') {
      if (!canLeavePreview()) return
      closeArtifactPanel()
      collapseRightPanel()
      if (manual && hudState.canDock) dock.rememberPref('collapsed')
      return
    }
    if (hudState.mode === 'floating-card') {
      if (hudState.dockedCard) {
        collapseRightPanel()
        if (manual) dock.rememberPref('collapsed')
      } else {
        setCompactDrawerOpen(false)
      }
      return
    }
    showInspector(manual)
  }

  const openSituation = (subId?: string) => {
    if (!canLeavePreview()) return
    if (selectedArtifactPath) closeArtifactPanel()
    if (subId) setFocusedSubagentId(subId)
    setInspectorTab('situation')
    showInspector()
  }
  const statusPreview = {
    summary: focusSummary,
    streaming: activeStreaming,
    todos: activeRuntime.todos,
    subagents: inspectorSubagents,
    outputs: classifiedOutputs,
    connectors: activePanelData.connectors,
    canDock: hudState.canDock,
    isCompactViewport,
    stageWidth,
    splitSessionActive,
    onPreviewOpen: dock.markSeen,
    onOpenInspector: () => {
      showInspector(true)
      dock.markSeen()
    },
    onSelectArtifact: (path: string) => openArtifact(path, true),
  }

  const hasBackgroundPendingConfirm =
    ctrl.globalBackgroundPendingConfirms > 0 ||
    Object.values(ctrl.activeRuns).some(
      (r) => r.pending_confirms > 0 && (ctrl.activeView !== 'chat' || r.session_id !== activeSessionId),
    )

  const activeModelRef = ctrl.selectedModel ?? {
    provider_id: '',
    model_id: '',
    effort: 'medium' as const,
  }

  const knownWorkspaceFiles = [
    ...new Set([
      ...activePanelData.outputs.map((o) => o.path),
      ...activePanelData.refs.filter((r) => r.clickable !== false).map((r) => r.path),
    ]),
  ]

  const prevEmptyStageRef = useRef(isEmptyStage)
  const [stageTransitioning, setStageTransitioning] = useState(false)
  useEffect(() => {
    if (prevEmptyStageRef.current !== isEmptyStage) {
      prevEmptyStageRef.current = isEmptyStage
      setStageTransitioning(true)
      const timer = window.setTimeout(() => setStageTransitioning(false), 380)
      return () => window.clearTimeout(timer)
    }
  }, [isEmptyStage])

  const showLiveStrip = !isEmptyStage && signals.liveStripSignal && !rightPaneOpen

  const activeTargetTurnId = resolveEffectiveControlTurnId(activeRuntime, ctrl.activeRuns[activeSessionId])
  const needsTakeover = activeRuntime.needsTakeover && Boolean(ctrl.activeRuns[activeSessionId])
  const addPendingFiles = (files: File[]) => {
    if (activeSessionId !== NEW_SESSION_ID && !ctrl.activeSessionObj) {
      message.warning('正在加载会话元信息，请稍后再添加附件')
      return
    }
    if (ctrl.isActiveSessionReadonlyLegacy) {
      message.warning('该历史会话为旧版引擎记录，仅支持只读查看，无法上传附件')
      return
    }
    ctrl.setPendingFiles((prev) => [
      ...prev,
      ...files.map((file) => ({ key: `${file.name}-${file.size}-${file.lastModified}-${Math.random().toString(36).slice(2, 7)}`, file })),
    ])
  }
  const handleComposerCommand = (cmd: string) => {
    if (cmd === 'new') ctrl.startNewSession()
    else if (cmd === 'workspace') handleToggleRight()
    else if (cmd === 'ask') { ctrl.pickPermMode('default'); message.info('已切换至「请求批准」模式') }
    else if (cmd === 'auto') { ctrl.pickPermMode('auto'); message.info('已切换至「帮我批准」模式') }
  }
  const composer = (
    <ZhiweiComposer
      onSubmit={(t) => void ctrl.sendMessage(activeSessionId, t)}
      onSteer={(t, mode, source) => ctrl.steerMessage(activeSessionId, t, mode, activeTargetTurnId, source)}
      steerQueue={activeRuntime.steerQueue}
      followUpQueue={activeRuntime.followUpQueue}
      onCancel={() => void ctrl.stopSession(activeSessionId, activeTargetTurnId)}
      streaming={activeRuntime.streaming || Boolean(needsTakeover)}
      hasMessages={!isEmptyStage}
      turnId={activeTargetTurnId}
      readOnly={ctrl.isActiveSessionReadonlyLegacy}
      providersLoading={ctrl.providersLoading}
      providers={ctrl.providers}
      providerId={activeModelRef.provider_id}
      modelId={activeModelRef.model_id}
      effort={activeModelRef.effort}
      effortPulseNonce={ctrl.effortPulseNonce}
      modelLocked={ctrl.effectiveModelLocked}
      onUnlockModelSwitch={() => ctrl.unlockSessionModelSwitch(activeSessionId)}
      modelPickerOpen={modelPickerOpen}
      onModelPickerOpenChange={setModelPickerOpen}
      onPickModel={(pid, mid) => ctrl.handlePickModel(activeSessionId, pid, mid)}
      onPickEffort={(eff) => ctrl.handlePickEffort(activeSessionId, eff)}
      usageMetrics={ctrl.usageMetrics}
      permissionMode={ctrl.effectivePermMode}
      canBypassPermissions={ctrl.canBypassPermissions}
      allowedPermissionModes={ctrl.allowedPermissionModes}
      allowPlatformShell={ctrl.allowPlatformShell}
      hasWriteTools={ctrl.hasWriteTools}
      effectiveRoleSummary={ctrl.effectiveRoleSummary}
      authorizedNamespaces={ctrl.authorizedNamespaces}
      allNamespaces={ctrl.allNamespaces}
      hostExecPolicy={ctrl.hostExecPolicy}
      hostExecTier0Policy={ctrl.hostExecTier0Policy}
      onChangePermissionMode={ctrl.pickPermMode}
      attachments={ctrl.pendingFiles}
      uploading={ctrl.uploading}
      onAddFiles={addPendingFiles}
      onRemoveAttachment={(k) => ctrl.setPendingFiles((prev) => prev.filter((item) => item.key !== k))}
      sessionId={sessionIdProp}
      cluster={ctrl.cluster}
      namespaceOptions={ctrl.namespaceOptions}
      knownWorkspaceFiles={knownWorkspaceFiles}
      onClientCommand={handleComposerCommand}
      queuedError={ctrl.queuedError}
      onRetryQueued={ctrl.queuedError && !ctrl.isActiveSessionReadonlyLegacy ? () => {
        const retryText = ctrl.queuedError?.text ?? ''
        ctrl.setQueuedError(null)
        if (retryText || ctrl.pendingFiles.length > 0) void ctrl.sendMessage(activeSessionId, retryText)
      } : undefined}
      onDismissQueued={() => ctrl.setQueuedError(null)}
      autoFocusNonce={ctrl.editFocusNonce}
      popoverSide={isEmptyStage ? 'bottom' : 'top'}
    />
  )

  const splitSessionObj = ctrl.splitSessionId
    ? ctrl.loadedSessionMeta[ctrl.splitSessionId] ??
      ctrl.sessions.find((s) => s.id === ctrl.splitSessionId) ??
      null
    : null
  const splitRuntime = ctrl.splitSessionId
    ? ctrl.sessionsById[ctrl.splitSessionId] ?? createEmptySessionRuntime(ctrl.splitSessionId)
    : null

  const splitTargetTurnId = ctrl.splitSessionId
    ? resolveEffectiveControlTurnId(splitRuntime, ctrl.activeRuns[ctrl.splitSessionId])
    : undefined

  const renderPrimaryChatStage = () => (
    <div className="relative flex-1 min-w-0 min-h-0 flex flex-col bg-[var(--cds-surface-1)]">
      <ZhiweiHeader
        sessionId={sessionIdProp}
        session={ctrl.activeSessionObj}
        cluster={ctrl.cluster}
        preview={statusPreview}
        modelLocked={ctrl.effectiveModelLocked}
        pinnedModel={ctrl.selectedModel}
        providers={ctrl.providers}
        effortNote={ctrl.effortNote}
        showSidebarOpenBtn={isCompactViewport || ctrl.sidebarCollapsed}
        hasBackgroundPendingConfirm={hasBackgroundPendingConfirm}
        scheduleRunningCount={ctrl.scheduleCounts.running}
        hudMode={hudState.mode}
        hasCapsuleSignal={signals.statusCardSignal}
        hasUnseenContent={dock.hasUnseenTurnContent}
        splitActive={Boolean(ctrl.splitSessionId && ctrl.splitSessionId === activeSessionId)}
        canSplit={activeSessionId !== NEW_SESSION_ID}
        canFork={ctrl.canForkActiveSession}
        forking={ctrl.forking}
        onOpenSidebar={openSidebar}
        onNewSession={startNewChat}
        onOpenSchedules={ctrl.openSchedulesView}
        onOpenModels={() => setActiveSection('models')}
        onOpenMemory={() => openMemorySection('personal')}
        onRename={
          ctrl.activeSessionObj
            ? (nextTitle) => ctrl.handleRenameSession(ctrl.activeSessionObj!, nextTitle)
            : undefined
        }
        onForkToPersonal={
          activeSessionId !== NEW_SESSION_ID && ctrl.canForkActiveSession
            ? () => void ctrl.handleForkSession(activeSessionId)
            : undefined
        }
        onToggleSplit={() => {
          if (activeSessionId !== NEW_SESSION_ID) ctrl.toggleSplitSession(activeSessionId)
        }}
        onToggleRight={() => handleToggleRight(true)}
        onOpenShortcuts={() => setShortcutsOpen(true)}
        memoryDisabled={memoryDisabled}
        onToggleMemoryDisabled={toggleMemory}
        onStop={() => void ctrl.stopSession(activeSessionId, activeTargetTurnId)}
        stopDisabled={!canSendTurnControl(activeTargetTurnId)}
      />

      <ZhiweiStageBanners
        isReadonlyLegacy={ctrl.isActiveSessionReadonlyLegacy}
        isSystemSession={ctrl.isSystemActiveSession}
        canFork={ctrl.canForkActiveSession}
        forking={ctrl.forking}
        historyLoading={ctrl.historyLoading}
        needsTakeover={Boolean(needsTakeover)}
        historyTruncated={Boolean(activeRuntime.historyTruncated)}
        historyError={activeRuntime.historyError ?? null}
        onForkToPersonal={() => void ctrl.handleForkSession(activeSessionId)}
        onNewSession={startNewChat}
        onTakeover={() => {
          useZhiweiStore.getState().updateSessionRuntime(activeSessionId, (rt) => ({
            ...rt,
            needsTakeover: false,
            awaitingAttach: true,
            retryCount: 0,
          }))
        }}
        onRetryHistory={() => ctrl.retryLoadSession(activeSessionId)}
      />

      <LayoutGroup id="zhiwei-stage">
        <div
          className={
            isEmptyStage
              ? 'flex-1 min-h-0 overflow-y-auto flex flex-col px-4 py-4'
              : 'flex-1 min-h-0 flex flex-col overflow-hidden'
          }
        >
          {isEmptyStage ? <div className="flex-1 min-h-4 shrink-0" aria-hidden="true" /> : null}

          {ctrl.providersError && !ctrl.providers.length ? (
            <div className="flex-1 min-h-0 overflow-y-auto p-6">
              <ErrorState message={ctrl.providersError} />
            </div>
          ) : ctrl.providersLoading || ctrl.historyLoading ? (
            <SessionStageSkeleton />
          ) : activeRuntime.messages.length === 0 ? (
            <div className="shrink-0">
              {activeQuotaAlert && (
                <div className="px-4 pb-4 shrink-0">
                  <div className="max-w-[720px] mx-auto">
                    <QuotaExhaustedBanner
                      alert={activeQuotaAlert}
                      onSwitchModel={() => {
                        ctrl.unlockSessionModelSwitch(activeSessionId)
                        setModelPickerOpen(true)
                      }}
                      onOpenModels={() => setActiveSection('models')}
                    />
                  </div>
                </div>
              )}
              <OpsBriefingHero
                cluster={ctrl.cluster}
                hasAvailableModels={ctrl.providers.length > 0}
                modelsLoading={ctrl.providersLoading}
                onOpenModels={() => setActiveSection('models')}
              />
            </div>
          ) : (
            <ZhiweiThread
              sessionId={activeSessionId}
              activeTurnId={activeTargetTurnId}
              messages={activeRuntime.messages}
              streaming={activeRuntime.streaming}
              readOnly={ctrl.isActiveSessionReadonlyLegacy}
              hideHistoryReadFailedAlert={Boolean(activeRuntime.historyError)}
              subagents={activeRuntime.subagents}
              subagentFallback={activeRuntime.subagentFallback}
              maxTurnsPaused={activeRuntime.maxTurnsPaused}
              quotaAlert={activeQuotaAlert}
              proposedExperiences={activeRuntime.proposedExperiences}
              usageBreakdown={activeRuntime.usageBreakdown}
              providers={ctrl.providers}
              providerId={activeModelRef.provider_id}
              switchFor={ctrl.switchFor}
              switchPid={ctrl.switchPid}
              knownWorkspaceFiles={knownWorkspaceFiles}
              classifiedOutputs={ctrl.classifiedOutputs}
              turnDeliverablesByMsgIdx={ctrl.turnDeliverablesByMsgIdx}
              onEditResend={(clean) => {
                ctrl.setDraftInput(activeSessionId, clean)
                ctrl.setEditFocusNonce((n) => n + 1)
              }}
              onSendPrompt={(prompt) => void ctrl.sendMessage(activeSessionId, prompt)}
              onStop={() => void ctrl.stopSession(activeSessionId, activeTargetTurnId)}
              onOpenArtifact={(path) => openArtifact(path, true)}
              onDownloadArtifact={(path) => ctrl.handleDownloadFile(activeSessionId, path)}
              onNavigate={(href) => ctrl.navigate(href)}
              onMarkConfirmStale={(tid, turnId) =>
                ctrl.markConfirmStale(activeSessionId, tid, turnId, activeRuntime.turnSeq)
              }
              onConfirmDecided={(tid, dec, reason, answers, turnId) =>
                ctrl.handleConfirmDecided(activeSessionId, tid, dec, reason, answers, turnId, activeRuntime.turnSeq)
              }
              onChangeSwitchPid={ctrl.setSwitchPid}
              onStartSwitch={(idx) => {
                const other = ctrl.providers.find((p) => p.id !== activeModelRef.provider_id)
                if (!other) return
                ctrl.setSwitchPid(other.id)
                ctrl.setSwitchFor(idx)
              }}
              onConfirmSwitch={() => ctrl.confirmSwitch(activeSessionId)}
              onCancelSwitch={() => ctrl.setSwitchFor(null)}
              onInspectSubagent={openSituation}
              onContinueMaxTurns={() =>
                void ctrl.sendMessage(activeSessionId, '继续排查当前任务。', { continueFromMaxTurns: true })
              }
              onSummarizeNow={() => void ctrl.sendMessage(activeSessionId, SUMMARIZE_NOW_PROMPT)}
              onExperiencePublished={(updated) =>
                ctrl.handleExperiencePublished(activeSessionId, updated)
              }
              onOpenMemoryPanel={(tab) => tab ? openMemorySection(tab) : openMemorySection('experiences')}
              onOpenModelPicker={() => {
                ctrl.unlockSessionModelSwitch(activeSessionId)
                setModelPickerOpen(true)
              }}
              onOpenModelsPanel={() => setActiveSection('models')}
              onErrorNotice={(msg) => message.error(msg)}
            />
          )}

          <motion.div
            layout={stageTransitioning ? 'position' : false}
            transition={SPRING_PANEL}
            className={
              isEmptyStage
                ? 'shrink-0 pt-5 pb-3 relative z-20'
                : 'shrink-0 px-4 pt-1.5 pb-3.5 relative z-20'
            }
          >
            <div className={isEmptyStage ? 'max-w-[720px] mx-auto w-full' : 'max-w-[780px] mx-auto w-full'}>
              {showLiveStrip && (
                <ZhiweiLiveRunStrip {...statusPreview} pillHintPath={pillHintPath} />
              )}
              {!isEmptyStage && pendingConfirmCount > 0 && (
                <PendingApprovalAnchor count={pendingConfirmCount} scopeRef={stageAreaRef} />
              )}
              {composer}
            </div>
          </motion.div>

          {isEmptyStage ? (
            <div className="shrink-0 w-full max-w-[720px] mx-auto pt-1 pb-4">
              <OpsBriefingTemplates
                cluster={ctrl.cluster}
                onPickTemplate={(prompt) => void ctrl.sendMessage(activeSessionId, prompt)}
              />
            </div>
          ) : null}

          {isEmptyStage ? <div className="flex-1 min-h-6 shrink-0" aria-hidden="true" /> : null}
        </div>
      </LayoutGroup>
    </div>
  )

  const floatingHud = (
    <ZhiweiFloatingHud
      key={activeSessionId}
      mode={hudState.mode}
      onClose={() => {
        if (hudState.dockedCard) {
          collapseRightPanel()
          dock.rememberPref('collapsed')
        } else {
          setCompactDrawerOpen(false)
        }
      }}
      streaming={activeRuntime.streaming}
      todos={activeRuntime.todos}
      todoSource={activeRuntime.todoSource}
      subagents={inspectorSubagents}
      focusedSubagentId={focusedSubagentId}
      outputs={classifiedOutputs}
      panelData={activePanelData}
      liveWrite={activeRuntime.liveWrite}
      activeTab={inspectorTab}
      onTabChange={setInspectorTab}
      onSelectArtifact={(path) => openArtifact(path, true)}
      onDownloadArtifact={(path) => ctrl.handleDownloadFile(activeSessionId, path)}
    />
  )

  const previewDrawer = !hudState.canDock
  const drawerWidth = !hudState.canDock
    ? selectedArtifactPath
      ? 'min(560px, 92vw)'
      : hudState.mode === 'floating-card'
        ? 'min(340px, 92vw)'
        : undefined
    : undefined

  const artifactPanelNode = (
    <ArtifactPanel
      sessionId={sessionIdProp}
      filePath={selectedArtifactPath}
      onEditingChange={handleEditingChange}
      onSelectFile={(path, opts) => {
        if (path) openArtifact(path, opts?.byUser ?? true)
        else openSituation()
      }}
      refreshNonce={ctrl.activeArtifactNonce}
      onFileSaved={() => ctrl.bumpArtifactNonce(activeSessionId)}
      onClose={() => {
        if (!canLeavePreview()) return
        closeArtifactPanel()
        collapseRightPanel()
      }}
      docked
      expanded={previewExpanded}
      onToggleExpand={previewDrawer ? undefined : () => setPreviewExpanded((v) => !v)}
      onOpenSituation={() => openSituation()}
      panel={activePanelData}
      liveWrite={activeRuntime.liveWrite}
      onNavigate={(href) => ctrl.navigate(href)}
      classifiedOutputs={ctrl.classifiedOutputs}
      pendingSwitchNotice={pendingSwitchNotice}
      onAcceptPendingSwitch={(path) => openArtifact(path, true)}
      onDismissPendingSwitch={() => setPendingSwitchNotice(null)}
    />
  )

  const embeddedShellProps = {
    showSidebarOpenBtn: isCompactViewport || ctrl.sidebarCollapsed,
    onOpenSidebar: openSidebar,
    onBackToChat: () => setActiveSection('chat'),
    onOpenGovernance: () => ctrl.navigate('/ai-settings'),
    canManageGovernance: ctrl.canManageGovernance,
  }

  return (
    <div
      data-cds="AiWorkspaceRoot"
      className="flex-1 w-full h-full min-h-0 flex overflow-hidden bg-[var(--cds-surface-1)]"
    >
      <MissionRail
        sessions={ctrl.sessions}
        activeSessionId={activeSessionId}
        splitSessionId={ctrl.splitSessionId}
        activeRuns={ctrl.activeRuns}
        sessionsById={ctrl.sessionsById}
        pinnedSessionIds={ctrl.pinnedSessionIds}
        collapsed={ctrl.sidebarCollapsed}
        mobileOpen={mobileSidebarOpen}
        activeSection={activeSection}
        schedulesActive={ctrl.activeView === 'schedules'}
        scheduleRunningCount={ctrl.scheduleCounts.running}
        canManageGovernance={ctrl.canManageGovernance}
        hasMore={ctrl.hasMoreSessions}
        loadingMore={ctrl.loadingMoreSessions}
        onToggleCollapse={() => ctrl.setSidebarCollapsed(!ctrl.sidebarCollapsed)}
        onMobileOpenChange={setMobileSidebarOpen}
        onNewSession={startNewChat}
        onSelectSession={(s) => {
          setActiveSection('chat')
          setSelectedArtifactPath(null)
          ctrl.openSession(s)
        }}
        onTogglePin={ctrl.togglePinnedSession}
        onToggleSplit={(sid) => {
          setActiveSection('chat')
          ctrl.toggleSplitSession(sid)
        }}
        onStopSession={ctrl.stopSession}
        onDeleteSession={ctrl.handleDeleteSession}
        onLoadMore={ctrl.loadMoreSessions}
        onSelectSection={(sec) => {
          if (sec === 'memory' && activeSection !== 'memory') {
            setMemoryInitialTab('personal')
          }
          setActiveSection(sec)
        }}
        onOpenSchedules={ctrl.openSchedulesView}
        onOpenGovernance={() => ctrl.navigate('/ai-settings')}
      />

      {ctrl.activeView === 'schedules' ? (
        <SchedulesWorkbench
          showSidebarOpenBtn={isCompactViewport || ctrl.sidebarCollapsed}
          onOpenSidebar={openSidebar}
          onNewSession={startNewChat}
          hasBackgroundPendingConfirm={hasBackgroundPendingConfirm}
          providers={ctrl.providers}
          onOpenSession={(sid) => {
            setActiveSection('chat')
            ctrl.openSessionById(sid)
          }}
        />
      ) : activeSection === 'models' ? (
        <EmbeddedSectionShell section="models" {...embeddedShellProps}>
          {modelsPanel ?? <ModelsAndQuotaPanel onProvidersChanged={ctrl.reloadProviders} />}
        </EmbeddedSectionShell>
      ) : activeSection === 'memory' ? (
        <EmbeddedSectionShell section="memory" {...embeddedShellProps}>
          {memoryPanel ?? (
            <MemoryAndExperiencePanel key={memoryInitialTab} initialTab={memoryInitialTab} />
          )}
        </EmbeddedSectionShell>
      ) : (
        <div
          ref={stageAreaRef}
          data-cds="ZhiweiStageArea"
          className="relative flex-1 min-w-0 min-h-0 flex overflow-hidden"
        >
          <ArtifactsSplitPaneResizer
            rightOpen={rightPaneOpen}
            drawerWidth={drawerWidth}
            rightExpanded={Boolean(selectedArtifactPath) && previewExpanded && !previewDrawer}
            onRightOpenChange={(open) => {
              if (!open) {
                if (!canLeavePreview()) return
                if (selectedArtifactPath) {
                  closeArtifactPanel()
                  collapseRightPanel()
                } else if (hudState.dockedCard) {
                  collapseRightPanel()
                  dock.rememberPref('collapsed')
                } else {
                  setCompactDrawerOpen(false)
                }
              }
            }}
            storageKey={
              selectedArtifactPath ? 'kubea_ai_cowork_split_ratio' : 'kubea_ai_inspector_ratio'
            }
            defaultRightRatio={selectedArtifactPath ? 0.44 : 0.26}
            minLeftWidth={splitSessionActive && stageWidth >= HUD_LAYOUT.SPLIT_DOCK_MIN_WIDTH ? 760 : 380}
            minRightWidth={selectedArtifactPath ? HUD_LAYOUT.ARTIFACT_MIN_WIDTH : HUD_LAYOUT.INSPECTOR_MIN_WIDTH}
            seamless={false}
            leftPane={
              <div className="relative flex-1 min-w-0 min-h-0 flex overflow-hidden">
                {renderPrimaryChatStage()}

              {splitSessionActive && splitRuntime && (
                <ZhiweiSplitColumn
                  splitSessionId={ctrl.splitSessionId!}
                  splitSessionObj={splitSessionObj}
                  splitRuntime={splitRuntime}
                  splitTargetTurnId={splitTargetTurnId}
                  readOnly={ctrl.isSessionReadonlyLegacy(ctrl.splitSessionId!)}
                  providers={ctrl.providers}
                  switchFor={ctrl.switchFor}
                  switchPid={ctrl.switchPid}
                  summarizeNowPrompt={SUMMARIZE_NOW_PROMPT}
                  onClose={() => ctrl.setSplitSessionId(null)}
                  onRetryHistory={() => ctrl.retryLoadSession(ctrl.splitSessionId!)}
                  onEditResend={(clean) => {
                    const sid = ctrl.splitSessionId!
                    ctrl.setDraftInput(sid, clean)
                    ctrl.switchSession(sid)
                    ctrl.setEditFocusNonce((n) => n + 1)
                  }}
                  onSendPrompt={(p) => void ctrl.sendMessage(ctrl.splitSessionId!, p)}
                  onStop={() => void ctrl.stopSession(ctrl.splitSessionId!, splitTargetTurnId)}
                  onOpenArtifact={(path) => openArtifact(path, true)}
                  onNavigate={(href) => ctrl.navigate(href)}
                  onMarkConfirmStale={(tid, turnId) =>
                    ctrl.markConfirmStale(ctrl.splitSessionId!, tid, turnId, splitRuntime.turnSeq)
                  }
                  onConfirmDecided={(tid, dec, reason, answers, turnId) =>
                    ctrl.handleConfirmDecided(
                      ctrl.splitSessionId!,
                      tid,
                      dec,
                      reason,
                      answers,
                      turnId,
                      splitRuntime.turnSeq,
                    )
                  }
                  onChangeSwitchPid={ctrl.setSwitchPid}
                  onStartSwitch={(idx) => {
                    const splitPid = splitRuntime.pinnedModel?.provider_id ?? ''
                    const other = ctrl.providers.find((p) => p.id !== splitPid)
                    if (!other) return
                    ctrl.setSwitchPid(other.id)
                    ctrl.setSwitchFor(idx)
                  }}
                  onConfirmSwitch={() => ctrl.confirmSwitch(ctrl.splitSessionId!)}
                  onCancelSwitch={() => ctrl.setSwitchFor(null)}
                  onContinueMaxTurns={() =>
                    void ctrl.sendMessage(ctrl.splitSessionId!, '继续排查当前任务。', { continueFromMaxTurns: true })
                  }
                  onExperiencePublished={(updated) =>
                    ctrl.handleExperiencePublished(ctrl.splitSessionId!, updated)
                  }
                  onOpenMemoryPanel={(tab) => tab ? openMemorySection(tab) : openMemorySection('experiences')}
                  onOpenModelPicker={() => {
                    const sid = ctrl.splitSessionId!
                    ctrl.switchSession(sid)
                    ctrl.unlockSessionModelSwitch(sid)
                    setModelPickerOpen(true)
                  }}
                  onOpenModelsPanel={() => setActiveSection('models')}
                  onErrorNotice={(msg) => message.error(msg)}
                />
              )}

              </div>
            }
            rightPane={selectedArtifactPath ? artifactPanelNode : floatingHud}
          />
        </div>
      )}
      <Toaster
        id="ai"
        position="top-right"
        offset={{ top: 100, right: 16 }}
        visibleToasts={3}
      />
      <ZhiweiShortcutsDialog open={shortcutsOpen} onOpenChange={setShortcutsOpen} />
    </div>
  )
}
