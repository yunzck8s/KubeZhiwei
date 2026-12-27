// 列表页共享组件 —— 卡片容器 / 行内 ⋮ 操作 / 批量操作条。
// 规范：表格收进卡片浮在页面底色上（CDS 2.0：Surface 2 + --cds-panel-shadow 双环倒角承载层级，无盒模型 border）；
// 行内操作收敛为 ⋮ 下拉（高频动作平铺，删除 danger 沉底）；勾选行后顶部浮出批量条。
import { useId, useState, type CSSProperties, type ReactNode } from 'react'
import { EllipsisVertical, Plus, Search } from 'lucide-react'
import { AnimatedRefreshCw } from './icons/animated'
import { AnimatePresence, motion } from 'motion/react'
import { age, formatDateTime } from '../lib/format'
import { DUR, EASE, fasterExit, SPRING_CRITICAL } from '../lib/motion'
import { isReadonly } from '../api/auth'
import { useOptionalAuth } from '../context/AuthContext'
import { useOptionalApp } from '../context/AppContext'
import { hasWriteAccess, isReadOnlyPermission } from '../lib/rbac'
import type { AuthMeResponse, ScopeLevel } from '../lib/rbac'
import { WriteOnly } from './ui'
import { CdsButton } from './cds/CdsButton'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from './ui/dropdown-menu'
import { Input } from './ui/input'
import { SimpleTooltip } from './ui/tooltip'

/**
 * 表格列宽纪律的单一事实来源（DESIGN.md 范式二.3）。
 * 各列表页应直接 import，不要再本地重定义 —— 历史上 Helm / Storage 各自复制一份导致
 * 操作列漂移到 68px，宽屏下与其余列表页列宽不齐。
 */
export const NAME_MIN_WIDTH = 220
export const NS_WIDTH = 150
/** 「运行时长」列（<AgeCell>）专用；标题为「更新时间」等其它时间列不受此约束 */
export const AGE_WIDTH = 88
export const ACTION_WIDTH = 60

/** 列表页卡片容器：页面工具栏与表格内嵌其中，横向 padding 为 0 让表格铺满卡片 */
export function ListCard({ children, style, className }: { children: ReactNode; style?: CSSProperties; className?: string }) {
  return (
    <div
      data-cds="ListCard"
      className={className}
      style={{
        background: 'var(--cds-surface-2)',
        borderRadius: 'var(--radius-card)',
        boxShadow: 'var(--cds-panel-shadow)',
        overflow: 'hidden',
        ...style,
      }}
    >
      {children}
    </div>
  )
}

export interface StatusPillItem {
  key: string
  label: string
  count: number
  tone?: 'ok' | 'warn' | 'err' | 'info' | 'muted'
}

const PILL_DOT_COLOR: Record<NonNullable<StatusPillItem['tone']>, string> = {
  ok: 'var(--cds-success)',
  warn: 'var(--cds-warning)',
  err: 'var(--cds-error)',
  info: 'var(--cds-info)',
  muted: 'var(--cds-text-tertiary)',
}

/** 紧凑状态计数筛选胶囊（Linear / Headlamp 风格）：展示分布计数并支持点击快速过滤 */
export function StatusFilterPills({
  items,
  value,
  onChange,
}: {
  items: StatusPillItem[]
  value: string
  onChange: (next: string) => void
}) {
  const pillId = useId()
  if (items.length === 0) return null
  return (
    <div
      role="group"
      aria-label="状态筛选"
      style={{
        display: 'inline-flex',
        alignItems: 'center',
        flexWrap: 'wrap',
        maxWidth: '100%',
        gap: 3,
        padding: 2,
        borderRadius: 'var(--cds-radius, 8px)',
        background: 'var(--cds-surface-1)',
        boxShadow: 'var(--cds-sandbox-shadow)',
      }}
    >
      {items.map((item) => {
        const active = value === item.key
        return (
          <button
            key={item.key}
            type="button"
            data-active={active}
            // 选中态的内阴影走类（不能写内联 box-shadow：内联压过全局 :focus-visible 的焦点环，键盘聚焦时没有环，WL-W 交接 §5.1）
            className="data-[active=true]:[box-shadow:var(--cds-pill-active-shadow)]"
            onClick={() => onChange(active && item.key !== 'all' ? 'all' : item.key)}
            style={{
              position: 'relative',
              display: 'inline-flex',
              alignItems: 'center',
              gap: 5,
              height: 24,
              padding: '0 9px',
              borderRadius: 6,
              border: 'none',
              background: 'transparent',
              color: active ? 'var(--cds-text-primary)' : 'var(--cds-text-secondary)',
              fontSize: 12,
              fontWeight: active ? 500 : 400,
              cursor: 'pointer',
              transition: 'color 140ms var(--cds-ease-swift)',
              whiteSpace: 'nowrap',
            }}
          >
            {active && (
              <motion.span
                layoutId={`status-filter-pill-${pillId}`}
                aria-hidden="true"
                transition={SPRING_CRITICAL}
                style={{
                  position: 'absolute',
                  inset: 0,
                  zIndex: 0,
                  borderRadius: 6,
                  background: 'var(--cds-surface-3)',
                  pointerEvents: 'none',
                }}
              />
            )}
            {item.tone && (
              <span
                style={{
                  position: 'relative',
                  zIndex: 1,
                  width: 6,
                  height: 6,
                  borderRadius: '50%',
                  background: PILL_DOT_COLOR[item.tone],
                  flexShrink: 0,
                }}
              />
            )}
            <span style={{ position: 'relative', zIndex: 1 }}>{item.label}</span>
            <span
              className="tabular-nums"
              style={{
                position: 'relative',
                zIndex: 1,
                fontSize: 11,
                color: active ? 'var(--cds-text-primary)' : 'var(--cds-text-tertiary)',
                fontWeight: active ? 600 : 400,
              }}
            >
              {item.count}
            </span>
          </button>
        )
      })}
    </div>
  )
}

/** 列表卡片顶部紧凑一体式工具栏：左侧 [可选资源标题/徽标 + 搜索 + 状态计数胶囊 + 扩展筛选]，右侧 [扩展 + 刷新 + 新建] */
export function ResourceToolbar({
  title,
  badge,
  search,
  onSearchChange,
  searchPlaceholder = '搜索名称…',
  searchWidth = 220,
  statusPills,
  statusValue = 'all',
  onStatusChange,
  extraLeft,
  extraRight,
  onRefresh,
  refreshing,
  createLabel,
  onCreate,
  createPerm,
  createScopeLevel,
  cluster,
  namespace,
}: {
  title?: ReactNode
  badge?: ReactNode
  search: string
  onSearchChange: (v: string) => void
  searchPlaceholder?: string
  searchWidth?: number
  statusPills?: StatusPillItem[]
  statusValue?: string
  onStatusChange?: (v: string) => void
  extraLeft?: ReactNode
  extraRight?: ReactNode
  onRefresh?: () => void
  refreshing?: boolean
  createLabel?: string
  onCreate?: () => void
  createPerm?: string | string[]
  createScopeLevel?: ScopeLevel
  cluster?: string
  namespace?: string
}) {
  // 输入法组词中不向页面汇报搜索词（页面常把它直接接到过滤 / 接口上，组词每个字母都发一次请求）：
  // 组词期间输入框显示本地草稿，compositionend 时一次性提交最终文本（审查 J-16）
  const [draft, setDraft] = useState<string | null>(null)
  return (
    <div
      className="cds-toolbar-container"
      style={{
        display: 'flex',
        justifyContent: 'space-between',
        alignItems: 'center',
        flexWrap: 'wrap',
        gap: 10,
        padding: '8px 14px',
        borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
      }}
    >
      <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 8, flex: '1 1 260px', minWidth: 0 }}>
        {(title != null || badge != null) && (
          <>
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexShrink: 0 }}>
              {title != null && (
                <span
                  style={{
                    fontSize: 14,
                    fontWeight: 'var(--cds-wght-semibold)',
                    color: 'var(--cds-text-primary)',
                    letterSpacing: '-0.01em',
                    whiteSpace: 'nowrap',
                  }}
                >
                  {title}
                </span>
              )}
              {badge}
            </div>
            <span
              aria-hidden="true"
              style={{
                width: 'var(--cds-ring-hairline)',
                height: 14,
                background: 'var(--cds-border)',
                flexShrink: 0,
              }}
            />
          </>
        )}
        <div style={{ width: searchWidth, maxWidth: '100%' }}>
          <Input
            allowClear
            prefix={<Search size={14} aria-hidden="true" />}
            placeholder={searchPlaceholder}
            aria-label={searchPlaceholder}
            value={draft ?? search}
            onValueChange={(v) => (draft === null ? onSearchChange(v) : setDraft(v))}
            onCompositionStart={(e) => setDraft(e.currentTarget.value)}
            onCompositionEnd={(e) => {
              setDraft(null)
              onSearchChange(e.currentTarget.value)
            }}
            onClear={() => onSearchChange('')}
          />
        </div>
        {statusPills && statusPills.length > 0 && onStatusChange && (
          <StatusFilterPills items={statusPills} value={statusValue} onChange={onStatusChange} />
        )}
        {extraLeft}
      </div>
      <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 8, marginLeft: 'auto', flexShrink: 0, maxWidth: '100%' }}>
        {extraRight}
        {onRefresh && (
          <SimpleTooltip title="刷新">
            <CdsButton
              size="icon"
              variant="secondary"
              aria-label="刷新列表"
              onClick={onRefresh}
              style={{ width: 'var(--cds-h-control)', height: 'var(--cds-h-control)' }}
              icon={<AnimatedRefreshCw size={14} active={Boolean(refreshing)} />}
            />
          </SimpleTooltip>
        )}
        {createLabel && onCreate && (
          <WriteOnly perm={createPerm} scopeLevel={createScopeLevel} cluster={cluster} namespace={namespace}>
            <CdsButton variant="primary" icon={<Plus size={14} aria-hidden="true" />} onClick={onCreate}>
              {createLabel}
            </CdsButton>
          </WriteOnly>
        )}
      </div>
    </div>
  )
}

export type RowActionLeaf = {
  key: string
  label: ReactNode
  icon?: ReactNode
  danger?: boolean
  disabled?: boolean
  tooltip?: string
  perm?: string | string[]
  scopeLevel?: ScopeLevel
  onClick: () => void
}

export type RowActionSubmenu = {
  type?: undefined
  key: string
  label: ReactNode
  icon?: ReactNode
  danger?: boolean
  disabled?: boolean
  tooltip?: string
  perm?: string | string[]
  scopeLevel?: ScopeLevel
  children: RowAction[]
}

export type RowActionGroup = {
  type: 'group'
  key: string
  label: ReactNode
  children: RowAction[]
}

export type RowAction = RowActionLeaf | RowActionSubmenu | RowActionGroup | 'divider'

/** 只读账号在行内菜单里保留的动作（白名单：新增的动作默认按写操作对只读账号隐藏） */
const READONLY_ACTION_KEYS: Record<string, true> = {
  detail: true,
  logs: true,
  traces: true,
  workload: true,
  external: true,
}

function isActionAllowed(
  it: { key: string; perm?: string | string[]; scopeLevel?: ScopeLevel },
  me: AuthMeResponse | null | undefined,
  canCheckPerm: (perm: string | string[], scopeLevel?: ScopeLevel) => boolean,
  canWrite: boolean,
): boolean {
  if (it.perm) {
    if (me) return canCheckPerm(it.perm, it.scopeLevel)
    const perms = Array.isArray(it.perm) ? it.perm : [it.perm]
    return !isReadonly() || perms.some(isReadOnlyPermission)
  }
  return Boolean(READONLY_ACTION_KEYS[it.key] || canWrite)
}

function visibleActions(
  items: RowAction[],
  me: AuthMeResponse | null | undefined,
  canCheckPerm: (perm: string | string[], scopeLevel?: ScopeLevel) => boolean,
  cluster: string,
  namespace: string,
): RowAction[] {
  const canWrite = me ? hasWriteAccess(me, cluster, namespace) : !isReadonly()
  const out: RowAction[] = []
  for (const it of items) {
    if (it === 'divider') {
      if (out.length > 0 && out[out.length - 1] !== 'divider') out.push(it)
      continue
    }
    if ('type' in it && it.type === 'group') {
      const children = visibleActions(it.children, me, canCheckPerm, cluster, namespace)
      if (children.length > 0) out.push({ ...it, children })
      continue
    }
    if ('children' in it) {
      if (!isActionAllowed(it, me, canCheckPerm, canWrite)) continue
      const children = visibleActions(it.children, me, canCheckPerm, cluster, namespace)
      if (children.length > 0) out.push({ ...it, children })
      continue
    }
    if (isActionAllowed(it, me, canCheckPerm, canWrite)) out.push(it)
  }
  if (out[out.length - 1] === 'divider') out.pop()
  return out
}

function renderActionLabel(label: ReactNode, tooltip?: string, disabled?: boolean): ReactNode {
  if (!tooltip || !disabled) return label
  // 禁用项自带 pointer-events: none（防点击），内层 span 恢复指针事件才能触发 Tooltip；点击仍被禁用项吞掉。
  return (
    <SimpleTooltip title={tooltip} side="left">
      <span style={{ display: 'inline-block', width: '100%', pointerEvents: 'auto', cursor: 'not-allowed' }}>{label}</span>
    </SimpleTooltip>
  )
}

function RowSubmenu({ item }: { item: RowActionSubmenu }) {
  return (
    <DropdownMenuSub>
      <DropdownMenuSubTrigger disabled={item.disabled} variant={item.danger ? 'danger' : 'default'}>
        <span className="flex min-w-0 items-center gap-2">
          {item.icon}
          {renderActionLabel(item.label, item.tooltip, item.disabled)}
        </span>
      </DropdownMenuSubTrigger>
      <DropdownMenuSubContent>{renderRowItems(item.children)}</DropdownMenuSubContent>
    </DropdownMenuSub>
  )
}

function renderRowItems(items: RowAction[], prefix = 'm'): ReactNode[] {
  return items.map((it, i) => {
    if (it === 'divider') return <DropdownMenuSeparator key={`__divider_${prefix}_${i}`} />
    if ('type' in it && it.type === 'group') {
      return (
        <DropdownMenuGroup key={it.key}>
          <DropdownMenuLabel>{it.label}</DropdownMenuLabel>
          {renderRowItems(it.children, `${prefix}_${i}`)}
        </DropdownMenuGroup>
      )
    }
    if ('children' in it) return <RowSubmenu key={it.key} item={it} />
    return (
      <DropdownMenuItem
        key={it.key}
        variant={it.danger ? 'danger' : 'default'}
        disabled={it.disabled}
        onClick={(e) => {
          // 菜单经 Portal 挂在 body，但 React 事件仍沿组件树冒泡：不拦会触发所在表格行的 onClick（打开详情抽屉等）
          e.stopPropagation()
          if (!it.disabled) it.onClick()
        }}
      >
        {it.icon}
        {renderActionLabel(it.label, it.tooltip, it.disabled)}
      </DropdownMenuItem>
    )
  })
}

/** 行内操作 ⋮ 下拉菜单。用法：RowActions items={[ {key:'detail',label:'详情',onClick}, 'divider', {key:'del',label:'删除',danger:true,onClick} ]} */
export function RowActions({
  items: all,
  cluster: clusterProp,
  namespace: namespaceProp,
  header,
  menuMinWidth,
}: {
  items: RowAction[]
  cluster?: string
  namespace?: string
  header?: ReactNode
  menuMinWidth?: number
}) {
  const auth = useOptionalAuth()
  const app = useOptionalApp()
  const cluster = clusterProp ?? app?.cluster ?? ''
  const namespace = namespaceProp ?? app?.namespace ?? ''
  const items = visibleActions(
    all,
    auth?.me,
    (perm, scopeLevel) => auth?.canAccess(perm, { cluster, namespace, scopeLevel }) ?? false,
    cluster,
    namespace,
  )
  if (items.length === 0) return null
  // 只读：触发钮与菜单项都不带 ignoreReadonly，与迁移前一致——在 <ReadonlyDisabled> 子树内整个菜单打不开；
  // 只读账号在子树外看到的只有 READONLY_ACTION_KEYS 白名单与 perm 过滤后的项（visibleActions）。
  return (
    // 触发钮 24px 高于一行正文（20px / 18px）。放进表格行时由 DataTable 数据格（CELL_BADGE_FIT）按 data-row-actions 收回行高；
    // 卡片头、工具栏等非表格场景保持原生尺寸，不再被 1lh 容器裁成一行高（P0c 审查应改 1，R4-B1a 合并）
    <DropdownMenu>
      <DropdownMenuTrigger
        render={
          <CdsButton
            aria-label="更多操作"
            variant="ghost"
            size="xs"
            // align-middle：触发钮在 antd 单元格的行内盒里按基线对齐会把行撑高约 2px（antd Button 本身是 inline-block + middle）；DataTable 数据格用更高优先级的 align-top 覆盖它
            data-row-actions="trigger"
            className="align-middle"
            style={{ width: 'var(--cds-h-control--xs, 24px)', paddingInline: 0 }}
            icon={<EllipsisVertical size={16} aria-hidden="true" />}
            onClick={(e) => e.stopPropagation()}
          />
        }
      />
      {/* React 事件沿组件树冒泡（Portal 也一样）：子菜单触发项、菜单内边距、分隔线的点击不能落到所在行的 onClick（审查 J-3） */}
      <DropdownMenuContent align="end" style={{ minWidth: menuMinWidth }} onClick={(e) => e.stopPropagation()}>
        {header ? (
          <>
            <div onClick={(e) => e.stopPropagation()} style={{ cursor: 'default', padding: '2px 8px' }}>
              {header}
            </div>
            <DropdownMenuSeparator />
          </>
        ) : null}
        {renderRowItems(items)}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
export type BatchAction = { key: string; label: string; danger?: boolean; onClick: () => void }

/** 勾选行后在表格上方浮出的批量操作条；count 为 0 时不渲染。无写权限或只读账号不渲染 */
export function BatchBar({
  count,
  actions,
  onClear,
  perm,
  scopeLevel,
}: {
  count: number
  actions: BatchAction[]
  onClear: () => void
  perm?: string | string[]
  scopeLevel?: ScopeLevel
}) {
  const auth = useOptionalAuth()
  const app = useOptionalApp()
  const cluster = app?.cluster ?? ''
  const namespace = app?.namespace ?? ''
  const allowed = auth?.me
    ? perm
      ? auth.canAccess(perm, { cluster, namespace, scopeLevel })
      : hasWriteAccess(auth.me, cluster, namespace)
    : !isReadonly()
  const visible = count > 0 && allowed
  return (
    <AnimatePresence initial={false}>
      {visible ? (
        <motion.div
          key="batch-bar"
          initial={{ opacity: 0, y: -6 }}
          animate={{ opacity: 1, y: 0, transition: { duration: DUR.fast, ease: EASE } }}
          exit={{ opacity: 0, y: -6, transition: { duration: fasterExit(DUR.fast), ease: EASE } }}
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 12,
            padding: '8px 16px',
            background: 'var(--cds-tint-interact)',
            borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          }}
        >
          <span style={{ fontWeight: 'var(--cds-wght-semibold)' }}>已选 {count} 项</span>
          {actions.map((a) => (
            <CdsButton key={a.key} size="xs" variant={a.danger ? 'danger' : 'secondary'} onClick={a.onClick}>
              {a.label}
            </CdsButton>
          ))}
          <CdsButton size="xs" variant="ghost" onClick={onClear}>
            取消选择
          </CdsButton>
        </motion.div>
      ) : null}
    </AnimatePresence>
  )
}

/** 运行时长单元格：kubectl 风格相对时长 + 绝对创建时间 Tooltip。
 *  列表页统一用它渲染 Age/存活列，避免各页各写一份（表头统一为「运行时长」）。 */
export function AgeCell({ ts }: { ts?: string }) {
  return (
    <SimpleTooltip title={formatDateTime(ts)}>
      <span className="tabular-nums" style={{ color: 'var(--cds-text-tertiary)', fontSize: 12, fontWeight: 400 }}>{age(ts)}</span>
    </SimpleTooltip>
  )
}
