import { Fragment, type CSSProperties, type HTMLAttributes, type Key, type ReactNode } from 'react'

import { cn } from '@/lib/cn'

export interface ListProps<T> {
  dataSource: readonly T[]
  /** 返回 <ListItem>（与 antd List.renderItem 同写法） */
  renderItem: (item: T, index: number) => ReactNode
  /** 缺省按下标做 key；数据会增删重排时务必给 */
  rowKey?: (item: T, index: number) => Key
  /** antd locale.emptyText：无数据时的占位，调用方传 <EmptyState />；缺省为文字 */
  emptyText?: ReactNode
  className?: string
  style?: CSSProperties
}

/**
 * 替代 antd List（只做 Settings 的通知地址列表用到的形态：renderItem + 空态 + 行内 actions）。
 * 不提供 header / footer / grid / pagination / loading，出现使用者再加（分页用 <Pagination>，加载用骨架）。
 * 纯展示，不读 ReadonlyContext；行内按钮自己读（actions 里的 <Button> 默认受只读约束）。
 */
function List<T>({ dataSource, renderItem, rowKey, emptyText, className, style }: ListProps<T>) {
  if (dataSource.length === 0) {
    return (
      <div data-slot="list-empty" className={cn('py-8 text-center text-[var(--cds-text-tertiary)]', className)} style={style}>
        {emptyText ?? '暂无数据'}
      </div>
    )
  }
  return (
    <ul data-slot="list" className={cn('m-0 list-none p-0', className)} style={style}>
      {dataSource.map((item, i) => (
        <Fragment key={rowKey?.(item, i) ?? i}>{renderItem(item, i)}</Fragment>
      ))}
    </ul>
  )
}

export interface ListItemProps extends Omit<HTMLAttributes<HTMLLIElement>, 'children'> {
  /** antd List.Item actions：右侧操作区（按钮等），不换行 */
  actions?: ReactNode
  children?: ReactNode
}

function ListItem({ actions, className, children, ...props }: ListItemProps) {
  return (
    <li
      data-slot="list-item"
      className={cn('flex items-center gap-3 border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border-subtle)] py-3 last:border-b-0', className)}
      {...props}
    >
      <div className="min-w-0 flex-1">{children}</div>
      {actions ? <div data-slot="list-item-actions" className="flex shrink-0 items-center gap-2">{actions}</div> : null}
    </li>
  )
}

export { List, ListItem }
