// Adapted from React Bits Micro `StatusMark` onto KubeZhiwei CDS 4.0 tokens.
// Uses lucide-react@1.88.0 and geometric shape encoding for colorblind accessibility.
import { AlertCircle, CheckCircle2, Clock, Loader2, ShieldOff, XCircle } from 'lucide-react'
import { cn } from '../../lib/cn'

export type StatusMarkState = 'idle' | 'running' | 'waiting' | 'done' | 'error' | 'denied'

export interface StatusMarkProps {
  status: StatusMarkState
  size?: number
  className?: string
  ariaLabel?: string
}

export function StatusMark({ status, size = 13, className, ariaLabel }: StatusMarkProps) {
  const common = {
    size,
    strokeWidth: 1.9,
    'aria-hidden': ariaLabel ? undefined : true,
    'aria-label': ariaLabel,
    role: ariaLabel ? ('img' as const) : undefined,
  }

  switch (status) {
    case 'running':
      return (
        <span
          data-cds="StatusMark"
          data-status="running"
          className={cn('inline-flex shrink-0 items-center justify-center text-[var(--cds-info)]', className)}
        >
          <Loader2 {...common} className="animate-spin motion-reduce:animate-none" />
        </span>
      )
    case 'waiting':
      return (
        <span
          data-cds="StatusMark"
          data-status="waiting"
          className={cn('inline-flex shrink-0 items-center justify-center text-[var(--cds-warning)]', className)}
        >
          <Clock {...common} />
        </span>
      )
    case 'done':
      return (
        <span
          data-cds="StatusMark"
          data-status="done"
          className={cn('inline-flex shrink-0 items-center justify-center text-[var(--cds-success)]', className)}
        >
          <CheckCircle2 {...common} />
        </span>
      )
    case 'error':
      return (
        <span
          data-cds="StatusMark"
          data-status="error"
          className={cn('inline-flex shrink-0 items-center justify-center text-[var(--cds-error)]', className)}
        >
          <XCircle {...common} />
        </span>
      )
    case 'denied':
      return (
        <span
          data-cds="StatusMark"
          data-status="denied"
          className={cn('inline-flex shrink-0 items-center justify-center text-[var(--cds-high)]', className)}
        >
          <ShieldOff {...common} />
        </span>
      )
    default:
      return (
        <span
          data-cds="StatusMark"
          data-status="idle"
          className={cn('inline-flex shrink-0 items-center justify-center text-[var(--cds-text-muted)]', className)}
        >
          <AlertCircle {...common} className="opacity-55" />
        </span>
      )
  }
}
