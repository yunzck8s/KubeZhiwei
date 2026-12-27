import type { ReactNode } from 'react'
import { Copy } from 'lucide-react'
import type { RowAction } from '../../components/list'
import { MiddleEllipsisMono, StatusDot } from '../../components/ui'
import type { StatusDotKind } from '../../components/ui'
import { copyTextToClipboard } from '../../lib/clipboard'
import type { ScopeLevel } from '../../lib/rbac'

const GROUP_LABEL_STYLE = {
  fontSize: 11,
  fontWeight: 600,
  color: 'var(--cds-text-muted)',
  letterSpacing: '0.02em',
} as const

export interface WorkloadMenuSpecLike {
  key: string
  group: 'inspect' | 'ops' | 'nav' | 'danger'
  perm: string | string[]
  scopeLevel?: ScopeLevel
}

/** copyMenuText 只用到的 message 子集：antd `App.useApp().message` 与 `useMessage()` 都满足（尚未迁移的 Controller / Node 菜单仍传 antd 的） */
export interface MenuMessage {
  success: (content: string) => unknown
  error: (content: string) => unknown
}

/** 统一剪贴板复制与提示反馈（供 Pod 与控制器操作菜单共用） */
export async function copyMenuText(message: MenuMessage, text: string, label: string): Promise<void> {
  const ok = await copyTextToClipboard(text)
  if (ok) message.success(`已复制${label}`)
  else message.error(`复制${label}失败，请检查浏览器剪贴板权限`)
}

/** 渲染统一的下拉菜单上下文头（状态几何点 + 等宽中间省略名称 + 次级指标行） */
export function buildWorkloadMenuHeader({
  name,
  dotKind,
  statusLabel,
  statusColor,
  metaContent,
}: {
  name: string
  dotKind: StatusDotKind
  statusLabel: string
  statusColor: string
  metaContent: ReactNode
}): ReactNode {
  return (
    <div style={{ padding: '4px 2px 6px', maxWidth: 268 }}>
      <div className="flex min-w-0 items-center gap-[7px]">
        <StatusDot kind={dotKind} />
        <MiddleEllipsisMono
          text={name}
          style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-primary)', flex: 1, minWidth: 0 }}
        />
      </div>
      <div className="mt-[4px] flex flex-wrap items-center gap-[8px]" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
        <span style={{ color: statusColor, fontWeight: 500 }}>{statusLabel}</span>
        {metaContent}
      </div>
    </div>
  )
}

/** 将四分组菜单描述组装为统一的 RowAction 结构（供 Pod 与控制器操作菜单共用） */
export function assembleWorkloadMenuItems<T extends WorkloadMenuSpecLike>(
  specs: readonly T[],
  toRowAction: (spec: T) => RowAction,
): RowAction[] {
  const inspectItems = specs.filter((s) => s.group === 'inspect').map(toRowAction)
  const opsItems = specs.filter((s) => s.group === 'ops').map(toRowAction)
  const navSpecs = specs.filter((s) => s.group === 'nav')
  const copySpecs = navSpecs.filter((s) => s.key.startsWith('copy-'))
  const navItems: RowAction[] = [
    ...navSpecs.filter((s) => !s.key.startsWith('copy-')).map(toRowAction),
    ...(copySpecs.length > 0
      ? [
          {
            key: 'copy-group',
            label: '复制',
            icon: <Copy size={14} />,
            perm: copySpecs[0].perm,
            scopeLevel: copySpecs[0].scopeLevel,
            children: copySpecs.map(toRowAction),
          } satisfies RowAction,
        ]
      : []),
  ]
  const dangerItems = specs.filter((s) => s.group === 'danger').map(toRowAction)

  const groups: RowAction[] = []
  if (inspectItems.length > 0) {
    groups.push({ type: 'group', key: 'grp-inspect', label: <span style={GROUP_LABEL_STYLE}>检视与排障</span>, children: inspectItems })
  }
  if (opsItems.length > 0) {
    if (groups.length > 0) groups.push('divider')
    groups.push({ type: 'group', key: 'grp-ops', label: <span style={GROUP_LABEL_STYLE}>运维与诊断</span>, children: opsItems })
  }
  if (navItems.length > 0) {
    if (groups.length > 0) groups.push('divider')
    groups.push({ type: 'group', key: 'grp-nav', label: <span style={GROUP_LABEL_STYLE}>跳转与复制</span>, children: navItems })
  }
  if (dangerItems.length > 0) {
    if (groups.length > 0) groups.push('divider')
    groups.push(...dangerItems)
  }
  return groups
}
