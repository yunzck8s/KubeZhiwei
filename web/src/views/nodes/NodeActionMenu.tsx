import type { ReactNode } from 'react'
import { useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  ChartColumn,
  Bell,
  Boxes,
  CirclePause,
  CirclePlay,
  Copy,
  Eye,
  Pencil,
  Bot,
  Tag,
  TriangleAlert,
  Ban,
  ListX,
} from 'lucide-react'
import type { NodeDetail, NodeMetric } from '../../api/types'
import { RowActions } from '../../components/list'
import { Mono } from '../../components/ui'
import { useMessage } from '../../components/ui/use-message'
import { assembleWorkloadMenuItems, buildWorkloadMenuHeader, copyMenuText } from '../workloads/workloadMenuAssembly'
import { buildNodeMenuDescriptor } from './nodeActionsModel'
import type { NodeMenuPermSpec, NodeStatusColor } from './nodeActionsModel'

const STATUS_COLOR_VAR: Record<NodeStatusColor, string> = {
  success: 'var(--cds-success)',
  warning: 'var(--cds-warning)',
  error: 'var(--cds-error)',
  default: 'var(--cds-text-secondary)',
}

export function NodeActionMenu({
  node,
  cluster,
  metric,
  podCount,
  busy,
  onOpenEvents,
  onOpenYaml,
  onToggleCordon,
  onEditLabels,
  onEditTaints,
  onDrain,
  onRetire,
}: {
  node: NodeDetail
  cluster: string
  metric?: NodeMetric
  podCount?: number
  busy?: boolean
  onOpenEvents: (node: NodeDetail) => void
  onOpenYaml: (node: NodeDetail) => void
  onToggleCordon: (node: NodeDetail) => void
  onEditLabels: (node: NodeDetail) => void
  onEditTaints: (node: NodeDetail) => void
  onDrain: (node: NodeDetail) => void
  onRetire: (node: NodeDetail) => void
}) {
  const navigate = useNavigate()
  const message = useMessage()

  const desc = useMemo(
    () => buildNodeMenuDescriptor(node, { cluster, metric, podCount, busy }),
    [node, cluster, metric, podCount, busy],
  )
  const { header } = desc

  const headerNode = buildWorkloadMenuHeader({
    name: header.name,
    dotKind: header.dotKind,
    statusLabel: header.statusLabel,
    statusColor: STATUS_COLOR_VAR[header.statusColor],
    metaContent: (
      <>
        <span className="tabular-nums">
          {header.metricLabel}{' '}
          <Mono style={{ fontSize: 11, color: header.metricWarn ? 'var(--cds-warning)' : 'var(--cds-text-secondary)' }}>
            {header.metricValue}
          </Mono>
        </span>
        {header.secondaryText && (
          <Mono
            style={{
              fontSize: 11,
              color: 'var(--cds-text-muted)',
              maxWidth: 132,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
            title={header.secondaryTitle}
          >
            {header.secondaryText}
          </Mono>
        )}
      </>
    ),
  })

  const iconByKey: Record<string, ReactNode> = {
    detail: <Eye size="1em" />,
    pods: <Boxes size="1em" />,
    events: <Bell size="1em" />,
    grafana: <ChartColumn size="1em" />,
    yaml: <Pencil size="1em" />,
    cordon: desc.unschedulable ? <CirclePlay size="1em" /> : <CirclePause size="1em" />,
    labels: <Tag size="1em" />,
    taints: <TriangleAlert size="1em" />,
    'ai-diagnose': <Bot size="1em" style={{ color: 'var(--cds-clay)' }} />,
    'copy-name': <Copy size="1em" />,
    'copy-ip': <Copy size="1em" />,
    'copy-describe': <Copy size="1em" />,
    'copy-cordon': <Copy size="1em" />,
    'copy-drain': <Copy size="1em" />,
    drain: <ListX size="1em" />,
    retire: <Ban size="1em" />,
  }

  const clickForSpec = (spec: NodeMenuPermSpec): (() => void) => {
    if (spec.copyValue !== undefined) {
      return () => void copyMenuText(message, spec.copyValue ?? '', spec.copyLabel ?? spec.label)
    }
    switch (spec.key) {
      case 'detail':
      case 'pods':
      case 'grafana':
      case 'ai-diagnose':
        return () => {
          if (spec.url) navigate(spec.url)
        }
      case 'events':
        return () => onOpenEvents(node)
      case 'yaml':
        return () => onOpenYaml(node)
      case 'cordon':
        return () => onToggleCordon(node)
      case 'labels':
        return () => onEditLabels(node)
      case 'taints':
        return () => onEditTaints(node)
      case 'drain':
        return () => onDrain(node)
      case 'retire':
        return () => onRetire(node)
      default:
        return () => {}
    }
  }

  const items = assembleWorkloadMenuItems(desc.items, (spec) => ({
    key: spec.key,
    label: spec.label,
    icon: iconByKey[spec.key],
    perm: spec.perm,
    scopeLevel: spec.scopeLevel,
    disabled: spec.disabled,
    tooltip: spec.tooltip,
    danger: spec.danger,
    onClick: clickForSpec(spec),
  }))

  return (
    <RowActions
      cluster={cluster}
      namespace=""
      header={headerNode}
      menuMinWidth={268}
      items={items}
    />
  )
}
