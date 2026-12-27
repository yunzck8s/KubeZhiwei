import { Suspense, lazy, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import * as yaml from 'js-yaml'
import { isReadonly } from '../../api/auth'
import { applyNodeYaml, getEvents } from '../../api/k8s'
import type { EventItem, NodeDetail } from '../../api/types'
import { CdsButton, ErrorState, Mono, Spinner, WriteOnly } from '../../components/ui'
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { useMessage } from '../../components/ui/use-message'
import { useOptionalAuth } from '../../context/AuthContext'
import { useApi } from '../../hooks/useApi'
import { EventsTab } from '../workload-detail/RuntimeDiagTabs'
import { normalizeResourceForYaml } from '../workloads/podActionsModel'
import { matchNodeEvent } from './nodeActionsModel'

const YamlEditor = lazy(() => import('../../components/YamlEditor'))

export function NodeEventsDrawer({
  nodeName,
  cluster,
  onClose,
}: {
  nodeName: string
  cluster: string
  onClose: () => void
}) {
  const navigate = useNavigate()
  const resetKey = `${cluster}/node-events/${nodeName}`
  const events = useApi(() => getEvents({ cluster }, 200), [cluster, nodeName], { resetKey })
  const matchedEvents = useMemo(
    () => ((events.data?.items ?? []) as EventItem[]).filter((e) => matchNodeEvent(e, nodeName)),
    [events.data, nodeName],
  )

  return (
    <Sheet open onOpenChange={(next) => { if (!next) onClose() }}>
      <SheetContent width={640}>
        <SheetHeader
          extra={
            <CdsButton
              size="sm"
              onClick={() => {
                onClose()
                navigate(`/nodes/${encodeURIComponent(nodeName)}?tab=events`)
              }}
            >
              进入详情页 ↗
            </CdsButton>
          }
        >
          <SheetTitle>节点事件</SheetTitle>
          <SheetDescription>Node · {nodeName}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          {events.error && !events.data ? (
            <ErrorState message={events.error} />
          ) : (
            <EventsTab events={matchedEvents} loading={events.loading && !events.data} />
          )}
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}

export function NodeYamlDrawer({
  node,
  cluster,
  onClose,
  onApplied,
}: {
  node: NodeDetail
  cluster: string
  onClose: () => void
  onApplied: () => void
}) {
  const message = useMessage()
  const auth = useOptionalAuth()
  const name = node.metadata?.name ?? ''
  const canApply = auth?.me
    ? auth.canAccess('cluster.node.write', { cluster, scopeLevel: 'cluster' })
    : !isReadonly()

  const baseline = useMemo(() => {
    const normalized = normalizeResourceForYaml(node, { apiVersion: 'v1', kind: 'Node' })
    try {
      return yaml.dump(normalized)
    } catch {
      return JSON.stringify(normalized, null, 2)
    }
  }, [node])

  const [draft, setDraft] = useState(baseline)
  const [saving, setSaving] = useState(false)

  async function save() {
    setSaving(true)
    try {
      await applyNodeYaml(name, draft, cluster)
      message.success('已应用节点 YAML')
      onApplied()
      onClose()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSaving(false)
    }
  }

  return (
    <Sheet open onOpenChange={(next) => { if (!next) onClose() }}>
      <SheetContent width={780}>
        <SheetHeader>
          <SheetTitle>{canApply ? '查看 / 编辑 YAML' : '查看 YAML'}</SheetTitle>
          <SheetDescription>Node · {name}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <div className="flex flex-wrap items-center justify-between gap-3" style={{ marginBottom: 12 }}>
            <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
              kubectl edit node · 建议通过专有入口调整标签、污点与调度状态
            </Mono>
            <WriteOnly perm="cluster.node.write" cluster={cluster} scopeLevel="cluster">
              <div className="flex gap-2">
                <CdsButton onClick={() => setDraft(baseline)}>重置</CdsButton>
                <CdsButton variant="primary" loading={saving} onClick={() => void save()}>
                  应用变更
                </CdsButton>
              </div>
            </WriteOnly>
          </div>
          <Suspense
            fallback={
              <div className="flex items-center justify-center" style={{ height: 520, background: 'var(--cds-surface-3)' }}>
                <Spinner size={26} />
              </div>
            }
          >
            <YamlEditor
              value={draft}
              originalValue={baseline}
              filename={`${name}.yaml`}
              readOnly={!canApply}
              onChange={setDraft}
              height={520}
            />
          </Suspense>
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}
