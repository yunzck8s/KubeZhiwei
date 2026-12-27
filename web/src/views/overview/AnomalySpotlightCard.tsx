import { Link, useNavigate } from 'react-router-dom'
import { AlertTriangle, CheckCircle2, ChevronRight, Sparkles } from 'lucide-react'
import { BorderGlow } from '../../components/motion/BorderGlow'
import { SpotlightCard } from '../../components/motion/SpotlightCard'
import { CdsButton, Mono } from '../../components/ui'

export interface AnomalySpotlightCardProps {
  canDiagnose: boolean
  clusterName: string
  firingAlerts: number
  criticalAlerts: number
  notReadyNodes: number
  failedPods: number
  warningEvents: number
  topAlertName?: string
  loading: boolean
  incomplete: boolean
}

interface EvidenceItem {
  label: string
  count: number
  to: string
  tone: 'error' | 'warning'
}

export function AnomalySpotlightCard({
  canDiagnose,
  clusterName,
  firingAlerts,
  criticalAlerts,
  notReadyNodes,
  failedPods,
  warningEvents,
  topAlertName,
  loading,
  incomplete,
}: AnomalySpotlightCardProps) {
  const navigate = useNavigate()

  const evidence: EvidenceItem[] = [
    ...(firingAlerts > 0
      ? [
          {
            label: criticalAlerts > 0 ? `Firing 告警（含 ${criticalAlerts} 条严重）` : 'Firing 告警',
            count: firingAlerts,
            to: '/alerts',
            tone: (criticalAlerts > 0 ? 'error' : 'warning') as 'error' | 'warning',
          },
        ]
      : []),
    ...(notReadyNodes > 0
      ? [{ label: 'NotReady 节点', count: notReadyNodes, to: '/nodes', tone: 'error' as const }]
      : []),
    ...(failedPods > 0
      ? [{ label: 'Failed Pods', count: failedPods, to: '/workloads/pods', tone: 'error' as const }]
      : []),
    ...(warningEvents > 0
      ? [{ label: 'Warning 事件', count: warningEvents, to: '/events', tone: 'warning' as const }]
      : []),
  ]

  const hasIssue = evidence.length > 0
  const hasCritical = criticalAlerts > 0 || notReadyNodes > 0 || failedPods > 0

  const handleDiagnose = () => {
    const summaryParts = evidence.map((e) => `${e.label} ${e.count}`).join('、')
    const prompt = hasIssue
      ? `请帮我排查集群 ${clusterName} 当前异常：${summaryParts}${topAlertName ? `（重点告警：${topAlertName}）` : ''}。请给出根因判断与排查步骤。`
      : `请帮我巡检集群 ${clusterName} 当前整体运行状态与潜在容量风险。`
    navigate(`/ai-assistant?new=1&prompt=${encodeURIComponent(prompt)}`)
  }

  const content = (
    <div className="flex h-full flex-col justify-between gap-4 p-5">
      <div>
        <div className="flex items-center justify-between gap-2">
          <span className="inline-flex items-center gap-1.5 text-footnote font-semibold text-[var(--cds-text-primary)]">
            {hasIssue || incomplete ? (
              <AlertTriangle
                size={14}
                className={hasCritical ? 'text-[var(--cds-error)]' : 'text-[var(--cds-warning)]'}
                aria-hidden="true"
              />
            ) : (
              <CheckCircle2 size={14} className="text-[var(--cds-success)]" aria-hidden="true" />
            )}
            <span>异常聚焦与研判</span>
          </span>
          <span className="font-mono text-caption text-[var(--cds-text-muted)] tabular-nums">
            {loading ? '加载中' : incomplete ? '数据不完整' : hasIssue ? `${evidence.length} 类信号` : '未发现异常'}
          </span>
        </div>

        <p className="mt-2.5 m-0 text-body leading-relaxed text-[var(--cds-text-secondary)]">
          {incomplete
            ? loading ? '正在汇总告警、节点、Pod 与事件。' : '部分数据暂不可用或未能刷新，以下仅展示已获取的信号。'
            : hasIssue
              ? topAlertName
                ? `检测到活动异常，当前首要告警为「${topAlertName}」，建议结合下方证据链定位根因。`
                : '检测到需关注的集群异常信号，点击下方条目可直接查看原始证据。'
              : '当前未检测到活跃 firing 告警、未就绪节点或失败 Pod，可随时发起知微例行巡检。'}
        </p>

        {hasIssue && (
          <div className="mt-3 flex flex-col gap-1.5">
            {evidence.map((item) => (
              <Link
                key={item.to}
                to={item.to}
                className="flex items-center justify-between gap-2 rounded-[10px] bg-[var(--cds-surface-3)] px-3 py-2 no-underline transition-colors duration-150 ease-[var(--ease-out)] hover:bg-[var(--cds-surface-4)]"
              >
                <span className="truncate text-footnote text-[var(--cds-text-primary)]">{item.label}</span>
                <span className="flex shrink-0 items-center gap-1.5">
                  <Mono
                    className={`text-footnote font-semibold ${
                      item.tone === 'error' ? 'text-[var(--cds-error)]' : 'text-[var(--cds-warning)]'
                    }`}
                  >
                    {item.count}
                  </Mono>
                  <ChevronRight size={13} className="text-[var(--cds-text-muted)]" aria-hidden="true" />
                </span>
              </Link>
            ))}
          </div>
        )}
      </div>

      {canDiagnose && (
        <CdsButton
          variant={hasIssue ? 'brand' : 'tinted'}
          size="md"
          onClick={handleDiagnose}
          className="mt-1 w-full justify-center"
        >
          <Sparkles size={14} aria-hidden="true" />
          <span>{hasIssue ? '交由知微诊断' : '发起知微巡检'}</span>
        </CdsButton>
      )}
    </div>
  )

  if (hasIssue) {
    return (
      <BorderGlow
        ambient
        glowColor={hasCritical ? 'var(--cds-error)' : 'var(--cds-warning)'}
        className="h-full"
      >
        {content}
      </BorderGlow>
    )
  }

  return <SpotlightCard className="h-full">{content}</SpotlightCard>
}
