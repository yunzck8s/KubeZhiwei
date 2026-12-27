// 定时巡检任务 HTML 报告沙箱预览弹窗（null-origin iframe 隔离、下载、补推企微与跳转 AI 会话）。
import { useEffect, useState } from 'react'
import { Download, MessageSquare, Send, X } from 'lucide-react'
import { isReadonly } from '../../../api/auth'
import { useOptionalAuth } from '../../../context/AuthContext'
import { agentScheduleReportUrl, pushAgentScheduleRunWeCom } from '../../../api/aiSchedules'
import type { AgentScheduleRun, WeComTargetView } from '../../../api/aiSchedules'
import {
  formatDurationMs,
  formatScheduleTimestamp,
  getScheduleHealthMeta,
  getWeComStatusMeta,
} from '../../../lib/scheduleModel'
import { CdsButton, ConfirmationDialog, EmptyState, SkeletonBlock, StatusDot, WriteOnly } from '../../ui'
import { Alert } from '../../ui/alert'
import { Combobox } from '../../ui/combobox'
import { useMessage } from '../../ui/use-message'

export interface ScheduleReportPreviewModalProps {
  run: AgentScheduleRun | null
  wecomTargets: WeComTargetView[]
  defaultTargetIds?: string[]
  onClose: () => void
  onOpenSession: (sessionId: string) => void
  onRunUpdated?: (run: AgentScheduleRun) => void
}

export function ScheduleReportPreviewModal({
  run,
  wecomTargets,
  defaultTargetIds = [],
  onClose,
  onOpenSession,
  onRunUpdated,
}: ScheduleReportPreviewModalProps) {
  const auth = useOptionalAuth()
  const readonly = auth?.me ? !auth.canAccess('agent.schedule.write', { scopeLevel: 'platform' }) : isReadonly()
  const message = useMessage()
  const [selectedTargets, setSelectedTargets] = useState<string[]>(defaultTargetIds)
  const [prevRunId, setPrevRunId] = useState<string | null>(run?.id ?? null)
  const [pushing, setPushing] = useState(false)
  const [pushFeedback, setPushFeedback] = useState<{ ok: boolean; text: string } | null>(null)
  const [reportSrc, setReportSrc] = useState('')
  const [reportErr, setReportErr] = useState('')

  if ((run?.id ?? null) !== prevRunId) {
    setPrevRunId(run?.id ?? null)
    setSelectedTargets(defaultTargetIds)
    setPushFeedback(null)
    setReportSrc('')
    setReportErr('')
  }

  useEffect(() => {
    if (!run?.id || readonly) return
    let alive = true
    agentScheduleReportUrl(run.id, false)
      .then((url) => {
        if (alive) setReportSrc(url)
      })
      .catch((e) => {
        if (alive) setReportErr((e as Error).message || '加载报告失败')
      })
    return () => {
      alive = false
    }
  }, [run?.id, readonly])

  if (!run) return null

  const healthMeta = getScheduleHealthMeta(run.health_level)
  const wecomMeta = getWeComStatusMeta(run.wecom_status)

  const handleDownload = async () => {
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

  const handlePush = async () => {
    setPushing(true)
    setPushFeedback(null)
    try {
      const res = await pushAgentScheduleRunWeCom(run.id, selectedTargets)
      const ok = res.failed === 0
      setPushFeedback({
        ok,
        text: res.detail || `已发送 ${res.sent} 个企微群${res.failed > 0 ? `，失败 ${res.failed} 个` : ''}`,
      })
      if (ok) message.success('已推送至企业微信')
      else message.warning(`部分或全部推送失败（成功 ${res.sent} / 失败 ${res.failed}）`)
      onRunUpdated?.(res.run)
    } catch (e) {
      const errText = (e as Error).message
      setPushFeedback({ ok: false, text: errText })
      message.error('推送失败：' + errText)
    } finally {
      setPushing(false)
    }
  }

  return (
    <ConfirmationDialog
      open
      onClose={onClose}
      size="3xl"
      footer={null}
      title={
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 10 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap', minWidth: 0 }}>
            <span>{run.schedule_name || '巡检报告预览'}</span>
            <span className="ai-sched-pill" style={{ background: healthMeta.bgTint, color: healthMeta.color }}>
              <StatusDot kind={healthMeta.dotKind} color={healthMeta.color} />
              <span>{healthMeta.label}</span>
            </span>
            <span className="tabular-nums" style={{ fontSize: 12, fontWeight: 400, color: 'var(--cds-text-tertiary)' }}>
              {formatScheduleTimestamp(run.started_at)} · {formatDurationMs(run.duration_ms)}
            </span>
          </div>
          <CdsButton
            size="icon"
            variant="ghost"
            aria-label="关闭报告预览"
            icon={<X size={13} />}
            onClick={onClose}
          />
        </div>
      }
    >
      {readonly ? (
        <EmptyState title="只读账号不支持预览完整 HTML 报告" hint="可在任务卡片或运行历史中查看执行摘要与健康评级。" />
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              flexWrap: 'wrap',
              gap: 8,
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap', minWidth: 0 }}>
              <span
                className="ai-sched-pill"
                style={{ background: wecomMeta.bgTint, color: wecomMeta.color }}
                title={run.wecom_detail || undefined}
              >
                <StatusDot kind={wecomMeta.dotKind} color={wecomMeta.color} />
                <span>{wecomMeta.label}</span>
              </span>
              {run.wecom_detail && (
                <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{run.wecom_detail}</span>
              )}
            </div>

            <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 8 }}>
              <WriteOnly>
                {wecomTargets.length > 0 && (
                  <Combobox
                    multiple
                    size="sm"
                    allowClear
                    aria-label="推送目标企微群"
                    placeholder="留空沿用任务配置目标（未配置时发全部企微群）"
                    value={selectedTargets}
                    onValueChange={(ids) => setSelectedTargets(ids.map(String))}
                    className="w-[220px]"
                    options={wecomTargets.map((t) => ({
                      value: t.id,
                      label: t.remark || t.id,
                    }))}
                  />
                )}
                <CdsButton
                  variant="tinted"
                  size="sm"
                  icon={<Send size="1em" />}
                  loading={pushing}
                  disabled={wecomTargets.length === 0}
                  title={wecomTargets.length === 0 ? '请先在平台设置中配置企微 Webhook' : '推送当前报告到企业微信'}
                  onClick={() => void handlePush()}
                >
                  推送企微
                </CdsButton>
              </WriteOnly>
              <CdsButton variant="secondary" size="sm" icon={<Download size="1em" />} onClick={handleDownload}>
                下载 HTML
              </CdsButton>
              {run.session_id && (
                <CdsButton
                  variant="secondary"
                  size="sm"
                  icon={<MessageSquare size="1em" />}
                  onClick={() => {
                    const sid = run.session_id
                    onClose()
                    onOpenSession(sid)
                  }}
                >
                  进入 AI 会话
                </CdsButton>
              )}
            </div>
          </div>

          {pushFeedback && (
            <div
              style={{
                padding: '7px 10px',
                borderRadius: 8,
                fontSize: 12,
                background: pushFeedback.ok ? 'var(--cds-tint-success)' : 'var(--cds-tint-warning)',
                color: pushFeedback.ok ? 'var(--cds-success)' : 'var(--cds-warning)',
              }}
            >
              {pushFeedback.text}
            </div>
          )}

          <div className="ai-sched-iframe-stage">
            {reportErr ? (
              <div style={{ padding: 20 }}>
                <Alert tone="error" showIcon title={reportErr} />
              </div>
            ) : !reportSrc ? (
              <div style={{ padding: 20 }}>
                <SkeletonBlock rows={6} label="正在加载巡检报告…" />
              </div>
            ) : (
              <iframe
                key={run.id}
                sandbox="allow-scripts allow-forms allow-popups allow-modals"
                src={reportSrc}
                title={`${run.schedule_name || '巡检任务'} HTML 报告`}
                style={{ width: '100%', height: '65vh', minHeight: 420, border: 'none', display: 'block' }}
              />
            )}
          </div>
        </div>
      )}
    </ConfirmationDialog>
  )
}
