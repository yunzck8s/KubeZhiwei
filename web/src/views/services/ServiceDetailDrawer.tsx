// Service 详情抽屉：元数据 / Selector / 端口 / Endpoints + YAML 编辑（来自原 Services.tsx 的 ServiceDetailDrawer 与 EndpointsView）。
import { useState } from 'react'
import { Badge, Dot, EmptyState, Mono } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Text } from '../../components/ui/typography'
import { getServiceDetail } from '../../api/k8s'
import type { Endpoints } from '../../api/types'
import { useApi } from '../../hooks/useApi'
import { DetailRows, DrawerFrame, DrawerSection, SubLabel, YamlEditPane } from '../../components/resource/resourceParts'
import { useYamlDraft } from '../../hooks/useYamlDraft'
import { useYamlSave } from '../../hooks/useYamlSave'
import { formatDateTimeWithAge } from '../../lib/format'
import { externalIpText } from './serviceModel'
import type { SvcPort } from './serviceModel'

const PORT_COLUMNS: DataColumn<SvcPort>[] = [
  { key: 'name', title: '名称', render: (_, p) => <Mono className="font-semibold">{p.name || '—'}</Mono> },
  { key: 'port', title: '端口', render: (_, p) => <Mono>{p.port ?? '—'}</Mono> },
  { key: 'targetPort', title: 'TargetPort', render: (_, p) => <Mono>{p.targetPort ?? '—'}</Mono> },
  { key: 'nodePort', title: 'NodePort', render: (_, p) => <Mono>{p.nodePort ?? '—'}</Mono> },
  { key: 'protocol', title: '协议', render: (_, p) => <Mono>{p.protocol ?? 'TCP'}</Mono> },
]

export function ServiceDetailDrawer({
  name,
  namespace,
  cluster,
  onSaved,
}: {
  name: string
  namespace: string
  cluster: string
  onSaved: () => void
}) {
  const [tick, setTick] = useState(0)
  const detail = useApi(() => getServiceDetail(name, namespace, cluster), [name, namespace, cluster, tick], {
    resetKey: `${cluster}/${namespace}/${name}`,
  })
  const [tab, setTab] = useState<'detail' | 'yaml'>('detail')

  const svc = detail.data?.service ?? null
  const eps = detail.data?.endpoints ?? null
  const yamlDraft = useYamlDraft(svc)
  const { saving, save } = useYamlSave({
    cluster,
    draft: yamlDraft.draft,
    onApplied: () => {
      setTick((t) => t + 1)
      onSaved()
    },
  })

  const labels = Object.entries(svc?.metadata?.labels ?? {})
  const selector = Object.entries(svc?.spec?.selector ?? {})
  const ports = svc?.spec?.ports ?? []

  return (
    <div>
      <DrawerFrame
        loading={detail.loading}
        error={detail.error}
        hasData={Boolean(detail.data)}
        found={Boolean(svc)}
        emptyTitle="Service 不存在或已被删除"
        tab={tab}
        onTab={setTab}
        detailView={
          svc && (
            <>
              <div>
                <DrawerSection>元数据</DrawerSection>
                <DetailRows
                  rows={[
                    ['命名空间', namespace],
                    ['创建时间', formatDateTimeWithAge(svc.metadata?.creationTimestamp)],
                    ['UID', svc.metadata?.uid ?? '—'],
                  ]}
                />
                <SubLabel>标签</SubLabel>
                <div className="flex flex-wrap gap-1.5">
                  {labels.length === 0 && (
                    <Text type="secondary" size="footnote">
                      无标签
                    </Text>
                  )}
                  {labels.map(([k, v]) => (
                    <Tag key={k} tone="info">
                      <Mono style={{ fontSize: 12 }}>
                        {k}={v}
                      </Mono>
                    </Tag>
                  ))}
                </div>
              </div>

              <div>
                <DrawerSection>规格</DrawerSection>
                <DetailRows
                  rows={[
                    ['类型', svc.spec?.type ?? 'ClusterIP'],
                    ['ClusterIP', svc.spec?.clusterIP ?? '—'],
                    ['外部 IP', externalIpText(svc)],
                  ]}
                />
                <SubLabel>Selector</SubLabel>
                <div className="flex flex-wrap gap-1.5">
                  {selector.length === 0 && (
                    <Text type="secondary" size="footnote">
                      无 Selector（Endpoints 需手动管理）
                    </Text>
                  )}
                  {selector.map(([k, v]) => (
                    <Tag key={k} tone="info">
                      <Mono style={{ fontSize: 12 }}>
                        {k}={v}
                      </Mono>
                    </Tag>
                  ))}
                </div>
              </div>

              <div>
                <DrawerSection>端口（{ports.length}）</DrawerSection>
                {ports.length === 0 ? (
                  <Text type="secondary" size="footnote">
                    未定义端口
                  </Text>
                ) : (
                  <DataTable<SvcPort>
                    size="small"
                    rowKey={(p) => `${p.name ?? ''}/${p.port}/${p.protocol ?? 'TCP'}`}
                    columns={PORT_COLUMNS}
                    data={ports}
                    pagination={false}
                  />
                )}
              </div>

              <div>
                <DrawerSection>Endpoints</DrawerSection>
                <EndpointsView endpoints={eps} />
              </div>
            </>
          )
        }
        yamlView={
          <YamlEditPane
            name={name}
            draft={yamlDraft.draft}
            baseline={yamlDraft.baseline}
            onChange={yamlDraft.setDraft}
            saving={saving}
            onSave={() => void save()}
            onReset={yamlDraft.reset}
          />
        }
      />
    </div>
  )
}

// Endpoints 地址列表：subset 按端口分组；addresses=就绪（绿），notReadyAddresses=未就绪（红）
function EndpointsView({ endpoints }: { endpoints: Endpoints | null }) {
  const subsets = endpoints?.subsets ?? []
  if (subsets.length === 0) return <EmptyState title="暂无 Endpoints" hint="没有匹配的后端 Pod，或后端 Pod 尚未就绪" />
  return (
    <div className="flex flex-col gap-2.5">
      {subsets.map((sub, si) => {
        const ports = sub.ports ?? []
        const portText = ports.length > 0 ? ports.map((p) => `${p.name ? `${p.name} · ` : ''}${p.port}/${p.protocol ?? 'TCP'}`).join('，') : '无端口'
        const rows = [
          ...(sub.addresses ?? []).map((a) => ({ ...a, ready: true })),
          ...(sub.notReadyAddresses ?? []).map((a) => ({ ...a, ready: false })),
        ]
        return (
          <div key={si} className="overflow-hidden rounded-cds-lg bg-[var(--cds-surface-3)]">
            <div
              className="px-3 py-2 text-caption font-medium text-[var(--cds-text-tertiary)]"
              style={{ borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}
            >
              端口：<Mono>{portText}</Mono>
            </div>
            {rows.length === 0 ? (
              <Text type="secondary" size="footnote" className="block px-3 py-2.5">
                该端口组下无地址
              </Text>
            ) : (
              rows.map((a, ai) => (
                <div
                  key={ai}
                  className="flex items-center gap-2.5 px-3 py-2"
                  style={{ borderTop: ai > 0 ? 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' : undefined }}
                >
                  <Dot color={a.ready ? 'var(--cds-success)' : 'var(--cds-error)'} />
                  <span className="min-w-0 flex-1">
                    <Mono className="font-medium" style={{ fontSize: 12, wordBreak: 'break-all' }}>
                      {ports.length > 0 ? ports.map((p) => `${a.ip}:${p.port}`).join(', ') : (a.ip ?? '—')}
                    </Mono>
                  </span>
                  {a.nodeName && (
                    <span className="text-[var(--cds-text-tertiary)]">
                      <Mono style={{ fontSize: 11 }}>{a.nodeName}</Mono>
                    </span>
                  )}
                  <Badge status={a.ready ? 'Ready' : 'NotReady'}>{a.ready ? 'Ready' : 'NotReady'}</Badge>
                </div>
              ))
            )}
          </div>
        )
      })}
    </div>
  )
}
