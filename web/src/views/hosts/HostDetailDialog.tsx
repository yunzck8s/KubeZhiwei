// 主机详情与系统指纹弹窗。来自 595661a 的 views/Hosts.tsx 第 1725-1840 行：CdsMetaGrid 内容逐项不变。
import { CdsMetaGrid, ConfirmationDialog, Mono, ReadonlyDisabled } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import type { HostAsset } from '../../api/hosts'
import { fmtGiB, formatUptimeSeconds } from '../../lib/hostClone'
import { formatDateTime } from '../../lib/format'

export function HostDetailDialog({
  host,
  onClose,
  onOpenTerminal,
}: {
  host: HostAsset | null
  onClose: () => void
  onOpenTerminal: (host: HostAsset) => void
}) {
  return (
    // 「打开 WebSSH 终端」会发起 SSH 连接：只读账号（无 host.ssh.exec）锁住确认钮，取消与复制不受影响。迁移前无此锁，R4-HST 收紧
    <ReadonlyDisabled perm="host.ssh.exec" scopeLevel="platform">
      <ConfirmationDialog
        open={Boolean(host)}
        onClose={onClose}
        onConfirm={() => {
          if (host) {
            onOpenTerminal(host)
            onClose()
          }
        }}
        title={host ? `主机详情 · ${host.name}` : '主机详情'}
        description="主机资产元数据、SSH 连通状态与最近一次采集的操作系统及硬件资源水位"
        confirmLabel="打开 WebSSH 终端"
        size="lg"
      >
        {host && (
          <CdsMetaGrid
            columns={2}
            items={[
              { key: 'id', label: '资产 ID', value: host.id, copyText: host.id, mono: true },
              { key: 'name', label: '主机名称', value: host.name, copyText: host.name },
              {
                key: 'endpoint',
                label: 'SSH 地址与端口',
                value: `${host.ip}:${host.port || 22}`,
                copyText: `${host.ip}:${host.port || 22}`,
                mono: true,
              },
              { key: 'group', label: '所属分组', value: host.group || '默认分组' },
              {
                key: 'k8s',
                label: '关联 K8s 节点',
                value: host.k8s_node_name ? (
                  <Mono>{host.cluster_name ? `${host.cluster_name} / ${host.k8s_node_name}` : host.k8s_node_name}</Mono>
                ) : (
                  '独立主机（未关联 K8s Node）'
                ),
              },
              {
                key: 'sensitivity',
                label: '敏感等级',
                value:
                  host.sensitivity === 'control_plane' ? (
                    <Badge size="sm" tone="error">
                      control_plane（控制面节点）
                    </Badge>
                  ) : (
                    <Badge size="sm" tone="neutral">
                      standard（常规主机）
                    </Badge>
                  ),
              },
              {
                key: 'readonly_cred',
                label: '只读诊断凭据',
                value: host.readonly_credential_id ? (
                  <Mono>{host.readonly_credential_id}</Mono>
                ) : (
                  '未配置（默认沿用主 SSH 凭据）'
                ),
              },
              {
                key: 'cred',
                label: '认证方式与凭据',
                value: `${host.username || 'root'} · ${
                  host.auth_mode === 'credential' ? host.credential_name || '引用托管凭据' : '单机独立凭据'
                }`,
              },
              {
                key: 'os',
                label: '操作系统',
                value: host.system_info?.os_name || '尚未采集',
              },
              {
                key: 'kernel',
                label: '内核版本与架构',
                value: host.system_info?.kernel
                  ? `${host.system_info.kernel} (${host.system_info.arch || 'unknown'})`
                  : '尚未采集',
                mono: true,
              },
              {
                key: 'cpu',
                label: 'CPU 规格与负载',
                value: host.system_info?.cpu_cores
                  ? `${host.system_info.cpu_cores} Cores · 使用率 ${host.system_info.cpu_usage_pct?.toFixed(1) ?? 0}%`
                  : '尚未采集',
                mono: true,
              },
              {
                key: 'uptime',
                label: '系统运行时长',
                value: formatUptimeSeconds(host.system_info?.uptime_seconds),
                mono: true,
              },
              {
                key: 'mem',
                label: '物理内存水位',
                value: host.system_info?.mem_total_bytes
                  ? `${fmtGiB(host.system_info.mem_used_bytes)} / ${fmtGiB(host.system_info.mem_total_bytes)} GiB (${
                      host.system_info.mem_usage_pct?.toFixed(1) ?? 0
                    }%)`
                  : '尚未采集',
                mono: true,
              },
              {
                key: 'disk',
                label: '根分区磁盘水位',
                value: host.system_info?.disk_total_bytes
                  ? `${fmtGiB(host.system_info.disk_used_bytes)} / ${fmtGiB(host.system_info.disk_total_bytes)} GiB (${
                      host.system_info.disk_usage_pct?.toFixed(1) ?? 0
                    }%)`
                  : '尚未采集',
                mono: true,
              },
              {
                key: 'probed_at',
                label: '最近探测时间',
                value: host.last_checked_at ? formatDateTime(host.last_checked_at) : '从未探测',
                mono: true,
              },
              {
                key: 'latency',
                label: 'SSH 握手耗时 / 状态',
                value: host.status === 'online' ? `在线 (${host.latency_ms ?? 0} ms)` : host.error_msg || host.status,
                mono: true,
              },
            ]}
          />
        )}
      </ConfirmationDialog>
    </ReadonlyDisabled>
  )
}
