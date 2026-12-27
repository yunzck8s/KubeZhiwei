// P4-2 受管外部 MCP 服务治理卡片（嵌入插件中心「外部扩展与遥测」分组）。
// 遵循 CDS 4.0 单闭合边框与语义令牌，绝不回显明文凭据；stdio 仅允许受管只读命令模板。
import { useCallback, useEffect, useMemo, useState } from 'react'
import { AlertTriangle, KeyRound, Pencil, Plus, RefreshCw, ShieldCheck } from 'lucide-react'
import {
  DEFAULT_EXTERNAL_MCP_IDLE_TIMEOUT_SEC, EXTERNAL_MCP_DIRECT_TOOLS_MODES, EXTERNAL_MCP_TRANSPORTS,
  STDIO_COMMAND_TEMPLATES, createExternalMcpServer, formatCatalogSchemaPrefix, isExternalMcpConflictError,
  listExternalMcpServers, normalizeDirectToolsMode, normalizeToolList, resolveDirectToolsAllowlist,
  resolveExternalMcpHealthStatus, updateExternalMcpServer, validateExternalMcpServerInput,
} from '../../api/aiExternalMcp.ts'
import type {
  ExternalMcpDirectToolsMode, ExternalMcpHealthStatus, ExternalMcpServerCreateRequest,
  ExternalMcpServerListResponse, ExternalMcpServerUpdateRequest, ExternalMcpServerView, ExternalMcpTransport,
} from '../../api/aiExternalMcp.ts'
import { isReadonly } from '../../api/auth.ts'
import { Alert } from '../../components/ui/alert'
import { Badge, type BadgeProps } from '../../components/ui/badge'
import { Card, CdsButton, EmptyState, Loading, Mono } from '../../components/ui'
import { DialogModal } from '../../components/ui/dialog'
import { Input, PasswordInput } from '../../components/ui/input'
import { useReadonly } from '../../components/ui/readonly-context'
import { Select } from '../../components/ui/select'
import { Switch } from '../../components/ui/switch'
import { Textarea } from '../../components/ui/textarea'
import { ZwButton } from '../../features/zhiwei/ui/primitives'

const HEALTH_META: Record<ExternalMcpHealthStatus, { label: string; tone: BadgeProps['tone'] }> = {
  healthy: { label: '健康', tone: 'success' },
  degraded: { label: '降级', tone: 'warning' },
  unhealthy: { label: '异常', tone: 'error' },
  unknown: { label: '待探测', tone: 'neutral' },
  disabled: { label: '已停用', tone: 'neutral' },
}
const TRANSPORT_TONE: Record<ExternalMcpTransport, BadgeProps['tone']> = {
  streamable_http: 'info',
  sse: 'interact',
  stdio: 'warning',
}
const TRANSPORT_OPTIONS = EXTERNAL_MCP_TRANSPORTS.map((t) => ({ value: t, label: t }))
const MODE_LABELS: Record<ExternalMcpDirectToolsMode, string> = {
  search: 'search（默认按需检索）',
  false: 'false（仅延后发现）',
  allowlist: 'allowlist（指定白名单）',
  true: 'true（全量直露）',
}
const DIRECT_MODE_OPTIONS = EXTERNAL_MCP_DIRECT_TOOLS_MODES.map((m) => ({ value: m, label: MODE_LABELS[m] }))
const STDIO_TEMPLATE_OPTIONS = STDIO_COMMAND_TEMPLATES.map((t) => ({ value: t.id, label: `${t.id} · ${t.description}` }))

interface FormState {
  name: string; namespace: string; transport: ExternalMcpTransport; endpoint_url: string
  command_template_id: string; direct_tools_mode: ExternalMcpDirectToolsMode
  direct_tools: string; approved_readonly_tools: string; idle_timeout_sec: string
  enabled: boolean; auth_secret: string
}

const emptyForm = (): FormState => ({
  name: '', namespace: '', transport: 'streamable_http', endpoint_url: '',
  command_template_id: STDIO_COMMAND_TEMPLATES[0].id, direct_tools_mode: 'search',
  direct_tools: '', approved_readonly_tools: '',
  idle_timeout_sec: String(DEFAULT_EXTERNAL_MCP_IDLE_TIMEOUT_SEC), enabled: false, auth_secret: '',
})

const formFromServer = (s: ExternalMcpServerView): FormState => ({
  name: s.name, namespace: s.namespace ?? '', transport: s.transport, endpoint_url: s.endpoint_url ?? '',
  command_template_id: s.command_template_id || STDIO_COMMAND_TEMPLATES[0].id,
  direct_tools_mode: normalizeDirectToolsMode(s.direct_tools_mode),
  direct_tools: resolveDirectToolsAllowlist(s).join(', '),
  approved_readonly_tools: (s.approved_readonly_tools ?? []).join(', '),
  idle_timeout_sec: String(s.idle_timeout_sec || DEFAULT_EXTERNAL_MCP_IDLE_TIMEOUT_SEC),
  enabled: s.enabled, auth_secret: '',
})

export interface ExternalMcpServersCardProps {
  loadFn?: () => Promise<ExternalMcpServerListResponse>
  createFn?: (req: ExternalMcpServerCreateRequest) => Promise<ExternalMcpServerView>
  updateFn?: (id: string, req: ExternalMcpServerUpdateRequest) => Promise<ExternalMcpServerView>
  readOnly?: boolean
}

export function ExternalMcpServersCard({
  loadFn = listExternalMcpServers,
  createFn = createExternalMcpServer,
  updateFn = updateExternalMcpServer,
  readOnly,
}: ExternalMcpServersCardProps) {
  const outerReadonly = useReadonly()
  const [data, setData] = useState<ExternalMcpServerListResponse | null>(null)
  const [loading, setLoading] = useState(true)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)
  const [conflictNotice, setConflictNotice] = useState<{ serverId: string; message: string } | null>(null)
  const [savingId, setSavingId] = useState<string | null>(null)
  const [modalOpen, setModalOpen] = useState(false)
  const [editing, setEditing] = useState<ExternalMcpServerView | null>(null)
  const [form, setForm] = useState<FormState>(emptyForm)
  const [formError, setFormError] = useState<string | null>(null)
  const [submitting, setSubmitting] = useState(false)

  const loadServers = useCallback(async () => {
    setLoadError(null)
    try { setData(await loadFn()) } catch (e) { setLoadError((e as Error).message || '加载外部 MCP 服务列表失败') }
    finally { setLoading(false) }
  }, [loadFn])

  useEffect(() => {
    let alive = true
    loadFn()
      .then((res) => { if (alive) { setData(res); setLoadError(null) } })
      .catch((e: Error) => { if (alive) setLoadError(e.message || '加载外部 MCP 服务列表失败') })
      .finally(() => { if (alive) setLoading(false) })
    return () => { alive = false }
  }, [loadFn])

  const effectiveReadOnly =
    outerReadonly || Boolean(readOnly ?? (isReadonly() || data?.readonly === true || data?.can_manage === false))
  const items = useMemo(() => data?.items ?? [], [data])
  const summary = useMemo(() => {
    let enabled = 0; let unhealthy = 0
    for (const s of items) {
      if (s.enabled) enabled += 1
      const h = resolveExternalMcpHealthStatus(s)
      if (h === 'degraded' || h === 'unhealthy') unhealthy += 1
    }
    return { total: items.length, enabled, unhealthy }
  }, [items])

  const openCreate = () => { setEditing(null); setForm(emptyForm()); setFormError(null); setModalOpen(true) }
  const openEdit = (s: ExternalMcpServerView) => { setEditing(s); setForm(formFromServer(s)); setFormError(null); setModalOpen(true) }
  const closeModal = () => { setModalOpen(false); setFormError(null); setForm((p) => ({ ...p, auth_secret: '' })) }
  const patchItem = (updated: ExternalMcpServerView) =>
    setData((prev) => (prev ? { ...prev, items: prev.items.map((it) => (it.id === updated.id ? updated : it)) } : prev))

  const handleToggle = async (s: ExternalMcpServerView, nextEnabled: boolean) => {
    if (effectiveReadOnly || s.readonly || s.manageable === false || savingId) return
    setSavingId(s.id); setActionError(null); setConflictNotice(null)
    try {
      patchItem(await updateFn(s.id, { enabled: nextEnabled, expected_revision: s.revision }))
    } catch (e) {
      if (isExternalMcpConflictError(e)) {
        setConflictNotice({ serverId: s.id, message: `409 版本冲突：服务「${s.name}」已被其他操作修改（本地 v${s.revision}），已触发重新加载。` })
        await loadServers()
      } else {
        setActionError((e as Error).message || '更新外部 MCP 服务启用状态失败')
      }
    } finally { setSavingId(null) }
  }

  const handleSubmit = async () => {
    if (effectiveReadOnly || submitting) return
    const common = {
      name: form.name.trim(),
      namespace: form.namespace.trim() || undefined,
      transport: form.transport,
      endpoint_url: form.transport === 'stdio' ? undefined : form.endpoint_url.trim(),
      command_template_id: form.transport === 'stdio' ? form.command_template_id : undefined,
      direct_tools_mode: form.direct_tools_mode,
      direct_tools: form.direct_tools_mode === 'allowlist' ? normalizeToolList(form.direct_tools) : undefined,
      approved_readonly_tools: normalizeToolList(form.approved_readonly_tools),
      idle_timeout_sec: Number(form.idle_timeout_sec),
      enabled: form.enabled,
      auth_secret: form.auth_secret.trim() || undefined,
    }
    const err = validateExternalMcpServerInput(editing ? { ...common, expected_revision: editing.revision } : common, { isCreate: !editing })
    if (err) { setFormError(err); return }
    setSubmitting(true); setFormError(null); setActionError(null); setConflictNotice(null)
    try {
      if (editing) patchItem(await updateFn(editing.id, { ...common, expected_revision: editing.revision }))
      else {
        const created = await createFn(common)
        setData((prev) => (prev ? { ...prev, items: [created, ...prev.items] } : { items: [created] }))
      }
      closeModal()
    } catch (e) {
      if (editing && isExternalMcpConflictError(e)) {
        setConflictNotice({ serverId: editing.id, message: `409 版本冲突：服务「${editing.name}」已被修改（本地 v${editing.revision}），请使用最新配置重试。` })
        closeModal()
        await loadServers()
      } else {
        setFormError((e as Error).message || (editing ? '保存外部 MCP 服务失败' : '登记外部 MCP 服务失败'))
      }
    } finally { setSubmitting(false) }
  }

  return (
      <div data-cds="ExternalMcpServersCard" className="mt-3 pt-3 border-t border-[var(--cds-border-subtle)] flex flex-col gap-2.5">
        <div className="flex flex-wrap items-start justify-between gap-2.5">
          <div className="min-w-0">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-body font-semibold text-[var(--cds-text-primary)]">受管外部 MCP 服务</span>
              <span className="text-caption tabular-nums text-[var(--cds-text-tertiary)]">
                共 {summary.total} · 启用 {summary.enabled}{summary.unhealthy > 0 ? ` · 异常 ${summary.unhealthy}` : ''}
              </span>
            </div>
            <div className="mt-1 flex items-center gap-1.5 text-caption text-[var(--cds-text-muted)]">
              <ShieldCheck size={12} aria-hidden="true" className="shrink-0" />
              <span>凭据以密文托管，永不回显明文；stdio 仅允许受管只读命令模板。</span>
            </div>
          </div>
          <div className="flex shrink-0 items-center gap-2">
            <ZwButton size="xs" variant="secondary" onClick={() => { setConflictNotice(null); setActionError(null); void loadServers() }}>
              <RefreshCw size={12} aria-hidden="true" />
              刷新服务
            </ZwButton>
            <CdsButton size="xs" variant="tinted" disabled={effectiveReadOnly || undefined} icon={<Plus size={12} aria-hidden="true" />} onClick={openCreate}>
              新增服务
            </CdsButton>
          </div>
        </div>

        {loadError && (
          <Alert tone="error" showIcon title={loadError} action={<ZwButton size="xs" variant="secondary" onClick={() => void loadServers()}>重试</ZwButton>} />
        )}
        {actionError && <Alert tone="error" showIcon title={actionError} />}
        {conflictNotice && (
          <Alert
            tone="warning"
            showIcon
            data-external-mcp-conflict={conflictNotice.serverId}
            title={conflictNotice.message}
            action={<ZwButton size="xs" variant="secondary" onClick={() => { setConflictNotice(null); void loadServers() }}>重新加载</ZwButton>}
          />
        )}

        {loading ? (
          <Loading label="加载外部 MCP 服务…" rows={2} />
        ) : items.length === 0 && !loadError ? (
          <Card pad="12px 14px">
            <EmptyState title="尚未登记外部 MCP 服务" hint="管理员可登记 streamable_http、sse 或受管模板 stdio 服务。" />
          </Card>
        ) : (
          <div className="flex flex-col gap-2">
            {items.map((server) => {
              const health = resolveExternalMcpHealthStatus(server)
              const hMeta = HEALTH_META[health]
              const mode = normalizeDirectToolsMode(server.direct_tools_mode)
              const itemReadonly = effectiveReadOnly || server.readonly === true || server.manageable === false
              return (
                <div
                  key={server.id}
                  data-external-mcp-id={server.id}
                  data-transport={server.transport}
                  data-health={health}
                  className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-3"
                >
                  <div className="flex flex-wrap items-start justify-between gap-2.5">
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="text-body font-semibold text-[var(--cds-text-primary)] break-all">{server.name}</span>
                        <Badge tone={TRANSPORT_TONE[server.transport]} size="sm">{server.transport}</Badge>
                        <Badge tone="neutral" size="sm">direct: {mode}</Badge>
                        <Badge tone={hMeta.tone} size="sm">{hMeta.label}</Badge>
                        <Badge tone={server.has_secret ? 'interact' : 'neutral'} size="sm" icon={<KeyRound size={10} aria-hidden="true" />}>
                          {server.has_secret ? '已配置凭据' : '未配置凭据'}
                        </Badge>
                        <span className="text-caption tabular-nums text-[var(--cds-text-muted)]">rev {server.revision}</span>
                      </div>
                      <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-caption text-[var(--cds-text-tertiary)]">
                        {server.namespace && <span>命名空间: <Mono>{server.namespace}</Mono></span>}
                        <span className="break-all">
                          {server.transport === 'stdio' ? '模板: ' : '端点: '}
                          <Mono>{server.transport === 'stdio' ? server.command_template_id || '—' : server.endpoint_url || '—'}</Mono>
                        </span>
                        <span className="tabular-nums">空闲回收: {server.idle_timeout_sec}s</span>
                        <span>Schema: <Mono>{formatCatalogSchemaPrefix(server.catalog_schema_sha256)}</Mono></span>
                      </div>
                      <div className="mt-1.5 flex flex-wrap items-center gap-1.5 text-caption text-[var(--cds-text-tertiary)]">
                        <span>免确认只读工具:</span>
                        {server.approved_readonly_tools.length > 0
                          ? server.approved_readonly_tools.map((tool) => <Badge key={tool} tone="neutral" size="sm"><Mono>{tool}</Mono></Badge>)
                          : <span className="text-[var(--cds-text-muted)]">无（默认每次审批）</span>}
                      </div>
                    </div>
                    <div className="flex shrink-0 items-center gap-2">
                      <Switch
                        size="sm"
                        aria-label={`启用外部服务 ${server.name}`}
                        checked={server.enabled}
                        loading={savingId === server.id}
                        disabled={itemReadonly || undefined}
                        onCheckedChange={(checked) => void handleToggle(server, checked)}
                      />
                      <ZwButton size="xxs" variant="ghost" aria-label={`${itemReadonly ? '查看' : '编辑'}外部服务 ${server.name}`} onClick={() => openEdit(server)}>
                        <Pencil size={12} aria-hidden="true" />
                        {itemReadonly ? '查看' : '编辑'}
                      </ZwButton>
                    </div>
                  </div>
                  {server.health_error && (health === 'degraded' || health === 'unhealthy') && (
                    <Alert
                      tone={health === 'unhealthy' ? 'error' : 'warning'}
                      showIcon
                      className="mt-2"
                      title={<span className="inline-flex items-center gap-1.5"><AlertTriangle size={12} aria-hidden="true" />{server.health_error}</span>}
                    />
                  )}
                </div>
              )
            })}
          </div>
        )}

        <DialogModal
          open={modalOpen}
          onOpenChange={(next) => { if (!next) closeModal() }}
          width={560}
          title={editing ? (effectiveReadOnly ? `查看外部 MCP 服务：${editing.name}` : `编辑外部 MCP 服务：${editing.name}`) : '登记外部 MCP 服务'}
          description="HTTP/SSE 经 Go 出站网关严格校验；stdio 仅接受受管命令模板，凭据提交后加密保存且不回显。"
          okText={editing ? '保存服务' : '创建服务'}
          confirmLoading={submitting}
          okButtonProps={{ disabled: effectiveReadOnly || submitting || undefined }}
          onOk={() => void handleSubmit()}
          onCancel={closeModal}
        >
          <div data-cds="ExternalMcpForm" className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            {formError && <div className="sm:col-span-2"><Alert tone="error" showIcon title={formError} /></div>}
            <div className="flex flex-col gap-1">
              <label className="text-caption text-[var(--cds-text-secondary)]">服务名称</label>
              <Input aria-label="服务名称" disabled={effectiveReadOnly || undefined} placeholder="例如 cmdb-readonly" value={form.name} onChange={(e) => setForm((p) => ({ ...p, name: e.target.value }))} />
            </div>
            <div className="flex flex-col gap-1">
              <label className="text-caption text-[var(--cds-text-secondary)]">工具命名空间</label>
              <Input aria-label="工具命名空间" disabled={effectiveReadOnly || undefined} placeholder="可选，例如 cmdb" value={form.namespace} onChange={(e) => setForm((p) => ({ ...p, namespace: e.target.value }))} />
            </div>
            <div className="flex flex-col gap-1">
              <label className="text-caption text-[var(--cds-text-secondary)]">传输协议</label>
              <Select<ExternalMcpTransport> aria-label="传输协议" disabled={effectiveReadOnly || undefined} options={TRANSPORT_OPTIONS} value={form.transport} onValueChange={(v) => v && setForm((p) => ({ ...p, transport: v }))} />
            </div>
            <div className="flex flex-col gap-1">
              <label className="text-caption text-[var(--cds-text-secondary)]">空闲回收超时（秒）</label>
              <Input aria-label="空闲回收超时" disabled={effectiveReadOnly || undefined} type="number" min={1} max={3600} value={form.idle_timeout_sec} onChange={(e) => setForm((p) => ({ ...p, idle_timeout_sec: e.target.value }))} />
            </div>
            {form.transport === 'stdio' ? (
              <div className="flex flex-col gap-1 sm:col-span-2">
                <label className="text-caption text-[var(--cds-text-secondary)]">受管命令模板（禁止自由文本命令）</label>
                <Select aria-label="受管命令模板" disabled={effectiveReadOnly || undefined} options={STDIO_TEMPLATE_OPTIONS} value={form.command_template_id} onValueChange={(v) => v && setForm((p) => ({ ...p, command_template_id: String(v) }))} />
              </div>
            ) : (
              <div className="flex flex-col gap-1 sm:col-span-2">
                <label className="text-caption text-[var(--cds-text-secondary)]">服务端点 URL</label>
                <Input aria-label="服务端点 URL" disabled={effectiveReadOnly || undefined} placeholder="https://mcp.internal.example/mcp" value={form.endpoint_url} onChange={(e) => setForm((p) => ({ ...p, endpoint_url: e.target.value }))} />
              </div>
            )}
            <div className="flex flex-col gap-1 sm:col-span-2">
              <label className="text-caption text-[var(--cds-text-secondary)]">工具发现模式（direct_tools_mode）</label>
              <Select<ExternalMcpDirectToolsMode> aria-label="工具发现模式" disabled={effectiveReadOnly || undefined} options={DIRECT_MODE_OPTIONS} value={form.direct_tools_mode} onValueChange={(v) => v && setForm((p) => ({ ...p, direct_tools_mode: v }))} />
            </div>
            {form.direct_tools_mode === 'allowlist' && (
              <div className="flex flex-col gap-1 sm:col-span-2">
                <label className="text-caption text-[var(--cds-text-secondary)]">直露工具白名单（逗号或换行分隔）</label>
                <Textarea aria-label="直露工具白名单" disabled={effectiveReadOnly || undefined} rows={2} className="font-mono text-footnote" placeholder="cmdb_get_host, cmdb_list_apps" value={form.direct_tools} onChange={(e) => setForm((p) => ({ ...p, direct_tools: e.target.value }))} />
              </div>
            )}
            <div className="flex flex-col gap-1 sm:col-span-2">
              <label className="text-caption text-[var(--cds-text-secondary)]">免确认只读工具清单（Schema 变更后需重审）</label>
              <Textarea aria-label="免确认只读工具清单" disabled={effectiveReadOnly || undefined} rows={2} className="font-mono text-footnote" placeholder="可选，逗号或换行分隔" value={form.approved_readonly_tools} onChange={(e) => setForm((p) => ({ ...p, approved_readonly_tools: e.target.value }))} />
            </div>
            <div className="flex flex-col gap-1 sm:col-span-2">
              <label className="text-caption text-[var(--cds-text-secondary)]">认证凭据（只写不回显）{editing?.has_secret ? ' · 当前已设置' : ''}</label>
              <PasswordInput
                aria-label="认证凭据"
                disabled={effectiveReadOnly || undefined}
                autoComplete="new-password"
                placeholder={editing?.has_secret ? '留空保持原有加密凭据不变' : '可选，提交后以 enc:v2 密文保管'}
                value={form.auth_secret}
                onChange={(e) => setForm((p) => ({ ...p, auth_secret: e.target.value }))}
              />
            </div>
            <div className="flex items-center justify-between gap-2 sm:col-span-2 pt-1">
              <span className="text-footnote text-[var(--cds-text-secondary)]">启用此外部 MCP 服务</span>
              <Switch size="sm" aria-label="弹窗启用开关" disabled={effectiveReadOnly || undefined} checked={form.enabled} onCheckedChange={(checked) => setForm((p) => ({ ...p, enabled: checked }))} />
            </div>
            {editing && (
              <div className="sm:col-span-2 flex items-center justify-between text-caption tabular-nums text-[var(--cds-text-muted)] pt-1 border-t border-[var(--cds-border-subtle)]">
                <span>保存时携带 expected_revision 防止并发覆盖</span>
                <Mono>rev {editing.revision}</Mono>
              </div>
            )}
          </div>
        </DialogModal>
      </div>
  )
}
