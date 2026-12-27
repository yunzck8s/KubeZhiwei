// IAM 与认证中心 API 客户端（用户、角色、权限字典、授权绑定、个人会话与访问令牌）。
// 仅依赖 ./client 与 ../lib/rbac，不修改既有 types.ts / k8s.ts。
import { rawGet, rawSend } from './client'
import type {
  AuthMeResponse,
  ClusterGrant,
  ScopeLevel,
  UserRoleBindingSummary,
  UserStatus,
  UserSummary,
} from '../lib/rbac'

export type {
  AuthMeResponse,
  ClusterGrant,
  ScopeLevel,
  UserRoleBindingSummary,
  UserStatus,
  UserSummary,
}

export interface SessionItem {
  id: string
  user_id?: string
  client_ip?: string
  ip?: string
  user_agent?: string
  created_at?: string
  last_active_at?: string
  last_seen_at?: string
  expires_at?: string
  current?: boolean
  is_current?: boolean
}

export interface ApiTokenItem {
  id: string
  name: string
  token_prefix?: string
  prefix?: string
  created_at?: string
  last_used_at?: string
  expires_at?: string
  status?: string
}

export interface CreateApiTokenResponse {
  token: string
  item: ApiTokenItem
}

export interface PermissionMeta {
  code: string
  name: string
  group: string
  scope_level: ScopeLevel
  allowed_scopes?: ScopeLevel[]
  description: string
}

export interface RoleItem {
  id: string
  code: string
  name: string
  scope_level: ScopeLevel
  description?: string
  is_builtin: boolean
  permissions: string[]
  user_count?: number
  created_at?: string
  updated_at?: string
}

export interface RolePayload {
  code?: string
  name: string
  scope_level: ScopeLevel
  description?: string
  permissions: string[]
}

export interface UserItem extends UserSummary {
  is_super_admin?: boolean
  roles?: UserRoleBindingSummary[]
  bindings_count?: number
}

export interface ListUsersParams {
  keyword?: string
  status?: string
  page?: number
  page_size?: number
}

export interface ListUsersResponse {
  items: UserItem[]
  total: number
}

export interface CreateUserPayload {
  username: string
  display_name: string
  email?: string
  password: string
  must_change_password?: boolean
  status?: UserStatus
}

export interface UpdateUserPayload {
  display_name?: string
  email?: string
  must_change_password?: boolean
}

export interface ResetPasswordPayload {
  password: string
  must_change_password: boolean
}

export interface HostScope {
  all_hosts?: boolean
  host_ids?: string[]
  groups?: string[]
  tags?: string[]
  clusters?: string[]
  allow_control_plane?: boolean
}

export interface UserBinding {
  id?: string
  user_id?: string
  role_id: string
  role_code?: string
  role_name?: string
  scope_type: ScopeLevel
  cluster?: string
  namespace?: string
  namespaces?: string[]
  all_namespaces?: boolean
  host_scope?: HostScope
  host_scope_json?: HostScope
  created_at?: string
}

export interface UserBindingInput {
  role_id: string
  scope_type: ScopeLevel
  cluster?: string
  namespace?: string
  namespaces?: string[]
  all_namespaces?: boolean
  host_scope?: HostScope
}

function unwrapArray<T>(res: T[] | { items?: T[] } | null | undefined): T[] {
  if (Array.isArray(res)) return res
  if (res && typeof res === 'object' && Array.isArray(res.items)) return res.items
  return []
}

export const SCOPE_META: Record<ScopeLevel, { label: string }> = {
  platform: { label: '平台级' },
  cluster: { label: '集群级' },
  namespace: { label: '命名空间级' },
}

export function getUserStatusVisual(status?: string): {
  kind: 'ready' | 'muted' | 'error' | 'unknown'
  label: string
} {
  switch (status) {
    case 'active':
      return { kind: 'ready', label: '正常' }
    case 'disabled':
      return { kind: 'muted', label: '已禁用' }
    case 'locked':
      return { kind: 'error', label: '已锁定' }
    default:
      return { kind: 'unknown', label: status || '未知' }
  }
}

export function formatBindingLabel(b: UserRoleBindingSummary): string {
  const name = b.role_name || b.role_code || b.role_id
  if (b.scope_type === 'platform') return `${name} · 平台级`
  if (b.scope_type === 'cluster') {
    return `${name} · ${b.cluster || '*'}${b.all_namespaces ? ' (全空间)' : ''}`
  }
  return `${name} · ${b.cluster || '*'}/${b.namespace || '*'}`
}

// ===== 认证与当前用户自服务 =====

export const getAuthMe = () => rawGet<AuthMeResponse>('/api/auth/me')

export const logoutAuth = () => rawSend<{ ok?: boolean }>('POST', '/api/auth/logout')

export const updateMyPassword = (old_password: string, new_password: string) =>
  rawSend<{ ok?: boolean }>('PUT', '/api/auth/password', { old_password, new_password })

export const issueAuthTicket = (path: string) =>
  rawSend<{ ticket: string; expires_in: number }>('POST', '/api/auth/ticket', { path })

export const listMySessions = async (): Promise<SessionItem[]> =>
  unwrapArray(await rawGet<SessionItem[] | { items?: SessionItem[] }>('/api/auth/sessions'))

export const revokeMySession = (id: string) =>
  rawSend<{ deleted?: boolean }>('DELETE', `/api/auth/sessions/${encodeURIComponent(id)}`)

export const listMyTokens = async (): Promise<ApiTokenItem[]> =>
  unwrapArray(await rawGet<ApiTokenItem[] | { items?: ApiTokenItem[] }>('/api/auth/tokens'))

export const createMyToken = (payload: { name: string; expires_in_days: number }) =>
  rawSend<CreateApiTokenResponse>('POST', '/api/auth/tokens', payload)

export const revokeMyToken = (id: string) =>
  rawSend<{ deleted?: boolean }>('DELETE', `/api/auth/tokens/${encodeURIComponent(id)}`)

// ===== 权限字典与角色管理 =====

export const listPermissions = async (): Promise<PermissionMeta[]> =>
  unwrapArray(await rawGet<PermissionMeta[] | { items?: PermissionMeta[] }>('/api/iam/permissions'))

export const listRoles = async (): Promise<RoleItem[]> =>
  unwrapArray(await rawGet<RoleItem[] | { items?: RoleItem[] }>('/api/iam/roles'))

export const createRole = (payload: RolePayload) =>
  rawSend<RoleItem>('POST', '/api/iam/roles', payload)

export const updateRole = (id: string, payload: RolePayload) =>
  rawSend<RoleItem>('PUT', `/api/iam/roles/${encodeURIComponent(id)}`, payload)

export const deleteRole = (id: string) =>
  rawSend<{ deleted?: boolean }>('DELETE', `/api/iam/roles/${encodeURIComponent(id)}`)

// ===== 用户管理与角色绑定 =====

export const listUsers = async (params?: ListUsersParams): Promise<ListUsersResponse> => {
  const res = await rawGet<ListUsersResponse | null>('/api/iam/users', {
    keyword: params?.keyword,
    status: params?.status,
    page: params?.page,
    page_size: params?.page_size,
  })
  return {
    items: Array.isArray(res?.items) ? res.items : [],
    total: typeof res?.total === 'number' ? res.total : 0,
  }
}

export const createUser = (payload: CreateUserPayload) =>
  rawSend<UserItem>('POST', '/api/iam/users', payload)

export const updateUser = (id: string, payload: UpdateUserPayload) =>
  rawSend<UserItem>('PUT', `/api/iam/users/${encodeURIComponent(id)}`, payload)

export const deleteUser = (id: string) =>
  rawSend<{ deleted?: boolean }>('DELETE', `/api/iam/users/${encodeURIComponent(id)}`)

export const updateUserStatus = (id: string, status: UserStatus) =>
  rawSend<UserItem>('POST', `/api/iam/users/${encodeURIComponent(id)}/status`, { status })

export const resetUserPassword = (id: string, payload: ResetPasswordPayload) =>
  rawSend<{ ok?: boolean }>('POST', `/api/iam/users/${encodeURIComponent(id)}/reset-password`, payload)

export const kickUserSessions = (id: string) =>
  rawSend<{ kicked?: number }>('POST', `/api/iam/users/${encodeURIComponent(id)}/kick`)

export const getUserBindings = async (id: string): Promise<UserBinding[]> =>
  unwrapArray(await rawGet<UserBinding[] | { items?: UserBinding[] }>(`/api/iam/users/${encodeURIComponent(id)}/bindings`))

export const putUserBindings = (id: string, bindings: UserBindingInput[]) =>
  rawSend<UserBinding[] | { items?: UserBinding[] }>('PUT', `/api/iam/users/${encodeURIComponent(id)}/bindings`, {
    bindings,
  })

// ===== IAM 授权抽屉专用的集群与命名空间目录拉取（不修改 k8s.ts） =====

type IamDirectoryEntry = string | { name?: string; metadata?: { name?: string } }

function extractDirectoryNames(
  res: IamDirectoryEntry[] | { items?: IamDirectoryEntry[] } | null | undefined,
): string[] {
  const names = unwrapArray(res)
    .map((item) => (typeof item === 'string' ? item : (item?.name ?? item?.metadata?.name)))
    .filter((name): name is string => typeof name === 'string' && name.trim().length > 0)
    .map((name) => name.trim())
  return Array.from(new Set(names)).toSorted()
}

export const listIamClusters = async (): Promise<string[]> => {
  const res = await rawGet<IamDirectoryEntry[] | { items?: IamDirectoryEntry[] } | null>('/api/iam/clusters')
  return extractDirectoryNames(res)
}

export const listIamClusterNamespaces = async (cluster: string): Promise<string[]> => {
  const trimmed = cluster.trim()
  if (!trimmed) return []
  const res = await rawGet<IamDirectoryEntry[] | { items?: IamDirectoryEntry[] } | null>('/api/iam/namespaces', {
    cluster: trimmed,
  })
  return extractDirectoryNames(res)
}
