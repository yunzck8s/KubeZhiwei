// Ingress 详情抽屉：元数据 / IngressClass / TLS / 路由规则 / 关联事件 + YAML 编辑（来自原 Services.tsx 的 IngressDetailDrawer）。
import { useState } from 'react'
import { Dot, Mono } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Text } from '../../components/ui/typography'
import { getEvents, getIngressDetail } from '../../api/k8s'
import type { EventItem } from '../../api/types'
import { useApi } from '../../hooks/useApi'
import { age, formatDateTimeWithAge } from '../../lib/format'
import { DetailRows, DrawerFrame, DrawerSection, SubLabel, YamlEditPane } from '../../components/resource/resourceParts'
import { useYamlDraft } from '../../hooks/useYamlDraft'
import { useYamlSave } from '../../hooks/useYamlSave'

interface IngRuleRow {
  key: string
  host: string
  path: string
  pathType: string
  backend: string
}

const RULE_COLUMNS: DataColumn<IngRuleRow>[] = [
  { key: 'host', title: 'Host', render: (_, r) => <Mono className="font-semibold">{r.host}</Mono> },
  { key: 'path', title: 'Path', render: (_, r) => <Mono>{r.path}</Mono> },
  { key: 'pathType', title: '匹配类型', render: (_, r) => <Tag>{r.pathType}</Tag> },
  {
    key: 'backend',
    title: '后端 Service',
    render: (_, r) => <span className="text-[var(--cds-interact)]"><Mono>{r.backend}</Mono></span>,
  },
]

export function IngressDetailDrawer({
  name,
  namespace,
  defaultTab = 'detail',
  cluster,
  onSaved,
}: {
  name: string
  namespace: string
  defaultTab?: 'detail' | 'yaml'
  cluster: string
  onSaved: () => void
}) {
  const [tick, setTick] = useState(0)
  const detail = useApi(() => getIngressDetail(name, namespace, cluster), [name, namespace, cluster, tick], {
    resetKey: `${cluster}/${namespace}/${name}`,
  })
  const events = useApi(() => getEvents({ cluster, namespace }, 200), [cluster, namespace, tick])
  const [tab, setTab] = useState<'detail' | 'yaml'>(defaultTab)

  const ing = detail.data ?? null
  const yamlDraft = useYamlDraft(ing)
  const { saving, save } = useYamlSave({
    cluster,
    draft: yamlDraft.draft,
    onApplied: () => {
      setTick((t) => t + 1)
      onSaved()
    },
  })

  const labels = Object.entries(ing?.metadata?.labels ?? {})
  const annotations = Object.entries(ing?.metadata?.annotations ?? {})
  const tlsList = ing?.spec?.tls ?? []
  const ruleRows: IngRuleRow[] = []
  for (const [ri, r] of (ing?.spec?.rules ?? []).entries()) {
    const host = r.host || '*'
    const paths = r.http?.paths ?? []
    if (paths.length === 0) {
      ruleRows.push({ key: `${ri}-empty`, host, path: '—', pathType: '—', backend: '—' })
    } else {
      for (const [pi, p] of paths.entries()) {
        const svc = p.backend?.service
        const port = svc?.port?.number ?? svc?.port?.name
        ruleRows.push({
          key: `${ri}-${pi}`,
          host,
          path: p.path || '/',
          pathType: p.pathType || 'Prefix',
          backend: svc ? `${svc.name}:${port ?? ''}` : '—',
        })
      }
    }
  }

  const relatedEvents = ((events.data?.items ?? []) as EventItem[]).filter(
    (e) => e.object === `Ingress/${name}` || e.object?.includes(name),
  )

  return (
    <div>
      <DrawerFrame
        loading={detail.loading}
        error={detail.error}
        hasData={Boolean(detail.data)}
        found={Boolean(ing)}
        emptyTitle="Ingress 不存在或已被删除"
        tab={tab}
        onTab={setTab}
        detailView={
          ing && (
            <>
              <div>
                <DrawerSection>元数据</DrawerSection>
                <DetailRows
                  rows={[
                    ['命名空间', namespace],
                    ['IngressClass', ing.spec?.ingressClassName ?? 'default'],
                    ['创建时间', formatDateTimeWithAge(ing.metadata?.creationTimestamp)],
                    ['UID', ing.metadata?.uid ?? '—'],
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
                {annotations.length > 0 && (
                  <>
                    <SubLabel>注解</SubLabel>
                    <div className="flex flex-col gap-1">
                      {annotations.map(([k, v]) => (
                        <div key={k} className="rounded-cds bg-[var(--cds-surface-3)] px-2.5 py-1.5 text-footnote">
                          <span className="font-medium text-[var(--cds-text-secondary)]">
                            <Mono>{k}</Mono>
                          </span>
                          : <Mono style={{ wordBreak: 'break-all' }}>{v}</Mono>
                        </div>
                      ))}
                    </div>
                  </>
                )}
              </div>

              <div>
                <DrawerSection>TLS 证书（{tlsList.length}）</DrawerSection>
                {tlsList.length === 0 ? (
                  <Text type="secondary" size="footnote">
                    未配置 TLS
                  </Text>
                ) : (
                  <div className="flex flex-col gap-1.5">
                    {tlsList.map((t, ti) => (
                      <div key={ti} className="flex items-center justify-between gap-2 rounded-cds bg-[var(--cds-surface-3)] px-3 py-2">
                        <Mono className="font-medium" style={{ fontSize: 12 }}>{(t.hosts ?? []).join(', ') || '*'}</Mono>
                        <Tag tone="neutral">Secret: {t.secretName || '—'}</Tag>
                      </div>
                    ))}
                  </div>
                )}
              </div>

              <div>
                <DrawerSection>路由规则（{ruleRows.length}）</DrawerSection>
                {ruleRows.length === 0 ? (
                  <Text type="secondary" size="footnote">
                    未定义路由规则
                  </Text>
                ) : (
                  <DataTable<IngRuleRow> size="small" rowKey="key" columns={RULE_COLUMNS} data={ruleRows} pagination={false} />
                )}
              </div>

              <div>
                <DrawerSection>关联事件（{relatedEvents.length}）</DrawerSection>
                {relatedEvents.length === 0 ? (
                  <Text type="secondary" size="footnote">
                    暂无相关事件
                  </Text>
                ) : (
                  <div className="flex flex-col gap-1.5">
                    {relatedEvents.map((e, i) => (
                      <div key={i} className="flex items-start gap-2.5 rounded-cds bg-[var(--cds-surface-3)] px-2.5 py-2">
                        <Dot color={e.type === 'Warning' ? 'var(--cds-warning)' : 'var(--cds-success)'} />
                        <div className="min-w-0 flex-1">
                          <div className="flex items-center gap-2">
                            <Mono className="font-medium" style={{ fontSize: 12 }}>{e.reason}</Mono>
                            <Tag>×{e.count}</Tag>
                          </div>
                          <Text type="secondary" size="footnote" className="mt-0.5 block">
                            {e.message}
                          </Text>
                        </div>
                        <span className="text-[var(--cds-text-tertiary)]">
                          <Mono style={{ fontSize: 11 }}>{age(e.lastTimestamp)}</Mono>
                        </span>
                      </div>
                    ))}
                  </div>
                )}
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
