// 总览页首屏错峰容器与分区标题/图例原子组件
import type { ReactNode } from 'react'
import { motion, useReducedMotion } from 'motion/react'
import { EASE_ENTER } from '../../lib/motion'

/**
 * 首屏轻错峰入场容器：25ms 步长（总级联 <= 150ms），仅在首次挂载时播放，
 * 由父级锁定 active 标志确保 30s/60s/5m 后台轮询或手动刷新绝不重播。
 */
export function OverviewStagger({
  index,
  active,
  children,
}: {
  index: number
  active: boolean
  children: ReactNode
}) {
  const reduced = Boolean(useReducedMotion())
  const delay = Math.min(Math.max(0, index), 5) * 0.025
  const play = active && !reduced

  return (
    <motion.div
      initial={play ? { opacity: 0, y: 6 } : false}
      animate={{ opacity: 1, y: 0 }}
      transition={{ duration: 0.16, delay: play ? delay : 0, ease: EASE_ENTER }}
    >
      {children}
    </motion.div>
  )
}

/** 分区标题：轻量分组标签 + 延伸到行尾的 1px 发丝线 */
export function SectionHeader({ children }: { children: ReactNode }) {
  return (
    <div className="mb-3 mt-1 flex items-center gap-3">
      <span className="whitespace-nowrap text-footnote font-medium tracking-[0.04em] text-[var(--cds-text-tertiary)]">
        {children}
      </span>
      <span aria-hidden="true" className="h-px flex-1 bg-[var(--cds-border)]" />
    </div>
  )
}

/** 趋势图图例项：实线/虚线短样条 + 文字（虚线用于「最高节点」序列） */
export function LegendItem({ color, dashed, text }: { color: string; dashed?: boolean; text: string }) {
  return (
    <span className="inline-flex items-center gap-1.5">
      <span
        aria-hidden="true"
        style={{
          borderTop: dashed ? `2px dashed ${color}` : `3px solid ${color}`,
        }}
        className="h-0 w-3.5 rounded-[2px]"
      />
      {text}
    </span>
  )
}
