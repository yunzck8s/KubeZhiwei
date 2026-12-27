// 知微台完整日志导出（export_logs）API 客户端。
// 下载一律使用 30s 单次票据触发浏览器原生流式下载，禁用 fetch().blob()；纯解析函数复用 ../lib/logExportModel.ts。
import { withAuthTicket } from './auth'
import { downloadLogsExport } from './logs'
import type { LogExportFormat } from './logsTypes'
import {
  buildAgentLogExportDownloadPath,
  extractLogExportsFromTools,
  formatBytes,
  parseLogExportToolResult,
  type LogExportDownloadMode,
  type LogExportSource,
  type LogExportToolLike,
  type ParsedLogExportResult,
} from '../lib/logExportModel'

export {
  buildAgentLogExportDownloadPath,
  extractLogExportsFromTools,
  formatBytes,
  parseLogExportToolResult,
  type LogExportDownloadMode,
  type LogExportSource,
  type LogExportToolLike,
  type ParsedLogExportResult,
}

export async function downloadAgentLogExport(
  sessionId: string,
  refId: string,
  filename?: string,
): Promise<void> {
  const path = buildAgentLogExportDownloadPath(sessionId, refId)
  const signedUrl = await withAuthTicket(path)
  const a = document.createElement('a')
  a.href = signedUrl
  a.download = filename?.trim() || ''
  a.rel = 'noopener noreferrer'
  document.body.appendChild(a)
  a.click()
  a.remove()
}

export async function triggerLogExportDownload(
  sessionId: string,
  item: ParsedLogExportResult,
): Promise<void> {
  if (item.download_mode === 'live_export') {
    await downloadLogsExport({
      ...(item.live_export_params ?? {}),
      format: (item.format as LogExportFormat) || item.live_export_params?.format || 'log',
      filename: item.filename || item.live_export_params?.filename,
    })
    return
  }
  if (!item.ref_id) {
    throw new Error('缺少日志导出归档标识（ref_id），无法发起下载')
  }
  await downloadAgentLogExport(sessionId, item.ref_id, item.filename)
}
