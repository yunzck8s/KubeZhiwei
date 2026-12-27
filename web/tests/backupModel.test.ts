import test from 'node:test'
import assert from 'node:assert/strict'
import { parseNs, phaseTone, scheduleCronHint } from '../src/views/backup/backupModel.ts'

test('parseNs: 逗号 / 空白分隔，去空项', () => {
  assert.deepEqual(parseNs('prod, staging  dev,,'), ['prod', 'staging', 'dev'])
  assert.deepEqual(parseNs(' * '), ['*'])
  assert.deepEqual(parseNs('  '), [])
})

test('phaseTone: Velero 状态映射到 Badge tone（原 antd Tag success / processing / error / default）', () => {
  for (const p of ['Completed', 'Enabled', 'Available', 'completed']) assert.equal(phaseTone(p), 'success', p)
  for (const p of ['InProgress', 'New', 'WaitingForPluginOperations']) assert.equal(phaseTone(p), 'info', p)
  for (const p of ['Failed', 'PartiallyFailed', 'FailedValidation']) assert.equal(phaseTone(p), 'error', p)
  for (const p of ['', 'Deleting', 'Unavailable']) assert.equal(phaseTone(p), 'neutral', p)
})

test('scheduleCronHint: 以固定说明开头，句末是句号', () => {
  const h = scheduleCronHint('')
  assert.ok(h.startsWith('分 时 日 月 周，如 30 2 * * *。'))
  assert.ok(h.endsWith('。'))
})
