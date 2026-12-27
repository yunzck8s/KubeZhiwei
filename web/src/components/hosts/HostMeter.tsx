import { Mono, ProgressBar } from '../ui'
import { levelColor } from '../../lib/metrics'

export function HostMeter({ pct, foot }: { pct?: number; foot: string }) {
  const validPct = pct != null && pct > 0 ? Math.round(pct) : undefined
  return (
    <div>
      <span style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
        <ProgressBar
          pct={validPct ?? 0}
          color={validPct != null ? levelColor(validPct, true) : 'var(--cds-border)'}
          height={7}
        />
        <span
          className="tabular-nums"
          style={{
            width: 36,
            textAlign: 'right',
            fontSize: 12,
            fontWeight: 600,
            color: validPct != null ? undefined : 'var(--cds-text-muted)',
          }}
        >
          {validPct != null ? `${validPct}%` : '—'}
        </span>
      </span>
      <Mono style={{ display: 'block', fontSize: 11, color: 'var(--cds-text-tertiary)', fontWeight: 400, marginTop: 3 }}>
        {foot}
      </Mono>
    </div>
  )
}
