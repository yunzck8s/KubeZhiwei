import type { CSSProperties, ReactNode } from 'react'

export function SectionTitle({ children, extra, style }: { children: ReactNode; extra?: ReactNode; style?: CSSProperties }) {
  return (
    <div className="flex items-center justify-between gap-2.5" style={{ marginBottom: 10, ...style }}>
      <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-text-primary)' }}>{children}</div>
      {extra}
    </div>
  )
}
