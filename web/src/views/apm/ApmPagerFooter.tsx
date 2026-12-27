import { Pagination } from '../../components/ui/pagination'

/** 卡片内表格下方的分页页脚（DataTable 的内置分页没有卡片内边距，这里与 nginx-gateway 各 Tab 同写法）。 */
export function ApmPagerFooter({
  current,
  pageSize,
  total,
  showSizeChanger,
  pageSizeOptions,
  onChange,
}: {
  current: number
  pageSize: number
  total: number
  showSizeChanger?: boolean
  pageSizeOptions?: readonly number[]
  onChange: (page: number, pageSize: number) => void
}) {
  // OTel / eBPF 共用 pageSize，切换通道后当前值可能不在本表选项里：并进去，否则下拉显示裸数字
  const options = pageSizeOptions && Array.from(new Set([pageSize, ...pageSizeOptions])).toSorted((a, b) => a - b)
  return (
    <div className="flex justify-end px-4 py-2.5" style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
      <Pagination
        current={current}
        pageSize={pageSize}
        total={total}
        showSizeChanger={showSizeChanger}
        pageSizeOptions={options}
        onChange={onChange}
      />
    </div>
  )
}
