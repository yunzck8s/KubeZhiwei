import test from 'node:test'
import assert from 'node:assert/strict'
import {
  allNamespacesAllowed,
  allowedClusters,
  allowedNamespaces,
  canAccess,
  compatRole,
  hasAnyClusterPerm,
  hasAnyNamespacePerm,
  hasClusterPerm,
  hasNamespacePerm,
  hasPlatformPerm,
  hasWriteAccess,
  isClusterScopedOrSuper,
  isReadOnlyPermission,
  isSuperAdmin,
  matchPermission,
  summarizeRoleGrants,
} from '../src/lib/rbac.ts'
import type { AuthMeResponse } from '../src/lib/rbac.ts'
import { withAuthTicket } from '../src/api/auth.ts'

function makePrincipal(overrides: Partial<AuthMeResponse> = {}): AuthMeResponse {
  return {
    user: {
      id: 'u-1',
      username: 'alice',
      display_name: 'Alice',
      status: 'active',
    },
    is_super_admin: false,
    platform_permissions: [],
    cluster_grants: {},
    roles: [],
    breakglass: false,
    ...overrides,
  }
}

test('null or undefined principal fails closed across all evaluators', () => {
  for (const principal of [null, undefined]) {
    assert.equal(isSuperAdmin(principal), false)
    assert.equal(hasPlatformPerm(principal, 'iam:user:read'), false)
    assert.equal(hasClusterPerm(principal, 'prod-1', 'k8s:node:read'), false)
    assert.equal(hasAnyClusterPerm(principal, 'k8s:node:read'), false)
    assert.equal(hasNamespacePerm(principal, 'prod-1', 'default', 'k8s:pod:read'), false)
    assert.equal(hasAnyNamespacePerm(principal, 'prod-1', 'k8s:pod:read'), false)
    assert.equal(allNamespacesAllowed(principal, 'prod-1'), false)
    assert.deepEqual(allowedClusters(principal), [])
    assert.deepEqual(allowedNamespaces(principal, 'prod-1'), [])
    assert.equal(isClusterScopedOrSuper(principal, 'prod-1'), false)
    assert.equal(hasWriteAccess(principal), false)
    assert.equal(compatRole(principal), 'readonly')
    assert.equal(canAccess(principal, 'k8s:pod:read'), false)
  }
})

test('super admin and breakglass principals bypass all scope checks', () => {
  for (const flag of [{ is_super_admin: true }, { breakglass: true }]) {
    const me = makePrincipal(flag)
    assert.equal(isSuperAdmin(me), true)
    assert.equal(hasPlatformPerm(me, 'iam:user:manage'), true)
    assert.equal(hasClusterPerm(me, 'any-cluster', 'k8s:node:drain'), true)
    assert.equal(hasClusterPerm(me, '', 'k8s:node:read'), true)
    assert.equal(hasNamespacePerm(me, 'any-cluster', 'kube-system', 'k8s:secret:write'), true)
    assert.equal(hasNamespacePerm(me, 'any-cluster', '', 'k8s:pod:delete'), true)
    assert.equal(allNamespacesAllowed(me, 'any-cluster'), true)
    assert.deepEqual(allowedClusters(me), ['*'])
    assert.equal(isClusterScopedOrSuper(me), true)
    assert.equal(hasWriteAccess(me), true)
    assert.equal(compatRole(me), 'admin')
    assert.equal(canAccess(me, ['k8s:pod:write'], { cluster: 'c1', namespace: 'ns1' }), true)
  }
})

test('matchPermission handles exact, wildcard *, prefix:*, and prefix.* cleanly', () => {
  assert.equal(matchPermission('k8s:pod:read', 'k8s:pod:read'), true)
  assert.equal(matchPermission('k8s:pod:read', 'k8s:pod:write'), false)
  assert.equal(matchPermission('*', 'iam:user:manage'), true)
  assert.equal(matchPermission('iam:*', 'iam:user:manage'), true)
  assert.equal(matchPermission('iam:*', 'iam2:user:manage'), false)
  assert.equal(matchPermission('k8s.*', 'k8s.pod.read'), true)
  assert.equal(matchPermission('', 'k8s:pod:read'), false)
  assert.equal(matchPermission('*', ''), false)
})

test('platform permissions stay isolated from cluster and namespace checks', () => {
  const me = makePrincipal({
    platform_permissions: ['iam:user:read', 'audit:platform:read', 'iam:*'],
  })
  assert.equal(hasPlatformPerm(me, 'iam:user:read'), true)
  assert.equal(hasPlatformPerm(me, 'iam:role:manage'), true)
  assert.equal(hasPlatformPerm(me, 'hosts:ssh:exec'), false)
  assert.equal(hasClusterPerm(me, 'prod-1', 'iam:user:read'), false)
  assert.equal(hasNamespacePerm(me, 'prod-1', 'default', 'iam:user:read'), false)
  assert.equal(isClusterScopedOrSuper(me), false)
})

test('cluster grants enforce strict cluster boundaries and wildcard cluster * support', () => {
  const me = makePrincipal({
    cluster_grants: {
      'prod-a': {
        cluster_permissions: ['k8s:node:read', 'k8s:pv:read'],
        all_namespaces: false,
        all_namespace_permissions: [],
        namespace_permissions: {},
      },
      'empty-c': {
        cluster_permissions: [],
        all_namespaces: false,
        all_namespace_permissions: [],
        namespace_permissions: { nsEmpty: [] },
      },
    },
  })

  assert.equal(hasClusterPerm(me, 'prod-a', 'k8s:node:read'), true)
  assert.equal(hasClusterPerm(me, 'prod-b', 'k8s:node:read'), false)
  // Empty cluster string must NOT match localized prod-a grant
  assert.equal(hasClusterPerm(me, '', 'k8s:node:read'), false)
  assert.equal(hasAnyClusterPerm(me, 'k8s:node:read'), true)
  assert.equal(hasAnyClusterPerm(me, 'k8s:node:cordon'), false)
  assert.deepEqual(allowedClusters(me), ['prod-a'])
  assert.equal(isClusterScopedOrSuper(me, 'prod-a'), true)
  assert.equal(isClusterScopedOrSuper(me, 'prod-b'), false)

  const withWildcard = makePrincipal({
    cluster_grants: {
      '*': {
        cluster_permissions: ['k8s:node:read'],
        all_namespaces: true,
        all_namespace_permissions: ['k8s:pod:read'],
        namespace_permissions: {},
      },
    },
  })
  assert.equal(hasClusterPerm(withWildcard, 'any-cluster', 'k8s:node:read'), true)
  assert.equal(hasNamespacePerm(withWildcard, 'any-cluster', 'kube-system', 'k8s:pod:read'), true)
  assert.deepEqual(allowedClusters(withWildcard), ['*'])
})

test('namespace permissions handle all_namespaces union, single-namespace isolation, and empty namespace view', () => {
  const me = makePrincipal({
    cluster_grants: {
      'cluster-1': {
        cluster_permissions: [],
        all_namespaces: false,
        all_namespace_permissions: [],
        namespace_permissions: {
          'ns-b': ['k8s:pod:read', 'k8s:deployment:write'],
          'ns-a': ['k8s:pod:read'],
          'ns-empty': [],
        },
      },
      'cluster-2': {
        cluster_permissions: [],
        all_namespaces: true,
        all_namespace_permissions: ['k8s:pod:read', 'k8s:pod:logs'],
        namespace_permissions: {
          'ns-dev': ['k8s:deployment:write'],
        },
      },
    },
  })

  assert.equal(allNamespacesAllowed(me, 'cluster-1'), false)
  assert.equal(allNamespacesAllowed(me, 'cluster-2'), true)
  assert.deepEqual(allowedNamespaces(me, 'cluster-1'), ['ns-a', 'ns-b'])
  assert.deepEqual(allowedClusters(me), ['cluster-1', 'cluster-2'])

  // Specific namespace isolation on cluster-1
  assert.equal(hasNamespacePerm(me, 'cluster-1', 'ns-a', 'k8s:pod:read'), true)
  assert.equal(hasNamespacePerm(me, 'cluster-1', 'ns-a', 'k8s:deployment:write'), false)
  assert.equal(hasNamespacePerm(me, 'cluster-1', 'ns-b', 'k8s:deployment:write'), true)
  // Empty namespace ("all namespaces") requires all_namespaces=true
  assert.equal(hasNamespacePerm(me, 'cluster-1', '', 'k8s:pod:read'), false)
  assert.equal(hasAnyNamespacePerm(me, 'cluster-1', 'k8s:deployment:write'), true)
  assert.equal(hasAnyNamespacePerm(me, 'cluster-1', 'k8s:secret:read'), false)

  // Combined all_namespaces + explicit namespace extra permissions on cluster-2
  assert.equal(hasNamespacePerm(me, 'cluster-2', 'default', 'k8s:pod:read'), true)
  assert.equal(hasNamespacePerm(me, 'cluster-2', '', 'k8s:pod:read'), true)
  assert.equal(hasNamespacePerm(me, 'cluster-2', 'default', 'k8s:deployment:write'), false)
  assert.equal(hasNamespacePerm(me, 'cluster-2', 'ns-dev', 'k8s:deployment:write'), true)
  assert.equal(isClusterScopedOrSuper(me, 'cluster-1'), false)
  assert.equal(isClusterScopedOrSuper(me, 'cluster-2'), true)
})

test('compatRole and hasWriteAccess distinguish readonly viewers from write-capable users', () => {
  assert.equal(isReadOnlyPermission('k8s:pod:read'), true)
  assert.equal(isReadOnlyPermission('k8s:pod:logs'), true)
  assert.equal(isReadOnlyPermission('audit:platform:list'), true)
  assert.equal(isReadOnlyPermission('k8s:pod:exec'), false)
  assert.equal(isReadOnlyPermission('k8s:secret:read_plain'), false)
  assert.equal(isReadOnlyPermission('*'), false)

  // Dot-notation 56-catalog permissions aligned with store/principal.go isWritePerm
  for (const ro of [
    'iam.read',
    'host.read',
    'agent.schedule.read',
    'platform.notifier.read',
    'platform.audit.read',
    'cluster.read',
    'cluster.node.read',
    'cluster.storage.read',
    'cluster.crd.read',
    'monitor.sla.read',
    'monitor.observability.read',
    'alert.read',
    'workload.read',
    'pod.read',
    'pod.log.read',
    'service.read',
    'configmap.read',
    'secret.read',
    'pvc.read',
    'event.read',
    'log.read',
    'oom.read',
    'helm.read',
    'velero.read',
    'agent.chat',
    'host.exec.readonly',
    'custom.metrics.view',
    'custom.audit.list',
    'custom.logs.query',
  ]) {
    assert.equal(isReadOnlyPermission(ro), true, `expected ${ro} to be readonly`)
  }

  for (const nonRo of [
    'secret.value.read',
    'host.sftp.read',
    'oom.download',
    'pod.exec',
    'host.ssh.exec',
    'agent.shell.exec',
    'host.exec.operate',
    'apply.yaml',
    'alert.remediate.approve',
    'iam.write',
    'workload.write',
    'cluster.namespace.write',
    'agent.settings.manage',
    'oom.manage',
    'k8s.*',
  ]) {
    assert.equal(isReadOnlyPermission(nonRo), false, `expected ${nonRo} NOT to be readonly`)
  }

  const viewer = makePrincipal({
    platform_permissions: ['platform.audit.read', 'iam.read'],
    cluster_grants: {
      c1: {
        cluster_permissions: ['cluster.node.read', 'cluster.read'],
        all_namespaces: true,
        all_namespace_permissions: ['workload.read', 'pod.read', 'pod.log.read', 'secret.read'],
        namespace_permissions: {},
      },
    },
  })
  assert.equal(hasWriteAccess(viewer), false)
  assert.equal(compatRole(viewer), 'readonly')

  // Sensitive non-readonly permissions (secret.value.read, host.sftp.read, agent.chat, etc.) elevate compatRole to admin
  const secretReader = makePrincipal({
    cluster_grants: {
      c1: {
        cluster_permissions: [],
        all_namespaces: false,
        all_namespace_permissions: [],
        namespace_permissions: { prod: ['secret.read', 'secret.value.read'] },
      },
    },
  })
  assert.equal(hasWriteAccess(secretReader, 'c1', 'prod'), true)
  assert.equal(compatRole(secretReader), 'admin')

  const sftpReader = makePrincipal({ platform_permissions: ['host.read', 'host.sftp.read'] })
  assert.equal(hasWriteAccess(sftpReader), true)
  assert.equal(compatRole(sftpReader), 'admin')

  // Viewer roles holding multi-scope agent.chat or host.exec.readonly MUST remain readonly (compatRole === 'readonly')
  const clusterViewer = makePrincipal({
    cluster_grants: {
      c1: {
        cluster_permissions: ['agent.chat', 'cluster.read', 'cluster.node.read'],
        all_namespaces: true,
        all_namespace_permissions: ['pod.read', 'workload.read'],
        namespace_permissions: {},
      },
    },
  })
  assert.equal(hasWriteAccess(clusterViewer, 'c1'), false)
  assert.equal(hasWriteAccess(clusterViewer), false)
  assert.equal(compatRole(clusterViewer), 'readonly')
  assert.equal(canAccess(clusterViewer, 'agent.chat', { cluster: 'c1' }), true)

  const namespaceViewer = makePrincipal({
    cluster_grants: {
      c1: {
        cluster_permissions: [],
        all_namespaces: false,
        all_namespace_permissions: [],
        namespace_permissions: { prod: ['agent.chat', 'pod.read', 'workload.read'] },
      },
    },
  })
  assert.equal(hasWriteAccess(namespaceViewer, 'c1', 'prod'), false)
  assert.equal(hasWriteAccess(namespaceViewer), false)
  assert.equal(compatRole(namespaceViewer), 'readonly')
  assert.equal(canAccess(namespaceViewer, 'agent.chat', { cluster: 'c1' }), true)
  assert.equal(canAccess(namespaceViewer, 'agent.chat', { cluster: 'c1', namespace: 'prod' }), true)

  const platformViewer = makePrincipal({
    platform_permissions: ['agent.chat', 'platform.audit.read', 'host.read', 'host.exec.readonly'],
  })
  assert.equal(hasWriteAccess(platformViewer), false)
  assert.equal(compatRole(platformViewer), 'readonly')
  assert.equal(canAccess(platformViewer, 'agent.chat', { cluster: 'any-cluster' }), true)

  // host.exec.operate and agent.shell.exec MUST elevate compatRole to admin
  const hostOperator = makePrincipal({
    platform_permissions: ['agent.chat', 'host.read', 'host.exec.operate'],
  })
  assert.equal(hasWriteAccess(hostOperator), true)
  assert.equal(compatRole(hostOperator), 'admin')

  const platformShellUser = makePrincipal({
    platform_permissions: ['agent.chat', 'agent.shell.exec'],
  })
  assert.equal(hasWriteAccess(platformShellUser), true)
  assert.equal(compatRole(platformShellUser), 'admin')

  const nsOperator = makePrincipal({
    cluster_grants: {
      c1: {
        cluster_permissions: ['cluster.node.read'],
        all_namespaces: false,
        all_namespace_permissions: [],
        namespace_permissions: {
          prod: ['pod.read'],
          dev: ['pod.read', 'workload.write'],
        },
      },
    },
  })
  assert.equal(hasWriteAccess(nsOperator, 'c1', 'prod'), false)
  assert.equal(hasWriteAccess(nsOperator, 'c1', 'dev'), true)
  assert.equal(hasWriteAccess(nsOperator), true)
  assert.equal(compatRole(nsOperator), 'admin')
})

test('canAccess evaluates scopeLevel constraints and summarizeRoleGrants aggregates counts', () => {
  const me = makePrincipal({
    platform_permissions: ['hosts:ssh:read'],
    cluster_grants: {
      c1: {
        cluster_permissions: ['k8s:node:read'],
        all_namespaces: false,
        all_namespace_permissions: [],
        namespace_permissions: {
          ns1: ['k8s:pod:write'],
        },
      },
    },
    roles: [
      { role_id: 'r1', scope_type: 'platform' },
      { role_id: 'r2', scope_type: 'cluster', cluster: 'c2', all_namespaces: true },
      { role_id: 'r3', scope_type: 'namespace', cluster: 'c1', namespace: 'ns1' },
      { role_id: 'r4', scope_type: 'namespace', cluster: 'c1', namespace: 'ns2' },
    ],
  })

  assert.equal(canAccess(me, ['hosts:ssh:read'], { scopeLevel: 'platform' }), true)
  assert.equal(canAccess(me, ['k8s:node:read'], { scopeLevel: 'platform' }), false)
  assert.equal(canAccess(me, ['k8s:node:read'], { scopeLevel: 'cluster', cluster: 'c1' }), true)
  assert.equal(canAccess(me, ['k8s:node:read'], { scopeLevel: 'cluster', cluster: 'c2' }), false)
  assert.equal(canAccess(me, ['k8s:pod:write'], { scopeLevel: 'namespace', cluster: 'c1', namespace: 'ns1' }), true)
  assert.equal(canAccess(me, ['k8s:pod:write'], { scopeLevel: 'namespace', cluster: 'c1', namespace: 'ns2' }), false)
  assert.equal(canAccess(me, ['k8s:pod:write', 'k8s:pod:read'], { cluster: 'c1' }), true)
  assert.equal(canAccess(me, []), true)

  assert.deepEqual(summarizeRoleGrants(me.roles), {
    platformCount: 1,
    clusterNames: ['c1', 'c2'],
    namespaceCount: 2,
  })
})

function createStorageMock(initial: Record<string, string> = {}): Storage {
  const map = new Map(Object.entries(initial))
  return {
    get length() {
      return map.size
    },
    clear() {
      map.clear()
    },
    getItem(k: string) {
      return map.get(k) ?? null
    },
    key(idx: number) {
      return Array.from(map.keys())[idx] ?? null
    },
    removeItem(k: string) {
      map.delete(k)
    },
    setItem(k: string, v: string) {
      map.set(k, v)
    },
  }
}

test('withAuthTicket exchanges bearer token for single-use ?ticket= and enforces 403', async () => {
  const origStorage = globalThis.localStorage
  const origFetch = globalThis.fetch
  const calls: Array<{ url: string; path?: string; auth?: string }> = []
  try {
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      value: createStorageMock({}),
    })
    const noTokenUrl = await withAuthTicket('/api/oom/dump/d-1/download')
    assert.equal(noTokenUrl, '/api/oom/dump/d-1/download')

    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      value: createStorageMock({ 'kubea-token': 'sess-tok-1' }),
    })

    const mockSuccessFetch: typeof fetch = async (input, init) => {
      const headers = new Headers(init?.headers)
      const body = typeof init?.body === 'string' ? (JSON.parse(init.body) as { path?: string }) : {}
      calls.push({ url: String(input), path: body.path, auth: headers.get('Authorization') ?? undefined })
      return new Response(JSON.stringify({ code: 0, data: { ticket: 'tkt+abc/1' } }), { status: 200 })
    }
    globalThis.fetch = mockSuccessFetch

    const wsWithQuery = await withAuthTicket('ws://localhost/ws/log?pod_name=api-1&cluster=prod')
    assert.equal(wsWithQuery, 'ws://localhost/ws/log?pod_name=api-1&cluster=prod&ticket=tkt%2Babc%2F1')
    const dlNoQuery = await withAuthTicket('/api/oom/dump/d-1/download')
    assert.equal(dlNoQuery, '/api/oom/dump/d-1/download?ticket=tkt%2Babc%2F1')
    assert.deepEqual(calls, [
      { url: '/api/auth/ticket', path: '/ws/log', auth: 'Bearer sess-tok-1' },
      { url: '/api/auth/ticket', path: '/api/oom/dump/d-1/download', auth: 'Bearer sess-tok-1' },
    ])

    globalThis.fetch = async () => new Response(JSON.stringify({ msg: 'missing pod.exec' }), { status: 403 })
    await assert.rejects(
      () => withAuthTicket('ws://localhost/ws?pod_name=p1'),
      /权限不足 \(403\)：missing pod\.exec/,
    )

    globalThis.fetch = async () => new Response('not found', { status: 404 })
    const fallbackUrl = await withAuthTicket('/api/hosts/h1/sftp/download?path=%2Fetc%2Fhosts')
    assert.equal(fallbackUrl, '/api/hosts/h1/sftp/download?path=%2Fetc%2Fhosts')
  } finally {
    Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: origStorage })
    globalThis.fetch = origFetch
  }
})

test('cluster grant with all_namespaces=false grants cluster perms without leaking namespace perms', () => {
  const me = makePrincipal({
    cluster_grants: {
      'TST-1': {
        cluster_permissions: ['cluster.read', 'cluster.node.read'],
        all_namespaces: false,
        all_namespace_permissions: [],
        namespace_permissions: {},
      },
    },
  })

  assert.equal(hasClusterPerm(me, 'TST-1', 'cluster.node.read'), true)
  assert.equal(hasNamespacePerm(me, 'TST-1', 'default', 'pod.read'), false)
  assert.equal(hasAnyNamespacePerm(me, 'TST-1', 'pod.read'), false)
  assert.equal(allNamespacesAllowed(me, 'TST-1'), false)
})
