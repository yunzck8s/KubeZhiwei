import { Radio as RadioPrimitive } from '@animate-ui/react/primitives/base-ui/radio'
import { RadioGroup as RadioGroupPrimitive } from '@animate-ui/react/primitives/base-ui/radio-group'

import { cn } from '@/lib/cn'
import { useReadonly } from './readonly-context'

/**
 * 替代 antd Radio.Group（圆点形态）。按钮形态（optionType="button"）改用项目的 <SegmentedControl>。
 * antd onChange(e) → onValueChange(value)。读 ReadonlyContext（门禁 N5）。
 */
function RadioGroup({ className, disabled, ...props }: RadioGroupPrimitive.Props) {
  const readonly = useReadonly()
  return <RadioGroupPrimitive data-slot="radio-group" disabled={disabled || readonly} className={cn('flex flex-col gap-2', className)} {...props} />
}

function RadioGroupItem({ className, disabled, ...props }: RadioPrimitive.Root.Props) {
  const readonly = useReadonly()
  return (
    <RadioPrimitive.Root
      data-slot="radio-group-item"
      disabled={disabled || readonly}
      className={cn(
        'inline-flex size-4 shrink-0 items-center justify-center rounded-full border border-[length:var(--cds-ring-hairline)] border-input bg-[var(--cds-surface-3)] outline-none',
        'transition-[background-color,border-color,scale] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none active:scale-95 data-[disabled]:active:scale-100',
        'hover:border-[var(--cds-border-strong)] data-[checked]:border-[var(--cds-interact)] aria-[invalid=true]:border-[var(--cds-error)] data-[disabled]:aria-[invalid=true]:border-input data-[disabled]:cursor-not-allowed data-[disabled]:opacity-[0.48]',
        className,
      )}
      {...props}
    >
      <RadioPrimitive.Indicator
        data-slot="radio-group-indicator"
        className="size-2 rounded-full bg-[var(--cds-interact)]"
      />
    </RadioPrimitive.Root>
  )
}

export { RadioGroup, RadioGroupItem }
