// Adapted from React Bits Micro `CallChip` onto KubeZhiwei CDS 4.0 tokens.
// Compact tool invocation badge with status mark, duration pill, and slow warning (>5s).
import type { ReactNode } from 'react'
import { cn } from '../../lib/cn'
import { StatusMark } from './StatusMark'
import type { StatusMarkState } from './StatusMark'

export interface CallChipProps {
  name: string
  status: StatusMarkState
  durationMs?: number
  count?: number
  slowThresholdMs?: number
  icon?: ReactNode
  onClick?: () => void
  className?: string
  title?: string
}

function formatMs(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return ''
  if (ms < 1000) return `${Math.round(ms)}ms`
  return `${(ms / 1000).toFixed(ms < 10_000 ? 1 : 0)}s`
}

export function CallChip({
  name,
  status,
  durationMs,
  count,
  slowThresholdMs = 5000,
  icon,
  onClick,
  className,
  title,
}: CallChipProps) {
  const isSlow = typeof durationMs === 'number' && durationMs > slowThresholdMs
  const Tag = onClick ? 'button' : 'span'
  return (
    <Tag
      type={onClick ? 'button' : undefined}
      onClick={onClick}
      title={title ?? name}
      data-cds="CallChip"
      data-status={status}
      data-slow={isSlow ? 'true' : undefined}
      className={cn(
        'inline-flex max-w-full items-center gap-1.5 rounded-[7px] px-2 py-0.5 border-0 font-mono text-[12px] leading-5',
        'bg-[var(--cds-surface-3)] text-[var(--cds-text-secondary)]',
        'ring-1 ring-[var(--cds-border-subtle)]',
        onClick && 'cursor-pointer hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)] transition-colors',
        className,
      )}
    >
      {icon ?? <StatusMark status={status} size={11} />}
      <span className="truncate max-w-[200px]">{name}</span>
      {typeof count === 'number' && count > 1 && (
        <span className="rounded-[4px] bg-[var(--cds-alpha-2)] px-1 text-[11px] font-sans font-medium tabular-nums text-[var(--cds-text-tertiary)]">
          ×{count}
        </span>
      )}
      {typeof durationMs === 'number' && Number.isFinite(durationMs) && (
        <span
          className={cn(
            'shrink-0 font-sans text-[11px] tabular-nums',
            isSlow ? 'text-[var(--cds-warning)] font-medium' : 'text-[var(--cds-text-muted)]',
          )}
        >
          {formatMs(durationMs)}
        </span>
      )}
    </Tag>
  )
}
