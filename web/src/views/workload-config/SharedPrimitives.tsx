import { cloneElement, isValidElement, useId } from 'react'
import type { CSSProperties, ReactElement, ReactNode } from 'react'
import { SegmentedControl } from '../../components/ui'
import { BG_SANDBOX, BORDER_SUBTLE, TEXT_MUTED } from './constants'

export function SandboxBlock({
  title,
  extra,
  children,
}: {
  title: ReactNode
  extra?: ReactNode
  children: ReactNode
}) {
  return (
    <div
      style={{
        background: BG_SANDBOX,
        borderRadius: 10,
        padding: '16px 18px',
        boxShadow: 'var(--cds-sandbox-shadow)',
      }}
    >
      <div
        className="flex flex-wrap items-center justify-between gap-[10px]"
        style={{
          marginBottom: 14,
          paddingBottom: 10,
          borderBottom: `var(--cds-ring-hairline) solid ${BORDER_SUBTLE}`,
        }}
      >
        <div style={{ fontSize: 14, fontWeight: 600, color: 'var(--cds-text-primary)' }}>{title}</div>
        {extra}
      </div>
      {children}
    </div>
  )
}

export function FieldLabel({ children, style }: { children: ReactNode; style?: CSSProperties }) {
  return <div style={{ fontSize: 12, fontWeight: 600, color: TEXT_MUTED, marginBottom: 6, ...style }}>{children}</div>
}

/**
 * 标签 + 唯一子控件：标签用 useId 做 id，给子控件注入 aria-labelledby（子控件自带 aria-label / aria-labelledby 时不覆盖）。
 * 不用 <label> 包裹：子控件可能含按钮 / 开关，<label> 会把点击转发给它们。
 * shortcut: 子控件是原生元素或 SegmentedControl 时不注入，靠控件自己的 aria-label，新增这类用法时补。
 */
export function Labeled({ label, children }: { label: string; children: ReactNode }) {
  const labelId = useId()
  const child =
    isValidElement(children) && typeof children.type !== 'string' && children.type !== SegmentedControl
      ? (children as ReactElement<Record<string, unknown>>)
      : null
  const labelled =
    child && !child.props['aria-label'] && !child.props['aria-labelledby']
      ? cloneElement(child, { 'aria-labelledby': labelId })
      : children
  return (
    <div>
      <div id={labelId} style={{ fontSize: 11, fontWeight: 600, color: TEXT_MUTED, marginBottom: 5 }}>
        {label}
      </div>
      {labelled}
    </div>
  )
}

export function EmptyHint({ children }: { children: ReactNode }) {
  return <div style={{ fontSize: 12, color: TEXT_MUTED, padding: '6px 2px' }}>{children}</div>
}

export function ColsHead({ cols, grid }: { cols: string[]; grid: string }) {
  return (
    <div
      style={{
        display: 'grid',
        gridTemplateColumns: grid,
        gap: 8,
        fontSize: 11,
        fontWeight: 600,
        color: TEXT_MUTED,
        letterSpacing: '0.03em',
        padding: '0 2px 6px',
      }}
    >
      {cols.map((c, i) => (
        <span key={i}>{c}</span>
      ))}
    </div>
  )
}
