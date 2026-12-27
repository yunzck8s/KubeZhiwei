import { useMemo } from 'react'
import type { ReactNode } from 'react'
import {
  ArrowLeftRight,
  BellRing,
  Blocks,
  Bot,
  Box,
  ChartColumn,
  ChartLine,
  ClipboardCheck,
  Clock,
  CloudUpload,
  Code,
  Database,
  FileSearch,
  FlaskConical,
  Globe,
  HardDrive,
  History,
  KeyRound,
  Layers,
  LayoutDashboard,
  LayoutGrid,
  Link2,
  ListOrdered,
  Network,
  PackagePlus,
  Plug,
  Route,
  ScrollText,
  Settings,
  Shield,
  ShieldCheck,
  SlidersHorizontal,
  SlidersVertical,
  Store,
  Users,
  Waypoints,
  Workflow,
} from 'lucide-react'
import { isReadonly } from '../../api/auth'
import { useOptionalAuth } from '../../context/AuthContext'
import { useOptionalApp } from '../../context/AppContext'
import { canAccess } from '../../lib/rbac'
import type { AuthMeResponse, ScopeLevel } from '../../lib/rbac'

export interface NavItem {
  to: string
  label: string
  /** 语义图标：展开态左对齐展示，52px 折叠态独立成可点击胶囊 */
  icon?: ReactNode
  /** 静态分组小标题（Open Claude UI / Linear 扁平分组风格，取代折叠 SubMenu） */
  group?: string
  /** 兼容保留字段 */
  children?: NavItem[]
  /** 纯写操作页：只读账号回退模式下隐藏 */
  writeOnly?: boolean
  /** 精确点分权限列表（OR 语义）；缺省表示所有已认证用户可见 */
  perms?: string[]
  /** 权限求值作用域限制 */
  scopeLevel?: ScopeLevel
}

export interface NavModule {
  /** 模块 key，同时作为顶部导航 tab 文案 */
  title: string
  items: NavItem[]
}

const allModules: NavModule[] = [
  {
    title: '概览',
    items: [{ to: '/overview', label: '总览仪表盘', icon: <LayoutDashboard size="1em" /> }],
  },
  {
    title: '资源管理',
    items: [
      { to: '/nodes', label: '节点', icon: <Network size="1em" />, group: '基础设施', perms: ['cluster.node.read'], scopeLevel: 'cluster' },
      { to: '/workloads/pods', label: 'Pods', icon: <Box size="1em" />, group: '工作负载', perms: ['pod.read'], scopeLevel: 'namespace' },
      { to: '/workloads/deployments', label: 'Deployments', icon: <Layers size="1em" />, group: '工作负载', perms: ['workload.read'], scopeLevel: 'namespace' },
      { to: '/workloads/statefulsets', label: 'StatefulSets', icon: <ListOrdered size="1em" />, group: '工作负载', perms: ['workload.read'], scopeLevel: 'namespace' },
      { to: '/workloads/daemonsets', label: 'DaemonSets', icon: <ShieldCheck size="1em" />, group: '工作负载', perms: ['workload.read'], scopeLevel: 'namespace' },
      { to: '/workloads/jobs', label: 'Jobs', icon: <ClipboardCheck size="1em" />, group: '工作负载', perms: ['workload.read'], scopeLevel: 'namespace' },
      { to: '/workloads/cronjobs', label: 'CronJobs', icon: <Clock size="1em" />, group: '工作负载', perms: ['workload.read'], scopeLevel: 'namespace' },
      { to: '/services/services', label: 'Services', icon: <Plug size="1em" />, group: '服务与网络', perms: ['service.read'], scopeLevel: 'namespace' },
      { to: '/services/ingresses', label: 'Ingresses', icon: <Globe size="1em" />, group: '服务与网络', perms: ['service.read'], scopeLevel: 'namespace' },
      { to: '/storage/persistentvolumes', label: 'PV', icon: <Database size="1em" />, group: '存储', perms: ['cluster.storage.read'], scopeLevel: 'cluster' },
      { to: '/storage/persistentvolumeclaims', label: 'PVC', icon: <Link2 size="1em" />, group: '存储', perms: ['pvc.read'], scopeLevel: 'namespace' },
      { to: '/storage/storageclasses', label: 'StorageClass', icon: <HardDrive size="1em" />, group: '存储', perms: ['cluster.storage.read'], scopeLevel: 'cluster' },
      { to: '/config/configmaps', label: 'ConfigMaps', icon: <SlidersHorizontal size="1em" />, group: '配置与密钥', perms: ['configmap.read'], scopeLevel: 'namespace' },
      { to: '/config/secrets', label: 'Secrets', icon: <KeyRound size="1em" />, group: '配置与密钥', perms: ['secret.read', 'secret.value.read'], scopeLevel: 'namespace' },
      { to: '/helm', label: 'Helm 应用', icon: <PackagePlus size="1em" />, group: '配置与密钥', perms: ['helm.read'], scopeLevel: 'namespace' },
      { to: '/market', label: '应用市场', icon: <Store size="1em" />, group: '配置与密钥', perms: ['market.read', 'helm.read'] },
      { to: '/crds', label: '自定义资源', icon: <Blocks size="1em" />, group: '扩展资源', perms: ['cluster.crd.read'], scopeLevel: 'cluster' },
    ],
  },
  {
    title: '可观测性',
    items: [
      { to: '/apm/applications', label: '应用全景', icon: <LayoutGrid size="1em" />, group: '应用与链路', perms: ['monitor.observability.read', 'workload.read'] },
      { to: '/apm/service-map', label: '服务地图', icon: <Workflow size="1em" />, group: '应用与链路', perms: ['monitor.observability.read', 'workload.read'] },
      { to: '/apm/traces', label: '链路查询', icon: <Route size="1em" />, group: '应用与链路', perms: ['monitor.observability.read', 'workload.read'] },
      { to: '/grafana', label: '监控大盘', icon: <ChartColumn size="1em" />, group: '指标与大盘', perms: ['monitor.observability.read'], scopeLevel: 'cluster' },
      { to: '/nginx-analytics', label: 'Nginx 流量分析', icon: <ArrowLeftRight size="1em" />, group: '指标与大盘', perms: ['monitor.sla.read'], scopeLevel: 'cluster' },
      { to: '/sla', label: 'SLA / SLO', icon: <ChartLine size="1em" />, group: '指标与大盘', perms: ['monitor.sla.read'], scopeLevel: 'cluster' },
      { to: '/logs', label: '日志查询', icon: <FileSearch size="1em" />, group: '日志与事件', perms: ['log.read'], scopeLevel: 'namespace' },
      { to: '/events', label: '事件', icon: <History size="1em" />, group: '日志与事件', perms: ['event.read'], scopeLevel: 'namespace' },
      { to: '/alerts', label: '告警中心', icon: <BellRing size="1em" />, group: '告警与采集', perms: ['alert.read'], scopeLevel: 'cluster' },
    ],
  },
  {
    title: '运维操作',
    items: [
      { to: '/nginx-gateway', label: 'Nginx 网关', icon: <Waypoints size="1em" />, perms: ['helm.read'], scopeLevel: 'namespace' },
      { to: '/hosts', label: '主机管理', icon: <Code size="1em" />, perms: ['host.read'], scopeLevel: 'platform' },
      { to: '/diagnosis', label: '内存诊断', icon: <FlaskConical size="1em" />, perms: ['oom.read'], scopeLevel: 'namespace' },
      { to: '/backup', label: '备份管理', icon: <CloudUpload size="1em" />, perms: ['velero.read'], scopeLevel: 'namespace' },
    ],
  },
  {
    // 单项模块：AppLayout 据 items.length > 1 判定不出二级侧栏，对话页因此获得整幅宽度
    title: '知微台',
    items: [{ to: '/ai-assistant', label: '知微工作台', icon: <Bot size="1em" />, perms: ['agent.chat'] }],
  },
  {
    title: '系统',
    items: [
      { to: '/ai-settings', label: '知微治理', icon: <Settings size="1em" />, writeOnly: true, perms: ['agent.settings.manage', 'agent.skill.manage'], scopeLevel: 'platform' },
      { to: '/audit-log', label: '审计日志', icon: <ScrollText size="1em" />, perms: ['platform.audit.read'], scopeLevel: 'platform' },
      { to: '/settings', label: '平台设置', icon: <SlidersVertical size="1em" />, perms: ['platform.notifier.read', 'monitor.observability.write'] },
      { to: '/users', label: '用户管理', icon: <Users size="1em" />, group: '访问控制', perms: ['iam.read'], scopeLevel: 'platform' },
      { to: '/roles', label: '角色与权限', icon: <Shield size="1em" />, group: '访问控制', perms: ['iam.read'], scopeLevel: 'platform' },
    ],
  },
]

/**
 * 静态回退导航模块；在 AuthProvider 内部请使用 useFilteredNavModules() 按实时 RBAC 权限过滤。
 */
export const navModules: NavModule[] = isReadonly()
  ? allModules
      .map((m) => ({ ...m, items: m.items.filter((it) => !it.writeOnly) }))
      .filter((m) => m.items.length > 0)
  : allModules

/** 按当前主体权限与集群/命名空间作用域过滤可见导航模块 */
export function filterNavModules(
  me: AuthMeResponse | null | undefined,
  cluster = '',
  namespace = '',
): NavModule[] {
  if (!me) return navModules
  return allModules
    .map((m) => ({
      ...m,
      items: m.items.filter((it) => {
        if (!it.perms || it.perms.length === 0) return true
        return canAccess(me, it.perms, { cluster, namespace, scopeLevel: it.scopeLevel })
      }),
    }))
    .filter((m) => m.items.length > 0)
}

/** 获取随 AuthContext 与当前集群/命名空间动态裁剪后的导航模块列表 */
export function useFilteredNavModules(): NavModule[] {
  const auth = useOptionalAuth()
  const app = useOptionalApp()
  const me = auth?.me
  const cluster = app?.cluster ?? ''
  const namespace = app?.namespace ?? ''
  return useMemo(() => filterNavModules(me, cluster, namespace), [me, cluster, namespace])
}

/**
 * 详情页 / 新建页 URL 里带的是单数 kind（/workloads/deployment/ns/foo），
 * 而列表路由是复数（/workloads/deployments）—— 前者不是后者的前缀，前缀匹配必然落空。
 * 这张表把单数 kind 映射回它所属的列表路由，侧栏高亮与各页「返回列表」共用同一份。
 */
export const LIST_ROUTE_BY_KIND: Record<string, string> = {
  pod: '/workloads/pods',
  deployment: '/workloads/deployments',
  statefulset: '/workloads/statefulsets',
  daemonset: '/workloads/daemonsets',
  job: '/workloads/jobs',
  cronjob: '/workloads/cronjobs',
  service: '/services/services',
  ingress: '/services/ingresses',
  configmap: '/config/configmaps',
  secret: '/config/secrets',
  pvc: '/storage/persistentvolumeclaims',
  pv: '/storage/persistentvolumes',
  storageclass: '/storage/storageclasses',
}

/** 新建页 → 它建出来的东西所属的列表 */
const LIST_ROUTE_BY_CREATE: Record<string, string> = {
  '/workloads/create': '/workloads/deployments',
  '/services/create': '/services/services',
}

/** 可选中的叶子 */
function leafItems(modules: NavModule[] = navModules): NavItem[] {
  return modules.flatMap((m) => m.items).flatMap((it) => it.children ?? [it])
}

/** 非列表路由（详情页 / 新建页）该归属到哪条列表路由 */
function listRouteFor(pathname: string, search: string): string | undefined {
  // 通用 YAML 新建页：目标类型在 query 里
  if (pathname === '/resources/create') {
    return LIST_ROUTE_BY_KIND[new URLSearchParams(search).get('kind') ?? '']
  }
  const seg = pathname.split('/').filter(Boolean)
  if (seg.length === 2 && seg[1] === 'create') return LIST_ROUTE_BY_CREATE[pathname]
  // /workloads/deployment/:ns/:name、/config/secret/:ns/:name
  if (seg.length >= 2) return LIST_ROUTE_BY_KIND[seg[1]]
  return undefined
}

/**
 * 当前路由命中的菜单项。三级回退：
 * 1. 叶子里取最长路径前缀（/nodes/foo 详情页仍高亮 /nodes；/workloads/pods 直接命中）
 * 2. 落空则按详情页 / 新建页查表回落到所属列表
 * 3. 再落空才回到总览
 */
export function activeNavItem(
  pathname: string,
  search = '',
  extraLeaves: NavItem[] = [],
  modules: NavModule[] = navModules,
): NavItem {
  const leaves = [...leafItems(modules), ...extraLeaves]
  const byPath = leaves
    .filter((it) => pathname === it.to || pathname.startsWith(it.to + '/'))
    .toSorted((a, b) => b.to.length - a.to.length)[0]
  if (byPath) return byPath

  const listRoute = listRouteFor(pathname, search)
  return leaves.find((it) => it.to === listRoute) ?? modules[0]?.items[0] ?? navModules[0].items[0]
}

/** 当前路由所属模块 */
export function activeModule(
  pathname: string,
  search = '',
  extraLeaves: NavItem[] = [],
  modules: NavModule[] = navModules,
): NavModule {
  const item = activeNavItem(pathname, search, extraLeaves, modules)
  const staticHit = modules.find((m) => m.items.some((it) => it === item || it.children?.includes(item)))
  if (staticHit) return staticHit
  if (pathname === '/crds' || pathname.startsWith('/crds/')) {
    return modules.find((m) => m.title === '资源管理') ?? modules[0] ?? navModules[0]
  }
  return modules[0] ?? navModules[0]
}
