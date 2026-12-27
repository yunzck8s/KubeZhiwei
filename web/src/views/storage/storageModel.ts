// Storage 页的纯函数与常量（无 antd 依赖）：URL 段 → 标签页、PV 卷源摘要。
import type { PersistentVolume } from '../../api/types'

export type Tab = 'pv' | 'pvc' | 'sc'
export const TAB_BY_SEG: Record<string, Tab> = {
  persistentvolumes: 'pv',
  persistentvolumeclaims: 'pvc',
  storageclasses: 'sc',
}
export const LABEL: Record<Tab, string> = {
  pv: 'PersistentVolumes',
  pvc: 'PersistentVolumeClaims',
  sc: '存储类 StorageClass',
}
// 空态文案里的资源名
export const EMPTY_KIND: Record<Tab, string> = { pv: 'PV', pvc: 'PVC', sc: 'StorageClass' }
export const CREATE_META: Record<Tab, { label: string; to: string }> = {
  pv: { label: '新建 PV', to: '/resources/create?kind=pv' },
  pvc: { label: '新建 PVC', to: '/resources/create?kind=pvc' },
  sc: { label: '新建 StorageClass', to: '/resources/create?kind=storageclass' },
}

export function pvVolumeSourceSummary(pv?: PersistentVolume | null): string {
  const s = pv?.spec
  if (!s) return '—'
  if (s.hostPath?.path) return `HostPath: ${s.hostPath.path}${s.hostPath.type ? ` (${s.hostPath.type})` : ''}`
  if (s.csi?.driver) return `CSI: ${s.csi.driver}${s.csi.volumeHandle ? ` (${s.csi.volumeHandle})` : ''}`
  if (s.nfs?.server) return `NFS: ${s.nfs.server}:${s.nfs.path ?? '/'}`
  if (s.local?.path) return `Local: ${s.local.path}`
  return '其他卷源（详见 YAML）'
}
