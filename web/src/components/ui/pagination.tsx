import { useState } from 'react'
import { ChevronLeft, ChevronRight } from 'lucide-react'

import { cn } from '@/lib/cn'
import { Button } from './button'
import {
  DEFAULT_PAGE_SIZE_OPTIONS,
  pageAfterSizeChange,
  pageItems,
  pageRange,
  totalPagesOf,
  totalText,
} from './pagination-model'
import { Select } from './select'

export interface PaginationProps {
  current: number
  pageSize: number
  total: number
  onChange: (page: number, pageSize: number) => void
  /** antd showSizeChanger */
  showSizeChanger?: boolean
  pageSizeOptions?: readonly number[]
  /** antd showQuickJumper */
  showQuickJumper?: boolean
  /** antd showTotal；true 使用中文默认文案，函数可自定义 */
  showTotal?: boolean | ((total: number, range: [number, number]) => string)
  /** antd simple：只有上一页/下一页与页码文本 */
  simple?: boolean
  className?: string
}

/** 替代 antd Pagination。注意：内部 Button 读 ReadonlyContext，所以不要把分页放进 <ReadonlyDisabled>（只读账号也要能翻页）。 */
function Pagination({
  current,
  pageSize,
  total,
  onChange,
  showSizeChanger = false,
  pageSizeOptions = DEFAULT_PAGE_SIZE_OPTIONS,
  showQuickJumper = false,
  showTotal = false,
  simple = false,
  className,
}: PaginationProps) {
  const pages = totalPagesOf(total, pageSize)
  const [jump, setJump] = useState('')
  const range = pageRange(current, pageSize, total)
  const totalLabel = showTotal ? (typeof showTotal === 'function' ? showTotal(total, range) : totalText(total, range)) : null

  return (
    <nav data-slot="pagination" aria-label="分页" className={cn('flex flex-wrap items-center justify-end gap-2 text-footnote', className)}>
      {totalLabel ? <span className="mr-auto text-[var(--cds-text-tertiary)] tabular-nums">{totalLabel}</span> : null}
      <Button ignoreReadonly variant="ghost" size="icon" aria-label="上一页" disabled={current <= 1} onClick={() => onChange(current - 1, pageSize)}>
        <ChevronLeft className="size-4" />
      </Button>
      {simple ? (
        <span className="tabular-nums">
          {current} / {pages}
        </span>
      ) : (
        pageItems(current, pages).map((it) =>
          typeof it === 'number' ? (
            <Button ignoreReadonly
              key={it}
              variant={it === current ? 'tinted' : 'ghost'}
              size="sm"
              aria-current={it === current ? 'page' : undefined}
              className="min-w-[var(--cds-h-control--sm)] px-1.5 tabular-nums"
              onClick={() => it !== current && onChange(it, pageSize)}
            >
              {it}
            </Button>
          ) : (
            <span key={it} className="px-1 text-[var(--cds-text-muted)]" aria-hidden="true">
              …
            </span>
          ),
        )
      )}
      <Button ignoreReadonly variant="ghost" size="icon" aria-label="下一页" disabled={current >= pages} onClick={() => onChange(current + 1, pageSize)}>
        <ChevronRight className="size-4" />
      </Button>
      {showSizeChanger ? (
        <div className="w-28">
          <Select<number>
            ignoreReadonly
            size="sm"
            aria-label="每页条数"
            value={pageSize}
            options={pageSizeOptions.map((n) => ({ value: n, label: `${n} 条/页` }))}
            onValueChange={(n) => n && onChange(pageAfterSizeChange(current, pageSize, n, total), n)}
          />
        </div>
      ) : null}
      {showQuickJumper ? (
        <label className="inline-flex items-center gap-1 text-[var(--cds-text-tertiary)]">
          跳至
          <input
            data-cds-bare-input=""
            inputMode="numeric"
            aria-label="跳转页码"
            value={jump}
            onChange={(e) => setJump(e.target.value.replace(/\D/g, ''))}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !(e.nativeEvent.isComposing || e.keyCode === 229) && jump !== '') {
                onChange(Math.min(pages, Math.max(1, Number(jump))), pageSize)
                setJump('')
              }
            }}
            className="h-[var(--cds-h-control--sm)] w-12 rounded-cds border border-[length:var(--cds-ring-hairline)] border-input bg-[var(--cds-surface-3)] px-1.5 text-center text-footnote tabular-nums outline-none focus-visible:border-[var(--cds-interact)]"
          />
          页
        </label>
      ) : null}
    </nav>
  )
}

export { Pagination }
