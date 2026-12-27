import { CircleCheck, CircleHelp, CircleStop, CircleX } from 'lucide-react'
import { Spinner } from '../../components/ui'
import type { SubagentLiveItem } from '../../stores/useZhiweiStore'

export function SubagentStatus({ item }: { item: SubagentLiveItem }) {
  const [Icon, label, tone] =
    item.raw_status === 'stopped'
      ? [CircleStop, '已停止', 'text-[var(--cds-text-secondary)]'] as const
      : item.raw_status === 'unknown'
        ? [CircleHelp, '状态未知', 'text-[var(--cds-text-tertiary)]'] as const
      : item.status === 'running'
        ? [Spinner, '运行中', 'text-[var(--cds-interact-text)]'] as const
        : item.status === 'error'
          ? [CircleX, '失败', 'text-[var(--cds-error)]'] as const
          : [CircleCheck, '已完成', 'text-[var(--cds-success)]'] as const

  return (
    <span data-cds="SubagentStatus" className={`inline-flex shrink-0 items-center gap-1 text-caption font-medium ${tone}`}>
      <Icon size={12} aria-hidden="true" />
      {label}
    </span>
  )
}
