// 3.2 思考折叠状态机 (ThinkingAccordion) · Open Claude UI (CDS 2.0)
// 流式思考期间自动展开（尊重用户手动折叠锁与人工上滚阅读锁），完成后平滑收起为「已深度思考 X.Xs · N 字」；
// 移除中文伪斜体发虚样式，采用语义化按钮与矢量箭头。
import { memo, useEffect, useMemo, useState } from 'react'
import { Check, ChevronRight, Copy } from 'lucide-react'
import { copyTextToClipboard } from '../../lib/clipboard'
import { sanitizeThinking } from '../../lib/thinkingSanitize'
import { useZhiweiClock } from '../../lib/zhiweiClock'
import { useClaudeScrollPinning } from '../../hooks/useClaudeScrollPinning'
import { StreamdownMessage } from '../../features/zhiwei/StreamdownMessage'
import { Markdown } from '../Markdown'
import { ProgressiveBlur } from '../motion/ProgressiveBlur'
import { ThoughtLine } from '../motion/ThoughtLine'
import { CdsButton, StatusDot } from '../ui'
import { ShimmerText } from './AiMotionPrimitives'

function formatDurationSec(ms: number): string {
  const sec = Math.max(0.1, ms / 1000)
  return sec < 10 ? `${sec.toFixed(1)}s` : `${Math.round(sec)}s`
}

function extractLastThinkingLine(raw: string): string {
  const lines = raw
    .split('\n')
    .map((l) => l.replace(/^[#>*`-\s]+/, '').trim())
    .filter(Boolean)
  const last = lines[lines.length - 1] ?? ''
  return last.length > 64 ? `${last.slice(0, 64)}…` : last
}

function extractRecentThinkingPreview(raw: string): string {
  const lines = raw
    .split('\n')
    .map((l) => l.replace(/^[#>*`-\s]+/, '').trim())
    .filter(Boolean)
  if (lines.length === 0) return ''
  return lines.slice(-2).join(' ')
}

export const ThinkingAccordion = memo(function ThinkingAccordion({
  text,
  isThinkingLive = false,
  turnStreaming = false,
  showCompactPreview = true,
  compact = false,
  thinkingSince,
  thinkingDurationMs = 0,
}: {
  text: string
  isThinkingLive?: boolean
  turnStreaming?: boolean
  showCompactPreview?: boolean
  compact?: boolean
  thinkingSince?: number
  thinkingDurationMs?: number
}) {
  const [manual, setManual] = useState<boolean | null>(null)
  const open = manual ?? isThinkingLive
  const [copied, setCopied] = useState(false)
  const nowMs = useZhiweiClock(Boolean(isThinkingLive), 200)
  const { containerProps, scrollToBottom, onItemAppended } = useClaudeScrollPinning({
    threshold: 32,
    listenForKeys: isThinkingLive && open,
  })

  useEffect(() => {
    if (isThinkingLive) scrollToBottom()
  }, [isThinkingLive, thinkingSince, scrollToBottom])

  const trimmed = sanitizeThinking(text, { live: isThinkingLive })

  // 流式思考展开期间仅当用户未主动向上滚动阅读时跟随到底部
  useEffect(() => {
    if (isThinkingLive && open) onItemAppended(0)
  }, [trimmed, isThinkingLive, open, onItemAppended])

  const lastLinePreview = useMemo(() => extractLastThinkingLine(trimmed), [trimmed])
  const recentTwoLinePreview = useMemo(() => extractRecentThinkingPreview(trimmed), [trimmed])

  if (!trimmed) return null

  const activeSegmentMs = isThinkingLive && thinkingSince ? Math.max(0, nowMs - thinkingSince) : 0
  const totalMs = thinkingDurationMs + activeSegmentMs
  const compactPreviewOpen =
    !compact && !open && Boolean(recentTwoLinePreview) && ((turnStreaming && showCompactPreview) || isThinkingLive)

  const headerLabel = compact
    ? isThinkingLive
      ? `中间分析思考… ${totalMs >= 100 ? formatDurationSec(totalMs) : ''}`.trim()
      : totalMs > 0
        ? `中间分析思考 ${formatDurationSec(totalMs)}`
        : '中间分析思考'
    : isThinkingLive
      ? `思考中… ${totalMs >= 100 ? formatDurationSec(totalMs) : ''}`.trim()
      : totalMs > 0
        ? `已深度思考 ${formatDurationSec(totalMs)}`
        : '已深度思考'

  const copyAsQuote = async () => {
    const quoted = trimmed
      .split('\n')
      .map((line) => `> ${line}`)
      .join('\n')
    const ok = await copyTextToClipboard(quoted)
    if (ok) {
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    }
  }

  return (
    <div
      data-cds="ThinkingAccordion"
      className="zw-think"
      data-live={isThinkingLive ? 'true' : undefined}
      data-open={open ? 'true' : undefined}
      style={{ margin: compact ? '2px 0' : '4px 0 10px' }}
    >
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setManual(!open)}
        className="zw-think-trigger"
        style={{
          padding: compact ? '3px 10px 3px 8px' : '5px 12px 5px 9px',
          fontSize: compact ? 12 : 13,
        }}
      >
        {isThinkingLive ? <ThoughtLine active /> : <StatusDot color="var(--cds-text-tertiary)" />}
        <span className="tabular-nums" style={{ flexShrink: 0 }}>
          <ShimmerText active={isThinkingLive}>{headerLabel}</ShimmerText>
        </span>
        <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', flexShrink: 0 }}>
          · {trimmed.length} 字
        </span>
        {!open && !compactPreviewOpen && isThinkingLive && lastLinePreview && (
          <span
            style={{
              fontSize: 12,
              color: 'var(--cds-text-tertiary)',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
              maxWidth: 340,
            }}
          >
            · {lastLinePreview}
          </span>
        )}
        <ChevronRight
          size={11}
          style={{
            color: 'var(--cds-text-tertiary)',
            transition: 'transform 320ms var(--cds-ease-expand)',
            transform: open ? 'rotate(90deg)' : undefined,
            flexShrink: 0,
          }}
        />
      </button>

      {/* 工具执行或正文过渡期间保留 2 行紧凑淡化推理预览（可随时点击展开），回合结束后平滑收口 */}
      <div className="cds-grid-collapse" data-open={compactPreviewOpen ? 'true' : 'false'}>
        <div className="cds-grid-collapse-inner">
          <div
            role="button"
            tabIndex={compactPreviewOpen ? 0 : -1}
            data-cds="ThinkingCompactPreview"
            className="zw-think-preview"
            aria-label="展开完整推理过程"
            onClick={() => setManual(true)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' || e.key === ' ') {
                e.preventDefault()
                setManual(true)
              }
            }}
            style={{
              fontSize: 12,
              lineHeight: 1.6,
              cursor: 'pointer',
              display: '-webkit-box',
              WebkitLineClamp: 2,
              WebkitBoxOrient: 'vertical',
              overflow: 'hidden',
              wordBreak: 'break-word',
            }}
          >
            {recentTwoLinePreview}
          </div>
        </div>
      </div>

      <div className="cds-grid-collapse" data-open={open ? 'true' : 'false'}>
        <div className="cds-grid-collapse-inner">
          <div className="zw-think-body">
            <div
              {...containerProps}
              className="chat-md cds-scroll-mask-y zw-think-scroll"
              style={{
                fontSize: 13,
                lineHeight: 1.65,
                maxHeight: 280,
                overflowY: 'auto',
              }}
            >
              <div style={{ display: 'flex', justifyContent: 'flex-end', marginBottom: 4 }}>
                <CdsButton
                  size="xs"
                  variant="ghost"
                  style={{ fontSize: 12 }}
                  onClick={(e) => {
                    e.stopPropagation()
                    void copyAsQuote()
                  }}
                  icon={
                    copied ? (
                      <Check size={11} style={{ color: 'var(--cds-success)' }} />
                    ) : (
                      <Copy size={11} />
                    )
                  }
                >
                  {copied ? '已复制引用' : '复制为引用'}
                </CdsButton>
              </div>
              {isThinkingLive ? (
                <StreamdownMessage text={trimmed} streaming embeddedSurface />
              ) : (
                <Markdown text={trimmed} embeddedSurface />
              )}
              <ProgressiveBlur
                direction="bottom"
                blurLayers={3}
                blurIntensity={0.45}
                className="sticky bottom-0 -mt-5 h-5 w-full shrink-0"
              />
            </div>
          </div>
        </div>
      </div>
    </div>
  )
})
