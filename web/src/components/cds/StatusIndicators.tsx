// 2.3 状态指示灯与微动效套件 (StatusIndicators) —— Open Claude UI (CDS 2.0)
// 包含 StatusDot (9px 几何无障碍形状 + 物理呼吸/脉冲)、ClayBreatheDot、PulseRunningDot、
// QuietDotsWave (1.9s 三点跳跃时间轴波浪) 与 SkeletonSweep (105° 2.0s 级联流光骨架屏)。
import React from 'react'

export type StatusDotKind = 'ready' | 'running' | 'warning' | 'error' | 'muted' | 'unknown' | 'clay'

const DEFAULT_KIND_COLOR: Record<StatusDotKind, string> = {
  ready: 'var(--cds-success)',
  running: 'var(--cds-info)',
  warning: 'var(--cds-warning)',
  error: 'var(--cds-error)',
  muted: 'var(--cds-text-tertiary)',
  unknown: 'var(--cds-text-muted)',
  clay: 'var(--cds-clay)',
}

function inferStatusDotKind(color: string): StatusDotKind {
  const c = color.trim().toLowerCase()
  if (/error|f87171|dc2626|e05252|d1242f|ef4444/.test(c)) return 'error'
  if (/warning|e39e36|b45309|d97706|f59e0b/.test(c)) return 'warning'
  if (/muted|unknown|8b919e|666d7a/.test(c)) return 'unknown'
  if (/tertiary|9da3ae|525866|9c9a92|7d7b75/.test(c)) return 'muted'
  if (/info|60a5fa|38bdf8|2563eb/.test(c)) return 'running'
  return 'ready'
}

function renderStatusDotShape(kind: StatusDotKind): React.ReactNode {
  switch (kind) {
    case 'running':
      return (
        <>
          <circle
            cx="6"
            cy="6"
            r="4.6"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.25"
            strokeOpacity="0.45"
          />
          <circle cx="6" cy="6" r="2.25" fill="currentColor" />
        </>
      )
    case 'warning':
      return (
        <path
          d="M5.3 2.4 Q6 1.2 6.7 2.4 L10.0 8.1 Q10.7 9.3 9.3 9.3 L2.7 9.3 Q1.3 9.3 2.0 8.1 Z"
          fill="currentColor"
        />
      )
    case 'error':
      return <polygon points="6,1.2 10.8,6 6,10.8 1.2,6" fill="currentColor" />
    case 'muted':
      return <rect x="1.5" y="4.5" width="9" height="3" rx="1.5" fill="currentColor" />
    case 'unknown':
      return (
        <circle
          cx="6"
          cy="6"
          r="4"
          fill="none"
          stroke="currentColor"
          strokeWidth="1.4"
          strokeDasharray="2.1 2.1"
          strokeLinecap="round"
        />
      )
    case 'clay':
    case 'ready':
    default:
      return <circle cx="6" cy="6" r="4" fill="currentColor" />
  }
}

export function StatusDot({
  kind,
  color,
  pulse,
  label,
  style,
  className,
}: {
  kind?: StatusDotKind
  color?: string
  pulse?: boolean
  label?: React.ReactNode
  style?: React.CSSProperties
  className?: string
}) {
  const resolvedKind: StatusDotKind = kind ?? (color ? inferStatusDotKind(color) : 'ready')
  const resolvedColor = color ?? DEFAULT_KIND_COLOR[resolvedKind]
  const isRunningAnim = pulse === true || (kind === 'running' && pulse !== false)
  const isClayAnim = resolvedKind === 'clay' && pulse !== false
  const animation = isRunningAnim
    ? 'livedot 1.6s var(--cds-ease-pulse) infinite'
    : isClayAnim
      ? 'dframe-clay-breathe 2.4s var(--cds-ease-pulse) infinite'
      : undefined

  const dotNode = (
    <span
      data-cds="StatusDot"
      data-kind={resolvedKind}
      aria-hidden="true"
      className={className || undefined}
      style={{
        display: 'inline-flex',
        alignItems: 'center',
        justifyContent: 'center',
        verticalAlign: 'middle',
        width: 9,
        height: 9,
        flexShrink: 0,
        color: resolvedColor,
        animation,
        ...style,
      }}
    >
      <svg
        width={9}
        height={9}
        viewBox="0 0 12 12"
        aria-hidden="true"
        style={{ display: 'block', width: '100%', height: '100%' }}
      >
        {renderStatusDotShape(resolvedKind)}
      </svg>
    </span>
  )

  if (!label) return dotNode
  return (
    <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
      {dotNode}
      <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{label}</span>
    </span>
  )
}

export function ClayBreatheDot({
  label,
  className,
}: {
  label?: React.ReactNode
  className?: string
}) {
  return <StatusDot kind="clay" label={label} className={className} />
}

export function PulseRunningDot({
  label,
  className,
}: {
  label?: React.ReactNode
  className?: string
}) {
  return <StatusDot kind="running" label={label} className={className} />
}

export function QuietDotsWave({
  label,
  className,
}: {
  label?: React.ReactNode
  className?: string
}) {
  return (
    <span
      data-cds="QuietDotsWave"
      className={className}
      style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}
    >
      <span className="timeline-quiet-dots" aria-hidden="true">
        <span />
        <span />
        <span />
      </span>
      {label && <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{label}</span>}
    </span>
  )
}

export function SkeletonSweep({
  width = '100%',
  height = 14,
  radius = 8,
  motion = 'wave',
  index = 0,
  style,
  className,
}: {
  width?: number | string
  height?: number | string
  radius?: number | string
  motion?: 'wave' | 'lockstep'
  index?: number
  style?: React.CSSProperties
  className?: string
}) {
  const delayMs = motion === 'wave' ? index * 90 : 0
  return (
    <span
      data-cds="SkeletonSweep"
      aria-hidden="true"
      className={className}
      style={{
        position: 'relative',
        display: 'block',
        width,
        height,
        borderRadius: radius,
        background: 'var(--cds-alpha-1)',
        overflow: 'hidden',
        ...style,
      }}
    >
      <span
        style={{
          position: 'absolute',
          inset: 0,
          background:
            'linear-gradient(105deg, transparent 20%, var(--cds-skeleton-sheen) 50%, transparent 80%)',
          animation: `cds-skeleton-sweep 2s var(--cds-ease-pulse) ${delayMs}ms infinite`,
        }}
      />
    </span>
  )
}

export function SkeletonBlock({
  rows = 4,
  card = false,
  label,
}: {
  rows?: number
  card?: boolean
  label?: string
}) {
  const widths = ['92%', '76%', '85%', '60%', '88%', '70%']
  const content = (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 10, width: '100%' }}>
      {label && (
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 4 }}>
          <ClayBreatheDot />
          <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{label}</span>
        </div>
      )}
      {Array.from({ length: rows }).map((_, i) => (
        <SkeletonSweep key={i} width={widths[i % widths.length]} height={13} index={i} />
      ))}
    </div>
  )

  if (!card) return content
  return (
    <div
      style={{
        background: 'var(--cds-surface-2)',
        borderRadius: 'var(--radius-card)',
        padding: 'var(--cds-card-pad)',
        boxShadow: 'var(--cds-panel-shadow)',
      }}
    >
      {content}
    </div>
  )
}
