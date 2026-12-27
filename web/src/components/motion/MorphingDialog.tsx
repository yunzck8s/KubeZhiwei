import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type MutableRefObject,
  type ReactNode,
} from 'react'
import { createPortal } from 'react-dom'
import { AnimatePresence, motion, useReducedMotion, type Transition } from 'motion/react'
import { X } from 'lucide-react'
import { cn } from '@/lib/cn'
import { fasterExit, SPRING_PANEL } from '@/lib/motion'

const FOCUSABLE_SELECTOR =
  'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])'

interface MorphingDialogContextValue {
  isOpen: boolean
  setIsOpen: (open: boolean) => void
  uniqueId: string
  titleId: string
  hasTitle: boolean
  registerTitle: () => () => void
  triggerRef: MutableRefObject<HTMLElement | null>
  transition: Transition
}

const MorphingDialogContext = createContext<MorphingDialogContextValue | null>(null)

function useMorphingDialog() {
  const ctx = useContext(MorphingDialogContext)
  if (!ctx) throw new Error('MorphingDialog subcomponents must be used within <MorphingDialog>')
  return ctx
}

export interface MorphingDialogProps {
  children: ReactNode
  open?: boolean
  onOpenChange?: (open: boolean) => void
  transition?: Transition
}

/**
 * Motion Primitives `morphing-dialog` — shared-element dialog morph anchored to its trigger.
 */
export function MorphingDialog({
  children,
  open,
  onOpenChange,
  transition = SPRING_PANEL,
}: MorphingDialogProps) {
  const uniqueId = useId()
  const titleId = `${uniqueId}-title`
  const [innerOpen, setInnerOpen] = useState(false)
  const [titleCount, setTitleCount] = useState(0)
  const triggerRef = useRef<HTMLElement | null>(null)
  const isOpen = open !== undefined ? open : innerOpen

  const registerTitle = useCallback(() => {
    setTitleCount((c) => c + 1)
    return () => setTitleCount((c) => Math.max(0, c - 1))
  }, [])

  const setIsOpen = useCallback(
    (next: boolean) => {
      if (open === undefined) setInnerOpen(next)
      onOpenChange?.(next)
    },
    [open, onOpenChange],
  )

  const ctx = useMemo(
    () => ({ isOpen, setIsOpen, uniqueId, titleId, hasTitle: titleCount > 0, registerTitle, triggerRef, transition }),
    [isOpen, setIsOpen, uniqueId, titleId, titleCount, registerTitle, transition],
  )

  return <MorphingDialogContext.Provider value={ctx}>{children}</MorphingDialogContext.Provider>
}

export function MorphingDialogTrigger({
  children,
  className,
  style,
}: {
  children: ReactNode
  className?: string
  style?: React.CSSProperties
}) {
  const { isOpen, setIsOpen, uniqueId, triggerRef, transition } = useMorphingDialog()
  const reduce = useReducedMotion()
  return (
    <motion.button
      ref={(el) => {
        if (el) triggerRef.current = el
      }}
      type="button"
      layoutId={`dialog-${uniqueId}`}
      onClick={() => setIsOpen(!isOpen)}
      aria-haspopup="dialog"
      aria-expanded={isOpen}
      style={style}
      transition={reduce ? { duration: 0 } : transition}
      className={cn(
        'relative cursor-pointer outline-none focus-visible:ring-2 focus-visible:ring-[var(--cds-interact)]',
        className,
      )}
    >
      {children}
    </motion.button>
  )
}

export function MorphingDialogTitle({
  children,
  className,
}: {
  children: ReactNode
  className?: string
}) {
  const { uniqueId, titleId, registerTitle } = useMorphingDialog()
  useEffect(() => registerTitle(), [registerTitle])
  return (
    <motion.div id={titleId} layoutId={`dialog-title-${uniqueId}`} layout="position" className={className}>
      {children}
    </motion.div>
  )
}

export function MorphingDialogSubtitle({
  children,
  className,
}: {
  children: ReactNode
  className?: string
}) {
  const { uniqueId } = useMorphingDialog()
  return (
    <motion.div layoutId={`dialog-subtitle-${uniqueId}`} layout="position" className={className}>
      {children}
    </motion.div>
  )
}

export function MorphingDialogContent({
  children,
  className,
}: {
  children: ReactNode
  className?: string
}) {
  const { isOpen, setIsOpen, uniqueId, titleId, hasTitle, triggerRef, transition } = useMorphingDialog()
  const reduce = useReducedMotion()
  const dialogRef = useRef<HTMLDivElement | null>(null)

  useEffect(() => {
    if (!isOpen) return
    const opener =
      document.activeElement instanceof HTMLElement && document.activeElement !== document.body
        ? document.activeElement
        : triggerRef.current
    const el = dialogRef.current
    if (el) {
      const firstFocusable = el.querySelector<HTMLElement>(FOCUSABLE_SELECTOR)
      ;(firstFocusable ?? el).focus({ preventScroll: true })
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.isComposing && e.keyCode !== 229) {
        setIsOpen(false)
        return
      }
      if (e.key === 'Tab' && dialogRef.current) {
        const nodes = [...dialogRef.current.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)].filter(
          (n) => !n.hasAttribute('disabled') && n.offsetParent !== null,
        )
        if (nodes.length === 0) {
          e.preventDefault()
          dialogRef.current.focus({ preventScroll: true })
          return
        }
        const first = nodes[0]
        const last = nodes[nodes.length - 1]
        const active = document.activeElement
        if (e.shiftKey) {
          if (active === first || !dialogRef.current.contains(active)) {
            e.preventDefault()
            last.focus()
          }
        } else if (active === last || !dialogRef.current.contains(active)) {
          e.preventDefault()
          first.focus()
        }
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => {
      window.removeEventListener('keydown', onKeyDown)
      if (opener?.isConnected) {
        opener.focus({ preventScroll: true })
      }
    }
  }, [isOpen, setIsOpen, triggerRef])

  if (typeof document === 'undefined') return null

  return createPortal(
    <AnimatePresence initial={false}>
      {isOpen ? (
        <div className="fixed inset-0 z-[1000] flex items-center justify-center p-4">
          <motion.div
            key="backdrop"
            aria-hidden="true"
            initial={{ opacity: 0 }}
            animate={{ opacity: 1 }}
            exit={{ opacity: 0, transition: { duration: reduce ? 0 : fasterExit(0.2) } }}
            transition={{ duration: reduce ? 0 : 0.2 }}
            onClick={() => setIsOpen(false)}
            className="fixed inset-0 bg-[color-mix(in_srgb,var(--cds-overlay)_50%,transparent)] backdrop-blur-[3px]"
          />
          <motion.div
            ref={dialogRef}
            key="content"
            role="dialog"
            aria-modal="true"
            aria-labelledby={hasTitle ? titleId : undefined}
            tabIndex={-1}
            data-cds="Dialog"
            layoutId={`dialog-${uniqueId}`}
            transition={reduce ? { duration: 0 } : transition}
            className={cn(
              'relative z-10 max-h-[calc(100dvh-2rem)] w-full max-w-[560px] overflow-y-auto rounded-cds-lg bg-[var(--cds-surface-2)] p-4 text-foreground shadow-popover outline-none',
              className,
            )}
          >
            {children}
          </motion.div>
        </div>
      ) : null}
    </AnimatePresence>,
    document.body,
  )
}

export function MorphingDialogClose({
  children,
  className,
}: {
  children?: ReactNode
  className?: string
}) {
  const { setIsOpen } = useMorphingDialog()
  return (
    <button
      type="button"
      aria-label="关闭"
      onClick={() => setIsOpen(false)}
      className={cn(
        'absolute right-3 top-3 inline-flex size-6 items-center justify-center rounded-cds-sm text-[var(--cds-text-tertiary)] transition-colors hover:bg-[var(--cds-fill-ghost-hover)] hover:text-foreground',
        className,
      )}
    >
      {children ?? <X className="size-4" />}
    </button>
  )
}
