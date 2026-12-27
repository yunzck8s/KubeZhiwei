import { Network, Radar, RefreshCw, Boxes, Share2 } from 'lucide-react'
import { ListCard } from '../components/list'
import { CdsButton, ErrorState, PageHeader, SegmentedControl, SkeletonBlock, SplitWorkbench } from '../components/ui'
import { SimpleTooltip } from '../components/ui/tooltip'
import { ApmTimeRangeBar, CorootDisconnectedCard } from './apm/ApmToolbarExtras'
import { IsolatedServicesSheet } from './apm/IsolatedServicesSheet'
import { ServiceMapCanvas2D } from './apm/ServiceMapCanvas2D'
import { ServiceMapColumnsView } from './apm/ServiceMapColumnsView'
import { ServiceMapDetailPane, ServiceMapRightTitle } from './apm/ServiceMapDetail'
import { ServiceMapEgoView } from './apm/ServiceMapEgoView'
import { ServiceMapGroupView } from './apm/ServiceMapGroupView'
import { ServiceMapToolbar } from './apm/ServiceMapToolbar'
import type { MapExploreMode } from './apm/serviceMapGrouping'
import type { MapViewMode } from './apm/serviceMapPageModel'
import { useServiceMapModel } from './apm/useServiceMapModel'
import '../styles/apm.css'

export function ServiceMap() {
  const m = useServiceMapModel()
  const { mapApi, subgraph, selectedNodeId } = m

  const leftPane =
    m.effectiveExploreMode === 'group' && m.groupGraph ? (
      <ServiceMapGroupView m={m} />
    ) : m.effectiveExploreMode === 'ego' && m.egoSubgraph ? (
      <ServiceMapEgoView m={m} />
    ) : m.effectiveViewMode === 'columns' ? (
      <ServiceMapColumnsView
        nodes={subgraph.nodes}
        edges={subgraph.edges}
        selectedNodeId={selectedNodeId}
        flyToRequest={m.flyToRequest}
        blastMode={m.blastMode}
        resolvedTheme={m.resolvedTheme}
        onSelectNode={(id) => m.selectMapNode(id)}
        onDoubleClickNode={(id) => m.enterEgoFocus(id, 1)}
      />
    ) : (
      <ServiceMapCanvas2D
        cluster={m.effectiveClusterKey}
        fitKey={m.fitKey}
        nodes={subgraph.nodes}
        edges={subgraph.edges}
        selectedNodeId={selectedNodeId}
        flyToRequest={m.flyToRequest}
        blastMode={m.blastMode}
        resolvedTheme={m.resolvedTheme}
        onSelectNode={(id) => m.selectMapNode(id)}
        onDoubleClickNode={(id) => m.enterEgoFocus(id, 1)}
      />
    )

  return (
    <div className="cds-page-enter">
      <PageHeader
        title="服务地图"
        right={
          <div className="flex flex-wrap items-center gap-2">
            <SegmentedControl<MapExploreMode>
              size="sm"
              value={m.effectiveExploreMode}
              onChange={(mode) => {
                if (mode === 'ego') {
                  const targetId = selectedNodeId || subgraph.nodes[0]?.id || ''
                  if (targetId) m.enterEgoFocus(targetId, 1)
                  return
                }
                m.setEgoState(null)
                m.setManualExploreMode(mode)
              }}
              options={[
                { value: 'group', label: 'L1 分组聚合', icon: <Boxes size={13} aria-hidden="true" /> },
                {
                  value: 'ego',
                  label: 'L2 聚焦邻域',
                  icon: <Share2 size={13} aria-hidden="true" />,
                  disabled: !m.egoState && !selectedNodeId && subgraph.nodes.length === 0,
                },
                { value: 'canvas', label: 'L3 全景拓扑', icon: <Radar size={13} aria-hidden="true" /> },
              ]}
            />
            {m.effectiveExploreMode === 'canvas' && (
              <SegmentedControl<MapViewMode>
                size="sm"
                value={m.effectiveViewMode}
                onChange={m.setManualViewMode}
                options={[
                  { value: 'columns', label: '分层列', icon: <Network size={13} aria-hidden="true" /> },
                  { value: 'canvas2d', label: '2D 画布', icon: <Radar size={13} aria-hidden="true" /> },
                ]}
              />
            )}
            <ApmTimeRangeBar value={m.timePreset} onChange={m.handleTimeChange} />
            <SimpleTooltip title="强制重新拉取集群拓扑">
              <CdsButton
                size="icon"
                variant="secondary"
                aria-label="刷新服务拓扑"
                icon={<RefreshCw size={14} aria-hidden="true" className={mapApi.loading ? 'animate-spin motion-reduce:animate-none' : undefined} />}
                onClick={() => m.setForceRefreshSeq((s) => s + 1)}
              />
            </SimpleTooltip>
          </div>
        }
      />

      {mapApi.error && <ErrorState message={mapApi.error} retry={mapApi.retry} retryingInSec={mapApi.retryingInSec} retryAttempt={mapApi.retryAttempt} />}

      {m.metricsMissing ? (
        <CorootDisconnectedCard
          status={{
            cluster: m.cluster,
            connected: false,
            metricsReady: false,
            clickhouseReady: mapApi.data?.clickhouseReady ?? false,
            profileIngestUrl: 'http://kubea-service.default.svc:19191/v1/profiles',
            nodeAgentNodes: 0,
            applicationsCount: 0,
            projects: [],
            error: mapApi.data?.metricsError,
          }}
          onRetry={() => m.setForceRefreshSeq((s) => s + 1)}
        />
      ) : (
        <ListCard>
          <ServiceMapToolbar m={m} />
          <div className="h-[calc(100vh-178px)] min-h-[480px]">
            {m.isInitialLoading ? (
              <div className="px-7 py-[42px]">
                <SkeletonBlock rows={6} label="正在合成实时服务调用拓扑…" />
              </div>
            ) : (
              <SplitWorkbench
                storageKey="kubea_apm_service_map_split"
                defaultRightRatio={0.34}
                minLeftWidth={440}
                minRightWidth={320}
                fullHeight
                rightOpen={Boolean(m.selectedNode || m.selectedGroup)}
                onRightOpenChange={(open) => {
                  if (!open) {
                    m.selectMapNode('')
                    m.setSelectedGroupId('')
                  }
                }}
                rightTitle={<ServiceMapRightTitle m={m} />}
                leftPane={leftPane}
                rightPane={<ServiceMapDetailPane m={m} />}
              />
            )}
          </div>
        </ListCard>
      )}

      <IsolatedServicesSheet m={m} />
    </div>
  )
}
