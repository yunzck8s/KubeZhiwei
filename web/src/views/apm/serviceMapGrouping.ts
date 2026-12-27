import type {
  CorootMapEdge,
  CorootMapNode,
  CorootStatusLevel,
  ServiceTierHint,
} from '../../api/coroot.ts'
import { statusSeverityRank } from './apmModel.ts'
import { computeFocusSubgraph, computeTopologicalColumns } from './serviceMapColumns.ts'

export type MapExploreMode = 'group' | 'ego' | 'canvas'
export type MapGroupBy = 'namespace' | 'tier'

export const L1_AUTO_GROUP_NODE_THRESHOLD = 60

const INFRA_NOISE_CATEGORIES = new Set(['monitoring', 'control-plane', 'host-system'])

const TIER_GROUP_LABELS: Record<ServiceTierHint, string> = {
  ingress: '流量入口 (Ingress)',
  application: '业务应用 (Application)',
  messaging: '消息队列 (Messaging)',
  datastore: '数据库与缓存 (Datastore)',
  external: '外部依赖 (External)',
  infra: '基础设施与监控 (Infra)',
}

const TIER_SORT_ORDER: Record<ServiceTierHint, number> = {
  ingress: 0,
  application: 1,
  messaging: 2,
  datastore: 3,
  external: 4,
  infra: 5,
}

export function isInfraOrMonitoringNoise(node: CorootMapNode): boolean {
  if (node.external) return false
  if (node.tierHint === 'ingress' || node.tier === 'ingress') return false
  if (INFRA_NOISE_CATEGORIES.has(node.category)) return true
  if (node.tierHint === 'infra' && node.category !== 'application') return true
  return false
}

export interface PartitionIsolatedResult {
  connectedNodes: CorootMapNode[]
  isolatedNodes: CorootMapNode[]
  edges: CorootMapEdge[]
}

/**
 * 将图中的连通节点与 0-边孤立节点分离，孤立节点按严重度与名称确定性排序。
 */
export function partitionIsolatedNodes(
  nodes: readonly CorootMapNode[],
  edges: readonly CorootMapEdge[],
): PartitionIsolatedResult {
  const nodeIds = new Set(nodes.map((n) => n.id))
  const degree = new Map<string, number>()
  const validEdges: CorootMapEdge[] = []

  for (const e of edges) {
    if (e.source === e.target) continue
    if (!nodeIds.has(e.source) || !nodeIds.has(e.target)) continue
    validEdges.push(e)
    degree.set(e.source, (degree.get(e.source) ?? 0) + 1)
    degree.set(e.target, (degree.get(e.target) ?? 0) + 1)
  }

  const connectedNodes: CorootMapNode[] = []
  const isolatedNodes: CorootMapNode[] = []
  for (const n of nodes) {
    if ((degree.get(n.id) ?? 0) > 0) {
      connectedNodes.push(n)
    } else {
      isolatedNodes.push(n)
    }
  }

  isolatedNodes.sort(
    (a, b) =>
      statusSeverityRank(a.status) - statusSeverityRank(b.status) || a.name.localeCompare(b.name),
  )

  return { connectedNodes, isolatedNodes, edges: validEdges }
}

export function isErrorPathEdge(edge: CorootMapEdge): boolean {
  return (
    edge.status === 'critical' ||
    edge.status === 'warning' ||
    (edge.errorRatePct ?? 0) > 0 ||
    (edge.tcpFailedRps ?? 0) > 0
  )
}

export interface TrafficErrorFilterOptions {
  minRps?: number
  errorOnlyPaths?: boolean
  pinnedNodeId?: string
}

export function filterMapByTrafficAndErrors(
  nodes: readonly CorootMapNode[],
  edges: readonly CorootMapEdge[],
  options: TrafficErrorFilterOptions,
): { nodes: CorootMapNode[]; edges: CorootMapEdge[] } {
  const minRps = options.minRps ?? 0
  const errorOnly = Boolean(options.errorOnlyPaths)
  const pinnedId = (options.pinnedNodeId ?? '').trim()

  if (minRps <= 0 && !errorOnly) {
    return { nodes: nodes.slice(), edges: edges.slice() }
  }

  const nodeIds = new Set(nodes.map((n) => n.id))
  const keptEdges: CorootMapEdge[] = []
  const endpointIds = new Set<string>()

  for (const e of edges) {
    if (!nodeIds.has(e.source) || !nodeIds.has(e.target)) continue
    if (minRps > 0 && (e.rps ?? 0) < minRps) continue
    if (errorOnly && !isErrorPathEdge(e)) continue
    keptEdges.push(e)
    endpointIds.add(e.source)
    endpointIds.add(e.target)
  }

  const keptNodes = nodes.filter((n) => {
    if (pinnedId && n.id === pinnedId) return true
    if (endpointIds.has(n.id)) return true
    if (errorOnly) {
      return n.status === 'critical' || n.status === 'warning'
    }
    return (n.inboundRps ?? 0) >= minRps
  })

  const keptNodeSet = new Set(keptNodes.map((n) => n.id))
  return {
    nodes: keptNodes,
    edges: keptEdges.filter((e) => keptNodeSet.has(e.source) && keptNodeSet.has(e.target)),
  }
}

export interface LargeScaleMapFilterOptions {
  scope: 'business' | 'all'
  namespaceFilter: string
  onlyIssues: boolean
  hideExternal: boolean
  hideInfraNoise: boolean
  hideIsolated: boolean
  minRps: number
  errorOnlyPaths: boolean
  search: string
  pinnedFocusNodeId?: string
  expandedGroupKeys?: ReadonlySet<string>
  groupBy?: MapGroupBy
}

export interface FilteredServiceMapResult {
  nodes: CorootMapNode[]
  edges: CorootMapEdge[]
  isolatedNodes: CorootMapNode[]
  totalBeforeIsolation: number
}

/**
 * 大规模服务地图噪声抑制与多级过滤管线：
 * 1. 先应用业务作用域、命名空间、外部端点、监控/控制面噪声抑制；
 * 2. 再应用最低 RPS 阈值与仅异常路径过滤；
 * 3. 分离 0-边孤立节点（默认从主画布剥离并暴露于工具栏抽屉计数，避免数百条孤立容器撑爆画布）。
 */
export function buildFilteredServiceMapGraph(
  rawNodes: readonly CorootMapNode[],
  rawEdges: readonly CorootMapEdge[],
  options: LargeScaleMapFilterOptions,
): FilteredServiceMapResult {
  const pinnedId = (options.pinnedFocusNodeId ?? '').trim()
  const kw = options.search.trim().toLowerCase()
  const effectiveScope = options.hideInfraNoise ? options.scope : 'all'

  const base = computeFocusSubgraph(rawNodes, rawEdges, {
    scope: effectiveScope,
    namespaceFilter: options.namespaceFilter,
    onlyIssues: options.onlyIssues,
    hideExternal: options.hideExternal,
    search: options.search,
    focusNodeId: pinnedId || undefined,
  })

  // 如果 hideInfraNoise 为 true 且 scope === 'all'，仍压制非搜索/非入口的监控爬虫节点
  let scopedNodes = base.nodes
  let scopedEdges = base.edges
  if (options.hideInfraNoise && !kw) {
    const allowedSet = new Set<string>()
    for (const n of scopedNodes) {
      if (n.id === pinnedId || !isInfraOrMonitoringNoise(n)) {
        allowedSet.add(n.id)
      }
    }
    if (allowedSet.size > 0) {
      scopedNodes = scopedNodes.filter((n) => allowedSet.has(n.id))
      scopedEdges = scopedEdges.filter((e) => allowedSet.has(e.source) && allowedSet.has(e.target) && !e.is_infra_noise)
    }
  }

  // 若用户在 L1 点击了特定 Tier 分组下钻，支持按分组键聚焦该分组及其 1-hop 邻域
  if (options.expandedGroupKeys && options.expandedGroupKeys.size > 0 && options.groupBy === 'tier') {
    const seedIds = new Set<string>()
    for (const n of scopedNodes) {
      const tier = resolveNodeGroupKey(n, 'tier')
      if (options.expandedGroupKeys.has(tier) || n.id === pinnedId) {
        seedIds.add(n.id)
      }
    }
    const finalIds = new Set<string>(seedIds)
    for (const e of scopedEdges) {
      if (seedIds.has(e.source) || seedIds.has(e.target)) {
        finalIds.add(e.source)
        finalIds.add(e.target)
      }
    }
    scopedNodes = scopedNodes.filter((n) => finalIds.has(n.id))
    scopedEdges = scopedEdges.filter((e) => finalIds.has(e.source) && finalIds.has(e.target))
  }

  const trafficFiltered = filterMapByTrafficAndErrors(scopedNodes, scopedEdges, {
    minRps: options.minRps,
    errorOnlyPaths: options.errorOnlyPaths,
    pinnedNodeId: pinnedId,
  })

  const partitioned = partitionIsolatedNodes(trafficFiltered.nodes, trafficFiltered.edges)

  // 搜索场景下保留命中的孤立节点，避免用户显式搜一个无流量服务时看到空画布
  const visibleNodes =
    !options.hideIsolated || kw
      ? [...partitioned.connectedNodes, ...partitioned.isolatedNodes]
      : partitioned.connectedNodes

  return {
    nodes: visibleNodes,
    edges: partitioned.edges,
    isolatedNodes: partitioned.isolatedNodes,
    totalBeforeIsolation: trafficFiltered.nodes.length,
  }
}

export function resolveNodeGroupKey(node: CorootMapNode, groupBy: MapGroupBy): string {
  if (groupBy === 'tier') {
    if (node.external) return 'external'
    const rawTier = (node.tier ?? node.tierHint ?? 'application') as ServiceTierHint
    return TIER_GROUP_LABELS[rawTier] ? rawTier : 'application'
  }
  if (node.external || node.tierHint === 'external') return '__external__'
  if (!node.namespace || node.namespace === '_') return '__cluster__'
  return node.namespace
}

export function resolveGroupLabel(key: string, groupBy: MapGroupBy): string {
  if (groupBy === 'tier') {
    return TIER_GROUP_LABELS[key as ServiceTierHint] ?? key
  }
  if (key === '__external__') return '外部端点 (External)'
  if (key === '__cluster__') return '集群级 / 宿主机服务'
  return key
}

function worstStatus(a: CorootStatusLevel, b: CorootStatusLevel): CorootStatusLevel {
  return statusSeverityRank(a) <= statusSeverityRank(b) ? a : b
}

export interface GroupHealthCounts {
  normal: number
  warning: number
  critical: number
  unknown: number
}

export interface ServiceGroupNode {
  id: string
  key: string
  label: string
  groupBy: MapGroupBy
  nodeIds: string[]
  nodes: CorootMapNode[]
  serviceCount: number
  healthCounts: GroupHealthCounts
  status: CorootStatusLevel
  totalInboundRps: number
  maxP95LatencyMs: number
  maxErrorRatePct: number
  internalEdgeCount: number
  tierHint: ServiceTierHint
}

export interface ServiceGroupEdge {
  id: string
  source: string
  target: string
  edgeCount: number
  edgeIds: string[]
  status: CorootStatusLevel
  totalRps: number
  maxLatencyMs: number
  maxErrorRatePct: number
  protocols: string[]
}

export interface ServiceGroupColumn {
  index: number
  groups: ServiceGroupNode[]
}

export interface ServiceGroupGraph {
  groupBy: MapGroupBy
  groups: ServiceGroupNode[]
  edges: ServiceGroupEdge[]
  columns: ServiceGroupColumn[]
  isolatedGroups: ServiceGroupNode[]
  nodeToGroupId: Map<string, string>
}

function pickGroupTierHint(nodes: readonly CorootMapNode[], groupKey: string, groupBy: MapGroupBy): ServiceTierHint {
  if (groupBy === 'tier' && TIER_GROUP_LABELS[groupKey as ServiceTierHint]) {
    return groupKey as ServiceTierHint
  }
  if (groupKey === '__external__') return 'external'
  if (groupKey === '__cluster__') return 'infra'

  const counts = new Map<ServiceTierHint, number>()
  for (const n of nodes) {
    const t = n.tierHint ?? 'application'
    counts.set(t, (counts.get(t) ?? 0) + 1)
  }
  if ((counts.get('ingress') ?? 0) > 0 && counts.get('ingress')! >= nodes.length * 0.5) return 'ingress'
  if ((counts.get('application') ?? 0) > 0) return 'application'
  if ((counts.get('messaging') ?? 0) > 0) return 'messaging'
  if ((counts.get('datastore') ?? 0) > 0) return 'datastore'
  return nodes[0]?.tierHint ?? 'application'
}

/**
 * L1 分组聚合超节点构建器：
 * 按 Namespace 或 Tier 将大规模服务折叠为 Group Super-Node，聚合服务数、健康分布、总 RPS 及跨组边。
 */
export function buildServiceGroupGraph(
  nodes: readonly CorootMapNode[],
  edges: readonly CorootMapEdge[],
  groupBy: MapGroupBy,
): ServiceGroupGraph {
  const buckets = new Map<string, CorootMapNode[]>()
  const nodeToGroupId = new Map<string, string>()

  for (const n of nodes) {
    const key = resolveNodeGroupKey(n, groupBy)
    const list = buckets.get(key) ?? []
    list.push(n)
    buckets.set(key, list)
    nodeToGroupId.set(n.id, `group:${groupBy}:${key}`)
  }

  const groupMap = new Map<string, ServiceGroupNode>()
  for (const [key, gNodes] of buckets.entries()) {
    const id = `group:${groupBy}:${key}`
    const healthCounts: GroupHealthCounts = { normal: 0, warning: 0, critical: 0, unknown: 0 }
    let status: CorootStatusLevel = 'unknown'
    let totalInboundRps = 0
    let maxP95LatencyMs = 0
    let maxErrorRatePct = 0

    const sortedNodes = gNodes.toSorted(
      (a, b) =>
        statusSeverityRank(a.status) - statusSeverityRank(b.status) ||
        (b.inboundRps ?? 0) - (a.inboundRps ?? 0) ||
        a.name.localeCompare(b.name),
    )

    for (const n of sortedNodes) {
      if (n.status === 'critical') healthCounts.critical++
      else if (n.status === 'warning') healthCounts.warning++
      else if (n.status === 'ok' || n.status === 'info') healthCounts.normal++
      else healthCounts.unknown++

      if (status === 'unknown') status = n.status
      else status = worstStatus(status, n.status)

      totalInboundRps += n.inboundRps ?? 0
      if ((n.p95LatencyMs ?? 0) > maxP95LatencyMs) maxP95LatencyMs = n.p95LatencyMs ?? 0
      if ((n.errorRatePct ?? 0) > maxErrorRatePct) maxErrorRatePct = n.errorRatePct ?? 0
    }

    if (healthCounts.critical > 0) status = 'critical'
    else if (healthCounts.warning > 0) status = 'warning'
    else if (healthCounts.normal > 0) status = 'ok'

    groupMap.set(id, {
      id,
      key,
      label: resolveGroupLabel(key, groupBy),
      groupBy,
      nodeIds: sortedNodes.map((n) => n.id),
      nodes: sortedNodes,
      serviceCount: sortedNodes.length,
      healthCounts,
      status,
      totalInboundRps,
      maxP95LatencyMs,
      maxErrorRatePct,
      internalEdgeCount: 0,
      tierHint: pickGroupTierHint(sortedNodes, key, groupBy),
    })
  }

  const edgeAgg = new Map<string, ServiceGroupEdge & { protoSet: Set<string> }>()
  for (const e of edges) {
    const srcG = nodeToGroupId.get(e.source)
    const dstG = nodeToGroupId.get(e.target)
    if (!srcG || !dstG) continue

    if (srcG === dstG) {
      const grp = groupMap.get(srcG)
      if (grp) grp.internalEdgeCount++
      continue
    }

    const edgeKey = `${srcG}->${dstG}`
    let agg = edgeAgg.get(edgeKey)
    if (!agg) {
      agg = {
        id: `group-edge:${edgeKey}`,
        source: srcG,
        target: dstG,
        edgeCount: 0,
        edgeIds: [],
        status: e.status,
        totalRps: 0,
        maxLatencyMs: 0,
        maxErrorRatePct: 0,
        protocols: [],
        protoSet: new Set<string>(),
      }
      edgeAgg.set(edgeKey, agg)
    }

    agg.edgeCount++
    agg.edgeIds.push(e.id)
    agg.status = worstStatus(agg.status, e.status)
    agg.totalRps += e.rps ?? 0
    if ((e.latencyMs ?? 0) > agg.maxLatencyMs) agg.maxLatencyMs = e.latencyMs ?? 0
    if ((e.errorRatePct ?? 0) > agg.maxErrorRatePct) agg.maxErrorRatePct = e.errorRatePct ?? 0
    for (const p of e.protocols ?? []) {
      agg.protoSet.add(p)
    }
  }

  const groupEdges: ServiceGroupEdge[] = Array.from(edgeAgg.values()).map((agg) => ({
    id: agg.id,
    source: agg.source,
    target: agg.target,
    edgeCount: agg.edgeCount,
    edgeIds: agg.edgeIds,
    status: agg.status,
    totalRps: agg.totalRps,
    maxLatencyMs: agg.maxLatencyMs,
    maxErrorRatePct: agg.maxErrorRatePct,
    protocols: Array.from(agg.protoSet),
  }))

  const groups = Array.from(groupMap.values()).toSorted((a, b) => {
    const sDiff = statusSeverityRank(a.status) - statusSeverityRank(b.status)
    if (sDiff !== 0) return sDiff
    if (groupBy === 'tier') {
      const tDiff = (TIER_SORT_ORDER[a.tierHint] ?? 9) - (TIER_SORT_ORDER[b.tierHint] ?? 9)
      if (tDiff !== 0) return tDiff
    }
    return b.serviceCount - a.serviceCount || a.label.localeCompare(b.label)
  })

  // 借助 computeTopologicalColumns 对超级节点自动按调用方向分列
  const syntheticNodes: CorootMapNode[] = groups.map((g) => ({
    id: g.id,
    name: g.label,
    namespace: g.key,
    kind: 'Group',
    cluster: '',
    category: 'application',
    status: g.status,
    icon: 'service',
    external: g.key === '__external__',
    custom: false,
    tierHint: g.tierHint,
    inboundRps: g.totalInboundRps,
    labels: {},
    indicators: [],
  }))
  const syntheticEdges: CorootMapEdge[] = groupEdges.map((ge) => ({
    id: ge.id,
    source: ge.source,
    target: ge.target,
    status: ge.status,
    weight: Math.max(1, ge.totalRps || ge.edgeCount),
    rps: ge.totalRps,
    latencyMs: ge.maxLatencyMs,
    errorRatePct: ge.maxErrorRatePct,
  }))

  const topo = computeTopologicalColumns(syntheticNodes, syntheticEdges)
  const columns: ServiceGroupColumn[] = topo.columns.map((col) => ({
    index: col.index,
    groups: col.nodes
      .map((n) => groupMap.get(n.id))
      .filter((g): g is ServiceGroupNode => Boolean(g)),
  }))
  const isolatedGroups = topo.isolatedNodes
    .map((n) => groupMap.get(n.id))
    .filter((g): g is ServiceGroupNode => Boolean(g))

  return {
    groupBy,
    groups,
    edges: groupEdges,
    columns,
    isolatedGroups,
    nodeToGroupId,
  }
}

export interface EgoSubgraphResult {
  centerNodeId: string
  hops: 1 | 2
  nodes: CorootMapNode[]
  edges: CorootMapEdge[]
  upstreamIds: Set<string>
  downstreamIds: Set<string>
  hopDistanceById: Map<string, number>
}

/**
 * L2 Ego 聚焦子图提取（1-hop / 2-hop 定向提取）：
 * 仅沿有向入边回溯上游 `hops` 跳，并沿有向出边追踪下游 `hops` 跳，避免高扇出中间件反向拉爆无关同级节点。
 */
export function extractEgoSubgraph(
  nodes: readonly CorootMapNode[],
  edges: readonly CorootMapEdge[],
  centerNodeId: string,
  hops: 1 | 2 = 1,
): EgoSubgraphResult {
  const empty: EgoSubgraphResult = {
    centerNodeId,
    hops,
    nodes: [],
    edges: [],
    upstreamIds: new Set(),
    downstreamIds: new Set(),
    hopDistanceById: new Map(),
  }

  const nodeById = new Map<string, CorootMapNode>()
  for (const n of nodes) nodeById.set(n.id, n)
  if (!centerNodeId || !nodeById.has(centerNodeId)) {
    return empty
  }

  const revAdj = new Map<string, CorootMapEdge[]>()
  const fwdAdj = new Map<string, CorootMapEdge[]>()
  for (const e of edges) {
    if (!nodeById.has(e.source) || !nodeById.has(e.target) || e.source === e.target) continue
    const r = revAdj.get(e.target) ?? []
    r.push(e)
    revAdj.set(e.target, r)

    const f = fwdAdj.get(e.source) ?? []
    f.push(e)
    fwdAdj.set(e.source, f)
  }

  const keepIds = new Set<string>([centerNodeId])
  const upstreamIds = new Set<string>()
  const downstreamIds = new Set<string>()
  const hopDistanceById = new Map<string, number>([[centerNodeId, 0]])

  // 定向上游 BFS（最多 hops 跳）
  const upQueue: Array<{ id: string; dist: number }> = [{ id: centerNodeId, dist: 0 }]
  const seenUp = new Set<string>([centerNodeId])
  while (upQueue.length > 0) {
    const cur = upQueue.shift()!
    if (cur.dist >= hops) continue
    for (const e of revAdj.get(cur.id) ?? []) {
      const nextDist = cur.dist + 1
      keepIds.add(e.source)
      upstreamIds.add(e.source)
      const prevDist = hopDistanceById.get(e.source)
      if (prevDist === undefined || nextDist < prevDist) {
        hopDistanceById.set(e.source, nextDist)
      }
      if (!seenUp.has(e.source)) {
        seenUp.add(e.source)
        upQueue.push({ id: e.source, dist: nextDist })
      }
    }
  }

  // 定向下游 BFS（最多 hops 跳）
  const downQueue: Array<{ id: string; dist: number }> = [{ id: centerNodeId, dist: 0 }]
  const seenDown = new Set<string>([centerNodeId])
  while (downQueue.length > 0) {
    const cur = downQueue.shift()!
    if (cur.dist >= hops) continue
    for (const e of fwdAdj.get(cur.id) ?? []) {
      const nextDist = cur.dist + 1
      keepIds.add(e.target)
      downstreamIds.add(e.target)
      const prevDist = hopDistanceById.get(e.target)
      if (prevDist === undefined || nextDist < prevDist) {
        hopDistanceById.set(e.target, nextDist)
      }
      if (!seenDown.has(e.target)) {
        seenDown.add(e.target)
        downQueue.push({ id: e.target, dist: nextDist })
      }
    }
  }

  const outNodes = nodes.filter((n) => keepIds.has(n.id))
  const outEdges = edges.filter((e) => keepIds.has(e.source) && keepIds.has(e.target))

  return {
    centerNodeId,
    hops,
    nodes: outNodes,
    edges: outEdges,
    upstreamIds,
    downstreamIds,
    hopDistanceById,
  }
}

export interface GroupSvgEdgePath {
  id: string
  source: string
  target: string
  d: string
  status: CorootStatusLevel
  totalRps: number
  edgeCount: number
}

export function buildGroupSvgEdgePaths(
  groupEdges: readonly ServiceGroupEdge[],
  rects: ReadonlyMap<string, { left: number; right: number; centerY: number }>,
): GroupSvgEdgePath[] {
  const paths: GroupSvgEdgePath[] = []
  for (const ge of groupEdges) {
    const src = rects.get(ge.source)
    const dst = rects.get(ge.target)
    if (!src || !dst) continue
    const isBack = src.right > dst.left + 8
    if (!isBack) {
      const x1 = src.right
      const y1 = src.centerY
      const x2 = dst.left
      const y2 = dst.centerY
      const dx = Math.max(36, Math.abs(x2 - x1) * 0.45)
      paths.push({
        id: ge.id,
        source: ge.source,
        target: ge.target,
        d: `M ${x1.toFixed(1)} ${y1.toFixed(1)} C ${(x1 + dx).toFixed(1)} ${y1.toFixed(1)}, ${(x2 - dx).toFixed(1)} ${y2.toFixed(1)}, ${x2.toFixed(1)} ${y2.toFixed(1)}`,
        status: ge.status,
        totalRps: ge.totalRps,
        edgeCount: ge.edgeCount,
      })
    } else {
      const x1 = (src.left + src.right) / 2
      const y1 = src.centerY - 36
      const x2 = (dst.left + dst.right) / 2
      const y2 = dst.centerY - 36
      const cx = (x1 + x2) / 2
      const cy = Math.min(y1, y2) - 44
      paths.push({
        id: ge.id,
        source: ge.source,
        target: ge.target,
        d: `M ${x1.toFixed(1)} ${y1.toFixed(1)} Q ${cx.toFixed(1)} ${cy.toFixed(1)}, ${x2.toFixed(1)} ${y2.toFixed(1)}`,
        status: ge.status,
        totalRps: ge.totalRps,
        edgeCount: ge.edgeCount,
      })
    }
  }
  return paths
}
