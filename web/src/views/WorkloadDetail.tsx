import { useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import * as yaml from 'js-yaml'
import { Database, RefreshCw } from 'lucide-react'
import {
  Card,
  CdsButton,
  ConfirmationDialog,
  CopyButton,
  Dot,
  EmptyState,
  ErrorState,
  Mono,
  ReadonlyDisabled,
  SegmentedControl,
  SkeletonBlock,
  WriteOnly,
} from '../components/ui'
import { DirectionalTabPanel } from '../components/motion/DirectionAwareTabs'
import { Alert } from '../components/ui/alert'
import { Badge } from '../components/ui/badge'
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '../components/ui/sheet'
import { SimpleTooltip } from '../components/ui/tooltip'
import { useMessage } from '../components/ui/use-message'
import { AgeCell } from '../components/list'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import {
  applyHpa,
  applyWorkloadYaml,
  applyYaml,
  deleteDaemonSet,
  deleteDeployment,
  deleteHpa,
  deletePod,
  deleteStatefulSet,
  getDaemonSetDetail,
  getDeploymentDetail,
  getEvents,
  getPodDetail,
  getPodMetrics,
  getPods,
  getStatefulSetDetail,
  restartWorkload,
  rollbackDeployment,
  scaleWorkload,
  updateDeployImage,
} from '../api/k8s'
import type { EventItem, Pod } from '../api/types'
import { LIST_ROUTE_BY_KIND } from '../components/layout/nav'
import { isWorkloadTransitioning, workloadStatus } from '../lib/status'
import { DumpTriggerPanel } from '../components/stability'
import { WorkloadConfigTab } from './WorkloadConfig'
import { ImageModal, ScaleModal } from './Workloads'
import { matchResourceEvent } from './workloads/controllerActionsModel'
import { normalizeResourceForYaml } from './workloads/podActionsModel'
import { podRestartCount, resolvePodOwner } from '../lib/pod'
import type { PodStatusLike } from '../lib/pod'
import { Overview } from './workload-detail/OverviewTab'
import { HpaSection, RevisionsTab } from './workload-detail/ScalingRevisionsTabs'
import { EventsTab, ExecTab, LogsTab, YamlTab } from './workload-detail/RuntimeDiagTabs'
import { CoverageTab, StorageTab, WlPodsTab } from './workload-detail/ResourceSubTabs'
import { WorkloadMetricsTab } from './workload-detail/WorkloadMetricsTab'
import { INFO_LINK, tagTone } from './workload-detail/detailShared'
import {
  KIND_LABEL,
  KIND_TAG,
  MONO_FONT,
  containersOf,
  matchPodToWorkload,
  workloadReadyAndDesired,
} from './workload-detail/workloadDetailModel'
import type { Kind, LogExecTarget, Tab, WL } from './workload-detail/workloadDetailModel'

// 各 kind 对应的删除接口（工作负载级联删除其下 Pod；Pod 由控制器重建）
const DELETE_API: Record<Kind, (name: string, namespace: string, cluster?: string) => Promise<unknown>> = {
  deployment: deleteDeployment,
  statefulset: deleteStatefulSet,
  daemonset: deleteDaemonSet,
  pod: deletePod,
}

function resolveTabParam(raw: string | null, kind: Kind): Tab {
  if (!raw) return 'overview'
  const normalized = raw === 'volumes' ? 'storage' : raw
  const validByKind: Record<Kind, readonly Tab[]> = {
    pod: ['overview', 'metrics', 'storage', 'logs', 'exec', 'events', 'yaml'],
    deployment: ['overview', 'metrics', 'config', 'scaling', 'revisions', 'pods', 'storage', 'logs', 'exec', 'events', 'yaml'],
    statefulset: ['overview', 'metrics', 'config', 'pods', 'storage', 'logs', 'exec', 'events', 'yaml'],
    daemonset: ['overview', 'metrics', 'config', 'pods', 'storage', 'coverage', 'logs', 'exec', 'events', 'yaml'],
  }
  return validByKind[kind].includes(normalized as Tab) ? (normalized as Tab) : 'overview'
}

export function WorkloadDetailPage() {
  const { kind = 'deployment', namespace = '', name = '' } = useParams() as { kind: Kind; namespace: string; name: string }
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const { cluster, refreshToken } = useApp()
  const message = useMessage()
  const [staticTick, setStaticTick] = useState(0)
  const [podTick, setPodTick] = useState(0)
  const [metricsTick, setMetricsTick] = useState(0)
  const watchUntilRef = useRef(0)
  const fastSinceRef = useRef(0)
  const urlTabParam = searchParams.get('tab')
  const [tab, setTab] = useState<Tab>(() => resolveTabParam(urlTabParam, kind))
  const [busy, setBusy] = useState(false)
  const [panel, setPanel] = useState<null | { kind: 'dump'; lockPod?: string }>(null)
  // 删除确认目标：isSelf=true 表示删除当前详情页自身资源（删除成功后返回对应列表页），isSelf=false 表示在 Pods 子表删除单个子 Pod
  const [delTarget, setDelTarget] = useState<{ kind: Kind; name: string; isSelf: boolean } | null>(null)
  const [scaleOpen, setScaleOpen] = useState(false)
  const [imageOpen, setImageOpen] = useState(false)
  // 跨 Tab 容器日志/终端预选目标
  const [logExecTarget, setLogExecTarget] = useState<LogExecTarget | null>(null)

  const routeKey = `${cluster}/${kind}/${namespace}/${name}`
  const [prevRouteKey, setPrevRouteKey] = useState(routeKey)
  const [prevUrlTabParam, setPrevUrlTabParam] = useState(urlTabParam)
  if (prevRouteKey !== routeKey) {
    setPrevRouteKey(routeKey)
    setPrevUrlTabParam(urlTabParam)
    setTab(resolveTabParam(urlTabParam, kind))
    setPanel(null)
    setDelTarget(null)
    setScaleOpen(false)
    setImageOpen(false)
    setLogExecTarget(null)
  } else if (urlTabParam !== prevUrlTabParam) {
    setPrevUrlTabParam(urlTabParam)
    setTab(resolveTabParam(urlTabParam, kind))
  }

  function selectTab(nextTab: Tab) {
    setTab(nextTab)
    const nextParams = new URLSearchParams(searchParams)
    if (nextTab === 'overview') {
      nextParams.delete('tab')
    } else {
      nextParams.set('tab', nextTab)
    }
    setPrevUrlTabParam(nextParams.get('tab'))
    setSearchParams(nextParams, { replace: true })
  }

  useEffect(() => {
    watchUntilRef.current = 0
    fastSinceRef.current = 0
  }, [routeKey])

  const detailLoader = useMemo(() => {
    switch (kind) {
      case 'statefulset':
        return () => getStatefulSetDetail(name, namespace, cluster)
      case 'daemonset':
        return () => getDaemonSetDetail(name, namespace, cluster)
      case 'pod':
        return () => getPodDetail(name, namespace, cluster)
      default:
        return () => getDeploymentDetail(name, namespace, cluster)
    }
  }, [kind, name, namespace, cluster])

  const detail = useApi(detailLoader, [kind, name, namespace, cluster, podTick, refreshToken], { resetKey: routeKey })
  const pods = useApi(
    () => getPods({ cluster, namespace }, '', 1, 500),
    [cluster, namespace, podTick, refreshToken],
    { enabled: kind !== 'pod', resetKey: `${cluster}/${namespace}` },
  )
  const podMetrics = useApi(
    () => getPodMetrics({ cluster, namespace }),
    [cluster, namespace, metricsTick, refreshToken],
    { resetKey: `${cluster}/${namespace}` },
  )
  const eventsSyncTick = tab === 'events' ? podTick : staticTick
  const events = useApi(
    () => getEvents({ cluster, namespace }, 200),
    [cluster, namespace, eventsSyncTick, refreshToken],
    { resetKey: `${cluster}/${namespace}` },
  )

  const wl = detail.data as WL | null
  const isPod = kind === 'pod'

  const metricByKey = useMemo(
    () => new Map((podMetrics.data ?? []).map((m) => [`${m.namespace}/${m.name}`, m])),
    [podMetrics.data],
  )

  const wlPods = useMemo(() => {
    if (!wl) return []
    if (isPod) return [wl as unknown as Pod]
    const all = (pods.data?.items ?? []) as Pod[]
    return all.filter((p) => matchPodToWorkload(p, kind, wl, name))
  }, [pods.data, isPod, kind, name, wl])

  const transitioning = Boolean(wl && isWorkloadTransitioning(kind, wl, wlPods))
  const inEditingTab = tab === 'config' || tab === 'yaml'

  // 智能双档静默刷新：操作观察期 (15s) 或过渡态时 2s 快刷（上限 180s 防卡死），稳态时 10s 低频同步；后台标签页与配置编辑态暂停常规轮询
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined
    const schedule = () => {
      const now = Date.now()
      const inWatch = now < watchUntilRef.current
      let wantFast = inWatch || transitioning
      if (wantFast) {
        if (fastSinceRef.current === 0) fastSinceRef.current = now
        else if (!inWatch && now - fastSinceRef.current > 180_000) wantFast = false
      } else {
        fastSinceRef.current = 0
      }
      if (inEditingTab && !inWatch) return
      const delay = wantFast ? 2_000 : 10_000
      timer = setTimeout(() => {
        if (typeof document === 'undefined' || !document.hidden) {
          setPodTick((t) => t + 1)
        } else {
          schedule()
        }
      }, delay)
    }
    schedule()
    return () => {
      if (timer !== undefined) clearTimeout(timer)
    }
  }, [routeKey, transitioning, inEditingTab, podTick])

  useEffect(() => {
    const id = setInterval(() => {
      if ((typeof document === 'undefined' || !document.hidden) && !inEditingTab) {
        setMetricsTick((t) => t + 1)
      }
    }, 10_000)
    const onVis = () => {
      if (typeof document !== 'undefined' && !document.hidden && !inEditingTab) {
        setPodTick((t) => t + 1)
        setMetricsTick((t) => t + 1)
      }
    }
    document.addEventListener('visibilitychange', onVis)
    return () => {
      clearInterval(id)
      document.removeEventListener('visibilitychange', onVis)
    }
  }, [routeKey, inEditingTab])

  // 精确匹配关联事件：控制器自身 + 下属 ReplicaSet + 下属 Pod（含刚被销毁/替换的控制器子 Pod）
  const wlEvents = useMemo(() => {
    const all = (events.data?.items ?? []) as EventItem[]
    const allNamespacePods = new Set(
      ((pods.data?.items ?? []) as Pod[]).map((p) => p.metadata?.name).filter(Boolean) as string[],
    )
    const podNames = new Set(wlPods.map((p) => p.metadata?.name).filter(Boolean) as string[])
    if (isPod) podNames.add(name)
    return all.filter((e) => {
      const obj = e.object ?? ''
      const slashIdx = obj.indexOf('/')
      const objKind = slashIdx >= 0 ? obj.slice(0, slashIdx).toLowerCase() : ''
      const objName = slashIdx >= 0 ? obj.slice(slashIdx + 1) : obj
      if (objKind === 'pod') {
        if (podNames.has(objName)) return true
        // 若该 Pod 仍在存活列表中但不属于 wlPods，说明它属于其他控制器，不误归属；仅对已销毁 Pod 用命名模式兜底
        return !allNamespacePods.has(objName) && matchResourceEvent(e, kind, name)
      }
      return matchResourceEvent(e, kind, name)
    })
  }, [events.data, pods.data, wlPods, isPod, kind, name])

  // YAML 草稿：未编辑时随最新 wl 平滑同步，Pod 自动补齐 apiVersion/kind 便于直接应用
  const latestYaml = useMemo(() => {
    if (!wl) return ''
    const normalized =
      kind === 'pod'
        ? normalizeResourceForYaml(wl, { apiVersion: 'v1', kind: 'Pod' })
        : wl
    try {
      return yaml.dump(normalized)
    } catch {
      return JSON.stringify(normalized, null, 2)
    }
  }, [wl, kind])
  const [yamlDraft, setYamlDraft] = useState('')
  const [yamlBaseline, setYamlBaseline] = useState('')
  const [yamlRouteKey, setYamlRouteKey] = useState(routeKey)
  if (yamlRouteKey !== routeKey) {
    setYamlRouteKey(routeKey)
    setYamlBaseline(latestYaml)
    setYamlDraft(latestYaml)
  } else if (latestYaml !== yamlBaseline) {
    const isYamlDirty = yamlBaseline !== '' && yamlDraft !== yamlBaseline
    setYamlBaseline(latestYaml)
    if (!isYamlDirty) {
      setYamlDraft(latestYaml)
    }
  }

  function triggerPostActionWatch(watchMs = 15_000) {
    if (watchMs > 0) {
      watchUntilRef.current = Math.max(watchUntilRef.current, Date.now() + watchMs)
      fastSinceRef.current = 0
    }
    setPodTick((t) => t + 1)
    setMetricsTick((t) => t + 1)
  }

  function flash(msg: string, tone: 'ok' | 'err') {
    if (tone === 'ok') message.success(msg)
    else message.error(msg)
  }
  async function run(action: () => Promise<unknown>, okMsg: string): Promise<boolean> {
    setBusy(true)
    try {
      await action()
      flash(okMsg, 'ok')
      setStaticTick((t) => t + 1)
      triggerPostActionWatch(15_000)
      return true
    } catch (e) {
      flash((e as Error).message, 'err')
      return false
    } finally {
      setBusy(false)
    }
  }

  async function applyPodYamlDraft() {
    const ok = await run(async () => {
      const resp = await applyYaml(yamlDraft, cluster)
      const first = resp.results?.[0]
      if (!first) throw new Error('后端未返回应用结果')
      if (first.action === 'failed') throw new Error(first.error ?? '应用失败')
    }, '已应用 YAML')
    if (ok) setYamlBaseline(yamlDraft)
  }

  function jumpToLogs(podName?: string, containerName?: string, previous?: boolean) {
    setLogExecTarget({ pod: podName, container: containerName, previous: Boolean(previous), key: Date.now() })
    selectTab('logs')
  }

  function jumpToExec(podName?: string, containerName?: string) {
    setLogExecTarget({ pod: podName, container: containerName, key: Date.now() })
    selectTab('exec')
  }

  const TABS: { key: Tab; label: string }[] = [
    { key: 'overview', label: '概览' },
    { key: 'metrics', label: '监控' },
    ...(!isPod ? [{ key: 'config' as Tab, label: '配置' }] : []),
    ...(kind === 'deployment' ? [{ key: 'scaling' as Tab, label: '弹性伸缩' }] : []),
    ...(kind === 'deployment' ? [{ key: 'revisions' as Tab, label: '版本历史' }] : []),
    ...(!isPod ? [{ key: 'pods' as Tab, label: 'Pods' }] : []),
    { key: 'storage', label: '存储卷' },
    ...(kind === 'daemonset' ? [{ key: 'coverage' as Tab, label: '节点覆盖' }] : []),
    { key: 'logs', label: '日志' },
    { key: 'exec', label: '终端' },
    { key: 'events', label: '事件' },
    { key: 'yaml', label: 'YAML' },
  ]

  if (detail.loading && !detail.data) {
    return (
      <div className="cds-page-enter">
        <div
          onClick={() => navigate(LIST_ROUTE_BY_KIND[kind])}
          style={{
            display: 'inline-flex',
            alignItems: 'center',
            gap: 7,
            fontSize: 13,
            fontWeight: 500,
            color: 'var(--cds-text-tertiary)',
            marginBottom: 14,
            cursor: 'pointer',
          }}
        >
          ‹ {KIND_LABEL[kind]} 列表
        </div>
        <Card>
          <div className="flex items-center gap-2.5 flex-wrap">
            <Badge tone={tagTone(KIND_TAG[kind])}>{KIND_LABEL[kind]}</Badge>
            <h1 style={{ margin: 0, fontSize: 20, fontWeight: 600, fontFamily: MONO_FONT, letterSpacing: '-0.02em' }}>{name}</h1>
            <CopyButton text={name} size="xs" />
          </div>
          <div className="flex gap-[18px] flex-wrap" style={{ marginTop: 14 }}>
            <HeaderMetaItem k="命名空间" v={<Mono>{namespace}</Mono>} />
          </div>
          <div style={{ marginTop: 18 }}>
            <SegmentedControl<Tab>
              value={tab}
              onChange={(k) => { setLogExecTarget(null); selectTab(k) }}
              options={TABS.map((t) => ({ value: t.key, label: t.label }))}
            />
          </div>
        </Card>
        <div style={{ height: 16 }} />
        <Card>
          <SkeletonBlock rows={6} />
        </Card>
      </div>
    )
  }
  if (detail.error && !detail.data) return <ErrorState message={detail.error} />
  if (!wl) return <EmptyState title="资源不存在" />

  const { readyCount, desiredCount } = workloadReadyAndDesired(kind, wl)
  const ready = `${readyCount}/${desiredCount}`

  const wlSt = workloadStatus(kind, wl)
  const podOwner = isPod ? resolvePodOwner(wl as unknown as PodStatusLike) : null
  const podRestarts = isPod ? podRestartCount(wl as unknown as PodStatusLike) : 0
  const selectorEntries = Object.entries(wl.spec?.selector?.matchLabels ?? {})
  const selectorSummary =
    selectorEntries.length > 0
      ? selectorEntries
          .slice(0, 2)
          .map(([k, v]) => `${k}=${v}`)
          .join(', ') + (selectorEntries.length > 2 ? ` +${selectorEntries.length - 2}` : '')
      : '—'
  const strategyText = (() => {
    if (isPod) return '—'
    if (kind === 'deployment') {
      const t = wl.spec?.strategy?.type ?? 'RollingUpdate'
      const ru = wl.spec?.strategy?.rollingUpdate
      return ru && t === 'RollingUpdate'
        ? `${t} (${ru.maxSurge ?? '25%'} / ${ru.maxUnavailable ?? '25%'})`
        : t
    }
    const t = wl.spec?.updateStrategy?.type ?? 'RollingUpdate'
    const part = wl.spec?.updateStrategy?.rollingUpdate?.partition
    return part != null && t === 'RollingUpdate' ? `${t} (partition: ${part})` : t
  })()

  return (
    <div className="cds-page-enter">
      {/* 顶部返回导航（对齐 NodeDetail 标杆风格） */}
      <div
        onClick={() => navigate(LIST_ROUTE_BY_KIND[kind])}
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          gap: 7,
          fontSize: 13,
          fontWeight: 500,
          color: 'var(--cds-text-tertiary)',
          marginBottom: 14,
          cursor: 'pointer',
        }}
      >
        ‹ {KIND_LABEL[kind]} 列表
      </div>

      {/* 顶栏恒定壳体卡片 */}
      <Card>
        <div className="flex items-start justify-between gap-4 flex-wrap">
          <div style={{ minWidth: 0, flex: 1 }}>
            <div className="flex items-center gap-2.5 flex-wrap">
              <Badge tone={tagTone(KIND_TAG[kind])}>{KIND_LABEL[kind]}</Badge>
              <h1 style={{ margin: 0, fontSize: 20, fontWeight: 600, fontFamily: MONO_FONT, letterSpacing: '-0.02em' }}>{name}</h1>
              <CopyButton text={name} size="xs" />
              <SimpleTooltip title={wlSt.reason}>
                <span className="inline-flex">
                  <Badge tone={tagTone(wlSt.color)} icon={<Dot color="currentColor" />}>
                    {wlSt.label}
                  </Badge>
                </span>
              </SimpleTooltip>
            </div>

            {/* 双行/自适应关键元数据条 */}
            <div className="flex gap-5 flex-wrap" style={{ marginTop: 14 }}>
              <HeaderMetaItem k="命名空间" v={<Mono>{namespace}</Mono>} />
              <HeaderMetaItem
                k={isPod ? '就绪容器' : '就绪副本'}
                v={
                  <Mono style={{ color: readyCount < desiredCount && desiredCount > 0 ? 'var(--cds-warning)' : undefined }}>
                    {ready}
                  </Mono>
                }
              />
              {isPod ? (
                <>
                  <HeaderMetaItem
                    k="所在节点"
                    v={
                      wl.spec?.nodeName ? (
                        <Link to={`/nodes/${encodeURIComponent(wl.spec.nodeName)}`} className={INFO_LINK}>
                          <Mono>{wl.spec.nodeName}</Mono>
                        </Link>
                      ) : (
                        <Mono style={{ color: 'var(--cds-text-tertiary)' }}>未调度</Mono>
                      )
                    }
                  />
                  <HeaderMetaItem
                    k="Pod IP"
                    v={
                      wl.status?.podIP ? (
                        <span className="cds-copy-trigger" style={{ gap: 4 }}>
                          <Mono>{wl.status.podIP}</Mono>
                          <CopyButton text={wl.status.podIP} size="xxs" iconOnly revealOnHover />
                        </span>
                      ) : (
                        <Mono style={{ color: 'var(--cds-text-tertiary)' }}>—</Mono>
                      )
                    }
                  />
                  <HeaderMetaItem k="QoS 等级" v={<Mono>{wl.status?.qosClass ?? '—'}</Mono>} />
                  <HeaderMetaItem
                    k="累计重启"
                    v={
                      <Mono style={{ color: podRestarts > 0 ? 'var(--cds-error)' : undefined }}>
                        {podRestarts}
                      </Mono>
                    }
                  />
                  {podOwner && (
                    <HeaderMetaItem
                      k="所属控制器"
                      v={
                        podOwner.route ? (
                          <SimpleTooltip title={podOwner.viaReplicaSet ? `经由 ReplicaSet ${podOwner.viaReplicaSet}` : undefined}>
                            <Link to={podOwner.route} className={INFO_LINK}>
                              <Mono>{podOwner.kind}/{podOwner.name}</Mono>
                            </Link>
                          </SimpleTooltip>
                        ) : (
                          <Mono>{podOwner.kind}/{podOwner.name}</Mono>
                        )
                      }
                    />
                  )}
                </>
              ) : (
                <>
                  <HeaderMetaItem k="更新策略" v={<Mono>{strategyText}</Mono>} />
                  {kind === 'statefulset' && wl.spec?.serviceName && (
                    <HeaderMetaItem k="Headless 服务" v={<Mono>{wl.spec.serviceName}</Mono>} />
                  )}
                  <HeaderMetaItem k="Selector" v={<Mono>{selectorSummary}</Mono>} />
                </>
              )}
              <HeaderMetaItem k="运行时长" v={<AgeCell ts={wl.metadata?.creationTimestamp} />} />
            </div>
          </div>

          <WriteOnly>
            <div className="flex justify-end gap-2 flex-wrap" style={{ flex: 'none' }}>
              <CdsButton icon={<Database size="1em" />} onClick={() => setPanel({ kind: 'dump' })} title="对该工作负载的 Pod 触发堆内存转储">
                触发 Dump
              </CdsButton>
              {!isPod && (
                <CdsButton
                  icon={<RefreshCw size="1em" />}
                  disabled={busy}
                  onClick={() =>
                    run(
                      () => restartWorkload(kind as 'deployment' | 'statefulset' | 'daemonset', name, namespace, cluster),
                      '已触发滚动重启',
                    )
                  }
                  title={`对该 ${KIND_LABEL[kind]} 执行原生滚动重启`}
                >
                  滚动重启
                </CdsButton>
              )}
              {(kind === 'deployment' || kind === 'statefulset') && (
                <CdsButton disabled={busy} onClick={() => setScaleOpen(true)} title={`调整该 ${KIND_LABEL[kind]} 的副本数`}>
                  扩缩容
                </CdsButton>
              )}
              {kind === 'deployment' && (
                <CdsButton disabled={busy} onClick={() => setImageOpen(true)} title="更新该 Deployment 的镜像 tag（触发滚动更新）">
                  改镜像
                </CdsButton>
              )}
              <CdsButton
                variant="danger"
                disabled={busy}
                onClick={() => setDelTarget({ kind, name, isSelf: true })}
                title={isPod ? '删除该 Pod（若属于控制器将自动重建）' : `删除该 ${KIND_LABEL[kind]}（级联删除其下所有 Pod）`}
              >
                删除
              </CdsButton>
            </div>
          </WriteOnly>
        </div>

        <div style={{ marginTop: 18 }}>
          <SegmentedControl<Tab>
            value={tab}
            onChange={(k) => { setLogExecTarget(null); selectTab(k) }}
            options={TABS.map((t) => ({ value: t.key, label: t.label }))}
          />
        </div>
      </Card>

      <div style={{ height: 16 }} />

      <Card>
        <DirectionalTabPanel activeKey={tab} index={Math.max(0, TABS.findIndex((t) => t.key === tab))}>
        {tab === 'overview' && (
          <Overview
            wl={wl}
            kind={kind}
            name={name}
            namespace={namespace}
            cluster={cluster}
            tick={staticTick}
            refreshToken={refreshToken}
            wlPods={wlPods}
            metricByKey={metricByKey}
            onOpenLog={(podName, containerName, previous) => jumpToLogs(podName, containerName, previous)}
            onOpenExec={(podName, containerName) => jumpToExec(podName, containerName)}
          />
        )}
        {tab === 'metrics' && (
          <WorkloadMetricsTab
            wl={wl}
            kind={kind}
            name={name}
            namespace={namespace}
            cluster={cluster}
            tick={staticTick}
            refreshToken={refreshToken}
          />
        )}
        {tab === 'config' && !isPod && (
          <ReadonlyDisabled>
            <WorkloadConfigTab
              wl={wl}
              kind={kind as 'deployment' | 'statefulset' | 'daemonset'}
              cluster={cluster}
              busy={busy}
              onApplyYaml={(y) => run(() => applyWorkloadYaml(kind, name, namespace, y, cluster), '配置已保存并应用')}
              onNavigateTab={(t) => selectTab(t as Tab)}
              onOpenScale={() => setScaleOpen(true)}
            />
          </ReadonlyDisabled>
        )}
        {tab === 'scaling' && kind === 'deployment' && (
          <ReadonlyDisabled>
            <HpaSection
              name={name}
              namespace={namespace}
              cluster={cluster}
              tick={staticTick}
              refreshToken={refreshToken}
              busy={busy}
              onSave={(v) => run(() => applyHpa(name, namespace, v, cluster), 'HPA 已保存')}
              onDelete={() => run(() => deleteHpa(name, namespace, cluster), 'HPA 已删除')}
              onOpenScale={() => setScaleOpen(true)}
              currentReplicas={wl.spec?.replicas ?? 1}
            />
          </ReadonlyDisabled>
        )}
        {tab === 'revisions' && kind === 'deployment' && (
          <RevisionsTab
            name={name}
            namespace={namespace}
            cluster={cluster}
            tick={staticTick + (wl.status?.observedGeneration ?? 0)}
            refreshToken={refreshToken}
            busy={busy}
            onRollback={(rev) => run(() => rollbackDeployment(name, namespace, rev, cluster), `已回滚到 revision ${rev}`)}
          />
        )}
        {tab === 'pods' && !isPod && (
          <WlPodsTab
            key={routeKey}
            cluster={cluster}
            namespace={namespace}
            pods={wlPods}
            loading={pods.loading && !pods.data}
            refreshing={pods.loading && Boolean(pods.data)}
            onRefresh={() => triggerPostActionWatch(0)}
            metricByKey={metricByKey}
            onOpenLog={(pName, cName, prev) => jumpToLogs(pName, cName, prev)}
            onOpenExec={(pName, cName) => jumpToExec(pName, cName)}
            onOpenDump={(pName) => setPanel({ kind: 'dump', lockPod: pName })}
            onDelete={(podName) => setDelTarget({ kind: 'pod', name: podName, isSelf: false })}
          />
        )}
        {tab === 'storage' && (
          <StorageTab
            wl={wl}
            kind={kind}
            name={name}
            namespace={namespace}
            cluster={cluster}
            tick={staticTick}
            refreshToken={refreshToken}
          />
        )}
        {tab === 'coverage' && kind === 'daemonset' && (
          <CoverageTab
            wl={wl}
            pods={wlPods}
            namespace={namespace}
            cluster={cluster}
            tick={staticTick}
            refreshToken={refreshToken}
          />
        )}
        {tab === 'logs' && (
          <LogsTab
            pods={wlPods}
            isPod={isPod}
            cluster={cluster}
            namespace={namespace}
            target={logExecTarget}
          />
        )}
        {tab === 'exec' && (
          <ExecTab
            pods={wlPods}
            isPod={isPod}
            cluster={cluster}
            namespace={namespace}
            target={logExecTarget}
          />
        )}
        {tab === 'events' && <EventsTab events={wlEvents} loading={events.loading && !events.data} />}
        {tab === 'yaml' && (
          <YamlTab
            draft={yamlDraft}
            baseline={yamlBaseline}
            filename={`${name}.yaml`}
            setDraft={setYamlDraft}
            isPod={isPod}
            busy={busy}
            onReset={() => setYamlDraft(yamlBaseline)}
            onApply={async () => {
              if (isPod) {
                await applyPodYamlDraft()
              } else {
                const ok = await run(() => applyWorkloadYaml(kind, name, namespace, yamlDraft, cluster), '已应用 YAML')
                if (ok) setYamlBaseline(yamlDraft)
              }
            }}
          />
        )}
        </DirectionalTabPanel>
      </Card>

      {panel?.kind === 'dump' && (
        <PanelSheet
          title="触发堆内存转储"
          subtitle={panel.lockPod ? `Pod · ${namespace}/${panel.lockPod}` : `${KIND_LABEL[kind]} · ${namespace}/${name}`}
          onClose={() => setPanel(null)}
        >
          <DumpTriggerPanel
            key={panel.lockPod ?? (isPod ? name : '__all')}
            cluster={cluster}
            namespace={namespace}
            pods={wlPods}
            lockPod={panel.lockPod ?? (isPod ? name : undefined)}
            onToast={flash}
          />
        </PanelSheet>
      )}
      {scaleOpen && (kind === 'deployment' || kind === 'statefulset') && (
        <ScaleModal
          name={name}
          namespace={namespace}
          current={wl.spec?.replicas ?? 1}
          busy={busy}
          onCancel={() => setScaleOpen(false)}
          onConfirm={async (num) => {
            const ok = await run(() => scaleWorkload(kind, name, num, namespace, cluster), `已调整副本数为 ${num}`)
            if (ok) setScaleOpen(false)
          }}
        />
      )}
      {imageOpen && kind === 'deployment' && (
        <ImageModal
          name={name}
          namespace={namespace}
          currentImage={(containersOf(wl).find((c) => c.name === name) ?? containersOf(wl)[0])?.image ?? '—'}
          busy={busy}
          onCancel={() => setImageOpen(false)}
          onConfirm={async (tag) => {
            const ok = await run(() => updateDeployImage(name, tag, namespace, cluster), `已更新镜像 tag 为 ${tag}`)
            if (ok) setImageOpen(false)
          }}
        />
      )}

      {delTarget && (
        <ConfirmationDialog
          open
          title={`删除 ${KIND_LABEL[delTarget.kind]}`}
          onClose={() => setDelTarget(null)}
          confirmLabel="删除"
          cancelLabel="取消"
          variant="danger"
          confirmLoading={busy}
          onConfirm={async () => {
            const t = delTarget
            setDelTarget(null)
            const ok = await run(() => DELETE_API[t.kind](t.name, namespace, cluster), `已删除 ${t.name}`)
            if (ok && t.isSelf) navigate(LIST_ROUTE_BY_KIND[t.kind])
          }}
        >
          <div className="flex items-center gap-2" style={{
              padding: '9px 13px',
              background: 'var(--cds-tint-error)',
              borderRadius: 8,
              marginBottom: 12,
            }}>
            <Mono style={{ flex: 1, fontWeight: 600, color: 'var(--cds-error)', wordBreak: 'break-all' }}>{delTarget.name}</Mono>
            <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{namespace}</Mono>
          </div>
          <Alert
            tone="warning"
            showIcon
            title={delTarget.kind === 'pod' ? '删除后由控制器重建（如属于某个工作负载）' : '将级联删除其下所有 Pod'}
          />
        </ConfirmationDialog>
      )}
    </div>
  )
}

function HeaderMetaItem({ k, v }: { k: string; v: ReactNode }) {
  return (
    <div style={{ lineHeight: 1.35 }}>
      <div style={{ fontSize: 11, fontWeight: 500, color: 'var(--cds-text-tertiary)', letterSpacing: '0.02em' }}>{k}</div>
      <div style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-text-secondary)', marginTop: 2 }}>{v}</div>
    </div>
  )
}

// 右侧操作面板（Dump）：标题 + 副标题 + 内容；关闭即卸载
function PanelSheet({ title, subtitle, onClose, children }: { title: string; subtitle: string; onClose: () => void; children: ReactNode }) {
  return (
    <Sheet open onOpenChange={(next) => { if (!next) onClose() }}>
      <SheetContent width={480}>
        <SheetHeader>
          <SheetTitle>{title}</SheetTitle>
          <SheetDescription>{subtitle}</SheetDescription>
        </SheetHeader>
        <SheetBody>{children}</SheetBody>
      </SheetContent>
    </Sheet>
  )
}
