import type { CSSProperties } from 'react'

export const PLATFORM_NAME = '知微 KubeZhiwei'

/** 六边形外框：代表集群 */
const FRAME_PATH = 'M32 5 55.4 18.5v27L32 59 8.6 45.5v-27Z'

type BrandLogoProps = {
  height?: number
  className?: string
  style?: CSSProperties
}

/**
 * 知微静态标志：六边形内的一点与一圈涟漪，取“见微知著”之意。
 * 着色读取 var(--cds-interact)，随当前交互主题色与深浅模式切换。
 */
export function BrandLogo({ height = 20, className, style }: BrandLogoProps) {
  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      viewBox="0 0 64 64"
      width={height}
      height={height}
      fill="none"
      stroke="currentColor"
      role="img"
      aria-label="KubeZhiwei"
      focusable="false"
      className={className}
      style={{
        display: 'block',
        flexShrink: 0,
        color: 'var(--cds-interact)',
        transition: 'color var(--cds-dur-snap) var(--cds-ease-swift)',
        ...style,
      }}
    >
      <path d={FRAME_PATH} strokeWidth={5.5} strokeLinejoin="round" />
      <circle cx={32} cy={32} r={11.5} strokeWidth={4} />
      <circle cx={32} cy={32} r={4.5} fill="currentColor" stroke="none" />
    </svg>
  )
}

export type BrandAnimatedLogoVariant = 'hero' | 'loader'

type BrandAnimatedLogoProps = {
  variant?: BrandAnimatedLogoVariant
  height?: number
  /** 可选覆盖中心圆点与脉冲环颜色（如登录页双色点缀 var(--cds-clay)），默认继承 currentColor */
  orbColor?: string
  /** 可选覆盖无障碍朗读标签（hero 态默认 '知微智能诊断'） */
  ariaLabel?: string
  className?: string
  style?: CSSProperties
}

/**
 * 知微动态标志（只驱动 transform 与 opacity）：
 * - hero（AI 空态主视觉）：光晕舞台 + 中心圆点悬浮脉冲环 + 外框流光；
 * - loader（对话流式输出加载器）：紧凑节拍。
 */
export function BrandAnimatedLogo({
  variant = 'hero',
  height,
  orbColor,
  ariaLabel,
  className,
  style,
}: BrandAnimatedLogoProps) {
  const size = height ?? (variant === 'hero' ? 48 : 16)
  const isHero = variant === 'hero'
  const resolvedOrbColor = orbColor ?? 'currentColor'
  const stage = isHero ? 'brand-hero' : 'brand-loader'

  return (
    <span
      className={['brand-motion-root', `${stage}-stage`, className ?? ''].filter(Boolean).join(' ')}
      role={isHero ? 'img' : undefined}
      aria-label={isHero ? (ariaLabel ?? '知微智能诊断') : undefined}
      aria-hidden={isHero ? undefined : true}
      style={{ color: 'var(--cds-interact)', ...style }}
    >
      {isHero && <span className="brand-hero-aura" aria-hidden="true" />}
      <svg
        xmlns="http://www.w3.org/2000/svg"
        viewBox="0 0 64 64"
        width={size}
        height={size}
        fill="none"
        aria-hidden="true"
        focusable="false"
        style={{
          position: 'relative',
          display: 'block',
          flexShrink: 0,
          overflow: 'visible',
          transition: 'color var(--cds-dur-snap) var(--cds-ease-swift)',
        }}
      >
        <g className={`${stage}-letter`}>
          <path d={FRAME_PATH} stroke="currentColor" strokeWidth={5.5} strokeLinejoin="round" />
          <path
            d={FRAME_PATH}
            className={`${stage}-gleam`}
            stroke="var(--brand-gleam)"
            strokeWidth={5.5}
            strokeLinejoin="round"
          />
        </g>
        <circle cx={32} cy={32} r={11.5} stroke={resolvedOrbColor} strokeWidth={3} opacity={0.45} />
        <circle
          cx={32}
          cy={32}
          r={11.5}
          stroke={resolvedOrbColor}
          strokeWidth={4}
          className={`${stage}-orb-ring`}
        />
        <g className={`${stage}-orb`} style={{ color: resolvedOrbColor }}>
          <circle cx={32} cy={32} r={5} fill="currentColor" />
          <circle cx={32} cy={32} r={5} className={`${stage}-orb-gleam`} fill="var(--brand-gleam)" />
        </g>
      </svg>
    </span>
  )
}
