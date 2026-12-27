// TurnTodoStrip: Swiss-Telemetry Todo Stepper Rail honoring todoSource === 'todo_write'.
import { useState } from 'react'
import { Check, ChevronDown, ChevronRight } from 'lucide-react'
import type { TodoItem } from '../../api/ai'
import type { TodoSource } from '../../stores/zhiweiLifecycleModel'
import { ClayBreatheDot, Spinner, StatusDot } from '../ui'
import { RollingNumber } from './AiMotionPrimitives'

export interface TurnTodoStripProps {
  todos: readonly TodoItem[]
  todoSource?: TodoSource | null
  streaming: boolean
  open: boolean
  completedCount: number
  activeToolLabel?: string | null
  onToggleOpen: () => void
}

export function TurnTodoStrip({
  todos,
  todoSource,
  streaming,
  open,
  completedCount,
  activeToolLabel,
  onToggleOpen,
}: TurnTodoStripProps) {
  const [expandedFolded, setExpandedFolded] = useState(false)

  if (todos.length === 0) return null

  const allDone = completedCount >= todos.length
  const progressRatio = Math.max(0, Math.min(1, completedCount / todos.length))
  const headline = allDone
    ? `已完成全部 ${todos.length} 步`
    : streaming
      ? '正在推进诊断步骤'
      : '任务已暂停'

  // 保留列表中最后一个已完成项。并行步骤可能乱序完成，只有连续前缀才能使用「前 N 步」。
  const foldedCount = todos.length > 7 && completedCount >= 4 ? completedCount - 1 : 0
  const isPrefix = todos.slice(0, foldedCount).every((todo) => todo.status === 'completed')
  const isFoldedActive = foldedCount > 0 && !expandedFolded
  const FoldChevron = expandedFolded ? ChevronDown : ChevronRight
  const lastDone = todos.findLastIndex((todo) => todo.status === 'completed')
  const visibleEntries = todos
    .map((todo, idx) => ({ todo, idx }))
    .filter(({ todo, idx }) => !isFoldedActive || todo.status !== 'completed' || idx === lastDone)

  return (
    <section
      data-cds="TurnTodoStrip"
      data-todo-source={todoSource ?? 'legacy'}
      aria-label="执行步骤时间轴"
      className="rounded-[12px] bg-[var(--cds-surface-2)] p-3"
    >
      <button
        type="button"
        onClick={onToggleOpen}
        aria-expanded={open}
        className="w-full flex items-center justify-between gap-2 border-0 bg-transparent p-0 text-left cursor-pointer font-[inherit]"
      >
        <span className="inline-flex items-center gap-2 min-w-0 flex-1">
          <span className="shrink-0 inline-flex items-center justify-center w-3.5 h-3.5">
            {streaming ? (
              <ClayBreatheDot />
            ) : allDone ? (
              <StatusDot kind="ready" />
            ) : (
              <StatusDot kind="warning" />
            )}
          </span>
          <span className="text-footnote font-semibold text-[var(--cds-text-primary)] truncate tabular-nums">
            {headline}
          </span>
          {todoSource === 'legacy_task' && (
            <span className="rounded-[4px] bg-[var(--cds-surface-3)] px-1.5 py-0.5 text-caption font-normal text-[var(--cds-text-muted)] shrink-0">
              推断
            </span>
          )}
        </span>

        <span className="inline-flex items-center gap-1 text-caption font-medium text-[var(--cds-text-tertiary)] tabular-nums shrink-0">
          <span aria-hidden="true" className="inline-flex items-center">
            <RollingNumber value={completedCount} />
            <span>/{todos.length}</span>
          </span>
          <span className="sr-only">
            {completedCount}/{todos.length}
          </span>
          {open ? (
            <ChevronDown size={13} aria-hidden="true" className="text-[var(--cds-text-muted)]" />
          ) : (
            <ChevronRight size={13} aria-hidden="true" className="text-[var(--cds-text-muted)]" />
          )}
        </span>
      </button>

      <div
        aria-hidden="true"
        className="mt-2 h-[3px] w-full rounded-full bg-[var(--cds-alpha-2)] overflow-hidden"
      >
        <div
          className={
            allDone
              ? 'h-full w-full origin-left rounded-full bg-[var(--cds-success)] transition-transform duration-200 motion-reduce:transition-none'
              : 'h-full w-full origin-left rounded-full bg-[var(--cds-interact)] transition-transform duration-200 motion-reduce:transition-none'
          }
          style={{ transform: `scaleX(${progressRatio})` }}
        />
      </div>

      <div className="cds-grid-collapse" data-open={open ? 'true' : 'false'} inert={!open}>
        <div className="cds-grid-collapse-inner">
          <div className="pt-3 flex flex-col">
            {foldedCount > 0 && (
              <div
                data-cds="TurnTodoFoldedRow"
                className="grid grid-cols-[20px_minmax(0,1fr)] gap-x-2.5"
              >
                <div className="flex flex-col items-center" hidden={expandedFolded || !isPrefix}>
                  <span className="h-5 inline-flex items-center justify-center shrink-0">
                    <span className="w-4 h-4 rounded-full bg-[var(--cds-tint-success)] text-[var(--cds-success)] inline-flex items-center justify-center">
                      <Check size={10} strokeWidth={2.5} aria-hidden="true" />
                    </span>
                  </span>
                  {visibleEntries.length > 0 && (
                    <span
                      aria-hidden="true"
                      className="w-px flex-1 min-h-[10px] my-0.5 bg-[color-mix(in_srgb,var(--cds-success)_38%,transparent)]"
                    />
                  )}
                </div>
                <div className="col-start-2 pb-2 min-w-0">
                  <button
                    type="button"
                    aria-expanded={expandedFolded}
                    onClick={() => setExpandedFolded((prev) => !prev)}
                    className="inline-flex items-center gap-1 border-0 bg-transparent px-0 py-0.5 text-caption font-medium text-[var(--cds-interact-text)] hover:underline cursor-pointer font-[inherit] tabular-nums"
                  >
                    <FoldChevron size={12} aria-hidden="true" />
                    <span>
                      {expandedFolded
                        ? `收起已完成的${isPrefix ? '前' : ''} ${foldedCount} 步`
                        : `${isPrefix ? '已完成前' : '展开已完成的'} ${foldedCount} 步`}
                    </span>
                  </button>
                </div>
              </div>
            )}

            {visibleEntries.map(({ todo, idx }, visiblePos) => {
              const isLast = visiblePos === visibleEntries.length - 1
              const isDone = todo.status === 'completed'
              const isActive = todo.status === 'in_progress' && streaming
              const isInterrupted = todo.status === 'in_progress' && !streaming
              const stepState = isDone
                ? 'completed'
                : isActive
                  ? 'active'
                  : isInterrupted
                    ? 'interrupted'
                    : 'pending'

              return (
                <div
                  key={`${idx}-${todo.content}`}
                  data-todo-step={stepState}
                  className="grid grid-cols-[20px_minmax(0,1fr)] gap-x-2.5"
                >
                  <div className="flex flex-col items-center">
                    <span
                      className={
                        isActive
                          ? 'mt-1 h-5 inline-flex items-center justify-center shrink-0'
                          : 'h-5 inline-flex items-center justify-center shrink-0'
                      }
                    >
                      {isDone ? (
                        <span className="w-4 h-4 rounded-full bg-[var(--cds-tint-success)] text-[var(--cds-success)] inline-flex items-center justify-center shrink-0">
                          <Check size={10} strokeWidth={2.5} aria-hidden="true" />
                        </span>
                      ) : isActive ? (
                        <span className="w-4 h-4 inline-flex items-center justify-center shrink-0">
                          <Spinner size={14} />
                        </span>
                      ) : isInterrupted ? (
                        <span className="w-4 h-4 inline-flex items-center justify-center shrink-0">
                          <StatusDot kind="warning" />
                        </span>
                      ) : (
                        <span className="min-w-4 h-4 px-0.5 rounded-full border border-[var(--cds-border-strong)] font-mono text-[11px] leading-none tabular-nums text-[var(--cds-text-muted)] inline-flex items-center justify-center shrink-0">
                          {idx + 1}
                        </span>
                      )}
                    </span>

                    {!isLast && (
                      <span
                        aria-hidden="true"
                        className={
                          isDone
                            ? 'w-px flex-1 min-h-[10px] my-0.5 bg-[color-mix(in_srgb,var(--cds-success)_38%,transparent)]'
                            : 'w-px flex-1 min-h-[10px] my-0.5 bg-[var(--cds-border-subtle)]'
                        }
                      />
                    )}
                  </div>

                  <div className={isLast ? 'min-w-0' : 'pb-2 min-w-0'}>
                    {isDone ? (
                      <span className="block text-footnote leading-5 text-[var(--cds-text-tertiary)]">
                        {todo.content}
                      </span>
                    ) : isActive ? (
                      <div className="rounded-[8px] bg-[var(--cds-surface-3)] px-2 py-1.5">
                        <div className="text-body font-medium leading-5 text-[var(--cds-text-primary)]">
                          {todo.activeForm || todo.content}
                        </div>
                        {activeToolLabel && (
                          <div
                            data-cds="TurnTodoActiveTool"
                            className="mt-0.5 text-caption text-[var(--cds-text-tertiary)] truncate"
                          >
                            {activeToolLabel}
                          </div>
                        )}
                      </div>
                    ) : isInterrupted ? (
                      <div className="flex items-start justify-between gap-2">
                        <span className="text-footnote font-medium leading-5 text-[var(--cds-text-secondary)] min-w-0 flex-1">
                          {todo.content}
                        </span>
                        <span className="shrink-0 rounded-[4px] bg-[var(--cds-tint-warning)] px-1.5 py-0.5 text-caption font-medium text-[var(--cds-warning)]">
                          未完成
                        </span>
                      </div>
                    ) : (
                      <span className="block text-footnote leading-5 text-[var(--cds-text-secondary)]">
                        {todo.content}
                      </span>
                    )}
                  </div>
                </div>
              )
            })}
          </div>
        </div>
      </div>
    </section>
  )
}
