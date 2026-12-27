import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useNavigate } from 'react-router-dom'
import { AnimatePresence, motion, useReducedMotion } from 'motion/react'
import {
  BellRing,
  Bot,
  CalendarClock,
  CheckCircle2,
  ChevronRight,
  LoaderCircle,
  ShieldAlert,
} from 'lucide-react'
import { DynamicIsland, DynamicIslandLabel } from '../motion/DynamicIsland'
import {
  useGlobalAgentTelemetry,
  countPendingConfirms,
} from '../../stores/useGlobalAgentTelemetry'
import { EASE_OUT_APPLE, fasterExit } from '../../lib/motion'
import { operationLabels, useLocalOperations } from '../../stores/localOperations'

export interface DynamicIslandStatusProps {
  /** Critical firing alerts count passed from TopNav (avoids duplicate alert polling). */
  firingCount?: number
  alertsStatus?: string
  /** Whether current user can access Zhiwei agent endpoints. */
  canChat?: boolean
  canReadSchedules?: boolean
  /** Whether current user can access alerts page. */
  canReadAlerts?: boolean
}

type IslandTone = 'idle' | 'warning' | 'ai' | 'info' | 'error'

/**
 * Global Dynamic Island status pill embedded inside `TopNav`.
 * - Idle: compact cluster health pulse pill.
 * - Active: morphs to surface running Zhiwei diagnoses, scheduled inspections,
 *   pending MCP tool approvals, and active alerts with one-click deep links.
 * - On `/ai-assistant`, silently yields the currently focused session so it never
 *   duplicates `ZhiweiFloatingHud`.
 * - Dropdown panel portals to `document.body` at `z-index: 60` (escapes `TopNav z-10`,
 *   above `ZhiweiFloatingHud z-30` & `ExpandableScreen`/`MorphSurface z-40`, strictly below `Dialog z-[1000]`).
 */
export function DynamicIslandStatus({
  firingCount = 0,
  alertsStatus,
  canChat = false,
  canReadSchedules = false,
  canReadAlerts = false,
}: DynamicIslandStatusProps) {
  const navigate = useNavigate()
  const reduce = useReducedMotion()
  const [open, setOpen] = useState(false)
  const [panelPos, setPanelPos] = useState<{ top: number; right: number }>({ top: 56, right: 20 })
  const anchorRef = useRef<HTMLDivElement>(null)
  const panelRef = useRef<HTMLDivElement>(null)

  const syncPanelPos = useCallback(() => {
    const rect = anchorRef.current?.getBoundingClientRect()
    if (!rect) return
    setPanelPos({
      top: Math.round(rect.bottom + 8),
      right: Math.max(12, Math.min(window.innerWidth - (panelRef.current?.offsetWidth ?? 312) - 12, Math.round(window.innerWidth - rect.right))),
    })
  }, [])

  useLayoutEffect(() => {
    if (!open) return
    syncPanelPos()
    window.addEventListener('resize', syncPanelPos)
    window.addEventListener('scroll', syncPanelPos, true)
    return () => {
      window.removeEventListener('resize', syncPanelPos)
      window.removeEventListener('scroll', syncPanelPos, true)
    }
  }, [open, syncPanelPos])

  const activeRuns = useGlobalAgentTelemetry((s) => s.activeRuns)
  const eventsConnected = useGlobalAgentTelemetry((s) => s.eventsConnected)
  const scheduleCounts = useGlobalAgentTelemetry((s) => s.scheduleCounts)
  const yieldedSessionId = useGlobalAgentTelemetry((s) => s.focusedSessionId)

  const backgroundRuns = useMemo(() => {
    if (!canChat) return []
    return Object.values(activeRuns).filter(
      (run) => !yieldedSessionId || run.session_id !== yieldedSessionId,
    )
  }, [canChat, activeRuns, yieldedSessionId])

  const backgroundPendingConfirms = useMemo(() => {
    if (!canChat) return 0
    return countPendingConfirms(activeRuns, yieldedSessionId)
  }, [canChat, activeRuns, yieldedSessionId])

  const runningSchedules = canReadSchedules ? scheduleCounts.running : 0
  const alertsCount = canReadAlerts ? firingCount : 0
  const operations = useLocalOperations()
  const operationLabel = operations.length === 1 ? operationLabels[operations[0].kind] : '后台操作'

  const hasActivity =
    operations.length > 0 ||
    backgroundPendingConfirms > 0 ||
    backgroundRuns.length > 0 ||
    runningSchedules > 0 ||
    alertsCount > 0

  const summary = useMemo<{
    tone: IslandTone
    label: string
    count: number
    ariaLabel: string
  }>(() => {
    if (backgroundPendingConfirms > 0) {
      return {
        tone: 'warning',
        label: '待确认',
        count: backgroundPendingConfirms,
        ariaLabel: `动态岛：${backgroundPendingConfirms} 项工具调用等待审批`,
      }
    }
    if (backgroundRuns.length > 0) {
      return {
        tone: 'ai',
        label: '知微运行中',
        count: backgroundRuns.length,
        ariaLabel: `动态岛：${backgroundRuns.length} 个后台知微会话运行中`,
      }
    }
    if (runningSchedules > 0) {
      return {
        tone: 'info',
        label: '巡检中',
        count: runningSchedules,
        ariaLabel: `动态岛：${runningSchedules} 项定时巡检正在运行`,
      }
    }
    if (alertsCount > 0) {
      return {
        tone: 'error',
        label: '严重告警',
        count: alertsCount,
        ariaLabel: `动态岛：${alertsCount} 条严重告警`,
      }
    }
    if (operations.length) {
      return {
        tone: 'info',
        label: operationLabel,
        count: operations.length,
        ariaLabel: `动态岛：${operations.length} 项${operationLabel}正在执行`,
      }
    }
    const label = alertsStatus ?? (canChat && !eventsConnected ? '知微未连接' : '暂无动态')
    return {
      tone: 'idle',
      label,
      count: 0,
      ariaLabel: `动态岛：${label}`,
    }
  }, [backgroundPendingConfirms, backgroundRuns.length, runningSchedules, alertsCount, alertsStatus, canChat, eventsConnected, operations.length, operationLabel])

  useEffect(() => {
    if (!open) return
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node
      if (anchorRef.current?.contains(target) || panelRef.current?.contains(target)) {
        return
      }
      setOpen(false)
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.isComposing && e.keyCode !== 229) {
        setOpen(false)
      }
    }
    document.addEventListener('pointerdown', onPointerDown)
    window.addEventListener('keydown', onKeyDown)
    return () => {
      document.removeEventListener('pointerdown', onPointerDown)
      window.removeEventListener('keydown', onKeyDown)
    }
  }, [open])

  const jumpTo = (to: string) => {
    setOpen(false)
    navigate(to)
  }

  return (
    <div ref={anchorRef} className="cds-dynamic-island-anchor">
      <DynamicIsland
        size={hasActivity ? 'expanded' : 'compact'}
        layoutGroupId="global-dynamic-island"
        className="cds-dynamic-island"
      >
        <button
          type="button"
          onClick={() => setOpen((prev) => !prev)}
          aria-expanded={open}
          aria-label={summary.ariaLabel}
          title={summary.ariaLabel}
          data-tone={summary.tone}
          data-active={hasActivity ? 'true' : 'false'}
          className="cds-dynamic-island-btn cds-btn-squish"
        >
          <span
            aria-hidden="true"
            className="cds-dynamic-island-dot"
            data-tone={summary.tone}
            data-live={hasActivity ? 'true' : 'false'}
          />
          <DynamicIslandLabel className="cds-dynamic-island-label">
            <span className="cds-dynamic-island-text">{summary.label}</span>
            {summary.count > 0 ? (
              <span className="cds-dynamic-island-count tabular-nums">{summary.count}</span>
            ) : null}
          </DynamicIslandLabel>
        </button>
      </DynamicIsland>

      {typeof document !== 'undefined'
        ? createPortal(
            <AnimatePresence>
              {open ? (
                <motion.div
                  ref={panelRef}
                  role="region"
                  aria-label="全局实时动态"
                  style={{ top: panelPos.top, right: panelPos.right }}
                  initial={reduce ? { opacity: 1 } : { opacity: 0, scale: 0.96, y: -4 }}
                  animate={{ opacity: 1, scale: 1, y: 0 }}
                  exit={
                    reduce
                      ? { opacity: 0, transition: { duration: 0 } }
                      : { opacity: 0, scale: 0.97, y: -3, transition: { duration: fasterExit(0.16), ease: EASE_OUT_APPLE } }
                  }
                  transition={reduce ? { duration: 0 } : { duration: 0.18, ease: EASE_OUT_APPLE }}
                  className="cds-dynamic-island-panel"
                >
            <div className="cds-dynamic-island-panel-head">
              <span className="cds-dynamic-island-panel-title">实时态势</span>
              <span className="cds-dynamic-island-panel-status">
                {canChat ? (eventsConnected ? 'SSE 已连接' : '事件流未连接') : '观测模式'}
              </span>
            </div>

            {!hasActivity ? (
              <div className="cds-dynamic-island-empty">
                <CheckCircle2 size={15} style={{ color: 'var(--cds-success)', flexShrink: 0 }} aria-hidden="true" />
                <div>
                  <div className="cds-dynamic-island-row-title">{summary.label}</div>
                  <div className="cds-dynamic-island-row-sub">
                    {canReadSchedules && scheduleCounts.enabled > 0
                      ? `已启用 ${scheduleCounts.enabled} 项定时巡检`
                      : '仅显示有权限查看的任务与严重告警'}
                  </div>
                </div>
              </div>
            ) : (
              <div className="cds-dynamic-island-list">
                {backgroundPendingConfirms > 0 &&
                  backgroundRuns
                    .filter((r) => (r.pending_confirms ?? 0) > 0)
                    .map((run) => (
                      <button
                        key={`confirm-${run.session_id}`}
                        type="button"
                        onClick={() => jumpTo(`/ai-assistant?session=${encodeURIComponent(run.session_id)}`)}
                        className="cds-dynamic-island-row"
                        data-tone="warning"
                      >
                        <ShieldAlert size={14} className="cds-dynamic-island-row-icon" aria-hidden="true" />
                        <span className="cds-dynamic-island-row-body">
                          <span className="cds-dynamic-island-row-title">
                            {run.title || '后台知微会话'}
                          </span>
                          <span className="cds-dynamic-island-row-sub tabular-nums">
                            {run.pending_confirms} 项写工具等待审批
                          </span>
                        </span>
                        <ChevronRight size={13} className="cds-dynamic-island-row-arrow" aria-hidden="true" />
                      </button>
                    ))}

                {backgroundRuns
                  .filter((r) => (r.pending_confirms ?? 0) === 0)
                  .map((run) => (
                    <button
                      key={`run-${run.session_id}`}
                      type="button"
                      onClick={() => jumpTo(`/ai-assistant?session=${encodeURIComponent(run.session_id)}`)}
                      className="cds-dynamic-island-row"
                      data-tone="ai"
                    >
                      <Bot size={14} className="cds-dynamic-island-row-icon" aria-hidden="true" />
                      <span className="cds-dynamic-island-row-body">
                        <span className="cds-dynamic-island-row-title">
                          {run.title || '知微诊断分析中'}
                        </span>
                        <span className="cds-dynamic-island-row-sub">
                          {(run.subagent_count ?? 0) > 0
                            ? `运行中 · ${run.subagent_count} 个子代理并发`
                            : '后台回合执行中'}
                        </span>
                      </span>
                      <ChevronRight size={13} className="cds-dynamic-island-row-arrow" aria-hidden="true" />
                    </button>
                  ))}

                {operations.map((op) => (
                  <button
                    key={`${op.kind}-${op.id}`}
                    type="button"
                    onClick={() => jumpTo(op.to)}
                    className="cds-dynamic-island-row"
                    data-tone="info"
                  >
                    <LoaderCircle size={14} className="cds-dynamic-island-row-icon" aria-hidden="true" />
                    <span className="cds-dynamic-island-row-body">
                      <span className="cds-dynamic-island-row-title">{operationLabels[op.kind]} · {op.phase ?? '执行中'}</span>
                      <span className="cds-dynamic-island-row-sub">{op.target}</span>
                    </span>
                    <ChevronRight size={13} className="cds-dynamic-island-row-arrow" aria-hidden="true" />
                  </button>
                ))}

                {runningSchedules > 0 ? (
                  <button
                    type="button"
                    onClick={() => jumpTo('/ai-assistant?view=schedules')}
                    className="cds-dynamic-island-row"
                    data-tone="info"
                  >
                    <CalendarClock size={14} className="cds-dynamic-island-row-icon" aria-hidden="true" />
                    <span className="cds-dynamic-island-row-body">
                      <span className="cds-dynamic-island-row-title">定时巡检任务执行中</span>
                      <span className="cds-dynamic-island-row-sub tabular-nums">
                        {runningSchedules} 项运行中 / 共 {scheduleCounts.enabled} 项启用
                      </span>
                    </span>
                    <ChevronRight size={13} className="cds-dynamic-island-row-arrow" aria-hidden="true" />
                  </button>
                ) : null}

                {alertsCount > 0 ? (
                  <button
                    type="button"
                    onClick={() => jumpTo('/alerts')}
                    className="cds-dynamic-island-row"
                    data-tone="error"
                  >
                    <BellRing size={14} className="cds-dynamic-island-row-icon" aria-hidden="true" />
                    <span className="cds-dynamic-island-row-body">
                      <span className="cds-dynamic-island-row-title">严重告警</span>
                      <span className="cds-dynamic-island-row-sub tabular-nums">
                        {alertsCount} 条正在触发，点击前往告警中心
                      </span>
                    </span>
                    <ChevronRight size={13} className="cds-dynamic-island-row-arrow" aria-hidden="true" />
                  </button>
                ) : null}
              </div>
            )}

            {canReadSchedules || canReadAlerts ? (
              <div className="cds-dynamic-island-panel-foot">
                {canReadSchedules && (
                  <button
                    type="button"
                    onClick={() => jumpTo('/ai-assistant?view=schedules')}
                    className="cds-dynamic-island-foot-link"
                  >
                    巡检任务
                  </button>
                )}
                {canReadAlerts ? (
                  <button
                    type="button"
                    onClick={() => jumpTo('/alerts')}
                    className="cds-dynamic-island-foot-link"
                  >
                    告警中心
                  </button>
                ) : null}
              </div>
            ) : null}
                </motion.div>
              ) : null}
            </AnimatePresence>,
            document.body,
          )
        : null}
    </div>
  )
}
