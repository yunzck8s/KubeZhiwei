// 动效语言 —— Open Claude UI / Claude Design System (CDS 2.0) 物理动效引擎。
// 遵循二阶阻尼谐振子物理预设（ClaudeMotionPresets）与 7 条 REA v6.5.0 贝塞尔曲线。
// 红线：动画只走 transform/opacity；流式期间不挂 initial 动画。
import type { Transition, Variants } from 'motion/react'

// CDS Swift 灵动微交互曲线 (cubic-bezier(0.16, 1, 0.3, 1))
export const EASE: [number, number, number, number] = [0.16, 1, 0.3, 1]

// CDS Enter 入场曲线 (cubic-bezier(0.22, 1, 0.36, 1))
export const EASE_ENTER: [number, number, number, number] = [0.22, 1, 0.36, 1]

// CDS Overshoot 胶囊微弹曲线 (cubic-bezier(0.34, 1.3, 0.64, 1))
export const EASE_OVERSHOOT: [number, number, number, number] = [0.34, 1.3, 0.64, 1]

// Apple WWDC / Emil Kowalski 曲线（与 tokens.css --ease-* 同步；全站 UI 禁用 ease-in）
export const EASE_OUT_APPLE: [number, number, number, number] = [0.23, 1, 0.32, 1]
export const EASE_IN_OUT_APPLE: [number, number, number, number] = [0.77, 0, 0.175, 1]
export const EASE_DRAWER: [number, number, number, number] = [0.32, 0.72, 0, 1]

// 节奏档位（秒；motion 库单位）。对应 CSS token --cds-dur-*
export const DUR = {
  instant: 0.1, // 90-120ms 瞬启（命令面板、高频微切换）
  fast: 0.16, // hover、状态点变色、微反馈
  medium: 0.28, // 消息入场、卡片展开、确认条升降
  slow: 0.38, // 页面级/面板级进出场
} as const

// ===== CDS 生产级四套二阶阻尼弹簧预设 (Spring Presets) =====

/** 预设 1: 按钮点击、Pill 切换、Tab 移动 (超调 +8.8%, 0.22s 极速收敛) */
export const SPRING_BOUNCY: Transition = {
  type: 'spring',
  stiffness: 600,
  damping: 30,
  mass: 1.0,
}

/** 预设 2: 气泡上浮、卡片展开、Popover 唤起 (超调 +1.8%, 0.35s 沉稳着陆) */
export const SPRING_SNAPPY: Transition = {
  type: 'spring',
  stiffness: 320,
  damping: 28,
  mass: 1.0,
}

/** 预设 3: 轻快情绪微反馈、徽标入场 (超调 +19.4%, 0.58s 收敛) */
export const SPRING_GENTLE: Transition = {
  type: 'spring',
  stiffness: 380,
  damping: 18,
  mass: 1.0,
}

/** 预设 4: 抽屉/侧栏吸附、面板分割拖拽 (过阻尼 0% 超调, 0.14s 磁吸咬合) */
export const SPRING_HEAVY_SNAP: Transition = {
  type: 'spring',
  stiffness: 1200,
  damping: 80,
  mass: 0.1,
}

/** 预设 5: 柔和液态过渡 —— 思考强度滑块、玻璃浮层、侧栏选中态（近临界阻尼，无明显回弹） */
export const SPRING_SOFT: Transition = {
  type: 'spring',
  stiffness: 210,
  damping: 28,
  mass: 1.0,
}

/** 预设 6: 柔和微反馈 —— 胶囊按压、标签滚动（轻微 2% 过冲，0.4s 收敛） */
export const SPRING_SOFT_PRESS: Transition = {
  type: 'spring',
  stiffness: 300,
  damping: 26,
  mass: 0.9,
}

/** 预设 7: 临界阻尼瞬启 —— 命令面板等 90-120ms 极速微缩入场 */
export const SPRING_INSTANT_PALETTE: Transition = {
  type: 'spring',
  visualDuration: 0.11,
  bounce: 0,
}

/** 预设 8: 临界阻尼空间过渡 —— 胶囊滑块 / 折叠展开 / 中速可打断切换 */
export const SPRING_CRITICAL: Transition = {
  type: 'spring',
  visualDuration: 0.2,
  bounce: 0,
}

/** CDS 4.0 · Apple WWDC 预设 9: 高频微触觉（按钮、开关、胶囊标签） */
export const SPRING_TACTILE: Transition = {
  type: 'spring',
  visualDuration: 0.18,
  bounce: 0.18,
}

/** CDS 4.0 · Apple WWDC 预设 10: 导航 / 页签 / 中频切换 */
export const SPRING_NAV: Transition = {
  type: 'spring',
  visualDuration: 0.24,
  bounce: 0.12,
}

/** CDS 4.0 · Apple WWDC 预设 11: 面板 / 抽屉 / 舞台过渡（零回弹临界阻尼） */
export const SPRING_PANEL: Transition = {
  type: 'spring',
  visualDuration: 0.3,
  bounce: 0,
}

/** Apple 指数动量预测（UIScrollView decelerationRate: normal = 0.998）。 */
export function projectMomentum(velocityPxPerSec: number, decelerationRate = 0.998): number {
  return (velocityPxPerSec / 1000) * decelerationRate / (1 - decelerationRate)
}

/** Apple 橡皮筋阻尼函数（越界拖拽渐进衰减）。 */
export function rubberband(overshoot: number, dimension: number, constant = 0.55): number {
  if (dimension <= 0) return 0
  return (overshoot * dimension * constant) / (dimension + constant * Math.abs(overshoot))
}

/** 退场时长缩短约 20%，确保浮层与面板收起利落无残留拖尾 */
export function fasterExit(duration: number): number {
  return duration <= 0 ? 0 : Math.round(duration * 800) / 1000
}

export const transition = (duration: number = DUR.medium): Transition => ({ duration, ease: EASE_ENTER })

// rise：消息/卡片/列表项的通用入场（8px 上移 + 淡入，采用 SPRING_SNAPPY 物理阻尼）
export const rise: Variants = {
  hidden: { opacity: 0, y: 8 },
  show: { opacity: 1, y: 0, transition: SPRING_SNAPPY },
}

// fade：会话切换等交叉淡入（fast 档）
export const fade: Variants = {
  hidden: { opacity: 0 },
  show: { opacity: 1, transition: { duration: DUR.fast, ease: EASE } },
}

// slideRight：右侧工作区面板入场（从右 28px 滑入）
export const slideRight: Variants = {
  hidden: { opacity: 0, x: 28 },
  show: { opacity: 1, x: 0, transition: SPRING_SNAPPY },
}

// slideUp：底部确认条/浮动胶囊的上升入场
export const slideUp: Variants = {
  hidden: { opacity: 0, y: 12, scale: 0.97 },
  show: { opacity: 1, y: 0, scale: 1, transition: SPRING_SNAPPY },
}

// scaleIn：空态标识等仪式性入场
export const scaleIn: Variants = {
  hidden: { opacity: 0, scale: 0.92 },
  show: { opacity: 1, scale: 1, transition: SPRING_SNAPPY },
}

// 错峰入场容器：子项按序延迟浮现（建议问题卡、KPI 卡等）
export const staggerParent = (stagger = 0.05): Variants => ({
  hidden: {},
  show: { transition: { staggerChildren: stagger } },
})
