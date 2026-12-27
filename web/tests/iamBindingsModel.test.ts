import test from 'node:test'
import assert from 'node:assert/strict'
import {
  bindingsToDraftRows,
  buildPermissionAllowedScopesMap,
  countEffectivePermissions,
  filterAssignableRoles,
  getEffectiveRowPermissions,
  isEffectiveSuperAdminUser,
  isPermissionAllowedForRoleScope,
  isSuperAdminRole,
  permissionAllowsScope,
  serializeDraftBindings,
  summarizeDraftBindings,
} from '../src/lib/iamBindingModel.ts'
import type { BindingPermissionMetaLike, BindingRoleLike, DraftBindingRow } from '../src/lib/iamBindingModel.ts'

const SAMPLE_ROLES: BindingRoleLike[] = [
  {
    id: 'role-super-admin',
    code: 'super-admin',
    name: '超级管理员',
    scope_level: 'platform',
    permissions: ['iam.read', 'iam.write', 'cluster.node.read', 'pod.read'],
  },
  {
    id: 'role-platform-admin',
    code: 'platform-admin',
    name: '平台管理员',
    scope_level: 'platform',
    permissions: ['iam.read', 'iam.write', 'host.read'],
  },
  {
    id: 'role-cluster-admin',
    code: 'cluster-admin',
    name: '集群管理员',
    scope_level: 'cluster',
    permissions: ['cluster.read', 'cluster.node.read', 'cluster.node.write', 'pod.read', 'pod.write', 'workload.write'],
  },
  {
    id: 'role-namespace-viewer',
    code: 'namespace-viewer',
    name: '命名空间只读观测员',
    scope_level: 'namespace',
    permissions: ['pod.read', 'workload.read', 'service.read'],
  },
]

test('round-trips namespace binding with all_namespaces=true and empty namespace without validation error', () => {
  const backendBindings = [
    {
      id: 'b-ns-all',
      role_id: 'role-namespace-viewer',
      scope_type: 'namespace' as const,
      cluster: 'TST-1',
      namespace: '',
      namespaces: [],
      all_namespaces: true,
    },
    {
      id: 'b-cl-all',
      role_id: 'role-cluster-admin',
      scope_type: 'cluster' as const,
      cluster: 'PROD',
      all_namespaces: true,
    },
  ]

  const draft = bindingsToDraftRows(backendBindings, 'rt')
  assert.equal(draft.length, 2)
  assert.deepEqual(draft[0], {
    localKey: 'rt_0',
    scope_type: 'namespace',
    role_id: 'role-namespace-viewer',
    cluster: 'TST-1',
    namespace: '',
    all_namespaces: true,
  })
  assert.deepEqual(draft[1], {
    localKey: 'rt_1',
    scope_type: 'cluster',
    role_id: 'role-cluster-admin',
    cluster: 'PROD',
    namespace: '',
    all_namespaces: true,
  })

  const serialized = serializeDraftBindings(draft)
  assert.equal(serialized.ok, true)
  if (!serialized.ok) return

  assert.deepEqual(serialized.bindings, [
    {
      role_id: 'role-namespace-viewer',
      scope_type: 'namespace',
      cluster: 'TST-1',
      namespace: '',
      namespaces: [],
      all_namespaces: true,
    },
    {
      role_id: 'role-cluster-admin',
      scope_type: 'cluster',
      cluster: 'PROD',
      namespace: '',
      namespaces: [],
      all_namespaces: true,
    },
  ])

  const roundTripped = bindingsToDraftRows(serialized.bindings, 'rt2')
  assert.equal(roundTripped[0].scope_type, 'namespace')
  assert.equal(roundTripped[0].all_namespaces, true)
  assert.equal(roundTripped[0].namespace, '')
  assert.equal(roundTripped[1].scope_type, 'cluster')
  assert.equal(roundTripped[1].all_namespaces, true)
})

test('serializeDraftBindings enforces single-namespace requirement only when all_namespaces=false and deduplicates cleanly', () => {
  const missingNs: DraftBindingRow[] = [
    {
      localKey: 'k1',
      scope_type: 'namespace',
      role_id: 'role-namespace-viewer',
      cluster: 'TST-1',
      namespace: '   ',
      all_namespaces: false,
    },
  ]
  const missingRes = serializeDraftBindings(missingNs)
  assert.equal(missingRes.ok, false)
  if (!missingRes.ok) {
    assert.match(missingRes.error, /目标命名空间/)
  }

  // Distinct rows: all_namespaces=true vs explicit single namespace should NOT collide
  const distinctRows: DraftBindingRow[] = [
    {
      localKey: 'k1',
      scope_type: 'namespace',
      role_id: 'role-namespace-viewer',
      cluster: 'TST-1',
      namespace: '',
      all_namespaces: true,
    },
    {
      localKey: 'k2',
      scope_type: 'namespace',
      role_id: 'role-namespace-viewer',
      cluster: 'TST-1',
      namespace: 'default',
      all_namespaces: false,
    },
  ]
  const distinctRes = serializeDraftBindings(distinctRows)
  assert.equal(distinctRes.ok, true)

  // Duplicate namespace + all_namespaces=true rows MUST be rejected
  const dupAllNs: DraftBindingRow[] = [
    {
      localKey: 'k1',
      scope_type: 'namespace',
      role_id: 'role-namespace-viewer',
      cluster: 'TST-1',
      namespace: 'ignored-when-all',
      all_namespaces: true,
    },
    {
      localKey: 'k2',
      scope_type: 'namespace',
      role_id: 'role-namespace-viewer',
      cluster: 'TST-1',
      namespace: '',
      all_namespaces: true,
    },
  ]
  const dupRes = serializeDraftBindings(dupAllNs)
  assert.equal(dupRes.ok, false)
  if (!dupRes.ok) {
    assert.match(dupRes.error, /重复/)
  }
})

test('countEffectivePermissions counts only cluster-scoped permissions when scope_type=cluster and all_namespaces=false', () => {
  const clusterOnlyRow: DraftBindingRow = {
    localKey: 'c1',
    scope_type: 'cluster',
    role_id: 'role-cluster-admin',
    cluster: 'TST-1',
    namespace: '',
    all_namespaces: false,
  }
  const clusterAllNsRow: DraftBindingRow = {
    ...clusterOnlyRow,
    localKey: 'c2',
    all_namespaces: true,
  }

  // Only cluster.read, cluster.node.read, cluster.node.write (3) should be counted when all_namespaces=false
  assert.deepEqual(getEffectiveRowPermissions(clusterOnlyRow, SAMPLE_ROLES[2]), [
    'cluster.read',
    'cluster.node.read',
    'cluster.node.write',
  ])
  assert.equal(countEffectivePermissions([clusterOnlyRow], SAMPLE_ROLES), 3)

  // With all_namespaces=true, all 6 cluster + namespace perms apply
  assert.equal(countEffectivePermissions([clusterAllNsRow], SAMPLE_ROLES), 6)

  // Custom permission metadata override is also respected
  const customPerms: BindingPermissionMetaLike[] = [
    { code: 'custom.cluster.read', scope_level: 'cluster' },
    { code: 'custom.ns.write', scope_level: 'namespace' },
  ]
  const customRoles: BindingRoleLike[] = [
    {
      id: 'custom-cluster-role',
      code: 'custom-cluster',
      name: 'Custom Cluster',
      scope_level: 'cluster',
      permissions: ['custom.cluster.read', 'custom.ns.write'],
    },
  ]
  assert.equal(
    countEffectivePermissions(
      [{ ...clusterOnlyRow, role_id: 'custom-cluster-role', all_namespaces: false }],
      customRoles,
      customPerms,
    ),
    1,
  )
  assert.equal(
    countEffectivePermissions(
      [{ ...clusterOnlyRow, role_id: 'custom-cluster-role', all_namespaces: true }],
      customRoles,
      customPerms,
    ),
    2,
  )

  const summary = summarizeDraftBindings(
    [
      clusterOnlyRow,
      {
        localKey: 'n1',
        scope_type: 'namespace',
        role_id: 'role-namespace-viewer',
        cluster: 'TST-1',
        namespace: '',
        all_namespaces: true,
      },
      {
        localKey: 'n2',
        scope_type: 'namespace',
        role_id: 'role-namespace-viewer',
        cluster: 'PROD',
        namespace: 'payments',
        all_namespaces: false,
      },
    ],
    SAMPLE_ROLES,
  )
  assert.deepEqual(summary, {
    total: 3,
    clusters: 2,
    namespaces: 1,
    allNamespacesClusters: 1,
    perms: 6, // 3 cluster perms + 3 namespace perms
  })
})

test('super-admin role filtering and privilege guard enforce actorIsSuperAdmin boundary', () => {
  assert.equal(isSuperAdminRole({ id: 'role-super-admin', code: 'anything' }), true)
  assert.equal(isSuperAdminRole({ id: 'custom-id', code: 'super-admin' }), true)
  assert.equal(isSuperAdminRole({ id: 'role-platform-admin', code: 'platform-admin' }), false)

  const forNonSuper = filterAssignableRoles(SAMPLE_ROLES, false)
  assert.equal(
    forNonSuper.some((r) => isSuperAdminRole(r)),
    false,
  )
  assert.equal(forNonSuper.length, SAMPLE_ROLES.length - 1)

  const forSuper = filterAssignableRoles(SAMPLE_ROLES, true)
  assert.equal(forSuper.length, SAMPLE_ROLES.length)
  assert.equal(
    forSuper.some((r) => isSuperAdminRole(r)),
    true,
  )

  const roleMap = new Map(SAMPLE_ROLES.map((r) => [r.id, r]))
  const escalatedDraft: DraftBindingRow[] = [
    {
      localKey: 'esc',
      scope_type: 'platform',
      role_id: 'role-super-admin',
      cluster: '',
      namespace: '',
      all_namespaces: false,
    },
  ]
  const rejected = serializeDraftBindings(escalatedDraft, {
    roleById: roleMap,
    actorIsSuperAdmin: false,
  })
  assert.equal(rejected.ok, false)

  const allowed = serializeDraftBindings(escalatedDraft, {
    roleById: roleMap,
    actorIsSuperAdmin: true,
  })
  assert.equal(allowed.ok, true)

  assert.equal(isEffectiveSuperAdminUser({ is_super_admin: true }), true)
  assert.equal(
    isEffectiveSuperAdminUser({ is_super_admin: false, roles: [{ role_id: 'role-super-admin' }] }),
    true,
  )
  assert.equal(
    isEffectiveSuperAdminUser({ is_super_admin: false, roles: [{ role_code: 'super-admin' }] }),
    true,
  )
  assert.equal(
    isEffectiveSuperAdminUser({ is_super_admin: false, roles: [{ role_id: 'role-platform-admin', role_code: 'platform-admin' }] }),
    false,
  )
})

test('multi-scope allowed_scopes (agent.chat) is preserved on platform, cluster, and namespace roles & bindings', () => {
  const catalogMeta: BindingPermissionMetaLike[] = [
    { code: 'agent.chat', scope_level: 'cluster', allowed_scopes: ['platform', 'cluster', 'namespace'] },
    { code: 'iam.read', scope_level: 'platform' },
    { code: 'cluster.node.read', scope_level: 'cluster' },
    { code: 'pod.read', scope_level: 'namespace' },
    { code: 'custom.multi.read', scope_level: 'cluster', allowed_scopes: ['platform', 'namespace'] },
  ]

  // PermissionMatrix & RolesView scope filtering helper
  assert.equal(permissionAllowsScope(catalogMeta[0], 'platform'), true)
  assert.equal(permissionAllowsScope(catalogMeta[0], 'cluster'), true)
  assert.equal(permissionAllowsScope(catalogMeta[0], 'namespace'), true)
  assert.equal(isPermissionAllowedForRoleScope(catalogMeta[0], 'platform'), true)
  assert.equal(isPermissionAllowedForRoleScope(catalogMeta[0], 'cluster'), true)
  assert.equal(isPermissionAllowedForRoleScope(catalogMeta[0], 'namespace'), true)
  assert.equal(isPermissionAllowedForRoleScope(catalogMeta[1], 'namespace'), false)
  assert.equal(isPermissionAllowedForRoleScope(catalogMeta[2], 'platform'), false)
  assert.equal(isPermissionAllowedForRoleScope(catalogMeta[3], 'cluster'), true)
  assert.equal(isPermissionAllowedForRoleScope(catalogMeta[4], 'platform'), true)
  assert.equal(isPermissionAllowedForRoleScope(catalogMeta[4], 'namespace'), true)

  const multiRoles: BindingRoleLike[] = [
    {
      id: 'r-plat-chat',
      code: 'platform-viewer',
      name: '平台只读观测员',
      scope_level: 'platform',
      permissions: ['iam.read', 'agent.chat', 'custom.multi.read'],
    },
    {
      id: 'r-ns-chat',
      code: 'namespace-viewer',
      name: '命名空间只读观测员',
      scope_level: 'namespace',
      permissions: ['pod.read', 'agent.chat'],
    },
    {
      id: 'r-cl-chat',
      code: 'cluster-viewer',
      name: '集群只读观测员',
      scope_level: 'cluster',
      permissions: ['cluster.node.read', 'agent.chat', 'pod.read'],
    },
  ]

  const allowedMap = buildPermissionAllowedScopesMap(catalogMeta)

  // Platform binding retains agent.chat + custom.multi.read (both via explicit meta and built-in fallback)
  assert.deepEqual(
    getEffectiveRowPermissions({ scope_type: 'platform', all_namespaces: false }, multiRoles[0], allowedMap),
    ['iam.read', 'agent.chat', 'custom.multi.read'],
  )
  assert.deepEqual(
    getEffectiveRowPermissions({ scope_type: 'platform', all_namespaces: false }, multiRoles[0]),
    ['iam.read', 'agent.chat', 'custom.multi.read'],
  )

  // Namespace binding retains agent.chat alongside pod.read
  assert.deepEqual(
    getEffectiveRowPermissions({ scope_type: 'namespace', all_namespaces: false }, multiRoles[1], catalogMeta),
    ['pod.read', 'agent.chat'],
  )
  assert.deepEqual(
    getEffectiveRowPermissions({ scope_type: 'namespace', all_namespaces: false }, multiRoles[1]),
    ['pod.read', 'agent.chat'],
  )

  // Cluster binding (all_namespaces=false) retains cluster.node.read + agent.chat (excludes pod.read)
  assert.deepEqual(
    getEffectiveRowPermissions({ scope_type: 'cluster', all_namespaces: false }, multiRoles[2], catalogMeta),
    ['cluster.node.read', 'agent.chat'],
  )

  // Summary counts deduplicated permissions accurately across bindings
  const draft: DraftBindingRow[] = [
    { localKey: 'p1', scope_type: 'platform', role_id: 'r-plat-chat', cluster: '', namespace: '', all_namespaces: false },
    { localKey: 'n1', scope_type: 'namespace', role_id: 'r-ns-chat', cluster: 'c1', namespace: 'prod', all_namespaces: false },
  ]
  assert.equal(countEffectivePermissions(draft, multiRoles, allowedMap), 4) // iam.read, agent.chat, custom.multi.read, pod.read
})
