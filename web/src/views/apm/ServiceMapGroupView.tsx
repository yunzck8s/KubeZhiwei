import { useCallback, useEffect, useRef, useState } from 'react'
import { CdsButton, Dot, EmptyState, Mono, SegmentedControl } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { formatRps } from './apmModel'
import { corootStatusColor, corootStatusDotKind } from './apmStatus'
import { buildGroupSvgEdgePaths } from './serviceMapGrouping'
import type { GroupSvgEdgePath, MapGroupBy } from './serviceMapGrouping'
import { GROUP_ARROW_DEFS } from './serviceMapPageModel'
import type { ServiceMapModel } from './useServiceMapModel'

/** L1 分组聚合视图：分组卡片列 + 跨组链路 SVG。选中、悬停、下钻都走 useServiceMapModel。 */
export function ServiceMapGroupView({ m }: { m: ServiceMapModel }) {
  const { groupGraph } = m
  const [groupSvgPaths, setGroupSvgPaths] = useState<GroupSvgEdgePath[]>([])
  const groupStageRef = useRef<HTMLDivElement | null>(null)
  const groupCardElsRef = useRef<Map<string, HTMLDivElement>>(new Map())

  // 量出每张分组卡的位置，画跨组链路（卡片数量或容器尺寸变化时重算）
  const measureGroupEdges = useCallback(() => {
    const stage = groupStageRef.current
    if (!stage || !groupGraph) {
      setGroupSvgPaths([])
      return
    }
    const stageRect = stage.getBoundingClientRect()
    if (stageRect.width <= 0 || stageRect.height <= 0) return
    const rects = new Map<string, { left: number; right: number; centerY: number }>()
    for (const [id, el] of groupCardElsRef.current.entries()) {
      const r = el.getBoundingClientRect()
      rects.set(id, { left: r.left - stageRect.left, right: r.right - stageRect.left, centerY: r.top - stageRect.top + r.height / 2 })
    }
    setGroupSvgPaths(buildGroupSvgEdgePaths(groupGraph.edges, rects))
  }, [groupGraph])

  useEffect(() => {
    const stage = groupStageRef.current
    if (!stage || !groupGraph) return
    const raf = window.requestAnimationFrame(measureGroupEdges)
    const ro = new ResizeObserver(measureGroupEdges)
    ro.observe(stage)
    return () => {
      window.cancelAnimationFrame(raf)
      ro.disconnect()
    }
  }, [measureGroupEdges, groupGraph])

  if (!groupGraph) return null
  return (
    <div className="flex h-full flex-col bg-[var(--cds-surface-1)]">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b-[length:var(--cds-ring-hairline,1px)] border-b-[var(--cds-border-subtle)] bg-[var(--cds-surface-2)] px-4 py-2">
        <div className="flex items-center gap-2.5">
          <SegmentedControl<MapGroupBy>
            size="sm"
            value={m.groupBy}
            onChange={(v) => {
              m.setGroupBy(v)
              m.setSelectedGroupId('')
            }}
            options={[
              { value: 'namespace', label: '按 Namespace 分组' },
              { value: 'tier', label: '按架构层级 Tier 分组' },
            ]}
          />
          <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
            {groupGraph.groups.length} 个分组 · {m.subgraph.nodes.length} 个连通服务 · {groupGraph.edges.length} 条跨组链路
          </Mono>
        </div>
        <CdsButton size="sm" variant="tinted" onClick={() => m.setManualExploreMode('canvas')}>
          展开全部服务画布
        </CdsButton>
      </div>

      <div className="flex-1 overflow-auto px-5 py-[18px]">
        {groupGraph.groups.length === 0 ? (
          <EmptyState variant="workload" title="当前筛选条件下暂无分组" hint="可尝试放宽 RPS 阈值或开启外部端点/监控组件。" />
        ) : (
          <div ref={groupStageRef} className="relative inline-flex min-w-full items-start gap-14">
            {groupSvgPaths.length > 0 && (
              <svg aria-hidden="true" className="pointer-events-none absolute inset-0 z-[1] size-full overflow-visible">
                <defs>
                  {GROUP_ARROW_DEFS.map((d) => (
                    <marker key={d.id} id={d.id} viewBox="0 0 8 8" refX="7" refY="4" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
                      <path d="M 0 1.2 L 7 4 L 0 6.8 z" fill={d.fill} />
                    </marker>
                  ))}
                </defs>
                {groupSvgPaths.map((gp) => {
                  const focusGrp = m.hoveredGroupId || m.selectedGroupId
                  const isLinked = Boolean(focusGrp) && (gp.source === focusGrp || gp.target === focusGrp)
                  const isErr = gp.status === 'critical'
                  const isWarn = gp.status === 'warning'
                  const stroke = isErr ? 'var(--cds-error)' : isWarn ? 'var(--cds-warning)' : isLinked ? 'var(--cds-interact)' : 'var(--cds-border-strong)'
                  const marker = isErr ? 'url(#cds-grp-arrow-err)' : isWarn ? 'url(#cds-grp-arrow-warn)' : isLinked ? 'url(#cds-grp-arrow-interact)' : 'url(#cds-grp-arrow-muted)'
                  return (
                    <path
                      key={gp.id}
                      d={gp.d}
                      fill="none"
                      stroke={stroke}
                      strokeWidth={isLinked ? 2.2 : isErr || isWarn ? 1.8 : 1.3}
                      strokeOpacity={focusGrp ? (isLinked ? 0.92 : 0.14) : isErr || isWarn ? 0.85 : 0.45}
                      markerEnd={marker}
                    />
                  )
                })}
              </svg>
            )}
            {m.groupColumnsList.map((col) => (
              <div key={col.key} className="relative z-[2] flex w-[264px] shrink-0 flex-col gap-2.5">
                <div className="flex items-center justify-between px-0.5">
                  <span className="text-caption font-semibold text-[var(--cds-text-tertiary)]">{col.title}</span>
                  <Mono style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>{col.groups.length}</Mono>
                </div>
                {col.groups.map((grp) => {
                  const isSel = grp.id === m.selectedGroupId
                  const isAlert = grp.status === 'critical' || grp.status === 'warning'
                  return (
                    <div
                      key={grp.id}
                      ref={(el) => {
                        if (el) groupCardElsRef.current.set(grp.id, el)
                        else groupCardElsRef.current.delete(grp.id)
                      }}
                      role="button"
                      tabIndex={0}
                      onMouseEnter={() => m.setHoveredGroupId(grp.id)}
                      onMouseLeave={() => m.setHoveredGroupId('')}
                      onClick={() => {
                        m.selectMapNode('')
                        m.setSelectedGroupId(isSel ? '' : grp.id)
                      }}
                      onDoubleClick={() => m.drillIntoGroup(grp)}
                      onKeyDown={(e) => {
                        if (e.key === 'Enter' || e.key === ' ') {
                          e.preventDefault()
                          m.setSelectedGroupId(grp.id)
                        }
                      }}
                      className="cursor-pointer rounded-cds px-3 py-2.5"
                      style={{
                        background: isSel ? 'var(--cds-surface-3)' : 'var(--cds-surface-2)',
                        boxShadow: isSel
                          ? 'inset 0 0 0 1.5px var(--cds-interact), var(--cds-panel-shadow)'
                          : isAlert
                            ? `inset 3px 0 0 0 ${corootStatusColor(grp.status)}, var(--cds-panel-shadow)`
                            : 'var(--cds-panel-shadow)',
                      }}
                    >
                      <div className="flex items-center justify-between gap-1.5">
                        <div className="flex min-w-0 items-center gap-1.5">
                          <Dot kind={corootStatusDotKind(grp.status)} />
                          <span className="truncate text-body font-semibold text-[var(--cds-text-primary)]">{grp.label}</span>
                        </div>
                        <Badge size="sm" className="tabular-nums">{grp.serviceCount} 服务</Badge>
                      </div>
                      <div className="mt-2 flex items-center justify-between gap-2">
                        <div className="flex gap-2 text-caption tabular-nums">
                          <span className="text-[var(--cds-success)]">正常 {grp.healthCounts.normal}</span>
                          {grp.healthCounts.warning > 0 && <span className="text-[var(--cds-warning)]">告警 {grp.healthCounts.warning}</span>}
                          {grp.healthCounts.critical > 0 && <span className="text-[var(--cds-error)]">严重 {grp.healthCounts.critical}</span>}
                        </div>
                        <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>
                          {grp.totalInboundRps > 0 ? formatRps(grp.totalInboundRps) : `内部 ${grp.internalEdgeCount} 边`}
                        </Mono>
                      </div>
                      <div className="mt-2 flex items-center justify-between">
                        <span className="text-caption text-[var(--cds-text-muted)]">双击或下钻展开</span>
                        <CdsButton
                          size="sm"
                          variant="tinted"
                          onClick={(e) => {
                            e.stopPropagation()
                            m.drillIntoGroup(grp)
                          }}
                        >
                          下钻
                        </CdsButton>
                      </div>
                    </div>
                  )
                })}
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  )
}
