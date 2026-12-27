// 托管凭据库页签。来自 595661a 的 views/Hosts.tsx 搜索状态与 filteredCreds、第 498-515 行（删除）、第 770-863 行（credColumns）
// 与第 1199-1245 行（页签 JSX）：antd Table / Tag / Typography 换成 DataTable / Badge / 文本，行内操作与删除请求不变。
import { useCallback, useMemo, useState } from 'react'
import { CircleCheck, KeyRound } from 'lucide-react'
import { deleteHostCredential } from '../../api/hosts'
import type { HostCredential } from '../../api/hosts'
import { CdsButton, EmptyState, ErrorState, Mono, useCdsConfirm } from '../../components/ui'
import { ListCard, ResourceToolbar, RowActions } from '../../components/list'
import { Badge } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { useMessage } from '../../components/ui/use-message'
import { formatDateTime } from '../../lib/format'

export function CredentialsTab({
  creds,
  loading,
  initialLoading,
  error,
  onRetry,
  onRefresh,
  onOpenCredForm,
}: {
  creds: HostCredential[]
  loading: boolean
  initialLoading: boolean
  error: string | null
  onRetry: () => void
  onRefresh: () => void
  onOpenCredForm: (cred?: HostCredential) => void
}) {
  const message = useMessage()
  const confirm = useCdsConfirm()
  const [credSearch, setCredSearch] = useState<string>('')

  const filteredCreds = useMemo(() => {
    const q = credSearch.trim().toLowerCase()
    if (!q) return creds
    return creds.filter(
      (c) =>
        c.name.toLowerCase().includes(q) ||
        c.username.toLowerCase().includes(q) ||
        (c.description ?? '').toLowerCase().includes(q),
    )
  }, [creds, credSearch])

  const handleDeleteCred = useCallback(
    (cred: HostCredential) => {
      confirm({
        title: '删除托管凭据',
        description: `确定要删除凭据「${cred.name}」吗？`,
        confirmLabel: '确认删除',
        variant: 'danger',
        onConfirm: async () => {
          try {
            await deleteHostCredential(cred.id)
            message.success('已删除凭据')
            onRefresh()
          } catch (e) {
            message.error((e as Error).message)
          }
        },
      })
    },
    [confirm, message, onRefresh],
  )

  const credColumns = useMemo<DataColumn<HostCredential>[]>(
    () => [
      {
        title: '凭据名称',
        key: 'name',
        width: 240,
        render: (_: unknown, record: HostCredential) => (
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <KeyRound size={14} aria-hidden="true" style={{ color: 'var(--cds-info)', flexShrink: 0 }} />
            <span style={{ fontWeight: 600, fontSize: 13 }}>{record.name}</span>
          </div>
        ),
      },
      {
        title: 'SSH 用户名',
        key: 'username',
        width: 140,
        render: (_: unknown, record: HostCredential) => <Mono style={{ fontSize: 13 }}>{record.username}</Mono>,
      },
      {
        title: '认证方式',
        key: 'auth_type',
        width: 150,
        render: (_: unknown, record: HostCredential) =>
          record.auth_type === 'private_key' ? (
            <Badge tone="neutral">SSH 私钥 (PEM)</Badge>
          ) : (
            <Badge tone="info">密码认证 (Password)</Badge>
          ),
      },
      {
        title: '加密存储状态与备注',
        key: 'desc',
        minWidth: 240,
        render: (_: unknown, record: HostCredential) => (
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Badge tone="success" icon={<CircleCheck size={12} aria-hidden="true" />}>
              AES-256-GCM 密文托管
            </Badge>
            <span
              title={record.description || undefined}
              style={{ minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', fontSize: 12, color: 'var(--cds-text-secondary)' }}
            >
              {record.description || '仅供后端 SSH/SFTP 与 AI 免密工具内部解密使用'}
            </span>
          </div>
        ),
      },
      {
        title: '关联主机数',
        key: 'host_count',
        width: 120,
        render: (_: unknown, record: HostCredential) => (
          <Mono className="font-semibold" style={{ fontSize: 13 }}>
            {record.host_count ?? 0} 台
          </Mono>
        ),
      },
      {
        title: '更新时间',
        key: 'updated_at',
        width: 165,
        render: (_: unknown, record: HostCredential) => (
          <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{formatDateTime(record.updated_at)}</Mono>
        ),
      },
      {
        title: '操作',
        key: 'actions',
        width: 60,
        align: 'right',
        render: (_: unknown, record: HostCredential) => (
          <RowActions
            items={[
              {
                key: 'edit',
                label: '编辑凭据 / 轮换密钥',
                perm: 'host.write',
                scopeLevel: 'platform',
                onClick: () => onOpenCredForm(record),
              },
              'divider',
              {
                key: 'delete',
                label: '删除凭据',
                danger: true,
                perm: 'host.write',
                scopeLevel: 'platform',
                onClick: () => handleDeleteCred(record),
              },
            ]}
          />
        ),
      },
    ],
    [handleDeleteCred, onOpenCredForm],
  )

  return (
    <ListCard>
      <ResourceToolbar
        search={credSearch}
        onSearchChange={setCredSearch}
        searchPlaceholder="搜索凭据名称或用户名…"
        searchWidth={220}
        onRefresh={onRetry}
        refreshing={loading}
        createLabel="新建凭据"
        createPerm="host.write"
        createScopeLevel="platform"
        onCreate={() => onOpenCredForm()}
      />
      {error ? (
        <div style={{ padding: 16 }}>
          <ErrorState message={error} retry={onRetry} />
        </div>
      ) : (
        <DataTable<HostCredential>
          rowKey="id"
          columns={credColumns}
          data={filteredCreds}
          isInitialLoading={initialLoading}
          skeletonRows={4}
          pagination={false}
          emptyText={
            <EmptyState
              variant={credSearch.trim() !== '' && creds.length > 0 ? 'search' : 'readonly'}
              title={credSearch.trim() !== '' && creds.length > 0 ? '没有符合搜索条件的凭据' : '凭据库为空'}
              hint={
                credSearch.trim() !== '' && creds.length > 0
                  ? `已录入 ${creds.length} 项凭据，当前搜索关键词无匹配`
                  : '新建统一的 SSH 密码或私钥凭据后，可批量绑定到多台主机或一键导入 K8s 集群节点。'
              }
              action={
                credSearch.trim() !== '' && creds.length > 0 ? (
                  <CdsButton size="sm" variant="secondary" onClick={() => setCredSearch('')}>
                    清除筛选
                  </CdsButton>
                ) : undefined
              }
            />
          }
        />
      )}
    </ListCard>
  )
}
