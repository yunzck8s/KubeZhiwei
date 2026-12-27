import './heavy-module-stubs.ts'
import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { useState, type ReactElement } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { act, cleanupDom, click, flush, mount, qa } from './harness.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'
import { AuthProvider } from '../../src/context/AuthContext.tsx'
import { TraceWaterfallWorkspace } from '../../src/views/apm/TraceWaterfallWorkspace.tsx'
import { MarketDeployWizard } from '../../src/views/market/MarketDeployWizard.tsx'
import { MarketStackWizard } from '../../src/views/market/MarketStackWizard.tsx'
import { MarketStorageDrawer } from '../../src/views/market/MarketStorageDrawer.tsx'
import { useStepRefocus } from '../../src/views/market/useStepRefocus.ts'
import { RemediationActionCard } from '../../src/views/alerts/RemediationActionCard.tsx'
import { ArthasUploadPanel } from '../../src/components/ArthasUploadPanel.tsx'
import type { RemediationAction } from '../../src/api/alerts'

// RuntimeDiagTabs 引入 PodTerminal → xterm（node 里加载不了），先 import heavy-module-stubs 换成空壳，再动态 import
const { ExecTab } = await import('../../src/views/workload-detail/RuntimeDiagTabs.tsx')

// R11 FIX-OPS1：集中审查 RV-1 / RV-SEC 给 APM、告警、工作负载、应用市场提的几条问题。每条修复至少一个用例，把修复改回去会变红。

const realFetch = globalThis.fetch
let writes: string[] = []
let me: unknown = null

function jsonRes(body: unknown) {
  return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
}

/** 账号：只在集群 c1 里有给定的集群级权限（全局无平台权限） */
function accountWith(clusterPerms: string[], platformPerms: string[] = []) {
  return {
    user: { id: 'u1', username: 'dev', display_name: 'dev', status: 'active' },
    is_super_admin: false,
    breakglass: false,
    platform_permissions: platformPerms,
    roles: [],
    cluster_grants: { c1: { cluster_permissions: clusterPerms, all_namespaces: true, all_namespace_permissions: clusterPerms, namespace_permissions: {} } },
  }
}

beforeEach(() => {
  localStorage.clear()
  localStorage.setItem('kubea-token', 'not-a-real-token')
  localStorage.setItem('kubea-cluster', 'c1')
  writes = []
  me = { user: { id: 'u0', username: 'admin', display_name: 'admin', status: 'active' }, is_super_admin: true, breakglass: false, platform_permissions: [], roles: [], cluster_grants: {} }
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    const method = (init?.method ?? 'GET').toUpperCase()
    if (method !== 'GET') writes.push(`${method} ${url.pathname}`)
    if (url.pathname === '/api/auth/me') return jsonRes(me)
    if (url.pathname === '/api/k8s/clusters') return jsonRes({ msg: 'ok', data: ['c1'] })
    const data =
      url.pathname === '/api/market/apps/demo/charts/1.0.0'
        ? { chart: { id: 'c1', app_id: 'demo', version: '1.0.0', variant: 'default' }, default_values_yaml: 'a: 1\n', images: [] }
        : url.pathname === '/api/market/clusters/env-hints'
          ? { cluster: 'c1', storage_classes: ['local-path'], default_storage_class: 'local-path', tool_images: [], detected_nacos_servers: [] }
          : { items: [], total: 0 }
    return jsonRes({ msg: 'ok', data })
  }) as typeof fetch
})
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

async function withProviders(ui: ReactElement) {
  const m = await mount(
    <MemoryRouter>
      <AuthProvider>
        <AppProvider>{ui}</AppProvider>
      </AuthProvider>
    </MemoryRouter>,
  )
  await flush(80)
  return m
}

function typeInto(el: HTMLInputElement, text: string, inputType = 'insertText') {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, text)
  el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType, data: text.slice(-1) }))
}
const dialogBtn = (label: string) => qa('[role=dialog] button').find((b) => b.textContent?.replace(/\s+/g, '').includes(label.replace(/\s+/g, ''))) as HTMLElement
const inputByPh = (ph: string) => qa('[role=dialog] input').find((i) => (i as HTMLInputElement).placeholder === ph) as HTMLInputElement
const app = { id: 'demo', display_name: 'Demo', slug: 'demo', category: 'middleware', app_type: 'helm', runtime_type: 'k8s' }
const deployDetail = { app, charts: [{ id: 'c1', app_id: 'demo', version: '1.0.0', variant: 'default', package_format: 'bundle', status: 'active' }], images: [], releases: [] } as never

// ───────── RV-1 Y3：APM 时间窗 Slider 两个把手各有可访问名与数值文字 ─────────
test('Y3 时间窗 Slider：两个把手分别叫「时间窗起点 / 时间窗终点」，读出百分比', async () => {
  await withProviders(<TraceWaterfallWorkspace traceId="" corootFrom="" />)
  const inputs = qa('[data-slot="slider"] input[type="range"]')
  assert.equal(inputs.length, 2)
  assert.deepEqual(inputs.map((i) => i.getAttribute('aria-label')), ['时间窗起点', '时间窗终点'])
  assert.deepEqual(inputs.map((i) => i.getAttribute('aria-valuetext')), ['0.0%', '100.0%'])
})

// ───────── RV-1 S1：命名空间下拉删空文字不清掉已选值 ─────────
test('S1 部署向导：命名空间输入框删空文字后，已选值还在（下一步的校验焦点落在 Release 名称，而不是命名空间）', async () => {
  await withProviders(<MarketDeployWizard open detail={deployDetail} initialMode="install" initialCluster="c1" initialNamespace="gateway" onClose={() => {}} />)
  await flush(60)
  const ns = qa('[role=dialog] input').find((i) => i.id.endsWith('-ns')) as HTMLInputElement
  assert.ok(ns, '有命名空间输入框')
  await act(async () => typeInto(ns, '', 'deleteContentBackward'))
  await flush(20)
  await click(dialogBtn('下一步：配置 Values'))
  await flush(60)
  assert.ok(document.activeElement?.id.endsWith('-rel'), `焦点应在 Release 名称（命名空间仍有值），实际：${document.activeElement?.id}`)
})

test('S1 Stack 向导：命名空间输入框删空文字后，已选值还在', async () => {
  const spec = { parameters: [{ name: 'note', label: '备注', type: 'string', required: true }], steps: [] }
  const detail = { app, charts: [{ id: 'cv1', app_id: 'demo', version: '1.0.0', variant: 'default', package_kind: 'stack', stack_spec: spec }], images: [], releases: [] } as never
  await withProviders(<MarketStackWizard open mode="install" detail={detail} initialCluster="c1" onClose={() => {}} />)
  await flush(60)
  const ns = qa('[role=dialog] input').find((i) => i.id.endsWith('-ns')) as HTMLInputElement
  const before = ns.value
  await act(async () => typeInto(ns, '', 'deleteContentBackward'))
  await flush(20)
  await click(dialogBtn('下一步：预检与 Diff 预览'))
  await flush(60)
  // 命名空间校验红字只在 targetNs 为空时出现
  const errs = qa('[role=dialog] [role=alert]').map((a) => a.textContent ?? '')
  assert.ok(before === '' || !errs.some((t) => /命名空间/.test(t)), `命名空间仍有值，不应报「请填写命名空间」：${JSON.stringify(errs)}`)
})

// ───────── RV-1 S5：向导换步后焦点不丢在对话框根节点 ─────────
test('S5 部署向导：点「下一步」换步后，焦点落在新步骤内容容器（第 2 步）', async () => {
  await withProviders(<MarketDeployWizard open detail={deployDetail} initialMode="install" initialCluster="c1" initialNamespace="gateway" onClose={() => {}} />)
  await flush(60)
  const rel = inputByPh('如 nginx-proxy')
  await act(async () => typeInto(rel, 'my-release'))
  await flush(20)
  const next = dialogBtn('下一步：配置 Values')
  await act(async () => next.focus())
  await click(next)
  await flush(80)
  const active = document.activeElement as HTMLElement | null
  assert.equal(active?.getAttribute('aria-label'), '第 2 步', `焦点应在第 2 步内容容器，实际：${active?.tagName} ${active?.getAttribute('aria-label')}`)
  assert.equal(active?.getAttribute('tabindex'), '-1')
})

function Probe({ keepButton }: { keepButton: boolean }) {
  const [step, setStep] = useState(0)
  const ref = useStepRefocus(step, true)
  return (
    <div role="dialog">
      <div ref={ref} tabIndex={-1} aria-label="content" />
      {keepButton || step === 0 ? <button id="b" onClick={() => setStep((s) => s + 1)}>next</button> : null}
    </div>
  )
}

test('useStepRefocus：焦点所在的按钮被换掉时移到内容容器；按钮还在时不抢焦点', async () => {
  await mount(<Probe keepButton={false} />)
  const b = document.getElementById('b')!
  await act(async () => b.focus())
  await click(b)
  assert.equal(document.activeElement?.getAttribute('aria-label'), 'content')
  cleanupDom()
  await mount(<Probe keepButton />)
  const b2 = document.getElementById('b')!
  await act(async () => b2.focus())
  await click(b2)
  assert.equal(document.activeElement?.id, 'b', '按钮没被换掉，焦点留在原处')
})

// ───────── RV-1 S2：没有 market.write 的账号看不到存储策略抽屉里的 Dry-Run 与清理入口 ─────────
const storageSettings = { retention_days: 30, auto_cleanup: false }
async function mountStorageDrawer() {
  await withProviders(<MarketStorageDrawer open onClose={() => {}} />)
  await flush(60)
}
const hasBtn = (text: string) => qa('button').some((b) => b.textContent?.replace(/\s+/g, '').includes(text.replace(/\s+/g, '')))

test('S2 存储抽屉：只有 market.read 的账号看不到 Dry-Run 预检 / 立即执行清理', async () => {
  me = accountWith([], ['market.read'])
  void storageSettings
  await mountStorageDrawer()
  assert.equal(hasBtn('Dry-Run 预检'), false)
  assert.equal(hasBtn('立即执行清理'), false)
  assert.deepEqual(writes, [])
})

test('S2 存储抽屉：有 market.write 的账号仍能看到这两个入口', async () => {
  me = accountWith([], ['market.read', 'market.write'])
  await mountStorageDrawer()
  assert.equal(hasBtn('Dry-Run 预检'), true)
  assert.equal(hasBtn('立即执行清理'), true)
})

// ───────── RV-1 S3：终端入口看 pod.exec，不只看全局角色 ─────────
const pod = { metadata: { name: 'web-0' }, spec: { containers: [{ name: 'app', image: 'nginx' }] } } as never
test('S3 终端页签：集群 c1 只有只读权限（全局角色不是 readonly）时显示「只读账号不能使用终端」', async () => {
  me = accountWith(['pod.read', 'deployment.read'])
  await withProviders(<ExecTab pods={[pod]} isPod={false} cluster="c1" namespace="prod" target={null} />)
  assert.match(document.body.textContent ?? '', /只读账号不能使用终端/)
})

test('S3 终端页签：有 pod.exec 的账号进入终端工具条', async () => {
  me = accountWith(['pod.read', 'pod.exec'])
  await withProviders(<ExecTab pods={[pod]} isPod={false} cluster="c1" namespace="prod" target={null} />)
  assert.doesNotMatch(document.body.textContent ?? '', /只读账号不能使用终端/)
  assert.ok(hasBtn('上传 Arthas'))
})

// ───────── RV-SEC R-1：告警自愈批准 / 拒绝需要 alert.remediate.approve ─────────
const action = (): RemediationAction => ({
  id: 'act-p1', tool: 'restart_workload', risk_tier: 'L1', namespace: 'prod', target_kind: 'Deployment', target_name: 'order-service',
  summary: '重启 Deployment order-service', reason: 'OOMKilled', status: 'pending_approval', created_at: '2026-01-01T00:00:00Z',
})
test('R-1 自愈卡：只有 alert.write 没有 alert.remediate.approve 的账号看不到批准 / 拒绝', async () => {
  me = accountWith(['alert.read', 'alert.write'])
  await withProviders(<RemediationActionCard reportId="rep-001" actions={[action()]} onUpdated={() => {}} />)
  assert.equal(hasBtn('批准并执行'), false)
  assert.equal(qa('button').some((b) => b.textContent?.trim() === '拒绝'), false)
})

test('R-1 自愈卡：有 alert.remediate.approve 的账号能看到批准 / 拒绝', async () => {
  me = accountWith(['alert.read', 'alert.remediate.approve'])
  await withProviders(<RemediationActionCard reportId="rep-001" actions={[action()]} onUpdated={() => {}} />)
  assert.equal(hasBtn('批准并执行'), true)
  assert.equal(qa('button').some((b) => b.textContent?.trim() === '拒绝'), true)
})

test('R-1 跨集群自愈卡：以报告所属 cluster（非顶栏当前集群）判定 alert.remediate.approve', async () => {
  // 顶栏当前集群仍是 c1，但账号只在 prod-cluster 有审批权限、在 c1 无审批权限
  me = {
    user: { id: 'u1', username: 'dev', display_name: 'dev', status: 'active' },
    is_super_admin: false,
    breakglass: false,
    platform_permissions: [],
    roles: [],
    cluster_grants: {
      c1: { cluster_permissions: ['alert.read', 'alert.write'], all_namespaces: true, all_namespace_permissions: [], namespace_permissions: {} },
      'prod-cluster': { cluster_permissions: ['alert.read', 'alert.remediate.approve'], all_namespaces: true, all_namespace_permissions: [], namespace_permissions: {} },
    },
  }
  await withProviders(<RemediationActionCard reportId="rep-jz" cluster="prod-cluster" actions={[action()]} onUpdated={() => {}} />)
  assert.equal(hasBtn('批准并执行'), true, '切到无权集群 c1 查看 prod-cluster 报告，仍显示审批入口')
  cleanupDom()
  await withProviders(<RemediationActionCard reportId="rep-c1" cluster="c1" actions={[action()]} onUpdated={() => {}} />)
  assert.equal(hasBtn('批准并执行'), false, '查看 c1 无权报告时必须隐藏审批入口')
})

// ───────── RV-SEC R-5：Arthas 面板按 pod.exec 整体锁住，只剩「关闭」可点 ─────────
async function mountArthas(connected: boolean) {
  const panel = (
    <ArthasUploadPanel cluster="c1" namespace="prod" podName="web-0" container="app" connected={connected} onSendCommand={() => {}} onClose={() => {}} />
  )
  await withProviders(panel)
}
const arthasFetch = () => {
  const base = globalThis.fetch
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    if (url.pathname === '/api/k8s/pod/arthas/versions') return jsonRes({ msg: 'ok', data: [{ version: '4.0.0', size: 1048576, recommended: true }] })
    return base(input, init)
  }) as typeof fetch
}

test('R-5 Arthas 面板：没有 pod.exec 的账号，「开始上传」与版本 / 目录全禁用，「关闭」仍可点', async () => {
  arthasFetch()
  me = accountWith(['pod.read'])
  await mountArthas(false)
  const start = qa('button').find((b) => b.textContent?.trim() === '开始上传') as HTMLButtonElement
  assert.ok(start, '面板已渲染')
  assert.equal(start.disabled, true)
  const dir = qa('input').find((i) => (i as HTMLInputElement).value === '/tmp/arthas') as HTMLInputElement
  assert.equal(dir.disabled, true)
  const close = qa('button').find((b) => b.getAttribute('aria-label') === '关闭') as HTMLButtonElement
  assert.equal(close.disabled, false)
})

test('R-5 Arthas 面板：有 pod.exec 的账号可以开始上传', async () => {
  arthasFetch()
  me = accountWith(['pod.read', 'pod.exec'])
  await mountArthas(false)
  const start = qa('button').find((b) => b.textContent?.trim() === '开始上传') as HTMLButtonElement
  assert.ok(start)
  assert.equal(start.disabled, false)
})

// ───────── RV-1 S6：市场三处小节标题字号走令牌（text-body），不写死 13px ─────────
test('S6 市场小节标题不写死 text-[13px]', () => {
  for (const f of ['MarketStackSpecPanels.tsx', 'MarketStorageDrawer.tsx', 'MarketAppDetail.tsx']) {
    const src = readFileSync(fileURLToPath(new URL(`../../src/views/market/${f}`, import.meta.url)), 'utf8')
    assert.doesNotMatch(src, /text-\[13px\]/, `${f} 的小节标题应走 text-body`)
    assert.match(src, /'text-body font-semibold/, `${f} 的小节标题用 text-body`)
  }
})

// RV-1 S3（总览页签）：容器卡片的「终端」入口同样看 pod.exec
const { Overview } = await import('../../src/views/workload-detail/OverviewTab.tsx')
const podWl = {
  metadata: { name: 'web-0', namespace: 'prod' },
  spec: { containers: [{ name: 'app', image: 'nginx' }] },
  status: { phase: 'Running', containerStatuses: [{ name: 'app', ready: true, restartCount: 0, image: 'nginx', imageID: '', state: { running: {} } }] },
} as never
async function mountOverview() {
  await withProviders(
    <Overview wl={podWl} kind="pod" name="web-0" namespace="prod" cluster="c1" tick={0} refreshToken={0} wlPods={[]} metricByKey={new Map()} onOpenLog={() => {}} onOpenExec={() => {}} />,
  )
}
test('S3 总览容器卡：集群 c1 只有只读权限时没有「终端」按钮', async () => {
  me = accountWith(['pod.read', 'pod.log.read'])
  await mountOverview()
  assert.equal(hasBtn('日志'), true, '日志入口仍在（确认卡片已渲染）')
  assert.equal(hasBtn('终端'), false)
})
test('S3 总览容器卡：有 pod.exec 的账号看到「终端」按钮', async () => {
  me = accountWith(['pod.read', 'pod.exec'])
  await mountOverview()
  assert.equal(hasBtn('终端'), true)
})
