import { Suspense, lazy, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { useNavigate } from 'react-router-dom'
import * as yaml from 'js-yaml'
import { RotateCw, Upload } from 'lucide-react'
import {
  getCronJobs,
  getEvents,
  getJobDetail,
  getJobs,
  getPods,
} from '../../api/k8s'
import { isReadonly } from '../../api/auth'
import type { CronJob, EventItem, Job, Pod } from '../../api/types'
import { ArthasUploadPanel } from '../../components/ArthasUploadPanel'
import { LogViewer } from '../../components/LogViewer'
import { PodTerminal } from '../../components/PodTerminal'
import type { PodTerminalHandle, PodTerminalShellMode } from '../../components/PodTerminal'
import { DumpTriggerPanel } from '../../components/stability'
import type { ToastFn } from '../../components/stability'
import { CdsButton } from '../../components/cds/CdsButton'
import { Alert } from '../../components/ui/alert'
import { Badge as UiBadge } from '../../components/ui/badge'
import { Select } from '../../components/ui/select'
import { Text } from '../../components/ui/typography'
import {
  Badge,
  CdsMetaGrid,
  ContainerRoleTag,
  CopyButton,
  Dot,
  EmptyState,
  ErrorState,
  Loading,
  MiddleEllipsisMono,
  Mono,
  Spinner,
  WriteOnly,
} from '../../components/ui'
import { useOptionalAuth } from '../../context/AuthContext'
import { useApi } from '../../hooks/useApi'
import { age, formatDateTime } from '../../lib/format'
import { extractPodSpecContainers, podLogContainerOptions, podRestartCount, podStatus } from '../../lib/pod'
import { EventsTab } from '../workload-detail/RuntimeDiagTabs'
import { matchResourceEvent } from './controllerActionsModel'
import {
  getPodExecDisabledReason,
  jobDuration,
  jobStatus,
  normalizeResourceForYaml,
  resolveDefaultExecContainer,
  resolveDefaultLogContainer,
  resolvePodStatusDotKind,
} from './podActionsModel'
import type { ContainerOpt, ResourceKind } from './podActionsModel'

const YamlEditor = lazy(() => import('../../components/YamlEditor'))

function fmtTs(ts?: string): string {
  if (!ts) return '—'
  return `${formatDateTime(ts)}（${age(ts)}前）`
}

function DetailRows({ rows }: { rows: [string, ReactNode][] }) {
  return (
    <CdsMetaGrid
      columns={1}
      size="sm"
      items={rows.map(([k, v]) => ({
        key: k,
        label: k,
        value: v,
        mono: true,
      }))}
    />
  )
}

type SpecContainer = ReturnType<typeof extractPodSpecContainers>[number]

function ContainerSpecCard({ container: c }: { container: SpecContainer }) {
  const cmdLine = [...c.command, ...c.args].join(' ')
  const envCount = c.env.length + c.envFrom.length
  return (
    <div style={{ padding: '10px 12px', background: 'var(--cds-surface-3)', borderRadius: 8 }}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-1.5">
          <Mono style={{ fontSize: 12, fontWeight: 600 }}>{c.name}</Mono>
          <ContainerRoleTag isSidecar={c.isSidecar} isInit={c.isInit} fontSize={11} />
        </div>
        <span className="cds-copy-trigger" style={{ maxWidth: '100%' }}>
          <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', wordBreak: 'break-all' }}>{c.image}</Mono>
          <CopyButton text={c.image} size="xxs" iconOnly revealOnHover />
        </span>
      </div>
      <div className="mt-1.5 flex flex-wrap gap-3 text-caption text-[var(--cds-text-tertiary)]">
        <span>CPU: <Mono style={{ fontSize: 11 }}>{c.resources.reqCpu || '—'} / {c.resources.limCpu || '—'}</Mono></span>
        <span>Mem: <Mono style={{ fontSize: 11 }}>{c.resources.reqMem || '—'} / {c.resources.limMem || '—'}</Mono></span>
        {envCount > 0 && <span className="tabular-nums">环境变量 {envCount} 项</span>}
        {c.mounts.length > 0 && <span className="tabular-nums">挂载 {c.mounts.length} 处</span>}
      </div>
      {c.probes.length > 0 && (
        <div className="mt-1.5 flex flex-wrap gap-2 text-caption text-[var(--cds-text-tertiary)]">
          {c.probes.map((p) => (
            <span key={p.kind}>
              {p.kind}: <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>{p.mode} {p.target}</Mono>
            </span>
          ))}
        </div>
      )}
      {cmdLine && (
        <Mono style={{ display: 'block', marginTop: 6, fontSize: 11, color: 'var(--cds-text-secondary)', wordBreak: 'break-all' }}>
          $ {cmdLine}
        </Mono>
      )}
    </div>
  )
}

function DrawerSection({ children }: { children: ReactNode }) {
  return <div className="tabular-nums" style={{ fontSize: 13, fontWeight: 600, marginBottom: 10 }}>{children}</div>
}

function EditorFallback({ height }: { height: number }) {
  return (
    <div className="flex items-center justify-center bg-[var(--cds-surface-3)]" style={{ height }}>
      <Spinner size={26} />
    </div>
  )
}

// ===== Job 详情抽屉 =====
export function JobDetailDrawer({
  name,
  namespace,
  cluster,
  onOpenLogs,
  onOpenCronJob,
}: {
  name: string
  namespace: string
  cluster: string
  onOpenLogs: (podName: string, namespace: string, containers: ContainerOpt[], pod?: Pod) => void
  onOpenCronJob?: (cronJobName: string, namespace: string) => void
}) {
  const navigate = useNavigate()
  const resetKey = `${cluster}/${namespace}/${name}`
  const detail = useApi(() => getJobDetail(name, namespace, cluster), [name, namespace, cluster], { resetKey })
  const pods = useApi(() => getPods({ cluster, namespace }, '', 1, 500), [cluster, namespace], { resetKey: `${cluster}/${namespace}` })
  const jobPods = useMemo(
    () =>
      ((pods.data?.items ?? []) as Pod[]).filter((p) => {
        const l = p.metadata?.labels ?? {}
        return l['job-name'] === name || l['batch.kubernetes.io/job-name'] === name
      }),
    [pods.data, name],
  )

  const job = detail.data
  const st = job ? jobStatus(job) : null
  const labels = Object.entries(job?.metadata?.labels ?? {})
  const conditions = job?.status?.conditions ?? []
  const ownerCronJob = job?.metadata?.ownerReferences?.find((o) => o.kind === 'CronJob')?.name
  const containers = useMemo(() => extractPodSpecContainers(job?.spec?.template?.spec), [job])

  return (
    <div>
      {detail.loading && !detail.data ? (
        <Loading />
      ) : detail.error && !detail.data ? (
        <ErrorState message={detail.error} />
      ) : !job ? (
        <EmptyState title="Job 不存在或已被删除" />
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 22 }}>
          <div>
            <DrawerSection>元数据</DrawerSection>
            <DetailRows
              rows={[
                ['命名空间', namespace],
                ...(ownerCronJob
                  ? [
                      [
                        '所属 CronJob',
                        onOpenCronJob ? (
                          <span
                            onClick={() => onOpenCronJob(ownerCronJob, namespace)}
                            style={{ color: 'var(--cds-interact-text)', cursor: 'pointer', fontWeight: 600 }}
                            title="点击查看所属 CronJob 详情"
                          >
                            {ownerCronJob}
                          </span>
                        ) : (
                          ownerCronJob
                        ),
                      ] as [string, ReactNode],
                    ]
                  : []),
                ['创建时间', fmtTs(job.metadata?.creationTimestamp)],
                ['UID', job.metadata?.uid ?? '—'],
              ]}
            />
            {labels.length > 0 && (
              <div className="mt-2.5 flex flex-wrap gap-1.5">
                {labels.map(([k, v]) => (
                  <UiBadge key={k} className="font-mono text-footnote">{k}={v}</UiBadge>
                ))}
              </div>
            )}
          </div>

          <div>
            <DrawerSection>Spec</DrawerSection>
            <DetailRows
              rows={[
                ['Completions', String(job.spec?.completions ?? 1)],
                ['Parallelism', String(job.spec?.parallelism ?? 1)],
                ['Backoff Limit', String(job.spec?.backoffLimit ?? 6)],
                ['Active Deadline', job.spec?.activeDeadlineSeconds ? `${job.spec.activeDeadlineSeconds}s` : '未设置'],
              ]}
            />
          </div>

          <div>
            <DrawerSection>状态</DrawerSection>
            <DetailRows
              rows={[
                ['状态', st?.label ?? '—'],
                ['Pod 计数', `活跃 ${job.status?.active ?? 0} · 成功 ${job.status?.succeeded ?? 0} · 失败 ${job.status?.failed ?? 0}`],
                ['开始时间', fmtTs(job.status?.startTime)],
                ['完成时间', fmtTs(job.status?.completionTime)],
                ['运行时长', jobDuration(job)],
              ]}
            />
            {conditions.length > 0 && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 8, marginTop: 10 }}>
                {conditions.map((c, i) => (
                  <div key={i} style={{ display: 'flex', alignItems: 'flex-start', gap: 10, padding: '9px 12px', background: 'var(--cds-surface-3)', borderRadius: 8 }}>
                    <Badge status={c.status ?? ''}>{c.type ?? '—'}</Badge>
                    <div style={{ flex: 1, minWidth: 0 }}>
                      <div style={{ fontSize: 12, fontWeight: 500 }}>{c.reason ?? c.status ?? '—'}</div>
                      {c.message && (
                        <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 600, marginTop: 2, wordBreak: 'break-all' }}>{c.message}</div>
                      )}
                    </div>
                    <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', fontWeight: 500, flex: 'none' }}>{age(c.lastTransitionTime)}</span>
                  </div>
                ))}
              </div>
            )}
          </div>

          {containers.length > 0 && (
            <div>
              <DrawerSection>容器规格（{containers.length}）</DrawerSection>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                {containers.map((c) => (
                  <ContainerSpecCard key={`${c.isInit ? 'init' : 'app'}-${c.name}`} container={c} />
                ))}
              </div>
            </div>
          )}

          <div>
            <DrawerSection>关联 Pod（{jobPods.length}）</DrawerSection>
            {pods.loading && !pods.data ? (
              <Loading />
            ) : jobPods.length === 0 ? (
              <EmptyState title="无关联 Pod" hint="Pod 可能已随 Job 结束被清理" />
            ) : (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                {jobPods.map((p) => {
                  const ps = podStatus(p)
                  const restarts = podRestartCount(p)
                  const pns = p.metadata?.namespace ?? namespace
                  const pname = p.metadata?.name ?? ''
                  const pContainers = podLogContainerOptions(p.spec)
                  return (
                    <div
                      key={pname}
                      onClick={() => navigate(`/workloads/pod/${encodeURIComponent(pns)}/${encodeURIComponent(pname)}`)}
                      title="查看 Pod 详情"
                      style={{ display: 'flex', alignItems: 'center', gap: 10, padding: '9px 12px', background: 'var(--cds-surface-3)', borderRadius: 8, cursor: 'pointer' }}
                    >
                      <Dot kind={resolvePodStatusDotKind(p)} />
                      <div style={{ flex: 1, minWidth: 0 }}>
                        <MiddleEllipsisMono
                          text={pname}
                          copyable
                          style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-interact-text)' }}
                        />
                        {p.spec?.nodeName && (
                          <Mono style={{ display: 'block', fontSize: 11, color: 'var(--cds-text-tertiary)' }}>节点 {p.spec.nodeName}</Mono>
                        )}
                      </div>
                      <Badge status={ps.label}>{ps.label}</Badge>
                      <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', fontWeight: 500, flex: 'none' }}>重启 {restarts}</span>
                      <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', fontWeight: 500, flex: 'none' }}>{age(p.metadata?.creationTimestamp)}</span>
                      <CdsButton
                        size="xs"
                        onClick={(e) => {
                          e.stopPropagation()
                          onOpenLogs(pname, pns, pContainers, p)
                        }}
                      >
                        日志
                      </CdsButton>
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  )
}

// ===== Pod 日志面板（Flex 满高内滚动，避免双滚动条） =====
export function PodLogsDrawer({
  name,
  namespace,
  cluster,
  pod,
  containers,
  defaultPrevious,
  triggerKey,
}: {
  name: string
  namespace: string
  cluster: string
  pod?: Pod
  containers: ContainerOpt[]
  defaultPrevious?: boolean
  triggerKey?: number
}) {
  const [containerSel, setContainerSel] = useState('')
  const container = resolveDefaultLogContainer(pod, containers, containerSel)
  return (
    <div style={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0, padding: 16, overflow: 'hidden' }}>
      {containers.length > 0 && (
        <div className="mb-3 flex shrink-0 items-center gap-2">
          <Text type="secondary">容器</Text>
          <div className="w-[200px]">
            <Select aria-label="容器" popupMatchWidth={false} value={container || null} onValueChange={(v) => setContainerSel(v ?? '')} options={containers} />
          </div>
        </div>
      )}
      {container ? (
        <LogViewer
          fillHeight
          cluster={cluster}
          namespace={namespace}
          podName={name}
          container={container}
          defaultPrevious={defaultPrevious}
          triggerKey={triggerKey}
        />
      ) : (
        <EmptyState title="该 Pod 暂无可查看日志的容器" />
      )}
    </div>
  )
}

// ===== Pod 终端面板（Shell 选择 + 手动重连 + Arthas 上传 + 非 Running 守卫 + Flex 满高） =====
export function PodTerminalDrawer({
  name,
  namespace,
  cluster,
  pod,
  containers,
}: {
  name: string
  namespace: string
  cluster: string
  pod?: Pod
  containers: ContainerOpt[]
}) {
  const [containerSel, setContainerSel] = useState('')
  const [shellMode, setShellMode] = useState<PodTerminalShellMode>('auto')
  const [connectKey, setConnectKey] = useState(0)
  const [termConnected, setTermConnected] = useState(false)
  const [arthasOpen, setArthasOpen] = useState(false)
  const termRef = useRef<PodTerminalHandle>(null)

  const container = resolveDefaultExecContainer(containers, containerSel)
  const execDisabledReason = pod ? getPodExecDisabledReason(pod) : null

  if (execDisabledReason) {
    return (
      <div style={{ padding: 16 }}>
        <Alert tone="warning" showIcon title="当前 Pod 暂不可进入终端" description={execDisabledReason} />
      </div>
    )
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0, padding: 16, overflow: 'hidden' }}>
      <div className="mb-2.5 flex shrink-0 flex-wrap items-center gap-2">
        {containers.length > 0 && (
          <>
            <Text type="secondary">容器</Text>
            <div className="w-[168px]">
              <Select
                aria-label="容器"
                popupMatchWidth={false}
                value={container || null}
                onValueChange={(v) => {
                  setContainerSel(v ?? '')
                  setArthasOpen(false)
                }}
                options={containers}
              />
            </div>
          </>
        )}
        <Text type="secondary">Shell</Text>
        <div className="w-[136px]">
          <Select<PodTerminalShellMode>
            aria-label="Shell"
            value={shellMode}
            onValueChange={(v) => setShellMode(v ?? 'auto')}
            options={[
              { value: 'auto', label: '自动 (bash→sh)' },
              { value: 'bash', label: '/bin/bash' },
              { value: 'sh', label: '/bin/sh' },
            ]}
          />
        </div>
        <CdsButton
          icon={<RotateCw size="1em" />}
          disabled={!container}
          onClick={() => setConnectKey((k) => k + 1)}
        >
          重连
        </CdsButton>
        <div className="flex-1" />
        <div className="relative">
          <CdsButton
            icon={<Upload size="1em" />}
            disabled={!container}
            onClick={() => setArthasOpen((o) => !o)}
          >
            上传 Arthas
          </CdsButton>
          {arthasOpen && container && (
            <ArthasUploadPanel
              cluster={cluster}
              namespace={namespace}
              podName={name}
              container={container}
              connected={termConnected}
              onSendCommand={(cmd) => termRef.current?.sendInput(cmd + '\n')}
              onClose={() => setArthasOpen(false)}
            />
          )}
        </div>
      </div>
      <Text type="secondary" size="footnote" className="mb-2.5 block shrink-0">
        默认以 /bin/bash 进入容器，镜像不含 bash 时自动回退 /bin/sh
      </Text>
      {container ? (
        <PodTerminal
          ref={termRef}
          key={`${cluster}/${namespace}/${name}/${container}/${connectKey}`}
          fillHeight
          podName={name}
          container={container}
          namespace={namespace}
          cluster={cluster}
          shell={shellMode}
          onConnStateChange={(st) => setTermConnected(st === 'connected')}
        />
      ) : (
        <EmptyState title="该 Pod 暂无可进入的容器" />
      )}
    </div>
  )
}

// ===== 通用资源事件抽屉（支持 Pod 与 5 类控制器，精准匹配自身及下属子资源事件） =====
export function ResourceEventsDrawer({
  resourceKind = 'pod',
  name,
  namespace,
  cluster,
}: {
  resourceKind?: ResourceKind
  name: string
  namespace: string
  cluster: string
}) {
  const resetKey = `${cluster}/${namespace}/${resourceKind}/${name}`
  const events = useApi(() => getEvents({ cluster, namespace }, 200), [cluster, namespace, resourceKind, name], { resetKey })
  const matchedEvents = useMemo(() => {
    const all = (events.data?.items ?? []) as EventItem[]
    return all.filter((e) => matchResourceEvent(e, resourceKind, name))
  }, [events.data, resourceKind, name])

  if (events.error && !events.data) return <ErrorState message={events.error} />
  return <EventsTab events={matchedEvents} loading={events.loading && !events.data} />
}

export function PodEventsDrawer(props: { name: string; namespace: string; cluster: string }) {
  return <ResourceEventsDrawer resourceKind="pod" {...props} />
}

// ===== Pod 堆 Dump 抽屉 =====
export function PodDumpDrawer({
  pod,
  cluster,
  onToast,
}: {
  pod: Pod
  cluster: string
  onToast: ToastFn
}) {
  const ns = pod.metadata?.namespace ?? ''
  const name = pod.metadata?.name ?? ''
  return <DumpTriggerPanel cluster={cluster} namespace={ns} pods={[pod]} lockPod={name} onToast={onToast} />
}

const TYPE_META_BY_KIND: Record<ResourceKind, { apiVersion: string; kind: string }> = {
  pod: { apiVersion: 'v1', kind: 'Pod' },
  deployment: { apiVersion: 'apps/v1', kind: 'Deployment' },
  statefulset: { apiVersion: 'apps/v1', kind: 'StatefulSet' },
  daemonset: { apiVersion: 'apps/v1', kind: 'DaemonSet' },
  job: { apiVersion: 'batch/v1', kind: 'Job' },
  cronjob: { apiVersion: 'batch/v1', kind: 'CronJob' },
}

const YAML_HINT_BY_KIND: Record<ResourceKind, string> = {
  pod: 'kubectl edit pod · apiserver 仅允许修改少数字段',
  deployment: 'kubectl edit · 保存即生效，可能触发滚动更新',
  statefulset: 'kubectl edit · 保存即生效，可能触发滚动更新',
  daemonset: 'kubectl edit · 保存即生效，可能触发滚动更新',
  job: 'kubectl apply · apiserver 禁止修改 Job 模板与选择器等不可变字段',
  cronjob: 'kubectl apply · 保存后将于下次调度周期生效',
}

// ===== YAML 编辑面板（支持 Pod 与全部 5 类控制器；按资源分流 workload.write / apply.yaml 只读守卫） =====
export function YamlEditDrawer({
  resourceKind,
  name,
  namespace,
  cluster,
  raw,
  busy,
  onApply,
}: {
  resourceKind: ResourceKind
  name: string
  namespace: string
  cluster: string
  raw: unknown
  busy: boolean
  onApply: (draft: string) => void
}) {
  const auth = useOptionalAuth()
  const writePerm =
    resourceKind === 'deployment' || resourceKind === 'statefulset' || resourceKind === 'daemonset'
      ? 'workload.write'
      : 'apply.yaml'
  const canApply = auth?.me
    ? auth.canAccess(writePerm, { cluster, namespace, scopeLevel: 'namespace' })
    : !isReadonly()

  const baseline = useMemo(() => {
    const normalized = normalizeResourceForYaml(raw, TYPE_META_BY_KIND[resourceKind])
    try {
      return yaml.dump(normalized)
    } catch {
      return JSON.stringify(normalized, null, 2)
    }
  }, [raw, resourceKind])

  const [draft, setDraft] = useState(baseline)
  return (
    <div>
      <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
        <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
          {YAML_HINT_BY_KIND[resourceKind]}
        </Mono>
        <WriteOnly perm={writePerm} cluster={cluster} namespace={namespace} scopeLevel="namespace">
          <div className="flex gap-2">
            <CdsButton onClick={() => setDraft(baseline)}>重置</CdsButton>
            <CdsButton variant="primary" loading={busy} onClick={() => onApply(draft)}>应用变更</CdsButton>
          </div>
        </WriteOnly>
      </div>
      <Suspense fallback={<EditorFallback height={520} />}>
        <YamlEditor
          value={draft}
          originalValue={baseline}
          filename={`${name}.yaml`}
          readOnly={!canApply}
          onChange={setDraft}
          height={520}
        />
      </Suspense>
    </div>
  )
}

// ===== CronJob 详情抽屉 =====
export function CronJobDetailDrawer({
  row,
  cluster,
  busy,
  onRerunJob,
  onOpenJob,
}: {
  row: { name: string; namespace: string; raw?: unknown }
  cluster: string
  busy: boolean
  onRerunJob: (jobName: string, namespace: string) => void
  onOpenJob: (jobName: string, namespace: string) => void
}) {
  const ns = row.namespace
  const name = row.name
  const resetKey = `${cluster}/${ns}/${name}`
  const fetchedCjs = useApi(
    () => getCronJobs({ cluster, namespace: ns }, name, 1, 50),
    [cluster, ns, name],
    { enabled: !row.raw, resetKey },
  )
  const cj = useMemo(() => {
    if (row.raw) return row.raw as CronJob
    return ((fetchedCjs.data?.items ?? []) as CronJob[]).find((c) => c.metadata?.name === name) ?? null
  }, [row.raw, fetchedCjs.data, name])

  const jobs = useApi(() => getJobs({ cluster, namespace: ns }, '', 1, 200), [cluster, ns, name], { resetKey })
  const containers = useMemo(() => extractPodSpecContainers(cj?.spec?.jobTemplate?.spec?.template?.spec), [cj])

  const ownedJobs = useMemo(() => {
    const all = (jobs.data?.items ?? []) as Job[]
    return all.filter(
      (j) =>
        j.metadata?.ownerReferences?.some((o) => o.kind === 'CronJob' && o.name === name) ||
        (j.metadata?.name ?? '').startsWith(name + '-'),
    )
  }, [jobs.data, name])

  if (!row.raw && fetchedCjs.loading && !fetchedCjs.data) return <Loading />
  if (!row.raw && fetchedCjs.error && !fetchedCjs.data) return <ErrorState message={fetchedCjs.error} />
  if (!cj) return <EmptyState title="CronJob 不存在或已被删除" />

  return (
    <div>
      <div className="flex flex-col gap-[22px]">
        <div>
          <DrawerSection>调度配置</DrawerSection>
          <DetailRows
            rows={[
              ['命名空间', ns],
              ['Cron 表达式', cj.spec?.schedule ?? '—'],
              ['并发策略', cj.spec?.concurrencyPolicy ?? 'Allow'],
              ['调度状态', cj.spec?.suspend ? '已暂停 (Suspended)' : '活跃 (Active)'],
              ['启动截止秒数', cj.spec?.startingDeadlineSeconds != null ? `${cj.spec.startingDeadlineSeconds}s` : '未设置'],
              ['历史保留限额', `成功 ${cj.spec?.successfulJobsHistoryLimit ?? 3} · 失败 ${cj.spec?.failedJobsHistoryLimit ?? 1}`],
              ['活跃 Job 数', String(cj.status?.active?.length ?? 0)],
              ['上次调度时间', fmtTs(cj.status?.lastScheduleTime)],
              ['上次成功时间', fmtTs(cj.status?.lastSuccessfulTime)],
              ['创建时间', fmtTs(cj.metadata?.creationTimestamp)],
            ]}
          />
        </div>

        {containers.length > 0 && (
          <div>
            <DrawerSection>Job 模板容器（{containers.length}）</DrawerSection>
            <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
              {containers.map((c) => (
                <ContainerSpecCard key={`${c.isInit ? 'init' : 'app'}-${c.name}`} container={c} />
              ))}
            </div>
          </div>
        )}

        <div>
          <DrawerSection>历史 Job 记录（{ownedJobs.length}）</DrawerSection>
          {jobs.loading && !jobs.data ? (
            <Loading />
          ) : ownedJobs.length === 0 ? (
            <EmptyState title="暂无由此 CronJob 创建的历史 Job" />
          ) : (
            <div className="flex flex-col gap-2">
              {ownedJobs.map((j) => {
                const jName = j.metadata?.name ?? ''
                const st = jobStatus(j)
                return (
                  <div
                    key={jName}
                    className="flex items-center gap-2.5 rounded-[8px] bg-[var(--cds-surface-3)] px-3 py-2.5"
                  >
                    <Dot kind={st.label === 'Running' ? 'running' : st.label === 'Failed' ? 'error' : st.ok ? 'ready' : 'warning'} />
                    <div style={{ flex: 1, minWidth: 0 }}>
                      <MiddleEllipsisMono
                        text={jName}
                        copyable
                        onClick={() => onOpenJob(jName, ns)}
                        style={{
                          fontSize: 12,
                          fontWeight: 600,
                          color: 'var(--cds-interact-text)',
                        }}
                      />
                    </div>
                    <Badge status={st.label}>{st.label}</Badge>
                    <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                      {j.status?.succeeded ?? 0}/{j.spec?.completions ?? 1}
                    </Mono>
                    <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{jobDuration(j)}</Mono>
                    <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{age(j.metadata?.creationTimestamp)}</Mono>
                    <WriteOnly perm="workload.write" cluster={cluster} namespace={ns} scopeLevel="namespace">
                      <CdsButton size="xs" disabled={busy} onClick={() => onRerunJob(jName, ns)}>
                        重跑
                      </CdsButton>
                    </WriteOnly>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
