// 思考强度 Codex 弹出式物理滑块切换器 (EffortQuickSwitcher)
// - 五层物理动效：二阶阻尼弹簧滑块 + 速度耦合挤压拉伸、轨道动量反冲、棘轮刻度涟漪与方向滚轮、光柱内流体动量/反射冲击波/极高闪电、触发胶囊微震
// - 业界通用 Brain 思考图标 + 极高档单图标原地切换 Zap 电弧与等宽胶囊防抖动 + @base-ui/react/popover + @base-ui/react/slider (thumbAlignment="edge")
import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import type { CSSProperties } from 'react'
import { Popover } from '@base-ui/react/popover'
import { Slider } from '@base-ui/react/slider'
import { Brain, ChevronRight, Zap } from 'lucide-react'
import {
  AnimatePresence,
  motion,
  useMotionValue,
  useReducedMotion,
  useSpring,
  useTransform,
  useVelocity,
} from 'motion/react'
import type { AiProvider, Effort } from '../../api/ai'
import { EFFORT_DESC, EFFORT_LABEL, EFFORT_TONE, sortEfforts } from '../../lib/effortLevels'
import { computeSwitchPhysics } from '../../lib/effortParticles'
import { SPRING_SOFT, SPRING_SOFT_PRESS } from '../../lib/motion'
import { Tooltip, TooltipContent, TooltipTrigger } from '../ui/tooltip'
import { EffortParticleCanvas } from './EffortParticleCanvas'
import { ModelSwitcherPopover } from './ModelSwitcherPopover'
import { ProviderLogo } from './ProviderLogo'

const THUMB_SIZE = 18
const DEFAULT_TRACK_WIDTH = 204

// 柔和液态滑块：近临界阻尼，滑块像在液体中滑行，落位不回弹
const EFFORT_SPRING = {
  stiffness: 190,
  damping: 26,
  mass: 1,
} as const

// 轨道反冲仅保留极轻微的"呼吸"位移
const RECOIL_SPRING = {
  stiffness: 240,
  damping: 24,
  mass: 0.9,
} as const

const TITLE_ROLL_VARIANTS = {
  enter: (dir: number) => ({
    y: dir === 0 ? 0 : dir > 0 ? 8 : -8,
    opacity: 0,
  }),
  center: {
    y: 0,
    opacity: 1,
  },
  exit: (dir: number) => ({
    y: dir === 0 ? 0 : dir > 0 ? -8 : 8,
    opacity: 0,
  }),
}

function computeTargetCenter(idx: number, total: number, width: number): number {
  const half = THUMB_SIZE / 2
  if (total <= 1) return Math.max(half, width - half)
  const clamped = Math.max(0, Math.min(total - 1, idx))
  return half + (clamped / (total - 1)) * Math.max(0, width - THUMB_SIZE)
}

export function EffortQuickSwitcher({
  effort,
  levels,
  disabled,
  onChange,
  providers,
  providerId = '',
  modelId = '',
  onPickModel,
  side = 'top',
}: {
  effort: Effort
  levels: readonly Effort[]
  disabled?: boolean
  onChange: (next: Effort) => void
  providers?: AiProvider[]
  providerId?: string
  modelId?: string
  onPickModel?: (providerId: string, modelId: string) => void
  side?: 'top' | 'bottom'
}) {
  const [open, setOpen] = useState(false)
  const [view, setView] = useState<'slider' | 'models'>('slider')
  const [dragging, setDragging] = useState(false)
  const [burstNonce, setBurstNonce] = useState(0)
  const [trackWidth, setTrackWidth] = useState(DEFAULT_TRACK_WIDTH)
  const [switchEvent, setSwitchEvent] = useState<{
    nonce: number
    delta: number
    direction: -1 | 0 | 1
    passedDetents: number[]
  }>({ nonce: 0, delta: 0, direction: 0, passedDetents: [] })

  const trackRef = useRef<HTMLDivElement | null>(null)
  const indicatorRef = useRef<HTMLDivElement | null>(null)
  const recoilTimerRef = useRef<number | null>(null)
  const wasSliderOpenRef = useRef(false)
  const prevTrackWidthRef = useRef(DEFAULT_TRACK_WIDTH)

  const reducedMotion = Boolean(useReducedMotion())

  const orderedLevels = sortEfforts(levels)
  const rawIdx = orderedLevels.indexOf(effort)
  const activeIdx = rawIdx >= 0 ? rawIdx : 0
  const activeEffort = orderedLevels[activeIdx] ?? effort
  const tone = EFFORT_TONE[activeEffort] ?? EFFORT_TONE.high

  const curProvider = providers?.find((p) => p.id === providerId)
  const curModel = curProvider?.models.find((m) => m.id === modelId)
  const modelLabel = curModel ? curModel.label || curModel.id : curProvider ? curProvider.name : '当前模型'
  const canSwitchModels = Boolean(providers && providers.length > 0 && onPickModel)

  // ===== 物理引擎层 1：二阶阻尼弹簧位置 + 速度耦合挤压拉伸 =====
  const targetCenterPx = computeTargetCenter(activeIdx, orderedLevels.length, trackWidth)
  const targetCenterMV = useMotionValue(targetCenterPx)
  const springCenterMV = useSpring(targetCenterMV, EFFORT_SPRING)
  const thumbVelocity = useVelocity(springCenterMV)
  const orbScaleX = useTransform(thumbVelocity, [-900, 0, 900], [1.07, 1, 1.07])
  const orbScaleY = useTransform(thumbVelocity, [-900, 0, 900], [0.95, 1, 0.95])
  const orbX = useTransform(springCenterMV, (cx) => {
    const maxOrbX = Math.max(0, trackWidth - THUMB_SIZE)
    return Math.max(0, Math.min(maxOrbX, cx - THUMB_SIZE / 2))
  })
  const barClipPath = useTransform(springCenterMV, (cx) => {
    const clamped = Math.max(THUMB_SIZE / 2, Math.min(trackWidth, cx))
    const rightInset = Math.max(0, trackWidth - clamped)
    return `inset(0 ${rightInset.toFixed(2)}px 0 0 round 9999px 0 0 9999px)`
  })

  // ===== 物理引擎层 2：轨道动量反冲 =====
  const recoilTargetMV = useMotionValue(0)
  const recoilSpringMV = useSpring(recoilTargetMV, RECOIL_SPRING)

  // 测量实时滑轨宽度（面板打开或视口缩放时同步）
  useLayoutEffect(() => {
    const el = trackRef.current
    if (!open || view !== 'slider' || !el) return
    const syncWidth = () => {
      const w = el.clientWidth
      if (w > 0) setTrackWidth(w)
    }
    syncWidth()
    const ro = new ResizeObserver(syncWidth)
    ro.observe(el)
    return () => ro.disconnect()
  }, [open, view])

  // 同步弹簧目标位置：首次打开/关闭/resize/减弱动效时瞬时落位，打开态切档时触发弹簧过冲
  useLayoutEffect(() => {
    const sliderVisible = open && view === 'slider'
    if (!sliderVisible) {
      wasSliderOpenRef.current = false
      targetCenterMV.jump(targetCenterPx)
      springCenterMV.jump(targetCenterPx)
      prevTrackWidthRef.current = trackWidth
      return
    }
    if (!wasSliderOpenRef.current || reducedMotion || prevTrackWidthRef.current !== trackWidth) {
      wasSliderOpenRef.current = true
      prevTrackWidthRef.current = trackWidth
      targetCenterMV.jump(targetCenterPx)
      springCenterMV.jump(targetCenterPx)
      return
    }
    targetCenterMV.set(targetCenterPx)
  }, [open, view, targetCenterPx, trackWidth, reducedMotion, targetCenterMV, springCenterMV])

  useEffect(() => {
    if (!dragging) return
    const stopDrag = () => setDragging(false)
    window.addEventListener('pointerup', stopDrag)
    window.addEventListener('pointercancel', stopDrag)
    return () => {
      window.removeEventListener('pointerup', stopDrag)
      window.removeEventListener('pointercancel', stopDrag)
    }
  }, [dragging])

  useEffect(() => {
    return () => {
      if (recoilTimerRef.current !== null) {
        window.clearTimeout(recoilTimerRef.current)
      }
    }
  }, [])

  const triggerEffortChange = (target: Effort) => {
    if (target === activeEffort) return
    const nextIdx = orderedLevels.indexOf(target)
    const phys = computeSwitchPhysics(activeIdx, nextIdx >= 0 ? nextIdx : activeIdx, orderedLevels.length)

    onChange(target)
    setBurstNonce((n) => n + 1)
    setSwitchEvent((prev) => ({
      nonce: prev.nonce + 1,
      delta: phys.delta,
      direction: phys.direction,
      passedDetents: phys.passedDetents,
    }))

    if (!reducedMotion && phys.recoilPx !== 0) {
      recoilTargetMV.set(phys.recoilPx * 0.35)
      if (recoilTimerRef.current !== null) {
        window.clearTimeout(recoilTimerRef.current)
      }
      recoilTimerRef.current = window.setTimeout(() => {
        recoilTargetMV.set(0)
        recoilTimerRef.current = null
      }, 90)
    } else {
      recoilTargetMV.jump(0)
    }
  }

  const handleOpenChange = (nextOpen: boolean) => {
    if (disabled) return
    setOpen(nextOpen)
    if (!nextOpen) {
      setView('slider')
      setDragging(false)
      recoilTargetMV.jump(0)
    }
  }

  const hasHighTierSheen = activeEffort === 'high' || activeEffort === 'max'
  const isMax = activeEffort === 'max'

  return (
    <Popover.Root open={open} onOpenChange={handleOpenChange}>
      {/* 弹层展开时禁用提示（迁移前写法 title=undefined）；Tooltip 树保持稳定，避免 Popover.Trigger 在展开瞬间被重挂 */}
      <Tooltip disabled={open}>
        <TooltipTrigger
          delay={300}
          render={
            <span style={{ display: 'inline-flex', flexShrink: 0 }}>
              <Popover.Trigger
                type="button"
                data-cds="EffortQuickSwitcher"
                data-effort={activeEffort}
                data-open={open ? 'true' : undefined}
                className="cds-effort-trigger"
                disabled={disabled}
                aria-label={`思考强度：${EFFORT_LABEL[activeEffort]}`}
                aria-expanded={open}
                style={{
                  color: tone.text,
                  background: tone.tint,
                }}
              >
                {hasHighTierSheen && (
                  <span aria-hidden="true" className="cds-effort-trigger-sheen-wrap">
                    <span className="cds-effort-trigger-sheen" />
                  </span>
                )}
                <motion.span
                  key={`pill-kick-${switchEvent.nonce}`}
                  className="cds-effort-trigger-inner"
                  initial={switchEvent.nonce > 0 && !reducedMotion ? { scale: 0.97, opacity: 0.6 } : false}
                  animate={{ scale: 1, opacity: 1 }}
                  transition={SPRING_SOFT_PRESS}
                >
                  <span className="cds-effort-trigger-icon" aria-hidden="true">
                    {isMax ? (
                      <motion.span
                        key="effort-icon-max"
                        style={{ display: 'inline-flex', alignItems: 'center', justifyContent: 'center' }}
                        initial={
                          reducedMotion
                            ? false
                            : { scale: 0.7, opacity: 0 }
                        }
                        animate={{ scale: 1, opacity: 1 }}
                        transition={{ duration: 0.42, ease: [0.22, 1, 0.36, 1] }}
                      >
                        <Zap
                          size={13}
                          fill="currentColor"
                          strokeWidth={1.7}
                          aria-hidden="true"
                          className="cds-effort-max-zap"
                        />
                      </motion.span>
                    ) : (
                      <Brain size={14} strokeWidth={1.85} aria-hidden="true" />
                    )}
                  </span>
                  <span className="cds-effort-trigger-label">{EFFORT_LABEL[activeEffort]}</span>
                </motion.span>
              </Popover.Trigger>
            </span>
          }
        />
        <TooltipContent side={side}>{`思考强度 ${EFFORT_LABEL[activeEffort]} · ${EFFORT_DESC[activeEffort]}`}</TooltipContent>
      </Tooltip>

      <Popover.Portal>
        <Popover.Positioner
          side={side}
          align="center"
          sideOffset={8}
          collisionPadding={10}
          collisionAvoidance={{ side: 'flip', align: 'shift', fallbackAxisSide: 'none' }}
          className="cds-base-positioner"
        >
          <Popover.Popup className="cds-base-popup cds-effort-popup">
            {view === 'models' && canSwitchModels && providers && onPickModel ? (
              <ModelSwitcherPopover
                open={open && view === 'models'}
                providers={providers}
                providerId={providerId}
                modelId={modelId}
                backLabel="返回思考强度"
                closeOnSelect={false}
                onBack={() => setView('slider')}
                onPickModel={(pid, mid) => {
                  onPickModel(pid, mid)
                  setView('slider')
                }}
                onClose={() => handleOpenChange(false)}
              />
            ) : (
              <div
                className="cds-effort-popover"
                data-cds="EffortSliderPopover"
                data-effort={activeEffort}
              >
                <div className="cds-effort-popover-header">
                  <div className="cds-effort-popover-title" style={{ color: tone.text }}>
                    {isMax ? (
                      <Zap
                        size={12}
                        fill="currentColor"
                        strokeWidth={1.7}
                        aria-hidden="true"
                        className="cds-effort-title-zap"
                      />
                    ) : (
                      <span
                        aria-hidden="true"
                        className="cds-effort-title-dot"
                        style={{ backgroundColor: tone.track }}
                      />
                    )}
                    <span className="cds-effort-title-slot">
                      <AnimatePresence mode="popLayout" initial={false} custom={switchEvent.direction}>
                        <motion.span
                          key={activeEffort}
                          custom={switchEvent.direction}
                          variants={TITLE_ROLL_VARIANTS}
                          initial={reducedMotion ? false : 'enter'}
                          animate="center"
                          exit={reducedMotion ? undefined : 'exit'}
                          transition={reducedMotion ? { duration: 0 } : SPRING_SOFT}
                          style={{ display: 'inline-block' }}
                        >
                          {EFFORT_LABEL[activeEffort]}
                        </motion.span>
                      </AnimatePresence>
                    </span>
                  </div>

                  {canSwitchModels ? (
                    <button
                      type="button"
                      className="cds-effort-model-btn"
                      onClick={() => setView('models')}
                      title="点击切换模型"
                    >
                      <ProviderLogo provider={curProvider} size={12} />
                      <span className="cds-effort-model-name">{modelLabel}</span>
                      <ChevronRight size={11} aria-hidden="true" />
                    </button>
                  ) : (
                    <div className="cds-effort-model-static">
                      {curProvider && <ProviderLogo provider={curProvider} size={12} />}
                      <span className="cds-effort-model-name">{modelLabel}</span>
                    </div>
                  )}
                </div>

                {orderedLevels.length <= 1 ? (
                  <div
                    className="cds-effort-slider-locked"
                    role="group"
                    aria-label={`思考强度已锁定为${EFFORT_LABEL[activeEffort]}`}
                  >
                    <div ref={trackRef} className="cds-effort-slider-track">
                      <div ref={indicatorRef} className="cds-effort-slider-indicator" style={{ width: '100%' }}>
                        <EffortParticleCanvas
                          trackRef={trackRef}
                          indicatorRef={indicatorRef}
                          effort={activeEffort}
                          active={open && view === 'slider'}
                          dragging={dragging}
                          burstNonce={burstNonce}
                        />
                        <span className="cds-effort-slider-energy-flow" aria-hidden="true" />
                      </div>
                      <span className="cds-effort-slider-thumb cds-effort-slider-thumb-locked" />
                    </div>
                    <div className="cds-effort-popover-desc">
                      当前模型仅支持「{EFFORT_LABEL[activeEffort]}」档位
                    </div>
                  </div>
                ) : (
                  <div className="cds-effort-slider-wrap">
                    <motion.div
                      className="cds-effort-slider-recoil"
                      style={{ x: reducedMotion ? 0 : recoilSpringMV }}
                    >
                      <Slider.Root
                        thumbAlignment="edge"
                        min={0}
                        max={orderedLevels.length - 1}
                        step={1}
                        value={activeIdx}
                        disabled={Boolean(disabled)}
                        onValueChange={(nextVal) => {
                          const idx = typeof nextVal === 'number' ? nextVal : nextVal[0]
                          const target = orderedLevels[idx]
                          if (target) triggerEffortChange(target)
                        }}
                        onValueCommitted={() => setDragging(false)}
                      >
                        <Slider.Control
                          className="cds-effort-slider-control"
                          onPointerDown={() => {
                            if (!disabled) setDragging(true)
                          }}
                        >
                          <Slider.Track ref={trackRef} className="cds-effort-slider-track">
                            <Slider.Indicator
                              ref={indicatorRef}
                              className="cds-effort-slider-indicator"
                              render={(props) => (
                                <motion.div
                                  {...(props as Record<string, unknown>)}
                                  style={{
                                    ...props.style,
                                    insetInlineStart: 0,
                                    width: '100%',
                                    clipPath: barClipPath,
                                  }}
                                />
                              )}
                            >
                              <EffortParticleCanvas
                                trackRef={trackRef}
                                indicatorRef={indicatorRef}
                                effort={activeEffort}
                                active={open && view === 'slider'}
                                dragging={dragging}
                                burstNonce={burstNonce}
                                springCenterMV={springCenterMV}
                                switchDelta={switchEvent.delta}
                              />
                              <span className="cds-effort-slider-energy-flow" aria-hidden="true" />
                            </Slider.Indicator>

                            <div className="cds-effort-slider-dots" aria-hidden="true">
                              {orderedLevels.map((lvl, idx) => {
                                const posPct = (idx / (orderedLevels.length - 1)) * 100
                                const filled = idx < activeIdx
                                const passOrder = switchEvent.passedDetents.indexOf(idx)
                                const isRippling =
                                  passOrder >= 0 && switchEvent.nonce > 0 && !reducedMotion
                                return (
                                  <span
                                    key={isRippling ? `${lvl}-${switchEvent.nonce}` : lvl}
                                    className="cds-effort-slider-dot"
                                    data-filled={filled ? 'true' : 'false'}
                                    data-active={idx === activeIdx ? 'true' : 'false'}
                                    data-rippling={isRippling ? 'true' : undefined}
                                    style={
                                      {
                                        left: `${posPct}%`,
                                        ...(isRippling
                                          ? { '--detent-delay': `${passOrder * 36}ms` }
                                          : undefined),
                                      } as CSSProperties
                                    }
                                  />
                                )
                              })}
                            </div>

                            <motion.span
                              aria-hidden="true"
                              className="cds-effort-slider-thumb"
                              data-dragging={dragging ? '' : undefined}
                              style={{
                                x: orbX,
                                scaleX: reducedMotion ? 1 : orbScaleX,
                                scaleY: reducedMotion ? 1 : orbScaleY,
                              }}
                            />

                            <Slider.Thumb
                              aria-label="思考强度"
                              aria-valuetext={`${EFFORT_LABEL[activeEffort]}：${EFFORT_DESC[activeEffort]}`}
                              className="cds-effort-slider-thumb-hit"
                            />
                          </Slider.Track>
                        </Slider.Control>
                      </Slider.Root>
                    </motion.div>

                    <div className="cds-effort-slider-labels" aria-hidden="true">
                      {orderedLevels.map((lvl, idx) => {
                        const isCur = idx === activeIdx
                        return (
                          <button
                            key={lvl}
                            type="button"
                            tabIndex={-1}
                            className="cds-effort-slider-step-btn"
                            data-active={isCur ? 'true' : 'false'}
                            style={{ color: isCur ? tone.text : undefined }}
                            onClick={() => {
                              if (!disabled) triggerEffortChange(lvl)
                            }}
                          >
                            {EFFORT_LABEL[lvl]}
                          </button>
                        )
                      })}
                    </div>

                    <div className="cds-effort-popover-desc">{EFFORT_DESC[activeEffort]}</div>
                  </div>
                )}
              </div>
            )}
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}
