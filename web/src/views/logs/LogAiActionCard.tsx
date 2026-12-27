// 日志探索器 AI 动作预览与确认卡片（支持先预览再确认下载、一键触发 AI 摘要与 Live Tail）
import { useState } from 'react'
import { CircleAlert, CircleCheck, CirclePlay, Download } from 'lucide-react'
import { formatNlqTimeRangeLabel } from '../../api/logs'
import type {
  LogExportFormat,
  LogExportOrder,
  LogNLQResponse,
} from '../../api/logsTypes'
import { CdsButton, SegmentedControl, StatusDot } from '../../components/ui'
import { Select } from '../../components/ui/select'

export interface LogAiExportConfirmPayload {
  format: LogExportFormat
  order: LogExportOrder
  limit: number
  filename?: string
}

export interface LogAiActionCardProps {
  nlqResult: LogNLQResponse
  previewCount: number
  previewHasMore: boolean
  previewTotal: number
  previewLoading: boolean
  exporting?: boolean
  summarizeLoading?: boolean
  liveTailActive?: boolean
  onConfirmExport?: (payload: LogAiExportConfirmPayload) => Promise<void>
  onTriggerSummarize?: () => Promise<void>
  onTriggerLiveTail?: () => void
}

const FORMAT_OPTIONS: Array<{ value: LogExportFormat; label: string }> = [
  { value: 'txt', label: '.txt' },
  { value: 'log', label: '.log' },
  { value: 'csv', label: '.csv' },
  { value: 'jsonl', label: '.jsonl' },
]

const LIMIT_OPTIONS = [
  { value: 1000, label: '1,000 条' },
  { value: 5000, label: '5,000 条' },
  { value: 10000, label: '10,000 条' },
  { value: 50000, label: '50,000 条' },
  { value: 100000, label: '100,000 条' },
]

export function LogAiActionCard({
  nlqResult,
  previewCount,
  previewHasMore,
  previewTotal,
  previewLoading,
  exporting = false,
  summarizeLoading = false,
  liveTailActive = false,
  onConfirmExport,
  onTriggerSummarize,
  onTriggerLiveTail,
}: LogAiActionCardProps) {
  const action = nlqResult.action ?? 'query'
  const [prevResultRef, setPrevResultRef] = useState<LogNLQResponse>(nlqResult)
  const [format, setFormat] = useState<LogExportFormat>(nlqResult.export?.format ?? 'txt')
  const [order, setOrder] = useState<LogExportOrder>(nlqResult.export?.order ?? 'asc')
  const [limit, setLimit] = useState<number>(nlqResult.export?.limit || 10000)

  if (prevResultRef !== nlqResult) {
    setPrevResultRef(nlqResult)
    setFormat(nlqResult.export?.format ?? 'txt')
    setOrder(nlqResult.export?.order ?? 'asc')
    setLimit(nlqResult.export?.limit || 10000)
  }

  if (action === 'query') {
    return null
  }

  const timeWindowText = formatNlqTimeRangeLabel(nlqResult.time_range)

  return (
    <div className="logs-ai-summary-card" data-cds="Card">
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 10,
          flexWrap: 'wrap',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap', minWidth: 0 }}>
          <span className="logs-ai-badge">
            <span>
              {action === 'export'
                ? '导出预览确认'
                : action === 'summarize'
                  ? 'AI 摘要任务'
                  : 'Live Tail 追踪'}
            </span>
          </span>

          <code
            style={{
              padding: '2px 6px',
              borderRadius: 'var(--radius-sm)',
              background: 'var(--cds-surface-3)',
              color: 'var(--cds-text-primary)',
              fontFamily: 'var(--font-anthropic-mono)',
              fontSize: 11,
            }}
          >
            {nlqResult.query || '* (全量日志)'}
          </code>

          {timeWindowText && (
            <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>
              时间窗: {timeWindowText}
            </span>
          )}

          {action === 'export' && (
            <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-secondary)', display: 'inline-flex', alignItems: 'center', gap: 4 }}>
              {previewLoading ? (
                '正在加载预览命中结果…'
              ) : previewCount > 0 ? (
                <>
                  <CircleCheck size={12} aria-hidden="true" style={{ color: 'var(--cds-success)' }} />
                  <span>
                    已预览命中 {previewCount}
                    {previewHasMore ? '+' : ''} 条
                    {previewTotal > 0 ? `（时间窗内总计 ${previewTotal.toLocaleString()} 条）` : ''}
                  </span>
                </>
              ) : (
                <>
                  <CircleAlert size={12} aria-hidden="true" style={{ color: 'var(--cds-warning)' }} />
                  <span style={{ color: 'var(--cds-warning)' }}>当前条件暂未命中日志，建议调整条件后再下载</span>
                </>
              )}
            </span>
          )}
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
          {action === 'export' && (
            <>
              <SegmentedControl<LogExportFormat>
                size="sm"
                value={format}
                onChange={setFormat}
                options={FORMAT_OPTIONS}
              />
              <SegmentedControl<LogExportOrder>
                size="sm"
                value={order}
                onChange={setOrder}
                options={[
                  { value: 'asc', label: '正序' },
                  { value: 'desc', label: '倒序' },
                ]}
              />
              <div style={{ width: 108 }}>
                <Select<number>
                  size="sm"
                  aria-label="导出条数上限"
                  value={limit}
                  onValueChange={(v) => { if (v !== null) setLimit(v) }}
                  options={LIMIT_OPTIONS}
                />
              </div>
              <CdsButton
                variant="tinted"
                size="xs"
                icon={<Download size={14} aria-hidden="true" />}
                loading={exporting}
                disabled={!onConfirmExport}
                onClick={() =>
                  void onConfirmExport?.({
                    format,
                    order,
                    limit,
                    filename: nlqResult.export?.filename_hint,
                  })
                }
              >
                确认下载日志
              </CdsButton>
            </>
          )}

          {action === 'summarize' && (
            <CdsButton
              variant="brand"
              size="xs"
              loading={summarizeLoading}
              disabled={!onTriggerSummarize}
              onClick={() => void onTriggerSummarize?.()}
            >
              {summarizeLoading ? '正在生成摘要…' : '重新生成摘要'}
            </CdsButton>
          )}

          {action === 'live_tail' && (
            <CdsButton
              variant={liveTailActive ? 'secondary' : 'tinted'}
              size="xs"
              icon={liveTailActive ? <StatusDot kind="running" pulse /> : <CirclePlay size={14} aria-hidden="true" />}
              disabled={!onTriggerLiveTail}
              onClick={onTriggerLiveTail}
            >
              {liveTailActive ? '停止 Live Tail' : '开启 Live Tail'}
            </CdsButton>
          )}
        </div>
      </div>
    </div>
  )
}
