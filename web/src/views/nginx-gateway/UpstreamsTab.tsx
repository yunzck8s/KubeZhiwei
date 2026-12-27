import { useMemo, useState } from 'react'
import { Plus } from 'lucide-react'
import { useApi } from '../../hooks/useApi'
import { getServices } from '../../api/k8s'
import type { Service } from '../../api/types'
import type { NginxSiteConfig, NginxUpstreamConfig } from '../../api/nginxGateway'
import { CdsButton, ConfirmationDialog, EmptyState, MiddleEllipsisMono, Mono, ReadonlyDisabled, WriteOnly } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { Combobox } from '../../components/ui/combobox'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Input } from '../../components/ui/input'
import { NumberInput } from '../../components/ui/number-input'
import { Pagination } from '../../components/ui/pagination'
import { Select } from '../../components/ui/select'
import { Sheet, SheetBody, SheetContent, SheetFooter, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { Switch } from '../../components/ui/switch'
import { useMessage } from '../../components/ui/use-message'
import { ACTION_WIDTH, ListCard, NAME_MIN_WIDTH, ResourceToolbar, RowActions } from '../../components/list'
import type { RowAction } from '../../components/list'
import { paginateClient } from '../../lib/clientPaging'
import { FieldRow } from './FieldRow'

export interface UpstreamsTabProps {
  cluster: string
  namespace: string
  upstreams: NginxUpstreamConfig[]
  sites: NginxSiteConfig[]
  onChange: (nextUpstreams: NginxUpstreamConfig[]) => void
  onPreviewApply: () => void
  hasUnsavedChanges?: boolean
}

const LB_LABELS: Record<string, string> = {
  round_robin: '轮询 (round_robin)',
  least_conn: '最少连接 (least_conn)',
  ip_hash: 'IP 哈希 (ip_hash)',
}

const EMPTY_UPSTREAM: NginxUpstreamConfig = {
  name: '', service: '', namespace: '', port: 80, selector: '', zone_size: '64k',
  lb_method: 'round_robin', max_fails: 3, fail_timeout: '10s',
  keepalive: { connections: 32, requests: 1000, timeout: '60s' },
}

export function UpstreamsTab({
  cluster, namespace, upstreams, sites, onChange, onPreviewApply, hasUnsavedChanges,
}: UpstreamsTabProps) {
  const message = useMessage()
  const [keyword, setKeyword] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(10)
  const [drawerOpen, setDrawerOpen] = useState(false)
  const [editingIdx, setEditingIdx] = useState<number | null>(null)
  const [draft, setDraft] = useState<NginxUpstreamConfig>({ ...EMPTY_UPSTREAM, namespace })
  const [allNsServices, setAllNsServices] = useState(false)
  const [selectedSvc, setSelectedSvc] = useState<string | undefined>(undefined)
  const [deleteTarget, setDeleteTarget] = useState<NginxUpstreamConfig | null>(null)

  const envKey = `${cluster}/${namespace}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey); setKeyword(''); setPage(1); setDrawerOpen(false); setDeleteTarget(null); setSelectedSvc(undefined)
  }

  const servicesApi = useApi(
    () => getServices({ cluster, namespace: allNsServices ? undefined : namespace }, '', 1, 0),
    [cluster, namespace, allNsServices],
    { enabled: drawerOpen, resetKey: `${cluster}/${allNsServices ? '*' : namespace}` },
  )
  const svcList = useMemo(() => (servicesApi.data?.items ?? []) as Service[], [servicesApi.data])

  const siteRefMap = useMemo(() => {
    const map = new Map<string, string[]>()
    const add = (up: string, siteName: string) => {
      const list = map.get(up) ?? []
      if (!list.includes(siteName)) list.push(siteName)
      map.set(up, list)
    }
    for (const s of sites) {
      if (s.default_locations) { add('backend', s.name); add('onlyoffice', s.name) }
      for (const loc of s.locations ?? []) {
        if (loc.target_type === 'upstream' && loc.upstream_name) add(loc.upstream_name, s.name)
      }
    }
    return map
  }, [sites])

  const filtered = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    if (!q) return upstreams
    return upstreams.filter((u) => [u.name, u.service, u.namespace, String(u.port), u.selector ?? ''].join(' ').toLowerCase().includes(q))
  }, [upstreams, keyword])

  const paged = paginateClient(filtered, page, pageSize)
  if (paged.page !== page) setPage(paged.page)

  function openCreate() {
    setEditingIdx(null)
    setSelectedSvc(undefined)
    setDraft({ ...EMPTY_UPSTREAM, namespace, keepalive: { connections: 32, requests: 1000, timeout: '60s' } })
    setDrawerOpen(true)
  }

  function openEdit(u: NginxUpstreamConfig) {
    const idx = upstreams.findIndex((item) => item.name === u.name)
    setEditingIdx(idx >= 0 ? idx : null)
    setSelectedSvc(u.service && u.namespace ? `${u.namespace}/${u.service}` : undefined)
    setDraft({
      ...EMPTY_UPSTREAM, ...u,
      keepalive: { connections: u.keepalive?.connections ?? 32, requests: u.keepalive?.requests ?? 1000, timeout: u.keepalive?.timeout ?? '60s' },
    })
    setDrawerOpen(true)
  }

  function handleSelectService(val: string) {
    setSelectedSvc(val)
    const [svcNs, svcName] = val.split('/')
    const hit = svcList.find((s) => s.metadata?.namespace === svcNs && s.metadata?.name === svcName)
    if (!hit) return
    const firstPort = hit.spec?.ports?.[0]?.port ?? 80
    const selEntries = Object.entries(hit.spec?.selector ?? {})
    const selectorStr = hit.spec?.clusterIP === 'None' && selEntries.length > 0 ? selEntries.map(([k, v]) => `${k}=${v}`).join(',') : ''
    setDraft((prev) => ({
      ...prev, name: prev.name || svcName, service: svcName, namespace: svcNs, port: firstPort, selector: selectorStr,
    }))
  }

  function handleSaveDraft() {
    const name = draft.name.trim()
    if (!/^[a-zA-Z0-9_-]+$/.test(name)) return void message.error('Upstream 名称仅支持字母、数字、下划线与短横线')
    if (!draft.service.trim() || !draft.namespace.trim() || !draft.port) return void message.error('请填写完整目标 Service、命名空间与端口')
    if (upstreams.some((u, idx) => u.name === name && idx !== editingIdx)) return void message.error(`Upstream「${name}」已存在`)
    const normalized: NginxUpstreamConfig = {
      ...draft, name, service: draft.service.trim(), namespace: draft.namespace.trim(),
      selector: draft.selector?.trim() || undefined, zone_size: draft.zone_size?.trim() || '64k', fail_timeout: draft.fail_timeout?.trim() || '10s',
    }
    const next = [...upstreams]
    if (editingIdx !== null) next[editingIdx] = normalized
    else next.push(normalized)
    onChange(next); setDrawerOpen(false)
    message.success('已更新 Upstream 草稿，请点击「预览并应用」下发配置')
  }

  function confirmDelete() {
    if (!deleteTarget) return
    onChange(upstreams.filter((u) => u.name !== deleteTarget.name))
    setDeleteTarget(null)
    message.success(`已从草稿移除 Upstream「${deleteTarget.name}」，请预览并应用`)
  }

  const columns: DataColumn<NginxUpstreamConfig>[] = [
    {
      key: 'name',
      title: 'Upstream 名称',
      minWidth: NAME_MIN_WIDTH,
      render: (_, r) => (
        <MiddleEllipsisMono text={r.name} copyable style={{ fontWeight: 'var(--cds-wght-semibold)', color: 'var(--cds-interact-text)' }} />
      ),
    },
    {
      key: 'target',
      title: '目标服务 (Service:Port)',
      width: 260,
      render: (_, r) => (
        <div className="flex flex-col gap-[3px]">
          <Mono style={{ fontSize: 'var(--cds-font-size-footnote)' }}>{`${r.service}.${r.namespace}:${r.port}`}</Mono>
          {r.selector && <Badge size="sm" className="w-fit">Headless: {r.selector}</Badge>}
        </div>
      ),
    },
    {
      key: 'lb',
      title: '负载均衡',
      width: 170,
      render: (_, r) => <span className="text-footnote text-ink-secondary">{LB_LABELS[r.lb_method || 'round_robin'] ?? r.lb_method}</span>,
    },
    {
      key: 'keepalive',
      title: 'Keepalive 长连接',
      width: 185,
      render: (_, r) => (
        <span className="text-footnote tabular-nums text-ink-secondary">
          {`${r.keepalive?.connections ?? 32} 连接 · ${r.keepalive?.requests ?? 1000} req · ${r.keepalive?.timeout ?? '60s'}`}
        </span>
      ),
    },
    {
      key: 'breaker',
      title: '熔断 / Zone',
      width: 180,
      render: (_, r) => (
        <span className="text-footnote tabular-nums text-ink-secondary">
          {`max_fails=${r.max_fails ?? 3} / ${r.fail_timeout ?? '10s'} · ${r.zone_size ?? '64k'}`}
        </span>
      ),
    },
    {
      key: 'refs',
      title: '引用站点',
      width: 140,
      render: (_, r) => {
        const refs = siteRefMap.get(r.name) ?? []
        return refs.length > 0
          ? <div className="flex flex-wrap gap-1">{refs.map((s) => <Badge key={s} tone="interact">{s}</Badge>)}</div>
          : <span className="text-footnote text-ink-muted">未引用</span>
      },
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      render: (_, r) => {
        const actions: RowAction[] = [
          { key: 'detail', label: '查看 / 编辑', onClick: () => openEdit(r) },
          'divider',
          { key: 'delete', label: '删除 Upstream', danger: true, perm: 'helm.write', scopeLevel: 'namespace', onClick: () => setDeleteTarget(r) },
        ]
        return <RowActions cluster={cluster} namespace={namespace} items={actions} />
      },
    },
  ]

  const deleteRefs = deleteTarget ? (siteRefMap.get(deleteTarget.name) ?? []) : []
  const patchKeepalive = (patch: Partial<NonNullable<NginxUpstreamConfig['keepalive']>>) =>
    setDraft({ ...draft, keepalive: { connections: draft.keepalive?.connections ?? 32, requests: draft.keepalive?.requests ?? 1000, timeout: draft.keepalive?.timeout ?? '60s', ...patch } })

  return (
    <>
      <ListCard>
        <ResourceToolbar
          title="Upstream 后端组"
          badge={<Badge className="tabular-nums">{upstreams.length}</Badge>}
          search={keyword}
          onSearchChange={(v) => { setKeyword(v); setPage(1) }}
          searchPlaceholder="搜索 Upstream / Service / 命名空间…"
          cluster={cluster}
          namespace={namespace}
          extraRight={
            <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
              <div className="flex items-center gap-2">
                <CdsButton variant="tinted" icon={<Plus size="1em" />} onClick={openCreate}>新增 Upstream</CdsButton>
                <CdsButton variant="primary" disabled={!hasUnsavedChanges || undefined} onClick={onPreviewApply}>预览并应用</CdsButton>
              </div>
            </WriteOnly>
          }
        />
        {filtered.length === 0 ? (
          <EmptyState variant="cluster" title="暂无 Upstream 定义" hint="点击「新增 Upstream」关联集群 Service 作为站点反向代理后端" />
        ) : (
          <DataTable<NginxUpstreamConfig> rowKey="name" columns={columns} data={paged.items} pagination={false} size="small" tableLayout="fixed" scroll={{ x: 1215 }} />
        )}
        {filtered.length > pageSize && (
          <div className="flex justify-end px-4 py-2.5" style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
            <Pagination current={paged.page} pageSize={pageSize} total={paged.total} showSizeChanger onChange={(p, ps) => { setPage(p); setPageSize(ps) }} />
          </div>
        )}
      </ListCard>

      <Sheet open={drawerOpen} onOpenChange={setDrawerOpen}>
        <SheetContent width={540}>
          <SheetHeader>
            <SheetTitle>{editingIdx !== null ? `编辑 Upstream · ${draft.name}` : '新增 Upstream'}</SheetTitle>
          </SheetHeader>
          <SheetBody>
            <ReadonlyDisabled perm="helm.write" cluster={cluster} namespace={namespace} scopeLevel="namespace">
              <div className="flex flex-col gap-3.5">
                <div className="cds-subcard px-3.5 py-3">
                  <div className="mb-2 flex items-center justify-between">
                    <span className="text-footnote font-semibold text-ink-secondary">从集群 Service 快速选择（自动填充服务名与端口）</span>
                    <label className="flex items-center gap-1.5"><span className="text-footnote text-ink-tertiary">全集群</span><Switch size="sm" checked={allNsServices} onCheckedChange={setAllNsServices} /></label>
                  </div>
                  <Combobox
                    allowClear
                    loading={servicesApi.loading}
                    placeholder="搜索并选择集群 Service…"
                    aria-label="选择集群 Service"
                    value={selectedSvc ?? null}
                    onValueChange={(val) => {
                      if (typeof val === 'string') handleSelectService(val)
                      else setSelectedSvc(undefined)
                    }}
                    options={svcList.map((s) => {
                      const sNs = s.metadata?.namespace ?? ''; const sName = s.metadata?.name ?? ''
                      const ports = (s.spec?.ports ?? []).map((p) => p.port).join(',')
                      return { value: `${sNs}/${sName}`, label: `${sNs}/${sName}${ports ? ` :${ports}` : ''}${s.spec?.clusterIP === 'None' ? ' [Headless]' : ''}` }
                    })}
                  />
                </div>
                <FieldRow label="Upstream 名称"><Input value={draft.name} disabled={editingIdx !== null || undefined} onChange={(e) => setDraft({ ...draft, name: e.target.value })} placeholder="例如：backend 或 api-v2" /></FieldRow>
                <div className="flex gap-2.5">
                  <FieldRow label="Service 名称" className="flex-[2]"><Input value={draft.service} onChange={(e) => setDraft({ ...draft, service: e.target.value })} /></FieldRow>
                  <FieldRow label="Service 命名空间" className="flex-[2]"><Input value={draft.namespace} onChange={(e) => setDraft({ ...draft, namespace: e.target.value })} /></FieldRow>
                  <FieldRow label="端口" className="flex-1"><NumberInput min={1} max={65535} value={draft.port} onChange={(v) => setDraft({ ...draft, port: v ?? 80 })} /></FieldRow>
                </div>
                <FieldRow label="Headless Pod Selector（可选，仅 Headless Service 需填写）"><Input value={draft.selector ?? ''} onChange={(e) => setDraft({ ...draft, selector: e.target.value })} placeholder="例如：app=my-backend" /></FieldRow>
                <div className="flex gap-2.5">
                  <FieldRow label="负载均衡算法" className="flex-1"><Select value={draft.lb_method ?? 'round_robin'} onValueChange={(v) => { if (v) setDraft({ ...draft, lb_method: v }) }} options={Object.entries(LB_LABELS).map(([k, label]) => ({ value: k, label }))} /></FieldRow>
                  <FieldRow label="共享内存 Zone" className="w-[140px] shrink-0"><Input value={draft.zone_size ?? '64k'} onChange={(e) => setDraft({ ...draft, zone_size: e.target.value })} /></FieldRow>
                </div>
                <div className="flex gap-2.5">
                  <FieldRow label="Keepalive 连接数" className="flex-1"><NumberInput min={0} max={65535} value={draft.keepalive?.connections ?? 32} onChange={(v) => patchKeepalive({ connections: v ?? 32 })} /></FieldRow>
                  <FieldRow label="单连接最大请求" className="flex-1"><NumberInput min={1} value={draft.keepalive?.requests ?? 1000} onChange={(v) => patchKeepalive({ requests: v ?? 1000 })} /></FieldRow>
                  <FieldRow label="Keepalive 超时" className="flex-1"><Input value={draft.keepalive?.timeout ?? '60s'} onChange={(e) => patchKeepalive({ timeout: e.target.value })} /></FieldRow>
                </div>
                <div className="flex gap-2.5">
                  <FieldRow label="最大失败次数" className="flex-1"><NumberInput min={0} max={100} value={draft.max_fails ?? 3} onChange={(v) => setDraft({ ...draft, max_fails: v ?? 3 })} /></FieldRow>
                  <FieldRow label="熔断窗口" className="flex-1"><Input value={draft.fail_timeout ?? '10s'} onChange={(e) => setDraft({ ...draft, fail_timeout: e.target.value })} /></FieldRow>
                </div>
              </div>
            </ReadonlyDisabled>
          </SheetBody>
          <SheetFooter>
            <CdsButton onClick={() => setDrawerOpen(false)}>取消</CdsButton>
            <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}><CdsButton variant="primary" onClick={handleSaveDraft}>保存至草稿</CdsButton></WriteOnly>
          </SheetFooter>
        </SheetContent>
      </Sheet>

      <ConfirmationDialog open={Boolean(deleteTarget)} onClose={() => setDeleteTarget(null)} onConfirm={confirmDelete} variant="danger" title="确认删除 Upstream" description={`将从草稿移除 Upstream「${deleteTarget?.name ?? ''}」。`} confirmLabel="移除">
        {deleteRefs.length > 0 && <Alert tone="warning" showIcon title={`以下站点仍引用了该 Upstream：${deleteRefs.join(', ')}。移除后请同步调整站点规则，否则预检将拦截下发。`} />}
      </ConfirmationDialog>
    </>
  )
}
