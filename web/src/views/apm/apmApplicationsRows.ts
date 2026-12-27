import type { ApplicationNamespaceGroup } from './apmModel'
import type { CorootApplicationItem } from '../../api/coroot'

export function formatCategoryLabel(cat: string): string {
  switch (cat) {
    case 'application':
      return '业务应用'
    case 'external':
      return '外部依赖'
    case 'control-plane':
      return '控制平面'
    case 'monitoring':
      return '监控组件'
    case 'host-system':
      return '宿主机服务'
    default:
      return cat
  }
}

export type AppTableRow =
  | ({ __rowKind: 'group'; id: string; group: ApplicationNamespaceGroup } & Partial<CorootApplicationItem>)
  | (CorootApplicationItem & { __rowKind?: 'item' })

export function isGroupRow(row: AppTableRow): row is { __rowKind: 'group'; id: string; group: ApplicationNamespaceGroup } {
  return row.__rowKind === 'group'
}
