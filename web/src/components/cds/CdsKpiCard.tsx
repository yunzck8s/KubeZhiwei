// 4.3 统一 KPI 指标卡 (CdsKpiCard) —— Open Claude UI / CDS 3.1
// 内置 .kpi-lift 1px 悬浮物理抬升、可点卡 .cds-kpi-spotlight 极淡单色指针微光、
// 可选 1px 中性无框 Sparkline、RollingNumber 整数滚动与 SkeletonSweep 105° 倾斜扫光加载态。
import React from 'react'
import type { CSSProperties, KeyboardEvent, MouseEvent, ReactNode } from 'react'
import { RollingNumber } from './RollingNumber'
import { SkeletonSweep } from './StatusIndicators'

export interface CdsKpiCardProps {
  label: ReactNode
  value: ReactNode
  sub?: ReactNode
  foot?: ReactNode
  icon?: ReactNode
  accentColor?: string
  valueColor?: string
  onClick?: () => void
  loading?: boolean
  /** 可选真实时间序列微折线（>= 2 个有限数值时渲染 1px 中性无框 SVG Sparkline） */
  sparkline?: readonly number[]
  /** 传入非负整数时自动接入 RollingNumber；传 false 可显式关闭 */
  rolling?: boolean
  style?: CSSProperties
}

function KpiSparkline({ points }: { points: readonly number[] }) {
  const w = 64
  const h = 20
  const padY = 2
  const min = Math.min(...points)
  const max = Math.max(...points)
  const span = max - min
  const coords = points
    .map((v, idx) => {
      const x = points.length === 1 ? w / 2 : (idx / (points.length - 1)) * w
      const y = span === 0 ? h / 2 : padY + (1 - (v - min) / span) * (h - padY * 2)
      return `${x.toFixed(1)},${y.toFixed(1)}`
    })
    .join(' ')

  return (
    <svg
      width={w}
      height={h}
      viewBox={`0 0 ${w} ${h}`}
      aria-hidden="true"
      style={{ display: 'block', flexShrink: 0, overflow: 'visible' }}
    >
      <polyline
        points={coords}
        fill="none"
        stroke="var(--cds-text-tertiary)"
        strokeWidth={1}
        strokeLinecap="round"
        strokeLinejoin="round"
        vectorEffect="non-scaling-stroke"
      />
    </svg>
  )
}

export function CdsKpiCard({
  label,
  value,
  sub,
  foot,
  icon,
  accentColor,
  valueColor,
  onClick,
  loading = false,
  sparkline,
  rolling = true,
  style,
}: CdsKpiCardProps): React.JSX.Element {
  const clickable = Boolean(onClick)
  const validSpark = (sparkline ?? []).filter((n) => Number.isFinite(n))
  const shouldRoll = rolling && typeof value === 'number' && Number.isInteger(value) && value >= 0

  const handleMouseMove = clickable
    ? (e: MouseEvent<HTMLDivElement>) => {
        const el = e.currentTarget
        const rect = el.getBoundingClientRect()
        el.style.setProperty('--spot-x', `${e.clientX - rect.left}px`)
        el.style.setProperty('--spot-y', `${e.clientY - rect.top}px`)
        el.style.setProperty('--spot-opacity', '1')
      }
    : undefined

  const handleMouseLeave = clickable
    ? (e: MouseEvent<HTMLDivElement>) => {
        e.currentTarget.style.setProperty('--spot-opacity', '0')
      }
    : undefined

  const handleKeyDown = clickable
    ? (e: KeyboardEvent<HTMLDivElement>) => {
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault()
          onClick?.()
        }
      }
    : undefined

  return (
    <div
      onClick={onClick}
      onKeyDown={handleKeyDown}
      role={clickable ? 'button' : undefined}
      tabIndex={clickable ? 0 : undefined}
      className={clickable ? 'kpi-lift' : undefined}
      style={{
        cursor: clickable ? 'pointer' : undefined,
        height: '100%',
        borderRadius: 'var(--radius-card)',
        ...style,
      }}
    >
      <div
        data-cds="Card"
        className={clickable ? 'cds-kpi-spotlight' : undefined}
        onMouseMove={handleMouseMove}
        onMouseLeave={handleMouseLeave}
        style={{
          height: '100%',
          background: 'var(--cds-surface-2)',
          borderRadius: 'var(--radius-card)',
          padding: 'var(--cds-card-pad)',
          boxShadow: 'var(--cds-panel-shadow)',
          display: 'flex',
          flexDirection: 'column',
          justifyContent: 'space-between',
          gap: 8,
        }}
      >
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 8,
          }}
        >
          <span
            style={{
              fontSize: 12,
              fontWeight: 'var(--cds-wght-medium, 500)',
              color: 'var(--cds-text-tertiary)',
            }}
          >
            {label}
          </span>
          {icon && (
            <span
              style={{
                width: 26,
                height: 26,
                borderRadius: 8,
                background: accentColor ? `color-mix(in srgb, ${accentColor} 12%, transparent)` : 'var(--cds-surface-3)',
                color: accentColor ?? 'var(--cds-text-secondary)',
                display: 'inline-flex',
                alignItems: 'center',
                justifyContent: 'center',
                fontSize: 13,
                flexShrink: 0,
              }}
            >
              {icon}
            </span>
          )}
        </div>

        {loading ? (
          <div style={{ padding: '4px 0' }}>
            <SkeletonSweep width="62%" height={24} radius={6} />
          </div>
        ) : (
          <div style={{ display: 'flex', alignItems: 'flex-end', justifyContent: 'space-between', gap: 10 }}>
            <div style={{ display: 'flex', alignItems: 'baseline', gap: 8, flexWrap: 'wrap', minWidth: 0 }}>
              <span
                className="tabular-nums"
                style={{
                  fontSize: 22,
                  fontWeight: 'var(--cds-wght-semibold, 600)',
                  letterSpacing: '-0.02em',
                  color: valueColor ?? 'var(--cds-text-primary)',
                  lineHeight: 1.2,
                }}
              >
                {shouldRoll ? <RollingNumber value={value} /> : value}
              </span>
              {sub && (
                <span
                  className="tabular-nums"
                  style={{
                    fontSize: 12,
                    color: 'var(--cds-text-tertiary)',
                  }}
                >
                  {sub}
                </span>
              )}
            </div>
            {validSpark.length >= 2 && <KpiSparkline points={validSpark} />}
          </div>
        )}

        {foot && (
          <div
            className="tabular-nums"
            style={{
              fontSize: 12,
              color: 'var(--cds-text-tertiary)',
              marginTop: 2,
              textWrap: 'balance',
            }}
          >
            {foot}
          </div>
        )}
      </div>
    </div>
  )
}
