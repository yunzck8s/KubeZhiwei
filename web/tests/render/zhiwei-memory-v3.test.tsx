import { test, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, cleanupDom, click, flush, mount, q } from './harness.tsx'
import { useZhiweiMemoryEvents } from '../../src/stores/useZhiweiMemoryEvents.ts'
import { useGlobalAgentTelemetry } from '../../src/stores/useGlobalAgentTelemetry.ts'
import type { AgentEventsHandlers } from '../../src/api/ai.ts'
import type { UndoMemoryRequest } from '../../src/api/aiMemory.ts'
import { notify } from '../../src/lib/notify.tsx'
import { receiveMemorySaved, useZhiweiMemorySync } from '../../src/features/zhiwei/useZhiweiMemorySync.ts'

const { PersonalMemoryLayer } = await import('../../src/features/zhiwei/settings/PersonalMemoryLayer.tsx')
const { PersonalMemoryControlStrip } = await import('../../src/features/zhiwei/PersonalMemoryControlStrip.tsx')
const { TroubleshootingExperienceSection } = await import(
  '../../src/features/zhiwei/settings/TroubleshootingExperienceSection.tsx'
)
const { MessageMemorySignals } = await import('../../src/features/zhiwei/MessageMemorySignals.tsx')
const { MessageActionBar } = await import('../../src/components/ai/MessageActionBar.tsx')
const { SaveAsMemoryDialog } = await import('../../src/features/zhiwei/SaveAsMemoryDialog.tsx')
const { SidecarCard } = await import('../../src/views/ai-settings/SidecarCard.tsx')
const { TooltipProvider } = await import('../../src/components/ui/tooltip.tsx')

afterEach(() => {
  cleanupDom()
  useZhiweiMemoryEvents.getState().resetAll()
  localStorage.clear()
})

function setTextareaValue(el: HTMLTextAreaElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, 'value')?.set
  setter?.call(el, value)
  el.dispatchEvent(new Event('input', { bubbles: true }))
  el.dispatchEvent(new Event('change', { bubbles: true }))
}

test('PersonalMemoryControlStrip toggles new preferences, triggers manual run, and lazy-loads history', async (t) => {
  const calls: Array<{ url: string; method: string; body?: Record<string, unknown> }> = []
  let listCount = 0
  t.mock.method(globalThis, 'fetch', async (url: string | URL, init?: RequestInit) => {
    const u = String(url)
    const method = init?.method ?? 'GET'
    const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : undefined
    calls.push({ url: u, method, body })

    if (u === '/api/agent/memories/dream/preference' && method === 'GET') {
      return Response.json({
        data: {
          revision: 1, hygiene_enabled: true, auto_memory_enabled: false,
        },
      })
    }
    if (u === '/api/agent/memories/dream/preference' && method === 'PUT') {
      return Response.json({
        data: {
          revision: 2, hygiene_enabled: true, auto_memory_enabled: body?.auto_memory_enabled,
        },
      })
    }
    if (u === '/api/agent/memories/dream/run' && method === 'POST') {
      return Response.json({
        data: {
          run_id: 'run-1',
          scope: 'personal',
          status: 'succeeded',
          scanned_sessions: 3,
          proposed_count: 1,
          deduped_count: 2,
          started_at: '2026-12-26T04:59:58Z',
          finished_at: '2026-12-26T05:00:00Z',
        },
      })
    }
    if (u.startsWith('/api/agent/memories/dream/runs')) {
      return Response.json({
        data: [
          {
            run_id: 'run-1',
            scope: 'personal',
            status: 'succeeded',
            scanned_sessions: 3,
            proposed_count: 1,
            deduped_count: 2,
            started_at: '2026-12-26T04:59:58Z',
            finished_at: '2026-12-26T05:00:00Z',
          },
          {
            run_id: 'run-2',
            scope: 'personal',
            status: 'skipped',
            scanned_sessions: 0,
            proposed_count: 0,
            deduped_count: 0,
            started_at: '2026-12-26T04:55:00Z',
            error_msg: '已有整理任务在执行',
          },
        ],
      })
    }
    if (u === '/api/agent/memories/personal?status=all') { listCount++; return Response.json({ data: [] }) }
    throw new Error(u)
  })

  await mount(<PersonalMemoryLayer />)
  await flush(20)

  // Initial mount must NOT fetch dream runs
  assert.equal(calls.some((c) => c.url.includes('/dream/runs')), false)
  assert.equal(q('[role="switch"][aria-label="定期整理"]')?.getAttribute('aria-checked'), 'true')
  assert.equal(q('[role="switch"][aria-label="自动记忆"]')?.getAttribute('aria-checked'), 'false')

  // Partial PUT on new switch
  await click(q('[role="switch"][aria-label="自动记忆"]'))
  await flush(20)
  assert.deepEqual(calls.find((c) => c.method === 'PUT')?.body, { auto_memory_enabled: true, expected_revision: 1 })
  assert.equal(q('[role="switch"][aria-label="自动记忆"]')?.getAttribute('aria-checked'), 'true')

  // Manual trigger refreshes list and fetches dream runs
  const runBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('立即整理')) ?? null
  await click(runBtn)
  await flush(30)
  assert.equal(calls.some((c) => c.url === '/api/agent/memories/dream/run' && c.method === 'POST'), true)
  assert.deepEqual(calls.find((c) => c.method === 'POST')?.body, { scope: 'personal', force: true })
  assert.equal(listCount, 2)

  // Expand history section
  const historyBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('整理历史')) ?? null
  await click(historyBtn)
  await flush(20)
  assert.equal(historyBtn?.getAttribute('aria-expanded'), 'true')
  assert.ok(q('[data-dream-run-id="run-1"]'))
  assert.ok(q('[data-dream-run-id="run-2"]'))
  assert.ok(document.body.textContent?.includes('已完成'))
  assert.ok(document.body.textContent?.includes('扫描 3 个会话'))
  assert.ok(document.body.textContent?.includes('建议 +1'))
  assert.ok(document.body.textContent?.includes('去重 2'))
  assert.ok(document.body.textContent?.includes('已跳过'))
  assert.ok(document.body.textContent?.includes('已有整理任务在执行'))
})

test('PersonalMemoryControlStrip keeps the latest history across stale responses, refresh errors and retries', async (t) => {
  const first = Promise.withResolvers<Response>()
  const latest = { run_id: 'new', status: 'succeeded', scanned_sessions: 2 }
  let requests = 0
  t.mock.method(globalThis, 'fetch', async (url: string | URL) => {
    const path = String(url)
    if (path.endsWith('/dream/preference')) return Response.json({ data: { revision: 1, hygiene_enabled: false, auto_memory_enabled: true } })
    if (path.endsWith('/dream/run')) return Response.json({ data: latest })
    if (path.includes('/dream/runs')) {
      requests++
      if (requests === 1) return first.promise
      if (requests === 3) return Response.json({ msg: '读取历史失败' }, { status: 503 })
      return Response.json({ data: [latest] })
    }
    throw new Error(path)
  })

  await mount(<PersonalMemoryControlStrip />)
  await click(q('button[aria-expanded="false"]'))
  assert.equal(requests, 1)
  await click([...document.querySelectorAll('button')].find((b) => b.textContent?.includes('立即整理')) ?? null)
  assert.ok(q('[data-dream-run-id="new"]'))

  await act(async () => {
    first.resolve(Response.json({ data: [{ ...latest, run_id: 'old' }] }))
  })
  assert.ok(q('[data-dream-run-id="new"]'))
  assert.equal(q('[data-dream-run-id="old"]'), null)

  await click(q('button[aria-label="刷新整理历史"]'))
  assert.ok(q('[data-dream-run-id="new"]'))
  assert.ok(q('[data-cds="PersonalMemoryControlStrip"] [role="alert"]')?.textContent?.includes('读取历史失败'))
  await click(q('button[aria-label="刷新整理历史"]'))
  assert.equal(requests, 4)
  assert.equal(q('[data-cds="PersonalMemoryControlStrip"] [role="alert"]'), null)
  assert.ok(q('[data-dream-run-id="new"]'))
})

test('TroubleshootingExperienceSection supports quarantined badge, reason, quarantine dialog, and republish', async (t) => {
  const calls: Array<{ url: string; method: string; body?: Record<string, unknown> }> = []
  t.mock.method(globalThis, 'fetch', async (url: string | URL, init?: RequestInit) => {
    const u = String(url)
    const method = init?.method ?? 'GET'
    const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : undefined
    calls.push({ url: u, method, body })

    if (method === 'GET' && u.startsWith('/api/agent/experiences')) {
      return Response.json({
        data: [
          {
            id: 'exp-pub',
            title: 'Nginx 502 排查',
            category: 'ingress',
            symptoms: 'upstream 502',
            root_cause: 'keepalive timeout',
            resolution: '调整 keepalive',
            cluster_scope: 'prod-cluster',
            tags: ['nginx'],
            status: 'published',
            hit_count: 5,
            revision: 3,
            verified_at: '2026-12-20T08:00:00Z',
          },
          {
            id: 'exp-quar',
            title: '旧版 JVM 参数调优',
            category: 'jvm',
            symptoms: 'GC pause',
            root_cause: 'CMS 参数过时',
            resolution: '改用 G1GC',
            cluster_scope: '',
            tags: ['jvm'],
            status: 'quarantined',
            quarantine_reason: 'JDK 21 不再支持 CMS',
            quarantined_at: '2026-12-25T10:00:00Z',
            hit_count: 1,
            revision: 4,
          },
        ],
      })
    }
    if (method === 'POST' && u.endsWith('/quarantine')) {
      return Response.json({ data: { id: 'exp-pub', status: 'quarantined', revision: 4 } })
    }
    if (method === 'POST' && u.endsWith('/publish')) {
      return Response.json({ data: { id: 'exp-quar', status: 'published', revision: 5 } })
    }
    return Response.json({ data: null })
  })

  await mount(<TroubleshootingExperienceSection canManageAdmin currentUserId="admin" />)
  await flush(30)

  assert.ok(document.body.textContent?.includes('已隔离'))
  assert.ok(document.body.textContent?.includes('JDK 21 不再支持 CMS'))
  assert.ok(document.body.textContent?.includes('已验证'))

  // Open quarantine dialog for published experience
  await click(q('button[aria-label="隔离「Nginx 502 排查」"]'))
  await flush(20)
  const reasonInput = q('textarea[aria-label="隔离原因"]') as HTMLTextAreaElement
  assert.ok(reasonInput)
  const confirmBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('确认隔离')) ?? null
  await act(async () => setTextareaValue(reasonInput, '  '))
  await click(confirmBtn)
  assert.equal(calls.some((c) => c.url.endsWith('/quarantine')), false)
  assert.equal(reasonInput.getAttribute('aria-invalid'), 'true')
  assert.ok(document.activeElement === reasonInput)
  const reasonErrorId = reasonInput.getAttribute('aria-describedby')
  assert.ok(reasonErrorId)
  assert.equal(document.getElementById(reasonErrorId)?.textContent, '请填写隔离原因')
  await act(async () => setTextareaValue(reasonInput, '版本升级后不再适用'))
  assert.equal(reasonInput.hasAttribute('aria-invalid'), false)
  assert.equal(reasonInput.hasAttribute('aria-describedby'), false)
  assert.equal(document.getElementById(reasonErrorId), null)
  await click(confirmBtn)
  await flush(30)

  assert.deepEqual(
    calls.find((c) => c.url.endsWith('/exp-pub/quarantine')),
    {
      url: '/api/agent/experiences/exp-pub/quarantine',
      method: 'POST',
      body: { expected_revision: 3, reason: '版本升级后不再适用' },
    },
  )

  // Republish quarantined experience
  const republishBtn =
    [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('解除隔离并发布')) ?? null
  await click(republishBtn)
  await flush(30)
  assert.equal(calls.some((c) => c.url.endsWith('/exp-quar/publish') && c.method === 'POST'), true)
})

test('MessageMemorySignals renders recalled popover feedback and saved pill undo', async (t) => {
  const feedbacks: Array<{ id: string; event_type: string }> = []
  const undone: UndoMemoryRequest[] = []
  const success = t.mock.method(notify, 'success', () => 1)
  const info = t.mock.method(notify, 'info', () => 1)
  let openedTab: string | undefined

  useZhiweiMemoryEvents.getState().setTurnRecalls('sess-1', 'turn-1', [
    {
      id: 'exp-1',
      layer: 'experience', revision: 6,
      kind: 'experience',
      title: 'VictoriaMetrics 超时排查',
      cluster_scope: 'prod-cluster',
      score: 0.91,
    },
  ])
  useZhiweiMemoryEvents.getState().appendTurnSaved('sess-1', 'turn-1', [
    { id: 'mem-1', destination: 'memory', kind: 'note', title: '优先检查 gateway', revision: 4, operation: 'create' },
    { id: 'mem-2', operation: 'correct', revision: 2 },
    { id: 'inb-1', destination: 'inbox', kind: 'instruction', title: '默认输出表格', revision: 2 },
  ])

  await mount(
    <MessageMemorySignals
      sessionId="sess-1"
      turnId="turn-1"
      onOpenMemoryPanel={(tab) => { openedTab = tab }}
      onFeedbackFn={async (id, body) => {
        assert.equal(body.expected_revision, 6)
        feedbacks.push({ id, event_type: body.event_type })
        return { recorded: feedbacks.length === 1 }
      }}
      onUndoMemoryFn={async (body) => {
        undone.push(body)
        return { undone: true }
      }}
    />,
  )
  await flush(20)

  assert.ok(document.body.textContent?.includes('本轮召回 1 条记忆'))
  assert.ok(document.body.textContent?.includes('已记住：优先检查 gateway'))
  assert.equal(document.body.textContent?.includes('默认输出表格'), false)
  assert.ok(document.body.textContent?.includes('已自动纠正 · v2'))

  // Open popover and send feedback
  await click(q('button[aria-label="查看本轮召回的 1 条记忆"]'))
  await flush(20)
  assert.ok(document.body.textContent?.includes('VictoriaMetrics 超时排查'))
  assert.ok(document.body.textContent?.includes('0.91'))
  const adoptBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('有帮助')) ?? null
  await click(adoptBtn)
  await flush(20)
  assert.deepEqual(feedbacks, [{ id: 'exp-1', event_type: 'adopt' }])
  assert.equal(success.mock.callCount(), 1)
  await click(adoptBtn)
  assert.equal(success.mock.callCount(), 1)
  assert.equal(info.mock.callCount(), 1)

  const openLibBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('打开记忆库')) ?? null
  await click(openLibBtn)
  assert.equal(openedTab, 'personal')

  // Undo both saved items
  await click(q('button[aria-label="撤销「优先检查 gateway」"]'))
  await flush(20)
  assert.equal(q('button[aria-label="撤销「默认输出表格」"]'), null)
  await click(q('button[aria-label="撤销「个人记忆 v2」"]'))
  await flush(20)

  assert.deepEqual(undone, [
    { session_id: 'sess-1', turn_id: 'turn-1', id: 'mem-1', expected_revision: 4 },
    { session_id: 'sess-1', turn_id: 'turn-1', id: 'mem-2', expected_revision: 2 },
  ])
  assert.equal(useZhiweiMemoryEvents.getState().bySession['sess-1']['turn-1'].saved.length, 0)
})

test('unversioned entries, legacy updates and pending conflicts cannot be undone, conflicts invalidate stale actions', async (t) => {
  const base = { destination: 'memory', kind: 'note' } as const
  useZhiweiMemoryEvents.getState().appendTurnSaved('s', 't', [
    { ...base, id: 'old', title: '旧版记录', revision: 1 },
    { ...base, id: 'updated', title: '更新', operation: 'update', revision: 2 },
    { ...base, id: 'invalid', title: '未知版本', operation: 'create', revision: 0 },
    { ...base, id: 'created', title: '新建', operation: 'create', revision: 1 },
    { id: 'conflict', operation: 'conflict', revision: 8 },
    { destination: 'inbox', kind: 'note', id: 'missing', title: '无版本待确认项' },
  ])
  const calls: string[] = []
  t.mock.method(globalThis, 'fetch', async (url: string, init: RequestInit) => {
    calls.push(`${init.method} ${url}`)
    return Response.json({ msg: 'conflict', data: null }, { status: 409 })
  })
  const success = t.mock.method(notify, 'success', () => 1)
  await mount(<MessageMemorySignals sessionId="s" turnId="t" />)
  assert.equal(document.querySelectorAll('[aria-label^="撤销"]').length, 1)
  await click(q('[aria-label="撤销「新建」"]'))
  assert.deepEqual(calls, ['POST /api/agent/memories/undo'])
  assert.equal(q('[aria-label^="撤销"]'), null)
  assert.equal(success.mock.callCount(), 0)
})

test('app-level memory sync receives events off the chat route and drops stale state across accounts', async (t) => {
  function Shell({ userId, onChat }: { userId: string; onChat: boolean }) {
    useZhiweiMemorySync(userId)
    return onChat ? <MessageMemorySignals sessionId="shared" turnId="t" /> : null
  }
  const info = t.mock.method(notify, 'info', () => 1)
  const view = await mount(<Shell userId="alice" onChat />)
  const switchPage = (userId: string, onChat: boolean) =>
    act(async () => view.root.render(<Shell userId={userId} onChat={onChat} />))
  let handlers!: AgentEventsHandlers
  const disconnect = useGlobalAgentTelemetry.getState().connect({
    subscribe: (h) => { handlers = h; return () => {} },
    fetchRunningTurns: async () => [],
  })
  t.after(disconnect)
  await switchPage('alice', false)
  const payload = {
    session_id: 'shared', turn_id: 't',
    items: [{ title: '个人备忘', id: 'm', destination: 'memory' as const, kind: 'note' }],
  }
  handlers.onEvent('memory_saved', { memory_saved: payload })
  assert.equal(info.mock.callCount(), 1)
  await switchPage('alice', true)
  assert.ok(document.body.textContent?.includes('个人备忘'))
  receiveMemorySaved(payload)
  assert.equal(info.mock.callCount(), 1)
  await switchPage('alice', false)
  await switchPage('bob', false)
  await switchPage('bob', true)
  assert.equal(document.body.textContent?.includes('个人备忘'), false)
  assert.equal(useZhiweiMemoryEvents.getState().userId, 'bob')
  assert.deepEqual(useZhiweiMemoryEvents.getState().bySession, {})
})

test('authenticated read-only chat users retain personal actions without administrative controls', async (t) => {
  const { AuthProvider } = await import('../../src/context/AuthContext.tsx')
  localStorage.setItem('kubea-role', 'readonly')
  localStorage.setItem('kubea-token', 'test')
  t.mock.method(globalThis, 'fetch', async (url: string) => {
    if (String(url).includes('/auth/me')) return Response.json({ data: {
      user: { id: 'viewer' }, platform_permissions: [], roles: [],
      cluster_grants: { demo: { namespace_permissions: { a: ['agent.chat'] } } },
    } })
    if (String(url).includes('/experiences')) return Response.json({ data: [
      { id: 'exp', status: 'published', revision: 1, title: '共享经验' },
    ] })
    if (String(url).includes('/memories/personal')) return Response.json({ data: [
      { id: 'p', kind: 'note', title: '手动笔记', content: 'text', tags: [], status: 'active', revision: 1, source_kind: 'auto_extract' },
    ] })
    return Response.json({ data: { revision: 1, auto_memory_enabled: false, hygiene_enabled: false } })
  })
  await mount(
    <AuthProvider>
      <PersonalMemoryLayer />
      <TroubleshootingExperienceSection canManageAdmin />
      <TooltipProvider><MessageActionBar copyText="test" onSaveAsMemory={() => {}} /></TooltipProvider>
    </AuthProvider>,
  )
  await flush(30)
  assert.equal(localStorage.getItem('kubea-role'), 'readonly')
  assert.ok(q('[aria-label="定期整理"]'))
  assert.ok(q('[aria-label="沉淀为个人记忆"]'))
  assert.ok(q('[aria-label="选择「手动笔记」"]'))
  assert.ok(document.body.textContent?.includes('自动提炼'))
  assert.equal(q('[aria-label="隔离「共享经验」"]'), null)
})

test('MessageActionBar bookmark button and SaveAsMemoryDialog save personal memory', async (t) => {
  const calls: Array<{ url: string; method: string; body?: Record<string, unknown> }> = []
  t.mock.method(globalThis, 'fetch', async (url: string | URL, init?: RequestInit) => {
    calls.push({
      url: String(url),
      method: init?.method ?? 'GET',
      body: init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : undefined,
    })
    return Response.json({ data: { id: 'mem-new' } })
  })

  let clickedSave = false
  await mount(
    <TooltipProvider>
      <MessageActionBar copyText="hello" onSaveAsMemory={() => { clickedSave = true }} />
    </TooltipProvider>,
  )
  await flush(10)
  await click(q('button[aria-label="沉淀为个人记忆"]'))
  assert.equal(clickedSave, true)

  cleanupDom()
  let closedEmpty = false
  await mount(
    <SaveAsMemoryDialog
      open
      text=""
      onClose={() => { closedEmpty = true }}
    />,
  )
  await flush(20)
  const emptySaveBtn = [...document.querySelectorAll('button')].find((b) => b.textContent === '保存') ?? null
  await click(emptySaveBtn)
  await flush(10)
  assert.equal(closedEmpty, false)
  assert.ok(document.body.textContent?.includes('请填写记忆标题'))
  assert.ok(document.body.textContent?.includes('请填写记忆内容'))
  assert.equal(document.activeElement?.getAttribute('aria-label'), '记忆标题')

  cleanupDom()
  let closed = false
  await mount(
    <SaveAsMemoryDialog
      open
      text={'# 网关超时排查\n先核查 ingress upstream 连接池。'}
      onClose={() => { closed = true }}
    />,
  )
  await flush(20)
  const saveBtn = [...document.querySelectorAll('button')].find((b) => b.textContent === '保存') ?? null
  await click(saveBtn)
  await flush(20)
  assert.equal(closed, true)
  assert.equal(calls.length, 1)
  assert.equal(calls[0].url, '/api/agent/memories/personal')
  assert.equal(calls[0].method, 'POST')
  assert.equal(calls[0].body?.title, '网关超时排查')
})

test('manual memory creation preserves retry identity and scope', async (t) => {
  const requests: Array<{ operation_id: string; cluster_scope: string }> = []
  t.mock.method(globalThis, 'fetch', async (_url: string, init: RequestInit) => {
    requests.push(JSON.parse(String(init.body)))
    if (requests.length === 1) return Response.json({ msg: '保存超时' }, { status: 503 })
    return Response.json({ data: { id: 'pm' } })
  })
  await mount(<SaveAsMemoryDialog open text="检查连接池" initialCluster="dev" onClose={() => {}} />)
  const submit = () => click([...document.querySelectorAll('button')].find((b) => b.textContent === '保存') ?? null)
  await submit()
  assert.ok(document.body.textContent?.includes('保存超时'))
  await submit()
  assert.equal(requests.length, 2)
  assert.ok(requests[0].operation_id)
  assert.equal(requests[0].cluster_scope, 'dev')
  assert.deepEqual(requests[1], requests[0])
})

test('legacy opt-out migrates once, survives 503 and cannot be cleared by a stale policy', async (t) => {
  const { hydrateMemoryPolicy, chatMemoryChoice } = await import('../../src/features/zhiwei/useSessionMemoryPolicy.ts')
  const requests: unknown[] = []
  t.mock.method(globalThis, 'fetch', async (url: string, init: RequestInit) => {
    assert.equal(url, '/api/agent/sessions/s/memory')
    requests.push(JSON.parse(String(init.body)))
    if (requests.length === 1) return Response.json({ msg: '暂不可用' }, { status: 503 })
    return Response.json({ data: { memory_disabled: true, policy_revision: 4 } })
  })
  const state = useZhiweiMemoryEvents.getState
  state().setCurrentUser('alice')
  state().setMemoryDisabled('s', true)
  state().resetAll()
  state().setCurrentUser('alice')
  const stale = { memory_disabled: false, policy_revision: 3 }
  hydrateMemoryPolicy('s', stale)
  await flush(20)
  assert.equal(chatMemoryChoice('s'), true)
  hydrateMemoryPolicy('s', stale)
  await flush(20)
  hydrateMemoryPolicy('s', stale)
  assert.deepEqual(requests, [1, 2].map(() => ({ memory_disabled: true, expected_revision: 3 })))
  assert.equal(state().memoryDisabledBySession.s, true)
  assert.equal(chatMemoryChoice('s'), undefined)
  state().resetAll()
  state().setCurrentUser('alice')
  assert.deepEqual(state().memoryDisabledBySession, {})
  hydrateMemoryPolicy('s', { memory_disabled: true, policy_revision: 4 })
  assert.equal(state().memoryDisabledBySession.s, true)
})

test('SidecarCard removes dead auto_dream_enabled switch while preserving silent passthrough on save', async (t) => {
  let savedBody: Record<string, unknown> | null = null
  t.mock.method(globalThis, 'fetch', async (url: string | URL, init?: RequestInit) => {
    if (String(url) === '/api/agent/sidecar-settings' && init?.method === 'PUT') {
      savedBody = JSON.parse(String(init.body)) as Record<string, unknown>
      return Response.json({ data: null })
    }
    return Response.json({
      data: {
        settings_version: 2,
        harness_engine: 'pi',
        auto_dream_enabled: true,
        auto_memory_enabled: true,
      },
    })
  })

  await mount(<SidecarCard />)
  await flush(20)

  assert.equal(q('[role="switch"][aria-label="后台记忆固化"]'), null)
  assert.ok(document.body.textContent?.includes('经验与规范 / 记忆与经验'))

  const saveBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('保存参数')) ?? null
  await click(saveBtn)
  await flush(20)
  assert.equal(savedBody?.auto_dream_enabled, true)
  assert.equal(savedBody?.auto_memory_enabled, true)
})
