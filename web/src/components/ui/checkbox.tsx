import { Checkbox as CheckboxPrimitive } from '@animate-ui/react/primitives/base-ui/checkbox'
import { Check, Minus } from 'lucide-react'

import { cn } from '@/lib/cn'
import { useReadonly } from './readonly-context'

export interface CheckboxProps extends Omit<CheckboxPrimitive.Root.Props, 'onCheckedChange'> {
  /** antd onChange(e) → onCheckedChange(checked) */
  onCheckedChange?: (checked: boolean) => void
  /** 非写操作（如表头列过滤勾选）：不受只读约束。行选择框保持默认受约束 */
  ignoreReadonly?: boolean
}

/** 替代 antd Checkbox（antd indeterminate → indeterminate）。基于 Animate UI Base UI v2，读 ReadonlyContext（门禁 N5）。 */
function Checkbox({ className, disabled, ignoreReadonly = false, onCheckedChange, ...props }: CheckboxProps) {
  const readonly = useReadonly()
  return (
    <CheckboxPrimitive.Root
      data-slot="checkbox"
      disabled={disabled || (readonly && !ignoreReadonly)}
      onCheckedChange={(checked) => onCheckedChange?.(checked)}
      className={cn(
        'inline-flex size-4 shrink-0 items-center justify-center rounded-cds-xs border border-[length:var(--cds-ring-hairline)] border-input bg-[var(--cds-surface-3)] text-[var(--cds-cta-text)] outline-none',
        'transition-[background-color,border-color,scale] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none active:scale-95 data-[disabled]:active:scale-100',
        'hover:border-[var(--cds-border-strong)] data-[checked]:border-[var(--cds-cta-bg)] data-[checked]:bg-[var(--cds-cta-bg)] data-[indeterminate]:border-[var(--cds-cta-bg)] data-[indeterminate]:bg-[var(--cds-cta-bg)]',
        // Base UI 的 Checkbox 根是 <span>，禁用时只带 data-disabled，不匹配 :disabled 伪类（A6）
        // 禁用（含只读）压住校验红边：根是 span，不能用 enabled:，改用叠加变体盖过 aria-invalid（须排在它之后，DESIGN §1.3）
        'aria-[invalid=true]:border-[var(--cds-error)] data-[disabled]:aria-[invalid=true]:border-input data-[disabled]:cursor-not-allowed data-[disabled]:opacity-[0.48]',
        className,
      )}
      {...props}
    >
      <CheckboxPrimitive.Indicator data-slot="checkbox-indicator" className="flex items-center justify-center">
        {props.indeterminate ? <Minus className="size-3" /> : <Check className="size-3" />}
      </CheckboxPrimitive.Indicator>
    </CheckboxPrimitive.Root>
  )
}

export { Checkbox }
