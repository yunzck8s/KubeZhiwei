// 活动告警面板的纯逻辑（来自原 ActiveAlertsPanel.tsx：SUB_BLOCK_LIMIT、findMatchingReport、statusPills 与 hasActiveFilters 的计算）。
import type { ActiveAlert, AlertReportSummary } from '../../api/alerts'
import type { StatusPillItem } from '../../components/list'
import { reportKey } from './alertModel'
import type { AlertPipelineCounts, KpiFilter, LabelChipFilter } from './alertModel'

export const SUB_BLOCK_LIMIT = 5

export function findMatchingReport(
  a: ActiveAlert,
  byKey: Map<string, AlertReportSummary>,
  byFp: Map<string, AlertReportSummary>,
): AlertReportSummary | undefined {
  return byKey.get(reportKey(a.fingerprint, a.starts_at)) ?? byFp.get(a.fingerprint)
}

export function buildAlertStatusPills(counts: AlertPipelineCounts): StatusPillItem[] {
  return [
    { key: 'all', label: '全部', count: counts.total },
    {
      key: 'firing',
      label: '触发中',
      count: counts.firing,
      tone: counts.critical > 0 ? 'err' : counts.firing > 0 ? 'warn' : 'ok',
    },
    { key: 'critical', label: '严重', count: counts.critical, tone: 'err' },
    { key: 'warning', label: '警告', count: counts.warning, tone: 'warn' },
    ...(counts.info > 0
      ? [{ key: 'info', label: '提示', count: counts.info, tone: 'info' as const }]
      : []),
    { key: 'silenced', label: '已静默', count: counts.silenced, tone: 'muted' },
    ...(counts.inhibited > 0
      ? [{ key: 'inhibited', label: '被抑制', count: counts.inhibited, tone: 'muted' as const }]
      : []),
  ]
}

export function hasActiveAlertFilters({
  kpiFilter,
  serviceFilter,
  labelFilters,
  searchQuery,
}: {
  kpiFilter: KpiFilter
  serviceFilter: string
  labelFilters: LabelChipFilter[]
  searchQuery: string
}): boolean {
  return (
    kpiFilter !== 'all' ||
    serviceFilter !== '' ||
    labelFilters.length > 0 ||
    searchQuery.trim() !== ''
  )
}
