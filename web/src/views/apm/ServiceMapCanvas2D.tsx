import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { CorootMapEdge, CorootMapNode, CorootStatusLevel } from '../../api/coroot'
import { EmptyState, Mono } from '../../components/ui'
import { useApp } from '../../context/AppContext'
import { computeBlastRadius, formatDurationMs, formatRps } from './apmModel'
import type { BlastRadiusMode } from './apmModel'
import { MapZoomControls } from './MapZoomControls'
import {
  buildCanvas2DLayout,
  computeCanvasColumnHeaders,
  computeCanvasEdgeCurve,
  computeFitViewportTransform,
  computeFlyToViewport,
  computeNodeDegrees,
  computeWorldViewportBounds,
  evalCanvasCurvePoint,
  evalCanvasCurveTangent,
  hashEdgePhase,
  hitTestCanvasNode,
  interpolateViewport,
  isEdgeBoundsInViewport,
  isNodeInViewport,
  loadManualPositions,
  mergeManualPositions,
  saveManualPositions,
  selectLodLabels,
} from './serviceMapCanvasLayout'
import type {
  CanvasEdgeCurve,
  CanvasLayoutNode,
  ManualPositionMap,
  ViewportTransform,
} from './serviceMapCanvasLayout'
import { evaluateEdgeFlow } from './serviceMapColumns'
import type { EdgeFlowSpec } from './serviceMapColumns'
import { ServiceMapMinimap } from './ServiceMapMinimap'
import { useMapWheelZoom } from './useMapWheelZoom'

const MIN_SCALE = 0.18
const MAX_SCALE = 2.6
const MAX_UNFOCUSED_ANIMATED_EDGES = 150
const FLY_TO_DURATION_MS = 280

// DESIGN.md §1.1 Canvas 双模语义调色板
const CANVAS_STATUS_HEX: Record<'light' | 'dark', Record<CorootStatusLevel, string>> = {
  light: { critical: '#dc2626', warning: '#b45309', ok: '#15803d', info: '#2563eb', unknown: '#666d7a' },
  dark: { critical: '#f87171', warning: '#e39e36', ok: '#3fb950', info: '#60a5fa', unknown: '#8b919e' },
}

interface ClusterViewport extends ViewportTransform {
  cluster: string
}

interface ThemeCanvasColors {
  textPrimary: string
  textMuted: string
  surfaceNode: string
  surfacePill: string
  borderMuted: string
  interactColor: string
}

type DragState =
  | { mode: 'idle' }
  | { mode: 'pan'; pointerId: number; moved: boolean; startClientX: number; startClientY: number; origViewX: number; origViewY: number; origScale: number }
  | { mode: 'node'; pointerId: number; nodeId: string; moved: boolean; startClientX: number; startClientY: number; origNodeX: number; origNodeY: number; lockedViewport: ClusterViewport }

function readThemeCanvasColors(
  activeTheme: 'light' | 'dark',
  accentTheme: string,
): { ready: boolean; colors: ThemeCanvasColors } {
  const isLight = activeTheme === 'light'
  const fallback: ThemeCanvasColors = {
    textPrimary: isLight ? '#0F172A' : '#E8EDF5',
    textMuted: isLight ? '#526074' : '#8B96AA',
    surfaceNode: isLight ? '#FFFFFF' : '#151922',
    surfacePill: isLight ? '#EEF1F5' : '#1C222E',
    borderMuted: isLight ? '#C4CCD9' : '#384256',
    interactColor:
      accentTheme === 'terracotta'
        ? (isLight ? '#B85030' : '#E07A59')
        : accentTheme === 'ink'
          ? (isLight ? '#0F172A' : '#E2E8F0')
          : (isLight ? '#0B7285' : '#1098AD'),
  }
  if (typeof document === 'undefined') return { ready: true, colors: fallback }
  const root = document.documentElement
  if ((root.dataset.mode && root.dataset.mode !== activeTheme) || (root.dataset.accent && root.dataset.accent !== accentTheme)) {
    return { ready: false, colors: fallback }
  }
  const st = getComputedStyle(root)
  return {
    ready: true,
    colors: {
      textPrimary: st.getPropertyValue('--cds-text-primary').trim() || fallback.textPrimary,
      textMuted: st.getPropertyValue('--cds-text-tertiary').trim() || fallback.textMuted,
      surfaceNode: st.getPropertyValue('--cds-surface-2').trim() || fallback.surfaceNode,
      surfacePill: st.getPropertyValue('--cds-surface-3').trim() || fallback.surfacePill,
      borderMuted: st.getPropertyValue('--cds-border-strong').trim() || fallback.borderMuted,
      interactColor: st.getPropertyValue('--cds-interact').trim() || fallback.interactColor,
    },
  }
}

function traceCurvePath(ctx: CanvasRenderingContext2D, curve: CanvasEdgeCurve): void {
  ctx.moveTo(curve.x1, curve.y1)
  if (curve.kind === 'cubic') {
    ctx.bezierCurveTo(curve.cx1, curve.cy1, curve.cx2, curve.cy2, curve.x2, curve.y2)
  } else {
    ctx.quadraticCurveTo(curve.cx, curve.cy, curve.x2, curve.y2)
  }
}

export function ServiceMapCanvas2D({
  cluster,
  fitKey,
  nodes,
  edges,
  selectedNodeId,
  flyToRequest,
  blastMode,
  resolvedTheme,
  onSelectNode,
  onDoubleClickNode,
}: {
  cluster: string
  fitKey?: string
  nodes: readonly CorootMapNode[]
  edges: readonly CorootMapEdge[]
  selectedNodeId: string
  flyToRequest?: { nodeId: string; seq: number } | null
  blastMode: BlastRadiusMode
  resolvedTheme?: 'dark' | 'light'
  onSelectNode: (nodeId: string) => void
  onDoubleClickNode?: (nodeId: string) => void
}) {
  const { resolvedTheme: appTheme, accentTheme } = useApp()
  const activeTheme = resolvedTheme ?? appTheme
  const [wrapEl, setWrapEl] = useState<HTMLDivElement | null>(null)
  const canvasRef = useRef<HTMLCanvasElement | null>(null)
  const tooltipElRef = useRef<HTMLDivElement | null>(null)

  const [manualState, setManualState] = useState<{ cluster: string; positions: ManualPositionMap }>(() => ({
    cluster,
    positions: loadManualPositions(cluster),
  }))

  const manualPositions = useMemo(
    () => (manualState.cluster === cluster ? manualState.positions : loadManualPositions(cluster)),
    [manualState, cluster],
  )

  const [userViewport, setUserViewport] = useState<ClusterViewport | null>(null)
  const [canvasSize, setCanvasSize] = useState<{ w: number; h: number }>({ w: 960, h: 560 })
  const [hoveredState, setHoveredState] = useState<{ node: CorootMapNode; x: number; y: number } | null>(null)
  const [cursorMode, setCursorMode] = useState<'grab' | 'grabbing' | 'pointer'>('grab')
  const [themeColors, setThemeColors] = useState<ThemeCanvasColors>(() =>
    readThemeCanvasColors(activeTheme, accentTheme).colors,
  )

  // 当过滤条件、命名空间或探索模式变化时自动适应视口（selectedNodeId 不触发 fit）
  const activeFitKey = fitKey ?? cluster
  const [prevFitKey, setPrevFitKey] = useState(activeFitKey)
  if (prevFitKey !== activeFitKey) {
    setPrevFitKey(activeFitKey)
    setUserViewport(null)
  }

  const dragRef = useRef<DragState>({ mode: 'idle' })
  const liveDragRef = useRef<{ nodeId: string; x: number; y: number } | null>(null)
  const hoveredIdRef = useRef<string>('')
  const selectedIdRef = useRef<string>(selectedNodeId)
  const singleShotRafRef = useRef<number>(0)
  const animatingRef = useRef<boolean>(false)
  const drawFrameRef = useRef<((nowMs: number) => boolean) | null>(null)
  const startAnimLoopRef = useRef<(() => void) | null>(null)
  const visibleLabelsRef = useRef<Set<string>>(new Set())

  const autoNodes = useMemo(() => buildCanvas2DLayout(nodes, edges), [nodes, edges])
  const simNodes = useMemo(() => mergeManualPositions(autoNodes, manualPositions), [autoNodes, manualPositions])

  const simById = useMemo(() => {
    const m = new Map<string, CanvasLayoutNode>()
    for (const s of simNodes) m.set(s.node.id, s)
    return m
  }, [simNodes])

  const nodeById = useMemo(() => {
    const m = new Map<string, CorootMapNode>()
    for (const n of nodes) m.set(n.id, n)
    return m
  }, [nodes])

  const degreeMap = useMemo(() => computeNodeDegrees(nodes, edges), [nodes, edges])
  const colHeaders = useMemo(() => computeCanvasColumnHeaders(simNodes), [simNodes])

  const viewport = useMemo<ClusterViewport>(() => {
    if (userViewport && userViewport.cluster === cluster) return userViewport
    return { cluster, ...computeFitViewportTransform(canvasSize.w, canvasSize.h, simNodes, MIN_SCALE) }
  }, [userViewport, cluster, canvasSize.w, canvasSize.h, simNodes])

  const viewportRef = useRef<ClusterViewport>(viewport)
  const themeColorsRef = useRef<ThemeCanvasColors>(themeColors)
  useLayoutEffect(() => {
    viewportRef.current = viewport
    selectedIdRef.current = selectedNodeId
    themeColorsRef.current = themeColors
  }, [viewport, selectedNodeId, themeColors])

  const selectedBlast = useMemo(
    () => computeBlastRadius(edges, selectedNodeId, blastMode),
    [edges, selectedNodeId, blastMode],
  )
  const hoverBlastRef = useRef<{
    id: string
    mode: BlastRadiusMode
    result: ReturnType<typeof computeBlastRadius>
  } | null>(null)

  const edgeFlowById = useMemo(() => {
    const m = new Map<string, EdgeFlowSpec & { phaseSeed: number; curve?: CanvasEdgeCurve }>()
    for (const e of edges) {
      const flow = evaluateEdgeFlow(e, nodeById.get(e.source), nodeById.get(e.target))
      const phaseSeed = hashEdgePhase(e.id)
      const rawSrc = simById.get(e.source)
      const rawDst = simById.get(e.target)
      const curve = rawSrc && rawDst ? computeCanvasEdgeCurve(rawSrc, rawDst, phaseSeed) : undefined
      m.set(e.id, { ...flow, phaseSeed, curve })
    }
    return m
  }, [edges, nodeById, simById])

  useEffect(() => {
    const id = window.requestAnimationFrame(() => {
      setThemeColors(readThemeCanvasColors(activeTheme, accentTheme).colors)
    })
    return () => window.cancelAnimationFrame(id)
  }, [activeTheme, accentTheme])

  const scheduleSingleDraw = useCallback(() => {
    if (animatingRef.current || singleShotRafRef.current) return
    singleShotRafRef.current = window.requestAnimationFrame((ts) => {
      singleShotRafRef.current = 0
      const needsAnim = drawFrameRef.current?.(ts)
      if (needsAnim && !animatingRef.current) {
        startAnimLoopRef.current?.()
      }
    })
  }, [])

  useEffect(() => {
    if (!wrapEl) return
    const ro = new ResizeObserver((entries) => {
      const rect = entries[0]?.contentRect
      if (!rect || rect.width <= 0 || rect.height <= 0) return
      setCanvasSize({ w: Math.floor(rect.width), h: Math.floor(rect.height) })
    })
    ro.observe(wrapEl)
    return () => ro.disconnect()
  }, [wrapEl])

  // 平滑 flyTo(nodeId) 动画
  const lastFlySeqRef = useRef<number>(0)
  useEffect(() => {
    if (!flyToRequest || flyToRequest.seq === lastFlySeqRef.current) return
    const targetNode = simById.get(flyToRequest.nodeId)
    if (!targetNode || canvasSize.w <= 0 || canvasSize.h <= 0) return
    lastFlySeqRef.current = flyToRequest.seq

    const startVp = { ...viewportRef.current }
    const targetTransform = computeFlyToViewport(targetNode, canvasSize.w, canvasSize.h, startVp.scale, MIN_SCALE, MAX_SCALE)
    const prefersReducedMotion =
      typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches

    if (prefersReducedMotion) {
      setUserViewport({ cluster, ...targetTransform })
      return
    }

    let rafId = 0
    const startTs = performance.now()
    const step = (now: number) => {
      const progress = Math.min(1, (now - startTs) / FLY_TO_DURATION_MS)
      setUserViewport({ cluster, ...interpolateViewport(startVp, targetTransform, progress) })
      if (progress < 1) rafId = window.requestAnimationFrame(step)
    }
    rafId = window.requestAnimationFrame(step)
    return () => window.cancelAnimationFrame(rafId)
  }, [flyToRequest, simById, canvasSize.w, canvasSize.h, cluster])

  const zoomAtPoint = useCallback(
    (mx: number, my: number, factor: number) => {
      const prev = viewportRef.current
      const nextScale = Math.max(MIN_SCALE, Math.min(MAX_SCALE, prev.scale * factor))
      if (Math.abs(nextScale - prev.scale) < 0.0005) return
      const ratio = nextScale / prev.scale
      setUserViewport({ cluster, scale: nextScale, x: mx - (mx - prev.x) * ratio, y: my - (my - prev.y) * ratio })
    },
    [cluster],
  )

  const zoomToTarget = useCallback(
    (targetScale: number) => {
      const prev = viewportRef.current
      const nextScale = Math.max(MIN_SCALE, Math.min(MAX_SCALE, targetScale))
      if (Math.abs(nextScale - prev.scale) < 0.0005) return
      const mx = canvasSize.w / 2
      const my = canvasSize.h / 2
      const ratio = nextScale / prev.scale
      setUserViewport({ cluster, scale: nextScale, x: mx - (mx - prev.x) * ratio, y: my - (my - prev.y) * ratio })
    },
    [cluster, canvasSize.w, canvasSize.h],
  )

  const panByDelta = useCallback((dx: number, dy: number) => {
    const prev = viewportRef.current
    setUserViewport({ cluster, scale: prev.scale, x: prev.x + dx, y: prev.y + dy })
  }, [cluster])

  const navigateToWorld = useCallback(
    (worldX: number, worldY: number) => {
      const prev = viewportRef.current
      setUserViewport({
        cluster,
        scale: prev.scale,
        x: canvasSize.w / 2 - worldX * prev.scale,
        y: canvasSize.h / 2 - worldY * prev.scale,
      })
    },
    [cluster, canvasSize.w, canvasSize.h],
  )

  useMapWheelZoom({ containerEl: wrapEl, unmodifiedWheelMode: 'pan', onZoomAtPoint: zoomAtPoint, onPan: panByDelta })

  useEffect(() => {
    scheduleSingleDraw()
  }, [viewport, selectedNodeId, selectedBlast, blastMode, themeColors, scheduleSingleDraw])

  useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas || canvasSize.w <= 0 || canvasSize.h <= 0) return
    const ctx = canvas.getContext('2d')
    if (!ctx) return

    const prefersReducedMotion =
      typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches

    const dpr = Math.min(window.devicePixelRatio || 1, 2)
    const targetW = Math.floor(canvasSize.w * dpr)
    const targetH = Math.floor(canvasSize.h * dpr)
    if (canvas.width !== targetW || canvas.height !== targetH) {
      canvas.width = targetW
      canvas.height = targetH
    }

    const resolveCoord = (item: CanvasLayoutNode): CanvasLayoutNode => {
      const live = liveDragRef.current
      return live && live.nodeId === item.node.id ? { ...item, x: live.x, y: live.y } : item
    }

    const drawFrame = (nowMs: number): boolean => {
      const nowSec = nowMs / 1000
      const vp = viewportRef.current
      const curSelectedId = selectedIdRef.current
      const curHoveredId = hoveredIdRef.current
      const focusId = curHoveredId || curSelectedId
      const hasFocus = Boolean(focusId)

      let activeBlast = selectedBlast
      if (curHoveredId && curHoveredId !== curSelectedId) {
        if (!hoverBlastRef.current || hoverBlastRef.current.id !== curHoveredId || hoverBlastRef.current.mode !== blastMode) {
          hoverBlastRef.current = { id: curHoveredId, mode: blastMode, result: computeBlastRadius(edges, curHoveredId, blastMode) }
        }
        activeBlast = hoverBlastRef.current.result
      }

      const tc = themeColorsRef.current
      const statusColors = CANVAS_STATUS_HEX[activeTheme]
      const invSqrtScale = 1 / Math.sqrt(Math.max(0.35, vp.scale))
      const bounds = computeWorldViewportBounds(canvasSize.w, canvasSize.h, vp, 140)

      ctx.save()
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
      ctx.clearRect(0, 0, canvasSize.w, canvasSize.h)
      ctx.translate(vp.x, vp.y)
      ctx.scale(vp.scale, vp.scale)

      // 0. 顶层调用列地标标题
      if (colHeaders.length > 0) {
        ctx.font = '600 11px "Inter Variable", -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif'
        ctx.textBaseline = 'bottom'
        ctx.fillStyle = tc.textMuted
        for (const h of colHeaders) {
          const hy = h.minY - 26
          if (h.x + 180 < bounds.minX || h.x - 40 > bounds.maxX || hy + 24 < bounds.minY || hy - 20 > bounds.maxY) continue
          ctx.globalAlpha = 0.78
          ctx.fillText(`${h.title} (${h.count})`, h.x - 10, hy)
        }
      }

      // 1. 视口裁剪收集可见边
      const activeDragId = liveDragRef.current?.nodeId
      const visibleEdges: Array<{
        edge: CorootMapEdge
        curve: CanvasEdgeCurve
        isActive: boolean
        isAlert: boolean
        flowSpec: (EdgeFlowSpec & { phaseSeed: number }) | undefined
      }> = []

      for (const e of edges) {
        const rawSrc = simById.get(e.source)
        const rawDst = simById.get(e.target)
        if (!rawSrc || !rawDst) continue
        const flowSpec = edgeFlowById.get(e.id)
        const needDynamic = activeDragId === e.source || activeDragId === e.target || !flowSpec?.curve
        const curve = needDynamic
          ? computeCanvasEdgeCurve(resolveCoord(rawSrc), resolveCoord(rawDst), flowSpec?.phaseSeed ?? 0.5)
          : flowSpec!.curve!
        if (!isEdgeBoundsInViewport(curve, bounds)) continue
        visibleEdges.push({
          edge: e,
          curve,
          isActive: hasFocus && activeBlast.activeEdgeIds.has(e.id),
          isAlert: e.status === 'critical' || e.status === 'warning',
          flowSpec,
        })
      }

      const allowParticles = !prefersReducedMotion && (hasFocus || visibleEdges.length <= MAX_UNFOCUSED_ANIMATED_EDGES)
      const activeEdgePills: Array<{ sx: number; sy: number; label: string; strokeHex: string; textHex: string }> = []
      let animatedEdgeCount = 0

      for (const { edge: e, curve, isActive, isAlert, flowSpec } of visibleEdges) {
        const strokeHex =
          e.status === 'critical' ? statusColors.critical : e.status === 'warning' ? statusColors.warning : isActive ? tc.interactColor : tc.borderMuted

        ctx.beginPath()
        traceCurvePath(ctx, curve)
        ctx.strokeStyle = strokeHex
        ctx.globalAlpha = hasFocus ? (isActive ? 0.92 : 0.08) : isAlert ? 0.82 : flowSpec?.flowing ? 0.48 : 0.28
        ctx.lineWidth = isActive ? 2 : isAlert ? 1.6 : 1.1
        if (curve.isBackEdge) ctx.setLineDash([5, 4])
        ctx.stroke()
        if (curve.isBackEdge) ctx.setLineDash([])

        const dstRadius = simById.get(e.target)?.radius ?? 10
        const tangent = evalCanvasCurveTangent(curve, 0.98)
        const angle = Math.atan2(tangent.dy, tangent.dx)
        const arrowX = curve.x2 - Math.cos(angle) * (dstRadius + 3)
        const arrowY = curve.y2 - Math.sin(angle) * (dstRadius + 3)
        ctx.beginPath()
        ctx.moveTo(arrowX, arrowY)
        ctx.lineTo(arrowX - 6 * Math.cos(angle - 0.42), arrowY - 6 * Math.sin(angle - 0.42))
        ctx.lineTo(arrowX - 6 * Math.cos(angle + 0.42), arrowY - 6 * Math.sin(angle + 0.42))
        ctx.closePath()
        ctx.fillStyle = strokeHex
        ctx.fill()

        if (allowParticles && flowSpec?.flowing && (!hasFocus || isActive)) {
          animatedEdgeCount++
          const durationSec = Math.max(0.85, curve.approxLen / Math.max(36, flowSpec.speedPxPerSec))
          const particleColor =
            e.status === 'critical' ? statusColors.critical : e.status === 'warning' ? statusColors.warning : tc.interactColor
          for (let k = 0; k < flowSpec.particleCount; k++) {
            const t = (nowSec / durationSec + flowSpec.phaseSeed + k / flowSpec.particleCount) % 1
            if (t < 0.06 || t > 0.92) continue
            const pt = evalCanvasCurvePoint(curve, t)
            const fade = t < 0.14 ? (t - 0.06) / 0.08 : t > 0.84 ? (0.92 - t) / 0.08 : 1
            ctx.beginPath()
            ctx.arc(pt.x, pt.y, 4.2 * invSqrtScale, 0, Math.PI * 2)
            ctx.fillStyle = particleColor
            ctx.globalAlpha = 0.24 * fade
            ctx.fill()
            ctx.beginPath()
            ctx.arc(pt.x, pt.y, 2.1 * invSqrtScale, 0, Math.PI * 2)
            ctx.fillStyle = particleColor
            ctx.globalAlpha = 0.94 * fade
            ctx.fill()
          }
        }

        if (isActive) {
          const midPt = evalCanvasCurvePoint(curve, 0.5)
          const parts: string[] = []
          if (e.rps !== undefined && e.rps > 0) parts.push(formatRps(e.rps))
          if (e.latencyMs !== undefined && e.latencyMs > 0) parts.push(`P95 ${formatDurationMs(e.latencyMs)}`)
          if (e.errorRatePct !== undefined && e.errorRatePct > 0) parts.push(`Err ${e.errorRatePct.toFixed(1)}%`)
          if (parts.length === 0 && e.statsLabel) parts.push(e.statsLabel)
          activeEdgePills.push({
            sx: midPt.x * vp.scale + vp.x,
            sy: midPt.y * vp.scale + vp.y,
            label: `${curve.x2 >= curve.x1 ? '→' : '←'} ${parts.join(' · ') || '活跃连接'}`,
            strokeHex,
            textHex: e.status === 'critical' ? statusColors.critical : e.status === 'warning' ? statusColors.warning : tc.textPrimary,
          })
        }
      }

      // 2. 视口裁剪节点 + 分级 LOD 标签
      const visibleSimNodes: CanvasLayoutNode[] = []
      for (const rawNode of simNodes) {
        const pos = resolveCoord(rawNode)
        if (isNodeInViewport(pos, bounds)) visibleSimNodes.push(pos)
      }
      const lodLabels = selectLodLabels(visibleSimNodes, degreeMap, {
        selectedNodeId: curSelectedId,
        hoveredNodeId: curHoveredId,
        activeNodeIds: activeBlast.activeNodeIds,
        hasFocus,
        viewport: vp,
      })
      visibleLabelsRef.current = lodLabels

      ctx.font = '500 11px "Inter Variable", -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif'
      ctx.textBaseline = 'middle'

      for (const pos of visibleSimNodes) {
        const isSelected = pos.node.id === curSelectedId
        const isHovered = pos.node.id === curHoveredId
        const isDraggingThis = liveDragRef.current?.nodeId === pos.node.id
        const isActive = !hasFocus || activeBlast.activeNodeIds.has(pos.node.id)
        const isCritical = pos.node.status === 'critical'
        const statusHex = statusColors[pos.node.status] ?? statusColors.unknown

        ctx.globalAlpha = isActive ? 1 : 0.16
        if (isSelected || isHovered || isDraggingThis) {
          ctx.beginPath()
          ctx.arc(pos.x, pos.y, pos.radius + 5, 0, Math.PI * 2)
          ctx.fillStyle = isSelected || isDraggingThis ? tc.interactColor : statusHex
          ctx.globalAlpha = 0.24
          ctx.fill()
          ctx.globalAlpha = isActive ? 1 : 0.16
        }
        if (isCritical) {
          ctx.beginPath()
          ctx.arc(pos.x, pos.y, pos.radius + 3.5, 0, Math.PI * 2)
          ctx.lineWidth = 1.25
          ctx.strokeStyle = statusHex
          ctx.stroke()
        }
        ctx.beginPath()
        ctx.arc(pos.x, pos.y, pos.radius, 0, Math.PI * 2)
        ctx.fillStyle = tc.surfaceNode
        ctx.fill()
        ctx.lineWidth = isSelected || isDraggingThis ? 2.5 : 2
        ctx.strokeStyle = isSelected || isDraggingThis ? tc.interactColor : statusHex
        ctx.stroke()

        ctx.beginPath()
        if (isCritical) {
          const rCore = Math.max(4, pos.radius - 3.5)
          ctx.moveTo(pos.x, pos.y - rCore)
          ctx.lineTo(pos.x + rCore, pos.y)
          ctx.lineTo(pos.x, pos.y + rCore)
          ctx.lineTo(pos.x - rCore, pos.y)
          ctx.closePath()
        } else {
          ctx.arc(pos.x, pos.y, Math.max(3.5, pos.radius - 4.5), 0, Math.PI * 2)
        }
        ctx.fillStyle = statusHex
        ctx.fill()

        if (lodLabels.has(pos.node.id)) {
          ctx.fillStyle = isSelected || isHovered || isDraggingThis || isActive ? tc.textPrimary : tc.textMuted
          ctx.fillText(pos.node.name, pos.x + pos.radius + 7, pos.y, 210)
        }
      }
      ctx.restore()

      // 3. 聚焦态等宽指标胶囊
      if (hasFocus && activeEdgePills.length > 0) {
        ctx.save()
        ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
        ctx.font = '500 11px "JetBrains Mono Variable", "JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace'
        ctx.textBaseline = 'middle'
        ctx.textAlign = 'center'

        const placedBoxes: Array<{ x1: number; y1: number; x2: number; y2: number }> = []
        const sortedPills = activeEdgePills.slice(0, 28).toSorted((a, b) => a.sy - b.sy || a.sx - b.sx)
        for (const pill of sortedPills) {
          if (pill.sx < -80 || pill.sx > canvasSize.w + 80 || pill.sy < -40 || pill.sy > canvasSize.h + 40) continue
          const pillW = Math.ceil(ctx.measureText(pill.label).width) + 12
          const halfW = pillW / 2
          const halfH = 9
          let drawY = pill.sy
          for (const dy of [0, -21, 21, -42, 42, -63, 63]) {
            const cy = pill.sy + dy
            if (!placedBoxes.some((b) => !(pill.sx + halfW + 3 < b.x1 || pill.sx - halfW - 3 > b.x2 || cy + halfH + 2 < b.y1 || cy - halfH - 2 > b.y2))) {
              drawY = cy
              break
            }
          }
          const bx = pill.sx - halfW
          const by = drawY - halfH
          placedBoxes.push({ x1: bx, y1: by, x2: bx + pillW, y2: by + 18 })
          ctx.beginPath()
          ctx.roundRect(bx, by, pillW, 18, 5)
          ctx.globalAlpha = 0.94
          ctx.fillStyle = tc.surfacePill
          ctx.fill()
          ctx.lineWidth = 1
          ctx.strokeStyle = pill.strokeHex
          ctx.stroke()
          ctx.globalAlpha = 1
          ctx.fillStyle = pill.textHex
          ctx.fillText(pill.label, pill.sx, drawY + 0.5)
        }
        ctx.restore()
      }
      return animatedEdgeCount > 0
    }

    drawFrameRef.current = (ts) => drawFrame(ts)

    let anyFlowCandidate = false
    for (const e of edges) {
      if (edgeFlowById.get(e.id)?.flowing) {
        anyFlowCandidate = true
        break
      }
    }

    let rafId = 0
    const tick = (nowMs: number) => {
      if (!document.hidden) {
        const needsContinuousAnim = drawFrame(nowMs)
        if (!needsContinuousAnim) {
          animatingRef.current = false
          rafId = 0
          return
        }
      }
      rafId = window.requestAnimationFrame(tick)
    }

    const startAnimLoop = () => {
      if (animatingRef.current || !anyFlowCandidate || prefersReducedMotion) return
      animatingRef.current = true
      rafId = window.requestAnimationFrame(tick)
    }
    startAnimLoopRef.current = startAnimLoop

    if (!anyFlowCandidate || prefersReducedMotion) {
      animatingRef.current = false
      drawFrame(performance.now())
      return () => {
        startAnimLoopRef.current = null
        if (singleShotRafRef.current) {
          window.cancelAnimationFrame(singleShotRafRef.current)
          singleShotRafRef.current = 0
        }
      }
    }

    startAnimLoop()
    return () => {
      startAnimLoopRef.current = null
      animatingRef.current = false
      if (rafId) window.cancelAnimationFrame(rafId)
      if (singleShotRafRef.current) {
        window.cancelAnimationFrame(singleShotRafRef.current)
        singleShotRafRef.current = 0
      }
    }
  }, [simNodes, simById, edges, edgeFlowById, degreeMap, colHeaders, canvasSize.w, canvasSize.h, selectedBlast, blastMode, activeTheme])

  const hitTestAtOffset = useCallback(
    (offsetX: number, offsetY: number): CorootMapNode | null => {
      const vp = viewportRef.current
      const worldX = (offsetX - vp.x) / vp.scale
      const worldY = (offsetY - vp.y) / vp.scale
      return hitTestCanvasNode(simNodes, worldX, worldY, vp.scale, vp.scale >= 0.45 || simNodes.length <= 80, selectedIdRef.current, visibleLabelsRef.current)
    },
    [simNodes],
  )

  const handleResetLayout = useCallback(() => {
    saveManualPositions(cluster, {})
    setManualState({ cluster, positions: {} })
    setUserViewport({ cluster, ...computeFitViewportTransform(canvasSize.w, canvasSize.h, autoNodes, MIN_SCALE) })
  }, [cluster, canvasSize.w, canvasSize.h, autoNodes])

  const updateHoverState = (hit: CorootMapNode | null, ox: number, oy: number) => {
    if (tooltipElRef.current && hit) {
      tooltipElRef.current.style.left = `${Math.min(canvasSize.w - 240, ox + 14)}px`
      tooltipElRef.current.style.top = `${Math.max(10, oy - 18)}px`
    }
    const nextId = hit ? hit.id : ''
    if (nextId !== hoveredIdRef.current) {
      hoveredIdRef.current = nextId
      setHoveredState(hit ? { node: hit, x: ox, y: oy } : null)
      setCursorMode(hit ? 'pointer' : 'grab')
      scheduleSingleDraw()
    }
  }

  const finishPointerInteraction = (e: React.PointerEvent<HTMLCanvasElement>, cancelled: boolean) => {
    try {
      if (e.currentTarget.hasPointerCapture(e.pointerId)) e.currentTarget.releasePointerCapture(e.pointerId)
    } catch {
      // ignore
    }
    const st = dragRef.current
    dragRef.current = { mode: 'idle' }

    if (st.mode === 'node') {
      const committed = liveDragRef.current
      liveDragRef.current = null
      if (!cancelled && st.moved && committed) {
        const nextMap: ManualPositionMap = {
          ...manualPositions,
          [st.nodeId]: { x: Math.round(committed.x * 10) / 10, y: Math.round(committed.y * 10) / 10 },
        }
        saveManualPositions(cluster, nextMap)
        setManualState({ cluster, positions: nextMap })
      } else if (!cancelled && !st.moved) {
        onSelectNode(st.nodeId === selectedNodeId ? '' : st.nodeId)
      } else if (cancelled) {
        scheduleSingleDraw()
      }
      setCursorMode('pointer')
      return
    }
    if (st.mode === 'pan') {
      if (!cancelled && !st.moved && selectedNodeId) onSelectNode('')
      setCursorMode('grab')
    }
  }

  if (nodes.length === 0) {
    return (
      <div style={{ padding: '48px 24px' }}>
        <EmptyState
          variant="workload"
          title="当前筛选条件下暂无服务拓扑节点"
          hint="可调整流量阈值、切换监控噪声开关或放宽命名空间/异常过滤。"
        />
      </div>
    )
  }

  const hasManualLayout = Object.keys(manualPositions).length > 0

  return (
    <div ref={setWrapEl} style={{ position: 'relative', width: '100%', height: '100%', overflow: 'hidden', background: 'var(--cds-surface-1)' }}>
      <canvas
        ref={canvasRef}
        style={{ width: '100%', height: '100%', display: 'block', cursor: cursorMode, touchAction: 'none' }}
        onDoubleClick={(e) => {
          if (!onDoubleClickNode) return
          const rect = e.currentTarget.getBoundingClientRect()
          const hit = hitTestAtOffset(e.clientX - rect.left, e.clientY - rect.top)
          if (hit) onDoubleClickNode(hit.id)
        }}
        onPointerDown={(e) => {
          if (e.button !== 0) return
          const rect = e.currentTarget.getBoundingClientRect()
          const ox = e.clientX - rect.left
          const oy = e.clientY - rect.top
          const hit = hitTestAtOffset(ox, oy)
          try {
            e.currentTarget.setPointerCapture(e.pointerId)
          } catch {
            // ignore
          }
          if (hit) {
            const targetSim = simById.get(hit.id)
            if (targetSim) {
              dragRef.current = {
                mode: 'node',
                pointerId: e.pointerId,
                nodeId: hit.id,
                moved: false,
                startClientX: e.clientX,
                startClientY: e.clientY,
                origNodeX: targetSim.x,
                origNodeY: targetSim.y,
                lockedViewport: viewportRef.current,
              }
              updateHoverState(null, ox, oy)
              setCursorMode('grabbing')
              return
            }
          }
          const vp = viewportRef.current
          dragRef.current = { mode: 'pan', pointerId: e.pointerId, moved: false, startClientX: e.clientX, startClientY: e.clientY, origViewX: vp.x, origViewY: vp.y, origScale: vp.scale }
          setCursorMode('grabbing')
        }}
        onPointerMove={(e) => {
          const st = dragRef.current
          if (st.mode === 'node') {
            const dx = e.clientX - st.startClientX
            const dy = e.clientY - st.startClientY
            if (!st.moved && Math.hypot(dx, dy) > 4) {
              st.moved = true
              setUserViewport((prev) => (prev && prev.cluster === cluster ? prev : st.lockedViewport))
            }
            if (st.moved) {
              liveDragRef.current = { nodeId: st.nodeId, x: st.origNodeX + dx / st.lockedViewport.scale, y: st.origNodeY + dy / st.lockedViewport.scale }
              scheduleSingleDraw()
            }
            return
          }
          if (st.mode === 'pan') {
            const dx = e.clientX - st.startClientX
            const dy = e.clientY - st.startClientY
            if (!st.moved && Math.hypot(dx, dy) > 4) st.moved = true
            setUserViewport({ cluster, scale: st.origScale, x: st.origViewX + dx, y: st.origViewY + dy })
            return
          }
          const rect = e.currentTarget.getBoundingClientRect()
          const ox = e.clientX - rect.left
          const oy = e.clientY - rect.top
          updateHoverState(hitTestAtOffset(ox, oy), ox, oy)
        }}
        onPointerUp={(e) => finishPointerInteraction(e, false)}
        onPointerCancel={(e) => finishPointerInteraction(e, true)}
        onPointerLeave={() => {
          if (dragRef.current.mode === 'idle') updateHoverState(null, 0, 0)
        }}
      />

      <ServiceMapMinimap
        nodes={simNodes}
        viewport={viewport}
        canvasSize={canvasSize}
        selectedNodeId={selectedNodeId}
        activeTheme={activeTheme}
        interactColor={themeColors.interactColor}
        onNavigateWorld={navigateToWorld}
      />

      <MapZoomControls
        scale={viewport.scale}
        minScale={MIN_SCALE}
        maxScale={MAX_SCALE}
        onZoomIn={() => zoomToTarget(viewport.scale * 1.2)}
        onZoomOut={() => zoomToTarget(viewport.scale / 1.2)}
        onResetZoom={() => zoomToTarget(1)}
        onFitView={() => setUserViewport({ cluster, ...computeFitViewportTransform(canvasSize.w, canvasSize.h, simNodes, MIN_SCALE) })}
        hasManualLayout={hasManualLayout}
        onResetLayout={handleResetLayout}
      />

      {hoveredState && (
        <div
          ref={tooltipElRef}
          style={{
            position: 'absolute',
            left: Math.min(canvasSize.w - 240, hoveredState.x + 14),
            top: Math.max(10, hoveredState.y - 18),
            pointerEvents: 'none',
            padding: '8px 11px',
            borderRadius: 'var(--cds-radius, 8px)',
            background: 'var(--cds-surface-popover)',
            boxShadow: 'var(--cds-shadow-popover)',
            maxWidth: 248,
            zIndex: 10,
          }}
        >
          <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-primary)' }}>{hoveredState.node.name}</div>
          <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginBottom: 3 }}>
            {hoveredState.node.external ? '外部依赖端点' : `${hoveredState.node.namespace || '集群级'} · ${hoveredState.node.kind}`}
          </div>
          {hoveredState.node.primaryEndpoint && (
            <div style={{ marginBottom: 4 }}>
              <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>{hoveredState.node.primaryEndpoint}</Mono>
            </div>
          )}
          <div className="flex flex-wrap gap-2">
            {hoveredState.node.inboundRps !== undefined && hoveredState.node.inboundRps > 0 && (
              <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>{formatRps(hoveredState.node.inboundRps)}</Mono>
            )}
            {hoveredState.node.p95LatencyMs !== undefined && hoveredState.node.p95LatencyMs > 0 && (
              <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>P95 {formatDurationMs(hoveredState.node.p95LatencyMs)}</Mono>
            )}
          </div>
          {onDoubleClickNode && (
            <div style={{ fontSize: 11, color: 'var(--cds-text-muted)', marginTop: 3 }}>双击节点聚焦 1-Hop 邻域</div>
          )}
        </div>
      )}
    </div>
  )
}
