// 用户角色授权抽屉：支持平台级、集群级与命名空间级（均支持覆盖全命名空间开关）多条授权绑定编辑与实时能力预览。
import { useCallback, useMemo, useRef, useState } from 'react'
import { Plus, Trash2 } from 'lucide-react'
import { useApi } from '../../hooks/useApi'
import { useOptionalAuth } from '../../context/AuthContext'
import {
  SCOPE_META,
  getUserBindings,
  listIamClusterNamespaces,
  listIamClusters,
  listPermissions,
  putUserBindings,
} from '../../api/iam'
import type { RoleItem, ScopeLevel, UserBinding, UserItem } from '../../api/iam'
import {
  bindingsToDraftRows,
  buildPermissionAllowedScopesMap,
  filterAssignableRoles,
  getEffectiveRowPermissions,
  isSuperAdminRole,
  roleHasHostExecPerm,
  serializeDraftBindings,
  summarizeDraftBindings,
} from '../../lib/iamBindingModel'
import type { DraftBindingRow } from '../../lib/iamBindingModel'
import { CdsButton, CdsMetaGrid, EmptyState, ErrorState, Mono, SegmentedControl } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Combobox } from '../../components/ui/combobox'
import { FieldError } from '../../components/ui/field'
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { Switch } from '../../components/ui/switch'
import { useMessage } from '../../components/ui/use-message'
import { SkeletonBlock } from '../../components/cds/StatusIndicators'
import { HostScopeEditor } from './HostScopeEditor'
import { NamespaceInput } from './NamespaceInput'
import { scopeTone } from './iamTone'

export interface UserBindingsDrawerProps {
  user: UserItem | null
  open: boolean
  roles: RoleItem[]
  readOnly?: boolean
  actorIsSuperAdmin?: boolean
  onClose: () => void
  onSaved: () => void
}

const FIELD_LABEL = 'mb-1 text-caption font-medium text-[var(--cds-text-tertiary)]'
const caseInsensitiveLabel = (q: string, o: { label: string }) => o.label.toLowerCase().includes(q.trim().toLowerCase())

export function UserBindingsDrawer({
  user,
  open,
  roles,
  readOnly = false,
  actorIsSuperAdmin,
  onClose,
  onSaved,
}: UserBindingsDrawerProps) {
  const message = useMessage()
  const auth = useOptionalAuth()
  const isActorSuperAdmin = actorIsSuperAdmin ?? Boolean(auth?.isSuperAdmin)
  const rowSeqRef = useRef(0)
  const nextLocalKey = useCallback(() => `b_${++rowSeqRef.current}`, [])

  const [openTick, setOpenTick] = useState(0)
  const [prevOpen, setPrevOpen] = useState(open)
  const [prevUserId, setPrevUserId] = useState<string | undefined>(user?.id)
  if (prevOpen !== open || prevUserId !== user?.id) {
    setPrevOpen(open)
    setPrevUserId(user?.id)
    if (open && user?.id) setOpenTick((t) => t + 1)
  }

  const bindingsQuery = useApi(() => getUserBindings(user?.id ?? ''), [user?.id, openTick], {
    enabled: open && Boolean(user?.id),
    resetKey: `user-bindings/${user?.id ?? ''}/${openTick}`,
  })
  const clustersQuery = useApi(() => listIamClusters(), [open], { enabled: open, resetKey: 'iam-clusters' })
  const permissionsQuery = useApi(() => listPermissions(), [open], {
    enabled: open,
    resetKey: 'iam-permissions-lookup',
  })

  const [draft, setDraft] = useState<DraftBindingRow[]>([])
  const [loadedSource, setLoadedSource] = useState<UserBinding[] | null>(null)
  const [saving, setSaving] = useState(false)
  // validation：清单级校验（serializeDraftBindings 的 error，如「第 2 条绑定需指定目标命名空间」），放在清单下面；server：接口失败原因，放抽屉顶部
  const [saveError, setSaveError] = useState<{ kind: 'validation' | 'server'; message: string } | null>(null)
  const [nsCache, setNsCache] = useState<Record<string, string[]>>({})
  const [nsLoading, setNsLoading] = useState<Record<string, boolean>>({})
  const requestedClustersRef = useRef<Set<string>>(new Set())

  const ensureClusterNamespaces = useCallback(async (cluster: string) => {
    const trimmed = cluster.trim()
    if (!trimmed || requestedClustersRef.current.has(trimmed)) return
    requestedClustersRef.current.add(trimmed)
    setNsLoading((prev) => ({ ...prev, [trimmed]: true }))
    try {
      const names = await listIamClusterNamespaces(trimmed)
      setNsCache((prev) => ({ ...prev, [trimmed]: names }))
    } catch {
      requestedClustersRef.current.delete(trimmed)
    } finally {
      setNsLoading((prev) => ({ ...prev, [trimmed]: false }))
    }
  }, [])

  if (!open && loadedSource !== null) {
    setLoadedSource(null)
    setDraft([])
    setSaveError(null)
  } else if (open && bindingsQuery.data && bindingsQuery.data !== loadedSource) {
    setLoadedSource(bindingsQuery.data)
    setSaveError(null)
    setDraft(bindingsToDraftRows(bindingsQuery.data, `init_${user?.id ?? ''}_${openTick}`))
  }

  const safeRoles = useMemo(() => roles ?? [], [roles])
  const safeClusters = useMemo(() => clustersQuery.data ?? [], [clustersQuery.data])
  const roleById = useMemo(() => new Map(safeRoles.map((r) => [r.id, r])), [safeRoles])
  const permScopeMap = useMemo(() => buildPermissionAllowedScopesMap(permissionsQuery.data), [permissionsQuery.data])

  const assignableRoles = useMemo(
    () => filterAssignableRoles(safeRoles, isActorSuperAdmin),
    [safeRoles, isActorSuperAdmin],
  )

  const assignableRolesByScope = useMemo(() => {
    const map: Record<ScopeLevel, RoleItem[]> = { platform: [], cluster: [], namespace: [] }
    for (const r of assignableRoles) map[r.scope_level]?.push(r)
    return map
  }, [assignableRoles])

  const addRow = () => {
    const defaultScope: ScopeLevel = assignableRolesByScope.namespace.length > 0 ? 'namespace' : 'cluster'
    const defaultRole = assignableRolesByScope[defaultScope][0]?.id ?? assignableRoles[0]?.id ?? ''
    const defaultCluster = safeClusters[0] ?? ''
    if (defaultScope === 'namespace' && defaultCluster) void ensureClusterNamespaces(defaultCluster)
    setSaveError(null)
    setDraft((prev) => [
      ...prev,
      {
        localKey: nextLocalKey(),
        scope_type: defaultScope,
        role_id: defaultRole,
        cluster: defaultCluster,
        namespace: '',
        all_namespaces: defaultScope === 'cluster',
      },
    ])
  }

  const updateRow = (localKey: string, patch: Partial<DraftBindingRow>) => {
    setSaveError(null)
    setDraft((prev) =>
      prev.map((row) => {
        if (row.localKey !== localKey) return row
        const next = { ...row, ...patch }
        if (patch.scope_type && patch.scope_type !== row.scope_type) {
          const candidates = assignableRolesByScope[patch.scope_type]
          if (!candidates.some((r) => r.id === next.role_id)) next.role_id = candidates[0]?.id ?? ''
          if (patch.scope_type === 'platform') {
            next.cluster = ''
            next.namespace = ''
            next.all_namespaces = false
          } else {
            next.cluster = next.cluster || safeClusters[0] || ''
            next.all_namespaces = patch.scope_type === 'cluster'
            if (patch.scope_type === 'cluster') next.namespace = ''
          }
        }
        if (next.scope_type === 'namespace' && next.cluster && !next.all_namespaces) {
          void ensureClusterNamespaces(next.cluster)
        }
        return next
      }),
    )
  }

  const previewSummary = useMemo(
    () => summarizeDraftBindings(draft, roleById, permScopeMap),
    [draft, roleById, permScopeMap],
  )

  const handleSave = async () => {
    if (!user?.id || readOnly) return
    const serialized = serializeDraftBindings(draft, {
      roleById,
      actorIsSuperAdmin: isActorSuperAdmin,
    })
    if (!serialized.ok) return setSaveError({ kind: 'validation', message: serialized.error })

    setSaving(true)
    setSaveError(null)
    try {
      await putUserBindings(user.id, serialized.bindings)
      message.success(`已更新 ${user.display_name || user.username} 的角色授权`)
      onSaved()
      onClose()
    } catch (err) {
      setSaveError({ kind: 'server', message: (err as Error)?.message || '保存用户授权失败' })
    } finally {
      setSaving(false)
    }
  }

  const isLoading = bindingsQuery.loading && !bindingsQuery.data

  return (
    <Sheet open={open} onOpenChange={(next) => { if (!next && !saving) onClose() }}>
      <SheetContent width={720}>
        <SheetHeader
          extra={
            readOnly ? (
              <CdsButton variant="secondary" size="sm" onClick={onClose}>关闭</CdsButton>
            ) : (
              <div className="flex items-center gap-2">
                <CdsButton variant="secondary" size="sm" disabled={saving} onClick={onClose}>取消</CdsButton>
                <CdsButton
                  variant="primary"
                  size="sm"
                  loading={saving}
                  disabled={isLoading || Boolean(bindingsQuery.error && !bindingsQuery.data)}
                  onClick={handleSave}
                >
                  保存授权
                </CdsButton>
              </div>
            )
          }
        >
          <SheetTitle className="flex flex-wrap items-center gap-2">
            <span>{readOnly ? '查看用户授权' : '配置用户角色绑定'}</span>
            {user && <Tag><Mono>{user.username}</Mono></Tag>}
          </SheetTitle>
        </SheetHeader>
        <SheetBody>
          {isLoading ? (
            <SkeletonBlock rows={6} label="加载用户绑定关系…" />
          ) : bindingsQuery.error && !bindingsQuery.data ? (
            <ErrorState message={bindingsQuery.error} retry={bindingsQuery.retry} />
          ) : (
            <div className="flex flex-col gap-3.5">
              {user?.is_super_admin && (
                <Alert
                  tone="info"
                  showIcon
                  title="内置超级管理员拥有全平台与全集群完整权限"
                  description="即使未附加局部角色绑定，超级管理员也具备全部平台管理及多集群读写权限。"
                />
              )}
              {saveError?.kind === 'server' && <Alert tone="error" showIcon title={saveError.message} />}

              <CdsMetaGrid
                size="sm"
                columns={3}
                items={[
                  { key: 'bindings', label: '授权条目', value: `${previewSummary.total} 条`, mono: true },
                  {
                    key: 'clusters',
                    label: '覆盖范围',
                    value:
                      previewSummary.allNamespacesClusters > 0
                        ? `${previewSummary.clusters} 集群 · ${previewSummary.allNamespacesClusters} 全空间 · ${previewSummary.namespaces} 指定空间`
                        : `${previewSummary.clusters} 集群 · ${previewSummary.namespaces} 指定空间`,
                    mono: true,
                  },
                  { key: 'perms', label: '去重权限数', value: `${previewSummary.perms} 项`, mono: true },
                ]}
              />

              <div className="flex items-center justify-between gap-2">
                <span className="text-body font-semibold text-[var(--cds-text-primary)]">角色绑定清单</span>
                {!readOnly && (
                  <CdsButton variant="tinted" size="sm" icon={<Plus size={14} aria-hidden="true" />} onClick={addRow}>
                    添加授权绑定
                  </CdsButton>
                )}
              </div>

              {draft.length === 0 ? (
                <EmptyState
                  variant="readonly"
                  title="当前无角色绑定"
                  hint={readOnly ? '该用户尚未分配任何平台或集群作用域角色。' : '点击右上角「添加授权绑定」分配角色；若直接保存空清单，该用户将没有任何业务权限。'}
                />
              ) : (
                <div className="flex flex-col gap-2.5">
                  {draft.map((row, index) => {
                    const roleOptions = assignableRolesByScope[row.scope_type].map((r) => ({
                      value: r.id,
                      label: `${r.name} (${r.code})`,
                      disabled: false,
                    }))
                    const selectedRole = roleById.get(row.role_id)
                    if (
                      !isActorSuperAdmin &&
                      selectedRole &&
                      isSuperAdminRole(selectedRole) &&
                      selectedRole.scope_level === row.scope_type &&
                      !roleOptions.some((opt) => opt.value === selectedRole.id)
                    ) {
                      roleOptions.push({
                        value: selectedRole.id,
                        label: `${selectedRole.name} (${selectedRole.code})`,
                        disabled: true,
                      })
                    }
                    const effectivePermCount = getEffectiveRowPermissions(row, selectedRole, permScopeMap).length
                    const clusterList = Array.from(new Set([...safeClusters, ...(row.cluster && !safeClusters.includes(row.cluster) ? [row.cluster] : [])]))
                    const scopeMeta = SCOPE_META[row.scope_type]
                    const rowNo = index + 1

                    return (
                      <div key={row.localKey} className="rounded-cds bg-[var(--cds-surface-3)] px-3.5 py-3">
                        <div className="mb-2.5 flex items-center justify-between gap-2">
                          <div className="flex items-center gap-2">
                            <span className="text-footnote font-semibold tabular-nums text-[var(--cds-text-secondary)]">#{rowNo}</span>
                            <Tag size="sm" tone={scopeTone(row.scope_type)}>{scopeMeta.label}</Tag>
                            {selectedRole && (
                              <span className="text-caption tabular-nums text-[var(--cds-text-tertiary)]">
                                含 {effectivePermCount} 项权限
                                {row.scope_type === 'cluster' && !row.all_namespaces ? '（仅集群级）' : ''}
                              </span>
                            )}
                          </div>
                          {!readOnly && (
                            <CdsButton
                              size="xs"
                              variant="ghost"
                              icon={<Trash2 size={14} aria-hidden="true" />}
                              aria-label={`移除第 ${rowNo} 条授权绑定`}
                              onClick={() => {
                                setSaveError(null)
                                setDraft((prev) => prev.filter((r) => r.localKey !== row.localKey))
                              }}
                            />
                          )}
                        </div>

                        <div className="grid grid-cols-[repeat(auto-fit,minmax(190px,1fr))] items-start gap-2.5">
                          <div>
                            <div className={FIELD_LABEL}>作用域类型</div>
                            <SegmentedControl<ScopeLevel>
                              aria-label={`作用域类型 ${rowNo}`}
                              block
                              size="sm"
                              disabled={readOnly}
                              value={row.scope_type}
                              onChange={(next) => updateRow(row.localKey, { scope_type: next })}
                              options={[
                                { value: 'platform', label: '平台' },
                                { value: 'cluster', label: '集群' },
                                { value: 'namespace', label: '命名空间' },
                              ]}
                            />
                          </div>

                          <div>
                            <div className={FIELD_LABEL}>绑定角色</div>
                            <Combobox
                              aria-label={`绑定角色 ${rowNo}`}
                              disabled={readOnly || undefined}
                              value={row.role_id || null}
                              placeholder="选择角色"
                              options={roleOptions}
                              filterOption={caseInsensitiveLabel}
                              onValueChange={(val) => {
                                if (typeof val === 'string') updateRow(row.localKey, { role_id: val })
                              }}
                            />
                          </div>

                          {row.scope_type !== 'platform' && (
                            <div>
                              <div className={FIELD_LABEL}>目标集群</div>
                              <Combobox
                                aria-label={`目标集群 ${rowNo}`}
                                disabled={readOnly || undefined}
                                loading={clustersQuery.loading && safeClusters.length === 0}
                                value={row.cluster || null}
                                placeholder="选择集群"
                                options={clusterList.map((c) => ({ value: c, label: c }))}
                                filterOption={caseInsensitiveLabel}
                                onValueChange={(val) => {
                                  if (typeof val === 'string') updateRow(row.localKey, { cluster: val, namespace: '' })
                                }}
                              />
                            </div>
                          )}

                          {row.scope_type !== 'platform' && (
                            <div>
                              <div className={FIELD_LABEL}>覆盖全部命名空间</div>
                              <div className="flex h-[var(--cds-h-control)] items-center gap-2">
                                <Switch
                                  size="sm"
                                  aria-label={`覆盖全部命名空间 ${rowNo}`}
                                  disabled={readOnly || undefined}
                                  checked={row.all_namespaces}
                                  onCheckedChange={(checked) =>
                                    updateRow(row.localKey, {
                                      all_namespaces: checked,
                                      ...(checked ? { namespace: '' } : {}),
                                    })
                                  }
                                />
                                <span className="text-footnote text-[var(--cds-text-secondary)]">
                                  {row.all_namespaces
                                    ? '覆盖全部命名空间'
                                    : row.scope_type === 'cluster'
                                      ? '仅集群级资源权限'
                                      : '指定单个命名空间'}
                                </span>
                              </div>
                            </div>
                          )}

                          {row.scope_type === 'namespace' && (
                            <div>
                              <div className={FIELD_LABEL}>目标命名空间</div>
                              <NamespaceInput
                                ariaLabel={`目标命名空间 ${rowNo}`}
                                disabled={readOnly || row.all_namespaces}
                                value={row.all_namespaces ? '' : row.namespace}
                                options={row.cluster ? nsCache[row.cluster] ?? [] : []}
                                placeholder={
                                  row.all_namespaces
                                    ? '已覆盖全部命名空间'
                                    : row.cluster && nsLoading[row.cluster]
                                      ? '加载命名空间中…'
                                      : '选择或输入命名空间'
                                }
                                onFocus={() => row.cluster && !row.all_namespaces && void ensureClusterNamespaces(row.cluster)}
                                onChange={(val) => updateRow(row.localKey, { namespace: val })}
                              />
                            </div>
                          )}
                        </div>
                        {roleHasHostExecPerm(selectedRole) && (
                          <HostScopeEditor
                            rowNo={rowNo}
                            value={row.host_scope}
                            defaultCluster={row.cluster || safeClusters[0]}
                            readOnly={readOnly}
                            onChange={(nextScope) => updateRow(row.localKey, { host_scope: nextScope })}
                          />
                        )}
                      </div>
                    )
                  })}
                </div>
              )}
              {saveError?.kind === 'validation' && <FieldError>{saveError.message}</FieldError>}
            </div>
          )}
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}
