// 插件中心（P3-7）：按上下文 / 专家 / 记忆 / 会话 / 外部扩展分组治理知微插件。
// 遵循 CDS 4.0 单闭合边框与语义令牌，绝不访问用户私有原文；支持 CAS expected_revision 与 409 冲突重载。
import { useCallback, useEffect, useMemo, useState } from 'react'
import { AlertTriangle, ChevronDown, ChevronRight, Lock, RefreshCw, Save, ShieldCheck } from 'lucide-react'
import {
  isPluginConflictError,
  listAgentPluginsP3,
  resolvePluginEffectiveStatus,
  updateAgentPluginP3,
} from '../../api/aiSessionsP3.ts'
import type {
  AgentPluginListResponseP3,
  AgentPluginUpdateRequest,
  AgentPluginViewP3,
} from '../../api/aiSessionsP3.ts'
import { isReadonly } from '../../api/auth.ts'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { Card, CardTitle, CdsButton, EmptyState, Loading, Mono } from '../../components/ui'
import { Switch } from '../../components/ui/switch'
import { Textarea } from '../../components/ui/textarea'
import { ZwButton } from '../../features/zhiwei/ui/primitives'
import { ExternalMcpServersCard, type ExternalMcpServersCardProps } from './ExternalMcpServersCard.tsx'
import {
  STATUS_META,
  buildPluginGovernanceSections,
  findSecretKey,
  fmtPluginConfig,
  getP4PluginHint,
} from './pluginCenterCatalog.ts'

export interface PluginCenterCardProps {
  loadFn?: () => Promise<AgentPluginListResponseP3>
  updateFn?: (id: string, body: AgentPluginUpdateRequest) => Promise<AgentPluginViewP3>
  readOnly?: boolean
  externalMcpProps?: ExternalMcpServersCardProps
}

export function PluginCenterCard({
  loadFn = listAgentPluginsP3,
  updateFn = updateAgentPluginP3,
  readOnly,
  externalMcpProps,
}: PluginCenterCardProps) {
  const [data, setData] = useState<AgentPluginListResponseP3 | null>(null)
  const [loading, setLoading] = useState(true)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [conflictNotice, setConflictNotice] = useState<{ pluginId: string; message: string } | null>(null)
  const [actionError, setActionError] = useState<{ pluginId: string; message: string } | null>(null)
  const [savingId, setSavingId] = useState<string | null>(null)
  const [expandedId, setExpandedId] = useState<string | null>(null)
  const [draftConfigById, setDraftConfigById] = useState<Record<string, string>>({})

  const loadPlugins = useCallback(async () => {
    setLoadError(null)
    try {
      const res = await loadFn()
      setData(res)
    } catch (e) {
      setLoadError((e as Error).message || '加载插件目录失败')
    } finally {
      setLoading(false)
    }
  }, [loadFn])

  useEffect(() => {
    let alive = true
    loadFn()
      .then((res) => {
        if (!alive) return
        setData(res)
        setLoadError(null)
      })
      .catch((e: Error) => {
        if (!alive) return
        setLoadError(e.message || '加载插件目录失败')
      })
      .finally(() => {
        if (alive) setLoading(false)
      })
    return () => {
      alive = false
    }
  }, [loadFn])

  const effectiveReadOnly = Boolean(
    readOnly ?? (isReadonly() || data?.readonly === true || data?.can_manage === false),
  )

  const plugins = useMemo(() => data?.plugins ?? [], [data])

  const summary = useMemo(() => {
    const counts = { total: plugins.length, active: 0, degraded: 0, incompatible: 0 }
    for (const p of plugins) {
      const st = resolvePluginEffectiveStatus(p)
      if (st === 'active' || st === 'degraded' || st === 'incompatible') counts[st] += 1
    }
    return counts
  }, [plugins])

  const grouped = useMemo(() => buildPluginGovernanceSections(plugins), [plugins])

  const applyUpdatedPlugin = (updated: AgentPluginViewP3) =>
    setData((prev) =>
      prev ? { ...prev, plugins: prev.plugins.map((item) => (item.plugin_id === updated.plugin_id ? { ...item, ...updated } : item)) } : prev,
    )

  const submitUpdate = async (plugin: AgentPluginViewP3, body: AgentPluginUpdateRequest, fallbackErr: string) => {
    setSavingId(plugin.plugin_id)
    setActionError(null)
    setConflictNotice(null)
    try {
      const updated = await updateFn(plugin.plugin_id, body)
      applyUpdatedPlugin(updated)
      return true
    } catch (e) {
      if (isPluginConflictError(e)) {
        setConflictNotice({
          pluginId: plugin.plugin_id,
          message: `409 版本冲突：插件「${plugin.display_name}」已被修改（本地 v${plugin.revision}），请重新加载最新配置。`,
        })
        await loadPlugins()
      } else {
        setActionError({ pluginId: plugin.plugin_id, message: (e as Error).message || fallbackErr })
      }
      return false
    } finally {
      setSavingId(null)
    }
  }

  const handleToggle = async (plugin: AgentPluginViewP3, nextEnabled: boolean) => {
    if (effectiveReadOnly || plugin.readonly || plugin.manageable === false || plugin.locked_enabled || savingId) return
    await submitUpdate(plugin, { enabled: nextEnabled, config: plugin.config ?? {}, expected_revision: plugin.revision }, '更新插件状态失败')
  }

  const handleSaveConfig = async (plugin: AgentPluginViewP3) => {
    if (effectiveReadOnly || plugin.readonly || plugin.manageable === false || savingId) return
    let parsed: Record<string, unknown>
    try {
      const v = JSON.parse((draftConfigById[plugin.plugin_id] ?? fmtPluginConfig(plugin.config)) || '{}') as unknown
      if (!v || typeof v !== 'object' || Array.isArray(v)) {
        setActionError({ pluginId: plugin.plugin_id, message: '配置必须是 JSON 对象' })
        return
      }
      parsed = v as Record<string, unknown>
    } catch {
      setActionError({ pluginId: plugin.plugin_id, message: 'JSON 格式无效，请检查语法后重试' })
      return
    }
    const secretKey = findSecretKey(parsed)
    if (secretKey) {
      setActionError({ pluginId: plugin.plugin_id, message: `禁止保存敏感字段「${secretKey}」` })
      return
    }
    const allowed = plugin.allowed_config_keys ?? []
    const unknown = allowed.length > 0 ? Object.keys(parsed).find((k) => !allowed.includes(k)) : undefined
    if (unknown) {
      setActionError({ pluginId: plugin.plugin_id, message: `不支持的配置项「${unknown}」，允许项：${allowed.join(', ')}` })
      return
    }
    const ok = await submitUpdate(plugin, { enabled: plugin.enabled, config: parsed, expected_revision: plugin.revision }, '保存插件配置失败')
    if (ok) {
      setDraftConfigById((prev) => {
        const next = { ...prev }
        delete next[plugin.plugin_id]
        return next
      })
    }
  }

  if (loading) return <Loading label="加载插件中心…" />

  return (
    <div data-cds="PluginCenterCard" className="flex flex-col gap-3">
      <Card>
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0">
            <CardTitle>知微插件中心</CardTitle>
            <div className="mt-1 flex flex-wrap items-center gap-2 text-footnote text-[var(--cds-text-tertiary)] tabular-nums">
              <span>共 {summary.total} 个插件</span>
              <span>·</span>
              <span className="text-[var(--cds-success)]">启用 {summary.active}</span>
              {summary.degraded > 0 && (
                <>
                  <span>·</span>
                  <span className="text-[var(--cds-warning)]">降级 {summary.degraded}</span>
                </>
              )}
              {summary.incompatible > 0 && (
                <>
                  <span>·</span>
                  <span className="text-[var(--cds-error)]">不兼容 {summary.incompatible}</span>
                </>
              )}
              {data?.sidecar_compat && (
                <>
                  <span>·</span>
                  <span>
                    协议 <Mono>{data.sidecar_compat.protocol}</Mono>（最低 v{data.sidecar_compat.min_version}）
                  </span>
                </>
              )}
            </div>
            <div className="mt-1.5 flex items-center gap-1.5 text-caption text-[var(--cds-text-muted)]">
              <ShieldCheck size={12} aria-hidden="true" className="shrink-0" />
              <span>仅展示元数据与汇总运行指标，不可借治理入口读取任何用户私有对话或记忆原文；停用插件后历史会话卡片保持只读可读。</span>
            </div>
          </div>
          <ZwButton
            size="sm"
            variant="secondary"
            onClick={() => { setConflictNotice(null); setActionError(null); void loadPlugins() }}
          >
            <RefreshCw size={13} aria-hidden="true" />
            刷新状态
          </ZwButton>
        </div>

        {effectiveReadOnly && (
          <Alert tone="info" showIcon className="mt-3" title="当前为只读视图" description="无插件管理权限或处于只读会话模式，仅可查看插件元数据、生效状态与故障原因。" />
        )}
        {loadError && (
          <Alert tone="error" showIcon className="mt-3" title={loadError} action={<ZwButton size="sm" variant="secondary" onClick={() => void loadPlugins()}>重试</ZwButton>} />
        )}

        {conflictNotice && (
          <Alert
            tone="warning"
            showIcon
            className="mt-3"
            data-plugin-conflict={conflictNotice.pluginId}
            title={conflictNotice.message}
            action={<ZwButton size="sm" variant="secondary" onClick={() => { setConflictNotice(null); void loadPlugins() }}>重新加载</ZwButton>}
          />
        )}
      </Card>

      {grouped.length === 0 && !loadError ? (
        <Card>
          <EmptyState title="暂无可治理插件" hint="服务端尚未登记任何插件元数据。" />
        </Card>
      ) : (
        grouped.map(({ meta, items }) => (
          <Card key={meta.key} pad="14px 16px">
            <div data-plugin-group={meta.key} className="mb-3 flex flex-wrap items-baseline justify-between gap-2">
              <div className="text-body font-semibold text-[var(--cds-text-primary)]">{meta.label}</div>
              <div className="text-caption text-[var(--cds-text-tertiary)]">{meta.description}</div>
            </div>
            <div className="flex flex-col gap-2.5">
              {items.length === 0 && meta.key === 'external' && (
                <div className="text-caption text-[var(--cds-text-muted)]">
                  当前尚未登记扩展插件元数据，可在下方治理受管外部 MCP 服务。
                </div>
              )}
              {items.map((plugin) => {
                const status = resolvePluginEffectiveStatus(plugin)
                const stMeta = STATUS_META[status]
                const p4Hint = getP4PluginHint(plugin.plugin_id)
                const reason = plugin.circuit_breaker_reason || plugin.degraded_reason || plugin.failure_reason || ''
                const itemReadonly = effectiveReadOnly || plugin.readonly === true || plugin.manageable === false
                const isLocked = Boolean(plugin.locked_enabled)
                const isExpanded = expandedId === plugin.plugin_id
                const isSaving = savingId === plugin.plugin_id
                const hasAllowlist = (plugin.allowed_config_keys ?? []).length > 0
                const draftVal = draftConfigById[plugin.plugin_id] ?? fmtPluginConfig(plugin.config)
                const itemErr = actionError?.pluginId === plugin.plugin_id ? actionError.message : null

                return (
                  <div
                    key={plugin.plugin_id}
                    data-plugin-id={plugin.plugin_id}
                    data-plugin-status={status}
                    className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-3"
                  >
                    <div className="flex flex-wrap items-start justify-between gap-3">
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-body font-semibold text-[var(--cds-text-primary)]">
                            {plugin.display_name}
                          </span>
                          <Badge tone={stMeta.tone} size="sm">{stMeta.label}</Badge>
                          {p4Hint && (
                            <Badge tone="interact" size="sm">{p4Hint.badge}</Badge>
                          )}
                          {isLocked && (
                            <Badge tone="info" size="sm" icon={<Lock size={10} aria-hidden="true" />}>
                              核心锁定
                            </Badge>
                          )}
                          <span className="text-caption tabular-nums text-[var(--cds-text-muted)]">
                            v{plugin.version || plugin.sidecar_min_version}
                          </span>
                          <span className="text-caption tabular-nums text-[var(--cds-text-muted)]">
                            rev {plugin.revision}
                          </span>
                        </div>

                        <div className="mt-1 text-footnote text-[var(--cds-text-secondary)]">
                          {plugin.description}
                        </div>
                        {p4Hint && (
                          <div className="mt-1 text-caption text-[var(--cds-text-muted)]">
                            {p4Hint.governanceNote}
                          </div>
                        )}

                        <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-caption text-[var(--cds-text-tertiary)]">
                          <span>ID: <Mono>{plugin.plugin_id}</Mono></span>
                          <span>来源: {plugin.source || '内置 L1'}</span>
                          {plugin.license && <span>许可: {plugin.license}</span>}
                          {plugin.session_kinds && plugin.session_kinds.length > 0 && (
                            <span>场景: {plugin.session_kinds.join(' / ')}</span>
                          )}
                          {plugin.capabilities && plugin.capabilities.length > 0 && (
                            <span>能力: {plugin.capabilities.join(', ')}</span>
                          )}
                          {plugin.slash_commands.length > 0 && (
                            <span>命令: <Mono>{plugin.slash_commands.join(' ')}</Mono></span>
                          )}
                          {plugin.updated_by && <span>更新者: {plugin.updated_by}</span>}
                        </div>

                        {plugin.stats && (
                          <div className="mt-1.5 flex flex-wrap items-center gap-3 text-caption tabular-nums text-[var(--cds-text-tertiary)]">
                            {plugin.stats.calls !== undefined && <span>调用 {plugin.stats.calls}</span>}
                            {plugin.stats.success_rate !== undefined && (
                              <span>成功率 {(plugin.stats.success_rate * 100).toFixed(1)}%</span>
                            )}
                            {plugin.stats.avg_latency_ms !== undefined && (
                              <span>平均耗时 {Math.round(plugin.stats.avg_latency_ms)} ms</span>
                            )}
                            {plugin.stats.tokens_saved !== undefined && <span>节省 {plugin.stats.tokens_saved} Tokens</span>}
                            {plugin.stats.added_cost_usd !== undefined && (
                              <span>新增成本 ${plugin.stats.added_cost_usd.toFixed(4)}</span>
                            )}
                          </div>
                        )}

                        {plugin.replicas && plugin.replicas.length > 0 && (
                          <div className="mt-1.5 flex flex-wrap items-center gap-1.5">
                            {plugin.replicas.map((r) => (
                              <Badge key={r.replica_id} tone={r.status === 'active' ? 'success' : r.status === 'incompatible' ? 'error' : 'warning'} size="sm">
                                {r.replica_id}{r.version ? ` v${r.version}` : ''}
                              </Badge>
                            ))}
                          </div>
                        )}
                      </div>

                      <div className="flex shrink-0 items-center gap-2">
                        <Switch
                          size="sm"
                          aria-label={`启用 ${plugin.display_name}`}
                          checked={plugin.enabled}
                          loading={isSaving}
                          disabled={itemReadonly || isLocked || undefined}
                          onCheckedChange={(checked) => void handleToggle(plugin, checked)}
                        />
                        {hasAllowlist && (
                          <ZwButton
                            size="xxs"
                            variant="ghost"
                            aria-expanded={isExpanded}
                            aria-label={`配置 ${plugin.display_name}`}
                            onClick={() => setExpandedId(isExpanded ? null : plugin.plugin_id)}
                          >
                            {isExpanded ? <ChevronDown size={12} aria-hidden="true" /> : <ChevronRight size={12} aria-hidden="true" />}
                            配置
                          </ZwButton>
                        )}
                      </div>
                    </div>

                    {(status === 'degraded' || status === 'incompatible' || reason) && (
                      <Alert
                        tone={status === 'incompatible' ? 'error' : 'warning'}
                        showIcon
                        className="mt-2.5"
                        title={
                          <span className="inline-flex items-center gap-1.5">
                            <AlertTriangle size={12} aria-hidden="true" />
                            {status === 'incompatible' ? '版本不兼容' : '降级 / 熔断说明'}
                            {plugin.error_count ? `（累计错误 ${plugin.error_count} 次）` : ''}
                          </span>
                        }
                        description={reason || '当前插件状态异常，已生成历史会话卡片仍可只读浏览。'}
                      />
                    )}

                    {status === 'disabled' && (
                      <div className="mt-2 text-caption text-[var(--cds-text-muted)]">
                        插件已关闭：新回合不再调用，已有历史卡片与审计记录仍可只读查看。
                      </div>
                    )}

                    {itemErr && (
                      <Alert tone="error" showIcon className="mt-2" title={itemErr} />
                    )}

                    {isExpanded && hasAllowlist && (
                      <div className="mt-2.5 flex flex-col gap-2 pt-2 border-t border-[var(--cds-border-subtle)]">
                        <div className="text-caption text-[var(--cds-text-tertiary)]">
                          允许配置项（禁止填写密钥或凭据字段）：<Mono>{(plugin.allowed_config_keys ?? []).join(', ')}</Mono>
                        </div>
                        <Textarea
                          aria-label={`${plugin.display_name} 允许配置 JSON`}
                          rows={4}
                          disabled={itemReadonly || undefined}
                          className="font-mono text-footnote"
                          value={draftVal}
                          onChange={(e) =>
                            setDraftConfigById((prev) => ({ ...prev, [plugin.plugin_id]: e.target.value }))
                          }
                        />
                        {!itemReadonly && (
                          <div className="flex justify-end gap-2">
                            <ZwButton
                              size="xxs"
                              variant="ghost"
                              onClick={() =>
                                setDraftConfigById((prev) => ({ ...prev, [plugin.plugin_id]: fmtPluginConfig(plugin.config) }))
                              }
                            >
                              重置草稿
                            </ZwButton>
                            <CdsButton
                              size="xxs"
                              variant="tinted"
                              loading={isSaving}
                              icon={<Save size={12} aria-hidden="true" />}
                              onClick={() => void handleSaveConfig(plugin)}
                            >
                              保存配置
                            </CdsButton>
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
            {meta.key === 'external' && (
              <ExternalMcpServersCard
                {...externalMcpProps}
                readOnly={externalMcpProps?.readOnly ?? effectiveReadOnly}
              />
            )}
          </Card>
        ))
      )}
    </div>
  )
}
