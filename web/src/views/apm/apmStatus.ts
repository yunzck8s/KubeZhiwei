import type { CorootStatusLevel } from '../../api/coroot'

// Keep in sync with StatusDotKind in components/cds/StatusIndicators.tsx (pure .ts avoids pulling .tsx into tsconfig.node.json)
export type StatusDotKind = 'ready' | 'running' | 'warning' | 'error' | 'muted' | 'unknown' | 'clay'

export function corootStatusDotKind(status: CorootStatusLevel | undefined): StatusDotKind {
  switch (status) {
    case 'critical':
      return 'error'
    case 'warning':
      return 'warning'
    case 'ok':
      return 'ready'
    case 'info':
      return 'running'
    default:
      return 'unknown'
  }
}

export function corootStatusColor(status: CorootStatusLevel | undefined): string {
  switch (status) {
    case 'critical':
      return 'var(--cds-error)'
    case 'warning':
      return 'var(--cds-warning)'
    case 'ok':
      return 'var(--cds-success)'
    case 'info':
      return 'var(--cds-info)'
    default:
      return 'var(--cds-text-muted)'
  }
}

export function corootStatusTint(status: CorootStatusLevel | undefined): string {
  switch (status) {
    case 'critical':
      return 'var(--cds-tint-error)'
    case 'warning':
      return 'var(--cds-tint-warning)'
    case 'ok':
      return 'var(--cds-tint-success)'
    case 'info':
      return 'var(--cds-tint-info)'
    default:
      return 'var(--cds-surface-3)'
  }
}

export function corootStatusLabel(status: CorootStatusLevel | undefined): string {
  switch (status) {
    case 'critical':
      return '严重'
    case 'warning':
      return '警告'
    case 'ok':
      return '正常'
    case 'info':
      return '提示'
    default:
      return '未知'
  }
}
