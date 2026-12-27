// 个人安全中心视图：展示当前账号主体与有效 RBAC 权限快照，支持修改密码、管理个人活跃登录会话及签发/吊销 PAT 访问令牌。
import { useMemo, useRef, useState } from 'react'
import { Key, Laptop, Lock, Plus, ShieldCheck, Trash2, User } from 'lucide-react'
import { useApi } from '../../hooks/useApi'
import {
  createMyToken,
  formatBindingLabel,
  getAuthMe,
  getUserStatusVisual,
  listMySessions,
  listMyTokens,
  revokeMySession,
  revokeMyToken,
  updateMyPassword,
} from '../../api/iam'
import type { ApiTokenItem, AuthMeResponse, SessionItem } from '../../api/iam'
import { useOptionalAuth } from '../../context/AuthContext'
import { clearToken } from '../../api/auth'
import { formatDateTime } from '../../lib/format'
import {
  Card,
  CardTitle,
  CdsButton,
  CdsMetaGrid,
  ConfirmationDialog,
  CopyButton,
  EmptyState,
  ErrorState,
  MiddleEllipsisMono,
  Mono,
  PageHeader,
  SegmentedControl,
  StatusDot,
  useCdsConfirm,
} from '../../components/ui'
import type { CdsMetaItem } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Input, PasswordInput } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useMessage } from '../../components/ui/use-message'
import { SkeletonBlock } from '../../components/cds/StatusIndicators'
import { AGE_WIDTH, AgeCell, ListCard, ResourceToolbar } from '../../components/list'
import { IamField } from './IamField'
import type { FormErr } from './IamField'
import { useFocusFirstInvalid } from './useFocusFirstInvalid'

type ProfileTab = 'overview' | 'password' | 'sessions' | 'tokens'

const FIELD_LABEL = 'mb-1.5 text-footnote font-medium text-[var(--cds-text-secondary)]'
const EXPIRY_OPTIONS = [
  { value: 7, label: '7 天后过期' },
  { value: 30, label: '30 天后过期（推荐）' },
  { value: 90, label: '90 天后过期' },
  { value: 365, label: '365 天后过期' },
  { value: 0, label: '永不过期' },
]

export function ProfileView() {
  const message = useMessage()
  const confirm = useCdsConfirm()
  const auth = useOptionalAuth()

  const [activeTab, setActiveTab] = useState<ProfileTab>(() => (auth?.mustChangePassword ? 'password' : 'overview'))
  const [localRefresh, setLocalRefresh] = useState(0)

  // 当外部尚未包裹 AuthProvider 时兜底直拉 /api/auth/me（不传 Promise.resolve）
  const fallbackMeQuery = useApi(() => getAuthMe(), [localRefresh], { enabled: !auth, resetKey: 'profile-fallback-me' })

  const me: AuthMeResponse | null = auth ? auth.me : fallbackMeQuery.data
  const meLoading = auth ? auth.loading && !auth.me : fallbackMeQuery.loading && !fallbackMeQuery.data
  const meError = auth ? auth.error : fallbackMeQuery.error
  const isBreakglass = Boolean(me?.breakglass)
  const mustChangePassword = Boolean(auth?.mustChangePassword || me?.user?.must_change_password)

  const [prevMustChange, setPrevMustChange] = useState(mustChangePassword)
  if (prevMustChange !== mustChangePassword) {
    setPrevMustChange(mustChangePassword)
    if (mustChangePassword) {
      setActiveTab('password')
    }
  }
  const effectiveTab: ProfileTab =
    mustChangePassword && (activeTab === 'sessions' || activeTab === 'tokens') ? 'password' : activeTab

  const refreshPrincipal = async () => {
    if (auth) await auth.refreshMe()
    else setLocalRefresh((n) => n + 1)
  }

  const [oldPwd, setOldPwd] = useState('')
  const [newPwd, setNewPwd] = useState('')
  const [confirmPwd, setConfirmPwd] = useState('')
  const [pwdSubmitting, setPwdSubmitting] = useState(false)
  const [pwdError, setPwdError] = useState<FormErr | null>(null)
  const [pwdTick, setPwdTick] = useState(0)
  const [pwdSuccess, setPwdSuccess] = useState(false)
  const pwdFormRef = useRef<HTMLFormElement>(null)
  // 同步「提交中」标志：pwdSubmitting 是 state，回车连按时第二次 submit 读到的仍是旧闭包里的 false，会再发一次 PUT
  const pwdBusyRef = useRef(false)
  useFocusFirstInvalid(pwdFormRef, pwdTick)

  const [sessionKw, setSessionKw] = useState('')
  const [tokenKw, setTokenKw] = useState('')

  const sessionsQuery = useApi(() => listMySessions(), [localRefresh], {
    enabled: effectiveTab === 'sessions' && !isBreakglass && !mustChangePassword,
    resetKey: 'profile-sessions',
  })
  const tokensQuery = useApi(() => listMyTokens(), [localRefresh], {
    enabled: effectiveTab === 'tokens' && !isBreakglass && !mustChangePassword,
    resetKey: 'profile-tokens',
  })

  const [createTokenOpen, setCreateTokenOpen] = useState(false)
  const [tokenName, setTokenName] = useState('')
  const [tokenExpireDays, setTokenExpireDays] = useState<number>(30)
  const [tokenCreating, setTokenCreating] = useState(false)
  const [tokenFormError, setTokenFormError] = useState<FormErr | null>(null)
  const [tokenTick, setTokenTick] = useState(0)
  const tokenFormRef = useRef<HTMLDivElement>(null)
  useFocusFirstInvalid(tokenFormRef, tokenTick)
  const [revealedToken, setRevealedToken] = useState<{ token: string; name: string } | null>(null)

  const failPwd = (field: string, msg: string) => {
    setPwdError({ field, message: msg })
    setPwdTick((t) => t + 1)
  }

  const handlePasswordSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (isBreakglass || pwdBusyRef.current) return
    setPwdError(null)
    setPwdSuccess(false)
    if (!oldPwd) return failPwd('old', '请输入当前密码')
    if (newPwd.length < 8) return failPwd('new', '新密码长度至少 8 位')
    if (newPwd === oldPwd) return failPwd('new', '新密码不能与当前密码相同')
    if (newPwd !== confirmPwd) return failPwd('confirm', '两次输入的新密码不一致')

    pwdBusyRef.current = true
    setPwdSubmitting(true)
    try {
      await updateMyPassword(oldPwd, newPwd)
      setOldPwd('')
      setNewPwd('')
      setConfirmPwd('')
      setPwdSuccess(true)
      message.success('密码修改成功')
      await refreshPrincipal()
    } catch (err) {
      setPwdError({ field: null, message: (err as Error)?.message || '密码修改失败' })
    } finally {
      pwdBusyRef.current = false
      setPwdSubmitting(false)
    }
  }

  const handleRevokeSession = (s: SessionItem) => {
    const isCurrent = Boolean(s.current || s.is_current)
    confirm({
      title: isCurrent ? '下线当前登录会话' : '下线该登录会话',
      variant: 'danger',
      confirmLabel: '确认下线',
      description: isCurrent ? (
        <span>您正在吊销当前正在使用的会话，操作完成后需重新登录控制台。</span>
      ) : (
        <span>确定吊销来自 <Mono>{s.client_ip || s.ip || '未知 IP'}</Mono> 的登录会话吗？</span>
      ),
      onConfirm: async () => {
        try {
          await revokeMySession(s.id)
          if (isCurrent) {
            if (auth) await auth.logout()
            else {
              clearToken()
              window.location.assign(import.meta.env.BASE_URL + 'login')
            }
            return
          }
          message.success('已吊销目标会话')
          setLocalRefresh((n) => n + 1)
        } catch (err) {
          message.error((err as Error)?.message || '下线会话失败')
        }
      },
    })
  }

  const handleCreateToken = async () => {
    if (isBreakglass) return
    const name = tokenName.trim()
    if (!name) {
      setTokenFormError({ field: 'name', message: '请填写令牌名称' })
      setTokenTick((t) => t + 1)
      return
    }
    setTokenCreating(true)
    setTokenFormError(null)
    try {
      const res = await createMyToken({ name, expires_in_days: tokenExpireDays })
      setCreateTokenOpen(false)
      setTokenName('')
      setRevealedToken({ token: res.token, name: res.item?.name || name })
      setLocalRefresh((n) => n + 1)
    } catch (err) {
      setTokenFormError({ field: null, message: (err as Error)?.message || '创建访问令牌失败' })
    } finally {
      setTokenCreating(false)
    }
  }

  const handleRevokeToken = (t: ApiTokenItem) => {
    confirm({
      title: '吊销个人访问令牌',
      variant: 'danger',
      confirmLabel: '确认吊销',
      description: <span>确定永久吊销令牌 <Mono>{t.name}</Mono> 吗？使用该令牌的脚本或自动化集成将立即收到 401 拒绝响应。</span>,
      onConfirm: async () => {
        try {
          await revokeMyToken(t.id)
          message.success(`已吊销令牌 ${t.name}`)
          setLocalRefresh((n) => n + 1)
        } catch (err) {
          message.error((err as Error)?.message || '吊销令牌失败')
        }
      },
    })
  }

  const metaItems = useMemo<CdsMetaItem[]>(() => {
    if (!me) return []
    const st = getUserStatusVisual(me.user?.status)
    return [
      { key: 'username', label: '登录用户名', value: me.user?.username || '—', copyText: me.user?.username, mono: true },
      { key: 'display_name', label: '显示名称', value: me.user?.display_name || '—' },
      { key: 'email', label: '联系邮箱', value: me.user?.email || '—', mono: Boolean(me.user?.email) },
      { key: 'status', label: '账号状态', value: <StatusDot kind={st.kind} label={st.label} /> },
      {
        key: 'mode',
        label: '授权身份模式',
        value: me.breakglass ? (
          <Tag tone="warning">Break-glass 应急凭证</Tag>
        ) : me.is_super_admin ? (
          <Tag tone="neutral">超级管理员</Tag>
        ) : (
          <Tag tone="info">RBAC 细粒度授权</Tag>
        ),
      },
      { key: 'last_login', label: '最近登录时间', value: formatDateTime(me.user?.last_login_at), mono: true },
    ]
  }, [me])

  const clusterGrantEntries = useMemo(
    () => Object.entries(me?.cluster_grants ?? {}).toSorted(([a], [b]) => a.localeCompare(b)),
    [me?.cluster_grants],
  )

  const sessionsList = useMemo(() => {
    const raw = sessionsQuery.data ?? []
    const q = sessionKw.trim().toLowerCase()
    if (!q) return raw
    return raw.filter((s) => s.id.toLowerCase().includes(q) || (s.client_ip || s.ip || '').toLowerCase().includes(q) || (s.user_agent ?? '').toLowerCase().includes(q))
  }, [sessionKw, sessionsQuery.data])

  const tokensList = useMemo(() => {
    const raw = tokensQuery.data ?? []
    const q = tokenKw.trim().toLowerCase()
    if (!q) return raw
    return raw.filter((t) => t.name.toLowerCase().includes(q) || (t.token_prefix || t.prefix || '').toLowerCase().includes(q))
  }, [tokenKw, tokensQuery.data])

  const sessionColumns: DataColumn<SessionItem>[] = [
    {
      key: 'id',
      title: '会话 ID',
      minWidth: 210,
      render: (_, s) => (
        <div className="flex items-center gap-2">
          <MiddleEllipsisMono text={s.id} copyable />
          {(s.current || s.is_current) && <Tag size="sm" tone="info">当前会话</Tag>}
        </div>
      ),
    },
    { key: 'ip', title: '来源 IP', width: 145, render: (_, s) => <Mono className="text-footnote">{s.client_ip || s.ip || '—'}</Mono> },
    {
      key: 'user_agent',
      title: '客户端 User-Agent',
      dataIndex: 'user_agent',
      render: (ua) => (
        <SimpleTooltip title={(ua as string | undefined) || undefined}>
          <span className="block truncate text-footnote text-[var(--cds-text-secondary)]">{(ua as string | undefined) || '—'}</span>
        </SimpleTooltip>
      ),
    },
    { key: 'created_at', title: '创建时间', dataIndex: 'created_at', width: 162, render: (ts) => <Mono className="text-footnote text-[var(--cds-text-tertiary)]">{formatDateTime(ts as string | undefined)}</Mono> },
    { key: 'expires_at', title: '过期时间', dataIndex: 'expires_at', width: 162, render: (ts) => <Mono className="text-footnote text-[var(--cds-text-tertiary)]">{formatDateTime(ts as string | undefined)}</Mono> },
    { key: 'age', title: '运行时长', width: AGE_WIDTH, align: 'right', render: (_, s) => <AgeCell ts={s.last_active_at || s.last_seen_at || s.created_at} /> },
    {
      key: 'action',
      title: '操作',
      width: 88,
      align: 'center',
      render: (_, s) => <CdsButton size="xs" variant="danger" onClick={() => handleRevokeSession(s)}>下线</CdsButton>,
    },
  ]

  const tokenColumns: DataColumn<ApiTokenItem>[] = [
    {
      key: 'name',
      title: '令牌名称',
      minWidth: 200,
      render: (_, t) => (
        <div className="flex flex-col gap-0.5">
          <span className="truncate font-semibold text-[var(--cds-text-primary)]" title={t.name}>{t.name}</span>
          {(t.token_prefix || t.prefix) && <Mono className="text-caption text-[var(--cds-text-tertiary)]">{t.token_prefix || t.prefix}…</Mono>}
        </div>
      ),
    },
    { key: 'last_used_at', title: '最近使用', dataIndex: 'last_used_at', width: 162, render: (ts) => <Mono className="text-footnote text-[var(--cds-text-tertiary)]">{ts ? formatDateTime(ts as string) : '尚未使用'}</Mono> },
    { key: 'expires_at', title: '过期时间', dataIndex: 'expires_at', width: 162, render: (ts) => <Mono className="text-footnote text-[var(--cds-text-tertiary)]">{ts ? formatDateTime(ts as string) : '永不过期'}</Mono> },
    { key: 'age', title: '运行时长', width: AGE_WIDTH, align: 'right', render: (_, t) => <AgeCell ts={t.created_at} /> },
    {
      key: 'action',
      title: '操作',
      width: 88,
      align: 'center',
      render: (_, t) => <CdsButton size="xs" variant="danger" icon={<Trash2 size={14} aria-hidden="true" />} onClick={() => handleRevokeToken(t)}>吊销</CdsButton>,
    },
  ]

  const sessionsLoading = sessionsQuery.loading && !sessionsQuery.data
  const tokensLoading = tokensQuery.loading && !tokensQuery.data

  return (
    <div className="cds-page-enter">
      <PageHeader
        title="个人安全中心"
        badge={me?.user?.username && <Tag icon={<User size={12} aria-hidden="true" />}><Mono>{me.user.username}</Mono></Tag>}
        center={
          <SegmentedControl<ProfileTab>
            size="sm"
            value={effectiveTab}
            onChange={(next) => {
              if (mustChangePassword && (next === 'sessions' || next === 'tokens')) return
              setActiveTab(next)
            }}
            options={[
              { value: 'overview', label: '账号与权限', icon: <ShieldCheck size={14} aria-hidden="true" /> },
              { value: 'password', label: '修改密码', icon: <Lock size={14} aria-hidden="true" /> },
              { value: 'sessions', label: '活跃会话', icon: <Laptop size={14} aria-hidden="true" />, disabled: mustChangePassword },
              { value: 'tokens', label: 'API 令牌', icon: <Key size={14} aria-hidden="true" />, disabled: mustChangePassword },
            ]}
          />
        }
      />

      {mustChangePassword && (
        <Alert
          tone="warning"
          showIcon
          className="mb-3"
          title="首次登录或密码已重置，请先修改密码"
          description="完成密码修改前，「活跃会话」与「API 令牌」已锁定，仅支持查看账号信息与更新登录密码。"
          action={
            effectiveTab !== 'password' ? (
              <CdsButton size="xs" variant="tinted" onClick={() => setActiveTab('password')}>
                立即改密
              </CdsButton>
            ) : undefined
          }
        />
      )}

      {isBreakglass && (
        <Alert
          tone="warning"
          showIcon
          className="mb-3"
          title="当前使用 Break-glass 应急超级令牌登录"
          description="该模式仅用于数据库或 Redis 异常时的紧急排障，不支持密码修改、会话管理及个人访问令牌签发。"
        />
      )}

      {meLoading ? (
        <Card><SkeletonBlock rows={6} label="加载个人主体信息…" /></Card>
      ) : meError && !me ? (
        <ErrorState message={meError} retry={() => void refreshPrincipal()} />
      ) : !me ? (
        <Card><EmptyState variant="readonly" title="尚未获取到当前登录主体" hint="请确认已登录后刷新页面。" /></Card>
      ) : effectiveTab === 'overview' ? (
        <div className="flex flex-col gap-3.5">
          <Card>
            <CardTitle>账号概览</CardTitle>
            <CdsMetaGrid columns={3} items={metaItems} />
          </Card>

          <Card>
            <CardTitle extra={<span className="text-footnote tabular-nums text-[var(--cds-text-tertiary)]">{(me.roles ?? []).length} 条角色绑定</span>}>
              已授予角色与多集群能力
            </CardTitle>
            <div className="flex flex-col gap-3">
              {(me.is_super_admin || me.breakglass) && (
                <Alert
                  tone="info"
                  showIcon
                  title="当前主体具备全平台超级权限"
                  description="可访问并管理所有平台配置、IAM 体系及全部受管 Kubernetes 集群与命名空间。"
                />
              )}

              <div>
                <div className={FIELD_LABEL}>角色绑定列表</div>
                {(me.roles ?? []).length === 0 ? (
                  <span className="text-footnote text-[var(--cds-text-muted)]">暂无显式角色绑定</span>
                ) : (
                  <div className="flex flex-wrap gap-1.5">
                    {(me.roles ?? []).map((r, i) => (
                      <Tag key={r.id || `${r.role_id}-${i}`}>{formatBindingLabel(r)}</Tag>
                    ))}
                  </div>
                )}
              </div>

              <div>
                <div className={FIELD_LABEL}>平台级权限（<Mono>{(me.platform_permissions ?? []).length}</Mono> 项）</div>
                {(me.platform_permissions ?? []).length === 0 ? (
                  <span className="text-footnote text-[var(--cds-text-muted)]">
                    {me.is_super_admin || me.breakglass ? '全量平台权限（通配放行）' : '无显式平台权限'}
                  </span>
                ) : (
                  <div className="flex flex-wrap gap-1.5">
                    {(me.platform_permissions ?? []).map((p) => (
                      <Tag key={p}><Mono className="text-caption">{p}</Mono></Tag>
                    ))}
                  </div>
                )}
              </div>

              <div>
                <div className={FIELD_LABEL}>集群与命名空间授权（<Mono>{clusterGrantEntries.length}</Mono> 个集群）</div>
                {clusterGrantEntries.length === 0 ? (
                  <span className="text-footnote text-[var(--cds-text-muted)]">
                    {me.is_super_admin || me.breakglass ? '全量集群权限（通配放行）' : '无显式集群授权'}
                  </span>
                ) : (
                  <div className="flex flex-col gap-2">
                    {clusterGrantEntries.map(([clusterName, grant]) => {
                      const nsEntries = Object.entries(grant.namespace_permissions ?? {}).toSorted(([a], [b]) => a.localeCompare(b))
                      return (
                        <div key={clusterName} className="rounded-cds bg-[var(--cds-surface-3)] px-3.5 py-2.5">
                          <div className="mb-1.5 flex flex-wrap items-center justify-between gap-2">
                            <Mono className="text-body font-semibold text-[var(--cds-text-primary)]">{clusterName}</Mono>
                            <div className="flex flex-wrap gap-1.5">
                              <Tag size="sm" tone="info">集群权限 {(grant.cluster_permissions ?? []).length} 项</Tag>
                              {grant.all_namespaces && (
                                <Tag size="sm" tone="interact">全命名空间 ({(grant.all_namespace_permissions ?? []).length} 项)</Tag>
                              )}
                            </div>
                          </div>
                          {nsEntries.length > 0 && (
                            <div className="flex flex-wrap gap-1.5">
                              {nsEntries.map(([nsName, perms]) => (
                                <Tag key={nsName} size="sm"><Mono>{nsName}</Mono> ({(perms ?? []).length} 项)</Tag>
                              ))}
                            </div>
                          )}
                        </div>
                      )
                    })}
                  </div>
                )}
              </div>
            </div>
          </Card>
        </div>
      ) : effectiveTab === 'password' ? (
        <Card style={{ maxWidth: 520 }}>
          <CardTitle>修改登录密码</CardTitle>
          <form ref={pwdFormRef} onSubmit={handlePasswordSubmit}>
            <div className="flex flex-col gap-3">
              {pwdSuccess && <Alert tone="success" showIcon title="密码已更新" description="后续登录请使用新密码。" />}
              {pwdError && !pwdError.field && <Alert tone="error" showIcon title={pwdError.message} />}
              <IamField label="当前密码" error={pwdError?.field === 'old' ? pwdError.message : null}>
                {(p) => <PasswordInput {...p} value={oldPwd} disabled={isBreakglass} onValueChange={setOldPwd} placeholder="请输入当前登录密码" autoComplete="current-password" spellCheck={false} />}
              </IamField>
              <IamField label="新密码" error={pwdError?.field === 'new' ? pwdError.message : null}>
                {(p) => <PasswordInput {...p} value={newPwd} disabled={isBreakglass} onValueChange={setNewPwd} placeholder="至少 8 位字符" autoComplete="new-password" spellCheck={false} />}
              </IamField>
              <IamField label="确认新密码" error={pwdError?.field === 'confirm' ? pwdError.message : null}>
                {(p) => <PasswordInput {...p} value={confirmPwd} disabled={isBreakglass} onValueChange={setConfirmPwd} placeholder="再次输入新密码" autoComplete="new-password" spellCheck={false} />}
              </IamField>
              <div className="mt-1 flex justify-end">
                <CdsButton type="submit" variant="primary" loading={pwdSubmitting} disabled={isBreakglass}>更新密码</CdsButton>
              </div>
            </div>
          </form>
        </Card>
      ) : effectiveTab === 'sessions' ? (
        <ListCard>
          <ResourceToolbar
            title="活跃登录会话"
            search={sessionKw}
            onSearchChange={setSessionKw}
            searchPlaceholder="搜索会话 ID / IP / 终端…"
            onRefresh={() => setLocalRefresh((n) => n + 1)}
            refreshing={sessionsQuery.loading}
          />
          {sessionsQuery.error && !sessionsQuery.data ? (
            <ErrorState message={sessionsQuery.error} retry={sessionsQuery.retry} />
          ) : !sessionsLoading && sessionsList.length === 0 ? (
            <EmptyState
              variant="readonly"
              title={isBreakglass ? '应急令牌模式不维护登录会话' : '暂无活跃会话'}
              hint={isBreakglass ? '请使用数据库账号登录后管理个人会话。' : undefined}
            />
          ) : (
            <DataTable<SessionItem>
              rowKey={(s) => s.id}
              tableLayout="fixed"
              scroll={{ x: 960 }}
              columns={sessionColumns}
              data={sessionsList}
              isInitialLoading={sessionsLoading}
              skeletonRows={5}
              pagination={false}
            />
          )}
        </ListCard>
      ) : (
        <ListCard>
          <ResourceToolbar
            title="个人访问令牌 (PAT)"
            search={tokenKw}
            onSearchChange={setTokenKw}
            searchPlaceholder="搜索令牌名称 / 前缀…"
            onRefresh={() => setLocalRefresh((n) => n + 1)}
            refreshing={tokensQuery.loading}
            extraRight={
              <CdsButton
                variant="primary"
                size="sm"
                icon={<Plus size={14} aria-hidden="true" />}
                disabled={isBreakglass}
                onClick={() => {
                  setTokenName('')
                  setTokenExpireDays(30)
                  setTokenFormError(null)
                  setCreateTokenOpen(true)
                }}
              >
                创建令牌
              </CdsButton>
            }
          />
          {tokensQuery.error && !tokensQuery.data ? (
            <ErrorState message={tokensQuery.error} retry={tokensQuery.retry} />
          ) : !tokensLoading && tokensList.length === 0 ? (
            <EmptyState
              variant="readonly"
              title={isBreakglass ? '应急令牌模式不支持签发个人访问令牌' : '暂无个人访问令牌'}
              hint="PAT 可用于 CI/CD 或脚本携带 Authorization: Bearer 调用受权限保护的 API。"
            />
          ) : (
            <DataTable<ApiTokenItem>
              rowKey={(t) => t.id}
              tableLayout="fixed"
              scroll={{ x: 820 }}
              columns={tokenColumns}
              data={tokensList}
              isInitialLoading={tokensLoading}
              skeletonRows={5}
              pagination={false}
            />
          )}
        </ListCard>
      )}

      <ConfirmationDialog
        open={createTokenOpen}
        onClose={() => !tokenCreating && setCreateTokenOpen(false)}
        onConfirm={handleCreateToken}
        title="创建个人访问令牌 (PAT)"
        confirmLabel="签发令牌"
        confirmLoading={tokenCreating}
        size="sm"
      >
        <div ref={tokenFormRef} className="flex flex-col gap-3">
          {tokenFormError && !tokenFormError.field && <Alert tone="error" showIcon title={tokenFormError.message} />}
          <IamField label="令牌用途名称" error={tokenFormError?.field === 'name' ? tokenFormError.message : null}>
            {(p) => <Input {...p} value={tokenName} onValueChange={setTokenName} placeholder="如 gitlab-ci-deploy" />}
          </IamField>
          <IamField label="有效期">
            {(p) => (
              <Select<number>
                id={p.id}
                value={tokenExpireDays}
                onValueChange={(v) => {
                  if (v !== null) setTokenExpireDays(v)
                }}
                options={EXPIRY_OPTIONS}
              />
            )}
          </IamField>
        </div>
      </ConfirmationDialog>

      <ConfirmationDialog
        open={Boolean(revealedToken)}
        // 明文只显示这一次：遮罩点击与 Esc 都走 onClose，这里置空，只有页脚「我已妥善保存」能关（不改共用 ConfirmationDialog）
        onClose={() => {}}
        title={`访问令牌已签发 · ${revealedToken?.name ?? ''}`}
        size="md"
        footer={<CdsButton variant="primary" size="md" onClick={() => setRevealedToken(null)}>我已妥善保存</CdsButton>}
      >
        <div className="flex flex-col gap-3">
          <Alert
            tone="warning"
            showIcon
            title="请立即复制并保存该令牌"
            description="出于安全策略，后端仅保存令牌哈希摘要，关闭此窗口后将无法再次查看完整明文。"
          />
          {revealedToken && (
            <div className="flex items-center justify-between gap-2.5 rounded-cds bg-[var(--cds-surface-3)] px-3.5 py-2.5">
              <Mono className="min-w-0 flex-1 break-all text-footnote">{revealedToken.token}</Mono>
              <CopyButton text={revealedToken.token} size="sm" label="复制令牌" />
            </div>
          )}
        </div>
      </ConfirmationDialog>
    </div>
  )
}
