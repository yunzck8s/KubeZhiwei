// 写文件工具的结果回来前，预览只显示内存缓冲、不读盘；Write 失败不读盘；写入成功后只读一次。
// 用真实的 processZhiweiSseEvent 驱动 store：第一次 Write 失败（工具未声明），重试后成功。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import './heavy-module-stubs.ts'
import { act, cleanupDom, flush, mount, q } from './harness.tsx'
import { ArtifactPanel } from '../../src/components/ai/ArtifactPanel.tsx'
import type { PanelData } from '../../src/components/ai/PanelSections.tsx'
import { emptyBuffers, flushSessionDeltaBuffer, processZhiweiSseEvent } from '../../src/features/zhiwei/zhiweiStreamProcessor.ts'
import { useZhiweiStore } from '../../src/stores/useZhiweiStore.ts'

const realFetch = globalThis.fetch
afterEach(() => {
  cleanupDom()
  globalThis.fetch = realFetch
})

const panel: PanelData = { streaming: true, todos: [], timeline: [], outputs: [], connectors: [], refs: [] }

test('写入结果回来前不读盘，失败不读盘，成功后只读一次', async () => {
  const sid = 'live-read-pods'
  const onDisk = new Set<string>()
  const reads: number[] = []
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    if (url.includes('/api/agent/files/read')) {
      const ok = onDisk.has('pods.md')
      reads.push(ok ? 200 : 404)
      return ok
        ? Response.json({ msg: 'ok', data: { name: 'pods.md', text: '# 落盘版本', truncated: false } })
        : Response.json({ msg: '文件不存在', data: null }, { status: 404 })
    }
    return Response.json({ msg: 'ok', data: {} })
  }) as typeof fetch

  // 结果帧里的 refreshNonce 自增走 React state，与 zustand 的 liveWrite 更新分两次提交。
  let pendingBumps = 0
  let bump: () => void = () => {}
  function Harness() {
    const liveWrite = useZhiweiStore((s) => s.sessionsById[sid]?.liveWrite ?? null)
    const [nonce, setNonce] = useState(0)
    bump = () => setNonce((n) => n + 1)
    return (
      <ArtifactPanel sessionId={sid} filePath="pods.md" onSelectFile={() => {}} refreshNonce={nonce}
        panel={panel} liveWrite={liveWrite} docked />
    )
  }
  const buf = emptyBuffers()
  const noop = () => {}
  const deps = {
    buffersMap: new Map([[sid, buf]]), getBuf: () => buf, scheduleFlush: () => flushSessionDeltaBuffer(sid, buf),
    onLoadSessions: noop, onUpdateSessionTitle: noop, onEffortNote: noop, onBumpArtifactNonce: () => { pendingBumps++ },
  }
  const emit = (event: string, data: Parameters<typeof processZhiweiSseEvent>[2] = {}) =>
    act(async () => processZhiweiSseEvent({ current: sid }, event, data, Date.now(), deps))
  const applyBumps = () => act(async () => {
    for (; pendingBumps > 0; pendingBumps--) bump()
  })
  const write = async (id: string, content: string) => {
    await emit('tool_input_delta', { tool_use_id: id, name: 'Write', file_path: 'pods.md', content: content.slice(0, 4) })
    await emit('tool_input_delta', { tool_use_id: id, name: 'Write', file_path: 'pods.md', content })
    await emit('tool_call_start', { id, name: 'Write', input: { file_path: 'pods.md', content } })
  }

  await emit('turn_start', { turn_id: 't-pods', message: '写 pods.md' })
  // 首个 tool_input_delta 让 pods.md 进入本轮产物后，预览才自动弹出。
  await emit('tool_input_delta', { tool_use_id: 'w1', name: 'Write', file_path: 'pods.md', content: '# 统' })
  await mount(<Harness />)
  await write('w1', '# 统计\n第一次')
  await flush(20)
  assert.deepEqual(reads, [], '工具输入传完、结果回来前不读盘')
  assert.match(q('[data-cds="ArtifactPanel"]')?.textContent ?? '', /第一次/, '显示内存缓冲')

  await emit('tool_call_result', { tool_use_id: 'w1', is_error: true, preview: 'Tool Write not found' })
  await applyBumps()
  await flush(20)
  assert.deepEqual(reads, [], '写入失败、文件没有落盘时不读盘')
  assert.match(q('[data-cds="LiveWriteFailedNotice"]')?.textContent ?? '', /未落盘/, '提示本次写入未成功')
  assert.match(q('[data-cds="ArtifactPanel"]')?.textContent ?? '', /第一次/, '失败后仍显示尝试写入的内容')

  await write('w2', '# 统计\n第二次')
  await flush(20)
  assert.deepEqual(reads, [], '重试写入期间不读盘')
  assert.ok(!q('[data-cds="LiveWriteFailedNotice"]'), '重试开始后不再提示失败')

  onDisk.add('pods.md')
  await emit('tool_call_result', { tool_use_id: 'w2', is_error: false, preview: 'File written: ./pods.md' })
  await flush(20)
  await applyBumps()
  await flush(30)
  assert.deepEqual(reads, [200], '写入成功后只读一次')
  assert.match(q('[data-cds="ArtifactPanel"]')?.textContent ?? '', /落盘版本/)
})

test('已存在文件上的 Edit 失败：清掉缓冲，回读一次磁盘内容，不提示未落盘', async () => {
  const sid = 'live-read-edit'
  const reads: number[] = []
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    if (url.includes('/api/agent/files/read')) {
      reads.push(200)
      return Response.json({ msg: 'ok', data: { name: 'notes.md', text: '# 磁盘原文', truncated: false } })
    }
    return Response.json({ msg: 'ok', data: {} })
  }) as typeof fetch
  function Harness() {
    const liveWrite = useZhiweiStore((s) => s.sessionsById[sid]?.liveWrite ?? null)
    return (
      <ArtifactPanel sessionId={sid} filePath="notes.md" onSelectFile={() => {}} refreshNonce={0}
        panel={panel} liveWrite={liveWrite} docked />
    )
  }
  const buf = emptyBuffers()
  const noop = () => {}
  const deps = {
    buffersMap: new Map([[sid, buf]]), getBuf: () => buf, scheduleFlush: () => flushSessionDeltaBuffer(sid, buf),
    onLoadSessions: noop, onUpdateSessionTitle: noop, onEffortNote: noop, onBumpArtifactNonce: noop,
  }
  const emit = (event: string, data: Parameters<typeof processZhiweiSseEvent>[2] = {}) =>
    act(async () => processZhiweiSseEvent({ current: sid }, event, data, Date.now(), deps))
  await emit('turn_start', { turn_id: 't-edit', message: '改 notes.md' })
  const edit = { file_path: 'notes.md', old_string: '不存在的片段', new_string: '新内容' }
  await emit('tool_input_delta', { tool_use_id: 'e1', name: 'Edit', ...edit })
  await mount(<Harness />)
  await emit('tool_call_start', { id: 'e1', name: 'Edit', input: edit })
  await flush(20)
  assert.deepEqual(reads, [], 'Edit 结果回来前不读盘')
  await emit('tool_call_result', { tool_use_id: 'e1', is_error: true, preview: 'old_string not found' })
  await flush(30)
  assert.deepEqual(reads, [200], 'Edit 失败后回读一次磁盘')
  assert.ok(!q('[data-cds="LiveWriteFailedNotice"]'))
  assert.match(q('[data-cds="ArtifactPanel"]')?.textContent ?? '', /磁盘原文/)
})

test('一次成功写入：liveWrite 结束与 refreshNonce 自增分两次提交时，也只读一次盘', async () => {
  const sid = 'live-read-once'
  const reads: string[] = []
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    if (url.includes('/api/agent/files/read')) {
      reads.push(url)
      return Response.json({ msg: 'ok', data: { name: 'a.md', text: '# 落盘', truncated: false } })
    }
    return Response.json({ msg: 'ok', data: {} })
  }) as typeof fetch
  const live = (streaming: boolean) => ({ path: 'a.md', toolName: 'Write', content: '# 缓冲', streaming })
  const view = (streaming: boolean, nonce: number) => (
    <ArtifactPanel sessionId={sid} filePath="a.md" onSelectFile={() => {}} refreshNonce={nonce}
      panel={panel} liveWrite={live(streaming)} docked />
  )
  const m = await mount(view(true, 0))
  await flush(20)
  assert.equal(reads.length, 0)
  await act(async () => m.root.render(view(false, 0)))
  await flush(20)
  await act(async () => m.root.render(view(false, 1)))
  await flush(30)
  assert.equal(reads.length, 1, `只读一次：${reads.length}`)
  assert.match(q('[data-cds="ArtifactPanel"]')?.textContent ?? '', /落盘/)
})
