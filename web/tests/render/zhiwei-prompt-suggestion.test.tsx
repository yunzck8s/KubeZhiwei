import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { registerHooks } from 'node:module'
import { act, useState } from 'react'
import { cleanupDom, click, mount } from './harness.tsx'
import { NEW_SESSION_ID, useZhiweiStore } from '../../src/stores/useZhiweiStore.ts'
import { useZhiweiPromptSuggestions } from '../../src/stores/useZhiweiPromptSuggestions.ts'
import { receivePromptSuggestion } from '../../src/features/zhiwei/useZhiweiMemorySync.ts'
import { emptyBuffers, processZhiweiSseEvent } from '../../src/features/zhiwei/zhiweiStreamProcessor.ts'
import type { AiProvider } from '../../src/api/ai.ts'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) {
      return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    }
    return nextLoad(url, context)
  },
})

const { AssistantMessageBubble } = await import('../../src/components/ai/ChatMessageBubbles.tsx')
const { ChatComposer } = await import('../../src/components/ai/ChatComposer.tsx')
const { ZhiweiComposer } = await import('../../src/features/zhiwei/ZhiweiComposer.tsx')

const MOCK_PROVIDER: AiProvider = {
  id: 'p1',
  name: 'Mock Provider',
  template: 'openai',
  base_url: 'http://localhost',
  api_key: '',
  enabled: true,
  created_at: '',
  updated_at: '',
  models: [
    {
      id: 'm1',
      label: 'Mock Model',
      context_window: 128000,
      effort_levels: ['low', 'medium', 'high'],
    },
  ],
}

afterEach(() => {
  cleanupDom()
  useZhiweiPromptSuggestions.getState().resetAll()
  useZhiweiStore.getState().setCurrentUser('')
})

function keyDown(el: HTMLElement, init: KeyboardEventInit) {
  const ev = new KeyboardEvent('keydown', { bubbles: true, cancelable: true, ...init })
  el.dispatchEvent(ev)
  return ev
}

test('AssistantMessageBubble does not render legacy FollowUpSuggestions chips after diagnostic reply', async () => {
  const view = await mount(
    <AssistantMessageBubble
      assistantLabel="知微助手"
      streaming={false}
      rawMarkdown="【结论】检测到 Pod 发生 OOMKilled，建议检查内存 Limit 配置。"
    >
      <p>【结论】检测到 Pod 发生 OOMKilled，建议检查内存 Limit 配置。</p>
    </AssistantMessageBubble>,
  )
  assert.equal(view.container.querySelector('[data-cds="FollowUpSuggestions"]'), null)
  assert.ok(view.container.querySelector('[data-cds="AssistantMessage"]'))
})

test('ChatComposer ghost text visibility rules (empty, typing, streaming, readOnly, IME, shell mode)', async () => {
  const noop = () => {}
  const placeholder = '继续追问，或键入 / @ #'
  const suggestion = '检查该 Pod 上一实例的退出日志'

  const base = {
    value: '',
    onChange: noop,
    onSubmit: noop,
    onCancel: noop,
    loading: false,
    placeholder,
    promptSuggestion: suggestion,
  }

  // Empty & idle -> visible, native placeholder hidden
  let view = await mount(<ChatComposer {...base} />)
  const ghost = view.container.querySelector('[data-cds="PromptGhostSuggestion"]')
  const textarea = view.container.querySelector('textarea')!
  assert.ok(ghost)
  assert.ok(ghost.textContent?.includes(suggestion))
  assert.equal(textarea.getAttribute('placeholder'), '')

  // IME composing -> hidden until compositionend
  await act(() => {
    textarea.dispatchEvent(new Event('compositionstart', { bubbles: true }))
  })
  assert.equal(view.container.querySelector('[data-cds="PromptGhostSuggestion"]'), null)
  await act(() => {
    textarea.dispatchEvent(new Event('compositionend', { bubbles: true }))
  })
  assert.ok(view.container.querySelector('[data-cds="PromptGhostSuggestion"]'))
  view.unmount()

  // Non-empty value hides ghost text and restores the native placeholder attribute
  view = await mount(<ChatComposer {...base} value="正在输入" />)
  assert.equal(view.container.querySelector('[data-cds="PromptGhostSuggestion"]'), null)
  assert.equal(view.container.querySelector('textarea')!.getAttribute('placeholder'), placeholder)
  view.unmount()

  // Streaming / loading -> hidden
  view = await mount(<ChatComposer {...base} loading />)
  assert.equal(view.container.querySelector('[data-cds="PromptGhostSuggestion"]'), null)
  view.unmount()

  // Read-only -> hidden
  view = await mount(<ChatComposer {...base} readOnly />)
  assert.equal(view.container.querySelector('[data-cds="PromptGhostSuggestion"]'), null)
  view.unmount()

  // Shell mode -> hidden
  view = await mount(<ChatComposer {...base} value="! ls" allowPlatformShell />)
  assert.equal(view.container.querySelector('[data-cds="PromptGhostSuggestion"]'), null)
  view.unmount()
})

test('ChatComposer accepts ghost text on Tab, ArrowRight, and badge click without auto-submitting; Esc dismisses; Enter does nothing', async () => {
  const suggestion = '对比近期内存水位与 Limit 配置'

  function Harness({
    onSubmit,
    onAccept,
    onDismiss,
  }: {
    onSubmit: (t: string) => void
    onAccept: () => void
    onDismiss: () => void
  }) {
    const [val, setVal] = useState('')
    return (
      <ChatComposer
        value={val}
        onChange={setVal}
        onSubmit={onSubmit}
        onCancel={() => {}}
        loading={false}
        promptSuggestion={suggestion}
        onAcceptSuggestion={onAccept}
        onDismissSuggestion={onDismiss}
      />
    )
  }

  // Tab acceptance
  let submits = 0
  let accepts = 0
  let dismisses = 0
  let view = await mount(
    <Harness onSubmit={() => submits++} onAccept={() => accepts++} onDismiss={() => dismisses++} />,
  )
  let textarea = view.container.querySelector('textarea')!
  await act(() => {
    const ev = keyDown(textarea, { key: 'Tab' })
    assert.equal(ev.defaultPrevented, true)
  })
  assert.equal(textarea.value, suggestion)
  assert.equal(accepts, 1)
  assert.equal(submits, 0)
  view.unmount()

  // ArrowRight acceptance
  submits = 0
  accepts = 0
  view = await mount(
    <Harness onSubmit={() => submits++} onAccept={() => accepts++} onDismiss={() => dismisses++} />,
  )
  textarea = view.container.querySelector('textarea')!
  await act(() => {
    const ev = keyDown(textarea, { key: 'ArrowRight' })
    assert.equal(ev.defaultPrevented, true)
  })
  assert.equal(textarea.value, suggestion)
  assert.equal(accepts, 1)
  assert.equal(submits, 0)
  view.unmount()

  // Click Tab badge acceptance
  submits = 0
  accepts = 0
  view = await mount(
    <Harness onSubmit={() => submits++} onAccept={() => accepts++} onDismiss={() => dismisses++} />,
  )
  const tabBtn = view.container.querySelector<HTMLButtonElement>('[data-cds="PromptGhostSuggestion"] button')!
  assert.ok(tabBtn)
  await click(tabBtn)
  textarea = view.container.querySelector('textarea')!
  assert.equal(textarea.value, suggestion)
  assert.equal(accepts, 1)
  assert.equal(submits, 0)
  view.unmount()

  // Escape dismisses without filling draft
  submits = 0
  accepts = 0
  dismisses = 0
  view = await mount(
    <Harness onSubmit={() => submits++} onAccept={() => accepts++} onDismiss={() => dismisses++} />,
  )
  textarea = view.container.querySelector('textarea')!
  await act(() => {
    const ev = keyDown(textarea, { key: 'Escape' })
    assert.equal(ev.defaultPrevented, true)
  })
  assert.equal(textarea.value, '')
  assert.equal(dismisses, 1)
  assert.equal(accepts, 0)
  assert.equal(submits, 0)

  // Enter on empty box must NOT auto-send ghost suggestion
  await act(() => {
    keyDown(textarea, { key: 'Enter' })
  })
  assert.equal(submits, 0)
  assert.equal(textarea.value, '')
  view.unmount()
})

test('useZhiweiPromptSuggestions guards stale turn_id, dismissal, migration, and user switch with ZhiweiComposer', async () => {
  useZhiweiStore.getState().setCurrentUser('alice')
  useZhiweiPromptSuggestions.getState().setCurrentUser('alice')

  const sid = 'sess-1'
  useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => ({
    ...prev,
    lastClosedTurnId: 'turn-2',
    messages: [
      { role: 'user', text: '排查 OOM', tools: [], confirms: [], turnId: 'turn-2' },
      { role: 'assistant', text: '【结论】内存不足', tools: [], confirms: [], turnId: 'turn-2' },
    ],
  }))

  // Stale turn_id is ignored in ZhiweiComposer
  useZhiweiPromptSuggestions.getState().setSuggestion({
    session_id: sid,
    turn_id: 'turn-1',
    suggestion: '过期建议不应展示',
  })

  const noop = () => {}
  const view = await mount(
    <ZhiweiComposer
      sessionId={sid}
      hasMessages
      streaming={false}
      providers={[MOCK_PROVIDER]}
      providerId="p1"
      modelId="m1"
      effort="medium"
      effortPulseNonce={0}
      modelLocked={false}
      permissionMode="default"
      canBypassPermissions={false}
      usageMetrics={{ inputTokens: 0, outputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0 }}
      attachments={[]}
      uploading={false}
      onAddFiles={noop}
      onRemoveAttachment={noop}
      onSubmit={noop}
      onCancel={noop}
      onPickModel={noop}
      onPickEffort={noop}
      onChangePermissionMode={noop}
    />,
  )
  assert.equal(view.container.querySelector('[data-cds="PromptGhostSuggestion"]'), null)

  // Matching turn_id arrives via nested payload -> displayed
  await act(() => {
    receivePromptSuggestion({
      prompt_suggestion: {
        session_id: sid,
        turn_id: 'turn-2',
        suggestion: '查看最近 24h 容器内存峰值',
      },
    })
  })
  const ghost = view.container.querySelector('[data-cds="PromptGhostSuggestion"]')
  assert.ok(ghost)
  assert.ok(ghost.textContent?.includes('查看最近 24h 容器内存峰值'))

  // Escape dismisses and blocks late SSE / hydration resurrection
  const textarea = view.container.querySelector('textarea')!
  await act(() => {
    keyDown(textarea, { key: 'Escape' })
  })
  assert.equal(view.container.querySelector('[data-cds="PromptGhostSuggestion"]'), null)
  await act(() => {
    receivePromptSuggestion({
      session_id: sid,
      turn_id: 'turn-2',
      suggestion: '不应复活的建议',
    })
    useZhiweiPromptSuggestions.getState().hydrateSessionSuggestion(sid, {
      session_id: 'other-id',
      turn_id: 'turn-2',
      suggestion: '水合也不应复活',
    })
  })
  assert.equal(view.container.querySelector('[data-cds="PromptGhostSuggestion"]'), null)

  // Hydration normalizes session_id for a fresh turn
  await act(() => {
    useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => ({
      ...prev,
      lastClosedTurnId: 'turn-3',
      messages: [
        ...prev.messages,
        { role: 'assistant', text: '新结论', tools: [], confirms: [], turnId: 'turn-3' },
      ],
    }))
    useZhiweiPromptSuggestions.getState().hydrateSessionSuggestion(sid, {
      session_id: 'wrong-id',
      turn_id: 'turn-3',
      suggestion: '导出本次诊断报告',
    })
  })
  assert.equal(useZhiweiPromptSuggestions.getState().bySession[sid]?.session_id, sid)
  assert.ok(
    view.container
      .querySelector('[data-cds="PromptGhostSuggestion"]')
      ?.textContent?.includes('导出本次诊断报告'),
  )

  // invalidateSession clears entry and dismisses prior turn
  useZhiweiPromptSuggestions.getState().invalidateSession(sid, 'turn-3')
  assert.equal(useZhiweiPromptSuggestions.getState().bySession[sid], undefined)
  useZhiweiPromptSuggestions.getState().setSuggestion({
    session_id: sid,
    turn_id: 'turn-3',
    suggestion: '已失效回合不应写回',
  })
  assert.equal(useZhiweiPromptSuggestions.getState().bySession[sid], undefined)

  // migrateSessionKey moves suggestion and dismissed keys
  useZhiweiPromptSuggestions.getState().setSuggestion({
    session_id: NEW_SESSION_ID,
    turn_id: 'turn-new',
    suggestion: '继续分析新会话',
  })
  useZhiweiPromptSuggestions.getState().dismissTurn(NEW_SESSION_ID, 'turn-old')
  useZhiweiPromptSuggestions.getState().setSuggestion({
    session_id: NEW_SESSION_ID,
    turn_id: 'turn-new',
    suggestion: '继续分析新会话',
  })
  useZhiweiPromptSuggestions.getState().migrateSessionKey(NEW_SESSION_ID, 'sess-real')
  assert.equal(useZhiweiPromptSuggestions.getState().bySession[NEW_SESSION_ID], undefined)
  assert.equal(useZhiweiPromptSuggestions.getState().bySession['sess-real']?.session_id, 'sess-real')
  assert.equal(useZhiweiPromptSuggestions.getState().dismissedKeys['sess-real:turn-old'], true)

  // User switch clears everything
  useZhiweiPromptSuggestions.getState().setCurrentUser('bob')
  assert.deepEqual(useZhiweiPromptSuggestions.getState().bySession, {})
  assert.deepEqual(useZhiweiPromptSuggestions.getState().dismissedKeys, {})
  view.unmount()
})

test('invalidateSession dismisses existing entry on cold reload and ZhiweiComposer suppresses ghost on failed, stopped, or turnless latest reply', async () => {
  useZhiweiStore.getState().setCurrentUser('alice')
  useZhiweiPromptSuggestions.getState().setCurrentUser('alice')

  const sid = 'sess-cold'
  // Cold reload: message turnId hydrated while lastClosedTurnId is null
  useZhiweiPromptSuggestions.getState().hydrateSessionSuggestion(sid, {
    session_id: sid,
    turn_id: 'turn-cold-1',
    suggestion: '检查 Pod 重启事件',
  })
  useZhiweiPromptSuggestions.getState().invalidateSession(sid)
  assert.equal(useZhiweiPromptSuggestions.getState().bySession[sid], undefined)
  assert.equal(useZhiweiPromptSuggestions.getState().dismissedKeys[`${sid}:turn-cold-1`], true)
  useZhiweiPromptSuggestions.getState().setSuggestion({
    session_id: sid,
    turn_id: 'turn-cold-1',
    suggestion: '迟到 SSE 不应复活',
  })
  assert.equal(useZhiweiPromptSuggestions.getState().bySession[sid], undefined)

  // Stale lastClosedTurnId = 'turn-1', but Turn 2 assistant message failed / stopped / lacks turnId
  const noop = () => {}
  const renderComposer = () =>
    mount(
      <ZhiweiComposer
        sessionId={sid}
        hasMessages
        streaming={false}
        providers={[MOCK_PROVIDER]}
        providerId="p1"
        modelId="m1"
        effort="medium"
        effortPulseNonce={0}
        modelLocked={false}
        permissionMode="default"
        canBypassPermissions={false}
        usageMetrics={{ inputTokens: 0, outputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0 }}
        attachments={[]}
        uploading={false}
        onAddFiles={noop}
        onRemoveAttachment={noop}
        onSubmit={noop}
        onCancel={noop}
        onPickModel={noop}
        onPickEffort={noop}
        onChangePermissionMode={noop}
      />,
    )

  useZhiweiPromptSuggestions.getState().setSuggestion({
    session_id: sid,
    turn_id: 'turn-1',
    suggestion: '来自上一轮的旧建议',
  })

  // Case 1: failed Turn 2
  useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => ({
    ...prev,
    lastClosedTurnId: 'turn-1',
    messages: [
      { role: 'assistant', text: '旧结论', tools: [], confirms: [], turnId: 'turn-1' },
      { role: 'assistant', text: '', tools: [], confirms: [], turnId: 'turn-1', error: { code: 'err', message: '失败' } },
    ],
  }))
  let view = await renderComposer()
  assert.equal(view.container.querySelector('[data-cds="PromptGhostSuggestion"]'), null)
  view.unmount()

  // Case 2: stopped Turn 2
  useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => ({
    ...prev,
    lastClosedTurnId: 'turn-1',
    messages: [
      { role: 'assistant', text: '旧结论', tools: [], confirms: [], turnId: 'turn-1' },
      { role: 'assistant', text: '部分输出', tools: [], confirms: [], turnId: 'turn-1', interruption: 'stopped' },
    ],
  }))
  view = await renderComposer()
  assert.equal(view.container.querySelector('[data-cds="PromptGhostSuggestion"]'), null)
  view.unmount()

  // Case 3: turnless Turn 2 assistant message must NOT fall back to older lastClosedTurnId
  useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => ({
    ...prev,
    lastClosedTurnId: 'turn-1',
    messages: [
      { role: 'assistant', text: '旧结论', tools: [], confirms: [], turnId: 'turn-1' },
      { role: 'assistant', text: '无 turnId 回复', tools: [], confirms: [] },
    ],
  }))
  view = await renderComposer()
  assert.equal(view.container.querySelector('[data-cds="PromptGhostSuggestion"]'), null)
  view.unmount()
})

test('replayed turn_start does not self-dismiss the active turn or delete its suggestion', () => {
  useZhiweiStore.getState().setCurrentUser('alice')
  useZhiweiPromptSuggestions.getState().setCurrentUser('alice')

  const sid = 'sess-replay'
  useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => ({
    ...prev,
    lastClosedTurnId: 'turn-replay-1',
    messages: [
      { role: 'assistant', text: '上一轮结论', tools: [], confirms: [], turnId: 'turn-replay-1' },
      { role: 'assistant', text: '重连中输出', tools: [], confirms: [], turnId: 'turn-replay-2', streaming: true },
    ],
  }))

  const buf = emptyBuffers()
  const buffersMap = new Map([[sid, buf]])
  const deps = {
    buffersMap,
    getBuf: () => buf,
    scheduleFlush: () => {},
    onLoadSessions: () => {},
    onUpdateSessionTitle: () => {},
    onEffortNote: () => {},
    onBumpArtifactNonce: () => {},
  }

  // Case 1: replayed turn_start while active turn's message already carries normTid
  processZhiweiSseEvent({ current: sid }, 'turn_start', { turn_id: 'turn-replay-2', message: '继续排查' }, Date.now(), deps)
  assert.equal(useZhiweiPromptSuggestions.getState().dismissedKeys[`${sid}:turn-replay-1`], true)
  assert.equal(useZhiweiPromptSuggestions.getState().dismissedKeys[`${sid}:turn-replay-2`], undefined)

  // Turn 2 finishes -> its suggestion is accepted and stored
  useZhiweiPromptSuggestions.getState().setSuggestion({
    session_id: sid,
    turn_id: 'turn-replay-2',
    suggestion: '核对节点磁盘 IO',
  })
  assert.equal(useZhiweiPromptSuggestions.getState().bySession[sid]?.suggestion, '核对节点磁盘 IO')

  // Case 2: replayed turn_start after suggestion for normTid already arrived preserves it
  processZhiweiSseEvent({ current: sid }, 'turn_start', { turn_id: 'turn-replay-2', message: '继续排查' }, Date.now(), deps)
  assert.equal(useZhiweiPromptSuggestions.getState().bySession[sid]?.turn_id, 'turn-replay-2')
  assert.equal(useZhiweiPromptSuggestions.getState().bySession[sid]?.suggestion, '核对节点磁盘 IO')
  assert.equal(useZhiweiPromptSuggestions.getState().dismissedKeys[`${sid}:turn-replay-2`], undefined)
})
