// 定时巡检任务运行历史抽屉：查看执行记录、状态计数过滤、取消运行中任务、预览/下载报告与补推企微。
import { useCallback, useEffect, useMemo, useState } from 'react'
import { ChevronDown, ChevronRight, Download, FileText, MessageSquare, RefreshCw, Send } from 'lucide-react'
import { isReadonly } from '../../../api/auth'
import { useOptionalAuth } from '../../../context/AuthContext'
import {
  agentScheduleReportUrl,
  cancelAgentScheduleRun,
  listAgentScheduleRuns,
  pushAgentScheduleRunWeCom,
} from '../../../api/aiSchedules'
import type {
  AgentScheduleRun,
  AgentScheduleView,
  WeComTargetView,
} from '../../../api/aiSchedules'
import {
  describeCronCn,
  formatDurationMs,
  formatScheduleTimestamp,
  getScheduleHealthMeta,
  getScheduleRunStatusMeta,
  getWeComStatusMeta,
} from '../../../lib/scheduleModel'
import { IconStop } from '../../icons'
import { StatusFilterPills } from '../../list'
import type { StatusPillItem } from '../../list'
import { Markdown } from '../../Markdown'
import { CdsButton, EmptyState, ErrorState, Mono, SkeletonBlock, StatusDot, WriteOnly } from '../../ui'
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '../../ui/sheet'
import { useMessage } from '../../ui/use-message'

export interface ScheduleRunsDrawerProps {
  schedule: AgentScheduleView | null
  wecomTargets: WeComTargetView[]
  onClose: () => void
  onPreviewReport: (run: AgentScheduleRun) => void
  onOpenSession: (sessionId: string) => void
  onRunsChanged?: () => void
}

type RunStatusFilter = 'all' | 'running' | 'succeeded' | 'failed' | 'canceled'

export function ScheduleRunsDrawer({
  schedule,
  wecomTargets,
  onClose,
  onPreviewReport,
  onOpenSession,
  onRunsChanged,
}: ScheduleRunsDrawerProps) {
  const auth = useOptionalAuth()
  const readonly = auth?.me ? !auth.canAccess('agent.schedule.write', { scopeLevel: 'platform' }) : isReadonly()
  const message = useMessage()
  const [runs, setRuns] = useState<AgentScheduleRun[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [statusFilter, setStatusFilter] = useState<RunStatusFilter>('all')
  const [expandedIds, setExpandedIds] = useState<Record<string, boolean>>({})
  const [cancelingId, setCancelingId] = useState<string | null>(null)
  const [pushingId, setPushingId] = useState<string | null>(null)
  const [prevScheduleId, setPrevScheduleId] = useState<string | null>(schedule?.id ?? null)

  if ((schedule?.id ?? null) !== prevScheduleId) {
    setPrevScheduleId(schedule?.id ?? null)
    setRuns([])
    setError(null)
    setStatusFilter('all')
    setExpandedIds({})
    setLoading(Boolean(schedule))
  }

  const scheduleId = schedule?.id ?? null

  const pullRuns = useCallback(async () => {
    if (!scheduleId) return
    try {
      const res = await listAgentScheduleRuns({ schedule_id: scheduleId, limit: 50 })
      const list = Array.isArray(res.runs) ? res.runs : []
      setRuns(list)
      setError(null)
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setLoading(false)
    }
  }, [scheduleId])

  useEffect(() => {
    if (!scheduleId) return
    let alive = true
    listAgentScheduleRuns({ schedule_id: scheduleId, limit: 50 })
      .then((res) => {
        if (!alive) return
        setRuns(Array.isArray(res.runs) ? res.runs : [])
        setError(null)
      })
      .catch((e: Error) => {
        if (alive) setError(e.message)
      })
      .finally(() => {
        if (alive) setLoading(false)
      })
    return () => {
      alive = false
    }
  }, [scheduleId])

  const hasRunning = Boolean(schedule?.running) || runs.some((r) => r.status === 'running')

  useEffect(() => {
    if (!scheduleId || !hasRunning) return
    const timer = window.setInterval(() => {
      void pullRuns()
    }, 5_000)
    return () => window.clearInterval(timer)
  }, [scheduleId, hasRunning, pullRuns])

  const statusPills: StatusPillItem[] = useMemo(() => {
    let running = 0
    let succeeded = 0
    let failed = 0
    let canceled = 0
    for (const r of runs) {
      if (r.status === 'running') running++
      else if (r.status === 'succeeded') succeeded++
      else if (r.status === 'failed') failed++
      else if (r.status === 'canceled') canceled++
    }
    return [
      { key: 'all', label: '全部', count: runs.length },
      { key: 'running', label: '运行中', count: running, tone: running > 0 ? 'info' : 'muted' },
      { key: 'succeeded', label: '已完成', count: succeeded, tone: 'ok' },
      { key: 'failed', label: '失败', count: failed, tone: failed > 0 ? 'err' : 'muted' },
      { key: 'canceled', label: '已取消', count: canceled, tone: 'muted' },
    ]
  }, [runs])

  const visibleRuns = useMemo(() => {
    if (statusFilter === 'all') return runs
    return runs.filter((r) => r.status === statusFilter)
  }, [runs, statusFilter])

  const toggleExpand = (runId: string, defaultOpen: boolean) => {
    setExpandedIds((prev) => ({
      ...prev,
      [runId]: !(prev[runId] ?? defaultOpen),
    }))
  }

  const handleCancel = async (run: AgentScheduleRun) => {
    setCancelingId(run.id)
    try {
      const updated = await cancelAgentScheduleRun(run.id)
      setRuns((prev) => prev.map((r) => (r.id === updated.id ? updated : r)))
      message.success('已取消运行')
      onRunsChanged?.()
    } catch (e) {
      message.error('取消失败：' + (e as Error).message)
    } finally {
      setCancelingId(null)
    }
  }

  const handlePush = async (run: AgentScheduleRun) => {
    setPushingId(run.id)
    try {
      const targets = schedule?.wecom_targets?.length ? schedule.wecom_targets : undefined
      const res = await pushAgentScheduleRunWeCom(run.id, targets)
      setRuns((prev) => prev.map((r) => (r.id === res.run.id ? res.run : r)))
      if (res.failed === 0) message.success('已推送到企业微信')
      else message.warning(res.detail || `成功 ${res.sent}，失败 ${res.failed}`)
      onRunsChanged?.()
    } catch (e) {
      message.error('推送失败：' + (e as Error).message)
    } finally {
      setPushingId(null)
    }
  }

  const handleDownload = async (run: AgentScheduleRun) => {
    try {
      const url = await agentScheduleReportUrl(run.id, true)
      const a = document.createElement('a')
      a.href = url
      a.download = `schedule-report-${run.id}.html`
      a.click()
    } catch (e) {
      message.error('下载失败：' + (e as Error).message)
    }
  }

  return (
    <Sheet open={Boolean(schedule)} onOpenChange={(next) => { if (!next) onClose() }}>
      <SheetContent width={680}>
        <SheetHeader
          extra={
            schedule ? (
              <CdsButton
                size="icon"
                variant="ghost"
                aria-label="刷新运行历史"
                icon={<RefreshCw size="1em" className={loading ? 'animate-spin motion-reduce:animate-none' : undefined} />}
                onClick={() => {
                  setLoading(true)
                  void pullRuns()
                }}
              />
            ) : null
          }
        >
          <SheetTitle>{schedule ? `${schedule.name} · 运行历史` : '运行历史'}</SheetTitle>
          {schedule && (
            <SheetDescription>
              {describeCronCn(schedule.cron)} · <Mono style={{ fontSize: 11 }}>{schedule.cron}</Mono>
            </SheetDescription>
          )}
        </SheetHeader>
        <SheetBody>      <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
            <StatusFilterPills
              items={statusPills}
              value={statusFilter}
              onChange={(v) => setStatusFilter(v as RunStatusFilter)}
            />

            {loading && runs.length === 0 ? (
              <SkeletonBlock rows={5} label="正在加载运行记录…" />
            ) : error && runs.length === 0 ? (
              <ErrorState
                message={error}
                retry={() => {
                  setLoading(true)
                  void pullRuns()
                }}
              />
            ) : visibleRuns.length === 0 ? (
              <EmptyState
                title={runs.length === 0 ? '暂无运行记录' : '当前筛选条件下无运行记录'}
                hint={runs.length === 0 ? '点击任务卡片的「立即运行」可手动触发一次巡检。' : undefined}
              />
            ) : (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                {visibleRuns.map((run, idx) => {
                  const statusMeta = getScheduleRunStatusMeta(run.status)
                  const healthMeta = getScheduleHealthMeta(run.health_level)
                  const wecomMeta = getWeComStatusMeta(run.wecom_status)
                  const totalTokens = (run.input_tokens ?? 0) + (run.output_tokens ?? 0)
                  const isExpanded = expandedIds[run.id] ?? idx === 0

                  return (
                    <div key={run.id} className="ai-sched-run-card">
                      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', flexWrap: 'wrap', gap: 8 }}>
                        <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
                          <span className="ai-sched-pill" style={{ background: statusMeta.bgTint, color: statusMeta.color }}>
                            <StatusDot kind={statusMeta.dotKind} color={statusMeta.color} />
                            <span>{statusMeta.label}</span>
                          </span>
                          {run.health_level !== 'unknown' && (
                            <span className="ai-sched-pill" style={{ background: healthMeta.bgTint, color: healthMeta.color }}>
                              <StatusDot kind={healthMeta.dotKind} color={healthMeta.color} />
                              <span>{healthMeta.label}</span>
                            </span>
                          )}
                          <span className="ai-sched-pill">
                            {run.trigger === 'manual' ? '手动触发' : '定时触发'}
                          </span>
                          <span
                            className="ai-sched-pill"
                            style={{ background: wecomMeta.bgTint, color: wecomMeta.color }}
                            title={run.wecom_detail || undefined}
                          >
                            {wecomMeta.label}
                          </span>
                        </div>
                        <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                          {formatScheduleTimestamp(run.started_at)} · {formatDurationMs(run.duration_ms)}
                        </span>
                      </div>

                      {(run.model_id || totalTokens > 0) && (
                        <div className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                          {run.provider_name ? `${run.provider_name} / ` : ''}
                          <Mono>{run.model_id || '默认模型'}</Mono>
                          {totalTokens > 0 && ` · ${totalTokens.toLocaleString()} tok`}
                          {run.cost_usd > 0 && ` · $${run.cost_usd.toFixed(4)}`}
                        </div>
                      )}

                      {run.error && (
                        <div
                          style={{
                            padding: '6px 10px',
                            borderRadius: 6,
                            background: 'var(--cds-tint-error)',
                            color: 'var(--cds-error)',
                            fontSize: 12,
                            lineHeight: 1.5,
                          }}
                        >
                          {run.error}
                        </div>
                      )}

                      {run.summary_markdown && (
                        <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                          <button
                            type="button"
                            onClick={() => toggleExpand(run.id, idx === 0)}
                            style={{
                              alignSelf: 'flex-start',
                              border: 'none',
                              background: 'transparent',
                              padding: 0,
                              cursor: 'pointer',
                              display: 'inline-flex',
                              alignItems: 'center',
                              gap: 5,
                              fontSize: 12,
                              fontWeight: 500,
                              color: 'var(--cds-interact-text)',
                              fontFamily: 'inherit',
                            }}
                          >
                            {isExpanded ? <ChevronDown size={10} /> : <ChevronRight size={10} />}
                            <span>{isExpanded ? '收起巡检摘要' : '展开巡检摘要'}</span>
                          </button>
                          {isExpanded && (
                            <div
                              style={{
                                padding: '8px 10px',
                                borderRadius: 8,
                                background: 'var(--cds-surface-2)',
                              }}
                            >
                              <Markdown text={run.summary_markdown} embeddedSurface />
                            </div>
                          )}
                        </div>
                      )}

                      <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 6, paddingTop: 2 }}>
                        {run.status === 'running' && (
                          <WriteOnly>
                            <CdsButton
                              variant="danger"
                              size="xs"
                              icon={<IconStop size={10} />}
                              loading={cancelingId === run.id}
                              onClick={() => void handleCancel(run)}
                            >
                              取消运行
                            </CdsButton>
                          </WriteOnly>
                        )}

                        {!readonly && run.has_html_report && (
                          <>
                            <CdsButton
                              variant="tinted"
                              size="xs"
                              icon={<FileText size="1em" />}
                              onClick={() => onPreviewReport(run)}
                            >
                              预览 HTML 报告
                            </CdsButton>
                            <CdsButton
                              variant="secondary"
                              size="xs"
                              icon={<Download size="1em" />}
                              onClick={() => handleDownload(run)}
                            >
                              下载报告
                            </CdsButton>
                          </>
                        )}

                        {!readonly && run.status !== 'running' && (run.has_html_report || run.summary_markdown) && (
                          <WriteOnly>
                            <CdsButton
                              variant="secondary"
                              size="xs"
                              icon={<Send size="1em" />}
                              loading={pushingId === run.id}
                              disabled={wecomTargets.length === 0}
                              title={wecomTargets.length === 0 ? '请先在平台设置中配置企微 Webhook' : '补推企微消息'}
                              onClick={() => void handlePush(run)}
                            >
                              推送企微
                            </CdsButton>
                          </WriteOnly>
                        )}

                        {!readonly && run.session_id && (
                          <CdsButton
                            variant="ghost"
                            size="xs"
                            icon={<MessageSquare size="1em" />}
                            onClick={() => {
                              onClose()
                              onOpenSession(run.session_id)
                            }}
                          >
                            进入 AI 会话
                          </CdsButton>
                        )}
                      </div>
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}
