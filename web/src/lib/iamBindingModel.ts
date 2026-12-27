// 纯 TypeScript IAM 角色授权绑定模型（零 React/DOM 依赖，可直接由 `node --test` 执行）。
// 负责绑定表单草稿的双向序列化、权限范围校验、去重及与后端 store/iam_catalog.go 对齐的有效权限计数。
import type { ScopeLevel } from './rbac.ts'

export interface HostScopeLike {
  all_hosts?: boolean
  host_ids?: string[]
  groups?: string[]
  tags?: string[]
  clusters?: string[]
  allow_control_plane?: boolean
}

export const HOST_EXEC_PERMS = new Set(['host.exec.readonly', 'host.exec.operate', 'host.ssh.exec'])

export function roleHasHostExecPerm(role: { permissions?: readonly string[] } | null | undefined): boolean {
  if (!role?.permissions) return false
  return role.permissions.some((p) => HOST_EXEC_PERMS.has(p.trim()))
}

export function isHostScopeEmpty(scope: HostScopeLike | null | undefined): boolean {
  if (!scope) return true
  if (scope.all_hosts || scope.allow_control_plane) return false
  return !(
    (scope.host_ids?.length ?? 0) > 0 ||
    (scope.groups?.length ?? 0) > 0 ||
    (scope.tags?.length ?? 0) > 0 ||
    (scope.clusters?.length ?? 0) > 0
  )
}

export interface DraftBindingRow {
  localKey: string
  scope_type: ScopeLevel
  role_id: string
  cluster: string
  namespace: string
  all_namespaces: boolean
  host_scope?: HostScopeLike
}

export interface BindingRoleLike {
  id: string
  code: string
  name: string
  scope_level: ScopeLevel
  permissions?: string[]
}

export interface BindingPermissionMetaLike {
  code: string
  scope_level: ScopeLevel
  allowed_scopes?: readonly ScopeLevel[]
}

export interface BindingRecordLike {
  id?: string
  role_id: string
  scope_type: ScopeLevel
  cluster?: string
  namespace?: string
  namespaces?: string[]
  all_namespaces?: boolean
  host_scope?: HostScopeLike
  host_scope_json?: HostScopeLike
}

export interface SerializedBindingInput {
  role_id: string
  scope_type: ScopeLevel
  cluster: string
  namespace: string
  namespaces: string[]
  all_namespaces: boolean
  host_scope?: HostScopeLike
}

export type SerializeBindingsResult =
  | { ok: true; bindings: SerializedBindingInput[] }
  | { ok: false; error: string }

export interface DraftBindingSummary {
  total: number
  clusters: number
  namespaces: number
  allNamespacesClusters: number
  perms: number
}

// 与后端 store/iam_catalog.go builtinPermissionCatalog 保持同构的权限作用域映射
export const BUILTIN_PERMISSION_SCOPE_LEVEL: Readonly<Record<string, ScopeLevel>> = {
  // 平台级（19）
  'iam.read': 'platform',
  'iam.write': 'platform',
  'host.read': 'platform',
  'host.write': 'platform',
  'host.ssh.exec': 'platform',
  'host.exec.readonly': 'platform',
  'host.exec.operate': 'platform',
  'host.sftp.read': 'platform',
  'host.sftp.write': 'platform',
  'agent.shell.exec': 'platform',
  'agent.settings.manage': 'platform',
  'agent.skill.manage': 'platform',
  'agent.schedule.read': 'platform',
  'agent.schedule.write': 'platform',
  'platform.notifier.read': 'platform',
  'platform.notifier.write': 'platform',
  'platform.audit.read': 'platform',
  'market.read': 'platform',
  'market.write': 'platform',

  // 集群级（16）
  'agent.chat': 'cluster',
  'cluster.read': 'cluster',
  'cluster.node.read': 'cluster',
  'cluster.node.write': 'cluster',
  'cluster.namespace.write': 'cluster',
  'cluster.storage.read': 'cluster',
  'cluster.storage.write': 'cluster',
  'cluster.crd.read': 'cluster',
  'cluster.crd.write': 'cluster',
  'monitor.sla.read': 'cluster',
  'monitor.sla.write': 'cluster',
  'monitor.observability.read': 'cluster',
  'monitor.observability.write': 'cluster',
  'alert.read': 'cluster',
  'alert.write': 'cluster',
  'alert.remediate.approve': 'cluster',

  // 命名空间级（26）
  'workload.read': 'namespace',
  'workload.write': 'namespace',
  'pod.read': 'namespace',
  'pod.write': 'namespace',
  'pod.log.read': 'namespace',
  'pod.exec': 'namespace',
  'service.read': 'namespace',
  'service.write': 'namespace',
  'configmap.read': 'namespace',
  'configmap.write': 'namespace',
  'secret.read': 'namespace',
  'secret.value.read': 'namespace',
  'secret.write': 'namespace',
  'pvc.read': 'namespace',
  'pvc.write': 'namespace',
  'event.read': 'namespace',
  'log.read': 'namespace',
  'log.view.write': 'namespace',
  'oom.read': 'namespace',
  'oom.manage': 'namespace',
  'oom.download': 'namespace',
  'helm.read': 'namespace',
  'helm.write': 'namespace',
  'velero.read': 'namespace',
  'velero.write': 'namespace',
  'apply.yaml': 'namespace',
}

// 多作用域内置权限允许分配的角色层级（与后端 store/iam_catalog.go AllowedScopes 对齐）
export const BUILTIN_PERMISSION_ALLOWED_SCOPES: Readonly<Record<string, readonly ScopeLevel[]>> = {
  'agent.chat': ['platform', 'cluster', 'namespace'],
}

export function permissionAllowsScope(
  perm: Pick<BindingPermissionMetaLike, 'scope_level' | 'allowed_scopes'>,
  targetScope: ScopeLevel,
): boolean {
  if (perm.allowed_scopes && perm.allowed_scopes.length > 0) {
    return perm.allowed_scopes.includes(targetScope)
  }
  return perm.scope_level === targetScope
}

export function isPermissionAllowedForRoleScope(
  perm: Pick<BindingPermissionMetaLike, 'scope_level' | 'allowed_scopes'>,
  roleScope: ScopeLevel | 'all',
): boolean {
  if (roleScope === 'all') return true
  if (roleScope === 'cluster') {
    return permissionAllowsScope(perm, 'cluster') || permissionAllowsScope(perm, 'namespace')
  }
  return permissionAllowsScope(perm, roleScope)
}

export type PermissionScopeInput =
  | readonly BindingPermissionMetaLike[]
  | ReadonlyMap<string, ScopeLevel | readonly ScopeLevel[]>
  | Readonly<Record<string, ScopeLevel | readonly ScopeLevel[]>>

export function buildPermissionScopeMap(permissionMeta?: PermissionScopeInput | null): Map<string, ScopeLevel> {
  const map = new Map<string, ScopeLevel>(Object.entries(BUILTIN_PERMISSION_SCOPE_LEVEL) as [string, ScopeLevel][])
  if (!permissionMeta) return map
  if (Array.isArray(permissionMeta)) {
    for (const item of permissionMeta) {
      const code = item?.code?.trim()
      if (code && item.scope_level) map.set(code, item.scope_level)
    }
    return map
  }
  if (permissionMeta instanceof Map) {
    for (const [code, scope] of permissionMeta.entries()) {
      const trimmed = code.trim()
      const level = Array.isArray(scope) ? scope[0] : scope
      if (trimmed && level) map.set(trimmed, level)
    }
    return map
  }
  for (const [code, scope] of Object.entries(permissionMeta)) {
    const trimmed = code.trim()
    const level = Array.isArray(scope) ? scope[0] : scope
    if (trimmed && level) map.set(trimmed, level)
  }
  return map
}

export function buildPermissionAllowedScopesMap(
  permissionMeta?: PermissionScopeInput | null,
): Map<string, readonly ScopeLevel[]> {
  const map = new Map<string, readonly ScopeLevel[]>()
  for (const [code, level] of Object.entries(BUILTIN_PERMISSION_SCOPE_LEVEL) as [string, ScopeLevel][]) {
    map.set(code, BUILTIN_PERMISSION_ALLOWED_SCOPES[code] ?? [level])
  }
  if (!permissionMeta) return map
  if (Array.isArray(permissionMeta)) {
    for (const item of permissionMeta) {
      const code = item?.code?.trim()
      if (!code) continue
      if (item.allowed_scopes && item.allowed_scopes.length > 0) {
        map.set(code, [...item.allowed_scopes])
      } else if (item.scope_level) {
        map.set(code, [item.scope_level])
      }
    }
    return map
  }
  const applyEntry = (rawCode: string, scope: ScopeLevel | readonly ScopeLevel[]) => {
    const code = rawCode.trim()
    if (!code || !scope) return
    if (Array.isArray(scope)) {
      if (scope.length > 0) map.set(code, [...scope])
      return
    }
    const builtinAllowed = BUILTIN_PERMISSION_ALLOWED_SCOPES[code]
    if (builtinAllowed && BUILTIN_PERMISSION_SCOPE_LEVEL[code] === scope) {
      map.set(code, builtinAllowed)
    } else {
      map.set(code, [scope as ScopeLevel])
    }
  }
  if (permissionMeta instanceof Map) {
    for (const [code, scope] of permissionMeta.entries()) applyEntry(code, scope)
    return map
  }
  for (const [code, scope] of Object.entries(permissionMeta)) applyEntry(code, scope)
  return map
}

export function isSuperAdminRole(role: Pick<BindingRoleLike, 'id' | 'code'> | null | undefined): boolean {
  if (!role) return false
  return role.id === 'role-super-admin' || role.code.trim().toLowerCase() === 'super-admin'
}

export function filterAssignableRoles<T extends Pick<BindingRoleLike, 'id' | 'code'>>(
  roles: readonly T[],
  actorIsSuperAdmin: boolean,
): T[] {
  if (actorIsSuperAdmin) return [...roles]
  return roles.filter((r) => !isSuperAdminRole(r))
}

export function isEffectiveSuperAdminUser(
  user:
    | {
        is_super_admin?: boolean
        roles?: readonly { role_id?: string; role_code?: string }[]
      }
    | null
    | undefined,
): boolean {
  if (!user) return false
  if (user.is_super_admin) return true
  return (user.roles ?? []).some(
    (r) => r.role_id === 'role-super-admin' || (r.role_code ?? '').trim().toLowerCase() === 'super-admin',
  )
}

export function bindingsToDraftRows(
  bindings: readonly BindingRecordLike[],
  keyPrefix = 'init',
): DraftBindingRow[] {
  return bindings.map((b, idx) => {
    const allNamespaces = b.scope_type === 'platform' ? false : Boolean(b.all_namespaces)
    const rawNamespace = b.namespace || b.namespaces?.join(',') || ''
    const rawHostScope = b.host_scope ?? b.host_scope_json
    const hasScope = rawHostScope && !isHostScopeEmpty(rawHostScope)
    return {
      localKey: `${keyPrefix}_${idx}`,
      scope_type: b.scope_type,
      role_id: b.role_id,
      cluster: b.scope_type === 'platform' ? '' : (b.cluster ?? ''),
      namespace: b.scope_type === 'namespace' && !allNamespaces ? rawNamespace : '',
      all_namespaces: allNamespaces,
      ...(hasScope ? { host_scope: { ...rawHostScope } } : {}),
    }
  })
}

export function serializeDraftBindings(
  draft: readonly DraftBindingRow[],
  options?: {
    roleById?: ReadonlyMap<string, BindingRoleLike>
    actorIsSuperAdmin?: boolean
  },
): SerializeBindingsResult {
  const inputs: SerializedBindingInput[] = []
  const seen = new Set<string>()
  const actorIsSuperAdmin = options?.actorIsSuperAdmin ?? true

  for (let i = 0; i < draft.length; i++) {
    const row = draft[i]
    const label = `第 ${i + 1} 条绑定`
    if (!row.role_id) {
      return { ok: false, error: `${label}尚未选择角色` }
    }
    if (!actorIsSuperAdmin) {
      const role = options?.roleById?.get(row.role_id)
      if (row.role_id === 'role-super-admin' || isSuperAdminRole(role)) {
        return { ok: false, error: `${label}无权授予超级管理员角色` }
      }
    }
    const cluster = row.scope_type === 'platform' ? '' : row.cluster.trim()
    if (row.scope_type !== 'platform' && !cluster) {
      return { ok: false, error: `${label}需指定目标集群` }
    }
    const allNamespaces = row.scope_type === 'platform' ? false : Boolean(row.all_namespaces)
    const namespace = row.scope_type === 'namespace' && !allNamespaces ? row.namespace.trim() : ''
    if (row.scope_type === 'namespace' && !allNamespaces && !namespace) {
      return { ok: false, error: `${label}需指定目标命名空间` }
    }
    const namespaces = row.scope_type === 'namespace' && !allNamespaces && namespace ? [namespace] : []
    const key = `${row.role_id}|${row.scope_type}|${cluster}|${namespace}|${allNamespaces}`
    if (seen.has(key)) {
      return { ok: false, error: `${label}与已有授权条目完全重复，请去重后再保存` }
    }
    seen.add(key)
    const role = options?.roleById?.get(row.role_id)
    const includeHostScope = Boolean(row.host_scope && !isHostScopeEmpty(row.host_scope) && (!role || roleHasHostExecPerm(role)))
    inputs.push({
      role_id: row.role_id,
      scope_type: row.scope_type,
      cluster,
      namespace,
      namespaces,
      all_namespaces: allNamespaces,
      ...(includeHostScope ? { host_scope: row.host_scope } : {}),
    })
  }

  return { ok: true, bindings: inputs }
}

function toRoleLookup(
  roles: readonly BindingRoleLike[] | ReadonlyMap<string, BindingRoleLike>,
): ReadonlyMap<string, BindingRoleLike> {
  if (!Array.isArray(roles)) {
    return roles as ReadonlyMap<string, BindingRoleLike>
  }
  const map = new Map<string, BindingRoleLike>()
  for (const r of roles) map.set(r.id, r)
  return map
}

export function getEffectiveRowPermissions(
  row: Pick<DraftBindingRow, 'scope_type' | 'all_namespaces'>,
  role: BindingRoleLike | undefined,
  permissionMeta?: PermissionScopeInput | null,
): string[] {
  if (!role) return []
  const perms = role.permissions ?? []
  if (perms.length === 0) return []
  const allowedScopesMap = buildPermissionAllowedScopesMap(permissionMeta)

  if (row.scope_type === 'platform') {
    if (isSuperAdminRole(role)) return [...perms]
    return perms.filter((p) => {
      const scopes = allowedScopesMap.get(p.trim())
      return scopes === undefined || scopes.includes('platform')
    })
  }

  if (row.scope_type === 'cluster') {
    if (row.all_namespaces) {
      return perms.filter((p) => {
        const scopes = allowedScopesMap.get(p.trim())
        return scopes === undefined || scopes.includes('cluster') || scopes.includes('namespace')
      })
    }
    return perms.filter((p) => {
      const scopes = allowedScopesMap.get(p.trim())
      return Boolean(scopes?.includes('cluster'))
    })
  }

  return perms.filter((p) => {
    const scopes = allowedScopesMap.get(p.trim())
    return scopes === undefined || scopes.includes('namespace')
  })
}

export function summarizeDraftBindings(
  draft: readonly DraftBindingRow[],
  roles: readonly BindingRoleLike[] | ReadonlyMap<string, BindingRoleLike>,
  permissionMeta?: PermissionScopeInput | null,
): DraftBindingSummary {
  const roleById = toRoleLookup(roles)
  const allowedScopesMap = buildPermissionAllowedScopesMap(permissionMeta)
  const clusters = new Set<string>()
  const namespaces = new Set<string>()
  const allNamespacesClusters = new Set<string>()
  const permCodes = new Set<string>()

  for (const row of draft) {
    const role = roleById.get(row.role_id)
    for (const p of getEffectiveRowPermissions(row, role, allowedScopesMap)) {
      permCodes.add(p)
    }
    const c = row.cluster.trim()
    if (row.scope_type !== 'platform' && c) {
      clusters.add(c)
      if (row.all_namespaces) {
        allNamespacesClusters.add(c)
      } else if (row.scope_type === 'namespace' && row.namespace.trim()) {
        namespaces.add(`${c}/${row.namespace.trim()}`)
      }
    }
  }

  return {
    total: draft.length,
    clusters: clusters.size,
    namespaces: namespaces.size,
    allNamespacesClusters: allNamespacesClusters.size,
    perms: permCodes.size,
  }
}

export function countEffectivePermissions(
  draft: readonly DraftBindingRow[],
  roles: readonly BindingRoleLike[] | ReadonlyMap<string, BindingRoleLike>,
  permissionMeta?: PermissionScopeInput | null,
): number {
  return summarizeDraftBindings(draft, roles, permissionMeta).perms
}
