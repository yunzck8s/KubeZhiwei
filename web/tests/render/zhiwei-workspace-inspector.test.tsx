import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { registerHooks } from 'node:module'
import { MemoryRouter } from 'react-router-dom'
import './heavy-module-stubs.ts'
import { act, cleanupDom, click, flush, key, mount, q, qa } from './harness.tsx'
import { useZhiweiStore as store } from '../../src/stores/useZhiweiStore.ts'
import { useZhiweiMemoryEvents } from '../../src/stores/useZhiweiMemoryEvents.ts'
import type { ChatEventData } from '../../src/api/ai.ts'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})

const { AuthProvider } = await import('../../src/context/AuthContext.tsx')
const { AppProvider } = await import('../../src/context/AppContext.tsx')
const { TooltipProvider } = await import('../../src/components/ui/tooltip.tsx')
const { ZhiweiWorkspace } = await import('../../src/features/zhiwei/ZhiweiWorkspace.tsx')
const originalFetch = globalThis.fetch
afterEach(() => {
  cleanupDom()
  globalThis.fetch = originalFetch
  localStorage.clear()
  useZhiweiMemoryEvents.getState().resetAll()
  const s = store.getState()
  for (const sid of Object.keys(s.sessionsById)) {
    s.updateSessionRuntime(sid, (rt) => ({ ...rt, streaming: false, todos: [], subagents: {}, turnBaselineFiles: null }))
  }
})

async function openWorkspace() {
  const chats: { message: string; context: { cluster: string }; memory_disabled?: boolean }[] = []
  const ok = (data: unknown) => Response.json({ msg: 'ok', data })
  globalThis.fetch = async (input, init) => {
    const url = String(input)
    if (url.includes('/agent/providers')) return ok({
      providers: [{ id: 'p1', name: 'Provider', template: 'deepseek', base_url: 'https://example.invalid', enabled: true, models: [{ id: 'm1', label: 'Model' }] }],
      templates: [],
    })
    if (url.includes('/agent/chat/running') || url.includes('/agent/sessions')) return ok([])
    if (url.includes('/agent/schedules')) return ok({ schedules: [] })
    if (url.includes('/agent/files/read')) return ok({ name: 'report.md', text: 'Original', truncated: false })
    if (url.includes('/agent/files')) return ok({ entries: [] })
    if (url.includes('/agent/chat') && init?.method === 'POST') {
      chats.push(JSON.parse(String(init.body)))
      return new Response('event: done\ndata: {"turn_id":"t1"}\n\n', { headers: { 'Content-Type': 'text/event-stream' } })
    }
    return ok({})
  }
  localStorage.setItem('kubea-cluster', 'global-a')
  store.getState().setCurrentUser('anonymous', null)
  store.getState().setSidebarCollapsed(true)
  await mount(
    <MemoryRouter initialEntries={['/ai-assistant?new=1&cluster=target-b']}>
      <AuthProvider>
        <AppProvider>
          <TooltipProvider><ZhiweiWorkspace /></TooltipProvider>
        </AppProvider>
      </AuthProvider>
    </MemoryRouter>,
  )
  await flush(40)
  return chats
}

test('空白会话丢弃时清理停用开关，首轮发送遵循本会话的选择', async () => {
  const chats = await openWorkspace()
  const toggle = async () => {
    await click(q('[data-cds="ZhiweiMoreToolsTrigger"]'))
    await flush(10)
    await click(qa('[role="menuitem"]').find((item) => item.textContent?.includes('本会话不使用记忆')) ?? null)
    await flush(10)
  }
  const badge = '[aria-label="记忆已停用，点击恢复使用记忆"]'
  await toggle()
  assert.ok(q(badge))
  await click(q('[aria-label="新建诊断"]'))
  await flush(10)
  assert.equal(q(badge), null)
  await toggle()
  await click(q('[data-template-key="alerts"]'))
  await flush(30)
  assert.equal(chats[0]?.memory_disabled, true)
})

test('resolved 暂时降级仅在对应会话展示，不能把停用带入下一轮', async () => {
  const { emptyBuffers, processZhiweiSseEvent } = await import('../../src/features/zhiwei/zhiweiStreamProcessor.ts')
  const { chatMemoryChoice, hydrateMemoryPolicy } = await import('../../src/features/zhiwei/useSessionMemoryPolicy.ts')
  await openWorkspace()
  const memory = useZhiweiMemoryEvents.getState
  memory().setCurrentUser('anonymous')
  await click(q('[data-template-key="alerts"]'))
  await flush(30)
  const sidRef = { current: store.getState().activeSessionId }
  const buffer = emptyBuffers()
  const deps = {
    buffersMap: new Map([[sidRef.current, buffer]]), getBuf: () => buffer,
    scheduleFlush() {}, onLoadSessions() {}, onUpdateSessionTitle() {}, onEffortNote() {}, onBumpArtifactNonce() {},
  }
  const emit = (data: ChatEventData) => act(async () => {
    processZhiweiSseEvent(sidRef, 'resolved', { session_id: 's', ...data }, 1000, deps)
  })
  await emit({ memory_warning: '本轮记忆设置不可用', memory_disabled: true, policy_revision: 0 })
  assert.equal(sidRef.current, 's')
  assert.ok(document.body.textContent?.includes('本轮记忆设置不可用'))
  assert.equal(memory().turnStatusBySession.s.temporaryDisabled, true)
  assert.equal(chatMemoryChoice('s'), undefined)
  assert.deepEqual(memory().policyRevisionBySession, {})
  await emit({ session_id: 'another', memory_disabled: true, policy_revision: 5, memory_warning: '另一会话' })
  assert.equal(document.body.textContent?.includes('另一会话'), false)
  assert.deepEqual(memory().policyRevisionBySession, {})
  await emit({ memory_disabled: false, policy_revision: 4, memory_warning: '本轮暂停记忆写入' })
  assert.ok(document.body.textContent?.includes('本轮暂停记忆写入'))
  assert.equal(memory().turnStatusBySession.s.temporaryDisabled, false)
  const beforePublicFrame = memory()
  await emit({ model: 'm1', effort: 'medium' })
  assert.equal(memory(), beforePublicFrame)
  assert.ok(document.body.textContent?.includes('本轮暂停记忆写入'))
  await emit({ memory_disabled: true, policy_revision: 3, memory_warning: '过时警告' })
  assert.equal(memory().policyRevisionBySession.s, 4)
  assert.equal(memory().memoryDisabledBySession.s, undefined)
  assert.equal(document.body.textContent?.includes('过时警告'), false)
  await emit({ memory_disabled: true, policy_revision: 5 })
  assert.equal(memory().memoryDisabledBySession.s, true)
  assert.equal(memory().turnStatusBySession.s, undefined)
  assert.equal(chatMemoryChoice('s'), undefined)
  await emit({ memory_disabled: false, policy_revision: 6 })
  await act(async () => hydrateMemoryPolicy('s', { memory_disabled: true, policy_revision: 0 }))
  assert.equal(chatMemoryChoice('s'), undefined)
  assert.ok(document.body.textContent?.includes('记忆设置暂不可用，请刷新重试'))
  await act(async () => hydrateMemoryPolicy('s', { memory_disabled: false, policy_revision: 6 }))
  assert.equal(memory().turnStatusBySession.s, undefined)
  await act(async () => {
    memory().setCurrentUser('bob')
    memory().setCurrentUser('anonymous')
  })
  assert.deepEqual(memory().memoryDisabledBySession, {})
  assert.deepEqual(memory().turnStatusBySession, {})
})

test('切换账号后旧流迟到的 resolved 不回写记忆状态或警告', async () => {
  const { emptyBuffers, processZhiweiSseEvent } = await import('../../src/features/zhiwei/zhiweiStreamProcessor.ts')
  const memory = useZhiweiMemoryEvents.getState
  const sidRef = { current: '__new__' }
  const buffer = emptyBuffers()
  store.getState().setCurrentUser('alice', null)
  memory().setCurrentUser('alice')
  let stale!: () => void
  store.getState().bindSessionStream(sidRef, (handlers) => {
    stale = () => handlers.onEvent('resolved', {
      session_id: 'prior', memory_disabled: true, policy_revision: 8, memory_warning: '旧账号的警告',
    })
    return () => {}
  }, {
    onEvent: (event, data, ts) => processZhiweiSseEvent(sidRef, event, data, ts, {
      buffersMap: new Map(), getBuf: () => buffer, scheduleFlush() {}, onLoadSessions() {},
      onUpdateSessionTitle() {}, onEffortNote() {}, onBumpArtifactNonce() {},
    }),
  })
  store.getState().setCurrentUser('bob', null)
  memory().setCurrentUser('bob')
  stale()
  assert.equal(sidRef.current, '__new__')
  assert.deepEqual(memory().turnStatusBySession, {})
  assert.deepEqual(memory().policyRevisionBySession, {})
  assert.deepEqual(memory().memoryDisabledBySession, {})
})

test('推荐标题、实际提交的消息和聊天上下文都采用深链指定的集群', async () => {
  const chats = await openWorkspace()
  const templates = q('[data-cds="OpsBriefingTemplates"]')
  assert.ok(templates)
  const label = templates.textContent ?? ''
  await click(q('[data-template-key="alerts"]'))
  await flush(30)
  assert.equal(chats[0]?.context.cluster, 'target-b')
  assert.equal(chats[0]?.memory_disabled, undefined)
  assert.match(chats[0].message, /针对集群 target-b/)
  assert.match(label, /基于 target-b 推荐/)
})

const inspector = '[data-cds="ZhiweiFloatingHud"][data-inspector-panel="true"]'
const cap = '[data-cds="ZhiweiHeaderCapsule"]'
const strip = '[data-cds="ZhiweiLiveRunStrip"]'
const stripBtn = '[data-cds="ZhiweiLiveRunStripTrigger"]'
const PREF_KEY = 'kubea_ai_inspector_pref'
const todos2 = (status: 'in_progress' | 'completed' = 'in_progress') => [
  { content: '查看活跃告警', status: 'completed' as const },
  { content: '汇总结论', status },
]
const doneSub = (id: string) => ({
  id, name: 'k8s-inspector', status: 'done' as const, startedAt: Date.now() - 5000, endedAt: Date.now(), tool_use_id: 'call-1',
})
const patchRuntime = (fn: (rt: ReturnType<typeof store.getState>['sessionsById'][string]) => Partial<ReturnType<typeof store.getState>['sessionsById'][string]>) =>
  act(async () => {
    const s = store.getState()
    s.updateSessionRuntime(s.activeSessionId, (rt) => ({ ...rt, ...fn(rt) }))
  })
const startLiveTurn = (extra: Parameters<typeof patchRuntime>[0] = () => ({})) =>
  patchRuntime((rt) => ({
    streaming: true,
    turnSeq: rt.turnSeq + 1,
    turnBaselineFiles: {},
    todos: [],
    subagents: {},
    messages: rt.messages.length ? rt.messages : [{ role: 'user', text: '排查异常', confirms: [], tools: [] }],
    ...extra(rt),
  }))

function installStageResizer() {
  const g = globalThis as unknown as { ResizeObserver: unknown }
  const original = g.ResizeObserver
  const stages: { el: Element; cb: ResizeObserverCallback }[] = []
  g.ResizeObserver = class {
    constructor(private cb: ResizeObserverCallback) {}
    observe(el: Element) {
      if (el.getAttribute('data-cds') === 'ZhiweiStageArea') stages.push({ el, cb: this.cb })
    }
    unobserve() {}
    disconnect() {}
  }
  const resize = (width: number) => act(async () => {
    for (const { el, cb } of stages) {
      cb([{ target: el, contentRect: { width } } as unknown as ResizeObserverEntry], {} as ResizeObserver)
    }
  })
  return { resize, restore: () => { g.ResizeObserver = original } }
}

test('方案 B 路线 1 & 3：宽舞台首信号自动停靠（不写偏好），收起写 collapsed，固定写 expanded 且切会话自动恢复', async () => {
  await openWorkspace()
  assert.ok(!q('[data-cds="ZhiweiStatusCardSlot"]'), '不再渲染右上悬浮状态卡槽位')
  assert.ok(!q(strip), '空闲且无本轮内容时不显示底部运行态条')
  await startLiveTurn()
  assert.ok(!q(inspector), '只有流式输出时不自动停靠')
  assert.ok(q(strip), '流式中未停靠时显示输入框上方运行态条')
  await patchRuntime(() => ({ todos: todos2() }))
  assert.ok(q(inspector), '舞台 1280 出现 2 项 Todo 时自动停靠检视台')
  assert.equal(q(cap)?.getAttribute('data-docked'), 'true', '停靠后顶栏胶囊进入紧凑高亮态')
  assert.ok(!q(strip), '停靠后隐藏底部运行态条')
  assert.equal(localStorage.getItem(PREF_KEY), null, '自动停靠不写入持久偏好')

  await click(q('[aria-label="收起右侧面板"]'))
  assert.ok(!q(inspector))
  assert.equal(localStorage.getItem(PREF_KEY), 'collapsed', '检视台收起按钮写入 collapsed')
  assert.ok(q(strip), '流式收起后恢复底部运行态条')
  await patchRuntime(() => ({ subagents: { a: doneSub('a') } }))
  assert.ok(!q(inspector), '本轮已收起，后续信号不再自动停靠')
  await patchRuntime(() => ({ streaming: false, todos: todos2('completed') }))
  assert.ok(!q(strip), '回合结束后底部运行态条自动隐藏')
  assert.match(q(cap)?.textContent ?? '', /2\/2/, '顶栏胶囊保留完成摘要')

  await startLiveTurn(() => ({ todos: todos2() }))
  assert.ok(!q(inspector), '持久偏好 collapsed 时新回合不自动停靠')
  assert.ok(q(strip))
  await click(q(stripBtn))
  await flush(20)
  await click(qa('button').find((b) => b.textContent?.includes('固定到右侧')) ?? null)
  await flush(20)
  assert.ok(q(inspector))
  assert.equal(localStorage.getItem(PREF_KEY), 'expanded', '固定到右侧写入 expanded')

  // 切到另一条非空会话自动恢复停靠
  await act(async () => {
    store.getState().switchSession('sess-exp')
    store.getState().updateSessionRuntime('sess-exp', (rt) => ({
      ...rt, loaded: true, messages: [{ role: 'user', text: '历史问题', confirms: [], tools: [] }],
    }))
  })
  await flush(20)
  assert.ok(q(inspector), 'expanded 偏好切到非空会话自动恢复停靠')
  await click(q(cap)!)
  assert.ok(!q(inspector))
  assert.equal(localStorage.getItem(PREF_KEY), 'collapsed', '顶栏胶囊收起写入 collapsed')
})

test('方案 B 路线 2 & 4：1094 仅出运行态条，1008 点击弹浮层提示不足 1040px，收起侧栏放宽后可停靠', async () => {
  const stage = installStageResizer()
  try {
    await openWorkspace()
    await stage.resize(1094)
    await startLiveTurn(() => ({ todos: todos2() }))
    assert.ok(!q(inspector), '1094 不自动停靠')
    assert.ok(q(strip), '1094 流式期间显示底部运行态条')
    await patchRuntime(() => ({ streaming: false, todos: todos2('completed') }))
    assert.ok(!q(strip), '完成后底部条隐藏')
    assert.match(q(cap)?.textContent ?? '', /2\/2/)

    // 1008 非紧凑窄舞台：点击顶栏胶囊弹出速查浮层，不强制开模态抽屉
    await stage.resize(1008)
    assert.ok(!q('[role="dialog"]'))
    await click(q(cap)!)
    await flush(20)
    const preview = q('[data-cds="ZhiweiStatusPreview"]')
    assert.ok(preview, '1008 点击顶栏胶囊弹出速查浮层')
    assert.match(preview.textContent ?? '', /舞台 1008px，不足 1040px，以浮层查看/)
    await click(preview.querySelector('button[aria-label="关闭"]'))
    await flush(20)

    // 放宽到 1280 后可停靠
    await stage.resize(1280)
    await click(q(cap)!)
    assert.ok(q(inspector), '舞台放宽到 1280 后点击顶栏胶囊停靠检视台')
  } finally {
    stage.restore()
  }
})

test('待审批态：顶栏胶囊与底部运行态条均展示等待审批文案', async () => {
  await openWorkspace()
  await startLiveTurn(() => ({
    streaming: true,
    messages: [
      { role: 'user', text: '重启服务', confirms: [], tools: [] },
      {
        role: 'assistant', text: '', tools: [],
        confirms: [{ tool_use_id: 'c1', name: 'mcp__kubea__restart_deployment', input: { namespace: 'prod', deployment: 'payment-api' }, status: 'pending' }],
      },
    ],
  }))
  assert.ok(!q(inspector), '仅有待审批确认项时不自动停靠')
  assert.match(q(strip)?.textContent ?? '', /等待审批/)
  assert.match(q(cap)?.textContent ?? '', /等待审批/)
})

test('历史会话与重连回放不自动停靠，顶栏胶囊保留完成摘要且不亮未看圆点', async () => {
  await openWorkspace()
  await patchRuntime((rt) => ({
    streaming: false, turnSeq: rt.turnSeq + 1, turnBaselineFiles: null,
    messages: [{ role: 'user', text: '历史问题', confirms: [], tools: [] }],
    todos: todos2('completed'), subagents: { a: doneSub('a'), b: doneSub('b'), c: doneSub('c') },
  }))
  assert.ok(!q(inspector))
  assert.ok(!q(strip), '历史会话不显示底部运行态条')
  assert.match(q(cap)?.textContent ?? '', /3 个子代理/)
  assert.ok(!q('[data-cds="HeaderUnreadBadge"]'), '非直播回合不亮未看圆点')
})

test('B1①：A 自动停靠后切到 B 并在 B 自动停靠，切回仍在流式的 A 不再停靠，也不亮未看圆点', async () => {
  await openWorkspace()
  await act(async () => store.getState().promoteNewSession('sess-a'))
  await startLiveTurn(() => ({ todos: todos2() }))
  assert.ok(q(inspector), 'A 本轮首次自动停靠')
  await act(async () => {
    store.getState().switchSession('sess-b')
    store.getState().updateSessionRuntime('sess-b', (rt) => ({ ...rt, loaded: true }))
  })
  await flush(20)
  assert.ok(!q(inspector), '切会话后右栏回到收起')
  await startLiveTurn(() => ({ todos: todos2() }))
  assert.ok(q(inspector), 'B 本轮首次自动停靠')
  await act(async () => store.getState().switchSession('sess-a'))
  await flush(20)
  await patchRuntime(() => ({ streaming: true }))
  assert.equal(store.getState().sessionsById['sess-a'].turnSeq, 1)
  assert.ok(!q(inspector), 'A 这一轮已用过自动停靠机会')
  assert.ok(q(strip), 'A 显示底部运行态条')
  assert.ok(!q('[data-cds="HeaderUnreadBadge"]'), 'A 这一轮看过，切回来不亮未看圆点')
  assert.equal(localStorage.getItem(PREF_KEY), null, '整个过程不写持久偏好')
})

test('B1②：回合在舞台 1100 下完成，之后舞台放宽到 1300 不自动停靠', async () => {
  const stage = installStageResizer()
  try {
    await openWorkspace()
    await stage.resize(1100)
    await startLiveTurn(() => ({ todos: todos2() }))
    assert.ok(!q(inspector), '舞台 1100 不自动停靠')
    assert.ok(q(strip))
    await patchRuntime(() => ({ streaming: false, todos: todos2('completed') }))
    await stage.resize(1300)
    assert.ok(!q(inspector), '回合结束后放宽舞台不再自动停靠')
    assert.match(q(cap)?.textContent ?? '', /2\/2/)
  } finally {
    stage.restore()
  }
})

test('方案 B 路线 5：分隔条 Enter 收起已停靠检视台写 collapsed，切回仍不自动停靠', async () => {
  const stage = installStageResizer()
  try {
    await openWorkspace()
    await act(async () => store.getState().promoteNewSession('sess-esc'))
    await stage.resize(1100)
    await startLiveTurn(() => ({ todos: [{ content: '单步', status: 'in_progress' as const }] }))
    await click(q(cap)!)
    assert.ok(q(inspector), '舞台 1100 手动展开并停靠')
    await key(q('[role="separator"]'), 'Enter')
    assert.ok(!q(inspector), '分隔条 Enter 收起')
    assert.equal(localStorage.getItem(PREF_KEY), 'collapsed', '分隔条收起停靠检视台写入 collapsed')
    await act(async () => {
      store.getState().switchSession('sess-other')
      store.getState().updateSessionRuntime('sess-other', (rt) => ({ ...rt, loaded: true }))
    })
    await act(async () => store.getState().switchSession('sess-esc'))
    await flush(20)
    await patchRuntime(() => ({ streaming: true }))
    await stage.resize(1300)
    await patchRuntime(() => ({ todos: todos2() }))
    assert.ok(!q(inspector), '本轮已收起过，切回来仍算数')
  } finally {
    stage.restore()
  }
})

test('N1：本轮关掉自动弹出的预览后切到 B 再切回 A，A 这一轮的交付物不再弹出', async () => {
  await openWorkspace()
  const writeTurn = () => act(async () => {
    store.getState().updateSessionRuntime('sess-pop', (rt) => ({
      ...rt, streaming: true, turnSeq: 1, turnBaselineFiles: {},
      messages: [{
        role: 'assistant', text: '', confirms: [],
        tools: [{ id: 'w', name: 'Write', input: { file_path: 'report.md' }, status: 'done' }],
      }],
    }))
  })
  await act(async () => store.getState().promoteNewSession('sess-pop'))
  await writeTurn()
  await flush(40)
  assert.ok(q('[data-cds="ArtifactPreviewHeader"] [title="report.md"]'), '本轮首次照常自动弹出')
  await click(q('[aria-label="收起工作区面板"]'))
  assert.ok(!q('[data-cds="ArtifactPanel"]'))
  assert.equal(localStorage.getItem(PREF_KEY), null, '关闭产物预览不写持久偏好')
  await act(async () => {
    store.getState().switchSession('sess-pop-b')
    store.getState().updateSessionRuntime('sess-pop-b', (rt) => ({ ...rt, loaded: true }))
  })
  await flush(20)
  await act(async () => store.getState().switchSession('sess-pop'))
  await writeTurn()
  await flush(40)
  assert.ok(!q('[data-cds="ArtifactPanel"]'), '切回 A 后本轮已关掉的预览不再弹出')
  assert.ok(!q(inspector), '也不自动停靠')
})

test('R4：刷新后没有直播子代理，顶栏胶囊与检视台按持久化 Agent 调用列出与摘要相同的子代理数', async () => {
  await openWorkspace()
  const tasks = [
    { id: 'k8s', subagent_type: 'k8s-inspector', description: '核查 kube-system Pod' },
    { id: 'biz', subagent_type: 'k8s-inspector', description: '核查 default Pod' },
  ]
  const messages = [
    { role: 'user' as const, text: '查看 Pod 状态', tools: [], confirms: [], turnId: 't-r4' },
    {
      role: 'assistant' as const, text: '【结论】两个命名空间都正常。', confirms: [], turnId: 't-r4',
      tools: [{ id: 'call-1', name: 'Agent', input: { tasks }, status: 'done' as const }],
      blocks: [
        { kind: 'tool_group' as const, id: 'tg', toolIds: ['call-1'] },
        { kind: 'text' as const, id: 'tx', text: '【结论】两个命名空间都正常。' },
      ],
    },
  ]
  const live = (id: string, i: number) => ({ ...doneSub(id), tool_use_id: 'call-1', description: tasks[i].description })
  await patchRuntime(() => ({ messages, todos: todos2('completed'), subagents: { a: live('a', 0), b: live('b', 1) } }))
  await patchRuntime(() => ({ streaming: false, subagents: {}, turnBaselineFiles: null }))
  await flush(20)
  const summary = q('[data-cds="TurnProcessGroup"] .zw-turn-process-toggle')?.textContent ?? ''
  const n = Number(/(\d+) 子代理/.exec(summary)?.[1])
  assert.equal(n, 2, `过程摘要：${summary}`)

  const headline = q(`${cap} span[title].truncate`)
  assert.ok(headline && headline.textContent === headline.getAttribute('title'), '顶栏胶囊标题单行省略号截断，完整标题在 title')
  await click(q(cap)!)
  await flush(20)
  const lanes = q(`${inspector} [data-cds="ZhiweiHudSubagentLanes"]`)
  assert.ok(lanes, '检视台列出子代理')
  assert.equal(lanes.querySelectorAll('[data-cds="SubagentStatus"]').length, n)
  assert.match(lanes.textContent ?? '', /已完成/)
  assert.doesNotMatch(lanes.textContent ?? '', /运行中/, '不伪造运行中')
})

test('R4b：刷新后打开预览不渲染底栏，经顶栏回到态势后重建的子代理行不显示耗时', async () => {
  await openWorkspace()
  const tasks = [{ id: 'k8s', description: '核查 kube-system Pod' }, { id: 'biz', description: '核查 default Pod' }]
  await patchRuntime(() => ({
    streaming: false, subagents: {}, turnBaselineFiles: null, todos: todos2('completed'),
    messages: [
      { role: 'user' as const, text: '出报告', tools: [], confirms: [], turnId: 't-r4b' },
      {
        role: 'assistant' as const, text: '已生成报告。', confirms: [], turnId: 't-r4b',
        tools: [
          { id: 'call-1', name: 'Agent', input: { tasks }, status: 'done' as const },
          { id: 'w-1', name: 'Write', input: { file_path: 'report.md' }, status: 'done' as const },
        ],
      },
    ],
  }))
  await flush(20)
  await click(q(cap)!)
  await flush(20)
  await click(qa('[role="tab"]').find((el) => el.textContent?.includes('产物')) ?? null)
  await flush(20)
  await click(q('button[title*="点击预览 report.md"]'))
  await flush(40)
  assert.ok(q('[data-cds="ArtifactPreviewHeader"] [title="report.md"]'), '预览已打开')
  assert.ok(!q('[data-cds="ArtifactLiveFooter"]'), '预览打开时不渲染吸底进度条')
  await click(q('[data-cds="ArtifactPreviewHeader"] button[aria-label="返回态势"]'))
  await flush(20)
  const lanes = q(`${inspector} [data-cds="ZhiweiHudSubagentLanes"]`)
  assert.ok(lanes, '顶栏「返回态势」回到检视台态势页')
  const rows = lanes.textContent ?? ''
  assert.match(rows, /核查 default Pod/)
  assert.doesNotMatch(rows, /\d+m\d{2}s|\d+(?:\.\d+)?s\b|\d+ms/, `重建条目不显示耗时：${rows}`)
})

for (const compact of [false, true]) {
  test(`从${compact ? '紧凑视口运行态条' : '1008px 舞台顶栏'}速查预览产物后，返回态势打开抽屉且不改变停靠偏好`, async () => {
    const stage = installStageResizer()
    const origWidth = window.innerWidth
    localStorage.setItem(PREF_KEY, 'collapsed')
    try {
      if (compact) Object.defineProperty(window, 'innerWidth', { configurable: true, value: 900 })
      await openWorkspace()
      await stage.resize(compact ? 900 : 1008)
      await startLiveTurn(() => ({
        todos: todos2(),
        messages: [{
          role: 'assistant', text: '', confirms: [],
          tools: [{ id: 'write', name: 'Write', input: { file_path: 'report.md' }, status: 'done' }],
        }],
      }))
      await click(q(compact ? stripBtn : cap))
      await flush(20)
      await click(q('[data-cds="ZhiweiStatusPreview"] button[title="预览 report.md"]'))
      await flush(40)
      assert.ok(q('[data-cds="ArtifactPreviewHeader"] [title="report.md"]'))
      await click(q('[data-cds="ArtifactPreviewHeader"] button[aria-label="返回态势"]'))
      await flush(20)
      assert.ok(!q('[data-cds="ArtifactPanel"]'))
      assert.ok(q(`[role="dialog"] ${inspector}`), '返回后检视台应在抽屉中可见')
      assert.equal(localStorage.getItem(PREF_KEY), 'collapsed')
      await key(window as unknown as Document, 'Escape')
      if (!compact) await stage.resize(1400)
      assert.ok(!q(inspector), '收起抽屉后放宽舞台不得自动停靠')
    } finally {
      Object.defineProperty(window, 'innerWidth', { configurable: true, value: origWidth })
      stage.restore()
    }
  })
}

test('偏好为 collapsed 时新内容亮未看圆点，打开底部运行态条浮层后熄灭', async () => {
  localStorage.setItem(PREF_KEY, 'collapsed')
  await openWorkspace()
  await startLiveTurn(() => ({ todos: todos2(), subagents: { a: doneSub('a') } }))
  assert.ok(!q(inspector))
  assert.ok(q('[data-cds="HeaderUnreadBadge"]'), '未看内容亮 clay 圆点')
  await click(q(stripBtn))
  await flush(20)
  assert.ok(q('[data-cds="ZhiweiStatusPreview"]'))
  assert.ok(!q('[data-cds="HeaderUnreadBadge"]'), '打开速查浮层后圆点熄灭')
  await click(qa('button').find((b) => b.textContent?.includes('固定到右侧')) ?? null)
  await flush(20)
  assert.ok(q(inspector), '浮层「固定到右侧」切换为停靠')
  assert.equal(localStorage.getItem(PREF_KEY), 'expanded')
})

test('产物自动弹出与自动停靠共用每轮一次机会：关闭自动弹出的预览后右栏收起，不再弹出检视台', async () => {
  await openWorkspace()
  const sid = 'autopop-share'
  await act(async () => {
    store.getState().promoteNewSession(sid)
    store.getState().updateSessionRuntime(sid, (rt) => ({
      ...rt, streaming: true, turnSeq: rt.turnSeq + 1, turnBaselineFiles: {},
      messages: [{
        role: 'assistant', text: '', confirms: [],
        tools: [{ id: 'w', name: 'Write', input: { file_path: 'report.md' }, status: 'done' }],
      }],
    }))
  })
  await flush(40)
  assert.ok(q('[data-cds="ArtifactPreviewHeader"] [title="report.md"]'), '可预览交付物照常自动弹出')
  await click(q('[aria-label="收起工作区面板"]'))
  assert.ok(!q('[data-cds="ArtifactPanel"]'))
  assert.equal(localStorage.getItem(PREF_KEY), null, '关闭预览不写持久偏好')
  await patchRuntime(() => ({ streaming: true, todos: todos2(), subagents: { a: doneSub('a') } }))
  assert.ok(!q(inspector), '本轮已用过自动出现机会且已关闭，不再自动停靠')
  assert.ok(q(strip))
})

test('顶栏已停靠胶囊关闭产物预览写入 collapsed；<1024 紧凑视口开关抽屉不写偏好', async () => {
  await openWorkspace()
  const sid = 'art-cap-close'
  await act(async () => {
    store.getState().promoteNewSession(sid)
    store.getState().updateSessionRuntime(sid, (rt) => ({
      ...rt, streaming: true, turnSeq: rt.turnSeq + 1, turnBaselineFiles: {},
      messages: [{
        role: 'assistant', text: '', confirms: [],
        tools: [{ id: 'w', name: 'Write', input: { file_path: 'report.md' }, status: 'done' }],
      }],
    }))
  })
  await flush(40)
  assert.ok(q('[data-cds="ArtifactPreviewHeader"] [title="report.md"]'))
  await click(q(cap)!)
  assert.ok(!q('[data-cds="ArtifactPanel"]'))
  assert.equal(localStorage.getItem(PREF_KEY), 'collapsed', '从顶栏胶囊收起已停靠产物预览写入 collapsed')

  // 紧凑视口 <1024：点击顶栏胶囊开关检视抽屉且不改写持久偏好
  const origWidth = window.innerWidth
  try {
    Object.defineProperty(window, 'innerWidth', { configurable: true, value: 900 })
    await act(async () => { window.dispatchEvent(new Event('resize')) })
    await flush(20)
    await click(q(cap)!)
    await flush(20)
    assert.ok(q('[role="dialog"] [data-inspector-panel]'), '<1024 点击顶栏胶囊打开检视抽屉')
    await key(window as unknown as Document, 'Escape')
    await flush(20)
    assert.ok(!q('[role="dialog"] [data-inspector-panel]'), 'Escape 关闭抽屉')
    assert.equal(localStorage.getItem(PREF_KEY), 'collapsed', '紧凑抽屉开关不修改持久偏好')
  } finally {
    Object.defineProperty(window, 'innerWidth', { configurable: true, value: origWidth })
    await act(async () => { window.dispatchEvent(new Event('resize')) })
  }
})

async function editPreview() {
  await click(q('[aria-label="更多操作"]'))
  await flush(20)
  await click(qa('[role=menuitem]').find((el) => el.textContent === '编辑') ?? null)
  const editor = q('[data-cds="ArtifactPanel"] textarea') as HTMLTextAreaElement
  assert.ok(editor)
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')!.set!.call(editor, 'Unsaved')
    editor.dispatchEvent(new Event('input', { bubbles: true }))
  })
  return editor
}

test('用户开始编辑自动弹出的文件后，新交付物只提示切换，不覆盖当前草稿', async () => {
  await openWorkspace()
  const sid = 'preview-edit'
  await act(async () => {
    store.getState().promoteNewSession(sid)
    store.getState().updateSessionRuntime(sid, (rt) => ({
      ...rt, streaming: true, turnBaselineFiles: {},
      messages: [{
        role: 'assistant', text: '', confirms: [],
        tools: [{ id: 'a', name: 'Write', input: { file_path: 'report.md' }, status: 'done' }],
      }],
    }))
  })
  await flush(40)
  assert.ok(q('[data-cds="ArtifactPreviewHeader"] [title="report.md"]'))
  const editor = await editPreview()
  await act(async () => {
    store.getState().updateSessionRuntime(sid, (rt) => ({
      ...rt, liveWrite: { path: 'next.html', toolName: 'Write', streaming: true },
      todos: [{ content: '生成交付物', status: 'in_progress' }],
    }))
  })
  assert.match(q('[data-cds="PendingSwitchNotice"]')?.textContent ?? '', /next.html/)
  await click(qa('button').find((b) => b.textContent === '切换预览') ?? null)
  assert.ok(q('[data-cds="ArtifactPanel"] textarea') === editor)
  await click(q('[data-cds="ArtifactPreviewHeader"] button[aria-label="返回态势"]'))
  await click(q(cap)!)
  await act(async () => store.getState().setSplitSessionId('other'))
  const dialog = q('[role="dialog"][data-cds="SplitInspector"]')
  assert.ok(dialog)
  await key(editor, 'Escape')
  await click(dialog.parentElement)
  assert.ok(q('[data-cds="ArtifactPanel"] textarea') === editor)
  assert.equal(editor.value, 'Unsaved')
  await click(qa('button').find((b) => b.textContent === '取消') ?? null)
  await click(qa('button').find((b) => b.textContent === '切换预览') ?? null)
  assert.ok(q('[data-cds="ArtifactPreviewHeader"] [title="next.html"]'))
})

test('对照抽屉与分栏间移动预览时保留编辑草稿和标签，临时加宽不覆盖比例', async () => {
  const { ArtifactsSplitPaneResizer } = await import('../../src/components/ai/ArtifactsSplitPaneResizer.tsx')
  const { ArtifactPanel } = await import('../../src/components/ai/ArtifactPanel.tsx')
  globalThis.fetch = async () => Response.json({ text: 'Original', truncated: false })
  const render = (filePath: string, drawerWidth?: string, expanded = false) => (
    <ArtifactsSplitPaneResizer
      leftPane={<div />}
      rightOpen
      onRightOpenChange={() => {}}
      drawerWidth={drawerWidth}
      rightExpanded={expanded}
      defaultRightRatio={0.44}
      rightPane={<ArtifactPanel
        sessionId="s1" filePath={filePath} refreshNonce={0} onSelectFile={() => {}}
        panel={{ streaming: false, todos: [], timeline: [], outputs: [], connectors: [], refs: [] }}
      />}
    />
  )
  const m = await mount(render('first.md'))
  const update = async (drawerWidth?: string, expanded = false) => {
    await act(async () => m.root.render(render('report.md', drawerWidth, expanded)))
  }
  await update()
  await flush(30)
  const paneWidth = () => (q('[data-cds="SplitInspector"]') as HTMLElement).style.width
  const savedWidth = paneWidth()
  await update(undefined, true)
  assert.notEqual(paneWidth(), savedWidth)
  await update()
  assert.equal(paneWidth(), savedWidth)
  const editor = await editPreview()
  const drawer = 'min(540px, 92vw)'
  for (const width of [drawer, undefined, drawer, undefined]) {
    await update(width)
    assert.equal(!!q('[role="dialog"] [data-cds="ArtifactPanel"]'), !!width)
    assert.ok(q('[data-cds="ArtifactPanel"] textarea') === editor)
    assert.equal(editor.value, 'Unsaved')
    assert.ok(q('[aria-label="关闭标签 first.md"]'))
  }
})
