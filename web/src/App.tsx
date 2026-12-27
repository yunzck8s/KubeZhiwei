import { lazy } from 'react'
import { Navigate, Route, Routes, useLocation, useParams } from 'react-router-dom'
import type { ReactNode } from 'react'
import { AppLayout } from './components/layout/AppLayout'
import { ErrorState, Loading } from './components/ui'
import { useApp } from './context/AppContext'
import { useAuth } from './context/AuthContext'
import { getToken, isReadonly } from './api/auth'
import { hasWriteAccess } from './lib/rbac'
import type { ScopeLevel } from './lib/rbac'
// 登录页与壳体保持 eager：登录闸门不应为一个 chunk 多等一次往返，壳体在 Suspense 边界之外常驻。
// 其余视图按路由懒加载（具名导出需转 default），Suspense fallback 见 AppLayout。
import { Login } from './views/Login'

const Overview = lazy(() => import('./views/Overview').then((m) => ({ default: m.Overview })))
const Nodes = lazy(() => import('./views/Nodes').then((m) => ({ default: m.Nodes })))
const NodeDetailPage = lazy(() => import('./views/NodeDetail').then((m) => ({ default: m.NodeDetailPage })))
const Workloads = lazy(() => import('./views/Workloads').then((m) => ({ default: m.Workloads })))
const WorkloadDetailPage = lazy(() =>
  import('./views/WorkloadDetail').then((m) => ({ default: m.WorkloadDetailPage })),
)
const CreateDeployment = lazy(() =>
  import('./views/CreateDeployment').then((m) => ({ default: m.CreateDeployment })),
)
const Services = lazy(() => import('./views/Services').then((m) => ({ default: m.Services })))
const CreateService = lazy(() => import('./views/CreateService').then((m) => ({ default: m.CreateService })))
const Storage = lazy(() => import('./views/Storage').then((m) => ({ default: m.Storage })))
const Config = lazy(() => import('./views/Config').then((m) => ({ default: m.Config })))
const ConfigDetailPage = lazy(() => import('./views/ConfigDetail').then((m) => ({ default: m.ConfigDetailPage })))
const Alerts = lazy(() => import('./views/Alerts').then((m) => ({ default: m.Alerts })))
const Grafana = lazy(() => import('./views/Grafana').then((m) => ({ default: m.Grafana })))
const NginxAnalytics = lazy(() =>
  import('./views/NginxAnalytics').then((m) => ({ default: m.NginxAnalytics })),
)
const NginxGateway = lazy(() =>
  import('./views/NginxGateway').then((m) => ({ default: m.NginxGateway })),
)
const Events = lazy(() => import('./views/Events').then((m) => ({ default: m.Events })))
const Sla = lazy(() => import('./views/Sla').then((m) => ({ default: m.Sla })))
const Logs = lazy(() => import('./views/Logs').then((m) => ({ default: m.Logs })))
const Diagnosis = lazy(() => import('./views/Diagnosis').then((m) => ({ default: m.Diagnosis })))
const AiAssistant = lazy(() => import('./views/AiAssistant').then((m) => ({ default: m.AiAssistant })))
const AiSettings = lazy(() => import('./views/AiSettings').then((m) => ({ default: m.AiSettings })))
const Settings = lazy(() => import('./views/Settings').then((m) => ({ default: m.Settings })))
const YamlCreate = lazy(() => import('./views/YamlCreate').then((m) => ({ default: m.YamlCreate })))
const Backup = lazy(() => import('./views/Backup').then((m) => ({ default: m.Backup })))
const AuditLog = lazy(() => import('./views/AuditLog').then((m) => ({ default: m.AuditLog })))
const Helm = lazy(() => import('./views/Helm').then((m) => ({ default: m.Helm })))
const Market = lazy(() => import('./views/Market').then((m) => ({ default: m.Market })))
const CustomResources = lazy(() =>
  import('./views/CustomResources').then((m) => ({ default: m.CustomResources })),
)
const CustomResourceItems = lazy(() =>
  import('./views/CustomResourceItems').then((m) => ({ default: m.CustomResourceItems })),
)
const CustomResourceCreate = lazy(() =>
  import('./views/CustomResourceCreate').then((m) => ({ default: m.CustomResourceCreate })),
)
const CustomResourceDetail = lazy(() =>
  import('./views/CustomResourceDetail').then((m) => ({ default: m.CustomResourceDetail })),
)
const Hosts = lazy(() => import('./views/Hosts').then((m) => ({ default: m.Hosts })))
const ApmApplications = lazy(() =>
  import('./views/ApmApplications').then((m) => ({ default: m.ApmApplications })),
)
const ApmApplicationDetail = lazy(() =>
  import('./views/ApmApplicationDetail').then((m) => ({ default: m.ApmApplicationDetail })),
)
const ServiceMap = lazy(() => import('./views/ServiceMap').then((m) => ({ default: m.ServiceMap })))
const Traces = lazy(() => import('./views/Traces').then((m) => ({ default: m.Traces })))
const UsersView = lazy(() => import('./views/iam/UsersView').then((m) => ({ default: m.UsersView })))
const RolesView = lazy(() => import('./views/iam/RolesView').then((m) => ({ default: m.RolesView })))
const ProfileView = lazy(() => import('./views/iam/ProfileView').then((m) => ({ default: m.ProfileView })))

interface RouteGuardProps {
  children: ReactNode
  perm?: string | string[]
  cluster?: string
  namespace?: string
  scopeLevel?: ScopeLevel
}

/** 登录守卫：无 token 一律回登录页；已持 token 时等待 AuthContext 完成当前主体鉴权，若需首次改密则强制导回个人安全中心 */
function RequireAuth({ children }: { children: ReactNode }) {
  const auth = useAuth()
  const location = useLocation()
  if (!getToken()) return <Navigate to="/login" replace />
  if (auth.loading && !auth.me) {
    return (
      <div style={{ minHeight: '100vh', display: 'grid', placeItems: 'center' }}>
        <Loading label="正在验证身份与权限…" />
      </div>
    )
  }
  if (auth.error && !auth.me) {
    return (
      <div style={{ minHeight: '100vh', display: 'grid', placeItems: 'center', maxWidth: 560, margin: '0 auto', padding: 24 }}>
        <ErrorState message={auth.error} retry={() => void auth.refreshMe()} />
      </div>
    )
  }
  if (auth.mustChangePassword && location.pathname !== '/profile') {
    return <Navigate to="/profile" replace />
  }
  return children
}

/** 路由级 RBAC 权限守卫：无权访问时展示 403 状态而不跳转回登录页 */
function PermissionGuard({ children, perm, cluster, namespace, scopeLevel }: RouteGuardProps) {
  const auth = useAuth()
  const app = useApp()
  if (auth.loading && !auth.me) return <Loading label="正在加载权限配置…" />
  if (!perm) return children
  const effectiveCluster = cluster ?? app.cluster
  const effectiveNs = namespace ?? app.namespace
  const allowed = auth.me
    ? auth.canAccess(perm, { cluster: effectiveCluster, namespace: effectiveNs, scopeLevel })
    : !isReadonly()
  if (!allowed) {
    return (
      <div style={{ padding: '24px 0' }}>
        <ErrorState message="当前账号无权访问此页面（403），请联系管理员授予对应权限。" />
      </div>
    )
  }
  return children
}

/** 纯写操作页（新建表单 / AI 对话 / AI 配置）：优先校精确写权限，缺省时兼容只读角色兜底 */
function WritePage({ children, perm, cluster, namespace, scopeLevel }: RouteGuardProps) {
  const auth = useAuth()
  const app = useApp()
  if (auth.loading && !auth.me) return <Loading label="正在加载权限配置…" />
  const effectiveCluster = cluster ?? app.cluster
  const effectiveNs = namespace ?? app.namespace
  const allowed = auth.me
    ? perm
      ? auth.canAccess(perm, { cluster: effectiveCluster, namespace: effectiveNs, scopeLevel })
      : hasWriteAccess(auth.me, effectiveCluster, effectiveNs)
    : !isReadonly()
  if (!allowed) return <Navigate to="/overview" replace />
  return children
}

/** 按动态路径参数推导对应的点分权限码与作用域 */
function TypedResourceGuard({
  children,
  kind,
}: {
  children: ReactNode
  kind: 'workloads' | 'workloadDetail' | 'storage' | 'config' | 'configDetail'
}) {
  const params = useParams()
  if (kind === 'workloads') {
    return (
      <PermissionGuard perm={params.type === 'pods' ? 'pod.read' : 'workload.read'} scopeLevel="namespace">
        {children}
      </PermissionGuard>
    )
  }
  if (kind === 'workloadDetail') {
    return (
      <PermissionGuard
        perm={params.kind?.toLowerCase() === 'pod' ? 'pod.read' : 'workload.read'}
        namespace={params.namespace}
        scopeLevel="namespace"
      >
        {children}
      </PermissionGuard>
    )
  }
  if (kind === 'storage') {
    const isPvc = params.type === 'persistentvolumeclaims'
    return (
      <PermissionGuard perm={isPvc ? 'pvc.read' : 'cluster.storage.read'} scopeLevel={isPvc ? 'namespace' : 'cluster'}>
        {children}
      </PermissionGuard>
    )
  }
  if (kind === 'config') {
    return (
      <PermissionGuard
        perm={params.type === 'secrets' ? ['secret.read', 'secret.value.read'] : 'configmap.read'}
        scopeLevel="namespace"
      >
        {children}
      </PermissionGuard>
    )
  }
  return (
    <PermissionGuard
      perm={params.kind?.toLowerCase() === 'secret' ? ['secret.read', 'secret.value.read'] : 'configmap.read'}
      namespace={params.namespace}
      scopeLevel="namespace"
    >
      {children}
    </PermissionGuard>
  )
}

export default function App() {
  return (
    <Routes>
      <Route path="/login" element={<Login />} />
      {/* 登录成功 window.location.assign(BASE_URL) → "/"，直接进控制台总览 */}
      <Route path="/" element={<Navigate to="/overview" replace />} />
      <Route
        element={
          <RequireAuth>
            <AppLayout />
          </RequireAuth>
        }
      >
        <Route path="/overview" element={<Overview />} />
        <Route path="/profile" element={<ProfileView />} />
        <Route path="/users" element={<PermissionGuard perm="iam.read" scopeLevel="platform"><UsersView /></PermissionGuard>} />
        <Route path="/roles" element={<PermissionGuard perm="iam.read" scopeLevel="platform"><RolesView /></PermissionGuard>} />
        <Route path="/nodes" element={<PermissionGuard perm="cluster.node.read" scopeLevel="cluster"><Nodes /></PermissionGuard>} />
        <Route path="/nodes/:name" element={<PermissionGuard perm="cluster.node.read" scopeLevel="cluster"><NodeDetailPage /></PermissionGuard>} />
        {/* 资源类型是路径的一段（kubectl 官方复数资源名），可深链、刷新保持、前进后退。
            老路径重定向到默认类型；静态段 create 按 v6 的具体度排序稳定胜过 :type，不冲突 */}
        <Route path="/workloads" element={<Navigate to="/workloads/pods" replace />} />
        <Route path="/workloads/create" element={<WritePage perm="workload.write" scopeLevel="namespace"><CreateDeployment /></WritePage>} />
        <Route path="/workloads/:type" element={<TypedResourceGuard kind="workloads"><Workloads /></TypedResourceGuard>} />
        <Route path="/workloads/:kind/:namespace/:name" element={<TypedResourceGuard kind="workloadDetail"><WorkloadDetailPage /></TypedResourceGuard>} />
        <Route path="/services" element={<Navigate to="/services/services" replace />} />
        <Route path="/services/create" element={<WritePage perm="service.write" scopeLevel="namespace"><CreateService /></WritePage>} />
        <Route path="/services/:type" element={<PermissionGuard perm="service.read" scopeLevel="namespace"><Services /></PermissionGuard>} />
        <Route path="/storage" element={<Navigate to="/storage/persistentvolumes" replace />} />
        <Route path="/storage/:type" element={<TypedResourceGuard kind="storage"><Storage /></TypedResourceGuard>} />
        <Route path="/config" element={<Navigate to="/config/configmaps" replace />} />
        <Route path="/config/:type" element={<TypedResourceGuard kind="config"><Config /></TypedResourceGuard>} />
        <Route path="/config/:kind/:namespace/:name" element={<TypedResourceGuard kind="configDetail"><ConfigDetailPage /></TypedResourceGuard>} />
        <Route path="/resources/create" element={<WritePage perm="apply.yaml" scopeLevel="namespace"><YamlCreate /></WritePage>} />
        <Route path="/helm" element={<PermissionGuard perm="helm.read" scopeLevel="namespace"><Helm /></PermissionGuard>} />
        <Route path="/market" element={<PermissionGuard perm={['market.read', 'helm.read']}><Market /></PermissionGuard>} />
        <Route path="/market/:appId" element={<PermissionGuard perm="market.read" scopeLevel="platform"><Market /></PermissionGuard>} />
        <Route path="/crds" element={<PermissionGuard perm="cluster.crd.read" scopeLevel="cluster"><CustomResources /></PermissionGuard>} />
        <Route path="/crds/:crd" element={<PermissionGuard perm="cluster.crd.read" scopeLevel="cluster"><CustomResourceItems /></PermissionGuard>} />
        <Route path="/crds/:crd/create" element={<WritePage perm="cluster.crd.write" scopeLevel="cluster"><CustomResourceCreate /></WritePage>} />
        <Route path="/crds/:crd/:nsScope/:name" element={<PermissionGuard perm="cluster.crd.read" scopeLevel="cluster"><CustomResourceDetail /></PermissionGuard>} />
        <Route path="/apm" element={<Navigate to="/apm/applications" replace />} />
        <Route path="/apm/applications" element={<PermissionGuard perm={['monitor.observability.read', 'workload.read']}><ApmApplications /></PermissionGuard>} />
        <Route path="/apm/applications/:appId" element={<PermissionGuard perm={['monitor.observability.read', 'workload.read']}><ApmApplicationDetail /></PermissionGuard>} />
        <Route path="/apm/service-map" element={<PermissionGuard perm={['monitor.observability.read', 'workload.read']}><ServiceMap /></PermissionGuard>} />
        <Route path="/apm/traces" element={<PermissionGuard perm={['monitor.observability.read', 'workload.read']}><Traces /></PermissionGuard>} />
        <Route path="/grafana" element={<PermissionGuard perm="monitor.observability.read" scopeLevel="cluster"><Grafana /></PermissionGuard>} />
        <Route path="/nginx-analytics" element={<PermissionGuard perm="monitor.sla.read" scopeLevel="cluster"><NginxAnalytics /></PermissionGuard>} />
        <Route path="/alerts" element={<PermissionGuard perm="alert.read" scopeLevel="cluster"><Alerts /></PermissionGuard>} />
        <Route path="/events" element={<PermissionGuard perm="event.read" scopeLevel="namespace"><Events /></PermissionGuard>} />
        <Route path="/sla" element={<PermissionGuard perm="monitor.sla.read" scopeLevel="cluster"><Sla /></PermissionGuard>} />
        <Route path="/logs" element={<PermissionGuard perm="log.read" scopeLevel="namespace"><Logs /></PermissionGuard>} />
        <Route path="/hosts" element={<PermissionGuard perm="host.read" scopeLevel="platform"><Hosts /></PermissionGuard>} />
        <Route path="/nginx-gateway" element={<PermissionGuard perm="helm.read" scopeLevel="namespace"><NginxGateway /></PermissionGuard>} />
        <Route path="/diagnosis" element={<PermissionGuard perm="oom.read" scopeLevel="namespace"><Diagnosis /></PermissionGuard>} />
        <Route path="/ai-assistant" element={<PermissionGuard perm="agent.chat" namespace=""><AiAssistant /></PermissionGuard>} />
        <Route path="/ai-settings" element={<WritePage perm={['agent.settings.manage', 'agent.skill.manage']} scopeLevel="platform"><AiSettings /></WritePage>} />
        <Route path="/audit-log" element={<PermissionGuard perm="platform.audit.read" scopeLevel="platform"><AuditLog /></PermissionGuard>} />
        <Route path="/settings" element={<PermissionGuard perm={['platform.notifier.read', 'monitor.observability.write']}><Settings /></PermissionGuard>} />
        <Route path="/backup" element={<PermissionGuard perm="velero.read" scopeLevel="namespace"><Backup /></PermissionGuard>} />
        <Route path="*" element={<Navigate to="/overview" replace />} />
      </Route>
    </Routes>
  )
}
