// TurnProcessGroup: collapsible single-rail container for assistant process steps.
// - Stays expanded while streaming, when errors occur, or while a confirmation is pending.
// - Auto-collapses 1000ms after a clean streaming completion when a conclusion is present.
// - Collapses at once when a 「【结论】」 answer settles early during streaming; `done` keeps that state.
// - Historical completed turns with a conclusion start collapsed into a single 28px disclosure row.
import { useEffect, useState, type ReactNode } from 'react'
import { Check, ChevronRight } from 'lucide-react'
import { cn } from '../../lib/cn'
import { StatusDot } from '../../components/ui'
import type { ChatTurnMsg } from '../../lib/sessionListModel'

const AUTO_COLLAPSE_MS = 1000

export interface TurnProcessGroupProps {
  streaming: boolean
  /** 流式期间结论已提前落位：直接进入已收起的完成态。 */
  settledEarly?: boolean
  hasConclusion: boolean
  recoveredAt?: number
  hasPendingConfirm: boolean
  interruption?: ChatTurnMsg['interruption']
  totalTools: number
  subagentCount: number
  durationMs?: number
  children: ReactNode
}

function fmtDuration(ms: number): string {
  const sec = Math.max(1, Math.round(ms / 1000))
  if (sec < 60) return `${sec}s`
  return `${Math.floor(sec / 60)}m${sec % 60}s`
}

export function TurnProcessGroup({
  streaming,
  settledEarly = false,
  hasConclusion,
  recoveredAt,
  hasPendingConfirm,
  interruption,
  totalTools,
  subagentCount,
  durationMs,
  children,
}: TurnProcessGroupProps) {
  const live = streaming && !settledEarly
  const complete = !live && hasConclusion && !hasPendingConfirm && !interruption
  const phase = interruption ? 'interrupted' : complete ? 'complete' : 'active'
  const [prevPhase, setPrevPhase] = useState(phase)
  const [manualOpen, setManualOpen] = useState<boolean | null>(null)
  // 历史完成回合与流式提前落位直接收起。流式结束或断线后核实了历史结论，才开始 1s 倒计时。
  const [autoCollapsed, setAutoCollapsed] = useState(
    () => complete && (settledEarly || recoveredAt == null || Date.now() - recoveredAt >= AUTO_COLLAPSE_MS),
  )
  if (prevPhase !== phase) {
    setPrevPhase(phase)
    setAutoCollapsed(phase === 'complete' && settledEarly)
    // 中断时重新展示残余正文，之后仍允许用户主动折叠。
    if (phase === 'interrupted' && manualOpen === false) setManualOpen(null)
    // 提前落位的结论被新工具挤回导轨：清掉收起并交还自动控制。
    if (prevPhase === 'complete' && phase === 'active') setManualOpen(null)
  }

  const showPendingHint = complete && !autoCollapsed && manualOpen === null
  useEffect(() => {
    if (!showPendingHint) return
    const delay = recoveredAt == null ? AUTO_COLLAPSE_MS : Math.max(0, recoveredAt + AUTO_COLLAPSE_MS - Date.now())
    const timer = window.setTimeout(() => setAutoCollapsed(true), delay)
    return () => window.clearTimeout(timer)
  }, [showPendingHint, recoveredAt])

  const expanded = hasPendingConfirm || (manualOpen ?? !autoCollapsed)
  const handleToggle = () => setManualOpen(!expanded)

  const summaryParts: string[] = []
  if (live) {
    summaryParts.push(totalTools > 0 ? `排查过程 · 已调用 ${totalTools} 次工具` : '排查过程 · 正在推理')
  } else if (interruption) {
    summaryParts.push(interruption === 'stopped' ? '排查已停止' : interruption === 'max_turns_paused' ? '排查已暂停' : '排查中断')
    if (totalTools > 0) summaryParts.push(`${totalTools} 次工具`)
  } else {
    summaryParts.push('已完成排查')
    if (totalTools > 0) summaryParts.push(`${totalTools} 次工具`)
    if (subagentCount > 0) summaryParts.push(`${subagentCount} 子代理`)
    if (durationMs && durationMs > 0) summaryParts.push(fmtDuration(durationMs))
  }

  return (
    <div className="zw-turn-process-group" data-cds="TurnProcessGroup">
      <button
        type="button"
        aria-expanded={expanded}
        onClick={handleToggle}
        className="zw-turn-process-toggle"
      >
        {live ? (
          <StatusDot kind="running" />
        ) : interruption ? (
          <StatusDot kind="error" />
        ) : (
          <Check size={13} className="shrink-0 text-[var(--cds-success)]" aria-hidden="true" />
        )}
        <span className="truncate font-medium tabular-nums">{summaryParts.join(' · ')}</span>
        {showPendingHint && (
          <span className="shrink-0 text-[11px] text-[var(--cds-interact-text)]">（1s 后自动收起）</span>
        )}
        <ChevronRight
          size={12}
          aria-hidden="true"
          className={cn(
            'shrink-0 text-[var(--cds-text-muted)] transition-transform duration-150 motion-reduce:transition-none',
            expanded && 'rotate-90',
          )}
        />
      </button>

      <div className="cds-grid-collapse" data-open={expanded ? 'true' : 'false'}>
        <div className="cds-grid-collapse-inner">
          <div className="zw-turn-process-rail">{children}</div>
        </div>
      </div>
    </div>
  )
}
