import { create } from 'zustand'
import { useOptionalAuth } from '../context/AuthContext'
import { useOptionalApp } from '../context/AppContext'
import { useVisibilityPoll } from '../hooks/useVisibilityPoll'

type Kind = 'helm' | 'dump' | 'drain'
export const operationLabels = { helm: 'Helm 部署', dump: 'OOM Dump', drain: '节点排水' }

interface Operation {
  kind: Kind
  id: string
  owner: string
  cluster: string
  namespace?: string
  target: string
  to: string
  phase?: string
  checkedAt: number
}

// 只记录当前标签页发起的操作，不持久化任务内容、日志或转储结果。
const useOperations = create<Operation[]>(() => [])
const pending = new Set<Operation>()
let drainSequence = 0

export function startOperation(op: Omit<Operation, 'checkedAt'>) {
  if (!op.owner || !op.id) return
  useOperations.setState((list) => [...list, { ...op, checkedAt: Date.now() }], true)
}

export function observeOperation(kind: Kind, id: string, status?: string, progress?: number) {
  const current = useOperations.getState().find((op) => op.kind === kind && op.id === id)
  if (!current) return
  if (['succeeded', 'completed', 'failed', 'cancelled'].includes(status ?? '')) {
    useOperations.setState((list) => list.filter((op) => op !== current), true)
    return
  }
  const phase = status === 'uploading' ? '上传中' : status === 'pending' ? '等待中'
    : progress != null ? `${progress}%` : '执行中'
  useOperations.setState((list) => list.map((op) =>
    op === current ? { ...op, phase, checkedAt: Date.now() } : op), true)
}

export function trackDrain<T>(owner: string, cluster: string, name: string, request: Promise<T>) {
  const id = String(++drainSequence)
  startOperation({ kind: 'drain', id, owner, cluster, target: name, to: `/nodes/${encodeURIComponent(name)}` })
  void request.then(
    () => observeOperation('drain', id, 'completed'),
    () => observeOperation('drain', id, 'failed'),
  )
  return request
}

// 向导/触发面板仍在更新时复用其进度。离开页面后仅补查当前可见的未完成任务。
async function refreshOperation(op: Operation) {
  if (op.kind === 'drain' || pending.has(op) || Date.now() - op.checkedAt < 10_000) return
  pending.add(op)
  try {
    const result = op.kind === 'helm'
      ? await (await import('../api/market')).getMarketTask(op.id)
      : await (await import('../api/k8s')).getDumpStatus(op.id)
    if (useOperations.getState().includes(op)) {
      observeOperation(op.kind, op.id, result.status, 'progress_pct' in result ? result.progress_pct : undefined)
    }
  } catch {
    // 暂时不可达时不推断成功或失败。连续一分钟无状态则停止追踪。
    if (Date.now() - op.checkedAt > 60_000) {
      useOperations.setState((list) => list.filter((entry) => entry !== op), true)
    }
  } finally {
    pending.delete(op)
  }
}

export function useLocalOperations() {
  const auth = useOptionalAuth()
  const cluster = useOptionalApp()?.cluster
  const operations = useOperations().filter((op) => {
    if (op.owner !== auth?.me?.user.id || op.cluster !== cluster) return false
    if (op.kind === 'drain') return auth.canAccess('cluster.node.read', { cluster, scopeLevel: 'cluster' })
    return auth.canAccess(op.kind === 'helm' ? 'helm.read' : 'oom.read', {
      cluster, namespace: op.namespace, scopeLevel: 'namespace',
    })
  })
  useVisibilityPoll(() => operations.forEach((op) => void refreshOperation(op)), 15_000, {
    enabled: operations.some((op) => op.kind !== 'drain'),
  })
  return operations
}
