import { ChevronDown, ChevronRight } from 'lucide-react'
import type { CorootApplicationItem } from '../../api/coroot'
import { Dot, Mono } from '../../components/ui'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '../../components/ui/table'
import { cn } from '@/lib/cn'
import { APP_TABLE_MIN_WIDTH } from './appTableColumns'
import { isGroupRow } from './apmApplicationsRows'
import type { AppTableRow } from './apmApplicationsRows'

// shortcut: <DataTable> 还不支持 colSpan 合并行（它的文件头注释写明「出现使用者再加」），按命名空间分组的视图先在本目录用 ui/table 结构件自己排一张；
// 固定列样式与 Badge 收行高的类名抄自 data-table.tsx。DataTable 支持分组行后换回去，本文件整个删除。
const STICKY_HEAD = 'bg-[var(--cds-surface-3)]'
const STICKY_BODY =
  'bg-[var(--cds-surface-2)] group-hover/row:bg-[color-mix(in_srgb,var(--cds-surface-2),var(--cds-text-primary)_5%)]'
const CELL_BADGE_FIT = '[&_[data-slot=badge]]:align-top [&_[data-slot=badge]]:my-[calc((var(--cds-leading-body)_-_var(--cds-h-control--xs))_/_2)]'
const PAD = 'py-[var(--cds-table-pad-y-sm)]'

export function GroupedAppsTable({
  columns,
  rows,
  collapsedGroups,
  onToggleGroup,
}: {
  columns: readonly DataColumn<CorootApplicationItem>[]
  rows: readonly AppTableRow[]
  collapsedGroups: ReadonlySet<string>
  onToggleGroup: (groupKey: string) => void
}) {
  return (
    <div className="relative w-full overflow-x-auto">
      <Table style={{ tableLayout: 'fixed', minWidth: APP_TABLE_MIN_WIDTH }}>
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            {columns.map((c) => (
              <TableHead
                key={c.key}
                style={{
                  width: c.width,
                  minWidth: c.minWidth,
                  textAlign: c.align,
                  ...(c.fixed === 'right' ? { position: 'sticky', right: 0, zIndex: 3 } : null),
                }}
                className={cn(c.fixed === 'right' && STICKY_HEAD)}
              >
                {c.title}
              </TableHead>
            ))}
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((row, idx) => {
            if (isGroupRow(row)) {
              const { group } = row
              const collapsed = collapsedGroups.has(group.key)
              const Chevron = collapsed ? ChevronRight : ChevronDown
              return (
                <TableRow key={row.id}>
                  <TableCell colSpan={columns.length} className={PAD}>
                    <button
                      type="button"
                      aria-expanded={!collapsed}
                      className="flex w-full cursor-pointer select-none items-center justify-between rounded-cds-xs border-0 bg-transparent px-1 py-0.5 text-left text-inherit"
                      onClick={() => onToggleGroup(group.key)}
                    >
                      <span className="flex items-center gap-2">
                        <Chevron size={12} aria-hidden="true" className="text-[var(--cds-text-tertiary)]" />
                        <Mono style={{ fontSize: 'var(--cds-font-size-footnote)', fontWeight: 'var(--cds-wght-semibold)', color: 'var(--cds-text-primary)' }}>
                          {group.label}
                        </Mono>
                        <span className="rounded-full bg-[var(--cds-surface-3)] px-1.5 py-px text-caption tabular-nums text-[var(--cds-text-secondary)]">
                          {group.items.length} 个服务
                        </span>
                      </span>
                      <span className="flex items-center gap-2.5">
                        {group.critical > 0 && (
                          <span className="flex items-center gap-1 text-caption tabular-nums text-[var(--cds-error)]">
                            <Dot kind="error" />
                            <span>严重 {group.critical}</span>
                          </span>
                        )}
                        {group.warning > 0 && (
                          <span className="flex items-center gap-1 text-caption tabular-nums text-[var(--cds-warning)]">
                            <Dot kind="warning" />
                            <span>警告 {group.warning}</span>
                          </span>
                        )}
                      </span>
                    </button>
                  </TableCell>
                </TableRow>
              )
            }
            const app = row as CorootApplicationItem
            return (
              <TableRow key={row.id}>
                {columns.map((c) => (
                  <TableCell
                    key={c.key}
                    className={cn(PAD, CELL_BADGE_FIT, c.fixed === 'right' && 'sticky right-0 z-[2]', c.fixed === 'right' && STICKY_BODY)}
                    style={{ textAlign: c.align }}
                  >
                    {c.render ? c.render(undefined, app, idx) : null}
                  </TableCell>
                ))}
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </div>
  )
}
