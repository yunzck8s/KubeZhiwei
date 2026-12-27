import { Separator as SeparatorPrimitive } from '@base-ui/react/separator'

import { cn } from '@/lib/cn'

/** 替代 antd Divider：vertical → orientation="vertical"；发丝线 --cds-border-subtle。 */
function Separator({ className, orientation = 'horizontal', ...props }: SeparatorPrimitive.Props) {
  return (
    <SeparatorPrimitive
      data-slot="separator"
      orientation={orientation}
      className={cn(
        'shrink-0 bg-[var(--cds-border-subtle)]',
        orientation === 'horizontal' ? 'h-[var(--cds-ring-hairline)] w-full' : 'w-[var(--cds-ring-hairline)] self-stretch',
        className,
      )}
      {...props}
    />
  )
}

export { Separator }
