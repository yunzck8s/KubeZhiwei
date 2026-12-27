import type { ReactElement, ReactNode } from 'react'
import { Tooltip as TooltipPrimitive } from '@animate-ui/react/primitives/base-ui/tooltip'

import { cn } from '@/lib/cn'
import { popupMotion, popupSurface } from './control-styles'

/**
 * 全局唯一的 <TooltipProvider>（DESIGN.md §2 范式一：延迟 80ms，即 antd mouseEnterDelay={0.08}），挂载于 main.tsx。
 */
function TooltipProvider({ delay = 80, ...props }: TooltipPrimitive.Provider.Props) {
  return <TooltipPrimitive.Provider delay={delay} {...props} />
}

function Tooltip(props: TooltipPrimitive.Root.Props) {
  return <TooltipPrimitive.Root data-slot="tooltip" {...props} />
}

function TooltipTrigger(props: TooltipPrimitive.Trigger.Props) {
  return <TooltipPrimitive.Trigger data-slot="tooltip-trigger" {...props} />
}

function TooltipContent({
  className,
  side = 'top',
  align = 'center',
  sideOffset = 6,
  children,
  ...props
}: TooltipPrimitive.Popup.Props & Pick<TooltipPrimitive.Positioner.Props, 'side' | 'align' | 'sideOffset'>) {
  return (
    <TooltipPrimitive.Portal>
      <TooltipPrimitive.Positioner side={side} align={align} sideOffset={sideOffset} className="z-[1100]">
        <TooltipPrimitive.Popup
          data-slot="tooltip-content"
          data-cds-popup=""
          className={cn(
            popupSurface,
            'max-w-[320px] rounded-cds-sm px-2 py-1 text-footnote',
            popupMotion,
            className,
          )}
          {...props}
        >
          {children}
        </TooltipPrimitive.Popup>
      </TooltipPrimitive.Positioner>
    </TooltipPrimitive.Portal>
  )
}

export interface SimpleTooltipProps {
  /** 对应 antd Tooltip `title`；为空时不渲染浮层 */
  title: ReactNode
  /** antd placement：top/bottom/left/right（含 topLeft 等写法请自行拆成 side + align） */
  side?: 'top' | 'bottom' | 'left' | 'right'
  align?: 'start' | 'center' | 'end'
  /** 毫秒；antd mouseEnterDelay 为秒，迁移时 ×1000 */
  delay?: number
  open?: boolean
  children: ReactElement
}

/** antd `<Tooltip title>` 的一对一替代：单 children 作为触发器（须能接 ref 与事件，原生元素或转发 ref 的组件）。 */
function SimpleTooltip({ title, side, align, delay, open, children }: SimpleTooltipProps) {
  if (title === null || title === undefined || title === '' || title === false) return children
  return (
    <Tooltip open={open}>
      <TooltipTrigger delay={delay} render={children} />
      <TooltipContent side={side} align={align}>
        {title}
      </TooltipContent>
    </Tooltip>
  )
}

export { TooltipProvider, Tooltip, TooltipTrigger, TooltipContent, SimpleTooltip }
