// PVC 标签页：列定义 + DataTable（来自原 Storage.tsx 的 pvcColumns / PVC 分支）。
import { Badge, Mono } from '../../components/ui'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { ACTION_WIDTH, AGE_WIDTH, AgeCell, NAME_MIN_WIDTH, NS_WIDTH, RowActions } from '../../components/list'
import type { PersistentVolumeClaim } from '../../api/types'
import { NameCell } from '../../components/resource/resourceParts'

const CLIP = 'block truncate'

type PvcTarget = { name: string; namespace: string }

export function PvcTable({
  rows,
  isInitialLoading,
  showNs,
  busy,
  onDetail,
  onExpand,
  onDelete,
}: {
  rows: PersistentVolumeClaim[]
  isInitialLoading: boolean
  showNs: boolean
  busy: boolean
  onDetail: (t: PvcTarget) => void
  onExpand: (t: PvcTarget & { currentStorage: string }) => void
  onDelete: (t: PvcTarget) => void
}) {
  const target = (pvc: PersistentVolumeClaim): PvcTarget => ({ name: pvc.metadata?.name ?? '', namespace: pvc.metadata?.namespace ?? '' })
  const nsColumn: DataColumn<PersistentVolumeClaim> = {
    key: 'namespace',
    title: '命名空间',
    width: NS_WIDTH,
    render: (_, pvc) => <Mono className="font-semibold" style={{ color: 'var(--cds-text-tertiary)' }}>{pvc.metadata?.namespace}</Mono>,
  }
  const columns: DataColumn<PersistentVolumeClaim>[] = [
    {
      key: 'name',
      title: '名称',
      width: 260,
      minWidth: NAME_MIN_WIDTH,
      fixed: 'left',
      render: (_, pvc) => <NameCell name={pvc.metadata?.name} color="var(--cds-info)" />,
    },
    ...(showNs ? [nsColumn] : []),
    {
      key: 'phase',
      title: '状态',
      width: 110,
      render: (_, pvc) => <Badge status={pvc.status?.phase ?? ''}>{pvc.status?.phase ?? '—'}</Badge>,
    },
    {
      key: 'volume',
      title: '绑定卷',
      minWidth: 210,
      render: (_, pvc) => (
        <span className={`${CLIP} text-[var(--cds-text-tertiary)]`}>
          <Mono style={{ fontSize: 11 }}>{pvc.spec?.volumeName ?? '—'}</Mono>
        </span>
      ),
    },
    {
      key: 'capacity',
      title: '容量',
      width: 90,
      align: 'right',
      render: (_, pvc) => pvc.status?.capacity?.storage ?? pvc.spec?.resources?.requests?.storage ?? '—',
    },
    {
      key: 'accessModes',
      title: '访问模式',
      width: 120,
      render: (_, pvc) => <Mono style={{ fontSize: 12 }}>{(pvc.spec?.accessModes ?? []).join(',') || '—'}</Mono>,
    },
    {
      key: 'storageClass',
      title: 'StorageClass',
      width: 150,
      render: (_, pvc) => (
        <span className="text-[var(--cds-info)]">
          <Mono style={{ fontSize: 12 }}>{pvc.spec?.storageClassName ?? '—'}</Mono>
        </span>
      ),
    },
    {
      key: 'age',
      title: '运行时长',
      width: AGE_WIDTH,
      align: 'right',
      className: 'cds-col-optional',
      render: (_, pvc) => <AgeCell ts={pvc.metadata?.creationTimestamp} />,
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      fixed: 'right',
      render: (_, pvc) => {
        const curCap = pvc.spec?.resources?.requests?.storage ?? pvc.status?.capacity?.storage ?? '10Gi'
        return (
          <span onClick={(e) => e.stopPropagation()}>
            <RowActions
              items={[
                { key: 'detail', label: '详情', onClick: () => onDetail(target(pvc)) },
                { key: 'expand', label: '扩容', disabled: busy, onClick: () => onExpand({ ...target(pvc), currentStorage: curCap }) },
                'divider',
                { key: 'delete', label: '删除', danger: true, disabled: busy, onClick: () => onDelete(target(pvc)) },
              ]}
            />
          </span>
        )
      },
    },
  ]
  return (
    <DataTable<PersistentVolumeClaim>
      columns={columns}
      data={rows}
      rowKey={(pvc) => (pvc.metadata ? `${pvc.metadata.namespace}/${pvc.metadata.name}` : String((pvc as { name?: string }).name ?? ''))}
      pagination={false}
      tableLayout="fixed"
      isInitialLoading={isInitialLoading}
      scroll={{ x: NAME_MIN_WIDTH + (showNs ? NS_WIDTH : 0) + 110 + 210 + 90 + 120 + 150 + AGE_WIDTH + ACTION_WIDTH }}
      onRow={(pvc) => ({ onClick: () => onDetail(target(pvc)), style: { cursor: 'pointer' } })}
    />
  )
}
