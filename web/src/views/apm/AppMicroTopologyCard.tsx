import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { ArrowRight, ChevronDown, ChevronUp, List, Search } from 'lucide-react'
import type {
  CorootAppInstance,
  CorootMapEdge,
  CorootMapNode,
} from '../../api/coroot'
import { Card, CardTitle, CdsButton, Dot, EmptyState, Mono } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Input } from '../../components/ui/input'
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { formatBytes } from '../../lib/format'
import { formatDurationMs, formatRps, sliceMicroTopologyPeers, sortMicroTopologyPeers } from './apmModel'
import type { ApmTimePreset } from './apmModel'
import { corootStatusColor, corootStatusDotKind } from './apmStatus'
import { TechIconBadge } from './TechIconBadge'

interface ConnectorLine {
  id: string
  peerId: string
  d: string
  status: CorootMapEdge['status']
}

function formatEdgeMetricSummary(edge: CorootMapEdge): string {
  const parts: string[] = []
  if (edge.rps !== undefined && edge.rps > 0) parts.push(formatRps(edge.rps))
  if (edge.latencyMs !== undefined && edge.latencyMs > 0) parts.push(formatDurationMs(edge.latencyMs))
  if (edge.errorRatePct !== undefined && edge.errorRatePct > 0) {
    parts.push(`错误 ${edge.errorRatePct.toFixed(1)}%`)
  }
  if (parts.length === 0 && edge.statsLabel) parts.push(edge.statsLabel)
  return parts.join(' · ') || '活跃连接'
}

export function AppMicroTopologyCard({
  appId,
  application,
  instances,
  upstreams,
  downstreams,
  timePreset,
  onSelectPeer,
}: {
  appId: string
  application: CorootMapNode
  instances: CorootAppInstance[]
  upstreams: Array<{ node: CorootMapNode; edge: CorootMapEdge }>
  downstreams: Array<{ node: CorootMapNode; edge: CorootMapEdge }>
  timePreset: ApmTimePreset
  onSelectPeer: (peerId: string) => void
}) {
  const navigate = useNavigate()
  const stageRef = useRef<HTMLDivElement | null>(null)
  const leftColRef = useRef<HTMLDivElement | null>(null)
  const centerCardRef = useRef<HTMLDivElement | null>(null)
  const rightColRef = useRef<HTMLDivElement | null>(null)
  const upstreamRefs = useRef<Map<string, HTMLDivElement>>(new Map())
  const downstreamRefs = useRef<Map<string, HTMLDivElement>>(new Map())

  const [prevAppId, setPrevAppId] = useState(appId)
  const [hoveredPeerId, setHoveredPeerId] = useState<string | null>(null)
  const [expandAllInstances, setExpandAllInstances] = useState(false)
  const [expandUpstreams, setExpandUpstreams] = useState(false)
  const [expandDownstreams, setExpandDownstreams] = useState(false)
  const [drawerSide, setDrawerSide] = useState<'upstream' | 'downstream' | null>(null)
  const [drawerQuery, setDrawerQuery] = useState('')
  const [connectors, setConnectors] = useState<ConnectorLine[]>([])

  if (prevAppId !== appId) {
    setPrevAppId(appId)
    setHoveredPeerId(null)
    setExpandAllInstances(false)
    setExpandUpstreams(false)
    setExpandDownstreams(false)
    setDrawerSide(null)
    setDrawerQuery('')
  }

  const sortedUpstreams = useMemo(() => sortMicroTopologyPeers(upstreams), [upstreams])
  const sortedDownstreams = useMemo(() => sortMicroTopologyPeers(downstreams), [downstreams])

  const upstreamSlice = useMemo(
    () => sliceMicroTopologyPeers(sortedUpstreams, expandUpstreams),
    [sortedUpstreams, expandUpstreams],
  )
  const downstreamSlice = useMemo(
    () => sliceMicroTopologyPeers(sortedDownstreams, expandDownstreams),
    [sortedDownstreams, expandDownstreams],
  )
  const visibleUpstreams = upstreamSlice.visibleItems
  const visibleDownstreams = downstreamSlice.visibleItems
  const visibleInstances = useMemo(
    () => (expandAllInstances ? instances : instances.slice(0, 6)),
    [instances, expandAllInstances],
  )

  const recomputeLines = useCallback(() => {
    const stageEl = stageRef.current
    const centerEl = centerCardRef.current
    if (!stageEl || !centerEl) {
      setConnectors([])
      return
    }
    const stageRect = stageEl.getBoundingClientRect()
    const centerRect = centerEl.getBoundingClientRect()
    if (stageRect.width < 560) {
      setConnectors([])
      return
    }

    const cLeftX = centerRect.left - stageRect.left
    const cRightX = centerRect.right - stageRect.left
    const cMidY = centerRect.top - stageRect.top + centerRect.height / 2

    const nextLines: ConnectorLine[] = []

    for (const { node, edge } of visibleUpstreams) {
      const el = upstreamRefs.current.get(node.id)
      if (!el) continue
      const r = el.getBoundingClientRect()
      if (r.right > centerRect.left - 8) continue
      const x1 = r.right - stageRect.left
      const y1 = r.top - stageRect.top + r.height / 2
      const x2 = cLeftX
      const y2 = cMidY
      const dx = Math.max(24, (x2 - x1) * 0.5)
      nextLines.push({
        id: `up:${edge.id}`,
        peerId: node.id,
        d: `M ${x1.toFixed(1)} ${y1.toFixed(1)} C ${(x1 + dx).toFixed(1)} ${y1.toFixed(1)}, ${(x2 - dx).toFixed(1)} ${y2.toFixed(1)}, ${x2.toFixed(1)} ${y2.toFixed(1)}`,
        status: edge.status,
      })
    }

    for (const { node, edge } of visibleDownstreams) {
      const el = downstreamRefs.current.get(node.id)
      if (!el) continue
      const r = el.getBoundingClientRect()
      if (r.left < centerRect.right + 8) continue
      const x1 = cRightX
      const y1 = cMidY
      const x2 = r.left - stageRect.left
      const y2 = r.top - stageRect.top + r.height / 2
      const dx = Math.max(24, (x2 - x1) * 0.5)
      nextLines.push({
        id: `down:${edge.id}`,
        peerId: node.id,
        d: `M ${x1.toFixed(1)} ${y1.toFixed(1)} C ${(x1 + dx).toFixed(1)} ${y1.toFixed(1)}, ${(x2 - dx).toFixed(1)} ${y2.toFixed(1)}, ${x2.toFixed(1)} ${y2.toFixed(1)}`,
        status: edge.status,
      })
    }

    setConnectors(nextLines)
  }, [visibleUpstreams, visibleDownstreams])

  useEffect(() => {
    const stageEl = stageRef.current
    if (!stageEl) return
    let raf = requestAnimationFrame(recomputeLines)
    const ro = new ResizeObserver(() => {
      cancelAnimationFrame(raf)
      raf = requestAnimationFrame(recomputeLines)
    })
    ro.observe(stageEl)
    if (leftColRef.current) ro.observe(leftColRef.current)
    if (centerCardRef.current) ro.observe(centerCardRef.current)
    if (rightColRef.current) ro.observe(rightColRef.current)
    return () => {
      cancelAnimationFrame(raf)
      ro.disconnect()
    }
  }, [
    recomputeLines,
    expandAllInstances,
    instances.length,
    upstreamSlice.isExpanded,
    downstreamSlice.isExpanded,
  ])

  const setUpstreamRef = useCallback(
    (id: string) => (el: HTMLDivElement | null) => {
      if (el) upstreamRefs.current.set(id, el)
      else upstreamRefs.current.delete(id)
    },
    [],
  )

  const setDownstreamRef = useCallback(
    (id: string) => (el: HTMLDivElement | null) => {
      if (el) downstreamRefs.current.set(id, el)
      else downstreamRefs.current.delete(id)
    },
    [],
  )

  return (
    <Card style={{ marginBottom: 14 }}>
      <CardTitle
        extra={
          <CdsButton
            variant="ghost"
            size="xs"
            onClick={() =>
              navigate(
                `/apm/service-map?focus=${encodeURIComponent(appId)}&from=${encodeURIComponent(timePreset)}`,
              )
            }
            style={{ color: 'var(--cds-interact-text)' }}
          >
            在服务地图中展开全链路 <ArrowRight size="1em" aria-hidden="true" />
          </CdsButton>
        }
      >
        应用依赖微拓扑与实例矩阵（上游 {upstreams.length} · 实例 {instances.length} · 下游 {downstreams.length}）
      </CardTitle>

      <div
        ref={stageRef}
        style={{
          position: 'relative',
          display: 'grid',
          gridTemplateColumns: 'minmax(210px, 1fr) minmax(280px, 1.35fr) minmax(210px, 1fr)',
          gap: 36,
          alignItems: 'center',
        }}
      >
        {/* 单张静态 SVG 贝塞尔连线层（零驻留动画，悬停对端高亮路径） */}
        {connectors.length > 0 && (
          <svg
            aria-hidden="true"
            style={{
              position: 'absolute',
              inset: 0,
              width: '100%',
              height: '100%',
              pointerEvents: 'none',
              overflow: 'visible',
              zIndex: 0,
            }}
          >
            {connectors.map((line) => {
              const isHovered = hoveredPeerId === line.peerId
              const dimmed = hoveredPeerId !== null && !isHovered
              const isErr = line.status === 'critical'
              const isWarn = line.status === 'warning'
              const stroke = isErr
                ? 'var(--cds-error)'
                : isWarn
                  ? 'var(--cds-warning)'
                  : isHovered
                    ? 'var(--cds-interact)'
                    : 'var(--cds-border-strong)'
              return (
                <path
                  key={line.id}
                  d={line.d}
                  fill="none"
                  stroke={stroke}
                  strokeWidth={isHovered || isErr ? 2 : 1.25}
                  strokeOpacity={dimmed ? 0.2 : isHovered || isErr ? 0.95 : 0.6}
                />
              )
            })}
          </svg>
        )}

        {/* 左列：上游调用方 Clients */}
        <div
          ref={leftColRef}
          style={{ position: 'relative', zIndex: 1, display: 'flex', flexDirection: 'column', gap: 6 }}
        >
          <div style={{ fontSize: 11, fontWeight: 600, color: 'var(--cds-text-muted)', marginBottom: 2 }}>
            上游调用方 (Clients · {upstreams.length})
          </div>
          {visibleUpstreams.length === 0 ? (
            <div
              style={{
                padding: '12px 10px',
                borderRadius: 'var(--cds-radius)',
                background: 'var(--cds-surface-3)',
                fontSize: 12,
                color: 'var(--cds-text-tertiary)',
              }}
            >
              无集群内上游调用方（外部流量入口或定时任务）
            </div>
          ) : (
            visibleUpstreams.map(({ node, edge }) => (
              <PeerTopoNodeCard
                key={edge.id}
                refSetter={setUpstreamRef(node.id)}
                node={node}
                edge={edge}
                hovered={hoveredPeerId === node.id}
                onHover={setHoveredPeerId}
                onSelect={onSelectPeer}
              />
            ))
          )}
          <ExtraPeersFooter
            totalCount={sortedUpstreams.length}
            extraCount={upstreamSlice.extraCount}
            canExpandInline={upstreamSlice.canExpandInline}
            isExpanded={upstreamSlice.isExpanded}
            peerLabel="上游调用方"
            onToggle={() => setExpandUpstreams((v) => !v)}
            onOpenDrawer={() => {
              setDrawerQuery('')
              setDrawerSide('upstream')
            }}
          />
        </div>

        {/* 中列：当前应用中心卡 + 可展开实例状态矩阵 */}
        <div
          ref={centerCardRef}
          style={{
            position: 'relative',
            zIndex: 1,
            padding: 12,
            borderRadius: 'var(--cds-radius)',
            background: 'var(--cds-surface-2)',
            border: 'none',
            boxShadow: 'inset 0 0 0 1.5px var(--cds-interact)',
            display: 'flex',
            flexDirection: 'column',
            gap: 10,
          }}
        >
          <div className="flex items-center justify-between gap-2.5">
            <div className="flex min-w-0 items-center gap-2">
              <TechIconBadge
                icon={application.icon}
                techName={application.tech_name}
                runtimeKind={application.runtime_kind}
                name={application.name}
                kind={application.kind}
                external={application.external}
                size={28}
              />
              <div style={{ minWidth: 0 }}>
                <div className="flex items-center gap-1.5">
                  <Dot kind={corootStatusDotKind(application.status)} />
                  <Mono
                    style={{
                      fontSize: 13,
                      fontWeight: 600,
                      color: 'var(--cds-text-primary)',
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                      whiteSpace: 'nowrap',
                    }}
                  >
                    {application.name}
                  </Mono>
                </div>
                <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                  {application.namespace || '集群级'} · {application.kind}
                  {application.primaryEndpoint ? (
                    <>
                      {' · '}
                      <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>
                        {application.primaryEndpoint}
                      </Mono>
                    </>
                  ) : null}
                </div>
              </div>
            </div>
            <div style={{ textAlign: 'right', flexShrink: 0 }}>
              {application.inboundRps !== undefined && application.inboundRps > 0 && (
                <Mono style={{ fontSize: 12, fontWeight: 600, display: 'block' }}>
                  {formatRps(application.inboundRps)}
                </Mono>
              )}
              {application.p95LatencyMs !== undefined && application.p95LatencyMs > 0 && (
                <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>
                  P95 {formatDurationMs(application.p95LatencyMs)}
                </Mono>
              )}
            </div>
          </div>

          {/* 实例状态矩阵 */}
          <div
            style={{
              borderTop: '1px solid var(--cds-border)',
              paddingTop: 8,
              display: 'flex',
              flexDirection: 'column',
              gap: 5,
            }}
          >
            <div className="flex items-center justify-between">
              <span className="tabular-nums" style={{ fontSize: 11, fontWeight: 600, color: 'var(--cds-text-secondary)' }}>
                运行实例矩阵 ({instances.length})
              </span>
              {instances.length > 6 && (
                <CdsButton
                  variant="ghost"
                  size="xxs"
                  icon={expandAllInstances ? <ChevronUp size="1em" aria-hidden="true" /> : <ChevronDown size="1em" aria-hidden="true" />}
                  onClick={() => setExpandAllInstances((v) => !v)}
                  style={{ color: 'var(--cds-interact-text)' }}
                >
                  {expandAllInstances ? '收起' : `展开全部 ${instances.length} 个`}
                </CdsButton>
              )}
            </div>

            {visibleInstances.length === 0 ? (
              <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                暂无活跃 Pod / 宿主机进程实例
              </div>
            ) : (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
                {visibleInstances.map((inst) => {
                  const instName = inst.podName || inst.name || inst.id
                  const isOom = (inst.oomKills ?? 0) > 0
                  const isUnready = inst.ready === false || inst.status === 'critical'
                  const dotKind = isOom || isUnready
                    ? 'error'
                    : (inst.restarts ?? 0) > 0 || inst.status === 'warning'
                      ? 'warning'
                      : 'ready'

                  return (
                    <div
                      key={inst.id}
                      onClick={() => inst.kubeaRef?.route && navigate(inst.kubeaRef.route)}
                      style={{
                        padding: '5px 8px',
                        borderRadius: 6,
                        background: 'var(--cds-surface-3)',
                        cursor: inst.kubeaRef?.route ? 'pointer' : undefined,
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'space-between',
                        gap: 8,
                      }}
                    >
                      <div className="flex min-w-0 flex-1 items-center gap-1.5">
                        <Dot kind={dotKind} />
                        <Mono
                          style={{
                            fontSize: 11,
                            color: inst.kubeaRef?.route ? 'var(--cds-interact)' : 'var(--cds-text-primary)',
                            overflow: 'hidden',
                            textOverflow: 'ellipsis',
                            whiteSpace: 'nowrap',
                          }}
                          title={`${instName}${inst.podIp ? ` · ${inst.podIp}` : ''}${inst.nodeName ? ` (${inst.nodeName})` : ''}`}
                        >
                          {instName}
                        </Mono>
                        {inst.podIp && (
                          <Mono
                            style={{
                              fontSize: 11,
                              color: 'var(--cds-text-tertiary)',
                              flexShrink: 0,
                            }}
                          >
                            {inst.podIp}
                          </Mono>
                        )}
                      </div>

                      <div className="flex shrink-0 items-center gap-1.5">
                        {inst.cpuUsageCores !== undefined && inst.cpuUsageCores > 0 && (
                          <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>
                            {(inst.cpuUsageCores * 1000).toFixed(0)}m
                          </Mono>
                        )}
                        {inst.memRssBytes !== undefined && inst.memRssBytes > 0 && (
                          <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>
                            {formatBytes(inst.memRssBytes)}
                          </Mono>
                        )}
                        {(inst.restarts ?? 0) > 0 && (
                          <span
                            className="tabular-nums"
                            style={{
                              fontSize: 11,
                              color: 'var(--cds-warning)',
                              fontWeight: 600,
                            }}
                          >
                            R:{inst.restarts}
                          </span>
                        )}
                        {isOom && (
                          <Badge size="sm" tone="error">
                            OOM×{inst.oomKills}
                          </Badge>
                        )}
                      </div>
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        </div>

        {/* 右列：下游依赖 Dependencies */}
        <div
          ref={rightColRef}
          style={{ position: 'relative', zIndex: 1, display: 'flex', flexDirection: 'column', gap: 6 }}
        >
          <div style={{ fontSize: 11, fontWeight: 600, color: 'var(--cds-text-muted)', marginBottom: 2 }}>
            下游依赖与存储 (Dependencies · {downstreams.length})
          </div>
          {visibleDownstreams.length === 0 ? (
            <div
              style={{
                padding: '12px 10px',
                borderRadius: 'var(--cds-radius)',
                background: 'var(--cds-surface-3)',
                fontSize: 12,
                color: 'var(--cds-text-tertiary)',
              }}
            >
              无活跃下游网络依赖调用
            </div>
          ) : (
            visibleDownstreams.map(({ node, edge }) => (
              <PeerTopoNodeCard
                key={edge.id}
                refSetter={setDownstreamRef(node.id)}
                node={node}
                edge={edge}
                hovered={hoveredPeerId === node.id}
                onHover={setHoveredPeerId}
                onSelect={onSelectPeer}
              />
            ))
          )}
          <ExtraPeersFooter
            totalCount={sortedDownstreams.length}
            extraCount={downstreamSlice.extraCount}
            canExpandInline={downstreamSlice.canExpandInline}
            isExpanded={downstreamSlice.isExpanded}
            peerLabel="下游依赖"
            onToggle={() => setExpandDownstreams((v) => !v)}
            onOpenDrawer={() => {
              setDrawerQuery('')
              setDrawerSide('downstream')
            }}
          />
        </div>
      </div>

      <PeersFullDrawer
        open={drawerSide !== null}
        title={
          drawerSide === 'upstream'
            ? `全部上游调用方 (${sortedUpstreams.length})`
            : `全部下游依赖 (${sortedDownstreams.length})`
        }
        peers={drawerSide === 'upstream' ? sortedUpstreams : sortedDownstreams}
        query={drawerQuery}
        onQueryChange={setDrawerQuery}
        onClose={() => setDrawerSide(null)}
        onSelectPeer={(peerId) => {
          setDrawerSide(null)
          onSelectPeer(peerId)
        }}
      />
    </Card>
  )
}

function PeersFullDrawer({
  open,
  title,
  peers,
  query,
  onQueryChange,
  onClose,
  onSelectPeer,
}: {
  open: boolean
  title: string
  peers: Array<{ node: CorootMapNode; edge: CorootMapEdge }>
  query: string
  onQueryChange: (val: string) => void
  onClose: () => void
  onSelectPeer: (peerId: string) => void
}) {
  const filteredPeers = useMemo(() => {
    const kw = query.trim().toLowerCase()
    if (!kw) return peers
    return peers.filter(
      ({ node }) =>
        node.name.toLowerCase().includes(kw) ||
        node.namespace.toLowerCase().includes(kw) ||
        (node.primaryEndpoint ?? '').toLowerCase().includes(kw) ||
        (node.tech_name ?? '').toLowerCase().includes(kw),
    )
  }, [peers, query])

  return (
    <Sheet open={open} onOpenChange={(next) => !next && onClose()}>
      <SheetContent width={378}>
        <SheetHeader>
          <SheetTitle>{title}</SheetTitle>
        </SheetHeader>
        <Input
          aria-label="过滤上下游节点"
          allowClear
          prefix={<Search size={14} aria-hidden="true" />}
          placeholder="按名称、命名空间、端点或技术栈过滤…"
          value={query}
          onValueChange={onQueryChange}
          onClear={() => onQueryChange('')}
        />
        {filteredPeers.length === 0 ? (
          <EmptyState variant="search" title="未匹配到相关节点" />
        ) : (
          <SheetBody className="flex flex-col gap-1.5">
            {filteredPeers.map(({ node, edge }) => (
              <PeerTopoNodeCard
                key={edge.id}
                node={node}
                edge={edge}
                hovered={false}
                onHover={() => {}}
                onSelect={onSelectPeer}
              />
            ))}
          </SheetBody>
        )}
      </SheetContent>
    </Sheet>
  )
}

function ExtraPeersFooter({
  totalCount,
  extraCount,
  canExpandInline,
  isExpanded,
  peerLabel,
  onToggle,
  onOpenDrawer,
}: {
  totalCount: number
  extraCount: number
  canExpandInline: boolean
  isExpanded: boolean
  peerLabel: string
  onToggle: () => void
  onOpenDrawer: () => void
}) {
  const [hovered, setHovered] = useState(false)
  if (extraCount <= 0) return null

  const handleClick = canExpandInline ? onToggle : onOpenDrawer
  const labelText = canExpandInline
    ? isExpanded
      ? `收起其余 ${extraCount} 个${peerLabel}`
      : `另有 +${extraCount} 个${peerLabel} · 点击展开`
    : `查看全部 ${totalCount} 个${peerLabel} (+${extraCount})`

  return (
    <button
      type="button"
      onClick={handleClick}
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      className="tabular-nums"
      style={{
        width: '100%',
        padding: '6px 10px',
        borderRadius: 'var(--cds-radius)',
        background: hovered ? 'var(--cds-surface-4)' : 'var(--cds-surface-3)',
        border: 'none',
        boxShadow: hovered ? 'inset 0 0 0 1px var(--cds-interact)' : 'var(--cds-sandbox-shadow)',
        color: 'var(--cds-interact-text)',
        fontSize: 11,
        fontWeight: 500,
        cursor: 'pointer',
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'space-between',
        gap: 6,
        textAlign: 'left',
        transition: 'box-shadow 120ms ease, background-color 120ms ease',
      }}
    >
      <span>{labelText}</span>
      {canExpandInline ? (
        isExpanded ? <ChevronUp size={11} aria-hidden="true" /> : <ChevronDown size={11} aria-hidden="true" />
      ) : (
        <List size={11} aria-hidden="true" />
      )}
    </button>
  )
}

function PeerTopoNodeCard({
  refSetter,
  node,
  edge,
  hovered,
  onHover,
  onSelect,
}: {
  refSetter?: (el: HTMLDivElement | null) => void
  node: CorootMapNode
  edge: CorootMapEdge
  hovered: boolean
  onHover: (id: string | null) => void
  onSelect: (id: string) => void
}) {
  const edgeAlert = edge.status === 'critical' || edge.status === 'warning'
  return (
    <div
      ref={refSetter}
      onMouseEnter={() => onHover(node.id)}
      onMouseLeave={() => onHover(null)}
      onClick={() => onSelect(node.id)}
      style={{
        padding: '8px 10px',
        borderRadius: 'var(--cds-radius)',
        background: hovered ? 'var(--cds-surface-4)' : 'var(--cds-surface-3)',
        border: 'none',
        boxShadow: hovered
          ? 'inset 0 0 0 1px var(--cds-interact)'
          : edgeAlert
            ? `inset 0 0 0 1px ${corootStatusColor(edge.status)}`
            : 'var(--cds-sandbox-shadow)',
        cursor: 'pointer',
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'space-between',
        gap: 8,
        transition: 'box-shadow 120ms ease, background-color 120ms ease',
      }}
    >
      <div className="flex min-w-0 flex-1 items-center gap-2">
        <TechIconBadge
          icon={node.icon}
          techName={node.tech_name}
          runtimeKind={node.runtime_kind}
          name={node.name}
          kind={node.kind}
          external={node.external}
          size={22}
        />
        <div style={{ minWidth: 0, flex: 1 }}>
          <div className="flex items-center gap-[5px]">
            <Dot kind={corootStatusDotKind(node.status)} />
            <Mono
              style={{
                fontSize: 12,
                fontWeight: 600,
                color: 'var(--cds-text-primary)',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
              title={node.primaryEndpoint ? `${node.name} (${node.primaryEndpoint})` : node.name}
            >
              {node.name}
            </Mono>
          </div>
          {node.primaryEndpoint && (
            <Mono
              style={{
                fontSize: 11,
                color: 'var(--cds-text-tertiary)',
                display: 'block',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              {node.primaryEndpoint}
            </Mono>
          )}
          <div
            style={{
              fontSize: 11,
              color: edgeAlert ? corootStatusColor(edge.status) : 'var(--cds-text-tertiary)',
              fontWeight: edgeAlert ? 600 : 400,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
          >
            {formatEdgeMetricSummary(edge)}
          </div>
        </div>
      </div>
    </div>
  )
}
