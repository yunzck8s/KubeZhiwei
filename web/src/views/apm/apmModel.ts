import type {
  CorootApplicationItem,
  CorootAppsSummary,
  CorootMapEdge,
  CorootMapNode,
  CorootStatusLevel,
  CorootTraceSpan,
  ServiceTierHint,
} from '../../api/coroot.ts'

export type ApmTimePreset = '15m' | '1h' | '3h' | '12h' | '24h' | '7d'

export interface ApmTimePresetOption {
  value: ApmTimePreset
  label: string
  corootFrom: string
  durationMs: number
}

export const APM_TIME_PRESETS: readonly ApmTimePresetOption[] = [
  { value: '15m', label: '15m', corootFrom: 'now-15m', durationMs: 15 * 60 * 1000 },
  { value: '1h', label: '1h', corootFrom: 'now-1h', durationMs: 60 * 60 * 1000 },
  { value: '3h', label: '3h', corootFrom: 'now-3h', durationMs: 3 * 3600 * 1000 },
  { value: '12h', label: '12h', corootFrom: 'now-12h', durationMs: 12 * 3600 * 1000 },
  { value: '24h', label: '24h', corootFrom: 'now-1d', durationMs: 24 * 3600 * 1000 },
  { value: '7d', label: '7d', corootFrom: 'now-1w', durationMs: 7 * 24 * 3600 * 1000 },
]

export const ALL_NAMESPACES_SENTINEL = '__all__'

export function parseApmTimePreset(raw: string | null | undefined): ApmTimePreset {
  switch ((raw ?? '').trim()) {
    case '15m':
    case 'now-15m':
      return '15m'
    case '3h':
    case 'now-3h':
      return '3h'
    case '12h':
    case 'now-12h':
      return '12h'
    case '24h':
    case '1d':
    case 'now-1d':
      return '24h'
    case '7d':
    case '1w':
    case 'now-1w':
      return '7d'
    case '1h':
    case 'now-1h':
    default:
      return '1h'
  }
}

export function presetToCorootFrom(preset: ApmTimePreset): string {
  const found = APM_TIME_PRESETS.find((p) => p.value === preset)
  return found ? found.corootFrom : 'now-1h'
}

export type CorootExternalTarget =
  | { kind: 'applications'; from?: string }
  | { kind: 'app'; appId: string; reportName?: string; from?: string }
  | { kind: 'map'; from?: string }
  | { kind: 'traces'; traceId?: string; service?: string; from?: string }

export function buildCorootExternalHref(
  externalUrl: string | undefined,
  projectId: string | undefined,
  target: CorootExternalTarget,
): string | null {
  const base = (externalUrl ?? '').trim().replace(/\/+$/, '')
  const pid = (projectId ?? '').trim()
  if (!base) return null
  if (!pid) return base

  const params = new URLSearchParams()
  if (target.from) params.set('from', target.from)

  let path = `/p/${encodeURIComponent(pid)}/applications`
  switch (target.kind) {
    case 'applications':
      path = `/p/${encodeURIComponent(pid)}/applications`
      break
    case 'app': {
      const encApp = encodeURIComponent(target.appId)
      const rep = (target.reportName ?? '').trim()
      path = rep
        ? `/p/${encodeURIComponent(pid)}/applications/${encApp}/${encodeURIComponent(rep)}`
        : `/p/${encodeURIComponent(pid)}/applications/${encApp}`
      break
    }
    case 'map':
      path = `/p/${encodeURIComponent(pid)}/map`
      break
    case 'traces': {
      path = `/p/${encodeURIComponent(pid)}/traces`
      if (target.traceId) {
        params.set('query', JSON.stringify({ view: 'traces', trace_id: target.traceId }))
      } else if (target.service) {
        params.set(
          'query',
          JSON.stringify({
            view: 'traces',
            filters: [{ field: 'ServiceName', op: '=', value: target.service }],
          }),
        )
      }
      break
    }
  }

  const qs = params.toString()
  return qs ? `${base}${path}?${qs}` : `${base}${path}`
}

export type ApmAppStatusFilter =
  | 'all'
  | 'critical'
  | 'warning'
  | 'log_errors'
  | 'needs_integration'
  | 'ok'

const STATUS_SEVERITY_RANK: Record<CorootStatusLevel, number> = {
  critical: 0,
  warning: 1,
  info: 2,
  ok: 3,
  unknown: 4,
}

export function statusSeverityRank(status: CorootStatusLevel): number {
  return STATUS_SEVERITY_RANK[status] ?? 4
}

export function resolveEffectiveApmNamespace(
  localOverride: string | null,
  globalNamespace: string,
  availableNamespaces: readonly string[],
): string {
  if (localOverride === ALL_NAMESPACES_SENTINEL) return ''
  if (localOverride && availableNamespaces.includes(localOverride)) return localOverride
  if (globalNamespace && availableNamespaces.includes(globalNamespace)) return globalNamespace
  return ''
}

export type ApmAppScopeFilter =
  | 'business'
  | 'middleware'
  | 'external'
  | 'infra'
  | 'host'
  | 'all'

export interface FilterApplicationsInput {
  items: readonly CorootApplicationItem[]
  search: string
  statusFilter: ApmAppStatusFilter
  categoryFilter: string
  scopeFilter?: ApmAppScopeFilter
  namespaceFilter: string
}

export function matchesNodeEndpoint(
  entity: {
    primaryEndpoint?: string
    ips?: readonly string[]
    serviceVips?: readonly string[]
    listenPorts?: readonly (string | number)[]
  },
  keywordLower: string,
): boolean {
  const raw = keywordLower.trim().toLowerCase()
  if (!raw) return false
  if (entity.primaryEndpoint && entity.primaryEndpoint.toLowerCase().includes(raw)) {
    return true
  }

  const stripped = raw.startsWith(':') ? raw.slice(1) : raw
  if (!stripped) return false

  if (entity.ips?.some((ip) => ip.toLowerCase().includes(stripped))) return true
  if (entity.serviceVips?.some((vip) => vip.toLowerCase().includes(stripped))) return true
  if (entity.listenPorts?.some((port) => String(port).toLowerCase().includes(stripped))) {
    return true
  }

  // 支持多分片 IP 或 Service VIP 与监听端口组合检索（如 192.168.1.156:6379、10.96.12.34:6379）
  const colonIdx = raw.lastIndexOf(':')
  if (colonIdx > 0) {
    const hostPart = raw.slice(0, colonIdx).replace(/^\[|\]$/g, '')
    const portPart = raw.slice(colonIdx + 1)
    const hostMatched =
      Boolean(hostPart) &&
      (Boolean(entity.ips?.some((ip) => ip.toLowerCase().includes(hostPart))) ||
        Boolean(entity.serviceVips?.some((vip) => vip.toLowerCase().includes(hostPart))))
    const portMatched =
      !portPart ||
      Boolean(entity.listenPorts?.some((port) => String(port).toLowerCase().includes(portPart)))
    if (hostMatched && portMatched) {
      return true
    }
  }

  return false
}

const VALID_TIERS = new Set<ServiceTierHint>(['ingress', 'application', 'datastore', 'messaging', 'external', 'infra'])
const DATASTORE_ICONS = new Set<RuntimeIconKey>(['mysql', 'postgres', 'redis', 'valkey', 'mongodb', 'clickhouse', 'influxdb', 'elasticsearch', 'etcd'])
const MESSAGING_ICONS = new Set<RuntimeIconKey>(['kafka', 'rabbitmq'])
const INGRESS_ICONS = new Set<RuntimeIconKey>(['nginx', 'haproxy', 'envoy', 'traefik'])

export function resolveApplicationTier(item: CorootApplicationItem): ServiceTierHint {
  const rawTier = (item.tier ?? '').trim().toLowerCase() as ServiceTierHint
  if (VALID_TIERS.has(rawTier)) return rawTier
  if (item.external || item.category === 'external' || item.source_kind === 'external' || item.kind === 'ExternalService') {
    return 'external'
  }
  if (item.category === 'control-plane' || item.category === 'monitoring') return 'infra'
  const spec = resolveTechSpec({ icon: item.techType?.icon, techName: item.techType?.name, name: item.name, kind: item.kind, external: item.external })
  if (DATASTORE_ICONS.has(spec.iconKey)) return 'datastore'
  if (MESSAGING_ICONS.has(spec.iconKey)) return 'messaging'
  if (item.kind === 'Ingress' || (INGRESS_ICONS.has(spec.iconKey) && item.name.toLowerCase().includes('ingress'))) {
    return 'ingress'
  }
  return item.category === 'host-system' ? 'infra' : 'application'
}

export function resolveApplicationScope(item: CorootApplicationItem): Exclude<ApmAppScopeFilter, 'all'> {
  if (item.external || item.category === 'external' || item.tier === 'external' || item.source_kind === 'external' || item.kind === 'ExternalService') {
    return 'external'
  }
  if (item.category === 'control-plane' || item.category === 'monitoring') return 'infra'
  if (item.category === 'host-system') return 'host'
  const tier = resolveApplicationTier(item)
  if (tier === 'datastore' || tier === 'messaging') return 'middleware'
  if (tier === 'infra') return 'infra'
  if (!item.tier && (item.source_kind === 'host' || item.kind === 'HostService')) return 'host'
  return 'business'
}

export function summarizeApplicationScopes(items: readonly CorootApplicationItem[]): Record<ApmAppScopeFilter, number> {
  const counts: Record<ApmAppScopeFilter, number> = { business: 0, middleware: 0, external: 0, infra: 0, host: 0, all: items.length }
  for (const item of items) counts[resolveApplicationScope(item)]++
  return counts
}

export function filterAndSortApplications(input: FilterApplicationsInput): CorootApplicationItem[] {
  const kw = input.search.trim().toLowerCase()
  const cat = input.categoryFilter.trim()
  const scope = input.scopeFilter ?? 'all'
  const ns = input.namespaceFilter.trim()

  const filtered = input.items.filter((item) => {
    if (ns && item.namespace !== ns) return false
    if (cat && cat !== 'all' && item.category !== cat) return false
    if (scope !== 'all' && resolveApplicationScope(item) !== scope) return false

    switch (input.statusFilter) {
      case 'critical':
        if (item.status !== 'critical') return false
        break
      case 'warning':
        if (item.status !== 'warning') return false
        break
      case 'log_errors':
        if (!item.hasLogErrors) return false
        break
      case 'needs_integration':
        if (!item.needsIntegration) return false
        break
      case 'ok':
        if (item.status !== 'ok') return false
        break
      case 'all':
      default:
        break
    }

    if (!kw) return true
    return (
      item.name.toLowerCase().includes(kw) ||
      item.namespace.toLowerCase().includes(kw) ||
      item.kind.toLowerCase().includes(kw) ||
      item.techType.name.toLowerCase().includes(kw) ||
      item.id.toLowerCase().includes(kw) ||
      matchesNodeEndpoint(item, kw)
    )
  })

  return filtered.toSorted((a, b) => {
    const rankDiff = statusSeverityRank(a.status) - statusSeverityRank(b.status)
    if (rankDiff !== 0) return rankDiff
    if (a.hasLogErrors !== b.hasLogErrors) return a.hasLogErrors ? -1 : 1
    return a.name.localeCompare(b.name)
  })
}

export function summarizeApplications(
  items: readonly CorootApplicationItem[],
): CorootAppsSummary {
  let critical = 0
  let warning = 0
  let ok = 0
  let info = 0
  let unknown = 0
  let logErrors = 0
  let needsIntegration = 0

  for (const item of items) {
    if (item.status === 'critical') critical++
    else if (item.status === 'warning') warning++
    else if (item.status === 'ok') ok++
    else if (item.status === 'info') info++
    else unknown++

    if (item.hasLogErrors) logErrors++
    if (item.needsIntegration) needsIntegration++
  }

  return {
    total: items.length,
    critical,
    warning,
    ok,
    info,
    unknown,
    logErrors,
    needsIntegration,
  }
}

// ==================== Service Map 拓扑图聚光灯与分层模型 ====================

export const SERVICE_TIER_PARTITION: Record<ServiceTierHint, number> = {
  ingress: 0,
  application: 1,
  messaging: 2,
  datastore: 3,
  external: 4,
  infra: 5,
}

export type BlastRadiusMode = '1hop' | 'chain'

export interface BlastRadiusResult {
  focusNodeId: string
  upstreamNodeIds: Set<string>
  downstreamNodeIds: Set<string>
  activeNodeIds: Set<string>
  activeEdgeIds: Set<string>
}

export function computeBlastRadius(
  edges: readonly CorootMapEdge[],
  focusNodeId: string,
  mode: BlastRadiusMode = '1hop',
): BlastRadiusResult {
  const upstreamNodeIds = new Set<string>()
  const downstreamNodeIds = new Set<string>()
  const activeNodeIds = new Set<string>()
  const activeEdgeIds = new Set<string>()

  if (!focusNodeId) {
    return { focusNodeId, upstreamNodeIds, downstreamNodeIds, activeNodeIds, activeEdgeIds }
  }

  activeNodeIds.add(focusNodeId)

  if (mode === '1hop') {
    for (const e of edges) {
      if (e.target === focusNodeId) {
        upstreamNodeIds.add(e.source)
        activeNodeIds.add(e.source)
        activeEdgeIds.add(e.id)
      } else if (e.source === focusNodeId) {
        downstreamNodeIds.add(e.target)
        activeNodeIds.add(e.target)
        activeEdgeIds.add(e.id)
      }
    }
    return { focusNodeId, upstreamNodeIds, downstreamNodeIds, activeNodeIds, activeEdgeIds }
  }

  // 全链路（Full-Chain）双向可达遍历（防环路）
  const revAdj = new Map<string, CorootMapEdge[]>()
  const fwdAdj = new Map<string, CorootMapEdge[]>()
  for (const e of edges) {
    const rList = revAdj.get(e.target) ?? []
    rList.push(e)
    revAdj.set(e.target, rList)

    const fList = fwdAdj.get(e.source) ?? []
    fList.push(e)
    fwdAdj.set(e.source, fList)
  }

  const upQueue = [focusNodeId]
  const seenUp = new Set<string>([focusNodeId])
  while (upQueue.length > 0) {
    const cur = upQueue.shift()!
    for (const e of revAdj.get(cur) ?? []) {
      activeEdgeIds.add(e.id)
      activeNodeIds.add(e.source)
      if (e.source !== focusNodeId) upstreamNodeIds.add(e.source)
      if (!seenUp.has(e.source)) {
        seenUp.add(e.source)
        upQueue.push(e.source)
      }
    }
  }

  const downQueue = [focusNodeId]
  const seenDown = new Set<string>([focusNodeId])
  while (downQueue.length > 0) {
    const cur = downQueue.shift()!
    for (const e of fwdAdj.get(cur) ?? []) {
      activeEdgeIds.add(e.id)
      activeNodeIds.add(e.target)
      if (e.target !== focusNodeId) downstreamNodeIds.add(e.target)
      if (!seenDown.has(e.target)) {
        seenDown.add(e.target)
        downQueue.push(e.target)
      }
    }
  }

  return { focusNodeId, upstreamNodeIds, downstreamNodeIds, activeNodeIds, activeEdgeIds }
}

export interface FilterServiceMapInput {
  nodes: readonly CorootMapNode[]
  edges: readonly CorootMapEdge[]
  namespaceFilter: string
  categoryFilter: string
  onlyIssues: boolean
  hideExternal: boolean
  search: string
}

export function filterServiceMapGraph(input: FilterServiceMapInput): {
  nodes: CorootMapNode[]
  edges: CorootMapEdge[]
} {
  const ns = input.namespaceFilter.trim()
  const cat = input.categoryFilter.trim()
  const kw = input.search.trim().toLowerCase()

  const baseCandidateIds = new Set<string>()
  const allowedByHardBounds = new Set<string>()

  for (const n of input.nodes) {
    if (input.hideExternal && n.external) continue
    allowedByHardBounds.add(n.id)

    if (ns && n.namespace !== ns) continue
    if (cat && cat !== 'all' && n.category !== cat) continue
    if (input.onlyIssues && n.status !== 'critical' && n.status !== 'warning') continue
    if (
      kw &&
      !n.name.toLowerCase().includes(kw) &&
      !n.namespace.toLowerCase().includes(kw) &&
      !n.icon.toLowerCase().includes(kw) &&
      !matchesNodeEndpoint(n, kw)
    ) {
      continue
    }
    baseCandidateIds.add(n.id)
  }

  // 若开启了异常过滤或命名空间/搜索过滤，同时保留直接相连的异常边与 1-hop 上下游以保证调用上下文完整
  const hasSoftFilter = Boolean(ns || (cat && cat !== 'all') || input.onlyIssues || kw)
  const finalNodeIds = new Set<string>(baseCandidateIds)

  if (hasSoftFilter) {
    for (const e of input.edges) {
      if (!allowedByHardBounds.has(e.source) || !allowedByHardBounds.has(e.target)) continue
      const edgeHasIssue = input.onlyIssues && (e.status === 'critical' || e.status === 'warning')
      if (edgeHasIssue || baseCandidateIds.has(e.source) || baseCandidateIds.has(e.target)) {
        if (edgeHasIssue || baseCandidateIds.size > 0) {
          finalNodeIds.add(e.source)
          finalNodeIds.add(e.target)
        }
      }
    }
  }

  const nodes = input.nodes.filter((n) => finalNodeIds.has(n.id))
  const edges = input.edges.filter((e) => finalNodeIds.has(e.source) && finalNodeIds.has(e.target))
  return { nodes, edges }
}

// ==================== Trace Waterfall / Flamegraph 纯函数计算 ====================

export interface WaterfallRowItem {
  span: CorootTraceSpan
  hasChildren: boolean
  collapsed: boolean
  hiddenDescendantCount: number
  barLeftPct: number
  barWidthPct: number
  selfWidthPct: number
  outOfWindow?: 'before' | 'after'
  searchMatched: boolean
}

export function flattenVisibleWaterfallSpans(
  spans: readonly CorootTraceSpan[],
  collapsedIds: ReadonlySet<string>,
  totalDurationMs: number,
  windowRangePct: readonly [number, number] = [0, 100],
  searchQuery = '',
): WaterfallRowItem[] {
  if (spans.length === 0) return []

  const safeTotal = Math.max(totalDurationMs, 0.001)
  const winStartPct = Math.max(0, Math.min(99.5, windowRangePct[0]))
  const winEndPct = Math.max(winStartPct + 0.5, Math.min(100, windowRangePct[1]))
  const winStartMs = (winStartPct / 100) * safeTotal
  const winEndMs = (winEndPct / 100) * safeTotal
  const winSpanMs = Math.max(winEndMs - winStartMs, 0.0001)

  const kw = searchQuery.trim().toLowerCase()

  // 预先统计每个节点的后代总数（用于折叠徽标 +N spans）
  const byId = new Map<string, CorootTraceSpan>()
  for (const sp of spans) byId.set(sp.id, sp)

  const descCountMemo = new Map<string, number>()
  const countDescendants = (id: string, visiting: Set<string>): number => {
    const cached = descCountMemo.get(id)
    if (cached !== undefined) return cached
    if (visiting.has(id)) return 0
    visiting.add(id)
    const node = byId.get(id)
    let total = 0
    if (node) {
      for (const cid of node.childIds) {
        total += 1 + countDescendants(cid, visiting)
      }
    }
    visiting.delete(id)
    descCountMemo.set(id, total)
    return total
  }

  const rows: WaterfallRowItem[] = []
  let skipBelowOrEqualDepth: number | null = null

  for (const sp of spans) {
    if (skipBelowOrEqualDepth !== null) {
      if (sp.depth > skipBelowOrEqualDepth) {
        continue
      }
      skipBelowOrEqualDepth = null
    }

    const hasChildren = sp.childIds.length > 0
    const isCollapsed = hasChildren && collapsedIds.has(sp.id)
    if (isCollapsed) {
      skipBelowOrEqualDepth = sp.depth
    }

    const rawStartMs = sp.startOffsetMs
    const rawEndMs = sp.startOffsetMs + Math.max(sp.durationMs, 0)
    const isBeforeWindow =
      rawEndMs < winStartMs || (rawEndMs === winStartMs && rawStartMs < winStartMs)
    const isAfterWindow =
      rawStartMs > winEndMs || (rawStartMs === winEndMs && rawEndMs > winEndMs)
    const outOfWindow: 'before' | 'after' | undefined = isBeforeWindow
      ? 'before'
      : isAfterWindow
        ? 'after'
        : undefined

    let barLeftPct = 0
    let barWidthPct = 0
    let selfWidthPct = 0
    if (outOfWindow === 'after') {
      barLeftPct = 100
    } else if (!outOfWindow) {
      const clampedStart = Math.max(winStartMs, Math.min(winEndMs, rawStartMs))
      const clampedEnd = Math.max(clampedStart, Math.min(winEndMs, rawEndMs))
      barLeftPct = Math.min(99.65, ((clampedStart - winStartMs) / winSpanMs) * 100)
      const rawWidthPct = ((clampedEnd - clampedStart) / winSpanMs) * 100
      barWidthPct = Math.max(0.35, Math.min(100 - barLeftPct, rawWidthPct))
      const selfRatio =
        sp.durationMs > 0 ? Math.min(1, Math.max(0, sp.selfDurationMs / sp.durationMs)) : 1
      selfWidthPct = barWidthPct * selfRatio
    }

    const searchMatched = kw
      ? sp.service.toLowerCase().includes(kw) ||
        sp.name.toLowerCase().includes(kw) ||
        (sp.codeStatement ?? '').toLowerCase().includes(kw) ||
        (sp.httpUrl ?? '').toLowerCase().includes(kw) ||
        (sp.k8sPod ?? '').toLowerCase().includes(kw) ||
        (sp.statusMessage ?? '').toLowerCase().includes(kw)
      : false

    rows.push({
      span: sp,
      hasChildren,
      collapsed: isCollapsed,
      hiddenDescendantCount: isCollapsed ? countDescendants(sp.id, new Set()) : 0,
      barLeftPct,
      barWidthPct,
      selfWidthPct,
      outOfWindow,
      searchMatched,
    })
  }

  return rows
}

export interface IcicleFlameCell {
  span: CorootTraceSpan
  row: number
  leftPct: number
  widthPct: number
}

export function buildIcicleFlameCells(
  spans: readonly CorootTraceSpan[],
  totalDurationMs: number,
  windowRangePct: readonly [number, number] = [0, 100],
): { cells: IcicleFlameCell[]; maxDepth: number } {
  if (spans.length === 0) return { cells: [], maxDepth: 0 }

  const safeTotal = Math.max(totalDurationMs, 0.001)
  const winStartPct = Math.max(0, Math.min(99.5, windowRangePct[0]))
  const winEndPct = Math.max(winStartPct + 0.5, Math.min(100, windowRangePct[1]))
  const winStartMs = (winStartPct / 100) * safeTotal
  const winEndMs = (winEndPct / 100) * safeTotal
  const winSpanMs = Math.max(winEndMs - winStartMs, 0.0001)

  const cells: IcicleFlameCell[] = []
  let maxDepth = 0

  for (const sp of spans) {
    const startMs = sp.startOffsetMs
    const endMs = sp.startOffsetMs + Math.max(sp.durationMs, 0.0001)
    if (endMs < winStartMs || startMs > winEndMs) continue

    const cStart = Math.max(winStartMs, startMs)
    const cEnd = Math.min(winEndMs, endMs)
    const leftPct = ((cStart - winStartMs) / winSpanMs) * 100
    const widthPct = Math.max(0.25, Math.min(100 - leftPct, ((cEnd - cStart) / winSpanMs) * 100))

    if (sp.depth > maxDepth) maxDepth = sp.depth
    cells.push({
      span: sp,
      row: sp.depth,
      leftPct,
      widthPct,
    })
  }

  return { cells, maxDepth }
}

export function buildWorkloadLogsHref(params: {
  namespace?: string
  app?: string
  keyword?: string
}): string | null {
  const rawNs = (params.namespace ?? '').trim()
  const ns = rawNs === '_' ? '' : rawNs
  const app = (params.app ?? '').trim()
  const keyword = (params.keyword ?? '').trim()
  if (!ns && !app && !keyword) return null

  const qs = new URLSearchParams()
  if (ns) qs.set('namespace', ns)
  if (app) qs.set('app', app)
  if (keyword) qs.set('keyword', keyword)
  return `/logs?${qs.toString()}`
}

export function buildPodLogsContextHref(params: {
  namespace?: string
  app?: string
  pod?: string
  keyword?: string
  timestampMs: number
  durationMs?: number
  paddingMs?: number
}): string | null {
  const rawNs = (params.namespace ?? '').trim()
  const ns = rawNs === '_' ? '' : rawNs
  const app = (params.app ?? '').trim()
  const pod = (params.pod ?? '').trim()
  const keyword = (params.keyword ?? '').trim()
  if (!ns && !pod && !app && !keyword) return null
  if (!Number.isFinite(params.timestampMs)) return null

  const pad = params.paddingMs ?? 30_000
  const dur = Math.max(0, params.durationMs ?? 0)
  const startIso = new Date(params.timestampMs - pad).toISOString()
  const endIso = new Date(params.timestampMs + dur + pad).toISOString()

  const qs = new URLSearchParams()
  if (ns) qs.set('namespace', ns)
  if (app) qs.set('app', app)
  if (pod) qs.set('pod', pod)
  if (keyword) qs.set('keyword', keyword)
  qs.set('range', 'custom')
  qs.set('start', startIso)
  qs.set('end', endIso)
  return `/logs?${qs.toString()}`
}

export function buildTraceLogsContextHref(params: {
  traceId: string
  startedAtMs: number
  totalDurationMs?: number
  spans?: readonly Pick<CorootTraceSpan, 'k8sNamespace'>[]
  paddingMs?: number
}): string | null {
  const tid = (params.traceId ?? '').trim()
  if (!tid || !Number.isFinite(params.startedAtMs) || params.startedAtMs <= 0) return null

  const nsSet = new Set<string>()
  for (const sp of params.spans ?? []) {
    const ns = (sp.k8sNamespace ?? '').trim()
    if (ns && ns !== '_') nsSet.add(ns)
  }
  const uniqueNs = nsSet.size === 1 ? Array.from(nsSet)[0] : undefined

  return buildPodLogsContextHref({
    namespace: uniqueNs,
    keyword: tid,
    timestampMs: params.startedAtMs,
    durationMs: params.totalDurationMs,
    paddingMs: params.paddingMs,
  })
}

export function formatTraceServiceOptionLabel(
  serviceName: string,
  channel: 'otel' | 'ebpf',
): string {
  const s = (serviceName ?? '').trim()
  if (channel !== 'ebpf' || !s.startsWith('/')) return s
  const parts = s.split('/')
  if (parts.length >= 4 && (parts[1] === 'k8s' || parts[1] === 'k8s-cronjob')) {
    const ns = parts[2]
    const app = parts.slice(3).join('/')
    return ns && ns !== '_' ? `${ns}/${app}` : app
  }
  const nonEmpty = parts.filter(Boolean)
  if (nonEmpty.length > 0) {
    const leaf = nonEmpty[nonEmpty.length - 1]
    return leaf.endsWith('.service') ? leaf.slice(0, -'.service'.length) : leaf
  }
  return s
}

export function formatDurationMs(ms: number | undefined | null): string {
  if (ms === undefined || ms === null || !Number.isFinite(ms)) return '-'
  if (ms <= 0) return '0ms'
  if (ms < 1) return `${(ms * 1000).toFixed(0)}µs`
  if (ms < 10) return `${ms.toFixed(2)}ms`
  if (ms < 1000) return `${ms.toFixed(1)}ms`
  return `${(ms / 1000).toFixed(2)}s`
}

export function formatRps(rps: number | undefined | null): string {
  if (rps === undefined || rps === null || !Number.isFinite(rps)) return '-'
  if (rps === 0) return '0 rps'
  if (rps < 0.01) return '<0.01 rps'
  if (rps < 10) return `${rps.toFixed(2)} rps`
  return `${rps.toFixed(1)} rps`
}

export interface ApplicationNamespaceGroup {
  key: string
  label: string
  items: CorootApplicationItem[]
  critical: number
  warning: number
  ok: number
}

export function groupApplicationsByNamespace(
  items: readonly CorootApplicationItem[],
): ApplicationNamespaceGroup[] {
  const map = new Map<string, ApplicationNamespaceGroup>()
  for (const item of items) {
    const key = item.namespace || (item.external ? '__external__' : '__host__')
    const label = item.namespace || (item.external ? '外部网络依赖' : '宿主机 / 集群级')
    let grp = map.get(key)
    if (!grp) {
      grp = { key, label, items: [], critical: 0, warning: 0, ok: 0 }
      map.set(key, grp)
    }
    grp.items.push(item)
    if (item.status === 'critical') grp.critical++
    else if (item.status === 'warning') grp.warning++
    else if (item.status === 'ok') grp.ok++
  }
  return Array.from(map.values()).toSorted((a, b) => {
    if ((a.critical > 0) !== (b.critical > 0)) return a.critical > 0 ? -1 : 1
    if (a.critical !== b.critical) return b.critical - a.critical
    if ((a.warning > 0) !== (b.warning > 0)) return a.warning > 0 ? -1 : 1
    if (a.warning !== b.warning) return b.warning - a.warning
    return a.label.localeCompare(b.label)
  })
}

export function sortMicroTopologyPeers<
  T extends { node: CorootMapNode; edge: CorootMapEdge },
>(peers: readonly T[]): T[] {
  return peers.toSorted((a, b) => {
    const aSev = Math.min(statusSeverityRank(a.edge.status), statusSeverityRank(a.node.status))
    const bSev = Math.min(statusSeverityRank(b.edge.status), statusSeverityRank(b.node.status))
    if (aSev !== bSev) return aSev - bSev

    const aRps = a.edge.rps ?? 0
    const bRps = b.edge.rps ?? 0
    if (aRps !== bRps) return bRps - aRps

    const aBytes = (a.edge.txBytesPerSec ?? 0) + (a.edge.rxBytesPerSec ?? 0)
    const bBytes = (b.edge.txBytesPerSec ?? 0) + (b.edge.rxBytesPerSec ?? 0)
    if (aBytes !== bBytes) return bBytes - aBytes

    if (a.edge.weight !== b.edge.weight) return b.edge.weight - a.edge.weight
    return a.node.name.localeCompare(b.node.name)
  })
}

export type RuntimeIconKey =
  | 'java' | 'go' | 'python' | 'nodejs' | 'rust' | 'dotnet' | 'php' | 'ruby'
  | 'nginx' | 'haproxy' | 'envoy' | 'traefik'
  | 'mysql' | 'postgres' | 'redis' | 'valkey' | 'memcached' | 'mongodb' | 'clickhouse' | 'influxdb' | 'elasticsearch' | 'minio'
  | 'kafka' | 'rabbitmq' | 'nats' | 'nacos' | 'etcd'
  | 'prometheus' | 'grafana' | 'victoriametrics' | 'victorialogs' | 'coroot'
  | 'kubernetes' | 'docker' | 'systemd' | 'external' | 'k8s'

export interface TechSpec { iconKey: RuntimeIconKey; short: string; label: string; accent: string; bg: string }
export interface ResolveTechSpecInput { icon?: string; techName?: string; runtimeKind?: string; name?: string; kind?: string; external?: boolean }

type ToneTuple = readonly [accent: string, bg: string]
const T_HIGH: ToneTuple = ['var(--cds-high)', 'var(--cds-tint-high)']
const T_INFO: ToneTuple = ['var(--cds-info)', 'var(--cds-tint-info)']
const T_WARN: ToneTuple = ['var(--cds-warning)', 'var(--cds-tint-warning)']
const T_OK: ToneTuple = ['var(--cds-success)', 'var(--cds-tint-success)']
const T_ERR: ToneTuple = ['var(--cds-error)', 'var(--cds-tint-error)']
const T_CYAN: ToneTuple = ['var(--cds-series-cyan)', 'var(--cds-tint-cyan)']
const T_PURPLE: ToneTuple = ['var(--cds-series-purple)', 'var(--cds-tint-purple)']
const T_MUTED: ToneTuple = ['var(--cds-text-secondary)', 'var(--cds-alpha-2)']

interface RuntimeDef { key: RuntimeIconKey; short: string; label: string; tone: ToneTuple; aliases: readonly string[]; boundary?: readonly string[] }

const RUNTIME_DEFS: readonly RuntimeDef[] = [
  { key: 'victorialogs', short: 'VL', label: 'VictoriaLogs', tone: T_CYAN, aliases: ['victorialogs', 'victoria-logs', 'vlogs'] },
  { key: 'victoriametrics', short: 'VM', label: 'VictoriaMetrics', tone: T_PURPLE, aliases: ['victoriametrics', 'victoria-metrics', 'vmagent', 'vmstorage', 'vmselect', 'vminsert', 'vmalert'] },
  { key: 'coroot', short: 'CRT', label: 'Coroot', tone: T_HIGH, aliases: ['coroot', 'coroot-node-agent', 'coroot-cluster-agent'] },
  { key: 'prometheus', short: 'PRM', label: 'Prometheus', tone: T_HIGH, aliases: ['prometheus', 'alertmanager'], boundary: ['prometheus', 'alertmanager', 'node-exporter', 'node_exporter'] },
  { key: 'grafana', short: 'GRF', label: 'Grafana', tone: T_WARN, aliases: ['grafana'] },
  { key: 'valkey', short: 'VLK', label: 'Valkey', tone: T_CYAN, aliases: ['valkey'] },
  { key: 'redis', short: 'RDS', label: 'Redis', tone: T_ERR, aliases: ['redis', 'keydb', 'redis-sentinel', 'redis-cluster'] },
  { key: 'memcached', short: 'MCD', label: 'Memcached', tone: T_OK, aliases: ['memcached'] },
  { key: 'mongodb', short: 'MGO', label: 'MongoDB', tone: T_OK, aliases: ['mongodb', 'mongo', 'mongod', 'mongos'] },
  { key: 'clickhouse', short: 'CH', label: 'ClickHouse', tone: T_WARN, aliases: ['clickhouse', 'clickhouse-server'] },
  { key: 'influxdb', short: 'IFX', label: 'InfluxDB', tone: T_CYAN, aliases: ['influxdb', 'influxd'] },
  { key: 'elasticsearch', short: 'ES', label: 'Elasticsearch', tone: T_WARN, aliases: ['elasticsearch', 'elastic', 'opensearch'] },
  { key: 'minio', short: 'S3', label: 'MinIO / RustFS', tone: T_ERR, aliases: ['minio', 'rustfs'] },
  { key: 'postgres', short: 'PG', label: 'PostgreSQL', tone: T_INFO, aliases: ['postgres', 'postgresql', 'pg', 'timescaledb', 'pgbouncer'] },
  { key: 'mysql', short: 'SQL', label: 'MySQL', tone: T_WARN, aliases: ['mysql', 'mariadb', 'percona', 'tidb'] },
  { key: 'kafka', short: 'KFK', label: 'Kafka', tone: T_HIGH, aliases: ['kafka', 'redpanda'] },
  { key: 'rabbitmq', short: 'RMQ', label: 'RabbitMQ', tone: T_HIGH, aliases: ['rabbitmq', 'amqp'] },
  { key: 'nats', short: 'NTS', label: 'NATS', tone: T_CYAN, aliases: ['nats'] },
  { key: 'nacos', short: 'NCS', label: 'Nacos', tone: T_INFO, aliases: ['nacos'] },
  { key: 'etcd', short: 'ETC', label: 'etcd', tone: T_INFO, aliases: ['etcd'] },
  { key: 'nginx', short: 'NGX', label: 'Nginx', tone: T_OK, aliases: ['nginx', 'openresty', 'ingress-nginx'] },
  { key: 'haproxy', short: 'HAP', label: 'HAProxy', tone: T_INFO, aliases: ['haproxy'] },
  { key: 'envoy', short: 'ENV', label: 'Envoy', tone: T_PURPLE, aliases: ['envoy', 'istio-proxy'] },
  { key: 'traefik', short: 'TFK', label: 'Traefik', tone: T_CYAN, aliases: ['traefik'] },
  { key: 'kubernetes', short: 'K8S', label: 'Kubernetes', tone: T_INFO, aliases: ['kubernetes', 'k8s', 'kubelet', 'kube-apiserver', 'kube-controller-manager', 'kube-scheduler', 'kube-proxy', 'coredns', 'argocd'] },
  { key: 'docker', short: 'DCK', label: 'Docker', tone: T_INFO, aliases: ['docker', 'containerd', 'cri-o'] },
  { key: 'systemd', short: 'SYS', label: 'Systemd / 宿主机服务', tone: T_MUTED, aliases: ['systemd', 'hostservice'] },
  { key: 'external', short: 'EXT', label: '外部端点', tone: T_INFO, aliases: ['external', 'externalservice', 'internet'] },
  { key: 'java', short: 'JVM', label: 'Java / JVM', tone: T_HIGH, aliases: ['java', 'jvm', 'openjdk', 'spring', 'springboot', 'spring-boot', 'tomcat', 'arthas'] },
  { key: 'go', short: 'GO', label: 'Go', tone: T_INFO, aliases: ['go', 'golang'] },
  { key: 'python', short: 'PY', label: 'Python', tone: T_WARN, aliases: ['python', 'python3', 'uvicorn', 'gunicorn', 'django', 'flask', 'fastapi'] },
  { key: 'nodejs', short: 'JS', label: 'Node.js', tone: T_OK, aliases: ['nodejs', 'node', 'node.js', 'node_js', 'javascript', 'typescript', 'nestjs', 'nextjs', 'nuxt', 'expressjs'], boundary: ['nodejs', 'node.js', 'node_js', 'nestjs', 'nextjs', 'nuxt', 'expressjs'] },
  { key: 'rust', short: 'RS', label: 'Rust', tone: T_HIGH, aliases: ['rust', 'cargo', 'tokio', 'actix'] },
  { key: 'dotnet', short: '.NET', label: '.NET', tone: T_INFO, aliases: ['dotnet', '.net', 'csharp', 'c#', 'aspnet', 'asp.net'] },
  { key: 'php', short: 'PHP', label: 'PHP', tone: T_PURPLE, aliases: ['php', 'php-fpm', 'laravel', 'symfony'] },
  { key: 'ruby', short: 'RB', label: 'Ruby', tone: T_ERR, aliases: ['ruby', 'rails', 'puma', 'sidekiq'] },
  { key: 'k8s', short: 'K8S', label: '容器服务', tone: T_MUTED, aliases: [] },
]

const TECH_SPEC_BY_KEY = new Map<RuntimeIconKey, TechSpec>(
  RUNTIME_DEFS.map((d) => [d.key, { iconKey: d.key, short: d.short, label: d.label, accent: d.tone[0], bg: d.tone[1] }]),
)

const CANONICAL_ALIAS_MAP = new Map<string, RuntimeIconKey>()
const BOUNDARY_RULES: Array<{ key: RuntimeIconKey; pattern: RegExp }> = []
for (const def of RUNTIME_DEFS) {
  for (const alias of def.aliases) CANONICAL_ALIAS_MAP.set(alias, def.key)
  const terms = def.boundary ?? def.aliases
  if (terms.length > 0) {
    const escaped = terms.map((t) => t.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|')
    BOUNDARY_RULES.push({ key: def.key, pattern: new RegExp(`(?:^|[^a-z0-9])(${escaped})(?:$|[^a-z0-9])`, 'i') })
  }
}

const GENERIC_ICON_NAMES = new Set(['', 'service', 'application', 'unknown', 'generic'])

function buildTechSpec(iconKey: RuntimeIconKey, fallbackLabel?: string): TechSpec {
  const base = TECH_SPEC_BY_KEY.get(iconKey)!
  return iconKey === 'k8s' && fallbackLabel ? { ...base, label: fallbackLabel } : base
}

function matchBoundary(raw: string | undefined, allowBareNode: boolean): RuntimeIconKey | null {
  const trimmed = (raw ?? '').trim().toLowerCase()
  if (!trimmed || GENERIC_ICON_NAMES.has(trimmed)) return null
  for (const rule of BOUNDARY_RULES) {
    if (rule.pattern.test(trimmed)) return rule.key
  }
  if (allowBareNode && /(?:^|[^a-z0-9])node(?:$|[^a-z0-9])/i.test(trimmed)) return 'nodejs'
  return null
}

export function resolveTechSpec(input: ResolveTechSpecInput): TechSpec {
  for (const raw of [input.runtimeKind, input.icon, input.techName]) {
    const norm = (raw ?? '').trim().toLowerCase()
    if (!norm || GENERIC_ICON_NAMES.has(norm)) continue
    const exact = CANONICAL_ALIAS_MAP.get(norm)
    if (exact) return buildTechSpec(exact)
  }

  if (input.external) return buildTechSpec('external')

  const nameNorm = (input.name ?? '').trim().toLowerCase()
  if (nameNorm && !GENERIC_ICON_NAMES.has(nameNorm)) {
    const exactName = CANONICAL_ALIAS_MAP.get(nameNorm)
    if (exactName && (exactName !== 'nodejs' || nameNorm === 'nodejs')) {
      return buildTechSpec(exactName)
    }
  }

  // 边界正则兜底（绝不使用裸 .includes('go') / .includes('pg') / .includes('node')）
  for (const raw of [input.runtimeKind, input.icon, input.techName]) {
    const m = matchBoundary(raw, true)
    if (m) return buildTechSpec(m)
  }
  const nameMatch = matchBoundary(input.name, false)
  if (nameMatch) return buildTechSpec(nameMatch)

  const kindNorm = (input.kind ?? '').trim().toLowerCase()
  if (kindNorm === 'externalservice') return buildTechSpec('external')
  if (kindNorm === 'hostservice') return buildTechSpec('systemd')

  const fallbackLabel = input.techName || input.name || input.icon || input.kind || '容器服务'
  return buildTechSpec('k8s', fallbackLabel)
}

export const MICRO_TOPOLOGY_COLLAPSED_LIMIT = 8
export const MICRO_TOPOLOGY_MAX_EXPAND_EXTRA = 8

export interface MicroTopologyPeerSlice<T> {
  visibleItems: T[]
  extraCount: number
  canExpandInline: boolean
  isExpanded: boolean
}

export function sliceMicroTopologyPeers<T>(
  items: readonly T[],
  expanded: boolean,
  collapsedLimit: number = MICRO_TOPOLOGY_COLLAPSED_LIMIT,
  maxExpandExtra: number = MICRO_TOPOLOGY_MAX_EXPAND_EXTRA,
): MicroTopologyPeerSlice<T> {
  const extraCount = Math.max(0, items.length - collapsedLimit)
  const canExpandInline = extraCount > 0 && extraCount <= maxExpandExtra
  const isExpanded = Boolean(expanded && canExpandInline)
  return {
    visibleItems: isExpanded ? items.slice() : items.slice(0, collapsedLimit),
    extraCount,
    canExpandInline,
    isExpanded,
  }
}
