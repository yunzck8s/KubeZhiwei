import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  FLYOUT_GAP,
  FLYOUT_TOP_OFFSET,
  LEVEL1_PANEL_WIDTH,
  LEVEL2_PANEL_WIDTH,
  VIEWPORT_MARGIN,
  computeCascadingFlyoutLayout,
} from '../src/lib/modelPickerFlyout.ts'

describe('computeCascadingFlyoutLayout', () => {
  it('cascades both level1 (providers) and level2 (models) to the right on 1920px desktop', () => {
    // 真实 AiAssistant 1920×1080 几何：左侧会话栏 256px + 居中 760px 输入框 → 右边界最远为 256 + (1664 + 760)/2 = 1468
    const rootRect = { left: 1124, top: 420, right: 1468, bottom: 780, width: 344, height: 360 }
    const layout = computeCascadingFlyoutLayout({
      rootRect,
      triggerRowRect: { top: 510, bottom: 542, height: 32 },
      providerRowRect: { top: 576, bottom: 608, height: 32 },
      level1Size: { width: LEVEL1_PANEL_WIDTH, height: 196 },
      level2Size: { width: LEVEL2_PANEL_WIDTH, height: 220 },
      viewport: { width: 1920, height: 1080 },
    })

    assert.equal(layout.level1.side, 'right')
    assert.equal(layout.level1.left, 344 + FLYOUT_GAP)
    assert.equal(layout.level1.top, 510 - FLYOUT_TOP_OFFSET - 420)

    assert.ok(layout.level2)
    assert.equal(layout.level2.side, 'right')
    assert.equal(layout.level2.left, 344 + FLYOUT_GAP + LEVEL1_PANEL_WIDTH + FLYOUT_GAP)
    assert.equal(layout.level2.top, 576 - FLYOUT_TOP_OFFSET - 420)
    // 二级右边界仍在视口安全区内
    assert.ok(rootRect.left + layout.level2.left + LEVEL2_PANEL_WIDTH <= 1920 - VIEWPORT_MARGIN)
  })

  it('keeps level1 on the right and flips level2 to the left of level1 without covering level1 on 1440px laptop', () => {
    const rootRect = { left: 820, top: 360, right: 1164, bottom: 720, width: 344, height: 360 }
    const layout = computeCascadingFlyoutLayout({
      rootRect,
      triggerRowRect: { top: 450, bottom: 482, height: 32 },
      providerRowRect: { top: 482, bottom: 514, height: 32 },
      level1Size: { width: LEVEL1_PANEL_WIDTH, height: 180 },
      level2Size: { width: LEVEL2_PANEL_WIDTH, height: 240 },
      viewport: { width: 1440, height: 900 },
    })

    assert.equal(layout.level1.side, 'right')
    assert.ok(layout.level2)
    assert.equal(layout.level2.side, 'left')

    const l1AbsLeft = rootRect.left + layout.level1.left
    const l2AbsRight = rootRect.left + layout.level2.left + LEVEL2_PANEL_WIDTH
    assert.ok(l2AbsRight <= l1AbsLeft - FLYOUT_GAP, '二级浮层不应遮挡一级供应商列表')
  })

  it('flips level1 to the left when main panel is flush with right viewport edge', () => {
    const rootRect = { left: 910, top: 360, right: 1254, bottom: 720, width: 344, height: 360 }
    const layout = computeCascadingFlyoutLayout({
      rootRect,
      triggerRowRect: { top: 450, bottom: 482, height: 32 },
      providerRowRect: { top: 450, bottom: 482, height: 32 },
      level1Size: { width: LEVEL1_PANEL_WIDTH, height: 180 },
      level2Size: { width: LEVEL2_PANEL_WIDTH, height: 200 },
      viewport: { width: 1280, height: 800 },
    })

    assert.equal(layout.level1.side, 'left')
    assert.equal(layout.level1.left, -(LEVEL1_PANEL_WIDTH + FLYOUT_GAP))
    assert.ok(layout.level2)
    assert.equal(layout.level2.side, 'left')
    assert.equal(layout.level2.left, -(LEVEL1_PANEL_WIDTH + FLYOUT_GAP + LEVEL2_PANEL_WIDTH + FLYOUT_GAP))
  })

  it('clamps tall level2 model list upward when hovered provider is near bottom of viewport', () => {
    const rootRect = { left: 1000, top: 420, right: 1344, bottom: 780, width: 344, height: 360 }
    const layout = computeCascadingFlyoutLayout({
      rootRect,
      triggerRowRect: { top: 510, bottom: 542, height: 32 },
      providerRowRect: { top: 680, bottom: 712, height: 32 },
      level1Size: { width: LEVEL1_PANEL_WIDTH, height: 220 },
      level2Size: { width: LEVEL2_PANEL_WIDTH, height: 360 },
      viewport: { width: 1920, height: 860 },
    })

    assert.ok(layout.level2)
    const l2AbsBottom = rootRect.top + layout.level2.top + 360
    assert.equal(l2AbsBottom, 860 - VIEWPORT_MARGIN)
  })
})
