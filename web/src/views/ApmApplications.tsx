import { useCallback, useMemo } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { AppWindow, Bug, BellRing, Network, TriangleAlert, Waypoints } from 'lucide-react'
import type { CorootApplicationItem } from '../api/coroot'
import { useApp } from '../context/AppContext'
import { ListCard, ResourceToolbar } from '../components/list'
import { CdsButton, CdsKpiCard, EmptyState, ErrorState, PageHeader, SegmentedControl } from '../components/ui'
import { DataTable } from '../components/ui/data-table'
import { Pagination } from '../components/ui/pagination'
import { Select } from '../components/ui/select'
import { Switch } from '../components/ui/switch'
import { SimpleTooltip } from '../components/ui/tooltip'
import { ALL_NAMESPACES_SENTINEL, parseApmTimePreset, presetToCorootFrom } from './apm/apmModel'
import type { ApmAppScopeFilter, ApmAppStatusFilter, ApmTimePreset } from './apm/apmModel'
import { ApmTimeRangeBar, CorootDisconnectedCard } from './apm/ApmToolbarExtras'
import { APP_TABLE_MIN_WIDTH, buildAppColumns } from './apm/appTableColumns'
import { GroupedAppsTable } from './apm/GroupedAppsTable'
import { useApmApplicationsModel } from './apm/useApmApplicationsModel'

export function ApmApplications() {
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const { cluster } = useApp()

  const timePreset: ApmTimePreset = parseApmTimePreset(searchParams.get('from'))
  const corootFrom = presetToCorootFrom(timePreset)

  const {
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
  } = useApmApplicationsModel(corootFrom)

  const updateTimePreset = (next: ApmTimePreset) => {
    const nextParams = new URLSearchParams(searchParams)
    nextParams.set('from', next)
    setSearchParams(nextParams, { replace: true })
  }

  const openAppDetail = useCallback(
    (item: CorootApplicationItem, reportTab?: string) => {
      const qs = new URLSearchParams()
      qs.set('from', timePreset)
      if (reportTab) qs.set('report', reportTab)
      navigate(`/apm/applications/${encodeURIComponent(item.id)}?${qs.toString()}`)
    },
    [navigate, timePreset],
  )

  const columns = useMemo(
    () => buildAppColumns({ cluster, timePreset, openAppDetail, navigate }),
    [cluster, timePreset, openAppDetail, navigate],
  )

  return (
    <div className="cds-page-enter">
      <PageHeader
        title="应用全景"
        right={
          <div className="flex flex-wrap items-center gap-2">
            <ApmTimeRangeBar value={timePreset} onChange={updateTimePreset} />
            <SimpleTooltip title="打开分层列拓扑与 2D 全景服务地图">
              <CdsButton
                size="sm"
                variant="secondary"
                icon={<Network size={14} aria-hidden="true" />}
                onClick={() => navigate(`/apm/service-map?from=${encodeURIComponent(timePreset)}`)}
              >
                服务地图
              </CdsButton>
            </SimpleTooltip>
            <SimpleTooltip title="打开双通道链路追踪工作台">
              <CdsButton
                size="sm"
                variant="secondary"
                icon={<Waypoints size={14} aria-hidden="true" />}
                onClick={() => navigate(`/apm/traces?from=${encodeURIComponent(timePreset)}`)}
              >
                链路追踪
              </CdsButton>
            </SimpleTooltip>
          </div>
        }
      />

      {metricsDisconnected ? (
        <CorootDisconnectedCard
          status={{
            cluster,
            connected: false,
            metricsReady: false,
            metricsError: appsApi.data?.metricsError,
            clickhouseReady: appsApi.data?.clickhouseReady ?? false,
            profileIngestUrl: 'http://kubea-service.default.svc:19191/v1/profiles',
            nodeAgentNodes: 0,
            applicationsCount: 0,
            projects: [],
          }}
          onRetry={triggerManualRefresh}
        />
      ) : (
        <>
          <div className="mb-3.5 grid gap-3" style={{ gridTemplateColumns: 'repeat(auto-fit, minmax(190px, 1fr))' }}>
            <CdsKpiCard
              label="纳管服务总数"
              value={summary?.total ?? 0}
              sub={effectiveNamespace ? `命名空间 ${effectiveNamespace}` : '全集群发现范围'}
              icon={<AppWindow size={13} aria-hidden="true" />}
              loading={isInitialLoading}
              onClick={() => {
                setStatusFilter('all')
                setPage(1)
              }}
            />
            <CdsKpiCard
              label="严重异常 (Critical)"
              value={summary?.critical ?? 0}
              sub="SLO 违约 / 副本不可用 / OOM"
              icon={<BellRing size={13} aria-hidden="true" />}
              accentColor={(summary?.critical ?? 0) > 0 ? 'var(--cds-error)' : undefined}
              valueColor={(summary?.critical ?? 0) > 0 ? 'var(--cds-error)' : undefined}
              loading={isInitialLoading}
              onClick={() => {
                setStatusFilter((prev) => (prev === 'critical' ? 'all' : 'critical'))
                setPage(1)
              }}
            />
            <CdsKpiCard
              label="警告关注 (Warning)"
              value={summary?.warning ?? 0}
              sub="CPU 限流 / 重传 / 水位偏高"
              icon={<TriangleAlert size={13} aria-hidden="true" />}
              accentColor={(summary?.warning ?? 0) > 0 ? 'var(--cds-warning)' : undefined}
              valueColor={(summary?.warning ?? 0) > 0 ? 'var(--cds-warning)' : undefined}
              loading={isInitialLoading}
              onClick={() => {
                setStatusFilter((prev) => (prev === 'warning' ? 'all' : 'warning'))
                setPage(1)
              }}
            />
            <CdsKpiCard
              label="日志报错应用"
              value={summary?.logErrors ?? 0}
              sub="窗口内检出 ERROR / FATAL"
              icon={<Bug size={13} aria-hidden="true" />}
              accentColor={(summary?.logErrors ?? 0) > 0 ? 'var(--cds-error)' : undefined}
              valueColor={(summary?.logErrors ?? 0) > 0 ? 'var(--cds-error)' : undefined}
              loading={isInitialLoading}
              onClick={() => {
                setStatusFilter((prev) => (prev === 'log_errors' ? 'all' : 'log_errors'))
                setPage(1)
              }}
            />
          </div>

          {appsApi.error && !appsApi.data ? (
            <ErrorState message={appsApi.error} retry={triggerManualRefresh} />
          ) : (
            <ListCard>
              <ResourceToolbar
                search={keyword}
                onSearchChange={(v) => {
                  setKeyword(v)
                  setPage(1)
                }}
                searchPlaceholder="搜索应用名、IP、端口、命名空间、技术栈…"
                searchWidth={256}
                statusPills={statusPills}
                statusValue={statusFilter}
                onStatusChange={(next) => {
                  setStatusFilter(next as ApmAppStatusFilter)
                  setPage(1)
                }}
                extraLeft={
                  <div className="flex flex-wrap items-center gap-2.5">
                    <div className="min-w-[156px]">
                      <Select
                        aria-label="命名空间筛选"
                        value={effectiveNamespace || ALL_NAMESPACES_SENTINEL}
                        onValueChange={(val) => {
                          if (val === null) return
                          setLocalNsOverride(val)
                          setPage(1)
                        }}
                        options={[
                          { value: ALL_NAMESPACES_SENTINEL, label: '全部命名空间' },
                          ...availableNamespaces.map((ns) => ({ value: ns, label: ns })),
                        ]}
                      />
                    </div>
                    <div className="flex items-center gap-1.5">
                      <Switch
                        size="sm"
                        aria-label="按命名空间分组"
                        checked={groupByNamespace}
                        onCheckedChange={(checked) => {
                          setGroupByNamespace(checked)
                          setPage(1)
                        }}
                      />
                      <span className="whitespace-nowrap text-footnote text-[var(--cds-text-secondary)]">按命名空间分组</span>
                    </div>
                  </div>
                }
                onRefresh={triggerManualRefresh}
                refreshing={appsApi.loading}
              />

              <div className="flex flex-wrap items-center justify-between gap-2 border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border-subtle)] bg-[var(--cds-surface-2)] px-3.5 py-2">
                <SegmentedControl<ApmAppScopeFilter>
                  aria-label="应用分层视角"
                  size="sm"
                  value={scopeFilter}
                  onChange={(val) => {
                    setScopeFilter(val)
                    setPage(1)
                  }}
                  options={[
                    { value: 'business', label: '核心业务', badge: scopeCounts.business },
                    { value: 'middleware', label: '中间件与数据', badge: scopeCounts.middleware },
                    { value: 'external', label: '外部依赖', badge: scopeCounts.external },
                    { value: 'infra', label: '基础设施与监控', badge: scopeCounts.infra },
                    { value: 'host', label: '宿主机服务', badge: scopeCounts.host },
                    { value: 'all', label: '全部', badge: scopeCounts.all },
                  ]}
                />
                {groupByNamespace && !isInitialLoading && (
                  <span className="text-caption tabular-nums text-[var(--cds-text-tertiary)]">
                    {nsGroups.length} 个分组 · 共 {filteredItems.length} 个服务
                  </span>
                )}
              </div>

              {!isInitialLoading && filteredItems.length === 0 ? (
                <EmptyState
                  title="当前条件下未匹配到应用"
                  hint={
                    scopeFilter !== 'all'
                      ? '当前聚焦特定服务分层，可切换至「全部」查看全集群发现的所有组件。'
                      : '可尝试切换命名空间或清空搜索关键词。'
                  }
                  action={
                    scopeFilter !== 'all' ? (
                      <CdsButton
                        size="sm"
                        variant="secondary"
                        onClick={() => {
                          setScopeFilter('all')
                          setPage(1)
                        }}
                      >
                        查看全部服务
                      </CdsButton>
                    ) : undefined
                  }
                />
              ) : (
                <>
                  {groupByNamespace && !isInitialLoading ? (
                    <GroupedAppsTable
                      columns={columns}
                      rows={groupedRows}
                      collapsedGroups={collapsedGroups}
                      onToggleGroup={toggleGroupCollapse}
                    />
                  ) : (
                    <DataTable<CorootApplicationItem>
                      columns={columns}
                      data={isInitialLoading ? [] : paged.items}
                      rowKey="id"
                      size="small"
                      tableLayout="fixed"
                      pagination={false}
                      isInitialLoading={isInitialLoading}
                      skeletonRows={10}
                      scroll={{ x: APP_TABLE_MIN_WIDTH }}
                    />
                  )}
                  {!groupByNamespace && !isInitialLoading && filteredItems.length > pageSize && (
                    <div className="flex justify-end px-4 py-3">
                      <Pagination
                        current={paged.page}
                        pageSize={pageSize}
                        total={paged.total}
                        showSizeChanger
                        pageSizeOptions={[15, 25, 50, 100]}
                        showTotal={(tot) => `共 ${tot} 个应用`}
                        onChange={(nextPage, nextSize) => {
                          setPage(nextPage)
                          setPageSize(nextSize)
                        }}
                      />
                    </div>
                  )}
                </>
              )}
            </ListCard>
          )}
        </>
      )}
    </div>
  )
}
