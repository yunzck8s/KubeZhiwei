// Backup.tsx 中不含 UI 库的常量与纯函数（R4-B3 拆分提交，原样搬出，行为不变）。
import { cronLocalHint, localTzLabel } from '../../lib/backupTime.ts'

export type TabKey = 'schedules' | 'backups' | 'restores'

export const TABS: { key: TabKey; label: string }[] = [
  { key: 'schedules', label: '备份策略' },
  { key: 'backups', label: '备份记录' },
  { key: 'restores', label: '恢复记录' },
]

// parseNs 逗号/空格分隔的命名空间输入 → 数组
export function parseNs(input: string): string[] {
  return input
    .split(/[,\s]+/)
    .map((s) => s.trim())
    .filter(Boolean)
}

// phaseTone Velero 各 CR 状态 → Badge tone（原 antd Tag 预设色：success / processing / error / default）
export function phaseTone(phase: string): 'success' | 'info' | 'error' | 'neutral' {
  switch ((phase || '').toLowerCase()) {
    case 'completed':
    case 'enabled':
    case 'available':
      return 'success'
    case 'inprogress':
    case 'new':
    case 'waitingforpluginoperations':
    case 'waitingforpluginoperationspartiallyfailed':
      return 'info'
    case 'failed':
    case 'partiallyfailed':
    case 'failedvalidation':
      return 'error'
    default:
      return 'neutral'
  }
}

export function browserOffsetMin(): number {
  return -new Date().getTimezoneOffset()
}

export function tzTimeTitle(label: string): string {
  return `${label}（${localTzLabel()}）`
}

export function utcValue(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  return d.toISOString()
}

export function scheduleCronHint(expr: string): string {
  const base = '分 时 日 月 周，如 30 2 * * *。按 Velero 服务端时区解释（官方镜像为 UTC）'
  const local = cronLocalHint(expr, browserOffsetMin())
  return local ? `${base}。${local}` : `${base}。`
}
