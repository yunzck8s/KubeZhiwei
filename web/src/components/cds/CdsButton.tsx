// 2.1 全能按钮控件阶梯 (CdsButton) —— KubeZhiwei Precision Atelier (CDS 4.0)
// 变体样式单一事实源：../ui/button-variants.ts（Zero-Provider，仅依赖 class-variance-authority 与 readonly-context）。
// 保留 nested / joined / indicator 扩展槽位与 ReadonlyContext / ignoreReadonly 守卫。
import React, { forwardRef } from 'react'
import { buttonVariants } from '../ui/button-variants'
import { useReadonly } from '../ui/readonly-context'

export type CdsButtonVariant = 'primary' | 'secondary' | 'ghost' | 'danger' | 'brand' | 'onContent' | 'outline' | 'tinted' | 'link'
export type CdsButtonSize = 'xxs' | 'xs' | 'sm' | 'md' | 'lg' | 'icon'
export type CdsButtonJoin = 'none' | 'start' | 'middle' | 'end'

export interface CdsButtonProps extends React.ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: CdsButtonVariant
  size?: CdsButtonSize
  nested?: boolean
  joined?: CdsButtonJoin
  icon?: React.ReactNode
  iconPosition?: 'left' | 'right'
  loading?: boolean
  indicator?: React.ReactNode
  /** 非写操作（取消/关闭/展开/复制/重试/翻页）：不受 ReadonlyContext 禁用。默认 false。 */
  ignoreReadonly?: boolean
}

const JOIN_BASE_RADIUS: Record<CdsButtonSize, string> = {
  xxs: 'var(--cds-radius-sm, 6px)',
  xs: 'var(--cds-radius-sm, 6px)',
  sm: 'var(--cds-radius, 8px)',
  md: 'var(--cds-radius, 8px)',
  lg: 'var(--cds-radius-lg, 12px)',
  icon: 'var(--cds-radius, 8px)',
}

function resolveJoinedRadius(baseRadius: string, joined: CdsButtonJoin): string {
  if (joined === 'start') return `${baseRadius} 0 0 ${baseRadius}`
  if (joined === 'middle') return '0'
  if (joined === 'end') return `0 ${baseRadius} ${baseRadius} 0`
  return baseRadius
}

export const CdsButton = forwardRef<HTMLButtonElement, CdsButtonProps>(function CdsButton(
  {
    variant = 'secondary',
    size = 'md',
    nested = false,
    joined = 'none',
    icon,
    iconPosition = 'left',
    loading = false,
    indicator,
    ignoreReadonly = false,
    disabled,
    className,
    style,
    children,
    type = 'button',
    ...rest
  },
  forwardedRef,
) {
  // 只读账号/无写权限（<ReadonlyDisabled>）下强制禁用，不得被显式 disabled={false} 覆盖（门禁 N5）
  const readonly = useReadonly()
  const isDisabled = Boolean(disabled || loading || (readonly && !ignoreReadonly))

  const joinedStyle: React.CSSProperties | undefined =
    joined !== 'none'
      ? { borderRadius: resolveJoinedRadius(nested ? 'var(--cds-radius-sm, 6px)' : JOIN_BASE_RADIUS[size], joined) }
      : undefined

  const nestedStyle: React.CSSProperties | undefined = nested
    ? {
        height: 'var(--cds-h-control-nested, 22px)',
        paddingInline: size === 'icon' ? 0 : '8px',
        fontSize: 'var(--cds-font-size-caption, 11px)',
        borderRadius:
          joined !== 'none'
            ? resolveJoinedRadius('var(--cds-radius-sm, 6px)', joined)
            : 'var(--cds-radius-sm, 6px)',
      }
    : undefined

  return (
    <button
      ref={forwardedRef}
      type={type}
      data-cds="Button"
      data-variant={variant}
      data-size={size}
      disabled={isDisabled}
      className={[buttonVariants({ variant, size }), 'cds-btn-squish', className ?? ''].filter(Boolean).join(' ')}
      style={{
        border: 'none',
        fontFamily: 'inherit',
        lineHeight: 1,
        opacity: isDisabled ? 0.48 : 1,
        cursor: isDisabled ? 'not-allowed' : 'pointer',
        ...joinedStyle,
        ...nestedStyle,
        ...style,
      }}
      {...rest}
    >
      {loading ? (
        <svg
          width={13}
          height={13}
          viewBox="0 0 16 16"
          aria-hidden="true"
          style={{ animation: 'spin 0.75s linear infinite', flexShrink: 0 }}
        >
          <circle
            cx="8"
            cy="8"
            r="6"
            fill="none"
            stroke="currentColor"
            strokeWidth="2"
            strokeLinecap="round"
            strokeDasharray="24 14"
          />
        </svg>
      ) : (
        icon && iconPosition === 'left' && (
          <span style={{ display: 'inline-flex', alignItems: 'center', flexShrink: 0 }}>{icon}</span>
        )
      )}
      {children != null && <span>{children}</span>}
      {!loading && icon && iconPosition === 'right' && (
        <span style={{ display: 'inline-flex', alignItems: 'center', flexShrink: 0 }}>{icon}</span>
      )}
      {indicator}
    </button>
  )
})
