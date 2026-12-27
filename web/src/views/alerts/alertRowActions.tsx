// 活动告警行 ⋮ 菜单项。来自原 ActiveAlertsPanel.tsx 的 buildRowActions（antd 图标换成 lucide，其余原样）。
import { CircleCheck, CirclePause } from 'lucide-react'
import type { ActiveAlert } from '../../api/alerts'
import type { RowAction } from '../../components/list'

export interface AlertRowActionHandlers {
  onSelectAlert: (a: ActiveAlert) => void
  onSilenceAlert: (a: ActiveAlert) => void
  onResolveAlert: (a: ActiveAlert) => void
  resolvingKey: string | null
}

export function buildAlertRowActions(
  a: ActiveAlert,
  { onSelectAlert, onSilenceAlert, onResolveAlert, resolvingKey }: AlertRowActionHandlers,
): RowAction[] {
  const actions: RowAction[] = [
    {
      key: 'detail',
      label: '检视详情与分诊',
      onClick: () => onSelectAlert(a),
    },
    'divider',
    {
      key: 'silence',
      label: '新建静默规则',
      icon: <CirclePause size={14} aria-hidden="true" />,
      onClick: () => onSilenceAlert(a),
    },
  ]
  if (a.status === 'firing') {
    actions.push({
      key: 'resolve',
      label: '手动标记恢复',
      icon: <CircleCheck size={14} aria-hidden="true" />,
      disabled: resolvingKey === a.fingerprint,
      onClick: () => onResolveAlert(a),
    })
  }
  return actions
}
