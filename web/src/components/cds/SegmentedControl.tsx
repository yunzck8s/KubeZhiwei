// 2.2 分段滑动选择胶囊 (SegmentedControl) —— Open Claude UI (CDS 2.0)
// 999px 全圆角轨道 + padding: 2px + containerType: 'inline-size' 自适应标签隐藏 +
// motion.div 物理弹簧滑块 (SPRING_BOUNCY) 或纯几何等分公式双模式。
import React, { useId, useState } from 'react'
import { LayoutGroup, motion, useReducedMotion } from 'motion/react'

export interface SegmentedTabItem<T extends string | number = string> {
  value: T
  label: React.ReactNode
  icon?: React.ReactNode
  badge?: string | number
  disabled?: boolean
}

export interface SegmentedControlProps<T extends string | number = string> {
  options: (T | SegmentedTabItem<T>)[]
  value?: T
  defaultValue?: T
  onChange?: (value: T, index: number) => void
  disabled?: boolean
  size?: 'sm' | 'md'
  block?: boolean
  layoutId?: string
  useSpring?: boolean
  style?: React.CSSProperties
  className?: string
  /** tablist 的读屏名字；同页有多组时用来区分是哪一组 */
  'aria-label'?: string
}

const THUMB_SHADOW = 'var(--cds-pill-active-shadow), inset 0 0 0 var(--cds-ring-hairline, 1px) color-mix(in srgb, var(--cds-border-strong) 45%, transparent)'
const RUBBER_SPRING = { type: 'spring' as const, stiffness: 480, damping: 32, mass: 0.85 }

export function SegmentedControl<T extends string | number = string>({
  options,
  value,
  defaultValue,
  onChange,
  disabled = false,
  size = 'md',
  block = false,
  layoutId,
  useSpring = true,
  style,
  className,
  'aria-label': ariaLabel,
}: SegmentedControlProps<T>): React.JSX.Element {
  const autoId = useId()
  const resolvedLayoutId = layoutId ?? `cds-seg-${autoId}`
  const reduce = Boolean(useReducedMotion())

  const items: SegmentedTabItem<T>[] = options.map((opt) =>
    typeof opt === 'object' && opt !== null && 'value' in opt
      ? opt
      : { value: opt as T, label: String(opt) },
  )

  const [internalVal, setInternalVal] = useState<T | undefined>(() => defaultValue ?? items[0]?.value)
  const currentVal = value !== undefined ? value : internalVal
  const activeIndex = Math.max(
    0,
    items.findIndex((item) => item.value === currentVal),
  )
  const total = Math.max(1, items.length)

  const height = size === 'sm' ? 'var(--cds-h-control--xs, 24px)' : 'var(--cds-h-control--sm, 28px)'
  const fontSize = size === 'sm' ? '12px' : '12px'
  const padInline = size === 'sm' ? '9px' : '12px'
  const hasIcons = items.some((it) => Boolean(it.icon))

  return (
    <LayoutGroup id={resolvedLayoutId}>
    <div
      role="tablist"
      aria-label={ariaLabel}
      data-cds="SegmentedControl"
      data-segmented=""
      data-block={block ? 'true' : 'false'}
      data-has-icons={hasIcons ? 'true' : 'false'}
      data-item-count={items.length}
      className={['df-pills', className ?? ''].filter(Boolean).join(' ')}
      style={{
        position: 'relative',
        display: block ? 'flex' : 'inline-flex',
        width: block ? '100%' : undefined,
        alignItems: 'center',
        height,
        padding: 2,
        borderRadius: 'var(--df-radius-pill, 9999px)',
        background: 'var(--cds-segmented-track)',
        boxShadow: 'inset 0 0 0 var(--cds-ring-hairline, 1px) color-mix(in srgb, var(--cds-border-subtle) 65%, transparent)',
        userSelect: 'none',
        ...style,
      }}
    >
      {!useSpring && items.length > 0 && (
        <span
          aria-hidden="true"
          style={{
            position: 'absolute',
            top: 2,
            bottom: 2,
            left: `calc(2px + ${activeIndex} * (100% - 4px) / ${total})`,
            width: `calc((100% - 4px) / ${total})`,
            borderRadius: 'var(--df-radius-pill, 9999px)',
            background: 'var(--cds-segmented-thumb)',
            boxShadow: THUMB_SHADOW,
            transition: 'left var(--cds-dur-base) var(--cds-ease-overshoot)',
            pointerEvents: 'none',
          }}
        />
      )}

      {items.map((item, idx) => {
        const active = idx === activeIndex
        const itemDisabled = Boolean(disabled || item.disabled)
        return (
          <button
            key={String(item.value)}
            type="button"
            role="tab"
            aria-label={item.icon && typeof item.label === 'string' ? item.label : undefined}
            aria-selected={active}
            disabled={itemDisabled}
            data-active={active ? 'true' : 'false'}
            data-has-icon={item.icon ? 'true' : 'false'}
            className="df-pill-btn"
            onClick={() => {
              if (itemDisabled) return
              if (value === undefined) setInternalVal(item.value)
              onChange?.(item.value, idx)
            }}
            style={{
              position: 'relative',
              zIndex: 1,
              flex: block ? 1 : undefined,
              height: '100%',
              paddingInline: padInline,
              borderRadius: 'var(--df-radius-pill, 9999px)',
              border: 'none',
              background: 'transparent',
              color: active ? 'var(--cds-text-primary)' : 'var(--cds-text-tertiary)',
              fontSize,
              fontWeight: active ? 'var(--cds-wght-semibold, 580)' : 'var(--cds-wght-medium, 500)',
              fontFamily: 'inherit',
              lineHeight: 1,
              display: 'inline-flex',
              alignItems: 'center',
              justifyContent: 'center',
              gap: 5,
              whiteSpace: 'nowrap',
              cursor: itemDisabled ? 'not-allowed' : 'pointer',
              opacity: itemDisabled ? 0.42 : 1,
              transition: 'color var(--cds-dur-snap) ease',
            }}
          >
            {useSpring && active && (
              <motion.span
                layoutId={`${resolvedLayoutId}-thumb`}
                transition={reduce ? { duration: 0 } : RUBBER_SPRING}
                style={{
                  position: 'absolute',
                  inset: 0,
                  zIndex: -1,
                  borderRadius: 'var(--df-radius-pill, 9999px)',
                  background: 'var(--cds-segmented-thumb)',
                  boxShadow: THUMB_SHADOW,
                }}
              />
            )}
            {item.icon && <span style={{ display: 'inline-flex', alignItems: 'center' }}>{item.icon}</span>}
            <span className="df-pill-label">{item.label}</span>
            {item.badge !== undefined && item.badge !== null && (
              <span
                className="tabular-nums"
                style={{
                  fontSize: 11,
                  padding: '1px 5px',
                  borderRadius: 999,
                  background: active ? 'var(--cds-tint-interact)' : 'var(--cds-alpha-1)',
                  color: active ? 'var(--cds-interact-text)' : 'var(--cds-text-muted)',
                  fontWeight: 600,
                  lineHeight: 1.2,
                }}
              >
                {item.badge}
              </span>
            )}
          </button>
        )
      })}
    </div>
    </LayoutGroup>
  )
}
