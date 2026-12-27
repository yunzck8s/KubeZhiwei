// Adapted from React Bits Micro `ContextMeter` onto KubeZhiwei CDS 4.0 tokens.
// Renders honest 4-segment token breakdown (cacheRead, cacheWrite, input, output)
// plus optional auto-compact threshold ruler.
import { cn } from '../../lib/cn'

export interface ContextMeterSegment {
  key: 'cacheRead' | 'cacheWrite' | 'input' | 'output'
  label: string
  tokens: number
  colorVar: string
}

export interface ContextMeterProps {
  total: number
  maxTokens: number
  segments: readonly ContextMeterSegment[]
  autoCompactThreshold?: number
  className?: string
}

export function ContextMeter({
  total,
  maxTokens,
  segments,
  autoCompactThreshold,
  className,
}: ContextMeterProps) {
  const safeMax = maxTokens > 0 ? maxTokens : Math.max(total, 1)
  const thresholdPct =
    typeof autoCompactThreshold === 'number' && autoCompactThreshold > 0 && autoCompactThreshold <= 1
      ? autoCompactThreshold * 100
      : undefined

  return (
    <div
      data-cds="ContextMeter"
      className={cn('relative h-2 w-full rounded-full bg-[var(--cds-alpha-2)]', className)}
      role="meter"
      aria-valuemin={0}
      aria-valuemax={safeMax}
      aria-valuenow={Math.min(total, safeMax)}
      aria-label="上下文窗口用量分段"
    >
      <div className="flex h-full w-full overflow-hidden rounded-full">
        {segments.map((seg) => {
          const pct = Math.max(0, Math.min(100, (seg.tokens / safeMax) * 100))
          if (pct <= 0) return null
          return (
            <span
              key={seg.key}
              title={`${seg.label}: ${seg.tokens.toLocaleString()}`}
              className="h-full shrink-0 transition-[width] duration-200 motion-reduce:transition-none"
              style={{
                width: `${pct.toFixed(2)}%`,
                backgroundColor: seg.colorVar,
              }}
            />
          )
        })}
      </div>
      {thresholdPct !== undefined && (
        <span
          aria-hidden="true"
          title={`自动压缩阈值 ${Math.round(thresholdPct)}%`}
          className="absolute -top-0.5 -bottom-0.5 w-[1.5px] -translate-x-1/2 rounded-[1px] bg-[var(--cds-text-secondary)]"
          style={{ left: `${Math.min(99, Math.max(1, thresholdPct))}%` }}
        />
      )}
    </div>
  )
}
