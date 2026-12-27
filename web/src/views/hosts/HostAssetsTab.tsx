// 主机资产页签：筛选工具栏 + 资产表 + 单台 / 批量探测 + 删除确认。来自 595661a 的 views/Hosts.tsx 第 183-245 行（状态胶囊 / 分组 / 筛选派生）、
// 第 365-413 行（删除 / 单台探测 / 全部探测）、第 516-769 行（hostColumns）与第 1094-1182 行（页签 JSX）：
// antd Table / Select / Button / Tag / Tooltip / Flex 换成 DataTable / Select / CdsButton / Badge / SimpleTooltip，行内操作与权限判断逐项不变。
import { useCallback, useMemo, useState } from 'react'
import { CloudDownload, Copy, FolderOpen, Info, RefreshCw, SquareTerminal } from 'lucide-react'
import { deleteHost, probeAllHosts, probeHost } from '../../api/hosts'
import type { HostAsset } from '../../api/hosts'
import { CdsButton, CopyButton, Dot, EmptyState, ErrorState, Mono, ReadonlyDisabled, WriteOnly, useCdsConfirm } from '../../components/ui'
import { useReadonly } from '../../components/ui/readonly-context'
import { ListCard, ResourceToolbar, RowActions } from '../../components/list'
import type { StatusPillItem } from '../../components/list'
import { HostMeter } from '../../components/hosts/HostMeter'
import { Badge } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Select } from '../../components/ui/select'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useMessage } from '../../components/ui/use-message'
import { fmtGiB, formatUptimeSeconds } from '../../lib/hostClone'
import type { HostModalMode } from '../../lib/hostClone'

const HOSTS_SCROLL_X = 240 + 230 + 175 + 185 + 185 + 170 + 88 + 214

function HostNameLink({ name, onClick }: { name: string; onClick: () => void }) {
  const locked = useReadonly()
  return (
    <button
      type="button"
      disabled={locked}
      className={locked ? 'block max-w-full truncate text-left' : 'block max-w-full truncate text-left hover:underline'}
      onClick={onClick}
      style={{
        background: 'transparent',
        border: 'none',
        padding: 0,
        cursor: locked ? 'default' : 'pointer',
        color: locked ? 'var(--cds-text-primary)' : 'var(--cds-interact-text)',
        fontWeight: 600,
        fontSize: 13,
        minWidth: 0,
      }}
    >
      {name}
    </button>
  )
}

export function HostAssetsTab({
  hosts,
  loading,
  initialLoading,
  error,
  onRetry,
  onRefresh,
  onConnect,
  onDetail,
  onOpenHostForm,
  onOpenImport,
}: {
  hosts: HostAsset[]
  loading: boolean
  initialLoading: boolean
  error: string | null
  onRetry: () => void
  onRefresh: () => void
  onConnect: (host: HostAsset, openSftp?: boolean) => void
  onDetail: (host: HostAsset) => void
  onOpenHostForm: (host?: HostAsset, mode?: HostModalMode) => void
  onOpenImport: () => void
}) {
  const message = useMessage()
  const confirm = useCdsConfirm()
  const [hostSearch, setHostSearch] = useState<string>('')
  const [hostStatusFilter, setHostStatusFilter] = useState<string>('all')
  const [hostGroupFilter, setHostGroupFilter] = useState<string>('all')
  const [probingAll, setProbingAll] = useState<boolean>(false)

  // 主机状态计数胶囊
  const hostStatusPills = useMemo<StatusPillItem[]>(() => {
    let online = 0
    let offline = 0
    let authFailed = 0
    let unknown = 0
    for (const h of hosts) {
      if (h.status === 'online') online++
      else if (h.status === 'auth_failed') authFailed++
      else if (h.status === 'offline') offline++
      else unknown++
    }
    return [
      { key: 'all', label: '全部', count: hosts.length },
      { key: 'online', label: '在线', count: online, tone: 'ok' },
      { key: 'offline', label: '离线', count: offline, tone: 'err' },
      { key: 'auth_failed', label: '认证失败', count: authFailed, tone: 'warn' },
      { key: 'unknown', label: '未检测', count: unknown },
    ]
  }, [hosts])

  const groupOptions = useMemo(() => {
    const groups = Array.from(new Set(hosts.map((h) => h.group || '默认分组')))
    return [{ value: 'all', label: '全部分组' }, ...groups.map((g) => ({ value: g, label: g }))]
  }, [hosts])

  const filteredHosts = useMemo(() => {
    const q = hostSearch.trim().toLowerCase()
    return hosts.filter((h) => {
      if (hostStatusFilter !== 'all' && h.status !== hostStatusFilter) return false
      if (hostGroupFilter !== 'all' && (h.group || '默认分组') !== hostGroupFilter) return false
      if (!q) return true
      return (
        h.name.toLowerCase().includes(q) ||
        h.ip.toLowerCase().includes(q) ||
        (h.k8s_node_name ?? '').toLowerCase().includes(q) ||
        (h.system_info?.os_name ?? '').toLowerCase().includes(q) ||
        (h.tags ?? []).some((t) => t.toLowerCase().includes(q))
      )
    })
  }, [hosts, hostGroupFilter, hostSearch, hostStatusFilter])

  const handleDeleteHost = useCallback(
    (host: HostAsset) => {
      confirm({
        title: '移除纳管主机',
        description: (
          <span>
            确定要从主机列表中移除 <Mono>{host.name}</Mono> (<Mono>{host.ip}</Mono>) 吗？
          </span>
        ),
        confirmLabel: '确认移除',
        variant: 'danger',
        onConfirm: async () => {
          try {
            await deleteHost(host.id)
            message.success('已移除主机')
            onRefresh()
          } catch (e) {
            message.error((e as Error).message)
          }
        },
      })
    },
    [confirm, message, onRefresh],
  )

  const handleProbeSingleHost = useCallback(
    async (host: HostAsset) => {
      const hide = message.loading(`正在通过 SSH 探测 ${host.name} (${host.ip})…`, 0)
      try {
        await probeHost(host.id)
        message.success(`${host.name} 探测成功，系统水位已刷新`)
        onRefresh()
      } catch (e) {
        message.error(`探测失败: ${(e as Error).message}`)
        onRefresh()
      } finally {
        hide()
      }
    },
    [message, onRefresh],
  )

  const handleProbeAll = async () => {
    setProbingAll(true)
    try {
      await probeAllHosts()
      message.success('已完成全部主机并发 SSH 连通性巡检')
      onRefresh()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setProbingAll(false)
    }
  }

  // 主机资产表格列定义（严格遵循列宽铁律）
  const hostColumns = useMemo<DataColumn<HostAsset>[]>(
    () => [
      {
        title: '主机名称 / IP',
        key: 'name',
        width: 240,
        fixed: 'left',
        render: (_: unknown, record: HostAsset) => {
          const statusColor =
            record.status === 'online'
              ? 'var(--cds-success)'
              : record.status === 'offline' || record.status === 'auth_failed'
                ? 'var(--cds-error)'
                : 'var(--cds-text-tertiary)'
          const statusLabel =
            record.status === 'online'
              ? '在线'
              : record.status === 'auth_failed'
                ? '认证失败'
                : record.status === 'offline'
                  ? '离线'
                  : '待探测'
          return (
            <div style={{ minWidth: 0 }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
                <SimpleTooltip title={record.error_msg || statusLabel}>
                  <span className="inline-flex shrink-0">
                    <Dot color={statusColor} />
                  </span>
                </SimpleTooltip>
                {/* 点名称会直接建立 SSH 会话：无 host.ssh.exec 的账号只显示文字。迁移前这里没有判断（antd <a onClick>），R4-HST 收紧 */}
                <SimpleTooltip title={record.name}>
                  <span className="inline-flex min-w-0 shrink">
                    <ReadonlyDisabled perm="host.ssh.exec" scopeLevel="platform">
                      <HostNameLink name={record.name} onClick={() => onConnect(record)} />
                    </ReadonlyDisabled>
                  </span>
                </SimpleTooltip>
                {record.k8s_node_name && (
                  <Badge tone="info" size="sm" className="shrink-0">
                    {record.cluster_name ? `K8s · ${record.cluster_name}` : 'K8s 节点'}
                  </Badge>
                )}
                {record.sensitivity === 'control_plane' && (
                  <Badge tone="error" size="sm" className="shrink-0">
                    control_plane
                  </Badge>
                )}
              </div>
              <div className="cds-copy-trigger" style={{ display: 'flex', alignItems: 'center', gap: 4, marginTop: 3, paddingLeft: 16 }}>
                <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                  {record.ip}:{record.port || 22}
                </Mono>
                <CopyButton text={record.ip} size="xxs" iconOnly revealOnHover />
              </div>
            </div>
          )
        },
      },
      {
        title: '分组与系统指纹',
        key: 'system_info',
        minWidth: 230,
        render: (_: unknown, record: HostAsset) => {
          const sys = record.system_info ?? {}
          const tags = record.tags ?? []
          const kernelText = sys.kernel
            ? `${sys.kernel}${sys.arch ? ` · ${sys.arch}` : ''}`
            : record.description || '尚未采集系统内核指纹'
          return (
            <div style={{ minWidth: 0 }}>
              <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'nowrap', gap: 4, minWidth: 0, overflow: 'hidden' }}>
                <Badge size="sm" className="shrink-0">
                  {record.group || '默认分组'}
                </Badge>
                {tags.slice(0, 1).map((t) => (
                  <Badge key={t} size="sm" className="shrink-0">
                    {t}
                  </Badge>
                ))}
                {tags.length > 1 && (
                  <SimpleTooltip title={tags.slice(1).join(', ')}>
                    <span className="inline-flex shrink-0">
                      <Badge size="sm">+{tags.length - 1}</Badge>
                    </span>
                  </SimpleTooltip>
                )}
                {sys.os_name && (
                  <SimpleTooltip title={sys.os_name}>
                    <span className="min-w-0 truncate" style={{ fontSize: 12, color: 'var(--cds-text-primary)', fontWeight: 500 }}>
                      {sys.os_name}
                    </span>
                  </SimpleTooltip>
                )}
              </div>
              <SimpleTooltip title={kernelText}>
                <span className="block truncate" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 3 }}>
                  <Mono>{kernelText}</Mono>
                </span>
              </SimpleTooltip>
            </div>
          )
        },
      },
      {
        title: 'CPU 水位',
        key: 'cpu',
        width: 175,
        render: (_: unknown, record: HostAsset) => {
          const sys = record.system_info ?? {}
          const cores = sys.cpu_cores ? `${sys.cpu_cores} Cores` : '— Cores'
          return <HostMeter pct={sys.cpu_usage_pct} foot={cores} />
        },
      },
      {
        title: '内存水位',
        key: 'mem',
        width: 185,
        render: (_: unknown, record: HostAsset) => {
          const sys = record.system_info ?? {}
          const foot =
            sys.mem_total_bytes && sys.mem_total_bytes > 0
              ? `${fmtGiB(sys.mem_used_bytes)} / ${fmtGiB(sys.mem_total_bytes)} GiB`
              : '— / — GiB'
          return <HostMeter pct={sys.mem_usage_pct} foot={foot} />
        },
      },
      {
        title: '根分区磁盘',
        key: 'disk',
        width: 185,
        render: (_: unknown, record: HostAsset) => {
          const sys = record.system_info ?? {}
          const foot =
            sys.disk_total_bytes && sys.disk_total_bytes > 0
              ? `${fmtGiB(sys.disk_used_bytes)} / ${fmtGiB(sys.disk_total_bytes)} GiB`
              : '— / — GiB'
          return <HostMeter pct={sys.disk_usage_pct} foot={foot} />
        },
      },
      {
        title: '凭据与连通延迟',
        key: 'cred',
        width: 170,
        render: (_: unknown, record: HostAsset) => (
          <div>
            <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
              <Mono style={{ fontSize: 12, color: 'var(--cds-text-primary)' }}>{record.username || 'root'}</Mono>
              <Badge size="sm">{record.auth_mode === 'credential' ? record.credential_name || '托管凭据' : '独立凭据'}</Badge>
            </div>
            <Mono style={{ display: 'block', fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 3 }}>
              {record.status === 'online' && record.latency_ms
                ? `SSH 延迟 ${record.latency_ms} ms`
                : record.status === 'auth_failed'
                  ? 'SSH 认证被拒'
                  : record.status === 'offline'
                    ? '连接不可达'
                    : '未探测'}
            </Mono>
          </div>
        ),
      },
      {
        title: '运行时长',
        key: 'uptime',
        width: 88,
        align: 'right',
        render: (_: unknown, record: HostAsset) => (
          <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
            {formatUptimeSeconds(record.system_info?.uptime_seconds)}
          </Mono>
        ),
      },
      {
        title: '操作',
        key: 'actions',
        width: 214,
        align: 'right',
        fixed: 'right',
        render: (_: unknown, record: HostAsset) => (
          <div style={{ display: 'flex', justifyContent: 'flex-end', alignItems: 'center', gap: 6 }}>
            {/* 「终端」「SFTP」都会先发起 /ws/ssh（后端要 host.ssh.exec），与名称链接、左树、详情弹窗同一把锁 */}
            <WriteOnly perm="host.ssh.exec" scopeLevel="platform">
              <CdsButton
                size="xs"
                variant="tinted"
                icon={<SquareTerminal size={14} aria-hidden="true" />}
                onClick={() => onConnect(record)}
              >
                终端
              </CdsButton>
              <SimpleTooltip title="打开 SFTP 文件管理">
                <CdsButton
                  size="xs"
                  variant="secondary"
                  icon={<FolderOpen size={14} aria-hidden="true" />}
                  onClick={() => onConnect(record, true)}
                >
                  SFTP
                </CdsButton>
              </SimpleTooltip>
            </WriteOnly>
            <WriteOnly perm="host.write" scopeLevel="platform">
              <SimpleTooltip title="复制为新主机（仅改 IP）">
                <CdsButton
                  size="xs"
                  variant="secondary"
                  aria-label="复制为新主机"
                  icon={<Copy size={14} aria-hidden="true" />}
                  onClick={() => onOpenHostForm(record, 'clone')}
                />
              </SimpleTooltip>
            </WriteOnly>
            <RowActions
              items={[
                {
                  key: 'detail',
                  label: '主机详情与系统指纹',
                  icon: <Info size={14} aria-hidden="true" />,
                  onClick: () => onDetail(record),
                },
                {
                  key: 'probe',
                  label: '立即探测 SSH 与水位',
                  icon: <RefreshCw size={14} aria-hidden="true" />,
                  perm: 'host.write',
                  scopeLevel: 'platform',
                  onClick: () => void handleProbeSingleHost(record),
                },
                {
                  key: 'edit',
                  label: '编辑主机与凭据',
                  perm: 'host.write',
                  scopeLevel: 'platform',
                  onClick: () => onOpenHostForm(record, 'edit'),
                },
                {
                  key: 'clone',
                  label: '复制新建主机',
                  icon: <Copy size={14} aria-hidden="true" />,
                  perm: 'host.write',
                  scopeLevel: 'platform',
                  onClick: () => onOpenHostForm(record, 'clone'),
                },
                'divider',
                {
                  key: 'delete',
                  label: '移除主机',
                  danger: true,
                  perm: 'host.write',
                  scopeLevel: 'platform',
                  onClick: () => handleDeleteHost(record),
                },
              ]}
            />
          </div>
        ),
      },
    ],
    [handleDeleteHost, handleProbeSingleHost, onConnect, onDetail, onOpenHostForm],
  )

  return (
    <ListCard>
      <ResourceToolbar
        search={hostSearch}
        onSearchChange={setHostSearch}
        searchPlaceholder="搜索主机名、IP、系统或标签…"
        searchWidth={230}
        statusPills={hostStatusPills}
        statusValue={hostStatusFilter}
        onStatusChange={setHostStatusFilter}
        extraLeft={
          <div style={{ width: 140 }}>
            <Select
              aria-label="按分组筛选"
              value={hostGroupFilter}
              onValueChange={(v) => v && setHostGroupFilter(v)}
              options={groupOptions}
            />
          </div>
        }
        extraRight={
          <WriteOnly perm="host.write" scopeLevel="platform">
            <CdsButton
              variant="secondary"
              icon={<RefreshCw size={14} aria-hidden="true" className={probingAll ? 'animate-spin motion-reduce:animate-none' : undefined} />}
              loading={probingAll}
              onClick={() => void handleProbeAll()}
            >
              巡检全部连通性
            </CdsButton>
            <CdsButton variant="secondary" icon={<CloudDownload size={14} aria-hidden="true" />} onClick={onOpenImport}>
              从 K8s 节点导入
            </CdsButton>
          </WriteOnly>
        }
        onRefresh={onRetry}
        refreshing={loading}
        createLabel="新增主机"
        createPerm="host.write"
        createScopeLevel="platform"
        onCreate={() => onOpenHostForm()}
      />
      {error ? (
        <div style={{ padding: 16 }}>
          <ErrorState message={error} retry={onRetry} />
        </div>
      ) : (
        <DataTable<HostAsset>
          rowKey="id"
          tableLayout="fixed"
          columns={hostColumns}
          data={filteredHosts}
          isInitialLoading={initialLoading}
          skeletonRows={6}
          pagination={{ pageSize: 20, showSizeChanger: true }}
          scroll={{ x: HOSTS_SCROLL_X }}
          emptyText={
            hosts.length === 0 ? (
              <EmptyState
                variant="cluster"
                title="尚未纳管任何主机"
                hint="点击右上角「从 K8s 节点导入」一键同步集群全部节点，或点击「新增主机」录入任意 Linux 物理机/虚拟机。"
              />
            ) : (
              <EmptyState
                title="没有符合筛选条件的主机"
                hint={`已纳管 ${hosts.length} 台，当前搜索/状态/分组无匹配`}
                action={
                  <CdsButton
                    size="sm"
                    variant="secondary"
                    onClick={() => {
                      setHostSearch('')
                      setHostStatusFilter('all')
                      setHostGroupFilter('all')
                    }}
                  >
                    清除筛选
                  </CdsButton>
                }
              />
            )
          }
        />
      )}
    </ListCard>
  )
}
