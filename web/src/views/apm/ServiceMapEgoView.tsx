import { ArrowLeft } from 'lucide-react'
import { CdsButton, Mono, SegmentedControl } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { ServiceMapColumnsView } from './ServiceMapColumnsView'
import type { ServiceMapModel } from './useServiceMapModel'

/** L2 聚焦邻域视图：顶栏（上一跳、跳数、退出）+ 以中心节点为准的分层列。 */
export function ServiceMapEgoView({ m }: { m: ServiceMapModel }) {
  const { egoSubgraph, egoState } = m
  if (!egoSubgraph) return null
  return (
    <div className="flex h-full flex-col">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b-[length:var(--cds-ring-hairline,1px)] border-b-[var(--cds-border-subtle)] bg-[var(--cds-surface-2)] px-3.5 py-2">
        <div className="flex flex-wrap items-center gap-2">
          {egoState && egoState.history.length > 0 && (
            <CdsButton size="sm" variant="secondary" icon={<ArrowLeft size={14} aria-hidden="true" />} onClick={m.popEgoHistory}>
              上一跳
            </CdsButton>
          )}
          <span className="text-footnote text-[var(--cds-text-tertiary)]">聚焦中心:</span>
          <Mono style={{ fontSize: 12, fontWeight: 600 }}>{m.nodesById.get(egoSubgraph.centerNodeId)?.name ?? egoSubgraph.centerNodeId}</Mono>
          <Badge size="sm" className="tabular-nums">
            ↑ {egoSubgraph.upstreamIds.size} 上游 · ↓ {egoSubgraph.downstreamIds.size} 下游
          </Badge>
        </div>
        <div className="flex items-center gap-2">
          <SegmentedControl<1 | 2>
            size="sm"
            value={egoSubgraph.hops}
            onChange={(hops) => m.enterEgoFocus(egoSubgraph.centerNodeId, hops)}
            options={[
              { value: 1, label: '聚焦 1 跳' },
              { value: 2, label: '聚焦 2 跳' },
            ]}
          />
          <CdsButton size="sm" variant="secondary" onClick={() => m.setEgoState(null)}>
            退出聚焦
          </CdsButton>
        </div>
      </div>
      <div className="min-h-0 flex-1">
        <ServiceMapColumnsView
          nodes={egoSubgraph.nodes}
          edges={egoSubgraph.edges}
          selectedNodeId={m.selectedNodeId}
          egoCenterId={egoSubgraph.centerNodeId}
          flyToRequest={m.flyToRequest}
          blastMode={m.blastMode}
          resolvedTheme={m.resolvedTheme}
          onSelectNode={(id) => m.selectMapNode(id)}
          onDoubleClickNode={(id) => m.enterEgoFocus(id, egoSubgraph.hops)}
        />
      </div>
    </div>
  )
}
