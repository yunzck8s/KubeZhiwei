// 单条助手回复下的记忆信号行（MessageMemorySignals）· CDS 4.0
import { useState } from 'react'
import { BookOpen, BookmarkCheck, ThumbsDown, ThumbsUp, Undo2 } from 'lucide-react'
import { ApiError } from '../../api/client'
import { memoryOperationLabel, recordExperienceFeedback, undoMemory } from '../../api/aiMemory.ts'
import type { MemoryRecalledItem, MemorySavedItem } from '../../api/aiMemory.ts'
import { MemoryHistory } from './settings/MemoryHistory'
import { WriteOnly } from '../../components/ui'
import { Popover, PopoverContent, PopoverTrigger } from '../../components/ui/popover'
import { formatTime } from '../../lib/format'
import { notify } from '../../lib/notify'
import { useZhiweiMemoryEvents } from '../../stores/useZhiweiMemoryEvents.ts'
import { ZwBadge, ZwButton } from './ui/primitives'

export interface MessageMemorySignalsProps {
  sessionId: string
  turnId?: string
  onOpenMemoryPanel?: (tab?: 'personal' | 'experiences') => void
  onFeedbackFn?: typeof recordExperienceFeedback
  onUndoMemoryFn?: typeof undoMemory
}

function canUndoMemory(item: MemorySavedItem): item is MemorySavedItem & { id: string; revision: number } {
  if (!Number.isSafeInteger(item.revision) || !item.revision || item.revision < 1) return false
  return Boolean(item.id && ['create', 'correct', 'extend', 'invalidate'].includes(item.operation ?? ''))
}

export function MessageMemorySignals({
  sessionId,
  turnId,
  onOpenMemoryPanel,
  onFeedbackFn = recordExperienceFeedback,
  onUndoMemoryFn = undoMemory,
}: MessageMemorySignalsProps) {
  const record = useZhiweiMemoryEvents((s) =>
    sessionId && turnId ? s.bySession[sessionId]?.[turnId] : undefined,
  )
  const disabled = useZhiweiMemoryEvents((s) => s.memoryDisabledBySession[sessionId] || s.turnStatusBySession[sessionId]?.temporaryDisabled)
  const dismissSavedItem = useZhiweiMemoryEvents((s) => s.dismissSavedItem)
  const [feedbackBusyKey, setFeedbackBusyKey] = useState<string | null>(null)
  const [history, setHistory] = useState<{ id: string; revision: number } | null>(null)
  const [undoBusyKey, setUndoBusyKey] = useState<string | null>(null)

  const recalls = record?.recalls ?? []
  const saved = record?.saved ?? []
  if (disabled || (recalls.length === 0 && saved.length === 0)) return null

  const handleFeedback = async (item: MemoryRecalledItem, eventType: 'adopt' | 'irrelevant') => {
    const busyKey = `${item.id}:${eventType}`
    if (feedbackBusyKey || !item.revision) return
    setFeedbackBusyKey(busyKey)
    try {
      const result = await onFeedbackFn(item.id, {
        session_id: sessionId,
        turn_id: turnId,
        event_type: eventType,
        expected_revision: item.revision,
      })
      if (result?.recorded === false) {
        notify.info('本轮已记录该反馈', { toasterId: 'ai', description: item.title })
        return
      }
      if (result?.recorded !== true) throw new Error('无法确认反馈是否生效')
      notify.success(eventType === 'irrelevant' ? '已标记为不相关' : result.renewed ? '已标记有帮助并续期' : '已标记有帮助', {
        toasterId: 'ai',
        description: item.title,
      })
    } catch (e) {
      notify.error((e as Error).message || '反馈提交失败', { toasterId: 'ai' })
    } finally {
      setFeedbackBusyKey(null)
    }
  }

  const handleUndo = async (item: MemorySavedItem, key: string) => {
    if (undoBusyKey || !turnId || !canUndoMemory(item)) return
    setUndoBusyKey(key)
    try {
      const result = await onUndoMemoryFn({
        session_id: sessionId, turn_id: turnId, id: item.id, expected_revision: item.revision,
      })
      if (result?.undone !== true) throw new Error('无法确认该记忆是否已撤销')
      dismissSavedItem(item)
      useZhiweiMemoryEvents.getState().refreshMemories()
      notify.success('已撤销该条记忆写入', {
        toasterId: 'ai',
        description: item.title,
      })
    } catch (e) {
      if (e instanceof ApiError && (e.status === 409 || e.status === 404)) {
        dismissSavedItem(item)
        notify.warning('记录已变更或已处理，请在记忆库查看最新状态', { toasterId: 'ai' })
        return
      }
      notify.error((e as Error).message || '撤销失败', { toasterId: 'ai' })
    } finally {
      setUndoBusyKey(null)
    }
  }

  return (
    <div
      data-cds="MessageMemorySignals"
      className="zw-prose-measure mt-1.5 flex items-center flex-wrap gap-1.5"
    >
      {recalls.length > 0 && (
        <Popover>
          <PopoverTrigger
            render={
              <button
                type="button"
                aria-label={`查看本轮召回的 ${recalls.length} 条记忆`}
                className="inline-flex h-6 items-center gap-1.5 rounded-cds-sm border-0 bg-[var(--cds-surface-3)] px-2 text-caption font-medium text-[var(--cds-text-secondary)] hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)] cursor-pointer transition-colors"
              >
                <BookOpen size={12} aria-hidden="true" className="text-[var(--cds-interact-text)]" />
                <span className="tabular-nums">本轮召回 {recalls.length} 条记忆</span>
              </button>
            }
          />
          <PopoverContent align="start" side="top" className="w-[340px] max-w-[90vw] p-3">
            <div className="flex items-center justify-between gap-2 pb-2 mb-2 border-b border-[var(--cds-border-subtle)]">
              <span className="text-footnote font-semibold text-ink tabular-nums">
                本轮召回记忆（{recalls.length}）
              </span>
              {onOpenMemoryPanel && (
                <button
                  type="button"
                  onClick={() => onOpenMemoryPanel('personal')}
                  className="border-0 bg-transparent p-0 text-caption font-medium text-[var(--cds-interact-text)] hover:underline cursor-pointer"
                >
                  打开记忆库
                </button>
              )}
            </div>
            <div className="flex flex-col gap-2 max-h-72 overflow-y-auto">
              {recalls.map((item) => (
                <div
                  key={`${item.layer}:${item.id}`}
                  data-recalled-id={item.id}
                  className="rounded-cds-sm bg-[var(--cds-surface-3)] px-2.5 py-2 flex flex-col gap-1.5"
                >
                  <div className="flex items-center gap-1.5 flex-wrap">
                    <ZwBadge tone={item.layer === 'experience' ? 'info' : 'interact'}>
                      {item.layer === 'experience' ? '团队经验' : '个人记忆'}
                    </ZwBadge>
                    {!!item.revision && <ZwBadge tone="neutral">v{item.revision}</ZwBadge>}
                    {item.namespace_scope && <ZwBadge tone="neutral">{item.namespace_scope}</ZwBadge>}
                    {item.cluster_scope && <ZwBadge tone="neutral">{item.cluster_scope}</ZwBadge>}
                    {typeof item.score === 'number' && (
                      <span className="text-caption text-ink-muted tabular-nums ml-auto">
                        相关度 {item.score.toFixed(2)}
                      </span>
                    )}
                  </div>
                  <div className="text-footnote font-medium text-ink leading-snug">{item.title}</div>
                  {item.reason && <div className="text-caption text-ink-secondary">{item.reason}</div>}
                  {item.verified_at && <div className="text-caption text-ink-tertiary">核验于 {formatTime(item.verified_at)}</div>}
                  {item.expires_at && <div className="text-caption text-ink-tertiary">到期 {formatTime(item.expires_at)}</div>}
                  {item.layer === 'experience' && !!item.revision && (
                    <WriteOnly perm="agent.chat" namespace="">
                      <div className="flex items-center gap-1.5 pt-0.5">
                        <ZwButton
                          size="xxs"
                          variant="tinted"
                          disabled={Boolean(feedbackBusyKey)}
                          loading={feedbackBusyKey === `${item.id}:adopt`}
                          onClick={() => void handleFeedback(item, 'adopt')}
                        >
                          <ThumbsUp size={11} aria-hidden="true" />
                          <span>有帮助</span>
                        </ZwButton>
                        <ZwButton
                          size="xxs"
                          variant="ghost"
                          disabled={Boolean(feedbackBusyKey)}
                          loading={feedbackBusyKey === `${item.id}:irrelevant`}
                          onClick={() => void handleFeedback(item, 'irrelevant')}
                        >
                          <ThumbsDown size={11} aria-hidden="true" />
                          <span>不相关</span>
                        </ZwButton>
                      </div>
                    </WriteOnly>
                  )}
                </div>
              ))}
            </div>
          </PopoverContent>
        </Popover>
      )}

      {saved.map((item, idx) => {
        const key = item.id || String(idx)
        const conflict = item.operation === 'conflict'
        const title = item.title || `个人记忆 v${item.revision}`
        const canUndo = canUndoMemory(item)
        return (
          <div
            key={key}
            data-saved-memory-key={key}
            className={
              conflict
                ? 'inline-flex h-6 items-center gap-1.5 rounded-cds-sm bg-[var(--cds-tint-warning)] px-2 text-caption text-[var(--cds-warning)]'
                : 'inline-flex h-6 items-center gap-1.5 rounded-cds-sm bg-[var(--cds-tint-interact)] px-2 text-caption text-[var(--cds-interact-text)]'
            }
          >
            <BookmarkCheck size={11} aria-hidden="true" className="shrink-0" />
            <span className="max-w-[200px] truncate">
              {memoryOperationLabel(item)}{item.title ? '：' + item.title : item.revision ? ' · v' + item.revision : ''}
            </span>
            {canUndo && (
              <WriteOnly perm="agent.chat" namespace="">
                <button
                  type="button"
                  disabled={Boolean(undoBusyKey)}
                  aria-label={`撤销「${title}」`}
                  onClick={() => void handleUndo(item, key)}
                  className="inline-flex items-center gap-0.5 border-0 bg-transparent p-0 text-caption font-medium text-current hover:underline cursor-pointer disabled:opacity-50"
                >
                  <Undo2 size={10} aria-hidden="true" />
                  <span>撤销</span>
                </button>
              </WriteOnly>
            )}
            {onOpenMemoryPanel && (
              <button
                type="button"
                aria-label={`查看「${title}」`}
                onClick={() => !conflict && item.id && item.revision
                  ? setHistory({ id: item.id, revision: item.revision })
                  : onOpenMemoryPanel('personal')}
                className="border-0 bg-transparent p-0 text-caption font-medium text-current hover:underline cursor-pointer"
              >
                查看
              </button>
            )}
          </div>
        )
      })}
      {history && <MemoryHistory {...history} onClose={() => setHistory(null)} />}
    </div>
  )
}
