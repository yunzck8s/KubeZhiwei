import { useRef, useState, type PointerEvent as ReactPointerEvent, type ReactNode } from 'react'
import { useReducedMotion } from 'motion/react'
import { cn } from '@/lib/cn'

export interface LensZoomProps {
  children: ReactNode
  /** Toggle lens activation (defaults to true). */
  enabled?: boolean
  /** Magnification factor (defaults to 2). */
  zoomFactor?: number
  /** Circular lens diameter in px (defaults to 156). */
  lensSize?: number
  className?: string
}

/**
 * Free Aceternity `lens` lightweight hover magnifier for MediaLightboxViewer.
 * Zero WebGL, pure CSS clip-path + transform, disabled on touch or reduced motion.
 */
export function LensZoom({
  children,
  enabled = true,
  zoomFactor = 2,
  lensSize = 156,
  className,
}: LensZoomProps) {
  const reduce = Boolean(useReducedMotion())
  const containerRef = useRef<HTMLDivElement>(null)
  const [hovering, setHovering] = useState(false)
  const [pos, setPos] = useState({ x: 0, y: 0 })

  const active = enabled && !reduce && hovering

  const handleMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    if (!enabled || reduce || e.pointerType !== 'mouse') return
    const rect = containerRef.current?.getBoundingClientRect()
    if (!rect) return
    setPos({
      x: Math.max(0, Math.min(rect.width, e.clientX - rect.left)),
      y: Math.max(0, Math.min(rect.height, e.clientY - rect.top)),
    })
    if (!hovering) setHovering(true)
  }

  return (
    <div
      ref={containerRef}
      onPointerMove={handleMove}
      onPointerLeave={() => setHovering(false)}
      className={cn('relative inline-flex max-h-full max-w-full items-center justify-center overflow-hidden', active && 'cursor-none', className)}
    >
      {children}
      {active && (
        <div
          aria-hidden="true"
          style={{
            clipPath: `circle(${lensSize / 2}px at ${pos.x}px ${pos.y}px)`,
          }}
          className="pointer-events-none absolute inset-0 overflow-hidden"
        >
          <div
            style={{
              transform: `scale(${zoomFactor})`,
              transformOrigin: `${pos.x}px ${pos.y}px`,
            }}
            className="flex h-full w-full items-center justify-center"
          >
            {children}
          </div>
        </div>
      )}
      {active && (
        <span
          aria-hidden="true"
          style={{
            width: lensSize,
            height: lensSize,
            left: pos.x - lensSize / 2,
            top: pos.y - lensSize / 2,
          }}
          className="pointer-events-none absolute rounded-full border border-[var(--cds-border-strong)] shadow-[var(--cds-shadow-popover)]"
        />
      )}
    </div>
  )
}
