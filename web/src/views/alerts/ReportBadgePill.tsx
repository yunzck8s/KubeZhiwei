// 活动告警行内的「AI 分诊 / 自愈」徽标（来自原 ActiveAlertsPanel.tsx 的 ReportBadgePill；迁移时 title 属性换成 SimpleTooltip）。
import type { AlertReportSummary } from '../../api/alerts'
import { StatusDot } from '../../components/ui'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { remediationPillMeta } from '../../lib/remediation'

export function ReportBadgePill({
  report,
  onOpenReport,
}: {
  report?: AlertReportSummary
  onOpenReport: (id: string) => void
}) {
  if (!report) return null
  const isRunning = report.status === 'running'
  const isFailed = report.status === 'failed'
  const remPill = !isRunning && !isFailed ? remediationPillMeta(report.remediation_summary) : null
  return (
    <SimpleTooltip title="点击打开 AI 分诊与自愈报告">
      <button
        type="button"
        onClick={(e) => {
          e.stopPropagation()
          onOpenReport(report.id)
        }}
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          gap: 5,
          height: 22,
          padding: '0 8px',
          borderRadius: 999,
          border: 'none',
          background: isRunning
            ? 'var(--cds-tint-warning)'
            : isFailed
              ? 'var(--cds-tint-error)'
              : remPill
                ? remPill.bg
                : 'var(--cds-surface-3)',
          color: isRunning
            ? 'var(--cds-warning)'
            : isFailed
              ? 'var(--cds-error)'
              : remPill
                ? remPill.color
                : 'var(--cds-text-secondary)',
          fontSize: 12,
          fontFamily: 'inherit',
          fontWeight: 500,
          cursor: 'pointer',
          flexShrink: 0,
        }}
      >
        {isRunning && <StatusDot kind="running" />}
        <span>
          {isRunning ? 'AI 分析中' : isFailed ? 'AI 分诊异常' : remPill ? `AI ${remPill.label}` : 'AI 分诊就绪'}
        </span>
      </button>
    </SimpleTooltip>
  )
}
