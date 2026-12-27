import { useId, useMemo, useState, type PointerEvent as ReactPointerEvent } from 'react'
import { cn } from '@/lib/cn'

export interface ActivityRibbonPoint {
  value: number | null
  label?: string
}

export interface ActivityRibbonProps {
  /** Data points (supports null gaps; never backfills fake zeros). */
  data: readonly (number | ActivityRibbonPoint | null)[]
  /** SVG height in px. */
  height?: number
  /** Stroke color (defaults to var(--cds-interact)). */
  color?: string
  /** Optional unit suffix shown in scrub readout (e.g. '%'). */
  unit?: string
  /** Accessible label for the sparkline. */
  ariaLabel?: string
  /** Show inline hover readout header or floating tooltip pill. */
  showReadout?: boolean
  /** Callback invoked when user scrubs or leaves. */
  onScrub?: (point: { index: number; value: number | null; label?: string } | null) => void
  className?: string
}

interface NormalizedPoint {
  value: number | null
  label?: string
}

/**
 * React Bits `Micro/ActivityRibbon` — 0-dep interactive scrubbable SVG sparkline.
 * Preserves null gaps honestly, renders hover crosshair and `tabular-nums` readout.
 */
export function ActivityRibbon({
  data,
  height = 44,
  color = 'var(--cds-interact)',
  unit = '',
  ariaLabel = '活动趋势曲线',
  showReadout = true,
  onScrub,
  className,
}: ActivityRibbonProps) {
  const gradId = useId()
  const [hoverIdx, setHoverIdx] = useState<number | null>(null)

  const points: NormalizedPoint[] = useMemo(
    () =>
      data.map((item) => {
        if (item == null) return { value: null }
        if (typeof item === 'number') return { value: Number.isFinite(item) ? item : null }
        return {
          value: item.value != null && Number.isFinite(item.value) ? item.value : null,
          label: item.label,
        }
      }),
    [data],
  )

  const geometry = useMemo(() => {
    const validVals = points.map((p) => p.value).filter((v): v is number => v != null)
    if (validVals.length === 0) return null
    const min = Math.min(...validVals)
    const max = Math.max(...validVals)
    const span = max - min || Math.max(1, Math.abs(max) * 0.2)
    const viewW = 240
    const padY = 5
    const usableH = Math.max(8, height - padY * 2)
    const stepX = points.length > 1 ? viewW / (points.length - 1) : viewW

    const coords = points.map((p, idx) => {
      if (p.value == null) return null
      const x = idx * stepX
      const norm = (p.value - min) / span
      const y = padY + (1 - norm) * usableH
      return { x, y, value: p.value, label: p.label }
    })

    // Build discontinuous SVG path segments to keep null gaps honest
    const strokePaths: string[] = []
    let current = ''
    for (const c of coords) {
      if (!c) {
        if (current) {
          strokePaths.push(current)
          current = ''
        }
        continue
      }
      current += current ? ` L ${c.x.toFixed(1)} ${c.y.toFixed(1)}` : `M ${c.x.toFixed(1)} ${c.y.toFixed(1)}`
    }
    if (current) strokePaths.push(current)

    // Area fill uses last continuous segment covering valid points
    const validCoords = coords.filter((c): c is NonNullable<typeof c> => c != null)
    const areaPath =
      validCoords.length >= 2
        ? `M ${validCoords[0].x.toFixed(1)} ${height} ${validCoords.map((c) => `L ${c.x.toFixed(1)} ${c.y.toFixed(1)}`).join(' ')} L ${validCoords[validCoords.length - 1].x.toFixed(1)} ${height} Z`
        : ''

    return { viewW, coords, strokePaths, areaPath, lastValidIdx: coords.findLastIndex((c) => c != null) }
  }, [points, height])

  if (!geometry) {
    return (
      <div
        role="img"
        aria-label={`${ariaLabel}：暂无采样数据`}
        style={{ height }}
        className={cn('flex items-center justify-center rounded-cds-sm bg-[var(--cds-surface-3)] text-caption text-[var(--cds-text-muted)]', className)}
      >
        暂无采样
      </div>
    )
  }

  const handleMove = (e: ReactPointerEvent<SVGSVGElement>) => {
    const rect = e.currentTarget.getBoundingClientRect()
    if (rect.width <= 0 || points.length === 0) return
    const ratio = Math.min(1, Math.max(0, (e.clientX - rect.left) / rect.width))
    const idx = Math.round(ratio * (points.length - 1))
    setHoverIdx(idx)
    onScrub?.({ index: idx, value: points[idx].value, label: points[idx].label })
  }

  const handleLeave = () => {
    setHoverIdx(null)
    onScrub?.(null)
  }

  const activeIdx = hoverIdx ?? geometry.lastValidIdx
  const activeCoord = activeIdx >= 0 ? geometry.coords[activeIdx] : null
  const activePoint = activeIdx >= 0 ? points[activeIdx] : null

  return (
    <div className={cn('relative select-none', className)}>
      {showReadout && hoverIdx !== null && activePoint && (
        <div className="pointer-events-none absolute -top-5 right-0 z-10 flex items-center gap-1.5 rounded-cds-xs bg-[var(--cds-surface-3)] px-1.5 py-0.5 font-mono text-caption text-[var(--cds-text-primary)] tabular-nums">
          {activePoint.label && <span className="text-[var(--cds-text-muted)]">{activePoint.label}</span>}
          <span>
            {activePoint.value != null ? `${Math.round(activePoint.value * 10) / 10}${unit}` : '—'}
          </span>
        </div>
      )}
      <svg
        viewBox={`0 0 ${geometry.viewW} ${height}`}
        preserveAspectRatio="none"
        role="img"
        aria-label={ariaLabel}
        style={{ height }}
        onPointerMove={handleMove}
        onPointerLeave={handleLeave}
        className="block w-full cursor-crosshair overflow-visible touch-none"
      >
        <defs>
          <linearGradient id={gradId} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor={color} stopOpacity="0.22" />
            <stop offset="100%" stopColor={color} stopOpacity="0.01" />
          </linearGradient>
        </defs>
        {geometry.areaPath && <path d={geometry.areaPath} fill={`url(#${gradId})`} />}
        {geometry.strokePaths.map((d, i) => (
          <path
            key={i}
            d={d}
            fill="none"
            stroke={color}
            strokeWidth="1.75"
            strokeLinecap="round"
            strokeLinejoin="round"
            vectorEffect="non-scaling-stroke"
          />
        ))}
        {hoverIdx !== null && (
          <line
            x1={points.length > 1 ? (hoverIdx / (points.length - 1)) * geometry.viewW : geometry.viewW}
            x2={points.length > 1 ? (hoverIdx / (points.length - 1)) * geometry.viewW : geometry.viewW}
            y1={0}
            y2={height}
            stroke="var(--cds-border-strong)"
            strokeWidth="1"
            strokeDasharray="2 2"
            vectorEffect="non-scaling-stroke"
          />
        )}
        {activeCoord && (
          <circle
            cx={activeCoord.x}
            cy={activeCoord.y}
            r={hoverIdx !== null ? 3.5 : 2.5}
            fill={color}
            stroke="var(--cds-surface-2)"
            strokeWidth="1.5"
            vectorEffect="non-scaling-stroke"
          />
        )}
      </svg>
    </div>
  )
}
