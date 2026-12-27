import { cloneElement, isValidElement, useId, type ReactElement, type ReactNode } from 'react'

import { cn } from '@/lib/cn'

type Labelled = { 'aria-label'?: string; 'aria-labelledby'?: string; role?: string }

/**
 * 表单字段：次要色标签在上，控件在下。用 div 而非 label：行内常含开关、标签移除钮等可点控件，label 会把点击转发给它们。
 * 可访问名称：标签 span 带 id，唯一子控件注入 aria-labelledby（子元素是原生 div 时当作控件组：role="group"）；子控件自带 aria-label / aria-labelledby 时不覆盖。
 * shortcut: 组内的多个控件只有组名，各自靠 placeholder 区分；需要逐个命名时给它们自己的 aria-label。
 */
export function FieldRow({ label, children, className }: { label: ReactNode; children: ReactNode; className?: string }) {
  const labelId = useId()
  const only = isValidElement(children) ? (children as ReactElement<Labelled>) : null
  const named = only !== null && (only.props['aria-label'] !== undefined || only.props['aria-labelledby'] !== undefined)
  return (
    <div className={cn('flex min-w-0 flex-col gap-1', className)}>
      <span id={labelId} className="text-footnote text-ink-secondary">
        {label}
      </span>
      {only && !named ? cloneElement(only, typeof only.type === 'string' ? { role: 'group', 'aria-labelledby': labelId } : { 'aria-labelledby': labelId }) : children}
    </div>
  )
}

/** 两列等宽网格 */
export function TwoCol({ children }: { children: ReactNode }) {
  return <div className="grid grid-cols-2 gap-2.5">{children}</div>
}
