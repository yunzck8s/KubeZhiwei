import { Popover as PopoverPrimitive } from '@animate-ui/react/primitives/base-ui/popover'

import { cn } from '@/lib/cn'
import { popupMotion, popupSurface } from './control-styles'

/** 替代 antd Popover：trigger click（默认）/ hover 用 TriggerProps openOnHover；content → PopoverContent。 */
function Popover(props: PopoverPrimitive.Root.Props) {
  return <PopoverPrimitive.Root data-slot="popover" {...props} />
}

function PopoverTrigger(props: PopoverPrimitive.Trigger.Props) {
  return <PopoverPrimitive.Trigger data-slot="popover-trigger" {...props} />
}

function PopoverContent({
  className,
  side = 'bottom',
  align = 'center',
  sideOffset = 6,
  children,
  ...props
}: PopoverPrimitive.Popup.Props & Pick<PopoverPrimitive.Positioner.Props, 'side' | 'align' | 'sideOffset'>) {
  return (
    <PopoverPrimitive.Portal>
      <PopoverPrimitive.Positioner side={side} align={align} sideOffset={sideOffset} className="z-[1050]">
        <PopoverPrimitive.Popup
          data-slot="popover-content"
          data-cds-popup=""
          className={cn('min-w-[var(--anchor-width)] p-2 text-body', popupSurface, popupMotion, className)}
          {...props}
        >
          {children}
        </PopoverPrimitive.Popup>
      </PopoverPrimitive.Positioner>
    </PopoverPrimitive.Portal>
  )
}

/** 关闭钮：带 data-slot，才能拿到 button[data-slot] 的 base 重置（A1）。 */
function PopoverClose(props: PopoverPrimitive.Close.Props) {
  return <PopoverPrimitive.Close data-slot="popover-close" {...props} />
}

export { Popover, PopoverTrigger, PopoverContent, PopoverClose }
