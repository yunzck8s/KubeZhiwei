import type { HTMLAttributes, ReactNode } from 'react'
import { Dialog as DialogPrimitive } from '@animate-ui/react/primitives/base-ui/dialog'
import { X } from 'lucide-react'

import { cn } from '@/lib/cn'

/**
 * 替代 antd Drawer（DESIGN.md mapping §5）：placement → side；width/size → SheetContent width；
 * extra → SheetHeader 右侧槽；footer → SheetFooter；destroyOnHidden（antd 6 新名，取代 destroyOnClose）→ 默认 true，关闭即卸载；mask → 恒有遮罩（无遮罩抽屉用 SplitWorkbench）。
 * 进出场只用 transform 平移 + opacity。data-cds="Dialog" 使 §1.3 的容器内输入框规则命中本抽屉。
 */
function Sheet(props: DialogPrimitive.Root.Props) {
  return <DialogPrimitive.Root data-slot="sheet" {...props} />
}

function SheetTrigger(props: DialogPrimitive.Trigger.Props) {
  return <DialogPrimitive.Trigger data-slot="sheet-trigger" {...props} />
}

/** 关闭钮：带 data-slot，才能拿到 button[data-slot] 的 base 重置（A1）。 */
function SheetClose(props: DialogPrimitive.Close.Props) {
  return <DialogPrimitive.Close data-slot="sheet-close" {...props} />
}

const SIDE: Record<'right' | 'left' | 'top' | 'bottom', string> = {
  right: 'inset-y-0 right-0 h-full',
  left: 'inset-y-0 left-0 h-full',
  top: 'inset-x-0 top-0 w-full',
  bottom: 'inset-x-0 bottom-0 w-full',
}

export interface SheetContentProps extends Omit<DialogPrimitive.Popup.Props, 'className'> {
  className?: string
  side?: 'right' | 'left' | 'top' | 'bottom'
  /** 左右抽屉宽度，默认 480（antd Drawer 默认 378；本项目抽屉承载表单/详情，取 480） */
  width?: number | string
  closable?: boolean
  /** antd 6 destroyOnHidden：关闭即卸载内容（默认 true）；false 则保持挂载 */
  destroyOnHidden?: boolean
}

function SheetContent({ className, side = 'right', width = 480, closable = true, destroyOnHidden = true, children, style, ...props }: SheetContentProps) {
  const horizontal = side === 'left' || side === 'right'
  return (
    <DialogPrimitive.Portal keepMounted={!destroyOnHidden}>
      <DialogPrimitive.Backdrop
        data-slot="sheet-overlay"
        className="fixed inset-0 z-[1000] bg-[color-mix(in_srgb,var(--cds-overlay)_50%,transparent)] backdrop-blur-[3px]"
      />
      <DialogPrimitive.Popup
        data-slot="sheet-content"
        data-cds="Dialog"
        data-cds-popup=""
        data-side={side}
        style={horizontal ? { width: typeof width === 'number' ? `${width}px` : width, maxWidth: '100vw', ...style } : style}
        className={cn(
          'fixed z-[1000] flex flex-col gap-3 bg-[var(--cds-surface-2)] p-4 text-foreground shadow-popover outline-none',
          SIDE[side],
          className,
        )}
        {...props}
      >
        {children}
        {closable ? (
          <DialogPrimitive.Close
            data-slot="sheet-close"
            aria-label="关闭"
            className="absolute right-3 top-3 inline-flex size-6 items-center justify-center rounded-cds-sm text-[var(--cds-text-tertiary)] transition-colors hover:bg-[var(--cds-fill-ghost-hover)] hover:text-foreground"
          >
            <X className="size-4" />
          </DialogPrimitive.Close>
        ) : null}
      </DialogPrimitive.Popup>
    </DialogPrimitive.Portal>
  )
}

function SheetHeader({ className, extra, children, ...props }: HTMLAttributes<HTMLDivElement> & { extra?: ReactNode }) {
  return (
    <div data-slot="sheet-header" className={cn('flex items-start justify-between gap-2 pr-8', className)} {...props}>
      <div className="flex min-w-0 flex-col gap-1">{children}</div>
      {extra ? <div className="shrink-0">{extra}</div> : null}
    </div>
  )
}

function SheetTitle({ className, ...props }: DialogPrimitive.Title.Props) {
  return <DialogPrimitive.Title data-slot="sheet-title" className={cn('m-0 text-heading font-semibold text-foreground', className)} {...props} />
}

function SheetDescription({ className, ...props }: DialogPrimitive.Description.Props) {
  return <DialogPrimitive.Description data-slot="sheet-description" className={cn('m-0 text-footnote text-[var(--cds-text-tertiary)]', className)} {...props} />
}

function SheetBody({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return <div data-slot="sheet-body" className={cn('min-h-0 flex-1 overflow-y-auto', className)} {...props} />
}

function SheetFooter({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return <div data-slot="sheet-footer" className={cn('flex items-center justify-end gap-2', className)} {...props} />
}

export { Sheet, SheetTrigger, SheetClose, SheetContent, SheetHeader, SheetTitle, SheetDescription, SheetBody, SheetFooter }
