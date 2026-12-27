import { useEffect, useRef, useState } from 'react'
import { useZhiweiClock } from '../../lib/zhiweiClock'
import { AlertTriangle, ChevronDown, ChevronRight, CornerDownLeft, Cpu, Layers, Send, Wrench } from 'lucide-react'
import { isTaskNotActiveError, steerSession } from '../../api/aiPlugins.ts'
import { describeTool } from '../../lib/toolLabel'
import { fmtTokenCount } from '../../lib/sessionListModel'
import { useZhiweiStore } from '../../stores/useZhiweiStore'
import type { SubagentFallbackState, SubagentLiveItem } from '../../stores/useZhiweiStore'
import { SubagentStatus } from './SubagentStatus'
import { Input } from '../../components/ui/input'
import { StatusDot } from '../../components/ui'
import { ZwBadge, ZwButton, ZwCard } from './ui/primitives'
import { formatSubagentElapsed, getSubagentRoleMeta } from './workbenchModel'

interface LiveSubagentGridProps {
  subagents: Record<string, SubagentLiveItem>
  subagentFallback?: SubagentFallbackState | null
  sessionId?: string
  turnId?: string | null
  readOnly?: boolean
  onInspectSubagent?: (subagentId: string) => void
  steerFn?: typeof steerSession
  fallbackOnly?: boolean
  fallbackOnlyWhenIdle?: boolean
}

interface SubagentCostFields {
  cost_usd?: number
  cost_amount?: number
  cost_currency?: string
}

const EXTENDED_STATUS_BADGE: Record<string, { label: string; tone: 'neutral' | 'interact' | 'warning' | 'info' }> = {
  queued: { label: '排队中', tone: 'neutral' },
  verifying: { label: '校验中', tone: 'info' },
  fallback: { label: '已回退', tone: 'warning' },
}

function resolveRawStatus(item: SubagentLiveItem): string {
  return String(item.raw_status ?? item.status ?? '').toLowerCase()
}

function isSteerableTask(item: SubagentLiveItem): boolean {
  const st = resolveRawStatus(item)
  if (st === 'queued' || st === 'running' || st === 'verifying' || st === 'fallback') return true
  return item.status === 'running' && st !== 'completed' && st !== 'failed' && st !== 'stopped'
}

function formatTaskCost(item: SubagentLiveItem): string | null {
  const u = (item.usage ?? null) as (SubagentCostFields | null)
  const itemCost = item as SubagentLiveItem & SubagentCostFields
  const amount =
    typeof u?.cost_amount === 'number' && Number.isFinite(u.cost_amount)
      ? u.cost_amount
      : typeof u?.cost_usd === 'number' && Number.isFinite(u.cost_usd)
        ? u.cost_usd
        : typeof itemCost.cost_amount === 'number' && Number.isFinite(itemCost.cost_amount)
          ? itemCost.cost_amount
          : typeof itemCost.cost_usd === 'number' && Number.isFinite(itemCost.cost_usd)
            ? itemCost.cost_usd
            : null
  if (amount === null || amount <= 0) return null
  const currency = (u?.cost_currency || itemCost.cost_currency || 'USD').toUpperCase()
  const prefix = currency === 'CNY' ? '¥' : '$'
  return `${prefix}${amount < 0.01 ? amount.toFixed(4) : amount.toFixed(2)}`
}

export function LiveSubagentGrid({
  subagents,
  subagentFallback,
  sessionId,
  turnId,
  readOnly = false,
  onInspectSubagent,
  steerFn = steerSession,
  fallbackOnly = false,
  fallbackOnlyWhenIdle = false,
}: LiveSubagentGridProps) {
  const storeFallback = useZhiweiStore(
    (s) => s.sessionsById[s.activeSessionId]?.subagentFallback ?? null,
  )
  const activeStoreSessionId = useZhiweiStore((s) => s.activeSessionId)
  const effectiveSessionId = sessionId ?? (activeStoreSessionId && activeStoreSessionId !== '__new__' ? activeStoreSessionId : '')
  const latestSessionIdRef = useRef(effectiveSessionId)
  useEffect(() => {
    latestSessionIdRef.current = effectiveSessionId
  }, [effectiveSessionId])
  const items = Object.values(subagents).toSorted((a, b) => a.startedAt - b.startedAt)
  const itemWithFallback = items.find((s) => Boolean(s.fallbackReason) || resolveRawStatus(s) === 'fallback')
  const resolvedFallback: SubagentFallbackState | null =
    subagentFallback ??
    (itemWithFallback?.fallbackReason
      ? {
          reason: itemWithFallback.fallbackReason,
          from_model: itemWithFallback.fallbackFromModel,
          to_model: itemWithFallback.fallbackToModel || itemWithFallback.model,
          provider_id: itemWithFallback.provider_id,
          timestamp: itemWithFallback.startedAt,
        }
      : storeFallback)
  const runningCount = items.filter((s) => isSteerableTask(s)).length
  const allCompleted = items.length > 0 && runningCount === 0
  const effectiveFallbackOnly = fallbackOnly || (fallbackOnlyWhenIdle && runningCount === 0)

  const [manualExpanded, setManualExpanded] = useState<boolean | null>(null)
  const [prevSessionId, setPrevSessionId] = useState(effectiveSessionId)
  const [openSteerId, setOpenSteerId] = useState<string | null>(null)
  const [steerDrafts, setSteerDrafts] = useState<Record<string, string>>({})
  const [steerBusyId, setSteerBusyId] = useState<string | null>(null)
  const [steerFeedback, setSteerFeedback] = useState<Record<string, { kind: 'ok' | 'warning' | 'error'; text: string }>>({})
  if (prevSessionId !== effectiveSessionId) {
    setPrevSessionId(effectiveSessionId)
    setOpenSteerId(null)
    setSteerDrafts({})
    setSteerBusyId(null)
    setSteerFeedback({})
  }
  const [prevRunningKey, setPrevRunningKey] = useState(`${items.length}:${runningCount > 0}`)
  const runningKey = `${items.length}:${runningCount > 0}`
  if (prevRunningKey !== runningKey) {
    setPrevRunningKey(runningKey)
    if (runningCount > 0) {
      setManualExpanded(true)
    } else if (allCompleted) {
      // Auto-collapse when all subagents finish
      setManualExpanded(false)
    }
  }

  const expanded = manualExpanded ?? runningCount > 0

  const nowMs = useZhiweiClock(runningCount > 0, 500)

  if (items.length === 0 && !resolvedFallback) return null

  const totalTokens = items.reduce((acc, s) => acc + (s.usage?.total_tokens ?? 0), 0)
  const totalTools = items.reduce((acc, s) => acc + (s.usage?.tool_uses ?? s.step ?? 0), 0)
  const errCount = items.filter((s) => s.status === 'error').length
  const fallbackBanner = resolvedFallback ? (
    <ZwCard
      data-cds="SubagentFallbackBanner"
      className={
        items.length > 0
          ? 'mb-1.5 px-3 py-2 border-l-[3px] border-l-[var(--cds-warning)] flex items-start gap-2'
          : 'px-3 py-2 border-l-[3px] border-l-[var(--cds-warning)] flex items-start gap-2'
      }
    >
      <AlertTriangle
        size={14}
        className="text-[var(--cds-warning)] shrink-0 mt-0.5"
        aria-hidden="true"
      />
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-2 flex-wrap">
          <span className="text-footnote font-semibold text-[var(--cds-text-primary)]">
            子代理模型已自动回退为主模型
          </span>
          {(resolvedFallback.from_model || resolvedFallback.to_model) && (
            <ZwBadge tone="warning">
              {resolvedFallback.from_model && resolvedFallback.to_model
                ? `${resolvedFallback.from_model} → ${resolvedFallback.to_model}`
                : resolvedFallback.to_model || resolvedFallback.from_model}
            </ZwBadge>
          )}
        </div>
        {resolvedFallback.reason && (
          <div className="mt-0.5 text-caption text-[var(--cds-text-secondary)]">
            {resolvedFallback.reason}
          </div>
        )}
      </div>
    </ZwCard>
  ) : null

  if (effectiveFallbackOnly) {
    if (!fallbackBanner) return null
    return (
      <div data-cds="LiveSubagentGrid" className="my-2">
        {fallbackBanner}
      </div>
    )
  }

  if (items.length === 0) {
    return (
      <div data-cds="LiveSubagentGrid" className="my-2">
        {fallbackBanner}
      </div>
    )
  }

  return (
    <div data-cds="LiveSubagentGrid" className="my-2">
      {fallbackBanner}
      <button
        type="button"
        onClick={() => setManualExpanded((prev) => !(prev ?? runningCount > 0))}
        aria-expanded={expanded}
        className="w-full flex items-center justify-between gap-2 px-3 py-2 rounded-[var(--cds-radius)] bg-[var(--cds-surface-2)] shadow-[var(--cds-panel-shadow)] hover:bg-[var(--cds-surface-3)] transition-colors text-left cursor-pointer border-0"
      >
        <div className="flex items-center gap-2 min-w-0">
          {expanded ? (
            <ChevronDown size={14} className="text-[var(--cds-text-tertiary)] shrink-0" aria-hidden="true" />
          ) : (
            <ChevronRight size={14} className="text-[var(--cds-text-tertiary)] shrink-0" aria-hidden="true" />
          )}
          <StatusDot kind={runningCount > 0 ? 'running' : errCount > 0 ? 'error' : 'ready'} />
          <Layers size={14} className="text-[var(--cds-interact-text)] shrink-0" aria-hidden="true" />
          <span className="text-body font-medium text-[var(--cds-text-primary)] truncate">
            {runningCount > 0
              ? `只读子代理并行探查中（${runningCount}/${items.length} 运行中）`
              : `只读子代理已结束（${items.length} 个任务）`}
          </span>
        </div>

        <div className="flex items-center gap-2 shrink-0 text-caption text-[var(--cds-text-tertiary)] tabular-nums">
          {totalTools > 0 && <span>{totalTools} 次调用</span>}
          {totalTokens > 0 && <span>{fmtTokenCount(totalTokens)} tok</span>}
          {errCount > 0 && <ZwBadge tone="error">{errCount} 异常</ZwBadge>}
        </div>
      </button>

      <div className="cds-grid-collapse mt-1.5" data-open={expanded ? 'true' : 'false'}>
        <div className="cds-grid-collapse-inner">
          <div className="grid grid-cols-1 md:grid-cols-2 gap-2 pt-0.5 pb-1">
            {items.map((item) => {
              const role = getSubagentRoleMeta(item.subagent_type || item.name)
              const rawStatus = resolveRawStatus(item)
              const extBadge = EXTENDED_STATUS_BADGE[rawStatus]
              const steerable = !readOnly && isSteerableTask(item) && Boolean(effectiveSessionId)
              const targetTaskId = item.task_id || item.id
              const taskCost = formatTaskCost(item)
              const draft = steerDrafts[item.id] ?? ''
              const feedback = steerFeedback[item.id]
              const isSteerOpen = openSteerId === item.id
              const isSteerBusy = steerBusyId === item.id
              const toolDesc = item.status === 'running' && item.last_tool_name
                ? describeTool(item.last_tool_name, {}).text
                : null
              const toolUses = item.usage?.tool_uses ?? item.step ?? 0
              const tokens = item.usage?.total_tokens ?? 0

              const submitTargetedSteer = async () => {
                const msg = draft.trim()
                if (readOnly || !effectiveSessionId || !msg || steerBusyId) return
                const reqSessionId = effectiveSessionId
                setSteerBusyId(item.id)
                setSteerFeedback((prev) => {
                  const next = { ...prev }
                  delete next[item.id]
                  return next
                })
                try {
                  await steerFn({
                    session_id: reqSessionId,
                    ...(turnId ? { turn_id: turnId } : {}),
                    message: msg,
                    mode: 'steer',
                    target_task_id: targetTaskId,
                  })
                  if (latestSessionIdRef.current !== reqSessionId) return
                  setSteerDrafts((prev) => ({ ...prev, [item.id]: '' }))
                  setOpenSteerId(null)
                  setSteerFeedback((prev) => ({
                    ...prev,
                    [item.id]: { kind: 'ok', text: '定向插话已送达该子代理' },
                  }))
                } catch (e) {
                  if (latestSessionIdRef.current !== reqSessionId) return
                  if (isTaskNotActiveError(e)) {
                    setSteerFeedback((prev) => ({
                      ...prev,
                      [item.id]: {
                        kind: 'warning',
                        text: '目标子代理已结束或不可用（409），草稿已保留，未转发至主代理',
                      },
                    }))
                  } else {
                    setSteerFeedback((prev) => ({
                      ...prev,
                      [item.id]: { kind: 'error', text: (e as Error).message || '定向插话失败，草稿已保留' },
                    }))
                  }
                } finally {
                  if (latestSessionIdRef.current === reqSessionId) {
                    setSteerBusyId(null)
                  }
                }
              }

              return (
                <ZwCard
                  key={item.id}
                  data-task-id={targetTaskId}
                  interactive={Boolean(onInspectSubagent)}
                  onClick={onInspectSubagent ? () => onInspectSubagent(item.id) : undefined}
                  className="px-3 py-2.5 flex flex-col gap-1.5"
                >
                  <div className="flex items-center justify-between gap-2 min-w-0">
                    <div className="flex items-center gap-1.5 min-w-0 flex-wrap">
                      {extBadge ? (
                        <ZwBadge tone={extBadge.tone} data-cds="SubagentExtendedStatus">
                          {extBadge.label}
                        </ZwBadge>
                      ) : (
                        <SubagentStatus item={item} />
                      )}
                      <ZwBadge tone={role.tone}>{role.shortLabel}</ZwBadge>
                      {(item.model_label || item.model) && (
                        <span className="inline-flex items-center gap-1 text-caption text-[var(--cds-text-tertiary)] truncate">
                          <Cpu size={11} aria-hidden="true" />
                          <span className="truncate">{item.model_label || item.model}</span>
                        </span>
                      )}
                    </div>
                    <span className="text-caption text-[var(--cds-text-tertiary)] tabular-nums shrink-0">
                      {formatSubagentElapsed(item, nowMs)}
                    </span>
                  </div>

                  {item.description && (
                    <p
                      className="m-0 text-footnote text-[var(--cds-text-primary)] line-clamp-2"
                      title={item.description}
                    >
                      {item.description}
                    </p>
                  )}

                  <div className="flex items-center justify-between gap-2 text-caption text-[var(--cds-text-secondary)]">
                    <span className="inline-flex items-center gap-1 min-w-0 truncate">
                      <Wrench size={11} className="shrink-0 text-[var(--cds-text-muted)]" aria-hidden="true" />
                      <span className="truncate">
                        {toolDesc || item.summary || (item.status === 'running' ? '准备调用工具…' : '查看详情')}
                      </span>
                    </span>
                    <span className="tabular-nums shrink-0 text-[var(--cds-text-tertiary)]">
                      {toolUses > 0 ? `${toolUses} 步` : ''}
                      {toolUses > 0 && tokens > 0 ? ' · ' : ''}
                      {tokens > 0 ? `${fmtTokenCount(tokens)} tok` : ''}
                      {(toolUses > 0 || tokens > 0) && taskCost ? ' · ' : ''}
                      {taskCost ?? ''}
                    </span>
                  </div>

                  {(steerable || feedback) && (
                    <div
                      className="flex flex-col gap-1.5 pt-0.5"
                      onClick={(e) => e.stopPropagation()}
                    >
                      {steerable && !isSteerOpen && (
                        <div className="flex justify-end">
                          <ZwButton
                            size="xxs"
                            variant="tinted"
                            aria-label={`向 ${targetTaskId} 定向插话`}
                            onClick={() => setOpenSteerId(item.id)}
                          >
                            <CornerDownLeft size={11} aria-hidden="true" />
                            定向插话
                          </ZwButton>
                        </div>
                      )}

                      {isSteerOpen && (
                        <div className="flex items-center gap-1.5">
                          <div className="flex-1 min-w-0">
                            <Input
                              size="sm"
                              aria-label={`给 ${targetTaskId} 的定向指令`}
                              value={draft}
                              placeholder="仅发往此子代理的纠偏指令…"
                              onValueChange={(v) => setSteerDrafts((prev) => ({ ...prev, [item.id]: v }))}
                              onKeyDown={(e) => {
                                if (e.nativeEvent.isComposing || e.keyCode === 229) return
                                if (e.key === 'Enter') {
                                  e.preventDefault()
                                  void submitTargetedSteer()
                                } else if (e.key === 'Escape') {
                                  e.preventDefault()
                                  setOpenSteerId(null)
                                }
                              }}
                            />
                          </div>
                          <ZwButton
                            size="xxs"
                            variant="primary"
                            loading={isSteerBusy}
                            disabled={!draft.trim() || Boolean(steerBusyId)}
                            aria-label={`发送给 ${targetTaskId}`}
                            onClick={() => void submitTargetedSteer()}
                          >
                            <Send size={11} aria-hidden="true" />
                            发送
                          </ZwButton>
                          <ZwButton
                            size="xxs"
                            variant="ghost"
                            disabled={isSteerBusy}
                            onClick={() => setOpenSteerId(null)}
                          >
                            取消
                          </ZwButton>
                        </div>
                      )}

                      {feedback && (
                        <div
                          role={feedback.kind === 'ok' ? 'status' : 'alert'}
                          className={
                            feedback.kind === 'ok'
                              ? 'text-caption text-[var(--cds-success)]'
                              : feedback.kind === 'warning'
                                ? 'rounded-cds-sm bg-[var(--cds-tint-warning)] px-2 py-1 text-caption text-[var(--cds-warning)]'
                                : 'rounded-cds-sm bg-[var(--cds-tint-error)] px-2 py-1 text-caption text-[var(--cds-error)]'
                          }
                        >
                          {feedback.text}
                        </div>
                      )}
                    </div>
                  )}
                </ZwCard>
              )
            })}
          </div>
        </div>
      </div>
    </div>
  )
}
