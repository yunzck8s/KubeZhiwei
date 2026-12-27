// Adapted from React Bits Micro `AgentRelay` onto KubeZhiwei CDS 4.0 tokens.
// Shows handoff lineage (Orchestrator -> Subagent -> Tool) with compact hairline connector.
import { ArrowRight } from 'lucide-react'
import { cn } from '../../lib/cn'
import { StatusMark } from './StatusMark'
import type { StatusMarkState } from './StatusMark'

export interface AgentRelayNode {
  key: string
  label: string
  status?: StatusMarkState
  tone?: 'neutral' | 'interact' | 'clay' | 'info'
}

export interface AgentRelayProps {
  nodes: readonly AgentRelayNode[]
  className?: string
}

const NODE_TONE_CLS: Record<NonNullable<AgentRelayNode['tone']>, string> = {
  neutral: 'bg-[var(--cds-surface-3)] text-[var(--cds-text-secondary)]',
  interact: 'bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)]',
  clay: 'bg-[var(--cds-tint-brand)] text-[var(--cds-clay)]',
  info: 'bg-[var(--cds-tint-info)] text-[var(--cds-info)]',
}

export function AgentRelay({ nodes, className }: AgentRelayProps) {
  if (nodes.length === 0) return null
  return (
    <div
      data-cds="AgentRelay"
      className={cn('inline-flex max-w-full flex-wrap items-center gap-1', className)}
    >
      {nodes.map((node, i) => (
        <span key={node.key} className="inline-flex min-w-0 items-center gap-1">
          {i > 0 && (
            <ArrowRight
              size={10}
              aria-hidden="true"
              className="shrink-0 text-[var(--cds-text-muted)]"
            />
          )}
          <span
            className={cn(
              'inline-flex max-w-[160px] items-center gap-1 rounded-[6px] px-1.5 py-0.5 text-[11px] font-medium truncate',
              NODE_TONE_CLS[node.tone ?? 'neutral'],
            )}
          >
            {node.status && <StatusMark status={node.status} size={10} />}
            <span className="truncate">{node.label}</span>
          </span>
        </span>
      ))}
    </div>
  )
}
