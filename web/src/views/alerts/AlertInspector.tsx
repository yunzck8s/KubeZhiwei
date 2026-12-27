import { useCallback, useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { ChartLine, CircleCheck, CirclePause, FileSearch } from 'lucide-react'
import { createAlertReport, lookupAlertReport } from '../../api/alerts'
import type { ActiveAlert, AlertReport } from '../../api/alerts'
import { Markdown } from '../../components/Markdown'
import {
  CdsButton,
  CdsMetaGrid,
  Mono,
  SkeletonBlock,
  StatusDot,
  WriteOnly,
} from '../../components/ui'
import type { CdsMetaItem } from '../../components/ui'
import { Badge as Tag, TAG_COLOR_TO_TONE } from '../../components/ui/badge'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useMessage } from '../../components/ui/use-message'
import {
  buildSlaJumpSearch,
  canJumpToSla,
  isServiceSlaAlert,
} from '../../lib/slaNav'
import {
  REPORT_STATUS_LABEL,
  cleanAnnotationText,
  extractAlertEntity,
  fmtTime,
  reportSummary,
  sevOf,
  sinceCn,
  stripPodWorkload,
} from './alertModel'
import { RemediationActionCard } from './RemediationActionCard'

interface AlertTriageSectionProps {
  alert: ActiveAlert
  onReportChanged: () => void
  onOpenFullReport: (reportId: string) => void
}

function AlertTriageSection({
  alert,
  onReportChanged,
  onOpenFullReport,
}: AlertTriageSectionProps) {
  const navigate = useNavigate()
  const message = useMessage()
  const [report, setReport] = useState<AlertReport | null>(null)
  const [loaded, setLoaded] = useState(false)
  const [acting, setActing] = useState(false)
  const [expanded, setExpanded] = useState(false)

  const [prevKey, setPrevKey] = useState(`${alert.fingerprint}|${alert.starts_at}`)
  const currentKey = `${alert.fingerprint}|${alert.starts_at}`
  if (prevKey !== currentKey) {
    setPrevKey(currentKey)
    setReport(null)
    setLoaded(false)
    setExpanded(false)
  }

  const load = useCallback(() => {
    let alive = true
    lookupAlertReport(alert.fingerprint, alert.starts_at)
      .then((d) => {
        if (!alive) return
        setReport(d)
        setLoaded(true)
      })
      .catch(() => {
        if (!alive) return
        setLoaded(true)
      })
    return () => {
      alive = false
    }
  }, [alert.fingerprint, alert.starts_at])

  useEffect(() => load(), [load])

  useEffect(() => {
    if (report?.status !== 'running') return
    const timer = setInterval(() => {
      lookupAlertReport(alert.fingerprint, alert.starts_at)
        .then((d) => {
          setReport(d)
          if (d?.status !== 'running') onReportChanged()
        })
        .catch(() => {
          // ignore transient poll error
        })
    }, 5000)
    return () => clearInterval(timer)
  }, [report?.status, alert.fingerprint, alert.starts_at, onReportChanged])

  const analyze = async () => {
    setActing(true)
    try {
      const created = await createAlertReport({
        fingerprint: alert.fingerprint,
        labels: alert.labels,
        annotations: alert.annotations,
        starts_at: alert.starts_at,
      })
      setReport(created)
      onReportChanged()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setActing(false)
    }
  }

  const running = report?.status === 'running'
  const summary = report?.status === 'done' ? reportSummary(report.report_md) : ''
  const collapsible = Boolean(report?.status === 'done' && summary !== report.report_md)

  return (
    <div
      style={{
        background: 'var(--cds-surface-3)',
        borderRadius: 8,
        padding: '13px 15px',
        marginBottom: 18,
      }}
    >
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 8,
          flexWrap: 'wrap',
          marginBottom: 10,
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <span
            style={{
              fontSize: 13,
              fontWeight: 600,
              color: 'var(--cds-text-primary)',
            }}
          >
            AI 根因分诊
          </span>
          {report && (
            <span
              style={{
                display: 'inline-flex',
                alignItems: 'center',
                gap: 5,
                fontSize: 12,
                color:
                  report.status === 'running'
                    ? 'var(--cds-warning)'
                    : report.status === 'failed'
                      ? 'var(--cds-error)'
                      : 'var(--cds-text-secondary)',
              }}
            >
              <StatusDot
                kind={
                  report.status === 'running'
                    ? 'running'
                    : report.status === 'failed'
                      ? 'error'
                      : 'ready'
                }
              />
              {REPORT_STATUS_LABEL[report.status]}
            </span>
          )}
        </div>
        {report && (
          <CdsButton
            size="xs"
            variant="ghost"
            onClick={() => onOpenFullReport(report.id)}
          >
            完整报告与推送 →
          </CdsButton>
        )}
      </div>

      {!loaded ? (
        <SkeletonBlock rows={2} label="检索 AI 分诊记录…" />
      ) : !report ? (
        <div
          style={{
            fontSize: 13,
            color: 'var(--cds-text-tertiary)',
            marginBottom: 12,
          }}
        >
          当前告警尚无分诊报告，可发起 AI 根因诊断自动拉取容器日志与指标。
        </div>
      ) : running ? (
        <div
          style={{
            fontSize: 13,
            color: 'var(--cds-warning)',
            marginBottom: 12,
          }}
        >
          正在汇总相关 Pod 日志、事件与监控指标分析根因，完成后自动刷新…
        </div>
      ) : (
        <>
          {report.remediation_actions && report.remediation_actions.length > 0 && (
            <RemediationActionCard
              reportId={report.id}
              cluster={report.labels?.cluster?.trim() || undefined}
              actions={report.remediation_actions}
              onUpdated={(next) => {
                setReport(next)
                onReportChanged()
              }}
            />
          )}
          {report.status === 'failed' ? (
            <div
              style={{
                fontSize: 13,
                color: 'var(--cds-error)',
                lineHeight: 1.6,
                marginBottom: 12,
              }}
            >
              诊断异常：{report.error || '未知错误'}
            </div>
          ) : (
            <div style={{ marginBottom: 12 }}>
              <Markdown text={expanded ? report.report_md : summary} embeddedSurface />
              {collapsible && (
                <button
                  type="button"
                  onClick={() => setExpanded((v) => !v)}
                  style={{
                    marginTop: 6,
                    padding: 0,
                    border: 'none',
                    background: 'transparent',
                    color: 'var(--cds-text-secondary)',
                    fontSize: 12,
                    fontFamily: 'inherit',
                    fontWeight: 500,
                    cursor: 'pointer',
                    textDecoration: 'underline',
                    textUnderlineOffset: 3,
                  }}
                >
                  {expanded ? '收起摘要' : '展开完整结论'}
                </button>
              )}
            </div>
          )}
        </>
      )}

      {loaded && (
        <WriteOnly>
          <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
            {report?.session_id && (
              <CdsButton
                size="sm"
                variant="secondary"
                onClick={() =>
                  navigate(`/ai-assistant?session=${encodeURIComponent(report.session_id)}`)
                }
              >
                进入会话深入追问
              </CdsButton>
            )}
            <CdsButton
              size="sm"
              variant={!report || report.status === 'failed' ? 'primary' : 'secondary'}
              loading={acting}
              disabled={acting || running}
              onClick={analyze}
            >
              {running ? '分析中…' : report ? '重新发起分析' : '发起 AI 根因分析'}
            </CdsButton>
          </div>
        </WriteOnly>
      )}
    </div>
  )
}

export interface AlertInspectorProps {
  alert: ActiveAlert
  isResolvedExternally?: boolean
  resolving?: boolean
  onSilence: (a: ActiveAlert) => void
  onResolve: (a: ActiveAlert) => void
  onReportChanged: () => void
  onOpenFullReport: (reportId: string) => void
  onToggleLabelFilter: (name: string, value: string, equal: boolean) => void
}

export function AlertInspector({
  alert,
  isResolvedExternally = false,
  resolving = false,
  onSilence,
  onResolve,
  onReportChanged,
  onOpenFullReport,
  onToggleLabelFilter,
}: AlertInspectorProps) {
  const navigate = useNavigate()
  const sev = sevOf(alert)
  const entity = extractAlertEntity(alert.labels, alert.annotations)
  const statusLabel = isResolvedExternally
    ? '已恢复'
    : alert.status === 'silenced'
      ? '已静默'
      : alert.status === 'inhibited'
        ? '被抑制'
        : '触发中'

  const descText = cleanAnnotationText(
    alert.annotations.description || alert.annotations.summary,
  )

  const annotatedService = (alert.annotations.service || '').trim()
  const canJumpLogs = Boolean(
    alert.labels.namespace ||
      alert.labels.pod ||
      alert.labels.app ||
      alert.labels.service ||
      annotatedService ||
      alert.labels.container,
  )
  const isServiceSla = isServiceSlaAlert(alert.labels, alert.annotations)
  const canJumpSla = canJumpToSla(alert.labels, alert.annotations)

  const jumpToLogs = () => {
    const params = new URLSearchParams()
    params.set('tab', 'k8s')
    if (alert.labels.namespace) params.set('namespace', alert.labels.namespace)
    if (alert.labels.pod) params.set('pod', alert.labels.pod)
    if (alert.labels.container && alert.labels.container !== 'POD') {
      params.set('container', alert.labels.container)
    }
    const appName =
      alert.labels.app ||
      (!alert.labels.pod
        ? alert.labels.service || annotatedService || stripPodWorkload(alert.labels.pod)
        : '')
    if (appName) params.set('app', appName)
    navigate(`/logs?${params.toString()}`)
  }

  const jumpToSla = () => {
    const qs = buildSlaJumpSearch(alert.labels, alert.annotations)
    navigate(qs ? `/sla?${qs}` : '/sla')
  }

  const metaItems: CdsMetaItem[] = [
    {
      key: 'service',
      label: '故障对象',
      value: entity.scope ? `${entity.scope}/${entity.service}` : entity.service,
      copyText: entity.entityKey,
    },
    {
      key: 'duration',
      label: '持续时长',
      value: (
        <span className="tabular-nums" style={{ fontWeight: 600, color: sev.c }}>
          {sinceCn(alert.starts_at)}
        </span>
      ),
    },
    {
      key: 'starts_at',
      label: '首次触发',
      value: <span className="tabular-nums">{fmtTime(alert.starts_at)}</span>,
    },
    {
      key: 'last_notified',
      label: '最近通知',
      value: (
        <span className="tabular-nums">
          {alert.notified ? fmtTime(alert.last_notified) : '尚未外发'}
        </span>
      ),
    },
    {
      key: 'fingerprint',
      label: '告警指纹',
      value: alert.fingerprint.slice(0, 16),
      copyText: alert.fingerprint,
      mono: true,
    },
  ]

  if (alert.silenced_by) {
    metaItems.push({
      key: 'silenced_by',
      label: '命中静默规则',
      value: `#${alert.silenced_by.id.slice(0, 8)}${alert.silenced_by.created_by ? ` (${alert.silenced_by.created_by})` : ''}${alert.silenced_by.comment ? ` · ${alert.silenced_by.comment}` : ''}`,
      span: 2,
    })
  }

  if (alert.inhibited_by && alert.inhibited_by.length > 0) {
    metaItems.push({
      key: 'inhibited_by',
      label: '上游抑制源',
      value: alert.inhibited_by.join(', '),
      mono: true,
      span: 2,
    })
  }

  const lifecycleSteps = [
    {
      dotColor: sev.c,
      label: '告警进入管道触发态 (Firing)',
      time: fmtTime(alert.starts_at),
    },
    alert.notified
      ? {
          dotColor: 'var(--cds-warning)',
          label: '渠道通知已扇出发送',
          time: fmtTime(alert.last_notified),
        }
      : {
          dotColor: 'var(--cds-text-tertiary)',
          label:
            alert.status === 'silenced'
              ? '命中静默规则，已拦截外部通知'
              : alert.status === 'inhibited'
                ? '被同源严重告警抑制，已拦截外部通知'
                : '等待通知聚合窗口',
          time: '-',
        },
    {
      dotColor: isResolvedExternally ? 'var(--cds-success)' : 'var(--cds-text-tertiary)',
      label: `当前管道状态：${statusLabel}`,
      time: isResolvedExternally ? '刚刚恢复' : '实时同步',
    },
  ]

  return (
    <div>
      {isResolvedExternally && (
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 8,
            padding: '9px 12px',
            marginBottom: 12,
            borderRadius: 8,
            background: 'var(--cds-surface-3)',
            color: 'var(--cds-success)',
            fontSize: 13,
          }}
        >
          <StatusDot kind="ready" />
          <span>该告警已在最新轮询中自动恢复，以下保留恢复前快照供复盘。</span>
        </div>
      )}

      {/* 故障实体摘要横幅 */}
      <div
        style={{
          background: 'var(--cds-surface-3)',
          borderRadius: 8,
          padding: '12px 14px',
          marginBottom: 14,
          borderLeft: `3px solid ${sev.c}`,
        }}
      >
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 8,
            flexWrap: 'wrap',
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
            <Tag tone={TAG_COLOR_TO_TONE[sev.tag]}>{sev.label}</Tag>
            <Tag
              tone={
                isResolvedExternally
                  ? 'success'
                  : alert.status === 'firing'
                    ? 'error'
                    : 'neutral'
              }
            >
              {statusLabel}
            </Tag>
            {entity.scope && (
              <span
                style={{
                  fontSize: 12,
                  color: 'var(--cds-text-tertiary)',
                  padding: '0 6px',
                }}
              >
                {entity.scope}
              </span>
            )}
          </div>

          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
            {canJumpLogs && (
              <CdsButton
                size="xs"
                variant="secondary"
                icon={<FileSearch size={12} aria-hidden="true" />}
                onClick={jumpToLogs}
              >
                容器日志
              </CdsButton>
            )}
            {canJumpSla && (
              <CdsButton
                size="xs"
                variant="secondary"
                icon={<ChartLine size={12} aria-hidden="true" />}
                onClick={jumpToSla}
              >
                {isServiceSla ? '服务 SLA' : '接口 SLA'}
              </CdsButton>
            )}
          </div>
        </div>

        <div style={{ marginTop: 8 }}>
          <div
            style={{
              fontSize: 15,
              fontWeight: 600,
              color: 'var(--cds-text-primary)',
              wordBreak: 'break-word',
            }}
          >
            {entity.service}
          </div>
          {entity.subTarget && (
            <Mono
              style={{
                fontSize: 12,
                color: 'var(--cds-text-tertiary)',
                display: 'block',
                marginTop: 3,
                wordBreak: 'break-all',
              }}
            >
              {entity.subTarget}
            </Mono>
          )}
        </div>
      </div>

      {descText && (
        <div
          style={{
            fontSize: 13,
            color: 'var(--cds-text-secondary)',
            lineHeight: 1.65,
            marginBottom: 16,
            whiteSpace: 'pre-wrap',
            wordBreak: 'break-word',
          }}
        >
          {descText}
        </div>
      )}

      {/* AI 根因分诊前置，第一眼直接获取结论 */}
      <AlertTriageSection
        alert={alert}
        onReportChanged={onReportChanged}
        onOpenFullReport={onOpenFullReport}
      />

      <CdsMetaGrid
        columns={2}
        size="md"
        style={{ marginBottom: 18 }}
        items={metaItems}
      />

      {/* 标签下钻筛选 */}
      <div style={{ marginBottom: 18 }}>
        <div
          style={{
            fontSize: 12,
            fontWeight: 600,
            color: 'var(--cds-text-tertiary)',
            marginBottom: 8,
          }}
        >
          原始标签（点击正选 =，Alt+点击排除 !=）
        </div>
        <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>
          {Object.entries(alert.labels).map(([k, v]) => (
            <SimpleTooltip key={k} title="点击正选 (=)，Alt+点击反选 (!=)">
              <button
                type="button"
                onClick={(e) => onToggleLabelFilter(k, v, !e.altKey)}
                style={{
                  display: 'inline-flex',
                  alignItems: 'center',
                  padding: '3px 8px',
                  borderRadius: 5,
                  border: 'none',
                  background: 'var(--cds-surface-3)',
                  color: 'var(--cds-text-secondary)',
                  fontSize: 13,
                  // SimpleTooltip 给按钮加 data-slot，zhiwei-tw.css 的 button[data-slot]{font:inherit} 会把行高撑成 21px；显式写回 normal
                  lineHeight: 'normal',
                  fontFamily: 'var(--font-anthropic-mono)',
                  cursor: 'pointer',
                  wordBreak: 'break-all',
                  textAlign: 'left',
                }}
              >
                <span style={{ color: 'var(--cds-text-tertiary)' }}>{k}=</span>
                <span>{v}</span>
              </button>
            </SimpleTooltip>
          ))}
        </div>
      </div>

      {/* 紧凑生命周期步骤 */}
      <div style={{ marginBottom: 20 }}>
        <div
          style={{
            fontSize: 12,
            fontWeight: 600,
            color: 'var(--cds-text-tertiary)',
            marginBottom: 10,
          }}
        >
          管道流转记录
        </div>
        <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
          {lifecycleSteps.map((step, idx) => (
            <div
              key={idx}
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 12,
              }}
            >
              <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
                <StatusDot color={step.dotColor} />
                <span style={{ fontSize: 13, color: 'var(--cds-text-secondary)' }}>
                  {step.label}
                </span>
              </div>
              <span
                className="tabular-nums"
                style={{
                  fontSize: 12,
                  color: 'var(--cds-text-tertiary)',
                  flexShrink: 0,
                }}
              >
                {step.time}
              </span>
            </div>
          ))}
        </div>
      </div>

      {!isResolvedExternally && (
        <WriteOnly>
          <div
            style={{
              display: 'flex',
              gap: 8,
              paddingTop: 14,
              borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            }}
          >
            {alert.status !== 'silenced' && (
              <CdsButton
                size="md"
                variant="secondary"
                icon={<CirclePause size={14} aria-hidden="true" />}
                style={{ flex: 1 }}
                onClick={() => onSilence(alert)}
              >
                静默该告警
              </CdsButton>
            )}
            {alert.status === 'firing' && (
              <CdsButton
                size="md"
                variant="ghost"
                icon={<CircleCheck size={14} aria-hidden="true" />}
                loading={resolving}
                style={{ flex: 1 }}
                onClick={() => onResolve(alert)}
              >
                手动标记恢复
              </CdsButton>
            )}
          </div>
        </WriteOnly>
      )}
    </div>
  )
}
