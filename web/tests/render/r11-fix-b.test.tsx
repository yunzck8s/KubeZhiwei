import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { act, click, cleanupDom, flush, mount as mountRaw, qa, type Mounted } from './harness.tsx'
import { AuthProvider } from '../../src/context/AuthContext.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'
import './heavy-module-stubs.ts'

// R11 FIX-B（RV-5 审查 F1 / F2 / S3 / S4 / S2）：
// F1  ConfigMap「保存 YAML / 重置」与编辑器：按 RBAC 写权限（hasWriteAccess）判断，不再只看登录角色字符串。
//     下面的受限账号不设 localStorage 角色（isReadonly() 为 false），只有读权限，旧写法下写入口全部可见。
// S3  行内删除钮的 aria-label 带行号。 S4 Helm 抽屉「关联负载」名称是链接。 S2 历史表操作列固定在右侧。

const { ConfigDetailPage } = await import('../../src/views/ConfigDetail.tsx')
const { HelmReleaseDrawer } = await import('../../src/views/helm/HelmReleaseDrawer.tsx')
const { KvEditor } = await import('../../src/views/CustomResourceDetail.tsx')
const { RestoreFormSheet } = await import('../../src/views/backup/BackupForms.tsx')
const { Helm } = await import('../../src/views/Helm.tsx')
const { ACTION_WIDTH, NS_WIDTH } = await import('../../src/components/list.tsx')

const realFetch = globalThis.fetch
// 页面带轮询定时器：每个用例结束必须卸载，否则 node:test 进程不退出，之后还会发出真实请求。
const mounted: Mounted[] = []
const mount: typeof mountRaw = async (ui) => {
  const m = await mountRaw(ui)
  mounted.push(m)
  return m
}
beforeEach(() => localStorage.clear())
afterEach(() => {
  for (const m of mounted.splice(0)) act(() => m.root.unmount())
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

type Grant = { cluster_permissions: string[]; all_namespaces: boolean; all_namespace_permissions: string[]; namespace_permissions: Record<string, string[]> }
const grant = (perms: string[]): Grant => ({ cluster_permissions: perms, all_namespaces: true, all_namespace_permissions: perms, namespace_permissions: {} })
const WRITER = grant(['configmap.read', 'configmap.write', 'helm.read', 'helm.write'])
const READER = grant(['configmap.read', 'helm.read'])

const CM = { metadata: { name: 'app-config', namespace: 'prod', labels: {}, annotations: {} }, data: { a: '1' } }
const HELM = {
  name: 'web',
  namespace: 'prod',
  revision: 2,
  status: 'deployed',
  chart: 'web',
  chartVersion: '1.0.0',
  appVersion: '1',
  updated: '2026-12-10T10:00:00Z',
  description: 'ok',
  values: {},
  config: {},
  manifest: '',
  notes: '',
  history: [
    { name: 'web', namespace: 'prod', revision: 2, status: 'deployed', chart: 'web', chartVersion: '1.0.0', appVersion: '1', updated: '2026-12-10T10:00:00Z', description: 'upgrade' },
    { name: 'web', namespace: 'prod', revision: 1, status: 'superseded', chart: 'web', chartVersion: '0.9.0', appVersion: '1', updated: '2026-12-09T10:00:00Z', description: 'install' },
  ],
  controllers: [
    { kind: 'Deployment', apiVersion: 'apps/v1', namespace: 'prod', name: 'web-app', live: { exists: true, replicas: 1, readyReplicas: 1, image: 'nginx:1' } },
    { kind: 'Job', apiVersion: 'batch/v1', namespace: 'prod', name: 'web-migrate', live: { exists: true } },
  ],
}

function installFetch(g: Grant, others: Record<string, Grant> = {}) {
  const me = {
    user: { id: 'u1', username: 'dev', display_name: 'dev', status: 'active' },
    is_super_admin: false,
    breakglass: false,
    platform_permissions: [],
    roles: [],
    cluster_grants: { c1: g, ...others },
  }
  const env = (data: unknown) => new Response(JSON.stringify({ msg: 'ok', data }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    if (url.pathname === '/api/auth/me') return new Response(JSON.stringify(me), { status: 200, headers: { 'Content-Type': 'application/json' } })
    if (url.pathname === '/api/k8s/clusters') return env(['c1'])
    if (url.pathname === '/api/k8s/configmap/detail') return env(CM)
    if (url.pathname === '/api/k8s/helm/release/detail') return env(HELM)
    if (url.pathname === '/api/k8s/helm/releases') return env({ items: [{ ...HELM, name: 'monitoring', chart: 'kube-prometheus-stack', chartVersion: '58.2.1' }], total: 1 })
    return env({ items: [], total: 0 })
  }) as typeof fetch
}

function withProviders(ui: React.ReactElement, path = '/', route = '*') {
  return (
    <AuthProvider>
      <AppProvider>
        <MemoryRouter initialEntries={[path]}>
          <Routes>
            <Route path={route} element={ui} />
          </Routes>
        </MemoryRouter>
      </AppProvider>
    </AuthProvider>
  )
}

// others：别的集群上的授权。别的集群有写权限时，登录角色（compatRole）是 admin，isReadonly() 为 false，但当前集群 c1 没有写权限。
async function login(g: Grant, others: Record<string, Grant> = {}) {
  installFetch(g, others)
  localStorage.setItem('kubea-token', 'not-a-real-token')
  localStorage.setItem('kubea-cluster', 'c1')
}

const btns = () => qa('button') as HTMLButtonElement[]
const btn = (text: string) => btns().find((b) => b.textContent?.trim() === text)

const ACCOUNTS = [
  { name: '有写权限', g: WRITER, others: {}, writable: true },
  { name: '只有读权限', g: READER, others: {}, writable: false },
  { name: '别的集群有写权限、当前集群只读（角色不是 readonly）', g: READER, others: { k7: WRITER }, writable: false },
]
// ===== F1：ConfigMap YAML 页签 =====
for (const { name, g, others, writable } of ACCOUNTS) {
  test(`F1 ConfigMap YAML 页签「保存 YAML / 重置」与编辑器按 RBAC 写权限（${name}）`, async () => {
    await login(g, others)
    await mount(withProviders(<ConfigDetailPage />, '/config/configmap/prod/app-config', '/config/:kind/:namespace/:name'))
    await flush(200)
    const tab = (qa('[role="tab"]') as HTMLElement[]).find((t) => t.textContent?.trim() === 'YAML')
    assert.ok(tab, 'YAML 页签')
    await click(tab)
    await flush(100)
    const editor = document.querySelector('[data-testid="yaml-editor"]') as HTMLTextAreaElement | null
    assert.ok(editor, 'YAML 编辑器已渲染')
    assert.equal(editor.readOnly, !writable, '编辑器只读状态')
    assert.equal(Boolean(btn('保存 YAML')), writable, '保存 YAML')
    assert.equal(Boolean(btn('重置')), writable, '重置')
    assert.equal(document.body.textContent?.includes('保存后将直接应用到集群'), writable, '提示徽标')
  })
}

// ===== S4 + S2：Helm 抽屉 =====
async function mountDrawer(g: Grant, onClose: () => void) {
  await login(g)
  await mount(
    withProviders(
      <HelmReleaseDrawer
        name="web"
        namespace="prod"
        cluster="c1"
        canMarketRead={false}
        marketMatch={{ badge: { label: '未纳管', tagColor: 'default' }, managed: undefined } as never}
        onUpgradeImage={() => {}}
        onUpgradeChart={() => {}}
        onAdopt={() => {}}
        flash={() => {}}
        onChanged={() => {}}
        onClose={onClose}
      />,
    ),
  )
  await flush(150)
}

test('S4 Helm 抽屉「关联负载」：Deployment 名称是链接（键盘可达），Job 不是；点链接先关抽屉', async () => {
  let closed = 0
  await mountDrawer(WRITER, () => void closed++)
  const link = document.querySelector('a[href="/workloads/deployment/prod/web-app"]') as HTMLAnchorElement | null
  assert.ok(link, 'Deployment 名称是 <a>')
  assert.equal(link.textContent?.trim(), 'web-app')
  const wlTable = link.closest('table') as HTMLTableElement | null
  assert.equal(wlTable?.style.minWidth, '560px', '关联负载表设置 scroll.x = 560，470px 抽屉内不挤压')
  assert.equal(qa('a').filter((a) => a.textContent?.includes('web-migrate')).length, 0, 'Job 不可跳转，不是链接')
  await click(link)
  assert.equal(closed, 1, '点击链接先关闭抽屉')
})

test('S2 Helm 抽屉「历史版本」：设置 scroll.x=825 且操作列固定在右侧', async () => {
  await mountDrawer(WRITER, () => {})
  const tab = (qa('[role="tab"]') as HTMLElement[]).find((t) => t.textContent?.includes('历史版本'))
  assert.ok(tab)
  await click(tab)
  await flush(50)
  const th = (qa('th') as HTMLElement[]).find((c) => c.textContent?.trim() === '操作')
  assert.ok(th, '操作列表头')
  const histTable = th.closest('table') as HTMLTableElement | null
  assert.equal(histTable?.style.minWidth, '825px', '历史版本表设置 scroll.x = 825，fixed:right 可横滚生效')
  assert.equal(th.style.right, '0px', '表头 right:0')
  assert.ok(th.className.includes('sticky'), '表头 sticky')
  const rollback = btn('回滚到此版本')
  assert.ok(rollback, '非当前版本有「回滚到此版本」')
  const td = rollback.closest('td') as HTMLElement
  assert.equal(td.style.right, '0px', '单元格 right:0')
  assert.ok(td.className.includes('sticky'), '单元格 sticky')
})

// ===== S3：行内删除钮的名称带行号 =====
test('S3 元数据弹窗 KvEditor 删除钮 aria-label 带行号（同一弹窗里 N 行不同名）', async () => {
  await mount(
    <KvEditor
      title="Labels"
      addLabel="添加 Label"
      rowName="标签"
      rows={[{ k: 'a', v: '1' }, { k: 'b', v: '2' }]}
      setRows={() => {}}
      removeAria="删除标签行"
    />,
  )
  assert.deepEqual(
    qa('button[aria-label^="删除标签行"]').map((b) => b.getAttribute('aria-label')),
    ['删除标签行 1', '删除标签行 2'],
  )
})

test('S3 恢复表单命名空间映射行的移除钮 aria-label 带行号', async () => {
  await login(WRITER)
  await mount(withProviders(<RestoreFormSheet cluster="c1" backups={[]} presetBackup="" onClose={() => {}} onDone={() => {}} onError={() => {}} />))
  await flush(100)
  const add = btn('添加映射')
  assert.ok(add, '添加映射')
  await click(add)
  await click(btn('添加映射') ?? null)
  assert.deepEqual(
    qa('button[aria-label^="移除该命名空间映射"]').map((b) => b.getAttribute('aria-label')),
    ['移除该命名空间映射 1', '移除该命名空间映射 2'],
  )
})

// ===== S1：Helm 列表 Chart 列不折行 =====
test('S1 Helm 列表 Chart / 命名空间列用中间省略、scrollX 按 name width=260 计算', async () => {
  await login(WRITER)
  await mount(withProviders(<Helm />))
  await flush(250)
  const cells = qa('td .cds-middle-ellipsis') as HTMLElement[]
  const nsCell = cells.find((el) => el.textContent?.includes('prod'))
  assert.ok(nsCell, '命名空间单元格使用 MiddleEllipsisMono')
  const cell = cells.find((el) => el.textContent?.includes('kube-prometheus-stack'))
  assert.ok(cell, 'Chart 单元格使用 MiddleEllipsisMono（中间省略）')
  assert.equal(cell.querySelector('.cds-middle-ellipsis__head')?.textContent, 'kube-prometheus-stack')
  assert.equal(cell.querySelector('.cds-middle-ellipsis__tail')?.textContent, '-58.2.1', '版本号在尾段，窄列里仍露出')
  const table = cell.closest('table') as HTMLTableElement | null
  const expectedScrollX = 260 + NS_WIDTH + 210 + 120 + 95 + 125 + 115 + 110 + ACTION_WIDTH
  assert.equal(table?.style.minWidth, `${expectedScrollX}px`, 'scrollX 首项使用 260（与 name 列 width 一致）')
})