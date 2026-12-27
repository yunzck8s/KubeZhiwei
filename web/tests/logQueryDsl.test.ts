import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  addAttrChip,
  excludeFacetValue,
  getDslAutocompleteSuggestions,
  keywordExprToDsl,
  legacyParamsToUnifiedQuery,
  onlyFacetValue,
  parseLogQueryDsl,
  removeChipFromQuery,
  serializeChipsAndText,
  toggleFacetValue,
} from '../src/lib/logQueryDsl.ts'
import type { KeywordExprNode } from '../src/api/types.ts'

describe('logQueryDsl parser, chip mutations, autocomplete, and legacy URL conversion', () => {
  it('parses facets, quoted values, negations, NOT prefixes, OR groups, and aliases', () => {
    const parsed = parseLogQueryDsl(
      'source:k8s level:WARNING app:(order-svc OR pay-svc) node:k8s-n1 namespace:"prod ns" NOT pod:health-check -@env:dev @http.status:500 OutOfMemoryError',
    )
    assert.deepEqual(parsed.errors, [])
    assert.deepEqual(parsed.canonicalFacets, {
      source: ['kubernetes'],
      status: ['warn'],
      service: ['order-svc', 'pay-svc'],
      host: ['k8s-n1'],
      ns: ['prod ns'],
      '@http.status': ['500'],
    })
    assert.deepEqual(parsed.excludedFacets, {
      pod: ['health-check'],
      '@env': ['dev'],
    })
    assert.deepEqual(parsed.freeTerms, ['OutOfMemoryError'])

    const attrChip = parsed.chips.find((c) => c.key === '@http.status')
    assert.ok(attrChip)
    assert.equal(attrChip.isAttr, true)
    assert.equal(attrChip.negated, false)
    assert.equal(attrChip.value, '500')

    const negAttr = parsed.chips.find((c) => c.key === '@env')
    assert.ok(negAttr)
    assert.equal(negAttr.isAttr, true)
    assert.equal(negAttr.negated, true)
  })

  it('preserves boolean expressions, strips orphaned AND around extracted chips, and protects URLs/colons', () => {
    const withAnd = parseLogQueryDsl('status:error AND (timeout OR 502) AND -health')
    assert.deepEqual(withAnd.canonicalFacets, { status: ['error'] })
    assert.deepEqual(withAnd.freeTerms, ['(timeout OR 502)', 'AND', '-health'])
    assert.equal(
      serializeChipsAndText(withAnd.chips, withAnd.freeTerms),
      'status:error (timeout OR 502) AND -health',
    )

    const leadingAnd = parseLogQueryDsl('status:error AND (timeout OR 502)')
    assert.deepEqual(leadingAnd.freeTerms, ['(timeout OR 502)'])
    assert.equal(
      serializeChipsAndText(leadingAnd.chips, leadingAnd.freeTerms),
      'status:error (timeout OR 502)',
    )

    const sameKeyOr = parseLogQueryDsl('status:error OR status:warn service:api')
    assert.deepEqual(sameKeyOr.canonicalFacets, {
      status: ['error', 'warn'],
      service: ['api'],
    })
    assert.deepEqual(sameKeyOr.freeTerms, [])

    const mixedOr = parseLogQueryDsl('status:error OR timeout')
    assert.deepEqual(mixedOr.chips, [])
    assert.deepEqual(mixedOr.freeTerms, ['status:error', 'OR', 'timeout'])

    const urlSearch = parseLogQueryDsl('source:k8s http://127.0.0.1:8080/health')
    assert.deepEqual(urlSearch.canonicalFacets, { source: ['kubernetes'] })
    assert.deepEqual(urlSearch.freeTerms, ['http://127.0.0.1:8080/health'])
  })

  it('supports Datadog toggleFacetValue, onlyFacetValue, excludeFacetValue, addAttrChip, and removeChipFromQuery', () => {
    let q = 'status:error timeout'
    q = toggleFacetValue(q, 'app', 'order-svc')
    assert.equal(q, 'status:error service:order-svc timeout')

    q = toggleFacetValue(q, 'service', 'pay-svc')
    assert.equal(q, 'status:error service:(order-svc OR pay-svc) timeout')

    // Toggling existing value off leaves the remaining single value cleanly ungrouped
    q = toggleFacetValue(q, 'service', 'order-svc')
    assert.equal(q, 'status:error service:pay-svc timeout')

    // onlyFacetValue replaces all positive chips for that key
    q = toggleFacetValue(q, 'service', 'cart-svc')
    q = onlyFacetValue(q, 'service', 'gateway')
    assert.equal(q, 'status:error service:gateway timeout')

    // excludeFacetValue removes positive and inserts -key:val
    q = excludeFacetValue(q, 'service', 'gateway')
    assert.equal(q, 'status:error -service:gateway timeout')

    // Toggling an excluded value removes the negation and activates positive filter
    q = toggleFacetValue(q, 'service', 'gateway')
    assert.equal(q, 'status:error service:gateway timeout')

    // addAttrChip handles keys with or without leading '@'
    q = addAttrChip(q, 'http.status', '503', false)
    assert.equal(q, 'status:error service:gateway @http.status:503 timeout')
    q = addAttrChip(q, '@http.status', '503', true)
    assert.equal(q, 'status:error service:gateway -@http.status:503 timeout')

    const parsed = parseLogQueryDsl(q)
    const targetChip = parsed.chips.find((c) => c.key === '@http.status')
    assert.ok(targetChip)
    q = removeChipFromQuery(q, targetChip)
    assert.equal(q, 'status:error service:gateway timeout')
  })

  it('converts AlertInspector, Sla, GrafanaPanelCard, and Apm legacy URL params', () => {
    // 1. AlertInspector
    const alertRes = legacyParamsToUnifiedQuery(
      new URLSearchParams('tab=k8s&namespace=prod&pod=order-7b8d&container=app&app=order'),
    )
    assert.equal(alertRes.hasDeepLink, true)
    assert.equal(
      alertRes.query,
      'source:kubernetes ns:prod service:order pod:order-7b8d container:app',
    )
    assert.equal(alertRes.range, '15m')

    // 2. Sla (path with slashes must be quoted so it isn't parsed as /regex/)
    const slaPathRes = legacyParamsToUnifiedQuery(
      new URLSearchParams('tab=k8s&keyword=%2Fapi%2Fv1%2Forders'),
    )
    assert.equal(slaPathRes.query, 'source:kubernetes "/api/v1/orders"')
    assert.deepEqual(parseLogQueryDsl(slaPathRes.query).errors, [])

    const slaSvcRes = legacyParamsToUnifiedQuery(
      new URLSearchParams('tab=k8s&keyword=order-service'),
    )
    assert.equal(slaSvcRes.query, 'source:kubernetes order-service')

    // 3. GrafanaPanelCard
    const grafanaRes = legacyParamsToUnifiedQuery(new URLSearchParams('namespace=default'))
    assert.equal(grafanaRes.query, 'ns:default')
    assert.equal(grafanaRes.hasDeepLink, true)

    // 4. APM Pod & Trace context links
    const apmPodRes = legacyParamsToUnifiedQuery(
      new URLSearchParams(
        'namespace=prod&app=pay&pod=pay-0&keyword=deadlock&range=custom&start=2026-11-20T01:00:00Z&end=2026-11-20T01:05:00Z',
      ),
    )
    assert.equal(apmPodRes.query, 'ns:prod service:pay pod:pay-0 deadlock')
    assert.equal(apmPodRes.range, 'custom')
    assert.equal(apmPodRes.start, '2026-11-20T01:00:00Z')
    assert.equal(apmPodRes.end, '2026-11-20T01:05:00Z')

    const apmTraceRes = legacyParamsToUnifiedQuery(
      new URLSearchParams('keyword=trace-9988&range=custom&start=2026-11-20T01:00:00Z&end=2026-11-20T01:01:00Z'),
    )
    assert.equal(apmTraceRes.query, 'trace-9988')

    // 5. Direct unified params & clean /logs
    const directRes = legacyParamsToUnifiedQuery(
      new URLSearchParams('q=status%3Aerror+service%3Aapi&range=6h&view=analytics&limit=500&ctx=5&cols=timestamp,status,message'),
    )
    assert.equal(directRes.query, 'status:error service:api')
    assert.equal(directRes.range, '6h')
    assert.equal(directRes.viewMode, 'analytics')
    assert.equal(directRes.limit, 500)
    assert.equal(directRes.inlineContextSize, 5)
    assert.deepEqual(directRes.columns, ['timestamp', 'status', 'message'])
    assert.equal(directRes.hasDeepLink, true)

    const emptyRes = legacyParamsToUnifiedQuery(new URLSearchParams())
    assert.equal(emptyRes.hasDeepLink, false)
    assert.equal(emptyRes.query, '')
    assert.equal(emptyRes.range, '15m')
    assert.equal(emptyRes.limit, 200)
    assert.equal(emptyRes.viewMode, 'list')
  })

  it('compiles qexpr KeywordExprNode, qf formula, and excl arrays into unified DSL', () => {
    const expr: KeywordExprNode = {
      type: 'and',
      children: [
        {
          type: 'or',
          children: [
            { type: 'term', value: 'timeout', matchMode: 'contains' },
            { type: 'term', value: 'connection reset', matchMode: 'phrase' },
          ],
        },
        { type: 'term', value: 'err=\\d+', matchMode: 'regex', caseSensitive: false },
      ],
    }
    assert.equal(keywordExprToDsl(expr), '(timeout OR "connection reset") AND /err=\\d+/i')

    const fromExpr = legacyParamsToUnifiedQuery(
      new URLSearchParams(
        `namespace=prod&qexpr=${encodeURIComponent(JSON.stringify(expr))}&excl=${encodeURIComponent('["health","kube probe"]')}`,
      ),
    )
    assert.equal(
      fromExpr.query,
      'ns:prod (timeout OR "connection reset") AND /err=\\d+/i -health -"kube probe"',
    )

    const fromFormula = legacyParamsToUnifiedQuery(
      new URLSearchParams('qmode=formula&qf=(ERROR%20OR%20FATAL)%20AND%20%2Foom%2Fi&exclude=ping'),
    )
    assert.equal(fromFormula.query, '(ERROR OR FATAL) AND /oom/i -ping')
  })

  it('provides context-aware autocomplete suggestions for keys, @attributes, values, and operators', () => {
    const knownFields = [
      { name: 'service', label: 'Service', hits: 100 },
      { name: 'http.status', label: 'HTTP Status', hits: 42 },
      { name: 'region', label: 'Region', hits: 12 },
    ]
    const valuesCache = {
      service: [
        { value: 'order-service', hits: 90 },
        { value: 'pay-service', hits: 30 },
      ],
      '@http.status': [
        { value: '500', hits: 15 },
        { value: '502', hits: 8 },
      ],
    }

    const keySug = getDslAutocompleteSuggestions('st', 2, knownFields, valuesCache)
    assert.ok(keySug.some((s) => s.insertText === 'status:'))

    const attrSug = getDslAutocompleteSuggestions('@http', 5, knownFields, valuesCache)
    assert.ok(attrSug.some((s) => s.insertText === '@http.status:'))
    // Built-in fields like 'service' must not duplicate as '@service:'
    const allAt = getDslAutocompleteSuggestions('@', 1, knownFields, valuesCache)
    assert.equal(allAt.some((s) => s.label === '@service:'), false)

    const valSug = getDslAutocompleteSuggestions('status:er', 9, knownFields, valuesCache)
    assert.equal(valSug[0]?.label, 'error')
    assert.equal(valSug[0]?.insertText, 'status:error ')

    const cacheValSug = getDslAutocompleteSuggestions('app:ord', 7, knownFields, valuesCache)
    assert.equal(cacheValSug[0]?.label, 'order-service')
    assert.equal(cacheValSug[0]?.insertText, 'service:order-service ')

    const groupValSug = getDslAutocompleteSuggestions('service:(order-service OR pa', 28, knownFields, valuesCache)
    assert.equal(groupValSug[0]?.label, 'pay-service')
    assert.equal(groupValSug[0]?.insertText, 'pay-service')

    const attrValSug = getDslAutocompleteSuggestions('@http.status:"50', 17, knownFields, valuesCache)
    assert.deepEqual(
      attrValSug.map((s) => s.label),
      ['500', '502'],
    )
    assert.equal(attrValSug[0]?.insertText, '@http.status:500 ')
  })

  it('collects non-fatal syntax diagnostics for malformed quotes or parentheses', () => {
    const unclosedQuote = parseLogQueryDsl('service:"unclosed val')
    assert.ok(unclosedQuote.errors.length > 0)

    const unclosedParen = parseLogQueryDsl('(timeout OR 502')
    assert.ok(unclosedParen.errors.length > 0)
  })
})
