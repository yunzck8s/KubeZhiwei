import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, flush, mount, qa } from './harness.tsx'
import { AuthProvider } from '../../src/context/AuthContext.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'
import './heavy-module-stubs.ts'

// R4-WL-INT（WL-N 审查 Y4）：工作负载详情 YAML 页签的编辑器要被 <ReadonlyDisabled> 包住，
// 作用域只读账号（当前集群只有读权限，非 readonly 角色）才输不进去。
// 真 YamlEditor 依赖 monaco，node 下加载不了：把它换成只复刻只读判定的替身（yaml-editor-stub.tsx）。
const { YamlTab } = await import('../../src/views/workload-detail/RuntimeDiagTabs.tsx')

const realFetch = globalThis.fetch
beforeEach(() => localStorage.clear())
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

function installFetch(perm: string) {
  const me = {
    user: { id: 'u1', username: 'dev', display_name: 'dev', status: 'active' },
    is_super_admin: false,
    breakglass: false,
    platform_permissions: [],
    roles: [],
    cluster_grants: {
      c1: { cluster_permissions: [perm], all_namespaces: true, all_namespace_permissions: [], namespace_permissions: {} },
      other: { cluster_permissions: ['deployment.write'], all_namespaces: true, all_namespace_permissions: [], namespace_permissions: {} },
    },
  }
  const env = (data: unknown) => new Response(JSON.stringify({ msg: 'ok', data }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    if (url.pathname === '/api/auth/me') return new Response(JSON.stringify(me), { status: 200, headers: { 'Content-Type': 'application/json' } })
    if (url.pathname === '/api/k8s/clusters') return env(['c1', 'other'])
    return env({ items: [], total: 0 })
  }) as typeof fetch
}

for (const [perm, writable] of [['deployment.read', false], ['deployment.write', true]] as const) {
  for (const isPod of [false, true]) {
    test(`Y4 工作负载详情 YAML 页签编辑器只读跟随权限（${isPod ? 'Pod' : 'Deployment'}，c1 ${writable ? '可写' : '只读'}）`, async () => {
      installFetch(perm)
      localStorage.setItem('kubea-token', 'not-a-real-token')
      localStorage.setItem('kubea-cluster', 'c1')
      await mount(
        <AuthProvider>
          <AppProvider>
            <YamlTab draft="kind: Deployment" baseline="kind: Deployment" filename="web.yaml" setDraft={() => {}} isPod={isPod} busy={false} onReset={() => {}} onApply={() => {}} />
          </AppProvider>
        </AuthProvider>,
      )
      await flush(80)
      const ta = qa('textarea[data-testid="yaml-editor"]') as HTMLTextAreaElement[]
      assert.equal(ta.length, 1, '编辑器已渲染')
      assert.equal(ta[0].readOnly, !writable)
      const apply = (qa('button') as HTMLButtonElement[]).find((b) => b.textContent?.trim() === '应用变更')
      assert.equal(Boolean(apply), writable, '「应用变更」只对可写账号出现')
    })
  }
}
