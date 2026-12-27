// 通用数字滚动原语 (RollingNumber) —— CDS 3.1
// 严格遵循：仅操作合成器属性 transform、tabular-nums 锁宽、遵循 prefers-reduced-motion。
// 纪律：仅用于总览或摘要页的汇总 KPI 大数，严禁放入密集数据表格单元格。
import type { CSSProperties } from 'react'
import { motion, useReducedMotion } from 'motion/react'
import { SPRING_SNAPPY } from '../../lib/motion'

const DIGITS = ['0', '1', '2', '3', '4', '5', '6', '7', '8', '9'] as const

function RollingDigit({ digit }: { digit: number }) {
  return (
    <span
      aria-hidden="true"
      style={{
        display: 'inline-block',
        height: '1.2em',
        lineHeight: '1.2em',
        overflow: 'hidden',
        verticalAlign: 'top',
      }}
    >
      <motion.span
        initial={false}
        animate={{ y: `${-digit * 10}%` }}
        transition={SPRING_SNAPPY}
        style={{
          display: 'inline-flex',
          flexDirection: 'column',
          willChange: 'transform',
        }}
      >
        {DIGITS.map((d) => (
          <span
            key={d}
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'center',
              height: '1.2em',
              lineHeight: '1.2em',
            }}
          >
            {d}
          </span>
        ))}
      </motion.span>
    </span>
  )
}

export interface RollingNumberProps {
  value: number
  /** 可选格式化函数（用于千分位等汇总大数展示，非数字字符静止渲染） */
  format?: (value: number) => string
  className?: string
  style?: CSSProperties
}

export function RollingNumber({ value, format, className, style }: RollingNumberProps) {
  const reducedMotion = Boolean(useReducedMotion())
  const normalized = Number.isFinite(value) ? value : 0
  const text = format ? format(normalized) : String(Math.max(0, Math.round(normalized)))
  const cls = ['tabular-nums', className ?? ''].filter(Boolean).join(' ')

  if (reducedMotion) {
    return (
      <span className={cls} style={style}>
        {text}
      </span>
    )
  }

  const chars = text.split('')

  return (
    <span
      className={cls}
      aria-label={text}
      style={{
        display: 'inline-flex',
        alignItems: 'center',
        height: '1.2em',
        lineHeight: 1.2,
        verticalAlign: 'middle',
        ...style,
      }}
    >
      {chars.map((ch, idx) => {
        const place = chars.length - 1 - idx
        if (/^\d$/.test(ch)) {
          return <RollingDigit key={`p-${place}`} digit={Number(ch)} />
        }
        return (
          <span
            key={`s-${place}-${ch}`}
            aria-hidden="true"
            style={{
              display: 'inline-block',
              height: '1.2em',
              lineHeight: '1.2em',
            }}
          >
            {ch}
          </span>
        )
      })}
    </span>
  )
}
