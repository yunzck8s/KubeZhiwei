import { useLayoutEffect, useRef, useState } from 'react'
import {
  BookOpen,
  BookX,
  Check,
  Clock,
  Columns2,
  Cpu,
  Edit2,
  Eye,
  GitBranch,
  GitFork,
  History,
  Keyboard,
  Lock,
  MoreHorizontal,
  PanelLeftOpen,
  Plus,
  Server,
} from 'lucide-react'
import type { AiProvider, AiSession } from '../../api/ai'
import { isInvestigateSession, isScheduleSession } from '../../api/ai'
import { isReadonly } from '../../api/auth'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '../../components/ui/dropdown-menu'
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { Tooltip, TooltipContent, TooltipTrigger } from '../../components/ui/tooltip'
import { effortLabel } from '../../lib/effortLevels'
import { formatSessionDisplayTitle } from '../../lib/sessionListModel'
import { NEW_SESSION_ID, type PinnedModelRef } from '../../stores/useZhiweiStore'
import { CheckpointRestoreModal } from './CheckpointRestoreModal'
import { SessionTreeDrawer } from './SessionTreeDrawer'
import { SessionWatchBar } from './SessionWatchBar'
import { ZhiweiHeaderCapsule, type StatusPreviewProps } from './ZhiweiStatusPreview'
import type { HudDisplayMode } from './zhiweiHudModel'
import { ZwBadge, ZwButton, ZwInput } from './ui/primitives'

interface ZhiweiHeaderProps {
  sessionId: string
  session?: AiSession | null
  cluster?: string
  preview: StatusPreviewProps
  modelLocked: boolean
  pinnedModel: PinnedModelRef | null
  providers: AiProvider[]
  effortNote?: string
  showSidebarOpenBtn: boolean
  hasBackgroundPendingConfirm?: boolean
  scheduleRunningCount?: number
  hudMode: HudDisplayMode
  hasCapsuleSignal: boolean
  hasUnseenContent?: boolean
  splitActive: boolean
  canSplit: boolean
  canFork?: boolean
  forking?: boolean
  readOnly?: boolean
  activeWatchCount?: number
  onForkedSession?: (newSessionId: string) => void
  onOpenSidebar: () => void
  onNewSession: () => void
  onOpenSchedules: () => void
  onOpenModels?: () => void
  onOpenMemory?: () => void
  onRename?: (nextTitle: string) => Promise<void> | void
  onForkToPersonal?: () => void
  onToggleSplit?: () => void
  onToggleRight: () => void
  onOpenShortcuts?: () => void
  memoryDisabled?: boolean
  onToggleMemoryDisabled?: () => void
  onStop?: () => void
  stopDisabled?: boolean
}

export function ZhiweiHeader({
  sessionId,
  session,
  cluster,
  preview,
  modelLocked,
  pinnedModel,
  providers,
  effortNote,
  showSidebarOpenBtn,
  hasBackgroundPendingConfirm,
  scheduleRunningCount = 0,
  hudMode,
  hasCapsuleSignal,
  hasUnseenContent = false,
  splitActive,
  canSplit,
  canFork = true,
  forking,
  readOnly,
  activeWatchCount,
  onForkedSession,
  onOpenSidebar,
  onNewSession,
  onOpenSchedules,
  onOpenModels,
  onOpenMemory,
  onRename,
  onForkToPersonal,
  onToggleSplit,
  onToggleRight,
  onOpenShortcuts,
  memoryDisabled = false,
  onToggleMemoryDisabled,
  onStop: _onStop,
  stopDisabled: _stopDisabled = false,
}: ZhiweiHeaderProps) {
  void _onStop
  void _stopDisabled
  const [editing, setEditing] = useState(false)
  const [draftTitle, setDraftTitle] = useState('')
  const [p3PanelState, setP3PanelState] = useState<{ sessionId: string; kind: 'tree' | 'checkpoint' | 'watch' } | null>(null)
  const [watchCountState, setWatchCountState] = useState<{ sessionId: string; count: number } | null>(null)
  const inputRef = useRef<HTMLInputElement | null>(null)
  const headerRef = useRef<HTMLElement | null>(null)
  const titleRef = useRef<HTMLSpanElement | null>(null)

  const displayTitle = session
    ? formatSessionDisplayTitle(session)
    : sessionId
      ? '诊断会话'
      : '新诊断会话'

  const isSystemSess = Boolean(session && (isInvestigateSession(session) || isScheduleSession(session)))
  const isLegacyClaudeSess = Boolean(session?.sdk_session_id && !session.sdk_session_id.startsWith('pi:'))
  const showP3Controls = Boolean(sessionId && sessionId !== NEW_SESSION_ID && !isSystemSess && !isLegacyClaudeSess)
  const effectiveReadOnly = Boolean(readOnly ?? isReadonly())
  const openP3Kind = p3PanelState && p3PanelState.sessionId === sessionId ? p3PanelState.kind : null
  const displayWatchCount =
    activeWatchCount ?? (watchCountState && watchCountState.sessionId === sessionId ? watchCountState.count : 0)
  const effectiveCluster = cluster

  const lockedModelLabel = (() => {
    if (!pinnedModel) return session?.model_label || session?.model_id || ''
    const p = providers.find((item) => item.id === pinnedModel.provider_id)
    const m = (p?.models ?? []).find((item) => item.id === pinnedModel.model_id)
    const name = m?.label || pinnedModel.model_id || session?.model_label || ''
    return name ? `${name} · ${effortLabel(pinnedModel.effort)}` : ''
  })()

  const startEditing = () => {
    if (!session || !onRename || isSystemSess) return
    setDraftTitle(displayTitle)
    setEditing(true)
    requestAnimationFrame(() => {
      inputRef.current?.focus()
      inputRef.current?.select()
    })
  }

  const commitEditing = () => {
    setEditing(false)
    const clean = draftTitle.replace(/\s+/g, ' ').trim()
    if (!clean || clean === displayTitle || !onRename) return
    void onRename(clean)
  }

  const rightDocked = hudMode === 'floating-card' || hudMode === 'artifact-stage'
  const rightArtifactOpen = hudMode === 'artifact-stage'
  const showSplitMenuItem = Boolean(canSplit && onToggleSplit)
  const showMoreMenu = showP3Controls || showSplitMenuItem || Boolean(onOpenShortcuts) || Boolean(onToggleMemoryDisabled)
  const moreMenuDot = displayWatchCount > 0 || splitActive || memoryDisabled
  const { summary: focusSummary, canDock, isCompactViewport } = preview
  const subagentTotal = Object.keys(preview.subagents).length

  // 3 级标题优先自适应让位：0 全量 → 1 隐藏次要计数 → 2 再隐藏主标题，保护会话标题完整可读。
  useLayoutEffect(() => {
    const hdr = headerRef.current
    if (!hdr) return
    const fit = () => {
      const titleEl = titleRef.current
      if (!titleEl || !hasCapsuleSignal || rightDocked || editing) {
        hdr.dataset.lvl = '0'
        return
      }
      for (const lvl of ['0', '1', '2']) {
        hdr.dataset.lvl = lvl
        if (titleEl.scrollWidth === 0 || titleEl.scrollWidth <= titleEl.clientWidth + 1) break
      }
    }
    fit()
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(fit)
    ro.observe(hdr)
    return () => ro.disconnect()
  }, [
    displayTitle,
    effectiveCluster,
    lockedModelLabel,
    effortNote,
    editing,
    hasCapsuleSignal,
    rightDocked,
    focusSummary.headline,
    focusSummary.completedTodos,
    focusSummary.totalTodos,
    focusSummary.runningSubagents,
    focusSummary.unreadCount,
    focusSummary.turnOutputCount,
    subagentTotal,
    splitActive,
    displayWatchCount,
    isSystemSess,
    canFork,
    modelLocked,
    canSplit,
    onRename,
    canDock,
    isCompactViewport,
    showSidebarOpenBtn,
    showMoreMenu,
  ])

  return (
    <header
      ref={headerRef}
      data-cds="ZhiweiHeader"
      data-lvl="0"
      className="h-11 shrink-0 flex items-center justify-between gap-2 px-3.5 bg-[var(--cds-surface-1)] border-b border-[var(--cds-border-subtle)]"
    >
      <div className="flex items-center gap-2 min-w-0 flex-1">
        {showSidebarOpenBtn && (
          <div className="flex items-center gap-1 shrink-0">
            <ZwButton
              variant="ghost"
              size="icon"
              aria-label="展开对话记录栏"
              title="展开对话记录栏"
              onClick={onOpenSidebar}
              className="relative"
            >
              <PanelLeftOpen size={15} aria-hidden="true" />
              {hasBackgroundPendingConfirm && (
                <span
                  aria-hidden="true"
                  className="absolute top-1 right-1 h-1.5 w-1.5 rounded-full bg-[var(--cds-warning)]"
                />
              )}
            </ZwButton>
            <ZwButton
              variant="ghost"
              size="icon"
              aria-label="新建诊断"
              title="新建诊断"
              onClick={onNewSession}
            >
              <Plus size={15} aria-hidden="true" />
            </ZwButton>
            <ZwButton
              variant="ghost"
              size="icon"
              aria-label="定时巡检"
              title="定时巡检"
              onClick={onOpenSchedules}
              className="relative"
            >
              <Clock size={14} aria-hidden="true" />
              {scheduleRunningCount > 0 && (
                <span
                  aria-hidden="true"
                  className="absolute top-1 right-1 h-1.5 w-1.5 rounded-full bg-[var(--cds-info)]"
                />
              )}
            </ZwButton>
            {onOpenModels && (
              <ZwButton
                variant="ghost"
                size="icon"
                aria-label="模型与额度"
                title="模型与额度"
                onClick={onOpenModels}
              >
                <Cpu size={14} aria-hidden="true" />
              </ZwButton>
            )}
            {onOpenMemory && (
              <ZwButton
                variant="ghost"
                size="icon"
                aria-label="记忆与经验"
                title="记忆与经验"
                onClick={onOpenMemory}
              >
                <BookOpen size={14} aria-hidden="true" />
              </ZwButton>
            )}
          </div>
        )}

        {editing ? (
          <ZwInput
            ref={inputRef}
            value={draftTitle}
            onChange={(e) => setDraftTitle(e.target.value)}
            onBlur={commitEditing}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing || e.keyCode === 229) return
              if (e.key === 'Enter') {
                e.preventDefault()
                commitEditing()
              } else if (e.key === 'Escape') {
                e.preventDefault()
                setEditing(false)
              }
            }}
            aria-label="重命名诊断会话"
            className="max-w-[320px] h-7 text-body"
          />
        ) : (
          <div className="flex items-center gap-1.5 min-w-0">
            <h1
              className="m-0 min-w-0 text-heading font-semibold text-[var(--cds-text-primary)]"
              onDoubleClick={startEditing}
              title={displayTitle}
            >
              <span ref={titleRef} className="block truncate">{displayTitle}</span>
            </h1>
            {session && onRename && !isSystemSess && (
              <ZwButton
                variant="ghost"
                size="xxs"
                aria-label="重命名会话"
                title="重命名会话"
                onClick={startEditing}
                className="px-1 text-[var(--cds-text-muted)] hover:text-[var(--cds-text-primary)]"
              >
                <Edit2 size={12} aria-hidden="true" />
              </ZwButton>
            )}
          </div>
        )}

        {effectiveCluster && (
          <ZwBadge tone="neutral" className="hidden sm:inline-flex shrink-0">
            <Server size={11} aria-hidden="true" />
            <span>{effectiveCluster}</span>
          </ZwBadge>
        )}

        {modelLocked && lockedModelLabel && (
          <Tooltip>
            <TooltipTrigger
              render={
                <span>
                  <ZwBadge tone="neutral" className="hidden md:inline-flex shrink-0">
                    <Lock size={11} className="text-[var(--cds-text-tertiary)]" aria-hidden="true" />
                    <span className="truncate max-w-[160px]">{lockedModelLabel}</span>
                  </ZwBadge>
                </span>
              }
            />
            <TooltipContent>当前会话已绑定模型，思考强度可随时调整，不会覆盖您的个人粘性模型偏好</TooltipContent>
          </Tooltip>
        )}

        {effortNote && (
          <ZwBadge tone="warning" className="hidden lg:inline-flex shrink-0">
            {effortNote}
          </ZwBadge>
        )}

        {memoryDisabled && (
          <button
            type="button"
            onClick={onToggleMemoryDisabled}
            aria-label="记忆已停用，点击恢复使用记忆"
            className="border-0 bg-transparent p-0 cursor-pointer shrink-0"
          >
            <ZwBadge tone="warning">
              <BookX size={11} aria-hidden="true" />
              <span>记忆已停用</span>
            </ZwBadge>
          </button>
        )}
      </div>

      <div className="flex items-center gap-1.5 shrink-0">
        {isSystemSess && canFork && onForkToPersonal && (
          <ZwButton
            variant="tinted"
            size="xs"
            loading={forking}
            onClick={onForkToPersonal}
            title="复制此系统会话到我的个人诊断列表继续追问"
          >
            <GitFork size={12} aria-hidden="true" />
            <span className="hidden sm:inline">转存为我的个人会话追问</span>
            <span className="sm:hidden">转存追问</span>
          </ZwButton>
        )}

        {showMoreMenu && (
          <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <ZwButton
                  variant="ghost"
                  size="icon"
                  data-cds="ZhiweiMoreToolsTrigger"
                  aria-label="更多工具"
                  title="更多工具"
                  className="relative"
                >
                  <MoreHorizontal size={15} aria-hidden="true" />
                  {moreMenuDot && (
                    <span
                      aria-hidden="true"
                      className="absolute top-1 right-1 h-1.5 w-1.5 rounded-full bg-[var(--cds-interact)]"
                    />
                  )}
                </ZwButton>
              }
            />
            <DropdownMenuContent align="end" sideOffset={6} className="min-w-[188px]">
              {showP3Controls && (
                <>
                  <DropdownMenuItem onClick={() => setP3PanelState({ sessionId, kind: 'tree' })}>
                    <GitBranch size={14} aria-hidden="true" />
                    <span className="flex-1">会话分支树</span>
                  </DropdownMenuItem>
                  <DropdownMenuItem onClick={() => setP3PanelState({ sessionId, kind: 'checkpoint' })}>
                    <History size={14} aria-hidden="true" />
                    <span className="flex-1">工作区检查点</span>
                  </DropdownMenuItem>
                  <DropdownMenuItem onClick={() => setP3PanelState({ sessionId, kind: 'watch' })}>
                    <Eye size={14} aria-hidden="true" />
                    <span className="flex-1">有界盯盘</span>
                    {displayWatchCount > 0 && (
                      <span className="tabular-nums text-caption px-1.5 rounded-full bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)]">
                        {displayWatchCount}
                      </span>
                    )}
                  </DropdownMenuItem>
                </>
              )}
              {showP3Controls && (showSplitMenuItem || Boolean(onOpenShortcuts)) && (
                <DropdownMenuSeparator />
              )}
              {showSplitMenuItem && onToggleSplit && (
                <DropdownMenuItem onClick={onToggleSplit} className="hidden xl:flex">
                  <Columns2 size={14} aria-hidden="true" />
                  <span className="flex-1">{splitActive ? '关闭双栏对照' : '双栏对照'}</span>
                  {splitActive && <Check size={13} aria-hidden="true" className="text-[var(--cds-interact-text)]" />}
                </DropdownMenuItem>
              )}
              {onToggleMemoryDisabled && (
                <DropdownMenuItem onClick={onToggleMemoryDisabled}>
                  <BookX size={14} aria-hidden="true" />
                  <span className="flex-1">本会话不使用记忆</span>
                  {memoryDisabled && <Check size={13} aria-hidden="true" className="text-[var(--cds-interact-text)]" />}
                </DropdownMenuItem>
              )}
              {onOpenShortcuts && (
                <DropdownMenuItem onClick={onOpenShortcuts}>
                  <Keyboard size={14} aria-hidden="true" />
                  <span className="flex-1">快捷键速览</span>
                  <span aria-hidden="true" className="text-caption text-[var(--cds-text-muted)]">?</span>
                </DropdownMenuItem>
              )}
            </DropdownMenuContent>
          </DropdownMenu>
        )}

        <ZhiweiHeaderCapsule
          hasSignal={hasCapsuleSignal}
          rightDocked={rightDocked}
          rightArtifactOpen={rightArtifactOpen}
          preview={preview}
          hasUnseenContent={hasUnseenContent}
          onToggleRight={onToggleRight}
        />
      </div>

      {showP3Controls && openP3Kind === 'tree' && (
        <SessionTreeDrawer
          key={`tree:${sessionId}`}
          open
          onOpenChange={(next) => { if (!next) setP3PanelState(null) }}
          sessionId={sessionId}
          readOnly={effectiveReadOnly}
          onForked={onForkedSession}
        />
      )}
      {showP3Controls && openP3Kind === 'checkpoint' && (
        <CheckpointRestoreModal
          key={`cp:${sessionId}`}
          open
          onOpenChange={(next) => { if (!next) setP3PanelState(null) }}
          sessionId={sessionId}
          readOnly={effectiveReadOnly}
        />
      )}
      {showP3Controls && openP3Kind === 'watch' && (
        <Sheet open onOpenChange={(next) => { if (!next) setP3PanelState(null) }}>
          <SheetContent side="right" width={500} aria-label="有界盯盘">
            <SheetHeader>
              <SheetTitle>会话有界盯盘</SheetTitle>
            </SheetHeader>
            <SheetBody>
              <SessionWatchBar
                key={`watch:${sessionId}`}
                sessionId={sessionId}
                readOnly={effectiveReadOnly}
                onWatchesChange={(list) =>
                  setWatchCountState({
                    sessionId,
                    count: list.filter((w) => w.status === 'active').length,
                  })
                }
              />
            </SheetBody>
          </SheetContent>
        </Sheet>
      )}
    </header>
  )
}
