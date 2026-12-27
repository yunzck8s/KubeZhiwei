import type { ReactNode } from 'react'
import { useNavigate } from 'react-router-dom'
import { FileSearch, Layers, Share2 } from 'lucide-react'
import type { CorootMapEdge, CorootMapNode } from '../../api/coroot'
import { CdsButton, CdsMetaGrid, Dot, EmptyState, Mono } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { formatDurationMs, formatRps } from './apmModel'
import { corootStatusColor, corootStatusDotKind, corootStatusLabel } from './apmStatus'
import { TechIconBadge } from './TechIconBadge'
import type { ServiceMapModel } from './useServiceMapModel'

const SECTION_TITLE = 'mb-1.5 text-footnote font-semibold text-[var(--cds-text-secondary)]'
const SURFACE_ROW = 'flex items-center justify-between gap-2 rounded-cds bg-[var(--cds-surface-3)] px-2.5 py-[7px]'

type Peer = { peer: CorootMapNode; edge: CorootMapEdge }

function PeerList({
  m,
  title,
  emptyText,
  peers,
  showProtocols = false,
}: {
  m: ServiceMapModel
  title: string
  emptyText: string
  peers: Peer[]
  showProtocols?: boolean
}) {
  return (
    <div>
      <div className={SECTION_TITLE}>
        {title} ({peers.length})
      </div>
      {peers.length === 0 ? (
        <EmptyState variant="workload" title={emptyText} />
      ) : (
        <div className="flex flex-col gap-1.5">
          {peers.map(({ peer, edge }) => (
            <div key={edge.id} className={SURFACE_ROW}>
              <button
                type="button"
                onClick={() => m.selectMapNode(peer.id, true)}
                className="min-w-0 flex-1 cursor-pointer border-0 bg-transparent p-0 text-left"
              >
                <div className="flex min-w-0 items-center gap-1.5">
                  <Dot kind={corootStatusDotKind(peer.status)} />
                  <span className="truncate text-footnote font-medium text-[var(--cds-text-primary)]">{peer.name}</span>
                  {showProtocols && edge.protocols && edge.protocols.length > 0 && <Badge size="sm">{edge.protocols[0].toUpperCase()}</Badge>}
                </div>
                {peer.primaryEndpoint && (
                  <Mono title={peer.primaryEndpoint} style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', display: 'block', paddingLeft: 13, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                    {peer.primaryEndpoint}
                  </Mono>
                )}
              </button>
              <div className="flex shrink-0 items-center gap-1.5">
                <Mono style={{ fontSize: 11, color: edge.status === 'critical' || edge.status === 'warning' ? corootStatusColor(edge.status) : 'var(--cds-text-secondary)' }}>
                  {edge.rps ? formatRps(edge.rps) : edge.statsLabel || '连接'}
                  {edge.latencyMs ? ` · ${formatDurationMs(edge.latencyMs)}` : ''}
                </Mono>
                <SimpleTooltip title="以该服务为中心聚焦 1 跳">
                  <CdsButton
                    variant="ghost"
                    size="icon"
                    aria-label={`聚焦 ${peer.name}`}
                    icon={<Share2 size={14} aria-hidden="true" />}
                    onClick={() => m.enterEgoFocus(peer.id, m.egoState?.hops ?? 1)}
                  />
                </SimpleTooltip>
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

function NodeDetail({ m, node }: { m: ServiceMapModel; node: CorootMapNode }) {
  const navigate = useNavigate()
  const from = encodeURIComponent(m.timePreset)
  return (
    <div className="flex flex-col gap-3.5">
      <div className="flex flex-wrap gap-2">
        {!node.external && (
          <CdsButton size="sm" variant="primary" onClick={() => navigate(`/apm/applications/${encodeURIComponent(node.id)}?from=${from}`)}>
            打开应用巡检详情
          </CdsButton>
        )}
        <CdsButton size="sm" variant="tinted" icon={<Share2 size={14} aria-hidden="true" />} onClick={() => m.enterEgoFocus(node.id, 1)}>
          聚焦 1 跳
        </CdsButton>
        <CdsButton size="sm" variant="tinted" onClick={() => m.enterEgoFocus(node.id, 2)}>
          聚焦 2 跳
        </CdsButton>
        <CdsButton size="sm" variant="secondary" onClick={() => navigate(`/apm/traces?service=${encodeURIComponent(node.name)}&from=${from}`)}>
          查看调用链
        </CdsButton>
        {m.selectedNodeLogsHref && (
          <CdsButton size="sm" variant="secondary" icon={<FileSearch size={14} aria-hidden="true" />} onClick={() => navigate(m.selectedNodeLogsHref!)}>
            容器日志
          </CdsButton>
        )}
        {node.kubeaRef?.route && (
          <CdsButton size="sm" variant="secondary" icon={<Layers size={14} aria-hidden="true" />} onClick={() => navigate(node.kubeaRef!.route)}>
            K8s 负载
          </CdsButton>
        )}
      </div>

      <CdsMetaGrid
        size="sm"
        columns={2}
        items={[
          {
            key: 'endpoint',
            label: '服务端点 / 实例 IP',
            span: 2,
            mono: true,
            copyText: node.primaryEndpoint || undefined,
            value: node.primaryEndpoint
              ? node.ips && node.ips.length > 1
                ? `${node.primaryEndpoint}（实例 IP: ${node.ips.slice(0, 3).join(', ')}${node.ips.length > 3 ? ` 等 ${node.ips.length} 个` : ''}）`
                : node.primaryEndpoint
              : '—',
          },
          {
            key: 'ns',
            label: '命名空间 / 类型',
            value: node.external ? '外部域名端点' : `${node.namespace || '集群级'} · ${node.kind}`,
          },
          {
            key: 'replicas',
            label: '就绪实例',
            mono: true,
            value: node.desiredReplicas && node.desiredReplicas > 0 ? `${node.readyInstances ?? 0} / ${node.desiredReplicas}` : node.external ? '外部服务' : '—',
          },
          {
            key: 'rps',
            label: '入站吞吐 (RPS)',
            mono: true,
            value: node.inboundRps && node.inboundRps > 0 ? formatRps(node.inboundRps) : '0 rps',
          },
          {
            key: 'lat',
            label: 'P95 响应延迟 / 错误率',
            mono: true,
            value: `${node.p95LatencyMs && node.p95LatencyMs > 0 ? formatDurationMs(node.p95LatencyMs) : '—'} · ${(node.errorRatePct ?? 0).toFixed(2)}%`,
          },
        ]}
      />

      {node.indicators && node.indicators.length > 0 && (
        <div>
          <div className={SECTION_TITLE}>核心可用性诊断</div>
          <div className="flex flex-col gap-1.5">
            {node.indicators.map((ind, idx) => (
              <div key={idx} className="flex items-center gap-2 rounded-cds bg-[var(--cds-surface-3)] px-2.5 py-[7px] text-footnote">
                <Dot kind={corootStatusDotKind(ind.status)} />
                <span className="text-[var(--cds-text-primary)]">{ind.message}</span>
              </div>
            ))}
          </div>
        </div>
      )}

      <PeerList m={m} title="上游调用方" emptyText="当前无上游入站连接" peers={m.upstreamPeers} />
      <PeerList m={m} title="下游依赖服务" emptyText="当前无下游出站依赖" peers={m.downstreamPeers} showProtocols />
    </div>
  )
}

function GroupDetail({ m }: { m: ServiceMapModel }) {
  const group = m.selectedGroup
  if (!group) return null
  return (
    <div className="flex flex-col gap-3.5">
      <div className="flex flex-wrap gap-2">
        <CdsButton size="sm" variant="primary" onClick={() => m.drillIntoGroup(group)}>
          下钻查看该分组拓扑
        </CdsButton>
      </div>
      <CdsMetaGrid
        size="sm"
        columns={2}
        items={[
          { key: 'health', label: '服务健康分布', mono: true, value: `正常 ${group.healthCounts.normal} · 告警 ${group.healthCounts.warning} · 严重 ${group.healthCounts.critical}` },
          { key: 'rps', label: '分组入站总吞吐', mono: true, value: formatRps(group.totalInboundRps) },
        ]}
      />
      <div>
        <div className={SECTION_TITLE}>组内服务 ({group.nodes.length})</div>
        <div className="flex flex-col gap-1.5">
          {group.nodes.map((node) => (
            <div key={node.id} className={SURFACE_ROW}>
              <div className="flex min-w-0 flex-1 items-center gap-1.5">
                <Dot kind={corootStatusDotKind(node.status)} />
                <span className="truncate text-footnote font-medium text-[var(--cds-text-primary)]">{node.name}</span>
              </div>
              <div className="flex shrink-0 items-center gap-1.5">
                {node.inboundRps !== undefined && node.inboundRps > 0 && <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{formatRps(node.inboundRps)}</Mono>}
                <CdsButton size="sm" variant="tinted" onClick={() => m.enterEgoFocus(node.id, 1)}>
                  聚焦 1 跳
                </CdsButton>
              </div>
            </div>
          ))}
        </div>
      </div>
    </div>
  )
}

/** SplitWorkbench 右栏标题：选中节点显示图标 + 名称 + 状态，选中分组显示状态点 + 名称 + 服务数。 */
export function ServiceMapRightTitle({ m }: { m: ServiceMapModel }): ReactNode {
  const { selectedNode, selectedGroup } = m
  if (selectedNode) {
    return (
      <div className="flex min-w-0 items-center gap-2">
        <TechIconBadge name={selectedNode.name} icon={selectedNode.icon} techName={selectedNode.tech_name} runtimeKind={selectedNode.runtime_kind} kind={selectedNode.kind} external={selectedNode.external} size={22} />
        <span className="truncate font-semibold">{selectedNode.name}</span>
        <Badge size="sm">{corootStatusLabel(selectedNode.status)}</Badge>
      </div>
    )
  }
  if (selectedGroup) {
    return (
      <div className="flex min-w-0 items-center gap-2">
        <Dot kind={corootStatusDotKind(selectedGroup.status)} />
        <span className="font-semibold">{selectedGroup.label}</span>
        <Badge size="sm" className="tabular-nums">{selectedGroup.serviceCount} 个服务</Badge>
      </div>
    )
  }
  return '服务节点详情'
}

/** SplitWorkbench 右栏内容：节点详情或分组详情。 */
export function ServiceMapDetailPane({ m }: { m: ServiceMapModel }) {
  if (m.selectedNode) return <NodeDetail m={m} node={m.selectedNode} />
  if (m.selectedGroup) return <GroupDetail m={m} />
  return null
}
