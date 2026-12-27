import type { CSSProperties, Key, ReactNode } from 'react'

import { cn } from '@/lib/cn'

export interface TimelineItem {
  key?: Key
  /** antd color：圆点颜色（CSS 颜色或变量），默认 --cds-interact */
  color?: string
  /** antd dot：自定义圆点节点，传入后忽略 color */
  dot?: ReactNode
  children: ReactNode
}

export interface TimelineProps {
  items: readonly TimelineItem[]
  className?: string
  style?: CSSProperties
}

/**
 * 替代 antd Timeline（只做 Sla 详情抽屉的「统计摘要」用到的形态：竖向、圆点 + 连接线 + 内容）。
 * 不提供 mode（左右交替）/ pending / reverse / label，出现使用者再加。纯展示，不读 ReadonlyContext。
 */
function Timeline({ items, className, style }: TimelineProps) {
  return (
    <ol data-slot="timeline" className={cn('m-0 list-none p-0', className)} style={style}>
      {items.map((item, i) => {
        const last = i === items.length - 1
        return (
          <li key={item.key ?? i} data-slot="timeline-item" className="flex gap-3">
            <span className="flex w-2.5 shrink-0 flex-col items-center" aria-hidden="true">
              {item.dot ? (
                <span data-slot="timeline-dot" className="mt-0.5 inline-flex">
                  {item.dot}
                </span>
              ) : (
                <span data-slot="timeline-dot" className="mt-1.5 size-2.5 shrink-0 rounded-full" style={{ background: item.color ?? 'var(--cds-interact)' }} />
              )}
              {last ? null : <span data-slot="timeline-line" className="mt-1 w-px flex-1 bg-[var(--cds-border)]" />}
            </span>
            {/* 间距放在内容里而不是 li 上：圆点列随 li 拉伸，连接线才能一直连到下一个圆点 */}
            <div data-slot="timeline-content" className={cn('min-w-0 flex-1', last ? null : 'pb-4')}>
              {item.children}
            </div>
          </li>
        )
      })}
    </ol>
  )
}

export { Timeline }
