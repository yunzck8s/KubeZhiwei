import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { cleanupDom, flush, mount, qa } from './harness.tsx'
import { AuthProvider } from '../../src/context/AuthContext.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'
import './heavy-module-stubs.ts'

// NodeDetail 经 PodTerminal 引入 xterm，node 下加载不了：先 import heavy-module-stubs 换成空壳，再动态 import 页面。
const { NodeDetailPage } = await import('../../src/views/NodeDetail.tsx')

// R4-WL-INT（WL-N 审查 Y1）：节点详情页头部（隔离 / 排水 / 退役）与「标签与污点」页签的写入口
// 必须按 cluster.node.write 判定。只有命名空间写权限的账号（hasWriteAccess 为真）不应看到可点的写入口。

const realFetch = globalThis.fetch
beforeEach(() => localStorage.clear())
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

type Grant = { cluster_permissions: string[]; all_namespaces: boolean; all_namespace_permissions: string[]; namespace_permissions: Record<string, string[]> }
const ACCOUNTS: Record<string, Grant> = {
  // 集群级节点写权限
  nodeWrite: { cluster_permissions: ['cluster.node.read', 'cluster.node.write'], all_namespaces: true, all_namespace_permissions: [], namespace_permissions: {} },
  // 只有 prod 命名空间的 deployment.write，集群级只有读
  nsWrite: { cluster_permissions: ['cluster.node.read'], all_namespaces: false, all_namespace_permissions: [], namespace_permissions: { prod: ['deployment.write'] } },
  // 全读
  readOnly: { cluster_permissions: ['cluster.node.read', 'deployment.read'], all_namespaces: true, all_namespace_permissions: [], namespace_permissions: {} },
}

const NODE = {
  metadata: { name: 'n1', labels: { env: 'prod' } },
  spec: { taints: [] },
  status: { conditions: [], addresses: [{ type: 'InternalIP', address: '10.0.0.1' }], capacity: {}, allocatable: {}, nodeInfo: {} },
}

function installFetch(grant: Grant) {
  const me = {
    user: { id: 'u1', username: 'dev', display_name: 'dev', status: 'active' },
    is_super_admin: false,
    breakglass: false,
    platform_permissions: [],
    roles: [],
    cluster_grants: { c1: grant },
  }
  const env = (data: unknown) => new Response(JSON.stringify({ msg: 'ok', data }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    if (url.pathname === '/api/auth/me') return new Response(JSON.stringify(me), { status: 200, headers: { 'Content-Type': 'application/json' } })
    if (url.pathname === '/api/k8s/clusters') return env(['c1'])
    if (url.pathname === '/api/k8s/node/detail') return env(NODE)
    if (url.pathname === '/api/k8s/node/metrics') return env([])
    return env({ items: [], total: 0 })
  }) as typeof fetch
}

async function mountNode(account: string, tab: string) {
  installFetch(ACCOUNTS[account])
  localStorage.setItem('kubea-token', 'not-a-real-token')
  localStorage.setItem('kubea-cluster', 'c1')
  await mount(
    <AuthProvider>
      <AppProvider>
        <MemoryRouter initialEntries={[`/nodes/n1${tab ? `?tab=${tab}` : ''}`]}>
          <Routes>
            <Route path="/nodes/:name" element={<NodeDetailPage />} />
          </Routes>
        </MemoryRouter>
      </AppProvider>
    </AuthProvider>,
  )
  await flush(120)
}

const btns = () => qa('button') as HTMLButtonElement[]
const btn = (text: string) => btns().find((b) => b.textContent?.trim() === text)
const inputs = () => qa('input') as HTMLInputElement[]

for (const [account, writable] of [['nodeWrite', true], ['nsWrite', false], ['readOnly', false]] as const) {
  test(`Y1 节点详情头部写入口按 cluster.node.write（${account}）`, async () => {
    await mountNode(account, '')
    assert.ok(btn('监控大盘 ↗'), '监控大盘始终可见')
    for (const t of ['排水 Drain', '节点退役']) assert.equal(Boolean(btn(t)), writable, t)
    assert.equal(Boolean(btn('隔离 Cordon')), writable, '隔离 Cordon')
  })

  test(`Y1 节点详情「标签与污点」页签写入口按 cluster.node.write（${account}）`, async () => {
    await mountNode(account, 'labels')
    assert.ok(qa('input').length > 0, '标签 / 污点输入框已渲染')
    for (const t of ['保存标签', '保存污点']) assert.equal(Boolean(btn(t)), writable, t)
    // 可写时输入框可用；不可写时全部禁用
    assert.equal(inputs().every((i) => i.disabled), !writable, '输入框禁用状态')
  })
}
