// AI 诊断物理微动效原语 (AiMotionPrimitives) · CDS 4.0
// 严格遵循：仅动画合成器属性 (transform / opacity)、流式节点零 initial 入场动画、tabular-nums 锁宽。
// 旧 ComposerBorderTrail 已由 Libraries.dev <BorderBeam size="line" /> 替代。
import type { CSSProperties, ReactNode } from 'react'
import { RollingNumber as CdsRollingNumber } from '../cds/RollingNumber'
import type { RollingNumberProps } from '../cds/RollingNumber'

export type { RollingNumberProps }

export function RollingNumber(props: RollingNumberProps) {
  return <CdsRollingNumber {...props} />
}

export function ShimmerText({
  active,
  children,
  className,
  style,
}: {
  active: boolean
  children: ReactNode
  className?: string
  style?: CSSProperties
}) {
  const cls = [active ? 'cds-ai-shimmer' : '', className ?? ''].filter(Boolean).join(' ') || undefined
  return (
    <span className={cls} style={style}>
      {children}
    </span>
  )
}
