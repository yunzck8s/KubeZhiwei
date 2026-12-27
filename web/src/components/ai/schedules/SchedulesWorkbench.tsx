// AI 定时巡检工作台：44px 对齐顶栏、状态计数过滤、CDS Surface 2 任务卡、5s/30s 智能轮询与只读安全门禁。
import { useCallback, useEffect, useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { CirclePlay, FileText, History, PanelLeftOpen, Pencil, Plus, RefreshCw, Search, Trash2 } from 'lucide-react'
import { isReadonly } from '../../../api/auth'
import { useOptionalAuth } from '../../../context/AuthContext'
import { useVisibilityPoll } from '../../../hooks/useVisibilityPoll'
import type { AiProvider } from '../../../api/ai'
import {
  cancelAgentScheduleRun,
  deleteAgentSchedule,
  listAgentSchedules,
  runAgentScheduleNow,
  toggleAgentSchedule,
} from '../../../api/aiSchedules'
import type {
  AgentScheduleRun,
  AgentScheduleView,
  WeComTargetView,
} from '../../../api/aiSchedules'
import {
  countScheduleStatuses,
  describeCronCn,
  describeDeliveryTargetSummary,
  filterSchedules,
  formatDurationMs,
  formatScheduleTimestamp,
  getScheduleHealthMeta,
  getScheduleRunStatusMeta,
  getWeComStatusMeta,
  sortSchedules,
  summarizeScheduleCounts,
} from '../../../lib/scheduleModel'
import type { ScheduleStatusFilter } from '../../../lib/scheduleModel'
import '../../../styles/ai-schedules.css'
import { IconStop } from '../../icons'
import { StatusFilterPills } from '../../list'
import type { StatusPillItem } from '../../list'
import {
  CdsButton,
  EmptyState,
  ErrorState,
  Mono,
  SkeletonBlock,
  StatusDot,
  WriteOnly,
  useCdsConfirm,
} from '../../ui'
import { Input } from '../../ui/input'
import { Switch } from '../../ui/switch'
import { useMessage } from '../../ui/use-message'
import { ScheduleFormModal } from './ScheduleFormModal'
import { ScheduleReportPreviewModal } from './ScheduleReportPreviewModal'
import { ScheduleRunsDrawer } from './ScheduleRunsDrawer'

export interface SchedulesWorkbenchProps {
  showSidebarOpenBtn: boolean
  onOpenSidebar: () => void
  onNewSession: () => void
  hasBackgroundPendingConfirm?: boolean
  providers: AiProvider[]
  onOpenSession: (sessionId: string) => void
  onSummaryChange?: (summary: { running: number; enabled: number; total: number }) => void
}

function toPreviewRun(schedule: AgentScheduleView): AgentScheduleRun | null {
  const last = schedule.last_run
  if (!last) return null
  return {
    id: last.id,
    schedule_id: schedule.id,
    schedule_name: schedule.name,
    trigger: last.trigger,
    status: last.status,
    health_level: last.health_level,
    session_id: last.session_id,
    report_file: '',
    has_html_report: last.has_html_report,
    summary_markdown: '',
    wecom_status: last.wecom_status,
    wecom_detail: last.wecom_detail,
    provider_name: '',
    model_id: schedule.model_id,
    input_tokens: 0,
    output_tokens: 0,
    cost_usd: 0,
    error: last.error,
    started_at: last.started_at,
    finished_at: last.finished_at,
    duration_ms: last.duration_ms,
  }
}

export function SchedulesWorkbench({
  showSidebarOpenBtn,
  onOpenSidebar,
  onNewSession,
  hasBackgroundPendingConfirm = false,
  providers,
  onOpenSession,
  onSummaryChange,
}: SchedulesWorkbenchProps) {
  const auth = useOptionalAuth()
  const readonly = auth?.me ? !auth.canAccess('agent.schedule.write', { scopeLevel: 'platform' }) : isReadonly()
  const message = useMessage()
  const confirm = useCdsConfirm()

  const [schedules, setSchedules] = useState<AgentScheduleView[]>([])
  const [wecomTargets, setWecomTargets] = useState<WeComTargetView[]>([])
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const [keyword, setKeyword] = useState('')
  const [statusFilter, setStatusFilter] = useState<ScheduleStatusFilter>('all')

  const [togglingId, setTogglingId] = useState<string | null>(null)
  const [triggeringId, setTriggeringId] = useState<string | null>(null)
  const [cancelingRunId, setCancelingRunId] = useState<string | null>(null)

  const [formState, setFormState] = useState<{ open: boolean; editing: AgentScheduleView | null }>({
    open: false,
    editing: null,
  })
  const [runsSchedule, setRunsSchedule] = useState<AgentScheduleView | null>(null)
  const [previewRun, setPreviewRun] = useState<AgentScheduleRun | null>(null)

  const pullSchedules = useCallback(async () => {
    try {
      const res = await listAgentSchedules()
      const list = Array.isArray(res.schedules) ? res.schedules : []
      const targets = Array.isArray(res.wecom_targets) ? res.wecom_targets : []
      setSchedules(list)
      setWecomTargets(targets)
      setError(null)
      onSummaryChange?.(summarizeScheduleCounts(list))
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setLoading(false)
      setRefreshing(false)
    }
  }, [onSummaryChange])

  useEffect(() => {
    let alive = true
    listAgentSchedules()
      .then((res) => {
        if (!alive) return
        const list = Array.isArray(res.schedules) ? res.schedules : []
        setSchedules(list)
        setWecomTargets(Array.isArray(res.wecom_targets) ? res.wecom_targets : [])
        setError(null)
        onSummaryChange?.(summarizeScheduleCounts(list))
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
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const hasRunning = schedules.some((s) => s.running)
  useVisibilityPoll(pullSchedules, hasRunning ? 5_000 : 30_000)

  const counts = useMemo(() => countScheduleStatuses(schedules), [schedules])
  const statusPills: StatusPillItem[] = useMemo(
    () => [
      { key: 'all', label: '全部', count: counts.all },
      { key: 'running', label: '运行中', count: counts.running, tone: counts.running > 0 ? 'info' : 'muted' },
      { key: 'enabled', label: '已启用', count: counts.enabled, tone: 'ok' },
      { key: 'disabled', label: '已停用', count: counts.disabled, tone: 'muted' },
    ],
    [counts],
  )

  const visibleSchedules = useMemo(
    () => sortSchedules(filterSchedules(schedules, statusFilter, keyword)),
    [schedules, statusFilter, keyword],
  )

  const handleToggle = async (s: AgentScheduleView, nextEnabled: boolean) => {
    setTogglingId(s.id)
    try {
      const updated = await toggleAgentSchedule(s.id, nextEnabled)
      setSchedules((prev) => {
        const next = prev.map((x) => (x.id === updated.id ? updated : x))
        onSummaryChange?.(summarizeScheduleCounts(next))
        return next
      })
      message.success(nextEnabled ? `已启用「${s.name}」` : `已停用「${s.name}」`)
    } catch (e) {
      message.error('切换失败：' + (e as Error).message)
    } finally {
      setTogglingId(null)
    }
  }

  const handleRunNow = async (s: AgentScheduleView) => {
    setTriggeringId(s.id)
    try {
      await runAgentScheduleNow(s.id)
      message.success(`已触发「${s.name}」立即执行`)
      void pullSchedules()
    } catch (e) {
      message.error('触发失败：' + (e as Error).message)
    } finally {
      setTriggeringId(null)
    }
  }

  const handleCancelActiveRun = async (s: AgentScheduleView) => {
    if (!s.active_run_id) return
    setCancelingRunId(s.active_run_id)
    try {
      await cancelAgentScheduleRun(s.active_run_id)
      message.success('已请求取消运行')
      void pullSchedules()
    } catch (e) {
      message.error('取消失败：' + (e as Error).message)
    } finally {
      setCancelingRunId(null)
    }
  }

  const handleDelete = (s: AgentScheduleView) => {
    confirm({
      title: '删除定时任务',
      description: `确认永久删除定时任务「${s.name}」？已保存的历史运行记录不会丢失，但将停止后续定时调度。`,
      confirmLabel: '删除',
      cancelLabel: '取消',
      variant: 'danger',
      onConfirm: async () => {
        try {
          await deleteAgentSchedule(s.id)
          setSchedules((prev) => {
            const next = prev.filter((x) => x.id !== s.id)
            onSummaryChange?.(summarizeScheduleCounts(next))
            return next
          })
          message.success('已删除定时任务')
        } catch (e) {
          message.error('删除失败：' + (e as Error).message)
        }
      },
    })
  }

  const activeRunsDrawerSchedule = runsSchedule
    ? (schedules.find((s) => s.id === runsSchedule.id) ?? runsSchedule)
    : null
  const previewDefaultTargets = previewRun
    ? (schedules.find((s) => s.id === previewRun.schedule_id)?.wecom_targets ?? [])
    : []

  return (
    <div className="ai-sched-workbench cds-page-enter">
      {/* 44px 顶部工具栏（与左侧会话栏 44px 顶栏水平齐平） */}
      <div className="ai-sched-topbar">
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
          {showSidebarOpenBtn && (
            <>
              <CdsButton
                size="icon"
                variant="ghost"
                aria-label="展开对话记录栏"
                title="展开对话记录栏 (Ctrl/Cmd + B)"
                icon={<PanelLeftOpen size={13} />}
                onClick={onOpenSidebar}
                indicator={
                  hasBackgroundPendingConfirm ? (
                    <span
                      aria-hidden="true"
                      style={{
                        position: 'absolute',
                        top: 4,
                        right: 4,
                        width: 6,
                        height: 6,
                        borderRadius: '50%',
                        background: 'var(--cds-warning)',
                      }}
                    />
                  ) : undefined
                }
                style={{ width: 28, height: 28, flexShrink: 0 }}
              />
              <CdsButton
                size="icon"
                variant="ghost"
                aria-label="新建诊断会话"
                title="新建对话 (/new)"
                icon={<Plus size={13} />}
                onClick={onNewSession}
                style={{ width: 28, height: 28, flexShrink: 0 }}
              />
            </>
          )}

          <h1
            style={{
              margin: 0,
              fontSize: 15,
              lineHeight: '22px',
              fontWeight: 'var(--cds-wght-semibold, 580)',
              color: 'var(--cds-text-primary)',
              whiteSpace: 'nowrap',
            }}
          >
            定时任务
          </h1>

          {counts.running > 0 ? (
            <span
              className="ai-sched-pill tabular-nums"
              style={{ background: 'var(--cds-tint-info)', color: 'var(--cds-info)' }}
            >
              <StatusDot kind="running" />
              <span>{counts.running} 个运行中</span>
            </span>
          ) : (
            <span className="ai-sched-pill tabular-nums">
              {counts.enabled}/{counts.all} 已启用
            </span>
          )}
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexShrink: 0 }}>
          <CdsButton
            size="sm"
            variant="ghost"
            aria-label="刷新定时任务"
            icon={<RefreshCw size="1em" className={refreshing ? 'animate-spin motion-reduce:animate-none' : undefined} />}
            onClick={() => {
              setRefreshing(true)
              void pullSchedules()
            }}
          >
            刷新
          </CdsButton>
          <WriteOnly>
            <CdsButton
              size="sm"
              variant="primary"
              icon={<Plus size="1em" />}
              onClick={() => setFormState({ open: true, editing: null })}
            >
              新建定时任务
            </CdsButton>
          </WriteOnly>
        </div>
      </div>

      {/* 工作台滚动主区 */}
      <div className="ai-sched-scroll cds-scroll-mask-y">
        <div className="ai-sched-inner">
          <div className="ai-sched-toolbar">
            <Input
              allowClear
              size="small"
              aria-label="搜索定时任务"
              prefix={<Search size={12} style={{ color: 'var(--cds-text-tertiary)' }} />}
              placeholder="搜索任务名称、描述、Prompt 或 Cron…"
              value={keyword}
              onValueChange={setKeyword}
              onClear={() => setKeyword('')}
              className="w-[260px] max-w-full"
            />
            <StatusFilterPills
              items={statusPills}
              value={statusFilter}
              onChange={(v) => setStatusFilter(v as ScheduleStatusFilter)}
            />
          </div>

          {!loading && !error && wecomTargets.length === 0 && (
            <div className="ai-sched-warn-banner">
              <span>当前尚未配置企业微信机器人 Webhook，定时巡检报告仅可在控制台内查看，无法自动推送企微群。</span>
              <Link to="/settings" style={{ color: 'var(--cds-interact-text)', fontWeight: 500 }}>
                前往平台设置配置 →
              </Link>
            </div>
          )}

          {loading && schedules.length === 0 ? (
            <SkeletonBlock card rows={4} label="正在加载定时任务…" />
          ) : error && schedules.length === 0 ? (
            <ErrorState
              message={error}
              retry={() => {
                setLoading(true)
                void pullSchedules()
              }}
            />
          ) : visibleSchedules.length === 0 ? (
            <EmptyState
              title={schedules.length === 0 ? '暂无定时巡检任务' : '暂无匹配的定时任务'}
              hint={
                schedules.length === 0
                  ? '点击右上角「新建定时任务」配置自动巡检周期与企微报告投递。'
                  : '尝试调整状态筛选或清空搜索关键词。'
              }
            />
          ) : (
            <div className="ai-sched-list">
              {visibleSchedules.map((s) => {
                const last = s.last_run
                const lastStatusMeta = last ? getScheduleRunStatusMeta(last.status) : null
                const lastHealthMeta = last ? getScheduleHealthMeta(last.health_level) : null
                const lastWeComMeta = last ? getWeComStatusMeta(last.wecom_status) : null

                return (
                  <div key={s.id} data-cds="Card" className="ai-sched-card">
                    <div className="ai-sched-card-head">
                      <div style={{ minWidth: 0, flex: 1 }}>
                        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                          <span
                            style={{
                              fontSize: 14,
                              fontWeight: 'var(--cds-wght-semibold, 580)',
                              color: 'var(--cds-text-primary)',
                            }}
                          >
                            {s.name}
                          </span>
                          {s.builtin && (
                            <span className="ai-sched-pill" data-tone="info">
                              内置巡检
                            </span>
                          )}
                          {s.running && (
                            <span
                              className="ai-sched-pill"
                              style={{ background: 'var(--cds-tint-info)', color: 'var(--cds-info)' }}
                            >
                              <StatusDot kind="running" />
                              <span>执行中</span>
                            </span>
                          )}
                        </div>
                        {s.description && (
                          <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: 4, lineHeight: 1.5 }}>
                            {s.description}
                          </div>
                        )}
                      </div>

                      <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexShrink: 0 }}>
                        {readonly ? (
                          <span className="ai-sched-pill">
                            <StatusDot kind={s.enabled ? 'ready' : 'muted'} />
                            <span>{s.enabled ? '已启用' : '已停用'}</span>
                          </span>
                        ) : (
                          <WriteOnly>
                            <Switch
                              size="sm"
                              checked={s.enabled}
                              loading={togglingId === s.id}
                              aria-label={`切换 ${s.name} 启用状态`}
                              onCheckedChange={(checked) => void handleToggle(s, checked)}
                            />
                          </WriteOnly>
                        )}
                      </div>
                    </div>

                    <div className="ai-sched-meta-grid">
                      <span className="ai-sched-meta-item">
                        <span style={{ color: 'var(--cds-text-tertiary)' }}>周期：</span>
                        <span>{describeCronCn(s.cron)}</span>
                        <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>({s.cron})</Mono>
                        <span style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>
                          {s.timezone || 'Asia/Shanghai'}
                        </span>
                      </span>

                      <span className="ai-sched-meta-item">
                        <span style={{ color: 'var(--cds-text-tertiary)' }}>下次触发：</span>
                        <span className="tabular-nums">
                          {s.enabled ? formatScheduleTimestamp(s.next_run_at, s.timezone) : '已暂停'}
                        </span>
                      </span>

                      <span className="ai-sched-meta-item">
                        <span style={{ color: 'var(--cds-text-tertiary)' }}>推送策略：</span>
                        <span>{describeDeliveryTargetSummary(s, wecomTargets)}</span>
                        {s.generate_html_report && (
                          <span className="ai-sched-pill" data-tone="interact">
                            HTML 报告
                          </span>
                        )}
                      </span>

                      {s.model_id && (
                        <span className="ai-sched-meta-item">
                          <span style={{ color: 'var(--cds-text-tertiary)' }}>模型：</span>
                          <Mono style={{ fontSize: 11 }}>{s.model_id}</Mono>
                        </span>
                      )}
                    </div>

                    {/* 最近一次运行状态条 */}
                    <div className="ai-sched-run-strip">
                      {last && lastStatusMeta && lastHealthMeta && lastWeComMeta ? (
                        <>
                          <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 8, minWidth: 0 }}>
                            <span style={{ color: 'var(--cds-text-tertiary)' }}>最近运行：</span>
                            <span
                              className="ai-sched-pill"
                              style={{ background: lastStatusMeta.bgTint, color: lastStatusMeta.color }}
                            >
                              <StatusDot kind={lastStatusMeta.dotKind} color={lastStatusMeta.color} />
                              <span>{lastStatusMeta.label}</span>
                            </span>
                            {last.health_level !== 'unknown' && (
                              <span
                                className="ai-sched-pill"
                                style={{ background: lastHealthMeta.bgTint, color: lastHealthMeta.color }}
                              >
                                <StatusDot kind={lastHealthMeta.dotKind} color={lastHealthMeta.color} />
                                <span>{lastHealthMeta.label}</span>
                              </span>
                            )}
                            <span
                              className="ai-sched-pill"
                              style={{ background: lastWeComMeta.bgTint, color: lastWeComMeta.color }}
                              title={last.wecom_detail || undefined}
                            >
                              {lastWeComMeta.label}
                            </span>
                            <span className="tabular-nums" style={{ color: 'var(--cds-text-tertiary)' }}>
                              {last.trigger === 'manual' ? '手动' : '定时'} · {formatScheduleTimestamp(last.started_at)} ·{' '}
                              {formatDurationMs(last.duration_ms)}
                            </span>
                            {last.error && (
                              <span
                                title={last.error}
                                style={{
                                  color: 'var(--cds-error)',
                                  overflow: 'hidden',
                                  textOverflow: 'ellipsis',
                                  whiteSpace: 'nowrap',
                                  maxWidth: 320,
                                }}
                              >
                                {last.error}
                              </span>
                            )}
                          </div>

                          {!readonly && last.session_id && (
                            <CdsButton
                              size="xs"
                              variant="ghost"
                              onClick={() => onOpenSession(last.session_id)}
                            >
                              查看 AI 会话
                            </CdsButton>
                          )}
                        </>
                      ) : (
                        <span style={{ color: 'var(--cds-text-tertiary)' }}>
                          尚未执行过，可点击下方「立即运行」触发首次巡检
                        </span>
                      )}
                    </div>

                    <div className="ai-sched-card-actions">
                      <div className="ai-sched-action-group">
                        <WriteOnly>
                          {s.running && s.active_run_id ? (
                            <CdsButton
                              variant="danger"
                              size="sm"
                              icon={<IconStop size={11} />}
                              loading={cancelingRunId === s.active_run_id}
                              onClick={() => void handleCancelActiveRun(s)}
                            >
                              停止运行
                            </CdsButton>
                          ) : (
                            <CdsButton
                              variant="tinted"
                              size="sm"
                              icon={<CirclePlay size="1em" />}
                              loading={triggeringId === s.id}
                              onClick={() => void handleRunNow(s)}
                            >
                              立即运行
                            </CdsButton>
                          )}
                        </WriteOnly>

                        {!readonly && last?.has_html_report && (
                          <CdsButton
                            variant="secondary"
                            size="sm"
                            icon={<FileText size="1em" />}
                            onClick={() => {
                              const runObj = toPreviewRun(s)
                              if (runObj) setPreviewRun(runObj)
                            }}
                          >
                            最新报告
                          </CdsButton>
                        )}

                        <CdsButton
                          variant="secondary"
                          size="sm"
                          icon={<History size="1em" />}
                          onClick={() => setRunsSchedule(s)}
                        >
                          运行历史
                        </CdsButton>
                      </div>

                      <WriteOnly>
                        <div className="ai-sched-action-group">
                          <CdsButton
                            variant="ghost"
                            size="sm"
                            icon={<Pencil size="1em" />}
                            onClick={() => setFormState({ open: true, editing: s })}
                          >
                            编辑
                          </CdsButton>
                          {!s.builtin && (
                            <CdsButton
                              variant="ghost"
                              size="sm"
                              icon={<Trash2 size="1em" />}
                              style={{ color: 'var(--cds-error)' }}
                              onClick={() => handleDelete(s)}
                            >
                              删除
                            </CdsButton>
                          )}
                        </div>
                      </WriteOnly>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </div>

      {formState.open && (
        <ScheduleFormModal
          key={formState.editing?.id ?? 'new'}
          open={formState.open}
          editing={formState.editing}
          providers={providers}
          wecomTargets={wecomTargets}
          onClose={() => setFormState({ open: false, editing: null })}
          onSaved={() => void pullSchedules()}
        />
      )}

      <ScheduleRunsDrawer
        schedule={activeRunsDrawerSchedule}
        wecomTargets={wecomTargets}
        onClose={() => setRunsSchedule(null)}
        onPreviewReport={(run) => setPreviewRun(run)}
        onOpenSession={onOpenSession}
        onRunsChanged={() => void pullSchedules()}
      />

      <ScheduleReportPreviewModal
        run={previewRun}
        wecomTargets={wecomTargets}
        defaultTargetIds={previewDefaultTargets}
        onClose={() => setPreviewRun(null)}
        onOpenSession={onOpenSession}
        onRunUpdated={(updated) => {
          setPreviewRun(updated)
          void pullSchedules()
        }}
      />
    </div>
  )
}
