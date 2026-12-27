import test from 'node:test'
import assert from 'node:assert/strict'
import { progressFill } from '../src/components/ui/progress-bar-model.ts'

// R3b 审查 J-13：NaN 不能变成 scaleX(NaN)；scaleX 压扁圆角，水平半径要按比例放大回去。
test('progressFill clamps to 0..100 and maps NaN / Infinity to 0', () => {
  assert.equal(progressFill(150, 8).value, 100)
  assert.equal(progressFill(-5, 8).value, 0)
  assert.equal(progressFill(Number.NaN, 8).value, 0)
  assert.equal(progressFill(Number.POSITIVE_INFINITY, 8).value, 0)
  assert.equal(progressFill(Number.NaN, 8).scale, 0)
  assert.equal(progressFill(50, 8).scale, 0.5)
})

test('progressFill keeps the end caps round after scaleX (horizontal radius = vertical radius / scale)', () => {
  assert.equal(progressFill(100, 8).borderRadius, '4px / 4px')
  assert.equal(progressFill(50, 8).borderRadius, '8px / 4px')
  assert.equal(progressFill(5, 8).borderRadius, '80px / 4px')
  // 0% 时比例下限 1%：半径有限，不出现 Infinity
  assert.equal(progressFill(0, 8).borderRadius, '400px / 4px')
  assert.doesNotMatch(progressFill(Number.NaN, 8).borderRadius, /Infinity|NaN/)
})
