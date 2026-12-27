import { test } from 'node:test'
import assert from 'node:assert/strict'
import { dumpFailure } from '../src/lib/dumpFailure.ts'

test('legacy dump errors never expose stderr or infer an OOM kill', () => {
  const secret = 'stderr: https://s3/?X-Amz-Signature=secret'
  const old = (error_message: string) => dumpFailure({ error_message })
  assert.match(old('执行jmap失败: 7: Unable to open socket file: target process not responding ' + secret).reason, /JVM/)
  assert.equal(old('执行jmap失败: command terminated with exit code 137, ' + secret).reason, '进程被强制终止（137）')
  assert.equal(old(secret.repeat(500)).reason, old('').reason)
  assert.doesNotMatch(old(secret).reason, /secret/)
})

test('new dump errors use the safe summary and localized stage', () => {
  assert.deepEqual(dumpFailure({ failure_stage: 'upload', failure_code: 'timeout', error_message: '上传超时' }), { stage: '上传到对象存储', reason: '上传超时' })
})
