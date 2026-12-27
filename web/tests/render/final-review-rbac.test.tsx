import './heavy-module-stubs.ts'
import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { act, cleanupDom, click, flush, mount as mountRaw, qa, type Mounted } from './harness.tsx'
import { AuthProvider } from '../../src/context/AuthContext.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'

const { ConfigDetailPage } = await import('../../src/views/ConfigDetail.tsx')
const { CustomResourceDetail } = await import('../../src/views/CustomResourceDetail.tsx')
const { BackupsTab, RestoresTab, SchedulesTab } = await import('../../src/views/backup/BackupTabs.tsx')
const { Diagnosis } = await import('../../src/views/Diagnosis.tsx')
const { Settings } = await import('../../src/views/Settings.tsx')
const { SilencesPanel } = await import('../../src/views/alerts/SilencesPanel.tsx')
const { SchedulesWorkbench } = await import('../../src/components/ai/schedules/SchedulesWorkbench.tsx')

// 第 2 步整体审查应改-2 & 应改-3：所有此前依赖宽泛 hasWriteAccess 或裸 isReadonly() 的写入口，
// 改用后端真实 RBAC 权码 + 作用域（cluster / namespace / platform）求值，范围只读账号（compatRole=admin）不再越权露出。

const realFetch = globalThis.fetch
const mounted: Mounted[] = []
const mount: typeof mountRaw = async (ui) => {
  const m = await mountRaw(ui)
  mounted.push(m)
  return m
}

let me: unknown = null

function jsonRes(body: unknown) {
  return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
}

beforeEach(() => {
  localStorage.clear()
  localStorage.setItem('kubea-token', 'not-a-real-token')
  localStorage.setItem('kubea-cluster', 'c1')
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    if (url.pathname === '/api/auth/me') return jsonRes(me)
    if (url.pathname === '/api/k8s/clusters') return jsonRes({ msg: 'ok', data: ['c1'] })
    if (url.pathname === '/api/k8s/configmap/detail') {
      return jsonRes({ msg: 'ok', data: { metadata: { name: 'app-cm', namespace: 'ns-b', labels: {}, annotations: {} }, data: { k: 'v' } } })
    }
    if (url.pathname === '/api/k8s/secret/detail') {
      return jsonRes({ msg: 'ok', data: { name: 'app-sec', namespace: 'ns-b', type: 'Opaque', keys: ['TOKEN'], labels: {}, annotations: {} } })
    }
    if (url.pathname === '/api/k8s/crds/detail') {
      return jsonRes({
        msg: 'ok',
        data: { name: 'widgets.example.io', group: 'example.io', kind: 'Widget', versions: [], scope: 'Namespaced', categories: [] },
      })
    }
    if (url.pathname === '/api/k8s/crds/item/detail') {
      return jsonRes({
        msg: 'ok',
        data: {
          name: 'my-cr',
          namespace: url.searchParams.get('namespace') ?? '',
          kind: 'Widget',
          api_version: 'example.io/v1',
          generation: 1,
          labels: {},
          annotations: {},
          conditions: [],
          raw_yaml: 'kind: Widget\n',
          clean_yaml: 'kind: Widget\n',
          crd: { name: 'widgets.example.io', group: 'example.io', kind: 'Widget', categories: [] },
        },
      })
    }
    if (url.pathname === '/api/k8s/notifiers') {
      return jsonRes({ msg: 'ok', data: { items: [{ id: 'n1', type: 'wechat', url: 'https://example.invalid/hook', source: 'custom', enabled: true }] } })
    }
    if (url.pathname === '/api/k8s/coroot/settings') {
      return jsonRes({ msg: 'ok', data: { secretNamespace: 'default', secretName: 'kubea-apm-datasources', persistedInSecret: false, effectiveSource: 'none', overrides: [] } })
    }
    if (url.pathname === '/api/k8s/dump/records') {
      return jsonRes({
        msg: 'ok',
        data: [{ id: 'd1', status: 'completed', namespace: 'ns-b', pod_name: 'pod-1', object_name: 'ns-b/d1.hprof', file_name: 'd1.hprof', created_at: '2026-01-01T00:00:00Z' }],
      })
    }
    if (url.pathname === '/api/k8s/dump/config') {
      return jsonRes({ msg: 'ok', data: { is_configured: true, presigned_download_enabled: true } })
    }
    if (url.pathname === '/api/agent/schedules') {
      return jsonRes({
        msg: 'ok',
        data: { items: [{ id: 's1', name: 'daily', enabled: true, cron_expr: '0 9 * * *', timezone: 'Asia/Shanghai', prompt: 'check', builtin: false, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' }] },
      })
    }
    return jsonRes({ msg: 'ok', data: { items: [], total: 0 } })
  }) as typeof fetch
})

afterEach(() => {
  for (const m of mounted.splice(0)) act(() => m.root.unmount())
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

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

const btns = () => qa('button') as HTMLButtonElement[]
const hasBtn = (text: string) => btns().some((b) => b.textContent?.trim() === text)

// 1) ConfigDetail：只有 ns-a 的 configmap.write，看路由参数 ns-b；以及 Secret 仅有 secret.write 无 secret.value.read
test('应改-2 ConfigDetail：只有 ns-a 写权限时，ns-b 的 ConfigMap 隐藏删除/编辑/保存 YAML', async () => {
  me = {
    user: { id: 'u1', username: 'dev', display_name: 'dev', status: 'active' },
    is_super_admin: false,
    breakglass: false,
    platform_permissions: [],
    roles: [],
    cluster_grants: {
      c1: {
        cluster_permissions: [],
        all_namespaces: false,
        all_namespace_permissions: [],
        namespace_permissions: { 'ns-a': ['configmap.write'], 'ns-b': ['configmap.read'] },
      },
    },
  }
  await mount(withProviders(<ConfigDetailPage />, '/config/configmap/ns-b/app-cm', '/config/:kind/:namespace/:name'))
  await flush(160)
  assert.equal(hasBtn('删除'), false, '跨命名空间不得显示删除')
  assert.equal(hasBtn('编辑键值'), false, '跨命名空间不得显示编辑键值')
  const yamlTab = (qa('[role="tab"]') as HTMLElement[]).find((t) => t.textContent?.trim() === 'YAML')
  await click(yamlTab!)
  await flush(80)
  assert.equal(hasBtn('保存 YAML'), false, '跨命名空间不得显示保存 YAML')
})

test('应改-2 ConfigDetail Secret：仅有 secret.write 无 secret.value.read 时隐藏查看明文与编辑键值、仅留删除', async () => {
  me = {
    user: { id: 'u1', username: 'dev', display_name: 'dev', status: 'active' },
    is_super_admin: false,
    breakglass: false,
    platform_permissions: [],
    roles: [],
    cluster_grants: {
      c1: {
        cluster_permissions: [],
        all_namespaces: false,
        all_namespace_permissions: [],
        namespace_permissions: { 'ns-b': ['secret.read', 'secret.write'] },
      },
    },
  }
  await mount(withProviders(<ConfigDetailPage />, '/config/secret/ns-b/app-sec', '/config/:kind/:namespace/:name'))
  await flush(160)
  assert.equal(hasBtn('删除'), true, '有 secret.write 可删除')
  assert.equal(hasBtn('编辑键值'), false, '缺 secret.value.read 时不得显示编辑键值')
  assert.equal(qa('button[aria-label="查看明文（操作将被审计）"]').length, 0, '缺 secret.value.read 时不得显示查看明文按钮')
})

// 2) CustomResourceDetail：只有 ns-a 的 apply.yaml，看 ns-b CR 与 Cluster 级 CR
test('应改-2 CustomResourceDetail：只有 ns-a 的 apply.yaml 看 ns-b CR 与 Cluster 级 CR 均为只读', async () => {
  me = {
    user: { id: 'u1', username: 'dev', display_name: 'dev', status: 'active' },
    is_super_admin: false,
    breakglass: false,
    platform_permissions: [],
    roles: [],
    cluster_grants: {
      c1: { cluster_permissions: ['cluster.crd.read'], all_namespaces: false, all_namespace_permissions: [], namespace_permissions: { 'ns-a': ['apply.yaml'] } },
    },
  }
  await mount(withProviders(<CustomResourceDetail />, '/crds/widgets.example.io/ns-b/my-cr', '/crds/:crd/:nsScope/:name'))
  await flush(150)
  assert.equal(hasBtn('删除实例'), false, 'ns-b CR 不得删除')
  assert.equal(hasBtn('编辑元数据'), false, 'ns-b CR 不得编辑元数据')
  assert.ok((qa('[role="tab"]') as HTMLElement[]).some((t) => t.textContent?.trim() === 'YAML 查看'), 'ns-b CR 应为 YAML 查看')

  cleanupDom()
  await mount(withProviders(<CustomResourceDetail />, '/crds/widgets.example.io/_cluster/my-cr', '/crds/:crd/:nsScope/:name'))
  await flush(150)
  assert.equal(hasBtn('删除实例'), false, 'Cluster 级 CR 需要 cluster.crd.write')
  assert.ok((qa('[role="tab"]') as HTMLElement[]).some((t) => t.textContent?.trim() === 'YAML 查看'), 'Cluster 级 CR 应为 YAML 查看')
})

// 3) 应改-3 批量范围只读账号（持有其它模块写权限 host.write，isReadonly() 为 false，但对当前模块无写权）
const OTHER_WRITER = {
  user: { id: 'u1', username: 'other', display_name: 'other', status: 'active' },
  is_super_admin: false,
  breakglass: false,
  platform_permissions: ['host.write', 'platform.notifier.read'],
  roles: [],
  cluster_grants: { c1: { cluster_permissions: ['velero.read', 'oom.read', 'alert.read'], all_namespaces: true, all_namespace_permissions: ['oom.read'], namespace_permissions: {} } },
}

test('应改-3 BackupTabs：无 velero.write 时隐藏恢复记录操作列与写空态引导', async () => {
  me = OTHER_WRITER
  await mount(withProviders(<RestoresTab state={{ data: [{ name: 'r1', backup_name: 'b1', phase: 'Completed', warnings: 0, errors: 0, created_at: '2026-01-01T00:00:00Z' } as never], loading: false, error: null }} cluster="c1" flash={() => {}} refresh={() => {}} />))
  await flush(60)
  assert.equal(qa('thead th').some((th) => th.textContent?.trim() === '操作'), false, '恢复记录表隐藏操作列')
  cleanupDom()
  await mount(withProviders(<SchedulesTab state={{ data: [], loading: false, error: null }} cluster="c1" flash={() => {}} refresh={() => {}} onBackupNow={() => {}} />))
  await flush(60)
  assert.doesNotMatch(document.body.textContent ?? '', /新建策略/)
  cleanupDom()
  await mount(withProviders(<BackupsTab state={{ data: [], loading: false, error: null }} cluster="c1" flash={() => {}} refresh={() => {}} onDetail={() => {}} onRestore={() => {}} />))
  await flush(60)
  assert.doesNotMatch(document.body.textContent ?? '', /手动备份/)
})

test('应改-3 Diagnosis：无 oom.manage/oom.download 时默认落到 Dump 记录且不显示下载入口', async () => {
  me = OTHER_WRITER
  localStorage.setItem('kubea-namespace', 'ns-b')
  await mount(withProviders(<Diagnosis />))
  await flush(160)
  const tabs = qa('[role="tab"]').map((t) => t.textContent ?? '')
  assert.equal(tabs.some((t) => t.includes('Dump 触发')), false, '无 oom.manage 不显示 Dump 触发页签')
  assert.equal(hasBtn('下载'), false, '无 oom.download 不显示下载链接')
  assert.equal(hasBtn('清理过期文件'), false, '无 oom.manage 不显示清理按钮')
})

test('应改-3 Settings：无 platform.notifier.write 时隐藏添加/删除且隐藏空态提示', async () => {
  me = OTHER_WRITER
  await mount(withProviders(<Settings />))
  await flush(150)
  assert.equal(hasBtn('添加地址'), false)
  assert.equal(hasBtn('删除'), false)
})

test('应改-3 SilencesPanel：无 alert.write 时隐藏操作列', async () => {
  me = OTHER_WRITER
  await mount(
    withProviders(
      <SilencesPanel
        items={[{ id: 'sil-1', status: 'active', starts_at: '2026-01-01T00:00:00Z', ends_at: '2026-01-02T00:00:00Z', matchers: [{ name: 'alertname', value: 'HighCPU', isRegex: false }], comment: 'test', created_by: 'admin' } as never]}
        loading={false}
        hasLoadedOnce
        error={null}
        retryingInSec={0}
        retryAttempt={0}
        onRetry={() => {}}
        statusFilter="all"
        onStatusFilterChange={() => {}}
        searchQuery=""
        onSearchChange={() => {}}
        onEditSilence={() => {}}
        onReopenSilence={() => {}}
        onDeleteSilence={() => {}}
        deletingId={null}
        onJumpToMatchedAlert={() => {}}
      />,
    ),
  )
  await flush(80)
  assert.equal(qa('thead th').some((th) => th.textContent?.trim() === '操作'), false, '无 alert.write 不渲染静默操作列')
})

test('应改-3 SchedulesWorkbench：无 agent.schedule.write 时处于只读态（不显示新建任务）', async () => {
  me = OTHER_WRITER
  await mount(withProviders(<SchedulesWorkbench providers={[]} onOpenSession={() => {}} />))
  await flush(160)
  assert.equal(hasBtn('新建任务'), false)
  assert.equal(hasBtn('新建巡检'), false)
})
