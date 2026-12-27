// 知微台完整日志导出下载卡片（LogExportDownloadCard）· CDS 4.0
// 遵守单闭合边框铁律：外层采用 Surface 2 + --cds-panel-shadow，内部仅用 Surface 3 / tint 底衬与等宽数字。
import { useState } from 'react'
import { AlertTriangle, Download, FileText } from 'lucide-react'
import {
  extractLogExportsFromTools,
  formatBytes,
  triggerLogExportDownload,
  type LogExportToolLike,
  type ParsedLogExportResult,
} from '../../api/aiLogExports'
import { formatDateTime } from '../../lib/format'
import { notify } from '../../lib/notify'
import { CdsButton } from '../ui'
import { Badge } from '../ui/badge'

export interface LogExportDownloadCardProps {
  sessionId: string
  item: ParsedLogExportResult
}

export function LogExportDownloadCard({ sessionId, item }: LogExportDownloadCardProps) {
  const [downloading, setDownloading] = useState(false)

  const sourceLabel = item.source === 'k8s_pod' ? 'Pod 日志' : '统一日志'
  const formatLabel = (item.format || 'log').toUpperCase()
  const hasExpiry = Boolean(item.expires_at)
  const isLiveExport = item.download_mode === 'live_export'

  const handleDownload = async () => {
    if (downloading) return
    setDownloading(true)
    try {
      await triggerLogExportDownload(sessionId, item)
      notify.success(`已发起下载 ${item.filename}`, { toasterId: 'ai' })
    } catch (e) {
      notify.error((e as Error).message || '日志导出下载失败', { toasterId: 'ai' })
    } finally {
      setDownloading(false)
    }
  }

  return (
    <div
      data-cds="LogExportDownloadCard"
      className="flex flex-col gap-2 rounded-cds-card bg-[var(--cds-surface-2)] px-3.5 py-2.5 shadow-panel"
    >
      <div className="flex flex-wrap items-center justify-between gap-2.5">
        <div className="flex min-w-0 flex-1 items-center gap-2.5">
          <span
            aria-hidden="true"
            className="flex size-8 shrink-0 items-center justify-center rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] text-[var(--cds-interact-text)]"
          >
            <FileText size={15} />
          </span>
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-1.5">
              <span
                className="truncate text-body font-medium text-[var(--cds-text-primary)]"
                style={{ fontFamily: 'var(--font-anthropic-mono)' }}
                aria-label={item.filename}
              >
                {item.filename}
              </span>
              <Badge tone="info" size="sm">
                {sourceLabel}
              </Badge>
              <Badge size="sm">{formatLabel}</Badge>
              {isLiveExport && (
                <Badge tone="neutral" size="sm">
                  直连流式导出
                </Badge>
              )}
              {item.truncated && (
                <Badge tone="warning" size="sm">
                  <AlertTriangle size={11} aria-hidden="true" />
                  <span>
                    已截断{item.truncate_reason ? ` (${item.truncate_reason})` : ''}
                  </span>
                </Badge>
              )}
            </div>
            <div
              className="mt-0.5 flex flex-wrap items-center gap-x-3 gap-y-0.5 text-caption text-[var(--cds-text-tertiary)] tabular-nums"
              style={{ fontFamily: 'var(--font-anthropic-mono)' }}
            >
              <span>{isLiveExport ? '下载时查询' : `${item.rows.toLocaleString()} 行`}</span>
              {item.bytes > 0 && <span>{formatBytes(item.bytes)}</span>}
              {item.sha256 && <span aria-label={`SHA256 ${item.sha256}`}>SHA256 {item.sha256.slice(0, 10)}</span>}
              {hasExpiry && (
                <span style={{ fontFamily: 'var(--font-anthropic-sans)' }}>
                  有效期至 {formatDateTime(item.expires_at!)}
                </span>
              )}
            </div>
          </div>
        </div>

        <CdsButton
          size="sm"
          variant="tinted"
          loading={downloading}
          icon={<Download size={13} aria-hidden="true" />}
          onClick={() => void handleDownload()}
        >
          下载日志
        </CdsButton>
      </div>

      {item.warnings.length > 0 && (
        <div className="rounded-[var(--cds-radius)] bg-[var(--cds-tint-warning)] px-2.5 py-1.5 text-caption text-[var(--cds-warning)]">
          {item.warnings.join(' · ')}
        </div>
      )}
    </div>
  )
}

export function MessageLogExportList({
  sessionId,
  tools,
}: {
  sessionId: string
  tools: ReadonlyArray<LogExportToolLike>
}) {
  const exports = extractLogExportsFromTools(tools)
  if (!sessionId || exports.length === 0) return null
  return (
    <div className="zw-prose-measure mt-2 flex flex-col gap-2" data-cds="MessageLogExportList">
      {exports.map(({ key, item }) => (
        <LogExportDownloadCard key={`${sessionId}:${key}`} sessionId={sessionId} item={item} />
      ))}
    </div>
  )
}
