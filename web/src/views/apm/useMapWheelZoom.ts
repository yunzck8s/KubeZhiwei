import { useEffect, useRef } from 'react'

export interface UseMapWheelZoomOptions {
  containerEl: HTMLElement | null
  unmodifiedWheelMode: 'native-scroll' | 'pan'
  onZoomAtPoint: (offsetX: number, offsetY: number, scaleFactor: number) => void
  onPan?: (dx: number, dy: number) => void
}

/**
 * 服务地图滚轮手势隔离 Hook：
 * - 鼠标位于地图视口内时，按住 `Ctrl` / `Cmd` + 滚轮（含触控板双指捏合）通过原生 `{ passive: false }`
 *   拦截浏览器整页缩放，仅以指针所在位置为锚点平滑缩放当前地图；
 * - 未按修饰键直接滚动滚轮时：
 *   - `native-scroll`（分层列视图）：零拦截放行原生滚动条上下/左右滚动；
 *   - `pan`（2D 全景画布）：平移画布视口（支持双轴触控板与 `Shift + 滚轮` 横向平移）。
 */
export function useMapWheelZoom({
  containerEl,
  unmodifiedWheelMode,
  onZoomAtPoint,
  onPan,
}: UseMapWheelZoomOptions): void {
  const callbacksRef = useRef({ onZoomAtPoint, onPan })

  useEffect(() => {
    callbacksRef.current = { onZoomAtPoint, onPan }
  }, [onZoomAtPoint, onPan])

  useEffect(() => {
    if (!containerEl) return

    const handleWheel = (e: WheelEvent) => {
      const unit = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? 400 : 1

      if (e.ctrlKey || e.metaKey) {
        e.preventDefault()
        e.stopPropagation()

        const pxDeltaY = e.deltaY * unit
        if (Math.abs(pxDeltaY) < 0.01) return

        const clamped = Math.max(-140, Math.min(140, pxDeltaY))
        const factor = Math.exp(-clamped * 0.0022)
        const rect = containerEl.getBoundingClientRect()
        const offsetX = e.clientX - rect.left
        const offsetY = e.clientY - rect.top
        callbacksRef.current.onZoomAtPoint(offsetX, offsetY, factor)
        return
      }

      if (unmodifiedWheelMode === 'pan') {
        e.preventDefault()
        e.stopPropagation()

        let dx = e.deltaX * unit
        let dy = e.deltaY * unit
        if (e.shiftKey && Math.abs(dx) < 0.5) {
          dx = dy
          dy = 0
        }
        if (Math.abs(dx) < 0.01 && Math.abs(dy) < 0.01) return
        callbacksRef.current.onPan?.(-dx, -dy)
      }
    }

    containerEl.addEventListener('wheel', handleWheel, { passive: false })
    return () => {
      containerEl.removeEventListener('wheel', handleWheel)
    }
  }, [containerEl, unmodifiedWheelMode])
}
