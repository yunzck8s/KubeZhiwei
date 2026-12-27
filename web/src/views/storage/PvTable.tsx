// PV 标签页：列定义 + DataTable（来自原 Storage.tsx 的 pvColumns / PV 分支）。
import { Badge, Mono } from '../../components/ui'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { ACTION_WIDTH, AGE_WIDTH, AgeCell, NAME_MIN_WIDTH, RowActions } from '../../components/list'
import type { PersistentVolume } from '../../api/types'
import { NameCell } from '../../components/resource/resourceParts'

const CLIP = 'block truncate'

export function PvTable({
  rows,
  isInitialLoading,
  busy,
  onDetail,
  onDelete,
}: {
  rows: PersistentVolume[]
  isInitialLoading: boolean
  busy: boolean
  onDetail: (name: string) => void
  onDelete: (name: string) => void
}) {
  const columns: DataColumn<PersistentVolume>[] = [
    {
      key: 'name',
      title: '名称',
      width: 260,
      minWidth: NAME_MIN_WIDTH,
      fixed: 'left',
      render: (_, pv) => <NameCell name={pv.metadata?.name} color="var(--cds-info)" />,
    },
    { key: 'capacity', title: '容量', width: 90, align: 'right', render: (_, pv) => pv.spec?.capacity?.storage ?? '—' },
    {
      key: 'accessModes',
      title: '访问模式',
      width: 120,
      render: (_, pv) => <Mono style={{ fontSize: 12 }}>{(pv.spec?.accessModes ?? []).join(',') || '—'}</Mono>,
    },
    { key: 'reclaim', title: '回收', width: 90, render: (_, pv) => pv.spec?.persistentVolumeReclaimPolicy ?? '—' },
    {
      key: 'phase',
      title: '状态',
      width: 110,
      render: (_, pv) => <Badge status={pv.status?.phase ?? ''}>{pv.status?.phase ?? '—'}</Badge>,
    },
    {
      key: 'storageClass',
      title: 'StorageClass',
      width: 150,
      render: (_, pv) => (
        <span className="text-[var(--cds-info)]">
          <Mono style={{ fontSize: 12 }}>{pv.spec?.storageClassName ?? '—'}</Mono>
        </span>
      ),
    },
    {
      key: 'claim',
      title: '绑定声明',
      minWidth: 210,
      render: (_, pv) => (
        <span className={`${CLIP} text-[var(--cds-text-tertiary)]`}>
          <Mono style={{ fontSize: 11 }}>{pv.spec?.claimRef ? `${pv.spec.claimRef.namespace}/${pv.spec.claimRef.name}` : '—'}</Mono>
        </span>
      ),
    },
    {
      key: 'age',
      title: '运行时长',
      width: AGE_WIDTH,
      align: 'right',
      className: 'cds-col-optional',
      render: (_, pv) => <AgeCell ts={pv.metadata?.creationTimestamp} />,
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      fixed: 'right',
      render: (_, pv) => {
        const pvName = pv.metadata?.name ?? ''
        const isBound = pv.status?.phase === 'Bound'
        return (
          <span onClick={(e) => e.stopPropagation()}>
            <RowActions
              items={[
                { key: 'detail', label: '详情', onClick: () => onDetail(pvName) },
                'divider',
                {
                  key: 'delete',
                  label: isBound ? '删除（已绑定禁删）' : '删除',
                  danger: true,
                  disabled: busy || isBound,
                  onClick: () => onDelete(pvName),
                },
              ]}
            />
          </span>
        )
      },
    },
  ]
  return (
    <DataTable<PersistentVolume>
      columns={columns}
      data={rows}
      rowKey={(pv) => pv.metadata?.name ?? String((pv as { name?: string }).name ?? '')}
      pagination={false}
      tableLayout="fixed"
      isInitialLoading={isInitialLoading}
      scroll={{ x: NAME_MIN_WIDTH + 90 + 120 + 90 + 110 + 150 + 210 + AGE_WIDTH + ACTION_WIDTH }}
      onRow={(pv) => ({ onClick: () => onDetail(pv.metadata?.name ?? ''), style: { cursor: 'pointer' } })}
    />
  )
}
