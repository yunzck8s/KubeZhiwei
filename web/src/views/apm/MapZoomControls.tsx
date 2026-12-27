import { Crosshair, Minus, Plus, RotateCw } from 'lucide-react'
import { CdsButton, Mono } from '../../components/ui'
import { SimpleTooltip } from '../../components/ui/tooltip'

export interface MapZoomControlsProps {
  scale: number
  minScale: number
  maxScale: number
  onZoomIn: () => void
  onZoomOut: () => void
  onResetZoom: () => void
  onFitView: () => void
  hasManualLayout?: boolean
  onResetLayout?: () => void
}

/**
 * 服务地图右下角统一悬浮缩放与视口控制条（分层列视图 & 2D 全景画布共用）：
 * 遵循 CDS 2.0 单闭合边框规则，采用 `surface-popover` + `shadow-popover` 浮层阶梯而不叠加额外描边。
 */
export function MapZoomControls({
  scale,
  minScale,
  maxScale,
  onZoomIn,
  onZoomOut,
  onResetZoom,
  onFitView,
  hasManualLayout = false,
  onResetLayout,
}: MapZoomControlsProps) {
  const pct = Math.round(scale * 100)

  return (
    <div
      data-map-controls="true"
      onClick={(e) => e.stopPropagation()}
      onPointerDown={(e) => e.stopPropagation()}
      className="absolute bottom-3.5 right-3.5 z-[12] flex select-none items-center gap-0.5 rounded-cds bg-[var(--cds-surface-popover)] p-1 shadow-[var(--cds-shadow-popover)]"
    >
      <SimpleTooltip title="缩小 (Ctrl + 滚轮向下)">
        <CdsButton
          variant="ghost"
          size="icon"
          aria-label="缩小服务地图"
          icon={<Minus size={14} aria-hidden="true" />}
          disabled={scale <= minScale + 0.005}
          onClick={onZoomOut}
        />
      </SimpleTooltip>

      <SimpleTooltip title="重置为 100% 缩放">
        <CdsButton variant="ghost" size="xs" aria-label="重置缩放至 100%" className="min-w-[46px] tabular-nums" onClick={onResetZoom}>
          <Mono style={{ fontSize: 'var(--cds-font-size-caption)' }}>{pct}%</Mono>
        </CdsButton>
      </SimpleTooltip>

      <SimpleTooltip title="放大 (Ctrl + 滚轮向上)">
        <CdsButton
          variant="ghost"
          size="icon"
          aria-label="放大服务地图"
          icon={<Plus size={14} aria-hidden="true" />}
          disabled={scale >= maxScale - 0.005}
          onClick={onZoomIn}
        />
      </SimpleTooltip>

      <div aria-hidden="true" className="mx-0.5 h-3.5 w-px bg-[var(--cds-border-subtle)]" />

      <SimpleTooltip title="自适应铺满视口">
        <CdsButton
          variant="ghost"
          size="icon"
          aria-label="自适应铺满视口"
          icon={<Crosshair size={14} aria-hidden="true" />}
          onClick={onFitView}
        />
      </SimpleTooltip>

      {hasManualLayout && onResetLayout && (
        <SimpleTooltip title="重置手动拖拽的节点排布">
          <CdsButton
            variant="ghost"
            size="icon"
            aria-label="重置节点排布"
            icon={<RotateCw size={14} aria-hidden="true" />}
            onClick={onResetLayout}
          />
        </SimpleTooltip>
      )}
    </div>
  )
}
