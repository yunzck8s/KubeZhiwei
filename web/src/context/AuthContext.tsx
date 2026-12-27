// 全局认证与 RBAC 权限上下文：拉取 /api/auth/me 主体快照，驱动前端菜单裁剪、多集群/命名空间门禁与登录态同步。
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { clearToken, getToken, setRole } from '../api/auth'
import { ApiError } from '../api/client'
import { getAuthMe, logoutAuth } from '../api/iam'
import type { AuthMeResponse } from '../api/iam'
import {
  allNamespacesAllowed as evalAllNamespacesAllowed,
  allowedClusters as evalAllowedClusters,
  allowedNamespaces as evalAllowedNamespaces,
  canAccess as evalCanAccess,
  compatRole,
  hasAnyClusterPerm as evalHasAnyClusterPerm,
  hasAnyNamespacePerm as evalHasAnyNamespacePerm,
  hasClusterPerm as evalHasClusterPerm,
  hasNamespacePerm as evalHasNamespacePerm,
  hasPlatformPerm as evalHasPlatformPerm,
  isSuperAdmin as evalIsSuperAdmin,
} from '../lib/rbac'
import type { PermissionScopeCtx } from '../lib/rbac'

export interface AuthContextValue {
  me: AuthMeResponse | null
  loading: boolean
  error: string | null
  authenticated: boolean
  isSuperAdmin: boolean
  isBreakglass: boolean
  isReadonly: boolean
  mustChangePassword: boolean
  allowedClusters: string[]
  refreshMe: () => Promise<AuthMeResponse | null>
  logout: () => Promise<void>
  hasPlatformPerm: (perm: string) => boolean
  hasClusterPerm: (cluster: string, perm: string) => boolean
  hasNamespacePerm: (cluster: string, namespace: string, perm: string) => boolean
  hasAnyClusterPerm: (perm: string) => boolean
  hasAnyNamespacePerm: (cluster: string, perm: string) => boolean
  allNamespacesAllowed: (cluster: string) => boolean
  allowedNamespaces: (cluster: string) => string[]
  canAccess: (perms: string | string[], ctx?: PermissionScopeCtx) => boolean
}

const AuthContext = createContext<AuthContextValue | null>(null)

export function AuthProvider({ children }: { children: ReactNode }) {
  const [me, setMe] = useState<AuthMeResponse | null>(null)
  const [loading, setLoading] = useState<boolean>(() => Boolean(getToken()))
  const [error, setError] = useState<string | null>(null)
  const reqSeqRef = useRef(0)

  const refreshMe = useCallback(async (): Promise<AuthMeResponse | null> => {
    const token = getToken()
    const seq = ++reqSeqRef.current
    if (!token) {
      setMe(null)
      setError(null)
      setLoading(false)
      return null
    }
    setLoading(true)
    setError(null)
    try {
      const data = await getAuthMe()
      if (reqSeqRef.current !== seq) return data
      setMe(data)
      setRole(compatRole(data))
      setLoading(false)
      return data
    } catch (err) {
      if (reqSeqRef.current !== seq) return null
      if (err instanceof ApiError && err.status === 401) {
        setMe(null)
        setError(null)
      } else {
        setError((err as Error)?.message || '加载当前用户信息失败')
      }
      setLoading(false)
      return null
    }
  }, [])

  useEffect(() => {
    if (!getToken()) return
    const timer = window.setTimeout(() => {
      void refreshMe()
    }, 0)
    return () => window.clearTimeout(timer)
  }, [refreshMe])

  // 跨标签页同步 token 变更或登出状态
  useEffect(() => {
    const onStorage = (e: StorageEvent) => {
      if (e.key !== null && e.key !== 'kubea-token') return
      if (!getToken()) {
        reqSeqRef.current++
        setMe(null)
        setError(null)
        setLoading(false)
      } else {
        void refreshMe()
      }
    }
    window.addEventListener('storage', onStorage)
    return () => window.removeEventListener('storage', onStorage)
  }, [refreshMe])

  const logout = useCallback(async () => {
    try {
      await logoutAuth()
    } catch {
      /* 后端会话失效或网络异常时仍确保本地令牌清空并跳转登录页 */
    } finally {
      reqSeqRef.current++
      clearToken()
      setMe(null)
      setError(null)
      window.location.assign(import.meta.env.BASE_URL + 'login')
    }
  }, [])

  const hasPlatformPerm = useCallback((perm: string) => evalHasPlatformPerm(me, perm), [me])
  const hasClusterPerm = useCallback(
    (cluster: string, perm: string) => evalHasClusterPerm(me, cluster, perm),
    [me],
  )
  const hasNamespacePerm = useCallback(
    (cluster: string, namespace: string, perm: string) => evalHasNamespacePerm(me, cluster, namespace, perm),
    [me],
  )
  const hasAnyClusterPerm = useCallback((perm: string) => evalHasAnyClusterPerm(me, perm), [me])
  const hasAnyNamespacePerm = useCallback(
    (cluster: string, perm: string) => evalHasAnyNamespacePerm(me, cluster, perm),
    [me],
  )
  const allNamespacesAllowed = useCallback(
    (cluster: string) => evalAllNamespacesAllowed(me, cluster),
    [me],
  )
  const allowedNamespaces = useCallback(
    (cluster: string) => evalAllowedNamespaces(me, cluster),
    [me],
  )
  const canAccess = useCallback(
    (perms: string | string[], ctx?: PermissionScopeCtx) => evalCanAccess(me, perms, ctx),
    [me],
  )

  const value = useMemo<AuthContextValue>(() => {
    const superFlag = evalIsSuperAdmin(me)
    return {
      me,
      loading,
      error,
      authenticated: Boolean(me && getToken()),
      isSuperAdmin: superFlag,
      isBreakglass: Boolean(me?.breakglass),
      isReadonly: compatRole(me) === 'readonly',
      mustChangePassword: Boolean(me?.user?.must_change_password),
      allowedClusters: evalAllowedClusters(me),
      refreshMe,
      logout,
      hasPlatformPerm,
      hasClusterPerm,
      hasNamespacePerm,
      hasAnyClusterPerm,
      hasAnyNamespacePerm,
      allNamespacesAllowed,
      allowedNamespaces,
      canAccess,
    }
  }, [
    me,
    loading,
    error,
    refreshMe,
    logout,
    hasPlatformPerm,
    hasClusterPerm,
    hasNamespacePerm,
    hasAnyClusterPerm,
    hasAnyNamespacePerm,
    allNamespacesAllowed,
    allowedNamespaces,
    canAccess,
  ])

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>
}

// eslint-disable-next-line react-refresh/only-export-components
export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext)
  if (!ctx) throw new Error('useAuth must be used within AuthProvider')
  return ctx
}

// eslint-disable-next-line react-refresh/only-export-components
export function useOptionalAuth(): AuthContextValue | null {
  return useContext(AuthContext)
}
