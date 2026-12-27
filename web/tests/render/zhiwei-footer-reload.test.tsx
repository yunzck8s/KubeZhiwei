// 同一轮对话刷新前后，消息页脚的耗时、主代理步数、金额与币种一致。
import assert from 'node:assert/strict'
import { registerHooks } from 'node:module'
import test, { afterEach } from 'node:test'
import { createRef, useImperativeHandle } from 'react'
import './heavy-module-stubs.ts'
import { act, cleanupDom, flush, mount, q } from './harness.tsx'
import { useZhiweiStore as useStore } from '../../src/stores/useZhiweiStore.ts'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})
const { ZhiweiThread } = await import('../../src/features/zhiwei/ZhiweiThread.tsx')
const { useZhiweiSessionLifecycle } = await import('../../src/features/zhiwei/useZhiweiSessionLifecycle.ts')
const originalFetch = globalThis.fetch
const noop = () => {}
const lifecycle = createRef<ReturnType<typeof useZhiweiSessionLifecycle>>()

afterEach(() => {
  cleanupDom()
  useStore.getState().setCurrentUser('signed-out', null)
  globalThis.fetch = originalFetch
})

function Probe({ sid }: { sid: string }) {
  const session = useZhiweiSessionLifecycle({ activeSessionId: sid, loadSessions: noop, setSessions: noop, onEffortNote: noop })
  useImperativeHandle(lifecycle, () => session)
  const rt = useStore((s) => s.sessionsById[sid])
  if (!rt) return null
  return <ZhiweiThread sessionId={sid} messages={rt.messages} streaming={rt.streaming} usageBreakdown={rt.usageBreakdown}
    subagents={rt.subagents} maxTurnsPaused={null} quotaAlert={null} proposedExperiences={[]}
    providers={[]} providerId="" switchFor={null} switchPid=""
    onEditResend={noop} onSendPrompt={noop} onStop={noop} onOpenArtifact={noop} onNavigate={noop}
    onMarkConfirmStale={noop} onConfirmDecided={noop} onChangeSwitchPid={noop} onStartSwitch={noop}
    onConfirmSwitch={noop} onCancelSwitch={noop} onContinueMaxTurns={noop} onSummarizeNow={noop}
    onExperiencePublished={noop} onOpenMemoryPanel={noop} onOpenModelPicker={noop} onOpenModelsPanel={noop}
  />
}

const footerLabel = () => q('[data-cds="MessageMetricsFooter"]')?.getAttribute('aria-label') ?? ''
const answer = '【结论】kubea-system 有 5 个 Pod。'
const mainStep = { role_kind: 'main', cost_amount: 0.191 / 6, cost_currency: 'CNY', priced: true, input_tokens: 5000, output_tokens: 600 }
const subStep = { role_kind: 'subagent', parent_id: 'call-1', cost_amount: 0.03, cost_currency: 'CNY', priced: true, input_tokens: 4000, output_tokens: 300 }

test('刷新后页脚与直播一致：耗时、主代理步数与原币种金额都从回合账本与耗时记录还原', async () => {
  globalThis.fetch = async () => Response.json({ data: { entries: [] } })
  useStore.getState().setCurrentUser('alice', null)
  await mount(<Probe sid="live" />)
  const emit = (event: string, data: Record<string, unknown>) =>
    act(async () => lifecycle.current!.createEventHandler({ current: 'live' })(event, data as never))
  await emit('turn_start', { turn_id: 'A', message: '数 Pod' })
  for (let i = 0; i < 6; i++) await emit('step_usage', { ...mainStep, ledger_id: `m${i}` })
  for (let i = 0; i < 7; i++) await emit('step_usage', { ...subStep, ledger_id: `s${i}` })
  await emit('message_delta', { text: answer })
  await flush(80)
  await emit('done', { turn_id: 'A', duration_ms: 48000, total_cost_usd: 0.0435, cost_status: 'priced', cost_version: 13 })
  await flush(30)
  const live = footerLabel()
  assert.match(live, /48s · 6 步 · ¥0\.191/, `直播页脚：${live}`)
  cleanupDom()

  // 刷新：直播状态全部丢失，只剩会话详情（持久化消息 + turn_costs）。
  const roleUsage = (steps: number, amount: number, inTok: number, outTok: number) => ({
    steps, priced_steps: steps, free_steps: 0, unpriced_steps: 0, input_tokens: inTok, output_tokens: outTok,
    cache_read_tokens: 0, cache_write_tokens: 0, costs_by_currency: { CNY: amount },
  })
  globalThis.fetch = async (input) => String(input).includes('/session/detail')
    ? Response.json({ data: {
      session: { id: 'reloaded' },
      messages: [
        { role: 'user', turn_id: 'A', text: '数 Pod', tools: [] },
        { role: 'assistant', turn_id: 'A', text: answer, tools: [], stop_reason: 'stop', usage: { input_tokens: 452, output_tokens: 490 } },
      ],
      turn_costs: [{
        turn_id: 'A', cost_version: 13, total_cost_usd: 0.0435, cost_incomplete: false, cost_status: 'priced', duration_ms: 48000,
        usage_breakdown: { main: roleUsage(6, 0.191, 30000, 3600), subagent: roleUsage(7, 0.21, 28000, 2100) },
      }],
    } })
    : Response.json({ data: { entries: [] } })
  await mount(<Probe sid="reloaded" />)
  await act(async () => { await lifecycle.current!.loadSession('reloaded') })
  await flush(30)
  const reloaded = footerLabel()
  assert.equal(reloaded, live, `刷新后页脚：${reloaded}`)
})
