import type { FormHTMLAttributes, KeyboardEvent, ReactNode } from 'react'
import {
  Controller,
  FormProvider,
  useForm,
  type ControllerFieldState,
  type ControllerRenderProps,
  type FieldPath,
  type FieldValues,
  type SubmitErrorHandler,
  type SubmitHandler,
  type UseFormProps,
  type UseFormReturn,
} from 'react-hook-form'
import { zodResolver } from '@hookform/resolvers/zod'
import type { z } from 'zod'

import { cn } from '@/lib/cn'
import { Field, FieldDescription, FieldError, FieldLabel, useFieldContext } from './field'
import { errorMessageOf, shouldBlockEnterSubmit } from './form-model'
import { useReadonly } from './readonly-context'

/**
 * 项目自研的 <Form> 薄封装（shadcn Base UI 版没有 Form 组件）：react-hook-form + zod + <Field>。
 * antd 对照：rules → zod schema；valuePropName/getValueFromEvent → Controller render；
 * initialValues → defaultValues；onFinish → onSubmit（handleSubmit）；dependencies → form.watch。
 * 只读：控件的禁用由外层 <ReadonlyDisabled>（ReadonlyContext）负责；<Form> 再兜底一层，只读上下文里提交一律被拦下。
 */

/** zod schema → useForm（resolver 已接好）。output 类型即 schema 的解析结果。 */
// eslint-disable-next-line react-refresh/only-export-components
export function useZodForm<S extends z.ZodType<FieldValues, FieldValues>>(
  schema: S,
  options?: Omit<UseFormProps<z.input<S>, unknown, z.output<S>>, 'resolver'>,
): UseFormReturn<z.input<S>, unknown, z.output<S>> {
  return useForm<z.input<S>, unknown, z.output<S>>({
    mode: 'onBlur',
    reValidateMode: 'onChange',
    ...options,
    // shortcut: zodResolver 的泛型在 zod 4 下需要断言；错误映射由 web/tests/uiPrimitivesModels.test.ts 的 Form 用例覆盖
    resolver: zodResolver(schema as never) as never,
  })
}

export interface FormProps<TIn extends FieldValues, TOut extends FieldValues> extends Omit<FormHTMLAttributes<HTMLFormElement>, 'onSubmit' | 'onInvalid'> {
  form: UseFormReturn<TIn, unknown, TOut>
  onSubmit: SubmitHandler<TOut>
  /** 校验失败时调用（react-hook-form handleSubmit 的第二个参数），把 errors 交给页面（如滚动到首个错误、汇总提示）。只读上下文里不会触发 */
  onInvalid?: SubmitErrorHandler<TIn>
}

function Form<TIn extends FieldValues, TOut extends FieldValues>({ form, onSubmit, onInvalid, className, children, ...props }: FormProps<TIn, TOut>) {
  const readonly = useReadonly()
  return (
    <FormProvider {...(form as unknown as UseFormReturn<FieldValues>)}>
      <form
        {...props}
        data-slot="form"
        noValidate
        onSubmit={(e) => {
          // 只读上下文：不提交（readonly 时直接拦下）
          if (readonly) {
            e.preventDefault()
            return
          }
          void form.handleSubmit(onSubmit, onInvalid)(e)
        }}
        onKeyDownCapture={(e: KeyboardEvent<HTMLFormElement>) => {
          // 中文输入法选词回车（isComposing / keyCode 229）不得触发隐式提交
          if (shouldBlockEnterSubmit(e)) e.preventDefault()
        }}
        className={cn('flex w-full flex-col gap-4', className)}
      >
        {children}
      </form>
    </FormProvider>
  )
}

export interface FormFieldProps<T extends FieldValues, N extends FieldPath<T>> {
  name: N
  label?: ReactNode
  description?: ReactNode
  required?: boolean
  className?: string
  orientation?: 'vertical' | 'horizontal'
  /** 渲染受控控件；fieldState.error 已换算成 invalid，直接展开 controlProps 即可（出错时自带 status: 'error'）。 */
  render: (ctx: {
    field: ControllerRenderProps<T, N>
    fieldState: ControllerFieldState
    id: string | undefined
    invalid: boolean
    /**
     * 直接展开到控件上：id（label 关联）、aria-invalid、aria-describedby（指向错误文案）、出错时 status: 'error'（画校验态，页面不用再自己传）。
     * Switch / Checkbox / RadioGroup 没有 status 属性：这类字段没有校验错误，不会带上它；若将来有，展开前去掉 status。
     */
    controlProps: { id: string | undefined; 'aria-invalid': true | undefined; 'aria-describedby': string | undefined; status: 'error' | undefined }
  }) => ReactNode
}

/** Controller + Field：自动 label 关联、错误文案、描述。必须位于 <Form> 内。 */
function FormField<T extends FieldValues = FieldValues, N extends FieldPath<T> = FieldPath<T>>({
  name,
  label,
  description,
  required,
  className,
  orientation,
  render,
}: FormFieldProps<T, N>) {
  return (
    <Controller<T, N>
      name={name}
      render={({ field, fieldState }) => {
        const message = errorMessageOf(fieldState.error)
        return (
          <Field invalid={Boolean(message)} orientation={orientation} className={className}>
            {label ? <FieldLabel required={required}>{label}</FieldLabel> : null}
            <FieldBody>
              {(id, invalid, errorId, descId) =>
                render({
                  field,
                  fieldState,
                  id,
                  invalid,
                  controlProps: {
                    id,
                    'aria-invalid': invalid ? true : undefined,
                    status: invalid ? 'error' : undefined,
                    // 描述（有才指）+ 错误（有才指）都进 aria-describedby，读屏先读描述再读错误（A3）
                    'aria-describedby': [description ? descId : undefined, invalid ? errorId : undefined].filter(Boolean).join(' ') || undefined,
                  },
                })
              }
            </FieldBody>
            {description ? <FieldDescription>{description}</FieldDescription> : null}
            <FieldError>{message}</FieldError>
          </Field>
        )
      }}
    />
  )
}

function FieldBody({ children }: { children: (id: string | undefined, invalid: boolean, errorId: string | undefined, descId: string | undefined) => ReactNode }) {
  const ctx = useFieldContext()
  return <div className="min-w-0 flex-1">{children(ctx?.id, Boolean(ctx?.invalid), ctx?.errorId, ctx?.describedBy)}</div>
}

export { Form, FormField }
