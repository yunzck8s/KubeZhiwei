import { useCallback, useEffect, useState } from 'react'
import { useParams, useSearchParams } from 'react-router-dom'
import {
  getClusterRegistry,
  getMarketAppDetail,
  getMarketApps,
  getMarketReleases,
  getMarketStatus,
  getMarketTask,
} from '../api/market'
import type { MarketReleaseItem } from '../api/market'
import { listMarketStacks, uninstallMarketStack } from '../api/marketStack'
import type { MarketStackInstanceView } from '../api/marketStack'
import { getMarketStorageSettings } from '../api/marketStorage'
import { useApp } from '../context/AppContext'
import { useAuth } from '../context/AuthContext'
import { useMessage } from '../components/ui/use-message'
import { useApi } from '../hooks/useApi'
import { useVisibilityPoll } from '../hooks/useVisibilityPoll'
import { observeOperation } from '../stores/localOperations'
import { useDebouncedValue } from '../hooks/useDebouncedValue'
import { findMatchedMarketRelease, isStackApp } from '../lib/marketModel'
import { MarketCatalogView } from './market/MarketCatalogView'
import type { MarketTab } from './market/MarketCatalogView'
import { MarketAppDetail } from './market/MarketAppDetail'
import { MarketUploadModal } from './market/MarketUploadModal'
import { MarketDeployWizard } from './market/MarketDeployWizard'
import { MarketDeployProgressStep } from './market/MarketDeployResultSteps'
import { MarketStackWizard } from './market/MarketStackWizard'
import { MarketRegistryDrawer } from './market/MarketRegistryDrawer'
import { MarketStorageDrawer } from './market/MarketStorageDrawer'

function ReleaseProgress({ taskId, appId }: { taskId: string; appId: string }) {
  const { cluster } = useApp()
  const auth = useAuth()
  const task = useApi(() => getMarketTask(taskId), [taskId], { resetKey: taskId })
  const data = task.data
  const visible = data && data.cluster === cluster && data.app_id === appId &&
    auth.canAccess('helm.read', { cluster, namespace: data.namespace, scopeLevel: 'namespace' })
  useEffect(() => {
    if (visible) observeOperation('helm', taskId, data.status, data.progress_pct)
  }, [taskId, visible, data])
  useVisibilityPoll(task.retry, 5_000, {
    enabled: Boolean(visible && ['pending', 'running'].includes(data.status) && !task.loading),
  })
  return visible ? <MarketDeployProgressStep taskId={taskId} taskState={data} /> : null
}

export function Market() {
  const { appId } = useParams<{ appId?: string }>()
  const [searchParams, setSearchParams] = useSearchParams()
  const taskId = searchParams.get('task')
  const { cluster, namespace, refreshToken, refresh } = useApp()
  const message = useMessage()
  const auth = useAuth()

  const canMarketRead = auth.me ? auth.canAccess('market.read', { scopeLevel: 'platform' }) : false
  const canHelmRead = auth.me
    ? auth.canAccess('helm.read', { cluster, namespace, scopeLevel: 'namespace' })
    : false

  const [activeTab, setActiveTab] = useState<MarketTab>(() =>
    !canMarketRead && canHelmRead ? 'releases' : 'catalog',
  )
  const [keyword, setKeyword] = useState('')
  const [category, setCategory] = useState('')
  const [runtimeType, setRuntimeType] = useState('')

  const [uploadOpen, setUploadOpen] = useState(false)
  const [uploadPresetAppId, setUploadPresetAppId] = useState<string | undefined>(undefined)
  const [registryOpen, setRegistryOpen] = useState(false)
  const [storageDrawerOpen, setStorageDrawerOpen] = useState(false)

  const [deployOpen, setDeployOpen] = useState(false)
  const [deployTargetAppId, setDeployTargetAppId] = useState<string>('')
  const [deployMode, setDeployMode] = useState<'install' | 'upgrade_image' | 'upgrade_chart'>('install')
  const [deployCluster, setDeployCluster] = useState<string | undefined>(undefined)
  const [deployChartVer, setDeployChartVer] = useState<string | undefined>(undefined)
  const [deployVariant, setDeployVariant] = useState<string | undefined>(undefined)
  const [deployRelease, setDeployRelease] = useState<MarketReleaseItem | null>(null)
  const [deployNs, setDeployNs] = useState<string | undefined>(undefined)
  const [deployRelName, setDeployRelName] = useState<string | undefined>(undefined)

  const [stackOpen, setStackOpen] = useState(false)
  const [stackMode, setStackMode] = useState<'install' | 'upgrade' | 'inspect'>('install')
  const [stackTargetAppId, setStackTargetAppId] = useState('')
  const [stackCluster, setStackCluster] = useState<string | undefined>(undefined)
  const [stackChartVer, setStackChartVer] = useState<string | undefined>(undefined)
  const [stackInstance, setStackInstance] = useState<MarketStackInstanceView | null>(null)

  const envKey = `${appId ?? '__catalog__'}/${cluster}/${namespace}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setKeyword('')
    setCategory('')
    setRuntimeType('')
    setStorageDrawerOpen(false)
    setRegistryOpen(false)
  }

  const debouncedKeyword = useDebouncedValue(keyword)
  const resetKey = `${cluster}/${namespace}`

  const statusApi = useApi(() => getMarketStatus(), [refreshToken], {
    enabled: canMarketRead,
    resetKey: 'market-status',
  })
  const storageApi = useApi(() => getMarketStorageSettings(), [refreshToken], {
    enabled: canMarketRead,
    resetKey: 'market-storage',
  })
  const appsApi = useApi(
    () => getMarketApps({ keyword: debouncedKeyword || undefined }),
    [debouncedKeyword, refreshToken],
    { enabled: !appId && canMarketRead, resetKey: 'market-apps' },
  )
  const stacksApi = useApi(
    () => listMarketStacks({ cluster: cluster || undefined, namespace: namespace || undefined }),
    [cluster, namespace, refreshToken],
    { enabled: !appId && canHelmRead, resetKey },
  )
  const releasesApi = useApi(
    () => getMarketReleases({ cluster: cluster || undefined, namespace: namespace || undefined }),
    [cluster, namespace, refreshToken],
    { enabled: !appId && canHelmRead, resetKey },
  )
  const detailApi = useApi(
    () => getMarketAppDetail(appId!),
    [appId, refreshToken],
    { enabled: Boolean(appId) && canMarketRead, resetKey: appId ?? 'none' },
  )
  const wizardDetailApi = useApi(
    () => getMarketAppDetail(deployTargetAppId),
    [deployTargetAppId, refreshToken],
    {
      enabled: Boolean(deployOpen && deployTargetAppId && deployTargetAppId !== appId && canMarketRead),
      resetKey: deployTargetAppId || 'none',
    },
  )
  const stackDetailApi = useApi(
    () => getMarketAppDetail(stackTargetAppId),
    [stackTargetAppId, refreshToken],
    {
      enabled: Boolean(stackOpen && stackTargetAppId && stackTargetAppId !== appId && canMarketRead),
      resetKey: stackTargetAppId || 'none',
    },
  )
  const registryApi = useApi(
    () => getClusterRegistry(cluster || undefined),
    [cluster, refreshToken],
    { enabled: registryOpen && canMarketRead, resetKey: cluster || 'default' },
  )

  const deployParam = searchParams.get('deploy')
  const qMode = searchParams.get('mode')
  const qCluster = searchParams.get('cluster') ?? undefined
  const qNs = searchParams.get('ns') ?? undefined
  const qRel = searchParams.get('release') ?? undefined
  const qChart = searchParams.get('chart') ?? undefined
  const qVariant = searchParams.get('variant') ?? undefined

  // 支持从 Helm 列表深度跳转：/market/:appId?deploy=1&mode=upgrade_image&cluster=...&ns=...&release=...
  // 必须等待 detailApi.data 就绪后再按 cluster + namespace + release_name 精确匹配目标 release 并清理 URL
  const deployQueryKey =
    appId && deployParam === '1' && detailApi.data
      ? `${appId}:${qMode ?? ''}:${qCluster ?? ''}:${qNs ?? ''}:${qRel ?? ''}:${qChart ?? ''}:${qVariant ?? ''}`
      : ''
  const [prevDeployQueryKey, setPrevDeployQueryKey] = useState('')
  if (prevDeployQueryKey !== deployQueryKey) {
    setPrevDeployQueryKey(deployQueryKey)
    if (deployQueryKey && detailApi.data) {
      const mode: 'install' | 'upgrade_image' | 'upgrade_chart' =
        qMode === 'upgrade_image' || qMode === 'upgrade_chart' ? qMode : 'install'
      const targetCluster = qCluster ?? (cluster || undefined)
      const matched = findMatchedMarketRelease(detailApi.data.releases, {
        cluster: targetCluster,
        namespace: qNs,
        releaseName: qRel,
      })
      setDeployTargetAppId(appId!)
      setDeployMode(mode)
      setDeployCluster(matched?.cluster || targetCluster)
      setDeployChartVer(qChart)
      setDeployVariant(matched?.variant || qVariant)
      setDeployRelease(matched)
      setDeployNs(matched?.namespace ?? qNs)
      setDeployRelName(matched?.release_name ?? qRel)
      setDeployOpen(true)
    }
  }

  useEffect(() => {
    if (!appId || deployParam !== '1' || !detailApi.data) return
    const nextParams = new URLSearchParams(searchParams)
    for (const key of ['deploy', 'mode', 'cluster', 'ns', 'release', 'chart', 'variant']) {
      nextParams.delete(key)
    }
    setSearchParams(nextParams, { replace: true })
  }, [appId, deployParam, detailApi.data, searchParams, setSearchParams])

  const handleWizardClose = useCallback(() => {
    setDeployOpen(false)
  }, [])

  const handleStackWizardClose = useCallback(() => {
    setStackOpen(false)
  }, [])

  const handleWizardFinished = useCallback(() => {
    refresh()
  }, [refresh])

  const handleUploadClose = useCallback(() => {
    setUploadOpen(false)
  }, [])

  const handleUploaded = useCallback(() => {
    refresh()
  }, [refresh])

  const handleInspectStack = useCallback(
    (inst: MarketStackInstanceView) => {
      setStackTargetAppId(inst.app_id)
      setStackMode('inspect')
      setStackCluster(inst.cluster || cluster || undefined)
      setStackChartVer(inst.chart_version)
      setStackInstance(inst)
      setStackOpen(true)
    },
    [cluster],
  )

  const handleUpgradeStack = useCallback(
    (inst: MarketStackInstanceView) => {
      setStackTargetAppId(inst.app_id)
      setStackMode('upgrade')
      setStackCluster(inst.cluster || cluster || undefined)
      setStackChartVer(inst.chart_version)
      setStackInstance(inst)
      setStackOpen(true)
    },
    [cluster],
  )

  const handleUninstallStack = useCallback(
    async (inst: MarketStackInstanceView) => {
      await uninstallMarketStack(inst.id)
      message.success(`Stack 实例 ${inst.instance_name} 已开始逆序卸载`)
      refresh()
    },
    [message, refresh],
  )

  const isCurrentAppWizard = Boolean(deployTargetAppId && deployTargetAppId === appId)
  const activeWizardDetail = isCurrentAppWizard ? detailApi.data : wizardDetailApi.data
  const activeWizardLoading = isCurrentAppWizard ? detailApi.loading : wizardDetailApi.loading
  const activeWizardError = isCurrentAppWizard ? detailApi.error : wizardDetailApi.error
  const retryWizardDetail = isCurrentAppWizard ? detailApi.retry : wizardDetailApi.retry

  const isCurrentAppStack = Boolean(stackTargetAppId && stackTargetAppId === appId)
  const activeStackDetail = isCurrentAppStack ? detailApi.data : stackDetailApi.data
  const activeStackLoading = isCurrentAppStack ? detailApi.loading : stackDetailApi.loading
  const activeStackError = isCurrentAppStack ? detailApi.error : stackDetailApi.error
  const retryStackDetail = isCurrentAppStack ? detailApi.retry : stackDetailApi.retry

  return (
    <div className="cds-page-enter" key={appId ? `detail-${appId}` : 'catalog'}>
      {appId && taskId && canMarketRead && <ReleaseProgress taskId={taskId} appId={appId} />}
      {appId ? (
        <MarketAppDetail
          appId={appId}
          canMarketRead={canMarketRead}
          detail={detailApi.data}
          loading={detailApi.loading}
          error={detailApi.error}
          onRetry={detailApi.retry}
          onRefresh={refresh}
          onOpenUpload={(preset) => {
            setUploadPresetAppId(preset)
            setUploadOpen(true)
          }}
          onOpenDeploy={(opts) => {
            setDeployTargetAppId(appId)
            setDeployMode(opts.mode)
            setDeployCluster(opts.release?.cluster || cluster || undefined)
            setDeployChartVer(opts.chartVersion)
            setDeployVariant(opts.variant ?? opts.release?.variant)
            setDeployRelease(opts.release ?? null)
            setDeployNs(opts.release?.namespace)
            setDeployRelName(opts.release?.release_name)
            setDeployOpen(true)
          }}
          onOpenStackWizard={(opts) => {
            setStackTargetAppId(appId)
            setStackMode(opts.mode)
            setStackCluster(opts.instance?.cluster || cluster || undefined)
            setStackChartVer(opts.chartVersion)
            setStackInstance(opts.instance ?? null)
            setStackOpen(true)
          }}
        />
      ) : (
        <MarketCatalogView
          cluster={cluster}
          canMarketRead={canMarketRead}
          canHelmRead={canHelmRead}
          status={statusApi.data}
          storageOverview={storageApi.data}
          apps={appsApi.data?.items ?? []}
          appsLoading={appsApi.loading}
          appsError={appsApi.error}
          stackInstances={stacksApi.data?.items ?? []}
          stacksLoading={stacksApi.loading}
          stacksError={stacksApi.error}
          releases={releasesApi.data?.items ?? []}
          adoptable={releasesApi.data?.adoptable ?? []}
          releasesLoading={releasesApi.loading}
          releasesError={releasesApi.error}
          activeTab={activeTab}
          onTabChange={setActiveTab}
          keyword={keyword}
          onKeywordChange={setKeyword}
          category={category}
          onCategoryChange={setCategory}
          runtimeType={runtimeType}
          onRuntimeTypeChange={setRuntimeType}
          onRefresh={refresh}
          onOpenUpload={() => {
            setUploadPresetAppId(undefined)
            setUploadOpen(true)
          }}
          onOpenRegistry={() => setRegistryOpen(true)}
          onOpenStorage={() => setStorageDrawerOpen(true)}
          onDeployApp={(targetId) => {
            const matchedApp = (appsApi.data?.items ?? []).find((a) => a.id === targetId)
            if (isStackApp(matchedApp)) {
              setStackTargetAppId(targetId)
              setStackMode('install')
              setStackCluster(cluster || undefined)
              setStackChartVer(undefined)
              setStackInstance(null)
              setStackOpen(true)
              return
            }
            setDeployTargetAppId(targetId)
            setDeployMode('install')
            setDeployCluster(cluster || undefined)
            setDeployChartVer(undefined)
            setDeployVariant(undefined)
            setDeployRelease(null)
            setDeployNs(undefined)
            setDeployRelName(undefined)
            setDeployOpen(true)
          }}
          onUpgradeRelease={(rel, mode) => {
            setDeployTargetAppId(rel.app_id)
            setDeployMode(mode)
            setDeployCluster(rel.cluster || cluster || undefined)
            setDeployChartVer(undefined)
            setDeployVariant(rel.variant)
            setDeployRelease(rel)
            setDeployNs(rel.namespace)
            setDeployRelName(rel.release_name)
            setDeployOpen(true)
          }}
          onInspectStack={handleInspectStack}
          onUpgradeStack={handleUpgradeStack}
          onUninstallStack={handleUninstallStack}
        />
      )}

      <MarketUploadModal
        open={uploadOpen}
        presetAppId={uploadPresetAppId}
        onClose={handleUploadClose}
        onUploaded={handleUploaded}
        onQuickDeploy={(res) => {
          setUploadOpen(false)
          if (res.package_kind === 'stack' || Boolean(res.stack_spec)) {
            setStackTargetAppId(res.app_id)
            setStackMode('install')
            setStackCluster(cluster || undefined)
            setStackChartVer(res.chart_version)
            setStackInstance(null)
            setStackOpen(true)
            return
          }
          setDeployTargetAppId(res.app_id)
          setDeployMode(res.change_type === 'image_only' ? 'upgrade_image' : 'install')
          setDeployCluster(cluster || undefined)
          setDeployChartVer(res.chart_version)
          setDeployVariant(res.variants?.[0]?.variant)
          setDeployRelease(null)
          setDeployNs(undefined)
          setDeployRelName(undefined)
          setDeployOpen(true)
        }}
      />

      <MarketDeployWizard
        open={deployOpen}
        detail={activeWizardDetail}
        detailLoading={activeWizardLoading}
        detailError={activeWizardError}
        onRetryDetail={retryWizardDetail}
        initialMode={deployMode}
        initialCluster={deployCluster}
        initialChartVersion={deployChartVer}
        initialVariant={deployVariant}
        initialRelease={deployRelease}
        initialNamespace={deployNs}
        initialReleaseName={deployRelName}
        onClose={handleWizardClose}
        onFinished={handleWizardFinished}
      />

      <MarketStackWizard
        open={stackOpen}
        mode={stackMode}
        detail={activeStackDetail}
        detailLoading={activeStackLoading}
        detailError={activeStackError}
        onRetryDetail={retryStackDetail}
        initialCluster={stackCluster}
        initialChartVersion={stackChartVer}
        initialInstance={stackInstance}
        onClose={handleStackWizardClose}
        onFinished={handleWizardFinished}
        onOpenUpload={(preset) => {
          setStackOpen(false)
          setUploadPresetAppId(preset || stackTargetAppId || undefined)
          setUploadOpen(true)
        }}
      />

      <MarketRegistryDrawer
        open={registryOpen}
        cluster={cluster}
        registry={registryApi.data}
        loading={registryApi.loading}
        onClose={() => setRegistryOpen(false)}
        onSaved={() => {
          setRegistryOpen(false)
          refresh()
        }}
      />

      <MarketStorageDrawer
        open={storageDrawerOpen}
        overview={storageApi.data}
        loading={storageApi.loading}
        onClose={() => setStorageDrawerOpen(false)}
        onChanged={refresh}
      />
    </div>
  )
}
