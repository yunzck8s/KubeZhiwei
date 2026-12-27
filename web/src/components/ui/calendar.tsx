import { useEffect, useRef, type ButtonHTMLAttributes } from 'react'
import { DayPicker, type DayButtonProps, type DayPickerProps } from 'react-day-picker'
import { zhCN } from 'react-day-picker/locale/zh-CN'
import { ChevronLeft, ChevronRight } from 'lucide-react'

import { cn } from '@/lib/cn'

// 日期格与上 / 下月按钮必须带 data-slot：zhiwei-tw.css 的 `button[data-slot]` 基础重置（透明底、无边框、继承字体、无内边距）只认它。
// 没有它，无 preflight 时这些 <button> 会露出浏览器原生的灰底白边（亮暗都有）。DayPicker 默认渲染裸 <button>，所以用 components 替换。
// DayButton 要保留 DayPicker 原有的键盘焦点同步（modifiers.focused → focus()）。
function CalendarDayButton({ day, modifiers, ...buttonProps }: DayButtonProps) {
  void day // day 不是 DOM 属性，只从 buttonProps 里摘掉
  const ref = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    if (modifiers.focused) ref.current?.focus()
  }, [modifiers.focused])
  return <button ref={ref} type="button" data-slot="calendar-day-button" {...buttonProps} />
}
function CalendarNavButton(props: ButtonHTMLAttributes<HTMLButtonElement>) {
  return <button type="button" data-slot="calendar-nav-button" {...props} />
}

/**
 * 日历（shadcn Calendar，基于 react-day-picker v9）。zh-CN 文案，周一为一周起点（与 dayjs zh-cn 一致）。
 * 样式只引用 --cds-* 令牌；选中/范围用 --cds-interact 与 --cds-tint-interact。
 */
function Calendar({ className, classNames, showOutsideDays = true, ...props }: DayPickerProps) {
  return (
    <DayPicker
      data-slot="calendar"
      locale={zhCN}
      weekStartsOn={1}
      showOutsideDays={showOutsideDays}
      className={cn('p-1 text-body', className)}
      classNames={{
        months: 'relative flex flex-wrap gap-4',
        month: 'flex flex-col gap-2',
        month_caption: 'flex h-[var(--cds-h-control--sm)] items-center justify-center',
        caption_label: 'text-body font-semibold',
        nav: 'absolute inset-x-0 top-0 flex h-[var(--cds-h-control--sm)] items-center justify-between',
        button_previous:
          'inline-flex size-[var(--cds-h-control--sm)] items-center justify-center rounded-cds-sm text-[var(--cds-text-secondary)] transition-colors hover:bg-[var(--cds-fill-ghost-hover)] disabled:opacity-[0.48]',
        button_next:
          'inline-flex size-[var(--cds-h-control--sm)] items-center justify-center rounded-cds-sm text-[var(--cds-text-secondary)] transition-colors hover:bg-[var(--cds-fill-ghost-hover)] disabled:opacity-[0.48]',
        month_grid: 'border-collapse',
        weekdays: 'flex',
        weekday: 'w-[var(--cds-h-control)] text-center text-caption font-medium text-[var(--cds-text-muted)]',
        week: 'mt-1 flex',
        day: 'relative size-[var(--cds-h-control)] p-0 text-center text-body tabular-nums',
        day_button:
          'inline-flex size-full items-center justify-center rounded-cds-sm transition-colors hover:bg-[var(--cds-fill-ghost-hover)] aria-selected:hover:bg-transparent',
        today: 'font-semibold text-[var(--cds-interact-text)]',
        outside: 'text-[var(--cds-text-muted)] opacity-60',
        disabled: 'pointer-events-none opacity-[0.38]',
        hidden: 'invisible',
        selected: 'bg-[var(--cds-cta-bg)] text-[var(--cds-cta-text)] rounded-cds-sm',
        range_start: 'rounded-r-none',
        range_end: 'rounded-l-none',
        range_middle: 'rounded-none bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)]',
        ...classNames,
      }}
      components={{
        DayButton: CalendarDayButton,
        PreviousMonthButton: CalendarNavButton,
        NextMonthButton: CalendarNavButton,
        Chevron: ({ orientation }) => (orientation === 'left' ? <ChevronLeft className="size-4" /> : <ChevronRight className="size-4" />),
      }}
      {...props}
    />
  )
}

export { Calendar }
