// Backup 页三张表共用的小件：状态标签、本地时间格、名称格。
import type { ReactNode } from 'react'
import { CopyButton, Dot, Mono } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { fmtTime } from '../../lib/format'
import { phaseTone, utcValue } from './backupModel'

export function PhaseBadge({ phase, fallback = '—' }: { phase?: string; fallback?: string }) {
  if (!phase) return <Badge>{fallback}</Badge>
  return (
    <Badge tone={phaseTone(phase)}>
      <Dot color="currentColor" pulse={phase.toLowerCase() === 'inprogress'} />
      {phase}
    </Badge>
  )
}

export function LocalTimeCell({ iso }: { iso?: string }) {
  const text = fmtTime(iso)
  if (!iso) return <span className="tabular-nums">{text}</span>
  return (
    <SimpleTooltip title={utcValue(iso)}>
      <span className="tabular-nums">{text}</span>
    </SimpleTooltip>
  )
}

/** 名称格：等宽加粗 + 省略 + 悬停复制钮；传 onOpen 时名称是可点的链接色按钮（备份记录点名称开详情）。 */
export function BackupNameCell({ name, onOpen, suffix }: { name?: string; onOpen?: (name: string) => void; suffix?: ReactNode }) {
  const label = (
    <Mono className="block truncate font-semibold">{name}</Mono>
  )
  return (
    <span className="cds-copy-trigger" style={{ gap: 6, maxWidth: '100%' }}>
      <SimpleTooltip title={name}>
        {onOpen && name ? (
          <button
            type="button"
            data-slot="backup-name-link"
            onClick={() => onOpen(name)}
            className="block min-w-0 cursor-pointer border-0 bg-transparent p-0 text-left text-[var(--cds-interact-text)] hover:text-[var(--cds-interact-hover)]"
          >
            {label}
          </button>
        ) : (
          <span className="block min-w-0">{label}</span>
        )}
      </SimpleTooltip>
      {name && <CopyButton text={name} size="xxs" iconOnly revealOnHover />}
      {suffix}
    </span>
  )
}
