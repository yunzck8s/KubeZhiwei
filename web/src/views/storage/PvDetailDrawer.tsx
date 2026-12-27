// PV 详情抽屉：基本属性 + YAML 编辑（来自原 Storage.tsx 的 PvDetailDrawer）。
import { useState } from 'react'
import { getPVDetail } from '../../api/k8s'
import { useApi } from '../../hooks/useApi'
import { DetailRows, DrawerFrame, DrawerSection, YamlEditPane } from '../../components/resource/resourceParts'
import { useYamlDraft } from '../../hooks/useYamlDraft'
import { useYamlSave } from '../../hooks/useYamlSave'
import { formatDateTimeWithAge } from '../../lib/format'
import { pvVolumeSourceSummary } from './storageModel'

export function PvDetailDrawer({
  name,
  cluster,
  onSaved,
}: {
  name: string
  cluster: string
  onSaved: () => void
}) {
  const [tick, setTick] = useState(0)
  const detail = useApi(() => getPVDetail(name, cluster), [name, cluster, tick], {
    resetKey: `${cluster}/${name}`,
  })
  const [tab, setTab] = useState<'detail' | 'yaml'>('detail')

  const pv = detail.data ?? null
  const yamlDraft = useYamlDraft(pv)
  const { saving, save } = useYamlSave({
    cluster,
    draft: yamlDraft.draft,
    onApplied: () => {
      setTick((t) => t + 1)
      onSaved()
    },
  })

  return (
    <div>
      <DrawerFrame
        loading={detail.loading}
        error={detail.error}
        hasData={Boolean(detail.data)}
        found={Boolean(pv)}
        emptyTitle="PV 不存在或已被删除"
        tab={tab}
        onTab={setTab}
        detailView={
          pv && (
            <div>
              <DrawerSection>基本属性</DrawerSection>
              <DetailRows
                rows={[
                  ['状态', pv.status?.phase ?? '—'],
                  ['容量', pv.spec?.capacity?.storage ?? '—'],
                  ['访问模式', (pv.spec?.accessModes ?? []).join(', ') || '—'],
                  ['回收策略', pv.spec?.persistentVolumeReclaimPolicy ?? '—'],
                  ['StorageClass', pv.spec?.storageClassName ?? '—'],
                  ['绑定 PVC', pv.spec?.claimRef ? `${pv.spec.claimRef.namespace}/${pv.spec.claimRef.name}` : '—'],
                  ['卷源信息', pvVolumeSourceSummary(pv)],
                  ['创建时间', formatDateTimeWithAge(pv.metadata?.creationTimestamp)],
                ]}
              />
            </div>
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
