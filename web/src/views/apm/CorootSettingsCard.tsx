import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { Database, Plus, RefreshCw } from 'lucide-react'
import { deleteApmSettings, getApmSettings, testApmSettings } from '../../api/coroot'
import type { ApmDatasourceView } from '../../api/coroot'
import { isReadonly } from '../../api/auth'
import { getClusters } from '../../api/k8s'
import {
  Card,
  CdsButton,
  CdsMetaGrid,
  CopyButton,
  Dot,
  ErrorState,
  Loading,
  Mono,
  useCdsConfirm,
} from '../../components/ui'
import type { CdsMetaItem } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { Text } from '../../components/ui/typography'
import { useMessage } from '../../components/ui/use-message'
import { useApp } from '../../context/AppContext'
import { useOptionalAuth } from '../../context/AuthContext'
import { useApi } from '../../hooks/useApi'
import { ApmDatasourceModal } from './CorootDatasourceModal'
import { formatIsoShort, hasDatasourceFields, sourceLabel } from './corootSettingsModel'
import type { ModalState } from './corootSettingsModel'

const SECTION_BORDER = 'border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border)]'

export function CorootSettingsCard() {
  const message = useMessage()
  const confirm = useCdsConfirm()
  const auth = useOptionalAuth()
  const { cluster, clusterLabel, refresh } = useApp()

  const settingsApi = useApi(() => getApmSettings(cluster), [cluster], {
    resetKey: cluster,
  })
  const clustersApi = useApi(() => getClusters(), [], {
    resetKey: 'clusters',
  })

  const [modal, setModal] = useState<ModalState | null>(null)
  const [testingKey, setTestingKey] = useState<string | null>(null)

  const data = settingsApi.data
  const status = data?.status
  const activeClusterName = status?.cluster || clusterLabel || cluster || ''
  const canWriteApm = auth?.me
    ? auth.canAccess('agent.settings.manage', { scopeLevel: 'platform' }) ||
      auth.canAccess('monitor.observability.write', { cluster: activeClusterName, scopeLevel: 'cluster' })
    : !isReadonly()
  const clusterOptions = useMemo(() => clustersApi.data ?? [], [clustersApi.data])
  const hasGlobal = hasDatasourceFields(data?.default)
  const srcMeta = sourceLabel(data?.effectiveSource)

  const handleSaved = () => {
    message.success('原生 APM 数据源配置已写入 Secret 并立即生效')
    settingsApi.retry()
    refresh()
  }

  const handleQuickTest = async (entry: ApmDatasourceView) => {
    const key = entry.scope === 'cluster' ? `cluster:${entry.cluster}` : 'default'
    setTestingKey(key)
    try {
      const targetCluster = entry.scope === 'cluster' ? entry.cluster || activeClusterName : activeClusterName
      const res = await testApmSettings({
        scope: entry.scope === 'cluster' ? 'cluster' : 'default',
        cluster: entry.cluster,
        targetCluster,
        clickhouseAddr: entry.clickhouseAddr,
        clickhouseDatabase: entry.clickhouseDatabase,
        clickhouseUser: entry.clickhouseUser,
        metricsEndpoint: entry.metricsEndpoint,
      })
      if (res.metricsReady && res.clickhouseReady) {
        message.success(`指标引擎与 ClickHouse 均连通成功（集群 ${res.cluster || targetCluster}）`)
      } else if (res.metricsReady || res.clickhouseReady) {
        message.warning(
          `部分就绪：指标=${res.metricsReady ? 'OK' : '未就绪'}，ClickHouse=${res.clickhouseReady ? 'OK' : res.clickhouseError || '未就绪'}`,
        )
      } else {
        message.error(res.error || res.clickhouseError || res.metricsError || '连接测试失败')
      }
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setTestingKey(null)
    }
  }

  const handleRemove = (scope: 'default' | 'cluster', targetCluster?: string) => {
    confirm({
      title: scope === 'default' ? '清除全局默认 APM 数据源覆盖？' : `删除集群 ${targetCluster} 的独立数据源覆盖？`,
      children: (
        <div className="text-footnote leading-relaxed text-[var(--cds-text-secondary)]">
          {scope === 'default'
            ? '清除后将从 Secret 移除全局默认配置，回退至环境变量与集群内服务自动探测。'
            : '删除后该集群将回退使用全局默认配置或集群自动探测。'}
        </div>
      ),
      confirmLabel: scope === 'default' ? '清除' : '删除',
      cancelLabel: '取消',
      variant: 'danger',
      onConfirm: async () => {
        try {
          await deleteApmSettings({
            scope,
            cluster: targetCluster,
            statusCluster: cluster || undefined,
          })
          message.success(scope === 'default' ? '已清除全局默认配置' : `已移除集群 ${targetCluster} 覆盖`)
          settingsApi.retry()
          refresh()
        } catch (e) {
          message.error((e as Error).message)
        }
      },
    })
  }

  const statusMetaItems: CdsMetaItem[] = useMemo(() => {
    if (!status) return []
    return [
      {
        key: 'metrics',
        label: '指标与拓扑引擎 (VM / Prometheus)',
        value: (
          <div className="flex flex-wrap items-center gap-1.5">
            <Dot kind={status.metricsReady ? 'ready' : 'error'} />
            <Mono style={{ fontSize: 'var(--cds-font-size-footnote)' }}>
              {status.metricsReady
                ? `${status.metricsBackend || 'VictoriaMetrics / Prometheus'} (${status.metricsDetection || 'auto'})`
                : status.metricsError || '未探测到可用实例'}
            </Mono>
          </div>
        ),
      },
      {
        key: 'clickhouse',
        label: '链路与火焰图存储 (ClickHouse)',
        value: (
          <div className="flex flex-wrap items-center gap-1.5">
            <Dot kind={status.clickhouseReady ? 'ready' : 'clay'} />
            <Mono style={{ fontSize: 'var(--cds-font-size-footnote)' }}>
              {status.clickhouseReady
                ? `${status.clickhouseAddr || 'Native'} / ${status.clickhouseDatabase || 'default'} (${status.clickhouseDetection || 'auto'})`
                : status.clickhouseError || '未连接'}
            </Mono>
          </div>
        ),
      },
      {
        key: 'traces_ingest',
        label: 'OTLP 链路接收端点 (Java / SDK / eBPF)',
        value: (
          <div className="flex items-center gap-1.5">
            <Mono style={{ fontSize: 'var(--cds-font-size-footnote)' }}>
              {status.traceIngestUrl || 'http://kubea-service.default.svc:19191/v1/traces'}
            </Mono>
            <CopyButton
              text={status.traceIngestUrl || 'http://kubea-service.default.svc:19191/v1/traces'}
              size="xs"
            />
          </div>
        ),
      },
      {
        key: 'profiling',
        label: 'eBPF 剖析接收端点 (node-agent)',
        value: (
          <div className="flex items-center gap-1.5">
            <Mono style={{ fontSize: 'var(--cds-font-size-footnote)' }}>
              {status.profileIngestUrl || 'http://kubea-service.default.svc:19191/v1/profiles'}
            </Mono>
            {status.profileIngestUrl && <CopyButton text={status.profileIngestUrl} size="xs" />}
          </div>
        ),
      },
      {
        key: 'agents',
        label: '活跃 eBPF 探针节点',
        value: <Mono style={{ fontSize: 'var(--cds-font-size-footnote)' }}>{status.nodeAgentNodes} 台节点</Mono>,
      },
    ]
  }, [status])

  return (
    <>
      <Card pad="0" style={{ overflow: 'hidden', marginBottom: 16 }}>
        <div className={`flex flex-wrap items-center justify-between gap-2.5 px-5 py-4 ${SECTION_BORDER}`}>
          <div className="flex flex-wrap items-center gap-2.5">
            <Text strong size="body">
              原生 APM 可观测数据源 (VictoriaMetrics + ClickHouse)
            </Text>
            {status && (
              <span
                className={`inline-flex items-center gap-1.5 rounded-full bg-[var(--cds-surface-3)] px-2.5 py-0.5 text-footnote tabular-nums ${
                  status.connected ? 'text-[var(--cds-text-primary)]' : 'text-[var(--cds-text-secondary)]'
                }`}
              >
                <Dot kind={status.metricsReady && status.clickhouseReady ? 'ready' : status.connected ? 'clay' : 'error'} />
                <span>
                  {status.metricsReady && status.clickhouseReady
                    ? `双引擎就绪 · ${status.cluster || activeClusterName}`
                    : status.metricsReady
                      ? '指标就绪 · ClickHouse 待连接'
                      : status.clickhouseReady
                        ? 'ClickHouse 就绪 · 指标待连接'
                        : '数据源未就绪'}
                </span>
              </span>
            )}
            {status?.connected && (
              <Link
                to="/apm/applications"
                className="cds-link px-1 text-footnote [--cds-link-color:var(--cds-interact-text)] [--cds-link-hover-color:var(--cds-interact-hover)]"
              >
                进入应用全景 →
              </Link>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <SimpleTooltip title="重新探测数据源状态">
              <CdsButton
                size="icon"
                variant="secondary"
                aria-label="重新探测 APM 数据源状态"
                icon={<RefreshCw size={14} aria-hidden="true" className={settingsApi.loading ? 'animate-spin motion-reduce:animate-none' : undefined} />}
                onClick={() => settingsApi.retry()}
              />
            </SimpleTooltip>
            {canWriteApm && (
              <>
                <CdsButton
                  size="sm"
                  variant="secondary"
                  icon={<Plus size={14} aria-hidden="true" />}
                  onClick={() => setModal({ mode: 'create', initialScope: 'cluster' })}
                >
                  添加集群覆盖
                </CdsButton>
                <CdsButton
                  size="sm"
                  variant="primary"
                  icon={<Database size={14} aria-hidden="true" />}
                  onClick={() =>
                    setModal({
                      mode: hasGlobal ? 'edit' : 'create',
                      initialScope: 'default',
                      existing: hasGlobal ? data?.default : undefined,
                    })
                  }
                >
                  {hasGlobal ? '编辑全局数据源' : '配置全局数据源'}
                </CdsButton>
              </>
            )}
          </div>
        </div>

        <div className={`flex flex-wrap items-center justify-between gap-2 bg-[var(--cds-surface-2)] px-5 py-2.5 ${SECTION_BORDER}`}>
          <Text type="secondary" size="footnote" className="leading-relaxed">
            零 Coroot Server 架构：KubeZhiwei 直接聚合集群 VictoriaMetrics / Prometheus + K8s API 合成拓扑与健康审计，并直连 ClickHouse 读写链路与 eBPF 火焰图。Secret 位置：
            <Mono style={{ fontSize: 'var(--cds-font-size-footnote)', marginLeft: 4 }}>
              {data ? `${data.secretNamespace}/${data.secretName}` : 'default/kubea-apm-datasources'}
            </Mono>
          </Text>
          <div className="flex items-center gap-1.5">
            {data?.persistedInSecret && <Badge tone="success">Secret 已持久化</Badge>}
            <Badge tone={srcMeta.tone}>{srcMeta.text}</Badge>
          </div>
        </div>

        {settingsApi.loading && !data ? (
          <Loading />
        ) : settingsApi.error && !data ? (
          <ErrorState message={settingsApi.error} retry={() => settingsApi.retry()} />
        ) : (
          <div className="flex flex-col gap-4 px-5 py-4">
            {/* 1. 当前集群实时探测状态 */}
            <div>
              <Text strong size="body" className="mb-2 block">
                当前集群实时数据源状态 ({activeClusterName || '默认集群'})
              </Text>
              <CdsMetaGrid items={statusMetaItems} columns={2} size="sm" />
            </div>

            {/* 2. 全局默认覆盖配置 */}
            <div>
              <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
                <Text strong size="body">
                  全局默认覆盖配置
                </Text>
                {hasGlobal && canWriteApm && (
                  <div className="flex items-center gap-1.5">
                    <CdsButton
                      size="sm"
                      variant="secondary"
                      loading={testingKey === 'default'}
                      onClick={() => data?.default && handleQuickTest(data.default)}
                    >
                      测试连通性
                    </CdsButton>
                    <CdsButton
                      size="sm"
                      variant="secondary"
                      onClick={() =>
                        setModal({
                          mode: 'edit',
                          initialScope: 'default',
                          existing: data?.default,
                        })
                      }
                    >
                      编辑
                    </CdsButton>
                    <CdsButton size="sm" variant="secondary" onClick={() => handleRemove('default')}>
                      清除
                    </CdsButton>
                  </div>
                )}
              </div>

              {hasGlobal && data?.default ? (
                <div className="flex flex-wrap items-center gap-3 rounded-cds bg-[var(--cds-surface-3)] px-3.5 py-2.5 text-footnote">
                  <span>
                    ClickHouse:{' '}
                    <Mono>
                      {data.default.clickhouseAddr || '(自动探测)'} / {data.default.clickhouseDatabase || 'default'}
                    </Mono>
                  </span>
                  <span>
                    账号: <Mono>{data.default.clickhouseUser || 'default'}</Mono>
                  </span>
                  <Badge tone={data.default.passwordSet ? 'success' : 'neutral'}>
                    {data.default.passwordSet ? '密码已加密持久化' : '免密 / 继承环境密码'}
                  </Badge>
                  {data.default.metricsEndpoint && (
                    <span>
                      指标地址: <Mono>{data.default.metricsEndpoint}</Mono>
                    </span>
                  )}
                  {data.default.updatedAt && (
                    <span className="text-caption tabular-nums text-[var(--cds-text-tertiary)]">
                      更新于 {formatIsoShort(data.default.updatedAt)}
                    </span>
                  )}
                </div>
              ) : (
                <div className="rounded-cds bg-[var(--cds-surface-3)] px-3.5 py-2.5 text-footnote text-[var(--cds-text-secondary)]">
                  当前使用集群内 Service 自动发现与环境变量默认配置；如需指定外部 ClickHouse 或独立凭据，可点击右上角「配置全局数据源」。
                </div>
              )}
            </div>

            {/* 3. 按集群单独覆盖列表 */}
            {(data?.clusters?.length ?? 0) > 0 && (
              <div>
                <Text strong size="body" className="mb-2 block">
                  按集群单独覆盖 · <span className="tabular-nums">{data!.clusters.length}</span> 个集群
                </Text>
                <div className="flex flex-col gap-2">
                  {data!.clusters.map((item) => {
                    const rowKey = `cluster:${item.cluster}`
                    return (
                      <div
                        key={rowKey}
                        className="flex flex-wrap items-center justify-between gap-2.5 rounded-cds bg-[var(--cds-surface-3)] px-3.5 py-2.5"
                      >
                        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2.5">
                          <Badge tone="warning">{item.cluster}</Badge>
                          <div className="text-footnote text-[var(--cds-text-primary)]">
                            ClickHouse <Mono>{item.clickhouseAddr || '(继承全局/自动探测)'}</Mono>
                            <span className="mx-2 text-[var(--cds-text-tertiary)]">·</span>库 <Mono>{item.clickhouseDatabase || 'default'}</Mono>
                            <span className="mx-2 text-[var(--cds-text-tertiary)]">·</span>
                            {item.passwordSet ? (
                              <Badge tone="success">独立密码已保存</Badge>
                            ) : (
                              <span className="text-[var(--cds-text-secondary)]">继承默认凭据</span>
                            )}
                          </div>
                        </div>

                        {canWriteApm && (
                          <div className="flex items-center gap-1.5">
                            <CdsButton
                              size="sm"
                              variant="secondary"
                              loading={testingKey === rowKey}
                              onClick={() => handleQuickTest(item)}
                            >
                              测试连通性
                            </CdsButton>
                            <CdsButton
                              size="sm"
                              variant="secondary"
                              onClick={() =>
                                setModal({
                                  mode: 'edit',
                                  initialScope: 'cluster',
                                  existing: item,
                                })
                              }
                            >
                              编辑
                            </CdsButton>
                            <CdsButton size="sm" variant="secondary" onClick={() => handleRemove('cluster', item.cluster)}>
                              删除
                            </CdsButton>
                          </div>
                        )}
                      </div>
                    )
                  })}
                </div>
              </div>
            )}
          </div>
        )}
      </Card>

      {modal && (
        <ApmDatasourceModal
          modal={modal}
          clusterOptions={clusterOptions}
          activeClusterName={activeClusterName}
          onClose={() => setModal(null)}
          onSaved={handleSaved}
        />
      )}
    </>
  )
}
