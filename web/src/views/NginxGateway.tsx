import { useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { ChartColumn, History, RefreshCw, Rocket, RotateCw, Store } from 'lucide-react'
import {
  getNginxGatewayCertificates,
  getNginxGatewayDetail,
  getNginxGatewayInstances,
  isGatewayConfigDirty,
  reloadNginxGatewayDaemonSet,
  setNginxGatewayAutoReload,
} from '../api/nginxGateway'
import type { NginxGatewayConfigSpec, NginxGatewayInstanceSummary, NginxGatewayTab } from '../api/nginxGateway'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { Card, CdsButton, CodeBlock, EmptyState, ErrorState, Mono, PageHeader, SegmentedControl, SkeletonBlock, StatusDot, WriteOnly, useCdsConfirm } from '../components/ui'
import { Alert } from '../components/ui/alert'
import { Badge } from '../components/ui/badge'
import { Select } from '../components/ui/select'
import { Switch } from '../components/ui/switch'
import { SimpleTooltip } from '../components/ui/tooltip'
import { useMessage } from '../components/ui/use-message'
import { SitesLocationsTab } from './nginx-gateway/SitesLocationsTab'
import { CertificatesTab } from './nginx-gateway/CertificatesTab'
import { UpstreamsTab } from './nginx-gateway/UpstreamsTab'
import { ParamsTab } from './nginx-gateway/ParamsTab'
import { ConfigPreviewModal } from './nginx-gateway/ConfigPreviewModal'
import { HistoryDrawer } from './nginx-gateway/HistoryDrawer'

const instanceKey = (inst: Pick<NginxGatewayInstanceSummary, 'cluster' | 'namespace' | 'release_name'>) =>
  `${inst.cluster}/${inst.namespace}/${inst.release_name}`

export function NginxGateway() {
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const { cluster, namespace, refreshToken, refresh } = useApp()
  const message = useMessage()
  const confirm = useCdsConfirm()

  const qTab = searchParams.get('tab') as NginxGatewayTab | null
  const qNs = searchParams.get('ns') ?? ''
  const qRel = searchParams.get('release') ?? ''

  const [activeTab, setActiveTab] = useState<NginxGatewayTab>(() =>
    qTab && ['sites', 'certs', 'upstreams', 'params', 'rendered'].includes(qTab) ? qTab : 'sites',
  )
  const [prevQTab, setPrevQTab] = useState(qTab)
  if (prevQTab !== qTab) {
    setPrevQTab(qTab)
    if (qTab && ['sites', 'certs', 'upstreams', 'params', 'rendered'].includes(qTab)) {
      setActiveTab(qTab)
    }
  }
  const [selectedKey, setSelectedKey] = useState('')
  const [draftConfig, setDraftConfig] = useState<NginxGatewayConfigSpec | null>(null)
  const [paramsEditMode, setParamsEditMode] = useState<'visual' | 'raw'>('visual')
  const [rawDraft, setRawDraft] = useState<string | null>(null)
  const [renderedFile, setRenderedFile] = useState<'default_conf' | 'nginx_conf' | 'values' | 'manifest'>('default_conf')
  const [certAction, setCertAction] = useState<{ mode: 'upload' | 'cert_manager' | 'self_signed'; secretName?: string } | null>(null)
  const [previewOpen, setPreviewOpen] = useState(false)
  const [previewMode, setPreviewMode] = useState<'structured' | 'raw_values'>('structured')
  const [rawValuesForPreview, setRawValuesForPreview] = useState<string | undefined>(undefined)
  const [historyOpen, setHistoryOpen] = useState(false)
  const [reloading, setReloading] = useState(false)
  const [togglingAutoReload, setTogglingAutoReload] = useState(false)

  const envKey = `${cluster}/${namespace}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setSelectedKey('')
    setDraftConfig(null)
    setRawDraft(null)
    setCertAction(null)
    setRenderedFile('default_conf')
    setPreviewOpen(false)
    setHistoryOpen(false)
  }

  const instancesApi = useApi(() => getNginxGatewayInstances(cluster || undefined), [cluster, refreshToken], { resetKey: cluster || 'default' })
  const instances = useMemo(() => {
    const raw = instancesApi.data ?? []
    if (!namespace) return raw
    const inNs = raw.filter((it) => it.namespace === namespace)
    return inNs.length > 0 ? inNs : raw
  }, [instancesApi.data, namespace])

  const selectedInstance = useMemo(() => {
    if (instances.length === 0) return null
    if (selectedKey) {
      const hit = instances.find((it) => instanceKey(it) === selectedKey)
      if (hit) return hit
    }
    if (qNs && qRel) {
      const qHit = instances.find((it) => it.namespace === qNs && it.release_name === qRel)
      if (qHit) return qHit
    }
    return instances[0]
  }, [instances, selectedKey, qNs, qRel])

  const detailResetKey = selectedInstance ? instanceKey(selectedInstance) : 'none'
  const detailApi = useApi(
    () => getNginxGatewayDetail({ cluster: selectedInstance?.cluster || cluster || undefined, namespace: selectedInstance!.namespace, release_name: selectedInstance!.release_name }),
    [selectedInstance?.cluster, selectedInstance?.namespace, selectedInstance?.release_name, refreshToken],
    { enabled: Boolean(selectedInstance), resetKey: detailResetKey },
  )
  const certsApi = useApi(
    () => getNginxGatewayCertificates({ cluster: selectedInstance?.cluster || cluster || undefined, namespace: selectedInstance!.namespace, scope: 'namespace' }),
    [selectedInstance?.cluster, selectedInstance?.namespace, refreshToken],
    { enabled: Boolean(selectedInstance), resetKey: selectedInstance ? `${selectedInstance.cluster}/${selectedInstance.namespace}` : 'none' },
  )

  const detailSyncKey = detailApi.data ? `${instanceKey(detailApi.data.summary)}:${detailApi.data.summary.revision}:${detailApi.data.values_yaml.length}` : ''
  const [prevDetailSyncKey, setPrevDetailSyncKey] = useState('')
  if (prevDetailSyncKey !== detailSyncKey) {
    setPrevDetailSyncKey(detailSyncKey)
    setDraftConfig(detailApi.data ? JSON.parse(JSON.stringify(detailApi.data.config)) as NginxGatewayConfigSpec : null)
    setRawDraft(null)
  }

  const effectiveConfig = draftConfig ?? detailApi.data?.config ?? null
  const effectiveRawYaml = rawDraft ?? detailApi.data?.values_yaml ?? ''
  const hasDirty = useMemo(() => isGatewayConfigDirty(detailApi.data?.config, draftConfig), [detailApi.data?.config, draftConfig])
  const rawDirty = rawDraft !== null && detailApi.data?.values_yaml !== undefined && rawDraft !== detailApi.data.values_yaml
  const anyDirty = hasDirty || rawDirty
  const summary = detailApi.data?.summary ?? selectedInstance
  const effCluster = summary?.cluster || cluster || ''
  const effNs = summary?.namespace || ''
  const effRel = summary?.release_name || ''
  const canWrite = Boolean(detailApi.data?.can_write)
  const tlsSync = detailApi.data?.tls_sync_status ?? summary?.tls_sync_status
  const tlsPending = Boolean(tlsSync?.reload_pending)

  function handleSelectInstance(val: string) {
    if (selectedInstance && val === instanceKey(selectedInstance)) return
    if (anyDirty) {
      confirm({
        title: '存在未应用的配置修改',
        description: '切换网关实例将丢弃当前未应用的草稿与 Raw YAML 修改，是否继续？',
        variant: 'danger',
        confirmLabel: '丢弃并切换',
        onConfirm: () => {
          setSelectedKey(val)
          setDraftConfig(null)
          setRawDraft(null)
        },
      })
      return
    }
    setSelectedKey(val)
    setDraftConfig(null)
    setRawDraft(null)
  }

  function handleTabChange(nextTab: NginxGatewayTab) {
    setActiveTab(nextTab)
    const nextParams = new URLSearchParams(searchParams)
    nextParams.set('tab', nextTab)
    setSearchParams(nextParams, { replace: true })
  }

  function openPreview(mode: 'structured' | 'raw_values', rawYaml?: string) {
    setPreviewMode(mode)
    setRawValuesForPreview(rawYaml)
    setPreviewOpen(true)
  }

  async function handleReloadDaemonSet() {
    if (!effNs || !effRel) return
    setReloading(true)
    try {
      await reloadNginxGatewayDaemonSet({ cluster: effCluster || undefined, namespace: effNs, release_name: effRel })
      message.success(`已触发 ${effNs}/${effRel} DaemonSet 零中断滚动重启`)
      refresh()
    } catch (e) {
      message.error((e as Error).message || '触发滚动重启失败')
    } finally {
      setReloading(false)
    }
  }

  async function handleToggleAutoReload(enabled: boolean) {
    if (!effNs || !effRel) return
    setTogglingAutoReload(true)
    try {
      await setNginxGatewayAutoReload({ cluster: effCluster || undefined, namespace: effNs, release_name: effRel, enabled })
      message.success(enabled ? '已开启证书轮换自动重载' : '已关闭证书轮换自动重载')
      refresh()
    } catch (e) {
      message.error((e as Error).message || '更新自动重载设置失败')
    } finally {
      setTogglingAutoReload(false)
    }
  }

  const renderedPayload = useMemo(() => {
    const d = detailApi.data
    if (!d) return { code: '', language: 'nginx', filename: 'conf.d/default.conf' }
    if (renderedFile === 'nginx_conf') return { code: d.rendered_nginx_conf || '', language: 'nginx', filename: 'nginx.conf' }
    if (renderedFile === 'values') return { code: d.values_yaml || '', language: 'yaml', filename: 'values.yaml' }
    if (renderedFile === 'manifest') return { code: d.rendered_manifest || '', language: 'yaml', filename: 'manifest.yaml' }
    return { code: d.rendered_default_conf || '', language: 'nginx', filename: 'conf.d/default.conf' }
  }, [detailApi.data, renderedFile])

  return (
    <div className="cds-page-enter">
      <PageHeader
        title="Nginx 网关"
        badge={summary ? (
          <StatusDot
            kind={tlsPending ? 'warning' : summary.ready_pods >= summary.desired_pods && summary.desired_pods > 0 ? 'ready' : 'error'}
            label={<span className="tabular-nums">{tlsPending ? '证书待重载生效' : `${summary.ready_pods}/${summary.desired_pods} Pods`}</span>}
          />
        ) : undefined}
        center={
          <SegmentedControl<NginxGatewayTab>
            size="sm"
            value={activeTab}
            onChange={handleTabChange}
            options={[
              { value: 'sites', label: '站点与路由' },
              { value: 'certs', label: '证书管理' },
              { value: 'upstreams', label: 'Upstream' },
              { value: 'params', label: '参数调优' },
              { value: 'rendered', label: '实时配置' },
            ]}
          />
        }
        right={
          <div className="flex flex-wrap items-center gap-2">
            <div className="min-w-[200px]">
              <Select
                size="sm"
                aria-label="选择网关实例"
                placeholder="选择网关实例"
                value={selectedInstance ? instanceKey(selectedInstance) : null}
                disabled={instances.length === 0 || undefined}
                options={instances.map((it) => ({ value: instanceKey(it), label: `${it.namespace}/${it.release_name} · #${it.revision}` }))}
                onValueChange={(v) => { if (v) handleSelectInstance(v) }}
              />
            </div>
            {summary && (
              <WriteOnly perm={['helm.write', 'workload.write']} scopeLevel="namespace" cluster={effCluster} namespace={effNs}>
                <SimpleTooltip title="cert-manager 续签后自动滚动重载 DaemonSet（默认开启）">
                  <div className="flex items-center gap-1.5">
                    <span className="text-footnote text-ink-secondary">自动重载</span>
                    <Switch size="sm" aria-label="自动重载" checked={summary.auto_reload_enabled} loading={togglingAutoReload} onCheckedChange={handleToggleAutoReload} />
                  </div>
                </SimpleTooltip>
                <CdsButton size="sm" variant="tinted" icon={<RotateCw size="1em" />} loading={reloading} onClick={handleReloadDaemonSet}>
                  {tlsPending ? '重载生效' : '滚动重载'}
                </CdsButton>
              </WriteOnly>
            )}
            <CdsButton size="sm" icon={<History size="1em" />} disabled={!summary || undefined} onClick={() => setHistoryOpen(true)}>历史</CdsButton>
            <CdsButton size="sm" icon={<ChartColumn size="1em" />} onClick={() => navigate('/nginx-analytics')}>流量分析</CdsButton>
            <CdsButton size="sm" icon={<Store size="1em" />} onClick={() => navigate('/market')}>应用市场</CdsButton>
            <SimpleTooltip title="刷新">
              <CdsButton size="icon" icon={<RefreshCw size="1em" className={instancesApi.loading || detailApi.loading ? 'animate-spin motion-reduce:animate-none' : undefined} />} aria-label="刷新 Nginx 网关" onClick={refresh} />
            </SimpleTooltip>
            {(activeTab === 'sites' || activeTab === 'rendered') && (
              <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={effCluster} namespace={effNs}>
                <CdsButton size="sm" variant="primary" icon={<Rocket size="1em" />} disabled={!detailApi.data || undefined} onClick={() => openPreview(rawDirty && paramsEditMode === 'raw' ? 'raw_values' : 'structured', rawDirty && paramsEditMode === 'raw' ? effectiveRawYaml : undefined)}>
                  {anyDirty ? '预览并应用 *' : '预览并应用'}
                </CdsButton>
              </WriteOnly>
            )}
          </div>
        }
      />

      {instancesApi.error && !instancesApi.data ? (
        <ErrorState message={instancesApi.error} retry={instancesApi.retry} />
      ) : instancesApi.loading && !instancesApi.data ? (
        <Card><SkeletonBlock rows={6} label="正在发现集群中的 nginx-proxy 网关实例…" /></Card>
      ) : instances.length === 0 ? (
        <Card>
          <EmptyState
            title="当前集群未发现 nginx-proxy 网关实例"
            hint="请前往「应用市场」部署 nginx-proxy Chart，或切换顶部集群 / 命名空间。"
            action={<CdsButton variant="tinted" icon={<Store size="1em" />} onClick={() => navigate('/market')}>前往应用市场</CdsButton>}
          />
        </Card>
      ) : detailApi.error && !detailApi.data ? (
        <ErrorState message={detailApi.error} retry={detailApi.retry} />
      ) : !detailApi.data || !effectiveConfig ? (
        <Card><SkeletonBlock rows={7} label="正在解析 nginx-proxy Helm Values 与渲染配置…" /></Card>
      ) : (
        <div className="flex flex-col gap-2.5">
          {(detailApi.data.drift_warnings ?? []).length > 0 && (
            <Alert
              tone="warning"
              showIcon
              title="检测到受管配置块存在外部手工编辑漂移"
              description={(detailApi.data.drift_warnings ?? []).join('；')}
            />
          )}

          {tlsPending && (
            <Alert
              tone="warning"
              showIcon
              title="检测到 TLS Secret 指纹变化，DaemonSet 尚未滚动重载"
              description={`待同步证书：${(tlsSync?.pending_secrets ?? []).join(', ') || '已绑定证书'}。${tlsSync?.message ?? ''}`}
              action={
                <WriteOnly perm={['helm.write', 'workload.write']} scopeLevel="namespace" cluster={effCluster} namespace={effNs}>
                  <CdsButton size="sm" variant="tinted" loading={reloading} onClick={handleReloadDaemonSet}>立即零中断滚动重启</CdsButton>
                </WriteOnly>
              }
            />
          )}

          {anyDirty && (
            <Alert
              tone="info"
              showIcon
              title={rawDirty && hasDirty ? '存在未提交的结构化与 Raw YAML 配置修改' : rawDirty ? '存在未提交的 Raw Values YAML 修改' : '存在未提交的结构化配置修改'}
              description="当前修改仅保存在浏览器草稿中，预览并应用将执行端口校验、K8s 清单合规审查与 Pod 沙箱 nginx -t。"
              action={
                <div className="flex gap-2">
                  <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={effCluster} namespace={effNs}>
                    <CdsButton
                      size="sm"
                      variant="primary"
                      onClick={() => openPreview(rawDirty && paramsEditMode === 'raw' ? 'raw_values' : 'structured', rawDirty && paramsEditMode === 'raw' ? effectiveRawYaml : undefined)}
                    >
                      预览并应用
                    </CdsButton>
                  </WriteOnly>
                  <CdsButton
                    size="sm"
                    onClick={() => {
                      setDraftConfig(JSON.parse(JSON.stringify(detailApi.data!.config)) as NginxGatewayConfigSpec)
                      setRawDraft(null)
                    }}
                  >
                    放弃修改
                  </CdsButton>
                </div>
              }
            />
          )}

          {activeTab === 'sites' && (
            <SitesLocationsTab
              cluster={effCluster}
              namespace={effNs}
              canWrite={canWrite}
              sites={effectiveConfig.sites}
              upstreams={effectiveConfig.upstreams}
              certs={certsApi.data?.items ?? []}
              serviceType={effectiveConfig.params.service_type}
              chartDefaults={detailApi.data.chart_default_locations}
              chartDefaultsError={detailApi.data.chart_default_locations_error}
              chartDefaultsWarnings={detailApi.data.chart_default_locations_warnings}
              hasUnsavedChanges={anyDirty}
              onChange={(nextSites) => setDraftConfig({ ...effectiveConfig, sites: nextSites })}
              onPreviewApply={() => openPreview('structured')}
              onGoToCerts={(act) => { setCertAction(act ?? null); handleTabChange('certs') }}
            />
          )}

          {activeTab === 'certs' && (
            <CertificatesTab
              cluster={effCluster}
              namespace={effNs}
              releaseName={effRel}
              sites={effectiveConfig.sites}
              initialAction={certAction}
              onClearInitialAction={() => setCertAction(null)}
              onSaved={refresh}
              onNavigateCertsReload={handleReloadDaemonSet}
            />
          )}

          {activeTab === 'upstreams' && (
            <UpstreamsTab
              cluster={effCluster}
              namespace={effNs}
              upstreams={effectiveConfig.upstreams}
              sites={effectiveConfig.sites}
              hasUnsavedChanges={anyDirty}
              onChange={(nextUpstreams) => setDraftConfig({ ...effectiveConfig, upstreams: nextUpstreams })}
              onPreviewApply={() => openPreview('structured')}
            />
          )}

          {activeTab === 'params' && (
            <ParamsTab
              cluster={effCluster}
              namespace={effNs}
              canWrite={canWrite}
              params={effectiveConfig.params}
              valuesYaml={detailApi.data.values_yaml}
              defaultValuesYaml={detailApi.data.default_values_yaml}
              editMode={paramsEditMode}
              onEditModeChange={setParamsEditMode}
              rawDraft={effectiveRawYaml}
              onRawDraftChange={(val) => setRawDraft(val)}
              hasUnsavedChanges={hasDirty}
              onChangeParams={(nextParams) => setDraftConfig({ ...effectiveConfig, params: nextParams })}
              onPreviewStructured={() => openPreview('structured')}
              onPreviewRawYaml={(yamlStr) => openPreview('raw_values', yamlStr)}
            />
          )}

          {activeTab === 'rendered' && (
            <Card>
              <div className="mb-2.5 flex flex-wrap items-center justify-between gap-2.5">
                <SegmentedControl<'default_conf' | 'nginx_conf' | 'values' | 'manifest'>
                  size="sm"
                  value={renderedFile}
                  onChange={setRenderedFile}
                  options={[
                    { value: 'default_conf', label: 'conf.d/default.conf' },
                    { value: 'nginx_conf', label: 'nginx.conf' },
                    { value: 'values', label: 'values.yaml' },
                    ...(detailApi.data.rendered_manifest ? [{ value: 'manifest' as const, label: 'K8s Manifest' }] : []),
                  ]}
                />
                <div className="flex items-center gap-2">
                  <Mono style={{ fontSize: 'var(--cds-font-size-footnote)', color: 'var(--cds-text-tertiary)' }}>{summary?.chart} {summary?.chart_version} · Rev #{summary?.revision}</Mono>
                  <Badge>{effectiveConfig.params.service_type}</Badge>
                </div>
              </div>
              <CodeBlock code={renderedPayload.code} language={renderedPayload.language} filename={renderedPayload.filename} maxHeight={560} />
            </Card>
          )}
        </div>
      )}

      {summary && (
        <>
          <ConfigPreviewModal
            open={previewOpen}
            onClose={() => setPreviewOpen(false)}
            cluster={effCluster}
            namespace={effNs}
            releaseName={effRel}
            mode={previewMode}
            config={previewMode === 'structured' ? effectiveConfig ?? undefined : undefined}
            valuesYaml={previewMode === 'raw_values' ? rawValuesForPreview : undefined}
            expectedRevision={summary.revision}
            onApplied={(res) => {
              setPreviewOpen(false)
              if (res.revision === detailApi.data?.summary.revision) {
                setDraftConfig(null)
                setRawDraft(null)
              }
              refresh()
            }}
          />
          <HistoryDrawer
            open={historyOpen}
            onClose={() => setHistoryOpen(false)}
            cluster={effCluster}
            namespace={effNs}
            releaseName={effRel}
            currentRevision={summary.revision}
            onRolledBack={(res) => {
              if (res.revision === detailApi.data?.summary.revision) {
                setDraftConfig(null)
                setRawDraft(null)
              }
              refresh()
            }}
          />
        </>
      )}
    </div>
  )
}
