import type { ComponentProps, HTMLAttributes, TdHTMLAttributes, ThHTMLAttributes } from 'react'

import { cn } from '@/lib/cn'

/**
 * shadcn Table 结构件。单闭合边框：表格本身不画外框（外层 <ListCard> 提供面板），行之间用发丝线；
 * 不用于键值详情（那是 <CdsMetaGrid> 的职责，DESIGN §1.3）。
 */
function Table({ className, ...props }: HTMLAttributes<HTMLTableElement>) {
  return <table data-slot="table" className={cn('w-full caption-bottom border-collapse text-body', className)} {...props} />
}

function TableHeader({ className, ...props }: HTMLAttributes<HTMLTableSectionElement>) {
  return <thead data-slot="table-header" className={cn('bg-[var(--cds-surface-3)] [&_tr]:border-b-[length:var(--cds-ring-hairline)] [&_tr]:border-b-[var(--cds-border-subtle)]', className)} {...props} />
}

function TableBody({ className, ...props }: HTMLAttributes<HTMLTableSectionElement>) {
  return <tbody data-slot="table-body" className={cn('[&_tr:last-child]:border-0', className)} {...props} />
}

function TableFooter({ className, ...props }: HTMLAttributes<HTMLTableSectionElement>) {
  return <tfoot data-slot="table-footer" className={cn('border-t-[length:var(--cds-ring-hairline)] border-t-[var(--cds-border-subtle)] font-medium', className)} {...props} />
}

function TableRow({ className, ...props }: ComponentProps<'tr'>) {
  return (
    <tr
      data-slot="table-row"
      className={cn(
        'group/row border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border-subtle)] transition-colors duration-[var(--cds-dur-snap)] hover:bg-[var(--cds-fill-ghost-hover)] data-[selected=true]:bg-[var(--cds-tint-interact)]',
        className,
      )}
      {...props}
    />
  )
}

function TableHead({ className, ...props }: ThHTMLAttributes<HTMLTableCellElement>) {
  return (
    <th
      data-slot="table-head"
      className={cn('h-[var(--cds-h-control)] whitespace-nowrap px-3 text-left align-middle text-footnote font-semibold text-[var(--cds-text-tertiary)]', className)}
      {...props}
    />
  )
}

function TableCell({ className, ...props }: TdHTMLAttributes<HTMLTableCellElement>) {
  return <td data-slot="table-cell" className={cn('px-3 py-2 align-middle', className)} {...props} />
}

function TableCaption({ className, ...props }: HTMLAttributes<HTMLTableCaptionElement>) {
  return <caption data-slot="table-caption" className={cn('mt-2 text-footnote text-[var(--cds-text-tertiary)]', className)} {...props} />
}

export { Table, TableHeader, TableBody, TableFooter, TableRow, TableHead, TableCell, TableCaption }
