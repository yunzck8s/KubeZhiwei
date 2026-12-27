import type { ReactNode } from 'react'
import { useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  Bell,
  Bot,
  Code,
  Copy,
  Database,
  Eye,
  FileSearch,
  FileText,
  History,
  Network,
  Pencil,
  Server,
  Trash2,
} from 'lucide-react'
import type { Pod } from '../../api/types'
import { RowActions } from '../../components/list'
import { Mono } from '../../components/ui'
import { useMessage } from '../../components/ui/use-message'
import { buildPodMenuDescriptor } from './podActionsModel'
import type { PodDotKind, PodMenuPermSpec, RightPaneState } from './podActionsModel'
import { assembleWorkloadMenuItems, buildWorkloadMenuHeader, copyMenuText } from './workloadMenuAssembly'

const POD_STATUS_COLOR_VAR: Record<PodDotKind, string> = {
  ready: 'var(--cds-success)',
  running: 'var(--cds-info)',
  warning: 'var(--cds-warning)',
  error: 'var(--cds-error)',
  unknown: 'var(--cds-text-secondary)',
}

export function PodActionMenu({
  pod,
  cluster,
  namespaceFallback,
  hideOwner,
  hideNode,
  onOpenPane,
  onOpenLog,
  onOpenExec,
  onOpenDump,
  onDelete,
}: {
  pod: Pod
  cluster: string
  namespaceFallback?: string
  hideOwner?: boolean
  hideNode?: boolean
  onOpenPane?: (pane: Exclude<RightPaneState, null>) => void
  onOpenLog?: (podName: string, container?: string, previous?: boolean) => void
  onOpenExec?: (podName: string, container?: string) => void
  onOpenDump?: (podName: string) => void
  onDelete?: (target: { name: string; namespace: string }) => void
}) {
  const navigate = useNavigate()
  const message = useMessage()

  const desc = useMemo(
    () =>
      buildPodMenuDescriptor(pod, {
        cluster,
        namespaceFallback,
        hideOwner,
        hideNode,
        hideDump: !onOpenPane && !onOpenDump,
        hideDelete: !onDelete,
      }),
    [pod, cluster, namespaceFallback, hideOwner, hideNode, onOpenPane, onOpenDump, onDelete],
  )
  const { header, logContainers, execContainers } = desc

  const headerNode = buildWorkloadMenuHeader({
    name: header.name,
    dotKind: header.dotKind,
    statusLabel: header.statusLabel,
    statusColor: POD_STATUS_COLOR_VAR[header.dotKind],
    metaContent: (
      <>
        <span className="tabular-nums">
          就绪{' '}
          <Mono style={{ fontSize: 11, color: header.ready < header.total ? 'var(--cds-warning)' : 'var(--cds-text-secondary)' }}>
            {header.ready}/{header.total}
          </Mono>
        </span>
        {header.nodeName && (
          <Mono style={{ fontSize: 11, color: 'var(--cds-text-muted)' }} title={header.nodeName}>
            {header.nodeName}
          </Mono>
        )}
      </>
    ),
  })

  const iconByKey: Record<string, ReactNode> = {
    detail: <Eye size={14} />,
    logs: <FileText size={14} />,
    'prev-logs': <History size={14} style={{ color: 'var(--cds-warning)' }} />,
    'history-logs': <FileSearch size={14} />,
    terminal: <Code size={14} />,
    events: <Bell size={14} />,
    yaml: <Pencil size={14} />,
    'ai-diagnose': <Bot size={14} style={{ color: 'var(--cds-clay)' }} />,
    dump: <Database size={14} />,
    owner: <Network size={14} />,
    node: <Server size={14} />,
    'copy-name': <Copy size={14} />,
    'copy-ip': <Copy size={14} />,
    'copy-kubectl': <Copy size={14} />,
    delete: <Trash2 size={14} />,
  }

  const labelForSpec = (spec: PodMenuPermSpec): ReactNode => {
    if (spec.key === 'prev-logs') {
      return (
        <div className="flex w-full items-center justify-between gap-[8px]">
          <span>崩溃前日志</span>
          <Mono style={{ fontSize: 11, color: 'var(--cds-warning)' }}>重启 {header.restarts}</Mono>
        </div>
      )
    }
    if (spec.key === 'copy-ip' && header.podIP) return `复制 Pod IP (${header.podIP})`
    return spec.label
  }

  const detailBase = `/workloads/pod/${encodeURIComponent(header.namespace)}/${encodeURIComponent(header.name)}`

  const clickForSpec = (spec: PodMenuPermSpec): (() => void) => {
    switch (spec.key) {
      case 'detail':
        return () => navigate(detailBase)
      case 'logs':
        return () => {
          if (onOpenPane) {
            onOpenPane({ kind: 'logs', name: header.name, namespace: header.namespace, pod, containers: logContainers, defaultPrevious: false, triggerKey: Date.now() })
          } else {
            onOpenLog?.(header.name, desc.defaultLogContainer || undefined, false)
          }
        }
      case 'prev-logs':
        return () => {
          if (onOpenPane) {
            onOpenPane({ kind: 'logs', name: header.name, namespace: header.namespace, pod, containers: logContainers, defaultPrevious: true, triggerKey: Date.now() })
          } else {
            onOpenLog?.(header.name, desc.defaultLogContainer || undefined, true)
          }
        }
      case 'history-logs':
      case 'ai-diagnose':
      case 'owner':
      case 'node':
        return () => {
          if (spec.url) navigate(spec.url)
        }
      case 'terminal':
        return () => {
          if (onOpenPane) {
            onOpenPane({ kind: 'terminal', name: header.name, namespace: header.namespace, pod, containers: execContainers })
          } else {
            onOpenExec?.(header.name, execContainers[0]?.value)
          }
        }
      case 'events':
        return () => {
          if (onOpenPane) {
            onOpenPane({ kind: 'events', resourceKind: 'pod', name: header.name, namespace: header.namespace })
          } else {
            navigate(`${detailBase}?tab=events`)
          }
        }
      case 'yaml':
        return () => {
          if (onOpenPane) {
            onOpenPane({ kind: 'yaml', resourceKind: 'pod', name: header.name, namespace: header.namespace, raw: pod })
          } else {
            navigate(`${detailBase}?tab=yaml`)
          }
        }
      case 'dump':
        return () => {
          if (onOpenPane) {
            onOpenPane({ kind: 'dump', name: header.name, namespace: header.namespace, pod })
          } else {
            onOpenDump?.(header.name)
          }
        }
      case 'copy-name':
        return () => void copyMenuText(message, header.name, ' Pod 名称')
      case 'copy-ip':
        return () => void copyMenuText(message, header.podIP, ' Pod IP')
      case 'copy-kubectl':
        return () => void copyMenuText(message, desc.kubectlLogsCmd, ' kubectl logs 命令')
      case 'delete':
        return () => onDelete?.({ name: header.name, namespace: header.namespace })
      default:
        return () => {}
    }
  }

  const items = assembleWorkloadMenuItems(desc.items, (spec) => ({
    key: spec.key,
    label: labelForSpec(spec),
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
