import test from 'node:test'
import assert from 'node:assert/strict'
import { tagTone } from '../src/views/workload-detail/detailShared.ts'
import { KIND_TAG, VOL_TYPE_COLOR } from '../src/views/workload-detail/workloadDetailModel.ts'

// R4-WL-D：详情页沿用 model 里的 antd Tag 预设色名，迁移后统一经 tagTone 映射到 Badge tone（手册 §3.3）。
test('tagTone: 手册 §3.3 的映射', () => {
  assert.equal(tagTone('blue'), 'info')
  assert.equal(tagTone('processing'), 'info')
  assert.equal(tagTone('cyan'), 'interact')
  assert.equal(tagTone('purple'), 'neutral')
  assert.equal(tagTone('orange'), 'warning')
  assert.equal(tagTone('success'), 'success')
  assert.equal(tagTone('error'), 'error')
  assert.equal(tagTone('default'), 'neutral')
  assert.equal(tagTone(undefined), 'neutral')
})

test('tagTone: model 里出现的每个预设色名都有映射（未知色名会静默落到 neutral）', () => {
  const known = new Set(['default', 'processing', 'blue', 'geekblue', 'cyan', 'purple', 'orange', 'gold', 'green', 'success', 'warning', 'error'])
  for (const c of [...Object.values(KIND_TAG), ...Object.values(VOL_TYPE_COLOR)]) {
    assert.ok(known.has(c), `未映射的 Tag 色名：${c}`)
  }
})
