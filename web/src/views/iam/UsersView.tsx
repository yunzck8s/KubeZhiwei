// IAM 用户管理视图：提供用户分页查询、状态筛选、新建/编辑、强制改密、启停切换、重置密码、强制下线、删除及角色绑定抽屉。
import { useMemo, useRef, useState } from 'react'
import { Pencil, KeyRound, Power, RefreshCw, ShieldCheck, Trash2, Unplug, User } from 'lucide-react'
import { useApi } from '../../hooks/useApi'
import { useDebouncedValue } from '../../hooks/useDebouncedValue'
import {
  createUser,
  deleteUser,
  formatBindingLabel,
  getUserStatusVisual,
  kickUserSessions,
  listRoles,
  listUsers,
  resetUserPassword,
  updateUser,
  updateUserStatus,
} from '../../api/iam'
import type { UserItem, UserStatus } from '../../api/iam'
import { useOptionalAuth } from '../../context/AuthContext'
import { isReadonly } from '../../api/auth'
import { formatDateTime } from '../../lib/format'
import { isEffectiveSuperAdminUser } from '../../lib/iamBindingModel'
import {
  CdsButton,
  ConfirmationDialog,
  CopyButton,
  EmptyState,
  ErrorState,
  MiddleEllipsisMono,
  Mono,
  SegmentedControl,
  StatusDot,
  useCdsConfirm,
} from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Checkbox } from '../../components/ui/checkbox'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Input, PasswordInput } from '../../components/ui/input'
import { Pagination } from '../../components/ui/pagination'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useMessage } from '../../components/ui/use-message'
import { ACTION_WIDTH, AGE_WIDTH, AgeCell, ListCard, ResourceToolbar, RowActions } from '../../components/list'
import type { RowAction } from '../../components/list'
import { IamField } from './IamField'
import type { FormErr } from './IamField'
import { useFocusFirstInvalid } from './useFocusFirstInvalid'
import { UserBindingsDrawer } from './UserBindingsDrawer'

const USERNAME_RE = /^[a-zA-Z0-9._-]{2,64}$/
const MONO_STYLE = { fontFamily: 'var(--font-anthropic-mono)' } as const

function generateStrongPassword(length = 16): string {
  const chars = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789!@#$%^&*'
  const out: string[] = []
  if (typeof crypto !== 'undefined' && typeof crypto.getRandomValues === 'function') {
    const buf = new Uint32Array(length)
    crypto.getRandomValues(buf)
    for (let i = 0; i < length; i++) out.push(chars[buf[i] % chars.length])
    return out.join('')
  }
  for (let i = 0; i < length; i++) out.push(chars[Math.floor(Math.random() * chars.length)])
  return out.join('')
}

export function UsersView() {
  const message = useMessage()
  const confirm = useCdsConfirm()
  const auth = useOptionalAuth()

  const [keyword, setKeyword] = useState('')
  const [statusFilter, setStatusFilter] = useState<'all' | 'active' | 'disabled' | 'locked'>('all')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(15)
  const [localRefresh, setLocalRefresh] = useState(0)

  // 渲染期同步重置页码（位于 useDebouncedValue 与 useApi 之前）
  const [prevStatus, setPrevStatus] = useState(statusFilter)
  if (prevStatus !== statusFilter) {
    setPrevStatus(statusFilter)
    setPage(1)
  }
  const debouncedKeyword = useDebouncedValue(keyword)
  const [prevDebouncedKw, setPrevDebouncedKw] = useState(debouncedKeyword)
  if (prevDebouncedKw !== debouncedKeyword) {
    setPrevDebouncedKw(debouncedKeyword)
    setPage(1)
  }

  const usersQuery = useApi(
    () => listUsers({ keyword: debouncedKeyword || undefined, status: statusFilter === 'all' ? undefined : statusFilter, page, page_size: pageSize }),
    [debouncedKeyword, statusFilter, page, pageSize, localRefresh],
    { resetKey: 'iam-users' },
  )
  const rolesQuery = useApi(() => listRoles(), [localRefresh], { resetKey: 'iam-roles-lookup' })

  const items = useMemo(() => usersQuery.data?.items ?? [], [usersQuery.data])
  const total = usersQuery.data?.total ?? 0
  const roles = useMemo(() => rolesQuery.data ?? [], [rolesQuery.data])

  // 新建 / 编辑用户弹窗状态
  const [userDialogOpen, setUserDialogOpen] = useState(false)
  const [editingUser, setEditingUser] = useState<UserItem | null>(null)
  const [uUsername, setUUsername] = useState('')
  const [uDisplayName, setUDisplayName] = useState('')
  const [uEmail, setUEmail] = useState('')
  const [uPassword, setUPassword] = useState('')
  const [uMustChangePwd, setUMustChangePwd] = useState(true)
  const [uSubmitting, setUSubmitting] = useState(false)
  const [uError, setUError] = useState<FormErr | null>(null)
  const [uTick, setUTick] = useState(0)
  const userFormRef = useRef<HTMLDivElement>(null)
  useFocusFirstInvalid(userFormRef, uTick)

  // 重置密码弹窗状态
  const [resetTarget, setResetTarget] = useState<UserItem | null>(null)
  const [resetPassword, setResetPassword] = useState('')
  const [resetMustChange, setResetMustChange] = useState(true)
  const [resetSubmitting, setResetSubmitting] = useState(false)
  const [resetError, setResetError] = useState<FormErr | null>(null)
  const [resetTick, setResetTick] = useState(0)
  const resetFormRef = useRef<HTMLDivElement>(null)
  useFocusFirstInvalid(resetFormRef, resetTick)

  // 角色绑定抽屉状态
  const [bindingTarget, setBindingTarget] = useState<UserItem | null>(null)
  const [bindingOpen, setBindingOpen] = useState(false)

  const triggerRefresh = () => setLocalRefresh((n) => n + 1)

  const openUserModal = (u: UserItem | null) => {
    setEditingUser(u)
    setUUsername(u?.username ?? '')
    setUDisplayName(u?.display_name ?? '')
    setUEmail(u?.email ?? '')
    setUPassword('')
    setUMustChangePwd(u ? Boolean(u.must_change_password) : true)
    setUError(null)
    setUserDialogOpen(true)
  }
  // 关闭时清掉明文密码（手册 §六）
  const closeUserDialog = () => {
    setUPassword('')
    setUserDialogOpen(false)
  }

  const openResetModal = (u: UserItem) => {
    setResetTarget(u)
    setResetPassword('')
    setResetMustChange(true)
    setResetError(null)
  }
  const closeResetDialog = () => {
    setResetPassword('')
    setResetTarget(null)
  }

  const failUser = (field: string, msg: string) => {
    setUError({ field, message: msg })
    setUTick((t) => t + 1)
  }

  const handleSaveUser = async () => {
    const displayName = uDisplayName.trim()
    const email = uEmail.trim()
    if (!editingUser && !USERNAME_RE.test(uUsername.trim())) return failUser('username', '用户名需为 2-64 位字母、数字、点、下划线或连字符')
    if (!displayName) return failUser('displayName', '显示名称不能为空')
    if (!editingUser && uPassword.length < 8) return failUser('password', '初始密码长度至少 8 位')

    setUSubmitting(true)
    setUError(null)
    try {
      if (editingUser) {
        await updateUser(editingUser.id, { display_name: displayName, email, must_change_password: uMustChangePwd })
        message.success(`已更新用户 ${editingUser.username}`)
        if (auth?.me?.user.id === editingUser.id) void auth.refreshMe()
      } else {
        await createUser({
          username: uUsername.trim(),
          display_name: displayName,
          email: email || undefined,
          password: uPassword,
          must_change_password: uMustChangePwd,
          status: 'active',
        })
        message.success(`已创建用户 ${uUsername.trim()}`)
      }
      closeUserDialog()
      triggerRefresh()
    } catch (err) {
      setUError({ field: null, message: (err as Error)?.message || '保存用户失败' })
    } finally {
      setUSubmitting(false)
    }
  }

  const handleResetPassword = async () => {
    if (!resetTarget) return
    if (resetPassword.length < 8) {
      setResetError({ field: 'password', message: '新密码长度至少 8 位' })
      setResetTick((t) => t + 1)
      return
    }
    setResetSubmitting(true)
    setResetError(null)
    try {
      await resetUserPassword(resetTarget.id, { password: resetPassword, must_change_password: resetMustChange })
      message.success(`已重置 ${resetTarget.username} 的登录密码`)
      closeResetDialog()
      triggerRefresh()
    } catch (err) {
      setResetError({ field: null, message: (err as Error)?.message || '重置密码失败' })
    } finally {
      setResetSubmitting(false)
    }
  }

  const handleToggleStatus = (u: UserItem) => {
    const nextStatus: UserStatus = u.status === 'active' ? 'disabled' : 'active'
    const disabling = nextStatus === 'disabled'
    confirm({
      title: disabling ? '禁用用户账号' : '启用用户账号',
      variant: disabling ? 'danger' : 'default',
      confirmLabel: disabling ? '确认禁用' : '确认启用',
      description: disabling ? (
        <span>禁用 <Mono>{u.username}</Mono> 后，该用户将无法登录且现有会话会失效。</span>
      ) : (
        <span>确定重新启用用户 <Mono>{u.username}</Mono> 吗？</span>
      ),
      onConfirm: async () => {
        try {
          await updateUserStatus(u.id, nextStatus)
          message.success(disabling ? `已禁用 ${u.username}` : `已启用 ${u.username}`)
          triggerRefresh()
        } catch (err) {
          message.error((err as Error)?.message || '更新状态失败')
        }
      },
    })
  }

  const handleKick = (u: UserItem) => {
    confirm({
      title: '强制下线所有会话',
      variant: 'danger',
      confirmLabel: '强制下线',
      description: <span>确定立即吊销 <Mono>{u.username}</Mono> 的全部活跃登录会话吗？对方正在进行的控制台操作将需要重新登录。</span>,
      onConfirm: async () => {
        try {
          await kickUserSessions(u.id)
          message.success(`已强制下线 ${u.username} 的全部会话`)
        } catch (err) {
          message.error((err as Error)?.message || '强制下线失败')
        }
      },
    })
  }

  const handleDelete = (u: UserItem) => {
    confirm({
      title: '删除用户账号',
      variant: 'danger',
      confirmLabel: '确认删除',
      description: <span>确定永久删除用户 <Mono>{u.username}</Mono>（{u.display_name || '-'}）及其全部角色绑定与访问令牌吗？此操作不可撤销。</span>,
      onConfirm: async () => {
        try {
          await deleteUser(u.id)
          message.success(`已删除用户 ${u.username}`)
          if (items.length <= 1 && page > 1) setPage((p) => p - 1)
          triggerRefresh()
        } catch (err) {
          message.error((err as Error)?.message || '删除用户失败')
        }
      },
    })
  }

  const canWriteIam = auth ? auth.hasPlatformPerm('iam.write') : !isReadonly()
  const readonlyUser = !canWriteIam
  const actorIsSuperAdmin = Boolean(auth?.isSuperAdmin)
  const currentUserId = auth?.me?.user.id

  const columns: DataColumn<UserItem>[] = [
    {
      key: 'user',
      title: '用户',
      minWidth: 230,
      render: (_, u) => (
        <div className="flex flex-col gap-0.5">
          <div className="flex flex-wrap items-center gap-1.5">
            <MiddleEllipsisMono text={u.username} copyable style={{ fontWeight: 600, color: 'var(--cds-text-primary)' }} />
            {u.is_builtin && <Tag size="sm" tone="info">内置</Tag>}
            {u.is_super_admin && <Tag size="sm" tone="neutral">超管</Tag>}
            {u.must_change_password && <Tag size="sm" tone="warning">须改密</Tag>}
          </div>
          <span className="text-footnote text-[var(--cds-text-secondary)]">{u.display_name || '—'}</span>
        </div>
      ),
    },
    {
      key: 'email',
      title: '邮箱',
      dataIndex: 'email',
      width: 190,
      render: (v) => (
        <Mono className={`block truncate text-footnote ${v ? 'text-[var(--cds-text-secondary)]' : 'text-[var(--cds-text-muted)]'}`} title={(v as string | undefined) || undefined}>
          {(v as string | undefined) || '—'}
        </Mono>
      ),
    },
    {
      key: 'status',
      title: '状态',
      dataIndex: 'status',
      width: 100,
      render: (st) => {
        const vis = getUserStatusVisual(st as UserStatus)
        return <StatusDot kind={vis.kind} label={vis.label} />
      },
    },
    {
      key: 'roles',
      title: '角色授权',
      width: 260,
      render: (_, u) => {
        const boundRoles = u.roles ?? []
        const count = boundRoles.length || u.bindings_count || 0
        const superAdminLocked = !actorIsSuperAdmin && isEffectiveSuperAdminUser(u)
        return (
          <div className="flex flex-wrap items-center gap-1.5">
            {boundRoles.slice(0, 2).map((b, i) => (
              <Tag key={b.id || `${b.role_id}-${i}`} size="sm">
                {formatBindingLabel(b)}
              </Tag>
            ))}
            {boundRoles.length > 2 && (
              // Tooltip 触发器会给直接子元素注入 onClick，Badge 见到 onClick 就变成 role=button / Tab 停靠点 / 手形；
              // 套一层 span 让 Tag 本身拿不到 onClick，完整清单靠 sr-only 文本给读屏。
              <SimpleTooltip title={boundRoles.slice(2).map(formatBindingLabel).join('；')}>
                <span className="inline-flex">
                  <Tag size="sm">+{boundRoles.length - 2}</Tag>
                  <span className="sr-only">（另有授权：{boundRoles.slice(2).map(formatBindingLabel).join('；')}）</span>
                </span>
              </SimpleTooltip>
            )}
            <SimpleTooltip title={superAdminLocked && !readonlyUser ? '仅超级管理员可调整超级管理员授权' : undefined}>
              <span>
                <CdsButton
                  size="xxs"
                  variant="tinted"
                  icon={<ShieldCheck size={14} aria-hidden="true" />}
                  disabled={superAdminLocked && !readonlyUser}
                  onClick={() => {
                    if (superAdminLocked && !readonlyUser) return
                    setBindingTarget(u)
                    setBindingOpen(true)
                  }}
                >
                  {readonlyUser ? `查看 (${count})` : count > 0 ? `授权 (${count})` : '配置授权'}
                </CdsButton>
              </span>
            </SimpleTooltip>
          </div>
        )
      },
    },
    {
      key: 'last_login_at',
      title: '最近登录',
      dataIndex: 'last_login_at',
      width: 162,
      render: (ts) => <Mono className="text-footnote text-[var(--cds-text-tertiary)]">{formatDateTime(ts as string | undefined)}</Mono>,
    },
    {
      key: 'age',
      title: '运行时长',
      width: AGE_WIDTH,
      align: 'right',
      render: (_, u) => <AgeCell ts={u.created_at} />,
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      render: (_, u) => {
        const isSelf = Boolean(currentUserId && u.id === currentUserId)
        const superAdminLocked = !actorIsSuperAdmin && isEffectiveSuperAdminUser(u)
        const actions: RowAction[] = [
          {
            key: 'detail',
            label: readonlyUser ? '查看授权' : '授权绑定',
            icon: <ShieldCheck size={14} aria-hidden="true" />,
            disabled: superAdminLocked && !readonlyUser,
            onClick: () => {
              if (superAdminLocked && !readonlyUser) return
              setBindingTarget(u)
              setBindingOpen(true)
            },
          },
          {
            key: 'edit',
            label: '编辑资料',
            icon: <Pencil size={14} aria-hidden="true" />,
            perm: 'iam.write',
            scopeLevel: 'platform',
            disabled: superAdminLocked,
            onClick: () => {
              if (!superAdminLocked) openUserModal(u)
            },
          },
          {
            key: 'reset_pwd',
            label: '重置密码',
            icon: <KeyRound size={14} aria-hidden="true" />,
            perm: 'iam.write',
            scopeLevel: 'platform',
            disabled: superAdminLocked,
            onClick: () => {
              if (!superAdminLocked) openResetModal(u)
            },
          },
          {
            key: 'toggle_status',
            label: u.status === 'active' ? '禁用账号' : '启用账号',
            icon: <Power size={14} aria-hidden="true" />,
            perm: 'iam.write',
            scopeLevel: 'platform',
            disabled: u.is_builtin || isSelf || superAdminLocked,
            onClick: () => {
              if (!superAdminLocked) handleToggleStatus(u)
            },
          },
          {
            key: 'kick',
            label: '强制下线',
            icon: <Unplug size={14} aria-hidden="true" />,
            perm: 'iam.write',
            scopeLevel: 'platform',
            disabled: superAdminLocked,
            onClick: () => {
              if (!superAdminLocked) handleKick(u)
            },
          },
          ...(!u.is_builtin && !isSelf
            ? [
                'divider' as const,
                {
                  key: 'delete',
                  label: '删除用户',
                  icon: <Trash2 size={14} aria-hidden="true" />,
                  danger: true,
                  perm: 'iam.write',
                  scopeLevel: 'platform',
                  disabled: superAdminLocked,
                  onClick: () => {
                    if (!superAdminLocked) handleDelete(u)
                  },
                } satisfies RowAction,
              ]
            : []),
        ]
        return <RowActions items={actions} />
      },
    },
  ]

  const isInitialLoading = usersQuery.loading && !usersQuery.data

  return (
    <div className="cds-page-enter">
      <ListCard>
        <ResourceToolbar
          title="用户管理"
          badge={<Tag icon={<User size={12} aria-hidden="true" />}><span className="tabular-nums">{total} 位用户</span></Tag>}
          search={keyword}
          onSearchChange={setKeyword}
          searchPlaceholder="搜索用户名 / 姓名 / 邮箱…"
          extraLeft={
            <SegmentedControl<'all' | 'active' | 'disabled' | 'locked'>
              size="sm"
              value={statusFilter}
              onChange={setStatusFilter}
              options={[
                { value: 'all', label: '全部' },
                { value: 'active', label: '正常' },
                { value: 'disabled', label: '已禁用' },
                { value: 'locked', label: '已锁定' },
              ]}
            />
          }
          onRefresh={triggerRefresh}
          refreshing={usersQuery.loading}
          createLabel="新建用户"
          createPerm="iam.write"
          createScopeLevel="platform"
          onCreate={() => openUserModal(null)}
        />

        {usersQuery.error && !usersQuery.data ? (
          <ErrorState message={usersQuery.error} retry={usersQuery.retry} />
        ) : !isInitialLoading && items.length === 0 ? (
          <EmptyState
            variant={debouncedKeyword || statusFilter !== 'all' ? 'search' : 'readonly'}
            title={debouncedKeyword || statusFilter !== 'all' ? '没有匹配的用户' : '暂无用户'}
            hint="可点击右上角「新建用户」创建运维或研发账号，并为其绑定集群/命名空间角色。"
          />
        ) : (
          <DataTable<UserItem>
            rowKey={(u) => u.id || u.username}
            tableLayout="fixed"
            scroll={{ x: 1060 }}
            columns={columns}
            data={items}
            isInitialLoading={isInitialLoading}
            skeletonRows={8}
            pagination={false}
          />
        )}

        {!isInitialLoading && total > 0 && (
          <div className="flex justify-end px-5 py-3" style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
            <Pagination
              current={page}
              pageSize={pageSize}
              total={total}
              showSizeChanger
              pageSizeOptions={[10, 15, 30, 50]}
              showTotal={(t) => `共 ${t} 条`}
              // 与迁移前一致：改每页条数回第 1 页，翻页只改页码
              onChange={(p, ps) => {
                if (ps !== pageSize) {
                  setPageSize(ps)
                  setPage(1)
                } else {
                  setPage(p)
                }
              }}
            />
          </div>
        )}
      </ListCard>

      <ConfirmationDialog
        open={userDialogOpen}
        onClose={() => !uSubmitting && closeUserDialog()}
        onConfirm={handleSaveUser}
        title={editingUser ? `编辑用户 · ${editingUser.username}` : '新建用户'}
        confirmLabel={editingUser ? '保存修改' : '创建用户'}
        confirmLoading={uSubmitting}
        size="md"
      >
        <div ref={userFormRef} className="flex flex-col gap-3">
          {uError && !uError.field && <Alert tone="error" showIcon title={uError.message} />}
          <IamField label="登录用户名" error={uError?.field === 'username' ? uError.message : null}>
            {(p) => (
              <Input
                {...p}
                value={uUsername}
                disabled={Boolean(editingUser)}
                onValueChange={setUUsername}
                placeholder="如 zhangsan"
                style={MONO_STYLE}
              />
            )}
          </IamField>
          <IamField label="显示名称" error={uError?.field === 'displayName' ? uError.message : null}>
            {(p) => <Input {...p} value={uDisplayName} onValueChange={setUDisplayName} placeholder="如 张三（平台运维）" />}
          </IamField>
          <IamField label="邮箱">
            {(p) => <Input {...p} value={uEmail} onValueChange={setUEmail} placeholder="选填，如 zhangsan@example.com" />}
          </IamField>
          {!editingUser && (
            <IamField
              label="初始密码"
              error={uError?.field === 'password' ? uError.message : null}
              labelExtra={
                <>
                  {uPassword && <CopyButton text={uPassword} size="xxs" label="复制密码" />}
                  <CdsButton size="xxs" variant="tinted" icon={<RefreshCw size={14} aria-hidden="true" />} onClick={() => setUPassword(generateStrongPassword())}>
                    随机生成
                  </CdsButton>
                </>
              }
            >
              {(p) => <PasswordInput {...p} value={uPassword} onValueChange={setUPassword} placeholder="至少 8 位字符" autoComplete="new-password" spellCheck={false} />}
            </IamField>
          )}
          <label className="flex cursor-pointer items-center gap-2 text-body">
            <Checkbox checked={uMustChangePwd} onCheckedChange={setUMustChangePwd} />
            <span>下次登录要求强制修改密码</span>
          </label>
        </div>
      </ConfirmationDialog>

      <ConfirmationDialog
        open={Boolean(resetTarget)}
        onClose={() => !resetSubmitting && closeResetDialog()}
        onConfirm={handleResetPassword}
        title="重置用户密码"
        confirmLabel="确认重置"
        confirmLoading={resetSubmitting}
        size="sm"
      >
        <div ref={resetFormRef} className="flex flex-col gap-3">
          {resetTarget && (
            <div className="rounded-cds bg-[var(--cds-surface-3)] px-3 py-2 text-footnote">
              目标账号：<Mono className="font-semibold">{resetTarget.username}</Mono>（{resetTarget.display_name || '-'}）
            </div>
          )}
          {resetError && !resetError.field && <Alert tone="error" showIcon title={resetError.message} />}
          <IamField
            label="新密码"
            error={resetError?.field === 'password' ? resetError.message : null}
            labelExtra={
              <>
                {resetPassword && <CopyButton text={resetPassword} size="xxs" label="复制" />}
                <CdsButton size="xxs" variant="tinted" icon={<RefreshCw size={14} aria-hidden="true" />} onClick={() => setResetPassword(generateStrongPassword())}>
                  随机生成
                </CdsButton>
              </>
            }
          >
            {(p) => <PasswordInput {...p} value={resetPassword} onValueChange={setResetPassword} placeholder="至少 8 位字符" autoComplete="new-password" spellCheck={false} />}
          </IamField>
          <label className="flex cursor-pointer items-center gap-2 text-body">
            <Checkbox checked={resetMustChange} onCheckedChange={setResetMustChange} />
            <span>强制用户下次登录后修改密码</span>
          </label>
        </div>
      </ConfirmationDialog>

      <UserBindingsDrawer
        user={bindingTarget}
        open={bindingOpen}
        roles={roles}
        readOnly={readonlyUser || (!actorIsSuperAdmin && isEffectiveSuperAdminUser(bindingTarget))}
        actorIsSuperAdmin={actorIsSuperAdmin}
        onClose={() => setBindingOpen(false)}
        onSaved={() => {
          triggerRefresh()
          if (bindingTarget && currentUserId && bindingTarget.id === currentUserId) void auth?.refreshMe()
        }}
      />
    </div>
  )
}
