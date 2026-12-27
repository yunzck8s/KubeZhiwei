// 从 YAML 创建资源 —— 通用 YAML 创建底座（POST /api/k8s/apply，多文档）。
// 通过 query 参数 ?kind=configmap|secret|pvc|namespace 选择预置模板，无 kind 时给通用空白模板。
// 路由（/resources/create）由路由所有者接入 App.tsx。
import { Suspense, lazy, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { useApp } from '../context/AppContext'
import { applyYaml } from '../api/k8s'
import type { ApplyResultItem } from '../api/k8s'
import { Card, CdsButton, Loading, Mono, PageHeader, SegmentedControl, useCdsConfirm } from '../components/ui'
import { Alert } from '../components/ui/alert'
import { Badge } from '../components/ui/badge'
import { useMessage } from '../components/ui/use-message'

// monaco 体积大，编辑器按需加载（独立 chunk，不拖累首屏与其他页面）
const YamlEditor = lazy(() => import('../components/YamlEditor'))

const MONO = "'JetBrains Mono', monospace"

type Kind =
  | 'deployment'
  | 'pod'
  | 'statefulset'
  | 'daemonset'
  | 'job'
  | 'cronjob'
  | 'service'
  | 'configmap'
  | 'secret'
  | 'pvc'
  | 'pv'
  | 'storageclass'
  | 'ingress'
  | 'namespace'

const KIND_OPTIONS: { key: Kind | null; label: string }[] = [
  { key: 'deployment', label: 'Deployment' },
  { key: 'pod', label: 'Pod' },
  { key: 'statefulset', label: 'StatefulSet' },
  { key: 'daemonset', label: 'DaemonSet' },
  { key: 'job', label: 'Job' },
  { key: 'cronjob', label: 'CronJob' },
  { key: 'service', label: 'Service' },
  { key: 'configmap', label: 'ConfigMap' },
  { key: 'secret', label: 'Secret' },
  { key: 'pvc', label: 'PVC' },
  { key: 'pv', label: 'PV' },
  { key: 'storageclass', label: 'StorageClass' },
  { key: 'ingress', label: 'Ingress' },
  { key: 'namespace', label: 'Namespace' },
  { key: null, label: '通用' },
]

function parseKind(raw: string | null): Kind | null {
  const k = raw?.trim().toLowerCase() ?? null
  return KIND_OPTIONS.some((opt) => opt.key === k) ? (k as Kind) : null
}

// 各入口的返回目标（面包屑）
const BACK: Record<Kind, { to: string; label: string }> = {
  deployment: { to: '/workloads/deployments', label: 'Deployments' },
  pod: { to: '/workloads/pods', label: 'Pods' },
  statefulset: { to: '/workloads/statefulsets', label: 'StatefulSets' },
  daemonset: { to: '/workloads/daemonsets', label: 'DaemonSets' },
  job: { to: '/workloads/jobs', label: 'Jobs' },
  cronjob: { to: '/workloads/cronjobs', label: 'CronJobs' },
  service: { to: '/services/services', label: 'Services' },
  configmap: { to: '/config/configmaps', label: 'ConfigMaps' },
  secret: { to: '/config/secrets', label: 'Secrets' },
  pvc: { to: '/storage/persistentvolumeclaims', label: 'PersistentVolumeClaims' },
  pv: { to: '/storage/persistentvolumes', label: 'PersistentVolumes' },
  storageclass: { to: '/storage/storageclasses', label: 'StorageClasses' },
  namespace: { to: '/overview', label: '概览' },
  ingress: { to: '/services/ingresses', label: 'Ingresses' },
}

// 预置模板（字段对齐集群常用写法；namespace 由调用方预填当前命名空间）
function buildTemplate(kind: Kind | null, ns: string): string {
  switch (kind) {
    case 'deployment':
      return `# Deployment：无状态应用负载（支持滚动升级与弹性伸缩）
apiVersion: apps/v1
kind: Deployment
metadata:
  name: my-deployment
  namespace: ${ns}
  labels:
    app: my-deployment
spec:
  replicas: 1
  selector:
    matchLabels:
      app: my-deployment
  template:
    metadata:
      labels:
        app: my-deployment
    spec:
      containers:
        - name: main
          image: nginx:stable-alpine
          ports:
            - containerPort: 80
          resources:
            requests:
              cpu: 500m
              memory: 1Gi
            limits:
              cpu: 500m
              memory: 1Gi
`
    case 'pod':
      return `# Pod：最小调度单元（生产环境建议使用 Deployment / StatefulSet 管理）
apiVersion: v1
kind: Pod
metadata:
  name: my-pod
  namespace: ${ns}
  labels:
    app: my-pod
spec:
  containers:
    - name: main
      image: nginx:stable-alpine
      ports:
        - containerPort: 80
      resources:
        requests:
          cpu: 100m
          memory: 128Mi
        limits:
          cpu: 500m
          memory: 512Mi
`
    case 'service':
      return `# Service：为一组 Pod 提供稳定的集群内/外访问入口
apiVersion: v1
kind: Service
metadata:
  name: my-service
  namespace: ${ns}
  labels:
    app: my-app
spec:
  type: ClusterIP
  selector:
    app: my-app
  ports:
    - name: http
      protocol: TCP
      port: 80
      targetPort: 80
`
    case 'statefulset':
      return `# StatefulSet：有状态应用负载（稳定网络标识与独立持久卷）
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: my-statefulset
  namespace: ${ns}
spec:
  serviceName: my-statefulset-headless
  replicas: 1
  selector:
    matchLabels:
      app: my-statefulset
  template:
    metadata:
      labels:
        app: my-statefulset
    spec:
      containers:
        - name: main
          image: redis:7-alpine
          ports:
            - containerPort: 6379
`
    case 'daemonset':
      return `# DaemonSet：在每个（或匹配）节点上运行一个守护 Pod
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: my-daemonset
  namespace: ${ns}
spec:
  selector:
    matchLabels:
      app: my-daemonset
  template:
    metadata:
      labels:
        app: my-daemonset
    spec:
      containers:
        - name: agent
          image: busybox:1.36
          command: ["sh", "-c", "sleep infinity"]
`
    case 'job':
      return `# Job：一次性批处理任务，运行至指定成功次数后结束
apiVersion: batch/v1
kind: Job
metadata:
  name: my-job
  namespace: ${ns}
spec:
  backoffLimit: 3
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: worker
          image: busybox:1.36
          command: ["sh", "-c", "echo 'Job running' && sleep 5"]
`
    case 'cronjob':
      return `# CronJob：按 Cron 表达式定时调度创建 Job
apiVersion: batch/v1
kind: CronJob
metadata:
  name: my-cronjob
  namespace: ${ns}
spec:
  schedule: "*/5 * * * *"
  concurrencyPolicy: Forbid
  successfulJobsHistoryLimit: 3
  failedJobsHistoryLimit: 1
  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: OnFailure
          containers:
            - name: worker
              image: busybox:1.36
              command: ["sh", "-c", "date; echo 'CronJob executed'"]
`
    case 'configmap':
      return `# ConfigMap：非机密键值配置，可注入为环境变量、命令行参数或挂载为配置文件
apiVersion: v1
kind: ConfigMap
metadata:
  name: my-config        # 小写字母/数字/中划线
  namespace: ${ns}
  # labels:
  #   app: my-app
data:
  # 普通键值（值一律按字符串处理，注意加引号）
  APP_ENV: "production"
  # 多行配置文件用块标量（|）书写
  app.yaml: |
    server:
      port: 8080
`
    case 'secret':
      return `# Secret：机密数据（密码、令牌、密钥等）
# stringData 支持明文书写，提交后由 Kubernetes 自动 base64 编码存入 data
apiVersion: v1
kind: Secret
metadata:
  name: my-secret
  namespace: ${ns}
type: Opaque             # 通用类型；镜像拉取凭证等请使用对应专用类型
stringData:
  username: admin        # 明文书写，无需手动 base64
  password: change-me
`
    case 'pvc':
      return `# PersistentVolumeClaim：按访问模式与容量向存储类申请持久卷
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: my-data
  namespace: ${ns}
spec:
  accessModes:
    - ReadWriteOnce      # 单节点读写；多节点共享用 ReadWriteMany（需存储支持）
  resources:
    requests:
      storage: 10Gi      # 申请容量；动态制备场景创建后通常只能扩容不能缩容
  # storageClassName: fast-ssd   # 不填则使用集群默认 StorageClass
`
    case 'pv':
      return `# PersistentVolume：集群级持久卷资源（无需指定 namespace）
apiVersion: v1
kind: PersistentVolume
metadata:
  name: my-pv
spec:
  capacity:
    storage: 10Gi
  accessModes:
    - ReadWriteOnce
  persistentVolumeReclaimPolicy: Retain
  storageClassName: manual
  hostPath:
    path: /data/my-pv
`
    case 'storageclass':
      return `# StorageClass：定义动态卷制备器（Provisioner）与回收策略
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: fast-local
provisioner: openebs.io/local
reclaimPolicy: Delete
volumeBindingMode: WaitForFirstConsumer
`
    case 'namespace':
      return `# Namespace：集群内的逻辑隔离边界，名称需全集群唯一
apiVersion: v1
kind: Namespace
metadata:
  name: my-namespace
  labels:
    kubernetes.io/metadata.name: my-namespace   # 准入控制会自动补齐，建议显式声明
`
    case 'ingress':
      return `# Ingress：七层 HTTP/HTTPS 路由规则，将域名与路径转发至后端 Service
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: my-ingress
  namespace: ${ns}
spec:
  ingressClassName: nginx
  rules:
    - host: example.com
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: my-service
                port:
                  number: 80
  # tls:
  #   - hosts:
  #       - example.com
  #     secretName: example-tls
`
    default:
      return `# 通用资源模板 —— 按需修改 apiVersion / kind / metadata
# 支持以 --- 分隔的多文档 YAML，一次提交创建多个资源
apiVersion: v1
kind: ConfigMap
metadata:
  name: my-resource
  namespace: ${ns}   # Namespace 等集群级资源请删除此行
data: {}
`
  }
}

export function YamlCreate() {
  const { cluster, namespace, namespaceOptions, refresh } = useApp()
  const navigate = useNavigate()
  const message = useMessage()
  const confirm = useCdsConfirm()
  const [searchParams] = useSearchParams()
  const kind = parseKind(searchParams.get('kind'))

  // 顶栏"全部命名空间"（空串）时优先预填 default；若账号未授权 default，回落至首个已授权命名空间
  const allowedNsNames = namespaceOptions.filter((o) => o.v !== '').map((o) => o.v)
  const fallbackNs = allowedNsNames.includes('default') ? 'default' : (allowedNsNames[0] ?? 'default')
  const ns = namespace || fallbackNs

  const [yamlText, setYamlText] = useState(() => buildTemplate(kind, ns))
  const [busy, setBusy] = useState(false)
  const [results, setResults] = useState<ApplyResultItem[] | null>(null)

  // 命名空间晚到/切换时：内容未被编辑过（仍等于模板）则按新命名空间重生成（渲染期间调整状态，避免 effect 级联）
  const [prevNs, setPrevNs] = useState(ns)
  if (prevNs !== ns) {
    setPrevNs(ns)
    if (yamlText === buildTemplate(kind, prevNs)) {
      setYamlText(buildTemplate(kind, ns))
    }
  }

  // URL 中的 kind 被直接改动（非页内按钮切换）时：内容未编辑过则同步换模板
  const [prevKind, setPrevKind] = useState(kind)
  if (prevKind !== kind) {
    setPrevKind(kind)
    if (yamlText === buildTemplate(prevKind, ns)) {
      setYamlText(buildTemplate(kind, ns))
    }
  }

  // 切换资源类型：已编辑过则需确认，切换后以对应模板替换编辑器内容
  function switchKind(next: Kind | null) {
    if (next === kind) return
    const doSwitch = () => {
      navigate({ search: next ? `?kind=${next}` : '' }, { replace: true })
      setYamlText(buildTemplate(next, ns))
      setResults(null)
    }
    if (yamlText !== buildTemplate(kind, ns)) {
      confirm({
        title: '切换资源模板',
        description: '当前 YAML 内容已被修改，切换资源类型将丢弃未保存的修改，是否继续？',
        confirmLabel: '丢弃并切换',
        cancelLabel: '取消',
        variant: 'danger',
        onConfirm: doSwitch,
      })
      return
    }
    doSwitch()
  }

  function resetTemplate() {
    const doReset = () => {
      setYamlText(buildTemplate(kind, ns))
      setResults(null)
    }
    if (yamlText !== buildTemplate(kind, ns)) {
      confirm({
        title: '重置为初始模板',
        description: '重置模板将丢弃当前所有修改，是否继续？',
        confirmLabel: '确认重置',
        cancelLabel: '取消',
        variant: 'danger',
        onConfirm: doReset,
      })
      return
    }
    doReset()
  }

  async function submit() {
    if (!yamlText.trim()) {
      message.error('YAML 内容为空')
      return
    }
    setBusy(true)
    setResults(null)
    try {
      const resp = await applyYaml(yamlText, cluster)
      const list = resp.results ?? []
      setResults(list)
      const okCount = list.filter((r) => r.action !== 'failed').length
      if (okCount > 0) {
        message.success(`成功应用 ${okCount} 个资源`)
        refresh()
      } else {
        message.error('应用失败，请检查下方错误详情')
      }
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  const back = kind ? BACK[kind] : { to: '/overview', label: '概览' }
  const allOk = !!results && results.length > 0 && results.every((r) => r.action !== 'failed')

  return (
    <div className="cds-page-enter">
      {/* 面包屑返回 */}
      <Link
        to={back.to}
        className="cds-link mb-3.5 inline-flex items-center gap-[7px] font-semibold [--cds-link-color:var(--cds-text-tertiary)] [--cds-link-hover-color:var(--cds-interact-hover)]"
        style={{ fontSize: 13 }}
      >
        ‹ {back.label}
      </Link>

      <PageHeader title="从 YAML 创建资源" />

      <Card style={{ marginBottom: 16 }}>
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap', marginBottom: 14 }}>
          <span style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginRight: 4 }}>资源类型</span>
          <SegmentedControl<string>
            value={kind ?? 'generic'}
            onChange={(v) => switchKind(v === 'generic' ? null : (v as Kind))}
            options={KIND_OPTIONS.map((k) => ({ value: k.key ?? 'generic', label: k.label }))}
          />
        </div>
        <div style={{ marginBottom: 14 }}>
          <Alert
            tone="info"
            showIcon
            title="编辑器提供 Kubernetes 资源的字段补全与悬停文档（内置 v1.31.0 schema）；切换资源类型会用对应模板替换当前内容。提交等价于 kubectl apply。"
          />
        </div>
        <div style={{ borderRadius: 8, overflow: 'hidden' }}>
          <Suspense fallback={<Loading label="编辑器加载中…" />}>
            <YamlEditor value={yamlText} originalValue={buildTemplate(kind, ns)} filename={`${kind ?? 'resource'}.yaml`} onChange={setYamlText} height={440} />
          </Suspense>
        </div>
      </Card>

      <div style={{ display: 'flex', gap: 10, justifyContent: 'flex-end' }}>
        <CdsButton variant="secondary" onClick={resetTemplate} disabled={busy}>
          重置模板
        </CdsButton>
        <CdsButton variant="primary" loading={busy} onClick={submit}>
          {busy ? '创建中…' : '创建'}
        </CdsButton>
      </div>

      {results && (
        <Card style={{ marginTop: 16 }}>
          <div style={{ fontSize: 14, fontWeight: 600, marginBottom: 14 }}>应用结果</div>
          {results.length === 0 ? (
            <div style={{ fontSize: 13, color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>后端未返回任何结果（YAML 中可能没有有效文档）</div>
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
              {results.map((r, i) => {
                const failed = r.action === 'failed'
                return (
                  <div
                    key={i}
                    style={{
                      padding: '11px 14px',
                      borderRadius: 8,
                      background: failed ? 'var(--cds-tint-error)' : 'var(--cds-tint-success)',
                    }}
                  >
                    <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                      <Badge tone={failed ? 'error' : 'success'}>
                        {failed ? '失败' : r.action === 'created' ? '已创建' : '已更新'}
                      </Badge>
                      <Mono style={{ fontSize: 13, fontWeight: 600 }}>
                        {r.kind}/{r.name}
                      </Mono>
                      {r.namespace && <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>ns: {r.namespace}</Mono>}
                    </div>
                    {failed && r.error && (
                      <div style={{ marginTop: 7, fontSize: 12, fontWeight: 600, color: 'var(--cds-error)', fontFamily: MONO, lineHeight: 1.6, wordBreak: 'break-all' }}>
                        {r.error}
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
          )}
          {allOk && (
            <div style={{ display: 'flex', gap: 10, justifyContent: 'flex-end', marginTop: 14 }}>
              <CdsButton
                variant="secondary"
                onClick={() => {
                  setYamlText(buildTemplate(kind, ns))
                  setResults(null)
                }}
              >
                继续创建
              </CdsButton>
              <CdsButton variant="primary" onClick={() => navigate(back.to)}>
                返回{back.label}
              </CdsButton>
            </div>
          )}
        </Card>
      )}
    </div>
  )
}
