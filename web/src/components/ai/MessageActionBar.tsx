// Adapted from affectUI `message-actions` (MIT free pattern) onto KubeZhiwei CDS 4.0 tokens.
// Copy <-> Check micro-feedback, regenerate, thumbs feedback, and 11px honest AI disclaimer.
import { useState, type ReactNode } from 'react'
import { BookmarkPlus, Check, ChevronLeft, ChevronRight, Copy, RotateCcw, ThumbsDown, ThumbsUp } from 'lucide-react'
import { AnimatePresence, motion, useReducedMotion } from 'motion/react'
import { cn } from '../../lib/cn'
import { copyTextToClipboard } from '../../lib/clipboard'
import { Tooltip, TooltipContent, TooltipTrigger } from '../ui/tooltip'
import { WriteOnly } from '../ui'

export interface MessageActionBarProps {
  copyText: string
  onRegenerate?: () => void
  onFeedback?: (kind: 'up' | 'down') => void
  onSaveAsMemory?: () => void
  history?: { position: number; total: number; onJump: (delta: -1 | 1) => void }
  disclaimer?: string
  metricsSlot?: ReactNode
  className?: string
}

export function MessageActionBar({
  copyText,
  onRegenerate,
  onFeedback,
  onSaveAsMemory,
  history,
  disclaimer = 'AI 诊断建议仅供参考，生产变更前请核实证据与影响范围',
  metricsSlot,
  className,
}: MessageActionBarProps) {
  const reduced = useReducedMotion()
  const [copied, setCopied] = useState(false)

  const handleCopy = async () => {
    const ok = await copyTextToClipboard(copyText)
    if (ok) {
      setCopied(true)
      window.setTimeout(() => setCopied(false), 1800)
    }
  }


  return (
    <div
      data-cds="MessageActionBar"
      className={cn('mt-2 flex flex-wrap items-center justify-between gap-2', className)}
    >
      <div className="inline-flex items-center gap-0.5">
        <button
          type="button"
          onClick={() => void handleCopy()}
          aria-label={copied ? '已复制回复' : '复制回复'}
          title={copied ? '已复制' : '复制回复'}
          className="inline-flex h-6 items-center gap-1 rounded-[6px] border-0 bg-transparent px-1.5 text-[11px] text-[var(--cds-text-tertiary)] hover:bg-[var(--cds-surface-3)] hover:text-[var(--cds-text-primary)] cursor-pointer transition-colors"
        >
          <AnimatePresence mode="wait" initial={false}>
            {copied ? (
              <motion.span
                key="check"
                initial={reduced ? false : { opacity: 0, filter: 'blur(2px)' }}
                animate={{ opacity: 1, filter: 'blur(0px)' }}
                exit={reduced ? undefined : { opacity: 0, filter: 'blur(2px)' }}
                transition={{ duration: 0.12 }}
                className="inline-flex items-center gap-1 text-[var(--cds-success)]"
              >
                <Check size={11} aria-hidden="true" />
                <span>已复制</span>
              </motion.span>
            ) : (
              <motion.span
                key="copy"
                initial={reduced ? false : { opacity: 0, filter: 'blur(2px)' }}
                animate={{ opacity: 1, filter: 'blur(0px)' }}
                exit={reduced ? undefined : { opacity: 0, filter: 'blur(2px)' }}
                transition={{ duration: 0.12 }}
                className="inline-flex items-center gap-1"
              >
                <Copy size={11} aria-hidden="true" />
              </motion.span>
            )}
          </AnimatePresence>
        </button>

        {history && history.total > 1 && (
          <div role="group" aria-label="同一提问的历史回复" className="inline-flex items-center">
            {([-1, 1] as const).map((delta) => {
              const Icon = delta < 0 ? ChevronLeft : ChevronRight
              const label = delta < 0 ? '上一条同题回复' : '下一条同题回复'
              return (
                <span key={delta} className="inline-flex items-center">
                  {delta === 1 && (
                    <span className="tabular-nums text-[11px] text-[var(--cds-text-secondary)]">
                      {history.position + 1}/{history.total}
                    </span>
                  )}
                  <button
                    type="button"
                    aria-label={label}
                    title={label}
                    disabled={history.position + delta < 0 || history.position + delta >= history.total}
                    onClick={() => history.onJump(delta)}
                    className="inline-flex size-6 items-center justify-center rounded-[6px] border-0 bg-transparent text-[var(--cds-text-secondary)] cursor-pointer hover:bg-[var(--cds-surface-3)] disabled:opacity-40 disabled:cursor-default"
                  >
                    <Icon size={13} aria-hidden="true" />
                  </button>
                </span>
              )
            })}
          </div>
        )}

        {onRegenerate && (
          <button
            type="button"
            onClick={onRegenerate}
            aria-label="重新生成（填入原问题）"
            title="填入原问题，确认发送后重新生成"
            className="inline-flex h-6 w-6 items-center justify-center rounded-[6px] border-0 bg-transparent text-[var(--cds-text-tertiary)] hover:bg-[var(--cds-surface-3)] hover:text-[var(--cds-text-primary)] cursor-pointer transition-colors"
          >
            <RotateCcw size={11} aria-hidden="true" />
          </button>
        )}

        {onFeedback && (['up', 'down'] as const).map((kind) => {
          const Icon = kind === 'up' ? ThumbsUp : ThumbsDown
          const label = kind === 'up' ? '有帮助，追问验证步骤' : '无帮助，追问其他可能原因'
          return (
            <button
              key={kind}
              type="button"
              aria-label={label}
              title={label + '（填入草稿）'}
              onClick={() => onFeedback(kind)}
              className="inline-flex h-6 w-6 items-center justify-center rounded-[6px] border-0 bg-transparent text-[var(--cds-text-tertiary)] hover:bg-[var(--cds-surface-3)] hover:text-[var(--cds-text-primary)] cursor-pointer transition-colors"
            >
              <Icon size={11} aria-hidden="true" />
            </button>
          )
        })}

        {onSaveAsMemory && (
          <WriteOnly perm="agent.chat" namespace="">
            <Tooltip>
              <TooltipTrigger
                render={
                  <button
                    type="button"
                    onClick={onSaveAsMemory}
                    aria-label="沉淀为个人记忆"
                    className="inline-flex h-6 w-6 items-center justify-center rounded-[6px] border-0 bg-transparent text-[var(--cds-text-tertiary)] hover:bg-[var(--cds-surface-3)] hover:text-[var(--cds-text-primary)] cursor-pointer transition-colors"
                  >
                    <BookmarkPlus size={12} aria-hidden="true" />
                  </button>
                }
              />
              <TooltipContent>沉淀为个人记忆</TooltipContent>
            </Tooltip>
          </WriteOnly>
        )}
      </div>

      {metricsSlot ? (
        metricsSlot
      ) : (
        disclaimer && (
          <span className="text-[11px] text-[var(--cds-text-muted)] truncate">
            {disclaimer}
          </span>
        )
      )}
    </div>
  )
}
