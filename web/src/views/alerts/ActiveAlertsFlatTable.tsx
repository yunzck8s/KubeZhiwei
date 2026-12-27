// 活动告警「平铺表格」视图：列定义 + DataTable（来自原 ActiveAlertsPanel.tsx 的 flatColumns 与 <Table>，antd Table / Tag / Tooltip 换成 DataTable / Badge / SimpleTooltip）。
import type { ActiveAlert, AlertReportSummary } from '../../api/alerts'
import { ACTION_WIDTH, RowActions } from '../../components/list'
import type { RowAction } from '../../components/list'
import { Badge as Tag, TAG_COLOR_TO_TONE } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { LabelFilterChipButton } from './LabelFilterChipButton'
import { ReportBadgePill } from './ReportBadgePill'
import { findMatchingReport } from './activeAlertsModel'
import {
  cleanAnnotationText,
  extractAlertEntity,
  extractUniqueRowLabels,
  fmtShortTime,
  fmtTime,
  sevOf,
  sinceCn,
} from './alertModel'

const SELECTED_ROW =
  'bg-[var(--cds-surface-3)] hover:bg-[var(--cds-surface-3)] [&>td:first-child]:shadow-[inset_3px_0_0_var(--cds-interact)]'

export function ActiveAlertsFlatTable({
  rows,
  isInitialLoading,
  compactMaster,
  selectedFingerprint,
  reportByAlertKey,
  reportByFingerprint,
  onSelectAlert,
  onOpenReport,
  onToggleLabelFilter,
  rowActions,
}: {
  rows: ActiveAlert[]
  isInitialLoading: boolean
  compactMaster: boolean
  selectedFingerprint: string | null
  reportByAlertKey: Map<string, AlertReportSummary>
  reportByFingerprint: Map<string, AlertReportSummary>
  onSelectAlert: (a: ActiveAlert) => void
  onOpenReport: (reportId: string) => void
  onToggleLabelFilter: (name: string, value: string, equal: boolean) => void
  rowActions: (a: ActiveAlert) => RowAction[]
}) {
  const durationColumn: DataColumn<ActiveAlert> = {
    key: 'duration',
    title: '持续时长',
    width: 112,
    align: 'right',
    render: (_, a) => (
      <SimpleTooltip title={`触发于 ${fmtTime(a.starts_at)}`}>
        <div className="tabular-nums" style={{ textAlign: 'right' }}>
          <div style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-text-primary)' }}>{sinceCn(a.starts_at)}</div>
          <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: 1 }}>{fmtShortTime(a.starts_at)}</div>
        </div>
      </SimpleTooltip>
    ),
  }
  const columns: DataColumn<ActiveAlert>[] = [
    {
      key: 'severity',
      title: '级别 / 状态',
      width: 132,
      render: (_, a) => {
        const s = sevOf(a)
        return (
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
            <Tag tone={TAG_COLOR_TO_TONE[s.tag]}>{s.label}</Tag>
            {a.status === 'silenced' && <Tag tone="neutral">已静默</Tag>}
            {a.status === 'inhibited' && <Tag tone="neutral">被抑制</Tag>}
          </div>
        )
      },
    },
    {
      key: 'entity',
      title: '故障对象与规则',
      width: compactMaster ? 216 : 256,
      render: (_, a) => {
        const ent = extractAlertEntity(a.labels, a.annotations)
        return (
          <div style={{ minWidth: 0 }}>
            <SimpleTooltip title={ent.entityKey}>
              <div className="line-clamp-1" style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-text-primary)' }}>
                {ent.scope && <span style={{ color: 'var(--cds-text-tertiary)', fontWeight: 400 }}>{ent.scope}/</span>}
                {ent.service}
              </div>
            </SimpleTooltip>
            <SimpleTooltip title={a.labels.alertname}>
              <div className="line-clamp-1" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: 2 }}>
                {a.labels.alertname || '未命名告警'}
                {ent.subTarget ? ` · ${ent.subTarget}` : ''}
              </div>
            </SimpleTooltip>
          </div>
        )
      },
    },
    {
      key: 'summary',
      title: '告警摘要与特征',
      minWidth: compactMaster ? 180 : 280,
      render: (_, a) => {
        const summary = cleanAnnotationText(a.annotations.summary || a.annotations.description)
        const report = findMatchingReport(a, reportByAlertKey, reportByFingerprint)
        const extraLabels = extractUniqueRowLabels(a.labels, {}).slice(0, 3)
        return (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 5, minWidth: 0 }}>
            <SimpleTooltip title={summary}>
              <div className="line-clamp-1" style={{ fontSize: 13, color: 'var(--cds-text-secondary)' }}>
                {summary || '无摘要信息'}
              </div>
            </SimpleTooltip>
            {(report || extraLabels.length > 0 || a.silenced_by) && (
              <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
                <ReportBadgePill report={report} onOpenReport={onOpenReport} />
                {a.silenced_by && (
                  <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                    静默原因：{a.silenced_by.comment || a.silenced_by.created_by || '规则拦截'}
                  </span>
                )}
                {extraLabels.map(([k, v]) => (
                  <LabelFilterChipButton key={k} k={k} v={v} onToggle={onToggleLabelFilter} />
                ))}
              </div>
            )}
          </div>
        )
      },
    },
    ...(compactMaster ? [] : [durationColumn]),
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      render: (_, a) => (
        // 阻止冒泡：避免点击 ⋮ 触发行点击打开检视器
        <span onClick={(e) => e.stopPropagation()}>
          <RowActions items={rowActions(a)} />
        </span>
      ),
    },
  ]
  const scrollX = 132 + (compactMaster ? 216 : 256) + (compactMaster ? 180 : 280) + (compactMaster ? 0 : 112) + ACTION_WIDTH
  return (
    <DataTable<ActiveAlert>
      columns={columns}
      data={rows}
      rowKey="fingerprint"
      pagination={false}
      tableLayout="fixed"
      isInitialLoading={isInitialLoading}
      skeletonRows={6}
      scroll={{ x: scrollX }}
      rowClassName={(a) => (a.fingerprint === selectedFingerprint ? SELECTED_ROW : '')}
      onRow={(a) => ({
        onClick: () => onSelectAlert(a),
        style: { cursor: 'pointer' },
      })}
    />
  )
}
