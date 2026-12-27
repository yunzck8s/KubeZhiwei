// 2.4 模态确认对话框 (ConfirmationDialog) —— CDS 4.0 · Animate UI Base UI Dialog
// 6 阶宽度矩阵、16px 圆角、--cds-shadow-popover 双环投影；遮罩与进出场由 ui/dialog.tsx 统一提供（z-index 1000，
// 与 shadcn Sheet / DialogModal 同层，后打开者在上）。
// `ImperativeConfirmHost` 挂载在 `ThemedRoot`（main.tsx），通过轻量事件总线订阅，
// 使 `cdsConfirm()` 自然继承 `<MotionConfig>`、`<LucideProvider>`、`<TooltipProvider>` 与 `AppContext`。
import React, { useCallback, useEffect, useState } from 'react'
import { Dialog as DialogPrimitive } from '@base-ui/react/dialog'
import { CdsButton } from './CdsButton'
import { HoldButton } from '../motion/HoldButton'
import { SlideCommit } from '../motion/SlideCommit'
import { Dialog, DialogContent } from '../ui/dialog'
import { useReadonly } from '../ui/readonly-context'
import { playSfx } from '../../lib/audio'

export type DialogSize = 'sm' | 'md' | 'lg' | 'xl' | '2xl' | '3xl'
export type ConfirmMode = 'standard' | 'hold' | 'slide'

export interface ConfirmationDialogProps {
  open: boolean
  onClose: () => void
  onConfirm?: () => void | Promise<void>
  title: React.ReactNode
  description?: React.ReactNode
  children?: React.ReactNode
  confirmLabel?: string
  cancelLabel?: string
  variant?: 'danger' | 'default'
  size?: DialogSize
  /** Confirmation interaction mode: standard click, 2s asymmetric Hold-to-Confirm, or SlideCommit rail. */
  confirmMode?: ConfirmMode
  confirmDisabled?: boolean
  confirmLoading?: boolean
  footer?: React.ReactNode | null
  icon?: React.ReactNode
  /** 关闭后的焦点去向（Base UI finalFocus）。由面板触发的弹窗，触发元素随面板卸载时用它指回触发钮 */
  finalFocus?: DialogPrimitive.Popup.Props['finalFocus']
}

const SIZE_WIDTH_MAP: Record<DialogSize, number> = {
  sm: 400,
  md: 520,
  lg: 720,
  xl: 880,
  '2xl': 1024,
  '3xl': 1152,
}

let openDialogStack: HTMLElement[] = []

function escBelongsToOpenPopup(target: EventTarget | null, panelEl: HTMLElement | null): boolean {
  if (!(target instanceof Element)) return false
  if (target.closest('[role="combobox"][aria-expanded="true"], [aria-haspopup][aria-expanded="true"]')) return true
  const popup = target.closest('[role="listbox"], [role="menu"]')
  return popup !== null && !panelEl?.contains(popup)
}

export function ConfirmationDialog({
  open,
  onClose,
  onConfirm,
  title,
  description,
  children,
  confirmLabel = '确认',
  cancelLabel = '取消',
  variant = 'default',
  size = 'sm',
  confirmMode = 'standard',
  confirmDisabled = false,
  confirmLoading = false,
  footer,
  icon,
  finalFocus,
}: ConfirmationDialogProps): React.JSX.Element {
  const [asyncLoading, setAsyncLoading] = useState(false)
  const [panelEl, setPanelEl] = useState<HTMLDivElement | null>(null)
  const isBusy = confirmLoading || asyncLoading

  useEffect(() => {
    if (!open || !panelEl) return
    if (variant === 'danger') {
      playSfx('tool_approval_needed')
    }
    const prevParent = openDialogStack[openDialogStack.length - 1]
    if (prevParent) {
      prevParent.setAttribute('data-nested-dialog-open', '')
    }
    openDialogStack.push(panelEl)
    return () => {
      openDialogStack = openDialogStack.filter((el) => el !== panelEl)
      const top = openDialogStack[openDialogStack.length - 1]
      if (top) top.removeAttribute('data-nested-dialog-open')
    }
  }, [open, panelEl, variant])

  useEffect(() => {
    if (!open) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.isComposing || e.keyCode === 229) return
      if (escBelongsToOpenPopup(e.target, panelEl)) return
      const isTopmost = openDialogStack[openDialogStack.length - 1] === panelEl
      if (isTopmost || openDialogStack.length <= 1) {
        e.stopPropagation()
        if (!isBusy) onClose()
      }
    }
    window.addEventListener('keydown', onKeyDown, true)
    return () => window.removeEventListener('keydown', onKeyDown, true)
  }, [open, isBusy, onClose, panelEl])

  const handleConfirm = async () => {
    if (!onConfirm || isBusy || confirmDisabled) return
    try {
      const res = onConfirm()
      if (res && typeof (res as Promise<void>).then === 'function') {
        setAsyncLoading(true)
        await res
      }
    } finally {
      setAsyncLoading(false)
    }
  }

  if (typeof document === 'undefined') return <></>

  return (
    <Dialog
      open={open}
      onOpenChange={(next, details) => {
        if (!next && details.reason === 'outside-press' && !isBusy) onClose()
      }}
    >
      <DialogContent
        ref={setPanelEl}
        data-cds="ConfirmationDialog"
        width={SIZE_WIDTH_MAP[size]}
        closable={false}
        finalFocus={finalFocus}
        overlayClassName="backdrop-blur-[3px]"
        className="gap-0 overflow-hidden p-0"
        style={{
          maxHeight: 'var(--environment-dialog-cap, min(85vh, 780px))',
          background: 'var(--cds-surface-popover)',
          borderRadius: 'var(--radius-2xl, 16px)',
          boxShadow: 'var(--cds-shadow-popover)',
          color: 'var(--cds-text-primary)',
        }}
      >
        {/* 头部 */}
        <div style={{ padding: '20px 22px 10px', display: 'flex', alignItems: 'flex-start', gap: 12 }}>
          {icon && (
            <span
              style={{
                width: 32,
                height: 32,
                borderRadius: 10,
                background: variant === 'danger' ? 'var(--cds-tint-error)' : 'var(--cds-tint-interact)',
                color: variant === 'danger' ? 'var(--cds-error)' : 'var(--cds-interact-text)',
                display: 'inline-flex',
                alignItems: 'center',
                justifyContent: 'center',
                flexShrink: 0,
                fontSize: 15,
              }}
            >
              {icon}
            </span>
          )}
          <div style={{ flex: 1, minWidth: 0 }}>
            <DialogPrimitive.Title
              render={<div />}
              style={{
                margin: 0,
                fontSize: 15,
                fontWeight: 'var(--cds-wght-semibold, 580)',
                letterSpacing: '-0.01em',
                color: 'var(--cds-text-primary)',
                lineHeight: 1.35,
              }}
            >
              {title}
            </DialogPrimitive.Title>
            {description && (
              <DialogPrimitive.Description
                render={<div />}
                style={{
                  margin: 0,
                  marginTop: 6,
                  fontSize: 13,
                  lineHeight: 1.6,
                  color: 'var(--cds-text-secondary)',
                }}
              >
                {description}
              </DialogPrimitive.Description>
            )}
          </div>
        </div>

        {/* 内容体 */}
        {children && (
          <div
            className="cds-scroll-mask-y"
            style={{
              padding: '6px 22px 14px',
              overflowY: 'auto',
              flex: 1,
              minHeight: 0,
              fontSize: 13,
              color: 'var(--cds-text-secondary)',
            }}
          >
            {children}
          </div>
        )}

        {/* 底部操作栏（无边框 secondary + standard/hold/slide 确认控件） */}
        {footer !== null && (
          <div
            style={{
              padding: '12px 22px 18px',
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'flex-end',
              gap: 8,
            }}
          >
            {footer !== undefined ? (
              footer
            ) : (
              <>
                <CdsButton ignoreReadonly variant="secondary" size="md" onClick={onClose} disabled={isBusy}>
                  {cancelLabel}
                </CdsButton>
                {onConfirm && confirmMode === 'slide' ? (
                  <div className="min-w-[220px]">
                    <SlideCommit
                      variant={variant === 'danger' ? 'danger' : 'brand'}
                      label={confirmLabel}
                      disabled={!open || confirmDisabled}
                      loading={isBusy}
                      onConfirm={handleConfirm}
                    />
                  </div>
                ) : onConfirm && confirmMode === 'hold' ? (
                  <HoldButton
                    variant={variant === 'danger' ? 'danger' : 'brand'}
                    size="md"
                    disabled={!open || confirmDisabled}
                    loading={isBusy}
                    onConfirm={handleConfirm}
                  >
                    {confirmLabel}
                  </HoldButton>
                ) : onConfirm ? (
                  <CdsButton
                    variant={variant === 'danger' ? 'danger' : 'brand'}
                    size="md"
                    loading={isBusy}
                    disabled={confirmDisabled}
                    onClick={handleConfirm}
                  >
                    {confirmLabel}
                  </CdsButton>
                ) : null}
              </>
            )}
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}

export type ImperativeConfirmOpts = Omit<ConfirmationDialogProps, 'open' | 'onClose'> & {
  onCancel?: () => void
}

type ConfirmListener = (opts: ImperativeConfirmOpts) => void

const listeners = new Set<ConfirmListener>()
let pendingQueue: ImperativeConfirmOpts[] = []

/**
 * Mounted once inside `ThemedRoot` (`main.tsx`) so `cdsConfirm()` inherits
 * `<MotionConfig>`, `<LucideProvider>`, `<TooltipProvider>`, and `AppContext`.
 */
export function ImperativeConfirmHost(): React.JSX.Element {
  const [queue, setQueue] = useState<ImperativeConfirmOpts[]>(() => {
    const init = pendingQueue
    pendingQueue = []
    return init
  })

  useEffect(() => {
    const onEnqueue: ConfirmListener = (opts) => {
      setQueue((q) => [...q, opts])
    }
    listeners.add(onEnqueue)
    if (pendingQueue.length > 0) {
      const drained = pendingQueue
      pendingQueue = []
      queueMicrotask(() => {
        setQueue((q) => [...q, ...drained])
      })
    }
    return () => {
      listeners.delete(onEnqueue)
    }
  }, [])

  const current = queue[0] ?? null
  const pop = useCallback(() => {
    setQueue((q) => q.slice(1))
  }, [])

  return (
    <ConfirmationDialog
      open={current !== null}
      onClose={() => {
        current?.onCancel?.()
        pop()
      }}
      onConfirm={
        current?.onConfirm
          ? async () => {
              await current.onConfirm?.()
              pop()
            }
          : undefined
      }
      title={current?.title ?? ''}
      description={current?.description}
      confirmLabel={current?.confirmLabel}
      cancelLabel={current?.cancelLabel}
      variant={current?.variant}
      size={current?.size}
      confirmMode={current?.confirmMode}
      confirmDisabled={current?.confirmDisabled}
      icon={current?.icon}
      footer={current?.footer}
    >
      {current?.children}
    </ConfirmationDialog>
  )
}

// eslint-disable-next-line react-refresh/only-export-components
export function cdsConfirm(opts: ImperativeConfirmOpts): void {
  if (typeof document === 'undefined') return
  if (listeners.size === 0) {
    pendingQueue.push(opts)
    return
  }
  for (const listener of listeners) {
    listener(opts)
  }
}

// eslint-disable-next-line react-refresh/only-export-components
export function useCdsConfirm(): (opts: Omit<ConfirmationDialogProps, 'open' | 'onClose'>) => void {
  const readonly = useReadonly()
  return useCallback(
    (opts: Omit<ConfirmationDialogProps, 'open' | 'onClose'>) => {
      cdsConfirm({
        ...opts,
        confirmDisabled: Boolean(opts.confirmDisabled || readonly),
      })
    },
    [readonly],
  )
}
