// IAM 表单字段：标签（label 关联控件）+ 控件 + 字段下方的错误文字（DESIGN §4：报错在字段下面，不弹 toast、不放弹窗顶部）。
// 校验规则与提示文字沿用迁移前页面里手写的那些（一次只报第一条），这里只负责摆放与可访问性。
import type { ReactNode } from 'react'
import { Field, FieldError, FieldLabel, useFieldContext } from '../../components/ui/field'

export interface IamControlProps {
  id: string
  'aria-invalid'?: true
  'aria-describedby'?: string
  /** 给带边框外壳的复合输入框（PasswordInput 等）用 */
  status?: 'error'
}

/** 手写表单当前显示的错误：field 为 null 表示不属于某个字段（接口返回的失败原因），由调用方放进 Alert */
export interface FormErr {
  field: string | null
  message: string
}

function Inner({ label, error, labelExtra, children }: { label: ReactNode; error?: string | null; labelExtra?: ReactNode; children: (p: IamControlProps) => ReactNode }) {
  const ctx = useFieldContext()
  const invalid = Boolean(error)
  const props: IamControlProps = {
    id: ctx?.id ?? '',
    ...(invalid ? { 'aria-invalid': true as const, 'aria-describedby': ctx?.errorId, status: 'error' as const } : {}),
  }
  const labelEl = <FieldLabel className="text-footnote font-medium text-[var(--cds-text-secondary)]">{label}</FieldLabel>
  return (
    <>
      {labelExtra ? (
        <div className="flex items-center justify-between gap-2">
          {labelEl}
          <div className="flex items-center gap-1.5">{labelExtra}</div>
        </div>
      ) : (
        labelEl
      )}
      {children(props)}
      <FieldError>{error}</FieldError>
    </>
  )
}

export function IamField({ label, error, labelExtra, className, children }: { label: ReactNode; error?: string | null; labelExtra?: ReactNode; className?: string; children: (p: IamControlProps) => ReactNode }) {
  return (
    <Field invalid={Boolean(error)} className={className}>
      <Inner label={label} error={error} labelExtra={labelExtra}>
        {children}
      </Inner>
    </Field>
  )
}
