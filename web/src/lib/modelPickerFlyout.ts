// 模型选择器跨供应商二级级联浮层（主面板 → 供应商列表 → 模型列表）视口碰撞定位纯函数。

export type FlyoutSide = 'right' | 'left'

export interface RectBox {
  left: number
  top: number
  right: number
  bottom: number
  width: number
  height: number
}

export interface RowAnchorRect {
  top: number
  bottom: number
  height: number
}

export interface PanelSize {
  width: number
  height: number
}

export interface ViewportSize {
  width: number
  height: number
}

export interface CascadingFlyoutPlacement {
  left: number
  top: number
  side: FlyoutSide
}

export interface CascadingFlyoutLayout {
  level1: CascadingFlyoutPlacement
  level2: CascadingFlyoutPlacement | null
}

export const FLYOUT_GAP = 6
export const VIEWPORT_MARGIN = 12
export const FLYOUT_TOP_OFFSET = 6
export const LEVEL1_PANEL_WIDTH = 202
export const LEVEL2_PANEL_WIDTH = 226

function clampViewportX(x: number, panelWidth: number, viewportWidth: number): number {
  const maxLeft = Math.max(VIEWPORT_MARGIN, viewportWidth - VIEWPORT_MARGIN - panelWidth)
  return Math.max(VIEWPORT_MARGIN, Math.min(x, maxLeft))
}

function computeClampedTop(
  anchorTop: number,
  panelHeight: number,
  viewportHeight: number,
  rootTop: number,
): number {
  const idealViewportTop = anchorTop - FLYOUT_TOP_OFFSET
  const maxViewportTop = Math.max(VIEWPORT_MARGIN, viewportHeight - VIEWPORT_MARGIN - panelHeight)
  const clampedViewportTop = Math.max(VIEWPORT_MARGIN, Math.min(idealViewportTop, maxViewportTop))
  return Math.round(clampedViewportTop - rootTop)
}

/**
 * 计算相对于主弹出面板根节点（`rootRect`）的一级（供应商）与二级（模型）浮层坐标：
 * 1. 默认优先向右级联展开（主面板 → 右侧一级供应商 → 右侧二级模型）；
 * 2. 若主面板右侧空间不足容纳一级浮层，则一级向左翻转；
 * 3. 若一级在右侧但剩余右边界不足容纳二级浮层，则二级向一级左侧展开（不遮挡当前悬停的一级供应商列表）；
 * 4. 纵向默认与触发行顶部对齐，遇到视口上下边界自动平移钳制防裁切。
 */
export function computeCascadingFlyoutLayout(params: {
  rootRect: RectBox
  triggerRowRect: RowAnchorRect
  providerRowRect?: RowAnchorRect | null
  level1Size: PanelSize
  level2Size?: PanelSize | null
  viewport: ViewportSize
}): CascadingFlyoutLayout {
  const { rootRect, triggerRowRect, providerRowRect, level1Size, level2Size, viewport } = params

  const spaceRight = viewport.width - VIEWPORT_MARGIN - rootRect.right
  const spaceLeft = rootRect.left - VIEWPORT_MARGIN

  let side1: FlyoutSide
  let l1ViewportLeft: number
  if (spaceRight >= level1Size.width + FLYOUT_GAP) {
    side1 = 'right'
    l1ViewportLeft = rootRect.right + FLYOUT_GAP
  } else if (spaceLeft >= level1Size.width + FLYOUT_GAP) {
    side1 = 'left'
    l1ViewportLeft = rootRect.left - FLYOUT_GAP - level1Size.width
  } else if (spaceRight >= spaceLeft) {
    side1 = 'right'
    l1ViewportLeft = clampViewportX(rootRect.right + FLYOUT_GAP, level1Size.width, viewport.width)
  } else {
    side1 = 'left'
    l1ViewportLeft = clampViewportX(rootRect.left - FLYOUT_GAP - level1Size.width, level1Size.width, viewport.width)
  }

  const level1: CascadingFlyoutPlacement = {
    left: Math.round(l1ViewportLeft - rootRect.left),
    top: computeClampedTop(triggerRowRect.top, level1Size.height, viewport.height, rootRect.top),
    side: side1,
  }

  if (!providerRowRect || !level2Size) {
    return { level1, level2: null }
  }

  const l1ViewportRight = l1ViewportLeft + level1Size.width
  let side2: FlyoutSide
  let l2ViewportLeft: number

  if (side1 === 'right') {
    if (l1ViewportRight + FLYOUT_GAP + level2Size.width <= viewport.width - VIEWPORT_MARGIN) {
      side2 = 'right'
      l2ViewportLeft = l1ViewportRight + FLYOUT_GAP
    } else {
      side2 = 'left'
      l2ViewportLeft = clampViewportX(
        l1ViewportLeft - FLYOUT_GAP - level2Size.width,
        level2Size.width,
        viewport.width,
      )
    }
  } else {
    if (l1ViewportLeft - FLYOUT_GAP - level2Size.width >= VIEWPORT_MARGIN) {
      side2 = 'left'
      l2ViewportLeft = l1ViewportLeft - FLYOUT_GAP - level2Size.width
    } else {
      side2 = 'right'
      l2ViewportLeft = clampViewportX(l1ViewportRight + FLYOUT_GAP, level2Size.width, viewport.width)
    }
  }

  const level2: CascadingFlyoutPlacement = {
    left: Math.round(l2ViewportLeft - rootRect.left),
    top: computeClampedTop(providerRowRect.top, level2Size.height, viewport.height, rootRect.top),
    side: side2,
  }

  return { level1, level2 }
}
