import test from 'node:test'
import assert from 'node:assert/strict'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { act, cleanupDom, click, flush, mount, q, qa } from './harness.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'
import { AuthProvider } from '../../src/context/AuthContext.tsx'
import { DynamicIslandStatus } from '../../src/components/layout/DynamicIslandStatus.tsx'
import { observeOperation, startOperation, trackDrain } from '../../src/stores/localOperations.ts'

function Path() {
  const { pathname, search } = useLocation()
  return <output>{pathname}{search}</output>
}

test('动态岛仅展示当前用户与集群的操作，跨路由保留，进入终态后移除', async () => {
  const fetchBefore = globalThis.fetch
  localStorage.setItem('kubea-token', 'test-only')
  localStorage.setItem('kubea-cluster', 'c1')
  globalThis.fetch = async (input) => {
    const path = String(input)
    const data = path.includes('/auth/me')
      ? { user: { id: 'alice', username: 'alice' }, is_super_admin: true, cluster_grants: {}, roles: [] }
      : path.includes('/clusters') ? ['c1'] : { items: [], total: 0 }
    return Response.json({ msg: 'ok', data })
  }
  try {
    await mount(
      <MemoryRouter>
        <AuthProvider><AppProvider><DynamicIslandStatus /><Path /></AppProvider></AuthProvider>
      </MemoryRouter>,
    )
    await flush(50)
    const scope = { owner: 'alice', cluster: 'c1', namespace: 'default' }
    const drain = Promise.withResolvers<void>()
    await act(async () => {
      startOperation({ ...scope, kind: 'helm', id: 'h', target: 'app', to: '/market/app?task=h' })
      startOperation({ ...scope, kind: 'dump', id: 'd', target: 'pod', to: '/diagnosis?dump=d' })
      startOperation({ ...scope, owner: 'bob', kind: 'dump', id: 'other', target: 'hidden', to: '/' })
      startOperation({ ...scope, cluster: 'k7', kind: 'helm', id: 'k7', target: 'hidden', to: '/' })
      trackDrain('alice', 'c1', 'node1', drain.promise)
      observeOperation('helm', 'h', 'running', 42)
    })
    const button = q('.cds-dynamic-island-btn')
    assert.match(button!.textContent!, /3/)
    await click(button)
    const rows = qa('.cds-dynamic-island-row')
    assert.equal(rows.length, 3)
    assert.match(rows[0].textContent!, /42%/)
    assert.match(rows[1].textContent!, /OOM Dump/)
    await click(rows[2])
    assert.equal(q('output')?.textContent, '/nodes/node1')
    assert.match(button!.textContent!, /3/)
    await act(async () => {
      drain.reject(new Error('request failed'))
      observeOperation('helm', 'h', 'succeeded')
      observeOperation('dump', 'd', 'failed')
    })
    assert.equal(button!.getAttribute('data-active'), 'false')
  } finally {
    cleanupDom()
    localStorage.clear()
    globalThis.fetch = fetchBefore
  }
})
