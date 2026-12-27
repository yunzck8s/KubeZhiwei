import type { CSSProperties, HTMLAttributes, ReactNode } from 'react'
import { cva, type VariantProps } from 'class-variance-authority'
import { X } from 'lucide-react'

import { cn } from '@/lib/cn'

/**
 * 替代 antd Tag / Badge（DESIGN.md mapping §5）。颜色全部来自 5 级语义 tint 与 --cds-interact-text；
 * 无边框是本项目默认（bordered={false}）。antd Tag color: success/warning/error/processing/default → tone。
 */
// eslint-disable-next-line react-refresh/only-export-components
export const badgeVariants = cva(
  'inline-flex max-w-full shrink-0 items-center gap-1 whitespace-nowrap font-medium [&_svg]:shrink-0',
  {
    variants: {
      tone: {
        // .cds-subcard 的底色也是 surface-3，灰标签放进去会和卡片融成一片（WL-D 审查 Y1），子卡里改用高一档的 surface-4
        neutral: 'bg-[var(--cds-surface-3)] [.cds-subcard_&]:bg-[var(--cds-surface-4)] text-[var(--cds-text-secondary)]',
        interact: 'bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)]',
        success: 'bg-[var(--cds-tint-success)] text-[var(--cds-success)]',
        info: 'bg-[var(--cds-tint-info)] text-[var(--cds-info)]',
        warning: 'bg-[var(--cds-tint-warning)] text-[var(--cds-warning)]',
        high: 'bg-[var(--cds-tint-high)] text-[var(--cds-high)]',
        error: 'bg-[var(--cds-tint-error)] text-[var(--cds-error)]',
      },
      size: {
        sm: 'h-[var(--cds-h-control-nested)] rounded-cds-xs px-1.5 text-caption',
        md: 'h-[var(--cds-h-control--xs)] rounded-cds-sm px-2 text-footnote',
      },
    },
    defaultVariants: { tone: 'neutral', size: 'md' },
  },
)

/** antd Tag `color` 预设到 tone 的映射（迁移页面时直接查表） */
// eslint-disable-next-line react-refresh/only-export-components
export const TAG_COLOR_TO_TONE = {
  default: 'neutral',
  processing: 'info',
  success: 'success',
  warning: 'warning',
  error: 'error',
} as const

export interface BadgeProps extends Omit<HTMLAttributes<HTMLSpanElement>, 'color'>, VariantProps<typeof badgeVariants> {
  icon?: ReactNode
  /** 传入后显示关闭按钮（antd closable + onClose） */
  onClose?: () => void
  /** 关闭按钮的读屏名称，默认「移除」。同一处有多个标签时传「移除 <名称>」，读屏才分得清是哪一个 */
  closeLabel?: string
  /** 配合 onClick 的选中态，输出 aria-pressed */
  pressed?: boolean
}

function Badge({ className, tone, size, icon, onClose, closeLabel = '移除', pressed, onClick, onKeyDown, children, ...props }: BadgeProps) {
  // 可点击标签（antd Tag onClick）：必须可聚焦、可用 Enter / Space 触发，并可表达选中态（aria-pressed）
  const interactive = typeof onClick === 'function'
  return (
    <span
      data-tone={tone ?? 'neutral'}
      role={interactive ? 'button' : undefined}
      tabIndex={interactive ? 0 : undefined}
      aria-pressed={interactive && pressed !== undefined ? pressed : undefined}
      onClick={onClick}
      onKeyDown={(e) => {
        onKeyDown?.(e)
        // 只响应标签自身的按键：内部关闭钮等子元素的 Enter / Space 交给它们自己（S13）
        if (interactive && e.target === e.currentTarget && !e.defaultPrevented && (e.key === 'Enter' || e.key === ' ')) {
          e.preventDefault()
          e.currentTarget.click()
        }
      }}
      className={cn(badgeVariants({ tone, size }), interactive && 'cursor-pointer transition-opacity hover:opacity-80', className)}
      {...props}
      // 写在 {...props} 之后：SimpleTooltip / DropdownMenuTrigger 的 render={<Badge />} 会把 data-slot 写成 tooltip-trigger 传进来，
      // 盖掉 badge 后 DataTable 的 CELL_BADGE_FIT（[data-slot=badge]）失效，行高多 3px（WL-W 交接 §4.2）
      data-slot="badge"
    >
      {icon}
      {children}
      {onClose ? (
        <button
          type="button"
          aria-label={closeLabel}
          data-slot="badge-close"
          onClick={onClose}
          className="inline-flex size-[1em] items-center justify-center rounded-cds-xs opacity-70 transition-opacity hover:opacity-100"
        >
          <X className="size-[1em]" />
        </button>
      ) : null}
    </span>
  )
}

export interface CountBadgeProps {
  /** 数字角标 */
  count?: number
  /** 超过后显示 `${overflowCount}+`，默认 99 */
  overflowCount?: number
  /** 仅显示红点 */
  dot?: boolean
  showZero?: boolean
  tone?: 'error' | 'warning' | 'success' | 'info' | 'interact'
  /** antd size：default 为 `--cds-h-control-nested` 高，small 为 16px（顶栏页签角标） */
  size?: 'default' | 'small'
  /**
   * antd color：自定义底色（CSS 颜色或变量），覆盖 tone。传了 color 时数字仍用恒定白字 `--cds-on-dark`（#F8FAFC），
   * 对比度由调用方负责 ≥ 4.5:1。不传 color 时：亮色数字用 `--cds-on-dark`，暗色换成 `--cds-surface-0`（#090B10）：
   * 暗色 tone 底色（error #f87171 等）压白字只有约 2.65:1，压 surface-0 约 7.07:1（P0c 审查建议 7；不改任何色值）。
   */
  color?: string
  /** antd title：角标自己的悬停提示（页签外层 span 上的 title 仍可用） */
  title?: string
  /** antd offset：[x, y]，相对默认右上角的像素偏移（x 向右为正，y 向下为正）。只在带 children 时生效 */
  offset?: readonly [number, number]
  /** 有 children 时角标定位到右上角；无 children 时行内渲染 */
  children?: ReactNode
  className?: string
}

const COUNT_TONE: Record<NonNullable<CountBadgeProps['tone']>, string> = {
  error: 'bg-[var(--cds-error)]',
  warning: 'bg-[var(--cds-warning)]',
  success: 'bg-[var(--cds-success)]',
  info: 'bg-[var(--cds-info)]',
  interact: 'bg-[var(--cds-interact)]',
}

/** 替代 antd Badge 的 count / dot 用法 */
function CountBadge({ count = 0, overflowCount = 99, dot, showZero, tone = 'error', size = 'default', color, title, offset, children, className }: CountBadgeProps) {
  const hidden = !dot && count === 0 && !showZero
  const label = count > overflowCount ? `${overflowCount}+` : String(count)
  // 默认右上角 = right:0 + translate(50%, -50%)；offset 在此基础上叠加像素偏移（内联 translate 覆盖类里的 translate）
  const style: CSSProperties = {
    ...(color ? { background: color } : null),
    ...(children && offset ? { translate: `calc(50% + ${offset[0]}px) calc(-50% + ${offset[1]}px)` } : null),
  }
  // small：固定 16px（令牌阶梯里没有这一档，N7 禁止 h-4 这类固定刻度，所以走内联）。只给数字分支；红点恒为 6px，不随 size 变（与 antd 一致，审查 B-5）
  const numberStyle: CSSProperties = size === 'small' ? { height: 16, minWidth: 16, ...style } : style
  const mark = hidden ? null : dot ? (
    <span
      data-slot="count-badge"
      // 带 title 的红点要让读屏读到，否则 title 与 aria-hidden 并存等于没有（审查 B-6）
      {...(title ? { role: 'img', 'aria-label': title } : { 'aria-hidden': true })}
      title={title}
      style={style}
      className={cn('size-1.5 rounded-full', COUNT_TONE[tone], children ? 'absolute right-0 top-0 translate-x-1/2 -translate-y-1/2' : 'inline-block')}
    />
  ) : (
    <span
      data-slot="count-badge"
      title={title}
      style={numberStyle}
      className={cn(
        'inline-flex items-center justify-center rounded-full px-1 text-caption font-medium tabular-nums text-[var(--cds-on-dark)]',
        !color && 'dark:text-[var(--cds-surface-0)]',
        size === 'small' ? null : 'h-[var(--cds-h-control-nested)] min-w-[var(--cds-h-control-nested)]',
        COUNT_TONE[tone],
        children ? 'absolute right-0 top-0 translate-x-1/2 -translate-y-1/2' : '',
      )}
    >
      {label}
    </span>
  )
  if (!children) return mark
  return (
    <span className={cn('relative inline-flex', className)}>
      {children}
      {mark}
    </span>
  )
}

export { Badge, CountBadge }
