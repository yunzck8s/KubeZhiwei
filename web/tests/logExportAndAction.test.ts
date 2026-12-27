import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { stripTypeScriptTypes } from 'node:module'
import { join } from 'node:path'
import vm from 'node:vm'
import type { LogExportFormat, UnifiedLogEntry } from '../src/api/logsTypes.ts'

const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')

function readSrc(relPath: string): string {
  return readFileSync(join(srcRoot, relPath), 'utf8')
}

function loadLogExportHelpers() {
  const logsApiSrc = readSrc('api/logs.ts')
  const marker = '// ===== 多格式日志导出与 AI 动作展示辅助函数 ====='
  const idx = logsApiSrc.indexOf(marker)
  assert.notEqual(idx, -1, 'logs.ts must contain export helper section')
  const snippet = logsApiSrc
    .slice(idx)
    .replace(/^export\s+/gm, '')
  const js = stripTypeScriptTypes(snippet)
  const ctx: Record<string, unknown> = {
    URLSearchParams,
    Date,
    String,
    Number,
    JSON,
    location: { protocol: 'http:', host: 'localhost:19090' },
  }
  vm.runInNewContext(
    `${js}
this.exports = {
  buildLogsExportPath,
  sanitizeCSVFormulaCell,
  csvEscapeCell,
  formatLogEntriesForExport,
  formatNlqTimeRangeLabel,
};`,
    ctx,
  )
  return ctx.exports as {
    buildLogsExportPath: (params?: Record<string, unknown>) => string
    sanitizeCSVFormulaCell: (val: string) => string
    csvEscapeCell: (val: string) => string
    formatLogEntriesForExport: (entries: UnifiedLogEntry[], format: LogExportFormat) => string
    formatNlqTimeRangeLabel: (tr?: { preset?: string; start?: string; end?: string }) => string | null
  }
}

describe('log export helpers and preview-first AI action contracts', () => {
  const helpers = loadLogExportHelpers()

  it('builds /api/k8s/logs/export query string with format, order, limit, and range', () => {
    const path = helpers.buildLogsExportPath({
      cluster: 'prod-cluster',
      q: 'ns:demo-crm status:error',
      start: '2026-12-07T00:00:00Z',
      end: '2026-12-07T09:00:00Z',
      format: 'csv',
      order: 'desc',
      limit: 5000,
      fields: ['timestamp', 'status', 'message'],
      filename: 'crm-errors',
    })
    assert.ok(path.startsWith('/api/k8s/logs/export?'))
    const usp = new URLSearchParams(path.split('?')[1])
    assert.equal(usp.get('cluster'), 'prod-cluster')
    assert.equal(usp.get('q'), 'ns:demo-crm status:error')
    assert.equal(usp.get('format'), 'csv')
    assert.equal(usp.get('order'), 'desc')
    assert.equal(usp.get('limit'), '5000')
    assert.equal(usp.get('fields'), 'timestamp,status,message')
    assert.equal(usp.get('filename'), 'crm-errors')
  })

  it('formats UnifiedLogEntry rows cleanly in txt, log, csv (with BOM), and jsonl', () => {
    const sample: UnifiedLogEntry[] = [
      {
        timestamp: '2026-12-07T09:12:03.123Z',
        status: 'error',
        source: 'kubernetes',
        service: 'order-api',
        host: 'node-1',
        target: 'prod/order-api-0/app',
        namespace: 'prod',
        pod: 'order-api-0',
        container: 'app',
        stream: 'stderr',
        log_type: '',
        file: '',
        message: 'DB timeout, "retry=3"',
        trace_id: 'trace-1234',
      },
    ]

    const txt = helpers.formatLogEntriesForExport(sample, 'txt')
    assert.equal(
      txt.trim(),
      '[2026-12-07 09:12:03.123] [ERROR] [prod/order-api/order-api-0] DB timeout, "retry=3"',
    )

    const logText = helpers.formatLogEntriesForExport(sample, 'log')
    assert.equal(logText, txt)

    const csv = helpers.formatLogEntriesForExport(sample, 'csv')
    assert.ok(csv.startsWith('\uFEFFtimestamp,status,source,'), 'csv must start with UTF-8 BOM')
    assert.ok(csv.includes('"DB timeout, ""retry=3"""'), 'csv must escape quotes and commas')

    const jsonl = helpers.formatLogEntriesForExport(sample, 'jsonl')
    const parsed = JSON.parse(jsonl.trim()) as UnifiedLogEntry
    assert.equal(parsed.service, 'order-api')
    assert.equal(parsed.trace_id, 'trace-1234')
  })

  it('neutralizes CSV formula injection payloads while keeping txt and jsonl untouched', () => {
    const payloads = ['=CMD("calc")', ' +1', '-1', '@SUM(A1:A2)', '\t=1', '\r=1']
    for (const p of payloads) {
      assert.equal(helpers.sanitizeCSVFormulaCell(p), `'${p}`)
    }
    assert.equal(helpers.sanitizeCSVFormulaCell('normal error log'), 'normal error log')

    const entries: UnifiedLogEntry[] = payloads.map((msg, i) => ({
      timestamp: `2026-12-07T09:12:0${i}.000Z`,
      status: 'error',
      source: 'kubernetes',
      service: 'api',
      host: 'node-1',
      target: 'prod/api-0/app',
      namespace: 'prod',
      pod: 'api-0',
      container: 'app',
      stream: 'stderr',
      log_type: '',
      file: '',
      message: msg,
    }))

    const csvOut = helpers.formatLogEntriesForExport(entries, 'csv')
    assert.ok(csvOut.includes("'=CMD(\"\"calc\"\")"))
    assert.ok(csvOut.includes("' +1"))
    assert.ok(csvOut.includes("'-1"))
    assert.ok(csvOut.includes("'@SUM(A1:A2)"))
    assert.ok(csvOut.includes("'\t=1"))
    assert.ok(csvOut.includes("\"'\r=1\""))

    const txtOut = helpers.formatLogEntriesForExport(entries, 'txt')
    assert.ok(!txtOut.includes("'=CMD"))
    assert.ok(txtOut.includes('=CMD("calc")'))

    const jsonlOut = helpers.formatLogEntriesForExport(entries, 'jsonl')
    assert.ok(!jsonlOut.includes("'=CMD"))
    assert.equal((JSON.parse(jsonlOut.trim().split('\n')[0]) as UnifiedLogEntry).message, '=CMD("calc")')
  })

  it('formats NLQ custom time ranges cleanly instead of raw "custom"', () => {
    const customLabel = helpers.formatNlqTimeRangeLabel({
      preset: 'custom',
      start: '2026-12-07T00:00:00+08:00',
      end: '2026-12-07T14:30:00+08:00',
    })
    assert.ok(customLabel && customLabel.includes(' ~ ') && !customLabel.includes('custom'))
    assert.equal(helpers.formatNlqTimeRangeLabel({ preset: '1h' }), '1h')
    assert.equal(helpers.formatNlqTimeRangeLabel({ preset: 'custom' }), null)
  })

  it('enforces Preview-First Confirm UX and never auto-triggers download on Ask AI export', () => {
    const logsTsx = readSrc('views/Logs.tsx')
    const nlqBannerTsx = readSrc('views/logs/LogNlqBanner.tsx')
    const actionCardTsx = readSrc('views/logs/LogAiActionCard.tsx')
    const tableViewTsx = readSrc('views/logs/LogTableView.tsx')
    const exportPopoverTsx = readSrc('views/logs/LogExportPopover.tsx')
    const topBarTsx = readSrc('views/logs/LogTopBar.tsx')

    // Ask AI must run runExplorerQuery first and only download inside handleConfirmAiExport
    const askAiStart = logsTsx.indexOf('const handleAskAi')
    const askAiEnd = logsTsx.indexOf('const handleConfirmAiExport')
    assert.ok(askAiStart !== -1 && askAiEnd > askAiStart)
    const handleAskAiSrc = logsTsx.slice(askAiStart, askAiEnd)
    assert.match(handleAskAiSrc, /runExplorerQuery\(/)
    assert.doesNotMatch(handleAskAiSrc, /downloadLogsExport\(/, 'handleAskAi must NEVER auto-trigger downloadLogsExport')

    // LogAiActionCard must show primary confirm button and preview counts
    assert.match(actionCardTsx, /确认下载日志/)
    assert.match(actionCardTsx, /previewCount/)
    assert.match(actionCardTsx, /onConfirmExport/)

    // LogNlqBanner must NOT render raw "时间窗: custom"
    assert.doesNotMatch(nlqBannerTsx, /时间窗:\s*\{nlqResult\.time_range\.preset\}/)
    assert.match(nlqBannerTsx, /formatNlqTimeRangeLabel/)
    assert.match(nlqBannerTsx, /<LogAiActionCard/)

    // LogTableView mounts LogExportPopover outside <WriteOnly> so log.read viewers can export
    assert.match(tableViewTsx, /<LogExportPopover/)
    assert.doesNotMatch(tableViewTsx, /<WriteOnly>[\s\S]*<LogExportPopover/)
    assert.match(exportPopoverTsx, /导出日志/)
    assert.match(exportPopoverTsx, /按当前条件服务端导出/)
    assert.match(exportPopoverTsx, /仅导出已加载/)

    // LogTopBar includes actionable export example inside AI_PROMPT_EXAMPLES
    assert.match(topBarTsx, /下载 demo-crm 今天的错误日志/)
  })
})
