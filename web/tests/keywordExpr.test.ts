import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  compareRfc3339Nano,
  createEmptyStage,
  createTermItem,
  decodeKeywordStateFromSearchParams,
  encodeKeywordStateToParams,
  exprToStages,
  extractHighlightMatchers,
  formatKeywordFormula,
  parseKeywordFormula,
  parseQuickTokenToTerm,
  resolveEffectiveQuery,
  stagesToExpr,
  validateRegexRE2,
} from '../src/lib/keywordExpr.ts'

describe('keywordExpr boolean parser, CNF stage round-trip, and RE2 diagnostics', () => {
  it('parses operator precedence (implicit AND > explicit AND > OR) and parentheses', () => {
    const { expr, error } = parseKeywordFormula('(ERROR OR Exception) orderId /timeout=\\d+/i')
    assert.equal(error, null)
    assert.ok(expr && expr.type === 'and')
    assert.equal(expr.children.length, 3)
    assert.equal(expr.children[0].type, 'or')
    assert.equal(expr.children[1].type === 'term' && expr.children[1].value, 'orderId')
    assert.equal(expr.children[2].type === 'term' && expr.children[2].matchMode, 'regex')
    assert.equal(expr.children[2].type === 'term' && expr.children[2].caseSensitive, false)
  })

  it('round-trips visual stages <-> AST <-> formula losslessly for CNF expressions', () => {
    const stages = [
      createEmptyStage([
        createTermItem('ERROR', { caseSensitive: true }),
        createTermItem('deadlock found', { matchMode: 'phrase', caseSensitive: false }),
      ]),
      createEmptyStage([
        createTermItem('api/v1/orders', { matchMode: 'contains', caseSensitive: false }),
      ]),
      createEmptyStage([
        createTermItem('path[/:]id=\\d+', { matchMode: 'regex', caseSensitive: true }),
      ]),
    ]
    const expr = stagesToExpr(stages)
    const formula = formatKeywordFormula(expr)
    assert.equal(formula, '(cs:ERROR OR "deadlock found") AND ~"api/v1/orders" AND /path[\\/:]id=\\d+/')

    const reparsed = parseKeywordFormula(formula)
    assert.equal(reparsed.error, null)
    const backToStages = exprToStages(reparsed.expr)
    assert.equal(backToStages.lossless, true)
    assert.equal(backToStages.stages.length, 3)
    assert.equal(backToStages.stages[0].terms[0].caseSensitive, true)
    assert.equal(backToStages.stages[0].terms[1].matchMode, 'phrase')
    assert.equal(backToStages.stages[1].terms[0].value, 'api/v1/orders')
    assert.equal(backToStages.stages[2].terms[0].value, 'path[/:]id=\\d+')
  })

  it('handles unescaped slashes inside regex character classes and escaped trailing backslashes', () => {
    const charClass = parseKeywordFormula('/http[/:]2\\.0/i AND status')
    assert.equal(charClass.error, null)
    assert.ok(charClass.expr && charClass.expr.type === 'and')
    assert.equal(
      charClass.expr.children[0].type === 'term' && charClass.expr.children[0].value,
      'http[/:]2\\.0',
    )

    const quickEvenBackslash = parseQuickTokenToTerm('/foo\\\\/i')
    assert.equal(quickEvenBackslash.matchMode, 'regex')
    assert.equal(quickEvenBackslash.value, 'foo\\\\')
    assert.equal(quickEvenBackslash.caseSensitive, false)
  })

  it('rejects RE2-incompatible lookarounds/backreferences and malformed formulas with clear errors', () => {
    assert.ok(validateRegexRE2('foo(?=bar)')?.includes('RE2'))
    assert.ok(validateRegexRE2('(foo)\\1')?.includes('RE2'))
    assert.ok(parseKeywordFormula('(ERROR OR WARN').error)
    assert.ok(parseKeywordFormula('ERROR OR )').error)
    assert.ok(parseKeywordFormula('()').error)
    assert.ok(parseKeywordFormula('"unclosed phrase').error)
    // Attached word right after closing quote must NOT silently eat 'c' from 'cat'
    assert.ok(parseKeywordFormula('"hello"cat').error)
  })

  it('distributes non-CNF nested OR-over-AND into bounded CNF stages and marks lossless=false', () => {
    const { expr, error } = parseKeywordFormula('(A AND B) OR C')
    assert.equal(error, null)
    const converted = exprToStages(expr)
    assert.equal(converted.lossless, false)
    assert.equal(converted.stages.length, 2) // (A OR C) AND (B OR C)
  })

  it('encodes and decodes URL search params (including legacy keyword/exclude backward compatibility)', () => {
    const legacyParams = new URLSearchParams('keyword=OutOfMemory&exclude=health')
    const decodedLegacy = decodeKeywordStateFromSearchParams(legacyParams)
    assert.equal(decodedLegacy.mode, 'visual')
    assert.equal(decodedLegacy.stages[0].terms[0].value, 'OutOfMemory')
    assert.deepEqual(decodedLegacy.excludes, ['health'])

    const encoded = new URLSearchParams()
    encodeKeywordStateToParams(decodedLegacy, encoded)
    assert.equal(encoded.has('keyword'), false)
    assert.ok(encoded.get('qexpr'))
    assert.equal(encoded.get('excl'), '["health"]')

    const resolved = resolveEffectiveQuery(decodeKeywordStateFromSearchParams(encoded))
    assert.equal(resolved.error, null)
    assert.deepEqual(resolved.excludes, ['health'])
    const matchers = extractHighlightMatchers(resolved.expr)
    assert.equal(matchers.length, 1)
    assert.equal(matchers[0].stageIndex, 0)
  })

  it('compares RFC3339Nano timestamps at full nanosecond precision without Date.parse truncation', () => {
    assert.equal(
      compareRfc3339Nano(
        '2026-11-02T09:00:00.123456788Z',
        '2026-11-02T09:00:00.123456789Z',
      ),
      -1,
    )
    assert.equal(
      compareRfc3339Nano(
        '2026-11-02T09:00:00.123456789Z',
        '2026-11-02T09:00:00.123456789Z',
      ),
      0,
    )
    assert.equal(
      compareRfc3339Nano(
        '2026-11-02T17:00:00.000000002+08:00',
        '2026-11-02T09:00:00.000000001Z',
      ),
      1,
    )
  })
})
