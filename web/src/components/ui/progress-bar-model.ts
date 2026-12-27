/**
 * ProgressBar 填充条的数值模型（纯函数，便于单测）。
 * - NaN / Infinity 当 0：scaleX(NaN) 是无效值，整条进度会消失或沿用上一帧。
 * - 填充条用 scaleX 缩放（只动合成器属性，DESIGN §1.5），圆角会被一起压扁：水平半径按缩放比例放大回去，
 *   缩放后仍是 height/2 的正圆端头。比例下限 1%，避免半径趋于无穷（超出盒子的半径浏览器会按比例整体收缩，0% 时条本身不可见）。
 * shortcut: 轨道很窄且百分比很低时，radius / scale 超过盒子尺寸，浏览器会把圆角按比例整体缩小，端头不再是正圆（只是端头略尖，不影响读数）。
 *   要求任何宽度下端头都是正圆时，改成容器 overflow:hidden + 圆角，填充条不再自带圆角。
 */
export function progressFill(pct: number, height: number): { value: number; scale: number; borderRadius: string } {
  const value = Number.isFinite(pct) ? Math.max(0, Math.min(100, pct)) : 0
  const radius = height / 2
  const scale = Math.max(value / 100, 0.01)
  return { value, scale: value / 100, borderRadius: `${radius / scale}px / ${radius}px` }
}
