import type { ComponentType } from 'react'
import { motion, useReducedMotion, type TargetAndTransition } from 'motion/react'
import {
  Activity,
  BellRing,
  Bot,
  CircleAlert,
  CircleCheck,
  Copy,
  Lock,
  Moon,
  PanelLeft,
  Pause,
  Play,
  RefreshCw,
  SendHorizontal,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Sun,
  Terminal,
  Trash2,
  TriangleAlert,
  type LucideProps,
} from 'lucide-react'
import { cn } from '@/lib/cn'
import { SPRING_TACTILE } from '@/lib/motion'

export interface AnimatedIconProps extends LucideProps {
  /** Actively animate (e.g. spinning refresh, live pulse, playing state). */
  active?: boolean
  wrapperClassName?: string
}

interface IconMotionPreset {
  hover: TargetAndTransition
  tap: TargetAndTransition
  active?: TargetAndTransition
}

function createAnimatedIcon(
  Icon: ComponentType<LucideProps>,
  displayName: string,
  preset: IconMotionPreset,
) {
  function AnimatedIcon({ active = false, wrapperClassName, className, ...props }: AnimatedIconProps) {
    const reduce = useReducedMotion()
    return (
      <motion.span
        aria-hidden={props['aria-label'] ? undefined : true}
        className={cn('inline-flex shrink-0 items-center justify-center', wrapperClassName)}
        whileHover={reduce ? undefined : preset.hover}
        whileTap={reduce ? undefined : preset.tap}
        animate={active && !reduce ? preset.active : undefined}
        transition={SPRING_TACTILE}
      >
        <Icon className={className} {...props} />
      </motion.span>
    )
  }
  AnimatedIcon.displayName = displayName
  return AnimatedIcon
}

export const AnimatedRefreshCw = createAnimatedIcon(RefreshCw, 'AnimatedRefreshCw', {
  hover: { rotate: 45 },
  tap: { scale: 0.9, rotate: 90 },
  active: { rotate: 360, transition: { repeat: Infinity, duration: 0.9, ease: 'linear' } },
})

export const AnimatedCopy = createAnimatedIcon(Copy, 'AnimatedCopy', {
  hover: { scale: 1.08, y: -0.5 },
  tap: { scale: 0.92 },
})

export const AnimatedBellRing = createAnimatedIcon(BellRing, 'AnimatedBellRing', {
  hover: { rotate: [-8, 8, -4, 0], transition: { duration: 0.42 } },
  tap: { scale: 0.92 },
  active: { rotate: [-10, 10, -6, 6, 0], transition: { duration: 0.7, repeat: Infinity, repeatDelay: 1.6 } },
})

export const AnimatedSun = createAnimatedIcon(Sun, 'AnimatedSun', {
  hover: { rotate: 24, scale: 1.06 },
  tap: { scale: 0.9, rotate: 45 },
})

export const AnimatedMoon = createAnimatedIcon(Moon, 'AnimatedMoon', {
  hover: { rotate: -14, scale: 1.05 },
  tap: { scale: 0.9, rotate: -24 },
})

export const AnimatedPanelLeft = createAnimatedIcon(PanelLeft, 'AnimatedPanelLeft', {
  hover: { x: -1.5 },
  tap: { scale: 0.92 },
})

export const AnimatedLock = createAnimatedIcon(Lock, 'AnimatedLock', {
  hover: { y: -1, scale: 1.04 },
  tap: { scale: 0.92 },
})

export const AnimatedPlay = createAnimatedIcon(Play, 'AnimatedPlay', {
  hover: { x: 1, scale: 1.08 },
  tap: { scale: 0.9 },
})

export const AnimatedPause = createAnimatedIcon(Pause, 'AnimatedPause', {
  hover: { scale: 1.06 },
  tap: { scale: 0.9 },
})

export const AnimatedSendHorizontal = createAnimatedIcon(SendHorizontal, 'AnimatedSendHorizontal', {
  hover: { x: 2, y: -0.5 },
  tap: { x: 4, scale: 0.92 },
})

export const AnimatedSparkles = createAnimatedIcon(Sparkles, 'AnimatedSparkles', {
  hover: { rotate: 12, scale: 1.1 },
  tap: { scale: 0.92 },
  active: { scale: [1, 1.12, 1], transition: { duration: 1.2, repeat: Infinity } },
})

export const AnimatedBot = createAnimatedIcon(Bot, 'AnimatedBot', {
  hover: { y: -1.5, scale: 1.06 },
  tap: { scale: 0.92 },
})

export const AnimatedSlidersHorizontal = createAnimatedIcon(SlidersHorizontal, 'AnimatedSlidersHorizontal', {
  hover: { scale: 1.06 },
  tap: { scale: 0.92 },
})

export const AnimatedShieldCheck = createAnimatedIcon(ShieldCheck, 'AnimatedShieldCheck', {
  hover: { scale: 1.08 },
  tap: { scale: 0.92 },
})

export const AnimatedTrash2 = createAnimatedIcon(Trash2, 'AnimatedTrash2', {
  hover: { rotate: [-4, 4, 0], y: -0.5 },
  tap: { scale: 0.9 },
})

export const AnimatedTerminal = createAnimatedIcon(Terminal, 'AnimatedTerminal', {
  hover: { scale: 1.06 },
  tap: { scale: 0.92 },
})

export const AnimatedActivity = createAnimatedIcon(Activity, 'AnimatedActivity', {
  hover: { scale: 1.08 },
  tap: { scale: 0.92 },
  active: { opacity: [1, 0.55, 1], transition: { duration: 1.1, repeat: Infinity } },
})

export const AnimatedCircleAlert = createAnimatedIcon(CircleAlert, 'AnimatedCircleAlert', {
  hover: { scale: 1.08 },
  tap: { scale: 0.92 },
})

export const AnimatedTriangleAlert = createAnimatedIcon(TriangleAlert, 'AnimatedTriangleAlert', {
  hover: { y: -1, scale: 1.06 },
  tap: { scale: 0.92 },
})

export const AnimatedCircleCheck = createAnimatedIcon(CircleCheck, 'AnimatedCircleCheck', {
  hover: { scale: 1.08 },
  tap: { scale: 0.92 },
})

/**
 * Verified Animate UI / CDS 4.0 whitelist of 20 interactive ops trigger icons.
 * NOTE: `nav.tsx` MUST stay on static `lucide-react` imports (Gate N6).
 */
export const ANIMATED_ICON_WHITELIST = [
  'refresh-cw',
  'copy',
  'bell-ring',
  'sun',
  'moon',
  'panel-left',
  'lock',
  'play',
  'pause',
  'send-horizontal',
  'sparkles',
  'bot',
  'sliders-horizontal',
  'shield-check',
  'trash-2',
  'terminal',
  'activity',
  'circle-alert',
  'triangle-alert',
  'circle-check',
] as const
