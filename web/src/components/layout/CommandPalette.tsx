// 全局 Cmd/Ctrl+K 命令与资源秒级跃迁中心 (CommandPalette) —— CDS 4.0
// 基于 cmdk@1.1.1 + Raycast 0ms 瞬开原则 + PlaceholdersAndVanishInput（含 data-cds-bare-input=""）
// + 底部 BorderBeam (size="line") AI 转接条；保留 WebKit 500ms IME 合成守卫与关闭焦点归还保护。
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { Command } from 'cmdk'
import { BorderBeam } from 'border-beam'
import { useReducedMotion } from 'motion/react'
import { ArrowRight, Boxes, Compass, Search, Settings, Sparkles, Zap } from 'lucide-react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useApp } from '../../context/AppContext'
import { useAuth } from '../../context/AuthContext'
import type { ScopeLevel } from '../../lib/rbac'
import { ACCENT_THEME_META } from '../../theme'
import { PlaceholdersAndVanishInput } from '../motion/PlaceholdersAndVanishInput'
import {
  getAllNodes,
  getConfigMaps,
  getCrds,
  getDaemonSets,
  getDeployments,
  getPods,
  getServices,
  getStatefulSets,
} from '../../api/k8s'
import type { CrdSummary } from '../../api/types'
import { isSfxEnabled, setSfxEnabled } from '../../lib/audio'
import { publishSyncEvent } from '../../lib/broadcast'

export interface CommandPaletteProps {
  open: boolean
  onClose: () => void
}

type PaletteGroup = '知微台动作' | '实时 K8s 资源' | '页面快速跳转' | '工作站偏好与命名空间'

const GROUP_META: Record<PaletteGroup, { icon: React.ReactNode; tone: string }> = {
  知微台动作: { icon: <Zap size="1em" />, tone: 'ai' },
  '实时 K8s 资源': { icon: <Boxes size="1em" />, tone: 'k8s' },
  页面快速跳转: { icon: <Compass size="1em" />, tone: 'nav' },
  工作站偏好与命名空间: { icon: <Settings size="1em" />, tone: 'pref' },
}

const PALETTE_PLACEHOLDERS = [
  '输入 Pod / Deployment / Service / Node 名称秒级直达…',
  '尝试搜索 nginx-gateway、alerts、traces 或 logs…',
  '输入 theme / accent / density 快速切换工作站外观…',
  '输入问题并点击下方知微台转接条发起 AI 根因诊断…',
]

interface PaletteCommandItem {
  id: string
  group: PaletteGroup
  title: string
  subtitle?: string
  keywords?: string
  badge?: string
  onExecute: () => void
}

interface RouteCatalogEntry {
  to: string
  title: string
  module: string
  keywords: string
  perms?: string[]
  scopeLevel?: ScopeLevel
}

const ROUTE_CATALOG: RouteCatalogEntry[] = [
  { to: '/overview', title: '总览仪表盘', module: '概览', keywords: 'overview dashboard zonglan gailan' },
  { to: '/nodes', title: '节点 (Nodes)', module: '资源管理', keywords: 'node jiedian server host', perms: ['cluster.node.read'], scopeLevel: 'cluster' },
  { to: '/workloads/pods', title: 'Pods 容器组', module: '资源管理', keywords: 'pod rongqi workload', perms: ['pod.read'], scopeLevel: 'namespace' },
  { to: '/workloads/deployments', title: 'Deployments 无状态部署', module: '资源管理', keywords: 'deployment dep bushu', perms: ['workload.read'], scopeLevel: 'namespace' },
  { to: '/workloads/statefulsets', title: 'StatefulSets 有状态副本集', module: '资源管理', keywords: 'statefulset sts', perms: ['workload.read'], scopeLevel: 'namespace' },
  { to: '/workloads/daemonsets', title: 'DaemonSets 守护进程集', module: '资源管理', keywords: 'daemonset ds', perms: ['workload.read'], scopeLevel: 'namespace' },
  { to: '/workloads/jobs', title: 'Jobs 任务', module: '资源管理', keywords: 'job batch renwu', perms: ['workload.read'], scopeLevel: 'namespace' },
  { to: '/workloads/cronjobs', title: 'CronJobs 定时任务', module: '资源管理', keywords: 'cronjob cj dingshi', perms: ['workload.read'], scopeLevel: 'namespace' },
  { to: '/services/services', title: 'Services 服务发现', module: '资源管理', keywords: 'service svc fuwu network', perms: ['service.read'], scopeLevel: 'namespace' },
  { to: '/services/ingresses', title: 'Ingresses 路由入口', module: '资源管理', keywords: 'ingress ing route luyou', perms: ['service.read'], scopeLevel: 'namespace' },
  { to: '/storage/persistentvolumes', title: 'PersistentVolumes (PV)', module: '资源管理', keywords: 'pv storage cunchu', perms: ['cluster.storage.read'], scopeLevel: 'cluster' },
  { to: '/storage/persistentvolumeclaims', title: 'PersistentVolumeClaims (PVC)', module: '资源管理', keywords: 'pvc storage claim', perms: ['pvc.read'], scopeLevel: 'namespace' },
  { to: '/storage/storageclasses', title: 'StorageClasses 存储类', module: '资源管理', keywords: 'sc storageclass', perms: ['cluster.storage.read'], scopeLevel: 'cluster' },
  { to: '/config/configmaps', title: 'ConfigMaps 配置项', module: '资源管理', keywords: 'cm configmap peizhi', perms: ['configmap.read'], scopeLevel: 'namespace' },
  { to: '/config/secrets', title: 'Secrets 保密字典', module: '资源管理', keywords: 'secret miyao key', perms: ['secret.read', 'secret.value.read'], scopeLevel: 'namespace' },
  { to: '/helm', title: 'Helm 应用发布', module: '资源管理', keywords: 'helm chart release', perms: ['helm.read'], scopeLevel: 'namespace' },
  { to: '/market', title: '应用市场 (App Market)', module: '资源管理', keywords: 'market app store chart image bundle 离线 应用市场 商店', perms: ['market.read', 'helm.read'] },
  { to: '/crds', title: '自定义资源 (CRDs)', module: '资源管理', keywords: 'crd custom resource operator vmrule cilium istio cert-manager 自定义资源 扩展', perms: ['cluster.crd.read'], scopeLevel: 'cluster' },
  { to: '/apm/applications', title: '应用全景 (原生 APM)', module: '可观测性', keywords: 'apm coroot applications service slo ebpf 应用 全景 巡检 微服务', perms: ['monitor.observability.read', 'workload.read'] },
  { to: '/apm/service-map', title: '服务地图 (Service Map)', module: '可观测性', keywords: 'apm coroot service map topology graph 服务地图 拓扑 调用关系 依赖', perms: ['monitor.observability.read', 'workload.read'] },
  { to: '/apm/traces', title: '分布式链路查询 (Traces)', module: '可观测性', keywords: 'apm coroot trace spanjaeger opentelemetry waterfall flamegraph 链路 追踪 瀑布图 火焰图 慢SQL', perms: ['monitor.observability.read', 'workload.read'] },
  { to: '/grafana', title: '监控大盘 (Grafana)', module: '可观测性', keywords: 'grafana dashboard 监控 大盘 看板 prometheus vmks metrics', perms: ['monitor.observability.read'], scopeLevel: 'cluster' },
  { to: '/grafana?view=catalog', title: '浏览全部 Grafana 看板目录', module: '可观测性', keywords: 'grafana catalog directory 目录 看板列表 全部大盘', perms: ['monitor.observability.read'], scopeLevel: 'cluster' },
  { to: '/nginx-analytics', title: 'Nginx 流量分析 (ClickHouse)', module: '可观测性', keywords: 'nginx analytics clickhouse nginxlogs 流量 日志 网关 upstream qps uri 访客', perms: ['monitor.sla.read'], scopeLevel: 'cluster' },
  { to: '/alerts', title: '告警中心 (Alerts)', module: '可观测性', keywords: 'alert gaojing silence', perms: ['alert.read'], scopeLevel: 'cluster' },
  { to: '/events', title: 'K8s 事件流 (Events)', module: '可观测性', keywords: 'event shijian warning', perms: ['event.read'], scopeLevel: 'namespace' },
  { to: '/logs', title: '日志查询 (Loki / VictoriaLogs)', module: '可观测性', keywords: 'log rizhi loki vlog', perms: ['log.read'], scopeLevel: 'namespace' },
  { to: '/sla', title: 'SLA / SLO 接口可用性', module: '可观测性', keywords: 'sla slo nginx latency', perms: ['monitor.sla.read'], scopeLevel: 'cluster' },
  { to: '/nginx-gateway', title: 'Nginx 网关与证书管理', module: '运维操作', keywords: 'nginx gateway proxy site location upstream ssl tls cert certificate 网关 代理 路由 证书', perms: ['helm.read'], scopeLevel: 'namespace' },
  { to: '/diagnosis', title: '内存诊断与 OOM Dump', module: '运维操作', keywords: 'oom dump arthas jmap diagnosis zhenduan', perms: ['oom.read'], scopeLevel: 'namespace' },
  { to: '/backup', title: 'Velero 备份与恢复', module: '运维操作', keywords: 'backup velero restore beifen', perms: ['velero.read'], scopeLevel: 'namespace' },
  { to: '/ai-assistant', title: '知微工作台', module: '知微台', keywords: 'ai assistant claude chat agent zhiwei 知微台 知微工作台', perms: ['agent.chat'] },
  { to: '/ai-settings', title: '知微治理', module: '系统', keywords: 'ai settings provider skill mcp zhiwei 知微治理', perms: ['agent.settings.manage', 'agent.skill.manage'], scopeLevel: 'platform' },
  { to: '/audit-log', title: '平台审计日志', module: '系统', keywords: 'audit shenji log', perms: ['platform.audit.read'], scopeLevel: 'platform' },
  { to: '/settings', title: '平台通知与全局设置', module: '系统', keywords: 'settings webhook dingtalk', perms: ['platform.notifier.read', 'monitor.observability.write'] },
  { to: '/users', title: '用户管理与授权绑定', module: '系统', keywords: 'iam user rbac yonghu quanxian', perms: ['iam.read'], scopeLevel: 'platform' },
  { to: '/roles', title: '角色与权限矩阵', module: '系统', keywords: 'iam role permission matrix juese juzhen', perms: ['iam.read'], scopeLevel: 'platform' },
  { to: '/profile', title: '个人安全中心', module: '系统', keywords: 'profile password token session pat geren mima' },
]

let openPaletteListeners: Array<() => void> = []

// eslint-disable-next-line react-refresh/only-export-components
export function openCommandPalette(): void {
  for (const fn of openPaletteListeners) fn()
}

export function CommandPalette({ open, onClose }: CommandPaletteProps): React.JSX.Element {
  const navigate = useNavigate()
  const location = useLocation()
  const auth = useAuth()
  const reduced = Boolean(useReducedMotion())
  const {
    cluster,
    namespace,
    namespaceOptions,
    setNamespace,
    resolvedTheme,
    toggleTheme,
    accentTheme,
    toggleAccentTheme,
    density,
    setDensity,
  } = useApp()

  const [query, setQuery] = useState('')
  const [selectedValue, setSelectedValue] = useState('')
  const [k8sItems, setK8sItems] = useState<PaletteCommandItem[]>([])
  const [searchingK8s, setSearchingK8s] = useState(false)
  const inputRef = useRef<HTMLInputElement | null>(null)
  const listRef = useRef<HTMLDivElement | null>(null)
  const lastCompositionEndRef = useRef(-Infinity)

  const [prevOpen, setPrevOpen] = useState(open)
  if (prevOpen !== open) {
    setPrevOpen(open)
    if (open) {
      setQuery('')
      setSelectedValue('')
      setK8sItems([])
      setSearchingK8s(false)
    }
  }

  // 节点与 CRD 目录均作面板内短缓存：每次打开面板只拉一次，按键检索复用同一份在客户端过滤
  const nodesCacheRef = useRef<{ cluster: string; req: ReturnType<typeof getAllNodes> } | null>(null)
  const crdsCacheRef = useRef<{ cluster: string; req: Promise<CrdSummary[]> } | null>(null)

  useEffect(() => {
    if (!open) return
    nodesCacheRef.current = null
    crdsCacheRef.current = null
    // 记下打开前的焦点，关闭（Esc / 点遮罩 / 执行命令）后还回去；原元素已被卸载（如跳转后）则放弃
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null
    const inputEl = inputRef.current
    const dialogEl = inputEl?.closest('[role="dialog"]') ?? null
    inputEl?.focus({ preventScroll: true })
    const focusTimer = window.setTimeout(() => {
      if (document.activeElement !== inputEl) {
        inputEl?.focus({ preventScroll: true })
      }
    }, 10)
    return () => {
      window.clearTimeout(focusTimer)
      // 只在焦点还在面板里（或已掉到 body）时才还给打开前的元素：命令执行后若已把焦点交给别处，不能再抢回来
      const active = document.activeElement
      const resolvedDialog = dialogEl ?? inputEl?.closest('[role="dialog"]') ?? null
      const focusStillHere =
        !active || active === document.body || Boolean(resolvedDialog?.contains(active))
      if (opener?.isConnected && focusStillHere) opener.focus({ preventScroll: true })
    }
  }, [open])

  // 防抖 180ms 并发检索当前命名空间（或全集群）下的 K8s 资源
  useEffect(() => {
    if (!open) return
    const q = query.trim().toLowerCase()
    if (q.length < 1) {
      // eslint-disable-next-line react-hooks/set-state-in-effect
      setK8sItems([])
      setSearchingK8s(false)
      return
    }

    let alive = true
    setSearchingK8s(true)
    const timer = window.setTimeout(async () => {
      const ctx = { cluster, namespace }
      const canWorkload = auth.canAccess('workload.read', { cluster, namespace, scopeLevel: 'namespace' })
      const canPod = auth.canAccess('pod.read', { cluster, namespace, scopeLevel: 'namespace' })
      const canSvc = auth.canAccess('service.read', { cluster, namespace, scopeLevel: 'namespace' })
      const canNode = auth.canAccess('cluster.node.read', { cluster, scopeLevel: 'cluster' })
      const canCm = auth.canAccess('configmap.read', { cluster, namespace, scopeLevel: 'namespace' })
      const canCrd = auth.canAccess('cluster.crd.read', { cluster, scopeLevel: 'cluster' })
      if (canNode && (!nodesCacheRef.current || nodesCacheRef.current.cluster !== cluster)) {
        nodesCacheRef.current = { cluster, req: getAllNodes(cluster) }
      }
      if (canCrd && (!crdsCacheRef.current || crdsCacheRef.current.cluster !== cluster)) {
        crdsCacheRef.current = { cluster, req: getCrds(cluster, '') }
      }
      const nodesReq = canNode ? nodesCacheRef.current?.req : undefined
      const crdsReq = canCrd ? crdsCacheRef.current?.req : undefined
      try {
        const [deps, stss, dss, pods, svcs, nodes, cms, crds] = await Promise.all([
          canWorkload ? getDeployments(ctx, q, 1, 5).catch(() => ({ items: [] })) : Promise.resolve({ items: [] }),
          canWorkload ? getStatefulSets(ctx, q, 1, 4).catch(() => ({ items: [] })) : Promise.resolve({ items: [] }),
          canWorkload ? getDaemonSets(ctx, q, 1, 4).catch(() => ({ items: [] })) : Promise.resolve({ items: [] }),
          canPod ? getPods(ctx, q, 1, 6).catch(() => ({ items: [] })) : Promise.resolve({ items: [] }),
          canSvc ? getServices(ctx, q, 1, 5).catch(() => ({ items: [] })) : Promise.resolve({ items: [] }),
          nodesReq ? nodesReq.catch(() => ({ items: [] })) : Promise.resolve({ items: [] }),
          canCm ? getConfigMaps(ctx, q, 1, 4).catch(() => ({ items: [] })) : Promise.resolve({ items: [] }),
          crdsReq ? crdsReq.catch(() => [] as CrdSummary[]) : Promise.resolve([] as CrdSummary[]),
        ])
        if (!alive) return

        const found: PaletteCommandItem[] = []
        for (const d of deps.items ?? []) {
          const name = d.metadata?.name ?? ''
          const ns = d.metadata?.namespace ?? 'default'
          if (!name) continue
          found.push({
            id: `dep:${ns}/${name}`,
            group: '实时 K8s 资源',
            title: name,
            subtitle: `Deployment · ${ns}`,
            badge: `${d.status?.readyReplicas ?? 0}/${d.spec?.replicas ?? 0}`,
            onExecute: () => {
              navigate(`/workloads/deployment/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`)
              onClose()
            },
          })
        }
        for (const s of stss.items ?? []) {
          const name = s.metadata?.name ?? ''
          const ns = s.metadata?.namespace ?? 'default'
          if (!name) continue
          found.push({
            id: `sts:${ns}/${name}`,
            group: '实时 K8s 资源',
            title: name,
            subtitle: `StatefulSet · ${ns}`,
            onExecute: () => {
              navigate(`/workloads/statefulset/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`)
              onClose()
            },
          })
        }
        for (const ds of dss.items ?? []) {
          const name = ds.metadata?.name ?? ''
          const ns = ds.metadata?.namespace ?? 'default'
          if (!name) continue
          found.push({
            id: `ds:${ns}/${name}`,
            group: '实时 K8s 资源',
            title: name,
            subtitle: `DaemonSet · ${ns}`,
            onExecute: () => {
              navigate(`/workloads/daemonset/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`)
              onClose()
            },
          })
        }
        for (const p of pods.items ?? []) {
          const name = p.metadata?.name ?? ''
          const ns = p.metadata?.namespace ?? 'default'
          if (!name) continue
          found.push({
            id: `pod:${ns}/${name}`,
            group: '实时 K8s 资源',
            title: name,
            subtitle: `Pod · ${ns}`,
            badge: p.status?.phase,
            onExecute: () => {
              navigate(`/workloads/pod/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`)
              onClose()
            },
          })
        }
        for (const svc of svcs.items ?? []) {
          const name = svc.metadata?.name ?? ''
          const ns = svc.metadata?.namespace ?? 'default'
          if (!name) continue
          found.push({
            id: `svc:${ns}/${name}`,
            group: '实时 K8s 资源',
            title: name,
            subtitle: `Service · ${ns}`,
            badge: svc.spec?.clusterIP,
            onExecute: () => {
              setNamespace(ns)
              navigate(`/services/services?q=${encodeURIComponent(name)}`)
              onClose()
            },
          })
        }
        for (const n of (nodes.items ?? [])
          .filter((nd) => {
            const nName = (nd.metadata?.name ?? '').toLowerCase()
            const nIp = (
              nd.status?.addresses?.find((a) => a.type === 'InternalIP')?.address ?? ''
            ).toLowerCase()
            return nName.includes(q) || nIp.includes(q)
          })
          .slice(0, 4)) {
          const nName = n.metadata?.name ?? ''
          if (!nName) continue
          const nIp = n.status?.addresses?.find((a) => a.type === 'InternalIP')?.address ?? ''
          const isReady =
            (n.status?.conditions ?? []).find((c) => c.type === 'Ready')?.status === 'True'
          found.push({
            id: `node:${nName}`,
            group: '实时 K8s 资源',
            title: nName,
            subtitle: `Node · ${nIp}`,
            badge: isReady ? 'Ready' : 'NotReady',
            onExecute: () => {
              navigate(`/nodes/${encodeURIComponent(nName)}`)
              onClose()
            },
          })
        }
        for (const cm of cms.items ?? []) {
          const name = cm.metadata?.name ?? ''
          const ns = cm.metadata?.namespace ?? 'default'
          if (!name) continue
          found.push({
            id: `cm:${ns}/${name}`,
            group: '实时 K8s 资源',
            title: name,
            subtitle: `ConfigMap · ${ns}`,
            onExecute: () => {
              navigate(`/config/configmap/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`)
              onClose()
            },
          })
        }
        for (const c of (crds ?? [])
          .filter((item) => {
            const hay = `${item.kind} ${item.name} ${item.plural} ${item.group} ${item.brand_key} ${(item.short_names ?? []).join(' ')}`.toLowerCase()
            return hay.includes(q)
          })
          .slice(0, 6)) {
          found.push({
            id: `crd:${c.name}`,
            group: '实时 K8s 资源',
            title: c.kind,
            subtitle: `CRD · ${c.group}`,
            badge: c.instance_count > 0 ? `${c.instance_count} 实例` : c.scope,
            onExecute: () => {
              navigate(`/crds/${encodeURIComponent(c.name)}`)
              onClose()
            },
          })
        }
        setK8sItems(found.slice(0, 14))
      } finally {
        if (alive) setSearchingK8s(false)
      }
    }, 180)

    return () => {
      alive = false
      window.clearTimeout(timer)
    }
  }, [open, query, cluster, namespace, navigate, onClose, setNamespace, auth])

  const canAiChat = auth.canAccess('agent.chat', { cluster })

  const allItems: PaletteCommandItem[] = useMemo(() => {
    const q = query.trim().toLowerCase()
    const sfxOn = isSfxEnabled()

    const aiActions: PaletteCommandItem[] = canAiChat
      ? [
          {
            id: 'ai-diagnose-context',
            group: '知微台动作',
            title: '携当前页面上下文唤起知微台诊断',
            subtitle: `传入路径 ${location.pathname} 与命名空间 ${namespace || '全部'}`,
            keywords: 'ai diagnose zhenduan context claude zhiwei 知微台',
            badge: '知微台',
            onExecute: () => {
              const prompt = `请针对当前视图 (${location.pathname}，命名空间：${namespace || '全部命名空间'}) 进行 K8s 异常排查与健康分析。`
              navigate(`/ai-assistant?new=1&prompt=${encodeURIComponent(prompt)}`)
              onClose()
            },
          },
          {
            id: 'ai-new-session',
            group: '知微台动作',
            title: '新建知微工作台对话',
            subtitle: '进入全宽双栏知微运维工作台',
            keywords: 'ai new chat session duihua zhiwei 知微工作台',
            badge: '⌘N',
            onExecute: () => {
              navigate('/ai-assistant?new=1')
              onClose()
            },
          },
        ]
      : []

    const routeItems: PaletteCommandItem[] = ROUTE_CATALOG.filter(
      (r) => !r.perms || r.perms.length === 0 || auth.canAccess(r.perms, { cluster, namespace, scopeLevel: r.scopeLevel }),
    ).map((r) => ({
      id: `route:${r.to}`,
      group: '页面快速跳转' as const,
      title: r.title,
      subtitle: `${r.module} · ${r.to}`,
      keywords: `${r.title} ${r.module} ${r.to} ${r.keywords}`.toLowerCase(),
      onExecute: () => {
        navigate(r.to)
        onClose()
      },
    }))

    const prefItems: PaletteCommandItem[] = [
      {
        id: 'pref-theme-toggle',
        group: '工作站偏好与命名空间',
        title: `切换主题模式（当前：${resolvedTheme === 'dark' ? '深色' : '浅色'}）`,
        subtitle: '在深色 Obsidian-Slate 与浅色 Alabaster-Paper 之间实时切换并跨窗口同步',
        keywords: 'theme dark light zhuti shense qianse',
        onExecute: () => {
          toggleTheme()
          onClose()
        },
      },
      {
        id: 'pref-accent-toggle',
        group: '工作站偏好与命名空间',
        title: `切换主题色调（当前：${ACCENT_THEME_META[accentTheme].label}）`,
        subtitle: '在精密青（Teal）、赤陶橙（Terracotta）与墨韵黑（Ink）交互主色间循环切换并跨窗口同步',
        keywords: 'accent color theme teal terracotta ink zhutise qing cheng hei jingmiqing chitaocheng moyunhei',
        onExecute: () => {
          toggleAccentTheme()
          onClose()
        },
      },
      {
        id: 'pref-density-toggle',
        group: '工作站偏好与命名空间',
        title: `切换界面密度（当前：${density === 'comfortable' ? '舒适' : '紧凑'}）`,
        subtitle: '切换舒适 / 紧凑双密度间距与圆角标尺',
        keywords: 'density comfortable compact midu jincou shushi',
        onExecute: () => {
          const next = density === 'comfortable' ? 'compact' : 'comfortable'
          setDensity(next)
          onClose()
        },
      },
      {
        id: 'pref-sfx-toggle',
        group: '工作站偏好与命名空间',
        title: `${sfxOn ? '静音' : '开启'} Web Audio 30% 舒缓交互声效`,
        subtitle: `当前状态：${sfxOn ? '已开启' : '已静音'}`,
        keywords: 'audio sound sfx mute shengxiao jingyin',
        onExecute: () => {
          const next = !sfxOn
          setSfxEnabled(next)
          publishSyncEvent({ type: 'sfx_changed', enabled: next })
          onClose()
        },
      },
      ...namespaceOptions.slice(0, 10).map((ns) => ({
        id: `ns:${ns.v || '__all__'}`,
        group: '工作站偏好与命名空间' as const,
        title: `切换命名空间：${ns.label}`,
        subtitle: namespace === ns.v ? '当前生效命名空间' : '点击切换当前标签页的命名空间',
        keywords: `namespace ns mingmingkongjian ${ns.v} ${ns.label}`.toLowerCase(),
        badge: namespace === ns.v ? '当前' : undefined,
        onExecute: () => {
          setNamespace(ns.v)
          onClose()
        },
      })),
    ]

    const filterFn = (it: PaletteCommandItem) => {
      if (!q) return true
      const hay = `${it.title} ${it.subtitle ?? ''} ${it.keywords ?? ''}`.toLowerCase()
      return hay.includes(q)
    }

    return [
      ...aiActions.filter(filterFn),
      ...k8sItems,
      ...routeItems.filter(filterFn),
      ...prefItems.filter(filterFn),
    ]
  }, [
    query,
    location.pathname,
    cluster,
    namespace,
    auth,
    canAiChat,
    navigate,
    onClose,
    resolvedTheme,
    toggleTheme,
    accentTheme,
    toggleAccentTheme,
    density,
    setDensity,
    namespaceOptions,
    setNamespace,
    k8sItems,
  ])

  const activeItemIndex = useMemo(() => {
    if (allItems.length === 0) return -1
    const idx = allItems.findIndex((it) => it.id.toLowerCase() === selectedValue.toLowerCase())
    return idx >= 0 ? idx : 0
  }, [allItems, selectedValue])

  const resolvedCmdValue = activeItemIndex >= 0 ? allItems[activeItemIndex].id : ''

  useEffect(() => {
    if (!open || !resolvedCmdValue) return
    const el = listRef.current?.querySelector('[data-selected="true"]')
    el?.scrollIntoView?.({ block: 'nearest' })
  }, [open, resolvedCmdValue])

  const handleAiHandoff = useCallback(() => {
    const trimmed = query.trim()
    const prompt = trimmed
      ? `请帮我分析或排查：${trimmed}（当前视图 ${location.pathname}，命名空间：${namespace || '全部命名空间'}）`
      : `请针对当前视图 (${location.pathname}，命名空间：${namespace || '全部命名空间'}) 进行 K8s 异常排查与健康分析。`
    navigate(`/ai-assistant?new=1&prompt=${encodeURIComponent(prompt)}`)
    onClose()
  }, [query, location.pathname, namespace, navigate, onClose])

  const handleInputKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLInputElement>) => {
      // WebKit 500ms IME 合成守卫
      if (
        e.nativeEvent.isComposing ||
        e.keyCode === 229 ||
        performance.now() - lastCompositionEndRef.current < 500
      ) {
        // cmdk 在父节点上也处理 Enter，保留输入法默认行为并阻止冒泡。
        e.stopPropagation()
        return
      }
      if (e.key === 'ArrowDown') {
        e.preventDefault()
        if (allItems.length > 0) {
          const nextIdx = (activeItemIndex + 1) % allItems.length
          setSelectedValue(allItems[nextIdx].id)
        }
        return
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault()
        if (allItems.length > 0) {
          const nextIdx = (activeItemIndex - 1 + allItems.length) % allItems.length
          setSelectedValue(allItems[nextIdx].id)
        }
        return
      }
      if (e.key === 'Home') {
        e.preventDefault()
        if (allItems.length > 0) setSelectedValue(allItems[0].id)
        return
      }
      if (e.key === 'End') {
        e.preventDefault()
        if (allItems.length > 0) setSelectedValue(allItems[allItems.length - 1].id)
        return
      }
      if (e.key === 'Enter') {
        if ((e.metaKey || e.ctrlKey) && canAiChat) {
          e.preventDefault()
          handleAiHandoff()
          return
        }
        if (activeItemIndex >= 0 && allItems[activeItemIndex]) {
          e.preventDefault()
          allItems[activeItemIndex].onExecute()
        }
      }
    },
    [allItems, activeItemIndex, canAiChat, handleAiHandoff],
  )

  if (typeof document === 'undefined' || !open) return <></>

  const handoff = (
    <button
      type="button"
      onClick={handleAiHandoff}
      className="cds-palette-ai-handoff-btn"
    >
      <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
        <Sparkles size={13} style={{ color: 'var(--cds-clay)', flexShrink: 0 }} aria-hidden="true" />
        <span className="truncate">
          {query.trim()
            ? `交给知微台诊断：「${query.trim()}」`
            : `携当前视图 (${location.pathname}) 唤起知微台`}
        </span>
      </span>
      <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
        <kbd className="cds-palette-kbd">⌘↵</kbd>
        <ArrowRight size={12} style={{ color: 'var(--cds-text-tertiary)' }} aria-hidden="true" />
      </span>
    </button>
  )

  const groupsOrder: Array<PaletteCommandItem['group']> = [
    '知微台动作',
    '实时 K8s 资源',
    '页面快速跳转',
    '工作站偏好与命名空间',
  ]

  return createPortal(
    <div
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
      className="cds-palette-backdrop"
      style={{
        position: 'fixed',
        inset: 0,
        zIndex: 1200,
        display: 'flex',
        alignItems: 'flex-start',
        justifyContent: 'center',
        paddingTop: '11vh',
      }}
    >
      <div
        role="dialog"
        aria-modal="true"
        aria-label="全局命令与资源跳转中心"
        data-cds="Dialog"
        className="cds-palette-glass"
        onKeyDown={(e) => {
          if (e.key === 'Escape' && !e.nativeEvent.isComposing) {
            e.preventDefault()
            onClose()
          }
          if (e.key === 'Tab') {
            e.preventDefault()
            const button = e.currentTarget.querySelector<HTMLButtonElement>('.cds-palette-ai-handoff-btn')
            const next = e.target === inputRef.current && button ? button : inputRef.current
            next?.focus()
          }
        }}
        style={{
          width: 'min(640px, 92vw)',
          maxHeight: '72vh',
          display: 'flex',
          flexDirection: 'column',
          borderRadius: 18,
          overflow: 'hidden',
        }}
      >
        <Command
          label="全局命令与资源跳转中心"
          shouldFilter={false}
          loop
          value={resolvedCmdValue}
          onValueChange={setSelectedValue}
          style={{ display: 'flex', flexDirection: 'column', minHeight: 0, flex: 1 }}
        >
          {/* 顶部无框搜索输入区：Aceternity PlaceholdersAndVanishInput (data-cds-bare-input="") */}
          <div className="cds-palette-head">
            <span className="cds-palette-head-icon" aria-hidden="true">
              <Search size="1em" />
            </span>
            <PlaceholdersAndVanishInput
              inputRef={inputRef}
              value={query}
              onChange={(next) => {
                setQuery(next)
                setSelectedValue('')
              }}
              onCompositionEnd={() => {
                lastCompositionEndRef.current = performance.now()
              }}
              onKeyDown={handleInputKeyDown}
              placeholders={PALETTE_PLACEHOLDERS}
              ariaLabel="搜索命令或 K8s 资源"
              role="combobox"
              ariaExpanded
            />
            {searchingK8s && (
              <span className="cds-palette-searching" role="status">
                <span className="cds-palette-spinner" aria-hidden="true" />
                检索集群中
              </span>
            )}
            <kbd className="cds-palette-kbd">ESC</kbd>
          </div>

          {/* 列表区（cmdk 驱动） */}
          <Command.List
            ref={listRef}
            className="cds-scroll-mask-y"
            style={{
              flex: 1,
              overflowY: 'auto',
              padding: '8px 10px 12px',
            }}
          >
            {allItems.length === 0 ? (
              <Command.Empty
                style={{
                  padding: '32px 16px',
                  textAlign: 'center',
                  color: 'var(--cds-text-tertiary)',
                  fontSize: 13,
                }}
              >
                未找到匹配的命令或 K8s 资源
              </Command.Empty>
            ) : (
              groupsOrder.map((gName) => {
                const groupItems = allItems.filter((it) => it.group === gName)
                if (groupItems.length === 0) return null
                return (
                  <Command.Group
                    key={gName}
                    heading={
                      <div className="cds-palette-group" data-tone={GROUP_META[gName].tone}>
                        <span className="cds-palette-group-icon" aria-hidden="true">
                          {GROUP_META[gName].icon}
                        </span>
                        <span>{gName}</span>
                        <span className="cds-palette-group-count">{groupItems.length}</span>
                      </div>
                    }
                    style={{ marginBottom: 10 }}
                  >
                    {groupItems.map((item) => {
                      const isSelected = item.id === resolvedCmdValue
                      return (
                        <Command.Item
                          key={item.id}
                          value={item.id}
                          onSelect={() => item.onExecute()}
                          onMouseEnter={() => setSelectedValue(item.id)}
                          data-selected={isSelected ? 'true' : undefined}
                          className="cds-palette-item"
                        >
                          <div style={{ minWidth: 0, flex: 1 }}>
                            <div
                              className="line-clamp-1"
                              style={{
                                fontSize: 13,
                                fontWeight: isSelected ? 580 : 450,
                                color: isSelected
                                  ? 'var(--cds-text-primary)'
                                  : 'var(--cds-text-secondary)',
                              }}
                            >
                              {item.title}
                            </div>
                            {item.subtitle && (
                              <div
                                className="line-clamp-1"
                                style={{
                                  fontSize: 12,
                                  color: 'var(--cds-text-tertiary)',
                                  marginTop: 1,
                                }}
                              >
                                {item.subtitle}
                              </div>
                            )}
                          </div>
                          {item.badge && (
                            <span
                              className="tabular-nums"
                              style={{
                                fontSize: 11,
                                padding: '2px 7px',
                                borderRadius: 6,
                                background: isSelected
                                  ? 'var(--cds-surface-2)'
                                  : 'var(--cds-surface-3)',
                                color: isSelected
                                  ? 'var(--cds-interact-text)'
                                  : 'var(--cds-text-tertiary)',
                                fontFamily: 'var(--font-anthropic-mono)',
                                flexShrink: 0,
                              }}
                            >
                              {item.badge}
                            </span>
                          )}
                        </Command.Item>
                      )
                    })}
                  </Command.Group>
                )
              })
            )}
          </Command.List>

        </Command>

        {/* 底部 AI 转接条（BorderBeam size="line" 点缀；reduced-motion 下移除无限动画） */}
        {canAiChat ? (
          <div className="cds-palette-ai-handoff">
            {reduced ? handoff : (
              <BorderBeam
                size="line"
                colorVariant={accentTheme === 'terracotta' ? 'sunset' : accentTheme === 'ink' ? 'mono' : 'forest'}
                theme={resolvedTheme}
                duration={2.8}
                strength={0.65}
              >
                {handoff}
              </BorderBeam>
            )}
          </div>
        ) : null}

        {/* 底部快捷键提示条 */}
        <div className="cds-palette-foot">
          <span className="cds-palette-hints">
            <span><kbd className="cds-palette-kbd">↑</kbd><kbd className="cds-palette-kbd">↓</kbd> 选择</span>
            <span><kbd className="cds-palette-kbd">Enter</kbd> 执行</span>
            <span><kbd className="cds-palette-kbd">Esc</kbd> 关闭</span>
          </span>
          <span className="tabular-nums">{allItems.length} 项可用操作</span>
        </div>
      </div>
    </div>,
    document.body,
  )
}

export function CommandPaletteHost(): React.JSX.Element {
  const [open, setOpen] = useState(false)

  useEffect(() => {
    const opener = () => setOpen(true)
    openPaletteListeners.push(opener)
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        // 终端（Ctrl+K = 删至行尾）与 Monaco（Ctrl+K 组合键前缀）有自己的语义，不抢
        const target = e.target instanceof Element ? e.target : null
        if (target?.closest('.xterm, .monaco-editor')) return
        e.preventDefault()
        setOpen((prev) => !prev)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => {
      openPaletteListeners = openPaletteListeners.filter((fn) => fn !== opener)
      window.removeEventListener('keydown', onKeyDown)
    }
  }, [])

  return <CommandPalette open={open} onClose={() => setOpen(false)} />
}
