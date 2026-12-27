import type { HTMLAttributes } from 'react'

import { cn } from '@/lib/cn'

/**
 * 骨架块。与 <SkeletonSweep>（cds/StatusIndicators）同源的 105° 倾斜流光（.cds-skeleton-shimmer，仅动合成器 transform），
 * 响应 prefers-reduced-motion 与 [data-motion="calm"]。表格骨架见 data-table.tsx（表头常驻，仅 tbody 渲染骨架行）。
 */
function Skeleton({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      data-slot="skeleton"
      aria-hidden="true"
      className={cn('cds-skeleton-shimmer rounded-cds-sm', className)}
      {...props}
    />
  )
}

export { Skeleton }
