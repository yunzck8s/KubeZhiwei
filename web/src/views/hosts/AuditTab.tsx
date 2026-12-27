// 命令审计页签。来自 595661a 的 views/Hosts.tsx 筛选状态、第 246-258 行（计数胶囊）、第 864-953 行（auditColumns）
// 与第 1246-1306 行（页签 JSX）：antd Table / Select / Tag 换成 DataTable / Select / Badge；查询参数与过滤逻辑不变。
import { useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { ExternalLink, Search } from 'lucide-react'
import type { HostAsset, HostAuditEntry } from '../../api/hosts'
import { CdsButton, CopyButton, EmptyState, ErrorState, Mono } from '../../components/ui'
import { ListCard, ResourceToolbar } from '../../components/list'
import type { StatusPillItem } from '../../components/list'
import { Badge } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Input } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { Text } from '../../components/ui/typography'
import {
  AUDIT_SOURCE_OPTIONS,
  buildAuditCrossNavUrl,
  formatHostAuditActorLabel,
  type AuditSourceFilter,
} from '../../lib/auditAttribution'
import { formatDateTime } from '../../lib/format'

export interface AuditFilters {
  search: string
  risk: string
  actor: string
  source: AuditSourceFilter
  host: string
  session_id: string
}

export function AuditTab({
  audits,
  total,
  hosts,
  filters,
  onFiltersChange,
  loading,
  initialLoading,
  error,
  onRetry,
}: {
  audits: HostAuditEntry[]
  total?: number
  hosts: HostAsset[]
  filters: AuditFilters
  onFiltersChange: (patch: Partial<AuditFilters>) => void
  loading: boolean
  initialLoading: boolean
  error: string | null
  onRetry: () => void
}) {
  const navigate = useNavigate()

  const auditPills = useMemo<StatusPillItem[]>(() => {
    const highRisk = audits.filter(
      (a) => a.risk_level === 'high_risk_blocked' || a.risk_level === 'high_risk_confirmed' || a.risk_level === 'warning',
    ).length
    const blocked = audits.filter((a) => a.risk_level === 'high_risk_blocked').length
    return [
      { key: 'all', label: '全部记录', count: total ?? audits.length },
      { key: 'high_risk', label: '高危与敏感', count: highRisk, tone: 'warn' },
      { key: 'high_risk_blocked', label: '已拦截', count: blocked, tone: 'err' },
    ]
  }, [audits, total])

  const auditColumns = useMemo<DataColumn<HostAuditEntry>[]>(
    () => [
      {
        title: '时间',
        key: 'ts',
        width: 165,
        render: (_: unknown, record: HostAuditEntry) => (
          <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{formatDateTime(record.ts)}</Mono>
        ),
      },
      {
        title: '操作主体',
        key: 'actor',
        width: 165,
        render: (_: unknown, record: HostAuditEntry) => {
          const disp = formatHostAuditActorLabel(record)
          return (
            <span className="inline-flex max-w-full items-center gap-1.5">
              <span className="truncate font-medium text-[var(--cds-text-primary)]">{disp.text}</span>
              {disp.isAi && !disp.isLegacyAi && (
                <Badge size="sm" tone="info">
                  via AI
                </Badge>
              )}
              {disp.isLegacyAi && (
                <Badge size="sm" tone="neutral">
                  历史
                </Badge>
              )}
              {disp.isSystem && (
                <Badge size="sm" tone="neutral">
                  系统
                </Badge>
              )}
            </span>
          )
        },
      },
      {
        title: '目标主机',
        key: 'host',
        width: 200,
        render: (_: unknown, record: HostAuditEntry) => (
          <div>
            <div style={{ fontSize: 13, fontWeight: 500 }}>{record.host_name || record.host_id}</div>
            <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
              {record.ssh_user || 'root'}@{record.host_ip}
            </Mono>
          </div>
        ),
      },
      {
        title: '动作类型',
        key: 'action',
        width: 120,
        render: (_: unknown, record: HostAuditEntry) => <Mono style={{ fontSize: 12 }}>{record.action}</Mono>,
      },
      {
        title: '执行命令 / 路径详情',
        key: 'command',
        minWidth: 260,
        render: (_: unknown, record: HostAuditEntry) => (
          <div className="cds-copy-area" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            <Mono
              style={{
                fontSize: 12,
                color: 'var(--cds-text-primary)',
                wordBreak: 'break-all',
              }}
            >
              {record.command}
            </Mono>
            {record.command && <CopyButton text={record.command} size="xxs" iconOnly revealOnHover />}
          </div>
        ),
      },
      {
        title: '风险等级',
        key: 'risk_level',
        width: 135,
        render: (_: unknown, record: HostAuditEntry) => {
          const risk = record.risk_level
          if (risk === 'high_risk_blocked') return <Badge tone="error">高危已拦截</Badge>
          if (risk === 'high_risk_confirmed') return <Badge tone="high">高危二次放行</Badge>
          if (risk === 'warning') return <Badge tone="warning">敏感变更</Badge>
          return <Badge tone="success">常规操作</Badge>
        },
      },
      {
        title: '耗时 / 退出码',
        key: 'duration',
        width: 120,
        render: (_: unknown, record: HostAuditEntry) => (
          <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
            {record.duration_ms ? `${record.duration_ms}ms` : '—'}
            {record.exit_code != null ? ` (rc=${record.exit_code})` : ''}
          </Mono>
        ),
      },
    ],
    [],
  )

  return (
    <ListCard>
      <ResourceToolbar
        search={filters.search}
        onSearchChange={(v) => onFiltersChange({ search: v })}
        searchPlaceholder="搜索执行的命令、主机名或 IP…"
        searchWidth={220}
        statusPills={auditPills}
        statusValue={filters.risk}
        onStatusChange={(v) => onFiltersChange({ risk: v })}
        extraLeft={
          <>
            <div style={{ width: 130 }}>
              <Select<AuditSourceFilter>
                aria-label="按来源筛选"
                value={filters.source}
                onValueChange={(v) => v && onFiltersChange({ source: v })}
                options={AUDIT_SOURCE_OPTIONS.map((o) => ({ value: o.value, label: o.label }))}
              />
            </div>
            <div style={{ width: 165 }}>
              <Input
                allowClear
                prefix={<Search size={14} />}
                aria-label="按操作人筛选"
                placeholder="操作人（如 alice / admin）…"
                value={filters.actor === 'all' ? '' : filters.actor}
                onChange={(e) => onFiltersChange({ actor: e.target.value })}
                onClear={() => onFiltersChange({ actor: '' })}
              />
            </div>
            <div style={{ width: 170 }}>
              <Select
                allowClear
                aria-label="按主机过滤"
                placeholder="按主机过滤"
                value={filters.host || null}
                onValueChange={(v) => onFiltersChange({ host: v ?? '' })}
                options={hosts.map((h) => ({ value: h.id, label: `${h.name} (${h.ip})` }))}
              />
            </div>
            <div style={{ width: 165 }}>
              <Input
                allowClear
                aria-label="按会话 ID 筛选"
                placeholder="会话 ID…"
                value={filters.session_id}
                onChange={(e) => onFiltersChange({ session_id: e.target.value })}
                onClear={() => onFiltersChange({ session_id: '' })}
              />
            </div>
          </>
        }
        onRefresh={onRetry}
        refreshing={loading}
      />
      {error ? (
        <div style={{ padding: 16 }}>
          <ErrorState message={error} retry={onRetry} />
        </div>
      ) : (
        <DataTable<HostAuditEntry>
          rowKey="id"
          columns={auditColumns}
          data={audits}
          isInitialLoading={initialLoading}
          skeletonRows={8}
          pagination={{ pageSize: 25, showSizeChanger: true, pageSizeOptions: [10, 20, 25, 50, 100] }}
          expandable={
            initialLoading
              ? undefined
              : {
                  expandedRowRender: (record) => (
                    <div className="flex flex-wrap items-center gap-x-5 gap-y-2 text-footnote">
                      <span>
                        <Text type="secondary">SSH 账号：</Text>
                        <Mono>{record.ssh_user || 'root'}</Mono>
                      </span>
                      {record.risk_tier && (
                        <span>
                          <Text type="secondary">风险分级：</Text>
                          <Mono>{record.risk_tier}</Mono>
                        </span>
                      )}
                      {record.approval_mode && (
                        <span>
                          <Text type="secondary">审批模式：</Text>
                          <Mono>{record.approval_mode}</Mono>
                        </span>
                      )}
                      {record.turn_id && (
                        <span>
                          <Text type="secondary">Turn ID：</Text>
                          <Mono>{record.turn_id}</Mono>
                        </span>
                      )}
                      {record.tool_use_id && (
                        <span>
                          <Text type="secondary">Tool Use ID：</Text>
                          <Mono>{record.tool_use_id}</Mono>
                        </span>
                      )}
                      {record.client_ip && (
                        <span>
                          <Text type="secondary">来源 IP：</Text>
                          <Mono>{record.client_ip}</Mono>
                        </span>
                      )}
                      {record.session_id && (
                        <span className="inline-flex items-center gap-1.5">
                          <Text type="secondary">会话 ID：</Text>
                          <Mono>{record.session_id}</Mono>
                          <CdsButton
                            size="xxs"
                            variant="tinted"
                            icon={<ExternalLink size={11} aria-hidden="true" />}
                            onClick={() => navigate(buildAuditCrossNavUrl('ai', record.session_id!))}
                          >
                            查看 AI 工具审计
                          </CdsButton>
                        </span>
                      )}
                    </div>
                  ),
                }
          }
          emptyText={
            <EmptyState
              variant="logs"
              title="暂无主机命令审计记录"
              hint="所有通过 WebSSH 终端、SFTP 文件管理器与 AI MCP host_exec 执行的操作均会在此实时留痕。"
            />
          }
        />
      )}
    </ListCard>
  )
}
