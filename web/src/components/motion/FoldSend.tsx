// Adapted from React Bits Micro `FoldSend` onto KubeZhiwei CDS 4.0 tokens.
// Morphing send / stop button using --cds-cta-brand-bg + --cds-on-dark (WCAG AA in all 6 combos).
import { ArrowUp, Square } from 'lucide-react'
import { AnimatePresence, motion, useReducedMotion } from 'motion/react'
import { cn } from '../../lib/cn'
import { SPRING_TACTILE } from '../../lib/motion'

export interface FoldSendProps {
  mode: 'send' | 'stop'
  disabled?: boolean
  onClick: () => void
  ariaLabel?: string
  title?: string
  className?: string
  type?: 'button' | 'submit'
}

export function FoldSend({
  mode,
  disabled = false,
  onClick,
  ariaLabel,
  title,
  className,
  type = 'button',
}: FoldSendProps) {
  const reduced = useReducedMotion()
  const isStop = mode === 'stop'
  const label = ariaLabel ?? (isStop ? '停止生成' : '发送消息')

  return (
    <motion.button
      type={type}
      data-cds="FoldSend"
      data-mode={mode}
      disabled={disabled}
      onClick={onClick}
      aria-label={label}
      title={title ?? label}
      whileTap={reduced || disabled ? undefined : { scale: 0.94 }}
      transition={reduced ? { duration: 0 } : SPRING_TACTILE}
      className={cn(
        'cds-composer-send-btn cursor-pointer disabled:cursor-not-allowed disabled:opacity-45',
        isStop
          ? 'bg-[var(--cds-tint-error)] text-[var(--cds-error)] ring-1 ring-[color-mix(in_srgb,var(--cds-error)_32%,transparent)]'
          : disabled
            ? 'bg-[var(--cds-surface-3)] text-[var(--cds-text-muted)]'
            : 'bg-[var(--cds-cta-brand-bg)] text-[var(--cds-on-dark)] hover:bg-[var(--cds-cta-brand-hover)] active:bg-[var(--cds-cta-brand-active)]',
        className,
      )}
    >
      <AnimatePresence mode="wait" initial={false}>
        {isStop ? (
          <motion.span
            key="stop"
            initial={reduced ? false : { opacity: 0, scale: 0.72 }}
            animate={{ opacity: 1, scale: 1 }}
            exit={reduced ? undefined : { opacity: 0, scale: 0.72 }}
            transition={reduced ? { duration: 0 } : { duration: 0.12 }}
            className="inline-flex items-center justify-center"
          >
            <Square size={11} fill="currentColor" aria-hidden="true" />
          </motion.span>
        ) : (
          <motion.span
            key="send"
            initial={reduced ? false : { opacity: 0, y: 4, scale: 0.85 }}
            animate={{ opacity: 1, y: 0, scale: 1 }}
            exit={reduced ? undefined : { opacity: 0, y: -4, scale: 0.85 }}
            transition={reduced ? { duration: 0 } : { duration: 0.12 }}
            className="inline-flex items-center justify-center"
          >
            <ArrowUp size={15} strokeWidth={2.2} aria-hidden="true" />
          </motion.span>
        )}
      </AnimatePresence>
    </motion.button>
  )
}
