import test from 'node:test'
import assert from 'node:assert/strict'
import { UPLOAD_FORM_DEFAULTS, checkArchiveFileOnSelect, uploadFormSchema } from '../../src/views/market/marketUploadSchema.ts'

// R4-M-B：上传弹窗校验从 message.warning 链改成 zod，文案一字不改，错误落在对应字段
const file = (name: string, size = 10) => new File([new Uint8Array(size)], name)
const issues = (v: Partial<typeof UPLOAD_FORM_DEFAULTS>) => {
  const r = uploadFormSchema.safeParse({ ...UPLOAD_FORM_DEFAULTS, ...v })
  return r.success ? [] : r.error.issues.map((i) => `${String(i.path[0])}: ${i.message}`)
}

test('单包模式：未选文件 / 空文件 / 未知格式', () => {
  assert.deepEqual(issues({}), ['archiveFile: 请先选择离线应用包 (.tar.gz)、Chart (.tgz) 或镜像包 (.tar)'])
  assert.deepEqual(issues({ archiveFile: file('a.tar.gz', 0) }), ['archiveFile: 所选离线包为空文件，无法上传'])
  assert.deepEqual(issues({ archiveFile: file('a.zip') }), ['archiveFile: 仅支持 .tar.gz、.tar.xz、.txz、.tgz 或 .tar 格式的文件'])
  assert.deepEqual(issues({ archiveFile: file('a.tar.xz') }), [])
})

test('单包模式：纯镜像 .tar 需要应用 ID，工具镜像除外', () => {
  const msg = 'appId: 上传已有应用镜像热更新 (.tar) 时请填写目标应用 ID，或将包类型选为「独立工具镜像」'
  assert.deepEqual(issues({ archiveFile: file('a.tar') }), [msg])
  assert.deepEqual(issues({ archiveFile: file('a.tar'), appId: ' x ' }), [])
  assert.deepEqual(issues({ archiveFile: file('a.tar'), appType: 'tool_image' }), [])
  assert.deepEqual(issues({ archiveFile: file('a.tar'), runtimeType: 'tool_image' }), [])
})

test('拆分模式：至少选一个、Chart / 镜像格式、仅镜像需应用 ID', () => {
  assert.deepEqual(issues({ mode: 'split' }), ['chartFile: 请至少选择 Chart (.tgz) 或一个镜像 (.tar) 文件'])
  assert.deepEqual(issues({ mode: 'split', chartFile: file('c.tar') }), ['chartFile: Chart 文件必须为非空 .tgz 或 .tar.gz'])
  assert.deepEqual(issues({ mode: 'split', imageFiles: [file('i.txt')] }), ['imageFiles: 镜像文件 i.txt 必须为非空 .tar、.tar.gz、.tgz、.tar.xz 或 .txz'])
  assert.deepEqual(issues({ mode: 'split', imageFiles: [file('i.tar')] }), ['appId: 仅上传镜像文件时请填写目标应用 ID，或将包类型选为「独立工具镜像」'])
  assert.deepEqual(issues({ mode: 'split', chartFile: file('c.tgz'), imageFiles: [file('i.tar')] }), [])
})

test('选文件时的即时校验', () => {
  assert.equal(checkArchiveFileOnSelect(file('a.tgz')), null)
  assert.equal(checkArchiveFileOnSelect(file('a.tgz', 0)), '所选文件为空（0 字节），请重新选择')
  assert.equal(checkArchiveFileOnSelect(file('a.zip')), '仅支持 .tar.gz、.tar.xz、.txz、.tgz 或 .tar 格式的离线包/镜像包')
})
