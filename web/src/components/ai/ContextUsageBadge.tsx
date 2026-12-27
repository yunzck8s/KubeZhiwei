// 会话上下文窗口用量指示器 (ContextUsageBadge) · Antigravity 风格
// 置于底栏「帮我批准」左侧，遵守 1-Border Rule（无边框幽灵胶囊 + 14px 圆环指示 + @base-ui/react/popover）
import { Popover } from '@base-ui/react/popover'
import { ContextMeter } from '../motion/ContextMeter'
import type { TokenUsageMetrics } from './ModelSwitcherPopover'
import { PickerDivider } from './PickerPrimitives'
import { computeContextUsageSummary, fmtTokenCount } from '../../lib/sessionListModel'

function TokenRingGauge({ ratio }: { ratio: number }) {
  const clamped = Math.max(0, Math.min(1, ratio))
  const r = 9.5
  const circumference = 2 * Math.PI * r
  const dashoffset = circumference * (1 - clamped)
  const isCritical = clamped > 0.9
  const isWarn = clamped > 0.75
  const strokeColor = isCritical
    ? 'var(--cds-error)'
    : isWarn
      ? 'var(--cds-warning)'
      : 'var(--cds-interact)'

  return (
    <svg
      width={14}
      height={14}
      viewBox="0 0 24 24"
      className={isCritical ? 'cds-context-ring-critical' : undefined}
      aria-hidden="true"
      style={{
        flexShrink: 0,
        display: 'block',
      }}
    >
      <g transform="rotate(-90 12 12)">
        <circle
          cx="12"
          cy="12"
          r={r}
          fill="none"
          stroke="color-mix(in srgb, var(--cds-text-muted) 28%, transparent)"
          strokeWidth="2.8"
        />
        {clamped > 0 && (
          <circle
            cx="12"
            cy="12"
            r={r}
            fill="none"
            stroke={strokeColor}
            strokeWidth="2.8"
            strokeLinecap="round"
            strokeDasharray={circumference}
            strokeDashoffset={dashoffset}
            style={{ transition: 'stroke-dashoffset 260ms var(--cds-ease-swift), stroke 200ms ease' }}
          />
        )}
      </g>
    </svg>
  )
}

export function ContextUsageBadge({
  usageMetrics,
  contextWindowLimit,
  side = 'top',
  onNewSession,
}: {
  usageMetrics: TokenUsageMetrics
  contextWindowLimit?: number
  side?: 'top' | 'bottom'
  onNewSession?: () => void
}) {
  const {
    contextWindow,
    contextTokens,
    usageRatio,
    totalTokens,
    totalPromptTokens,
    cacheHitRate,
    pctLabel,
    isContextWarn,
    isContextCritical,
  } = computeContextUsageSummary(usageMetrics, contextWindowLimit)

  const hasUsage =
    contextTokens !== undefined ||
    (usageMetrics.contextPercentage !== undefined && usageMetrics.contextPercentage > 0)
  const displayPct = hasUsage ? pctLabel : '0%'
  const usedTokens = contextTokens ?? 0
  const remainingTokens = Math.max(0, contextWindow - usedTokens)
  const barColor = isContextCritical
    ? 'var(--cds-error)'
    : isContextWarn
      ? 'var(--cds-warning)'
      : 'var(--cds-interact)'
  const compactMarkerPct =
    usageMetrics.autoCompactThreshold !== undefined &&
    usageMetrics.autoCompactThreshold > 0 &&
    contextWindow > 0
      ? Math.max(2, Math.min(98, (usageMetrics.autoCompactThreshold / contextWindow) * 100))
      : null

  const segments = [
    { key: 'cacheRead', label: '缓存命中', count: usageMetrics.cacheReadTokens, color: 'var(--cds-success)' },
    { key: 'cacheWrite', label: '缓存写入', count: usageMetrics.cacheWriteTokens, color: 'var(--cds-info)' },
    { key: 'input', label: '输入用量', count: usageMetrics.inputTokens, color: 'var(--cds-text-secondary)' },
    { key: 'output', label: '输出用量', count: usageMetrics.outputTokens, color: 'var(--cds-warning)' },
  ]

  return (
    <Popover.Root>
      <Popover.Trigger
        type="button"
        openOnHover
        delay={180}
        closeDelay={120}
        data-cds="ContextUsageBadge"
        className="cds-context-badge-btn tabular-nums"
        aria-label={`上下文窗口占用 ${displayPct} (${fmtTokenCount(usedTokens)} / ${fmtTokenCount(contextWindow)})`}
      >
        <TokenRingGauge ratio={usageRatio} />
        <span
          className="ai-hide-mobile"
          style={{
            color: isContextCritical
              ? 'var(--cds-error)'
              : isContextWarn
                ? 'var(--cds-warning)'
                : hasUsage
                  ? 'var(--cds-text-secondary)'
                  : 'var(--cds-text-tertiary)',
          }}
        >
          {displayPct}
        </span>
      </Popover.Trigger>

      <Popover.Portal>
        <Popover.Positioner
          side={side}
          align="end"
          sideOffset={8}
          collisionPadding={10}
          collisionAvoidance={{ side: 'flip', align: 'shift', fallbackAxisSide: 'none' }}
          className="cds-base-positioner"
        >
          <Popover.Popup className="cds-base-popup cds-context-popover tabular-nums">
            <div className="cds-context-header-row">
              <span className="cds-context-title">上下文窗口</span>
              <span
                className="cds-context-pct"
                style={{
                  color: isContextCritical
                    ? 'var(--cds-error)'
                    : isContextWarn
                      ? 'var(--cds-warning)'
                      : 'var(--cds-text-primary)',
                }}
              >
                {displayPct}
              </span>
            </div>

            <div className="mb-1.5">
              <ContextMeter
                total={usedTokens}
                maxTokens={contextWindow}
                autoCompactThreshold={
                  usageMetrics.autoCompactThreshold && contextWindow > 0
                    ? usageMetrics.autoCompactThreshold / contextWindow
                    : undefined
                }
                segments={[
                  { key: 'cacheRead', label: '缓存读取', tokens: usageMetrics.cacheReadTokens ?? 0, colorVar: 'var(--cds-success)' },
                  { key: 'cacheWrite', label: '缓存写入', tokens: usageMetrics.cacheWriteTokens ?? 0, colorVar: 'var(--cds-info)' },
                  { key: 'input', label: '新增输入', tokens: usageMetrics.inputTokens ?? 0, colorVar: 'var(--cds-interact)' },
                  { key: 'output', label: '模型输出', tokens: usageMetrics.outputTokens ?? 0, colorVar: 'var(--cds-clay)' },
                ]}
              />
            </div>
            <div
              className="cds-context-bar-track sr-only"
              role="progressbar"
              aria-label="上下文窗口占用比例"
              aria-valuenow={Math.round(usageRatio * 100)}
              aria-valuemin={0}
              aria-valuemax={100}
            >
              <div
                className="cds-context-bar-fill"
                style={{
                  width: `${Math.round(usageRatio * 1000) / 10}%`,
                  background: barColor,
                }}
              />
              {compactMarkerPct !== null && (
                <span
                  aria-hidden="true"
                  className="cds-context-bar-marker"
                  style={{ left: `${compactMarkerPct}%` }}
                />
              )}
            </div>

            <div className="cds-context-token-summary">
              <span>
                {fmtTokenCount(usedTokens)} / {fmtTokenCount(contextWindow)} tokens
              </span>
              <span>剩余 {fmtTokenCount(remainingTokens)}</span>
            </div>

            <PickerDivider />

            {!hasUsage && totalTokens === 0 ? (
              <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', lineHeight: 1.4 }}>
                新会话就绪 · 上下文上限 {fmtTokenCount(contextWindow)}
              </div>
            ) : (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 5 }}>
                {usageMetrics.autoCompactThreshold !== undefined && usageMetrics.autoCompactThreshold > 0 && (
                  <div className="cds-context-stat-row">
                    <span>自动压缩阈值</span>
                    <span>{fmtTokenCount(usageMetrics.autoCompactThreshold)}</span>
                  </div>
                )}

                {totalPromptTokens > 0 && (
                  <div className="cds-context-stat-row">
                    <span>累计缓存命中</span>
                    <span>
                      {cacheHitRate.toFixed(1)}% ({fmtTokenCount(usageMetrics.cacheReadTokens)})
                    </span>
                  </div>
                )}

                {totalTokens > 0 && (
                  <div className="cds-context-breakdown-grid">
                    {segments.map((s) => (
                      <div key={s.key} className="cds-context-breakdown-cell">
                        <span style={{ display: 'inline-flex', alignItems: 'center', gap: 4 }}>
                          <span style={{ width: 6, height: 6, borderRadius: '50%', background: s.color }} />
                          {s.label}
                        </span>
                        <span style={{ color: 'var(--cds-text-secondary)' }}>{fmtTokenCount(s.count)}</span>
                      </div>
                    ))}
                  </div>
                )}

                {usageMetrics.contextCategories && usageMetrics.contextCategories.length > 0 && (
                  <div className="cds-context-category-list">
                    {usageMetrics.contextCategories.map((cat) => (
                      <div key={cat.name} className="cds-context-stat-row">
                        <span style={{ color: 'var(--cds-text-tertiary)' }}>{cat.name}</span>
                        <span>{fmtTokenCount(cat.tokens)}</span>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            )}

            {isContextWarn && (
              <div
                style={{
                  marginTop: 6,
                  padding: '5px 8px',
                  borderRadius: 6,
                  background: isContextCritical ? 'var(--cds-tint-error)' : 'var(--cds-tint-warning)',
                  color: isContextCritical ? 'var(--cds-error)' : 'var(--cds-warning)',
                  fontSize: 11,
                  lineHeight: 1.4,
                }}
              >
                <div>
                  {isContextCritical
                    ? '已超 90%，继续对话将由引擎自动压缩上下文'
                    : '上下文已占用超过 75%，后续可能触发自动压缩'}
                </div>
                {onNewSession && (
                  <button
                    type="button"
                    onClick={onNewSession}
                    className="mt-1 inline-flex items-center rounded-[5px] border-0 bg-[var(--cds-surface-2)] px-2 py-0.5 text-[11px] font-medium text-[var(--cds-text-primary)] hover:bg-[var(--cds-surface-3)] cursor-pointer"
                  >
                    新建空白会话 (/new)
                  </button>
                )}
              </div>
            )}
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}
