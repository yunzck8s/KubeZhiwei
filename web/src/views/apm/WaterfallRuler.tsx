import { useMemo, useRef } from 'react'
import type { Dispatch, SetStateAction } from 'react'
import { Mono } from '../../components/ui'
import { formatDurationMs } from './apmModel'

export type RulerBrush = { startPct: number; curPct: number }

/** 固定时间标尺表头（右侧支持鼠标按下拖拽框选子区间局部放大 Zoom-to-range）。从 TraceWaterfallWorkspace 纯搬移。 */
export function WaterfallRuler({
  gridCols,
  rowCount,
  windowPct,
  onWindowPctChange,
  totalDurationMs,
  brush,
  onBrushChange,
}: {
  gridCols: string
  rowCount: number
  windowPct: [number, number]
  onWindowPctChange: (next: [number, number]) => void
  totalDurationMs: number
  brush: RulerBrush | null
  onBrushChange: Dispatch<SetStateAction<RulerBrush | null>>
}) {
  const rulerRef = useRef<HTMLDivElement | null>(null)

  const rulerTicks = useMemo(() => {
    const startMs = (windowPct[0] / 100) * totalDurationMs
    const spanMs = ((windowPct[1] - windowPct[0]) / 100) * totalDurationMs
    return [0, 0.25, 0.5, 0.75, 1].map((p) => ({
      pct: p * 100,
      label: formatDurationMs(startMs + spanMs * p),
    }))
  }, [windowPct, totalDurationMs])

  return (
    <div
      style={{
        display: 'grid',
        gridTemplateColumns: gridCols,
        height: 28,
        alignItems: 'center',
        background: 'var(--cds-surface-2)',
        borderBottom: 'var(--cds-ring-hairline, 1px) solid var(--cds-border-subtle)',
        fontSize: 11,
        color: 'var(--cds-text-tertiary)',
        flexShrink: 0,
      }}
    >
      <div
        style={{
          paddingInline: 12,
          height: '100%',
          display: 'flex',
          alignItems: 'center',
          borderRight: 'var(--cds-ring-hairline, 1px) solid var(--cds-border-subtle)',
          fontWeight: 600,
          overflow: 'hidden',
          textOverflow: 'ellipsis',
          whiteSpace: 'nowrap',
        }}
      >
        服务 / Span 操作树 ({rowCount})
      </div>
      <div
        ref={rulerRef}
        title="按住鼠标拖拽框选时间区间局部放大（双击重置全长）"
        onDoubleClick={() => onWindowPctChange([0, 100])}
        onPointerDown={(e) => {
          if (e.button !== 0) return
          const el = rulerRef.current
          if (!el) return
          const rect = el.getBoundingClientRect()
          if (rect.width <= 0) return
          e.preventDefault()
          e.currentTarget.setPointerCapture(e.pointerId)
          const pct = Math.max(0, Math.min(100, ((e.clientX - rect.left) / rect.width) * 100))
          onBrushChange({ startPct: pct, curPct: pct })
        }}
        onPointerMove={(e) => {
          if (!brush || !rulerRef.current) return
          const rect = rulerRef.current.getBoundingClientRect()
          if (rect.width <= 0) return
          const pct = Math.max(0, Math.min(100, ((e.clientX - rect.left) / rect.width) * 100))
          onBrushChange((prev) => (prev ? { ...prev, curPct: pct } : null))
        }}
        onPointerUp={(e) => {
          if (e.currentTarget.hasPointerCapture(e.pointerId)) {
            e.currentTarget.releasePointerCapture(e.pointerId)
          }
          if (brush && Math.abs(brush.curPct - brush.startPct) >= 1.5) {
            const low = Math.min(brush.startPct, brush.curPct)
            const high = Math.max(brush.startPct, brush.curPct)
            const curSpan = windowPct[1] - windowPct[0]
            const nextStart = Math.max(
              0,
              Math.round((windowPct[0] + (low / 100) * curSpan) * 10) / 10,
            )
            const nextEnd = Math.min(
              100,
              Math.round((windowPct[0] + (high / 100) * curSpan) * 10) / 10,
            )
            if (nextEnd - nextStart >= 0.5) {
              onWindowPctChange([nextStart, nextEnd])
            }
          }
          onBrushChange(null)
        }}
        onPointerCancel={(e) => {
          if (e.currentTarget.hasPointerCapture(e.pointerId)) {
            e.currentTarget.releasePointerCapture(e.pointerId)
          }
          onBrushChange(null)
        }}
        style={{
          position: 'relative',
          height: '100%',
          marginInline: '8px 14px',
          cursor: 'crosshair',
          userSelect: 'none',
        }}
      >
        {brush && (
          <div
            style={{
              position: 'absolute',
              left: `${Math.min(brush.startPct, brush.curPct)}%`,
              width: `${Math.abs(brush.curPct - brush.startPct)}%`,
              top: 2,
              bottom: 2,
              borderRadius: 3,
              background: 'var(--cds-tint-interact)',
              boxShadow: 'inset 0 0 0 1px var(--cds-interact)',
              pointerEvents: 'none',
            }}
          />
        )}
        {rulerTicks.map((t, i) => (
          <Mono
            key={i}
            style={{
              position: 'absolute',
              left: `${t.pct}%`,
              top: '50%',
              transform:
                i === 0
                  ? 'translate(0, -50%)'
                  : i === rulerTicks.length - 1
                    ? 'translate(-100%, -50%)'
                    : 'translate(-50%, -50%)',
              fontSize: 11,
              color: 'var(--cds-text-muted)',
              pointerEvents: 'none',
            }}
          >
            {t.label}
          </Mono>
        ))}
      </div>
    </div>
  )
}
