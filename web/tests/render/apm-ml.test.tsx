import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { MotionGlobalConfig } from 'motion/react'
import { cleanupDom, click, flush, mount, q, qa } from './harness.tsx'
import { ApmDatasourceModal } from '../../src/views/apm/CorootDatasourceModal.tsx'
import { MapZoomControls } from '../../src/views/apm/MapZoomControls.tsx'
import { GroupedAppsTable } from '../../src/views/apm/GroupedAppsTable.tsx'
import type { ApmDatasourceView } from '../../src/api/coroot.ts'
import type { AppTableRow } from '../../src/views/apm/apmApplicationsRows.ts'

// R4-APM-ML：Coroot 数据源弹窗（校验错误在字段下、保存请求体）、服务地图缩放条、按命名空间分组表。
MotionGlobalConfig.skipAnimations = true

const realFetch = globalThis.fetch
let calls: { method: string; path: string; body?: string }[] = []

beforeEach(() => {
  calls = []
  localStorage.clear()
  localStorage.setItem('kubea-token', 'not-a-real-token')
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    calls.push({ method: (init?.method || 'GET').toUpperCase(), path: url.pathname + url.search, body: typeof init?.body === 'string' ? init.body : undefined })
    return new Response(JSON.stringify({ msg: 'ok', data: {} }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }) as typeof fetch
})
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

const button = (label: string) => qa('button').find((b) => (b.textContent ?? '').includes(label)) as HTMLButtonElement | undefined

const EXISTING: ApmDatasourceView = {
  scope: 'default',
  clickhouseAddr: '10.0.0.11:9000',
  clickhouseDatabase: 'otel',
  clickhouseUser: 'kubea',
  passwordSet: true,
  metricsEndpoint: 'http://vm.monitoring.svc:8428',
}

test('Coroot 弹窗：按集群覆盖但没有目标集群时，错误显示在「目标集群」字段下面，不发请求、不弹 toast', async () => {
  await mount(
    <ApmDatasourceModal
      modal={{ mode: 'create', initialScope: 'cluster' }}
      clusterOptions={[]}
      activeClusterName=""
      onClose={() => {}}
      onSaved={() => {}}
    />,
  )
  await flush(40)
  const input = q('#coroot-ds-cluster') as HTMLInputElement
  assert.ok(input, '集群名输入框存在（没有可选集群时退化成 Input）')
  await click(button('测试连通性') ?? null)
  await flush(20)
  const err = q('[data-slot=field-error]')
  assert.equal(err?.textContent, '请选择或输入要覆盖的目标集群名称')
  assert.equal(input.getAttribute('aria-invalid'), 'true')
  assert.equal(err?.closest('[data-slot=field]')?.contains(input), true, '错误文字在同一个 Field 里（输入框下面）')
  assert.equal(calls.filter((c) => c.method !== 'GET').length, 0, '校验不过不发写请求')
  assert.equal(qa('[data-sonner-toast]').length, 0, '不弹 toast')
})

test('Coroot 弹窗：保存请求体与迁移前逐字段相同（PUT /apm/settings，带 trim 与 clearPassword）', async () => {
  let saved = 0
  await mount(
    <ApmDatasourceModal
      modal={{ mode: 'edit', initialScope: 'default', existing: EXISTING }}
      clusterOptions={['c1']}
      activeClusterName="c1"
      onClose={() => {}}
      onSaved={() => {
        saved++
      }}
    />,
  )
  await flush(40)
  await click(button('保存并写入') ?? null)
  await flush(30)
  const put = calls.find((c) => c.method === 'PUT')
  assert.ok(put, '发出了 PUT')
  assert.equal(put!.path, '/api/k8s/apm/settings?cluster=c1')
  assert.deepEqual(JSON.parse(put!.body ?? '{}'), {
    scope: 'default',
    clickhouseAddr: '10.0.0.11:9000',
    clickhouseDatabase: 'otel',
    clickhouseUser: 'kubea',
    clickhousePassword: '',
    clearPassword: false,
    metricsEndpoint: 'http://vm.monitoring.svc:8428',
  })
  assert.equal(saved, 1)
})

test('MapZoomControls：到缩放边界时对应按钮禁用，点击不冒泡到画布', async () => {
  const hits: string[] = []
  await mount(
    <div onClick={() => hits.push('canvas')}>
      <MapZoomControls
        scale={2}
        minScale={0.5}
        maxScale={2}
        onZoomIn={() => hits.push('in')}
        onZoomOut={() => hits.push('out')}
        onResetZoom={() => hits.push('reset')}
        onFitView={() => hits.push('fit')}
      />
    </div>,
  )
  await flush(10)
  assert.equal((q('[aria-label="放大服务地图"]') as HTMLButtonElement).disabled, true)
  assert.equal((q('[aria-label="缩小服务地图"]') as HTMLButtonElement).disabled, false)
  assert.equal(q('[aria-label="重置缩放至 100%"]')?.textContent, '200%')
  assert.equal(q('[aria-label="重置节点排布"]'), null, '没有手动布局时不显示重置排布')
  await click(q('[aria-label="缩小服务地图"]'))
  await click(q('[aria-label="自适应铺满视口"]'))
  assert.deepEqual(hits, ['out', 'fit'])
})

test('GroupedAppsTable：折叠的分组行 aria-expanded=false', async () => {
  const rows = [{ __rowKind: 'group', id: '__ns_group__:prod', group: { key: 'prod', label: 'prod', items: [], critical: 0, warning: 0 } }] as unknown as AppTableRow[]
  await mount(
    <GroupedAppsTable columns={[{ key: 'name', title: '应用', render: () => null }]} rows={rows} collapsedGroups={new Set(['prod'])} onToggleGroup={() => {}} />,
  )
  await flush(10)
  assert.equal(q('tbody td[colspan="1"] > button')?.getAttribute('aria-expanded'), 'false')
})

test('GroupedAppsTable：分组行占满整行，点击切换折叠；操作列固定在右侧', async () => {
  const group = { key: 'prod', label: 'prod', items: [], critical: 2, warning: 1 } as unknown as AppTableRow & { group: unknown }
  const rows = [{ __rowKind: 'group', id: '__ns_group__:prod', group }] as unknown as AppTableRow[]
  const toggled: string[] = []
  await mount(
    <GroupedAppsTable
      columns={[
        { key: 'name', title: '应用', render: () => null },
        { key: 'actions', title: '操作', width: 60, fixed: 'right', render: () => null },
      ]}
      rows={rows.map((r) => ({ ...r, group: { key: 'prod', label: 'prod', items: [{}, {}], critical: 2, warning: 1 } }) as unknown as AppTableRow)}
      collapsedGroups={new Set()}
      onToggleGroup={(k) => toggled.push(k)}
    />,
  )
  await flush(10)
  const cell = q('tbody td[colspan="2"]')
  assert.ok(cell, '分组行 colSpan = 列数')
  assert.ok((cell?.textContent ?? '').includes('2 个服务'))
  assert.ok((cell?.textContent ?? '').includes('严重 2') && (cell?.textContent ?? '').includes('警告 1'))
  // Y1：分组行是原生 button（Tab 可达、回车 / 空格由浏览器触发 click），aria-expanded 反映折叠状态
  const toggle = q('tbody td[colspan="2"] > button') as HTMLButtonElement | null
  assert.ok(toggle, '分组行里是 <button>，不是 div')
  assert.equal(toggle!.type, 'button')
  assert.equal(toggle!.getAttribute('aria-expanded'), 'true')
  await click(toggle)
  assert.deepEqual(toggled, ['prod'])
  const th = qa('thead th')[1] as HTMLElement
  assert.equal(th.style.position, 'sticky')
})
