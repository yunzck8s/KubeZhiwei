import { Suspense, lazy, useMemo, useRef, useState } from 'react'
import { Search, Upload } from 'lucide-react'
import { EmptyState, Loading, Mono, ReadonlyDisabled, Spinner, StatusDot, WriteOnly } from '../../components/ui'
import { CdsButton } from '../../components/cds/CdsButton'
import { Badge as UiBadge } from '../../components/ui/badge'
import { Input } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { Text } from '../../components/ui/typography'
import { NameCombobox } from '../../components/stability'
import { AgeCell, StatusFilterPills } from '../../components/list'
import type { StatusPillItem } from '../../components/list'
import type { EventItem, Pod } from '../../api/types'
import { PodTerminal } from '../../components/PodTerminal'
import type { PodTerminalHandle } from '../../components/PodTerminal'
import { useCanPodExec } from '../../hooks/useCanPodExec'
import { ArthasUploadPanel } from '../../components/ArthasUploadPanel'
import { LogViewer } from '../../components/LogViewer'
import { nativeSidecarNames, podContainerSelectOptions } from '../../lib/pod'
import type { LogExecTarget } from './workloadDetailModel'

// monaco 体积大，编辑器按需加载（独立 chunk，不拖累首屏与其他页面）
const YamlEditor = lazy(() => import('../../components/YamlEditor'))

// ============================ 日志 & 终端 Tab ============================
export function LogsTab({
  pods,
  isPod,
  cluster,
  namespace,
  target,
}: {
  pods: Pod[]
  isPod: boolean
  cluster: string
  namespace: string
  target: LogExecTarget | null
}) {
  const [podSel, setPodSel] = useState(target?.pod ?? '')
  const [containerSel, setContainerSel] = useState(target?.container ?? '')
  const [prevTargetKey, setPrevTargetKey] = useState<number | undefined>(target?.key)
  if (target?.key !== prevTargetKey) {
    setPrevTargetKey(target?.key)
    if (target?.pod) {
      setPodSel(target.pod)
      setContainerSel(target.container ?? '')
    } else if (target?.container) {
      setContainerSel(target.container)
    }
  }

  const validPodSel = podSel && pods.some((p) => p.metadata?.name === podSel) ? podSel : ''
  const podName = isPod ? (pods[0]?.metadata?.name ?? '') : (validPodSel || (pods[0]?.metadata?.name ?? ''))
  const selectedPod = pods.find((p) => p.metadata?.name === podName) ?? pods[0]
  const containerOptions = useMemo(
    () => podContainerSelectOptions(selectedPod?.spec, { includeOneShotInit: true }),
    [selectedPod],
  )

  const defaultContainer = useMemo(() => {
    const initStatuses = selectedPod?.status?.initContainerStatuses ?? []
    const sidecars = nativeSidecarNames(selectedPod?.spec)
    const activeOrFailedInit = initStatuses.find((cs) => {
      if (cs.state?.waiting) return true
      if (cs.state?.terminated && cs.state.terminated.exitCode !== 0) return true
      // 一次性 Init 运行中或原生 Sidecar 尚未通过启动探针时优先聚焦；已常驻就绪的 Sidecar 不抢占主容器默认日志
      if (cs.state?.running) {
        return !(sidecars.has(cs.name ?? '') && cs.started)
      }
      return false
    })
    if (activeOrFailedInit?.name && containerOptions.some((o) => o.value === activeOrFailedInit.name)) {
      return activeOrFailedInit.name
    }
    return containerOptions[0]?.value ?? ''
  }, [selectedPod, containerOptions])

  const container =
    containerSel && containerOptions.some((o) => o.value === containerSel)
      ? containerSel
      : defaultContainer

  if (pods.length === 0) return <EmptyState title="暂无 Pod 可查看日志" />
  return (
    <div>
      <div className="mb-3 flex flex-wrap items-center gap-2.5">
        {!isPod && (
          <>
            <Text type="secondary">Pod</Text>
            <NameCombobox
              label="Pod"
              names={pods.map((p) => p.metadata?.name ?? '')}
              value={podName}
              onChange={(v) => {
                setPodSel(v)
                setContainerSel('')
              }}
            />
          </>
        )}
        <Text type="secondary">容器</Text>
        <div className="w-[220px]">
          <Select aria-label="容器" popupMatchWidth={false} value={container || null} onValueChange={(v) => setContainerSel(v ?? '')} options={containerOptions} />
        </div>
      </div>
      {podName && container ? (
        <LogViewer
          cluster={cluster}
          namespace={namespace}
          podName={podName}
          container={container}
          defaultPrevious={target?.previous}
          triggerKey={target?.key}
        />
      ) : (
        <EmptyState title="该 Pod 暂无可查看日志的容器" />
      )}
    </div>
  )
}

export function ExecTab({
  pods,
  isPod,
  cluster,
  namespace,
  target,
}: {
  pods: Pod[]
  isPod: boolean
  cluster: string
  namespace: string
  target: LogExecTarget | null
}) {
  const hasInitialTarget = Boolean(target?.pod || target?.container)
  const [podSel, setPodSel] = useState(target?.pod ?? '')
  const [containerSel, setContainerSel] = useState(target?.container ?? '')
  const [connectKey, setConnectKey] = useState(hasInitialTarget ? 1 : 0)
  const [connected, setConnected] = useState(hasInitialTarget)
  const [arthasOpen, setArthasOpen] = useState(false)
  const termRef = useRef<PodTerminalHandle>(null)
  const canExec = useCanPodExec(cluster, namespace)

  const [prevTargetKey, setPrevTargetKey] = useState<number | undefined>(target?.key)
  if (target?.key !== prevTargetKey) {
    setPrevTargetKey(target?.key)
    if (target?.pod) {
      setPodSel(target.pod)
      setContainerSel(target.container ?? '')
    } else if (target?.container) {
      setContainerSel(target.container)
    }
    if (target?.pod || target?.container) {
      setConnected(true)
      setConnectKey((k) => k + 1)
    }
  }

  const validPodSel = podSel && pods.some((p) => p.metadata?.name === podSel) ? podSel : ''
  const podName = isPod ? (pods[0]?.metadata?.name ?? '') : (validPodSel || (pods[0]?.metadata?.name ?? ''))
  const selectedPod = pods.find((p) => p.metadata?.name === podName) ?? pods[0]
  const execContainerOptions = useMemo(
    () => podContainerSelectOptions(selectedPod?.spec, { includeOneShotInit: false }),
    [selectedPod],
  )
  const container =
    containerSel && execContainerOptions.some((o) => o.value === containerSel)
      ? containerSel
      : (execContainerOptions[0]?.value ?? '')

  if (pods.length === 0) return <EmptyState title="暂无 Pod 可进入终端" />
  if (!canExec) return <EmptyState title="只读账号不能使用终端" />
  return (
    <div>
      <div className="mb-3 flex flex-wrap items-center gap-2">
        {!isPod && (
          <>
            <Text type="secondary">Pod</Text>
            <NameCombobox
              label="Pod"
              names={pods.map((p) => p.metadata?.name ?? '')}
              value={podName}
              onChange={(v) => {
                setPodSel(v)
                setContainerSel('')
                setConnected(false)
                setArthasOpen(false)
              }}
            />
          </>
        )}
        <Text type="secondary">容器</Text>
        <div className="w-[200px]">
          <Select
            aria-label="容器"
            popupMatchWidth={false}
            value={container || null}
            onValueChange={(v) => {
              setContainerSel(v ?? '')
              setConnected(false)
            }}
            options={execContainerOptions}
          />
        </div>
        <CdsButton
          variant="primary"
          onClick={() => {
            setConnected(true)
            setConnectKey((k) => k + 1)
          }}
        >
          {connected ? '重新连接' : '连接终端'}
        </CdsButton>
        <div className="flex-1" />
        <div className="relative">
          <CdsButton icon={<Upload size="1em" />} onClick={() => setArthasOpen((o) => !o)} disabled={!podName || !container}>
            上传 Arthas
          </CdsButton>
          {arthasOpen && podName && container && (
            <ArthasUploadPanel
              cluster={cluster}
              namespace={namespace}
              podName={podName}
              container={container}
              connected={connected}
              onSendCommand={(cmd) => termRef.current?.sendInput(cmd + '\n')}
              onClose={() => setArthasOpen(false)}
            />
          )}
        </div>
      </div>
      <Text type="secondary" size="footnote" className="mb-3 block">
        默认以 /bin/bash 进入容器，镜像不含 bash 时自动回退 /bin/sh
      </Text>
      {connected && podName && container ? (
        <PodTerminal ref={termRef} key={connectKey} podName={podName} container={container} namespace={namespace} cluster={cluster} />
      ) : (
        <div className="flex h-[200px] items-center justify-center rounded-[8px] bg-[var(--cds-surface-3)]">
          <Text type="secondary">选择容器后点击「连接终端」</Text>
        </div>
      )}
    </div>
  )
}

// ============================ 事件 Tab ============================
export function EventsTab({ events, loading }: { events: EventItem[]; loading: boolean }) {
  const [keyword, setKeyword] = useState('')
  const [typeFilter, setTypeFilter] = useState('all')

  const pills: StatusPillItem[] = useMemo(() => {
    let warn = 0, normal = 0
    for (const e of events) {
      if (e.type === 'Warning') warn++
      else normal++
    }
    return [
      { key: 'all', label: '全部', count: events.length },
      { key: 'Warning', label: 'Warning', count: warn, tone: 'warn' },
      { key: 'Normal', label: 'Normal', count: normal, tone: 'ok' },
    ]
  }, [events])

  const filtered = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    return events.filter((e) => {
      if (typeFilter !== 'all' && e.type !== typeFilter) return false
      if (q) {
        const hay = `${e.reason ?? ''} ${e.message ?? ''} ${e.object ?? ''}`.toLowerCase()
        if (!hay.includes(q)) return false
      }
      return true
    })
  }, [events, keyword, typeFilter])

  if (loading) return <Loading />
  if (events.length === 0) return <EmptyState title="暂无关联事件" />

  return (
    <div>
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2.5">
        <div className="flex flex-wrap items-center gap-2">
          <Input
            className="w-[240px]"
            allowClear
            aria-label="搜索事件"
            prefix={<Search size={14} style={{ color: 'var(--cds-text-tertiary)' }} />}
            placeholder="搜索事件原因 / 对象 / 消息…"
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            onClear={() => setKeyword('')}
          />
          <StatusFilterPills items={pills} value={typeFilter} onChange={setTypeFilter} />
        </div>
      </div>

      {filtered.length === 0 ? (
        <EmptyState title="未找到匹配的事件" />
      ) : (
        <div className="flex flex-col gap-0.5">
          {filtered.map((e, i) => {
            const warn = e.type === 'Warning'
            return (
              <div
                key={i}
                className="flex items-start gap-3 px-1.5 py-[13px]"
                style={{ borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}
              >
                <StatusDot kind={warn ? 'warning' : 'ready'} label={e.type} style={{ marginTop: 7 }} />
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <Text strong>{e.reason}</Text>
                    {e.object && (
                      <UiBadge size="sm" className="font-mono">
                        {e.object}
                      </UiBadge>
                    )}
                    <UiBadge size="sm" className="tabular-nums">×{e.count}</UiBadge>
                  </div>
                  <Text type="secondary" size="footnote" className="mt-1 block break-words">
                    {e.message}
                  </Text>
                </div>
                <AgeCell ts={e.lastTimestamp} />
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}

// ============================ YAML Tab ============================
export function YamlTab({
  draft,
  baseline,
  filename,
  setDraft,
  isPod,
  busy,
  onReset,
  onApply,
}: {
  draft: string
  baseline: string
  filename: string
  setDraft: (s: string) => void
  isPod: boolean
  busy: boolean
  onReset: () => void
  onApply: () => void
}) {
  return (
    <div>
      <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
        <Mono style={{ fontSize: 13, color: 'var(--cds-text-tertiary)' }}>
          {isPod ? 'kubectl edit pod · apiserver 仅允许修改少数字段，拒绝原因将原样展示' : 'kubectl edit · 保存即触发滚动更新'}
        </Mono>
        <WriteOnly>
          <div className="flex gap-2">
            <CdsButton onClick={onReset}>重置</CdsButton>
            <CdsButton variant="primary" disabled={busy} onClick={onApply}>应用变更</CdsButton>
          </div>
        </WriteOnly>
      </div>
      <div style={{ borderRadius: 8, overflow: 'hidden' }}>
        <ReadonlyDisabled>
          <Suspense fallback={<EditorFallback height={460} />}>
            <YamlEditor value={draft} originalValue={baseline} filename={filename} onChange={setDraft} height={460} />
          </Suspense>
        </ReadonlyDisabled>
      </div>
    </div>
  )
}

function EditorFallback({ height }: { height: number }) {
  return (
    <div className="flex items-center justify-center bg-[var(--cds-surface-3)]" style={{ height }}>
      <Spinner size={26} />
    </div>
  )
}
