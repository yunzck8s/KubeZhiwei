import { useState } from 'react'
import type { ActiveAlert, AlertReportSummary } from '../../api/alerts'
import { ResourceToolbar } from '../../components/list'
import { ListPager } from '../../components/resource/resourceParts'
import { CdsButton, EmptyState, ErrorState, Mono, SkeletonSweep } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { paginateClient } from '../../lib/clientPaging'
import { ActiveAlertGroups } from './ActiveAlertGroups'
import { ActiveAlertsFlatTable } from './ActiveAlertsFlatTable'
import { buildAlertStatusPills, hasActiveAlertFilters } from './activeAlertsModel'
import { buildAlertRowActions } from './alertRowActions'
import { buildAlertGroups } from './alertModel'
import type {
  AlertGroup,
  AlertPipelineCounts,
  AlertViewMode,
  KpiFilter,
  LabelChipFilter,
} from './alertModel'

export interface ActiveAlertsPanelProps {
  items: ActiveAlert[]
  filteredItems: ActiveAlert[]
  counts: AlertPipelineCounts
  loading: boolean
  hasLoadedOnce: boolean
  error: string | null
  retryingInSec: number
  retryAttempt: number
  onRetry: () => void
  viewMode: AlertViewMode
  kpiFilter: KpiFilter
  onKpiFilterChange: (next: KpiFilter) => void
  serviceFilter: string
  onClearServiceFilter: () => void
  labelFilters: LabelChipFilter[]
  onToggleLabelFilter: (name: string, value: string, equal: boolean) => void
  onRemoveLabelFilter: (idx: number) => void
  searchQuery: string
  onSearchChange: (q: string) => void
  onClearAllFilters: () => void
  selectedFingerprint: string | null
  onSelectAlert: (a: ActiveAlert) => void
  reportByAlertKey: Map<string, AlertReportSummary>
  reportByFingerprint: Map<string, AlertReportSummary>
  onOpenReport: (reportId: string) => void
  onSilenceAlert: (a: ActiveAlert) => void
  onSilenceGroup: (group: AlertGroup) => void
  onResolveAlert: (a: ActiveAlert) => void
  onResolveGroup: (group: AlertGroup) => void
  resolvingKey: string | null
}

export function ActiveAlertsPanel({
  items,
  filteredItems,
  counts,
  loading,
  hasLoadedOnce,
  error,
  retryingInSec,
  retryAttempt,
  onRetry,
  viewMode,
  kpiFilter,
  onKpiFilterChange,
  serviceFilter,
  onClearServiceFilter,
  labelFilters,
  onToggleLabelFilter,
  onRemoveLabelFilter,
  searchQuery,
  onSearchChange,
  onClearAllFilters,
  selectedFingerprint,
  onSelectAlert,
  reportByAlertKey,
  reportByFingerprint,
  onOpenReport,
  onSilenceAlert,
  onSilenceGroup,
  onResolveAlert,
  onResolveGroup,
  resolvingKey,
}: ActiveAlertsPanelProps) {
  const [collapsedGroups, setCollapsedGroups] = useState<Record<string, boolean>>({})
  const [expandedSubGroups, setExpandedSubGroups] = useState<Record<string, boolean>>({})
  // 平铺表格的分页：改每页条数后停在原页第一条所在的页（ListPager 内处理）；任一筛选变化回第 1 页
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(15)
  const filterKey = JSON.stringify([kpiFilter, serviceFilter, labelFilters, searchQuery])
  const [prevFilterKey, setPrevFilterKey] = useState(filterKey)
  if (prevFilterKey !== filterKey) {
    setPrevFilterKey(filterKey)
    setPage(1)
  }

  const isInitialLoading = loading && !hasLoadedOnce
  const compactMaster = Boolean(selectedFingerprint)

  const statusPills = buildAlertStatusPills(counts)
  const hasActiveFilters = hasActiveAlertFilters({ kpiFilter, serviceFilter, labelFilters, searchQuery })

  const groups = viewMode === 'flat' ? [] : buildAlertGroups(filteredItems, viewMode)
  const paged = paginateClient(filteredItems, page, pageSize)
  if (viewMode === 'flat' && !loading && paged.page !== page) setPage(paged.page)

  const toggleGroupCollapsed = (groupKey: string) => {
    setCollapsedGroups((prev) => ({ ...prev, [groupKey]: !prev[groupKey] }))
  }

  const toggleSubGroupExpanded = (groupKey: string) => {
    setExpandedSubGroups((prev) => ({ ...prev, [groupKey]: !prev[groupKey] }))
  }

  const rowActions = (a: ActiveAlert) =>
    buildAlertRowActions(a, { onSelectAlert, onSilenceAlert, onResolveAlert, resolvingKey })

  const emptyTitle = hasActiveFilters ? '没有匹配筛选条件的告警' : '当前无活跃告警'

  return (
    <div>
      <ResourceToolbar
        search={searchQuery}
        onSearchChange={onSearchChange}
        searchPlaceholder="搜索服务、告警名、Pod 或标签…"
        searchWidth={236}
        statusPills={statusPills}
        statusValue={kpiFilter}
        onStatusChange={(v) => onKpiFilterChange(v as KpiFilter)}
      />

      {/* 激活过滤条件回显条 */}
      {hasActiveFilters && (
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            flexWrap: 'wrap',
            gap: 8,
            padding: '8px 14px',
            background: 'var(--cds-surface-1)',
            borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
            <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginRight: 4 }}>
              筛选命中 {filteredItems.length} / {items.length} 条
            </span>
            {serviceFilter && (
              <Tag onClose={onClearServiceFilter} className="text-caption">
                服务对象={serviceFilter}
              </Tag>
            )}
            {labelFilters.map((lf, idx) => (
              <Tag
                key={`${lf.name}${lf.equal ? '=' : '!='}${lf.value}`}
                onClose={() => onRemoveLabelFilter(idx)}
                className="text-caption"
              >
                <Mono style={{ fontSize: 12 }}>
                  {lf.name}
                  {lf.equal ? '=' : '!='}&quot;{lf.value}&quot;
                </Mono>
              </Tag>
            ))}
          </div>
          <CdsButton size="xs" variant="ghost" onClick={onClearAllFilters}>
            清空筛选
          </CdsButton>
        </div>
      )}

      {error && !hasLoadedOnce ? (
        <div style={{ padding: '0 16px 16px' }}>
          <ErrorState message={error} retry={onRetry} retryingInSec={retryingInSec} retryAttempt={retryAttempt} />
        </div>
      ) : viewMode === 'flat' ? (
        <>
          {!isInitialLoading && filteredItems.length === 0 ? (
            <EmptyState
              variant={hasActiveFilters ? 'search' : 'alerts'}
              title={emptyTitle}
              hint={
                hasActiveFilters
                  ? '可调整状态筛选、热点对象或搜索关键词后重试'
                  : 'Alertmanager、网关 SLA 与大流量告警触发后将实时汇聚至此'
              }
            />
          ) : (
            <ActiveAlertsFlatTable
              rows={paged.items}
              isInitialLoading={isInitialLoading}
              compactMaster={compactMaster}
              selectedFingerprint={selectedFingerprint}
              reportByAlertKey={reportByAlertKey}
              reportByFingerprint={reportByFingerprint}
              onSelectAlert={onSelectAlert}
              onOpenReport={onOpenReport}
              onToggleLabelFilter={onToggleLabelFilter}
              rowActions={rowActions}
            />
          )}
          {!isInitialLoading && (
            <ListPager page={paged.page} pageSize={pageSize} total={paged.total} onPage={setPage} onPageSize={setPageSize} />
          )}
        </>
      ) : isInitialLoading ? (
        <div>
          {Array.from({ length: 5 }, (_, idx) => (
            <div
              key={idx}
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 16,
                padding: '14px 16px',
                borderBottom: idx < 4 ? 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' : 'none',
              }}
            >
              <div style={{ flex: 1, display: 'flex', flexDirection: 'column', gap: 8 }}>
                <SkeletonSweep style={{ width: '36%', height: 15, borderRadius: 4 }} />
                <SkeletonSweep style={{ width: '68%', height: 13, borderRadius: 4 }} />
              </div>
              <SkeletonSweep style={{ width: 72, height: 14, borderRadius: 4 }} />
            </div>
          ))}
        </div>
      ) : groups.length === 0 ? (
        <EmptyState
          variant={hasActiveFilters ? 'search' : 'alerts'}
          title={emptyTitle}
          hint={hasActiveFilters ? '可清空上方筛选胶囊切换回全量管道视图' : '全集群无触发中或静默拦截的告警记录'}
        />
      ) : (
        <ActiveAlertGroups
          groups={groups}
          viewMode={viewMode}
          collapsedGroups={collapsedGroups}
          expandedSubGroups={expandedSubGroups}
          resolvingKey={resolvingKey}
          selectedFingerprint={selectedFingerprint}
          reportByAlertKey={reportByAlertKey}
          reportByFingerprint={reportByFingerprint}
          onSelectAlert={onSelectAlert}
          onOpenReport={onOpenReport}
          onToggleLabelFilter={onToggleLabelFilter}
          rowActions={rowActions}
          onToggleCollapsed={toggleGroupCollapsed}
          onToggleExpandedSub={toggleSubGroupExpanded}
          onSilenceGroup={onSilenceGroup}
          onResolveGroup={onResolveGroup}
        />
      )}
    </div>
  )
}
