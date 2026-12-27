// 工作负载列表的行构造：六类资源 → 统一的 Row（来自原 Workloads.tsx 的 rows useMemo，无 antd）。
import type { CronJob, DaemonSet, Deployment, Job, Pod, PodMetric, StatefulSet } from '../../api/types'
import { AgeCell } from '../../components/list'
import { ResourceMeter } from '../../components/ResourceMeter'
import { fmtCpu, fmtMemBytes, pctOf, podResources } from '../../lib/metrics'
import { age } from '../../lib/format'
import { podReadyCounts, podStatus } from '../../lib/pod'
import { workloadStatus } from '../../lib/status'
import { firstImage } from './workloadsListModel'
import type { Row, TabKey } from './workloadsListModel'
import { jobDuration, jobStatus } from './podActionsModel'

type Items = { items?: unknown[] } | null | undefined
export interface WorkloadListData {
  deploys: Items
  sts: Items
  ds: Items
  pods: Items
  jobs: Items
  cronjobs: Items
}

export function buildWorkloadRows(
  tab: TabKey,
  { deploys, sts, ds, pods, jobs, cronjobs }: WorkloadListData,
  metricByKey: Map<string, PodMetric>,
): Row[] {
  if (tab === 'deployments') {
    return ((deploys?.items ?? []) as Deployment[]).map((d) => {
      const st = workloadStatus('deployment', d)
      const ok = st.color === 'success' || st.label === 'Scaled to 0'
      return {
        name: d.metadata?.name ?? '—',
        namespace: d.metadata?.namespace ?? '—',
        status: st.label,
        ok,
        ready: { ready: d.status?.readyReplicas ?? 0, total: d.spec?.replicas ?? 1 },
        cells: [
          { text: firstImage(d.spec), kind: 'image' as const },
          { text: age(d.metadata?.creationTimestamp), node: <AgeCell ts={d.metadata?.creationTimestamp} /> },
        ],
        raw: d,
      }
    })
  }
  if (tab === 'statefulsets') {
    return ((sts?.items ?? []) as StatefulSet[]).map((s) => {
      const st = workloadStatus('statefulset', s)
      const ok = st.color === 'success' || st.label === 'Scaled to 0'
      return {
        name: s.metadata?.name ?? '—',
        namespace: s.metadata?.namespace ?? '—',
        status: st.label,
        ok,
        ready: { ready: s.status?.readyReplicas ?? 0, total: s.spec?.replicas ?? 1 },
        cells: [
          { text: firstImage(s.spec), kind: 'image' as const },
          { text: age(s.metadata?.creationTimestamp), node: <AgeCell ts={s.metadata?.creationTimestamp} /> },
        ],
        raw: s,
      }
    })
  }
  if (tab === 'daemonsets') {
    return ((ds?.items ?? []) as DaemonSet[]).map((d) => {
      const st = workloadStatus('daemonset', d)
      const ok = st.color === 'success' || st.label === 'No Matching Nodes'
      return {
        name: d.metadata?.name ?? '—',
        namespace: d.metadata?.namespace ?? '—',
        status: st.label,
        ok,
        ready: { ready: d.status?.numberReady ?? 0, total: d.status?.desiredNumberScheduled ?? 0 },
        cells: [
          { text: firstImage(d.spec), kind: 'image' as const },
          { text: age(d.metadata?.creationTimestamp), node: <AgeCell ts={d.metadata?.creationTimestamp} /> },
        ],
        raw: d,
      }
    })
  }
  if (tab === 'jobs') {
    return ((jobs?.items ?? []) as Job[]).map((j) => {
      const st = jobStatus(j)
      return {
        name: j.metadata?.name ?? '—',
        namespace: j.metadata?.namespace ?? '—',
        status: st.label,
        ok: st.ok,
        cells: [
          { text: `${j.status?.succeeded ?? 0}/${j.spec?.completions ?? 1}` },
          { text: jobDuration(j), kind: 'muted' as const },
          { text: age(j.metadata?.creationTimestamp), node: <AgeCell ts={j.metadata?.creationTimestamp} /> },
        ],
        raw: j,
      }
    })
  }
  if (tab === 'cronjobs') {
    return ((cronjobs?.items ?? []) as CronJob[]).map((c) => {
      const suspended = c.spec?.suspend === true
      return {
        name: c.metadata?.name ?? '—',
        namespace: c.metadata?.namespace ?? '—',
        status: suspended ? '已暂停' : '活跃',
        ok: !suspended,
        cells: [
          { text: c.spec?.schedule ?? '—' },
          { text: c.status?.lastScheduleTime ? age(c.status.lastScheduleTime) : '从未', kind: 'muted' as const },
          { text: age(c.metadata?.creationTimestamp), node: <AgeCell ts={c.metadata?.creationTimestamp} /> },
        ],
        raw: c,
      }
    })
  }
  return ((pods?.items ?? []) as Pod[]).map((p) => {
    const readyCounts = podReadyCounts(p)
    const st = podStatus(p)
    const name = p.metadata?.name ?? '—'
    const ns = p.metadata?.namespace ?? '—'
    const m = metricByKey.get(`${ns}/${name}`)
    const res = podResources(p)
    const cpuP = m ? pctOf(m.cpuUsageMilli, res.reqCpu, res.limCpu) : undefined
    const memP = m ? pctOf(m.memUsageBytes, res.reqMem, res.limMem) : undefined
    return {
      name,
      namespace: ns,
      status: st.label,
      ok: st.ok,
      ready: readyCounts,
      cells: [
        {
          text: m ? `${fmtCpu(m.cpuUsageMilli)}${cpuP != null ? `（${cpuP}%）` : ''}` : '—',
          node: <ResourceMeter usage={m?.cpuUsageMilli} request={res.reqCpu} limit={res.limCpu} fmt={fmtCpu} />,
        },
        {
          text: m ? `${fmtMemBytes(m.memUsageBytes)}${memP != null ? `（${memP}%）` : ''}` : '—',
          node: <ResourceMeter usage={m?.memUsageBytes} request={res.reqMem} limit={res.limMem} fmt={fmtMemBytes} />,
        },
        { text: p.spec?.containers?.[0]?.image ?? '—', kind: 'image' as const },
        { text: age(p.metadata?.creationTimestamp), node: <AgeCell ts={p.metadata?.creationTimestamp} /> },
      ],
      raw: p,
    }
  })
}
