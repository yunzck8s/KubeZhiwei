import { useMemo, useState } from 'react'
import { Trash2 } from 'lucide-react'
import type { AlertReportStatus, AlertReportSummary } from '../../api/alerts'
import { ACTION_WIDTH, ResourceToolbar, RowActions } from '../../components/list'
import type { RowAction, StatusPillItem } from '../../components/list'
import { ListPager } from '../../components/resource/resourceParts'
import { EmptyState, ErrorState, StatusDot, useCdsConfirm } from '../../components/ui'
import { Badge as Tag, TAG_COLOR_TO_TONE } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { paginateClient } from '../../lib/clientPaging'
import {
  REPORT_STATUS_LABEL,
  cleanAnnotationText,
  durCn,
  extractAlertEntity,
  fmtShortTime,
  fmtTime,
  sevOfReport,
} from './alertModel'
import { remediationPillMeta } from '../../lib/remediation'

export type ReportStatusFilter = 'all' | AlertReportStatus | 'pending_approval'

export interface ReportsPanelProps {
  items: AlertReportSummary[]
  loading: boolean
  hasLoadedOnce: boolean
  error: string | null
  retryingInSec: number
  retryAttempt: number
  onRetry: () => void
  statusFilter: ReportStatusFilter
  onStatusFilterChange: (next: ReportStatusFilter) => void
  searchQuery: string
  onSearchChange: (q: string) => void
  selectedReportId: string | null
  onSelectReport: (id: string) => void
  onDeleteReport: (r: AlertReportSummary) => Promise<void>
}

const SELECTED_ROW =
  'bg-[var(--cds-surface-3)] hover:bg-[var(--cds-surface-3)] [&>td:first-child]:shadow-[inset_3px_0_0_var(--cds-interact)]'

export function ReportsPanel({
  items,
  loading,
  hasLoadedOnce,
  error,
  retryingInSec,
  retryAttempt,
  onRetry,
  statusFilter,
  onStatusFilterChange,
  searchQuery,
  onSearchChange,
  selectedReportId,
  onSelectReport,
  onDeleteReport,
}: ReportsPanelProps) {
  const confirm = useCdsConfirm()
  const isInitialLoading = loading && !hasLoadedOnce
  const compactMaster = Boolean(selectedReportId)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(15)
  // 状态筛选或搜索变化回第 1 页（越界由 paginateClient 夹取）
  const filterKey = `${statusFilter}\u0000${searchQuery}`
  const [prevFilterKey, setPrevFilterKey] = useState(filterKey)
  if (prevFilterKey !== filterKey) {
    setPrevFilterKey(filterKey)
    setPage(1)
  }

  const statusCounts = useMemo(() => {
    let running = 0
    let done = 0
    let failed = 0
    let pendingApproval = 0
    for (const r of items) {
      if (r.status === 'running') running++
      else if (r.status === 'done') done++
      else failed++
      if (r.remediation_summary?.status === 'pending_approval') pendingApproval++
    }
    return { total: items.length, running, done, failed, pendingApproval }
  }, [items])

  const filtered = useMemo(() => {
    const q = searchQuery.trim().toLowerCase()
    return items.filter((r) => {
      if (statusFilter === 'pending_approval') {
        if (r.remediation_summary?.status !== 'pending_approval') return false
      } else if (statusFilter !== 'all' && r.status !== statusFilter) {
        return false
      }
      if (q) {
        const ent = extractAlertEntity(r.labels, r.annotations)
        const hay = [
          r.alertname,
          ent.service,
          ent.scope,
          ent.subTarget,
          r.model,
          r.provider_name,
          r.annotations.summary,
          r.error,
          r.session_id,
        ]
          .filter(Boolean)
          .join(' ')
          .toLowerCase()
        if (!hay.includes(q)) return false
      }
      return true
    })
  }, [items, searchQuery, statusFilter])

  const paged = paginateClient(filtered, page, pageSize)
  if (!loading && paged.page !== page) setPage(paged.page)

  const statusPills: StatusPillItem[] = [
    { key: 'all', label: '全部', count: statusCounts.total },
    {
      key: 'done',
      label: '已完成',
      count: statusCounts.done,
      tone: statusCounts.done > 0 ? 'ok' : undefined,
    },
    {
      key: 'running',
      label: '分析中',
      count: statusCounts.running,
      tone: statusCounts.running > 0 ? 'warn' : undefined,
    },
    {
      key: 'failed',
      label: '失败',
      count: statusCounts.failed,
      tone: statusCounts.failed > 0 ? 'err' : undefined,
    },
    ...(statusCounts.pendingApproval > 0
      ? [
          {
            key: 'pending_approval' as const,
            label: '待批自愈',
            count: statusCounts.pendingApproval,
            tone: 'warn' as const,
          },
        ]
      : []),
  ]

  const buildActions = (r: AlertReportSummary): RowAction[] => [
    {
      key: 'detail',
      label: '查看完整报告',
      onClick: () => onSelectReport(r.id),
    },
    'divider',
    {
      key: 'delete',
      label: '删除报告',
      icon: <Trash2 size={14} aria-hidden="true" />,
      danger: true,
      disabled: r.status === 'running',
      onClick: () => {
        confirm({
          title: `删除「${r.alertname}」的分诊报告？`,
          description: '删除后该份 AI 根因诊断归档不可恢复。',
          confirmLabel: '删除报告',
          variant: 'danger',
          onConfirm: () => onDeleteReport(r),
        })
      },
    },
  ]

  const contextColumn: DataColumn<AlertReportSummary> = {
    key: 'context',
    title: '诊断上下文与模型',
    minWidth: 260,
    render: (_, r) => {
      const summary = cleanAnnotationText(r.annotations.summary || r.annotations.description)
      const totalTokens = (r.input_tokens ?? 0) + (r.output_tokens ?? 0)
      return (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 4, minWidth: 0 }}>
          {r.status === 'failed' && r.error ? (
            <SimpleTooltip title={r.error}>
              <div className="line-clamp-1" style={{ fontSize: 13, color: 'var(--cds-error)' }}>
                诊断异常：{r.error}
              </div>
            </SimpleTooltip>
          ) : (
            <SimpleTooltip title={summary}>
              <div className="line-clamp-1" style={{ fontSize: 13, color: 'var(--cds-text-secondary)' }}>
                {summary || '点击检视根因分析报告'}
              </div>
            </SimpleTooltip>
          )}
          <div
            className="tabular-nums"
            style={{
              display: 'flex',
              alignItems: 'center',
              gap: 10,
              flexWrap: 'wrap',
              fontSize: 13,
              color: 'var(--cds-text-tertiary)',
            }}
          >
            {r.model && <span>模型：{r.model}</span>}
            {totalTokens > 0 && <span>Token：{(totalTokens / 1000).toFixed(1)}k</span>}
            {(r.follow_up_count ?? 0) > 0 && (
              <span style={{ color: 'var(--cds-text-secondary)' }}>深入追问 {r.follow_up_count} 轮</span>
            )}
          </div>
        </div>
      )
    },
  }

  const columns: DataColumn<AlertReportSummary>[] = [
    {
      key: 'status',
      title: '状态 / 级别',
      width: compactMaster ? 144 : 156,
      render: (_, r) => {
        const sev = sevOfReport(r)
        return (
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
            <Tag tone={TAG_COLOR_TO_TONE[sev.tag]}>{sev.label}</Tag>
            <span
              style={{
                display: 'inline-flex',
                alignItems: 'center',
                gap: 5,
                fontSize: 13,
                color:
                  r.status === 'running'
                    ? 'var(--cds-warning)'
                    : r.status === 'failed'
                      ? 'var(--cds-error)'
                      : 'var(--cds-text-secondary)',
              }}
            >
              <StatusDot kind={r.status === 'running' ? 'running' : r.status === 'failed' ? 'error' : 'ready'} />
              {REPORT_STATUS_LABEL[r.status]}
            </span>
          </div>
        )
      },
    },
    {
      key: 'entity',
      title: '故障对象与规则',
      width: compactMaster ? undefined : 248,
      minWidth: compactMaster ? 196 : undefined,
      render: (_, r) => {
        const ent = extractAlertEntity(r.labels, r.annotations)
        const remPill = remediationPillMeta(r.remediation_summary)
        return (
          <div style={{ minWidth: 0 }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
              <SimpleTooltip title={ent.entityKey}>
                <span className="line-clamp-1" style={{ fontSize: 14, fontWeight: 600, color: 'var(--cds-text-primary)' }}>
                  {ent.scope && <span style={{ color: 'var(--cds-text-tertiary)', fontWeight: 400 }}>{ent.scope}/</span>}
                  {ent.service}
                </span>
              </SimpleTooltip>
              {remPill && (
                <span
                  style={{
                    fontSize: 11,
                    fontWeight: 500,
                    padding: '1px 6px',
                    borderRadius: 999,
                    background: remPill.bg,
                    color: remPill.color,
                    flexShrink: 0,
                  }}
                >
                  {remPill.label}
                </span>
              )}
              {r.occurrences > 1 && (
                <SimpleTooltip title={`冷却窗口内累计触发 ${r.occurrences} 次`}>
                  <span
                    className="tabular-nums"
                    style={{
                      fontSize: 11,
                      padding: '1px 6px',
                      borderRadius: 999,
                      background: 'var(--cds-surface-3)',
                      color: 'var(--cds-text-secondary)',
                      flexShrink: 0,
                    }}
                  >
                    ×{r.occurrences}
                  </span>
                </SimpleTooltip>
              )}
              {r.resolved_at && (
                <span
                  style={{
                    fontSize: 11,
                    padding: '1px 6px',
                    borderRadius: 999,
                    background: 'var(--cds-surface-3)',
                    color: 'var(--cds-text-tertiary)',
                    flexShrink: 0,
                  }}
                >
                  告警已恢复
                </span>
              )}
            </div>
            <SimpleTooltip title={r.alertname}>
              <div className="line-clamp-1" style={{ fontSize: 13, color: 'var(--cds-text-tertiary)', marginTop: 2 }}>
                {r.alertname}
                {ent.subTarget ? ` · ${ent.subTarget}` : ''}
              </div>
            </SimpleTooltip>
          </div>
        )
      },
    },
    ...(compactMaster ? [] : [contextColumn]),
    {
      key: 'duration',
      title: '诊断耗时',
      width: compactMaster ? 120 : 148,
      align: 'right',
      render: (_, r) => (
        <SimpleTooltip title={`创建于 ${fmtTime(r.created_at)}${r.finished_at ? ` · 完成于 ${fmtTime(r.finished_at)}` : ''}`}>
          <div className="tabular-nums" style={{ textAlign: 'right' }}>
            <div style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-text-primary)' }}>
              {r.status === 'running' ? '正在分析…' : durCn(r.created_at, r.finished_at)}
            </div>
            <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: 2 }}>
              {fmtShortTime(r.finished_at || r.created_at)}
            </div>
          </div>
        </SimpleTooltip>
      ),
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      render: (_, r) => (
        // 阻止冒泡：避免点击 ⋮ 触发行点击打开报告
        <span onClick={(e) => e.stopPropagation()}>
          <RowActions items={buildActions(r)} />
        </span>
      ),
    },
  ]
  const scrollX =
    (compactMaster ? 144 : 156) + (compactMaster ? 196 : 248) + (compactMaster ? 0 : 260) + (compactMaster ? 120 : 148) + ACTION_WIDTH

  return (
    <div>
      <ResourceToolbar
        search={searchQuery}
        onSearchChange={onSearchChange}
        searchPlaceholder="搜索告警名、服务、模型或会话 ID…"
        searchWidth={248}
        statusPills={statusPills}
        statusValue={statusFilter}
        onStatusChange={(v) => onStatusFilterChange(v as ReportStatusFilter)}
      />

      {error && !hasLoadedOnce ? (
        <div style={{ padding: '0 16px 16px' }}>
          <ErrorState message={error} retry={onRetry} retryingInSec={retryingInSec} retryAttempt={retryAttempt} />
        </div>
      ) : !isInitialLoading && filtered.length === 0 ? (
        <EmptyState
          variant={searchQuery.trim() || statusFilter !== 'all' ? 'search' : 'ai'}
          title={searchQuery.trim() || statusFilter !== 'all' ? '没有匹配筛选条件的分诊报告' : '暂无 AI 根因分诊报告'}
          hint="触发告警时可自动调用大模型收集日志与指标定位根因，也可在任意活动告警详情抽屉内手动发起分析"
        />
      ) : (
        <DataTable<AlertReportSummary>
          columns={columns}
          data={paged.items}
          rowKey="id"
          pagination={false}
          tableLayout="fixed"
          isInitialLoading={isInitialLoading}
          skeletonRows={6}
          scroll={{ x: scrollX }}
          rowClassName={(r) => (r.id === selectedReportId ? SELECTED_ROW : '')}
          onRow={(r) => ({
            onClick: () => onSelectReport(r.id),
            style: { cursor: 'pointer' },
          })}
        />
      )}
      {!isInitialLoading && !(error && !hasLoadedOnce) && (
        <ListPager page={paged.page} pageSize={pageSize} total={paged.total} onPage={setPage} onPageSize={setPageSize} />
      )}
    </div>
  )
}
