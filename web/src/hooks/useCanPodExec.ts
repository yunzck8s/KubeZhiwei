import { isReadonly } from '../api/auth'
import { useOptionalAuth } from '../context/AuthContext'

/**
 * 当前账号能否在 cluster / namespace 里开 Pod 终端。
 * 后端 `/ws` 与 arthas 接口按 `pod.exec`（命名空间级）放行，所以不能只看全局角色：范围只读账号（只在某集群只读）也要被挡住。
 * 账号信息还没到（无 me）时退回全局角色，与 WriteOnly 的口径一致。
 */
export function useCanPodExec(cluster: string, namespace: string): boolean {
  const auth = useOptionalAuth()
  if (auth?.me) return auth.canAccess('pod.exec', { cluster, namespace, scopeLevel: 'namespace' })
  return !isReadonly()
}
