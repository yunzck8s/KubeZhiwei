import type { ComponentProps, ReactNode } from 'react'
import { Menu as MenuPrimitive } from '@animate-ui/react/primitives/base-ui/menu'
import { Check, ChevronRight } from 'lucide-react'

import { cn } from '@/lib/cn'
import { popupItem, popupMotion, popupSurface } from './control-styles'
import { useReadonly } from './readonly-context'

/**
 * 替代 antd Dropdown / Menu（DESIGN.md mapping §5）：menu.items → 子项；danger → variant="danger"；disabled；分隔线。
 * 只读：**默认锁定**（与 Button 同向）——菜单项默认受 ReadonlyContext 约束，只读账号不可点；
 * 非写项（详情、复制、查看日志等）必须显式传 `ignoreReadonly` 才放行。CheckboxItem 同样读只读。
 * 自定义面板（antd Dropdown 的 popupRender）不属于菜单，改用 <Popover>。
 */
function DropdownMenu(props: MenuPrimitive.Root.Props) {
  return <MenuPrimitive.Root data-slot="dropdown-menu" {...props} />
}

function DropdownMenuTrigger(props: MenuPrimitive.Trigger.Props) {
  return <MenuPrimitive.Trigger data-slot="dropdown-menu-trigger" {...props} />
}

function DropdownMenuContent({
  className,
  side = 'bottom',
  align = 'end',
  sideOffset = 4,
  children,
  ...props
}: MenuPrimitive.Popup.Props & Pick<MenuPrimitive.Positioner.Props, 'side' | 'align' | 'sideOffset'>) {
  return (
    <MenuPrimitive.Portal>
      <MenuPrimitive.Positioner side={side} align={align} sideOffset={sideOffset} className="z-[1050]">
        <MenuPrimitive.Popup
          data-slot="dropdown-menu-content"
          data-cds-popup=""
          className={cn('min-w-[8rem] p-1', popupSurface, popupMotion, className)}
          {...props}
        >
          {children}
        </MenuPrimitive.Popup>
      </MenuPrimitive.Positioner>
    </MenuPrimitive.Portal>
  )
}

function DropdownMenuItem({
  className,
  variant = 'default',
  ignoreReadonly = false,
  disabled,
  ...props
}: MenuPrimitive.Item.Props & { variant?: 'default' | 'danger'; ignoreReadonly?: boolean }) {
  const readonly = useReadonly()
  return (
    <MenuPrimitive.Item
      data-slot="dropdown-menu-item"
      data-variant={variant}
      disabled={Boolean(disabled) || (readonly && !ignoreReadonly)}
      className={cn(popupItem, variant === 'danger' && 'text-[var(--cds-error)]', className)}
      {...props}
    />
  )
}

function DropdownMenuCheckboxItem({
  className,
  children,
  ignoreReadonly = false,
  disabled,
  ...props
}: MenuPrimitive.CheckboxItem.Props & { ignoreReadonly?: boolean }) {
  const readonly = useReadonly()
  return (
    <MenuPrimitive.CheckboxItem
      data-slot="dropdown-menu-checkbox-item"
      disabled={Boolean(disabled) || (readonly && !ignoreReadonly)}
      className={cn(popupItem, 'pr-8', className)}
      {...props}
    >
      {children}
      <MenuPrimitive.CheckboxItemIndicator className="absolute right-2 inline-flex">
        <Check className="size-4" />
      </MenuPrimitive.CheckboxItemIndicator>
    </MenuPrimitive.CheckboxItem>
  )
}

function DropdownMenuLabel({ className, ...props }: MenuPrimitive.GroupLabel.Props) {
  return (
    <MenuPrimitive.GroupLabel
      data-slot="dropdown-menu-label"
      className={cn('px-2 py-1 text-caption font-semibold text-[var(--cds-text-muted)]', className)}
      {...props}
    />
  )
}

function DropdownMenuSeparator({ className, ...props }: MenuPrimitive.Separator.Props) {
  return (
    <MenuPrimitive.Separator
      data-slot="dropdown-menu-separator"
      className={cn('my-1 h-[var(--cds-ring-hairline)] bg-[var(--cds-border-subtle)]', className)}
      {...props}
    />
  )
}

/** 二级菜单（antd submenu / `children`）：SubTrigger 不受只读约束（只负责展开），子项各自读只读。 */
function DropdownMenuSub(props: MenuPrimitive.SubmenuRoot.Props) {
  return <MenuPrimitive.SubmenuRoot data-slot="dropdown-menu-sub" {...props} />
}

function DropdownMenuSubTrigger({ className, variant = 'default', children, ...props }: MenuPrimitive.SubmenuTrigger.Props & { variant?: 'default' | 'danger' }) {
  return (
    <MenuPrimitive.SubmenuTrigger
      data-slot="dropdown-menu-sub-trigger"
      data-variant={variant}
      className={cn(popupItem, 'justify-between data-[popup-open]:bg-[var(--cds-fill-ghost-hover)]', variant === 'danger' && 'text-[var(--cds-error)]', className)}
      {...props}
    >
      {children}
      <ChevronRight size={14} aria-hidden="true" />
    </MenuPrimitive.SubmenuTrigger>
  )
}

/** 默认向右、顶部对齐展开；其余沿用 DropdownMenuContent。 */
function DropdownMenuSubContent({ side = 'right', align = 'start', ...props }: ComponentProps<typeof DropdownMenuContent>) {
  return <DropdownMenuContent side={side} align={align} {...props} />
}

const DropdownMenuGroup = MenuPrimitive.Group

export interface MenuItemSpec {
  key: string
  label: ReactNode
  icon?: ReactNode
  danger?: boolean
  disabled?: boolean
  /** 非写项（详情 / 复制 / 查看日志…）：不受只读约束。默认 false = 受只读约束 */
  ignoreReadonly?: boolean
  onSelect?: () => void
  /** true 则在该项前渲染分隔线（antd divider） */
  dividerBefore?: boolean
}

/** antd `menu={{ items }}` 的数据驱动写法，供 RowActions 等迁移时使用。 */
function DropdownMenuItems({ items }: { items: MenuItemSpec[] }) {
  return (
    <>
      {items.map((it) => (
        <div key={it.key} className="contents">
          {it.dividerBefore ? <DropdownMenuSeparator /> : null}
          <DropdownMenuItem variant={it.danger ? 'danger' : 'default'} disabled={it.disabled} ignoreReadonly={it.ignoreReadonly} onClick={it.onSelect}>
            {it.icon}
            {it.label}
          </DropdownMenuItem>
        </div>
      ))}
    </>
  )
}

export {
  DropdownMenu,
  DropdownMenuTrigger,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuCheckboxItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuGroup,
  DropdownMenuSub,
  DropdownMenuSubTrigger,
  DropdownMenuSubContent,
  DropdownMenuItems,
}
