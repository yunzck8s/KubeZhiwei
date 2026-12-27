// 纯 TypeScript RBAC 权限求值与角色能力摘要模块（零 React/DOM 依赖，可直接由 `node --test` 执行）。
// 与后端 store/principal.go 保持同构契约：platform_permissions + cluster_grants + roles + breakglass。

export type ScopeLevel = 'platform' | 'cluster' | 'namespace'

export type UserStatus = 'active' | 'disabled' | 'locked' | (string & {})

export interface UserSummary {
  id: string
  username: string
  display_name: string
  email?: string
  status: UserStatus
  must_change_password?: boolean
  is_builtin?: boolean
  last_login_at?: string
  created_at?: string
  updated_at?: string
}

export interface ClusterGrant {
  cluster_permissions: string[]
  all_namespaces: boolean
  all_namespace_permissions: string[]
  namespace_permissions: Record<string, string[]>
}

export interface UserRoleBindingSummary {
  id?: string
  binding_id?: string
  role_id: string
  role_code?: string
  role_name?: string
  scope_type: ScopeLevel
  cluster?: string
  namespace?: string
  namespaces?: string[]
  all_namespaces?: boolean
  created_at?: string
}

export interface AuthMeResponse {
  user: UserSummary
  is_super_admin: boolean
  platform_permissions: string[]
  cluster_grants: Record<string, ClusterGrant>
  roles: UserRoleBindingSummary[]
  breakglass: boolean
}

export interface PermissionScopeCtx {
  cluster?: string
  namespace?: string
  scopeLevel?: ScopeLevel
}

// 与后端 store/principal.go isWritePerm 严格对齐：纯只读语义但无 .read/.view 后缀的权限显式归为只读
const EXPLICIT_READONLY_PERMS = new Set([
  'agent.chat',
  'host.exec.readonly',
])

// 与后端 store/principal.go isWritePerm 严格对齐：高危/敏感读取不可降级为只读权限
const SENSITIVE_NON_READONLY_PERMS = new Set([
  'secret.value.read',
  'host.sftp.read',
  'oom.download',
  'pod.exec',
  'host.ssh.exec',
  'apply.yaml',
  'alert.remediate.approve',
  'agent.shell.exec',
  'host.exec.operate',
])

const READ_ONLY_SUFFIX_RE = /(\.(read|view|list|query)|:(read|list|view|get|logs|traces))$/i

/** 单个权限码匹配（支持精确匹配、全量 `*` 与 `prefix:*` / `prefix.*` 通配）。 */
export function matchPermission(granted: string, required: string): boolean {
  const g = granted.trim()
  const r = required.trim()
  if (!g || !r) return false
  if (g === r || g === '*') return true
  if (g.endsWith(':*') || g.endsWith('.*')) {
    return r.startsWith(g.slice(0, -1))
  }
  return false
}

function matchAnyInList(perms: readonly string[] | null | undefined, required: string): boolean {
  if (!Array.isArray(perms) || perms.length === 0) return false
  for (const p of perms) {
    if (typeof p === 'string' && matchPermission(p, required)) return true
  }
  return false
}

function getClusterGrantsFor(me: AuthMeResponse, cluster: string): ClusterGrant[] {
  const grants = me.cluster_grants ?? {}
  const out: ClusterGrant[] = []
  if (cluster && Object.prototype.hasOwnProperty.call(grants, cluster) && grants[cluster]) {
    out.push(grants[cluster])
  }
  if (cluster !== '*' && Object.prototype.hasOwnProperty.call(grants, '*') && grants['*']) {
    out.push(grants['*'])
  }
  return out
}

function hasAnyGrantPermission(grant: ClusterGrant | null | undefined): boolean {
  if (!grant) return false
  if ((grant.cluster_permissions ?? []).length > 0) return true
  if (grant.all_namespaces && (grant.all_namespace_permissions ?? []).length > 0) return true
  const nsMap = grant.namespace_permissions ?? {}
  for (const perms of Object.values(nsMap)) {
    if (Array.isArray(perms) && perms.length > 0) return true
  }
  return false
}

/** 判断主体是否具备超级管理员或 Break-glass 应急全量权限。 */
export function isSuperAdmin(me: AuthMeResponse | null | undefined): boolean {
  return Boolean(me && (me.is_super_admin || me.breakglass))
}

/** 判定单个权限码是否属于只读观测类权限（非写/执行/管理/高敏读取类）。 */
export function isReadOnlyPermission(code: string): boolean {
  const trimmed = code.trim()
  if (!trimmed || trimmed === '*' || trimmed.endsWith(':*') || trimmed.endsWith('.*')) {
    return false
  }
  const lower = trimmed.toLowerCase()
  if (EXPLICIT_READONLY_PERMS.has(lower)) {
    return true
  }
  if (SENSITIVE_NON_READONLY_PERMS.has(lower)) {
    return false
  }
  return READ_ONLY_SUFFIX_RE.test(trimmed)
}

/** 校验平台级权限。 */
export function hasPlatformPerm(me: AuthMeResponse | null | undefined, perm: string): boolean {
  if (!me || !perm.trim()) return false
  if (isSuperAdmin(me)) return true
  return matchAnyInList(me.platform_permissions, perm)
}

/**
 * 校验指定集群作用域权限。
 * 注意：cluster 为空字符串时仅匹配 `*` 全集群授权或超管，避免误将局部集群授权放行至未指定集群。
 */
export function hasClusterPerm(
  me: AuthMeResponse | null | undefined,
  cluster: string,
  perm: string,
): boolean {
  if (!me || !perm.trim()) return false
  if (isSuperAdmin(me)) return true
  for (const grant of getClusterGrantsFor(me, cluster.trim())) {
    if (matchAnyInList(grant.cluster_permissions, perm)) return true
  }
  return false
}

/** 校验主体是否在任意已授权集群上拥有指定集群级权限（用于导航可见性等无特定集群上下文判断）。 */
export function hasAnyClusterPerm(me: AuthMeResponse | null | undefined, perm: string): boolean {
  if (!me || !perm.trim()) return false
  if (isSuperAdmin(me)) return true
  for (const grant of Object.values(me.cluster_grants ?? {})) {
    if (grant && matchAnyInList(grant.cluster_permissions, perm)) return true
  }
  return false
}

/**
 * 校验指定集群与命名空间下的权限。
 * 当 `namespace` 为空串（如“全部命名空间”视图）时，仅当超管或该集群授予 `all_namespaces` 且包含该权限才返回 true。
 */
export function hasNamespacePerm(
  me: AuthMeResponse | null | undefined,
  cluster: string,
  namespace: string,
  perm: string,
): boolean {
  if (!me || !perm.trim()) return false
  if (isSuperAdmin(me)) return true
  const ns = namespace.trim()
  for (const grant of getClusterGrantsFor(me, cluster.trim())) {
    if (grant.all_namespaces && matchAnyInList(grant.all_namespace_permissions, perm)) {
      return true
    }
    if (ns) {
      const nsMap = grant.namespace_permissions ?? {}
      if (matchAnyInList(nsMap[ns], perm) || matchAnyInList(nsMap['*'], perm)) {
        return true
      }
    }
  }
  return false
}

/** 校验主体在指定集群（或空串表示任意集群）下是否对至少一个命名空间拥有该权限。 */
export function hasAnyNamespacePerm(
  me: AuthMeResponse | null | undefined,
  cluster: string,
  perm: string,
): boolean {
  if (!me || !perm.trim()) return false
  if (isSuperAdmin(me)) return true
  const trimmedCluster = cluster.trim()
  const grants = trimmedCluster ? getClusterGrantsFor(me, trimmedCluster) : Object.values(me.cluster_grants ?? {})
  for (const grant of grants) {
    if (!grant) continue
    if (grant.all_namespaces && matchAnyInList(grant.all_namespace_permissions, perm)) {
      return true
    }
    for (const perms of Object.values(grant.namespace_permissions ?? {})) {
      if (matchAnyInList(perms, perm)) return true
    }
  }
  return false
}

/** 判断指定集群是否授予了全部命名空间访问范围。 */
export function allNamespacesAllowed(me: AuthMeResponse | null | undefined, cluster: string): boolean {
  if (!me) return false
  if (isSuperAdmin(me)) return true
  for (const grant of getClusterGrantsFor(me, cluster.trim())) {
    if (grant.all_namespaces) return true
  }
  return false
}

/** 返回主体拥有有效授权的集群列表（超管或含 `*` 授权时返回包含 `'*'` 的已排序去重列表）。 */
export function allowedClusters(me: AuthMeResponse | null | undefined): string[] {
  if (!me) return []
  if (isSuperAdmin(me)) return ['*']
  const set = new Set<string>()
  for (const [cluster, grant] of Object.entries(me.cluster_grants ?? {})) {
    if (cluster && hasAnyGrantPermission(grant)) {
      set.add(cluster)
    }
  }
  return Array.from(set).toSorted()
}

/** 返回主体在指定集群下显式授权的非空命名空间列表（已去重排序）；若需判断是否覆盖全命名空间请同时检查 allNamespacesAllowed。 */
export function allowedNamespaces(me: AuthMeResponse | null | undefined, cluster: string): string[] {
  if (!me) return []
  const set = new Set<string>()
  for (const grant of getClusterGrantsFor(me, cluster.trim())) {
    for (const [ns, perms] of Object.entries(grant.namespace_permissions ?? {})) {
      if (ns && Array.isArray(perms) && perms.length > 0) {
        set.add(ns)
      }
    }
  }
  return Array.from(set).toSorted()
}

/** 判断主体是否为超级管理员，或在指定/任意集群上具备集群级权限或全命名空间授权。 */
export function isClusterScopedOrSuper(me: AuthMeResponse | null | undefined, cluster?: string): boolean {
  if (!me) return false
  if (isSuperAdmin(me)) return true
  const trimmedCluster = cluster?.trim() ?? ''
  const grants = trimmedCluster ? getClusterGrantsFor(me, trimmedCluster) : Object.values(me.cluster_grants ?? {})
  for (const grant of grants) {
    if (!grant) continue
    if ((grant.cluster_permissions ?? []).length > 0) return true
    if (grant.all_namespaces) return true
  }
  return false
}

function collectScopedPermissions(
  me: AuthMeResponse,
  cluster?: string,
  namespace?: string,
): string[] {
  const perms: string[] = [...(me.platform_permissions ?? [])]
  const trimmedCluster = cluster?.trim() ?? ''
  const trimmedNs = namespace?.trim() ?? ''
  const grants = trimmedCluster ? getClusterGrantsFor(me, trimmedCluster) : Object.values(me.cluster_grants ?? {})
  for (const grant of grants) {
    if (!grant) continue
    perms.push(...(grant.cluster_permissions ?? []))
    if (grant.all_namespaces) {
      perms.push(...(grant.all_namespace_permissions ?? []))
    }
    if (trimmedNs) {
      perms.push(...(grant.namespace_permissions?.[trimmedNs] ?? []))
      perms.push(...(grant.namespace_permissions?.['*'] ?? []))
    } else {
      for (const nsPerms of Object.values(grant.namespace_permissions ?? {})) {
        if (Array.isArray(nsPerms)) perms.push(...nsPerms)
      }
    }
  }
  return perms
}

/** 判断主体在给定上下文（或全局）下是否拥有至少一项非只读（写/管理/执行）权限。 */
export function hasWriteAccess(
  me: AuthMeResponse | null | undefined,
  cluster?: string,
  namespace?: string,
): boolean {
  if (!me) return false
  if (isSuperAdmin(me)) return true
  return collectScopedPermissions(me, cluster, namespace).some((p) => !isReadOnlyPermission(p))
}

/** 向后兼容旧版 `admin | readonly` 二元角色标识，供遗留 `<WriteOnly>` / `<ReadonlyDisabled>` 守卫使用。 */
export function compatRole(me: AuthMeResponse | null | undefined): 'admin' | 'readonly' {
  return hasWriteAccess(me) ? 'admin' : 'readonly'
}

/**
 * 通用多权限 OR 求值器：适用于导航菜单裁剪、功能按钮守卫等场景。
 * - `scopeLevel === 'platform'`：仅查平台权限；
 * - `scopeLevel === 'cluster'`：查集群权限（未传 cluster 时查任意集群）；
 * - `scopeLevel === 'namespace'`：查命名空间权限（未传 namespace 时查任意命名空间）；
 * - 未指定 `scopeLevel`：依次检查平台权限、集群权限及命名空间权限。
 */
export function canAccess(
  me: AuthMeResponse | null | undefined,
  perms: string | string[],
  ctx?: PermissionScopeCtx,
): boolean {
  if (!me) return false
  const list = Array.isArray(perms) ? perms : [perms]
  const nonEmpty = list.map((p) => p.trim()).filter(Boolean)
  if (nonEmpty.length === 0) return true
  if (isSuperAdmin(me)) return true

  const cluster = ctx?.cluster?.trim() ?? ''
  const namespace = ctx?.namespace?.trim() ?? ''
  const scopeLevel = ctx?.scopeLevel

  return nonEmpty.some((perm) => {
    if (scopeLevel === 'platform') return hasPlatformPerm(me, perm)
    if (scopeLevel === 'cluster') {
      return cluster ? hasClusterPerm(me, cluster, perm) : hasAnyClusterPerm(me, perm)
    }
    if (scopeLevel === 'namespace') {
      if (namespace) return hasNamespacePerm(me, cluster, namespace, perm)
      return hasAnyNamespacePerm(me, cluster, perm)
    }
    if (hasPlatformPerm(me, perm)) return true
    if (cluster) {
      if (hasClusterPerm(me, cluster, perm)) return true
      return namespace ? hasNamespacePerm(me, cluster, namespace, perm) : hasAnyNamespacePerm(me, cluster, perm)
    }
    return hasAnyClusterPerm(me, perm) || hasAnyNamespacePerm(me, '', perm)
  })
}

/** 汇总用户角色绑定覆盖的范围（平台数量、集群名列表、命名空间条目数）。 */
export function summarizeRoleGrants(roles: readonly UserRoleBindingSummary[] | null | undefined): {
  platformCount: number
  clusterNames: string[]
  namespaceCount: number
} {
  let platformCount = 0
  let namespaceCount = 0
  const clusters = new Set<string>()
  for (const r of roles ?? []) {
    if (r.scope_type === 'platform') {
      platformCount++
    } else if (r.scope_type === 'cluster') {
      if (r.cluster) clusters.add(r.cluster)
    } else if (r.scope_type === 'namespace') {
      if (r.cluster) clusters.add(r.cluster)
      namespaceCount++
    }
  }
  return {
    platformCount,
    clusterNames: Array.from(clusters).toSorted(),
    namespaceCount,
  }
}
