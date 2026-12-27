// 2026-12-24：流式期间「【结论】」开头的末段正文提前落位、过程组同步收起、回退至多一次，子代理计数与代码围栏标签。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { registerHooks } from 'node:module'
import './heavy-module-stubs.ts'
import { act, cleanupDom, flush, mount, q, qa } from './harness.tsx'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})

const { ZhiweiThread } = await import('../../src/features/zhiwei/ZhiweiThread.tsx')
const { emptyBuffers, flushSessionDeltaBuffer, processZhiweiSseEvent } = await import('../../src/features/zhiwei/zhiweiStreamProcessor.ts')
const { useZhiweiStore } = await import('../../src/stores/useZhiweiStore.ts')

afterEach(() => cleanupDom())

const noop = () => {}

function setup(sid: string) {
  const runtime = () => useZhiweiStore.getState().sessionsById[sid]
  const buf = emptyBuffers()
  const deps = {
    buffersMap: new Map([[sid, buf]]), getBuf: () => buf, scheduleFlush: () => flushSessionDeltaBuffer(sid, buf),
    onLoadSessions: noop, onUpdateSessionTitle: noop, onEffortNote: noop, onBumpArtifactNonce: noop,
  }
  const emit = (event: string, data: Parameters<typeof processZhiweiSseEvent>[2] = {}) =>
    processZhiweiSseEvent({ current: sid }, event, data, Date.now(), deps)
  const tool = (id: string, name = 'mcp__kubea__query_logs', input: unknown = {}) => {
    emit('tool_call_start', { id, name, input })
    emit('tool_call_result', { tool_use_id: id })
  }
  const view = (subagents = runtime().subagents) => {
    const { messages, streaming, quotaAlert, maxTurnsPaused } = runtime()
    return (
      <ZhiweiThread
        sessionId={sid} messages={messages} streaming={streaming} subagents={subagents}
        maxTurnsPaused={maxTurnsPaused} quotaAlert={quotaAlert} proposedExperiences={[]}
        providers={[]} providerId="" switchFor={null} switchPid=""
        onEditResend={noop} onSendPrompt={noop} onStop={noop} onOpenArtifact={noop} onNavigate={noop}
        onMarkConfirmStale={noop} onConfirmDecided={noop} onChangeSwitchPid={noop} onStartSwitch={noop}
        onConfirmSwitch={noop} onCancelSwitch={noop} onContinueMaxTurns={noop} onSummarizeNow={noop}
        onExperiencePublished={noop} onOpenMemoryPanel={noop} onOpenModelPicker={noop} onOpenModelsPanel={noop}
      />
    )
  }
  return { runtime, emit, tool, view }
}

const toggle = () => q('[data-cds="TurnProcessGroup"] .zw-turn-process-toggle') as HTMLButtonElement
const heads = () => qa('.zw-turn-answer-head').length

test('【结论】开头的末段正文在流式中提前落位，过程组直接收起，done 不再二次收起', async () => {
  const { emit, tool, view } = setup('settle-early')
  emit('turn_start', { turn_id: 't-early', message: '查询当前活跃告警' })
  tool('e-1')
  emit('message_delta', { text: '正在查看告警。' })
  const m = await mount(view())
  const refresh = async () => act(async () => m.root.render(view()))
  assert.equal(heads(), 0, '过程播报不标结论')
  assert.equal(toggle().getAttribute('aria-expanded'), 'true')

  tool('e-2')
  emit('message_delta', { text: '【结论】当前有 2 条活跃告警，均来自 kube-system。\n\n【证据】' })
  await refresh()
  assert.equal(heads(), 1, '提前落位后出现唯一的结论标题')
  const conclusion = q('.zw-turn-step[data-conclusion="true"]')
  assert.ok(conclusion?.textContent?.includes('当前有 2 条活跃告警'))
  assert.equal(conclusion?.getAttribute('data-live'), 'true', '流式中的结论段带颜色淡入标记')
  assert.equal(q('.zw-turn-process-rail')?.textContent?.includes('当前有 2 条活跃告警'), false)
  assert.equal(toggle().getAttribute('aria-expanded'), 'false', '提前落位同步收起过程组')
  assert.match(toggle().textContent ?? '', /已完成排查 · 2 次工具/)
  assert.doesNotMatch(toggle().textContent ?? '', /自动收起/)

  emit('message_delta', { text: '\n\n【建议】按风险从低到高处置。' })
  await refresh()
  emit('done')
  await refresh()
  assert.equal(heads(), 1)
  assert.equal(q('.zw-turn-step[data-conclusion="true"]')?.hasAttribute('data-live'), false)
  assert.equal(toggle().getAttribute('aria-expanded'), 'false', 'done 不重新展开')
  assert.doesNotMatch(toggle().textContent ?? '', /自动收起/, 'done 不再显示 1s 倒计时')
  await flush(1100)
  assert.equal(toggle().getAttribute('aria-expanded'), 'false')
  m.unmount()
})

test('【结论】→新工具→回退→完成：回退一次后不再提前落位，完成时只有一个结论标题', async () => {
  const { emit, tool, view } = setup('settle-rollback')
  emit('turn_start', { turn_id: 't-rollback', message: '排查' })
  tool('r-1')
  emit('message_delta', { text: '【结论】初步判断为磁盘压力。' })
  const m = await mount(view())
  const refresh = async () => act(async () => m.root.render(view()))
  assert.equal(heads(), 1)
  assert.equal(toggle().getAttribute('aria-expanded'), 'false')

  tool('r-2')
  await refresh()
  assert.equal(heads(), 0, '新工具到来后结论退回导轨')
  assert.ok(q('.zw-turn-process-rail')?.textContent?.includes('初步判断为磁盘压力'))
  assert.equal(toggle().getAttribute('aria-expanded'), 'true', '回退时清掉收起')

  emit('message_delta', { text: '【结论】确认为节点磁盘压力。' })
  await refresh()
  assert.equal(heads(), 0, '回退过一次的回合不再提前落位')
  assert.equal(toggle().getAttribute('aria-expanded'), 'true')

  emit('done')
  await refresh()
  assert.equal(heads(), 1, '完成时按 12-23 规则只提升末段')
  assert.ok(q('.zw-turn-step[data-conclusion="true"]')?.textContent?.includes('确认为节点磁盘压力'))
  assert.ok(toggle().textContent?.includes('自动收起'), '完成后沿用 1s 自动收起')
  await flush(1100)
  assert.equal(toggle().getAttribute('aria-expanded'), 'false')
  m.unmount()
})

test('无标记正文保持 12-23 行为：流式期间留在导轨，完成后才提升', async () => {
  const { emit, tool, view } = setup('settle-plain')
  emit('turn_start', { turn_id: 't-plain', message: '排查' })
  tool('p-1')
  emit('message_delta', { text: '最终根因：revision 已被压缩。' })
  const m = await mount(view())
  assert.equal(heads(), 0)
  assert.equal(toggle().getAttribute('aria-expanded'), 'true')
  emit('done')
  await act(async () => m.root.render(view()))
  assert.equal(heads(), 1)
  assert.ok(toggle().textContent?.includes('自动收起'))
  m.unmount()
})

test('一次 Agent 调用派发 3 个子代理：历史回合 subagents 为空时摘要也显示 3 子代理', async () => {
  const { emit, tool, view } = setup('subagent-count')
  emit('turn_start', { turn_id: 't-sub', message: '排查' })
  tool('a-1', 'Agent', { tasks: [{ id: 'k8s' }, { id: 'obs' }, { id: 'verify' }] })
  emit('message_delta', { text: '汇总三路证据。' })
  emit('done')
  const m = await mount(view({}))
  assert.match(toggle().textContent ?? '', /3 子代理/)
  m.unmount()
})

test('代码围栏：无语言标「文本」，框线示意图去行号且不折行，mermaid 仍渲染为图', async () => {
  const { StreamdownMessage } = await import('../../src/features/zhiwei/StreamdownMessage.tsx')
  const text = [
    '```', 'kubectl get pods -A', 'kubectl get events -A', '```', '',
    '```plaintext', '┌──────┐', '│ 网关 │', '└──┬───┘', '```', '',
    '```mermaid', 'flowchart LR', '  A[网关] --> B(服务)', '```',
  ].join('\n')
  const m = await mount(<StreamdownMessage text={text} />)
  await flush(30)
  const blocks = qa('[data-cds="CodeBlock"]')
  const labels = blocks.map((b) => b.querySelector('div > div > span:nth-of-type(2)')?.textContent)
  assert.ok(labels.includes('文本'), `labels: ${labels.join(',')}`)
  assert.ok(labels.includes('示意图'), `labels: ${labels.join(',')}`)
  assert.ok(!labels.includes('plaintext'))
  const diagram = blocks.find((b) => b.textContent?.includes('网关 │'))
  assert.ok(diagram)
  assert.ok(!diagram.querySelector('.tabular-nums[style*="text-align: right"]'), '示意图不显示行号')
  assert.ok(diagram.querySelector('span[style*="white-space: pre;"]'), '示意图不折行')
  assert.ok(!blocks.some((b) => b.textContent?.includes('flowchart LR')), 'mermaid 不退化为代码块')
  assert.ok(qa('svg').some((s) => s.textContent?.includes('网关')), 'mermaid 渲染为 SVG 图')
  m.unmount()
})