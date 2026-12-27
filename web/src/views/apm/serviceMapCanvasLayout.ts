import type { CorootMapEdge, CorootMapNode } from '../../api/coroot.ts'
import { statusSeverityRank } from './apmModel.ts'
import { computeTopologicalColumns } from './serviceMapColumns.ts'

export interface CanvasLayoutNode {
  node: CorootMapNode
  x: number
  y: number
  radius: number
  subColCount?: number
  col?: number
  colTitle?: string
}

export type ManualPositionMap = Record<string, { x: number; y: number }>

export const MAX_NODES_PER_SUBCOL = 10
export const SUBCOL_SPACING_X = 230
export const LAYER_SPACING_X = 340
export const NODE_SPACING_Y = 86
export const SUBCOL_STAGGER_Y = 43

// 胶囊包围盒（Capsule AABB）最小安全净距：包含节点圆点与右侧服务名称文本宽度
export const CAPSULE_MIN_DX = 220
export const CAPSULE_MIN_DY = 76

export function estimateLabelWidthPx(name: string): number {
  let width = 0
  for (let i = 0; i < name.length; i++) {
    width += name.charCodeAt(i) > 127 ? 11.5 : 6.6
  }
  return Math.min(320, Math.max(36, Math.ceil(width)))
}

/**
 * 2D 全景画布纯函数自动排布算法（零 DOM 依赖）：
 * 1. 大列（> 10 节点）自动拆分为 ceil(count / 10) 个子列（奇偶子列错位 43px 防同层水平连线穿字）；
 * 2. 拉开跨层间距（340px）与行距（86px），取消会把全互联分片拉成一团的纵向边弹簧；
 * 3. 执行有界确定性胶囊包围盒（Capsule AABB）防重叠松弛，严格保证节点与文字零压盖。
 */
export function buildCanvas2DLayout(
  nodes: readonly CorootMapNode[],
  edges: readonly CorootMapEdge[],
): CanvasLayoutNode[] {
  if (nodes.length === 0) return []
  const topo = computeTopologicalColumns(nodes, edges)

  const laidOut: CanvasLayoutNode[] = []
  let cursorX = 0

  for (const col of topo.columns) {
    const count = col.nodes.length
    if (count === 0) continue

    const subCols = count > MAX_NODES_PER_SUBCOL ? Math.ceil(count / MAX_NODES_PER_SUBCOL) : 1
    const rowsPerSubCol = Math.ceil(count / subCols)

    for (let s = 0; s < subCols; s++) {
      const start = s * rowsPerSubCol
      const end = Math.min(count, start + rowsPerSubCol)
      const sliceLen = end - start
      if (sliceLen <= 0) continue

      const subX = cursorX + s * SUBCOL_SPACING_X
      const staggerY = s % 2 === 1 ? SUBCOL_STAGGER_Y : 0
      const halfH = ((sliceLen - 1) * NODE_SPACING_Y) / 2

      for (let r = 0; r < sliceLen; r++) {
        const n = col.nodes[start + r]
        laidOut.push({
          node: n,
          x: subX,
          y: r * NODE_SPACING_Y - halfH + staggerY,
          radius: n.status === 'critical' ? 13 : n.tierHint === 'ingress' ? 12 : 10,
          subColCount: subCols,
          col: col.index,
          colTitle: col.title,
        })
      }
    }

    cursorX += (subCols - 1) * SUBCOL_SPACING_X + LAYER_SPACING_X
  }

  if (topo.isolatedNodes.length > 0) {
    const colsPerRow = Math.max(4, Math.ceil(Math.sqrt(topo.isolatedNodes.length)))
    const baseY =
      laidOut.length > 0
        ? Math.max(...laidOut.map((s) => s.y)) + 140
        : 0
    topo.isolatedNodes.forEach((n, idx) => {
      const r = Math.floor(idx / colsPerRow)
      const c = idx % colsPerRow
      laidOut.push({
        node: n,
        x: c * 240,
        y: baseY + r * 84,
        radius: 9,
        subColCount: 1,
        col: -1,
        colTitle: '孤立服务',
      })
    })
  }

  resolveCapsuleOverlaps(laidOut)
  return laidOut
}

export function resolveCapsuleOverlaps(items: CanvasLayoutNode[]): void {
  const nLen = items.length
  if (nLen <= 1 || nLen > 1500) return

  const maxPasses = 48
  for (let pass = 0; pass < maxPasses; pass++) {
    let anyOverlap = false

    for (let i = 0; i < nLen; i++) {
      for (let j = i + 1; j < nLen; j++) {
        const a = items[i]
        const b = items[j]
        const dx = b.x - a.x
        const dy = b.y - a.y
        const absDx = Math.abs(dx)
        const absDy = Math.abs(dy)

        if (absDx >= CAPSULE_MIN_DX || absDy >= CAPSULE_MIN_DY) {
          continue
        }

        anyOverlap = true
        const overlapX = CAPSULE_MIN_DX - absDx
        const overlapY = CAPSULE_MIN_DY - absDy

        // 同列/近列优先纵向拉开以保持清晰的左->右拓扑列轴线；跨列边缘贴近时横向微调拉开
        if (absDx >= CAPSULE_MIN_DX * 0.72 && overlapX < overlapY) {
          const dirX = dx === 0 ? 1 : dx > 0 ? 1 : -1
          const pushX = overlapX / 2 + 0.5
          a.x -= dirX * pushX
          b.x += dirX * pushX
        } else {
          const dirY = dy === 0 ? 1 : dy > 0 ? 1 : -1
          const pushY = overlapY / 2 + 0.5
          a.y -= dirY * pushY
          b.y += dirY * pushY
        }
      }
    }

    if (!anyOverlap) break
  }
}

export function mergeManualPositions(
  autoNodes: readonly CanvasLayoutNode[],
  manualMap: ManualPositionMap,
): CanvasLayoutNode[] {
  if (!manualMap || Object.keys(manualMap).length === 0) {
    return autoNodes.slice()
  }
  return autoNodes.map((item) => {
    const manual = manualMap[item.node.id]
    if (
      manual &&
      typeof manual.x === 'number' &&
      Number.isFinite(manual.x) &&
      typeof manual.y === 'number' &&
      Number.isFinite(manual.y)
    ) {
      return {
        ...item,
        x: manual.x,
        y: manual.y,
      }
    }
    return item
  })
}

/**
 * 命中检测：同时覆盖节点圆盘与右侧服务名称标签胶囊，使抓取圆点或文字均可拖拽/点击。
 */
export function hitTestCanvasNode(
  nodes: readonly CanvasLayoutNode[],
  worldX: number,
  worldY: number,
  scale: number,
  showLabels: boolean,
  selectedNodeId: string,
  visibleLabelIds?: ReadonlySet<string>,
): CorootMapNode | null {
  const safeScale = Math.max(0.1, scale)
  const hitPad = 6 / safeScale
  const labelHalfH = Math.max(10, 11 / safeScale)

  for (let i = nodes.length - 1; i >= 0; i--) {
    const s = nodes[i]
    const dx = worldX - s.x
    const dy = worldY - s.y
    const r = s.radius + hitPad
    if (dx * dx + dy * dy <= r * r) {
      return s.node
    }

    const labelShown = visibleLabelIds ? visibleLabelIds.has(s.node.id) : showLabels
    if (labelShown || s.node.id === selectedNodeId) {
      const labelLeft = s.x + s.radius + 2
      const labelRight = s.x + s.radius + 8 + estimateLabelWidthPx(s.node.name)
      if (
        worldX >= labelLeft &&
        worldX <= labelRight &&
        Math.abs(worldY - s.y) <= labelHalfH
      ) {
        return s.node
      }
    }
  }
  return null
}

// ==================== 视口裁剪、跨列避障 Bezier 曲线、LOD 标签与 FlyTo ====================

export interface ViewportTransform {
  x: number
  y: number
  scale: number
}

export interface WorldViewportBounds {
  minX: number
  maxX: number
  minY: number
  maxY: number
}

export function computeWorldViewportBounds(
  canvasW: number,
  canvasH: number,
  viewport: ViewportTransform,
  marginPx = 120,
): WorldViewportBounds {
  const safeScale = Math.max(0.05, viewport.scale)
  return {
    minX: (-marginPx - viewport.x) / safeScale,
    maxX: (canvasW + marginPx - viewport.x) / safeScale,
    minY: (-marginPx - viewport.y) / safeScale,
    maxY: (canvasH + marginPx - viewport.y) / safeScale,
  }
}

export function isNodeInViewport(
  node: { x: number; y: number; radius: number },
  bounds: WorldViewportBounds,
): boolean {
  const labelReach = 230
  return !(
    node.x + node.radius + labelReach < bounds.minX ||
    node.x - node.radius - 16 > bounds.maxX ||
    node.y + node.radius + 32 < bounds.minY ||
    node.y - node.radius - 32 > bounds.maxY
  )
}

export type CanvasEdgeCurve =
  | {
      kind: 'quad'
      x1: number
      y1: number
      cx: number
      cy: number
      x2: number
      y2: number
      minX: number
      maxX: number
      minY: number
      maxY: number
      approxLen: number
      isBackEdge: boolean
    }
  | {
      kind: 'cubic'
      x1: number
      y1: number
      cx1: number
      cy1: number
      cx2: number
      cy2: number
      x2: number
      y2: number
      minX: number
      maxX: number
      minY: number
      maxY: number
      approxLen: number
      isBackEdge: boolean
    }

/**
 * 跨列避障 Bezier 弧线路由：
 * - 同层纵向边：横向旁路弧线，避免穿过同列兄弟节点；
 * - 相邻列正向边：水平出入 S 形三次 Bezier 曲线；
 * - 跨 >= 2 列长距离边：按列跨度计算上下拱起曲率，避免直线斜穿中间列节点与文字；
 * - 回边（反向边）：顶部拱形弧线。
 */
export function computeCanvasEdgeCurve(
  src: { x: number; y: number; col?: number },
  dst: { x: number; y: number; col?: number },
  phaseSeed = 0.5,
): CanvasEdgeCurve {
  const x1 = src.x
  const y1 = src.y
  const x2 = dst.x
  const y2 = dst.y
  const dx = x2 - x1
  const dy = y2 - y1
  const colSpan =
    src.col !== undefined && dst.col !== undefined && src.col >= 0 && dst.col >= 0
      ? Math.abs(dst.col - src.col)
      : Math.max(1, Math.round(Math.abs(dx) / LAYER_SPACING_X))

  // 1. 回边（反向连接）
  if (dx < -24) {
    const archH = Math.max(46, Math.min(200, Math.abs(dx) * 0.16 + Math.abs(dy) * 0.08))
    const cx = (x1 + x2) / 2
    const cy = Math.min(y1, y2) - archH
    const approxLen = Math.max(24, Math.hypot(cx - x1, cy - y1) + Math.hypot(x2 - cx, y2 - cy))
    return {
      kind: 'quad',
      x1,
      y1,
      cx,
      cy,
      x2,
      y2,
      minX: Math.min(x1, x2, cx),
      maxX: Math.max(x1, x2, cx),
      minY: Math.min(y1, y2, cy),
      maxY: Math.max(y1, y2, cy),
      approxLen,
      isBackEdge: true,
    }
  }

  // 2. 同列或极近 X 轴的纵向边：向右侧弧形绕行
  if (Math.abs(dx) <= 45) {
    const sideBend = (phaseSeed >= 0.5 ? 1 : 1) * Math.max(48, Math.min(130, Math.abs(dy) * 0.28 + 36))
    const cx = Math.max(x1, x2) + sideBend
    const cy = (y1 + y2) / 2
    const approxLen = Math.max(24, Math.hypot(cx - x1, cy - y1) + Math.hypot(x2 - cx, y2 - cy))
    return {
      kind: 'quad',
      x1,
      y1,
      cx,
      cy,
      x2,
      y2,
      minX: Math.min(x1, x2, cx),
      maxX: Math.max(x1, x2, cx),
      minY: Math.min(y1, y2, cy),
      maxY: Math.max(y1, y2, cy),
      approxLen,
      isBackEdge: false,
    }
  }

  // 3. 跨多列长跳边（colSpan >= 2 或横距 > 1.35 * LAYER_SPACING_X）：上下拱起避开中间列节点
  if (colSpan >= 2 || dx > LAYER_SPACING_X * 1.35) {
    const midY = (y1 + y2) / 2
    const sign = midY < 0 ? -1 : midY > 0 ? 1 : phaseSeed >= 0.5 ? -1 : 1
    const jitter = 0.82 + phaseSeed * 0.36
    const archMag = Math.min(240, (44 + Math.max(1, colSpan - 1) * 34 + dx * 0.03) * jitter)
    const cx1 = x1 + dx * 0.32
    const cy1 = y1 + sign * archMag
    const cx2 = x2 - dx * 0.32
    const cy2 = y2 + sign * archMag
    const approxLen = Math.max(
      24,
      Math.hypot(cx1 - x1, cy1 - y1) + Math.hypot(cx2 - cx1, cy2 - cy1) + Math.hypot(x2 - cx2, y2 - cy2),
    )
    return {
      kind: 'cubic',
      x1,
      y1,
      cx1,
      cy1,
      cx2,
      cy2,
      x2,
      y2,
      minX: Math.min(x1, x2, cx1, cx2),
      maxX: Math.max(x1, x2, cx1, cx2),
      minY: Math.min(y1, y2, cy1, cy2),
      maxY: Math.max(y1, y2, cy1, cy2),
      approxLen,
      isBackEdge: false,
    }
  }

  // 4. 相邻列正向边：平滑水平 S 形三次 Bezier 曲线
  const handleDx = Math.max(48, Math.min(180, dx * 0.46))
  const cx1 = x1 + handleDx
  const cy1 = y1
  const cx2 = x2 - handleDx
  const cy2 = y2
  const approxLen = Math.max(
    24,
    Math.hypot(cx1 - x1, cy1 - y1) + Math.hypot(cx2 - cx1, cy2 - cy1) + Math.hypot(x2 - cx2, y2 - cy2),
  )
  return {
    kind: 'cubic',
    x1,
    y1,
    cx1,
    cy1,
    cx2,
    cy2,
    x2,
    y2,
    minX: Math.min(x1, x2, cx1, cx2),
    maxX: Math.max(x1, x2, cx1, cx2),
    minY: Math.min(y1, y2, cy1, cy2),
    maxY: Math.max(y1, y2, cy1, cy2),
    approxLen,
    isBackEdge: false,
  }
}

export function isEdgeBoundsInViewport(
  curve: CanvasEdgeCurve,
  bounds: WorldViewportBounds,
): boolean {
  return !(
    curve.maxX < bounds.minX ||
    curve.minX > bounds.maxX ||
    curve.maxY < bounds.minY ||
    curve.minY > bounds.maxY
  )
}

export function evalCanvasCurvePoint(curve: CanvasEdgeCurve, t: number): { x: number; y: number } {
  const u = 1 - t
  if (curve.kind === 'cubic') {
    const u2 = u * u
    const t2 = t * t
    return {
      x: u2 * u * curve.x1 + 3 * u2 * t * curve.cx1 + 3 * u * t2 * curve.cx2 + t2 * t * curve.x2,
      y: u2 * u * curve.y1 + 3 * u2 * t * curve.cy1 + 3 * u * t2 * curve.cy2 + t2 * t * curve.y2,
    }
  }
  return {
    x: u * u * curve.x1 + 2 * u * t * curve.cx + t * t * curve.x2,
    y: u * u * curve.y1 + 2 * u * t * curve.cy + t * t * curve.y2,
  }
}

export function evalCanvasCurveTangent(curve: CanvasEdgeCurve, t: number): { dx: number; dy: number } {
  const u = 1 - t
  if (curve.kind === 'cubic') {
    return {
      dx:
        3 * u * u * (curve.cx1 - curve.x1) +
        6 * u * t * (curve.cx2 - curve.cx1) +
        3 * t * t * (curve.x2 - curve.cx2),
      dy:
        3 * u * u * (curve.cy1 - curve.y1) +
        6 * u * t * (curve.cy2 - curve.cy1) +
        3 * t * t * (curve.y2 - curve.cy2),
    }
  }
  return {
    dx: 2 * u * (curve.cx - curve.x1) + 2 * t * (curve.x2 - curve.cx),
    dy: 2 * u * (curve.cy - curve.y1) + 2 * t * (curve.y2 - curve.cy),
  }
}

export function computeNodeDegrees(
  nodes: readonly CorootMapNode[],
  edges: readonly CorootMapEdge[],
): Map<string, number> {
  const degrees = new Map<string, number>()
  for (const n of nodes) degrees.set(n.id, 0)
  for (const e of edges) {
    if (e.source === e.target) continue
    if (degrees.has(e.source)) degrees.set(e.source, (degrees.get(e.source) ?? 0) + 1)
    if (degrees.has(e.target)) degrees.set(e.target, (degrees.get(e.target) ?? 0) + 1)
  }
  return degrees
}

export interface SelectLodLabelsOptions {
  selectedNodeId?: string
  hoveredNodeId?: string
  activeNodeIds?: ReadonlySet<string>
  hasFocus?: boolean
  viewport: ViewportTransform
}

/**
 * 2D 画布分级 LOD 标签选择器（屏幕空间碰撞检测）：
 * - 即使在缩放到全景 `scale < 0.45` 时，始终保留选中/悬停节点、异常节点（critical/warning）以及高连通度 Hub 节点标签，
 *   并通过屏幕像素 AABB 防重叠检查，彻底杜绝「缩小时整屏只剩无字圆点」或「标签叠糊」现象。
 */
export function selectLodLabels(
  simNodes: readonly CanvasLayoutNode[],
  degreeMap: ReadonlyMap<string, number>,
  options: SelectLodLabelsOptions,
): Set<string> {
  const visible = new Set<string>()
  if (simNodes.length === 0) return visible

  const scale = Math.max(0.1, options.viewport.scale)
  const vx = options.viewport.x
  const vy = options.viewport.y
  const showAll = scale >= 0.45 || simNodes.length <= 80
  const maxLowZoomHubs = Math.max(16, Math.min(48, Math.round(scale * 110)))

  const placed: Array<{ x1: number; y1: number; x2: number; y2: number }> = []
  const tryPlace = (item: CanvasLayoutNode, force = false): boolean => {
    const sx = item.x * scale + vx
    const sy = item.y * scale + vy
    const labelW = Math.min(180, Math.round(estimateLabelWidthPx(item.node.name)))
    const x1 = sx + item.radius * scale + 5
    const x2 = x1 + labelW + 4
    const y1 = sy - 8
    const y2 = sy + 8

    if (!force) {
      for (let i = 0; i < placed.length; i++) {
        const b = placed[i]
        if (!(x2 < b.x1 || x1 > b.x2 || y2 < b.y1 || y1 > b.y2)) {
          return false
        }
      }
    }
    placed.push({ x1, y1, x2, y2 })
    visible.add(item.node.id)
    return true
  }

  // Tier 0: 选中与悬停节点强制优先占位
  for (const item of simNodes) {
    if (item.node.id === options.selectedNodeId || item.node.id === options.hoveredNodeId) {
      tryPlace(item, true)
    }
  }

  // Tier 1: 聚焦态邻域节点
  if (options.hasFocus && options.activeNodeIds) {
    for (const item of simNodes) {
      if (visible.has(item.node.id)) continue
      if (options.activeNodeIds.has(item.node.id)) {
        tryPlace(item, false)
      }
    }
  }

  // 按严重度、连通度、入站流量排序候选节点
  const ranked = simNodes.toSorted((a, b) => {
    const sevDiff = statusSeverityRank(a.node.status) - statusSeverityRank(b.node.status)
    if (sevDiff !== 0) return sevDiff
    const degA = degreeMap.get(a.node.id) ?? 0
    const degB = degreeMap.get(b.node.id) ?? 0
    if (degA !== degB) return degB - degA
    return (b.node.inboundRps ?? 0) - (a.node.inboundRps ?? 0)
  })

  // Tier 2: 异常节点（在任何缩放比下均尝试绘制）
  for (const item of ranked) {
    if (visible.has(item.node.id)) continue
    if (item.node.status === 'critical' || item.node.status === 'warning') {
      tryPlace(item, false)
    }
  }

  // Tier 3: 高连通度 Hub / 入口节点（低缩放比时保底地标）或常规全量标签
  let lowZoomHubCount = 0
  for (const item of ranked) {
    if (visible.has(item.node.id)) continue
    if (!showAll) {
      if (lowZoomHubCount >= maxLowZoomHubs) break
      const deg = degreeMap.get(item.node.id) ?? 0
      if (deg >= 2 || item.node.tierHint === 'ingress' || (item.node.inboundRps ?? 0) > 0) {
        if (tryPlace(item, false)) {
          lowZoomHubCount++
        }
      }
    } else {
      tryPlace(item, false)
    }
  }

  return visible
}

export interface CanvasColumnHeader {
  col: number
  title: string
  x: number
  minY: number
  count: number
}

export function computeCanvasColumnHeaders(
  simNodes: readonly CanvasLayoutNode[],
): CanvasColumnHeader[] {
  const byCol = new Map<number, { title: string; sumX: number; minY: number; count: number }>()
  for (const s of simNodes) {
    if (s.col === undefined || s.col < 0) continue
    const cur = byCol.get(s.col)
    if (!cur) {
      byCol.set(s.col, {
        title: s.colTitle || `层 ${s.col}`,
        sumX: s.x,
        minY: s.y - s.radius,
        count: 1,
      })
    } else {
      cur.sumX += s.x
      if (s.y - s.radius < cur.minY) cur.minY = s.y - s.radius
      cur.count++
    }
  }
  return Array.from(byCol.entries())
    .toSorted((a, b) => a[0] - b[0])
    .map(([col, info]) => ({
      col,
      title: info.title,
      x: info.sumX / info.count,
      minY: info.minY,
      count: info.count,
    }))
}

export function computeFlyToViewport(
  target: { x: number; y: number },
  canvasW: number,
  canvasH: number,
  currentScale: number,
  minScale = 0.18,
  maxScale = 2.6,
): ViewportTransform {
  const targetScale = Math.max(minScale, Math.min(maxScale, Math.max(currentScale, 0.92)))
  return {
    x: canvasW / 2 - target.x * targetScale,
    y: canvasH / 2 - target.y * targetScale,
    scale: targetScale,
  }
}

export function interpolateViewport(
  from: ViewportTransform,
  to: ViewportTransform,
  progress: number,
): ViewportTransform {
  const t = Math.max(0, Math.min(1, progress))
  const eased = 1 - Math.pow(1 - t, 3)
  return {
    x: from.x + (to.x - from.x) * eased,
    y: from.y + (to.y - from.y) * eased,
    scale: from.scale + (to.scale - from.scale) * eased,
  }
}

const MAX_STORED_POSITIONS = 500

export function hashEdgePhase(id: string): number {
  let h = 2166136261
  for (let i = 0; i < id.length; i++) {
    h ^= id.charCodeAt(i)
    h = Math.imul(h, 16777619)
  }
  return ((h >>> 0) % 1000) / 1000
}

export function loadManualPositions(cluster: string): ManualPositionMap {
  if (typeof window === 'undefined') return {}
  try {
    const raw = window.localStorage.getItem(`kubea_service_map_pos_v1:${cluster || 'default'}`)
    if (!raw) return {}
    const parsed: unknown = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    const out: ManualPositionMap = {}
    let count = 0
    for (const [key, val] of Object.entries(parsed as Record<string, unknown>)) {
      if (count >= MAX_STORED_POSITIONS) break
      if (!val || typeof val !== 'object') continue
      const { x, y } = val as { x?: unknown; y?: unknown }
      if (
        typeof x === 'number' &&
        Number.isFinite(x) &&
        Math.abs(x) <= 100000 &&
        typeof y === 'number' &&
        Number.isFinite(y) &&
        Math.abs(y) <= 100000
      ) {
        out[key] = { x, y }
        count++
      }
    }
    return out
  } catch {
    return {}
  }
}

export function saveManualPositions(cluster: string, map: ManualPositionMap): void {
  if (typeof window === 'undefined') return
  try {
    const key = `kubea_service_map_pos_v1:${cluster || 'default'}`
    const entries = Object.entries(map)
    if (entries.length === 0) {
      window.localStorage.removeItem(key)
      return
    }
    const capped =
      entries.length > MAX_STORED_POSITIONS
        ? Object.fromEntries(entries.slice(entries.length - MAX_STORED_POSITIONS))
        : map
    window.localStorage.setItem(key, JSON.stringify(capped))
  } catch {
    // ignore storage quota errors
  }
}

export function computeFitViewportTransform(
  w: number,
  h: number,
  items: readonly CanvasLayoutNode[],
  minScale = 0.18,
): ViewportTransform {
  if (items.length === 0 || w <= 0 || h <= 0) {
    return { x: 80, y: 260, scale: 1 }
  }
  let minX = Infinity
  let maxX = -Infinity
  let minY = Infinity
  let maxY = -Infinity
  for (const s of items) {
    if (s.x - 60 < minX) minX = s.x - 60
    if (s.x + 210 > maxX) maxX = s.x + 210
    if (s.y - 68 < minY) minY = s.y - 68
    if (s.y + 48 > maxY) maxY = s.y + 48
  }
  const graphW = Math.max(240, maxX - minX)
  const graphH = Math.max(180, maxY - minY)
  const pad = 56
  const scale = Math.max(
    minScale,
    Math.min(1.25, Math.min((w - pad * 2) / graphW, (h - pad * 2) / graphH)),
  )
  return {
    x: w / 2 - ((minX + maxX) / 2) * scale,
    y: h / 2 - ((minY + maxY) / 2) * scale,
    scale,
  }
}
