// Adapted from React Bits Micro `AgentGate` onto KubeZhiwei CDS 4.0 tokens.
// Matte security gate badge indicating approval risk tier for HITL tool cards.
import { ShieldAlert, ShieldCheck } from 'lucide-react'
import { cn } from '../../lib/cn'

export interface AgentGateProps {
  riskLevel: 'standard' | 'high'
  status: 'pending' | 'approved' | 'denied' | 'timeout' | 'stale'
  label?: string
  className?: string
}

export function AgentGate({ riskLevel, status, label, className }: AgentGateProps) {
  const isHigh = riskLevel === 'high'
  const Icon = isHigh ? ShieldAlert : ShieldCheck
  const toneClass =
    status === 'denied' || status === 'timeout'
      ? 'bg-[var(--cds-tint-error)] text-[var(--cds-error)]'
      : status === 'approved'
        ? 'bg-[var(--cds-tint-success)] text-[var(--cds-success)]'
        : isHigh
          ? 'bg-[var(--cds-tint-high)] text-[var(--cds-high)]'
          : 'bg-[var(--cds-tint-warning)] text-[var(--cds-warning)]'

  const resolvedLabel =
    label ??
    (status === 'approved'
      ? '已放行'
      : status === 'denied'
        ? '已拒绝'
        : status === 'timeout'
          ? '已超时'
          : status === 'stale'
            ? '已过期'
            : isHigh
              ? '高危操作确认'
              : '人工审批门禁')

  return (
    <span
      data-cds="AgentGate"
      data-risk={riskLevel}
      data-status={status}
      className={cn(
        'inline-flex shrink-0 items-center gap-1 rounded-[6px] px-1.5 py-0.5 text-[11px] font-medium whitespace-nowrap',
        toneClass,
        className,
      )}
    >
      <Icon size={11} aria-hidden="true" />
      <span>{resolvedLabel}</span>
    </span>
  )
}
