import type { HTMLAttributes, ReactNode } from 'react'
import { cn } from '@/lib/cn'

export interface BentoGridProps extends HTMLAttributes<HTMLDivElement> {
  children: ReactNode
  className?: string
}

/**
 * Aceternity `bento-grid` adapted to KubeZhiwei CDS 4.0 responsive 12-column grid.
 * Outer tiles use concentric 16px (`rounded-bento`) with 10px (`rounded-[10px]`) inner insets.
 */
export function BentoGrid({ children, className, ...props }: BentoGridProps) {
  return (
    <div
      className={cn('grid grid-cols-1 gap-4 md:grid-cols-12', className)}
      {...props}
    >
      {children}
    </div>
  )
}

export interface BentoTileProps extends HTMLAttributes<HTMLDivElement> {
  children: ReactNode
  /** Column span on desktop (`md` / `xl`). Defaults to 4. */
  colSpan?: 3 | 4 | 6 | 8 | 12
  className?: string
}

const COL_SPAN_CLASSES: Record<NonNullable<BentoTileProps['colSpan']>, string> = {
  3: 'md:col-span-6 xl:col-span-3',
  4: 'md:col-span-6 xl:col-span-4',
  6: 'md:col-span-12 xl:col-span-6',
  8: 'md:col-span-12 xl:col-span-8',
  12: 'md:col-span-12 xl:col-span-12',
}

export function BentoTile({ children, colSpan = 4, className, ...props }: BentoTileProps) {
  return (
    <div className={cn('min-w-0', COL_SPAN_CLASSES[colSpan], className)} {...props}>
      {children}
    </div>
  )
}

/** Concentric inner inset matching `16px outer - 6px gap = 10px inner`. */
export function BentoInset({ children, className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      className={cn('rounded-[10px] bg-[var(--cds-surface-3)] p-3', className)}
      {...props}
    >
      {children}
    </div>
  )
}
