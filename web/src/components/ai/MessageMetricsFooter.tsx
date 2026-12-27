// 3.1 助手回复常显性能与用量页脚条 (MessageMetricsFooter) · Open Claude UI (CDS 4.0)
// - compact 模式：置于 MessageActionBar 右侧，单行紧凑摘要（如「1m38s · 9 步 · ¥0.579」），
//   点击/悬停打开 @base-ui/react/popover 展示速率、TTFT、主/子代理拆分及风险提示。
// - 默认模式：保留原有 Tooltip 行为兼容遗留调用方与契约测试。
import { Popover } from '@base-ui/react/popover'
import { ChevronDown } from 'lucide-react'
import { SimpleTooltip } from '../ui/tooltip'
import type { AgentCostStatus, ChatUsage } from '../../api/ai'
import { formatAssistantTurnMetrics } from '../../lib/sessionListModel'

export interface MetricsExtraRow {
  label: string
  value: string
  tone?: 'default' | 'muted' | 'warning' | 'error'
}

export function MessageMetricsFooter({
  durationMs,
  durationApiMs,
  ttftMs,
  decodeDurationMs,
  tokensPerSec,
  usage,
  costUSD,
  costStatus,
  costIncomplete,
  unpricedSteps,
  writeFailedSteps,
  costsByCurrency,
  meta,
  compact = false,
  compactSummaryParts,
  extraRows,
  disclaimer,
}: {
  durationMs?: number
  durationApiMs?: number
  ttftMs?: number
  decodeDurationMs?: number
  tokensPerSec?: number
  usage?: ChatUsage
  costUSD?: number
  costStatus?: AgentCostStatus | string
  costIncomplete?: boolean
  unpricedSteps?: number
  writeFailedSteps?: number
  costsByCurrency?: Record<string, number>
  meta?: string
  compact?: boolean
  compactSummaryParts?: string[]
  extraRows?: readonly MetricsExtraRow[]
  disclaimer?: string
}) {
  const formatted = formatAssistantTurnMetrics({
    durationMs,
    durationApiMs,
    ttftMs,
    decodeDurationMs,
    tokensPerSec,
    usage,
    costUSD,
    costStatus,
    costIncomplete,
    unpricedSteps,
    writeFailedSteps,
    costsByCurrency,
    meta,
  })

  const compactLabel =
    compactSummaryParts && compactSummaryParts.length > 0
      ? compactSummaryParts.join(' · ')
      : formatted.summaryText

  if (!compactLabel && !formatted.summaryText) return null

  const rowValueColor = (tone?: MetricsExtraRow['tone']) => {
    if (tone === 'error') return 'var(--cds-error)'
    if (tone === 'warning') return 'var(--cds-warning)'
    if (tone === 'muted') return 'var(--cds-text-tertiary)'
    return 'var(--cds-text-primary)'
  }

  const tooltipBody = (
    <div style={{ minWidth: 220, fontSize: 12, lineHeight: 1.55 }} className="tabular-nums flex flex-col gap-1">
      {formatted.tooltipRows.map((row) => (
        <div
          key={row.label}
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 14,
            fontSize: 11,
          }}
        >
          <span style={{ color: 'var(--cds-text-tertiary)' }}>{row.label}</span>
          <span style={{ color: 'var(--cds-text-primary)', fontWeight: 500 }}>{row.value}</span>
        </div>
      ))}
      {extraRows && extraRows.length > 0 && (
        <div className="mt-1 pt-1.5 border-t border-[var(--cds-border-subtle)] flex flex-col gap-1">
          {extraRows.map((row) => (
            <div
              key={`${row.label}:${row.value}`}
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 14,
                fontSize: 11,
              }}
            >
              <span style={{ color: 'var(--cds-text-tertiary)' }}>{row.label}</span>
              <span style={{ color: rowValueColor(row.tone), fontWeight: 500 }}>{row.value}</span>
            </div>
          ))}
        </div>
      )}
      {disclaimer && (
        <div className="mt-1 pt-1.5 border-t border-[var(--cds-border-subtle)] text-[11px] leading-4 text-[var(--cds-text-muted)]">
          {disclaimer}
        </div>
      )}
    </div>
  )

  if (compact) {
    return (
      <Popover.Root>
        <Popover.Trigger
          type="button"
          openOnHover
          delay={180}
          closeDelay={120}
          data-cds="MessageMetricsFooter"
          aria-label={`查看本轮性能与用量明细：${compactLabel}`}
          className="inline-flex h-6 items-center gap-1 rounded-[6px] border-0 bg-transparent px-1.5 text-[11px] tabular-nums text-[var(--cds-text-tertiary)] hover:bg-[var(--cds-surface-3)] hover:text-[var(--cds-text-primary)] cursor-pointer transition-colors"
        >
          <span className="truncate max-w-[260px]">{compactLabel}</span>
          <ChevronDown size={11} aria-hidden="true" className="shrink-0 opacity-75" />
        </Popover.Trigger>
        <Popover.Portal>
          <Popover.Positioner
            side="top"
            align="end"
            sideOffset={6}
            collisionPadding={10}
            className="cds-base-positioner"
          >
            <Popover.Popup className="cds-base-popup p-3 rounded-[10px]">
              {tooltipBody}
            </Popover.Popup>
          </Popover.Positioner>
        </Popover.Portal>
      </Popover.Root>
    )
  }

  return (
    <SimpleTooltip title={tooltipBody} side="top" align="start">
      <span
        data-cds="MessageMetricsFooter"
        className="tabular-nums"
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          fontSize: 11,
          lineHeight: '16px',
          color: 'var(--cds-text-tertiary)',
          cursor: 'default',
          userSelect: 'none',
        }}
      >
        {formatted.summaryText}
      </span>
    </SimpleTooltip>
  )
}
