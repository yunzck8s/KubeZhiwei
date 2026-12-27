import assert from 'node:assert/strict'
import { registerHooks } from 'node:module'
import test, { afterEach } from 'node:test'
import { createRef, useImperativeHandle } from 'react'
import './heavy-module-stubs.ts'
import { act, cleanupDom, click, flush, mount, q } from './harness.tsx'
import { useZhiweiStore as useStore } from '../../src/stores/useZhiweiStore.ts'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})
const { ZhiweiThread } = await import('../../src/features/zhiwei/ZhiweiThread.tsx')
const { useZhiweiSessionLifecycle } = await import('../../src/features/zhiwei/useZhiweiSessionLifecycle.ts')
const { streamChat } = await import('../../src/api/ai.ts')
const originalFetch = globalThis.fetch
const sid = 'reconnect'
const runtime = () => useStore.getState().sessionsById[sid]
const noop = () => {}
const lifecycle = createRef<ReturnType<typeof useZhiweiSessionLifecycle>>()

afterEach(() => {
  cleanupDom()
  useStore.getState().setCurrentUser('signed-out', null)
  globalThis.fetch = originalFetch
})

function Probe() {
  const session = useZhiweiSessionLifecycle({
    activeSessionId: sid, loadSessions: noop, setSessions: noop, onEffortNote: noop,
  })
  useImperativeHandle(lifecycle, () => session)
  const rt = useStore((s) => s.sessionsById[sid])
  if (!rt) return null
  return <ZhiweiThread sessionId={sid} messages={rt.messages} streaming={rt.streaming}
    subagents={rt.subagents} maxTurnsPaused={null} quotaAlert={null} proposedExperiences={[]}
    providers={[]} providerId="" switchFor={null} switchPid=""
    onEditResend={noop} onSendPrompt={noop} onStop={noop} onOpenArtifact={noop} onNavigate={noop}
    onMarkConfirmStale={noop} onConfirmDecided={noop} onChangeSwitchPid={noop} onStartSwitch={noop}
    onConfirmSwitch={noop} onCancelSwitch={noop} onContinueMaxTurns={noop} onSummarizeNow={noop}
    onExperiencePublished={noop} onOpenMemoryPanel={noop} onOpenModelPicker={noop} onOpenModelsPanel={noop}
  />
}

const tool = { id: 'logs', name: 'Read', input: { file_path: 'app.log' } }
const step = { role: 'assistant', turn_id: 'A', text: '', tools: [tool] }
const answer = { role: 'assistant', turn_id: 'A', text: '最终定位到连接超时。', tools: [], stop_reason: 'stop' }
const detail = (...messages: unknown[]) => Response.json({ data: { session: { id: sid }, messages } })

async function reconnect(mode: 'normal' | 'beforeStart' | 'manualOpen' = 'normal') {
  const pending = Promise.withResolvers<Response>()
  const replay = Promise.withResolvers<Response>()
  let attaches = 0
  let reads = 0
  globalThis.fetch = async (input) => {
    const url = String(input)
    if (url.includes('/chat/attach')) {
      if (++attaches > 1) return replay.promise
      if (mode === 'beforeStart') return new Response('')
      // 回放中途 EOF，未收到 done。重连时服务端已释放本轮。
      const frames = [
        ['turn_start', { turn_id: 'A', message: '排查日志' }],
        ['tool_call_start', tool],
        ['tool_call_result', { tool_use_id: tool.id }],
        ['message_delta', { text: '本地片段' }],
      ]
      return new Response(frames.map(([event, data]) => `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`).join(''))
    }
    if (url.includes('/session/detail')) {
      reads++
      return pending.promise
    }
    return Response.json({ data: { entries: [] } })
  }
  useStore.getState().setCurrentUser('alice', null)
  if (mode === 'beforeStart') {
    useStore.getState().updateSessionRuntime(sid, (prev) => ({
      ...prev, messages: [{ role: 'assistant', turnId: 'previous', text: '上一轮回复', tools: [], confirms: [] }],
    }))
  }
  useStore.getState().setActiveRuns({
    [sid]: { session_id: sid, turn_id: 'A', title: 'A', status: 'running', started_at: '', pending_confirms: 0 },
  })
  await mount(<Probe />)
  await flush(300)
  assert.equal(attaches, 2)
  if (mode === 'manualOpen') {
    const toggle = q('.zw-turn-process-toggle')!
    await click(toggle)
    await click(toggle)
    assert.equal(toggle.getAttribute('aria-expanded'), 'true')
  }
  await act(async () => { replay.resolve(new Response(null, { status: 404 })) })
  await flush()
  assert.equal(reads, 1)
  assert.equal(runtime().streaming, false)
  assert.equal(runtime().messages.at(-1)?.streaming, false)
  assert.equal(runtime().abortFn, null)
  assert.equal(runtime().lastClosedTurnId, 'A')
  assert.equal(q('[data-conclusion="true"]'), null)
  return async (result: Response | Error) => {
    await act(async () => {
      if (result instanceof Error) pending.reject(result)
      else pending.resolve(result)
    })
    await flush()
  }
}

test('重连 404 后仅恢复同一回合的历史正文，清除已失效的流式分段', async () => {
  const finish = await reconnect()
  await finish(detail(step, answer, { ...answer, turn_id: 'B', text: '其他回合' }))
  assert.equal(runtime().messages.at(-1)?.text, answer.text)
  assert.equal(runtime().messages.at(-1)?.segs, undefined)
  assert.equal(q('[role="alert"]'), null)
  assert.ok(q('[data-conclusion="true"]')?.textContent?.includes(answer.text))
  assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
  await flush(1100)
  assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'false')
})

test('首个 turn_start 前断线，重连 404 也核实历史并保留上一轮', async () => {
  const finish = await reconnect('beforeStart')
  assert.ok(q('[role="alert"]')?.textContent?.includes('尚未确认'))
  await finish(detail({ role: 'user', text: '排查日志', turn_id: 'A', tools: [] }, step, answer))
  assert.deepEqual(runtime().messages.map((m) => m.text), ['上一轮回复', '排查日志', answer.text])
  assert.ok(q('[data-conclusion="true"]')?.textContent?.includes(answer.text))
  assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
  await flush(1100)
  assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'false')
})

test('同一回合已消费的追问和先前的工具过程一并恢复，不重复原始提问', async () => {
  const finish = await reconnect()
  const question = { role: 'user', text: '排查日志', turn_id: 'A', tools: [] }
  await finish(detail(question, step, { ...question, text: '请继续' }, answer))
  assert.deepEqual(runtime().messages.map((m) => m.text), ['排查日志', '', '请继续', answer.text])
  assert.equal(runtime().messages[1].tools[0].id, tool.id)
  assert.ok(q('.zw-turn-process-rail'))
  assert.ok(q('[data-reply-index="3"] [data-conclusion="true"]')?.textContent?.includes(answer.text))
  assert.equal(q('[data-reply-index="1"] .zw-turn-answer-head'), null)
  assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
  await flush(1100)
  assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'false')
})

const firstQuestion = { role: 'user', turn_id: 'A', text: '检查侧车', tools: [] }
const followQuestion = { ...firstQuestion, text: '补问端口' }
const initialReply = { ...answer, text: '副本正常' }
const finalReply = { ...answer, text: '侧车端口为 19192' }

async function startFollowUp() {
  globalThis.fetch = async () => Response.json({ data: { entries: [] } })
  useStore.getState().setCurrentUser('alice', null)
  await mount(<Probe />)
  const emit = lifecycle.current!.createEventHandler({ current: sid })
  const play = () => {
    emit('turn_start', { turn_id: 'A', message: firstQuestion.text })
    emit('tool_call_start', tool)
    emit('tool_call_result', { tool_use_id: tool.id })
    emit('queue_update', { steering: [], follow_up: [followQuestion.text] })
    emit('message_delta', { text: initialReply.text })
    emit('queue_update', { turn_id: 'A', consumed: followQuestion.text, steering: [], follow_up: [] })
    emit('message_delta', { text: finalReply.text })
  }
  await act(async () => play())
  return { emit, play }
}

function assertFollowUp() {
  assert.deepEqual(runtime().messages.map(m => m.text), [firstQuestion.text, initialReply.text, followQuestion.text, finalReply.text])
  assert.equal(document.querySelectorAll('.zw-turn-answer-head').length, 1)
  assert.ok(q('[data-reply-index="1"] .zw-turn-process-rail')?.textContent?.includes(initialReply.text))
  assert.ok(q('[data-reply-index="3"] [data-conclusion="true"]')?.textContent?.includes(finalReply.text))
}

test('实时追问和同轮重放保留提问顺序，完成后只给末答加标题，前序导轨延时折叠', async () => {
  const { emit, play } = await startFollowUp()
  await flush(80)
  assert.equal(q('.zw-turn-answer-head'), null)
  assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
  assert.equal(runtime().messages[1].text, initialReply.text)
  assert.equal(runtime().messages[3].text, finalReply.text)
  await act(async () => {
    play()
    emit('done', { turn_id: 'A' })
  })
  assertFollowUp()
  assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
  await flush(1100)
  assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'false')
})

test('离开页面后重新载入同轮追问，标题与实时一致且历史导轨默认收起', async () => {
  globalThis.fetch = async input => String(input).includes('/session/detail')
    ? detail(firstQuestion, step, initialReply, followQuestion, finalReply)
    : Response.json({ data: { entries: [] } })
  useStore.getState().setCurrentUser('alice', null)
  await mount(<Probe />)
  await act(async () => lifecycle.current!.loadSession(sid))
  assertFollowUp()
  assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'false')
})

for (const path of ['历史加载', '重连恢复']) {
  test(`${path}时首答达到长度上限、追问成功，过程按末答完成并折叠`, async () => {
    const saved = detail(firstQuestion, step, { ...initialReply, stop_reason: 'length' }, followQuestion, finalReply)
    if (path === '重连恢复') {
      const finish = await reconnect()
      await finish(saved)
      assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
      await flush(1100)
    } else {
      globalThis.fetch = async input => String(input).includes('/session/detail')
        ? saved : Response.json({ data: { entries: [] } })
      useStore.getState().setCurrentUser('alice', null)
      await mount(<Probe />)
      await act(async () => lifecycle.current!.loadSession(sid))
    }
    assertFollowUp()
    assert.ok(q('.zw-turn-process-toggle')?.textContent?.includes('已完成排查'))
    assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'false')
  })
}

test('追问中停止，已消费的消息保留，未消费及其他回合的追问不出现在对话内', async () => {
  const { emit } = await startFollowUp()
  await act(async () => {
    emit('queue_update', { turn_id: 'B', consumed: '过期', steering: [], follow_up: [] })
    emit('queue_update', { steering: [], follow_up: ['待处理'] })
    emit('stopped', { turn_id: 'A' })
  })
  assert.deepEqual(runtime().messages.map(m => m.text), [firstQuestion.text, initialReply.text, followQuestion.text, finalReply.text])
  assert.equal(q('.zw-turn-answer-head'), null)
  assert.ok(q('.zw-turn-process-toggle')?.textContent?.includes('排查已停止'))
  assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
})

test('同名追问连续消费并再次调用工具时，两处过程共享末答，下一轮独立判断', async () => {
  const { emit } = await startFollowUp()
  await act(async () => {
    emit('tool_call_start', { ...tool, id: 'second' })
    emit('tool_call_result', { tool_use_id: 'second' })
    emit('message_delta', { text: '端口可用' })
    emit('queue_update', { turn_id: 'A', consumed: followQuestion.text, steering: [], follow_up: [] })
    emit('message_delta', { text: '再次核对无误' })
  })
  assert.equal(q('.zw-turn-answer-head'), null)
  await act(async () => {
    emit('done', { turn_id: 'A' })
    emit('turn_start', { turn_id: 'B', message: firstQuestion.text })
    emit('message_delta', { text: '无需工具的下一轮' })
    emit('done', { turn_id: 'B' })
  })
  assert.equal(document.querySelectorAll('.zw-turn-answer-head').length, 1)
  assert.ok(q('[data-reply-index="5"] [data-conclusion]')?.textContent?.includes('再次核对无误'))
  assert.equal(runtime().messages.filter(m => m.text === followQuestion.text).length, 2)
  await flush(1100)
  assert.equal(document.querySelectorAll('.zw-turn-process-toggle[aria-expanded="false"]').length, 2)
})

for (const [firstReason, reason, label] of [
  ['stop', 'aborted', '排查已停止'], ['stop', 'error', '排查中断'], ['stop', 'length', '排查中断'],
  ['length', 'aborted', '排查已停止'],
]) {
  test(`历史追问末答为 ${reason} 时，首答（${firstReason}）不能变成结论或覆盖末答状态`, async () => {
    globalThis.fetch = async input => String(input).includes('/session/detail')
      ? detail(firstQuestion, step, { ...initialReply, stop_reason: firstReason }, followQuestion,
        { ...finalReply, stop_reason: reason, text: reason === 'aborted' ? '' : '不完整片段' })
      : Response.json({ data: { entries: [] } })
    useStore.getState().setCurrentUser('alice', null)
    await mount(<Probe />)
    await act(async () => lifecycle.current!.loadSession(sid))
    assert.equal(q('.zw-turn-answer-head'), null)
    assert.ok(q('.zw-turn-process-toggle')?.textContent?.includes(label))
    assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
  })
}

for (const [code, label] of [['output_truncated', '排查中断'], ['aborted', '排查已停止']]) {
  test(`追问实时 ${code} 保留正文和展开的首答过程，不标记结论`, async () => {
    const { emit } = await startFollowUp()
    await act(async () => emit('error', { turn_id: 'A', code, message: '输出中断' }))
    assert.equal(q('.zw-turn-answer-head'), null)
    assert.ok(q('.zw-turn-process-toggle')?.textContent?.includes(label))
    assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
    assert.ok(q('[data-reply-index="3"]')?.textContent?.includes(finalReply.text))
  })
}

for (const [name, tail] of [
  ['缺少结束原因', [{ ...finalReply, stop_reason: undefined }]],
  ['只有任务工具', [{ ...finalReply, stop_reason: 'toolUse', tools: [{ ...tool, name: 'TodoWrite' }] },
    { ...followQuestion, text: '', results: [{ tool_use_id: tool.id }] }]],
] as const) {
  test(`普通历史追问${name}时不标记结论`, async () => {
    globalThis.fetch = async input => String(input).includes('/session/detail')
      ? detail(firstQuestion, step, initialReply, followQuestion, ...tail)
      : Response.json({ data: { entries: [] } })
    useStore.getState().setCurrentUser('alice', null)
    await mount(<Probe />)
    await act(async () => lifecycle.current!.loadSession(sid))
    assert.equal(q('.zw-turn-answer-head'), null)
    assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
    assert.ok(q('[data-reply-index="3"]')?.textContent?.includes(finalReply.text))
  })
}

for (const [terminal, complete] of [['done', true], ['done', false], ['no_live_turn', true]] as const) {
  test(`追问回放被截断后收到 ${terminal}，等待历史核实（完整历史=${complete}）`, async () => {
    const { emit } = await startFollowUp()
    const pending = Promise.withResolvers<Response>()
    globalThis.fetch = async input => String(input).includes('/session/detail')
      ? pending.promise : Response.json({ data: { entries: [] } })
    await act(async () => {
      emit('buffer_overflow', {})
      if (terminal === 'done') emit('done', { turn_id: 'A' })
      else emit('error', { code: terminal, message: '回放不完整' })
    })
    assert.equal(q('.zw-turn-answer-head'), null)
    assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
    await act(async () => pending.resolve(detail(firstQuestion, step, initialReply, followQuestion,
      { ...finalReply, text: '从历史核实的完整回复', stop_reason: complete ? 'stop' : 'length' })))
    await flush()
    if (complete) {
      assert.ok(q('[data-reply-index="3"] [data-conclusion]')?.textContent?.includes('从历史核实的完整回复'))
      assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
      await flush(1100)
      assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'false')
    } else {
      assert.equal(q('.zw-turn-answer-head'), null)
      assert.ok(q('[role="alert"]')?.textContent?.includes('尚未确认本轮结果'))
    }
  })
}

test('重连前用户手动展开，恢复后不强制折叠', async () => {
  const finish = await reconnect('manualOpen')
  await finish(detail(step, answer))
  await flush(1100)
  assert.equal(q('.zw-turn-process-toggle')?.getAttribute('aria-expanded'), 'true')
})

for (const [label, outcome] of [
  ['中止', detail(step, { ...answer, stop_reason: 'aborted' })],
  ['模型失败', detail(step, { ...answer, stop_reason: 'error' })],
  ['无结束原因', detail(step, { ...answer, stop_reason: undefined })],
  ['有排队消息', detail(step, answer, { role: 'user', turn_id: 'A', text: '继续', tools: [] })],
  ['读取失败', new Error('offline')],
  ['被截断', Response.json({ data: { session: { id: sid }, messages: [step, answer], messages_truncated: true } })],
  ['仅返回 truncated', Response.json({ data: { session: { id: sid }, messages: [step, answer], truncated: true } })],
  ['找不到对应回合', detail({ ...answer, turn_id: 'B' })],
  ['只有中间步骤', detail({ ...step, text: '准备继续' })],
] as const) {
  test(`重连 404 且历史${label}时展示中断提示，保留本地片段`, async () => {
    const finish = await reconnect()
    await finish(outcome)
    assert.ok(q('[role="alert"]')?.textContent?.includes('尚未确认本轮结果'))
    assert.ok(q('.zw-turn-process-rail')?.textContent?.includes('本地片段'))
    assert.equal(q('[data-conclusion="true"]'), null)
  })
}

test('迟到的重连历史不能覆盖新回合', async () => {
  const finish = await reconnect()
  await act(async () => lifecycle.current!.createEventHandler({ current: sid })('turn_start', { turn_id: 'B', message: '新问题' }))
  await finish(detail(step, answer))
  assert.equal(runtime().activeTurnId, 'B')
  assert.equal(runtime().messages.at(-1)?.streaming, true)
  assert.equal(runtime().messages.some((m) => m.text === answer.text), false)
})

test('切换用户后忽略旧用户的重连历史', async () => {
  const finish = await reconnect()
  await act(async () => useStore.getState().setCurrentUser('bob', null))
  await finish(detail(step, answer))
  assert.equal(runtime(), undefined)
  assert.equal(q('[data-conclusion="true"]'), null)
})

test('停止请求先于 stopped 帧完成，保留未刷新的本地片段并标为已停止', async () => {
  globalThis.fetch = async () => Response.json({ data: { entries: [] } })
  useStore.getState().setCurrentUser('alice', null)
  await mount(<Probe />)
  await act(async () => {
    const emit = lifecycle.current!.createEventHandler({ current: sid })
    emit('turn_start', { turn_id: 'A', message: '排查日志' })
    emit('tool_call_start', tool)
    emit('tool_call_result', { tool_use_id: tool.id })
    emit('message_delta', { text: '本地片段' })
    emit('queue_update', { steering: ['补充'], follow_up: ['继续'] })
    useStore.getState().stopAndClearSessionStream(sid)
    lifecycle.current!.finishTurn(sid)
  })
  assert.equal(runtime().messages.at(-1)?.streaming, false)
  assert.ok(q('.zw-turn-process-toggle')?.textContent?.includes('排查已停止'))
  assert.deepEqual(runtime().steerQueue, [])
  assert.deepEqual(runtime().followUpQueue, [])
  assert.ok(q('.zw-turn-process-rail')?.textContent?.includes('本地片段'))
  assert.equal(q('[data-conclusion="true"]'), null)
})

test('新发 POST 404 保留原始错误，不触发重连历史查询', async () => {
  const requests: string[] = []
  globalThis.fetch = async (input) => {
    requests.push(String(input))
    return Response.json({ msg: '会话不存在' }, { status: 404 })
  }
  useStore.getState().setCurrentUser('alice', null)
  useStore.getState().updateSessionRuntime(sid, (prev) => ({
    ...prev, streaming: true, turnOrigin: 'local', awaitingLocalTurnStart: true,
    messages: [{ role: 'assistant', text: '', streaming: true, tools: [], confirms: [] }],
  }))
  await mount(<Probe />)
  await act(async () => {
    streamChat({ message: '检查' }, { onEvent: lifecycle.current!.createEventHandler({ current: sid }) })
  })
  assert.equal(requests.filter((url) => url.includes('/session/detail')).length, 0)
  assert.equal(runtime().messages.at(-1)?.error?.message, '会话不存在')
  assert.equal(runtime().messages.at(-1)?.streaming, false)
})
