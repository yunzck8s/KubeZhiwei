import { SimpleTooltip } from '../../components/ui/tooltip'
import { resolveTechSpec } from './apmModel'
import { RuntimeIcon } from './RuntimeIcons'

export interface TechIconBadgeProps {
  icon?: string
  techName?: string
  runtimeKind?: string
  name?: string
  kind?: string
  external?: boolean
  size?: number
  showLabel?: boolean
}

export function TechIconBadge({
  icon,
  techName,
  runtimeKind,
  name,
  kind,
  external,
  size = 22,
  showLabel = false,
}: TechIconBadgeProps) {
  const spec = resolveTechSpec({ icon, techName, runtimeKind, name, kind, external })
  const svgSize = Math.max(12, Math.round(size * 0.66))
  const cleanTech = (techName ?? '').trim()
  const cleanRuntime = (runtimeKind ?? '').trim()
  const tooltipParts = [spec.label]
  if (cleanTech && cleanTech.toLowerCase() !== spec.label.toLowerCase()) {
    tooltipParts.push(cleanTech)
  }
  if (
    cleanRuntime &&
    cleanRuntime.toLowerCase() !== spec.label.toLowerCase() &&
    cleanRuntime.toLowerCase() !== cleanTech.toLowerCase()
  ) {
    tooltipParts.push(cleanRuntime)
  }
  const tooltipTitle = tooltipParts.join(' · ')

  return (
    <SimpleTooltip title={tooltipTitle} delay={120}>
      <span
        data-runtime-key={spec.iconKey}
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          gap: 6,
          flexShrink: 0,
        }}
      >
        <span
          style={{
            width: size,
            height: size,
            boxSizing: 'border-box',
            borderRadius: 6,
            background: spec.bg,
            color: spec.accent,
            display: 'inline-flex',
            alignItems: 'center',
            justifyContent: 'center',
            flexShrink: 0,
          }}
        >
          <RuntimeIcon iconKey={spec.iconKey} size={svgSize} />
        </span>
        {showLabel && (
          <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)', whiteSpace: 'nowrap' }}>
            {cleanTech || name || spec.label}
          </span>
        )}
      </span>
    </SimpleTooltip>
  )
}
