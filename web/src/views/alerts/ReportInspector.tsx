import { useCallback, useEffect, useMemo, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import {
  createAlertReport,
  downloadAlertReportPDF,
  getAlertReport,
  pushAlertReport,
} from '../../api/alerts'
import type { AlertReport, AlertReportPushResult } from '../../api/alerts'
import { isReadonly } from '../../api/auth'
import { useOptionalAuth } from '../../context/AuthContext'
import { getNotifiers } from '../../api/notifiers'
import type { NotifierView } from '../../api/notifiers'
import { Markdown } from '../../components/Markdown'
import {
  CdsButton,
  CdsMetaGrid,
  ErrorState,
  Mono,
  SkeletonBlock,
  Spinner,
  StatusDot,
  WriteOnly,
} from '../../components/ui'
import { Badge as Tag, TAG_COLOR_TO_TONE } from '../../components/ui/badge'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useMessage } from '../../components/ui/use-message'
import {
  REPORT_STATUS_LABEL,
  durCn,
  extractAlertEntity,
  fmtTime,
  sevOfReport,
} from './alertModel'
import { RemediationActionCard } from './RemediationActionCard'

function formatEffort(effort?: string): string {
  if (!effort) return ''
  const map: Record<string, string> = {
    low: '低',
    medium: '中',
    high: '高',
    max: '极高',
  }
  return map[effort] ?? effort
}

export interface ReportInspectorProps {
  id: string
  onChanged: () => void
}

export function ReportInspector({ id, onChanged }: ReportInspectorProps) {
  const navigate = useNavigate()
  const message = useMessage()

  const [prevId, setPrevId] = useState(id)
  const [report, setReport] = useState<AlertReport | null>(null)
  const [loaded, setLoaded] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [acting, setActing] = useState(false)
  const [downloadingPdf, setDownloadingPdf] = useState(false)
  const [notifiers, setNotifiers] = useState<NotifierView[] | null>(null)
  const [pushing, setPushing] = useState<'wechat' | 'dingtalk' | 'feishu' | null>(null)
  const [pushResult, setPushResult] = useState<{
    channel: string
    results: AlertReportPushResult[]
    requestError?: string
  } | null>(null)

  if (prevId !== id) {
    setPrevId(id)
    setReport(null)
    setLoaded(false)
    setError(null)
    setDownloadingPdf(false)
    setPushResult(null)
  }

  const load = useCallback(
    (silent = false) => {
      let alive = true
      getAlertReport(id)
        .then((d) => {
          if (!alive) return
          setReport(d)
          setLoaded(true)
          setError(null)
        })
        .catch((e: Error) => {
          if (!alive || silent) return
          setError(e.message)
          setLoaded(true)
        })
      return () => {
        alive = false
      }
    },
    [id],
  )

  const auth = useOptionalAuth()
  const canReadNotifiers = auth?.me ? auth.canAccess('platform.notifier.read', { scopeLevel: 'platform' }) : !isReadonly()

  useEffect(() => load(false), [load])

  useEffect(() => {
    if (!canReadNotifiers) return
    let alive = true
    getNotifiers()
      .then((d) => {
        if (alive) setNotifiers(d?.items ?? [])
      })
      .catch(() => {
        if (alive) setNotifiers([])
      })
    return () => {
      alive = false
    }
  }, [canReadNotifiers])

  const hasExecutingRemediation = Boolean(
    report?.remediation_actions?.some((a) => a.status === 'executing'),
  )
  useEffect(() => {
    if (report?.status !== 'running' && !hasExecutingRemediation) return
    const timer = setInterval(() => {
      getAlertReport(id)
        .then((d) => {
          setReport(d)
          const stillExecuting = Boolean(
            d.remediation_actions?.some((a) => a.status === 'executing'),
          )
          if (d.status !== 'running' && !stillExecuting) onChanged()
        })
        .catch(() => {
          // ignore transient poll error
        })
    }, 5000)
    return () => clearInterval(timer)
  }, [report?.status, hasExecutingRemediation, id, onChanged])

  const reanalyze = async () => {
    if (!report) return
    setActing(true)
    try {
      const created = await createAlertReport({
        fingerprint: report.fingerprint,
        labels: report.labels,
        annotations: report.annotations,
        starts_at: report.starts_at,
      })
      setReport(created)
      setPushResult(null)
      onChanged()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setActing(false)
    }
  }

  const handleDownloadPdf = async () => {
    if (!report || downloadingPdf) return
    setDownloadingPdf(true)
    try {
      await downloadAlertReportPDF(report.id, `alert-report-${report.id}.pdf`)
      message.success('已导出 PDF 报告')
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setDownloadingPdf(false)
    }
  }

  const push = async (channel: 'wechat' | 'dingtalk' | 'feishu') => {
    if (!report || pushing) return
    setPushing(channel)
    setPushResult(null)
    try {
      const d = await pushAlertReport(report.id, channel)
      setPushResult({ channel, results: d?.results ?? [] })
    } catch (e) {
      setPushResult({
        channel,
        results: [],
        requestError: (e as Error).message,
      })
    } finally {
      setPushing(null)
    }
  }

  const pushable = useMemo(() => {
    const set = new Set<string>()
    for (const n of notifiers ?? []) {
      if (n.source === 'custom' || (n.source === 'config' && n.enabled)) {
        set.add(n.type)
      }
    }
    return set
  }, [notifiers])

  if (!loaded) {
    return <SkeletonBlock rows={6} label="加载 AI 根因诊断全文…" />
  }

  if (error) {
    return <ErrorState message={error} retry={() => load(false)} />
  }

  if (!report) return null

  const sev = sevOfReport(report)
  const ent = extractAlertEntity(report.labels, report.annotations)
  const running = report.status === 'running'
  const canWechat = pushable.has('wechat')
  const canDingtalk = pushable.has('dingtalk')
  const canFeishu = pushable.has('feishu')

  return (
    <div>
      {/* 头部状态与对象摘要 */}
      <div
        style={{
          background: 'var(--cds-surface-3)',
          borderRadius: 8,
          padding: '12px 14px',
          marginBottom: 14,
          borderLeft: `3px solid ${sev.c}`,
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
          <Tag tone={TAG_COLOR_TO_TONE[sev.tag]}>{sev.label}</Tag>
          <span
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: 5,
              fontSize: 12,
              color:
                running
                  ? 'var(--cds-warning)'
                  : report.status === 'failed'
                    ? 'var(--cds-error)'
                    : 'var(--cds-text-secondary)',
            }}
          >
            <StatusDot
              kind={
                running ? 'running' : report.status === 'failed' ? 'error' : 'ready'
              }
            />
            {REPORT_STATUS_LABEL[report.status]}
          </span>
          {report.resolved_at ? (
            <Tag tone="success">告警已恢复</Tag>
          ) : (
            <Tag tone="error">告警持续中</Tag>
          )}
          {report.occurrences > 1 && (
            <span
              className="tabular-nums"
              style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}
            >
              累计触发 {report.occurrences} 次
            </span>
          )}
        </div>
        <div
          style={{
            marginTop: 8,
            fontSize: 15,
            fontWeight: 600,
            color: 'var(--cds-text-primary)',
          }}
        >
          {ent.scope ? `${ent.scope}/` : ''}
          {ent.service} · {report.alertname}
        </div>
        {ent.subTarget && (
          <Mono
            style={{
              fontSize: 12,
              color: 'var(--cds-text-tertiary)',
              display: 'block',
              marginTop: 3,
            }}
          >
            {ent.subTarget}
          </Mono>
        )}
      </div>

      <CdsMetaGrid
        columns={2}
        size="md"
        style={{ marginBottom: 18 }}
        items={[
          {
            key: 'model',
            label: '诊断模型',
            value:
              [report.provider_name, report.model].filter(Boolean).join(' / ') || '-',
          },
          {
            key: 'effort',
            label: '推理深度与用量',
            value: (
              <span className="tabular-nums">
                {report.effort ? `${formatEffort(report.effort)} · ` : ''}
                {(report.input_tokens ?? 0).toLocaleString()} /{' '}
                {(report.output_tokens ?? 0).toLocaleString()} tok
              </span>
            ),
          },
          {
            key: 'duration',
            label: '分析耗时',
            value: (
              <span className="tabular-nums">
                {running ? '运行中…' : durCn(report.created_at, report.finished_at)}
              </span>
            ),
          },
          {
            key: 'finished',
            label: '完成时间',
            value: <span className="tabular-nums">{fmtTime(report.finished_at)}</span>,
          },
        ]}
      />

      {running ? (
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 10,
            padding: '14px 16px',
            borderRadius: 8,
            background: 'var(--cds-surface-3)',
            color: 'var(--cds-warning)',
            fontSize: 13,
            marginBottom: 18,
          }}
        >
          <Spinner size={14} color="var(--cds-warning)" />
          <span>AI 正在采集容器日志与监控序列分析根因，完成后将自动刷新…</span>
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
                onChanged()
              }}
            />
          )}
          {report.status === 'failed' ? (
            <div
              style={{
                padding: '12px 14px',
                borderRadius: 8,
                background: 'var(--cds-tint-error)',
                color: 'var(--cds-error)',
                fontSize: 13,
                lineHeight: 1.6,
                marginBottom: 18,
              }}
            >
              分析失败：{report.error || '未知错误'}
            </div>
          ) : (
            <div style={{ marginBottom: 20 }}>
              <Markdown text={report.report_md} embeddedSurface />
            </div>
          )}
        </>
      )}

      {report.follow_ups && report.follow_ups.length > 0 && (
        <div style={{ marginBottom: 20 }}>
          <div
            className="tabular-nums"
            style={{
              fontSize: 12,
              fontWeight: 600,
              color: 'var(--cds-text-tertiary)',
              marginBottom: 10,
            }}
          >
            深入追问记录（{report.follow_ups.length} 轮）
          </div>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            {report.follow_ups.map((f, idx) => (
              <div
                key={`${f.ts}_${idx}`}
                style={{
                  borderRadius: 8,
                  padding: '12px 14px',
                  background: 'var(--cds-surface-3)',
                }}
              >
                <div
                  className="tabular-nums"
                  style={{
                    fontSize: 12,
                    color: 'var(--cds-text-tertiary)',
                    marginBottom: 8,
                  }}
                >
                  第 {idx + 1} 轮 · {fmtTime(f.ts)}
                </div>
                <Markdown
                  text={f.text}
                  embeddedSurface
                />
              </div>
            ))}
          </div>
        </div>
      )}

      <div
        style={{
          display: 'flex',
          gap: 8,
          flexWrap: 'wrap',
          paddingTop: 14,
          borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
        }}
      >
        <SimpleTooltip
          title={
            report.status !== 'done'
              ? '报告分析完成后可导出 PDF'
              : '导出完整 A4 PDF 报告（含深入追问记录）'
          }
        >
          {/* 禁用的按钮收不到鼠标事件，提示挂在外层 span 上 */}
          <span className="inline-flex">
            <CdsButton
              size="md"
              variant="secondary"
              loading={downloadingPdf}
              disabled={report.status !== 'done' || downloadingPdf}
              onClick={handleDownloadPdf}
            >
              导出 PDF
            </CdsButton>
          </span>
        </SimpleTooltip>
        <WriteOnly>
          <CdsButton
            size="md"
            variant="secondary"
            style={{ flex: 1 }}
            disabled={!report.session_id}
            onClick={() =>
              navigate(`/ai-assistant?session=${encodeURIComponent(report.session_id)}`)
            }
          >
            进入会话深入追问
          </CdsButton>
          <CdsButton
            size="md"
            variant={report.status === 'failed' ? 'primary' : 'secondary'}
            style={{ flex: 1 }}
            loading={acting}
            disabled={acting || running}
            onClick={reanalyze}
          >
            {running ? '分析中…' : '重新发起分析'}
          </CdsButton>
        </WriteOnly>
      </div>

      <WriteOnly>
        {/* 渠道推送 */}
        <div
          style={{
            borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            marginTop: 16,
            paddingTop: 14,
          }}
        >
          <div
            style={{
              fontSize: 12,
              fontWeight: 600,
              color: 'var(--cds-text-tertiary)',
              marginBottom: 10,
            }}
          >
            推送根因报告至协作群
          </div>
          {notifiers === null ? (
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                gap: 8,
                fontSize: 12,
                color: 'var(--cds-text-tertiary)',
              }}
            >
              <Spinner size={12} /> 正在检查可用通知渠道…
            </div>
          ) : !canWechat && !canDingtalk && !canFeishu ? (
            <div style={{ fontSize: 13, color: 'var(--cds-text-tertiary)' }}>
              尚未配置协作群 Webhook，可前往{' '}
              <Link
                to="/settings"
                className="cds-link [--cds-link-color:var(--cds-text-primary)]"
                style={{ textDecoration: 'underline', textUnderlineOffset: 3 }}
              >
                平台设置
              </Link>{' '}
              添加企业微信、钉钉或飞书机器人。
            </div>
          ) : (
            <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
              {(
                [
                  { ch: 'wechat' as const, label: '推送 PDF 至企业微信', on: canWechat },
                  { ch: 'dingtalk' as const, label: '推送至钉钉', on: canDingtalk },
                  { ch: 'feishu' as const, label: '推送至飞书', on: canFeishu },
                ] as const
              )
                .filter((b) => b.on)
                .map((b) => (
                  <SimpleTooltip
                    key={b.ch}
                    title={
                      report.status !== 'done'
                        ? '报告分析完成后可推送'
                        : b.ch === 'wechat'
                          ? '以 PDF 文件形式推送至企业微信（含深入追问附录）'
                          : undefined
                    }
                  >
                    <span className="inline-flex">
                      <CdsButton
                        size="sm"
                        variant="secondary"
                        disabled={report.status !== 'done' || pushing !== null}
                        loading={pushing === b.ch}
                        onClick={() => push(b.ch)}
                      >
                        {b.label}
                      </CdsButton>
                    </span>
                  </SimpleTooltip>
                ))}
            </div>
          )}

          {pushResult &&
            (() => {
              const okCount = pushResult.results.filter((r) => r.ok).length
              const total = pushResult.results.length
              if (pushResult.requestError) {
                return (
                  <div
                    style={{
                      marginTop: 10,
                      fontSize: 12,
                      color: 'var(--cds-error)',
                    }}
                  >
                    推送失败：{pushResult.requestError}
                  </div>
                )
              }
              if (total === 0) {
                return (
                  <div
                    style={{
                      marginTop: 10,
                      fontSize: 12,
                      color: 'var(--cds-text-tertiary)',
                    }}
                  >
                    该渠道未配置可用 Webhook 地址
                  </div>
                )
              }
              if (okCount === total) {
                return (
                  <div
                    className="tabular-nums"
                    style={{
                      marginTop: 10,
                      fontSize: 12,
                      color: 'var(--cds-success)',
                    }}
                  >
                    推送成功（{okCount}/{total} 个地址）
                  </div>
                )
              }
              return (
                <div
                  className="tabular-nums"
                  style={{
                    marginTop: 10,
                    fontSize: 12,
                    color: 'var(--cds-error)',
                  }}
                >
                  <div>
                    {okCount > 0
                      ? `部分发送失败（${okCount}/${total}）`
                      : `发送失败（${okCount}/${total}）`}
                  </div>
                  {pushResult.results
                    .filter((r) => !r.ok)
                    .map((r) => (
                      <div key={r.url} style={{ marginTop: 4 }}>
                        <Mono style={{ fontSize: 12 }}>{r.url}</Mono>：{r.error || '未知错误'}
                      </div>
                    ))}
                </div>
              )
            })()}
        </div>
      </WriteOnly>
    </div>
  )
}
