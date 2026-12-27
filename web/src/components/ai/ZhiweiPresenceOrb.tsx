// ZhiweiPresenceOrb: wraps Libraries.dev `thinking-orbs` (Canvas2D, 9 states) with
// IntersectionObserver pause, prefers-reduced-motion static ring, and optional
// 1-slot `bot-avatars` (`mech` | `droid`) strictly for the welcome header.
import { useEffect, useRef, useState } from 'react'
import { BotAvatar } from 'bot-avatars'
import { ThinkingOrb } from 'thinking-orbs'
import type { OrbSize, OrbState, OrbTheme } from 'thinking-orbs'
import { useReducedMotion } from 'motion/react'
import { cn } from '../../lib/cn'

export type ZhiweiOrbOpsPhase =
  | 'idle'
  | 'breathing'
  | 'thinking'
  | 'searching'
  | 'solving'
  | 'listening'
  | 'connecting'
  | 'weaving'
  | 'composing'
  | 'shaping'
  | 'waiting'
  | 'streaming'

const OPS_PHASE_TO_ORB_STATE: Record<ZhiweiOrbOpsPhase, OrbState> = {
  idle: 'breathing',
  breathing: 'breathing',
  thinking: 'solving',
  searching: 'searching',
  solving: 'solving',
  listening: 'listening',
  connecting: 'connecting',
  weaving: 'weaving',
  composing: 'composing',
  shaping: 'shaping',
  waiting: 'listening',
  streaming: 'working',
}

export interface ZhiweiPresenceOrbProps {
  /** Semantic ops phase mapped onto the 9 tuned `thinking-orbs` states. */
  phase?: ZhiweiOrbOpsPhase
  /** Explicit `thinking-orbs` state override. */
  state?: OrbState
  /** Tuned pixel size preset: 20 (HUD pill), 32 (compact), 64 (welcome hero). */
  size?: OrbSize
  /** Optional visual display size in CSS px (defaults to `size`); keeps `ThinkingOrb` on a valid preset (`64 | 32 | 20`). */
  displaySize?: number
  /** Optional hex/rgb tint (defaults to clay/teal accent resolved from theme). */
  color?: string
  /** Optional theme override; defaults to auto-detecting `[data-mode]` / `.dark`. */
  theme?: OrbTheme
  /** Pause the canvas loop explicitly. */
  paused?: boolean
  /** Optional 1-slot `bot-avatars` badge strictly for the empty welcome header (never in history). */
  avatar?: 'mech' | 'droid' | false
  className?: string
  ariaLabel?: string
}

function resolveDocumentTheme(): 'dark' | 'light' {
  if (typeof document === 'undefined') return 'dark'
  const root = document.documentElement
  if (root.getAttribute('data-mode') === 'light') return 'light'
  if (root.getAttribute('data-mode') === 'dark' || root.classList.contains('dark')) return 'dark'
  return 'dark'
}

export function ZhiweiPresenceOrb({
  phase = 'breathing',
  state,
  size = 64,
  displaySize,
  color,
  theme = 'auto',
  paused = false,
  avatar = false,
  className,
  ariaLabel,
}: ZhiweiPresenceOrbProps) {
  const motionReduced = useReducedMotion()
  const [mediaReduced, setMediaReduced] = useState(
    () =>
      typeof window !== 'undefined' &&
      typeof window.matchMedia === 'function' &&
      window.matchMedia('(prefers-reduced-motion: reduce)').matches,
  )
  const hostRef = useRef<HTMLSpanElement | null>(null)
  const [inView, setInView] = useState(true)
  const [docHidden, setDocHidden] = useState(
    () => typeof document !== 'undefined' && document.hidden,
  )
  const [resolvedMode, setResolvedMode] = useState<'dark' | 'light'>(() => resolveDocumentTheme())

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mql = window.matchMedia('(prefers-reduced-motion: reduce)')
    const onChange = (e: MediaQueryListEvent) => setMediaReduced(e.matches)
    mql.addEventListener?.('change', onChange)
    return () => mql.removeEventListener?.('change', onChange)
  }, [])

  const prefersReduced = Boolean(motionReduced || mediaReduced)

  useEffect(() => {
    if (typeof document === 'undefined') return
    const syncVisibility = () => setDocHidden(document.hidden)
    document.addEventListener('visibilitychange', syncVisibility)
    return () => document.removeEventListener('visibilitychange', syncVisibility)
  }, [])

  useEffect(() => {
    if (typeof MutationObserver === 'undefined' || typeof document === 'undefined') return
    const obs = new MutationObserver(() => setResolvedMode(resolveDocumentTheme()))
    obs.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ['data-mode', 'class'],
    })
    return () => obs.disconnect()
  }, [])

  useEffect(() => {
    const el = hostRef.current
    if (!el || typeof IntersectionObserver === 'undefined') return
    const io = new IntersectionObserver(
      (entries) => {
        const entry = entries[0]
        if (entry) setInView(entry.isIntersecting)
      },
      { threshold: 0.01 },
    )
    io.observe(el)
    return () => io.disconnect()
  }, [])

  const orbState: OrbState = state ?? OPS_PHASE_TO_ORB_STATE[phase] ?? 'breathing'
  const effectiveTheme: 'dark' | 'light' = theme === 'auto' ? resolvedMode : theme
  const effectivePaused = Boolean(paused || !inView || docHidden)
  const defaultTint = effectiveTheme === 'dark' ? '#d97757' : '#c6613f'
  const orbColor = color ?? defaultTint
  const visualSize = displaySize ?? size
  const isHeroScale = visualSize >= 80
  const botAvatarSize = isHeroScale ? 34 : 24
  const reducedRingSize = Math.max(10, Math.round(visualSize * 0.75))
  const reducedBadgeSize = isHeroScale ? 22 : 16

  if (prefersReduced) {
    return (
      <span
        ref={hostRef}
        role={ariaLabel ? 'img' : undefined}
        aria-label={ariaLabel}
        aria-hidden={ariaLabel ? undefined : true}
        data-cds="ZhiweiPresenceOrb"
        data-orb-state={orbState}
        data-orb-size={size}
        data-display-size={visualSize}
        data-reduced-motion="true"
        className={cn(
          'relative inline-flex shrink-0 items-center justify-center rounded-full',
          className,
        )}
        style={{ width: visualSize, height: visualSize }}
      >
        <span
          data-cds="ZhiweiPresenceOrbRing"
          className="rounded-full border-2 border-[var(--cds-clay)] opacity-85"
          style={{
            width: reducedRingSize,
            height: reducedRingSize,
            boxShadow: 'inset 0 0 0 2px color-mix(in srgb, var(--cds-interact) 30%, transparent)',
          }}
        />
        {avatar && visualSize >= 48 && (
          <span
            data-cds="ZhiweiBotAvatar"
            data-avatar-size={reducedBadgeSize}
            className={cn(
              'absolute -right-1.5 -bottom-1 inline-flex items-center justify-center rounded-full bg-[var(--cds-surface-2)] ring-1 ring-[var(--cds-border-subtle)]',
              isHeroScale ? 'p-1' : 'p-0.5',
            )}
          >
            <span
              className="block rounded-full bg-[var(--cds-clay)] opacity-90"
              style={{ width: reducedBadgeSize, height: reducedBadgeSize }}
              aria-hidden="true"
            />
          </span>
        )}
      </span>
    )
  }

  return (
    <span
      ref={hostRef}
      role={ariaLabel ? 'img' : undefined}
      aria-label={ariaLabel}
      aria-hidden={ariaLabel ? undefined : true}
      data-cds="ZhiweiPresenceOrb"
      data-orb-state={orbState}
      data-orb-size={size}
      data-display-size={visualSize}
      className={cn('relative inline-flex shrink-0 items-center justify-center', className)}
      style={{ width: visualSize, height: visualSize }}
    >
      <ThinkingOrb
        state={orbState}
        size={size}
        theme={effectiveTheme}
        color={orbColor}
        paused={effectivePaused}
        style={{ width: visualSize, height: visualSize }}
      />
      {avatar && visualSize >= 48 && (
        <span
          data-cds="ZhiweiBotAvatar"
          data-avatar-size={botAvatarSize}
          aria-hidden="true"
          className={cn(
            'absolute inline-flex items-center justify-center rounded-full bg-[var(--cds-surface-2)] shadow-[var(--cds-panel-shadow)] ring-1 ring-[var(--cds-border-subtle)]',
            isHeroScale ? '-right-1.5 -bottom-1 p-1' : '-right-2 -bottom-1.5 p-0.5',
          )}
        >
          <BotAvatar
            type={avatar}
            size={botAvatarSize}
            theme={effectiveTheme}
            color={orbColor}
            shading="plastic"
            state={phase === 'streaming' || phase === 'thinking' || phase === 'searching' ? 'working' : 'default'}
            paused={effectivePaused}
            interactive={false}
          />
        </span>
      )}
    </span>
  )
}
