import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { toast } from 'sonner'
import { cleanupDom, click, flush, mount, qa } from './harness.tsx'
import { RemediationActionCard } from '../../src/views/alerts/RemediationActionCard.tsx'
import { ImperativeConfirmHost } from '../../src/components/cds/ConfirmationDialog.tsx'
import type { RemediationAction } from '../../src/api/alerts'

// R4-AL-B：受控自愈卡迁到 shadcn（Badge / useMessage）后，批准 / 拒绝的确认文案与请求（方法、路径、请求体）与迁移前逐字一致；只读账号看不到写入口。
const realFetch = globalThis.fetch
const realToast = { ...toast }
let calls: { method: string; path: string; body: string | undefined }[] = []
let toasts: string[] = []

const action = (over: Partial<RemediationAction> = {}): RemediationAction => ({
  id: 'act-p1', tool: 'restart_workload', risk_tier: 'L1', namespace: 'prod', target_kind: 'Deployment', target_name: 'order-service',
  summary: '重启 Deployment order-service', reason: 'OOMKilled', status: 'pending_approval', created_at: '2026-01-01T00:00:00Z', ...over,
})
const report = { id: 'rep-001', remediation_actions: [action()] }

beforeEach(() => {
  calls = []
  toasts = []
  localStorage.clear()
  toast.success = ((c: unknown) => (toasts.push(`success:${String(c)}`), 1)) as typeof toast.success
  toast.warning = ((c: unknown) => (toasts.push(`warning:${String(c)}`), 1)) as typeof toast.warning
  toast.error = ((c: unknown) => (toasts.push(`error:${String(c)}`), 1)) as typeof toast.error
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    const method = (init?.method ?? 'GET').toUpperCase()
    if (method !== 'GET') calls.push({ method, path: url.pathname, body: init?.body ? String(init.body) : undefined })
    const data = method === 'GET' ? report : { report, action: action({ verification: { passed: true, detail: 'ok', checked_at: '', duration_ms: 1 } }) }
    return new Response(JSON.stringify({ msg: 'ok', data }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }) as typeof fetch
})
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
  Object.assign(toast, realToast)
})

const button = (text: string, root: ParentNode = document) => [...root.querySelectorAll('button')].find((b) => b.textContent?.trim() === text) ?? null
const dialogText = () => document.querySelector('[role="dialog"]')?.textContent?.replace(/\s+/g, ' ').trim() ?? ''

test('approve: confirm text unchanged, POST .../approve with no body, success toast on a passed review', async () => {
  const updated: unknown[] = []
  await mount(<><RemediationActionCard reportId="rep-001" actions={[action()]} onUpdated={(r) => updated.push(r)} /><ImperativeConfirmHost /></>)
  await click(button('批准并执行'))
  await flush(50)
  assert.match(dialogText(), /批准并执行「.+」？目标 prod\/Deployment\/order-service：重启 Deployment order-service。提交后将执行变更并等待最多 45 秒就绪复核。/)
  await click(button('批准并执行', document.querySelector('[role="dialog"]')!))
  await flush(100)
  assert.deepEqual(calls, [{ method: 'POST', path: '/api/alerts/reports/rep-001/actions/act-p1/approve', body: undefined }])
  assert.deepEqual(toasts, ['success:自愈动作已执行且 45s 就绪复核通过'])
  assert.equal(updated.length, 1)
})

test('reject: confirm text unchanged, POST .../reject with {} body; cancel writes nothing', async () => {
  await mount(<><RemediationActionCard reportId="rep-001" actions={[action()]} onUpdated={() => {}} /><ImperativeConfirmHost /></>)
  await click(button('拒绝'))
  await flush(50)
  assert.match(dialogText(), /拒绝「.+」？目标 prod\/Deployment\/order-service 的拟定自愈动作将标记为已拒绝，不再执行。/)
  await click(button('取消', document.querySelector('[role="dialog"]')!))
  await flush(320)
  assert.deepEqual(calls, [])
  await click(button('拒绝'))
  await flush(50)
  await click(button('确认拒绝', document.querySelector('[role="dialog"]')!))
  await flush(100)
  assert.deepEqual(calls, [{ method: 'POST', path: '/api/alerts/reports/rep-001/actions/act-p1/reject', body: '{}' }])
  assert.deepEqual(toasts, ['success:已拒绝该自愈预案'])
})

test('readonly account sees the action text but no approve / reject entry', async () => {
  localStorage.setItem('kubea-role', 'readonly')
  await mount(<RemediationActionCard reportId="rep-001" actions={[action()]} onUpdated={() => {}} />)
  assert.equal(button('批准并执行'), null)
  assert.equal(button('拒绝'), null)
  assert.ok(qa('[data-slot="badge"]').some((b) => b.textContent === 'L1'), 'the risk tier badge still renders')
})
