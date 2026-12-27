// PVC 详情抽屉：基本属性 / 挂载 Pod / 关联事件 + YAML 编辑（来自原 Storage.tsx 的 PvcDetailDrawer）。
import { useState } from 'react'
import { Dot, Mono } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { Text } from '../../components/ui/typography'
import { getEvents, getPVCDetail } from '../../api/k8s'
import type { EventItem } from '../../api/types'
import { useApi } from '../../hooks/useApi'
import { age, formatDateTimeWithAge } from '../../lib/format'
import { DetailRows, DrawerFrame, DrawerSection, YamlEditPane } from '../../components/resource/resourceParts'
import { useYamlDraft } from '../../hooks/useYamlDraft'
import { useYamlSave } from '../../hooks/useYamlSave'

export function PvcDetailDrawer({
  name,
  namespace,
  cluster,
  onNavigatePod,
  onSaved,
}: {
  name: string
  namespace: string
  cluster: string
  onNavigatePod: (podName: string) => void
  onSaved: () => void
}) {
  const [tick, setTick] = useState(0)
  const detail = useApi(() => getPVCDetail(name, namespace, cluster), [name, namespace, cluster, tick], {
    resetKey: `${cluster}/${namespace}/${name}`,
  })
  const events = useApi(() => getEvents({ cluster, namespace }, 200), [cluster, namespace, tick])
  const [tab, setTab] = useState<'detail' | 'yaml'>('detail')

  const pvc = detail.data?.pvc ?? null
  const mountedPods = detail.data?.mountedPods ?? []
  const yamlDraft = useYamlDraft(pvc)
  const { saving, save } = useYamlSave({
    cluster,
    draft: yamlDraft.draft,
    onApplied: () => {
      setTick((t) => t + 1)
      onSaved()
    },
  })

  const relatedEvents = ((events.data?.items ?? []) as EventItem[]).filter(
    (e) => e.object === `PersistentVolumeClaim/${name}` || e.object?.includes(name),
  )

  return (
    <div>
      <DrawerFrame
        loading={detail.loading}
        error={detail.error}
        hasData={Boolean(detail.data)}
        found={Boolean(pvc)}
        emptyTitle="PVC 不存在或已被删除"
        tab={tab}
        onTab={setTab}
        detailView={
          pvc && (
            <>
              <div>
                <DrawerSection>基本属性</DrawerSection>
                <DetailRows
                  rows={[
                    ['命名空间', namespace],
                    ['状态', pvc.status?.phase ?? '—'],
                    ['申请容量', pvc.spec?.resources?.requests?.storage ?? '—'],
                    ['实际容量', pvc.status?.capacity?.storage ?? '—'],
                    ['访问模式', (pvc.spec?.accessModes ?? []).join(', ') || '—'],
                    ['StorageClass', pvc.spec?.storageClassName ?? '—'],
                    ['绑定 PV', pvc.spec?.volumeName ?? '—'],
                    ['创建时间', formatDateTimeWithAge(pvc.metadata?.creationTimestamp)],
                  ]}
                />
              </div>

              <div>
                <DrawerSection>挂载此 PVC 的 Pod（{mountedPods.length}）</DrawerSection>
                {mountedPods.length === 0 ? (
                  <Text type="secondary" size="footnote">
                    当前无 Pod 挂载此 PVC
                  </Text>
                ) : (
                  <div className="flex flex-wrap gap-2">
                    {mountedPods.map((podName) => (
                      <Tag key={podName} tone="info" className="px-2.5" onClick={() => onNavigatePod(podName)}>
                        <Mono style={{ fontSize: 12 }}>{podName}</Mono>
                      </Tag>
                    ))}
                  </div>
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
