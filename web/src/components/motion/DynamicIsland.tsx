import type { CSSProperties, ReactNode } from 'react'
import { LayoutGroup, motion, useReducedMotion, type Transition } from 'motion/react'
import { cn } from '@/lib/cn'
import { SPRING_NAV } from '@/lib/motion'

export type DynamicIslandSize = 'compact' | 'expanded' | 'wide'

export interface DynamicIslandProps {
  /** 形态尺寸：compact = 顶栏常态胶囊；expanded = 活跃状态胶囊；wide = 展开详情卡 */
  size?: DynamicIslandSize
  /** 独立 LayoutGroup id，防止与页面内其他 layoutId 互相干扰 */
  layoutGroupId?: string
  className?: string
  style?: CSSProperties
  transition?: Transition
  children: ReactNode
}

/**
 * MIT Cult UI `dynamic-island`-inspired morphing pill/card primitive.
 * Uses `motion/react` compositor-safe layout projection, CDS 4.0 tokens,
 * and respects `prefers-reduced-motion`.
 */
export function DynamicIsland({
  size = 'compact',
  layoutGroupId = 'global-dynamic-island',
  className,
  style,
  transition = SPRING_NAV,
  children,
}: DynamicIslandProps) {
  const reduce = useReducedMotion()

  return (
    <LayoutGroup id={layoutGroupId}>
      <motion.div
        layout={reduce ? false : 'size'}
        data-dynamic-island-size={size}
        transition={reduce ? { duration: 0 } : transition}
        className={cn(
          'relative inline-flex items-center overflow-hidden rounded-full',
          className,
        )}
        style={style}
      >
        {children}
      </motion.div>
    </LayoutGroup>
  )
}

export function DynamicIslandLabel({
  className,
  style,
  children,
}: {
  className?: string
  style?: CSSProperties
  children: ReactNode
}) {
  const reduce = useReducedMotion()
  return (
    <motion.span
      layout={reduce ? false : 'position'}
      className={cn('inline-flex items-center gap-1.5 whitespace-nowrap', className)}
      style={style}
    >
      {children}
    </motion.span>
  )
}
