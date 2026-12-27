import { useMemo, useState } from 'react'
import { ArrowDown, ArrowUp, Lock, Pencil, Plus, Search, ShieldCheck, Trash2 } from 'lucide-react'
import { formatSitePortsSummary, materializeDefaultLocations } from '../../api/nginxGateway'
import type { ChartDefaultLocation, NginxCertSummary, NginxLocationRule, NginxSiteConfig, NginxUpstreamConfig } from '../../api/nginxGateway'
import { buildNewLocationDraft, emptyLocation, headersToRows, rootDefaultRule, rowsToHeaders } from './locationDraft'
import type { HeaderRow } from './locationDraft'
import { ListCard } from '../../components/list'
import { CodeBlock } from '../../components/cds/CodeBlock'
import { CdsButton, ConfirmationDialog, EmptyState, Mono, ReadonlyDisabled, SplitWorkbench, StatusDot, WriteOnly } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { Combobox } from '../../components/ui/combobox'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { DialogModal } from '../../components/ui/dialog'
import { Input } from '../../components/ui/input'
import { NumberInput } from '../../components/ui/number-input'
import { Select } from '../../components/ui/select'
import { Switch } from '../../components/ui/switch'
import { Textarea } from '../../components/ui/textarea'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useMessage } from '../../components/ui/use-message'

export interface SitesLocationsTabProps {
  cluster: string
  namespace: string
  canWrite: boolean
  sites: NginxSiteConfig[]
  upstreams: NginxUpstreamConfig[]
  certs: NginxCertSummary[]
  serviceType: string
  chartDefaults?: Record<string, ChartDefaultLocation[]>
  chartDefaultsError?: string
  chartDefaultsWarnings?: string[]
  onChange: (nextSites: NginxSiteConfig[]) => void
  onPreviewApply: () => void
  onGoToCerts: (action?: { mode: 'upload' | 'cert_manager' | 'self_signed'; secretName?: string }) => void
  hasUnsavedChanges?: boolean
}

// 前缀匹配的 modifier 是空串；Select 用哨兵值表示它，避免把 '' 与「未选择」混淆
const PREFIX_MODIFIER = '__prefix__'
const MODIFIER_OPTIONS = [
  { value: PREFIX_MODIFIER, label: '前缀匹配（默认）' },
  { value: '=', label: '= 精确匹配' },
  { value: '^~', label: '^~ 优先前缀' },
  { value: '~', label: '~ 区分大小写正则' },
  { value: '~*', label: '~* 不区分大小写正则' },
]

const SECTION = 'cds-subcard flex flex-col px-3.5 py-3'
const SECTION_TITLE = 'text-body font-semibold text-ink'
const ROW_LABEL = 'w-[72px] shrink-0 text-footnote text-ink-tertiary'
const FORM_LABEL = 'text-footnote text-ink-secondary'

export function SitesLocationsTab({ cluster, namespace, canWrite, sites, upstreams, certs, serviceType, chartDefaults, chartDefaultsError, chartDefaultsWarnings, onChange, onPreviewApply, onGoToCerts, hasUnsavedChanges }: SitesLocationsTabProps) {
  const message = useMessage()
  const [search, setSearch] = useState('')
  const [selectedName, setSelectedName] = useState<string>(() => sites[0]?.name ?? '')
  const [rightDismissed, setRightDismissed] = useState(false)
  const [addSiteOpen, setAddSiteOpen] = useState(false)
  const [newSiteName, setNewSiteName] = useState('')
  const [newSiteHttpPort, setNewSiteHttpPort] = useState(8080)
  const [deleteSiteTarget, setDeleteSiteTarget] = useState<NginxSiteConfig | null>(null)
  const [locModalOpen, setLocModalOpen] = useState(false)
  const [editingLocIndex, setEditingLocIndex] = useState<number | null>(null)
  const [locDraft, setLocDraft] = useState<NginxLocationRule>(() => emptyLocation(upstreams[0]?.name ?? ''))
  const [headerRows, setHeaderRows] = useState<HeaderRow[]>([])
  const [locTemplateMissing, setLocTemplateMissing] = useState(false)

  const sitesKey = sites.map((s) => s.name).join(',')
  const [prevSitesKey, setPrevSitesKey] = useState(sitesKey)
  if (prevSitesKey !== sitesKey) {
    setPrevSitesKey(sitesKey)
    setRightDismissed(false)
  }

  const filteredSites = useMemo(() => {
    const q = search.trim().toLowerCase()
    if (!q) return sites
    return sites.filter((s) => `${s.name} ${(s.server_names ?? []).join(' ')} ${s.https.secret_name ?? ''}`.toLowerCase().includes(q))
  }, [sites, search])

  const selectedSite = useMemo(() => sites.find((s) => s.name === selectedName) ?? sites[0] ?? null, [sites, selectedName])
  const siteDefaults = selectedSite ? chartDefaults?.[selectedSite.name] : undefined
  const defaultsAvailable = Boolean(!chartDefaultsError && siteDefaults && siteDefaults.length > 0)
  const certOptions = useMemo(() => certs.map((c) => ({
    value: c.secret_name,
    label: `${c.secret_name}${c.x509?.subject_cn ? ` (${c.x509.subject_cn})` : ''}${c.status === 'expired' ? ' [已过期]' : c.status === 'critical' ? ' [即将过期]' : ''}`,
  })), [certs])
  const upstreamOptions = useMemo(() => upstreams.map((u) => ({ value: u.name, label: `${u.name} (${u.service}.${u.namespace}:${u.port})` })), [upstreams])

  const updateSite = (name: string, patch: Partial<NginxSiteConfig>) => onChange(sites.map((s) => (s.name === name ? { ...s, ...patch } : s)))

  function handleCreateSite() {
    const raw = newSiteName.trim()
    if (!/^[a-z0-9_-]+$/.test(raw)) {
      return void message.error('站点标识仅支持小写字母、数字、- 与 _')
    }
    if (sites.some((s) => s.name === raw)) {
      return void message.error(`站点「${raw}」已存在`)
    }
    const created: NginxSiteConfig = {
      name: raw,
      enabled: true,
      default_locations: false,
      http: { enabled: true, port: newSiteHttpPort || 8080, node_port: undefined },
      https: { enabled: false, port: 8443, secret_name: '' },
      force_https_redirect: false,
      hsts_enabled: false,
      hsts_max_age: 31536000,
      locations: [emptyLocation(upstreams[0]?.name ?? '')],
      custom_extra_config: '',
    }
    onChange([...sites, created])
    setSelectedName(raw)
    setRightDismissed(false)
    setNewSiteName('')
    setAddSiteOpen(false)
  }

  function handleDeleteSite() {
    if (!deleteSiteTarget) return
    const next = sites.filter((s) => s.name !== deleteSiteTarget.name)
    onChange(next)
    if (selectedSite?.name === deleteSiteTarget.name) setSelectedName(next[0]?.name ?? '')
    setDeleteSiteTarget(null)
  }

  function openLocationEditor(idx: number | null) {
    if (!selectedSite) return
    const locs = selectedSite.locations ?? []
    const defaults = chartDefaults?.[selectedSite.name]
    const draft = idx === null || !locs[idx] ? buildNewLocationDraft(upstreams[0]?.name ?? '', defaults) : { ...locs[idx] }
    setEditingLocIndex(idx)
    setLocDraft(draft)
    setHeaderRows(headersToRows(draft.proxy_set_headers))
    setLocTemplateMissing(idx === null && !rootDefaultRule(defaults))
    setLocModalOpen(true)
  }

  function saveLocationDraft() {
    if (!selectedSite) return
    const cleanPath = locDraft.path.trim()
    if (!cleanPath) return void message.error('请填写匹配路径')
    if (locDraft.target_type === 'upstream' && !locDraft.upstream_name?.trim()) {
      return void message.error('请选择目标 Upstream')
    }
    if (locDraft.target_type === 'proxy_url' && !locDraft.proxy_url?.trim()) {
      return void message.error('请填写目标 proxy_pass URL')
    }
    if (locDraft.target_type === 'return') {
      const code = locDraft.return_code ?? 200
      if (code < 100 || code > 599) return void message.error('Return 状态码须在 100~599 之间')
    }
    const list = [...(selectedSite.locations ?? [])]
    const cleanRule: NginxLocationRule = {
      ...locDraft,
      path: cleanPath,
      return_code: locDraft.target_type === 'return' ? (locDraft.return_code ?? 200) : locDraft.return_code,
      proxy_pass_path: locDraft.target_type === 'upstream' ? locDraft.proxy_pass_path : undefined,
      proxy_set_headers: locDraft.target_type === 'return' ? undefined : rowsToHeaders(headerRows),
    }
    if (editingLocIndex === null) list.push(cleanRule)
    else list[editingLocIndex] = cleanRule
    updateSite(selectedSite.name, { locations: list })
    setLocModalOpen(false)
  }

  function moveLocation(idx: number, delta: -1 | 1) {
    if (!selectedSite) return
    const list = [...(selectedSite.locations ?? [])]
    const targetIdx = idx + delta
    if (targetIdx < 0 || targetIdx >= list.length) return
    ;[list[idx], list[targetIdx]] = [list[targetIdx], list[idx]]
    updateSite(selectedSite.name, { locations: list })
  }

  const renderMatchCell = (r: NginxLocationRule) => (
    <div className="flex items-center gap-1.5">
      {r.modifier && <Badge>{r.modifier}</Badge>}
      <Mono style={{ fontSize: 'var(--cds-font-size-footnote)' }}>{r.path}</Mono>
    </div>
  )
  const renderTargetCell = (r: NginxLocationRule) =>
    r.target_type === 'return' ? (
      <Mono style={{ fontSize: 'var(--cds-font-size-footnote)', color: 'var(--cds-warning)' }}>return {r.return_code ?? 200} {r.return_body ? `"${r.return_body.trim()}"` : ''}</Mono>
    ) : r.target_type === 'proxy_url' ? (
      <Mono style={{ fontSize: 'var(--cds-font-size-footnote)' }}>{r.proxy_url || '—'}</Mono>
    ) : (
      <div className="flex items-center gap-1.5">
        <Badge tone="info">upstream</Badge>
        <Mono style={{ fontSize: 'var(--cds-font-size-footnote)' }}>{r.upstream_name || '—'}{r.proxy_pass_path ? ` → ${r.proxy_pass_path}` : ''}</Mono>
      </div>
    )
  const renderFeatureTags = (r: NginxLocationRule) => (
    <div className="flex flex-wrap gap-1">
      {r.websocket && <Badge tone="interact">WS</Badge>}
      {r.buffering === false && <Badge>无缓冲</Badge>}
      {r.client_max_body_size && <Badge className="tabular-nums">{r.client_max_body_size}</Badge>}
      {r.proxy_connect_timeout && <Badge className="tabular-nums">连接 {r.proxy_connect_timeout}</Badge>}
      {r.proxy_send_timeout && <Badge className="tabular-nums">发送 {r.proxy_send_timeout}</Badge>}
      {r.proxy_read_timeout && <Badge className="tabular-nums">{r.proxy_read_timeout}</Badge>}
      {Object.keys(r.proxy_set_headers ?? {}).length > 0 && <Badge>{Object.keys(r.proxy_set_headers ?? {}).length} Headers</Badge>}
    </div>
  )

  const defaultLocColumns: DataColumn<ChartDefaultLocation>[] = [
    { key: 'match', title: '匹配规则', width: 190, render: (_, item) => renderMatchCell(item.rule) },
    { key: 'target', title: '转发目标', render: (_, item) => renderTargetCell(item.rule) },
    { key: 'features', title: '特性', width: 240, render: (_, item) => renderFeatureTags(item.rule) },
  ]

  const locList = selectedSite?.locations ?? []
  const locColumns: DataColumn<NginxLocationRule>[] = [
    { key: 'match', title: '匹配规则', width: 190, render: (_, r) => renderMatchCell(r) },
    { key: 'target', title: '转发目标', render: (_, r) => renderTargetCell(r) },
    { key: 'features', title: '特性', width: 240, render: (_, r) => renderFeatureTags(r) },
    ...(canWrite ? [{
      key: 'actions',
      title: '操作',
      width: 128,
      align: 'center' as const,
      render: (_: unknown, __: NginxLocationRule, idx: number) => (
        <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
          <div className="flex justify-center gap-0.5">
            <CdsButton size="icon" variant="ghost" icon={<ArrowUp size="1em" />} aria-label="上移规则" disabled={idx === 0 || undefined} onClick={() => moveLocation(idx, -1)} />
            <CdsButton size="icon" variant="ghost" icon={<ArrowDown size="1em" />} aria-label="下移规则" disabled={idx === locList.length - 1 || undefined} onClick={() => moveLocation(idx, 1)} />
            <CdsButton size="icon" variant="ghost" icon={<Pencil size="1em" />} aria-label="编辑规则" onClick={() => openLocationEditor(idx)} />
            <CdsButton size="icon" variant="ghost" style={{ color: 'var(--cds-error)' }} icon={<Trash2 size="1em" />} aria-label="删除规则" onClick={() => selectedSite && updateSite(selectedSite.name, { locations: locList.filter((_, i) => i !== idx) })} />
          </div>
        </WriteOnly>
      ),
    }] : []),
  ]

  return (
    <>
      <SplitWorkbench
        storageKey="kubea_nginx_gw_sites_split"
        defaultRightRatio={0.65}
        minLeftWidth={270}
        minRightWidth={400}
        rightOpen={Boolean(selectedSite) && !rightDismissed}
        onRightOpenChange={(open) => { setRightDismissed(!open) }}
        rightTitle={selectedSite ? (
          <div className="flex items-center gap-2">
            <StatusDot kind={selectedSite.enabled ? 'ready' : 'muted'} />
            <Mono>{selectedSite.name}</Mono>
            <Badge className="tabular-nums">{formatSitePortsSummary(selectedSite, serviceType)}</Badge>
          </div>
        ) : '站点详情'}
        rightExtra={hasUnsavedChanges ? (
          <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
            <CdsButton size="sm" variant="tinted" onClick={onPreviewApply}>预览差异</CdsButton>
          </WriteOnly>
        ) : undefined}
        leftPane={
          <ListCard className="p-3">
            <div className="mb-2.5 flex items-center justify-between gap-2">
              <Input
                allowClear
                size="sm"
                prefix={<Search size="1em" className="text-ink-tertiary" />}
                placeholder="筛选站点 / 域名 / 证书…"
                aria-label="筛选站点"
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                onClear={() => setSearch('')}
                className="flex-1"
              />
              <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
                <CdsButton size="sm" variant="tinted" icon={<Plus size="1em" />} onClick={() => setAddSiteOpen(true)}>新建站点</CdsButton>
              </WriteOnly>
            </div>
            {filteredSites.length === 0 ? (
              <EmptyState variant="cluster" title="暂无匹配站点" hint="可点击「新建站点」添加 Server Block。" />
            ) : (
              <div className="flex flex-col gap-1.5">
                {filteredSites.map((s) => {
                  const active = Boolean(selectedSite && !rightDismissed && selectedSite.name === s.name)
                  return (
                    <div
                      key={s.name}
                      role="button"
                      tabIndex={0}
                      onClick={() => { setSelectedName(s.name); setRightDismissed(false) }}
                      onKeyDown={(e) => { if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) { e.preventDefault(); setSelectedName(s.name); setRightDismissed(false) } }}
                      className={`${active ? 'cds-subcard' : 'cds-subcard cds-hover-ghost'} cursor-pointer px-3 py-2.5`}
                      style={{
                        background: active ? 'var(--cds-tint-interact)' : 'var(--cds-surface-3)',
                        boxShadow: active ? 'inset 0 0 0 1px color-mix(in srgb, var(--cds-interact) 45%, transparent)' : undefined,
                      }}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <div className="flex min-w-0 items-center gap-2">
                          <StatusDot kind={s.enabled ? (s.managed_block_drifted ? 'warning' : 'ready') : 'muted'} />
                          <Mono style={{ fontSize: 'var(--cds-font-size-body)', fontWeight: 'var(--cds-wght-semibold)', color: active ? 'var(--cds-interact-text)' : undefined }}>{s.name}</Mono>
                          {!s.enabled && <Badge>已停用</Badge>}
                          {s.managed_block_drifted && <Badge tone="warning">漂移</Badge>}
                        </div>
                        <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
                          <CdsButton size="icon" variant="ghost" style={{ color: 'var(--cds-error)' }} icon={<Trash2 size="1em" />} aria-label={`删除站点 ${s.name}`} onClick={(e) => { e.stopPropagation(); setDeleteSiteTarget(s) }} />
                        </WriteOnly>
                      </div>
                      <div className="mt-1.5 flex flex-wrap items-center justify-between gap-1.5">
                        <span className="text-footnote tabular-nums text-ink-secondary">{formatSitePortsSummary(s, serviceType)}</span>
                        <div className="flex gap-1">
                          {s.https.enabled && s.https.secret_name && <Badge tone="success" icon={<Lock size="1em" />}>{s.https.secret_name}</Badge>}
                          <Badge className="tabular-nums">{s.default_locations ? '默认路由' : `${(s.locations ?? []).length} 条规则`}</Badge>
                        </div>
                      </div>
                    </div>
                  )
                })}
              </div>
            )}
          </ListCard>
        }
        rightPane={
          selectedSite ? (
            <ReadonlyDisabled perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
              <div className="flex flex-col gap-3">
                {selectedSite.managed_block_drifted && (
                  <Alert tone="warning" showIcon title="检测到 extraConfig 受管块存在外部手工编辑漂移" description="下次通过 KubeZhiwei 应用配置时将按当前结构化 Location 与跳转策略重建受管块，并保留标记之外的自定义 extraConfig。" />
                )}

                <div className={`${SECTION} gap-2.5`}>
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className={SECTION_TITLE}>监听端口与 TLS 证书绑定</span>
                    <div className="flex items-center gap-2">
                      <span className="text-footnote text-ink-secondary">启用站点</span>
                      <Switch aria-label="启用站点" checked={selectedSite.enabled} onCheckedChange={(v) => updateSite(selectedSite.name, { enabled: v })} />
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center gap-2.5">
                    <span className={ROW_LABEL}>ServerName</span>
                    <Combobox
                      multiple
                      allowCreate
                      className="min-w-[220px] flex-1"
                      aria-label="ServerName"
                      placeholder="留空则匹配 _（默认虚拟主机），可输入多个域名回车"
                      value={selectedSite.server_names ?? []}
                      onValueChange={(vals) => updateSite(selectedSite.name, { server_names: vals.map(String) })}
                    />
                  </div>
                  <div className="flex flex-wrap items-center gap-2.5">
                    <span className={ROW_LABEL}>HTTP 监听</span>
                    <Switch aria-label="HTTP 监听" checked={selectedSite.http.enabled} onCheckedChange={(v) => updateSite(selectedSite.name, { http: { ...selectedSite.http, enabled: v } })} />
                    <NumberInput min={1} max={65535} className="w-[110px] shrink-0" prefix="Port" aria-label="HTTP 端口" disabled={!selectedSite.http.enabled || undefined} value={selectedSite.http.port} onChange={(v) => updateSite(selectedSite.name, { http: { ...selectedSite.http, port: v || 80 } })} />
                    {serviceType === 'NodePort' && (
                      <NumberInput min={30000} max={32767} className="w-[130px] shrink-0" prefix="NP" placeholder="自动" aria-label="HTTP NodePort" disabled={!selectedSite.http.enabled || undefined} value={selectedSite.http.node_port ?? null} onChange={(v) => updateSite(selectedSite.name, { http: { ...selectedSite.http, node_port: v ? Number(v) : undefined } })} />
                    )}
                  </div>
                  <div className="flex flex-wrap items-center gap-2.5">
                    <span className={ROW_LABEL}>HTTPS 监听</span>
                    <Switch aria-label="HTTPS 监听" checked={selectedSite.https.enabled} onCheckedChange={(v) => updateSite(selectedSite.name, { https: { ...selectedSite.https, enabled: v } })} />
                    <NumberInput min={1} max={65535} className="w-[110px] shrink-0" prefix="Port" aria-label="HTTPS 端口" disabled={!selectedSite.https.enabled || undefined} value={selectedSite.https.port} onChange={(v) => updateSite(selectedSite.name, { https: { ...selectedSite.https, port: v || 443 } })} />
                    {serviceType === 'NodePort' && (
                      <NumberInput min={30000} max={32767} className="w-[130px] shrink-0" prefix="NP" placeholder="自动" aria-label="HTTPS NodePort" disabled={!selectedSite.https.enabled || undefined} value={selectedSite.https.node_port ?? null} onChange={(v) => updateSite(selectedSite.name, { https: { ...selectedSite.https, node_port: v ? Number(v) : undefined } })} />
                    )}
                    <Combobox
                      allowClear
                      className="min-w-[200px] flex-1"
                      aria-label="TLS Secret 证书"
                      placeholder="选择 TLS Secret 证书"
                      disabled={!selectedSite.https.enabled || undefined}
                      value={selectedSite.https.secret_name || null}
                      options={certOptions}
                      onValueChange={(v) => updateSite(selectedSite.name, { https: { ...selectedSite.https, secret_name: v == null ? '' : String(v) } })}
                    />
                    <WriteOnly perm="secret.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
                      <CdsButton size="sm" variant="tinted" icon={<ShieldCheck size="1em" />} onClick={() => onGoToCerts({ mode: 'upload', secretName: selectedSite.https.secret_name || `${selectedSite.name}-tls` })}>管理证书</CdsButton>
                    </WriteOnly>
                  </div>
                </div>

                <div className={`${SECTION} gap-2`}>
                  <span className={SECTION_TITLE}>HTTPS 安全跳转与 HSTS</span>
                  <div className="flex flex-wrap items-center gap-4">
                    <div className="flex items-center gap-2">
                      <Switch aria-label="HTTP 强制 301 跳转 HTTPS" checked={Boolean(selectedSite.force_https_redirect)} disabled={(!selectedSite.http.enabled || !selectedSite.https.enabled) || undefined} onCheckedChange={(v) => updateSite(selectedSite.name, { force_https_redirect: v })} />
                      <span className="text-footnote">HTTP 强制 301 跳转 HTTPS</span>
                    </div>
                    <div className="flex items-center gap-2">
                      <Switch aria-label="启用 HSTS" checked={Boolean(selectedSite.hsts_enabled)} disabled={!selectedSite.https.enabled || undefined} onCheckedChange={(v) => updateSite(selectedSite.name, { hsts_enabled: v })} />
                      <span className="text-footnote">启用 HSTS</span>
                    </div>
                    <NumberInput min={0} className="w-[180px] shrink-0" prefix="max-age" aria-label="HSTS max-age" disabled={(!selectedSite.https.enabled || !selectedSite.hsts_enabled) || undefined} value={selectedSite.hsts_max_age ?? 31536000} onChange={(v) => updateSite(selectedSite.name, { hsts_max_age: v ?? 31536000 })} />
                    <div className="flex items-center gap-1.5">
                      <Switch size="sm" aria-label="includeSubDomains" checked={Boolean(selectedSite.hsts_include_subdomains)} disabled={(!selectedSite.https.enabled || !selectedSite.hsts_enabled) || undefined} onCheckedChange={(v) => updateSite(selectedSite.name, { hsts_include_subdomains: v })} />
                      <span className="text-footnote text-ink-secondary">includeSubDomains</span>
                    </div>
                  </div>
                  <span className="text-footnote text-ink-tertiary">
                    强制跳转自动放行 <Mono>/healthz</Mono>；NodePort 模式按 <Mono>https.nodePort</Mono> 拼装端口（443 自动省略）。
                  </span>
                </div>

                <div className={`${SECTION} gap-2.5`}>
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <span className={SECTION_TITLE}>Location 路由规则</span>
                      <Badge>{selectedSite.default_locations ? 'Chart 默认路由模板' : '自定义规则'}</Badge>
                    </div>
                    <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
                      <div className="flex gap-2">
                        {selectedSite.default_locations && (
                          <SimpleTooltip title={defaultsAvailable ? '将 Chart 默认 Location 无损转为可编辑规则（不覆盖已有同键规则）' : 'Chart 默认模板不可用，接管已禁用以防静默丢配置'}>
                            <span className="inline-flex">
                              <CdsButton size="sm" variant="tinted" disabled={!defaultsAvailable || undefined} onClick={() => updateSite(selectedSite.name, materializeDefaultLocations(selectedSite, siteDefaults))}>接管为可编辑规则</CdsButton>
                            </span>
                          </SimpleTooltip>
                        )}
                        <CdsButton size="sm" variant="tinted" icon={<Plus size="1em" />} onClick={() => openLocationEditor(null)}>添加 Location</CdsButton>
                      </div>
                    </WriteOnly>
                  </div>
                  {(chartDefaultsWarnings ?? []).length > 0 && (
                    <Alert tone="warning" showIcon title="Chart 默认模板告警（非配置漂移）" description={(chartDefaultsWarnings ?? []).join('；')} />
                  )}
                  {selectedSite.default_locations && (
                    chartDefaultsError ? (
                      <Alert tone="warning" showIcon title="Chart 默认模板渲染失败，已禁用接管" description={`${chartDefaultsError}。请检查当前 Release Chart 与 values 后刷新重试；模板恢复前接管会静默丢失默认配置。`} />
                    ) : !defaultsAvailable ? (
                      <Alert tone="warning" showIcon title="未获取到当前站点的 Chart 默认模板，已禁用接管" description="基线模板缺失时接管可能丢失默认 Location 配置；「添加 Location」仍可继续使用基础安全默认值。" />
                    ) : (
                      <>
                        <Alert tone="info" showIcon title="当前启用 Chart 内置 defaultLocations（只读）" description="以下为当前 Release Chart 按有效 values 渲染的默认 Location（保持 Chart 顺序）；点击行首展开可查看原始配置块，接管后将无损转为可编辑规则。" />
                        <DataTable<ChartDefaultLocation>
                          rowKey={(item) => `chart-default-${siteDefaults?.indexOf(item) ?? 0}`}
                          size="small"
                          pagination={false}
                          columns={defaultLocColumns}
                          data={siteDefaults ?? []}
                          expandable={{ columnTitle: '原始配置', expandedRowRender: (item) => <CodeBlock code={item.raw} language="nginx" maxHeight={260} /> }}
                        />
                      </>
                    )
                  )}
                  <DataTable<NginxLocationRule>
                    rowKey={(r) => `${r.id ?? ''}-${r.modifier}-${r.path}-${locList.indexOf(r)}`}
                    size="small"
                    pagination={false}
                    columns={locColumns}
                    data={locList}
                    emptyText={selectedSite.default_locations ? '无额外 Location（仅生效内置 defaultLocations）' : '暂无 Location 规则，请点击右上角添加'}
                  />
                </div>

                <div className={`${SECTION} gap-1.5`}>
                  <div className="flex items-center justify-between">
                    <span className={SECTION_TITLE}>自定义 extraConfig（受管块之外）</span>
                    <SimpleTooltip title="受管 Location 与跳转块由 KubeZhiwei 自动生成并包裹在 # >>> kubea-managed:begin v1 标记内，此处内容保留在标记之外">
                      <span className="text-footnote text-ink-tertiary">Nginx Server 级指令</span>
                    </SimpleTooltip>
                  </div>
                  <Textarea rows={4} aria-label="自定义 extraConfig" placeholder="# 例如：add_header X-Frame-Options SAMEORIGIN;" className="font-mono text-footnote" value={selectedSite.custom_extra_config ?? ''} onChange={(e) => updateSite(selectedSite.name, { custom_extra_config: e.target.value })} />
                </div>
              </div>
            </ReadonlyDisabled>
          ) : (
            <EmptyState variant="cluster" title="未选择站点" hint="从左侧列表选择一个站点或点击「新建站点」。" />
          )
        }
      />

      <DialogModal open={addSiteOpen} onCancel={() => setAddSiteOpen(false)} onOk={handleCreateSite} title="新建 Nginx 站点" okText="创建站点" okButtonProps={{ disabled: !newSiteName.trim() || undefined }}>
        <div className="flex flex-col gap-3 pt-2">
          <div className="flex flex-col gap-1">
            <span className={FORM_LABEL}>站点标识（小写字母、数字、-、_）</span>
            <Input
              aria-label="站点标识"
              placeholder="例如 portal 或 api-gw"
              value={newSiteName}
              onChange={(e) => setNewSiteName(e.target.value)}
              onPressEnter={handleCreateSite}
            />
          </div>
          <div className="flex flex-col gap-1">
            <span className={FORM_LABEL}>初始 HTTP 监听端口</span>
            <NumberInput min={1} max={65535} aria-label="初始 HTTP 监听端口" value={newSiteHttpPort} onChange={(v) => setNewSiteHttpPort(v || 8080)} />
          </div>
        </div>
      </DialogModal>

      <DialogModal open={locModalOpen} onCancel={() => setLocModalOpen(false)} onOk={saveLocationDraft} title={editingLocIndex === null ? '添加 Location 规则' : '编辑 Location 规则'} okText="保存规则" okButtonProps={{ disabled: !locDraft.path.trim() || undefined }} width={620}>
        <div className="flex flex-col gap-3 pt-2">
          {locTemplateMissing && (
            <Alert tone="warning" showIcon title="未获取到 Chart 默认代理模板" description="以下高级配置未按 Chart `/` 默认值预填，请自行确认参数；保存前建议通过「预览差异」核对。" />
          )}
          <div className="flex gap-2.5">
            <div className="w-[180px] shrink-0">
              <Select aria-label="匹配修饰符" value={locDraft.modifier || PREFIX_MODIFIER} options={MODIFIER_OPTIONS} onValueChange={(v) => { if (v !== null) setLocDraft({ ...locDraft, modifier: v === PREFIX_MODIFIER ? '' : v }) }} />
            </div>
            <Input className="flex-1" aria-label="匹配路径" placeholder="/api/" value={locDraft.path} onChange={(e) => setLocDraft({ ...locDraft, path: e.target.value })} onPressEnter={saveLocationDraft} />
          </div>
          <div className="flex items-center gap-2.5">
            <div className="w-[180px] shrink-0">
              <Select
                aria-label="转发类型"
                value={locDraft.target_type}
                options={[{ value: 'upstream', label: '转发到 Upstream' }, { value: 'proxy_url', label: '转发到自定义 URL' }, { value: 'return', label: '直接响应 Return' }]}
                onValueChange={(v) => { if (v) setLocDraft({ ...locDraft, target_type: v, return_code: v === 'return' ? (locDraft.return_code ?? 200) : locDraft.return_code }) }}
              />
            </div>
            {locDraft.target_type === 'upstream' && <div className="min-w-0 flex-1"><Select aria-label="目标 Upstream" placeholder="选择 Upstream" value={locDraft.upstream_name ?? null} options={upstreamOptions} onValueChange={(v) => setLocDraft({ ...locDraft, upstream_name: v ?? undefined })} /></div>}
            {locDraft.target_type === 'proxy_url' && <Input className="flex-1" aria-label="目标 URL" placeholder="http://svc.ns.svc.cluster.local:8080" value={locDraft.proxy_url ?? ''} onChange={(e) => setLocDraft({ ...locDraft, proxy_url: e.target.value })} />}
            {locDraft.target_type === 'return' && (
              <div className="flex flex-1 gap-2">
                <NumberInput min={100} max={599} className="w-[100px] shrink-0" aria-label="Return 状态码" value={locDraft.return_code ?? 200} onChange={(v) => setLocDraft({ ...locDraft, return_code: v || 200 })} />
                <Input className="flex-1" aria-label="返回文本" placeholder="返回文本（可选）" value={locDraft.return_body ?? ''} onChange={(e) => setLocDraft({ ...locDraft, return_body: e.target.value })} />
              </div>
            )}
          </div>
          {locDraft.target_type !== 'return' && (
            <>
              <div className="flex flex-wrap gap-2.5">
                {locDraft.target_type === 'upstream' && (
                  <Input className="min-w-[180px] flex-1" prefix="重写前缀" aria-label="重写前缀" placeholder="可选，如 /" value={locDraft.proxy_pass_path ?? ''} onChange={(e) => setLocDraft({ ...locDraft, proxy_pass_path: e.target.value })} />
                )}
                <Input className="w-[150px]" prefix="最大包体" aria-label="最大包体" placeholder="如 100m" value={locDraft.client_max_body_size ?? ''} onChange={(e) => setLocDraft({ ...locDraft, client_max_body_size: e.target.value })} />
                <Input className="w-[150px]" prefix="连接超时" aria-label="连接超时" placeholder="如 30s" value={locDraft.proxy_connect_timeout ?? ''} onChange={(e) => setLocDraft({ ...locDraft, proxy_connect_timeout: e.target.value })} />
              </div>
              <div className="flex flex-wrap items-center gap-2.5">
                <Input className="w-[150px]" prefix="发送超时" aria-label="发送超时" placeholder="如 30s" value={locDraft.proxy_send_timeout ?? ''} onChange={(e) => setLocDraft({ ...locDraft, proxy_send_timeout: e.target.value })} />
                <Input className="w-[150px]" prefix="读超时" aria-label="读超时" placeholder="如 120s" value={locDraft.proxy_read_timeout ?? ''} onChange={(e) => setLocDraft({ ...locDraft, proxy_read_timeout: e.target.value })} />
                <div className="flex items-center gap-1.5"><Switch size="sm" aria-label="支持 WebSocket" checked={Boolean(locDraft.websocket)} onCheckedChange={(v) => setLocDraft({ ...locDraft, websocket: v })} /><span className="text-footnote">支持 WebSocket (Upgrade)</span></div>
                <div className="flex items-center gap-1.5"><Switch size="sm" aria-label="proxy_buffering" checked={locDraft.buffering !== false} onCheckedChange={(v) => setLocDraft({ ...locDraft, buffering: v })} /><span className="text-footnote">proxy_buffering</span></div>
              </div>
              <div className="flex flex-col gap-1.5">
                <span className={FORM_LABEL}>转发 Header（proxy_set_header）</span>
                {headerRows.map((row, i) => (
                  <div key={i} className="flex gap-2">
                    <Input className="flex-1" aria-label={`Header 名 第 ${i + 1} 行`} placeholder="Header 名，如 X-Real-IP" value={row.key} onChange={(e) => setHeaderRows(headerRows.map((r, j) => (j === i ? { ...r, key: e.target.value } : r)))} />
                    <Input className="flex-1" aria-label={`Header 值 第 ${i + 1} 行`} placeholder="值，如 $remote_addr" value={row.value} onChange={(e) => setHeaderRows(headerRows.map((r, j) => (j === i ? { ...r, value: e.target.value } : r)))} />
                    <CdsButton size="icon" variant="ghost" style={{ color: 'var(--cds-error)' }} icon={<Trash2 size="1em" />} aria-label={`删除 Header 第 ${i + 1} 行`} onClick={() => setHeaderRows(headerRows.filter((_, j) => j !== i))} />
                  </div>
                ))}
                <div><CdsButton size="sm" variant="tinted" icon={<Plus size="1em" />} onClick={() => setHeaderRows([...headerRows, { key: '', value: '' }])}>添加 Header</CdsButton></div>
              </div>
            </>
          )}
          <Textarea rows={3} aria-label="附加 Location 指令" placeholder="附加 Location 指令（可选，每行一条）" className="font-mono text-footnote" value={locDraft.extra_directives ?? ''} onChange={(e) => setLocDraft({ ...locDraft, extra_directives: e.target.value })} />
        </div>
      </DialogModal>

      <ConfirmationDialog open={Boolean(deleteSiteTarget)} onClose={() => setDeleteSiteTarget(null)} onConfirm={handleDeleteSite} variant="danger" size="sm" title="确认删除 Nginx 站点" description="删除后将在预览并应用时从 Helm Release 中移除该站点（默认站点将被显式置空防止复用复活）。" confirmLabel="删除站点">
        {deleteSiteTarget && (
          <div className="cds-subcard px-3.5 py-2.5">
            <Mono>{deleteSiteTarget.name}</Mono>
            <div className="mt-1 text-footnote text-ink-tertiary">{formatSitePortsSummary(deleteSiteTarget, serviceType)}</div>
          </div>
        )}
      </ConfirmationDialog>
    </>
  )
}
