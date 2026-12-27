import { useId, useState } from 'react'
import type { ReactNode } from 'react'
import { Plug, Save } from 'lucide-react'
import { testClusterRegistry, updateClusterRegistry } from '../../api/market'
import type { ClusterRegistryView, MarketRegistryType, RegistryTestResult } from '../../api/market'
import { CdsButton, CdsMetaGrid, ReadonlyDisabled, WriteOnly } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Input, PasswordInput } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { Sheet, SheetBody, SheetContent, SheetFooter, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { Switch } from '../../components/ui/switch'
import { Text } from '../../components/ui/typography'
import { useMessage } from '../../components/ui/use-message'
import { canKeepExistingRegistryPassword, validateRegistryResolveIP } from '../../lib/marketModel'

export interface MarketRegistryDrawerProps {
  open: boolean
  cluster: string
  registry: ClusterRegistryView | null
  loading?: boolean
  onClose: () => void
  onSaved: (next: ClusterRegistryView) => void
}

interface RegistryFormState {
  registry_type: MarketRegistryType | string
  push_endpoint: string
  pull_registry: string
  resolve_ip: string
  insecure_http: boolean
  project_prefix: string
  username: string
  password: string
  keep_existing_password: boolean
}

const REGISTRY_TYPE_OPTIONS = [
  { value: 'harbor', label: 'Harbor (带 Token / 项目自动建库)' },
  { value: 'zot', label: 'Zot OCI Registry (集群内 middle/zot)' },
  { value: 'docker_registry', label: 'Docker Registry v2 (30500 / 内置)' },
]

function toFormState(reg: ClusterRegistryView | null): RegistryFormState {
  return {
    registry_type: reg?.registry_type || 'harbor',
    push_endpoint: reg?.push_endpoint || '',
    pull_registry: reg?.pull_registry || '',
    resolve_ip: reg?.resolve_ip || '',
    insecure_http: reg?.insecure_http ?? true,
    project_prefix: reg?.project_prefix || 'library',
    username: reg?.username || '',
    password: '',
    keep_existing_password: reg?.has_password ?? false,
  }
}

function FieldBlock({ id, label, children }: { id: string; label: ReactNode; children: ReactNode }) {
  return (
    <div>
      <label htmlFor={id} className="mb-1 block text-footnote font-medium text-[var(--cds-text-secondary)]">
        {label}
      </label>
      {children}
    </div>
  )
}

export function MarketRegistryDrawer({
  open,
  cluster,
  registry,
  loading,
  onClose,
  onSaved,
}: MarketRegistryDrawerProps) {
  const message = useMessage()
  const uid = useId()
  const ids = {
    type: `${uid}-type`,
    push: `${uid}-push`,
    pull: `${uid}-pull`,
    ip: `${uid}-ip`,
    ipErr: `${uid}-ip-err`,
    prefix: `${uid}-prefix`,
    insecure: `${uid}-insecure`,
    user: `${uid}-user`,
    pw: `${uid}-pw`,
    keepPw: `${uid}-keep`,
  }
  const syncKey = `${open ? '1' : '0'}:${cluster}:${registry?.push_endpoint ?? ''}:${registry?.pull_registry ?? ''}:${registry?.resolve_ip ?? ''}:${registry?.username ?? ''}:${registry?.registry_type ?? ''}:${registry?.insecure_http ? '1' : '0'}:${registry?.has_password ? '1' : '0'}`
  const [prevSyncKey, setPrevSyncKey] = useState(syncKey)
  const [form, setForm] = useState<RegistryFormState>(() => toFormState(registry))
  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState(false)
  const [testResult, setTestResult] = useState<RegistryTestResult | null>(null)

  if (prevSyncKey !== syncKey) {
    setPrevSyncKey(syncKey)
    setForm(toFormState(registry))
    setTestResult(null)
  }

  const canKeepPassword = canKeepExistingRegistryPassword(registry, form)
  const credentialsChanged = Boolean(registry?.has_password && !canKeepPassword)
  const resolveIpError = validateRegistryResolveIP(form.resolve_ip)

  function updateForm(patch: Partial<RegistryFormState>) {
    setForm((prev) => {
      const next = { ...prev, ...patch }
      if (prev.keep_existing_password && !canKeepExistingRegistryPassword(registry, next)) {
        next.keep_existing_password = false
      }
      return next
    })
  }

  function validateForm(requirePull: boolean): string | null {
    if (!form.push_endpoint.trim()) {
      return '请填写推送端点 (Push Endpoint)'
    }
    if (requirePull && !form.pull_registry.trim()) {
      return '请填写推送地址与拉取仓库地址'
    }
    if (resolveIpError) {
      return resolveIpError
    }
    if (credentialsChanged && form.keep_existing_password) {
      return '修改推送端点、拉取地址、定向 IP 或用户名后必须重新输入密码'
    }
    return null
  }

  async function handleTest() {
    const errMsg = validateForm(false)
    if (errMsg) {
      message.warning(errMsg)
      return
    }
    const keepExisting = canKeepPassword && form.keep_existing_password
    setTesting(true)
    setTestResult(null)
    try {
      const res = await testClusterRegistry({
        cluster: cluster || undefined,
        registry_type: form.registry_type,
        push_endpoint: form.push_endpoint.trim(),
        pull_registry: form.pull_registry.trim(),
        resolve_ip: form.resolve_ip.trim() || undefined,
        insecure_http: form.insecure_http,
        username: form.username.trim() || undefined,
        password: keepExisting ? undefined : form.password || undefined,
        keep_existing_password: keepExisting,
        project_prefix: form.project_prefix.trim() || undefined,
      })
      setTestResult(res)
      if (res.ok) message.success(`连接成功 (${res.latency_ms} ms)`)
      else message.warning(res.detail || '仓库连通性探测失败')
    } catch (e) {
      const msg = (e as Error).message || '探测失败'
      setTestResult({
        ok: false,
        latency_ms: 0,
        registry_type: form.registry_type,
        detail: msg,
      })
      message.error(msg)
    } finally {
      setTesting(false)
    }
  }

  async function handleSave() {
    const errMsg = validateForm(true)
    if (errMsg) {
      message.warning(errMsg)
      return
    }
    const keepExisting = canKeepPassword && form.keep_existing_password
    setSaving(true)
    try {
      const saved = await updateClusterRegistry({
        cluster: cluster || undefined,
        registry_type: form.registry_type,
        push_endpoint: form.push_endpoint.trim(),
        pull_registry: form.pull_registry.trim(),
        resolve_ip: form.resolve_ip.trim() || undefined,
        insecure_http: form.insecure_http,
        username: form.username.trim() || undefined,
        password: keepExisting ? undefined : form.password || undefined,
        keep_existing_password: keepExisting,
        project_prefix: form.project_prefix.trim() || undefined,
      })
      message.success('集群镜像仓库配置已保存')
      onSaved(saved)
    } catch (e) {
      message.error((e as Error).message || '保存失败')
    } finally {
      setSaving(false)
    }
  }

  return (
    <Sheet open={open} onOpenChange={(next) => !next && onClose()}>
      <SheetContent width={736}>
        <SheetHeader>
          <SheetTitle>
            <span className="flex items-center gap-2">
              <span>集群镜像仓库配置</span>
              {cluster && <Tag tone="info">{cluster}</Tag>}
              {registry?.auto_detected && <Tag tone="interact">自动探测</Tag>}
            </span>
          </SheetTitle>
        </SheetHeader>
        <SheetBody>
          <div className="flex flex-col gap-4">
            {registry && (
              <CdsMetaGrid
                size="sm"
                columns={2}
                items={[
                  { key: 'cluster', label: '目标集群', value: registry.cluster || cluster || '默认集群', mono: true },
                  {
                    key: 'source',
                    label: '识别来源',
                    value: registry.auto_detected ? `自动探测 (${registry.source || 'auto'})` : `手动配置 (${registry.source || 'db'})`,
                  },
                  { key: 'type', label: '仓库类型', value: registry.registry_type || '—', mono: true },
                  { key: 'resolve_ip', label: '主机解析 IP', value: registry.resolve_ip || 'DNS 直连', mono: true },
                ]}
              />
            )}

            {loading && !registry && <Alert tone="info" showIcon title="正在自动探测集群关联镜像仓库…" />}

            {testResult && (
              <Alert
                tone={testResult.ok ? 'success' : 'error'}
                showIcon
                title={
                  testResult.ok
                    ? `探测通过 · ${testResult.registry_type} · ${testResult.latency_ms} ms${testResult.resolved_ip ? ` · IP ${testResult.resolved_ip}` : ''}`
                    : `探测失败 · ${testResult.registry_type}`
                }
                description={testResult.detail}
              />
            )}

            <ReadonlyDisabled perm="market.write" scopeLevel="platform">
              <div className="flex flex-col gap-3">
                <FieldBlock id={ids.type} label="仓库类型">
                  <Select
                    id={ids.type}
                    value={form.registry_type}
                    onValueChange={(v) => v && setForm((prev) => ({ ...prev, registry_type: v }))}
                    options={REGISTRY_TYPE_OPTIONS}
                  />
                </FieldBlock>

                <FieldBlock id={ids.push} label="推送端点 (Push Endpoint)">
                  <Input
                    id={ids.push}
                    value={form.push_endpoint}
                    onChange={(e) => updateForm({ push_endpoint: e.target.value })}
                    placeholder="如 harbor.example.com 或 http://10.96.x.x:5000"
                  />
                </FieldBlock>

                <FieldBlock id={ids.pull} label="集群拉取地址 (Pull Registry，写入 Helm values)">
                  <Input
                    id={ids.pull}
                    value={form.pull_registry}
                    onChange={(e) => updateForm({ pull_registry: e.target.value })}
                    placeholder="如 harbor.example.com 或 10.0.0.11:30500"
                  />
                </FieldBlock>

                <div className="flex flex-wrap items-start gap-3">
                  <div className="min-w-0 flex-[1_1_200px]">
                    <FieldBlock id={ids.ip} label="定向解析 IP (可选，绕过 CoreDNS 查 /etc/hosts)">
                      <Input
                        id={ids.ip}
                        status={resolveIpError ? 'error' : undefined}
                        aria-describedby={resolveIpError ? ids.ipErr : undefined}
                        value={form.resolve_ip}
                        onChange={(e) => updateForm({ resolve_ip: e.target.value })}
                        placeholder="如 192.168.1.101"
                      />
                    </FieldBlock>
                    {resolveIpError && (
                      <div id={ids.ipErr} className="mt-1 text-caption text-[var(--cds-error)]">
                        {resolveIpError}
                      </div>
                    )}
                  </div>
                  <div className="min-w-0 flex-[1_1_180px]">
                    <FieldBlock id={ids.prefix} label="默认项目前缀 (Project Prefix)">
                      <Input
                        id={ids.prefix}
                        value={form.project_prefix}
                        onChange={(e) => updateForm({ project_prefix: e.target.value })}
                        placeholder="如 library / middle"
                      />
                    </FieldBlock>
                  </div>
                </div>

                <div className="flex items-center justify-between gap-3 py-1.5">
                  <div>
                    <div id={ids.insecure} className="text-body text-[var(--cds-text-primary)]">
                      允许非加密 HTTP / 自签名 TLS
                    </div>
                    <Text type="secondary" size="footnote">
                      {form.push_endpoint.trim().toLowerCase().startsWith('http://')
                        ? '当前端点使用明文 HTTP，后端将自动按非加密方式探测与推送'
                        : form.insecure_http
                          ? '内网私有 Harbor / NodePort 仓库通常需开启此项（跳过 TLS 证书校验）'
                          : '将严格校验 HTTPS 服务端 TLS 证书链'}
                    </Text>
                  </div>
                  <Switch
                    aria-labelledby={ids.insecure}
                    checked={form.insecure_http}
                    onCheckedChange={(v) => updateForm({ insecure_http: v })}
                  />
                </div>

                <div className="flex flex-wrap items-start gap-3">
                  <div className="min-w-0 flex-[1_1_200px]">
                    <FieldBlock id={ids.user} label="认证用户名">
                      <Input
                        id={ids.user}
                        value={form.username}
                        onChange={(e) => updateForm({ username: e.target.value })}
                        placeholder="如 admin（匿名仓库可留空）"
                      />
                    </FieldBlock>
                  </div>
                  <div className="min-w-0 flex-[1_1_220px]">
                    <div className="mb-1 flex items-center justify-between">
                      <label htmlFor={ids.pw} className="text-footnote font-medium text-[var(--cds-text-secondary)]">
                        访问密码 / Token
                      </label>
                      {registry?.has_password && (
                        <div className="flex items-center gap-1.5">
                          <span id={ids.keepPw} className="text-caption text-[var(--cds-text-tertiary)]">
                            保留已存密码
                          </span>
                          <Switch
                            size="sm"
                            aria-labelledby={ids.keepPw}
                            checked={form.keep_existing_password}
                            disabled={credentialsChanged || undefined}
                            onCheckedChange={(v) => updateForm({ keep_existing_password: v })}
                          />
                        </div>
                      )}
                    </div>
                    <PasswordInput
                      id={ids.pw}
                      autoComplete="new-password"
                      spellCheck={false}
                      value={form.password}
                      disabled={form.keep_existing_password || undefined}
                      onChange={(e) => updateForm({ password: e.target.value })}
                      placeholder={form.keep_existing_password ? '已加密保存（AES-256-GCM）' : '输入新密码或留空'}
                    />
                    {credentialsChanged && (
                      <div className="mt-1 text-caption text-[var(--cds-warning)]">
                        检测到端点、拉取地址、定向 IP 或用户名已变更，出于凭据安全策略须重新输入访问密码（或清空留空以匿名连接）。
                      </div>
                    )}
                  </div>
                </div>
              </div>
            </ReadonlyDisabled>
          </div>
        </SheetBody>
        <SheetFooter className="justify-between">
          <div>
            <WriteOnly perm="market.write" scopeLevel="platform">
              <CdsButton icon={<Plug size={14} aria-hidden="true" />} loading={testing} onClick={() => void handleTest()}>
                测试连通性
              </CdsButton>
            </WriteOnly>
          </div>
          <div className="flex gap-2">
            <CdsButton onClick={onClose}>关闭</CdsButton>
            <WriteOnly perm="market.write" scopeLevel="platform">
              <CdsButton variant="primary" icon={<Save size={14} aria-hidden="true" />} loading={saving} onClick={() => void handleSave()}>
                保存配置
              </CdsButton>
            </WriteOnly>
          </div>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  )
}
