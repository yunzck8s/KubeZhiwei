import { createContext, useContext, useId, type HTMLAttributes, type LabelHTMLAttributes, type ReactNode } from 'react'

import { cn } from '@/lib/cn'

/**
 * 表单字段布局（对应 shadcn `Field` / `FieldLabel` / `FieldError` / `FieldGroup`；Base UI 版 shadcn 没有 `Form` 组件）。
 * 错误态用 `<Field invalid>` → data-invalid + 子控件的 aria-invalid（由控件的 status="error" 或 <FormField> 注入）。
 * label 与控件通过 FieldContext 的 id 关联。
 */
interface FieldCtx {
  id: string
  invalid: boolean
  describedBy: string
  errorId: string
}
const FieldContext = createContext<FieldCtx | null>(null)

// eslint-disable-next-line react-refresh/only-export-components
export function useFieldContext(): FieldCtx | null {
  return useContext(FieldContext)
}

export interface FieldProps extends HTMLAttributes<HTMLDivElement> {
  invalid?: boolean
  /** horizontal：label 在左（antd layout="horizontal"）；默认纵向 */
  orientation?: 'vertical' | 'horizontal'
}

function Field({ className, invalid = false, orientation = 'vertical', children, ...props }: FieldProps) {
  const id = useId()
  return (
    <FieldContext.Provider value={{ id, invalid, describedBy: `${id}-desc`, errorId: `${id}-error` }}>
      <div
        data-slot="field"
        data-invalid={invalid ? '' : undefined}
        data-orientation={orientation}
        className={cn('flex w-full gap-1.5', orientation === 'vertical' ? 'flex-col' : 'flex-row items-start gap-3', className)}
        {...props}
      >
        {children}
      </div>
    </FieldContext.Provider>
  )
}

function FieldLabel({ className, required, children, ...props }: LabelHTMLAttributes<HTMLLabelElement> & { required?: boolean }) {
  const ctx = useFieldContext()
  return (
    <label
      data-slot="field-label"
      htmlFor={ctx?.id}
      className={cn('text-body font-medium text-foreground data-[invalid]:text-[var(--cds-error)]', className)}
      data-invalid={ctx?.invalid ? '' : undefined}
      {...props}
    >
      {children}
      {required ? <span aria-hidden="true" className="ml-0.5 text-[var(--cds-error)]">*</span> : null}
    </label>
  )
}

function FieldDescription({ className, ...props }: HTMLAttributes<HTMLParagraphElement>) {
  const ctx = useFieldContext()
  return <p data-slot="field-description" id={ctx?.describedBy} className={cn('m-0 text-footnote text-[var(--cds-text-tertiary)]', className)} {...props} />
}

function FieldError({ className, children, ...props }: HTMLAttributes<HTMLParagraphElement> & { children?: ReactNode }) {
  const ctx = useFieldContext()
  if (!children) return null
  return (
    <p data-slot="field-error" id={ctx?.errorId} role="alert" className={cn('m-0 text-footnote text-[var(--cds-error)]', className)} {...props}>
      {children}
    </p>
  )
}

function FieldGroup({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return <div data-slot="field-group" className={cn('flex w-full flex-col gap-4', className)} {...props} />
}

export { Field, FieldLabel, FieldDescription, FieldError, FieldGroup }
