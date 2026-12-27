import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { MemoryRouter } from 'react-router-dom'
import { act, cleanupDom, click, flush, key, mount, q, qa } from './harness.tsx'
import { registerHooks } from 'node:module'
import type { AgentScheduleRun, AgentScheduleView } from '../../src/lib/scheduleModel.ts'

// SchedulesWorkbench 会 import 样式表，node 不认 .css：先注册一个空模块钩子，再动态 import 被测组件。
registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.css')) return { format: 'module', source: 'export {}', shortCircuit: true }
    return nextLoad(url, context)
  },
})
const { SchedulesWorkbench } = await import('../../src/components/ai/schedules/SchedulesWorkbench.tsx')
const { ScheduleFormModal } = await import('../../src/components/ai/schedules/ScheduleFormModal.tsx')
const { ScheduleRunsDrawer } = await import('../../src/components/ai/schedules/ScheduleRunsDrawer.tsx')

// AI-D（R4）：知微定时任务 4 个文件的渲染级契约。读 localStorage 的 kubea-role 判定只读（api/auth.ts isReadonly）。

const sched = (o: Partial<AgentScheduleView> = {}): AgentScheduleView => ({
  id: 's1', name: '集群巡检', description: '', builtin: false, enabled: true, cron: '0 9 * * *', timezone: 'Asia/Shanghai', prompt: 'p',
  provider_id: '', model_id: '', effort: '', generate_html_report: true, notify_mode: 'auto_report', wecom_targets: [], allow_wecom_tool: false,
  max_turns: 50, timeout_minutes: 10, created_at: '', updated_at: '', next_run_at: '2026-12-12T01:00:00Z', running: false, active_run_id: '',
  last_run: { id: 'r1', trigger: 'cron', status: 'succeeded', health_level: 'healthy', session_id: 'sess', has_html_report: true, wecom_status: 'sent', wecom_detail: '', started_at: '2026-12-11T01:00:00Z', finished_at: '', duration_ms: 1000, error: '' },
  ...o,
})
const run = (o: Partial<AgentScheduleRun> = {}): AgentScheduleRun => ({
  id: 'r1', schedule_id: 's1', schedule_name: '集群巡检', trigger: 'cron', status: 'succeeded', health_level: 'healthy', session_id: 'sess', report_file: '', has_html_report: true,
  summary_markdown: '摘要', wecom_status: 'sent', wecom_detail: '', provider_name: '', model_id: '', input_tokens: 0, output_tokens: 0, cost_usd: 0, error: '',
  started_at: '2026-12-11T01:00:00Z', finished_at: '', duration_ms: 1000, ...o,
})

let calls: { method: string; url: string; body: string }[] = []
const realFetch = globalThis.fetch
beforeEach(() => {
  calls = []
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    const method = (init?.method ?? 'GET').toUpperCase()
    calls.push({ method, url, body: typeof init?.body === 'string' ? init.body : '' })
    const path = url.split('?')[0]
    let data: unknown = {}
    if (path === '/api/agent/schedules' && method === 'GET') data = { schedules: [sched()], wecom_targets: [] }
    else if (path === '/api/agent/schedules/runs') data = { runs: [run()] }
    else if (path === '/api/agent/schedules/preview-cron') data = { valid: true, timezone: 'Asia/Shanghai', next_runs: [] }
    else if (path === '/api/agent/schedules' && method === 'POST') data = sched({ id: 'new' })
    return new Response(JSON.stringify({ msg: 'ok', data }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }) as typeof fetch
})
afterEach(() => {
  globalThis.fetch = realFetch
  localStorage.removeItem('kubea-role')
  cleanupDom()
})

const workbench = (
  <MemoryRouter>
    <SchedulesWorkbench showSidebarOpenBtn={false} onOpenSidebar={() => {}} onNewSession={() => {}} providers={[]} onOpenSession={() => {}} />
  </MemoryRouter>
)
const buttonTexts = () => qa('button').map((b) => b.textContent?.trim() ?? '')

function setText(el: Element, value: string) {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype
  Object.getOwnPropertyDescriptor(proto, 'value')!.set!.call(el, value)
  return act(async () => {
    el.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

test('AI-D: readonly account sees no write entry on the workbench (switch becomes a status pill)', async () => {
  localStorage.setItem('kubea-role', 'readonly')
  const m = await mount(workbench)
  await flush(50)
  const t = buttonTexts()
  for (const w of ['新建定时任务', '立即运行', '编辑', '删除', '最新报告', '查看 AI 会话']) assert.ok(!t.includes(w), `readonly must not render ${w}`)
  assert.ok(t.includes('运行历史'), 'reading the run history stays available')
  assert.equal(qa('[role="switch"]').length, 0, 'no toggle for readonly accounts')
  assert.ok(document.body.textContent?.includes('已启用'))
  m.unmount()
})

test('AI-D: writable account sees the write entries; toggle goes to POST /toggle with the next state', async () => {
  const m = await mount(workbench)
  await flush(50)
  const t = buttonTexts()
  for (const w of ['新建定时任务', '立即运行', '编辑', '删除', '最新报告']) assert.ok(t.includes(w), `missing ${w}`)
  await click(q('[role="switch"][aria-label="切换 集群巡检 启用状态"]'))
  await flush(20)
  const post = calls.find((c) => c.method === 'POST' && c.url.endsWith('/s1/toggle'))
  assert.ok(post, 'toggle request sent')
  assert.equal(post.body, '{"enabled":false}')
  m.unmount()
})

test('AI-D: submitting an empty create form shows the two messages under their fields and sends nothing', async () => {
  const m = await mount(
    <MemoryRouter>
      <ScheduleFormModal open editing={null} providers={[]} wecomTargets={[]} onClose={() => {}} onSaved={() => {}} />
    </MemoryRouter>,
  )
  await flush(20)
  assert.equal(qa('[data-slot="field-error"]').length, 0, 'no error before submit (mode onSubmit)')
  const confirm = qa('button').find((b) => b.textContent?.trim() === '创建任务')!
  await click(confirm)
  await flush(30)
  const errs = qa('[data-slot="field-error"]').map((e) => e.textContent)
  assert.deepEqual(errs, ['请输入定时任务名称', '请输入定时巡检 Prompt 指令'])
  assert.equal(q('[role="alert"][data-slot="field-error"]') !== null, true)
  assert.ok(!calls.some((c) => c.method === 'POST' && c.url === '/api/agent/schedules'), 'no create request')
  // 补全后重新校验（reValidateMode onChange）：错误消失，再提交发出请求体
  await setText(q('input[placeholder="例如：每日早间集群健康巡检"]')!, '  巡检A ')
  await setText(q('textarea')!, ' 检查 ')
  await flush(20)
  assert.equal(qa('[data-slot="field-error"]').length, 0)
  await click(confirm)
  await flush(30)
  const post = calls.find((c) => c.method === 'POST' && c.url === '/api/agent/schedules')
  assert.ok(post, 'create request sent')
  assert.equal(
    post.body,
    '{"name":"巡检A","description":"","enabled":true,"cron":"0 9 * * *","timezone":"Asia/Shanghai","prompt":"检查","provider_id":"","model_id":"","effort":"","generate_html_report":true,"notify_mode":"auto_report","wecom_targets":[],"allow_wecom_tool":false,"max_turns":50,"timeout_minutes":10}',
  )
  m.unmount()
})

test('AI-D: readonly locks the create form (fields and confirm), cancel stays usable', async () => {
  localStorage.setItem('kubea-role', 'readonly')
  const m = await mount(
    <MemoryRouter>
      <ScheduleFormModal open editing={sched()} providers={[]} wecomTargets={[]} onClose={() => {}} onSaved={() => {}} />
    </MemoryRouter>,
  )
  await flush(20)
  const dialog = q('[data-cds="ConfirmationDialog"]')!
  assert.ok(qa('[data-cds="ConfirmationDialog"] input, [data-cds="ConfirmationDialog"] textarea').every((e) => (e as HTMLInputElement).disabled), 'every input is disabled')
  const byText = (t: string) => [...dialog.querySelectorAll('button')].find((b) => b.textContent?.trim() === t) as HTMLButtonElement
  assert.equal(byText('保存修改').disabled, true)
  assert.equal(byText('取消').disabled, false)
  m.unmount()
})

test('AI-D: runs drawer is a Sheet, Esc closes it once and fires onClose a single time', async () => {
  let closed = 0
  const m = await mount(<ScheduleRunsDrawer schedule={sched()} wecomTargets={[]} onClose={() => closed++} onPreviewReport={() => {}} onOpenSession={() => {}} />)
  await flush(50)
  assert.ok(q('[data-slot="sheet-content"]'), 'rendered as a shadcn Sheet')
  assert.ok(document.body.textContent?.includes('集群巡检 · 运行历史'))
  await key(document.activeElement ?? document.body, 'Escape')
  await flush(20)
  assert.equal(closed, 1)
  m.unmount()
})
