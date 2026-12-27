// 日志探索器 AI 自然语言翻译横幅、异常聚集洞察 (Outlier Insights) 与 AI 报错摘要卡片
import { useState } from 'react'
import { ArrowRight, ChevronDown, ChevronRight, CircleAlert, TriangleAlert, Undo2, X } from 'lucide-react'
import type {
  LogNLQResponse,
  LogSummarizeResponse,
  OutlierInsight,
} from '../../api/logsTypes'
import { formatNlqTimeRangeLabel } from '../../api/logs'
import { CdsButton, WriteOnly } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Input } from '../../components/ui/input'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { LogAiActionCard, type LogAiExportConfirmPayload } from './LogAiActionCard'

export interface LogNlqBannerProps {
  section?: 'all' | 'top' | 'outliers'
  nlqResult: LogNLQResponse | null
  nlqPreviousQuery: string | null
  nlqRefining?: boolean
  onUndoNlq: () => void
  onRefineNlq: (followUp: string) => Promise<void>
  onDismissNlq: () => void
  outliers: OutlierInsight[]
  onDrillOutlier: (dimension: string, value: string) => void
  summarizeLoading?: boolean
  summaryResult: LogSummarizeResponse | null
  onSummarizeErrors: () => Promise<void>
  onDismissSummary: () => void
  onOpenAiAssistant: (prompt: string) => void
  previewCount?: number
  previewHasMore?: boolean
  previewTotal?: number
  previewLoading?: boolean
  exporting?: boolean
  liveTailActive?: boolean
  onConfirmAiExport?: (payload: LogAiExportConfirmPayload) => Promise<void>
  onTriggerAiLiveTail?: () => void
}

function SparkleIcon() {
  return (
    <svg width={12} height={12} viewBox="0 0 16 16" aria-hidden="true" style={{ flexShrink: 0 }}>
      <path
        d="M8 1.2 9.7 6.3 14.8 8 9.7 9.7 8 14.8 6.3 9.7 1.2 8 6.3 6.3 Z"
        fill="currentColor"
      />
    </svg>
  )
}

export function LogNlqBanner({
  section = 'all',
  nlqResult,
  nlqPreviousQuery,
  nlqRefining = false,
  onUndoNlq,
  onRefineNlq,
  onDismissNlq,
  outliers,
  onDrillOutlier,
  summarizeLoading = false,
  summaryResult,
  onSummarizeErrors,
  onDismissSummary,
  onOpenAiAssistant,
  previewCount = 0,
  previewHasMore = false,
  previewTotal = 0,
  previewLoading = false,
  exporting = false,
  liveTailActive = false,
  onConfirmAiExport,
  onTriggerAiLiveTail,
}: LogNlqBannerProps) {
  const [followUp, setFollowUp] = useState('')
  const [outliersExpanded, setOutliersExpanded] = useState(false)

  const showTop = section === 'all' || section === 'top'
  const showOutliers = section === 'all' || section === 'outliers'
  const hasTop = showTop && Boolean(nlqResult || summaryResult)
  const hasOutliers = showOutliers && outliers.length > 0

  if (!hasTop && !hasOutliers) {
    return null
  }

  const handleRefineSubmit = async () => {
    const trimmed = followUp.trim()
    if (!trimmed || nlqRefining) return
    await onRefineNlq(trimmed)
    setFollowUp('')
  }

  const outlierStrip = hasOutliers && (
    <div className="logs-outlier-strip">
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 8,
          minHeight: 22,
          flexWrap: 'nowrap',
        }}
      >
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 6,
            flex: '1 1 0',
            minWidth: 0,
            overflow: 'hidden',
          }}
        >
          <CdsButton
            variant="ghost"
            size="xxs"
            aria-expanded={outliersExpanded}
            aria-label={outliersExpanded ? '收起异常聚集详情' : '展开异常聚集详情'}
            icon={
              outliersExpanded ? (
                <ChevronDown size={14} aria-hidden="true" />
              ) : (
                <ChevronRight size={14} aria-hidden="true" />
              )
            }
            onClick={() => setOutliersExpanded((v) => !v)}
            style={{ width: 'var(--cds-h-control-xxs)', paddingInline: 0, color: 'var(--cds-error)', flexShrink: 0 }}
          />
          <span
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: 4,
              fontWeight: 600,
              fontSize: 11,
              whiteSpace: 'nowrap',
              flexShrink: 0,
            }}
          >
            <TriangleAlert size={12} aria-hidden="true" />
            <span>异常聚集</span>
            <span className="tabular-nums" style={{ color: 'var(--cds-text-secondary)' }}>
              ({outliers.length})
            </span>
          </span>

          {!outliersExpanded && (
            <>
              {outliers.slice(0, 1).map((item) => {
                const pct = Math.round(item.share * 100)
                return (
                  <SimpleTooltip key={`${item.dimension}:${item.value}`} title={item.message}>
                    <button
                      type="button"
                      onClick={() => onDrillOutlier(item.dimension, item.value)}
                      style={{
                        display: 'inline-flex',
                        alignItems: 'center',
                        gap: 4,
                        maxWidth: '100%',
                        padding: '1px 6px',
                        borderRadius: 'var(--radius-sm)',
                        border: 'none',
                        background: 'var(--cds-surface-2)',
                        boxShadow: 'inset 0 0 0 1px color-mix(in srgb, var(--cds-error) 36%, transparent)',
                        color: 'var(--cds-error)',
                        fontSize: 11,
                        fontWeight: 500,
                        lineHeight: '16px',
                        whiteSpace: 'nowrap',
                        overflow: 'hidden',
                        textOverflow: 'ellipsis',
                        cursor: 'pointer',
                        flexShrink: 0,
                      }}
                    >
                      <span style={{ fontFamily: 'var(--font-anthropic-mono)', overflow: 'hidden', textOverflow: 'ellipsis' }}>
                        {item.dimension}:{item.value}
                      </span>
                      <span className="tabular-nums" style={{ flexShrink: 0 }}>
                        {pct}% ({item.error_count}/{item.total_error_count})
                      </span>
                    </button>
                  </SimpleTooltip>
                )
              })}
              <span
                title={outliers[0].message}
                style={{
                  fontSize: 11,
                  color: 'var(--cds-text-secondary)',
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                  minWidth: 0,
                  flex: '1 1 0',
                }}
              >
                {outliers[0].message}
              </span>
            </>
          )}
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
          <WriteOnly>
            <CdsButton
              variant="brand"
              size="xs"
              icon={<SparkleIcon />}
              loading={summarizeLoading}
              onClick={() => void onSummarizeErrors()}
            >
              AI 摘要报错
            </CdsButton>
          </WriteOnly>
        </div>
      </div>

      {outliersExpanded && (
        <div
          style={{
            marginTop: 6,
            paddingTop: 6,
            paddingLeft: 26,
            borderTop: 'var(--cds-ring-hairline) solid color-mix(in srgb, var(--cds-error) 22%, transparent)',
            display: 'flex',
            flexDirection: 'column',
            gap: 4,
          }}
        >
          {outliers.slice(0, 5).map((item) => {
            const pct = Math.round(item.share * 100)
            return (
              <div
                key={`${item.dimension}:${item.value}`}
                style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}
              >
                <button
                  type="button"
                  onClick={() => onDrillOutlier(item.dimension, item.value)}
                  style={{
                    display: 'inline-flex',
                    alignItems: 'center',
                    gap: 4,
                    padding: '1px 6px',
                    borderRadius: 'var(--radius-sm)',
                    border: 'none',
                    background: 'var(--cds-surface-2)',
                    boxShadow: 'inset 0 0 0 1px color-mix(in srgb, var(--cds-error) 36%, transparent)',
                    color: 'var(--cds-error)',
                    fontSize: 11,
                    fontWeight: 500,
                    cursor: 'pointer',
                  }}
                >
                  <span style={{ fontFamily: 'var(--font-anthropic-mono)' }}>
                    {item.dimension}:{item.value}
                  </span>
                  <span className="tabular-nums">
                    {pct}% ({item.error_count}/{item.total_error_count})
                  </span>
                </button>
                <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{item.message}</span>
              </div>
            )
          })}
        </div>
      )}
    </div>
  )

  if (section === 'outliers') {
    return outlierStrip || null
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', flex: 'none' }}>
      {showTop && nlqResult && (
        <div className="logs-ai-banner" data-cds="Card">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flex: '1 1 320px', minWidth: 0, flexWrap: 'wrap' }}>
            <span className="logs-ai-badge">
              <SparkleIcon />
              <span>AI 翻译</span>
              {nlqResult.model && (
                <span style={{ fontWeight: 400, opacity: 0.8 }}>{nlqResult.model}</span>
              )}
            </span>

            <span style={{ color: 'var(--cds-text-primary)', fontSize: 12, lineHeight: 1.5 }}>
              {nlqResult.explanation}
            </span>

            {(() => {
              const rangeLabel = formatNlqTimeRangeLabel(nlqResult.time_range)
              return rangeLabel ? (
                <Badge size="sm">时间窗: {rangeLabel}</Badge>
              ) : null
            })()}
            {nlqResult.view_mode && (
              <Badge size="sm">视图: {nlqResult.view_mode}</Badge>
            )}

            {nlqResult.warnings?.length > 0 && (
              <SimpleTooltip title={nlqResult.warnings.join('；')}>
                <span
                  style={{
                    display: 'inline-flex',
                    alignItems: 'center',
                    gap: 4,
                    color: 'var(--cds-warning)',
                    fontSize: 11,
                  }}
                >
                  <CircleAlert size={12} aria-hidden="true" />
                  <span>{nlqResult.warnings[0]}</span>
                </span>
              </SimpleTooltip>
            )}
          </div>

          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
            <WriteOnly>
              <div style={{ width: 220 }}>
                <Input
                  size="sm"
                  aria-label="追问微调"
                  placeholder="追问微调，如：排除 health 或仅看 5xx"
                  value={followUp}
                  onChange={(e) => setFollowUp(e.target.value)}
                  onPressEnter={(e) => {
                    e.preventDefault()
                    void handleRefineSubmit()
                  }}
                />
              </div>
              <CdsButton
                variant="brand"
                size="xs"
                loading={nlqRefining}
                disabled={!followUp.trim()}
                onClick={() => void handleRefineSubmit()}
              >
                追问微调
              </CdsButton>
            </WriteOnly>

            <CdsButton
              variant="secondary"
              size="xs"
              icon={<Undo2 size={14} aria-hidden="true" />}
              disabled={nlqPreviousQuery === null}
              onClick={onUndoNlq}
            >
              撤销
            </CdsButton>

            <CdsButton
              variant="ghost"
              size="xs"
              aria-label="关闭 AI 翻译横幅"
              icon={<X size={14} aria-hidden="true" />}
              onClick={onDismissNlq}
              style={{ width: 'var(--cds-h-control--xs)', paddingInline: 0 }}
            />
          </div>
        </div>
      )}

      {showTop && nlqResult && nlqResult.action && nlqResult.action !== 'query' && (
        <LogAiActionCard
          nlqResult={nlqResult}
          previewCount={previewCount}
          previewHasMore={previewHasMore}
          previewTotal={previewTotal}
          previewLoading={previewLoading}
          exporting={exporting}
          summarizeLoading={summarizeLoading}
          liveTailActive={liveTailActive}
          onConfirmExport={onConfirmAiExport}
          onTriggerSummarize={onSummarizeErrors}
          onTriggerLiveTail={onTriggerAiLiveTail}
        />
      )}

      {outlierStrip}

      {showTop && summaryResult && (
        <div className="logs-ai-summary-card">
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: 10,
              flexWrap: 'wrap',
              marginBottom: 8,
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
              <span className="logs-ai-badge">
                <SparkleIcon />
                <span>AI 报错摘要</span>
                {summaryResult.model && (
                  <span style={{ fontWeight: 400, opacity: 0.8 }}>{summaryResult.model}</span>
                )}
              </span>
              <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>
                已分析 {summaryResult.analyzed_count} 条异常日志样本
              </span>
            </div>

            <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
              <WriteOnly>
                <CdsButton
                  variant="brand"
                  size="xs"
                  icon={<ArrowRight size={14} aria-hidden="true" />}
                  iconPosition="right"
                  onClick={() => onOpenAiAssistant(summaryResult.deep_dive_prompt)}
                >
                  转入知微工作台深入诊断
                </CdsButton>
              </WriteOnly>
              <CdsButton
                variant="ghost"
                size="xs"
                aria-label="关闭 AI 报错摘要"
                icon={<X size={14} aria-hidden="true" />}
                onClick={onDismissSummary}
                style={{ width: 'var(--cds-h-control--xs)', paddingInline: 0 }}
              />
            </div>
          </div>

          <div
            style={{
              fontSize: 13,
              lineHeight: 1.6,
              color: 'var(--cds-text-primary)',
              marginBottom: summaryResult.suggestions.length > 0 || summaryResult.top_patterns.length > 0 ? 8 : 0,
            }}
          >
            {summaryResult.summary}
          </div>

          {summaryResult.suggestions.length > 0 && (
            <ul
              style={{
                margin: '0 0 8px',
                paddingLeft: 18,
                fontSize: 12,
                lineHeight: 1.6,
                color: 'var(--cds-text-secondary)',
              }}
            >
              {summaryResult.suggestions.map((sug, idx) => (
                <li key={idx}>{sug}</li>
              ))}
            </ul>
          )}

          {summaryResult.top_patterns.length > 0 && (
            <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 6 }}>
              <span style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>高频异常模式：</span>
              {summaryResult.top_patterns.map((pat, idx) => (
                <code
                  key={idx}
                  style={{
                    padding: '2px 6px',
                    borderRadius: 'var(--radius-sm)',
                    background: 'var(--cds-surface-3)',
                    color: 'var(--cds-text-secondary)',
                    fontFamily: 'var(--font-anthropic-mono)',
                    fontSize: 11,
                  }}
                >
                  {pat}
                </code>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  )
}
