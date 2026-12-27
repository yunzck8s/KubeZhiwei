// 总览分区 3 · AI 告警分诊。
import { Link } from 'react-router-dom'
import { useApi } from '../../hooks/useApi'
import { getAlertReports } from '../../api/alerts'
import { Card, CardTitle, EmptyState, ErrorState, Loading } from '../../components/ui'
import { age } from '../../lib/format'

const SEV_CLASS: Record<string, string> = {
  critical: 'bg-[var(--cds-error)]',
  warning: 'bg-[var(--cds-warning)]',
  info: 'bg-[var(--cds-info)]',
}

export function AiSection({ tick }: { tick: number }) {
  const triage = useApi(() => getAlertReports({ limit: 20 }), [tick])
  const triageItems = triage.data?.items ?? []
  const triageRunning = triageItems.filter((r) => r.status === 'running').length

  return (
    <div className="grid grid-cols-1 gap-4">
      <Card className="rounded-bento">
        <CardTitle
          extra={
            <Link to="/alerts" className="text-footnote font-medium text-[var(--cds-interact-text)] no-underline hover:underline">
              AI 分诊 →
            </Link>
          }
        >
          告警自动分诊
        </CardTitle>
        {triage.loading && !triage.data ? (
          <Loading />
        ) : triage.error && !triage.data ? (
          <ErrorState message={triage.error} />
        ) : triageItems.length === 0 ? (
          <EmptyState title="暂无分诊报告" hint="开启知微治理里的「自动告警分析」后，首次触发的告警会自动分诊。" />
        ) : (
          <>
            <div className="mb-2.5 flex gap-4">
              <span className="text-footnote font-normal text-[var(--cds-text-secondary)] tabular-nums">
                共 {triage.data?.total ?? triageItems.length} 份
              </span>
              {triageRunning > 0 && (
                <span className="text-footnote font-medium text-[var(--cds-interact-text)] tabular-nums">
                  {triageRunning} 份分析中
                </span>
              )}
            </div>
            <div className="-mx-1.5 flex flex-col gap-0.5">
              {triageItems.slice(0, 4).map((r) => (
                <Link
                  key={r.id}
                  to={`/alerts?tab=reports&report=${encodeURIComponent(r.id)}`}
                  className="ai-triage-row flex items-center gap-2.5 rounded-cds px-1.5 py-2 text-inherit no-underline"
                  aria-label={`查看「${r.alertname}」AI 分诊报告`}
                >
                  <span
                    aria-hidden="true"
                    className={`size-[7px] shrink-0 rounded-full ${SEV_CLASS[r.severity] ?? 'bg-[var(--cds-text-muted)]'}`}
                  />
                  <span className="min-w-0 flex-1 truncate text-body font-normal text-[var(--cds-text-primary)]">
                    {r.alertname}
                  </span>
                  {r.resolved_at && (
                    <span className="shrink-0 text-caption font-medium text-[var(--cds-success)]">
                      已恢复
                    </span>
                  )}
                  <span className="shrink-0 text-footnote font-normal text-[var(--cds-text-tertiary)] tabular-nums">
                    {age(r.created_at)}
                  </span>
                </Link>
              ))}
            </div>
          </>
        )}
      </Card>
    </div>
  )
}
