import { useMemo, useRef, useState } from 'react'
import { getCorootApplications } from '../../api/coroot'
import { useApp } from '../../context/AppContext'
import { useApi } from '../../hooks/useApi'
import { useDebouncedValue } from '../../hooks/useDebouncedValue'
import { paginateClient } from '../../lib/clientPaging'
import { consumeOneShotNoCache, type ManualRefreshTracker } from '../../lib/manualRefresh'
import type { StatusPillItem } from '../../components/list'
import {
  filterAndSortApplications,
  groupApplicationsByNamespace,
  resolveEffectiveApmNamespace,
  summarizeApplicationScopes,
  summarizeApplications,
} from './apmModel'
import type { ApmAppScopeFilter, ApmAppStatusFilter } from './apmModel'
import type { AppTableRow } from './apmApplicationsRows'

/** 应用全景列表的页面状态与派生数据（从 ApmApplications.tsx 搬出，逻辑未改）。 */
export function useApmApplicationsModel(corootFrom: string) {
  const { cluster, namespace: globalNamespace, refreshToken } = useApp()

  const [keyword, setKeyword] = useState('')
  const [statusFilter, setStatusFilter] = useState<ApmAppStatusFilter>('all')
  // 默认聚焦核心业务应用与入口网关，隔离中间件、外部端点、控制面与宿主机后台噪音
  const [scopeFilter, setScopeFilter] = useState<ApmAppScopeFilter>('business')
  const [groupByNamespace, setGroupByNamespace] = useState(false)
  const [collapsedGroups, setCollapsedGroups] = useState<Set<string>>(() => new Set())
  const [localNsOverride, setLocalNsOverride] = useState<string | null>(null)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(25)
  const [forceRefreshSeq, setForceRefreshSeq] = useState(0)
  const manualRefreshRef = useRef<ManualRefreshTracker | null>(null)

  // 渲染期同步环境重置（DESIGN.md 范式三.2：排在 useDebouncedValue 与 useApi 之前）
  const envKey = `${cluster}/${globalNamespace}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setLocalNsOverride(null)
    setPage(1)
  }

  const debouncedKeyword = useDebouncedValue(keyword)

  const appsApi = useApi(
    () =>
      getCorootApplications({
        cluster,
        from: corootFrom,
        refresh: consumeOneShotNoCache(manualRefreshRef, 'applications', forceRefreshSeq),
      }),
    [cluster, corootFrom, refreshToken, forceRefreshSeq],
    {
      resetKey: cluster,
    },
  )

  const triggerManualRefresh = () => {
    setForceRefreshSeq((s) => s + 1)
  }

  const isInitialLoading = appsApi.loading && !appsApi.data
  const metricsDisconnected =
    !isInitialLoading &&
    appsApi.data !== null &&
    appsApi.data !== undefined &&
    appsApi.data.metricsReady === false &&
    (appsApi.data.items ?? []).length === 0

  const availableNamespaces = useMemo(() => appsApi.data?.namespaces ?? [], [appsApi.data])
  const effectiveNamespace = useMemo(
    () => resolveEffectiveApmNamespace(localNsOverride, globalNamespace, availableNamespaces),
    [localNsOverride, globalNamespace, availableNamespaces],
  )

  const namespaceItems = useMemo(
    () =>
      filterAndSortApplications({
        items: appsApi.data?.items ?? [],
        search: '',
        statusFilter: 'all',
        categoryFilter: 'all',
        scopeFilter: 'all',
        namespaceFilter: effectiveNamespace,
      }),
    [appsApi.data, effectiveNamespace],
  )

  const scopeCounts = useMemo(
    () => summarizeApplicationScopes(namespaceItems),
    [namespaceItems],
  )

  // 先按分层范围 + 命名空间过滤出基线集合，使 KPI 与状态胶囊准确反映当前可见域且点击状态胶囊时计数不跳变
  const scopedItems = useMemo(
    () =>
      filterAndSortApplications({
        items: namespaceItems,
        search: '',
        statusFilter: 'all',
        categoryFilter: 'all',
        scopeFilter,
        namespaceFilter: '',
      }),
    [namespaceItems, scopeFilter],
  )

  const filteredItems = useMemo(
    () =>
      filterAndSortApplications({
        items: scopedItems,
        search: debouncedKeyword,
        statusFilter,
        categoryFilter: 'all',
        scopeFilter: 'all',
        namespaceFilter: '',
      }),
    [scopedItems, debouncedKeyword, statusFilter],
  )

  const nsGroups = useMemo(
    () => (groupByNamespace ? groupApplicationsByNamespace(filteredItems) : []),
    [groupByNamespace, filteredItems],
  )

  const groupedRows = useMemo<AppTableRow[]>(() => {
    if (!groupByNamespace) return []
    const rows: AppTableRow[] = []
    for (const group of nsGroups) {
      rows.push({ __rowKind: 'group', id: `__ns_group__:${group.key}`, group })
      if (!collapsedGroups.has(group.key)) {
        for (const item of group.items) rows.push(item)
      }
    }
    return rows
  }, [groupByNamespace, nsGroups, collapsedGroups])

  const paged = useMemo(
    () => paginateClient(filteredItems, page, pageSize),
    [filteredItems, page, pageSize],
  )

  const toggleGroupCollapse = (groupKey: string) => {
    setCollapsedGroups((prev) => {
      const next = new Set(prev)
      if (next.has(groupKey)) next.delete(groupKey)
      else next.add(groupKey)
      return next
    })
  }

  const summary = useMemo(
    () => (appsApi.data ? summarizeApplications(scopedItems) : undefined),
    [appsApi.data, scopedItems],
  )
  const statusPills: StatusPillItem[] = useMemo(() => {
    if (!summary) return []
    const pills: StatusPillItem[] = [
      { key: 'all', label: '全部', count: summary.total },
      { key: 'critical', label: '严重', count: summary.critical, tone: 'err' },
      { key: 'warning', label: '警告', count: summary.warning, tone: 'warn' },
      { key: 'log_errors', label: '日志报错', count: summary.logErrors, tone: 'err' },
      { key: 'ok', label: '正常', count: summary.ok, tone: 'ok' },
    ]
    if (summary.needsIntegration > 0) {
      pills.push({ key: 'needs_integration', label: '待完善集成', count: summary.needsIntegration, tone: 'info' })
    }
    return pills
  }, [summary])

  return {
    keyword,
    setKeyword,
    statusFilter,
    setStatusFilter,
    scopeFilter,
    setScopeFilter,
    groupByNamespace,
    setGroupByNamespace,
    collapsedGroups,
    setLocalNsOverride,
    page,
    setPage,
    pageSize,
    setPageSize,
    appsApi,
    triggerManualRefresh,
    isInitialLoading,
    metricsDisconnected,
    availableNamespaces,
    effectiveNamespace,
    scopeCounts,
    filteredItems,
    nsGroups,
    groupedRows,
    paged,
    toggleGroupCollapse,
    summary,
    statusPills,
  }
}
