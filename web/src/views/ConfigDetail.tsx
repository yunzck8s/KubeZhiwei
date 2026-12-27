// ConfigMap/Secret 详情页 —— 还原 配置详情.dc.html。
// Secret 键值 Tab 默认只展示键名（脱敏）；点击眼睛图标经二次确认后调 getSecretValue
// 拉取全部键值明文，以抽屉展示（后端记审计日志）。YAML Tab 为只读合成脱敏视图，没有编辑/更新能力。
import { Suspense, lazy, useMemo, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import * as yaml from 'js-yaml'
import { ChevronLeft, ChevronRight, Copy, Eye, Lock, Minus, Plus } from 'lucide-react'
import { CdsButton, ConfirmationDialog, CopyButton, SegmentedControl, SkeletonBlock, useCdsConfirm } from '../components/ui'
import { Alert } from '../components/ui/alert'
import { Badge, type BadgeProps } from '../components/ui/badge'
import { Input } from '../components/ui/input'
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from '../components/ui/sheet'
import { SimpleTooltip } from '../components/ui/tooltip'
import { Textarea } from '../components/ui/textarea'
import { useMessage } from '../components/ui/use-message'
import { isReadonly } from '../api/auth'
import { useApp } from '../context/AppContext'
import { useOptionalAuth } from '../context/AuthContext'
import { useApi } from '../hooks/useApi'
import { copyTextToClipboard } from '../lib/clipboard'
import {
  getConfigMapDetail,
  updateConfigMap,
  deleteConfigMap,
  getConfigMaps,
  getSecretDetail,
  getSecretValue,
  updateSecret,
  deleteSecret,
  getSecrets,
  getDeployments,
  getStatefulSets,
  getDaemonSets,
  getEvents,
} from '../api/k8s'
import type { ConfigMap, SecretInfo, EventItem, ListResp } from '../api/types'
import { age } from '../lib/format'
import { Card, Dot, EmptyState, ErrorState, Loading, Mono, ReadonlyDisabled, Spinner, WriteOnly } from '../components/ui'
import { LIST_ROUTE_BY_KIND } from '../components/layout/nav'

// monaco 体积大，编辑器按需加载（独立 chunk，不拖累首屏与其他页面）
const YamlEditor = lazy(() => import('../components/YamlEditor'))

const MONO = "'JetBrains Mono', monospace"
const NAV_BTN = { width: 'var(--cds-h-control)', height: 'var(--cds-h-control)' }

type Kind = 'configmap' | 'secret'
type Tab = 'kv' | 'meta' | 'refs' | 'events' | 'yaml'

const KIND_LABEL: Record<Kind, string> = { configmap: 'ConfigMap', secret: 'Secret' }
// 资源类型 → Badge 色调（antd Tag 预设色 purple → neutral，warning → warning）
const KIND_TAG: Record<Kind, NonNullable<BadgeProps['tone']>> = { configmap: 'neutral', secret: 'warning' }

/* eslint-disable @typescript-eslint/no-explicit-any */
type Any = any

interface WorkloadRef {
  kind: 'Deployment' | 'StatefulSet' | 'DaemonSet'
  name: string
  via: string[]
}

// 扫描 Deployment/StatefulSet/DaemonSet 的 pod spec，找出引用了目标 ConfigMap/Secret 的负载。
// 字段路径与 WorkloadConfig.tsx 里表单解析用到的形状一致（envFrom/env/volumes）。
function scanRefs(items: Any[], k: WorkloadRef['kind'], targetKind: Kind, targetName: string): WorkloadRef[] {
  const out: WorkloadRef[] = []
  for (const wl of items) {
    const ps = wl?.spec?.template?.spec ?? {}
    const via = new Set<string>()
    const containers = [...(ps.initContainers ?? []), ...(ps.containers ?? [])]
    for (const c of containers) {
      for (const f of c.envFrom ?? []) {
        if (targetKind === 'configmap' && f.configMapRef?.name === targetName) via.add('envFrom')
        if (targetKind === 'secret' && f.secretRef?.name === targetName) via.add('envFrom')
      }
      for (const e of c.env ?? []) {
        if (targetKind === 'configmap' && e.valueFrom?.configMapKeyRef?.name === targetName) via.add('env')
        if (targetKind === 'secret' && e.valueFrom?.secretKeyRef?.name === targetName) via.add('env')
      }
    }
    for (const v of ps.volumes ?? []) {
      if (targetKind === 'configmap' && v.configMap?.name === targetName) via.add('volume')
      if (targetKind === 'secret' && v.secret?.secretName === targetName) via.add('volume')
    }
    if (via.size > 0) out.push({ kind: k, name: wl?.metadata?.name ?? '', via: [...via] })
  }
  return out
}

function fmtSize(n: number): string {
  return n < 1024 ? `${n} B` : `${(n / 1024).toFixed(1)} KB`
}

// Secret 只有脱敏元数据（无 value），合成一份标注了"已脱敏"的只读 YAML 供查看。
function buildSecretYaml(sec: SecretInfo): string {
  const synthetic = {
    apiVersion: 'v1',
    kind: 'Secret',
    metadata: {
      name: sec.name,
      namespace: sec.namespace,
      creationTimestamp: sec.creationTimestamp,
      labels: sec.labels ?? {},
      annotations: sec.annotations ?? {},
    },
    type: sec.type,
    data: Object.fromEntries(sec.keys.map((k) => [k, '<已脱敏，后端未提供值>'])),
  }
  try {
    return yaml.dump(synthetic)
  } catch {
    return JSON.stringify(synthetic, null, 2)
  }
}

export function ConfigDetailPage() {
  const { kind = 'configmap', namespace = '', name = '' } = useParams() as { kind: Kind; namespace: string; name: string }
  const navigate = useNavigate()
  const { cluster, refresh } = useApp()
  const auth = useOptionalAuth()
  const message = useMessage()
  const isSecret = kind === 'secret'
  const writePerm = isSecret ? 'secret.write' : 'configmap.write'
  const canReadSecretVal = auth?.me
    ? auth.canAccess('secret.value.read', { cluster, namespace, scopeLevel: 'namespace' })
    : !isReadonly()
  const canWriteRes = auth?.me
    ? auth.canAccess(writePerm, { cluster, namespace, scopeLevel: 'namespace' })
    : !isReadonly()
  const canEditKv = isSecret ? canWriteRes && canReadSecretVal : canWriteRes
  const confirm = useCdsConfirm()
  const kindLabel = KIND_LABEL[kind]

  const [tick, setTick] = useState(0)
  const [tab, setTab] = useState<Tab>('kv')
  const [busy, setBusy] = useState(false)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [editing, setEditing] = useState(false)
  const [editRows, setEditRows] = useState<{ k: string; v: string }[]>([])
  const [yamlDraft, setYamlDraft] = useState('')
  // Secret 明文查看：二次确认后拉取并抽屉展示，关闭抽屉即丢弃页面内明文副本
  const [secretValues, setSecretValues] = useState<Record<string, string> | null>(null)
  const [secretLoading, setSecretLoading] = useState(false)

  const routeKey = `${cluster}/${kind}/${namespace}/${name}`
  const [prevRouteKey, setPrevRouteKey] = useState(routeKey)
  if (prevRouteKey !== routeKey) {
    setPrevRouteKey(routeKey)
    setEditing(false)
    setEditRows([])
    setConfirmDelete(false)
    setSecretValues(null)
  }

  const detail = useApi<ConfigMap | SecretInfo>(
    () => (isSecret ? getSecretDetail(name, namespace, cluster) : getConfigMapDetail(name, namespace, cluster)),
    [kind, name, namespace, cluster, tick],
    { resetKey: routeKey },
  )
  // 关联工作负载 Tab 用（不加后端接口，前端扫描）；limit=500 避免默认分页截断漏检引用。
  const nsKey = `${cluster}/${namespace}`
  const deployments = useApi(() => getDeployments({ cluster, namespace }, '', 1, 500), [cluster, namespace, tick], { resetKey: nsKey })
  const statefulsets = useApi(() => getStatefulSets({ cluster, namespace }, '', 1, 500), [cluster, namespace, tick], { resetKey: nsKey })
  const daemonsets = useApi(() => getDaemonSets({ cluster, namespace }, '', 1, 500), [cluster, namespace, tick], { resetKey: nsKey })
  const events = useApi(() => getEvents({ cluster, namespace }, 200), [cluster, namespace, tick], { resetKey: nsKey })
  // 上一个/下一个：同命名空间、同 kind 的资源池
  const pool = useApi<ListResp<ConfigMap> | ListResp<SecretInfo>>(
    () => (isSecret ? getSecrets({ cluster, namespace }, '', 1, 500) : getConfigMaps({ cluster, namespace }, '', 1, 500)),
    [kind, cluster, namespace, tick],
    { resetKey: `${cluster}/${kind}/${namespace}` },
  )

  const cm = !isSecret ? (detail.data as ConfigMap | null) : null
  const sec = isSecret ? (detail.data as SecretInfo | null) : null
  const immutable = !!cm?.immutable

  const refs = useMemo(
    () => [
      ...scanRefs(deployments.data?.items ?? [], 'Deployment', kind, name),
      ...scanRefs(statefulsets.data?.items ?? [], 'StatefulSet', kind, name),
      ...scanRefs(daemonsets.data?.items ?? [], 'DaemonSet', kind, name),
    ],
    [deployments.data, statefulsets.data, daemonsets.data, kind, name],
  )

  const filteredEvents = useMemo(() => {
    const items = (events.data?.items ?? []) as EventItem[]
    return items.filter((e) => e.object === `${kindLabel}/${name}` || e.object?.includes(name))
  }, [events.data, name, kindLabel])

  const poolNames = useMemo(() => {
    const items = (pool.data?.items ?? []) as (ConfigMap | SecretInfo)[]
    return items
      .map((it) => (isSecret ? (it as SecretInfo).name : ((it as ConfigMap).metadata?.name ?? '')))
      .filter(Boolean)
      .sort((a, b) => a.localeCompare(b))
  }, [pool.data, isSecret])
  const idx = poolNames.indexOf(name)
  const prevName = idx > 0 ? poolNames[idx - 1] : null
  const nextName = idx >= 0 && idx < poolNames.length - 1 ? poolNames[idx + 1] : null

  // YAML 草稿：详情数据变化时在渲染期间重生成（与节点详情页同一模式，避免 effect 级联）
  const [detailSrc, setDetailSrc] = useState(detail.data)
  const baselineYaml = useMemo(() => {
    if (!detail.data) return ''
    if (isSecret) return buildSecretYaml(detail.data as SecretInfo)
    try {
      return yaml.dump(detail.data)
    } catch {
      return JSON.stringify(detail.data, null, 2)
    }
  }, [detail.data, isSecret])
  if (detail.data !== detailSrc) {
    setDetailSrc(detail.data)
    if (detail.data) {
      if (isSecret) {
        setYamlDraft(buildSecretYaml(detail.data as SecretInfo))
      } else {
        const d = detail.data as ConfigMap
        try {
          setYamlDraft(yaml.dump(d))
        } catch {
          setYamlDraft(JSON.stringify(d, null, 2))
        }
      }
    }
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
      setTick((t) => t + 1)
      refresh()
      return true
    } catch (e) {
      flash((e as Error).message, 'err')
      return false
    } finally {
      setBusy(false)
    }
  }

  const TABS: { key: Tab; label: string }[] = [
    { key: 'kv', label: isSecret ? '键值' : '键值数据' },
    { key: 'meta', label: '元数据' },
    { key: 'refs', label: '关联工作负载' },
    { key: 'events', label: '事件' },
    { key: 'yaml', label: 'YAML' },
  ]

  if (detail.loading && !detail.data) {
    return (
      <div className="cds-page-enter">
        <Crumb kind={kind} kindLabel={kindLabel} name={name} />
        <Card>
          <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
            <Badge tone={KIND_TAG[kind]}>{kindLabel}</Badge>
            <h1 style={{ margin: 0, fontSize: 20, fontWeight: 600, fontFamily: MONO, letterSpacing: '-0.02em', wordBreak: 'break-all' }}>{name}</h1>
            <CopyButton text={name} size="xs" />
          </div>
          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 7, marginTop: 11 }}>
            <Chip k="命名空间" v={namespace} />
          </div>
          <div style={{ marginTop: 18 }}>
            <SegmentedControl<Tab>
              value={tab}
              onChange={(k) => setTab(k)}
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
  if (!detail.data) return <EmptyState title="资源不存在" />

  const dataEntries = !isSecret ? Object.entries(cm?.data ?? {}) : []
  const keyCount = isSecret ? (sec?.keys.length ?? 0) : dataEntries.length
  const totalSize = dataEntries.reduce((a, [, v]) => a + v.length, 0)
  const labels = isSecret ? (sec?.labels ?? {}) : (cm?.metadata?.labels ?? {})
  const annotations = isSecret ? (sec?.annotations ?? {}) : (cm?.metadata?.annotations ?? {})
  const creationTimestamp = isSecret ? sec?.creationTimestamp : cm?.metadata?.creationTimestamp

  // 退出编辑：丢弃页面内的键值草稿（Secret 草稿是明文，不留在 state 里）
  function stopEdit() {
    setEditing(false)
    setEditRows([])
  }
  async function startEdit() {
    if (isSecret) {
      setSecretLoading(true)
      try {
        const vals = await getSecretValue(name, namespace, cluster)
        setEditRows(Object.entries(vals).map(([k, v]) => ({ k, v })))
        setEditing(true)
        setTab('kv')
      } catch (e) {
        flash((e as Error).message, 'err')
      } finally {
        setSecretLoading(false)
      }
      return
    }
    setEditRows(dataEntries.map(([k, v]) => ({ k, v })))
    setEditing(true)
    setTab('kv')
  }
  async function saveEdit() {
    const data: Record<string, string> = {}
    for (const row of editRows) if (row.k.trim()) data[row.k.trim()] = row.v
    if (isSecret) {
      const ok = await run(() => updateSecret(name, namespace, data, cluster), 'Secret 键值已保存')
      if (ok) stopEdit()
      return
    }
    if (!cm) return
    const clone: ConfigMap = structuredClone(cm)
    clone.data = data
    const ok = await run(() => updateConfigMap(namespace, JSON.stringify(clone), cluster), '键值已保存')
    if (ok) stopEdit()
  }
  function saveYaml() {
    let parsed: unknown
    try {
      parsed = yaml.load(yamlDraft)
    } catch (e) {
      flash(`YAML 解析失败：${(e as Error).message}`, 'err')
      return
    }
    if (!parsed || typeof parsed !== 'object') {
      flash('YAML 内容无效', 'err')
      return
    }
    void run(() => updateConfigMap(namespace, JSON.stringify(parsed), cluster), '已保存并应用 YAML')
  }
  function resetYaml() {
    if (!cm) return
    try {
      setYamlDraft(yaml.dump(cm))
    } catch {
      setYamlDraft(JSON.stringify(cm, null, 2))
    }
  }

  // Secret 明文查看：二次确认（提示审计）→ 拉取全部键值 → 抽屉展示；失败 message 透出后端错误
  function revealSecret() {
    confirm({
      title: `查看 Secret 明文 · ${namespace}/${name}`,
      description: '将以明文拉取该 Secret 的全部键值。此操作将被后端审计日志记录，确认继续？',
      confirmLabel: '确认查看明文',
      cancelLabel: '取消',
      onConfirm: async () => {
        setSecretLoading(true)
        try {
          setSecretValues(await getSecretValue(name, namespace, cluster))
        } catch (e) {
          flash((e as Error).message, 'err')
        } finally {
          setSecretLoading(false)
        }
      },
    })
  }

  return (
    <div className="cds-page-enter">
      <Crumb kind={kind} kindLabel={kindLabel} name={name} />

      <Card>
        <div style={{ display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between', gap: 16, flexWrap: 'wrap' }}>
          <div style={{ minWidth: 0 }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
              <Badge tone={KIND_TAG[kind]}>{kindLabel}</Badge>
              <h1 style={{ margin: 0, fontSize: 20, fontWeight: 600, fontFamily: MONO, letterSpacing: '-0.02em', wordBreak: 'break-all' }}>{name}</h1>
              <CopyButton text={name} size="xs" />
              {!isSecret && immutable && (
                <Badge tone="interact" icon={<Lock size={12} aria-hidden="true" />}>immutable</Badge>
              )}
              {isSecret && sec?.type && (
                <Badge tone="warning" style={{ fontFamily: MONO }}>{sec.type}</Badge>
              )}
            </div>
            <div style={{ display: 'flex', flexWrap: 'wrap', gap: 7, marginTop: 11 }}>
              <Chip k="命名空间" v={namespace} />
              <Chip k="键" v={`${keyCount} 个`} />
              {!isSecret && <Chip k="大小" v={fmtSize(totalSize)} />}
              <Chip k="引用" v={`${refs.length} 个负载`} />
              <Chip k="创建" v={age(creationTimestamp)} />
            </div>
          </div>
          <div style={{ display: 'flex', gap: 9, flex: 'none', alignItems: 'center' }}>
            <SimpleTooltip title="上一个">
              <CdsButton variant="secondary" size="icon" aria-label="上一个" icon={<ChevronLeft size={14} aria-hidden="true" />} disabled={!prevName || undefined} style={NAV_BTN} onClick={() => prevName && navigate(`/config/${kind}/${namespace}/${encodeURIComponent(prevName)}`)} />
            </SimpleTooltip>
            <SimpleTooltip title="下一个">
              <CdsButton variant="secondary" size="icon" aria-label="下一个" icon={<ChevronRight size={14} aria-hidden="true" />} disabled={!nextName || undefined} style={NAV_BTN} onClick={() => nextName && navigate(`/config/${kind}/${namespace}/${encodeURIComponent(nextName)}`)} />
            </SimpleTooltip>
            <WriteOnly perm={writePerm} cluster={cluster} namespace={namespace} scopeLevel="namespace">
              <CdsButton variant="danger" disabled={busy} onClick={() => setConfirmDelete(true)}>删除</CdsButton>
              {(!immutable || isSecret) && !editing && canEditKv && (
                <CdsButton variant="primary" loading={secretLoading} disabled={busy || secretLoading} onClick={() => void startEdit()}>编辑键值</CdsButton>
              )}
            </WriteOnly>
          </div>
        </div>

        <div style={{ marginTop: 18 }}>
          <SegmentedControl<Tab>
            value={tab}
            onChange={(k) => setTab(k)}
            options={TABS.map((t) => ({ value: t.key, label: t.label }))}
          />
        </div>
      </Card>

      <div style={{ height: 16 }} />

      <Card>
        {tab === 'kv' && (!isSecret || editing) && (
          <ConfigMapKvTab
            entries={dataEntries}
            editing={editing}
            editRows={editRows}
            setEditRows={setEditRows}
            busy={busy}
            onCancel={stopEdit}
            onSave={saveEdit}
            flash={flash}
          />
        )}
        {tab === 'kv' && isSecret && !editing && <SecretKvTab keys={sec?.keys ?? []} loading={secretLoading} cluster={cluster} namespace={namespace} onReveal={revealSecret} />}
        {tab === 'meta' && <MetaTab labels={labels} annotations={annotations} />}
        {tab === 'refs' && (
          <RefsTab
            refs={refs}
            kindLabel={kindLabel}
            loading={(deployments.loading && !deployments.data) || (statefulsets.loading && !statefulsets.data) || (daemonsets.loading && !daemonsets.data)}
          />
        )}
        {tab === 'events' && <EventsTab events={filteredEvents} loading={events.loading && !events.data} />}
        {tab === 'yaml' &&
          (isSecret ? (
            <SecretYamlTab yamlText={yamlDraft} />
          ) : (
            <ConfigMapYamlTab draft={yamlDraft} baseline={baselineYaml} filename={`${name}.yaml`} cluster={cluster} namespace={namespace} setDraft={setYamlDraft} busy={busy} immutable={immutable} onReset={resetYaml} onSave={saveYaml} />
          ))}
      </Card>

      <ConfirmationDialog
        open={confirmDelete}
        title={`删除 ${kindLabel}`}
        size="sm"
        onClose={() => setConfirmDelete(false)}
        onConfirm={async () => {
          setConfirmDelete(false)
          const ok = await run(() => (isSecret ? deleteSecret(name, namespace, cluster) : deleteConfigMap(name, namespace, cluster)), `已删除 ${name}`)
          if (ok) navigate(LIST_ROUTE_BY_KIND[kind])
        }}
        confirmLabel="删除"
        cancelLabel="取消"
        variant="danger"
        confirmLoading={busy}
      >
        <div style={{ fontSize: 13, color: 'var(--cds-text-tertiary)', fontWeight: 600, marginBottom: 10 }}>
          此操作不可撤销，引用它的工作负载可能受影响
        </div>
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, padding: '9px 13px', background: 'var(--cds-tint-error)', borderRadius: 8 }}>
          <Mono style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-error)', flex: 1 }}>{name}</Mono>
          <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{namespace}</Mono>
        </div>
      </ConfirmationDialog>

      {/* Secret 明文抽屉：每行 键名 + 明文值 + 复制；二进制值为 base64 原文，原样展示 */}
      {secretValues && (
        <Sheet open onOpenChange={(o) => { if (!o) setSecretValues(null) }}>
          <SheetContent width={560}>
          <SheetHeader>
            <SheetTitle>Secret 明文</SheetTitle>
            <div style={{ fontSize: 12, fontWeight: 400, color: 'var(--cds-text-tertiary)' }}>
              {namespace}/{name} · {Object.keys(secretValues).length} 个键
            </div>
          </SheetHeader>
          <SheetBody>
          <Alert
            tone="warning"
            showIcon
            title="以下为明文值，请注意遮挡；关闭抽屉即清除页面内的明文副本。"
            className="mb-3.5"
          />
          {Object.keys(secretValues).length === 0 ? (
            <EmptyState title="该 Secret 无任何键值" />
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
              {Object.entries(secretValues).map(([k, v]) => (
                <div key={k} style={{ background: 'var(--cds-surface-3)', borderRadius: 8, overflow: 'hidden' }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8, padding: '10px 14px', borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
                    <Mono style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-warning)', wordBreak: 'break-all' }}>{k}</Mono>
                    <CdsButton
                      size="xs"
                      variant="secondary"
                      icon={<Copy size={14} aria-hidden="true" />}
                      style={{ marginLeft: 'auto', flex: 'none' }}
                      onClick={() => {
                        void copyTextToClipboard(v).then((ok) => {
                          flash(ok ? `已复制 ${k}` : '复制失败，请检查剪贴板权限', ok ? 'ok' : 'err')
                        })
                      }}
                    >
                      复制
                    </CdsButton>
                  </div>
                  <pre style={{ margin: 0, padding: '12px 14px', fontFamily: MONO, fontSize: 12, lineHeight: 1.65, color: 'var(--cds-text-secondary)', whiteSpace: 'pre-wrap', wordBreak: 'break-all', maxHeight: 300, overflowY: 'auto' }}>{v}</pre>
                </div>
              ))}
            </div>
          )}
          </SheetBody>
          </SheetContent>
        </Sheet>
      )}
    </div>
  )
}

function ConfigMapKvTab({
  entries,
  editing,
  editRows,
  setEditRows,
  busy,
  onCancel,
  onSave,
  flash,
}: {
  entries: [string, string][]
  editing: boolean
  editRows: { k: string; v: string }[]
  setEditRows: (rows: { k: string; v: string }[]) => void
  busy: boolean
  onCancel: () => void
  onSave: () => void
  flash: (msg: string, tone: 'ok' | 'err') => void
}) {
  if (!editing) {
    if (entries.length === 0) return <EmptyState title="无键值数据" />
    return (
      <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
        {entries.map(([k, v]) => (
          <div key={k} style={{ background: 'var(--cds-surface-3)', borderRadius: 8, overflow: 'hidden' }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, padding: '11px 16px', borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
              <Mono style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-series-purple)' }}>{k}</Mono>
              <span style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', fontWeight: 400 }}>{fmtSize(v.length)} · {v.split('\n').length} 行</span>
              <CdsButton
                size="xs"
                variant="secondary"
                icon={<Copy size={14} aria-hidden="true" />}
                style={{ marginLeft: 'auto' }}
                onClick={() => {
                  void copyTextToClipboard(v).then((ok) => {
                    flash(ok ? `已复制 ${k}` : '复制失败，请检查剪贴板权限', ok ? 'ok' : 'err')
                  })
                }}
              >
                复制
              </CdsButton>
            </div>
            <pre style={{ margin: 0, padding: '14px 16px', fontFamily: MONO, fontSize: 12, lineHeight: 1.65, color: 'var(--cds-text-secondary)', whiteSpace: 'pre-wrap', wordBreak: 'break-all', maxHeight: 340, overflowY: 'auto' }}>{v}</pre>
          </div>
        ))}
      </div>
    )
  }

  return (
    <div>
      <Alert
        tone="warning"
        showIcon
        className="mb-3.5"
        title="编辑模式 — 保存将直接应用到集群"
        action={
          <div className="flex items-center gap-2">
            <CdsButton size="sm" variant="secondary" onClick={onCancel}>取消</CdsButton>
            <CdsButton size="sm" variant="primary" disabled={busy} onClick={onSave}>保存修改</CdsButton>
          </div>
        }
      />
      <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
        {editRows.map((row, i) => (
          <div key={i} style={{ background: 'var(--cds-surface-1)', borderRadius: 8, padding: 14 }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 9 }}>
              <Input
                value={row.k}
                onValueChange={(v) => setEditRows(editRows.map((r, j) => (j === i ? { ...r, k: v } : r)))}
                placeholder="键名"
                aria-label={`键名 ${i + 1}`}
                autoComplete="off"
                spellCheck={false}
                style={{ flex: 1, fontFamily: MONO, fontWeight: 600 }}
              />
              <CdsButton
                variant="secondary"
                size="icon"
                aria-label={`移除该键值行 ${i + 1}`}
                icon={<Minus size={14} aria-hidden="true" />}
                onClick={() => setEditRows(editRows.filter((_, j) => j !== i))}
                style={{ flex: 'none', width: 'var(--cds-h-control)', height: 'var(--cds-h-control)' }}
              />
            </div>
            <Textarea
              value={row.v}
              onChange={(e) => setEditRows(editRows.map((r, j) => (j === i ? { ...r, v: e.target.value } : r)))}
              aria-label={`键值 ${i + 1}`}
              autoComplete="off"
              spellCheck={false}
              autoSize={{ minRows: 3 }}
              className="resize-none"
              style={{ fontFamily: MONO, fontSize: 12, lineHeight: 1.6 }}
            />
          </div>
        ))}
      </div>
      <CdsButton
        variant="outline"
        icon={<Plus size={14} aria-hidden="true" />}
        onClick={() => setEditRows([...editRows, { k: '', v: '' }])}
        style={{ marginTop: 12 }}
      >
        添加键
      </CdsButton>
    </div>
  )
}

function SecretKvTab({ keys, loading, cluster, namespace, onReveal }: { keys: string[]; loading: boolean; cluster: string; namespace: string; onReveal: () => void }) {
  return (
    <div>
      <Alert
        tone="warning"
        showIcon
        className="mb-3.5"
        title="出于安全默认仅展示键名（已脱敏）。点击右侧眼睛图标可查看全部键值明文，该操作将被后端审计日志记录。"
      />
      {keys.length === 0 ? (
        <EmptyState title="无键" />
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
          {keys.map((k) => (
            <div key={k} style={{ background: 'var(--cds-surface-3)', borderRadius: 8, display: 'flex', alignItems: 'center', gap: 8, padding: '11px 16px' }}>
              <Mono style={{ fontSize: 13, fontWeight: 600, flex: 1, wordBreak: 'break-all' }}>{k}</Mono>
              <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>••••••••</Mono>
              <WriteOnly perm="secret.value.read" cluster={cluster} namespace={namespace} scopeLevel="namespace">
                <SimpleTooltip title="查看明文（操作将被审计）">
                  <CdsButton
                    size="xs"
                    variant="secondary"
                    icon={<Eye size={14} aria-hidden="true" />}
                    loading={loading}
                    disabled={loading}
                    aria-label="查看明文（操作将被审计）"
                    onClick={onReveal}
                    style={{ flex: 'none' }}
                  />
                </SimpleTooltip>
              </WriteOnly>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

function MetaTab({ labels, annotations }: { labels: Record<string, string>; annotations: Record<string, string> }) {
  const labelEntries = Object.entries(labels)
  const annoEntries = Object.entries(annotations)
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
      <div>
        <SectionTitle>标签 Labels</SectionTitle>
        <div style={{ display: 'flex', flexWrap: 'wrap', gap: 7 }}>
          {labelEntries.map(([k, v]) => (
            <Badge key={k} tone="info" style={{ fontFamily: MONO, whiteSpace: 'normal', wordBreak: 'break-all', height: 'auto' }}>{k}={v}</Badge>
          ))}
          {labelEntries.length === 0 && <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>无标签</span>}
        </div>
      </div>
      <div>
        <SectionTitle>注解 Annotations</SectionTitle>
        <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
          {annoEntries.map(([k, v]) => (
            <div key={k} style={{ display: 'flex', gap: 12, padding: '9px 12px', background: 'var(--cds-surface-3)', borderRadius: 8 }}>
              <Mono style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-series-purple)', flex: 'none', maxWidth: 280, wordBreak: 'break-all' }}>{k}</Mono>
              <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)', wordBreak: 'break-all' }}>{v}</Mono>
            </div>
          ))}
          {annoEntries.length === 0 && <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>无注解</span>}
        </div>
      </div>
    </div>
  )
}

function RefsTab({ refs, kindLabel, loading }: { refs: WorkloadRef[]; kindLabel: string; loading: boolean }) {
  if (loading) return <Loading />
  if (refs.length === 0) return <EmptyState title={`当前没有工作负载引用此${kindLabel}`} />
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
      {refs.map((r) => (
        <div key={`${r.kind}/${r.name}`} style={{ display: 'flex', alignItems: 'center', gap: 12, padding: '11px 14px', background: 'var(--cds-surface-3)', borderRadius: 8 }}>
          <Dot color="var(--cds-success)" />
          <Badge>{r.kind}</Badge>
          <Mono style={{ fontSize: 13, fontWeight: 600, flex: 1 }}>{r.name}</Mono>
          {r.via.map((v) => (
            <Badge key={v}>{v}</Badge>
          ))}
        </div>
      ))}
    </div>
  )
}

function EventsTab({ events, loading }: { events: EventItem[]; loading: boolean }) {
  if (loading) return <Loading />
  if (events.length === 0) return <EmptyState title="暂无相关事件" />
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
      {events.map((e, i) => {
        const warn = e.type === 'Warning'
        return (
          <div key={i} style={{ display: 'flex', alignItems: 'flex-start', gap: 12, padding: '13px 4px', borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
            <Dot color={warn ? 'var(--cds-warning)' : 'var(--cds-success)'} />
            <div style={{ flex: 1, minWidth: 0 }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: 9 }}>
                <span style={{ fontSize: 13, fontWeight: 600 }}>{e.reason}</span>
                <Badge>×{e.count}</Badge>
              </div>
              <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 400, marginTop: 3 }}>{e.message}</div>
            </div>
            <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 400, flex: 'none' }}>{age(e.lastTimestamp)}</span>
          </div>
        )
      })}
    </div>
  )
}

function ConfigMapYamlTab({
  draft,
  baseline,
  filename,
  cluster,
  namespace,
  setDraft,
  busy,
  immutable,
  onReset,
  onSave,
}: {
  draft: string
  baseline: string
  filename: string
  cluster: string
  namespace: string
  setDraft: (s: string) => void
  busy: boolean
  immutable: boolean
  onReset: () => void
  onSave: () => void
}) {
  return (
    <div>
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 12, gap: 12, flexWrap: 'wrap' }}>
        <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-secondary)' }}>YAML {immutable ? '（immutable，只读）' : '编辑'}</span>
        {!immutable && (
          <WriteOnly perm="configmap.write" cluster={cluster} namespace={namespace} scopeLevel="namespace">
            <Badge tone="warning">保存后将直接应用到集群</Badge>
          </WriteOnly>
        )}
      </div>
      <div style={{ borderRadius: 8, overflow: 'hidden' }}>
        <Suspense fallback={<EditorFallback height={460} />}>
          <ReadonlyDisabled perm="configmap.write" cluster={cluster} namespace={namespace} scopeLevel="namespace">
            <YamlEditor value={draft} originalValue={baseline} filename={filename} onChange={setDraft} readOnly={immutable} height={460} />
          </ReadonlyDisabled>
        </Suspense>
      </div>
      {!immutable && (
        <WriteOnly perm="configmap.write" cluster={cluster} namespace={namespace} scopeLevel="namespace">
          <div style={{ display: 'flex', gap: 8, marginTop: 12 }}>
            <CdsButton variant="primary" disabled={busy} onClick={onSave}>保存 YAML</CdsButton>
            <CdsButton variant="secondary" onClick={onReset}>重置</CdsButton>
          </div>
        </WriteOnly>
      )}
    </div>
  )
}

function SecretYamlTab({ yamlText }: { yamlText: string }) {
  return (
    <div>
      <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 600, marginBottom: 10 }}>（Secret 只读 · 值为脱敏占位，明文可在「键值」Tab 查看）</div>
      <div style={{ borderRadius: 8, overflow: 'hidden' }}>
        <Suspense fallback={<EditorFallback height={460} />}>
          <YamlEditor value={yamlText} readOnly height={460} />
        </Suspense>
      </div>
    </div>
  )
}

// 编辑器异步加载期间的占位（与同高 Spinner）
function EditorFallback({ height }: { height: number }) {
  return (
    <div style={{ height, display: 'flex', alignItems: 'center', justifyContent: 'center', background: 'var(--cds-surface-3)' }}>
      <Spinner size={26} />
    </div>
  )
}

function Chip({ k, v }: { k: string; v: string }) {
  return (
    <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6, fontSize: 12, fontWeight: 600, color: 'var(--cds-text-secondary)', background: 'var(--cds-surface-3)', padding: '4px 11px', borderRadius: 8 }}>
      <span style={{ fontWeight: 500, color: 'var(--cds-text-tertiary)' }}>{k}</span>
      <Mono>{v}</Mono>
    </span>
  )
}

function SectionTitle({ children }: { children: React.ReactNode }) {
  return <div style={{ fontSize: 13, fontWeight: 600, marginBottom: 10 }}>{children}</div>
}

// 面包屑：配置与密钥 / 类型 / 名称。第一项回到对应列表页
function Crumb({ kind, kindLabel, name }: { kind: Kind; kindLabel: string; name: string }) {
  return (
    <div style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 13, fontWeight: 600, color: 'var(--cds-text-tertiary)', marginBottom: 14 }}>
      <Link
        to={LIST_ROUTE_BY_KIND[kind]}
        className="cds-link [--cds-link-color:var(--cds-interact-text)] [--cds-link-hover-color:var(--cds-interact-hover)]"
      >
        配置与密钥
      </Link>
      <span>/</span>
      <span>{kindLabel}</span>
      <span>/</span>
      <Mono>{name}</Mono>
    </div>
  )
}
