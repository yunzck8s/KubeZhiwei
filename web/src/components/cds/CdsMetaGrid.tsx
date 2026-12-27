// 4.2 无框微对比键值矩阵 (CdsMetaGrid) —— Open Claude UI (CDS 2.0)
// 采用 Surface 3 (--cds-surface-3) 圆角底衬 + 0.5px 单向细线分隔 + 零外闭合框设计，
// 内置 CopyButton（当传入 copyText 时提供 2.5s 衰减复制按钮），全量消除键值表套娃边框。
import React from 'react'
import type { ReactNode } from 'react'
import { CopyButton } from './CopyButton'

export interface CdsMetaItem {
  key: string
  label: ReactNode
  value: ReactNode
  copyText?: string
  mono?: boolean
  span?: number
}

export interface CdsMetaGridProps {
  items: CdsMetaItem[]
  columns?: 1 | 2 | 3
  size?: 'sm' | 'md'
  style?: React.CSSProperties
}

export function CdsMetaGrid({
  items,
  columns = 2,
  size = 'md',
  style,
}: CdsMetaGridProps): React.JSX.Element {
  const pad = size === 'sm' ? '7px 12px' : '10px 14px'

  return (
    <div
      data-cds="CdsMetaGrid"
      style={{
        display: 'grid',
        gridTemplateColumns: `repeat(${columns}, minmax(0, 1fr))`,
        background: 'var(--cds-surface-3)',
        borderRadius: 'var(--cds-radius, 8px)',
        overflow: 'hidden',
        ...style,
      }}
    >
      {items.map((item, idx) => {
        const span = Math.min(columns, Math.max(1, item.span ?? 1))
        return (
          <div
            key={item.key || idx}
            style={{
              gridColumn: span > 1 ? `span ${span}` : undefined,
              padding: pad,
              borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
              display: 'flex',
              flexDirection: 'column',
              gap: 3,
              minWidth: 0,
            }}
          >
            <div
              style={{
                fontSize: 12,
                fontWeight: 'var(--cds-wght-medium, 500)',
                color: 'var(--cds-text-tertiary)',
                lineHeight: 1.35,
              }}
            >
              {item.label}
            </div>
            <div
              className={`${item.mono ? 'tabular-nums overflow-wrap-anywhere' : 'overflow-wrap-anywhere'}${item.copyText ? ' cds-copy-trigger' : ''}`}
              style={{
                fontSize: size === 'sm' ? 12 : 13,
                color: 'var(--cds-text-primary)',
                fontFamily: item.mono ? 'var(--font-anthropic-mono)' : undefined,
                display: 'flex',
                alignItems: 'center',
                gap: 6,
                minWidth: 0,
              }}
            >
              <span style={{ minWidth: 0, flex: 1 }}>{item.value ?? '-'}</span>
              {item.copyText && <CopyButton text={item.copyText} size="xxs" iconOnly revealOnHover />}
            </div>
          </div>
        )
      })}
    </div>
  )
}
