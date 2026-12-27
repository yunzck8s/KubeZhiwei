import type { HTMLAttributes, ReactNode } from 'react'
import { ChevronRight } from 'lucide-react'

import { cn } from '@/lib/cn'

export interface BreadcrumbItemSpec {
  key?: string
  label: ReactNode
  /** 提供则渲染为可点击项；与 react-router 联动时由 render 传入 <Link> */
  render?: (label: ReactNode) => ReactNode
}

/** 替代 antd Breadcrumb（items 数据驱动）；最后一项为当前页（aria-current）。 */
function Breadcrumb({ items, className, ...props }: { items: BreadcrumbItemSpec[] } & HTMLAttributes<HTMLElement>) {
  return (
    <nav data-slot="breadcrumb" aria-label="breadcrumb" className={cn('text-footnote', className)} {...props}>
      <ol className="m-0 flex list-none flex-wrap items-center gap-1 p-0">
        {items.map((it, i) => {
          const last = i === items.length - 1
          return (
            <li key={it.key ?? i} className="inline-flex items-center gap-1">
              <span
                aria-current={last ? 'page' : undefined}
                className={last ? 'font-medium text-foreground' : 'text-[var(--cds-text-tertiary)] transition-colors hover:text-[var(--cds-interact-text)]'}
              >
                {it.render ? it.render(it.label) : it.label}
              </span>
              {last ? null : <ChevronRight className="size-3.5 text-[var(--cds-text-muted)]" aria-hidden="true" />}
            </li>
          )
        })}
      </ol>
    </nav>
  )
}

export { Breadcrumb }
