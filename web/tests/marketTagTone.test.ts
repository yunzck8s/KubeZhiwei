import test from 'node:test'
import assert from 'node:assert/strict'
import { tagColorToTone } from '../src/views/market/marketTagTone.ts'

// R4-M-A 审查 §3 第 4 条：antd Tag color 预设 → Badge tone（手册 §3.3）
test('tagColorToTone：按手册映射，未知值回 neutral', () => {
  assert.equal(tagColorToTone('success'), 'success')
  assert.equal(tagColorToTone('processing'), 'info')
  assert.equal(tagColorToTone('error'), 'error')
  assert.equal(tagColorToTone('warning'), 'warning')
  assert.equal(tagColorToTone('blue'), 'info')
  assert.equal(tagColorToTone('geekblue'), 'info')
  assert.equal(tagColorToTone('cyan'), 'interact')
  assert.equal(tagColorToTone('orange'), 'warning')
  assert.equal(tagColorToTone('purple'), 'neutral')
  assert.equal(tagColorToTone('default'), 'neutral')
  assert.equal(tagColorToTone('magenta'), 'neutral')
  assert.equal(tagColorToTone(undefined), 'neutral')
})
