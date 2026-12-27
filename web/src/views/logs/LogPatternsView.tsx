// 统一日志探索器 —— Drain 日志模板聚类视图与右侧模式详情检查器（CDS 2.0）
import { Fragment, useMemo } from 'react'
import { X } from 'lucide-react'
import type { LogPatternItem, LogPatternToken, UnifiedPatternsResponse } from '../../api/logsTypes'
import {
  CdsButton,
  CdsMetaGrid,
  CopyButton,
  EmptyState,
  ErrorState,
  SkeletonBlock,
} from '../../components/ui'
import type { CdsMetaItem } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { SimpleTooltip } from '../../components/ui/tooltip'

export interface LogPatternsViewProps {
  data: UnifiedPatternsResponse | null
  loading: boolean
  error?: string | null
  selectedPatternId?: string | null
  onSelectPattern: (p: LogPatternItem) => void
  onOnlyPattern: (p: LogPatternItem) => void
  onExcludePattern: (p: LogPatternItem) => void
}

export interface LogPatternInspectorProps {
  pattern: LogPatternItem
  onFilterSlotValue: (val: string) => void
  onOnlyPattern: (p: LogPatternItem) => void
  onExcludePattern: (p: LogPatternItem) => void
  onClose: () => void
}

function renderPatternTokens(pattern: LogPatternItem, onSlotClick?: (tok: LogPatternToken) => void) {
  if (pattern.tokens && pattern.tokens.length > 0) {
    return pattern.tokens.map((tok, idx) => {
      if (!tok.is_var) {
        return <span key={`st-${idx}`}>{tok.text} </span>
      }
      const topPreview =
        tok.top_values && tok.top_values.length > 0
          ? `高频值: ${tok.top_values.slice(0, 3).map((v) => `${v.value} (${v.count})`).join(', ')}`
          : '动态变量槽位'
      return (
        <Fragment key={`var-${idx}`}>
          <SimpleTooltip title={topPreview}>
            <span
              className="logs-pattern-var"
              onClick={
                onSlotClick
                  ? (e) => {
                      e.stopPropagation()
                      onSlotClick(tok)
                    }
                  : undefined
              }
            >
              {tok.text || '<*>'}
            </span>
          </SimpleTooltip>{' '}
        </Fragment>
      )
    })
  }
  const parts = pattern.template.split(/(<\*>|\*)/g)
  return parts.map((part, idx) =>
    part === '<*>' || part === '*' ? (
      <span key={idx} className="logs-pattern-var">
        {part}
      </span>
    ) : (
      <span key={idx}>{part}</span>
    ),
  )
}

function StatusMicroBar({ statusCounts, total }: { statusCounts: Record<string, number>; total: number }) {
  const err = statusCounts.error ?? 0
  const warn = statusCounts.warn ?? 0
  const info = (statusCounts.info ?? 0) + (statusCounts.ok ?? 0)
  const denom = Math.max(1, err + warn + info, total)
  const errPct = (err / denom) * 100
  const warnPct = (warn / denom) * 100
  const infoPct = (info / denom) * 100

  return (
    <SimpleTooltip title={`ERROR ${err} · WARN ${warn} · INFO/OK ${info}`}>
      <div
        style={{
          display: 'flex',
          width: '100%',
          height: 5,
          borderRadius: 999,
          overflow: 'hidden',
          background: 'var(--cds-alpha-2)',
        }}
      >
        {err > 0 && <span style={{ width: `${errPct}%`, background: 'var(--cds-error)' }} />}
        {warn > 0 && <span style={{ width: `${warnPct}%`, background: 'var(--cds-warning)' }} />}
        {info > 0 && <span style={{ width: `${infoPct}%`, background: 'var(--cds-info)' }} />}
      </div>
    </SimpleTooltip>
  )
}

export function LogPatternsView({
  data,
  loading,
  error,
  selectedPatternId,
  onSelectPattern,
  onOnlyPattern,
  onExcludePattern,
}: LogPatternsViewProps) {
  const sortedPatterns = useMemo(
    () => (data?.patterns ?? []).toSorted((a, b) => b.count - a.count),
    [data?.patterns],
  )

  if (error && !data) {
    return (
      <div style={{ padding: 16 }}>
        <ErrorState message={error} />
      </div>
    )
  }

  if (loading && !data) {
    return (
      <div style={{ padding: 16 }}>
        <SkeletonBlock rows={6} label="正在聚类日志模板模式…" />
      </div>
    )
  }

  if (!data || sortedPatterns.length === 0) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0 }}>
        {error && data && (
          <div style={{ padding: '10px 14px 0', flexShrink: 0 }}>
            <Alert tone="error" showIcon title={error} style={{ marginBottom: 10 }} />
          </div>
        )}
        <EmptyState variant="logs" title="暂无可聚类日志模式" hint="当前窗口样本不足，尝试放宽时间范围或检索条件" />
      </div>
    )
  }

  const maxRatio = Math.max(...sortedPatterns.map((p) => p.ratio), 0.01)

  return (
    <div style={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0 }}>
      {error && (
        <div style={{ padding: '10px 14px 0', flexShrink: 0 }}>
          <Alert tone="error" showIcon title={error} style={{ marginBottom: 10 }} />
        </div>
      )}
      {/* 聚类采样统计头 */}
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 10,
          padding: '8px 14px',
          background: 'var(--cds-surface-3)',
          borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          fontSize: 12,
          color: 'var(--cds-text-secondary)',
          flexShrink: 0,
        }}
      >
        <span className="tabular-nums">
          共聚出 <span style={{ fontWeight: 600, color: 'var(--cds-text-primary)' }}>{sortedPatterns.length}</span> 类模式 · 基于采样{' '}
          <span style={{ fontWeight: 600, color: 'var(--cds-text-primary)' }}>{data.total_sampled}</span> 条日志
        </span>
        {data.truncated && (
          <Badge tone="warning" size="sm">
            样本已截断
          </Badge>
        )}
      </div>

      {/* 降序模式列表 */}
      <div className="cds-scroll-mask-y" style={{ flex: 1, minHeight: 0, overflowY: 'auto' }}>
        {sortedPatterns.map((pattern) => {
          const isSelected = selectedPatternId === pattern.pattern_id
          const pct = (pattern.ratio * 100).toFixed(1)
          const relPct = Math.min(100, Math.max(4, (pattern.ratio / maxRatio) * 100))

          return (
            <div
              key={pattern.pattern_id}
              onClick={() => onSelectPattern(pattern)}
              style={{
                display: 'flex',
                alignItems: 'flex-start',
                gap: 14,
                padding: '10px 14px',
                borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
                borderLeft: isSelected ? '3px solid var(--cds-interact)' : '3px solid transparent',
                background: isSelected ? 'var(--cds-tint-interact)' : 'transparent',
                cursor: 'pointer',
                transition: 'background-color var(--cds-dur-fast) var(--cds-ease-swift)',
              }}
            >
              {/* 命中计数 + 占比条 + 状态微条 */}
              <div style={{ width: 132, flexShrink: 0, display: 'flex', flexDirection: 'column', gap: 5 }}>
                <div style={{ display: 'flex', alignItems: 'baseline', justifyContent: 'space-between', gap: 6 }}>
                  <span
                    className="tabular-nums"
                    style={{
                      fontSize: 13,
                      fontWeight: 600,
                      fontFamily: 'var(--font-anthropic-mono)',
                      color: 'var(--cds-text-primary)',
                    }}
                  >
                    {pattern.count.toLocaleString()}
                  </span>
                  <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                    {pct}%
                  </span>
                </div>
                <div style={{ height: 4, borderRadius: 999, background: 'var(--cds-alpha-2)', overflow: 'hidden' }}>
                  <div style={{ width: `${relPct}%`, height: '100%', background: 'var(--cds-interact)', borderRadius: 999 }} />
                </div>
                <StatusMicroBar statusCounts={pattern.status_counts} total={pattern.count} />
              </div>

              {/* 模式模板正文 */}
              <div style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column', gap: 4 }}>
                <div
                  style={{
                    fontFamily: 'var(--font-anthropic-mono)',
                    fontSize: 12,
                    lineHeight: 1.6,
                    color: 'var(--cds-text-primary)',
                    wordBreak: 'break-word',
                  }}
                >
                  {renderPatternTokens(pattern)}
                </div>
                <div style={{ fontSize: 11, color: 'var(--cds-text-muted)', display: 'flex', gap: 10, flexWrap: 'wrap' }}>
                  {pattern.sample.service && <span>service: {pattern.sample.service}</span>}
                  {pattern.sample.target && <span>target: {pattern.sample.target}</span>}
                </div>
              </div>

              {/* 快速过滤动作 */}
              <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
                <CdsButton
                  variant="tinted"
                  size="xs"
                  onClick={(e) => {
                    e.stopPropagation()
                    onOnlyPattern(pattern)
                  }}
                >
                  仅看此模式
                </CdsButton>
                <CdsButton
                  variant="secondary"
                  size="xs"
                  onClick={(e) => {
                    e.stopPropagation()
                    onExcludePattern(pattern)
                  }}
                >
                  排除此模式
                </CdsButton>
              </div>
            </div>
          )
        })}
      </div>
    </div>
  )
}

export function LogPatternInspector({
  pattern,
  onFilterSlotValue,
  onOnlyPattern,
  onExcludePattern,
  onClose,
}: LogPatternInspectorProps) {
  const statusItems = useMemo<CdsMetaItem[]>(() => {
    const entries = Object.entries(pattern.status_counts ?? {}).toSorted(([a], [b]) => a.localeCompare(b))
    return [
      { key: 'total', label: '命中总数', value: pattern.count.toLocaleString(), mono: true },
      { key: 'ratio', label: '样本占比', value: `${(pattern.ratio * 100).toFixed(2)}%`, mono: true },
      ...entries.map(([k, v]) => ({
        key: `st-${k}`,
        label: `状态 · ${k.toUpperCase()}`,
        value: v.toLocaleString(),
        mono: true,
      })),
    ]
  }, [pattern])

  const varSlots = useMemo(
    () => (pattern.tokens ?? []).filter((t) => t.is_var && t.top_values && t.top_values.length > 0),
    [pattern.tokens],
  )

  return (
    <div
      data-cds="SplitInspector"
      style={{
        display: 'flex',
        flexDirection: 'column',
        height: '100%',
        minHeight: 0,
        background: 'var(--cds-surface-2)',
        overflow: 'hidden',
      }}
    >
      {/* 头部 */}
      <div
        style={{
          padding: '10px 14px',
          borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 8,
          background: 'var(--cds-surface-2)',
          flexShrink: 0,
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
          <span style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-text-primary)' }}>
            模式详情
          </span>
          <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
            {pattern.count.toLocaleString()} 条 ({(pattern.ratio * 100).toFixed(1)}%)
          </span>
        </div>
        <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
          <CdsButton variant="tinted" size="xs" onClick={() => onOnlyPattern(pattern)}>
            仅看此模式
          </CdsButton>
          <CdsButton variant="secondary" size="xs" onClick={() => onExcludePattern(pattern)}>
            排除此模式
          </CdsButton>
          <CdsButton
            variant="ghost"
            size="xs"
            aria-label="关闭模式详情"
            icon={<X size={14} aria-hidden="true" />}
            onClick={onClose}
            style={{ width: 'var(--cds-h-control--xs)', paddingInline: 0 }}
          />
        </div>
      </div>

      {/* 主体内容 */}
      <div
        className="cds-scroll-mask-y"
        style={{
          flex: 1,
          minHeight: 0,
          overflowY: 'auto',
          padding: 14,
          display: 'flex',
          flexDirection: 'column',
          gap: 14,
        }}
      >
        <div className="cds-copy-area">
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 6 }}>
            <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-tertiary)' }}>
              聚类模板 (Pattern Template)
            </span>
            <CopyButton text={pattern.template} size="xxs" iconOnly revealOnHover title="复制模板" />
          </div>
          <div
            className="cds-subcard"
            style={{
              padding: '10px 12px',
              fontFamily: 'var(--font-anthropic-mono)',
              fontSize: 12,
              lineHeight: 1.65,
              color: 'var(--cds-text-primary)',
              wordBreak: 'break-word',
            }}
          >
            {renderPatternTokens(pattern)}
          </div>
        </div>

        <CdsMetaGrid items={statusItems} columns={2} size="sm" />

        {/* 各变量槽位 Top 值分布 */}
        <div>
          <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-tertiary)', marginBottom: 8 }}>
            动态槽位取值分布（点击值立即过滤）
          </div>
          {varSlots.length === 0 ? (
            <div style={{ fontSize: 12, color: 'var(--cds-text-muted)' }}>
              该模式未包含可枚举的变量槽位取值
            </div>
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
              {varSlots.map((slot) => {
                const maxValCount = Math.max(...slot.top_values.map((v) => v.count), 1)
                return (
                  <div key={slot.slot_index} className="cds-subcard" style={{ padding: '10px 12px' }}>
                    <div
                      className="tabular-nums"
                      style={{ fontSize: 11, fontWeight: 600, color: 'var(--cds-text-tertiary)', marginBottom: 6 }}
                    >
                      槽位 #{slot.slot_index + 1} · {slot.text || '<*>'}
                    </div>
                    <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                      {slot.top_values.map((tv) => {
                        const pct = Math.min(100, Math.max(4, (tv.count / maxValCount) * 100))
                        return (
                          <SimpleTooltip key={tv.value} title={`点击加入过滤条件 "${tv.value}"`}>
                            <button
                              type="button"
                              onClick={() => onFilterSlotValue(tv.value)}
                              style={{
                                display: 'flex',
                                flexDirection: 'column',
                                gap: 3,
                                width: '100%',
                                border: 'none',
                                borderRadius: 'var(--radius-sm)',
                                padding: '4px 6px',
                                background: 'transparent',
                                textAlign: 'left',
                                cursor: 'pointer',
                              }}
                              className="cds-hover-ghost"
                            >
                              <div style={{ display: 'flex', justifyContent: 'space-between', gap: 8, width: '100%' }}>
                                <span
                                  style={{
                                    fontFamily: 'var(--font-anthropic-mono)',
                                    fontSize: 12,
                                    color: 'var(--cds-interact-text)',
                                    overflow: 'hidden',
                                    textOverflow: 'ellipsis',
                                    whiteSpace: 'nowrap',
                                  }}
                                >
                                  {tv.value}
                                </span>
                                <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', flexShrink: 0 }}>
                                  {tv.count}
                                </span>
                              </div>
                              <div style={{ height: 4, width: '100%', borderRadius: 999, background: 'var(--cds-alpha-2)', overflow: 'hidden' }}>
                                <div style={{ width: `${pct}%`, height: '100%', borderRadius: 999, background: 'var(--cds-interact)' }} />
                              </div>
                            </button>
                          </SimpleTooltip>
                        )
                      })}
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </div>

        {/* 代表性样本日志 */}
        <div className="cds-copy-area">
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 6 }}>
            <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-tertiary)' }}>
              代表性日志样本
            </span>
            <CopyButton text={pattern.sample.message} size="xxs" iconOnly revealOnHover title="复制样本正文" />
          </div>
          <CdsMetaGrid
            size="sm"
            columns={2}
            style={{ marginBottom: 8 }}
            items={[
              { key: 'ts', label: '时间', value: pattern.sample.timestamp || '—', mono: true },
              { key: 'svc', label: '服务', value: pattern.sample.service || '—', mono: true },
              { key: 'target', label: '目标', value: pattern.sample.target || pattern.sample.host || '—', mono: true, span: 2 },
            ]}
          />
          <pre
            className="logs-json-sandbox overflow-wrap-anywhere"
            style={{ whiteSpace: 'pre-wrap', lineHeight: 1.6 }}
          >
            {pattern.sample.message}
          </pre>
        </div>
      </div>
    </div>
  )
}
