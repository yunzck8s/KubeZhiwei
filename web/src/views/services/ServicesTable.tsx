// Service 列表表格：列定义 + DataTable（来自原 Services.tsx 的 svcColumns 与 <Table>）。
import { CopyButton, Mono } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { ACTION_WIDTH, AGE_WIDTH, AgeCell, NAME_MIN_WIDTH, NS_WIDTH, RowActions } from '../../components/list'
import type { Service } from '../../api/types'
import { NameCell } from '../../components/resource/resourceParts'
import { externalIpText, portsText, svcTypeTone } from './serviceModel'

const MONO_CLIP = 'block truncate'

export function ServicesTable({
  rows,
  isInitialLoading,
  showNs,
  busy,
  onDetail,
  onDelete,
}: {
  rows: Service[]
  isInitialLoading: boolean
  showNs: boolean
  busy: boolean
  onDetail: (s: { name: string; namespace: string }) => void
  onDelete: (s: { name: string; namespace: string }) => void
}) {
  const target = (s: Service) => ({ name: s.metadata?.name ?? '', namespace: s.metadata?.namespace ?? '' })
  const nsColumn: DataColumn<Service> = {
    key: 'namespace',
    title: '命名空间',
    width: NS_WIDTH,
    render: (_, s) => <Mono className="font-semibold" style={{ color: 'var(--cds-text-secondary)' }}>{s.metadata?.namespace}</Mono>,
  }
  const columns: DataColumn<Service>[] = [
    {
      key: 'name',
      title: '名称',
      width: 260,
      minWidth: NAME_MIN_WIDTH,
      fixed: 'left',
      render: (_, s) => <NameCell name={s.metadata?.name} color="var(--cds-interact)" />,
    },
    ...(showNs ? [nsColumn] : []),
    {
      key: 'type',
      title: '类型',
      width: 130,
      render: (_, s) => <Tag tone={svcTypeTone(s.spec?.type)}>{s.spec?.type ?? 'ClusterIP'}</Tag>,
    },
    {
      key: 'clusterIP',
      title: 'ClusterIP',
      width: 155,
      render: (_, s) => (
        <span className="cds-copy-trigger" style={{ gap: 4 }}>
          <Mono style={{ fontSize: 12 }}>{s.spec?.clusterIP ?? '—'}</Mono>
          {s.spec?.clusterIP && s.spec.clusterIP !== 'None' && <CopyButton text={s.spec.clusterIP} size="xxs" iconOnly revealOnHover />}
        </span>
      ),
    },
    {
      key: 'externalIP',
      title: '外部 IP',
      width: 150,
      render: (_, s) => (
        <span className={`${MONO_CLIP} text-[var(--cds-text-secondary)]`}>
          <Mono style={{ fontSize: 12 }}>{externalIpText(s)}</Mono>
        </span>
      ),
    },
    {
      key: 'ports',
      title: '端口',
      minWidth: 190,
      render: (_, s) => (
        <span className={`${MONO_CLIP} text-[var(--cds-text-secondary)]`}>
          <Mono style={{ fontSize: 12 }}>{portsText(s)}</Mono>
        </span>
      ),
    },
    {
      key: 'age',
      title: '运行时长',
      width: AGE_WIDTH,
      align: 'right',
      className: 'cds-col-optional',
      render: (_, s) => <AgeCell ts={s.metadata?.creationTimestamp} />,
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      fixed: 'right',
      render: (_, s) => (
        // 阻止冒泡：避免点击 ⋮ 触发行点击打开详情抽屉
        <span onClick={(e) => e.stopPropagation()}>
          <RowActions
            items={[
              { key: 'detail', label: '详情', onClick: () => onDetail(target(s)) },
              'divider',
              { key: 'delete', label: '删除', danger: true, disabled: busy, onClick: () => onDelete(target(s)) },
            ]}
          />
        </span>
      ),
    },
  ]
  return (
    <DataTable<Service>
      columns={columns}
      data={rows}
      rowKey={(s) => (s.metadata ? `${s.metadata.namespace}/${s.metadata.name}` : String((s as { name?: string }).name ?? ''))}
      pagination={false}
      tableLayout="fixed"
      isInitialLoading={isInitialLoading}
      scroll={{ x: NAME_MIN_WIDTH + (showNs ? NS_WIDTH : 0) + 130 + 140 + 150 + 190 + AGE_WIDTH + ACTION_WIDTH }}
      onRow={(s) => ({ onClick: () => onDetail(target(s)), style: { cursor: 'pointer' } })}
    />
  )
}
