import { useEffect, useRef, useState } from 'react'
import { ChevronDown, ChevronRight, RefreshCw, Sparkles } from 'lucide-react'
import {
  getPersonalMemoryPreferences,
  listMemoryDreamRuns,
  setPersonalMemoryPreferences,
  triggerMemoryDreamRun,
} from '../../api/aiMemory.ts'
import type {
  MemoryDreamRun,
  PersonalMemoryPreferences,
} from '../../api/aiMemory.ts'
import { Switch } from '../../components/ui/switch'
import { formatTime } from '../../lib/format'
import { useZhiweiMemoryEvents } from '../../stores/useZhiweiMemoryEvents'
import { notify } from '../../lib/notify'
import { ZwBadge, ZwButton, ZwSkeleton } from './ui/primitives'

type PrefKey = 'auto_memory_enabled' | 'hygiene_enabled'

const RUN_STATUS_META: Record<string, { label: string; tone: 'success' | 'info' | 'error' | 'warning' | 'neutral' }> = {
  succeeded: { label: '已完成', tone: 'success' },
  running: { label: '整理中', tone: 'info' },
  failed: { label: '失败', tone: 'error' },
  skipped: { label: '已跳过', tone: 'warning' },
}

function formatRunSummary(run: MemoryDreamRun): string {
  const parts: string[] = []
  if (run.scanned_memories) parts.push(`检查 ${run.scanned_memories} 条记忆`)
  if (run.archived_count) parts.push(`归档 ${run.archived_count} 条`)
  if (run.merged_count) parts.push(`合并 ${run.merged_count} 条`)
  if (run.conflict_count) parts.push(`待核对 ${run.conflict_count} 条`)
  if (run.skipped_count) parts.push(`跳过 ${run.skipped_count} 条`)
  if (run.failed_count) parts.push(`失败 ${run.failed_count} 条`)
  if ((run.scanned_sessions ?? 0) > 0) parts.push(`扫描 ${run.scanned_sessions} 个会话`)
  if ((run.proposed_count ?? 0) > 0) parts.push(`建议 +${run.proposed_count}`)
  if ((run.deduped_count ?? 0) > 0) parts.push(`去重 ${run.deduped_count}`)
  if ((run.governance_suggestions?.length ?? 0) > 0) {
    parts.push(`治理建议 ${run.governance_suggestions!.length}`)
  }
  if (parts.length > 0) return parts.join(' · ')
  return '无新增变更'
}

function formatRunDuration(run: MemoryDreamRun): string {
  if (!run.started_at || !run.finished_at) return ''
  const ms = Date.parse(run.finished_at) - Date.parse(run.started_at)
  if (!Number.isFinite(ms) || ms <= 0) return ''
  return `${Math.max(1, Math.round(ms / 1000))}s · `
}

export interface PersonalMemoryControlStripProps {
  onRunCompleted?: () => void
}

export function PersonalMemoryControlStrip({ onRunCompleted }: PersonalMemoryControlStripProps) {
  const [prefs, setPrefs] = useState<PersonalMemoryPreferences | null>(null)
  const [savingKey, setSavingKey] = useState<PrefKey | null>(null)
  const [failed, setFailed] = useState(false)
  const [attempt, setAttempt] = useState(0)

  const [runningNow, setRunningNow] = useState(false)
  const [historyOpen, setHistoryOpen] = useState(false)
  const [runs, setRuns] = useState<MemoryDreamRun[] | null>(null)
  const [runsLoading, setRunsLoading] = useState(false)
  const [runsError, setRunsError] = useState<string | null>(null)
  const runsRequest = useRef(0)

  useEffect(() => {
    let active = true
    getPersonalMemoryPreferences()
      .then((res) => {
        if (!active) return
        if (typeof res?.auto_memory_enabled === 'boolean' && typeof res.hygiene_enabled === 'boolean' && Number.isSafeInteger(res.revision)) {
          setPrefs(res)
          setFailed(false)
        } else {
          setFailed(true)
        }
      })
      .catch(() => {
        if (active) setFailed(true)
      })
    return () => {
      active = false
    }
  }, [attempt])

  const loadRuns = async () => {
    const request = ++runsRequest.current
    setRunsLoading(true)
    setRunsError(null)
    try {
      const list = await listMemoryDreamRuns({ scope: 'personal', limit: 10 })
      if (request === runsRequest.current) setRuns(list)
    } catch (e) {
      if (request === runsRequest.current) setRunsError((e as Error).message || '加载整理历史失败')
    } finally {
      if (request === runsRequest.current) setRunsLoading(false)
    }
  }

  useEffect(() => useZhiweiMemoryEvents.subscribe((next, prev) => {
    if (next.refreshSeq !== prev.refreshSeq && historyOpen) void loadRuns()
  }), [historyOpen])

  const saveField = async (key: PrefKey, next: boolean) => {
    if (savingKey || !prefs || next === prefs[key]) return
    setSavingKey(key)
    try {
      const res = await setPersonalMemoryPreferences({ [key]: next, expected_revision: prefs.revision })
      if (res?.[key] !== next || !Number.isSafeInteger(res.revision)) throw new Error('偏好未生效')
      setPrefs(res)
    } catch {
      notify.error('无法确认自动整理设置，正在重新读取', { toasterId: 'ai' })
      setPrefs(null)
      setAttempt((n) => n + 1)
    } finally {
      setSavingKey(null)
    }
  }

  const handleToggleHistory = () => {
    const next = !historyOpen
    setHistoryOpen(next)
    if (next && !runsLoading) {
      void loadRuns()
    }
  }

  const handleRunNow = async () => {
    if (runningNow) return
    setRunningNow(true)
    try {
      const run = await triggerMemoryDreamRun({ scope: 'personal', force: true })
      const summary = run ? formatRunSummary(run) : '无新增变更'
      if (run?.status === 'failed') {
        notify.error('个人记忆整理失败', {
          toasterId: 'ai',
          description: run.error_msg || summary,
        })
      } else if (run?.status === 'skipped') {
        notify.warning('本次整理已跳过', {
          toasterId: 'ai',
          description: run.error_msg || summary,
        })
      } else if (run?.status === 'succeeded') {
        notify.success('个人记忆整理完成', {
          toasterId: 'ai',
          description: summary,
        })
      } else {
        notify.info('个人记忆整理已提交', {
          toasterId: 'ai',
          description: summary,
        })
      }
      onRunCompleted?.()
      await loadRuns()
    } catch (e) {
      notify.error((e as Error).message || '触发个人记忆整理失败', { toasterId: 'ai' })
    } finally {
      setRunningNow(false)
    }
  }

  const busy = Boolean(savingKey) || prefs === null

  return (
    <div
      data-cds="PersonalMemoryControlStrip"
      className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-3 flex flex-col gap-3"
    >
      {failed ? (
        <div role="alert" className="flex items-center justify-between gap-2 text-footnote text-ink-secondary">
          无法读取个人设置
          <ZwButton size="sm" variant="secondary" onClick={() => { setFailed(false); setAttempt((n) => n + 1) }}>重试</ZwButton>
        </div>
      ) : (
        <div className="grid gap-4 md:grid-cols-2">
          <div className="flex items-start justify-between gap-3">
            <div>
              <div className="text-body font-medium text-ink">自动记忆</div>
              <p className="m-0 mt-1 text-footnote text-ink-secondary">从对话中保存长期偏好和稳定约定。手动编辑的内容需你确认才能改写。</p>
            </div>
            <Switch aria-label="自动记忆" checked={prefs?.auto_memory_enabled === true} loading={busy}
              onCheckedChange={(v) => void saveField('auto_memory_enabled', v)} />
          </div>
          <div className="flex items-start justify-between gap-3">
            <div>
              <div className="text-body font-medium text-ink">定期整理</div>
              <p className="m-0 mt-1 text-footnote text-ink-secondary">仅整理已保存的自动笔记，合并重复项并归档过期内容。不会扫描聊天记录。</p>
            </div>
            <Switch aria-label="定期整理" checked={prefs?.hygiene_enabled === true} loading={busy}
              onCheckedChange={(v) => void saveField('hygiene_enabled', v)} />
          </div>
        </div>
      )}

      <div className="flex items-center justify-between gap-2 flex-wrap pt-2 border-t border-[var(--cds-border-subtle)]">
        <button
          type="button"
          onClick={handleToggleHistory}
          aria-expanded={historyOpen}
          className="inline-flex items-center gap-1 border-0 bg-transparent p-0 text-footnote font-medium text-ink-secondary hover:text-ink cursor-pointer"
        >
          {historyOpen ? (
            <ChevronDown size={14} aria-hidden="true" />
          ) : (
            <ChevronRight size={14} aria-hidden="true" />
          )}
          <span>整理历史 · 最近 10 次</span>
          {runs !== null && (
            <span className="text-caption text-ink-muted tabular-nums">({runs.length})</span>
          )}
        </button>

        <div className="flex items-center gap-1.5 shrink-0">
          {historyOpen && (
            <ZwButton
              variant="ghost"
              size="xs"
              disabled={runsLoading}
              aria-label="刷新整理历史"
              onClick={() => void loadRuns()}
            >
              <RefreshCw
                size={12}
                aria-hidden="true"
                className={runsLoading ? 'animate-spin motion-reduce:animate-none' : undefined}
              />
            </ZwButton>
          )}
          <ZwButton
            variant="tinted"
            size="xs"
            loading={runningNow}
            onClick={() => void handleRunNow()}
          >
            <Sparkles size={13} aria-hidden="true" />
            <span>{runningNow ? '整理中…' : '立即整理'}</span>
          </ZwButton>
        </div>
      </div>

      <div className="cds-grid-collapse" data-open={historyOpen ? 'true' : 'false'}>
        <div className="cds-grid-collapse-inner">
          <div className="pt-1 flex flex-col gap-1.5">
            {runsLoading && runs === null && (
              <div className="flex flex-col gap-1.5">
                <ZwSkeleton className="h-9 w-full" />
                <ZwSkeleton className="h-9 w-full" />
              </div>
            )}
            {runsError && (
              <div role="alert" className="text-caption text-[var(--cds-error)]">
                {runsError}
              </div>
            )}
            {!runsError && runs?.length === 0 && (
              <div className="text-caption text-ink-muted py-1">暂无整理执行记录</div>
            )}
            {runs && (
              runs.map((run) => {
                const meta = RUN_STATUS_META[run.status] ?? { label: run.status, tone: 'neutral' as const }
                const ts = run.finished_at || run.started_at
                const duration = formatRunDuration(run)
                return (
                  <div
                    key={run.run_id}
                    data-dream-run-id={run.run_id}
                    className="rounded-cds-sm bg-[var(--cds-surface-2)] px-2.5 py-2 flex items-center justify-between gap-2 flex-wrap"
                  >
                    <div className="flex items-center gap-2 min-w-0 flex-wrap">
                      <ZwBadge tone={meta.tone}>{meta.label}</ZwBadge>
                      <span className="text-caption text-ink-secondary truncate tabular-nums">
                        {run.error_msg ? run.error_msg : formatRunSummary(run)}
                      </span>
                    </div>
                    <span className="text-caption text-ink-muted tabular-nums shrink-0">
                      {duration}
                      {ts ? formatTime(ts) : '—'}
                    </span>
                  </div>
                )
              })
            )}
          </div>
        </div>
      </div>
    </div>
  )
}
