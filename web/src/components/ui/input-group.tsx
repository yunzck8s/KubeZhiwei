import { createContext, useContext, type HTMLAttributes, type KeyboardEvent, type ReactNode } from 'react'
import { Input as InputPrimitive } from '@base-ui/react/input'

import { cn } from '@/lib/cn'
import {
  controlAttrs,
  compositeShell,
  controlHeight,
  controlText,
  type ControlSize,
  type ControlStatus,
  type ControlVariant,
} from './control-styles'
import { useReadonly } from './readonly-context'

/**
 * 复合输入框（prefix / suffix / addon / 清除 / 搜索），替代 antd Input 的 prefix、suffix、addonBefore/After。
 * DESIGN §1.3：边框画在外层 `[data-slot="input-group"]`（经 .cds-composite-input 的 inset 环），
 * 内层 `[data-slot="input-group-control"]` 不得再画边框；外层带 data-cds-composite-input，
 * 使 global.css 的 :focus-visible 全局光环对内层 input 屏蔽，由外层 :focus-within 统一绘制。
 */
interface GroupCtx {
  size: ControlSize
  disabled: boolean
  status?: ControlStatus
}
const GroupContext = createContext<GroupCtx>({ size: 'md', disabled: false })

export interface InputGroupProps extends Omit<HTMLAttributes<HTMLDivElement>, 'prefix'> {
  size?: ControlSize
  status?: ControlStatus
  variant?: ControlVariant
  disabled?: boolean
}

function InputGroup({ className, size = 'md', status, variant, disabled, children, ...props }: InputGroupProps) {
  const readonly = useReadonly()
  const locked = Boolean(disabled) || readonly
  return (
    <GroupContext.Provider value={{ size, disabled: locked, status }}>
      <div
        data-slot="input-group"
        data-cds-composite-input=""
        data-disabled={locked ? '' : undefined}
        {...controlAttrs(status, variant)}
        className={cn(
          compositeShell,
          controlHeight[size],
          className,
        )}
        {...props}
      >
        {children}
      </div>
    </GroupContext.Provider>
  )
}

function InputGroupAddon({ className, align = 'start', ...props }: HTMLAttributes<HTMLDivElement> & { align?: 'start' | 'end' }) {
  return (
    <div
      data-slot="input-group-addon"
      data-align={align}
      className={cn('flex shrink-0 items-center gap-1 text-[var(--cds-text-tertiary)]', align === 'end' && 'order-last', className)}
      {...props}
    />
  )
}

function InputGroupButton({ className, type = 'button', disabled: disabledProp, ...props }: React.ButtonHTMLAttributes<HTMLButtonElement>) {
  const { disabled } = useContext(GroupContext)
  return (
    <button
      data-slot="input-group-button"
      type={type}
      disabled={Boolean(disabledProp) || disabled}
      className={cn(
        'inline-flex size-5 items-center justify-center rounded-cds-xs text-[var(--cds-text-tertiary)] transition-colors hover:bg-[var(--cds-fill-ghost-hover)] hover:text-foreground disabled:pointer-events-none',
        className,
      )}
      {...props}
    />
  )
}

function InputGroupInput({
  className,
  disabled,
  onPressEnter,
  onKeyDown,
  ...props
}: Omit<InputPrimitive.Props, 'size'> & { onPressEnter?: (e: KeyboardEvent<HTMLInputElement>) => void }) {
  const { disabled: groupDisabled, status } = useContext(GroupContext)
  const readonly = useReadonly()
  return (
    <InputPrimitive
      data-slot="input-group-control"
      aria-invalid={status === 'error' ? true : undefined}
      disabled={disabled || groupDisabled || readonly}
      onKeyDown={(e) => {
        onKeyDown?.(e)
        if (e.key === 'Enter' && onPressEnter && !(e.nativeEvent.isComposing || e.keyCode === 229)) onPressEnter(e)
      }}
      className={cn('h-full min-w-0 flex-1 bg-transparent p-0', controlText, 'px-0 disabled:cursor-not-allowed', className)}
      {...props}
    />
  )
}

function InputGroupText({ className, children }: { className?: string; children: ReactNode }) {
  return <span className={cn('shrink-0 text-footnote text-[var(--cds-text-tertiary)]', className)}>{children}</span>
}

export { InputGroup, InputGroupAddon, InputGroupButton, InputGroupInput, InputGroupText }
