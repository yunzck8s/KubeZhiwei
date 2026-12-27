import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { ALLOWED_KUBEA_NAV_PREFIXES, sanitizeKubeaNavTarget } from '../src/lib/navSanitize.ts'
import { reportSummary } from '../src/views/alerts/alertModel.ts'

describe('navSanitize', () => {
  it('every ALLOWED_KUBEA_NAV_PREFIXES matches a real <Route path> in App.tsx', () => {
    const appSource = readFileSync(resolve(import.meta.dirname, '../src/App.tsx'), 'utf8')
    const routePaths = [...appSource.matchAll(/<Route\s+path="([^"]+)"/g)].map((m) => m[1])
    for (const prefix of ALLOWED_KUBEA_NAV_PREFIXES) {
      const matched = routePaths.some((rp) => {
        const clean = rp.startsWith('/') ? rp : `/${rp}`
        return clean === prefix || clean.startsWith(`${prefix}/`)
      })
      assert.ok(matched, `ALLOWED_KUBEA_NAV_PREFIXES entry ${prefix} missing in web/src/App.tsx`)
    }
  })

  it('allows known internal paths with query/hash and blocks unsafe targets', () => {
    const allowed = [
      '/overview',
      '/hosts',
      '/workloads/pod/prod/api-0?tab=logs#tail',
      '/alerts?tab=reports&report=r1',
      '/ai-assistant?session=s1',
    ]
    for (const target of allowed) {
      assert.equal(sanitizeKubeaNavTarget(target), target)
    }

    const blocked = [
      '',
      'https://evil.example/overview',
      '//evil.example/overview',
      '/overview/../../etc/passwd',
      '/overview/%2e%2e/secret',
      '/overview\\evil',
      '/overview\nheader',
      '/unknown-route',
      'javascript:alert(1)',
      '/alerts?next=https://evil.example',
      '/alerts?x=data:text/html,<script>',
    ]
    for (const target of blocked) {
      assert.equal(sanitizeKubeaNavTarget(target), null, `Should block ${target}`)
    }
  })
})

describe('alertModel.reportSummary legacy a2ui fence stripping', () => {
  it('strips closed and unclosed legacy a2ui/a2ui-json fences without stripping normal code blocks', () => {
    const withClosed = [
      '核心结论：Pod 内存超限触发 OOMKilled。',
      '',
      '```a2ui',
      '{"version":"1.0","createSurface":{"id":"legacy"}}',
      '```',
      '',
      '```yaml',
      'limits:',
      '  memory: 512Mi',
      '```',
      '',
      '## 详情',
      '后续段落',
    ].join('\n')

    assert.equal(
      reportSummary(withClosed),
      [
        '核心结论：Pod 内存超限触发 OOMKilled。',
        '',
        '```yaml',
        'limits:',
        '  memory: 512Mi',
        '```',
        '',
      ].join('\n'),
    )

    const withUnclosed = '摘要如下：\n\n```a2ui-json\n{"version":"1.0","createSurface":{"id":"x"'
    assert.equal(reportSummary(withUnclosed), '摘要如下：')

    assert.equal(reportSummary('结果\n~~~~a2ui\n{}\n~~~\n{}\n~~~~\n结束'), '结果\n结束')
    assert.equal(reportSummary('结果\n~~~a2ui-json\n{}'), '结果')
    const nestedInMarkdown = '````markdown\n```a2ui\n{"keep":true}\n```\n````'
    assert.equal(reportSummary(nestedInMarkdown), nestedInMarkdown)
  })
})
