import { useState } from 'react'
import { CalendarDays, X } from 'lucide-react'

import { cn } from '@/lib/cn'
import { Button } from './button'
import { Calendar } from './calendar'
import { controlAttrs, controlHeight, controlSurface, controlText, normalizeSize, type ControlSizeInput, type ControlStatus, type ControlVariant } from './control-styles'
import {
  defaultPresets,
  endOfDay,
  formatRange,
  normalizeRange,
  startOfDay,
  timeOf,
  toDisabledMatcher,
  withTime,
  type DateRangeValue,
  type RangePreset,
} from './date-range-model'
import { Popover, PopoverContent, PopoverTrigger } from './popover'
import { useReadonly } from './readonly-context'

export interface DateRangePickerProps {
  value?: DateRangeValue
  onChange?: (value: DateRangeValue) => void
  /** antd showTime：面板内显示起止时间输入，点「确定」才提交；否则选满两端即提交 */
  showTime?: boolean
  /** antd format，默认 showTime ? 'YYYY-MM-DD HH:mm:ss' : 'YYYY-MM-DD' */
  format?: string
  /** antd presets；true 使用默认集合（今天 / 最近 7 天 / 最近 30 天 / 本月） */
  presets?: RangePreset[] | boolean
  /** antd disabledDate */
  disabledDate?: (d: Date) => boolean
  allowClear?: boolean
  placeholder?: string
  size?: ControlSizeInput
  status?: ControlStatus
  variant?: ControlVariant
  disabled?: boolean
  className?: string
  id?: string
  'aria-label'?: string
  /** 转发到真正获得焦点的触发器按钮（FormField 的 controlProps 直接展开即可） */
  'aria-describedby'?: string
  'aria-invalid'?: boolean | 'true' | 'false'
}

/**
 * 替代 antd DatePicker.RangePicker（shadcn Calendar + Popover，自研封装）。
 * 值为 { from, to } 的 Date；与 antd 的 [dayjs, dayjs] 互转用 date-range-model 的 fromTuple/toTuple。
 * 触发器输出 data-slot="date-range-trigger"（§1.3 边界锚点）；读 ReadonlyContext（门禁 N5）。
 * 交互：点两次日期才成范围——第一次只记起点（不提交），第二次定终点；非 showTime 时此时提交并关闭。
 * 预设与「确定」会产生值，**不是**非写操作：不带 ignoreReadonly，且 commit 再判一次只读（面板打开期间权限翻转也提交不了）。
 * 默认宽度 w-64，在行内使用时按需用 className 覆盖。
 * shortcut: 只做日期范围；单日期 DatePicker 与 picker="month|week" 未封装，出现使用者时再加。
 */
function DateRangePicker({
  value,
  onChange,
  showTime = false,
  format,
  presets,
  disabledDate,
  allowClear = true,
  placeholder = '开始日期 ~ 结束日期',
  size: sizeProp = 'md',
  status,
  variant,
  disabled,
  className,
  'aria-invalid': ariaInvalid,
  ...rest
}: DateRangePickerProps) {
  const readonly = useReadonly()
  const locked = Boolean(disabled) || readonly
  const size = normalizeSize(sizeProp)
  const [open, setOpen] = useState(false)
  const [draft, setDraft] = useState<DateRangeValue>({})
  const [fromTime, setFromTime] = useState('00:00:00')
  const [toTime, setToTime] = useState('23:59:59')
  const list = presets === true ? defaultPresets() : Array.isArray(presets) ? presets : []
  const fmt = format ?? (showTime ? 'YYYY-MM-DD HH:mm:ss' : 'YYYY-MM-DD')
  const text = formatRange(value ?? {}, fmt)

  const commit = (r: DateRangeValue) => {
    if (locked) return
    onChange?.(normalizeRange(r))
    setOpen(false)
  }

  /** 点日期：无起点或已有完整范围 → 重新起一个范围；只有起点 → 补终点 */
  const pickDay = (day: Date) => {
    if (locked) return
    if (!draft.from || draft.to) {
      setDraft({ from: startOfDay(day), to: undefined })
      return
    }
    const next = normalizeRange({ from: draft.from, to: endOfDay(day) })
    // 终点早于起点：normalizeRange 交换后，起点应是较早日期的零点
    const done = { from: startOfDay(next.from ?? day), to: endOfDay(next.to ?? day) }
    setDraft(done)
    if (!showTime) commit(done)
  }

  return (
    <div className={cn('relative inline-flex w-64 max-w-full', className)} data-slot="date-range-picker">
      <Popover
        open={open}
        onOpenChange={(next) => {
          // 锁定时只拦「打开」，不拦「关闭」：面板打开期间权限翻转为只读，用户仍必须能关掉它（A5）
          if (locked && next) return
          if (next) {
            setDraft(value ?? {})
            setFromTime(timeOf(value?.from, '00:00:00'))
            setToTime(timeOf(value?.to, '23:59:59'))
          }
          setOpen(next)
        }}
      >
        <PopoverTrigger
          {...rest}
          render={
            <button
              type="button"
              data-slot="date-range-trigger"
              data-size={size}
              disabled={locked}
              {...controlAttrs(status, variant)}
              {...(ariaInvalid ? { 'aria-invalid': ariaInvalid } : {})}
              className={cn('flex w-full min-w-0 items-center justify-between gap-1.5 text-left', controlHeight[size], controlText, controlSurface)}
            />
          }
        >
          <span className={cn('min-w-0 flex-1 truncate tabular-nums', text === '' && 'text-[var(--cds-text-muted)]')}>{text === '' ? placeholder : text}</span>
          <CalendarDays className={cn('size-4 shrink-0 text-[var(--cds-text-tertiary)]', allowClear && text !== '' && !locked && 'mr-5')} aria-hidden="true" />
        </PopoverTrigger>
        <PopoverContent align="start" className="w-auto p-3">
          <div className="flex gap-3">
            {list.length > 0 ? (
              <div className="flex w-24 shrink-0 flex-col gap-1 border-r-[length:var(--cds-ring-hairline)] border-r-[var(--cds-border-subtle)] pr-3">
                {list.map((p) => (
                  <Button key={p.label} variant="ghost" size="sm" className="justify-start" onClick={() => {
                      const r = p.range()
                      if (!showTime) return commit(r)
                      // showTime：预设只填草稿，并同步起止时间输入，等点「确定」才提交
                      setDraft(r)
                      setFromTime(timeOf(r.from, '00:00:00'))
                      setToTime(timeOf(r.to, '23:59:59'))
                    }}>
                    {p.label}
                  </Button>
                ))}
              </div>
            ) : null}
            <div className="flex flex-col gap-2">
              <Calendar
                mode="range"
                numberOfMonths={2}
                selected={{ from: draft.from, to: draft.to }}
                onDayClick={(day) => pickDay(day)}
                disabled={toDisabledMatcher(disabledDate)}
              />
              {showTime ? (
                <div className="flex items-center gap-2 text-footnote text-[var(--cds-text-secondary)]">
                  <input
                    type="time"
                    data-cds-bare-input=""
                    step={1}
                    aria-label="开始时间"
                    value={fromTime}
                    onChange={(e) => setFromTime(e.target.value)}
                    className={cn('w-32 tabular-nums', controlHeight.sm, controlText, controlSurface)}
                  />
                  <span>~</span>
                  <input
                    type="time"
                    data-cds-bare-input=""
                    step={1}
                    aria-label="结束时间"
                    value={toTime}
                    onChange={(e) => setToTime(e.target.value)}
                    className={cn('w-32 tabular-nums', controlHeight.sm, controlText, controlSurface)}
                  />
                  <Button
                    variant="primary"
                    size="sm"
                    className="ml-auto"
                    disabled={!draft.from || !draft.to}
                    onClick={() => draft.from && draft.to && commit({ from: withTime(draft.from, fromTime), to: withTime(draft.to, toTime, true) })}
                  >
                    确定
                  </Button>
                </div>
              ) : null}
            </div>
          </div>
        </PopoverContent>
      </Popover>
      {allowClear && text !== '' && !locked ? (
        <button
          type="button"
          data-slot="date-range-clear"
          aria-label="清除"
          onClick={() => onChange?.({})}
          className="absolute right-8 top-1/2 inline-flex size-4 -translate-y-1/2 items-center justify-center rounded-full text-[var(--cds-text-tertiary)] hover:text-foreground"
        >
          <X className="size-3" />
        </button>
      ) : null}
    </div>
  )
}

export { DateRangePicker }
