// 有界盯盘栏（P3-6）：仅由用户显式填写表单创建；实时展示采样轮次、时间戳、停止原因与幂等取消。
import { useCallback, useEffect, useRef, useState } from 'react'
import { Eye, Plus, RefreshCw, Square } from 'lucide-react'
import { cancelSessionWatch, createSessionWatch, listSessionWatches } from '../../api/aiSessionsP3.ts'
import type { CreateSessionWatchRequest, SessionWatch } from '../../api/aiSessionsP3.ts'
import { Alert } from '../../components/ui/alert'
import { Badge, type BadgeProps } from '../../components/ui/badge'
import { CdsButton, EmptyState, Loading, Mono } from '../../components/ui'
import { Input } from '../../components/ui/input'
import { Textarea } from '../../components/ui/textarea'
import { ZwButton } from './ui/primitives'

const WATCH_STATUS_META: Record<string, { label: string; tone: BadgeProps['tone'] }> = {
  active: { label: '盯盘中', tone: 'interact' },
  completed: { label: '已完成', tone: 'success' },
  cancelled: { label: '已取消', tone: 'neutral' },
  expired: { label: '已到期', tone: 'warning' },
  stopped_budget: { label: '预算中止', tone: 'warning' },
  stopped_revoked: { label: '权限撤销', tone: 'error' },
  stopped_error: { label: '异常停止', tone: 'error' },
}

const ROUND_STATUS_META: Record<string, { label: string; tone: BadgeProps['tone'] }> = {
  running: { label: '采样中', tone: 'info' },
  completed: { label: '已采样', tone: 'success' },
  skipped_busy: { label: '忙碌跳过', tone: 'warning' },
  failed: { label: '失败', tone: 'error' },
  cancelled: { label: '已取消', tone: 'neutral' },
}

function defaultExpiresLocal(intervalSec: number, maxRounds: number): string {
  const totalMs = (Math.max(intervalSec, 30) * Math.max(maxRounds, 1) + 600) * 1000
  const d = new Date(Date.now() + totalMs)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`
}

export interface SessionWatchBarProps {
  sessionId: string
  readOnly?: boolean
  defaultFormOpen?: boolean
  listFn?: (sessionId: string) => Promise<SessionWatch[]>
  createFn?: (sessionId: string, body: CreateSessionWatchRequest) => Promise<SessionWatch>
  cancelFn?: (sessionId: string, watchId: string) => Promise<SessionWatch>
  onWatchesChange?: (watches: SessionWatch[]) => void
  className?: string
}

export function SessionWatchBar({
  sessionId,
  readOnly = false,
  defaultFormOpen = false,
  listFn = listSessionWatches,
  createFn = createSessionWatch,
  cancelFn = cancelSessionWatch,
  onWatchesChange,
  className,
}: SessionWatchBarProps) {
  const [watches, setWatches] = useState<SessionWatch[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [formOpen, setFormOpen] = useState(defaultFormOpen)
  const [prompt, setPrompt] = useState('')
  const [intervalSec, setIntervalSec] = useState('120')
  const [maxRounds, setMaxRounds] = useState('5')
  const [maxCostUsd, setMaxCostUsd] = useState('')
  const [stopCondition, setStopCondition] = useState('')
  const [expiresAt, setExpiresAt] = useState(() => defaultExpiresLocal(120, 5))
  const [submitting, setSubmitting] = useState(false)
  const [cancellingId, setCancellingId] = useState<string | null>(null)

  const latestSessionRef = useRef(sessionId)
  useEffect(() => {
    latestSessionRef.current = sessionId
  }, [sessionId])

  const loadWatches = useCallback(async (sid: string) => {
    if (!sid) return
    setError(null)
    try {
      const list = await listFn(sid)
      if (latestSessionRef.current !== sid) return
      setWatches(list)
      onWatchesChange?.(list)
    } catch (e) {
      if (latestSessionRef.current !== sid) return
      setError((e as Error).message || '加载盯盘任务失败')
    } finally {
      if (latestSessionRef.current === sid) setLoading(false)
    }
  }, [listFn, onWatchesChange])

  useEffect(() => {
    if (!sessionId) return
    let alive = true
    listFn(sessionId)
      .then((list) => {
        if (!alive) return
        setWatches(list)
        setError(null)
        onWatchesChange?.(list)
      })
      .catch((e: Error) => {
        if (!alive) return
        setError(e.message || '加载盯盘任务失败')
      })
      .finally(() => {
        if (alive) setLoading(false)
      })
    return () => {
      alive = false
    }
  }, [sessionId, listFn, onWatchesChange])

  const handleSubmit = async () => {
    if (readOnly || submitting) return
    const cleanPrompt = prompt.trim()
    if (!cleanPrompt) {
      setError('请填写盯盘观察目标（prompt）')
      return
    }
    const parsedInterval = Number(intervalSec)
    if (!Number.isFinite(parsedInterval) || parsedInterval < 30) {
      setError('采样间隔需 >= 30 秒')
      return
    }
    const parsedRounds = Number(maxRounds)
    if (!Number.isFinite(parsedRounds) || parsedRounds < 1 || parsedRounds > 20) {
      setError('最大轮次需在 1 ~ 20 之间')
      return
    }
    const parsedCost = maxCostUsd.trim() ? Number(maxCostUsd) : 0
    if (maxCostUsd.trim() && (!Number.isFinite(parsedCost) || parsedCost < 0)) {
      setError('总预算上限需为非负数字')
      return
    }

    let expiresIso: string | undefined
    if (expiresAt.trim()) {
      const exp = new Date(expiresAt)
      if (Number.isNaN(exp.getTime())) { setError('截止时间格式无效'); return }
      if (exp.getTime() <= Date.now()) { setError('截止时间必须晚于当前时间'); return }
      expiresIso = exp.toISOString()
    }

    const body: CreateSessionWatchRequest = {
      prompt: cleanPrompt,
      interval_sec: Math.round(parsedInterval),
      max_rounds: Math.round(parsedRounds),
      ...(parsedCost > 0 ? { max_cost_usd: parsedCost } : {}),
      ...(stopCondition.trim() ? { stop_condition: stopCondition.trim() } : {}),
      ...(expiresIso ? { expires_at: expiresIso } : {}),
    }

    const reqSid = sessionId
    setSubmitting(true)
    setError(null)
    try {
      const created = await createFn(reqSid, body)
      if (latestSessionRef.current !== reqSid) return
      setWatches((prev) => {
        const next = [created, ...prev.filter((w) => w.watch_id !== created.watch_id)]
        onWatchesChange?.(next)
        return next
      })
      setPrompt('')
      setStopCondition('')
      setFormOpen(false)
    } catch (e) {
      if (latestSessionRef.current !== reqSid) return
      setError((e as Error).message || '创建盯盘任务失败')
    } finally {
      if (latestSessionRef.current === reqSid) setSubmitting(false)
    }
  }

  const handleCancel = async (watchId: string) => {
    if (readOnly || cancellingId) return
    const reqSid = sessionId
    setCancellingId(watchId)
    setError(null)
    try {
      const updated = await cancelFn(reqSid, watchId)
      if (latestSessionRef.current !== reqSid) return
      setWatches((prev) => {
        const next = prev.map((w) => (w.watch_id === watchId ? { ...w, ...updated } : w))
        onWatchesChange?.(next)
        return next
      })
    } catch (e) {
      if (latestSessionRef.current !== reqSid) return
      setError((e as Error).message || '取消盯盘任务失败')
    } finally {
      if (latestSessionRef.current === reqSid) setCancellingId(null)
    }
  }

  const submitOnEnter = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.nativeEvent.isComposing || e.keyCode === 229) return
    if (e.key === 'Enter') {
      e.preventDefault()
      void handleSubmit()
    }
  }

  const activeCount = watches.filter((w) => w.status === 'active').length

  return (
    <div data-cds="SessionWatchBar" className={['flex flex-col gap-3', className].filter(Boolean).join(' ')}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 text-body font-semibold text-[var(--cds-text-primary)]">
          <Eye size={14} aria-hidden="true" className="text-[var(--cds-interact-text)]" />
          <span>有界盯盘 (/watch)</span>
          {activeCount > 0 && (
            <Badge tone="interact" size="sm" className="tabular-nums">
              {activeCount} 运行中
            </Badge>
          )}
        </div>
        <div className="flex items-center gap-1.5">
          <ZwButton
            size="xxs"
            variant="ghost"
            onClick={() => void loadWatches(sessionId)}
          >
            <RefreshCw size={12} aria-hidden="true" />
            刷新
          </ZwButton>
          {!readOnly && (
            <CdsButton
              size="xxs"
              variant={formOpen ? 'secondary' : 'tinted'}
              icon={<Plus size={12} aria-hidden="true" />}
              onClick={() => setFormOpen((v) => !v)}
            >
              {formOpen ? '收起表单' : '发起盯盘'}
            </CdsButton>
          )}
        </div>
      </div>

      <div className="text-caption text-[var(--cds-text-tertiary)]">
        每轮按创建者实时只读权限重新校验，不授予通知或受控自愈令牌；会话交互忙时跳过该轮，不积压追补。
      </div>

      {error && <Alert tone="error" showIcon title={error} />}

      {formOpen && !readOnly && (
        <div
          data-cds="SessionWatchForm"
          className="flex flex-col gap-2.5 rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] p-3"
        >
          <div>
            <label className="mb-1 block text-caption font-medium text-[var(--cds-text-secondary)]">
              盯盘目标（必填）
            </label>
            <Textarea
              aria-label="盯盘目标"
              rows={2}
              placeholder="例如：观察 default Pod 重启次数与 OOM 事件是否持续上升"
              value={prompt}
              onChange={(e) => setPrompt(e.target.value)}
              onKeyDown={(e) => {
                if (e.nativeEvent.isComposing || e.keyCode === 229) return
                if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
                  e.preventDefault()
                  void handleSubmit()
                }
              }}
            />
          </div>

          <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-caption font-medium text-[var(--cds-text-secondary)]">采样间隔（秒，默认 120）</label>
              <Input aria-label="采样间隔" type="number" min={30} value={intervalSec} onValueChange={setIntervalSec} onKeyDown={submitOnEnter} />
            </div>
            <div>
              <label className="mb-1 block text-caption font-medium text-[var(--cds-text-secondary)]">最大轮次（默认 5，上限 20）</label>
              <Input aria-label="最大轮次" type="number" min={1} max={20} value={maxRounds} onValueChange={setMaxRounds} onKeyDown={submitOnEnter} />
            </div>
            <div>
              <label className="mb-1 block text-caption font-medium text-[var(--cds-text-secondary)]">总预算上限（USD，可选）</label>
              <Input aria-label="总预算上限" type="number" min={0} step="0.01" placeholder="例如 0.50" value={maxCostUsd} onValueChange={setMaxCostUsd} onKeyDown={submitOnEnter} />
            </div>
            <div>
              <label className="mb-1 block text-caption font-medium text-[var(--cds-text-secondary)]">截止时间</label>
              <Input aria-label="截止时间" type="datetime-local" value={expiresAt} onValueChange={setExpiresAt} />
            </div>
          </div>

          <div>
            <label className="mb-1 block text-caption font-medium text-[var(--cds-text-secondary)]">提前停止条件（可选）</label>
            <Input aria-label="提前停止条件" placeholder="例如：连续 2 轮无新增 OOM 或重启计数稳定" value={stopCondition} onValueChange={setStopCondition} onKeyDown={submitOnEnter} />
          </div>

          <div className="flex justify-end gap-2">
            <ZwButton size="xxs" variant="ghost" onClick={() => setFormOpen(false)}>
              取消
            </ZwButton>
            <CdsButton
              size="xxs"
              variant="primary"
              loading={submitting}
              onClick={() => void handleSubmit()}
            >
              创建盯盘任务
            </CdsButton>
          </div>
        </div>
      )}

      {loading ? (
        <Loading label="加载盯盘记录…" />
      ) : watches.length === 0 ? (
        <EmptyState title="暂无盯盘任务" hint="点击「发起盯盘」或输入 /watch 显式创建。" />
      ) : (
        <div className="flex flex-col gap-2">
          {watches.map((w) => {
            const st = WATCH_STATUS_META[w.status] ?? { label: w.status, tone: 'neutral' as const }
            const isActive = w.status === 'active'
            return (
              <div
                key={w.watch_id}
                data-watch-id={w.watch_id}
                data-watch-status={w.status}
                className="flex flex-col gap-2 rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3 py-2.5"
              >
                <div className="flex flex-wrap items-start justify-between gap-2">
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <Badge tone={st.tone} size="sm">{st.label}</Badge>
                      <span className="text-caption tabular-nums text-[var(--cds-text-secondary)]">
                        {w.completed_rounds} / {w.max_rounds} 轮
                      </span>
                      <span className="text-caption tabular-nums text-[var(--cds-text-muted)]">
                        每 {w.interval_sec}s
                      </span>
                      {w.max_cost_usd > 0 && (
                        <span className="text-caption tabular-nums text-[var(--cds-text-muted)]">
                          ${w.spent_cost_usd.toFixed(4)} / ${w.max_cost_usd.toFixed(2)}
                        </span>
                      )}
                    </div>
                    <div className="mt-1 text-footnote text-[var(--cds-text-primary)] break-words">
                      {w.prompt}
                    </div>
                    <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-0.5 text-caption tabular-nums text-[var(--cds-text-muted)]">
                      <span>截止: {w.expires_at}</span>
                      {w.stop_condition && <span>条件: {w.stop_condition}</span>}
                      {w.stop_reason && <span>停止原因: {w.stop_reason}</span>}
                      <span>ID: <Mono>{w.watch_id}</Mono></span>
                    </div>
                  </div>
                  {isActive && !readOnly && (
                    <CdsButton
                      size="xxs"
                      variant="danger"
                      loading={cancellingId === w.watch_id}
                      aria-label={`取消盯盘 ${w.watch_id}`}
                      icon={<Square size={10} aria-hidden="true" />}
                      onClick={() => void handleCancel(w.watch_id)}
                    >
                      取消盯盘
                    </CdsButton>
                  )}
                </div>

                {w.rounds && w.rounds.length > 0 && (
                  <div className="flex flex-col gap-1 pt-2 border-t border-[var(--cds-border-subtle)]">
                    {w.rounds.map((r) => {
                      const rm = ROUND_STATUS_META[r.status] ?? { label: r.status, tone: 'neutral' as const }
                      return (
                        <div
                          key={`${r.watch_id}:${r.round_no}`}
                          className="flex flex-col gap-0.5 rounded-[var(--cds-radius)] bg-[var(--cds-surface-2)] px-2.5 py-1.5 text-caption sm:flex-row sm:items-center sm:justify-between sm:gap-2"
                        >
                          <div className="flex flex-wrap items-center gap-1.5 min-w-0">
                            <span className="tabular-nums font-medium text-[var(--cds-text-secondary)]">
                              R{r.round_no}
                            </span>
                            <Badge tone={rm.tone} size="sm">{rm.label}</Badge>
                            <span className="text-[var(--cds-text-primary)] break-words">{r.summary || '—'}</span>
                          </div>
                          <div className="flex shrink-0 items-center gap-2 tabular-nums text-[var(--cds-text-muted)]">
                            {r.cost_usd > 0 && <span>${r.cost_usd.toFixed(4)}</span>}
                            <span>{r.sampled_at}</span>
                          </div>
                        </div>
                      )
                    })}
                  </div>
                )}
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}
