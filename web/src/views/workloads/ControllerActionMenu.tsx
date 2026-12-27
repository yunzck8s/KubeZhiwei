import type { ReactNode } from 'react'
import { useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  Bell,
  Bot,
  Boxes,
  CirclePause,
  CirclePlay,
  Copy,
  Database,
  Eye,
  FileSearch,
  FileText,
  Gauge,
  History,
  Network,
  Pencil,
  RefreshCw,
  Server,
  SlidersHorizontal,
  Tag,
  Trash2,
} from 'lucide-react'
import type { CronJob, Deployment } from '../../api/types'
import { RowActions } from '../../components/list'
import { Mono } from '../../components/ui'
import { useMessage } from '../../components/ui/use-message'
import { assembleWorkloadMenuItems, buildWorkloadMenuHeader, copyMenuText } from './workloadMenuAssembly'
import { buildControllerMenuDescriptor } from './controllerActionsModel'
import type {
  ControllerKind,
  ControllerMenuPermSpec,
  ControllerResource,
  ControllerStatusColor,
} from './controllerActionsModel'
import type { RightPaneState } from './podActionsModel'

const STATUS_COLOR_VAR: Record<ControllerStatusColor, string> = {
  success: 'var(--cds-success)',
  info: 'var(--cds-info)',
  warning: 'var(--cds-warning)',
  error: 'var(--cds-error)',
  default: 'var(--cds-text-secondary)',
}

export function ControllerActionMenu({
  kind,
  resource,
  cluster,
  busy,
  onOpenPane,
  onScale,
  onEditImage,
  onRestart,
  onTriggerJob,
  onTriggerCronJob,
  onToggleCronSuspend,
  onDelete,
}: {
  kind: ControllerKind
  resource: ControllerResource
  cluster: string
  busy?: boolean
  onOpenPane: (pane: Exclude<RightPaneState, null>) => void
  onScale?: (target: { kind: 'deployment' | 'statefulset'; name: string; namespace: string; replicas: number }) => void
  onEditImage?: (target: { name: string; namespace: string; image: string }) => void
  onRestart?: (target: { kind: 'deployment' | 'statefulset' | 'daemonset'; name: string; namespace: string }) => void
  onTriggerJob?: (target: { name: string; namespace: string }) => void
  onTriggerCronJob?: (target: { name: string; namespace: string }) => void
  onToggleCronSuspend?: (cronJob: CronJob) => void
  onDelete: (target: { kind: ControllerKind; name: string; namespace: string }) => void
}) {
  const navigate = useNavigate()
  const message = useMessage()

  const desc = useMemo(
    () => buildControllerMenuDescriptor(kind, resource, { cluster, busy }),
    [kind, resource, cluster, busy],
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
              maxWidth: 112,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
            title={header.secondaryTitle ?? header.secondaryText}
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
    logs: <FileText size="1em" />,
    'history-logs': <FileSearch size="1em" />,
    events: <Bell size="1em" />,
    yaml: <Pencil size="1em" />,
    scale: <SlidersHorizontal size="1em" />,
    image: <Tag size="1em" />,
    restart: <RefreshCw size="1em" />,
    trigger: <CirclePlay size="1em" />,
    suspend: desc.suspended ? <CirclePlay size="1em" /> : <CirclePause size="1em" />,
    'ai-diagnose': <Bot size="1em" style={{ color: 'var(--cds-clay)' }} />,
    scaling: <Gauge size="1em" />,
    revisions: <History size="1em" />,
    storage: <Database size="1em" />,
    coverage: <Server size="1em" />,
    'owner-cronjob': <Network size="1em" />,
    'copy-name': <Copy size="1em" />,
    'copy-schedule': <Copy size="1em" />,
    'copy-image': <Copy size="1em" />,
    'copy-describe': <Copy size="1em" />,
    'copy-restart': <Copy size="1em" />,
    'copy-kubectl-logs': <Copy size="1em" />,
    delete: <Trash2 size="1em" />,
  }

  const clickForSpec = (spec: ControllerMenuPermSpec): (() => void) => {
    if (spec.copyValue !== undefined) {
      return () => void copyMenuText(message, spec.copyValue ?? '', spec.copyLabel ?? spec.label)
    }
    switch (spec.key) {
      case 'detail':
        if (kind === 'job') return () => onOpenPane({ kind: 'job', name: header.name, namespace: header.namespace })
        if (kind === 'cronjob') return () => onOpenPane({ kind: 'detail', name: header.name, namespace: header.namespace, raw: resource })
        return () => {
          if (spec.url) navigate(spec.url)
        }
      case 'pods':
      case 'logs':
      case 'history-logs':
      case 'ai-diagnose':
      case 'scaling':
      case 'revisions':
      case 'storage':
      case 'coverage':
        return () => {
          if (spec.url) navigate(spec.url)
        }
      case 'events':
        return () => onOpenPane({ kind: 'events', resourceKind: kind, name: header.name, namespace: header.namespace })
      case 'yaml':
        return () => onOpenPane({ kind: 'yaml', resourceKind: kind, name: header.name, namespace: header.namespace, raw: resource })
      case 'scale':
        return () => {
          if (kind === 'deployment' || kind === 'statefulset') {
            onScale?.({
              kind,
              name: header.name,
              namespace: header.namespace,
              replicas: desc.replicas ?? (resource as Deployment).spec?.replicas ?? 1,
            })
          }
        }
      case 'image':
        return () => onEditImage?.({ name: header.name, namespace: header.namespace, image: desc.image || '—' })
      case 'restart':
        return () => {
          if (kind === 'deployment' || kind === 'statefulset' || kind === 'daemonset') {
            onRestart?.({ kind, name: header.name, namespace: header.namespace })
          }
        }
      case 'trigger':
        return () => {
          if (kind === 'job') onTriggerJob?.({ name: header.name, namespace: header.namespace })
          else if (kind === 'cronjob') onTriggerCronJob?.({ name: header.name, namespace: header.namespace })
        }
      case 'suspend':
        return () => {
          if (kind === 'cronjob') onToggleCronSuspend?.(resource as CronJob)
        }
      case 'owner-cronjob':
        return () => {
          if (desc.ownerCronJob) {
            onOpenPane({ kind: 'detail', name: desc.ownerCronJob, namespace: header.namespace })
          }
        }
      case 'delete':
        return () => onDelete({ kind, name: header.name, namespace: header.namespace })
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
      namespace={header.namespace}
      header={headerNode}
      menuMinWidth={268}
      items={items}
    />
  )
}
