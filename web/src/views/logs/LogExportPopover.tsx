// 统一日志探索器 —— 多格式日志流式导出浮层（支持服务端全量流式导出与当前已加载行本地导出）
import { useState, type CSSProperties } from 'react'
import { Download } from 'lucide-react'
import {
  downloadLogsExport,
  formatLogEntriesForExport,
  triggerLogTextDownload,
} from '../../api/logs'
import type {
  LogExportFormat,
  LogExportOrder,
  LogTimePreset,
  UnifiedLogEntry,
} from '../../api/logsTypes'
import { CdsButton, SegmentedControl } from '../../components/ui'
import { Popover, PopoverContent, PopoverTrigger } from '../../components/ui/popover'
import { useMessage } from '../../components/ui/use-message'
import { compareRfc3339Nano } from '../../lib/keywordExpr'
import { computeRangeBounds } from './logExplorerModel'

export type LogExportScope = 'server' | 'client'

export interface LogExportContext {
  cluster?: string
  query: string
  range: LogTimePreset
  customStart?: string
  customEnd?: string
}

export interface LogExportPopoverProps {
  exportContext?: LogExportContext
  entries: UnifiedLogEntry[]
  sortAsc: boolean
  disabled?: boolean
}

const POP_LABEL: CSSProperties = {
  fontSize: 12,
  fontWeight: 600,
  color: 'var(--cds-text-secondary)',
  marginBottom: 6,
}

const FORMAT_OPTIONS: Array<{ value: LogExportFormat; label: string }> = [
  { value: 'txt', label: '.txt' },
  { value: 'log', label: '.log' },
  { value: 'csv', label: '.csv' },
  { value: 'jsonl', label: '.jsonl' },
]

const LIMIT_OPTIONS: Array<{ value: number; label: string }> = [
  { value: 1000, label: '1,000' },
  { value: 5000, label: '5,000' },
  { value: 10000, label: '10,000' },
  { value: 50000, label: '50,000' },
]

export function LogExportPopover({
  exportContext,
  entries,
  sortAsc,
  disabled = false,
}: LogExportPopoverProps) {
  const message = useMessage()
  const [open, setOpen] = useState(false)
  const [format, setFormat] = useState<LogExportFormat>('txt')
  const [order, setOrder] = useState<LogExportOrder>(sortAsc ? 'asc' : 'desc')
  const [scope, setScope] = useState<LogExportScope>('server')
  const [limit, setLimit] = useState<number>(10000)
  const [downloading, setDownloading] = useState(false)

  const handleOpenChange = (nextOpen: boolean) => {
    setOpen(nextOpen)
    if (nextOpen) {
      setOrder(sortAsc ? 'asc' : 'desc')
      if (!exportContext) {
        setScope('client')
      }
    }
  }

  const handleExport = async () => {
    if (downloading) return
    if (scope === 'client' || !exportContext) {
      if (entries.length === 0) {
        message.warning('当前列表暂无可导出的日志')
        return
      }
      const ordered = entries.toSorted((a, b) =>
        order === 'asc'
          ? compareRfc3339Nano(a.timestamp, b.timestamp)
          : compareRfc3339Nano(b.timestamp, a.timestamp),
      )
      const content = formatLogEntriesForExport(ordered, format)
      const clusterPart = exportContext?.cluster || 'default'
      triggerLogTextDownload(content, `kubea-logs-${clusterPart}-loaded`, format)
      message.success(`已导出当前已加载的 ${ordered.length} 条日志 (.${format})`)
      setOpen(false)
      return
    }

    setDownloading(true)
    try {
      const bounds = computeRangeBounds(
        exportContext.range,
        exportContext.customStart ?? '',
        exportContext.customEnd ?? '',
      )
      await downloadLogsExport({
        cluster: exportContext.cluster,
        q: exportContext.query || undefined,
        start: bounds.start,
        end: bounds.end,
        format,
        order,
        limit,
      })
      message.success(`已开始流式导出日志 (.${format})`)
      setOpen(false)
    } catch (err) {
      message.error(err instanceof Error ? err.message : '日志导出失败')
    } finally {
      setDownloading(false)
    }
  }

  return (
    <Popover open={open} onOpenChange={handleOpenChange}>
      <PopoverTrigger
        render={
          <CdsButton size="xs" icon={<Download size={14} aria-hidden="true" />} disabled={disabled}>
            导出日志
          </CdsButton>
        }
      />
      <PopoverContent align="end">
        <div style={{ width: 312, display: 'flex', flexDirection: 'column', gap: 12 }}>
          <div>
            <div style={POP_LABEL}>导出文件格式</div>
            <SegmentedControl<LogExportFormat>
              size="sm"
              block
              value={format}
              onChange={setFormat}
              options={FORMAT_OPTIONS}
            />
          </div>

          <div>
            <div style={POP_LABEL}>时间排序方向</div>
            <SegmentedControl<LogExportOrder>
              size="sm"
              block
              value={order}
              onChange={setOrder}
              options={[
                { value: 'asc', label: '时间正序 (旧→新)' },
                { value: 'desc', label: '时间倒序 (新→旧)' },
              ]}
            />
          </div>

          <div>
            <div style={POP_LABEL}>导出范围</div>
            <SegmentedControl<LogExportScope>
              size="sm"
              block
              value={scope}
              onChange={setScope}
              options={[
                { value: 'server', label: '按当前条件服务端导出', disabled: !exportContext },
                { value: 'client', label: `仅导出已加载 (${entries.length})` },
              ]}
            />
          </div>

          {scope === 'server' && (
            <div>
              <div style={POP_LABEL}>最大导出条数</div>
              <SegmentedControl<number>
                size="sm"
                block
                value={limit}
                onChange={setLimit}
                options={LIMIT_OPTIONS}
              />
            </div>
          )}

          <div style={{ fontSize: 11, color: 'var(--cds-text-muted)', lineHeight: 1.5 }}>
            {scope === 'server'
              ? '通过服务端分批流式导出（单次上限 100,000 条），支持完整查询条件与时间窗。'
              : `仅将当前界面已加载的 ${entries.length} 条日志在本地打包下载。`}
          </div>

          <CdsButton
            variant="primary"
            size="sm"
            icon={<Download size={14} aria-hidden="true" />}
            loading={downloading}
            disabled={scope === 'client' && entries.length === 0}
            onClick={() => void handleExport()}
            style={{ width: '100%' }}
          >
            导出日志 (.{format})
          </CdsButton>
        </div>
      </PopoverContent>
    </Popover>
  )
}
