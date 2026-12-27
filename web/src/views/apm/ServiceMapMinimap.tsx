import { useEffect, useMemo, useRef } from 'react'
import type { CorootStatusLevel } from '../../api/coroot'
import type { CanvasLayoutNode, ViewportTransform } from './serviceMapCanvasLayout'

const MINIMAP_W = 168
const MINIMAP_H = 104
const MINIMAP_PAD = 10

const MINIMAP_STATUS_HEX: Record<'light' | 'dark', Record<CorootStatusLevel, string>> = {
  light: { critical: '#dc2626', warning: '#b45309', ok: '#15803d', info: '#2563eb', unknown: '#666d7a' },
  dark: { critical: '#f87171', warning: '#e39e36', ok: '#3fb950', info: '#60a5fa', unknown: '#8b919e' },
}

export interface ServiceMapMinimapProps {
  nodes: readonly CanvasLayoutNode[]
  viewport: ViewportTransform
  canvasSize: { w: number; h: number }
  selectedNodeId: string
  activeTheme: 'light' | 'dark'
  interactColor: string
  onNavigateWorld: (worldX: number, worldY: number) => void
}

export function ServiceMapMinimap({
  nodes,
  viewport,
  canvasSize,
  selectedNodeId,
  activeTheme,
  interactColor,
  onNavigateWorld,
}: ServiceMapMinimapProps) {
  const canvasRef = useRef<HTMLCanvasElement | null>(null)
  const draggingRef = useRef(false)

  const worldBounds = useMemo(() => {
    if (nodes.length === 0) {
      return { minX: -200, maxX: 200, minY: -120, maxY: 120, scale: 1, offsetX: 0, offsetY: 0 }
    }
    let minX = Infinity
    let maxX = -Infinity
    let minY = Infinity
    let maxY = -Infinity
    for (const s of nodes) {
      if (s.x - 40 < minX) minX = s.x - 40
      if (s.x + 180 > maxX) maxX = s.x + 180
      if (s.y - 40 < minY) minY = s.y - 40
      if (s.y + 40 > maxY) maxY = s.y + 40
    }
    const spanX = Math.max(200, maxX - minX)
    const spanY = Math.max(140, maxY - minY)
    const innerW = MINIMAP_W - MINIMAP_PAD * 2
    const innerH = MINIMAP_H - MINIMAP_PAD * 2
    const scale = Math.min(innerW / spanX, innerH / spanY)
    const offsetX = MINIMAP_PAD + (innerW - spanX * scale) / 2 - minX * scale
    const offsetY = MINIMAP_PAD + (innerH - spanY * scale) / 2 - minY * scale
    return { minX, maxX, minY, maxY, scale, offsetX, offsetY }
  }, [nodes])

  useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas) return
    const ctx = canvas.getContext('2d')
    if (!ctx) return

    const dpr = Math.min(window.devicePixelRatio || 1, 2)
    const targetW = Math.floor(MINIMAP_W * dpr)
    const targetH = Math.floor(MINIMAP_H * dpr)
    if (canvas.width !== targetW || canvas.height !== targetH) {
      canvas.width = targetW
      canvas.height = targetH
    }

    ctx.save()
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
    ctx.clearRect(0, 0, MINIMAP_W, MINIMAP_H)

    const palette = MINIMAP_STATUS_HEX[activeTheme]
    const { scale, offsetX, offsetY } = worldBounds

    // 1. 绘制全图服务节点概览点
    for (const s of nodes) {
      const mx = s.x * scale + offsetX
      const my = s.y * scale + offsetY
      const isSelected = s.node.id === selectedNodeId
      const isAlert = s.node.status === 'critical' || s.node.status === 'warning'

      ctx.beginPath()
      ctx.arc(mx, my, isSelected ? 3.2 : isAlert ? 2.4 : 1.7, 0, Math.PI * 2)
      ctx.fillStyle = isSelected ? interactColor : (palette[s.node.status] ?? palette.unknown)
      ctx.globalAlpha = isSelected || isAlert ? 0.95 : 0.65
      ctx.fill()
    }

    // 2. 绘制当前视口范围指示框
    const safeScale = Math.max(0.05, viewport.scale)
    const viewWorldX1 = -viewport.x / safeScale
    const viewWorldY1 = -viewport.y / safeScale
    const viewWorldX2 = (canvasSize.w - viewport.x) / safeScale
    const viewWorldY2 = (canvasSize.h - viewport.y) / safeScale

    const rx = Math.max(1, viewWorldX1 * scale + offsetX)
    const ry = Math.max(1, viewWorldY1 * scale + offsetY)
    const rw = Math.min(MINIMAP_W - 2, viewWorldX2 * scale + offsetX) - rx
    const rh = Math.min(MINIMAP_H - 2, viewWorldY2 * scale + offsetY) - ry

    if (rw > 2 && rh > 2) {
      ctx.globalAlpha = 0.14
      ctx.fillStyle = interactColor
      ctx.fillRect(rx, ry, rw, rh)

      ctx.globalAlpha = 0.85
      ctx.strokeStyle = interactColor
      ctx.lineWidth = 1.25
      ctx.strokeRect(rx, ry, rw, rh)
    }

    ctx.restore()
  }, [nodes, worldBounds, viewport, canvasSize.w, canvasSize.h, selectedNodeId, activeTheme, interactColor])

  if (nodes.length <= 1 || canvasSize.w < 460 || canvasSize.h < 280) {
    return null
  }

  const dispatchWorldPan = (clientX: number, clientY: number, el: HTMLCanvasElement) => {
    const rect = el.getBoundingClientRect()
    const mx = clientX - rect.left
    const my = clientY - rect.top
    const wx = (mx - worldBounds.offsetX) / worldBounds.scale
    const wy = (my - worldBounds.offsetY) / worldBounds.scale
    onNavigateWorld(wx, wy)
  }

  return (
    <div
      data-map-controls="true"
      onClick={(e) => e.stopPropagation()}
      onPointerDown={(e) => e.stopPropagation()}
      style={{
        position: 'absolute',
        left: 14,
        bottom: 14,
        zIndex: 11,
        width: MINIMAP_W,
        height: MINIMAP_H,
        borderRadius: 'var(--cds-radius, 8px)',
        background: 'var(--cds-surface-popover)',
        boxShadow: 'var(--cds-shadow-popover)',
        overflow: 'hidden',
        userSelect: 'none',
      }}
    >
      <canvas
        ref={canvasRef}
        aria-label="服务拓扑缩略导航图"
        style={{
          width: MINIMAP_W,
          height: MINIMAP_H,
          display: 'block',
          cursor: 'crosshair',
          touchAction: 'none',
        }}
        onPointerDown={(e) => {
          if (e.button !== 0) return
          e.stopPropagation()
          draggingRef.current = true
          try {
            e.currentTarget.setPointerCapture(e.pointerId)
          } catch {
            // ignore
          }
          dispatchWorldPan(e.clientX, e.clientY, e.currentTarget)
        }}
        onPointerMove={(e) => {
          if (!draggingRef.current) return
          e.stopPropagation()
          dispatchWorldPan(e.clientX, e.clientY, e.currentTarget)
        }}
        onPointerUp={(e) => {
          draggingRef.current = false
          try {
            if (e.currentTarget.hasPointerCapture(e.pointerId)) {
              e.currentTarget.releasePointerCapture(e.pointerId)
            }
          } catch {
            // ignore
          }
        }}
        onPointerCancel={() => {
          draggingRef.current = false
        }}
      />
      <div
        className="tabular-nums"
        style={{
          position: 'absolute',
          right: 6,
          bottom: 4,
          fontSize: 11,
          lineHeight: '14px',
          color: 'var(--cds-text-muted)',
          pointerEvents: 'none',
        }}
      >
        {nodes.length} 节点
      </div>
    </div>
  )
}
