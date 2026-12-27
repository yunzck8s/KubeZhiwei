import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { stripTypeScriptTypes } from 'node:module'
import { join } from 'node:path'
import vm from 'node:vm'
import { canonicalizeFacetKey } from '../src/lib/logQueryDsl.ts'
import type { UnifiedFacetValue, UnifiedFieldValueHit, UnifiedFieldsParams } from '../src/api/logsTypes.ts'

const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')

function readSrc(relPath: string): string {
  return readFileSync(join(srcRoot, relPath), 'utf8')
}

function loadMergeHelpers(): {
  mergeFieldValueHits: (
    existing: readonly UnifiedFieldValueHit[] | undefined,
    incoming: readonly UnifiedFieldValueHit[],
  ) => UnifiedFieldValueHit[]
  mergeFacetGroupValues: (
    existing: readonly UnifiedFacetValue[],
    incoming: readonly UnifiedFacetValue[],
  ) => UnifiedFacetValue[]
} {
  const src = readSrc('views/logs/logExplorerModel.ts')
  const start = src.indexOf('export function mergeFieldValueHits(')
  const end = src.indexOf('export function mapContextEntries(')
  assert.notEqual(start, -1, 'logExplorerModel.ts must define mergeFieldValueHits')
  assert.notEqual(end, -1, 'logExplorerModel.ts must define mapContextEntries after merge helpers')
  const snippet = src.slice(start, end).replace(/^export\s+/gm, '')
  const js = stripTypeScriptTypes(snippet)
  const ctx: Record<string, unknown> = { Map, Array, Math }
  vm.runInNewContext(`${js}\nthis.exports = { mergeFieldValueHits, mergeFacetGroupValues }`, ctx)
  return ctx.exports as ReturnType<typeof loadMergeHelpers>
}

function loadDetectActiveFieldContext(): (
  input: string,
  cursorPos: number,
) => { key: string; search: string } | null {
  const src = readSrc('views/logs/LogTopBar.tsx')
  const start = src.indexOf('function detectActiveFieldContext(')
  const end = src.indexOf('/** 自定义时段的起止')
  assert.notEqual(start, -1, 'LogTopBar.tsx must define detectActiveFieldContext')
  assert.notEqual(end, -1, 'LogTopBar.tsx must delimit detectActiveFieldContext')
  const js = stripTypeScriptTypes(src.slice(start, end))
  const ctx: Record<string, unknown> = { Math, canonicalizeFacetKey }
  vm.runInNewContext(`${js}\nthis.exports = { detectActiveFieldContext }`, ctx)
  return (ctx.exports as { detectActiveFieldContext: ReturnType<typeof loadDetectActiveFieldContext> })
    .detectActiveFieldContext
}

function loadGetUnifiedLogsFields(): {
  fn: (params?: UnifiedFieldsParams) => Promise<unknown>
  calls: Array<{ path: string; params: Record<string, unknown> }>
} {
  const src = readSrc('api/logs.ts')
  const start = src.indexOf('export function getUnifiedLogsFields(')
  const end = src.indexOf('/** 获取 Drain 日志模板聚类')
  assert.notEqual(start, -1, 'api/logs.ts must export getUnifiedLogsFields')
  assert.notEqual(end, -1, 'api/logs.ts must delimit getUnifiedLogsFields')
  const snippet = src.slice(start, end).replace(/^export\s+/gm, '')
  const js = stripTypeScriptTypes(snippet)
  const calls: Array<{ path: string; params: Record<string, unknown> }> = []
  const apiGet = async (path: string, params: Record<string, unknown>) => {
    calls.push({ path, params })
    return { fields: [], values: [] }
  }
  const ctx: Record<string, unknown> = { apiGet }
  vm.runInNewContext(`${js}\nthis.exports = { getUnifiedLogsFields }`, ctx)
  return {
    fn: (ctx.exports as { getUnifiedLogsFields: (params?: UnifiedFieldsParams) => Promise<unknown> })
      .getUnifiedLogsFields,
    calls,
  }
}

describe('log facets server-side search and autocomplete helpers', () => {
  it('mergeFieldValueHits deduplicates by value, keeps max hits, and sorts hits DESC then value ASC', () => {
    const { mergeFieldValueHits } = loadMergeHelpers()
    const merged = mergeFieldValueHits(
      [
        { value: 'zeta-svc', hits: 10 },
        { value: 'alpha-svc', hits: 20 },
      ],
      [
        { value: 'alpha-svc', hits: 15 },
        { value: 'beta-svc', hits: 10 },
        { value: 'zeta-svc', hits: 25 },
        { value: '', hits: 999 },
      ],
    )
    assert.deepEqual(structuredClone(merged), [
      { value: 'zeta-svc', hits: 25 },
      { value: 'alpha-svc', hits: 20 },
      { value: 'beta-svc', hits: 10 },
    ])
    assert.deepEqual(structuredClone(mergeFieldValueHits(undefined, [{ value: 'only', hits: 3 }])), [
      { value: 'only', hits: 3 },
    ])
  })

  it('mergeFacetGroupValues deduplicates by value, keeps max count, and sorts count DESC then value ASC', () => {
    const { mergeFacetGroupValues } = loadMergeHelpers()
    const merged = mergeFacetGroupValues(
      [
        { value: 'pod-b', count: 5 },
        { value: 'pod-a', count: 5 },
      ],
      [
        { value: 'pod-b', count: 12 },
        { value: 'pod-c', count: 12 },
        { value: 'pod-d', count: 1 },
      ],
    )
    assert.deepEqual(structuredClone(merged), [
      { value: 'pod-b', count: 12 },
      { value: 'pod-c', count: 12 },
      { value: 'pod-a', count: 5 },
      { value: 'pod-d', count: 1 },
    ])
  })

  it('getUnifiedLogsFields forwards search param to /logs/unified/fields', async () => {
    const { fn, calls } = loadGetUnifiedLogsFields()
    await fn({ cluster: 'prod', field: 'service', search: 'billing', q: 'status:error', limit: 20 })
    assert.equal(calls.length, 1)
    assert.equal(calls[0].path, '/logs/unified/fields')
    assert.deepEqual(structuredClone(calls[0].params), {
      cluster: 'prod',
      field: 'service',
      search: 'billing',
      q: 'status:error',
      start: undefined,
      end: undefined,
      limit: 20,
    })
  })

  it('detectActiveFieldContext handles colons, OR groups, negation, quotes, and @attr keys', () => {
    const detect = loadDetectActiveFieldContext()
    assert.deepEqual(structuredClone(detect('service:', 8)), { key: 'service', search: '' })
    assert.deepEqual(structuredClone(detect('app:"order', 10)), { key: 'service', search: 'order' })
    assert.deepEqual(structuredClone(detect("-pod:'api-0", 11)), { key: 'pod', search: 'api-0' })
    assert.deepEqual(structuredClone(detect('service:(alpha OR "beta', 23)), { key: 'service', search: 'beta' })
    assert.deepEqual(structuredClone(detect('@http.status:50', 15)), { key: '@http.status', search: '50' })
    assert.equal(detect('@:', 2), null)
    assert.equal(detect('http://127.0.0.1:8080/health', 28), null)
    assert.equal(detect('service:(alpha OR beta) ', 24), null)
  })

  it('LogTopBar resets field request caches on fieldCacheScopeKey, debounces search, and clears hover onMouseLeave', () => {
    const src = readSrc('views/logs/LogTopBar.tsx')
    assert.match(src, /fieldCacheScopeKey\?:\s*string/)
    assert.match(src, /onRequestFieldValues\?:\s*\(field:\s*string,\s*search\?:\s*string\)\s*=>\s*void/)
    assert.match(src, /requestedSearchesRef\.current\.clear\(\)/)
    assert.match(src, /requestedFieldsRef\.current\.clear\(\)/)
    assert.match(src, /setTimeout\([\s\S]*?onRequestFieldValues\(key,\s*trimmedSearch\)[\s\S]*?200\)/)
    assert.match(src, /onMouseLeave=\{\(\)\s*=>\s*setActiveAcIdx\(-1\)\}/)
    assert.doesNotMatch(src, /#[0-9a-fA-F]{3,8}\b/, 'LogTopBar.tsx must not hardcode hex colors')
    assert.doesNotMatch(src, /fontWeight:\s*(?:700|'bold'|"bold")|\bfont-bold\b/, 'LogTopBar.tsx must follow CDS 4.0 fontWeight')
  })

  it('LogFacetsSidebar supports debounced server search, expand-more, resetKey, and CDS 4.0 compliance', () => {
    const src = readSrc('views/logs/LogFacetsSidebar.tsx')
    assert.match(src, /const EXPANDABLE_FACET_KEYS = new Set\(\['service', 'pod', 'namespace', 'container', 'host'\]\)/)
    assert.match(src, /const ALWAYS_SEARCHABLE_FACET_KEYS = \['service', 'pod'\]/)
    assert.match(src, /searchSeqRef/)
    assert.match(src, /useLayoutEffect\(/)
    assert.match(src, /expandingGroups/)
    assert.match(src, /else if \(onSearchFacetValues\)\s*\{\s*setRemoteSearching\(true\)/)
    assert.match(src, /250\)/)
    assert.match(src, /正在检索服务端维度…/)
    assert.match(src, /展开更多…/)
    assert.match(src, /加载中…/)
    assert.match(src, /border:\s*'none'/)
    assert.match(src, /background:\s*'transparent'/)
    assert.match(src, /color:\s*'var\(--cds-interact-text\)'/)
    assert.match(src, /mergeFacetGroupValues/)
    assert.match(src, /prevResetKey\s*!==\s*resetKey/)
    assert.doesNotMatch(src, /#[0-9a-fA-F]{3,8}\b/, 'LogFacetsSidebar.tsx must not hardcode hex colors')
    assert.doesNotMatch(src, /fontWeight:\s*(?:700|'bold'|"bold")|\bfont-bold\b/, 'LogFacetsSidebar.tsx must follow CDS 4.0 fontWeight')
    assert.doesNotMatch(src, /fontSize:\s*(?:[0-9]|10)\b/, 'LogFacetsSidebar.tsx must keep fontSize >= 11px')
  })
})
