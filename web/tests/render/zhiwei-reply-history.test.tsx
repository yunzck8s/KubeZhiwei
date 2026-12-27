import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act } from 'react'
import { registerHooks } from 'node:module'
import './heavy-module-stubs.ts'
import { cleanupDom, click, flush, mount } from './harness.tsx'
import { useZhiweiStore } from '../../src/stores/useZhiweiStore.ts'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})
const { ZhiweiThread } = await import('../../src/features/zhiwei/ZhiweiThread.tsx')
afterEach(cleanupDom)

test('同题历史回复可导航，赞踩与重试仅填入草稿，只读模式仅保留浏览', async () => {
  const sid = 'reply-history'
  const edits: string[] = []
  const messages = ['网关异常', '内存', '网关异常'].flatMap((text, i) => [
    { role: 'user' as const, text, tools: [], confirms: [] },
    { role: 'assistant' as const, text: '回复' + i, tools: [], confirms: [], streaming: false },
  ])
  const noop = () => {}
  useZhiweiStore.getState().setSessionDraftInput(sid, '草稿')
  const providers: never[] = []
  const subagents = {}
  const render = (readOnly: boolean, output = edits) => (
    <ZhiweiThread
      sessionId={sid} messages={messages} readOnly={readOnly} streaming={false}
      subagents={subagents} maxTurnsPaused={null} quotaAlert={null} proposedExperiences={[]}
      providers={providers} providerId="" switchFor={null} switchPid=""
      onEditResend={(text) => output.push(text)} onSendPrompt={() => assert.fail('不应直接发送')}
      onStop={noop} onOpenArtifact={noop} onNavigate={noop} onMarkConfirmStale={noop}
      onConfirmDecided={noop} onChangeSwitchPid={noop} onStartSwitch={noop} onConfirmSwitch={noop}
      onCancelSwitch={noop} onContinueMaxTurns={noop} onSummarizeNow={noop} onExperiencePublished={noop}
      onOpenMemoryPanel={noop} onOpenModelPicker={noop} onOpenModelsPanel={noop}
    />
  )
  const view = await mount(render(false))
  await flush(25)
  const query = (label: string) => view.container.querySelector(`[aria-label^="${label}"]`)
  assert.equal(view.container.querySelectorAll('[aria-label="下一条同题回复"]').length, 2)
  await click(query('下一条同题回复'))
  assert.equal(document.activeElement?.getAttribute('data-reply-index'), '5')
  await click(query('有帮助，'))
  await click(query('无帮助，'))
  await click(query('重新生成（'))
  assert.match(edits[0], /^草稿\n.*网关异常.*验证步骤/)
  assert.match(edits[1], /^草稿\n.*网关异常.*其他可能原因/)
  assert.equal(edits[2], '草稿\n网关异常')
  // 中间行没有同题版本，复用历史行时必须调用当前会话最新的回调。
  const latest: string[] = []
  await act(async () => view.root.render(render(false, latest)))
  const middle = view.container.querySelector('[data-reply-index="3"]')!
  await click(middle.querySelector('[aria-label^="重新生成（"]'))
  assert.deepEqual(latest, ['草稿\n内存'])
  assert.equal(edits.length, 3)
  await act(async () => view.root.render(render(true)))
  assert.equal(middle.querySelector('[aria-label^="重新生成（"]'), null)
  view.unmount()
  const readonly = await mount(render(true))
  await flush(25)
  assert.ok(readonly.container.querySelector('[aria-label="下一条同题回复"]'))
  assert.equal(readonly.container.querySelector('[aria-label^="有帮助，"],[aria-label^="无帮助，"],[aria-label^="重新生成（"]'), null)
})

test('审批提交后切换会话，延迟响应仍回到原会话', async () => {
  const calls: string[] = []
  const noop = () => {}
  const original = globalThis.fetch
  const pending = Promise.withResolvers<Response>()
  let submitted = false
  globalThis.fetch = async (input) => {
    assert.match(String(input), /agent\/chat\/confirm/)
    submitted = true
    return pending.promise
  }
  const render = (sid: string) => (
    <ZhiweiThread sessionId={sid} activeTurnId={sid} streaming
      messages={[{ role: 'assistant', text: '', tools: [], confirms: [{
        tool_use_id: sid, turnId: sid, status: 'pending', name: 'Write', input: { file_path: 'test.md', content: 'test' },
      }] }]}
      subagents={{}} maxTurnsPaused={null} quotaAlert={null} proposedExperiences={[]}
      providers={[]} providerId="" switchFor={null} switchPid=""
      onEditResend={noop} onSendPrompt={noop} onStop={noop} onOpenArtifact={noop} onNavigate={noop}
      onMarkConfirmStale={noop} onConfirmDecided={() => calls.push(sid)}
      onChangeSwitchPid={noop} onStartSwitch={noop} onConfirmSwitch={noop}
      onCancelSwitch={noop} onContinueMaxTurns={noop} onSummarizeNow={noop} onExperiencePublished={noop}
      onOpenMemoryPanel={noop} onOpenModelPicker={noop} onOpenModelsPanel={noop}
    />
  )
  try {
    const view = await mount(render('original'))
    await flush(30)
    await click([...view.container.querySelectorAll('button')].find(b => b.textContent?.includes('单次批准')) ?? null)
    assert.equal(submitted, true)
    await act(async () => view.root.render(render('other')))
    await act(async () => {
      pending.resolve(Response.json({ msg: 'ok', data: {} }))
      await pending.promise
    })
    await flush(20)
    assert.deepEqual(calls, ['original'])
  } finally {
    globalThis.fetch = original
  }
})
