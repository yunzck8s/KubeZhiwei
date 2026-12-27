import type { RefObject } from 'react'

/** 左栏与甘特图区拖拽分割手柄（限制 [22%, 58%]，双击恢复默认 34%）。从 TraceWaterfallWorkspace 纯搬移。 */
export function WaterfallSash({
  paneRef,
  leftWidthPct,
  dragging,
  onDraggingChange,
  onLeftWidthPctChange,
}: {
  paneRef: RefObject<HTMLDivElement | null>
  leftWidthPct: number
  dragging: boolean
  onDraggingChange: (dragging: boolean) => void
  onLeftWidthPctChange: (pct: number) => void
}) {
  return (
    <div
      role="separator"
      aria-orientation="vertical"
      aria-label="拖拽调节瀑布左栏宽度"
      title="拖拽调节左栏宽度（双击恢复默认 34%）"
      onDoubleClick={() => onLeftWidthPctChange(34)}
      onPointerDown={(e) => {
        if (e.button !== 0) return
        e.preventDefault()
        e.currentTarget.setPointerCapture(e.pointerId)
        onDraggingChange(true)
      }}
      onPointerMove={(e) => {
        if (!dragging || !paneRef.current) return
        const rect = paneRef.current.getBoundingClientRect()
        if (rect.width <= 0) return
        const rawPct = ((e.clientX - rect.left) / rect.width) * 100
        onLeftWidthPctChange(Math.max(22, Math.min(58, rawPct)))
      }}
      onPointerUp={(e) => {
        if (e.currentTarget.hasPointerCapture(e.pointerId)) {
          e.currentTarget.releasePointerCapture(e.pointerId)
        }
        onDraggingChange(false)
      }}
      onPointerCancel={(e) => {
        if (e.currentTarget.hasPointerCapture(e.pointerId)) {
          e.currentTarget.releasePointerCapture(e.pointerId)
        }
        onDraggingChange(false)
      }}
      style={{
        position: 'absolute',
        left: `max(180px, ${leftWidthPct.toFixed(2)}%)`,
        top: 0,
        bottom: 0,
        width: 8,
        transform: 'translateX(-50%)',
        cursor: 'col-resize',
        zIndex: 6,
        background: dragging ? 'var(--cds-tint-interact)' : 'transparent',
      }}
    />
  )
}
