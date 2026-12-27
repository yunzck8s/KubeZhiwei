import { useState, type KeyboardEvent, type ReactNode } from 'react'
import { Input as InputPrimitive } from '@base-ui/react/input'
import { Eye, EyeOff, Search, X } from 'lucide-react'

import { cn } from '@/lib/cn'
import {
  controlAttrs,
  controlHeight,
  controlSurface,
  controlText,
  normalizeSize,
  type ControlSizeInput,
  type ControlStatus,
  type ControlVariant,
} from './control-styles'
import { InputGroup, InputGroupAddon, InputGroupButton, InputGroupInput } from './input-group'
import { useReadonly } from './readonly-context'

export interface InputProps extends Omit<InputPrimitive.Props, 'size' | 'prefix' | 'className'> {
  className?: string
  /** 支持 antd 的 'small' | 'middle' | 'large' 写法 */
  size?: ControlSizeInput
  /** antd status：error → aria-invalid；warning → data-status="warning"（§1.3 豁免） */
  status?: ControlStatus
  /** antd bordered={false} / variant：borderless | underlined → data-variant */
  variant?: ControlVariant
  /** antd prefix / suffix：传入后渲染为复合输入框（边框画在外层 input-group） */
  prefix?: ReactNode
  suffix?: ReactNode
  /** antd allowClear：有值时显示清除钮。受控时点击调用 onClear；非受控（defaultValue）时由组件自己清空并触发 onClear */
  allowClear?: boolean
  onClear?: () => void
  /** antd onPressEnter：已内置 IME 组词态拦截（isComposing / keyCode 229，门禁 #12） */
  onPressEnter?: (e: KeyboardEvent<HTMLInputElement>) => void
}

/** 替代 antd Input。data-slot="input" 是 DESIGN §1.3 的边界锚点；读 ReadonlyContext（门禁 N5）。 */
function Input({ className, size: sizeProp = 'md', status, variant, disabled, prefix, suffix, allowClear, onClear, onPressEnter, onKeyDown, ...props }: InputProps) {
  const readonly = useReadonly()
  const size = normalizeSize(sizeProp)
  // 非受控 + allowClear：内部持有值，才能响应「清除」并显示/隐藏清除钮
  const controlled = props.value !== undefined
  const [inner, setInner] = useState(String(props.defaultValue ?? ''))
  if (prefix || suffix || allowClear) {
    const value = controlled ? props.value : inner
    const hasValue = value !== undefined && value !== null && String(value) !== ''
    const { defaultValue, onValueChange, ...groupProps } = props
    void defaultValue
    return (
      <InputGroup size={size} status={status} variant={variant} disabled={disabled || readonly} className={className}>
        {prefix ? <InputGroupAddon align="start">{prefix}</InputGroupAddon> : null}
        <InputGroupInput
          onPressEnter={onPressEnter}
          onKeyDown={onKeyDown}
          {...groupProps}
          {...(controlled ? {} : { value: inner })}
          onValueChange={(v, d) => {
            if (!controlled) setInner(v)
            onValueChange?.(v, d)
          }}
        />
        {allowClear && hasValue ? (
          <InputGroupAddon align="end">
            <InputGroupButton
              aria-label="清除"
              onClick={() => {
                if (!controlled) setInner('')
                onClear?.()
              }}
            >
              <X className="size-3.5" />
            </InputGroupButton>
          </InputGroupAddon>
        ) : null}
        {suffix ? <InputGroupAddon align="end">{suffix}</InputGroupAddon> : null}
      </InputGroup>
    )
  }
  return (
    <InputPrimitive
      data-slot="input"
      data-size={size}
      onKeyDown={(e) => {
        onKeyDown?.(e)
        if (e.key === 'Enter' && onPressEnter && !(e.nativeEvent.isComposing || e.keyCode === 229)) onPressEnter(e)
      }}
      {...controlAttrs(status, variant)}
      className={cn('w-full min-w-0', controlHeight[size], controlText, controlSurface, className)}
      {...props}
      disabled={disabled || readonly}
    />
  )
}

/** 替代 antd Input.Password：眼睛按钮切换明文。 */
function PasswordInput({ size = 'md', status, variant, disabled, className, prefix, suffix, allowClear, onClear, ...props }: InputProps) {
  const [shown, setShown] = useState(false)
  const readonly = useReadonly()
  void [prefix, suffix, allowClear, onClear] // 密码框不支持这些复合属性，仅为避免透传到 DOM
  return (
    <InputGroup size={normalizeSize(size)} status={status} variant={variant} disabled={disabled || readonly} className={className}>
      {/* Edge / Chrome（Windows）聚焦时自带一个「显示密码」眼睛（::-ms-reveal），与下面自写的切换钮重复，去掉浏览器的（P0g，R4-AI-B §4 第 1 条） */}
      <InputGroupInput type={shown ? 'text' : 'password'} className="[&::-ms-reveal]:hidden" {...props} />
      <InputGroupAddon align="end">
        <InputGroupButton aria-label={shown ? '隐藏密码' : '显示密码'} onClick={() => setShown((v) => !v)}>
          {shown ? <EyeOff className="size-4" /> : <Eye className="size-4" />}
        </InputGroupButton>
      </InputGroupAddon>
    </InputGroup>
  )
}

export interface SearchInputProps extends Omit<InputProps, 'value' | 'onValueChange'> {
  value?: string
  onValueChange?: (value: string) => void
  /** 回车或点击搜索图标触发（antd Input.Search onSearch） */
  onSearch?: (value: string) => void
}

/** 替代 antd Input.Search。受控：value + onValueChange；allowClear 默认开启；搜索图标可点击。 */
function SearchInput({ size = 'md', status, variant, disabled, className, value = '', onValueChange, onSearch, allowClear = true, onPressEnter, prefix, suffix, onClear, ...props }: SearchInputProps) {
  const readonly = useReadonly()
  void [prefix, suffix, onClear]
  return (
    <InputGroup size={normalizeSize(size)} status={status} variant={variant} disabled={disabled || readonly} className={className}>
      <InputGroupAddon align="start">
        <InputGroupButton aria-label="搜索" onClick={() => onSearch?.(value)}>
          <Search className="size-4" />
        </InputGroupButton>
      </InputGroupAddon>
      <InputGroupInput
        {...props}
        value={value}
        onChange={(e) => onValueChange?.(e.target.value)}
        onPressEnter={(e) => {
          onPressEnter?.(e)
          onSearch?.(value)
        }}
      />
      {allowClear && value ? (
        <InputGroupAddon align="end">
          <InputGroupButton aria-label="清除" onClick={() => onValueChange?.('')}>
            <X className="size-3.5" />
          </InputGroupButton>
        </InputGroupAddon>
      ) : null}
    </InputGroup>
  )
}

export { Input, PasswordInput, SearchInput }
