import type { HTMLAttributes, ReactNode } from 'react'
import { Dialog as DialogPrimitive } from '@animate-ui/react/primitives/base-ui/dialog'
import { X } from 'lucide-react'

import { cn } from '@/lib/cn'
import { Button, type ButtonProps } from './button'

/**
 * 替代 antd Modal（DESIGN.md mapping §5）：open/onCancel → open/onOpenChange；width → DialogContent width；
 * 薄封装见 <DialogModal>（okText / cancelText / okButtonProps / confirmLoading / footer / maskClosable / destroyOnHidden）；
 * destroyOnHidden（antd 6 新名，取代 destroyOnClose）默认 true：关闭即卸载，避免残留旧数据。
 * `Modal.confirm` 仍禁用（门禁 #1），确认类弹窗用 <ConfirmationDialog> / useCdsConfirm()。
 * data-cds="Dialog"：使 DESIGN §1.3 的容器内输入框边界规则命中本弹窗。
 */
function Dialog(props: DialogPrimitive.Root.Props) {
  return <DialogPrimitive.Root data-slot="dialog" {...props} />
}

function DialogTrigger(props: DialogPrimitive.Trigger.Props) {
  return <DialogPrimitive.Trigger data-slot="dialog-trigger" {...props} />
}

/** 关闭钮：带 data-slot，才能拿到 button[data-slot] 的 base 重置（A1）。 */
function DialogClose(props: DialogPrimitive.Close.Props) {
  return <DialogPrimitive.Close data-slot="dialog-close" {...props} />
}

export interface DialogContentProps extends Omit<DialogPrimitive.Popup.Props, 'className'> {
  className?: string
  /** 像素或 CSS 长度，默认 520（antd Modal 默认宽度） */
  width?: number | string
  /** 右上角关闭按钮，默认显示 */
  closable?: boolean
  /** antd 6 destroyOnHidden：关闭即卸载内容（默认 true）；false 则保持挂载 */
  destroyOnHidden?: boolean
  /** 追加到遮罩的类名，默认无（ConfirmationDialog 显式传 backdrop-blur-[3px] 与默认遮罩景深一致） */
  overlayClassName?: string
}

function DialogContent({ className, overlayClassName, width = 520, closable = true, destroyOnHidden = true, children, style, ...props }: DialogContentProps) {
  return (
    <DialogPrimitive.Portal keepMounted={!destroyOnHidden}>
      <DialogPrimitive.Backdrop
        data-slot="dialog-overlay"
        className={cn(
          'fixed inset-0 z-[1000] bg-[color-mix(in_srgb,var(--cds-overlay)_50%,transparent)] backdrop-blur-[3px]',
          overlayClassName,
        )}
      />
      <DialogPrimitive.Viewport className="fixed inset-0 z-[1000] flex items-center justify-center overflow-y-auto p-4">
        <DialogPrimitive.Popup
          data-slot="dialog-content"
          data-cds="Dialog"
          data-cds-popup=""
          style={{ width: typeof width === 'number' ? `${width}px` : width, maxWidth: '100%', ...style }}
          className={cn(
            'relative flex max-h-[calc(100dvh-2rem)] flex-col gap-3 rounded-cds-lg bg-[var(--cds-surface-2)] p-4 text-foreground shadow-popover outline-none',
            'origin-[var(--transform-origin)]',
            className,
          )}
          {...props}
        >
          {children}
          {closable ? (
            <DialogPrimitive.Close
              data-slot="dialog-close"
              aria-label="关闭"
              className="absolute right-3 top-3 inline-flex size-6 items-center justify-center rounded-cds-sm text-[var(--cds-text-tertiary)] transition-colors hover:bg-[var(--cds-fill-ghost-hover)] hover:text-foreground"
            >
              <X className="size-4" />
            </DialogPrimitive.Close>
          ) : null}
        </DialogPrimitive.Popup>
      </DialogPrimitive.Viewport>
    </DialogPrimitive.Portal>
  )
}

function DialogHeader({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return <div data-slot="dialog-header" className={cn('flex flex-col gap-1 pr-8', className)} {...props} />
}

function DialogTitle({ className, ...props }: DialogPrimitive.Title.Props) {
  return <DialogPrimitive.Title data-slot="dialog-title" className={cn('m-0 text-heading font-semibold text-foreground', className)} {...props} />
}

function DialogDescription({ className, ...props }: DialogPrimitive.Description.Props) {
  return <DialogPrimitive.Description data-slot="dialog-description" className={cn('m-0 text-footnote text-[var(--cds-text-tertiary)]', className)} {...props} />
}

function DialogBody({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return <div data-slot="dialog-body" className={cn('min-h-0 flex-1 overflow-y-auto', className)} {...props} />
}

function DialogFooter({ className, children, ...props }: HTMLAttributes<HTMLDivElement> & { children?: ReactNode }) {
  return (
    <div data-slot="dialog-footer" className={cn('flex items-center justify-end gap-2', className)} {...props}>
      {children}
    </div>
  )
}

export interface DialogModalProps {
  open: boolean
  /** 关闭（含遮罩点击、Esc、右上角 ×、取消按钮）；maskClosable=false 时遮罩点击不会触发 */
  onOpenChange?: (open: boolean) => void
  title?: ReactNode
  description?: ReactNode
  width?: number | string
  okText?: ReactNode
  cancelText?: ReactNode
  onOk?: () => void
  onCancel?: () => void
  /** antd okButtonProps；disabled 沿用 `disabled={!cond || undefined}` 约定（门禁 #8），只读账号下确定钮始终禁用 */
  okButtonProps?: Pick<ButtonProps, 'disabled' | 'variant'>
  /** antd confirmLoading：确定钮显示 loading */
  confirmLoading?: boolean
  /** antd footer：传 null 隐藏页脚，传节点完全自定义 */
  footer?: ReactNode | null
  maskClosable?: boolean
  destroyOnHidden?: boolean
  /** 无 title 时的可访问名称，默认「对话框」 */
  'aria-label'?: string
  children?: ReactNode
}

/**
 * antd Modal 的一对一薄封装（标题 + 内容 + 取消/确定页脚）。取消钮是非写操作（ignoreReadonly），
 * 确定钮是写操作（读 ReadonlyContext）。不在内容根上重置 ReadonlyContext，弹窗里的写表单继续受只读约束。
 */
function DialogModal({
  open,
  onOpenChange,
  title,
  description,
  width,
  okText = '确定',
  cancelText = '取消',
  onOk,
  onCancel,
  okButtonProps,
  confirmLoading,
  footer,
  maskClosable = true,
  destroyOnHidden = true,
  'aria-label': ariaLabel,
  children,
}: DialogModalProps) {
  const handleOpenChange = (next: boolean, reason?: string) => {
    if (!next && !maskClosable && reason === 'outside-press') return
    if (!next) onCancel?.()
    onOpenChange?.(next)
  }
  return (
    <Dialog open={open} onOpenChange={(next, details) => handleOpenChange(next, details.reason)}>
      {/* 没有 title 时用 aria-label 兜底可访问名称 */}
      <DialogContent width={width} destroyOnHidden={destroyOnHidden} aria-label={title ? undefined : (ariaLabel ?? '对话框')}>
        {title || description ? (
          <DialogHeader>
            {title ? <DialogTitle>{title}</DialogTitle> : null}
            {description ? <DialogDescription>{description}</DialogDescription> : null}
          </DialogHeader>
        ) : null}
        <DialogBody>{children}</DialogBody>
        {footer === null ? null : (
          <DialogFooter>
            {footer ?? (
              <>
                {/* 取消只走 handleOpenChange(false) 一条路径：onCancel 恰好调用一次 */}
                <Button ignoreReadonly variant="secondary" onClick={() => handleOpenChange(false)}>
                  {cancelText}
                </Button>
                <Button variant={okButtonProps?.variant ?? 'primary'} loading={confirmLoading} disabled={okButtonProps?.disabled || undefined} onClick={onOk}>
                  {okText}
                </Button>
              </>
            )}
          </DialogFooter>
        )}
      </DialogContent>
    </Dialog>
  )
}

export { Dialog, DialogTrigger, DialogClose, DialogContent, DialogHeader, DialogTitle, DialogDescription, DialogBody, DialogFooter, DialogModal }
