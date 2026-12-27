import test from 'node:test'
import assert from 'node:assert/strict'
import { act } from 'react'
import { cleanupDom, mount } from './harness.tsx'
import { createZhiweiStore, NEW_SESSION_ID, useZhiweiStore as useStore } from '../../src/stores/useZhiweiStore.ts'
import { registerHooks } from 'node:module'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})
const { ZhiweiComposer } = await import('../../src/features/zhiwei/ZhiweiComposer.tsx')

test('持续对话输入只更新草稿，消息订阅仍能接收流式内容', async () => {
  useStore.getState().setCurrentUser('alice')
  const store = useStore.getState()
  const sid = NEW_SESSION_ID
  store.updateSessionRuntime(sid, (prev) => ({
    ...prev,
    streaming: true,
    messages: Array.from({ length: 100 }, () => ({
      role: 'assistant' as const, text: '历史消息', tools: [], confirms: [],
    })),
  }))
  let renders = 0
  function WorkspaceProbe() {
    const sessions = useStore((s) => s.sessionsById)
    renders++
    return <div>{sessions[sid].messages.length}</div>
  }
  const noop = () => {}
  const view = await mount(
    <>
      <WorkspaceProbe />
      <ZhiweiComposer
        sessionId="" streaming providers={[]} providerId="" modelId="" effort="medium"
        effortPulseNonce={0} modelLocked={false} permissionMode="default" canBypassPermissions={false}
        usageMetrics={{ inputTokens: 0, outputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0 }}
        attachments={[]} uploading={false} onAddFiles={noop} onRemoveAttachment={noop}
        onSubmit={noop} onCancel={noop} onPickModel={noop} onPickEffort={noop} onChangePermissionMode={noop}
      />
    </>,
  )
  try {
    const input = view.container.querySelector('textarea')!
    const initial = renders
    let draft = ''
    for (const char of '请继续分析这次故障的原因') {
      draft += char
      await act(() => {
        Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')!.set!.call(input, draft)
        input.dispatchEvent(new Event('input', { bubbles: true }))
      })
      assert.equal(useStore.getState().draftsById[sid], draft)
      assert.equal(input.value, draft)
    }
    assert.equal(renders - initial, 0)
    await act(() => store.updateSessionRuntime(sid, (prev) => ({
      ...prev, messages: [...prev.messages, { role: 'assistant', text: '新增', tools: [], confirms: [] }],
    })))
    assert.equal(renders - initial, 1)
    assert.equal(input.value, draft)
    await act(() => store.setSessionDraftInput(sid, ''))
    assert.equal(input.value, '')
  } finally {
    view.unmount()
    cleanupDom()
  }
})

test('新会话转正保留草稿，清空、切换和重建互不影响，切换用户重置草稿', () => {
  const useStore = createZhiweiStore('alice')
  const store = useStore.getState()
  const draft = () => {
    const state = useStore.getState()
    return state.draftsById[state.activeSessionId] ?? ''
  }
  store.setSessionDraftInput(NEW_SESSION_ID, '第一条')
  store.promoteNewSession('s1')
  assert.equal(draft(), '第一条')
  store.setSessionDraftInput('s1', '')
  assert.equal(draft(), '')
  store.setSessionDraftInput('s1', '追问')
  store.startNewSession()
  assert.equal(draft(), '')
  store.setSessionDraftInput(NEW_SESSION_ID, '临时')
  store.startNewSession()
  assert.equal(draft(), '')
  store.switchSession('s1')
  assert.equal(draft(), '追问')
  store.setCurrentUser('bob')
  assert.deepEqual(useStore.getState().draftsById, {})
})
