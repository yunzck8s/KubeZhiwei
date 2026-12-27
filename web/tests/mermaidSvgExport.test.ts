import test from 'node:test'
import assert from 'node:assert/strict'
import { parseSvgViewBox, replaceCssVars } from '../src/lib/mermaidSvgExport.ts'

test('parseSvgViewBox parses space and comma separated values including negative origins', () => {
  assert.deepEqual(parseSvgViewBox('0 0 640 320'), { minX: 0, minY: 0, width: 640, height: 320 })
  assert.deepEqual(parseSvgViewBox('-10, -20.5, 400.25, 210'), {
    minX: -10,
    minY: -20.5,
    width: 400.25,
    height: 210,
  })
})

test('parseSvgViewBox rejects missing, malformed, or non-positive viewBox dimensions', () => {
  assert.equal(parseSvgViewBox(null), null)
  assert.equal(parseSvgViewBox(''), null)
  assert.equal(parseSvgViewBox('0 0 100'), null)
  assert.equal(parseSvgViewBox('0 0 0 100'), null)
  assert.equal(parseSvgViewBox('0 0 100 -5'), null)
  assert.equal(parseSvgViewBox('0 0 NaN 100'), null)
})

test('replaceCssVars resolves plain tokens, fallback values with commas, and nested vars', () => {
  const tokens: Record<string, string> = {
    '--cds-surface-2': '#151922',
    '--font-cjk-sans-fallback': '"PingFang SC", "Microsoft YaHei"',
    '--font-anthropic-sans': '"Geist Variable", var(--font-cjk-sans-fallback), sans-serif',
  }
  const resolve = (name: string) => tokens[name] ?? ''

  assert.equal(replaceCssVars('var(--cds-surface-2)', resolve), '#151922')
  assert.equal(
    replaceCssVars('var(--missing-color, rgba(255, 0, 0, 0.5))', resolve),
    'rgba(255, 0, 0, 0.5)',
  )
  assert.equal(
    replaceCssVars('var(--font-anthropic-sans)', resolve),
    '"Geist Variable", "PingFang SC", "Microsoft YaHei", sans-serif',
  )
  assert.equal(
    replaceCssVars('var(--missing-a, var(--cds-surface-2))', resolve),
    '#151922',
  )
  assert.equal(replaceCssVars('var(--unknown)', resolve), 'var(--unknown)')
})

test('replaceCssVars guards against cyclic references without infinite recursion', () => {
  const cyclic: Record<string, string> = {
    '--loop-a': 'var(--loop-b)',
    '--loop-b': 'var(--loop-a)',
    '--self': 'var(--self, #abcdef)',
  }
  const resolve = (name: string) => cyclic[name] ?? ''

  assert.equal(replaceCssVars('var(--loop-a)', resolve), 'var(--loop-a)')
  assert.equal(replaceCssVars('var(--self)', resolve), '#abcdef')
})
