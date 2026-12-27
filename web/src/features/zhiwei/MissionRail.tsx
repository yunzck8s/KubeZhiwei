import { useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { createPortal } from 'react-dom'
import {
  Activity,
  BookOpen,
  ChevronDown,
  Clock,
  Columns2,
  Cpu,
  MessageSquareText,
  PanelLeftClose,
  Pin,
  PinOff,
  Plus,
  Search,
  Settings2,
  Siren,
  Square,
  Trash2,
  X,
} from 'lucide-react'
import { LayoutGroup } from 'motion/react'
import type { AgentRunSummary, AiSession } from '../../api/ai'
import { isInvestigateSession, isScheduleSession } from '../../api/ai'
import { formatSessionDisplayTitle, shortAgeCn } from '../../lib/sessionListModel'
import type { SessionRuntimeState } from '../../stores/useZhiweiStore'
import { AnimatedBackground } from '../../components/motion/AnimatedBackground'
import { ProgressiveBlur } from '../../components/motion/ProgressiveBlur'
import { StatusMark } from '../../components/motion/StatusMark'
import { StatusDot } from '../../components/ui'
import { ZwBadge, ZwButton, ZwInput } from './ui/primitives'
import { bucketSessionsByDate, groupSessionsForMissionRail, isRunActiveStatus } from './workbenchModel'
import { canSendTurnControl, resolveEffectiveControlTurnId } from './zhiweiTurnGuard'

export type WorkbenchSection = 'chat' | 'models' | 'memory'

interface MissionRailProps {
  sessions: AiSession[]
  activeSessionId: string
  splitSessionId: string | null
  activeRuns: Record<string, AgentRunSummary>
  sessionsById: Record<string, SessionRuntimeState>
  pinnedSessionIds: string[]
  collapsed: boolean
  mobileOpen: boolean
  activeSection: WorkbenchSection
  schedulesActive: boolean
  scheduleRunningCount?: number
  canManageGovernance: boolean
  hasMore: boolean
  loadingMore: boolean
  onToggleCollapse: () => void
  onMobileOpenChange: (open: boolean) => void
  onNewSession: () => void
  onSelectSession: (s: AiSession) => void
  onTogglePin: (sessionId: string) => void
  onToggleSplit: (sessionId: string) => void
  onStopSession: (sessionId: string, turnId?: string) => void
  onDeleteSession: (s: AiSession) => void
  onLoadMore: () => void
  onSelectSection: (section: WorkbenchSection) => void
  onOpenSchedules: () => void
  onOpenGovernance: () => void
}

type RailSurface = 'rail' | 'drawer'

function isSlashBlocked(e: KeyboardEvent): boolean {
  if (e.defaultPrevented || e.isComposing || e.keyCode === 229) return true
  const target = e.target
  if (!(target instanceof Element)) return false
  if ((target instanceof HTMLElement && target.isContentEditable) || /^(INPUT|TEXTAREA|SELECT)$/.test(target.tagName)) {
    return true
  }
  if (target.closest('[role="textbox"],[role="combobox"]')) return true
  return false
}

function SessionKindIcon({ session, state }: { session: AiSession; state?: 'running' | 'waiting' }) {
  const isInv = isInvestigateSession(session)
  const isSched = isScheduleSession(session)
  const Icon = isInv ? Siren : isSched ? Clock : MessageSquareText
  return (
    <span
      aria-hidden="true"
      className="zw-rail-kind"
      data-kind={isInv ? 'investigate' : isSched ? 'schedule' : 'chat'}
      data-state={state}
    >
      <Icon size={13} strokeWidth={1.9} />
    </span>
  )
}

function SessionRowCard({
  session,
  active,
  splitActive,
  pinned,
  run,
  runtime,
  nowMs,
  onSelect,
  onTogglePin,
  onToggleSplit,
  onStop,
  onDelete,
}: {
  session: AiSession
  active: boolean
  splitActive: boolean
  pinned: boolean
  run?: AgentRunSummary
  runtime?: SessionRuntimeState
  nowMs: number
  onSelect: () => void
  onTogglePin: () => void
  onToggleSplit: () => void
  onStop: () => void
  onDelete: () => void
}) {
  const isRunning = isRunActiveStatus(run) || Boolean(runtime?.streaming)
  const targetTurnId = resolveEffectiveControlTurnId(runtime, run)
  const canStop = canSendTurnControl(targetTurnId)
  const hasWaitingConfirm = Boolean(run && run.pending_confirms > 0)
  const activeSubagentCount = runtime
    ? Object.values(runtime.subagents).filter((sub) => sub.status === 'running').length
    : (run?.subagent_count ?? 0)
  const title = formatSessionDisplayTitle(session)
  const modelText = session.model_label || session.model_id
  const ageText = shortAgeCn(session.updated_at || session.created_at, nowMs)
  const isInv = isInvestigateSession(session)
  const isSched = isScheduleSession(session)

  const statusText = hasWaitingConfirm ? '等待确认' : isRunning ? '运行中' : null

  return (
    <div
      role="button"
      tabIndex={0}
      aria-current={active ? 'page' : undefined}
      onClick={onSelect}
      onKeyDown={(e) => {
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault()
          onSelect()
        }
      }}
      className="zw-rail-row group"
      data-active={active ? 'true' : undefined}
    >
      <SessionKindIcon
        session={session}
        state={hasWaitingConfirm ? 'waiting' : isRunning ? 'running' : undefined}
      />

      <div className="flex-1 min-w-0 flex flex-col gap-0.5">
        <div className="flex items-center gap-1.5 min-w-0">
          {pinned && <Pin size={10} className="shrink-0 text-[var(--cds-text-muted)]" aria-label="已置顶" />}
          <span
            className={[
              'text-body truncate flex-1 min-w-0 leading-5',
              active ? 'font-semibold text-[var(--cds-text-primary)]' : 'font-medium text-[var(--cds-text-secondary)]',
            ].join(' ')}
            title={title}
          >
            {title}
          </span>
          {ageText && (
            <span className="zw-rail-age text-caption text-[var(--cds-text-muted)] tabular-nums shrink-0">
              {ageText}
            </span>
          )}
        </div>

        <div className="flex items-center gap-1.5 min-w-0 text-caption text-[var(--cds-text-tertiary)]">
          {statusText ? (
            <span
              className="zw-rail-status"
              data-tone={hasWaitingConfirm ? 'warning' : 'running'}
            >
              <StatusMark status={hasWaitingConfirm ? 'waiting' : 'running'} size={11} />
              {statusText}
            </span>
          ) : isInv ? (
            <span className="shrink-0 text-[var(--cds-warning)]">告警分诊</span>
          ) : isSched ? (
            <span className="shrink-0 text-[var(--cds-info)]">定时巡检</span>
          ) : null}
          {(statusText || isInv || isSched) && modelText && (
            <span aria-hidden="true" className="opacity-50">
              {'·'}
            </span>
          )}
          {modelText && <span className="truncate min-w-0">{modelText}</span>}
          {activeSubagentCount > 0 && (
            <ZwBadge
              tone="interact"
              className="ml-auto shrink-0"
              title={`${activeSubagentCount} 个活跃子代理`}
              aria-label={`${activeSubagentCount} 个活跃子代理`}
            >
              <Activity size={10} aria-hidden="true" />
              <span>{activeSubagentCount}</span>
            </ZwBadge>
          )}
        </div>
      </div>

      <div className="zw-rail-actions" onClick={(e) => e.stopPropagation()}>
        {isRunning && (
          <ZwButton
            variant="danger"
            size="xxs"
            aria-label="停止运行中任务"
            disabled={!canStop}
            title={canStop ? '停止任务' : '正在同步回合标识，暂无法停止'}
            onClick={onStop}
            className="px-1"
          >
            <Square size={10} fill="currentColor" aria-hidden="true" />
          </ZwButton>
        )}
        <ZwButton
          variant="ghost"
          size="xxs"
          aria-label={pinned ? '取消置顶' : '置顶会话'}
          title={pinned ? '取消置顶' : '置顶会话'}
          onClick={onTogglePin}
          className="px-1"
        >
          {pinned ? <PinOff size={12} aria-hidden="true" /> : <Pin size={12} aria-hidden="true" />}
        </ZwButton>
        <ZwButton
          variant={splitActive ? 'tinted' : 'ghost'}
          size="xxs"
          aria-label="双栏对照"
          aria-pressed={splitActive}
          title="双栏并排对照此会话"
          onClick={onToggleSplit}
          className="px-1"
        >
          <Columns2 size={12} aria-hidden="true" />
        </ZwButton>
        {!isInv && !isSched && (
          <ZwButton
            variant="ghost"
            size="xxs"
            aria-label="删除会话"
            title="删除会话"
            onClick={onDelete}
            className="px-1 text-[var(--cds-text-tertiary)] hover:text-[var(--cds-error)]"
          >
            <Trash2 size={12} aria-hidden="true" />
          </ZwButton>
        )}
      </div>
    </div>
  )
}

function RailSection({
  id,
  title,
  count,
  live,
  collapsed,
  onToggle,
  children,
}: {
  id: string
  title: string
  count?: number
  live?: boolean
  collapsed: boolean
  onToggle: () => void
  children: ReactNode
}) {
  return (
    <section className="shrink-0 flex flex-col gap-0.5" aria-labelledby={`zw-rail-${id}`}>
      <button
        type="button"
        id={`zw-rail-${id}`}
        className="zw-rail-section-head"
        aria-expanded={!collapsed}
        aria-controls={`zw-rail-${id}-body`}
        onClick={onToggle}
      >
        <ChevronDown size={12} aria-hidden="true" className="zw-rail-chevron" data-collapsed={collapsed ? 'true' : undefined} />
        <span>{title}</span>
        {live && <StatusDot kind="running" />}
        {count !== undefined && count > 0 && (
          <span className="ml-auto tabular-nums text-[var(--cds-text-muted)] font-medium">{count}</span>
        )}
      </button>
      <div
        id={`zw-rail-${id}-body`}
        className="cds-grid-collapse zw-rail-section-body"
        data-open={collapsed ? 'false' : 'true'}
        inert={collapsed || undefined}
        aria-hidden={collapsed || undefined}
      >
        <div className="cds-grid-collapse-inner flex flex-col gap-0.5">{children}</div>
      </div>
    </section>
  )
}

function RailNavItem({
  icon,
  label,
  active,
  muted,
  badge,
  onClick,
}: {
  icon: ReactNode
  label: string
  active?: boolean
  muted?: boolean
  badge?: number
  onClick: () => void
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-current={active ? 'page' : undefined}
      className="zw-rail-nav"
      data-active={active ? 'true' : undefined}
      data-muted={muted ? 'true' : undefined}
    >
      {icon}
      <span className="flex-1 min-w-0 truncate">{label}</span>
      {badge !== undefined && badge > 0 && (
        <ZwBadge tone="info" className="tabular-nums">
          {badge}
        </ZwBadge>
      )}
    </button>
  )
}

export function MissionRail({
  sessions,
  activeSessionId,
  splitSessionId,
  activeRuns,
  sessionsById,
  pinnedSessionIds,
  collapsed,
  mobileOpen,
  activeSection,
  schedulesActive,
  scheduleRunningCount = 0,
  canManageGovernance,
  hasMore,
  loadingMore,
  onToggleCollapse,
  onMobileOpenChange,
  onNewSession,
  onSelectSession,
  onTogglePin,
  onToggleSplit,
  onStopSession,
  onDeleteSession,
  onLoadMore,
  onSelectSection,
  onOpenSchedules,
  onOpenGovernance,
}: MissionRailProps) {
  const [query, setQuery] = useState('')
  const [nowMs, setNowMs] = useState(() => Date.now())
  const [collapsedSections, setCollapsedSections] = useState<Record<string, boolean>>({})
  const railSearchRef = useRef<HTMLInputElement | null>(null)
  const drawerSearchRef = useRef<HTMLInputElement | null>(null)

  const activeRunCount = useMemo(
    () => Object.values(activeRuns).filter((r) => isRunActiveStatus(r)).length,
    [activeRuns],
  )

  useEffect(() => {
    const timer = window.setInterval(() => setNowMs(Date.now()), activeRunCount > 0 ? 5000 : 60_000)
    return () => window.clearInterval(timer)
  }, [activeRunCount])

  // "/" 快速聚焦搜索：仅当目标输入框可见时才拦截按键
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== '/' || e.metaKey || e.ctrlKey || e.altKey) return
      if (isSlashBlocked(e)) return
      const el = mobileOpen ? drawerSearchRef.current : railSearchRef.current
      if (!el || el.offsetParent === null) return
      if (
        !mobileOpen &&
        Array.from(document.querySelectorAll('[role="dialog"]')).some(
          (n) => n instanceof HTMLElement && n.offsetParent !== null,
        )
      ) {
        return
      }
      e.preventDefault()
      el.focus()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [mobileOpen])

  useEffect(() => {
    if (!mobileOpen) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || e.isComposing) return
      onMobileOpenChange(false)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [mobileOpen, onMobileOpenChange])

  const localStreamingIds = useMemo(() => {
    const set = new Set<string>()
    for (const [id, rt] of Object.entries(sessionsById)) {
      if (rt.streaming && id !== '__new__') set.add(id)
    }
    return set
  }, [sessionsById])

  const groups = useMemo(
    () =>
      groupSessionsForMissionRail(sessions, {
        activeRuns,
        pinnedIds: pinnedSessionIds,
        query,
        localStreamingIds,
      }),
    [sessions, activeRuns, pinnedSessionIds, query, localStreamingIds],
  )

  const mineBuckets = useMemo(() => bucketSessionsByDate(groups.mine, nowMs), [groups.mine, nowMs])
  const pinnedSet = useMemo(() => new Set(pinnedSessionIds), [pinnedSessionIds])
  const isEmpty =
    groups.running.length === 0 &&
    groups.pinned.length === 0 &&
    groups.mine.length === 0 &&
    groups.system.length === 0

  const toggleSection = (key: string) =>
    setCollapsedSections((prev) => ({ ...prev, [key]: !prev[key] }))

  const renderRows = (items: AiSession[]) =>
    items.map((s) => (
      <SessionRowCard
        key={s.id}
        session={s}
        active={activeSection === 'chat' && !schedulesActive && s.id === activeSessionId}
        splitActive={s.id === splitSessionId}
        pinned={pinnedSet.has(s.id)}
        run={activeRuns[s.id]}
        runtime={sessionsById[s.id]}
        nowMs={nowMs}
        onSelect={() => {
          onSelectSession(s)
          if (mobileOpen) onMobileOpenChange(false)
        }}
        onTogglePin={() => onTogglePin(s.id)}
        onToggleSplit={() => onToggleSplit(s.id)}
        onStop={() => onStopSession(s.id, resolveEffectiveControlTurnId(sessionsById[s.id], activeRuns[s.id]))}
        onDelete={() => onDeleteSession(s)}
      />
    ))

  const renderSection = (
    surface: RailSurface,
    key: string,
    title: string,
    items: AiSession[],
    opts?: { live?: boolean; count?: boolean },
  ) => {
    if (items.length === 0) return null
    return (
      <RailSection
        key={key}
        id={`${surface}-${key}`}
        title={title}
        count={opts?.count ? items.length : undefined}
        live={opts?.live}
        collapsed={Boolean(collapsedSections[key]) && !query}
        onToggle={() => toggleSection(key)}
      >
        {renderRows(items)}
      </RailSection>
    )
  }

  const railContent = (isDrawer: boolean) => {
    const surface: RailSurface = isDrawer ? 'drawer' : 'rail'
    const closeDrawer = () => {
      if (isDrawer) onMobileOpenChange(false)
    }
    return (
      <aside
        aria-label="知微工作台任务导航栏"
        data-cds="AiSessionSidebar"
        className="zw-rail"
        role={isDrawer ? 'dialog' : undefined}
        aria-modal={isDrawer ? true : undefined}
      >
        <div className="px-3 pt-3 pb-2 flex items-center gap-2 shrink-0">
          <button
            type="button"
            className="zw-rail-new"
            onClick={() => {
              onNewSession()
              closeDrawer()
            }}
          >
            <span className="zw-rail-new-icon" aria-hidden="true">
              <Plus size={14} strokeWidth={2.2} />
            </span>
            <span>新建诊断</span>
          </button>

          <ZwButton
            variant="ghost"
            size="icon"
            aria-label={isDrawer ? '关闭导航栏' : '收起导航栏'}
            title={isDrawer ? '关闭' : '收起任务栏'}
            onClick={() => (isDrawer ? onMobileOpenChange(false) : onToggleCollapse())}
          >
            {isDrawer ? <X size={15} aria-hidden="true" /> : <PanelLeftClose size={15} aria-hidden="true" />}
          </ZwButton>
        </div>

        <div className="px-3 pb-2 shrink-0">
          <div className="zw-rail-search cds-composite-input" data-cds-composite-input="">
            <Search size={13} className="shrink-0 text-[var(--cds-text-muted)]" aria-hidden="true" />
            <ZwInput
              ref={isDrawer ? drawerSearchRef : railSearchRef}
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              onKeyDown={(e) => {
                if (e.nativeEvent.isComposing || e.keyCode === 229) return
                if (e.key === 'Escape') {
                  e.preventDefault()
                  if (query) setQuery('')
                  else e.currentTarget.blur()
                }
              }}
              placeholder="搜索诊断或模型"
              aria-label="搜索诊断记录"
              className="zw-rail-search-input"
            />
            {query ? (
              <button
                type="button"
                aria-label="清除搜索"
                onClick={() => setQuery('')}
                className="zw-rail-search-clear"
              >
                <X size={12} aria-hidden="true" />
              </button>
            ) : (
              <kbd className="zw-rail-kbd" aria-hidden="true">
                /
              </kbd>
            )}
          </div>
        </div>

        <div className="relative flex-1 min-h-0 flex flex-col">
          <ProgressiveBlur
            direction="top"
            blurLayers={4}
            blurIntensity={0.4}
            className="pointer-events-none absolute inset-x-0 top-0 z-10 h-5"
          />
          <nav aria-label="诊断记录" className="flex-1 min-h-0 overflow-y-auto px-2 pt-1 pb-3 cds-scroll-mask-y flex flex-col gap-3">
            {renderSection(surface, 'running', '运行中', groups.running, { live: true, count: true })}
            {renderSection(surface, 'pinned', '置顶', groups.pinned)}
            {mineBuckets.map((b) => renderSection(surface, `mine-${b.key}`, b.label, b.items))}
            {renderSection(surface, 'system', '告警分诊与巡检', groups.system, { count: true })}

            {isEmpty && (
              <div className="zw-rail-empty">
                <span className="zw-rail-empty-icon" aria-hidden="true">
                  {query ? <Search size={16} /> : <MessageSquareText size={16} />}
                </span>
                <p className="text-footnote text-[var(--cds-text-secondary)] m-0 text-pretty">
                  {query ? `没有匹配「${query}」的诊断` : '还没有诊断记录'}
                </p>
                {!query && (
                  <p className="text-caption text-[var(--cds-text-muted)] m-0">从「新建诊断」开始第一次排查</p>
                )}
              </div>
            )}

            {hasMore && (
              <ZwButton variant="ghost" size="xs" loading={loadingMore} onClick={onLoadMore} className="w-full shrink-0">
                {loadingMore ? '加载中…' : '加载更早的记录'}
              </ZwButton>
            )}
          </nav>
          <ProgressiveBlur
            direction="bottom"
            blurLayers={4}
            blurIntensity={0.4}
            className="pointer-events-none absolute inset-x-0 bottom-0 z-10 h-5"
          />
        </div>

        <LayoutGroup id={`mission-rail-${surface}`}>
          <div className="zw-rail-footer">
            <AnimatedBackground
              layoutGroupId={`mission-rail-nav-${surface}`}
              value={schedulesActive ? 'schedules' : activeSection === 'models' ? 'models' : activeSection === 'memory' ? 'memory' : ''}
              className="bg-[var(--cds-tint-interact)] rounded-[10px]"
            >
              <button
                data-id="schedules"
                type="button"
                aria-current={schedulesActive ? 'page' : undefined}
                className="zw-rail-nav w-full justify-start"
                data-active={schedulesActive ? 'true' : undefined}
                onClick={() => {
                  onOpenSchedules()
                  closeDrawer()
                }}
              >
                <Clock size={14} aria-hidden="true" />
                <span className="flex-1 min-w-0 truncate text-left">定时巡检任务</span>
                {scheduleRunningCount > 0 && (
                  <ZwBadge tone="info" className="tabular-nums">
                    {scheduleRunningCount}
                  </ZwBadge>
                )}
              </button>
              <button
                data-id="models"
                type="button"
                aria-current={activeSection === 'models' && !schedulesActive ? 'page' : undefined}
                className="zw-rail-nav w-full justify-start"
                data-active={activeSection === 'models' && !schedulesActive ? 'true' : undefined}
                onClick={() => {
                  onSelectSection('models')
                  closeDrawer()
                }}
              >
                <Cpu size={14} aria-hidden="true" />
                <span className="flex-1 min-w-0 truncate text-left">模型与额度</span>
              </button>
              <button
                data-id="memory"
                type="button"
                aria-current={activeSection === 'memory' && !schedulesActive ? 'page' : undefined}
                className="zw-rail-nav w-full justify-start"
                data-active={activeSection === 'memory' && !schedulesActive ? 'true' : undefined}
                onClick={() => {
                  onSelectSection('memory')
                  closeDrawer()
                }}
              >
                <BookOpen size={14} aria-hidden="true" />
                <span className="flex-1 min-w-0 truncate text-left">记忆与经验</span>
              </button>
            </AnimatedBackground>
            {canManageGovernance && (
              <RailNavItem
                icon={<Settings2 size={14} aria-hidden="true" />}
                label="知微治理"
                muted
                onClick={() => {
                  onOpenGovernance()
                  closeDrawer()
                }}
              />
            )}
          </div>
        </LayoutGroup>
      </aside>
    )
  }

  return (
    <>
      {!collapsed && <div className="hidden lg:block h-full shrink-0">{railContent(false)}</div>}
      {mobileOpen &&
        typeof document !== 'undefined' &&
        createPortal(
          <div className="fixed inset-0 z-50 flex lg:hidden">
            <div
              className="zw-rail-scrim fixed inset-0"
              onClick={() => onMobileOpenChange(false)}
              aria-hidden="true"
            />
            <div className="zw-rail-drawer relative z-10 h-full">{railContent(true)}</div>
          </div>,
          document.body,
        )}
    </>
  )
}
