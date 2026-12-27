// Dual-layer honest SteerQueueDock anchored tightly above ChatComposer.
// Preserves `data-cds="ComposerPendingQueues"` and `N 条待处理` contract.
// Layer A: local staged items (edit via bare-input, reorder Alt+Up/Down, undo, promote to steer).
// Layer B: server-acked steerQueue/followUpQueue (honest status, copy back, no fake recall).
import { useState } from 'react'
import { AnimatePresence, motion, useReducedMotion } from 'motion/react'
import { ArrowDown, ArrowUp, Check, Copy, CornerDownLeft, Pencil, Trash2, X } from 'lucide-react'
import { cn } from '../../lib/cn'
import type { StagedQueueItem } from '../../features/zhiwei/useStagedSteerQueue'

export interface SteerQueueDockProps {
  stagedItems?: readonly StagedQueueItem[]
  steerQueue?: readonly string[]
  followUpQueue?: readonly string[]
  disabled?: boolean
  onEditStaged?: (id: string, nextText: string) => void
  onMoveStaged?: (id: string, delta: -1 | 1) => void
  onRemoveStaged?: (id: string) => void
  onPromoteStaged?: (item: StagedQueueItem) => void
  onCopyToDraft?: (text: string) => void
  className?: string
}

export function SteerQueueDock({
  stagedItems = [],
  steerQueue = [],
  followUpQueue = [],
  disabled = false,
  onEditStaged,
  onMoveStaged,
  onRemoveStaged,
  onPromoteStaged,
  onCopyToDraft,
  className,
}: SteerQueueDockProps) {
  const reduced = useReducedMotion()
  const [editingId, setEditingId] = useState<string | null>(null)
  const [draftText, setDraftText] = useState('')

  const totalCount = stagedItems.length + steerQueue.length + followUpQueue.length
  if (totalCount === 0) return null

  const copyButton = (text: string) => onCopyToDraft && (
    <button
      type="button"
      disabled={disabled}
      aria-label="复制回输入框"
      title="复制回输入框"
      onClick={() => onCopyToDraft(text)}
      className="inline-flex items-center justify-center border-0 bg-transparent p-0 text-current opacity-70 hover:opacity-100 cursor-pointer"
    >
      <Copy size={10} aria-hidden="true" />
    </button>
  )

  const startEdit = (item: StagedQueueItem) => {
    setEditingId(item.id)
    setDraftText(item.text)
  }

  const commitEdit = (id: string) => {
    const clean = draftText.trim()
    if (clean) onEditStaged?.(id, clean)
    setEditingId(null)
    setDraftText('')
  }

  return (
    <div
      data-cds="ComposerPendingQueues"
      className={cn(
        'zw-queue-bar mb-2 flex-col items-stretch gap-1.5',
        className,
      )}
    >
      <div className="flex items-center justify-between gap-2 px-1">
        <span className="text-caption font-medium text-[var(--cds-text-secondary)]">
          待注入与排队指令
        </span>
        <span className="zw-queue-count tabular-nums">{totalCount} 条待处理</span>
      </div>

      {/* Layer A: Local staged queue */}
      {stagedItems.length > 0 && (
        <div className="flex flex-col gap-1">
          <AnimatePresence mode="popLayout" initial={false}>
            {stagedItems.map((item, idx) => {
              const isEditing = editingId === item.id
              const locked = disabled || item.sending
              return (
                <motion.div
                  key={item.id}
                  layout={!reduced}
                  initial={reduced ? false : { opacity: 0, y: 4 }}
                  animate={{ opacity: 1, y: 0 }}
                  exit={reduced ? undefined : { opacity: 0, y: -6, transition: { duration: 0.14 } }}
                  className="flex items-center gap-1.5 rounded-[8px] bg-[var(--cds-surface-2)] px-2 py-1 text-caption"
                  onKeyDown={(e) => {
                    if (locked || isEditing || !e.altKey) return
                    if (e.key === 'ArrowUp') {
                      e.preventDefault()
                      onMoveStaged?.(item.id, -1)
                    } else if (e.key === 'ArrowDown') {
                      e.preventDefault()
                      onMoveStaged?.(item.id, 1)
                    }
                  }}
                >
                  <span className="shrink-0 rounded-[4px] bg-[var(--cds-surface-3)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--cds-text-tertiary)]">
                    本地暂存
                  </span>
                  {isEditing ? (
                    <div className="flex flex-1 min-w-0 items-center gap-1">
                      <input
                        type="text"
                        disabled={locked}
                        autoFocus
                        data-cds-bare-input=""
                        aria-label="编辑待发指令"
                        value={draftText}
                        onChange={(e) => setDraftText(e.target.value)}
                        onKeyDown={(e) => {
                          if (e.nativeEvent.isComposing || e.keyCode === 229) return
                          if (e.key === 'Enter') {
                            e.preventDefault()
                            commitEdit(item.id)
                          } else if (e.key === 'Escape') {
                            e.preventDefault()
                            setEditingId(null)
                          }
                        }}
                        className="flex-1 min-w-0 rounded-[5px] border border-[var(--cds-interact)] bg-[var(--cds-surface-1)] px-2 py-0.5 text-caption text-[var(--cds-text-primary)] outline-none"
                      />
                      <button
                        type="button"
                        disabled={locked}
                        aria-label="保存修改"
                        onClick={() => commitEdit(item.id)}
                        className="inline-flex h-5 w-5 items-center justify-center rounded-[4px] border-0 bg-[var(--cds-tint-success)] text-[var(--cds-success)] cursor-pointer"
                      >
                        <Check size={11} aria-hidden="true" />
                      </button>
                      <button
                        type="button"
                        aria-label="取消编辑"
                        onClick={() => setEditingId(null)}
                        className="inline-flex h-5 w-5 items-center justify-center rounded-[4px] border-0 bg-transparent text-[var(--cds-text-muted)] hover:bg-[var(--cds-surface-3)] cursor-pointer"
                      >
                        <X size={11} aria-hidden="true" />
                      </button>
                    </div>
                  ) : (
                    <>
                      <span className="flex-1 min-w-0 truncate text-[var(--cds-text-primary)]">
                        {item.text}
                      </span>
                      <div className="flex items-center gap-0.5 shrink-0">
                        {onMoveStaged && idx > 0 && (
                          <button
                            type="button"
                            disabled={locked}
                            aria-label="上移"
                            title="上移 (Alt+↑)"
                            onClick={() => onMoveStaged(item.id, -1)}
                            className="inline-flex h-5 w-5 items-center justify-center rounded-[4px] border-0 bg-transparent text-[var(--cds-text-muted)] hover:bg-[var(--cds-surface-3)] cursor-pointer disabled:opacity-40"
                          >
                            <ArrowUp size={11} aria-hidden="true" />
                          </button>
                        )}
                        {onMoveStaged && idx < stagedItems.length - 1 && (
                          <button
                            type="button"
                            disabled={locked}
                            aria-label="下移"
                            title="下移 (Alt+↓)"
                            onClick={() => onMoveStaged(item.id, 1)}
                            className="inline-flex h-5 w-5 items-center justify-center rounded-[4px] border-0 bg-transparent text-[var(--cds-text-muted)] hover:bg-[var(--cds-surface-3)] cursor-pointer disabled:opacity-40"
                          >
                            <ArrowDown size={11} aria-hidden="true" />
                          </button>
                        )}
                        {onEditStaged && (
                          <button
                            type="button"
                            disabled={locked}
                            aria-label="编辑"
                            title="编辑"
                            onClick={() => startEdit(item)}
                            className="inline-flex h-5 w-5 items-center justify-center rounded-[4px] border-0 bg-transparent text-[var(--cds-text-muted)] hover:bg-[var(--cds-surface-3)] cursor-pointer disabled:opacity-40"
                          >
                            <Pencil size={11} aria-hidden="true" />
                          </button>
                        )}
                        {!onPromoteStaged && !item.sending && copyButton(item.text)}
                        {onPromoteStaged && (
                          <button
                            type="button"
                            disabled={locked}
                            onClick={() => onPromoteStaged(item)}
                            className="inline-flex h-5 items-center gap-0.5 rounded-[4px] border-0 bg-[var(--cds-tint-interact)] px-1.5 text-[11px] font-medium text-[var(--cds-interact-text)] cursor-pointer disabled:opacity-40"
                          >
                            <CornerDownLeft size={10} aria-hidden="true" />
                            <span>{item.sending ? '发送中…' : '立即插话'}</span>
                          </button>
                        )}
                        {onRemoveStaged && (
                          <button
                            type="button"
                            disabled={locked}
                            aria-label="移除暂存指令"
                            title="移除"
                            onClick={() => onRemoveStaged(item.id)}
                            className="inline-flex h-5 w-5 items-center justify-center rounded-[4px] border-0 bg-transparent text-[var(--cds-text-muted)] hover:bg-[var(--cds-tint-error)] hover:text-[var(--cds-error)] cursor-pointer"
                          >
                            <Trash2 size={11} aria-hidden="true" />
                          </button>
                        )}
                      </div>
                    </>
                  )}
                </motion.div>
              )
            })}
          </AnimatePresence>
        </div>
      )}

      {/* Layer B: Server-acked steerQueue & followUpQueue (honest status, no fake recall) */}
      {(steerQueue.length > 0 || followUpQueue.length > 0) && (
        <div className="flex flex-wrap items-center gap-1.5">
          <AnimatePresence mode="popLayout" initial={false}>
            {steerQueue.map((text, idx) => (
              <motion.span
                key={`steer-${idx}-${text}`}
                layout={!reduced}
                initial={reduced ? false : { opacity: 0, y: 4 }}
                animate={{ opacity: 1, y: 0 }}
                exit={reduced ? undefined : { opacity: 0, y: -8, transition: { duration: 0.18 } }}
                className="zw-queue-chip"
                data-mode="steer"
                title="已送达引擎 · 等待当前步结束注入"
              >
                <span className="zw-queue-chip-tag">插话</span>
                <span className="zw-queue-chip-text">{text}</span>
                <span className="text-[11px] opacity-75">已送达</span>
                {copyButton(text)}
              </motion.span>
            ))}
            {followUpQueue.map((text, idx) => (
              <motion.span
                key={`follow-${idx}-${text}`}
                layout={!reduced}
                initial={reduced ? false : { opacity: 0, y: 4 }}
                animate={{ opacity: 1, y: 0 }}
                exit={reduced ? undefined : { opacity: 0, y: -8, transition: { duration: 0.18 } }}
                className="zw-queue-chip"
                title="已送达引擎 · 等待本轮结束后追问"
              >
                <span className="zw-queue-chip-tag">排队</span>
                <span className="zw-queue-chip-text">{text}</span>
                <span className="text-[11px] opacity-75">已送达</span>
                {copyButton(text)}
              </motion.span>
            ))}
          </AnimatePresence>
        </div>
      )}
    </div>
  )
}
