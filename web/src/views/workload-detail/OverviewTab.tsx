import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { ChevronDown, ChevronRight } from 'lucide-react'
import { CdsButton, CdsMetaGrid, CopyButton, Dot, Mono, ProgressBar } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { AgeCell } from '../../components/list'
import { useApi } from '../../hooks/useApi'
import { useCanPodExec } from '../../hooks/useCanPodExec'
import { getIngresses, getServices } from '../../api/k8s'
import type { Ingress, Pod, PodMetric, Service } from '../../api/types'
import { age, formatDateTime } from '../../lib/format'
import { ResourceMeter } from '../../components/ResourceMeter'
import { fmtCpu, fmtMemBytes, podResources } from '../../lib/metrics'
import { statusTagColor } from '../../lib/status'
import {
  aggregateContainerStatusFromPods,
  extractContainerDiag,
  isNativeSidecar,
  nativeSidecarNames,
  podRestartCount,
  podStatus,
  resolvePodOwner,
} from '../../lib/pod'
import type { ContainerDiag, PodStatusLike } from '../../lib/pod'
import { ContainerDiagCard } from './ContainerDiagCard'
import { SectionTitle } from './SectionTitle'
import { INFO_LINK } from './detailShared'
import { MONO_FONT, podSpecOf, workloadReadyAndDesired } from './workloadDetailModel'
import type { Kind, WL } from './workloadDetailModel'

// ============================ 概览 Tab（四层全息排障布局） ============================
export function Overview({
  wl,
  kind,
  name,
  namespace,
  cluster,
  tick,
  refreshToken,
  wlPods,
  metricByKey,
  onOpenLog,
  onOpenExec,
}: {
  wl: WL
  kind: Kind
  name: string
  namespace: string
  cluster: string
  tick: number
  refreshToken: number
  wlPods: Pod[]
  metricByKey: Map<string, PodMetric>
  onOpenLog: (podName?: string, containerName?: string, previous?: boolean) => void
  onOpenExec: (podName?: string, containerName?: string) => void
}) {
  const isPod = kind === 'pod'
  const canExec = useCanPodExec(cluster, namespace)
  const resetKey = `${cluster}/${namespace}`
  const svcs = useApi(() => getServices({ cluster, namespace }, '', 1, 200), [cluster, namespace, tick, refreshToken], { resetKey })
  const ings = useApi(() => getIngresses({ cluster, namespace }, '', 1, 200), [cluster, namespace, tick, refreshToken], { resetKey })

  const [annotOpen, setAnnotOpen] = useState(false)

  // ---- 第 1 层数据计算：就绪度、状态分布/崩溃摘要、实时 CPU/内存水位 ----
  const { readyCount, desiredCount } = workloadReadyAndDesired(kind, wl)
  const readyPct = desiredCount > 0 ? Math.round((readyCount / desiredCount) * 100) : 0

  const postureSubText = (() => {
    if (isPod) {
      const ics = wl.status?.initContainerStatuses ?? []
      const sidecars = nativeSidecarNames(wl.spec)
      const oneShotInits = ics.filter((c) => !sidecars.has(c.name ?? ''))
      const oneShotDone = oneShotInits.filter((c) => c.state?.terminated?.exitCode === 0).length
      const sidecarNote = sidecars.size > 0 ? `（含 Sidecar ${sidecars.size}）` : ''
      return oneShotInits.length > 0
        ? `常驻容器 ${readyCount}/${desiredCount}${sidecarNote} · Init ${oneShotDone}/${oneShotInits.length}`
        : `常驻容器 ${readyCount}/${desiredCount}${sidecarNote} 就绪`
    }
    if (kind === 'deployment') {
      return `已更新 ${wl.status?.updatedReplicas ?? 0} · 可用 ${wl.status?.availableReplicas ?? 0} · 不可用 ${wl.status?.unavailableReplicas ?? 0}`
    }
    if (kind === 'statefulset') {
      return `当前 ${wl.status?.currentReplicas ?? 0} · 已更新 ${wl.status?.updatedReplicas ?? 0}`
    }
    return `已调度 ${wl.status?.currentNumberScheduled ?? 0}/${desiredCount} · 可用 ${wl.status?.numberAvailable ?? 0}`
  })()

  // Pod 分布与重启汇总（含 initContainers / 原生 Sidecar 重启计数）
  const podStats = useMemo(() => {
    let running = 0, pending = 0, failed = 0, restarts = 0
    for (const p of wlPods) {
      const st = podStatus(p)
      const c = statusTagColor(st.label)
      if (st.ok) running++
      else if (c === 'error') failed++
      else pending++
      restarts += podRestartCount(p)
    }
    return { running, pending, failed, restarts }
  }, [wlPods])

  // CPU & 内存汇总（对 wlPods 求和）
  const resourceTotals = useMemo(() => {
    let cpuUsage = 0, memUsage = 0, hasMetric = false
    let reqCpu = 0, limCpu = 0, reqMem = 0, limMem = 0
    let hasReqCpu = false, hasLimCpu = false, hasReqMem = false, hasLimMem = false

    for (const p of wlPods) {
      const pName = p.metadata?.name ?? ''
      const pNs = p.metadata?.namespace ?? namespace
      const m = metricByKey.get(`${pNs}/${pName}`)
      if (m) {
        cpuUsage += m.cpuUsageMilli
        memUsage += m.memUsageBytes
        hasMetric = true
      }
      const r = podResources(p)
      if (r.reqCpu != null) { reqCpu += r.reqCpu; hasReqCpu = true }
      if (r.limCpu != null) { limCpu += r.limCpu; hasLimCpu = true }
      if (r.reqMem != null) { reqMem += r.reqMem; hasReqMem = true }
      if (r.limMem != null) { limMem += r.limMem; hasLimMem = true }
    }
    return {
      cpuUsage: hasMetric ? cpuUsage : undefined,
      memUsage: hasMetric ? memUsage : undefined,
      reqCpu: hasReqCpu ? reqCpu : undefined,
      limCpu: hasLimCpu ? limCpu : undefined,
      reqMem: hasReqMem ? reqMem : undefined,
      limMem: hasLimMem ? limMem : undefined,
    }
  }, [wlPods, metricByKey, namespace])

  // ---- 第 4 层容器诊断提取（同时供第 1 层崩溃摘要使用；控制器自动聚合下属 wlPods 的容器状态与最近崩溃） ----
  const pSpec = podSpecOf(wl, kind)
  const containerDiags = useMemo(() => {
    const initSpecs = pSpec?.initContainers ?? []
    const appSpecs = pSpec?.containers ?? []
    const initStatuses = wl.status?.initContainerStatuses ?? []
    const appStatuses = wl.status?.containerStatuses ?? []

    const list: { diag: ContainerDiag; targetPodName?: string }[] = []
    const podSucceeded =
      isPod && (wl.status?.phase === 'Succeeded' || podStatus(wl as unknown as PodStatusLike).label === 'Completed')
    for (const ic of initSpecs) {
      const agg = isPod
        ? { status: initStatuses.find((s) => s.name === ic.name), targetPodName: name }
        : aggregateContainerStatusFromPods(wlPods, ic.name ?? '', isNativeSidecar(ic) ? 'sidecar' : 'init')
      const diag = extractContainerDiag(ic, agg.status, true, { podSucceeded })
      if (!isPod && diag.lastTerminated && agg.targetPodName) {
        diag.lastTerminated.podName = agg.targetPodName
      }
      list.push({ diag, targetPodName: agg.targetPodName })
    }
    for (const ac of appSpecs) {
      const agg = isPod
        ? { status: appStatuses.find((s) => s.name === ac.name), targetPodName: name }
        : aggregateContainerStatusFromPods(wlPods, ac.name ?? '', 'app')
      const diag = extractContainerDiag(ac, agg.status, false)
      if (!isPod && diag.lastTerminated && agg.targetPodName) {
        diag.lastTerminated.podName = agg.targetPodName
      }
      list.push({ diag, targetPodName: agg.targetPodName })
    }
    return list
  }, [pSpec, wl, isPod, name, wlPods])

  const latestCrash = useMemo(
    () => containerDiags.find((c) => c.diag.lastTerminated != null)?.diag.lastTerminated,
    [containerDiags],
  )

  // ---- 第 2 层：关联 Service & Ingress 暴露拓扑匹配 ----
  const targetLabels = useMemo(() => {
    if (isPod) return wl.metadata?.labels ?? {}
    return wl.spec?.template?.metadata?.labels ?? wl.spec?.selector?.matchLabels ?? {}
  }, [wl, isPod])

  const stsServiceName = wl.spec?.serviceName
  const matchedServices = useMemo(() => {
    const all = (svcs.data?.items ?? []) as Service[]
    return all.filter((s) => {
      if (kind === 'statefulset' && stsServiceName && s.metadata?.name === stsServiceName) {
        return true
      }
      const sel = s.spec?.selector ?? {}
      const keys = Object.keys(sel)
      if (keys.length === 0) return false
      return keys.every((k) => targetLabels[k] === sel[k])
    })
  }, [svcs.data, targetLabels, kind, stsServiceName])

  const matchedIngresses = useMemo(() => {
    if (matchedServices.length === 0) return []
    const svcNames = new Set(matchedServices.map((s) => s.metadata?.name).filter(Boolean) as string[])
    const all = (ings.data?.items ?? []) as Ingress[]
    return all.filter((ing) =>
      (ing.spec?.rules ?? []).some((r) =>
        (r.http?.paths ?? []).some((p) => svcNames.has(p.backend?.service?.name ?? '')),
      ),
    )
  }, [ings.data, matchedServices])

  // ---- 第 2 层：左栏规格 CdsMetaGrid 数据 ----
  const specItems = useMemo(() => {
    const base = [
      { key: 'name', label: '名称', value: wl.metadata?.name ?? '—', copyText: wl.metadata?.name, mono: true },
      { key: 'ns', label: '命名空间', value: wl.metadata?.namespace ?? '—', mono: true },
      { key: 'uid', label: 'UID', value: wl.metadata?.uid ?? '—', copyText: wl.metadata?.uid, mono: true },
      { key: 'created', label: '创建时间', value: `${formatDateTime(wl.metadata?.creationTimestamp)} (${age(wl.metadata?.creationTimestamp)})`, mono: true },
    ]
    const tols = pSpec?.tolerations ?? []
    const tolSummary =
      tols.length > 0
        ? tols
            .slice(0, 2)
            .map((t) => `${t.key || '*'}${t.value ? `=${t.value}` : ''}${t.effect ? `:${t.effect}` : ''}`)
            .join(', ') + (tols.length > 2 ? ` (+${tols.length - 2})` : '')
        : '无'

    const netItems = [
      { key: 'hostNetwork', label: '主机网络', value: pSpec?.hostNetwork ? '开启 (hostNetwork)' : '关闭', mono: true },
      { key: 'dnsPolicy', label: 'DNS 策略', value: pSpec?.dnsPolicy || 'ClusterFirst', mono: true },
      ...((pSpec?.hostAliases?.length ?? 0) > 0
        ? [{ key: 'hostAliases', label: '自定义 HostAliases', value: `${pSpec?.hostAliases?.length} 条记录`, mono: true }]
        : []),
    ]

    if (isPod) {
      const owner = resolvePodOwner(wl as unknown as PodStatusLike)
      return [
        ...base,
        {
          key: 'node',
          label: '所在节点',
          value: wl.spec?.nodeName ? (
            <Link to={`/nodes/${encodeURIComponent(wl.spec.nodeName)}`} className={INFO_LINK}>
              <Mono>{wl.spec.nodeName}</Mono>
            </Link>
          ) : (
            '未调度'
          ),
          mono: true,
        },
        { key: 'hostIP', label: '节点 IP (Host IP)', value: wl.status?.hostIP ?? '—', copyText: wl.status?.hostIP, mono: true },
        { key: 'podIP', label: 'Pod IP', value: wl.status?.podIP ?? '—', copyText: wl.status?.podIP, mono: true },
        { key: 'qos', label: 'QoS 等级', value: wl.status?.qosClass ?? '—', mono: true },
        {
          key: 'owner',
          label: '所属控制器',
          value: owner ? (
            owner.route ? (
              <Link to={owner.route} className={INFO_LINK}>
                <Mono>{owner.kind}/{owner.name}</Mono>
              </Link>
            ) : (
              `${owner.kind}/${owner.name}`
            )
          ) : (
            '独立 Pod (无控制器)'
          ),
          mono: true,
        },
        ...netItems,
        { key: 'sa', label: 'ServiceAccount', value: pSpec?.serviceAccountName ?? 'default', mono: true },
        { key: 'restartPolicy', label: '重启策略', value: pSpec?.restartPolicy ?? 'Always', mono: true },
        { key: 'tolerations', label: '污点容忍 (Tolerations)', value: tolSummary, mono: true },
      ]
    }

    if (kind === 'deployment') {
      const ru = wl.spec?.strategy?.rollingUpdate
      return [
        ...base,
        { key: 'strategy', label: '更新策略', value: wl.spec?.strategy?.type ?? 'RollingUpdate', mono: true },
        {
          key: 'rolling',
          label: '滚动更新参数',
          value: ru ? `maxSurge: ${ru.maxSurge ?? '25%'} · maxUnavailable: ${ru.maxUnavailable ?? '25%'}` : '默认',
          mono: true,
        },
        { key: 'minReady', label: '最短就绪秒数', value: `${wl.spec?.minReadySeconds ?? 0}s`, mono: true },
        { key: 'revLimit', label: '版本保留上限', value: String(wl.spec?.revisionHistoryLimit ?? 10), mono: true },
        { key: 'deadline', label: '进度超时秒数', value: `${wl.spec?.progressDeadlineSeconds ?? 600}s`, mono: true },
        ...netItems,
        { key: 'sa', label: 'ServiceAccount', value: pSpec?.serviceAccountName ?? 'default', mono: true },
        { key: 'tolerations', label: '污点容忍 (Tolerations)', value: tolSummary, mono: true },
      ]
    }

    if (kind === 'statefulset') {
      const part = wl.spec?.updateStrategy?.rollingUpdate?.partition
      const vctCount = wl.spec?.volumeClaimTemplates?.length ?? 0
      return [
        ...base,
        { key: 'serviceName', label: 'Headless 服务名', value: wl.spec?.serviceName || '—', mono: true },
        { key: 'podMgmt', label: 'Pod 管理策略', value: wl.spec?.podManagementPolicy ?? 'OrderedReady', mono: true },
        { key: 'strategy', label: '更新策略', value: wl.spec?.updateStrategy?.type ?? 'RollingUpdate', mono: true },
        { key: 'partition', label: '分段更新阈值 (Partition)', value: String(part ?? 0), mono: true },
        { key: 'vct', label: 'PVC 卷模板数', value: `${vctCount} 个模板`, mono: true },
        ...netItems,
        { key: 'sa', label: 'ServiceAccount', value: pSpec?.serviceAccountName ?? 'default', mono: true },
      ]
    }

    // daemonset
    const nsel = Object.entries(pSpec?.nodeSelector ?? {})
    return [
      ...base,
      { key: 'strategy', label: '更新策略', value: wl.spec?.updateStrategy?.type ?? 'RollingUpdate', mono: true },
      { key: 'minReady', label: '最短就绪秒数', value: `${wl.spec?.minReadySeconds ?? 0}s`, mono: true },
      {
        key: 'nodeSelector',
        label: '节点选择器 (nodeSelector)',
        value: nsel.length > 0 ? nsel.map(([k, v]) => `${k}=${v}`).join(', ') : '全部节点',
        mono: true,
      },
      ...netItems,
      { key: 'tolerations', label: '污点容忍 (Tolerations)', value: tolSummary, mono: true },
      { key: 'sa', label: 'ServiceAccount', value: pSpec?.serviceAccountName ?? 'default', mono: true },
    ]
  }, [wl, pSpec, isPod, kind])

  const labels = Object.entries(wl.metadata?.labels ?? {})
  const annotations = Object.entries(wl.metadata?.annotations ?? {})
  const conditions = wl.status?.conditions ?? []
  const defaultPodName = isPod ? name : wlPods[0]?.metadata?.name

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 22 }}>
      {/* ==================== 第 1 层：顶部 4 列实时态势带 ==================== */}
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))', gap: 12 }}>
        {/* 态势卡 1：副本/容器就绪度 */}
        <div className="cds-subcard" style={{ padding: '14px 16px' }}>
          <div className="flex items-center justify-between">
            <span style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)' }}>
              {isPod ? '容器就绪度' : kind === 'daemonset' ? '节点就绪覆盖' : '副本就绪态势'}
            </span>
            <span className="tabular-nums" style={{ fontSize: 12, fontWeight: 600, color: readyPct >= 100 ? 'var(--cds-success)' : 'var(--cds-warning)' }}>
              {readyPct}%
            </span>
          </div>
          <div style={{ marginTop: 6, marginBottom: 8 }}>
            <Mono style={{ fontSize: 22, fontWeight: 600 }}>{readyCount}/{desiredCount}</Mono>
          </div>
          <ProgressBar
            pct={readyPct}
            height={4}
            color={readyPct >= 100 ? 'var(--cds-success)' : readyCount === 0 && desiredCount > 0 ? 'var(--cds-error)' : 'var(--cds-warning)'}
          />
          <div className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 8 }}>
            {postureSubText}
          </div>
        </div>

        {/* 态势卡 2：运行状态分布 / 重启与崩溃诊断 */}
        <div className="cds-subcard" style={{ padding: '14px 16px' }}>
          <div className="flex items-center justify-between">
            <span style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)' }}>
              {isPod ? '重启与异常退出诊断' : 'Pod 状态分布'}
            </span>
            <Mono
              style={{
                fontSize: 11,
                fontWeight: 600,
                color: podStats.restarts > 0 ? 'var(--cds-error)' : 'var(--cds-text-tertiary)',
              }}
            >
              累计重启 {podStats.restarts}
            </Mono>
          </div>
          {isPod ? (
            <>
              <div style={{ marginTop: 6, marginBottom: 6 }}>
                <Mono
                  style={{
                    fontSize: 20,
                    fontWeight: 600,
                    color: latestCrash ? 'var(--cds-error)' : 'var(--cds-success)',
                  }}
                >
                  {latestCrash ? latestCrash.reason : '无崩溃记录'}
                </Mono>
              </div>
              <div className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                {latestCrash
                  ? `ExitCode ${latestCrash.exitCode} · 结束于 ${age(latestCrash.finishedAt)}前`
                  : `Phase ${wl.status?.phase ?? 'Unknown'} · 运行平稳`}
              </div>
            </>
          ) : (
            <>
              <div className="flex items-center gap-3.5" style={{ marginTop: 8, marginBottom: 6 }}>
                <div style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                  <Dot color="var(--cds-success)" />
                  <Mono style={{ fontSize: 16, fontWeight: 600 }}>{podStats.running}</Mono>
                  <span style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>正常</span>
                </div>
                <div style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                  <Dot color="var(--cds-warning)" />
                  <Mono style={{ fontSize: 16, fontWeight: 600 }}>{podStats.pending}</Mono>
                  <span style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>待就绪</span>
                </div>
                <div style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                  <Dot color="var(--cds-error)" />
                  <Mono style={{ fontSize: 16, fontWeight: 600 }}>{podStats.failed}</Mono>
                  <span style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>异常</span>
                </div>
              </div>
              <div className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                共匹配 {wlPods.length} 个关联 Pod
                {latestCrash && (
                  <span style={{ color: 'var(--cds-error)', marginLeft: 6 }}>
                    · 最近异常: {latestCrash.reason} (Exit {latestCrash.exitCode})
                  </span>
                )}
              </div>
            </>
          )}
        </div>

        {/* 态势卡 3：CPU 实时水位 */}
        <div className="cds-subcard" style={{ padding: '14px 16px' }}>
          <div className="flex items-center justify-between" style={{ marginBottom: 6 }}>
            <span style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)' }}>CPU 实时用量</span>
            <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
              {resourceTotals.reqCpu != null ? `Req ${fmtCpu(resourceTotals.reqCpu)}` : '未设 Req'}
              {resourceTotals.limCpu != null ? ` / Lim ${fmtCpu(resourceTotals.limCpu)}` : ''}
            </Mono>
          </div>
          <div style={{ marginTop: 6 }}>
            <ResourceMeter
              usage={resourceTotals.cpuUsage}
              request={resourceTotals.reqCpu}
              limit={resourceTotals.limCpu}
              fmt={fmtCpu}
              trackBg="var(--cds-surface-1)"
            />
          </div>
          <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 8 }}>
            {resourceTotals.cpuUsage != null ? '实时汇总自 metrics-server' : '当前无实时 CPU 指标'}
          </div>
        </div>

        {/* 态势卡 4：内存实时水位 */}
        <div className="cds-subcard" style={{ padding: '14px 16px' }}>
          <div className="flex items-center justify-between" style={{ marginBottom: 6 }}>
            <span style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)' }}>内存 WorkingSet</span>
            <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
              {resourceTotals.reqMem != null ? `Req ${fmtMemBytes(resourceTotals.reqMem)}` : '未设 Req'}
              {resourceTotals.limMem != null ? ` / Lim ${fmtMemBytes(resourceTotals.limMem)}` : ''}
            </Mono>
          </div>
          <div style={{ marginTop: 6 }}>
            <ResourceMeter
              usage={resourceTotals.memUsage}
              request={resourceTotals.reqMem}
              limit={resourceTotals.limMem}
              fmt={fmtMemBytes}
              trackBg="var(--cds-surface-1)"
            />
          </div>
          <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 8 }}>
            {resourceTotals.memUsage != null ? '实时汇总自 metrics-server' : '当前无实时内存指标'}
          </div>
        </div>
      </div>

      {/* ==================== 第 2 层：规格详情 + 服务暴露拓扑与标签双栏 ==================== */}
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(360px, 1fr))', gap: 18 }}>
        <div>
          <SectionTitle>规格与调度配置</SectionTitle>
          <CdsMetaGrid columns={2} size="sm" items={specItems} />
        </div>

        <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
          <div>
            <SectionTitle
              extra={
                <span style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                  Service {matchedServices.length} · Ingress {matchedIngresses.length}
                </span>
              }
            >
              服务暴露与路由拓扑 (Services & Ingresses)
            </SectionTitle>
            {matchedServices.length === 0 && matchedIngresses.length === 0 ? (
              <div className="cds-subcard" style={{ padding: '12px 14px', fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                未检测到 selector 匹配的 Service 或 Ingress 暴露规则
              </div>
            ) : (
              <div className="flex flex-col gap-2">
                {matchedServices.map((svc) => {
                  const sName = svc.metadata?.name ?? ''
                  const ports = (svc.spec?.ports ?? [])
                    .map((p) => `${p.port}${p.targetPort != null ? `→${p.targetPort}` : ''}${p.nodePort ? ` (NodePort:${p.nodePort})` : ''}/${p.protocol ?? 'TCP'}`)
                    .join(', ')
                  return (
                    <div key={sName} className="cds-subcard" style={{ padding: '10px 14px' }}>
                      <div className="flex items-center justify-between gap-2 flex-wrap">
                        <div className="flex items-center gap-2">
                          <Badge tone="interact">Service · {svc.spec?.type ?? 'ClusterIP'}</Badge>
                          <Link to="/services/services" className={INFO_LINK}>
                            <Mono style={{ fontSize: 13, fontWeight: 600 }}>{sName}</Mono>
                          </Link>
                        </div>
                        <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
                          {svc.spec?.clusterIP ?? '—'}
                        </Mono>
                      </div>
                      {ports && (
                        <Mono style={{ display: 'block', fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 4 }}>
                          端口映射：{ports}
                        </Mono>
                      )}
                    </div>
                  )
                })}
                {matchedIngresses.map((ing) => {
                  const iName = ing.metadata?.name ?? ''
                  const hasTls = (ing.spec?.tls?.length ?? 0) > 0
                  const rules = (ing.spec?.rules ?? []).flatMap((r) =>
                    (r.http?.paths ?? []).map(
                      (p) => `${r.host || '*'}${p.path || '/'} → ${p.backend?.service?.name ?? ''}:${p.backend?.service?.port?.number ?? p.backend?.service?.port?.name ?? ''}`,
                    ),
                  )
                  return (
                    <div key={iName} className="cds-subcard" style={{ padding: '10px 14px' }}>
                      <div className="flex items-center justify-between gap-2 flex-wrap">
                        <div className="flex items-center gap-2">
                          <Badge tone="neutral">Ingress</Badge>
                          <Link to="/services/ingresses" className={INFO_LINK}>
                            <Mono style={{ fontSize: 13, fontWeight: 600 }}>{iName}</Mono>
                          </Link>
                        </div>
                        {hasTls && <Badge tone="success">TLS</Badge>}
                      </div>
                      {rules.map((r, idx) => (
                        <Mono key={idx} style={{ display: 'block', fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 4, wordBreak: 'break-all' }}>
                          {r}
                        </Mono>
                      ))}
                    </div>
                  )
                })}
              </div>
            )}
          </div>

          {/* Labels & 可折叠 Annotations */}
          <div>
            <SectionTitle
              extra={
                annotations.length > 0 ? (
                  <CdsButton
                    variant="ghost"
                    size="sm"
                    aria-expanded={annotOpen}
                    icon={annotOpen ? <ChevronDown size="1em" /> : <ChevronRight size="1em" />}
                    onClick={() => setAnnotOpen((o) => !o)}
                    style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}
                  >
                    注解 Annotations ({annotations.length})
                  </CdsButton>
                ) : undefined
              }
            >
              标签 Labels ({labels.length})
            </SectionTitle>
            {labels.length === 0 ? (
              <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>无标签</span>
            ) : (
              <div className="flex gap-1.5 flex-wrap">
                {labels.map(([k, v]) => (
                  <Badge key={k} tone="info" style={{ fontFamily: MONO_FONT }}>
                    {k}={v}
                  </Badge>
                ))}
              </div>
            )}

            {annotations.length > 0 && (
              <div className="cds-grid-collapse" data-open={annotOpen ? 'true' : 'false'} style={{ marginTop: annotOpen ? 10 : 0 }}>
                <div className="cds-grid-collapse-inner">
                  <div className="flex flex-col gap-1.5">
                    {annotations.map(([k, v]) => (
                      <div key={k} className="cds-subcard cds-copy-area" style={{ padding: '8px 12px' }}>
                        <div className="flex items-center justify-between gap-2">
                          <Mono style={{ fontSize: 11, fontWeight: 600, color: 'var(--cds-text-secondary)', wordBreak: 'break-all' }}>
                            {k}
                          </Mono>
                          <CopyButton text={v} size="xxs" iconOnly revealOnHover />
                        </div>
                        <Mono
                          style={{
                            display: 'block',
                            fontSize: 11,
                            color: 'var(--cds-text-tertiary)',
                            marginTop: 2,
                            wordBreak: 'break-all',
                            maxHeight: 96,
                            overflowY: 'auto',
                          }}
                        >
                          {v}
                        </Mono>
                      </div>
                    ))}
                  </div>
                </div>
              </div>
            )}
          </div>
        </div>
      </div>

      {/* ==================== 第 3 层：Conditions 状态机矩阵 ==================== */}
      {conditions.length > 0 && (
        <div>
          <SectionTitle>状态机条件 (Conditions)</SectionTitle>
          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(280px, 1fr))', gap: 10 }}>
            {conditions.map((c, idx) => {
              const isHealthy =
                c.type === 'ReplicaFailure'
                  ? c.status === 'False'
                  : c.status === 'True'
              return (
                <div
                  key={c.type ?? idx}
                  className="cds-subcard"
                  style={{
                    padding: '11px 14px',
                    background: isHealthy ? 'var(--cds-surface-3)' : 'var(--cds-tint-warning)',
                  }}
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <Dot color={isHealthy ? 'var(--cds-success)' : 'var(--cds-warning)'} />
                      <Mono style={{ fontSize: 13, fontWeight: 600 }}>{c.type ?? '—'}</Mono>
                      <Badge size="sm" tone={isHealthy ? 'success' : 'warning'}>
                        {c.status ?? 'Unknown'}
                      </Badge>
                    </div>
                    <AgeCell ts={c.lastTransitionTime ?? c.lastUpdateTime} />
                  </div>
                  {(c.reason || c.message) && (
                    <div style={{ fontSize: 12, color: 'var(--cds-text-secondary)', marginTop: 6, wordBreak: 'break-word' }}>
                      {c.reason && <Mono style={{ fontWeight: 600, marginRight: 6 }}>{c.reason}</Mono>}
                      {c.message && <span style={{ color: 'var(--cds-text-tertiary)' }}>{c.message}</span>}
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        </div>
      )}

      {/* ==================== 第 4 层：全息容器诊断卡片组 ==================== */}
      <div>
        <SectionTitle
          extra={
            <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
              共 {containerDiags.length} 个容器（含{' '}
              {containerDiags.filter((c) => c.diag.isSidecar).length > 0
                ? `${containerDiags.filter((c) => c.diag.isSidecar).length} 个 Sidecar · `
                : ''}
              {containerDiags.filter((c) => c.diag.isInit && !c.diag.isSidecar).length} 个 Init 容器）
            </span>
          }
        >
          全息容器诊断 (Containers & InitContainers)
        </SectionTitle>
        <div className="flex flex-col gap-3">
          {containerDiags.map(({ diag: c, targetPodName }) => {
            const podForAction = targetPodName || defaultPodName
            return (
              <ContainerDiagCard
                key={`${c.isInit ? 'init' : 'app'}-${c.name}`}
                diag={c}
                namespace={namespace}
                canOpenLog={Boolean(podForAction)}
                canOpenExec={Boolean(podForAction) && (!c.isInit || Boolean(c.isSidecar)) && canExec}
                onOpenLog={(previous) => onOpenLog(podForAction, c.name, previous)}
                onOpenExec={() => onOpenExec(podForAction, c.name)}
              />
            )
          })}
        </div>
      </div>
    </div>
  )
}
