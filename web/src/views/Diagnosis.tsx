// 内存诊断 —— 堆内存 Dump 触发 · 历史记录 · Loki 自动 OOM 巡检 · 对象存储 (S3) 配置。
// 集群/命名空间沿用顶栏上下文。
import { useEffect, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { AlertTriangle, CirclePlus, Database, FileText, Radar, RefreshCw, Server } from 'lucide-react'
import { useApp } from '../context/AppContext'
import { useOptionalAuth } from '../context/AuthContext'
import { useApi } from '../hooks/useApi'
import {
  cleanupDumps,
  dumpDownloadURL,
  getAutoDumpStats,
  getAutoDumpStatus,
  getDumpConfig,
  getDumpPresignedURL,
  getPods,
  listDumpRecords,
  startAutoDump,
  stopAutoDump,
  testLokiConnection,
  testMinioConnection,
} from '../api/k8s'
import type { AutoDumpStats, AutoDumpStatus, DumpConfig, DumpRecord, Pod } from '../api/types'
import { Alert } from '../components/ui/alert'
import { Badge as Tag, CountBadge } from '../components/ui/badge'
import { DataTable } from '../components/ui/data-table'
import { DialogModal } from '../components/ui/dialog'
import { dumpFailure } from '../lib/dumpFailure'
import type { DataColumn } from '../components/ui/data-table-model'
import { useMessage } from '../components/ui/use-message'
import { Card, CardTitle, CdsButton, CdsKpiCard, CdsMetaGrid, CopyButton, Dot, EmptyState, ErrorState, Loading, MiddleEllipsisMono, Mono, PageHeader, SegmentedControl, WriteOnly, useCdsConfirm } from '../components/ui'
import { isReadonly } from '../api/auth'
import { copyTextToClipboard } from '../lib/clipboard'
import { DumpTriggerPanel, Hint } from '../components/stability'
import { CellLine } from './workloads/CellLine'
import { RowLinkButton } from './workloads/RowLinkButton'
import type { ToastFn } from '../components/stability'
import { formatBytes, formatDateTime, formatTime } from '../lib/format'
import { RadarBg } from '../components/motion/RadarBg'
import { TimelineBeam } from '../components/motion/TimelineBeam'

type Tab = 'trigger' | 'records' | 'auto' | 'minio'

function Kpi({ icon, iconColor, valueColor, value, label }: { icon: React.ReactNode; iconColor: string; valueColor?: string; value: React.ReactNode; label: string }) {
  return <CdsKpiCard label={label} icon={icon} accentColor={iconColor} valueColor={valueColor} value={value} />
}

export function Diagnosis() {
  const { cluster, namespace, refreshToken } = useApp()
  const auth = useOptionalAuth()
  const message = useMessage()
  // 「Dump 触发」整个 tab 都是写操作，按 oom.manage 收紧（无 auth.me 时回退角色字符串），无权则落到记录页
  const canManageDump = auth?.me
    ? auth.canAccess('oom.manage', { cluster, namespace, scopeLevel: 'namespace' })
    : !isReadonly()
  const [tab, setTab] = useState<Tab>(canManageDump ? 'trigger' : 'records')
  const [params, setParams] = useSearchParams()
  const dumpId = params.get('dump')
  const activeTab: Tab = dumpId || (!canManageDump && tab === 'trigger') ? 'records' : tab
  const [tick, setTick] = useState(0)
  const [manualTick, setManualTick] = useState(0)
  const [busy, setBusy] = useState(false)

  const flash: ToastFn = (msg, tone) => {
    if (tone === 'ok') message.success(msg)
    else message.error(msg)
  }

  // 页面打开且前台可见期间轮询自动监控 status / stats / records（15s）；静态存储配置与 Pod 列表仅随手动刷新重拉
  useEffect(() => {
    const t = setInterval(() => {
      if (document.hidden) return
      setTick((x) => x + 1)
    }, 15000)
    return () => clearInterval(t)
  }, [])

  const config = useApi(getDumpConfig, [refreshToken, manualTick])
  const autoStatus = useApi(getAutoDumpStatus, [refreshToken, tick])
  const autoStats = useApi(getAutoDumpStats, [refreshToken, tick])
  const records = useApi(() => listDumpRecords().catch(() => []), [refreshToken, tick, dumpId])
  const pods = useApi(
    () => getPods({ cluster, namespace }, '', 1, 500),
    [cluster, namespace, refreshToken, manualTick],
    { enabled: Boolean(namespace), resetKey: `${cluster}/${namespace}` },
  )

  const dumpTotal = records.data?.length ?? 0
  const running = autoStatus.data?.status === 'running' || autoStatus.data?.running === true
  const minioOk = config.data?.is_configured === true
  const presignedEnabled = config.data?.presigned_download_enabled === true

  const TABS = [
    ...(canManageDump ? [{ key: 'trigger', label: 'Dump 触发' }] : []),
    {
      key: 'records',
      label: (
        <span className="inline-flex items-center gap-1.5">
          Dump 记录
          <CountBadge count={dumpTotal} size="small" showZero color={activeTab === 'records' ? 'var(--cds-interact)' : 'var(--cds-text-secondary)'} />
        </span>
      ),
    },
    { key: 'auto', label: '自动 OOM 监控' },
    { key: 'minio', label: '对象存储 (S3)' },
  ]

  return (
    <div className="cds-page-enter">
      <PageHeader
        title="内存诊断"
        right={
          <CdsButton icon={<RefreshCw size="1em" />} onClick={() => { setTick((t) => t + 1); setManualTick((t) => t + 1) }}>
            刷新
          </CdsButton>
        }
      />

      {/* KPI */}
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(4, 1fr)', gap: 14, marginBottom: 18 }}>
        <Kpi
          icon={<Database size="1em" />}
          iconColor="var(--cds-interact)"
          value={dumpTotal}
          label="Dump 总数"
        />
        <Kpi
          icon={<AlertTriangle size="1em" />}
          iconColor="var(--cds-error)"
          valueColor={(autoStats.data?.total_oom_found ?? 0) > 0 ? 'var(--cds-error)' : undefined}
          value={autoStats.data?.total_oom_found ?? 0}
          label="发现 OOM 事件"
        />
        <Kpi
          icon={<Radar size="1em" />}
          iconColor={running ? 'var(--cds-success)' : 'var(--cds-text-secondary)'}
          value={
            <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8, fontSize: 16 }}>
              {running && <Dot color="var(--cds-success)" pulse />}
              {running ? '监控运行中' : '监控已停止'}
            </span>
          }
          label={`自动 OOM 巡检${autoStatus.data?.poll_interval ? ` · ${autoStatus.data.poll_interval}` : ''}`}
        />
        <Kpi
          icon={<Server size="1em" />}
          iconColor="var(--cds-series-purple)"
          value={<span style={{ fontSize: 16 }}>{minioOk ? '对象存储已配置' : '对象存储未配置'}</span>}
          label={minioOk ? `${config.data?.bucket_name || '—'} · 保留 ${config.data?.retention_days ?? '—'} 天` : '对象存储 (S3)'}
        />
      </div>

      <div style={{ marginBottom: 16 }}>
        <SegmentedControl<Tab>
          value={activeTab}
          onChange={(k) => {
            setTab(k)
            if (dumpId) {
              const next = new URLSearchParams(params)
              next.delete('dump')
              setParams(next, { replace: true })
            }
          }}
          options={TABS.map((t) => ({ value: t.key as Tab, label: t.label }))}
        />
      </div>

      {activeTab === 'trigger' && (
        <TriggerTab
          cluster={cluster}
          namespace={namespace}
          pods={(pods.data?.items ?? []) as Pod[]}
          loading={pods.loading && !pods.data}
          presignedEnabled={presignedEnabled}
          onToast={flash}
        />
      )}
      {activeTab === 'records' && (
        <RecordsTab
          cluster={cluster}
          namespace={namespace}
          records={records.data ?? []}
          loading={records.loading && !records.data}
          presignedEnabled={presignedEnabled}
          tickUp={() => setTick((t) => t + 1)}
          onToast={flash}
          busy={busy}
          setBusy={setBusy}
        />
      )}
      {activeTab === 'auto' && (
        <AutoTab
          status={autoStatus.data}
          stats={autoStats.data}
          loading={autoStatus.loading && !autoStatus.data}
          tickUp={() => setTick((t) => t + 1)}
          onToast={flash}
          busy={busy}
          setBusy={setBusy}
        />
      )}
      {activeTab === 'minio' && (
        <MinioTab
          config={config.data}
          loading={config.loading && !config.data}
          onToast={flash}
          busy={busy}
          setBusy={setBusy}
        />
      )}
    </div>
  )
}

// ===== Tab 卡片头 =====
function TabCard({ title, icon, extra, children }: { title: string; icon: React.ReactNode; extra?: React.ReactNode; children: React.ReactNode }) {
  return (
    <Card>
      <CardTitle extra={extra}>
        <span style={{ color: 'var(--cds-info)', display: 'inline-flex', marginRight: 8 }}>{icon}</span>
        {title}
      </CardTitle>
      {children}
    </Card>
  )
}

// ===== Tab 1: Dump 触发 =====
function TriggerTab({ cluster, namespace, pods, loading, presignedEnabled, onToast }: { cluster: string; namespace: string; pods: Pod[]; loading: boolean; presignedEnabled: boolean; onToast: ToastFn }) {
  return (
    <TabCard title="触发堆内存转储" icon={<CirclePlus size="1em" />}>
      {!namespace ? (
        <EmptyState title="请先在顶栏选择命名空间" hint="内存诊断需要定位到具体命名空间后才能选择 Pod 并触发堆内存转储。" />
      ) : loading ? (
        <Loading label="加载 Pod 列表…" />
      ) : (
        <>
          <DumpTriggerPanel cluster={cluster} namespace={namespace} pods={pods} presignedDownloadEnabled={presignedEnabled} onToast={onToast} />
          <div style={{ marginTop: 14 }}>
            <Hint>
              集群 / 命名空间直接沿用顶栏选择器（{cluster} · {namespace}），无需重复选择。转储通过容器内 <Mono>jmap</Mono> 执行，完成后自动上传对象存储。
            </Hint>
          </div>
        </>
      )}
    </TabCard>
  )
}

// ===== Tab 2: Dump 记录 =====
function DumpFailureDetails({ record, close }: { record: DumpRecord; close: () => void }) {
  const { stage, reason } = dumpFailure(record)
  const fields = [
    ['失败阶段', stage], ['失败原因', reason], ['命名空间', record.namespace],
    ['Pod', record.pod_name], ['容器', record.container_name], ['任务 ID', record.id],
    ['开始时间', formatDateTime(record.created_at)], ['结束时间', formatDateTime(record.completed_at)],
  ]
  const summary = fields.map(([label, value]) => `${label}  ${value || '—'}`).join('\n')
  return (
    <DialogModal open title="Dump 失败详情" onCancel={close} footer={<CopyButton text={summary} label="复制摘要" size="sm" />}>
      <CdsMetaGrid columns={1} size="sm" items={fields.map(([label, value]) => ({
        key: label, label, value: value || '—', copyText: label === '任务 ID' ? value : undefined,
      }))} />
    </DialogModal>
  )
}

function RecordsTab({ cluster, namespace, records, loading, presignedEnabled, tickUp, onToast, busy, setBusy }: { cluster: string; namespace: string; records: DumpRecord[]; loading: boolean; presignedEnabled: boolean; tickUp: () => void; onToast: ToastFn; busy: boolean; setBusy: (b: boolean) => void }) {
  const [failureID, setFailureID] = useState<string>()
  const failure = failureID && records.find(r => r.id === failureID && r.status === 'failed')
  const auth = useOptionalAuth()
  const confirm = useCdsConfirm()
  const canDownloadDump = (recNs?: string) =>
    auth?.me
      ? auth.canAccess('oom.download', { cluster, namespace: recNs || namespace, scopeLevel: 'namespace' })
      : !isReadonly()

  function cleanup() {
    confirm({
      title: '确认清理超过保留期的 Dump 文件？',
      description: '该操作不可恢复。请长按 2 秒确认。',
      confirmLabel: '长按确认清理',
      confirmMode: 'hold',
      variant: 'danger',
      cancelLabel: '取消',
      onConfirm: async () => {
        setBusy(true)
        try {
          const r = await cleanupDumps()
          onToast(`清理完成，删除了 ${r?.deleted ?? 0} 个过期文件`, 'ok')
          tickUp()
        } catch (e) {
          onToast((e as Error).message, 'err')
        } finally {
          setBusy(false)
        }
      },
    })
  }

  async function copyLink(objectName: string) {
    try {
      const { url } = await getDumpPresignedURL(objectName)
      const ok = await copyTextToClipboard(url)
      if (ok) {
        onToast('预签名链接已复制（60 分钟有效）', 'ok')
      } else {
        onToast('复制失败，请检查浏览器剪贴板权限', 'err')
      }
    } catch (e) {
      onToast(`获取链接失败：${(e as Error).message}`, 'err')
    }
  }

  async function downloadDump(objectName: string, fileName?: string) {
    try {
      const url = await dumpDownloadURL(objectName)
      const a = document.createElement('a')
      a.href = url
      a.download = fileName || objectName.split('/').pop() || 'heap.hprof'
      a.rel = 'noopener noreferrer'
      a.click()
    } catch (e) {
      onToast(`下载失败：${(e as Error).message}`, 'err')
    }
  }

  const [params] = useSearchParams()
  const target = params.get('dump')
  const sorted = records.toSorted((a, b) => Number(b.id === target) - Number(a.id === target)
    || new Date(b.created_at).getTime() - new Date(a.created_at).getTime())

  const columns: DataColumn<DumpRecord>[] = [
    {
      key: 'file',
      title: '文件名',
      width: 240,
      ellipsis: true,
      render: (_, r) => {
        const done = r.status === 'completed'
        if (r.status === 'failed') {
          return (
            <CellLine>
              <span className="inline-flex max-w-full items-center gap-2">
                <Mono>—</Mono><Tag tone="error">失败</Tag>
                <span className="truncate">{dumpFailure(r).reason}</span>
              </span>
            </CellLine>
          )
        }
        const fileName = r.file_name || r.object_name || ''
        return (
          <CellLine>
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8, maxWidth: '100%' }}>
            {fileName ? (
              <MiddleEllipsisMono text={fileName} copyable style={{ fontSize: 12 }} />
            ) : (
              <Mono style={{ fontSize: 12 }}>—</Mono>
            )}
            {!done && <Tag tone="info">进行中</Tag>}
          </span>
          </CellLine>
        )
      },
    },
    { key: 'namespace', title: '命名空间', width: 120, ellipsis: true, render: (_, r) => r.namespace || '—' },
    { key: 'service_name', title: '服务', width: 150, ellipsis: true, render: (_, r) => r.service_name || '—' },
    {
      key: 'pod',
      title: 'POD',
      minWidth: 220,
      render: (_, r) => (
        <CellLine>
          {r.pod_name ? (
            <MiddleEllipsisMono text={r.pod_name} copyable style={{ fontSize: 12 }} />
          ) : (
            <Mono style={{ fontSize: 12, color: 'var(--cds-text-muted)' }}>—</Mono>
          )}
        </CellLine>
      ),
    },
    { key: 'file_size', title: '大小', width: 96, render: (_, r) => <CellLine><Mono>{r.file_size ? formatBytes(r.file_size) : '—'}</Mono></CellLine> },
    {
      key: 'dump_type',
      title: '来源',
      width: 100,
      render: (_, r) =>
        r.dump_type === 'auto' ? <Tag tone="error">OOM 自动</Tag> : r.dump_type === 'manual' ? <Tag tone="info">手动触发</Tag> : '—',
    },
    {
      key: 'time',
      title: '时间',
      width: 96,
      render: (_, r) => <span style={{ color: 'var(--cds-text-tertiary)' }}>{formatTime(r.completed_at || r.created_at)}</span>,
    },
    {
      key: 'op',
      title: '操作',
      width: 112,
      render: (_, r) =>
        // heap dump 可能含敏感数据，无 oom.download 权限不给下载入口（后端同样 403）
        r.status === 'failed' ? (
          <RowLinkButton onClick={() => setFailureID(r.id)}>查看详情</RowLinkButton>
        ) : r.status === 'completed' && r.object_name && canDownloadDump(r.namespace) ? (
          <span className="inline-flex items-center gap-2.5">
            <RowLinkButton onClick={() => void downloadDump(r.object_name, r.file_name)}>下载</RowLinkButton>
            {presignedEnabled && <RowLinkButton onClick={() => copyLink(r.object_name)}>复制链接</RowLinkButton>}
          </span>
        ) : (
          <span style={{ color: 'var(--cds-text-muted)' }}>—</span>
        ),
    },
  ]

  return (
    <TabCard
      title="Dump 文件列表"
      icon={<FileText size="1em" />}
      extra={
        <WriteOnly perm="oom.manage" cluster={cluster} namespace={namespace} scopeLevel="namespace">
          <CdsButton onClick={cleanup} loading={busy}>
            清理过期文件
          </CdsButton>
        </WriteOnly>
      }
    >
      {failure && <DumpFailureDetails record={failure} close={() => setFailureID(undefined)} />}
      {!loading && sorted.length === 0 ? (
        <div className="relative overflow-hidden rounded-cds bg-[var(--cds-surface-1)] py-4">
          <div className="pointer-events-none absolute inset-0 flex items-center justify-center">
            <RadarBg opacity={0.32} className="max-h-[220px] max-w-[220px]" />
          </div>
          <div className="relative z-[1]">
            <EmptyState variant="alerts" title="暂无 Dump 记录" hint="触发转储或等待自动 OOM 巡检命中后，记录会出现在这里。" />
          </div>
        </div>
      ) : (
        <div className="flex flex-col gap-4">
          <DataTable<DumpRecord>
            rowKey="id"
            size="small"
            tableLayout="fixed"
            columns={columns}
            data={sorted}
            isInitialLoading={loading}
            skeletonRows={5}
            pagination={false}
            scroll={{ x: 1134 }}
          />
          {sorted.length > 0 && (
            <div className="rounded-cds bg-[var(--cds-surface-3)] p-3">
              <div className="mb-2 text-caption font-semibold text-[var(--cds-text-secondary)]">近期转储时间线</div>
              <TimelineBeam
                compact
                items={sorted.slice(0, 5).map((r) => ({
                  id: r.id,
                  tone: r.status === 'failed' ? 'error' : r.status === 'completed' ? 'success' : 'info',
                  time: formatTime(r.completed_at || r.created_at),
                  title: `${r.file_name || r.pod_name || r.id}`,
                  description: `${r.namespace || '—'} · ${r.dump_type === 'auto' ? 'OOM 自动触发' : '手动触发'}`,
                }))}
              />
            </div>
          )}
        </div>
      )}
    </TabCard>
  )
}

// ===== Tab 3: 自动 OOM 监控 =====
function AutoTab({ status, stats, loading, tickUp, onToast, busy, setBusy }: { status: AutoDumpStatus | null; stats: AutoDumpStats | null; loading: boolean; tickUp: () => void; onToast: ToastFn; busy: boolean; setBusy: (b: boolean) => void }) {
  const running = status?.status === 'running' || status?.running === true
  const ns = status?.namespaces
  const nsList = Array.isArray(ns) ? ns.join(', ') : ns || '—'
  const endpoint = status?.loki_endpoint || status?.vlog_endpoint || '—'

  async function act(fn: () => Promise<unknown>, okMsg: string) {
    setBusy(true)
    try {
      await fn()
      onToast(okMsg, 'ok')
      tickUp()
    } catch (e) {
      onToast((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }

  if (loading) return <Card><Loading /></Card>

  return (
    <TabCard
      title="自动 OOM 监控"
      icon={<Radar size="1em" />}
      extra={
        <WriteOnly>
          <div className="flex items-center gap-2">
            <CdsButton onClick={() => act(testLokiConnection, 'Loki 连接正常')} disabled={busy}>测试 Loki</CdsButton>
            {running ? (
              <CdsButton variant="danger" onClick={() => act(stopAutoDump, '自动 OOM 监控已停止')} disabled={busy}>停止</CdsButton>
            ) : (
              <CdsButton variant="primary" onClick={() => act(startAutoDump, '自动 OOM 监控已启动')} disabled={busy}>启动</CdsButton>
            )}
          </div>
        </WriteOnly>
      }
    >
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(3, 1fr)', gap: 12 }}>
        <Cfg k="状态" v={<Tag tone={running ? 'success' : 'neutral'}>{running ? '运行中' : '已停止'}</Tag>} />
        <Cfg k="LOKI 端点" v={<Mono style={{ fontSize: 12, wordBreak: 'break-all' }}>{endpoint}</Mono>} />
        <Cfg k="轮询间隔" v={status?.poll_interval || '—'} />
        <Cfg k="目标命名空间" v={nsList} />
        <Cfg k="启动时间" v={formatDateTime(status?.start_time)} />
        <Cfg k="最后检查" v={formatDateTime(stats?.last_check_time)} />
      </div>
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(4, 1fr)', gap: 12, marginTop: 14 }}>
        <Stat n={stats?.total_checks ?? 0} t="总检查次数" />
        <Stat n={stats?.total_oom_found ?? 0} t="发现 OOM" color="var(--cds-error)" />
        <Stat n={stats?.total_triggered ?? 0} t="触发 Dump" color="var(--cds-info)" />
        <Stat n={stats?.total_skipped ?? 0} t="跳过（去重）" color="var(--cds-text-tertiary)" />
      </div>
      {status?.init_error && (
        <Alert className="mt-3.5" tone="error" showIcon title={`初始化异常：${status.init_error}`} />
      )}
      <div style={{ marginTop: 14 }}>
        <Hint>监控命中 OOM 日志后自动对容器执行堆转储并上传对象存储，同时通过企业微信通知 SRE 群。同一 Pod 在去重窗口内只触发一次。</Hint>
      </div>
    </TabCard>
  )
}

// ===== Tab 4: 对象存储 (S3) =====
function MinioTab({ config, loading, onToast, busy, setBusy }: { config: DumpConfig | null; loading: boolean; onToast: ToastFn; busy: boolean; setBusy: (b: boolean) => void }) {
  async function test() {
    setBusy(true)
    try {
      const r = await testMinioConnection()
      if (r.success) onToast(`连接成功：${r.msg}`, 'ok')
      else onToast(r.msg || '连接失败', 'err')
    } catch (e) {
      onToast((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }

  if (loading) return <Card><Loading /></Card>

  return (
    <TabCard
      title="对象存储 (S3) 配置"
      icon={<Server size="1em" />}
      extra={
        <WriteOnly>
          <CdsButton onClick={test} loading={busy}>测试连接</CdsButton>
        </WriteOnly>
      }
    >
      {!config ? (
        <ErrorState message="配置读取失败" />
      ) : (
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(3, 1fr)', gap: 12 }}>
          <Cfg
            k="状态"
            v={config.is_configured ? <Tag tone="success">● 已配置</Tag> : <Tag>未配置</Tag>}
          />
          <Cfg k="端点" v={<Mono style={{ fontSize: 12, wordBreak: 'break-all' }}>{config.minio_endpoint || '—'}</Mono>} />
          <Cfg
            k="外部下载端点"
            v={
              config.minio_external_endpoint ? (
                <Mono style={{ fontSize: 12, wordBreak: 'break-all' }}>{config.minio_external_endpoint}</Mono>
              ) : config.presigned_download_enabled ? (
                <Mono style={{ fontSize: 12, wordBreak: 'break-all' }}>{config.minio_endpoint || '—'}</Mono>
              ) : (
                <span style={{ color: 'var(--cds-text-tertiary)' }}>未配置（使用平台代理下载）</span>
              )
            }
          />
          <Cfg k="BUCKET" v={<Mono>{config.bucket_name || '—'}</Mono>} />
          <Cfg k="存储路径" v={<Mono>{config.dump_path || '—'}</Mono>} />
          <Cfg k="自动上传" v={config.enable_auto_upload ? '开启' : '关闭'} />
          <Cfg k="保留天数" v={`${config.retention_days} 天（到期自动清理）`} />
        </div>
      )}
    </TabCard>
  )
}

function Cfg({ k, v }: { k: string; v: React.ReactNode }) {
  return (
    <div className="rounded-cds" style={{ background: 'var(--cds-surface-3)', padding: '12px 14px' }}>
      <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginBottom: 5 }}>{k}</div>
      <div style={{ fontSize: 13, fontWeight: 600 }}>{v}</div>
    </div>
  )
}

function Stat({ n, t, color }: { n: number; t: string; color?: string }) {
  return (
    <div className="rounded-cds" style={{ background: 'var(--cds-surface-3)', padding: 14, textAlign: 'center' }}>
      <div style={{ fontSize: 22, fontWeight: 600, color }}>{n.toLocaleString()}</div>
      <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: 3 }}>{t}</div>
    </div>
  )
}
