import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'

const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')

describe('Overview pods-summary contract', () => {
  it('defines getOverviewPodsSummary calling /overview/pods-summary with full DTO fields', () => {
    const apiTs = readFileSync(join(srcRoot, 'api', 'overview.ts'), 'utf8')
    assert.match(apiTs, /getOverviewPodsSummary/)
    assert.match(apiTs, /\/overview\/pods-summary/)
    for (const field of [
      'total',
      'activePods',
      'status',
      'qos',
      'totalRestarts',
      'restartingPods',
      'unboundedPods',
      'clusterQuota',
      'namespaces',
      'reqCpuMilli',
      'limCpuMilli',
      'reqMemBytes',
      'limMemBytes',
    ]) {
      assert.match(apiTs, new RegExp(`\\b${field}\\b`), `missing DTO field ${field}`)
    }
  })

  it('switches Overview.tsx off 2000-pod list fetch and maps server summary directly', () => {
    const overviewTsx = readFileSync(join(srcRoot, 'views', 'Overview.tsx'), 'utf8')
    assert.match(overviewTsx, /getOverviewPodsSummary\(\{\s*cluster\s*\}\)/)
    assert.doesNotMatch(overviewTsx, /getPods\(/)
    assert.doesNotMatch(overviewTsx, /resolvePodQos/)
    assert.match(overviewTsx, /s\?\.namespaces \?\? \[\]/)
    const lineCount = overviewTsx.split(/\r?\n/).length
    assert.ok(lineCount <= 1821, `Overview.tsx line count ${lineCount} exceeds 1821 baseline`)
  })
})
