import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { stripTypeScriptTypes } from 'node:module'
import { join } from 'node:path'
import vm from 'node:vm'

const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
const alertsSource = readFileSync(join(srcRoot, 'api', 'alerts.ts'), 'utf8')
const inspectorSource = readFileSync(join(srcRoot, 'views', 'alerts', 'ReportInspector.tsx'), 'utf8')

function loadParseContentDispositionFilename(): (header: string | null, fallback: string) => string {
  const start = alertsSource.indexOf('export function parseContentDispositionFilename')
  assert.notEqual(start, -1, 'alerts.ts must export parseContentDispositionFilename')
  const end = alertsSource.indexOf('\n// GET /api/alerts/reports/:id/pdf', start)
  assert.ok(end > start, 'unable to slice parseContentDispositionFilename from alerts.ts')
  const tsSnippet = alertsSource.slice(start, end).replace(/^export\s+/, '')
  const jsSnippet = stripTypeScriptTypes(tsSnippet)
  const context: Record<string, unknown> = {}
  vm.runInNewContext(`${jsSnippet}\nthis.fn = parseContentDispositionFilename;`, context)
  return context.fn as (header: string | null, fallback: string) => string
}

describe('alert PDF download helpers and ReportInspector contract', () => {
  const parseContentDispositionFilename = loadParseContentDispositionFilename()

  it('parses RFC 5987 filename*=UTF-8, falls back to filename="...", then fallback', () => {
    assert.equal(parseContentDispositionFilename(null, 'fallback.pdf'), 'fallback.pdf')
    assert.equal(parseContentDispositionFilename('', 'fallback.pdf'), 'fallback.pdf')
    assert.equal(
      parseContentDispositionFilename(
        "attachment; filename*=UTF-8''%E5%91%8A%E8%AD%A6%E6%8A%A5%E5%91%8A-1.pdf",
        'fallback.pdf',
      ),
      '告警报告-1.pdf',
    )
    assert.equal(
      parseContentDispositionFilename(
        'attachment; filename="ascii-fallback.pdf"; filename*=utf-8\'\'%E6%A0%B9%E5%9B%A0%E5%88%86%E6%9E%90.pdf',
        'fallback.pdf',
      ),
      '根因分析.pdf',
    )
    assert.equal(
      parseContentDispositionFilename(
        "attachment; filename*=UTF-8''%ZZbad; filename=\"safe.pdf\"",
        'fallback.pdf',
      ),
      'safe.pdf',
    )
    assert.equal(
      parseContentDispositionFilename("attachment; filename*=UTF-8''%ZZbad", 'fallback.pdf'),
      'fallback.pdf',
    )
    assert.equal(
      parseContentDispositionFilename('attachment; filename="report.pdf"', 'fallback.pdf'),
      'report.pdf',
    )
    assert.equal(
      parseContentDispositionFilename('attachment; filename=""', 'fallback.pdf'),
      'fallback.pdf',
    )
    assert.equal(
      parseContentDispositionFilename('attachment; filename=plain-name.pdf', 'fallback.pdf'),
      'plain-name.pdf',
    )
  })

  it('ReportInspector exposes PDF export outside <WriteOnly> and updates WeCom push label', () => {
    const exportMatch = />\s*导出 PDF\s*</.exec(inspectorSource)
    const exportIdx = exportMatch ? exportMatch.index : -1
    const firstWriteOnlyIdx = inspectorSource.indexOf('<WriteOnly>')
    assert.ok(exportIdx !== -1, 'ReportInspector.tsx must render 导出 PDF button')
    assert.ok(firstWriteOnlyIdx !== -1, 'ReportInspector.tsx must still wrap write actions in <WriteOnly>')
    assert.ok(
      exportIdx < firstWriteOnlyIdx,
      '导出 PDF button must appear outside <WriteOnly> so alert.read users can export',
    )
    assert.match(inspectorSource, /setDownloadingPdf\(false\)/, 'must reset downloadingPdf on id change')
    assert.match(inspectorSource, /推送 PDF 至企业微信/, 'WeCom push button must use updated PDF label')
    assert.doesNotMatch(inspectorSource, /'推送至企业微信'/, 'old WeCom push label must be replaced')
  })
})
