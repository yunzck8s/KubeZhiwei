// 服务地图页面状态：数据请求、过滤、聚焦、分组、选中与一次性刷新（从 views/ServiceMap.tsx 拆出，R4-APM-ML2）。
// 不含任何渲染；页面与子组件通过返回值读写。
import { useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { getCorootServiceMap } from '../../api/coroot'
import type { CorootMapEdge, CorootMapNode } from '../../api/coroot'
import { useApp } from '../../context/AppContext'
import { useApi } from '../../hooks/useApi'
import { useDebouncedValue } from '../../hooks/useDebouncedValue'
import { consumeOneShotNoCache, type ManualRefreshTracker } from '../../lib/manualRefresh'
import {
  buildWorkloadLogsHref,
  parseApmTimePreset,
  presetToCorootFrom,
  resolveEffectiveApmNamespace,
} from './apmModel'
import type { ApmTimePreset, BlastRadiusMode } from './apmModel'
import {
  buildFilteredServiceMapGraph,
  buildServiceGroupGraph,
  extractEgoSubgraph,
  isInfraOrMonitoringNoise,
  L1_AUTO_GROUP_NODE_THRESHOLD,
} from './serviceMapGrouping'
import type { MapExploreMode, MapGroupBy, ServiceGroupNode } from './serviceMapGrouping'
import type { EgoState, MapScopeMode, MapViewMode } from './serviceMapPageModel'

export function useServiceMapModel() {
  const [searchParams, setSearchParams] = useSearchParams()
  const { cluster, clusterLabel, namespace: globalNamespace, refreshToken, resolvedTheme } = useApp()

  const timePreset: ApmTimePreset = parseApmTimePreset(searchParams.get('from'))
  const corootFrom = presetToCorootFrom(timePreset)
  const urlFocus = (searchParams.get('focus') ?? '').trim()

  const [manualExploreMode, setManualExploreMode] = useState<'group' | 'canvas' | null>(null)
  const [manualViewMode, setManualViewMode] = useState<MapViewMode | null>(null)
  const [groupBy, setGroupBy] = useState<MapGroupBy>('namespace')
  const [expandedGroupKeys, setExpandedGroupKeys] = useState<Set<string>>(() => new Set())
  const [egoState, setEgoState] = useState<EgoState | null>(null)

  const [scopeMode, setScopeMode] = useState<MapScopeMode>('business')
  const [localNsOverride, setLocalNsOverride] = useState<string | null>(null)
  const [onlyIssues, setOnlyIssues] = useState(false)
  const [hideExternal, setHideExternal] = useState(true)
  const [hideInfraNoise, setHideInfraNoise] = useState(true)
  const [hideIsolated, setHideIsolated] = useState(true)
  const [minRps, setMinRps] = useState<number>(0)
  const [errorOnlyPaths, setErrorOnlyPaths] = useState(false)
  const [blastMode, setBlastMode] = useState<BlastRadiusMode>('1hop')
  const [searchInput, setSearchInput] = useState('')
  const [selectedNodeId, setSelectedNodeId] = useState<string>(urlFocus)
  const [selectedGroupId, setSelectedGroupId] = useState<string>('')
  const [hoveredGroupId, setHoveredGroupId] = useState<string>('')

  const [isolatedDrawerOpen, setIsolatedDrawerOpen] = useState(false)
  const [isolatedSearch, setIsolatedSearch] = useState('')
  const [forceRefreshSeq, setForceRefreshSeq] = useState(0)
  const manualRefreshRef = useRef<ManualRefreshTracker | null>(null)
  const [flyToRequest, setFlyToRequest] = useState<{ nodeId: string; seq: number } | null>(
    urlFocus ? { nodeId: urlFocus, seq: 1 } : null,
  )

  const [prevCluster, setPrevCluster] = useState(cluster)
  if (prevCluster !== cluster) {
    setPrevCluster(cluster)
    setManualExploreMode(null)
    setManualViewMode(null)
    setEgoState(null)
    setExpandedGroupKeys(new Set())
    setSelectedGroupId('')
  }

  // DESIGN.md 范式四.1：跨集群/全局命名空间切换在渲染期同步清空状态
  const envKey = `${cluster}/${globalNamespace}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setLocalNsOverride(null)
    setSelectedNodeId('')
    setSelectedGroupId('')
    setEgoState(null)
    setExpandedGroupKeys(new Set())
    setSearchInput('')
  }

  const [prevUrlFocus, setPrevUrlFocus] = useState(urlFocus)
  if (prevUrlFocus !== urlFocus) {
    setPrevUrlFocus(urlFocus)
    setSelectedNodeId(urlFocus)
    if (urlFocus) setFlyToRequest((prev) => ({ nodeId: urlFocus, seq: (prev?.seq ?? 0) + 1 }))
  }

  const triggerFlyTo = (nodeId: string) => {
    if (!nodeId) return
    setFlyToRequest((prev) => ({ nodeId, seq: (prev?.seq ?? 0) + 1 }))
  }

  const selectMapNode = (nextId: string, shouldFly = false) => {
    setSelectedNodeId(nextId)
    if (nextId) setSelectedGroupId('')
    setPrevUrlFocus(nextId)
    const nextParams = new URLSearchParams(searchParams)
    if (nextId) nextParams.set('focus', nextId)
    else nextParams.delete('focus')
    setSearchParams(nextParams, { replace: true })
    if (nextId && shouldFly) triggerFlyTo(nextId)
  }

  const debouncedSearch = useDebouncedValue(searchInput, 180)
  const mapApi = useApi(
    () =>
      getCorootServiceMap({
        cluster,
        from: corootFrom,
        refresh: consumeOneShotNoCache(manualRefreshRef, 'map', forceRefreshSeq),
      }),
    [cluster, corootFrom, refreshToken, forceRefreshSeq],
    { resetKey: cluster },
  )

  const availableNamespaces = useMemo(() => mapApi.data?.namespaces ?? [], [mapApi.data])
  const effectiveNamespace = useMemo(
    () => resolveEffectiveApmNamespace(localNsOverride, globalNamespace, availableNamespaces),
    [localNsOverride, globalNamespace, availableNamespaces],
  )
  const nodesById = useMemo(() => {
    const m = new Map<string, CorootMapNode>()
    for (const n of mapApi.data?.nodes ?? []) m.set(n.id, n)
    return m
  }, [mapApi.data])

  // 注意：selectedNodeId 绝不进入 baseSubgraph / subgraph 依赖，避免点击节点触发 O(48*N^2) 全图重排！
  const filterCommon = useMemo(
    () => ({
      scope: scopeMode,
      namespaceFilter: effectiveNamespace,
      hideExternal,
      hideInfraNoise,
      hideIsolated,
      minRps,
      errorOnlyPaths,
      search: debouncedSearch,
      pinnedFocusNodeId: urlFocus,
      expandedGroupKeys,
      groupBy,
    }),
    [scopeMode, effectiveNamespace, hideExternal, hideInfraNoise, hideIsolated, minRps, errorOnlyPaths, debouncedSearch, urlFocus, expandedGroupKeys, groupBy],
  )

  const baseSubgraph = useMemo(
    () => buildFilteredServiceMapGraph(mapApi.data?.nodes ?? [], mapApi.data?.edges ?? [], { ...filterCommon, onlyIssues: false }),
    [mapApi.data, filterCommon],
  )

  const baseIssueCount = useMemo(() => {
    let count = 0
    for (const n of baseSubgraph.nodes) if (n.status === 'critical' || n.status === 'warning') count++
    for (const e of baseSubgraph.edges) if (e.status === 'critical' || e.status === 'warning') count++
    return count
  }, [baseSubgraph])

  const subgraph = useMemo(
    () =>
      onlyIssues
        ? buildFilteredServiceMapGraph(mapApi.data?.nodes ?? [], mapApi.data?.edges ?? [], { ...filterCommon, onlyIssues: true })
        : baseSubgraph,
    [onlyIssues, baseSubgraph, mapApi.data, filterCommon],
  )

  const egoSubgraph = useMemo(() => {
    if (!egoState || !nodesById.has(egoState.centerId)) return null
    const rawNodes = mapApi.data?.nodes ?? []
    const rawEdges = mapApi.data?.edges ?? []
    const filteredNodes = rawNodes.filter((n) => n.id === egoState.centerId || (!(hideExternal && n.external) && !(hideInfraNoise && isInfraOrMonitoringNoise(n))))
    const allowed = new Set(filteredNodes.map((n) => n.id))
    const filteredEdges = rawEdges.filter((e) => allowed.has(e.source) && allowed.has(e.target) && !(hideInfraNoise && e.is_infra_noise))
    return extractEgoSubgraph(filteredNodes, filteredEdges, egoState.centerId, egoState.hops)
  }, [egoState, mapApi.data, nodesById, hideExternal, hideInfraNoise])

  const effectiveExploreMode: MapExploreMode = egoSubgraph
    ? 'ego'
    : manualExploreMode ??
      (subgraph.nodes.length > L1_AUTO_GROUP_NODE_THRESHOLD && !effectiveNamespace && expandedGroupKeys.size === 0 ? 'group' : 'canvas')

  const groupGraph = useMemo(
    () => (effectiveExploreMode === 'group' ? buildServiceGroupGraph(subgraph.nodes, subgraph.edges, groupBy) : null),
    [effectiveExploreMode, subgraph.nodes, subgraph.edges, groupBy],
  )

  const groupColumnsList = useMemo(() => {
    if (!groupGraph) return []
    return [
      ...groupGraph.columns.map((c) => ({ key: `col-${c.index}`, title: `调用层级 L${c.index}`, groups: c.groups })),
      ...(groupGraph.isolatedGroups.length > 0
        ? [{ key: 'col-iso', title: '组内独立集群', groups: groupGraph.isolatedGroups }]
        : []),
    ]
  }, [groupGraph])

  const selectedGroup = useMemo(
    () => (groupGraph && selectedGroupId ? groupGraph.groups.find((g) => g.id === selectedGroupId) ?? null : null),
    [groupGraph, selectedGroupId],
  )

  const selectedNode = selectedNodeId ? nodesById.get(selectedNodeId) ?? null : null
  const effectiveClusterKey = mapApi.data?.cluster || clusterLabel || cluster || 'default'
  const effectiveViewMode: MapViewMode =
    manualViewMode ?? (subgraph.nodes.length > L1_AUTO_GROUP_NODE_THRESHOLD ? 'canvas2d' : 'columns')

  const fitKey = [
    effectiveClusterKey, effectiveExploreMode, scopeMode, effectiveNamespace,
    onlyIssues ? '1' : '0', hideExternal ? '1' : '0', hideInfraNoise ? '1' : '0', hideIsolated ? '1' : '0',
    minRps, errorOnlyPaths ? '1' : '0', debouncedSearch, Array.from(expandedGroupKeys).join(','),
  ].join('|')

  const selectedNodeLogsHref =
    selectedNode && !selectedNode.external && selectedNode.namespace && selectedNode.namespace !== '_'
      ? buildWorkloadLogsHref({ namespace: selectedNode.namespace, app: selectedNode.name })
      : null

  const { upstreamPeers, downstreamPeers } = useMemo(() => {
    if (!selectedNode) return { upstreamPeers: [], downstreamPeers: [] }
    const up: Array<{ peer: CorootMapNode; edge: CorootMapEdge }> = []
    const down: Array<{ peer: CorootMapNode; edge: CorootMapEdge }> = []
    for (const e of mapApi.data?.edges ?? []) {
      if (e.target === selectedNode.id) {
        const p = nodesById.get(e.source)
        if (p) up.push({ peer: p, edge: e })
      } else if (e.source === selectedNode.id) {
        const p = nodesById.get(e.target)
        if (p) down.push({ peer: p, edge: e })
      }
    }
    return { upstreamPeers: up, downstreamPeers: down }
  }, [selectedNode, mapApi.data, nodesById])

  const enterEgoFocus = (nodeId: string, hops: 1 | 2 = egoState?.hops ?? 1) => {
    if (!nodeId || !nodesById.has(nodeId)) return
    setEgoState((prev) => {
      if (!prev) return { centerId: nodeId, hops, history: [] }
      if (prev.centerId === nodeId) return { ...prev, hops }
      return { centerId: nodeId, hops, history: [...prev.history.slice(-11), prev.centerId] }
    })
    selectMapNode(nodeId, true)
  }

  const popEgoHistory = () => {
    if (!egoState || egoState.history.length === 0) return
    const nextCenter = egoState.history[egoState.history.length - 1]
    setEgoState({ centerId: nextCenter, hops: egoState.hops, history: egoState.history.slice(0, -1) })
    selectMapNode(nextCenter, true)
  }

  const drillIntoGroup = (group: ServiceGroupNode) => {
    setSelectedGroupId('')
    if (group.groupBy === 'namespace') {
      if (group.key === '__external__') setHideExternal(false)
      else if (group.key !== '__cluster__') setLocalNsOverride(group.key)
      setManualExploreMode('canvas')
      return
    }
    setExpandedGroupKeys(new Set([group.key]))
    setManualExploreMode('canvas')
  }

  const handleSearchEnter = () => {
    const kw = searchInput.trim().toLowerCase()
    if (!kw) return
    const match =
      subgraph.nodes.find((n) => n.name.toLowerCase() === kw) ??
      subgraph.nodes.find((n) => n.name.toLowerCase().includes(kw)) ??
      (mapApi.data?.nodes ?? []).find((n) => n.name.toLowerCase().includes(kw))
    if (match) selectMapNode(match.id, true)
  }

  const handleTimeChange = (next: ApmTimePreset) => {
    const nextParams = new URLSearchParams(searchParams)
    nextParams.set('from', next)
    setSearchParams(nextParams, { replace: true })
  }

  const filteredIsolatedNodes = useMemo(() => {
    const kw = isolatedSearch.trim().toLowerCase()
    if (!kw) return subgraph.isolatedNodes
    return subgraph.isolatedNodes.filter(
      (n) => n.name.toLowerCase().includes(kw) || n.namespace.toLowerCase().includes(kw) || n.kind.toLowerCase().includes(kw),
    )
  }, [subgraph.isolatedNodes, isolatedSearch])

  const isInitialLoading = mapApi.loading && !mapApi.data
  const metricsMissing =
    Boolean(mapApi.data) && mapApi.data!.metricsReady === false && (mapApi.data!.nodes?.length ?? 0) === 0

  return {
    cluster,
    resolvedTheme,
    timePreset,
    handleTimeChange,
    setManualViewMode,
    setManualExploreMode,
    effectiveExploreMode,
    effectiveViewMode,
    egoState,
    setEgoState,
    egoSubgraph,
    selectedNodeId,
    selectedNode,
    selectedGroup,
    selectedGroupId,
    setSelectedGroupId,
    hoveredGroupId,
    setHoveredGroupId,
    selectMapNode,
    enterEgoFocus,
    popEgoHistory,
    drillIntoGroup,
    nodesById,
    mapApi,
    setForceRefreshSeq,
    subgraph,
    baseSubgraph,
    baseIssueCount,
    onlyIssues,
    setOnlyIssues,
    errorOnlyPaths,
    setErrorOnlyPaths,
    hideExternal,
    setHideExternal,
    hideInfraNoise,
    setHideInfraNoise,
    hideIsolated,
    setHideIsolated,
    setScopeMode,
    minRps,
    setMinRps,
    blastMode,
    setBlastMode,
    searchInput,
    setSearchInput,
    handleSearchEnter,
    effectiveNamespace,
    availableNamespaces,
    setLocalNsOverride,
    expandedGroupKeys,
    setExpandedGroupKeys,
    groupBy,
    setGroupBy,
    groupGraph,
    groupColumnsList,
    isolatedDrawerOpen,
    setIsolatedDrawerOpen,
    isolatedSearch,
    setIsolatedSearch,
    filteredIsolatedNodes,
    flyToRequest,
    effectiveClusterKey,
    fitKey,
    selectedNodeLogsHref,
    upstreamPeers,
    downstreamPeers,
    isInitialLoading,
    metricsMissing,
  }
}

export type ServiceMapModel = ReturnType<typeof useServiceMapModel>
