import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { CorootMapEdge, CorootMapNode } from '../../api/coroot'
import { Dot, EmptyState, Mono } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { useApp } from '../../context/AppContext'
import { computeBlastRadius, formatDurationMs, formatRps, type BlastRadiusMode } from './apmModel'
import { corootStatusColor, corootStatusDotKind } from './apmStatus'
import { MapZoomControls } from './MapZoomControls'
import { evalCanvasCurvePoint, type CanvasEdgeCurve } from './serviceMapCanvasLayout'
import { computeTopologicalColumns, evaluateEdgeFlow, type EdgeFlowSpec } from './serviceMapColumns'
import { TechIconBadge } from './TechIconBadge'
import { useMapWheelZoom } from './useMapWheelZoom'

const MIN_ZOOM = 0.2
const MAX_ZOOM = 1.8
const CARD_BUCKET_WIDTH = 128
const MAX_UNFOCUSED_COLUMN_PARTICLES = 150

const MAP_ARROW_DEFS = [
  { id: 'cds-map-arrow-muted', fill: 'var(--cds-border-strong)' },
  { id: 'cds-map-arrow-interact', fill: 'var(--cds-interact)' },
  { id: 'cds-map-arrow-warn', fill: 'var(--cds-warning)' },
  { id: 'cds-map-arrow-err', fill: 'var(--cds-error)' },
] as const

interface CardBox {
  left: number
  right: number
  top: number
  bottom: number
}

interface MeasuredEdgePath {
  edge: CorootMapEdge
  d: string
  labelX: number
  labelY: number
  isBackEdge: boolean
  curve: CanvasEdgeCurve
  flow: EdgeFlowSpec
  phaseSeed: number
}

function hashEdgePhase(id: string): number {
  let h = 2166136261
  for (let i = 0; i < id.length; i++) {
    h ^= id.charCodeAt(i)
    h = Math.imul(h, 16777619)
  }
  return ((h >>> 0) % 1000) / 1000
}

function estimateCurveLength(curve: Omit<CanvasEdgeCurve, 'approxLen' | 'isBackEdge'>): number {
  const full = { ...curve, approxLen: 0, isBackEdge: false } as CanvasEdgeCurve
  let len = 0
  let prev = evalCanvasCurvePoint(full, 0)
  for (let i = 1; i <= 6; i++) {
    const pt = evalCanvasCurvePoint(full, i / 6)
    len += Math.hypot(pt.x - prev.x, pt.y - prev.y)
    prev = pt
  }
  return Math.max(24, len)
}

function formatEdgePillText(edge: CorootMapEdge): string {
  const parts: string[] = []
  if (edge.rps !== undefined && edge.rps > 0) {
    parts.push(formatRps(edge.rps))
  } else if (edge.statsLabel) {
    parts.push(edge.statsLabel)
  }
  if (edge.latencyMs !== undefined && edge.latencyMs > 0) {
    parts.push(`P95 ${formatDurationMs(edge.latencyMs)}`)
  }
  if (edge.errorRatePct !== undefined && edge.errorRatePct > 0) {
    parts.push(`Err ${edge.errorRatePct.toFixed(1)}%`)
  }
  return parts.join(' · ') || 'TCP 连接'
}

function renderCardSubtitle(node: CorootMapNode) {
  if (node.external) {
    return node.primaryEndpoint ? (
      <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{node.primaryEndpoint}</Mono>
    ) : (
      '外部依赖'
    )
  }
  if (node.primaryEndpoint) {
    const nsPrefix = node.namespace && node.namespace !== '_' ? `${node.namespace} · ` : ''
    return (
      <>
        {nsPrefix}
        <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
          {node.primaryEndpoint}
        </Mono>
      </>
    )
  }
  return `${node.namespace || '集群级'} · ${node.kind}`
}

function bucketCardBoxes(boxes: readonly CardBox[]): Map<number, CardBox[]> {
  const buckets = new Map<number, CardBox[]>()
  for (let i = 0; i < boxes.length; i++) {
    const box = boxes[i]
    const bStart = Math.floor((box.left - 2) / CARD_BUCKET_WIDTH)
    const bEnd = Math.floor((box.right + 2) / CARD_BUCKET_WIDTH)
    for (let b = bStart; b <= bEnd; b++) {
      const list = buckets.get(b)
      if (list) list.push(box)
      else buckets.set(b, [box])
    }
  }
  return buckets
}

function isPointOccluded(ptX: number, ptY: number, buckets: ReadonlyMap<number, CardBox[]>): boolean {
  const list = buckets.get(Math.floor(ptX / CARD_BUCKET_WIDTH))
  if (!list) return false
  for (let i = 0; i < list.length; i++) {
    const box = list[i]
    if (ptX >= box.left - 1 && ptX <= box.right + 1 && ptY >= box.top - 1 && ptY <= box.bottom + 1) {
      return true
    }
  }
  return false
}

export function ServiceMapColumnsView({
  nodes,
  edges,
  selectedNodeId,
  egoCenterId,
  flyToRequest,
  blastMode,
  resolvedTheme = 'dark',
  onSelectNode,
  onDoubleClickNode,
}: {
  nodes: readonly CorootMapNode[]
  edges: readonly CorootMapEdge[]
  selectedNodeId: string
  egoCenterId?: string
  flyToRequest?: { nodeId: string; seq: number } | null
  blastMode: BlastRadiusMode
  resolvedTheme?: 'dark' | 'light'
  onSelectNode: (nodeId: string) => void
  onDoubleClickNode?: (nodeId: string) => void
}) {
  const { accentTheme } = useApp()
  const [scrollEl, setScrollEl] = useState<HTMLDivElement | null>(null)
  const scrollElRef = useRef<HTMLDivElement | null>(null)
  const stageRef = useRef<HTMLDivElement | null>(null)
  const particleCanvasRef = useRef<HTMLCanvasElement | null>(null)
  const nodeElsRef = useRef<Map<string, HTMLButtonElement>>(new Map())

  const [zoom, setZoom] = useState<number>(1)
  const zoomRef = useRef<number>(1)
  const pendingAnchorRef = useRef<{
    contentX: number
    contentY: number
    viewX: number
    viewY: number
  } | null>(null)

  const [viewportSize, setViewportSize] = useState<{ w: number; h: number }>({ w: 0, h: 0 })
  const [naturalSize, setNaturalSize] = useState<{ width: number; height: number }>({
    width: 0,
    height: 0,
  })
  const [hoveredNodeId, setHoveredNodeId] = useState<string>('')
  const [svgPaths, setSvgPaths] = useState<MeasuredEdgePath[]>([])
  const [cardBoxes, setCardBoxes] = useState<CardBox[]>([])

  const layout = useMemo(() => computeTopologicalColumns(nodes, edges), [nodes, edges])
  const nodeById = useMemo(() => {
    const m = new Map<string, CorootMapNode>()
    for (const n of nodes) m.set(n.id, n)
    return m
  }, [nodes])

  const focusId = hoveredNodeId || selectedNodeId
  const blast = useMemo(
    () => computeBlastRadius(edges, focusId, blastMode),
    [edges, focusId, blastMode],
  )
  const hasFocus = Boolean(focusId)

  useLayoutEffect(() => {
    scrollElRef.current = scrollEl
  }, [scrollEl])

  useLayoutEffect(() => {
    zoomRef.current = zoom
    const anchor = pendingAnchorRef.current
    const el = scrollElRef.current
    if (anchor && el) {
      el.scrollLeft = Math.max(0, anchor.contentX * zoom - anchor.viewX)
      el.scrollTop = Math.max(0, anchor.contentY * zoom - anchor.viewY)
      pendingAnchorRef.current = null
    }
  }, [zoom])

  const zoomAtViewportPoint = useCallback((viewX: number, viewY: number, factor: number) => {
    const el = scrollElRef.current
    const curZoom = zoomRef.current
    const nextZoom = Math.max(MIN_ZOOM, Math.min(MAX_ZOOM, curZoom * factor))
    if (Math.abs(nextZoom - curZoom) < 0.001) return

    if (el) {
      pendingAnchorRef.current = {
        contentX: (el.scrollLeft + viewX) / curZoom,
        contentY: (el.scrollTop + viewY) / curZoom,
        viewX,
        viewY,
      }
    }
    setZoom(nextZoom)
  }, [])

  const zoomToTarget = useCallback((targetZoom: number) => {
    const el = scrollElRef.current
    const curZoom = zoomRef.current
    const clamped = Math.max(MIN_ZOOM, Math.min(MAX_ZOOM, targetZoom))
    if (Math.abs(clamped - curZoom) < 0.001) return

    if (el) {
      const viewX = el.clientWidth / 2
      const viewY = el.clientHeight / 2
      pendingAnchorRef.current = {
        contentX: (el.scrollLeft + viewX) / curZoom,
        contentY: (el.scrollTop + viewY) / curZoom,
        viewX,
        viewY,
      }
    }
    setZoom(clamped)
  }, [])

  const handleFitView = useCallback(() => {
    const el = scrollElRef.current
    const stage = stageRef.current
    if (!el || !stage) return
    const natW = Math.max(1, stage.offsetWidth)
    const natH = Math.max(1, stage.offsetHeight)
    const fitScale = Math.max(
      MIN_ZOOM,
      Math.min(1, Math.min(el.clientWidth / natW, el.clientHeight / natH)),
    )
    pendingAnchorRef.current = { contentX: 0, contentY: 0, viewX: 0, viewY: 0 }
    setZoom(fitScale)
    el.scrollLeft = 0
    el.scrollTop = 0
  }, [])

  useMapWheelZoom({
    containerEl: scrollEl,
    unmodifiedWheelMode: 'native-scroll',
    onZoomAtPoint: zoomAtViewportPoint,
  })

  useEffect(() => {
    if (!scrollEl) return
    const ro = new ResizeObserver((entries) => {
      const rect = entries[0]?.contentRect
      if (!rect || rect.width <= 0 || rect.height <= 0) return
      setViewportSize({ w: Math.floor(rect.width), h: Math.floor(rect.height) })
    })
    ro.observe(scrollEl)
    return () => ro.disconnect()
  }, [scrollEl])

  const measureConnectors = useCallback(() => {
    const stage = stageRef.current
    if (!stage) return
    const stageRect = stage.getBoundingClientRect()
    if (stageRect.width <= 0 || stageRect.height <= 0) return

    const unscaledW = stage.offsetWidth
    const unscaledH = stage.offsetHeight
    const actualScale = unscaledW > 0 ? stageRect.width / unscaledW : zoomRef.current || 1
    const invScale = actualScale > 0.01 ? 1 / actualScale : 1

    const rects = new Map<
      string,
      { left: number; right: number; centerY: number; top: number; bottom: number }
    >()
    const nextBoxes: CardBox[] = []
    for (const [id, el] of nodeElsRef.current.entries()) {
      const r = el.getBoundingClientRect()
      const left = (r.left - stageRect.left) * invScale
      const right = (r.right - stageRect.left) * invScale
      const top = (r.top - stageRect.top) * invScale
      const bottom = (r.bottom - stageRect.top) * invScale
      rects.set(id, {
        left,
        right,
        centerY: top + (bottom - top) / 2,
        top,
        bottom,
      })
      nextBoxes.push({ left, right, top, bottom })
    }

    const nextPaths: MeasuredEdgePath[] = []
    for (const edge of edges) {
      const src = rects.get(edge.source)
      const dst = rects.get(edge.target)
      if (!src || !dst) continue

      const srcNode = nodeById.get(edge.source)
      const dstNode = nodeById.get(edge.target)
      const flow = evaluateEdgeFlow(edge, srcNode, dstNode)
      const phaseSeed = hashEdgePhase(edge.id)

      const isBack = layout.backEdgeIds.has(edge.id) || src.right > dst.left + 12
      if (!isBack) {
        const x1 = src.right
        const y1 = src.centerY
        const x2 = dst.left
        const y2 = dst.centerY
        const dx = Math.max(36, Math.abs(x2 - x1) * 0.48)
        const cx1 = x1 + dx
        const cy1 = y1
        const cx2 = x2 - dx
        const cy2 = y2
        const d = `M ${x1.toFixed(1)} ${y1.toFixed(1)} C ${cx1.toFixed(1)} ${cy1.toFixed(1)}, ${cx2.toFixed(1)} ${cy2.toFixed(1)}, ${x2.toFixed(1)} ${y2.toFixed(1)}`
        const baseCurve = {
          kind: 'cubic' as const,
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
          minY: Math.min(y1, y2),
          maxY: Math.max(y1, y2),
        }
        nextPaths.push({
          edge,
          d,
          labelX: (x1 + x2) / 2,
          labelY: (y1 + y2) / 2,
          isBackEdge: false,
          curve: { ...baseCurve, approxLen: estimateCurveLength(baseCurve), isBackEdge: false },
          flow,
          phaseSeed,
        })
      } else {
        const x1 = src.left + (src.right - src.left) * 0.5
        const y1 = src.top
        const x2 = dst.left + (dst.right - dst.left) * 0.5
        const y2 = dst.top
        const cx = (x1 + x2) / 2
        const archY = Math.max(8, Math.min(y1, y2) - 34)
        const d = `M ${x1.toFixed(1)} ${y1.toFixed(1)} Q ${cx.toFixed(1)} ${archY.toFixed(1)}, ${x2.toFixed(1)} ${y2.toFixed(1)}`
        const baseCurve = {
          kind: 'quad' as const,
          x1,
          y1,
          cx,
          cy: archY,
          x2,
          y2,
          minX: Math.min(x1, x2, cx),
          maxX: Math.max(x1, x2, cx),
          minY: Math.min(y1, y2, archY),
          maxY: Math.max(y1, y2),
        }
        nextPaths.push({
          edge,
          d,
          labelX: cx,
          labelY: archY + 8,
          isBackEdge: true,
          curve: { ...baseCurve, approxLen: estimateCurveLength(baseCurve), isBackEdge: true },
          flow,
          phaseSeed,
        })
      }
    }

    setNaturalSize({
      width: Math.ceil(unscaledW),
      height: Math.ceil(unscaledH),
    })
    setCardBoxes(nextBoxes)
    setSvgPaths(nextPaths)
  }, [edges, layout.backEdgeIds, nodeById])

  useEffect(() => {
    const stage = stageRef.current
    if (!stage) return

    const rafId = window.requestAnimationFrame(() => {
      measureConnectors()
    })

    const ro = new ResizeObserver(() => {
      measureConnectors()
    })
    ro.observe(stage)

    return () => {
      window.cancelAnimationFrame(rafId)
      ro.disconnect()
    }
  }, [measureConnectors, layout])

  const bindNodeEl = useCallback(
    (nodeId: string) => (el: HTMLButtonElement | null) => {
      if (el) {
        nodeElsRef.current.set(nodeId, el)
      } else {
        nodeElsRef.current.delete(nodeId)
      }
    },
    [],
  )

  const activeBadgePaths = useMemo(() => {
    if (!hasFocus) return []
    const candidates = svgPaths.filter((p) => blast.activeEdgeIds.has(p.edge.id))
    const placedY: number[] = []
    return candidates.map((item) => {
      let y = item.labelY
      for (const py of placedY) {
        if (Math.abs(y - py) < 22) {
          y = py + 23
        }
      }
      placedY.push(y)
      return { ...item, labelY: y }
    })
  }, [hasFocus, svgPaths, blast.activeEdgeIds])

  const cardBoxBuckets = useMemo(() => bucketCardBoxes(cardBoxes), [cardBoxes])

  const lastFlySeqRef = useRef<number>(0)
  useEffect(() => {
    if (!flyToRequest || flyToRequest.seq === lastFlySeqRef.current) return
    const el = nodeElsRef.current.get(flyToRequest.nodeId)
    if (!el) return
    lastFlySeqRef.current = flyToRequest.seq
    const prefersReduced =
      typeof window !== 'undefined' &&
      window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
    el.scrollIntoView({ behavior: prefersReduced ? 'auto' : 'smooth', block: 'center', inline: 'center' })
  }, [flyToRequest, layout])

  const flowingPaths = useMemo(() => {
    const list = svgPaths.filter(
      (p) => p.flow.flowing && (!hasFocus || blast.activeEdgeIds.has(p.edge.id)),
    )
    if (!hasFocus && list.length > MAX_UNFOCUSED_COLUMN_PARTICLES) return []
    return list
  }, [svgPaths, hasFocus, blast.activeEdgeIds])

  // 视口级 Retina 活跃流量粒子层：仅当存在真实在跑流量且未开启系统减弱动效时启动 rAF
  useEffect(() => {
    const canvas = particleCanvasRef.current
    if (!canvas || viewportSize.w <= 0 || viewportSize.h <= 0) return
    const ctx = canvas.getContext('2d')
    if (!ctx) return

    const prefersReducedMotion =
      typeof window !== 'undefined' &&
      window.matchMedia?.('(prefers-reduced-motion: reduce)').matches

    const dpr = Math.min(window.devicePixelRatio || 1, 2)
    const targetW = Math.floor(viewportSize.w * dpr)
    const targetH = Math.floor(viewportSize.h * dpr)
    if (canvas.width !== targetW || canvas.height !== targetH) {
      canvas.width = targetW
      canvas.height = targetH
    }

    if (flowingPaths.length === 0 || prefersReducedMotion) {
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
      ctx.clearRect(0, 0, viewportSize.w, viewportSize.h)
      return
    }

    const isLight = resolvedTheme === 'light'
    let interactColor = accentTheme === 'terracotta' ? (isLight ? '#B85030' : '#E07A59') : accentTheme === 'ink' ? (isLight ? '#0F172A' : '#E2E8F0') : (isLight ? '#0B7285' : '#1098AD')
    let warnColor = '#e39e36'
    let errColor = '#f87171'
    const syncRootColors = () => {
      const root = document.documentElement
      if ((root.dataset.mode && root.dataset.mode !== resolvedTheme) || (root.dataset.accent && root.dataset.accent !== accentTheme)) return
      const rootStyle = getComputedStyle(root)
      interactColor = rootStyle.getPropertyValue('--cds-interact').trim() || interactColor
      warnColor = rootStyle.getPropertyValue('--cds-warning').trim() || warnColor
      errColor = rootStyle.getPropertyValue('--cds-error').trim() || errColor
    }
    syncRootColors()

    let rafId = 0
    let syncedAfterMount = false

    const renderParticles = (nowMs: number) => {
      if (!syncedAfterMount) {
        syncedAfterMount = true
        syncRootColors()
      }
      if (!document.hidden) {
        const el = scrollElRef.current
        const scrollLeft = el ? el.scrollLeft : 0
        const scrollTop = el ? el.scrollTop : 0
        const z = zoomRef.current || 1
        const invSqrtZ = 1 / Math.sqrt(Math.max(0.4, z))
        const nowSec = nowMs / 1000

        ctx.save()
        ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
        ctx.clearRect(0, 0, viewportSize.w, viewportSize.h)
        ctx.translate(-scrollLeft, -scrollTop)
        ctx.scale(z, z)

        const viewMinX = scrollLeft / z - 24
        const viewMaxX = (scrollLeft + viewportSize.w) / z + 24
        const viewMinY = scrollTop / z - 24
        const viewMaxY = (scrollTop + viewportSize.h) / z + 24

        for (let i = 0; i < flowingPaths.length; i++) {
          const p = flowingPaths[i]
          const c = p.curve
          if (c.maxX < viewMinX || c.minX > viewMaxX || c.maxY < viewMinY || c.minY > viewMaxY) {
            continue
          }

          const color =
            p.edge.status === 'critical'
              ? errColor
              : p.edge.status === 'warning'
                ? warnColor
                : interactColor
          const durationSec = Math.max(0.85, c.approxLen / Math.max(36, p.flow.speedPxPerSec))

          for (let k = 0; k < p.flow.particleCount; k++) {
            const t = (nowSec / durationSec + p.phaseSeed + k / p.flow.particleCount) % 1
            if (t < 0.04 || t > 0.95) continue

            const pt = evalCanvasCurvePoint(c, t)
            if (isPointOccluded(pt.x, pt.y, cardBoxBuckets)) continue

            const edgeFade =
              t < 0.12 ? (t - 0.04) / 0.08 : t > 0.87 ? (0.95 - t) / 0.08 : 1

            ctx.beginPath()
            ctx.arc(pt.x, pt.y, 4.2 * invSqrtZ, 0, Math.PI * 2)
            ctx.fillStyle = color
            ctx.globalAlpha = 0.24 * edgeFade
            ctx.fill()

            ctx.beginPath()
            ctx.arc(pt.x, pt.y, 2.1 * invSqrtZ, 0, Math.PI * 2)
            ctx.fillStyle = color
            ctx.globalAlpha = 0.92 * edgeFade
            ctx.fill()
          }
        }

        ctx.restore()
      }
      rafId = window.requestAnimationFrame(renderParticles)
    }

    rafId = window.requestAnimationFrame(renderParticles)
    return () => {
      window.cancelAnimationFrame(rafId)
    }
  }, [flowingPaths, cardBoxBuckets, viewportSize.w, viewportSize.h, resolvedTheme, accentTheme])

  if (nodes.length === 0) {
    return (
      <div style={{ padding: '48px 24px' }}>
        <EmptyState variant="workload"
          title="当前筛选条件下暂无服务拓扑节点"
          hint="可尝试切换至「全量基础设施」分类、清空关键字或取消「仅看异常」过滤。"
        />
      </div>
    )
  }

  const columnsNaturalWidth =
    layout.columns.length > 0
      ? layout.columns.length * 244 + (layout.columns.length - 1) * 88
      : 0
  const isolatedMaxWidth = Math.max((viewportSize.w || 960) - 56, columnsNaturalWidth)

  return (
    <div
      style={{
        position: 'relative',
        width: '100%',
        height: '100%',
        overflow: 'hidden',
        background: 'var(--cds-surface-1)',
      }}
    >
      <div
        ref={setScrollEl}
        style={{
          width: '100%',
          height: '100%',
          overflow: 'auto',
        }}
        onClick={(e) => {
          const target = e.target as HTMLElement | null
          if (
            selectedNodeId &&
            !target?.closest('[data-map-node-card], [data-map-controls]')
          ) {
            onSelectNode('')
          }
        }}
      >
        <div
          style={{
            position: 'relative',
            width: naturalSize.width > 0 ? Math.ceil(naturalSize.width * zoom) : '100%',
            height: naturalSize.height > 0 ? Math.ceil(naturalSize.height * zoom) : '100%',
            overflow: 'hidden',
          }}
        >
          <div
            ref={stageRef}
            style={{
              position: naturalSize.width > 0 ? 'absolute' : 'relative',
              top: 0,
              left: 0,
              display: 'inline-flex',
              flexDirection: 'column',
              minWidth: viewportSize.w > 0 ? viewportSize.w : '100%',
              minHeight: viewportSize.h > 0 ? viewportSize.h : '100%',
              padding: '22px 28px 28px',
              gap: 28,
              transform: zoom === 1 ? undefined : `scale(${zoom})`,
              transformOrigin: '0 0',
            }}
          >
            {/* 单张静态无交互 SVG 连线层（100% 跟随 stage 尺寸，避免写死像素宽高锁死 scrollWidth/scrollHeight） */}
            {naturalSize.width > 0 && naturalSize.height > 0 && (
              <svg
                aria-hidden="true"
                style={{
                  position: 'absolute',
                  inset: 0,
                  width: '100%',
                  height: '100%',
                  overflow: 'visible',
                  pointerEvents: 'none',
                  zIndex: 1,
                }}
              >
                <defs>
                  {MAP_ARROW_DEFS.map((m) => (
                    <marker
                      key={m.id}
                      id={m.id}
                      viewBox="0 0 8 8"
                      refX="7"
                      refY="4"
                      markerWidth="6"
                      markerHeight="6"
                      orient="auto-start-reverse"
                    >
                      <path d="M 0 1.2 L 7 4 L 0 6.8 z" fill={m.fill} />
                    </marker>
                  ))}
                </defs>

                {svgPaths.map((p) => {
                  const isActive = hasFocus && blast.activeEdgeIds.has(p.edge.id)
                  const isErr = p.edge.status === 'critical'
                  const isWarn = p.edge.status === 'warning'

                  let stroke = 'var(--cds-border-strong)'
                  let marker = 'url(#cds-map-arrow-muted)'
                  if (isErr) {
                    stroke = 'var(--cds-error)'
                    marker = 'url(#cds-map-arrow-err)'
                  } else if (isWarn) {
                    stroke = 'var(--cds-warning)'
                    marker = 'url(#cds-map-arrow-warn)'
                  } else if (isActive) {
                    stroke = 'var(--cds-interact)'
                    marker = 'url(#cds-map-arrow-interact)'
                  }

                  const opacity = hasFocus
                    ? isActive
                      ? 0.95
                      : 0.12
                    : isErr || isWarn
                      ? 0.85
                      : p.flow.flowing
                        ? 0.56
                        : 0.36
                  const strokeWidth = isActive ? 2 : isErr || isWarn ? 1.75 : 1.25

                  return (
                    <path
                      key={p.edge.id}
                      d={p.d}
                      fill="none"
                      stroke={stroke}
                      strokeWidth={strokeWidth}
                      strokeOpacity={opacity}
                      strokeDasharray={p.isBackEdge ? '4 4' : undefined}
                      markerEnd={marker}
                    />
                  )
                })}
              </svg>
            )}

            {/* 悬停/选中时按需浮现的边指标胶囊层 */}
            {activeBadgePaths.map((p) => {
              const isAlert = p.edge.status === 'critical' || p.edge.status === 'warning'
              return (
                <div
                  key={`pill-${p.edge.id}`}
                  className="tabular-nums"
                  style={{
                    position: 'absolute',
                    left: p.labelX,
                    top: p.labelY,
                    transform: 'translate(-50%, -50%)',
                    zIndex: 4,
                    pointerEvents: 'none',
                    padding: '2px 7px',
                    borderRadius: 999,
                    background: 'var(--cds-surface-3)',
                    boxShadow: 'var(--cds-panel-shadow)',
                    fontSize: 11,
                    fontFamily: 'var(--font-anthropic-mono)',
                    color: isAlert ? corootStatusColor(p.edge.status) : 'var(--cds-text-primary)',
                    fontWeight: isAlert ? 600 : 500,
                    whiteSpace: 'nowrap',
                  }}
                >
                  {formatEdgePillText(p.edge)}
                </div>
              )
            })}

            {/* 主拓扑分列矩阵 */}
            {layout.columns.length > 0 && (
              <div
                style={{
                  position: 'relative',
                  zIndex: 2,
                  display: 'flex',
                  alignItems: 'flex-start',
                  gap: 88,
                }}
              >
                {layout.columns.map((col) => (
                  <div
                    key={col.index}
                    style={{
                      width: 244,
                      flexShrink: 0,
                      display: 'flex',
                      flexDirection: 'column',
                      gap: 10,
                    }}
                  >
                    <div
                      style={{
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'space-between',
                        paddingInline: 4,
                        marginBottom: 2,
                      }}
                    >
                      <span
                        style={{
                          fontSize: 11,
                          fontWeight: 600,
                          color: 'var(--cds-text-tertiary)',
                          letterSpacing: '0.02em',
                        }}
                      >
                        {col.title}
                      </span>
                      <Mono style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>
                        {col.nodes.length}
                      </Mono>
                    </div>

                    {col.nodes.map((node) => {
                      const isSelected = node.id === selectedNodeId
                      const isActive = !hasFocus || blast.activeNodeIds.has(node.id)
                      const isAlert = node.status === 'critical' || node.status === 'warning'
                      const rpsText =
                        node.inboundRps !== undefined && node.inboundRps > 0
                          ? formatRps(node.inboundRps)
                          : node.desiredReplicas && node.desiredReplicas > 0
                            ? `${node.readyInstances ?? 0}/${node.desiredReplicas}`
                            : ''
                      const subtitleTooltip = node.primaryEndpoint
                        ? `${node.namespace || '集群级'} · ${node.kind} · ${node.primaryEndpoint}`
                        : `${node.namespace || '集群级'} · ${node.kind}`

                      return (
                        <button
                          key={node.id}
                          ref={bindNodeEl(node.id)}
                          type="button"
                          data-map-node-card="true"
                          onMouseEnter={() => setHoveredNodeId(node.id)}
                          onMouseLeave={() => setHoveredNodeId('')}
                          onClick={() => onSelectNode(isSelected ? '' : node.id)}
                          onDoubleClick={() => onDoubleClickNode?.(node.id)}
                          style={{
                            width: '100%',
                            minHeight: 48,
                            padding: '8px 11px',
                            borderRadius: 'var(--cds-radius, 8px)',
                            border: 'none',
                            background: isSelected || node.id === egoCenterId
                              ? 'var(--cds-surface-3)'
                              : 'var(--cds-surface-2)',
                            boxShadow: isSelected
                              ? 'inset 0 0 0 1.5px var(--cds-interact), var(--cds-panel-shadow)'
                              : node.id === egoCenterId
                                ? 'inset 0 0 0 1.5px var(--cds-interact), var(--cds-panel-shadow)'
                                : isAlert
                                  ? `inset 3px 0 0 0 ${corootStatusColor(node.status)}, var(--cds-panel-shadow)`
                                  : 'var(--cds-panel-shadow)',
                            opacity: isActive ? 1 : 0.18,
                            cursor: 'pointer',
                            textAlign: 'left',
                            display: 'flex',
                            alignItems: 'center',
                            justifyContent: 'space-between',
                            gap: 8,
                            transition: 'opacity 140ms ease, background-color 120ms ease',
                          }}
                        >
                          <div className="flex min-w-0 flex-1 items-center gap-2">
                            <TechIconBadge
                              name={node.name}
                              icon={node.icon}
                              techName={node.tech_name}
                              runtimeKind={node.runtime_kind}
                              kind={node.kind}
                              external={node.external}
                              size={24}
                            />
                            <div style={{ minWidth: 0, flex: 1 }}>
                              <div className="flex min-w-0 items-center gap-[5px]">
                                <Dot kind={corootStatusDotKind(node.status)} />
                                <span
                                  title={node.name}
                                  style={{
                                    fontSize: 12,
                                    fontWeight: isSelected ? 600 : 500,
                                    color: 'var(--cds-text-primary)',
                                    overflow: 'hidden',
                                    textOverflow: 'ellipsis',
                                    whiteSpace: 'nowrap',
                                  }}
                                >
                                  {node.name}
                                </span>
                              </div>
                              <div
                                title={subtitleTooltip}
                                style={{
                                  fontSize: 11,
                                  color: 'var(--cds-text-tertiary)',
                                  overflow: 'hidden',
                                  textOverflow: 'ellipsis',
                                  whiteSpace: 'nowrap',
                                }}
                              >
                                {renderCardSubtitle(node)}
                              </div>
                            </div>
                          </div>

                          {rpsText && (
                            <Mono
                              style={{
                                fontSize: 11,
                                color: isAlert
                                  ? corootStatusColor(node.status)
                                  : 'var(--cds-text-tertiary)',
                                fontWeight: isAlert ? 600 : 400,
                                flexShrink: 0,
                              }}
                            >
                              {rpsText}
                            </Mono>
                          )}
                        </button>
                      )
                    })}
                  </div>
                ))}
              </div>
            )}

            {/* 无活跃连接边的独立工作负载归组条 */}
            {layout.isolatedNodes.length > 0 && (
              <div
                style={{
                  position: 'relative',
                  zIndex: 2,
                  width: isolatedMaxWidth,
                  paddingTop: layout.columns.length > 0 ? 14 : 0,
                  borderTop:
                    layout.columns.length > 0
                      ? 'var(--cds-ring-hairline, 1px) solid var(--cds-border-subtle)'
                      : undefined,
                }}
              >
                <div className="mb-2.5 flex items-center gap-2">
                  <span style={{ fontSize: 11, fontWeight: 600, color: 'var(--cds-text-tertiary)' }}>
                    当前窗口未观测到网络调用边的独立服务
                  </span>
                  <Badge size="sm">{layout.isolatedNodes.length}</Badge>
                </div>
                <div
                  style={{
                    display: 'grid',
                    gridTemplateColumns: 'repeat(auto-fill, minmax(210px, 1fr))',
                    gap: 8,
                  }}
                >
                  {layout.isolatedNodes.map((node) => {
                    const isSelected = node.id === selectedNodeId
                    return (
                      <button
                        key={node.id}
                        type="button"
                        data-map-node-card="true"
                        onClick={() => onSelectNode(isSelected ? '' : node.id)}
                        onDoubleClick={() => onDoubleClickNode?.(node.id)}
                        style={{
                          padding: '7px 10px',
                          borderRadius: 'var(--cds-radius, 8px)',
                          border: 'none',
                          background: isSelected ? 'var(--cds-surface-3)' : 'var(--cds-surface-2)',
                          boxShadow: isSelected
                            ? 'inset 0 0 0 1.5px var(--cds-interact), var(--cds-panel-shadow)'
                            : 'var(--cds-panel-shadow)',
                          opacity: hasFocus && !isSelected ? 0.25 : 1,
                          cursor: 'pointer',
                          textAlign: 'left',
                          display: 'flex',
                          alignItems: 'center',
                          gap: 8,
                        }}
                      >
                        <TechIconBadge
                          name={node.name}
                          icon={node.icon}
                          techName={node.tech_name}
                          runtimeKind={node.runtime_kind}
                          kind={node.kind}
                          external={node.external}
                          size={20}
                        />
                        <div style={{ minWidth: 0, flex: 1 }}>
                          <div className="flex items-center gap-[5px]">
                            <Dot kind={corootStatusDotKind(node.status)} />
                            <span
                              style={{
                                fontSize: 12,
                                fontWeight: 500,
                                color: 'var(--cds-text-primary)',
                                overflow: 'hidden',
                                textOverflow: 'ellipsis',
                                whiteSpace: 'nowrap',
                              }}
                            >
                              {node.name}
                            </span>
                          </div>
                          <div
                            style={{
                              fontSize: 11,
                              color: 'var(--cds-text-tertiary)',
                              overflow: 'hidden',
                              textOverflow: 'ellipsis',
                              whiteSpace: 'nowrap',
                            }}
                          >
                            {renderCardSubtitle(node)}
                          </div>
                        </div>
                      </button>
                    )
                  })}
                </div>
              </div>
            )}
          </div>
        </div>
      </div>

      {/* 视口级活跃流量粒子覆盖层（严格对齐 scrollEl clientWidth/clientHeight，消除滚动条拉伸偏移） */}
      <canvas
        ref={particleCanvasRef}
        aria-hidden="true"
        style={{
          position: 'absolute',
          top: 0,
          left: 0,
          width: viewportSize.w > 0 ? viewportSize.w : '100%',
          height: viewportSize.h > 0 ? viewportSize.h : '100%',
          pointerEvents: 'none',
          zIndex: 3,
        }}
      />

      {/* 右下角统一悬浮缩放控制条 */}
      <MapZoomControls
        scale={zoom}
        minScale={MIN_ZOOM}
        maxScale={MAX_ZOOM}
        onZoomIn={() => zoomToTarget(zoom * 1.2)}
        onZoomOut={() => zoomToTarget(zoom / 1.2)}
        onResetZoom={() => zoomToTarget(1)}
        onFitView={handleFitView}
      />
    </div>
  )
}
