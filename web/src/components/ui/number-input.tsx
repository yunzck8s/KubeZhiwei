import { useState, type ReactNode } from 'react'
import { ChevronDown, ChevronUp } from 'lucide-react'

import { cn } from '@/lib/cn'
import { compositeShell, controlAttrs, controlHeight, normalizeSize, type ControlSizeInput, type ControlStatus, type ControlVariant } from './control-styles'
import {
  formatNumberText,
  parseLiveNumber,
  parseNumberText,
  stepNumber,
  type NumberParser,
  type NumberRules,
} from './number-input-model'
import { useReadonly } from './readonly-context'

export interface NumberInputProps extends NumberRules {
  /** 受控值；传入（含 null）即受控。undefined 表示非受控，用 defaultValue 起步 */
  value?: number | null
  defaultValue?: number | null
  /** 值变化时回调：输入中文本合法且在 min/max 内即时回调；失焦 / Enter 时规整（夹范围、清空为 null）再回调；步进即时回调 */
  onChange?: (value: number | null) => void
  formatter?: (value: number) => string
  parser?: NumberParser
  /** antd controls：是否显示上下步进按钮，默认 true */
  controls?: boolean
  size?: ControlSizeInput
  status?: ControlStatus
  variant?: ControlVariant
  disabled?: boolean
  placeholder?: string
  /** antd addonAfter（如单位 "ms"），显示在输入框右内侧 */
  suffix?: ReactNode
  /** antd prefix（如货币符号 / 图标），显示在输入框左内侧 */
  prefix?: ReactNode
  className?: string
  id?: string
  name?: string
  'aria-label'?: string
  'aria-labelledby'?: string
  'aria-describedby'?: string
  onBlur?: () => void
}

/**
 * 替代 antd InputNumber（自研，shadcn 没有对应物）。
 * 边框由外层 `data-slot="input"`（复合外框）绘制，内层 <input> 不画边框；aria-invalid / aria-valuenow 等落在 <input> 上。
 * 文本编辑态独立于值：输入中只在文本合法且在 min/max 内时回调 onChange（草稿文本保留），失焦/Enter 时才规整（夹范围、仅显式 precision 时取整），避免输入 "1." "-" 等中间态被吃掉。
 * 方向键步进（Shift ×10）；Enter 提交含 IME 拦截；外部 value 变化时丢弃编辑态草稿（如表单 reset）。
 */
function NumberInput({
  value,
  defaultValue,
  onChange,
  min,
  max,
  step,
  precision,
  formatter,
  parser,
  controls = true,
  size: sizeProp = 'md',
  status,
  variant,
  disabled,
  suffix,
  prefix,
  className,
  onBlur,
  ...rest
}: NumberInputProps) {
  const readonly = useReadonly()
  const size = normalizeSize(sizeProp)
  const locked = Boolean(disabled) || readonly
  const rules: NumberRules = { min, max, step, precision }
  const [inner, setInner] = useState<number | null>(defaultValue ?? null)
  const current = value !== undefined ? value : inner
  const shown = formatNumberText(current, rules, formatter)
  const [draft, setDraft] = useState<string | null>(null)
  // 渲染期同步：外部值变化（表单 reset / 受控回写）时丢弃编辑态草稿
  const [seen, setSeen] = useState(current)
  if (seen !== current) {
    setSeen(current)
    setDraft(null)
  }
  const text = draft ?? shown

  const emit = (next: number | null) => {
    if (value === undefined) setInner(next)
    onChange?.(next)
  }
  const commit = (raw: string) => {
    const next = raw.trim() === '' ? null : parseNumberText(raw, rules, parser)
    setDraft(null)
    // 非法输入：回退到上一次有效值；合法/空：通知调用方
    if (raw.trim() !== '' && next === null) return
    if (next !== current) emit(next)
  }
  const bump = (dir: 1 | -1, multiplier = 1) => {
    if (locked) return
    // 草稿合法则以草稿为起点；草稿非法（abc）回退到当前值，而不是从 0 起步
    const fromDraft = draft !== null && draft.trim() !== '' ? parseNumberText(draft, rules, parser) : null
    const base = draft !== null && draft.trim() !== '' ? (fromDraft ?? current) : current
    setDraft(null)
    emit(stepNumber(base, dir, rules, multiplier))
  }

  return (
    <div
      data-slot="input"
      data-size={size}
      data-cds-composite-input=""
      data-disabled={locked ? '' : undefined}
      {...controlAttrs(status, variant)}
      className={cn(compositeShell, controlHeight[size], className)}
    >
      {prefix ? <span className="shrink-0 text-footnote text-[var(--cds-text-tertiary)]">{prefix}</span> : null}
      <input
        data-slot="input-group-control"
        role="spinbutton"
        aria-valuenow={current ?? undefined}
        aria-valuemin={min}
        aria-valuemax={max}
        aria-invalid={status === 'error' ? true : undefined}
        inputMode="decimal"
        autoComplete="off"
        disabled={locked}
        value={text}
        onChange={(e) => {
          const raw = e.target.value
          setDraft(raw)
          // 实时通知：合法且在范围内的值立刻上报，草稿保留到失焦；同步 seen，避免这次回写被当成「外部值变化」而丢弃草稿
          const live = parseLiveNumber(raw, rules, parser)
          if (live !== null && live !== current) {
            setSeen(live)
            emit(live)
          }
        }}
        onBlur={() => {
          if (draft !== null) commit(draft)
          onBlur?.()
        }}
        onKeyDown={(e) => {
          if (e.key === 'Enter' && !(e.nativeEvent.isComposing || e.keyCode === 229)) {
            // 未编辑过（草稿为空）时回车不应「提交」一个被夹取后的值
            if (draft !== null) commit(draft)
          } else if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
            e.preventDefault()
            bump(e.key === 'ArrowUp' ? 1 : -1, e.shiftKey ? 10 : 1)
          }
        }}
        className="h-full min-w-0 flex-1 bg-transparent p-0 text-body tabular-nums outline-none placeholder:text-[var(--cds-text-muted)] disabled:cursor-not-allowed"
        {...rest}
      />
      {suffix ? <span className="shrink-0 text-footnote text-[var(--cds-text-tertiary)]">{suffix}</span> : null}
      {controls ? (
        <span className="flex shrink-0 flex-col justify-center">
          <button
            type="button"
            data-slot="number-input-step"
            tabIndex={-1}
            aria-label="增加"
            disabled={locked}
            onClick={() => bump(1)}
            className="inline-flex h-1/2 w-5 items-center justify-center text-[var(--cds-text-tertiary)] transition-colors hover:text-foreground disabled:pointer-events-none"
          >
            <ChevronUp className="size-3" />
          </button>
          <button
            type="button"
            data-slot="number-input-step"
            tabIndex={-1}
            aria-label="减少"
            disabled={locked}
            onClick={() => bump(-1)}
            className="inline-flex h-1/2 w-5 items-center justify-center text-[var(--cds-text-tertiary)] transition-colors hover:text-foreground disabled:pointer-events-none"
          >
            <ChevronDown className="size-3" />
          </button>
        </span>
      ) : null}
    </div>
  )
}

export { NumberInput }
