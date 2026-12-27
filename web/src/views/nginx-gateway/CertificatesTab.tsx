import { useEffect, useMemo, useState } from 'react'
import { RefreshCw, ShieldCheck, Upload } from 'lucide-react'
import { isReadonly } from '../../api/auth'
import { useOptionalAuth } from '../../context/AuthContext'
import { useApi } from '../../hooks/useApi'
import {
  deleteNginxGatewayCertificate,
  getNginxGatewayCertIssuers,
  getNginxGatewayCertificates,
  renewNginxGatewayCertificate,
  upsertNginxGatewayCertificate,
} from '../../api/nginxGateway'
import type { NginxCertSummary, NginxCertUpsertRequest, NginxSiteConfig } from '../../api/nginxGateway'
import { CdsButton, CdsMetaGrid, ConfirmationDialog, EmptyState, ErrorState, MiddleEllipsisMono, Mono, ReadonlyDisabled, SegmentedControl, StatusDot, WriteOnly } from '../../components/ui'
import type { CdsMetaItem, StatusDotKind } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { Checkbox } from '../../components/ui/checkbox'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { DialogModal } from '../../components/ui/dialog'
import { Input } from '../../components/ui/input'
import { NumberInput } from '../../components/ui/number-input'
import { Pagination } from '../../components/ui/pagination'
import { Select } from '../../components/ui/select'
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { Textarea } from '../../components/ui/textarea'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useMessage } from '../../components/ui/use-message'
import { ACTION_WIDTH, ListCard, NAME_MIN_WIDTH, ResourceToolbar, RowActions } from '../../components/list'
import type { RowAction, StatusPillItem } from '../../components/list'
import { paginateClient } from '../../lib/clientPaging'
import { formatDateTime, formatTime } from '../../lib/format'
export interface CertificatesTabProps {
  cluster: string
  namespace: string
  releaseName: string
  sites: NginxSiteConfig[]
  onSaved: () => void
  onNavigateCertsReload?: () => void
  initialAction?: { mode: 'upload' | 'cert_manager' | 'self_signed'; secretName?: string } | null
  onClearInitialAction?: () => void
}

type CertMode = 'upload' | 'cert_manager' | 'self_signed'

function certStatusKind(status: string): StatusDotKind {
  if (status === 'valid') return 'ready'
  if (status === 'expiring_soon') return 'warning'
  if (status === 'critical' || status === 'expired' || status === 'invalid') return 'error'
  if (status === 'issuing') return 'running'
  return 'unknown'
}

function certStatusText(c: NginxCertSummary): string {
  if (c.status === 'issuing') return '签发中'
  if (c.status === 'invalid') return '格式无效'
  const days = c.x509?.days_remaining
  if (c.status === 'expired' || (typeof days === 'number' && days < 0)) return '已过期'
  if (days === 0) return '不足 1 天'
  return typeof days === 'number' ? `剩余 ${days} 天` : '未知'
}

const splitSanList = (raw: string) => raw.split(/[\s,;]+/).map((s) => s.trim()).filter(Boolean)

function readPemFile(accept: string, onLoad: (text: string) => void) {
  const input = document.createElement('input')
  input.type = 'file'
  input.accept = accept
  input.onchange = () => {
    const file = input.files?.[0]
    if (!file) return
    const reader = new FileReader()
    reader.onload = () => onLoad(typeof reader.result === 'string' ? reader.result : '')
    reader.readAsText(file)
  }
  input.click()
}

export function CertificatesTab({
  cluster, namespace, releaseName, sites, onSaved, onNavigateCertsReload, initialAction, onClearInitialAction,
}: CertificatesTabProps) {
  const message = useMessage()
  const auth = useOptionalAuth()
  const canReload = auth?.me ? auth.canAccess(['helm.write', 'workload.write'], { cluster, namespace, scopeLevel: 'namespace' }) : !isReadonly()

  const [scope, setScope] = useState<'namespace' | 'all'>('namespace')
  const [keyword, setKeyword] = useState('')
  const [statusFilter, setStatusFilter] = useState('all')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(10)
  const [refreshTick, setRefreshTick] = useState(0)
  const [detailCert, setDetailCert] = useState<NginxCertSummary | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<NginxCertSummary | null>(null)
  const [deleteCr, setDeleteCr] = useState(true)
  const [renewTarget, setRenewTarget] = useState<NginxCertSummary | null>(null)

  const [upsertOpen, setUpsertOpen] = useState(false)
  const [isReplace, setIsReplace] = useState(false)
  const [upsertMode, setUpsertMode] = useState<CertMode>('upload')
  const [secretName, setSecretName] = useState('')
  const [certPem, setCertPem] = useState('')
  const [keyPem, setKeyPem] = useState('')
  const [commonName, setCommonName] = useState('')
  const [dnsNamesText, setDnsNamesText] = useState('')
  const [ipSansText, setIpSansText] = useState('')
  const [validityDays, setValidityDays] = useState(365)
  const [issuerVal, setIssuerVal] = useState('')
  const [cmName, setCmName] = useState('')
  const [cmDuration, setCmDuration] = useState('2160h')
  const [cmRenewBefore, setCmRenewBefore] = useState('720h')
  const [reloadAfter, setReloadAfter] = useState(true)
  const [submitting, setSubmitting] = useState(false)

  const envKey = `${cluster}/${namespace}/${releaseName}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setKeyword(''); setStatusFilter('all'); setPage(1); setDetailCert(null); setDeleteTarget(null); setRenewTarget(null); setUpsertOpen(false); setKeyPem('')
  }

  const certsApi = useApi(
    () => getNginxGatewayCertificates({ cluster: cluster || undefined, namespace: scope === 'namespace' ? namespace : undefined, scope }),
    [cluster, namespace, scope, refreshTick],
    { resetKey: `${cluster}/${namespace}/${scope}` },
  )
  const issuersApi = useApi(
    () => getNginxGatewayCertIssuers({ cluster: cluster || undefined, namespace }),
    [cluster, namespace, refreshTick],
    { enabled: upsertOpen, resetKey: `${cluster}/${namespace}` },
  )

  const items = useMemo(() => certsApi.data?.items ?? [], [certsApi.data])
  const issuers = useMemo(() => issuersApi.data?.items ?? [], [issuersApi.data])

  const initKey = initialAction ? `${initialAction.mode}:${initialAction.secretName ?? ''}` : ''
  const [prevInitKey, setPrevInitKey] = useState('')
  if (initKey && initKey !== prevInitKey) {
    setPrevInitKey(initKey)
    const targetName = initialAction!.secretName ?? ''
    const existingCert = targetName ? items.find((c) => c.secret_name === targetName && c.namespace === namespace) : undefined
    const mode: CertMode = existingCert?.auto_renew ? 'cert_manager' : initialAction!.mode
    setScope('namespace')
    setUpsertMode(mode)
    setSecretName(targetName)
    setIsReplace(Boolean(existingCert))
    setCertPem(''); setKeyPem('')
    setCommonName(existingCert?.x509?.subject_cn ?? '')
    setDnsNamesText((existingCert?.x509?.dns_names ?? []).join(', '))
    setIpSansText((existingCert?.x509?.ip_sans ?? []).join(', '))
    setValidityDays(365)
    setCmName(existingCert?.cert_manager_name ?? targetName)
    setCmDuration('2160h')
    setCmRenewBefore(existingCert?.renew_before || '720h')
    setIssuerVal(existingCert?.issuer_name ? `${existingCert.issuer_kind || 'ClusterIssuer'}:${existingCert.issuer_name}` : '')
    setReloadAfter(true); setUpsertOpen(true)
  } else if (!initKey && prevInitKey) {
    setPrevInitKey('')
  }

  useEffect(() => {
    if (initKey && onClearInitialAction) onClearInitialAction()
  }, [initKey, onClearInitialAction])

  const statusPills: StatusPillItem[] = useMemo(() => [
    { key: 'all', label: '全部', count: items.length },
    { key: 'valid', label: '正常', count: items.filter((c) => c.status === 'valid').length, tone: 'ok' },
    { key: 'expiring_soon', label: '30天内到期', count: items.filter((c) => c.status === 'expiring_soon').length, tone: 'warn' },
    { key: 'critical', label: '7天内或已过期', count: items.filter((c) => c.status === 'critical' || c.status === 'expired' || c.status === 'invalid').length, tone: 'err' },
    { key: 'auto_renew', label: '支持自动续签', count: items.filter((c) => c.auto_renew).length, tone: 'info' },
  ], [items])

  const filtered = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    return items.filter((c) => {
      if (statusFilter === 'valid' && c.status !== 'valid') return false
      if (statusFilter === 'expiring_soon' && c.status !== 'expiring_soon') return false
      if (statusFilter === 'critical' && c.status !== 'critical' && c.status !== 'expired' && c.status !== 'invalid') return false
      if (statusFilter === 'auto_renew' && !c.auto_renew) return false
      if (!q) return true
      const hay = [c.secret_name, c.namespace, c.x509?.subject_cn ?? '', ...(c.x509?.dns_names ?? []), ...(c.x509?.ip_sans ?? []), c.x509?.issuer_cn ?? '', c.issuer_name ?? ''].join(' ').toLowerCase()
      return hay.includes(q)
    })
  }, [items, statusFilter, keyword])

  const paged = paginateClient(filtered, page, pageSize)
  if (!certsApi.loading && paged.page !== page) setPage(paged.page)

  function openUpsert(mode: CertMode, existing?: NginxCertSummary) {
    setUpsertMode(mode); setIsReplace(Boolean(existing))
    setSecretName(existing?.secret_name ?? '')
    setCertPem(''); setKeyPem('')
    setCommonName(existing?.x509?.subject_cn ?? '')
    setDnsNamesText((existing?.x509?.dns_names ?? []).join(', '))
    setIpSansText((existing?.x509?.ip_sans ?? []).join(', '))
    setValidityDays(365); setCmName(existing?.cert_manager_name ?? '')
    setCmDuration('2160h'); setCmRenewBefore(existing?.renew_before || '720h')
    setIssuerVal(existing?.issuer_name ? `${existing.issuer_kind || 'ClusterIssuer'}:${existing.issuer_name}` : '')
    setReloadAfter(true); setUpsertOpen(true)
  }

  // 关闭（取消 / 成功）时立刻清掉私钥 state，不让它在内存里留到下次打开
  function closeUpsert() {
    setUpsertOpen(false)
    setKeyPem('')
  }

  async function handleUpsert() {
    const name = secretName.trim()
    if (!name) return void message.error('请填写 Secret 名称')
    const req: NginxCertUpsertRequest = {
      cluster: cluster || undefined, namespace, secret_name: name, mode: upsertMode, reload_after: canReload && isReplace ? reloadAfter : false,
    }
    if (upsertMode === 'upload') {
      if (!certPem.trim() || !keyPem.trim()) return void message.error('请提供 PEM 格式证书 (tls.crt) 与私钥 (tls.key)')
      req.cert_pem = certPem.trim(); req.key_pem = keyPem.trim()
    } else if (upsertMode === 'self_signed') {
      if (!commonName.trim() && !dnsNamesText.trim() && !ipSansText.trim()) return void message.error('自签名证书至少需填写 CN、DNS SAN 或 IP SAN 之一')
      req.common_name = commonName.trim() || undefined; req.dns_names = splitSanList(dnsNamesText); req.ip_sans = splitSanList(ipSansText); req.validity_days = validityDays
    } else {
      if (!issuerVal) return void message.error('请选择 cert-manager Issuer / ClusterIssuer')
      if (!commonName.trim() && !dnsNamesText.trim() && !ipSansText.trim()) return void message.error('cert-manager 证书至少需填写 CN、DNS SAN 或 IP SAN 之一')
      const [kind, issName] = issuerVal.split(':')
      req.issuer_kind = kind; req.issuer_name = issName; req.cert_manager_name = cmName.trim() || name
      req.common_name = commonName.trim() || undefined; req.dns_names = splitSanList(dnsNamesText); req.ip_sans = splitSanList(ipSansText)
      req.duration = cmDuration.trim() || '2160h'; req.renew_before = cmRenewBefore.trim() || '720h'
    }
    setSubmitting(true)
    try {
      const res = await upsertNginxGatewayCertificate(req)
      const reloaded = res.reloaded_releases?.length ?? 0
      if ((res.reload_errors ?? []).length > 0) {
        message.warning(`部分网关滚动重载失败：${res.reload_errors!.join('；')}`)
      }
      message.success(reloaded > 0 ? `证书已保存并触发 ${reloaded} 个网关零中断重载` : `证书 ${name} 已保存`)
      closeUpsert(); setRefreshTick((t) => t + 1); onSaved()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSubmitting(false)
    }
  }

  async function confirmRenew() {
    if (!renewTarget?.cert_manager_name) return
    try {
      await renewNginxGatewayCertificate({ cluster: cluster || undefined, namespace: renewTarget.namespace, name: renewTarget.cert_manager_name })
      message.success(`已触发证书 ${renewTarget.cert_manager_name} 续签`)
      setRenewTarget(null); setRefreshTick((t) => t + 1)
    } catch (e) {
      message.error((e as Error).message)
    }
  }

  async function confirmDelete() {
    if (!deleteTarget) return
    try {
      await deleteNginxGatewayCertificate({
        cluster: cluster || undefined, namespace: deleteTarget.namespace, secret_name: deleteTarget.secret_name,
        delete_cr: deleteTarget.auto_renew ? deleteCr : false,
      })
      message.success(`已删除证书 ${deleteTarget.secret_name}`)
      setDeleteTarget(null); setRefreshTick((t) => t + 1); onSaved()
    } catch (e) {
      message.error((e as Error).message)
    }
  }

  const localSiteBindingsMap = useMemo(() => {
    const m = new Map<string, string[]>()
    for (const s of sites) {
      if (s.https?.enabled && s.https.secret_name) {
        m.set(s.https.secret_name, [...(m.get(s.https.secret_name) ?? []), s.name])
      }
    }
    return m
  }, [sites])

  const columns: DataColumn<NginxCertSummary>[] = [
    {
      key: 'secret_name',
      title: 'Secret 名称',
      minWidth: NAME_MIN_WIDTH,
      render: (_, r) => (
        <MiddleEllipsisMono
          text={r.secret_name}
          copyable
          suffix={scope === 'all' ? <Badge>{r.namespace}</Badge> : undefined}
          style={{ fontWeight: 'var(--cds-wght-semibold)', color: 'var(--cds-interact-text)' }}
        />
      ),
    },
    {
      key: 'domains',
      title: '所属域名 (CN / SAN)',
      width: 240,
      render: (_, r) => {
        const sans = [...(r.x509?.dns_names ?? []), ...(r.x509?.ip_sans ?? [])]
        const shown = sans.slice(0, 2)
        return (
          <div className="flex flex-col gap-[3px]">
            <Mono style={{ fontSize: 'var(--cds-font-size-footnote)', color: 'var(--cds-text-primary)' }}>{r.x509?.subject_cn || '—'}</Mono>
            {shown.length > 0 && (
              <div className="flex flex-wrap gap-1">
                {shown.map((d) => <Badge key={d} size="sm">{d}</Badge>)}
                {sans.length > 2 && <SimpleTooltip title={sans.slice(2).join(', ')}><span className="inline-flex"><Badge size="sm">+{sans.length - 2}</Badge></span></SimpleTooltip>}
              </div>
            )}
          </div>
        )
      },
    },
    {
      key: 'expiry',
      title: '到期时间与剩余天数',
      width: 195,
      render: (_, r) => (
        <div className="flex flex-col gap-0.5">
          <SimpleTooltip title={r.validation_error || undefined}>
            <span><StatusDot kind={certStatusKind(r.status)} label={<span className="tabular-nums">{certStatusText(r)}</span>} /></span>
          </SimpleTooltip>
          <span className="text-caption tabular-nums text-ink-tertiary">{formatDateTime(r.x509?.not_after)}</span>
        </div>
      ),
    },
    {
      key: 'auto_renew',
      title: '自动续签',
      width: 190,
      render: (_, r) => r.auto_renew ? (
        <div className="flex flex-col gap-0.5">
          <div className="flex flex-wrap items-center gap-1">
            <Badge tone="info">cert-manager</Badge>
            {r.issuer_name && <span className="text-footnote text-ink-secondary">{r.issuer_name}</span>}
          </div>
          {r.renewal_time && <span className="text-caption tabular-nums text-ink-tertiary">续签: {formatTime(r.renewal_time)}</span>}
        </div>
      ) : <Badge>不支持（手工托管）</Badge>,
    },
    {
      key: 'bound_sites',
      title: '绑定站点',
      width: 170,
      render: (_, r) => {
        const remote = r.bound_sites ?? []
        const localNames = r.namespace === namespace ? (localSiteBindingsMap.get(r.secret_name) ?? []) : []
        const canClickReload = scope === 'namespace' && r.namespace === namespace && canReload && Boolean(onNavigateCertsReload) && remote.some((b) => b.release_name === releaseName)
        return (
          <div className="flex flex-wrap items-center gap-1">
            {remote.length > 0
              ? remote.map((b) => <Badge key={`${b.release_name}:${b.site_name}`} tone="interact">{b.release_name}/{b.site_name}</Badge>)
              : localNames.length > 0
                ? localNames.map((n) => <Badge key={n} tone="interact">{n}</Badge>)
                : <span className="text-footnote text-ink-muted">未绑定</span>}
            {r.reload_pending && (
              <Badge tone="warning" onClick={canClickReload ? onNavigateCertsReload : undefined}>
                待重载生效
              </Badge>
            )}
          </div>
        )
      },
    },
    {
      key: 'issuer',
      title: '签发者',
      width: 160,
      render: (_, r) => <span className="text-footnote text-ink-secondary">{r.x509?.issuer_cn || r.issuer_name || '—'}</span>,
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      render: (_, r) => {
        const isBound = (r.bound_sites?.length ?? 0) > 0
        const actions: RowAction[] = [{ key: 'detail', label: '证书详情', onClick: () => setDetailCert(r) }]
        if (scope !== 'all') {
          actions.push({ key: 'replace', label: '替换证书', perm: 'secret.write', onClick: () => openUpsert(r.auto_renew ? 'cert_manager' : 'upload', r) })
          if (r.auto_renew && r.cert_manager_name) {
            actions.push({ key: 'renew', label: '立即续签', perm: 'secret.write', onClick: () => setRenewTarget(r) })
          }
          actions.push('divider')
          actions.push({
            key: 'delete', label: isBound ? '删除（已绑定站点不可删）' : '删除证书',
            danger: true, disabled: isBound, perm: 'secret.write',
            onClick: () => { setDeleteCr(true); setDeleteTarget(r) },
          })
        }
        return <RowActions cluster={cluster} namespace={namespace} items={actions} />
      },
    },
  ]

  const isInitialLoading = certsApi.loading && !certsApi.data
  const detailMeta: CdsMetaItem[] = detailCert ? [
    { key: 'secret', label: 'Secret 名称', value: detailCert.secret_name, copyText: detailCert.secret_name, mono: true },
    { key: 'ns', label: '命名空间', value: detailCert.namespace, mono: true },
    { key: 'cn', label: 'Subject CN', value: detailCert.x509?.subject_cn || '—', copyText: detailCert.x509?.subject_cn, mono: true },
    { key: 'sans', label: 'SAN 域名 / IP', value: [...(detailCert.x509?.dns_names ?? []), ...(detailCert.x509?.ip_sans ?? [])].join(', ') || '—', mono: true },
    { key: 'issuer', label: '签发者 CN', value: detailCert.x509?.issuer_cn || detailCert.issuer_name || '—' },
    { key: 'alg', label: '密钥算法与链长', value: detailCert.x509 ? `${detailCert.x509.key_algorithm} ${detailCert.x509.key_bits} bit · ${detailCert.x509.chain_length} 级链` : '—', mono: true },
    { key: 'serial', label: '序列号', value: detailCert.x509?.serial_number || '—', copyText: detailCert.x509?.serial_number, mono: true },
    { key: 'fp', label: 'SHA-256 指纹', value: detailCert.x509?.sha256_fingerprint || '—', copyText: detailCert.x509?.sha256_fingerprint, mono: true },
    { key: 'nb', label: '生效时间', value: formatDateTime(detailCert.x509?.not_before), mono: true },
    { key: 'na', label: '到期时间', value: `${formatDateTime(detailCert.x509?.not_after)} (${certStatusText(detailCert)})`, mono: true },
    { key: 'auto', label: '自动续签策略', value: detailCert.auto_renew ? `cert-manager (${detailCert.cert_manager_name}) · ${detailCert.issuer_kind}/${detailCert.issuer_name}` : '不支持（手工托管）' },
    ...(detailCert.validation_error ? [{ key: 'val_err', label: '校验异常', value: detailCert.validation_error, span: 2 as const }] : []),
    { key: 'key_notice', label: '私钥安全策略', value: '仅存储于 Kubernetes Secret tls.key，控制台永不回传或展示私钥明文', span: 2 },
  ] : []

  const needsSan = upsertMode === 'cert_manager' || upsertMode === 'self_signed'
  const lbl = 'mb-1 text-footnote text-ink-secondary'
  const pemClass = 'font-mono text-footnote'

  return (
    <>
      {certsApi.error && !certsApi.data ? (
        <ErrorState message={certsApi.error} retry={certsApi.retry} />
      ) : (
        <ListCard>
          <ResourceToolbar
            title="TLS 证书管理"
            badge={<Badge className="tabular-nums">{filtered.length}</Badge>}
            search={keyword}
            onSearchChange={(v) => { setKeyword(v); setPage(1) }}
            searchPlaceholder="搜索 Secret / 域名 / 签发者…"
            statusPills={statusPills}
            statusValue={statusFilter}
            onStatusChange={(v) => { setStatusFilter(v); setPage(1) }}
            cluster={cluster}
            namespace={namespace}
            extraLeft={
              <SegmentedControl
                size="sm"
                value={scope}
                onChange={(v) => { setScope(v); setPage(1) }}
                options={[
                  { value: 'namespace', label: '当前命名空间（可绑定）' },
                  { value: 'all', label: '全集群证书（只读）' },
                ]}
              />
            }
            onRefresh={() => setRefreshTick((t) => t + 1)}
            refreshing={certsApi.loading}
            createLabel={scope === 'namespace' ? '新增证书' : undefined}
            onCreate={scope === 'namespace' ? () => openUpsert('upload') : undefined}
            createPerm="secret.write"
            createScopeLevel="namespace"
          />
          {!isInitialLoading && filtered.length === 0 ? (
            <EmptyState variant="cluster" title="暂无匹配的 TLS 证书" hint="可点击右上角「新增证书」上传 PEM、创建 cert-manager 证书或生成自签名测试证书" />
          ) : (
            <DataTable<NginxCertSummary>
              rowKey={(r) => `${r.namespace}/${r.secret_name || (r as { id?: string }).id || ''}`}
              columns={columns}
              data={paged.items}
              isInitialLoading={isInitialLoading}
              skeletonRows={6}
              pagination={false}
              size="small"
              tableLayout="fixed"
              scroll={{ x: 1235 }}
            />
          )}
          {!isInitialLoading && filtered.length > pageSize && (
            <div className="flex justify-end px-4 py-2.5" style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
              <Pagination current={paged.page} pageSize={pageSize} total={paged.total} showSizeChanger onChange={(p, ps) => { setPage(p); setPageSize(ps) }} />
            </div>
          )}
        </ListCard>
      )}

      <Sheet open={Boolean(detailCert)} onOpenChange={(next) => { if (!next) setDetailCert(null) }}>
        <SheetContent width={640}>
          <SheetHeader>
            <SheetTitle>{detailCert ? `证书详情 · ${detailCert.secret_name}` : '证书详情'}</SheetTitle>
          </SheetHeader>
          <SheetBody>
            {detailCert && <CdsMetaGrid items={detailMeta} columns={2} />}
          </SheetBody>
        </SheetContent>
      </Sheet>

      <DialogModal
        title={isReplace ? `替换证书 · ${secretName}` : '新增 TLS 证书'}
        open={upsertOpen}
        onCancel={closeUpsert}
        width={620}
        footer={
          <>
            <CdsButton onClick={closeUpsert}>取消</CdsButton>
            <WriteOnly perm="secret.write" cluster={cluster} namespace={namespace} scopeLevel="namespace">
              <CdsButton variant="primary" loading={submitting} onClick={handleUpsert}>{isReplace ? '保存并更新' : '创建证书'}</CdsButton>
            </WriteOnly>
          </>
        }
      >
        <ReadonlyDisabled perm="secret.write" cluster={cluster} namespace={namespace} scopeLevel="namespace">
          <div className="mt-2 flex flex-col gap-3">
            <SegmentedControl
              block
              value={upsertMode}
              onChange={setUpsertMode}
              options={[
                { value: 'upload', label: '上传 / 粘贴 PEM' },
                { value: 'cert_manager', label: 'cert-manager 自动签发' },
                { value: 'self_signed', label: '自签名测试证书' },
              ]}
            />
            <div>
              <div className={lbl}>Secret 名称（命名空间 {namespace}）</div>
              <Input aria-label="Secret 名称" value={secretName} onChange={(e) => setSecretName(e.target.value)} disabled={isReplace || undefined} placeholder="例如：gateway-tls" />
            </div>
            {upsertMode === 'upload' && (
              <>
                <div>
                  <div className="mb-1 flex items-center justify-between">
                    <span className="text-footnote text-ink-secondary">证书公钥链 (tls.crt / PEM)</span>
                    <CdsButton size="sm" icon={<Upload size="1em" />} onClick={() => readPemFile('.crt,.pem,.cer', setCertPem)}>选择文件</CdsButton>
                  </div>
                  <Textarea rows={4} aria-label="证书公钥链" value={certPem} onChange={(e) => setCertPem(e.target.value)} placeholder="-----BEGIN CERTIFICATE-----" className={pemClass} />
                </div>
                <div>
                  <div className="mb-1 flex items-center justify-between">
                    <span className="text-footnote text-ink-secondary">证书私钥 (tls.key / PEM，提交后仅存 Secret 绝不回显)</span>
                    <CdsButton size="sm" icon={<Upload size="1em" />} onClick={() => readPemFile('.key,.pem', setKeyPem)}>选择文件</CdsButton>
                  </div>
                  <Textarea rows={4} aria-label="证书私钥" spellCheck={false} autoComplete="off" value={keyPem} onChange={(e) => setKeyPem(e.target.value)} placeholder="-----BEGIN PRIVATE KEY-----" className={pemClass} />
                </div>
              </>
            )}
            {upsertMode === 'cert_manager' && (
              <>
                {issuersApi.data && !issuersApi.data.cert_manager_installed && (
                  <Alert tone="warning" showIcon title="当前集群未检测到 cert-manager CRD，无法创建自动续签证书" />
                )}
                <div className="flex gap-2.5">
                  <div className="min-w-0 flex-1">
                    <div className={lbl}>签发器 (Issuer / ClusterIssuer)</div>
                    <Select aria-label="签发器" value={issuerVal || null} onValueChange={(v) => setIssuerVal(v ?? '')} placeholder="选择 Issuer" options={issuers.map((i) => ({ value: `${i.kind}:${i.name}`, label: `${i.kind}/${i.name}${i.ready ? '' : ' (NotReady)'}` }))} />
                  </div>
                  <div className="w-[200px] shrink-0">
                    <div className={lbl}>Certificate CR 名称</div>
                    <Input aria-label="Certificate CR 名称" value={cmName} onChange={(e) => setCmName(e.target.value)} placeholder="默认同 Secret 名" />
                  </div>
                </div>
                <div className="flex gap-2.5">
                  <div className="flex-1"><div className={lbl}>有效期 (duration)</div><Input aria-label="有效期" value={cmDuration} onChange={(e) => setCmDuration(e.target.value)} /></div>
                  <div className="flex-1"><div className={lbl}>提前续签窗口 (renewBefore)</div><Input aria-label="提前续签窗口" value={cmRenewBefore} onChange={(e) => setCmRenewBefore(e.target.value)} /></div>
                </div>
              </>
            )}
            {needsSan && (
              <>
                <div className="flex gap-2.5">
                  <div className="flex-1"><div className={lbl}>Common Name (CN)</div><Input aria-label="Common Name" value={commonName} onChange={(e) => setCommonName(e.target.value)} placeholder="gateway.example.com" /></div>
                  {upsertMode === 'self_signed' && <div className="w-[140px] shrink-0"><div className={lbl}>有效天数 (1-3650)</div><NumberInput min={1} max={3650} aria-label="有效天数" value={validityDays} onChange={(v) => setValidityDays(v ?? 365)} /></div>}
                </div>
                <div><div className={lbl}>DNS SAN（逗号或空格分隔）</div><Input aria-label="DNS SAN" value={dnsNamesText} onChange={(e) => setDnsNamesText(e.target.value)} placeholder="api.example.com, *.example.com" /></div>
                <div><div className={lbl}>IP SAN（可选，逗号分隔）</div><Input aria-label="IP SAN" value={ipSansText} onChange={(e) => setIpSansText(e.target.value)} placeholder="10.0.0.11" /></div>
              </>
            )}
            {isReplace && (upsertMode === 'upload' || upsertMode === 'self_signed') && (
              <WriteOnly perm={['helm.write', 'workload.write']} cluster={cluster} namespace={namespace} scopeLevel="namespace">
                <label className="flex items-center gap-2 text-body"><Checkbox checked={reloadAfter} onCheckedChange={setReloadAfter} />更新后立即零中断滚动重启 DaemonSet 生效</label>
              </WriteOnly>
            )}
          </div>
        </ReadonlyDisabled>
      </DialogModal>

      <ConfirmationDialog open={Boolean(renewTarget)} onClose={() => setRenewTarget(null)} onConfirm={confirmRenew} title="确认立即触发证书续签" icon={<RefreshCw size="1em" />} description={`将通过 cert-manager 触发 Certificate「${renewTarget?.cert_manager_name ?? ''}」立即重新签发。`} confirmLabel="立即续签" />
      <ConfirmationDialog open={Boolean(deleteTarget)} onClose={() => setDeleteTarget(null)} onConfirm={confirmDelete} variant="danger" icon={<ShieldCheck size="1em" />} title="确认删除 TLS 证书" description={`即将删除命名空间 ${deleteTarget?.namespace ?? ''} 下的 Secret「${deleteTarget?.secret_name ?? ''}」。此操作不可恢复。`} confirmLabel="确认删除">
        {deleteTarget?.auto_renew && <label className="flex items-center gap-2 text-body"><Checkbox checked={deleteCr} onCheckedChange={setDeleteCr} />同时删除关联的 cert-manager Certificate CR（{deleteTarget.cert_manager_name}）</label>}
      </ConfirmationDialog>
    </>
  )
}
