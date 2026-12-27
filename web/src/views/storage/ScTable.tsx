// StorageClass 标签页：列定义 + DataTable（来自原 Storage.tsx 的 scColumns / StorageClass 分支）。
import { Badge, Mono, WriteOnly, CdsButton } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Text } from '../../components/ui/typography'
import { NAME_MIN_WIDTH } from '../../components/list'
import type { StorageClassInfo } from '../../api/types'
import { NameCell } from '../../components/resource/resourceParts'

export function ScTable({
  rows,
  isInitialLoading,
  busy,
  onSetDefault,
}: {
  rows: StorageClassInfo[]
  isInitialLoading: boolean
  busy: boolean
  onSetDefault: (name: string) => void
}) {
  const columns: DataColumn<StorageClassInfo>[] = [
    {
      key: 'name',
      title: '名称',
      width: 260,
      minWidth: NAME_MIN_WIDTH,
      fixed: 'left',
      render: (_, sc) => (
        <NameCell name={sc.name} color="var(--cds-info)" suffix={sc.is_default && <Tag tone="success">默认</Tag>} />
      ),
    },
    {
      key: 'provisioner',
      title: '制备器 Provisioner',
      minWidth: 280,
      render: (_, sc) => (
        <span className="block truncate text-[var(--cds-text-secondary)]">
          <Mono style={{ fontSize: 12 }}>{sc.provisioner}</Mono>
        </span>
      ),
    },
    {
      key: 'reclaim',
      title: '回收策略',
      width: 120,
      render: (_, sc) => <Badge status={sc.reclaim_policy === 'Retain' ? 'ready' : 'pending'}>{sc.reclaim_policy}</Badge>,
    },
    {
      key: 'default',
      title: '默认',
      width: 100,
      align: 'center',
      render: (_, sc) =>
        sc.is_default ? <Tag tone="info">默认类</Tag> : <span className="font-semibold text-[var(--cds-text-tertiary)]">—</span>,
    },
    {
      key: 'actions',
      title: '操作',
      width: 120,
      align: 'center',
      fixed: 'right',
      render: (_, sc) => (
        <WriteOnly>
          {sc.is_default ? (
            <Text type="secondary" size="footnote">
              当前默认
            </Text>
          ) : (
            // xs 按钮（24px）高于一行正文：放进 1lh 高的容器，上下各溢出 2px 而不撑高表格行（同 RowActions）
            <span className="inline-flex h-[1lh] items-center align-top">
              <CdsButton size="xs" variant="secondary" disabled={busy} onClick={() => onSetDefault(sc.name)}>
                设为默认
              </CdsButton>
            </span>
          )}
        </WriteOnly>
      ),
    },
  ]
  return (
    <DataTable<StorageClassInfo>
      columns={columns}
      data={rows}
      rowKey="name"
      pagination={false}
      tableLayout="fixed"
      isInitialLoading={isInitialLoading}
      scroll={{ x: NAME_MIN_WIDTH + 280 + 120 + 100 + 120 }}
    />
  )
}
