// IAM 角色与权限视图：支持内置/自定义角色列表、作用域分布筛选、角色新建/编辑/克隆抽屉及全站权限字典浏览。
import { useMemo, useRef, useState } from 'react'
import { Copy, Eye, Pencil, ShieldCheck, Trash2 } from 'lucide-react'
import { useApi } from '../../hooks/useApi'
import { useDebouncedValue } from '../../hooks/useDebouncedValue'
import { SCOPE_META, createRole, deleteRole, listPermissions, listRoles, updateRole } from '../../api/iam'
import type { RoleItem, ScopeLevel } from '../../api/iam'
import { isPermissionAllowedForRoleScope } from '../../lib/iamBindingModel'
import { useOptionalAuth } from '../../context/AuthContext'
import {
  Card,
  CdsButton,
  EmptyState,
  ErrorState,
  Mono,
  PageHeader,
  SegmentedControl,
  WriteOnly,
  useCdsConfirm,
} from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { FieldError } from '../../components/ui/field'
import { Input } from '../../components/ui/input'
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { useMessage } from '../../components/ui/use-message'
import { ACTION_WIDTH, AGE_WIDTH, AgeCell, ListCard, ResourceToolbar, RowActions } from '../../components/list'
import type { RowAction, StatusPillItem } from '../../components/list'
import { IamField } from './IamField'
import type { FormErr } from './IamField'
import { useFocusFirstInvalid } from './useFocusFirstInvalid'
import { scopeTone } from './iamTone'
import { PermissionMatrix } from './PermissionMatrix'

type RolesTab = 'roles' | 'permissions'
type DrawerMode = 'view' | 'create' | 'edit'

const ROLE_CODE_RE = /^[a-z][a-z0-9_-]{1,63}$/
const MONO_STYLE = { fontFamily: 'var(--font-anthropic-mono)' } as const

export function RolesView() {
  const message = useMessage()
  const confirm = useCdsConfirm()
  const auth = useOptionalAuth()

  const [activeTab, setActiveTab] = useState<RolesTab>('roles')
  const [keyword, setKeyword] = useState('')
  const [scopeFilter, setScopeFilter] = useState<'all' | ScopeLevel>('all')
  const [localRefresh, setLocalRefresh] = useState(0)

  const debouncedKeyword = useDebouncedValue(keyword)
  const rolesQuery = useApi(() => listRoles(), [localRefresh], { resetKey: 'iam-roles' })
  const permsQuery = useApi(() => listPermissions(), [localRefresh], { resetKey: 'iam-permissions' })

  const rolesList = useMemo(() => rolesQuery.data ?? [], [rolesQuery.data])
  const permsList = useMemo(() => permsQuery.data ?? [], [permsQuery.data])

  const [drawerOpen, setDrawerOpen] = useState(false)
  const [drawerMode, setDrawerMode] = useState<DrawerMode>('view')
  const [editingRole, setEditingRole] = useState<RoleItem | null>(null)
  const [fCode, setFCode] = useState('')
  const [fName, setFName] = useState('')
  const [fScope, setFScope] = useState<ScopeLevel>('namespace')
  const [fDesc, setFDesc] = useState('')
  const [fPerms, setFPerms] = useState<string[]>([])
  const [saving, setSaving] = useState(false)
  const [formError, setFormError] = useState<FormErr | null>(null)
  const [errTick, setErrTick] = useState(0)
  const formRef = useRef<HTMLDivElement>(null)
  useFocusFirstInvalid(formRef, errTick)

  const scopePills = useMemo<StatusPillItem[]>(() => {
    let platform = 0
    let cluster = 0
    let namespace = 0
    for (const r of rolesList) {
      if (r.scope_level === 'platform') platform++
      else if (r.scope_level === 'cluster') cluster++
      else if (r.scope_level === 'namespace') namespace++
    }
    return [
      { key: 'all', label: '全部', count: rolesList.length },
      { key: 'platform', label: '平台级', count: platform, tone: 'info' },
      { key: 'cluster', label: '集群级', count: cluster, tone: 'ok' },
      { key: 'namespace', label: '命名空间级', count: namespace, tone: 'muted' },
    ]
  }, [rolesList])

  const filteredRoles = useMemo(() => {
    const q = debouncedKeyword.trim().toLowerCase()
    return rolesList.filter((r) => {
      if (scopeFilter !== 'all' && r.scope_level !== scopeFilter) return false
      if (!q) return true
      return r.name.toLowerCase().includes(q) || r.code.toLowerCase().includes(q) || (r.description ?? '').toLowerCase().includes(q)
    })
  }, [debouncedKeyword, rolesList, scopeFilter])

  const openRoleForm = (mode: DrawerMode, role: RoleItem | null, clone = false) => {
    setDrawerMode(mode)
    setEditingRole(clone ? null : role)
    setFCode(role ? (clone ? `${role.code}_custom` : role.code) : '')
    setFName(role ? (clone ? `${role.name}（副本）` : role.name) : '')
    setFScope(role ? role.scope_level : 'namespace')
    setFDesc(role?.description ?? '')
    setFPerms(role ? [...(role.permissions ?? [])] : [])
    setFormError(null)
    setDrawerOpen(true)
  }

  const fail = (field: string, msg: string) => {
    setFormError({ field, message: msg })
    setErrTick((t) => t + 1)
  }

  const handleSaveRole = async () => {
    if (drawerMode === 'view') return
    const code = fCode.trim()
    const name = fName.trim()
    if (drawerMode === 'create' && !ROLE_CODE_RE.test(code)) {
      fail('code', '角色编码需以小写字母开头，由 2-64 位小写字母、数字、连字符或下划线组成')
      return
    }
    if (!name) {
      fail('name', '角色名称不能为空')
      return
    }
    if (fPerms.length === 0) {
      fail('perms', '请至少勾选一项权限')
      return
    }
    // 按目标作用域过滤权限集合，避免切换作用域时残留跨级权限
    const allowedCodeSet = new Set(
      permsList
        .filter((p) => isPermissionAllowedForRoleScope(p, fScope))
        .map((p) => p.code),
    )
    const normalizedPerms = allowedCodeSet.size > 0 ? fPerms.filter((c) => allowedCodeSet.has(c)) : fPerms
    if (normalizedPerms.length === 0) {
      fail('perms', '当前作用域下未勾选有效权限')
      return
    }

    setSaving(true)
    setFormError(null)
    try {
      if (drawerMode === 'create') {
        await createRole({ code, name, scope_level: fScope, description: fDesc.trim(), permissions: normalizedPerms })
        message.success(`已创建角色 ${name}`)
      } else if (editingRole) {
        await updateRole(editingRole.id, { name, scope_level: fScope, description: fDesc.trim(), permissions: normalizedPerms })
        message.success(`已更新角色 ${name}`)
      }
      setDrawerOpen(false)
      setLocalRefresh((n) => n + 1)
      void auth?.refreshMe()
    } catch (err) {
      setFormError({ field: null, message: (err as Error)?.message || '保存角色失败' })
    } finally {
      setSaving(false)
    }
  }

  const handleDeleteRole = (role: RoleItem) => {
    confirm({
      title: '删除自定义角色',
      variant: 'danger',
      confirmLabel: '确认删除',
      description: (
        <span>
          确定删除角色 <Mono>{role.name}</Mono>（<Mono>{role.code}</Mono>）吗？若仍有用户绑定此角色，需先解除绑定或由后端校验拦截。
        </span>
      ),
      onConfirm: async () => {
        try {
          await deleteRole(role.id)
          message.success(`已删除角色 ${role.name}`)
          setLocalRefresh((n) => n + 1)
          void auth?.refreshMe()
        } catch (err) {
          message.error((err as Error)?.message || '删除角色失败')
        }
      },
    })
  }

  const columns: DataColumn<RoleItem>[] = [
    {
      key: 'name',
      title: '角色',
      minWidth: 220,
      render: (_, r) => (
        <div className="flex flex-col gap-0.5">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="font-semibold text-[var(--cds-text-primary)]">{r.name}</span>
            {r.is_builtin && <Tag size="sm" tone="info">内置</Tag>}
          </div>
          <Mono className="text-caption text-[var(--cds-text-tertiary)]">{r.code}</Mono>
        </div>
      ),
    },
    {
      key: 'scope_level',
      title: '作用域',
      dataIndex: 'scope_level',
      width: 116,
      render: (scope) => {
        const meta = SCOPE_META[scope as ScopeLevel] ?? { label: scope as string }
        return <Tag tone={scopeTone(scope as string)}>{meta.label}</Tag>
      },
    },
    {
      key: 'permCount',
      title: '权限数',
      width: 90,
      align: 'right',
      render: (_, r) => <Mono>{(r.permissions ?? []).length}</Mono>,
    },
    {
      key: 'userCount',
      title: '绑定用户',
      width: 96,
      align: 'right',
      render: (_, r) => <Mono>{r.user_count ?? '—'}</Mono>,
    },
    {
      key: 'description',
      title: '描述',
      dataIndex: 'description',
      render: (v) => (
        <span className={`block truncate text-footnote ${v ? 'text-[var(--cds-text-secondary)]' : 'text-[var(--cds-text-muted)]'}`} title={(v as string | undefined) || undefined}>
          {(v as string | undefined) || '—'}
        </span>
      ),
    },
    {
      key: 'age',
      title: '运行时长',
      width: AGE_WIDTH,
      align: 'right',
      render: (_, r) => <AgeCell ts={r.updated_at || r.created_at} />,
    },
    {
      key: 'actions',
      title: '操作',
      width: ACTION_WIDTH,
      align: 'center',
      render: (_, r) => {
        const actions: RowAction[] = [
          { key: 'detail', label: '查看权限', icon: <Eye size={14} aria-hidden="true" />, onClick: () => openRoleForm('view', r) },
          ...(!r.is_builtin
            ? [{ key: 'edit', label: '编辑角色', icon: <Pencil size={14} aria-hidden="true" />, perm: 'iam.write', scopeLevel: 'platform' as const, onClick: () => openRoleForm('edit', r) } satisfies RowAction]
            : []),
          { key: 'clone', label: '克隆为新角色', icon: <Copy size={14} aria-hidden="true" />, perm: 'iam.write', scopeLevel: 'platform', onClick: () => openRoleForm('create', r, true) },
          ...(!r.is_builtin
            ? [
                'divider' as const,
                {
                  key: 'delete',
                  label: '删除角色',
                  icon: <Trash2 size={14} aria-hidden="true" />,
                  danger: true,
                  perm: 'iam.write',
                  scopeLevel: 'platform',
                  onClick: () => handleDeleteRole(r),
                } satisfies RowAction,
              ]
            : []),
        ]
        return <RowActions items={actions} />
      },
    },
  ]

  const isInitialLoading = rolesQuery.loading && !rolesQuery.data
  const drawerTitle =
    drawerMode === 'create'
      ? '新建自定义角色'
      : drawerMode === 'edit'
        ? `编辑角色 · ${editingRole?.name ?? ''}`
        : `角色权限详情 · ${editingRole?.name ?? ''}`
  const viewMode = drawerMode === 'view'

  return (
    <div className="cds-page-enter">
      <PageHeader
        title="角色与权限"
        badge={
          <Tag icon={<ShieldCheck size={12} aria-hidden="true" />}>
            <span className="tabular-nums">{rolesList.length} 角色 · {permsList.length} 权限</span>
          </Tag>
        }
        center={
          <SegmentedControl<RolesTab>
            size="sm"
            value={activeTab}
            onChange={setActiveTab}
            options={[
              { value: 'roles', label: '角色管理', badge: rolesList.length },
              { value: 'permissions', label: '权限字典', badge: permsList.length },
            ]}
          />
        }
      />

      {activeTab === 'roles' ? (
        <ListCard>
          <ResourceToolbar
            search={keyword}
            onSearchChange={setKeyword}
            searchPlaceholder="搜索角色名称 / 编码 / 描述…"
            statusPills={scopePills}
            statusValue={scopeFilter}
            onStatusChange={(v) => setScopeFilter(v as 'all' | ScopeLevel)}
            onRefresh={() => setLocalRefresh((n) => n + 1)}
            refreshing={rolesQuery.loading}
            createLabel="新建角色"
            createPerm="iam.write"
            createScopeLevel="platform"
            onCreate={() => openRoleForm('create', null)}
          />

          {rolesQuery.error && !rolesQuery.data ? (
            <ErrorState message={rolesQuery.error} retry={rolesQuery.retry} />
          ) : !isInitialLoading && filteredRoles.length === 0 ? (
            <EmptyState
              variant={debouncedKeyword || scopeFilter !== 'all' ? 'search' : 'readonly'}
              title={debouncedKeyword || scopeFilter !== 'all' ? '没有匹配的角色' : '暂无角色数据'}
              hint="可点击右上角「新建角色」创建自定义角色。"
            />
          ) : (
            <DataTable<RoleItem>
              rowKey={(r) => r.id || r.code}
              tableLayout="fixed"
              scroll={{ x: 860 }}
              columns={columns}
              data={filteredRoles}
              isInitialLoading={isInitialLoading}
              skeletonRows={8}
              pagination={false}
            />
          )}
        </ListCard>
      ) : (
        <Card>
          {permsQuery.error && !permsQuery.data ? (
            <ErrorState message={permsQuery.error} retry={permsQuery.retry} />
          ) : (
            <PermissionMatrix
              permissions={permsList}
              selectedCodes={[]}
              scopeLevel="all"
              readOnly
              catalogMode
              loading={permsQuery.loading && permsList.length === 0}
            />
          )}
        </Card>
      )}

      <Sheet open={drawerOpen} onOpenChange={(next) => { if (!next && !saving) setDrawerOpen(false) }}>
        <SheetContent width={760}>
          <SheetHeader
            extra={
              viewMode ? (
                <div className="flex items-center gap-2">
                  <CdsButton variant="secondary" size="sm" onClick={() => setDrawerOpen(false)}>
                    关闭
                  </CdsButton>
                  {editingRole && (
                    <WriteOnly perm="iam.write" scopeLevel="platform">
                      <CdsButton variant="tinted" size="sm" icon={<Copy size={14} aria-hidden="true" />} onClick={() => openRoleForm('create', editingRole, true)}>
                        克隆为新角色
                      </CdsButton>
                    </WriteOnly>
                  )}
                </div>
              ) : (
                <div className="flex items-center gap-2">
                  <CdsButton variant="secondary" size="sm" disabled={saving} onClick={() => setDrawerOpen(false)}>
                    取消
                  </CdsButton>
                  <CdsButton variant="primary" size="sm" loading={saving} onClick={handleSaveRole}>
                    保存角色
                  </CdsButton>
                </div>
              )
            }
          >
            <SheetTitle>{drawerTitle}</SheetTitle>
          </SheetHeader>
          <SheetBody>
            <div ref={formRef} className="flex flex-col gap-4">
              {viewMode && editingRole?.is_builtin && (
                <Alert
                  tone="info"
                  showIcon
                  title="系统内置角色为只读契约模板"
                  description="内置角色的编码、作用域与权限集合受系统保护不可修改；如需调整权限边界，可点击右上角「克隆为新角色」。"
                />
              )}

              {formError && !formError.field && <Alert tone="error" showIcon title={formError.message} />}

              <div className="grid grid-cols-[repeat(auto-fit,minmax(210px,1fr))] items-start gap-3 rounded-cds bg-[var(--cds-surface-3)] p-3.5">
                <IamField label="角色编码" error={formError?.field === 'code' ? formError.message : null}>
                  {(p) => (
                    <Input
                      {...p}
                      value={fCode}
                      onValueChange={setFCode}
                      disabled={drawerMode !== 'create'}
                      placeholder="如 sre_namespace_ops"
                      style={MONO_STYLE}
                    />
                  )}
                </IamField>
                <IamField label="角色名称" error={formError?.field === 'name' ? formError.message : null}>
                  {(p) => <Input {...p} value={fName} onValueChange={setFName} disabled={viewMode} placeholder="如 业务空间运维" />}
                </IamField>
                <div className="flex flex-col gap-1.5">
                  <div className="text-footnote font-medium text-[var(--cds-text-secondary)]">授权作用域</div>
                  <SegmentedControl<ScopeLevel>
                    block
                    size="sm"
                    value={fScope}
                    disabled={drawerMode !== 'create'}
                    onChange={setFScope}
                    options={[
                      { value: 'platform', label: '平台级' },
                      { value: 'cluster', label: '集群级' },
                      { value: 'namespace', label: '命名空间级' },
                    ]}
                  />
                </div>
                <IamField label="角色说明" className="col-span-full">
                  {(p) => <Input {...p} value={fDesc} onValueChange={setFDesc} disabled={viewMode} placeholder="简述该角色的职责范围与适用人群" />}
                </IamField>
              </div>

              <div className="flex flex-col gap-2">
                <PermissionMatrix
                  permissions={permsList}
                  selectedCodes={fPerms}
                  onChange={setFPerms}
                  scopeLevel={fScope}
                  readOnly={viewMode}
                  loading={permsQuery.loading && permsList.length === 0}
                />
                {formError?.field === 'perms' && <FieldError>{formError.message}</FieldError>}
              </div>
            </div>
          </SheetBody>
        </SheetContent>
      </Sheet>
    </div>
  )
}
