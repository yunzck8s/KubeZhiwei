// 新增 / 编辑 / 复制主机弹窗。来自 595661a 的 views/Hosts.tsx 第 105-124 行（弹窗状态）、143-155 行（读 pem 文件）、
// 259-364 行（openHostModal / 测试连通 / 保存）与第 1307-1534 行（弹窗 JSX）：antd 表单控件换成 shadcn，
// 请求体（buildHostSavePayload / testHostConnection / createHost / updateHost / probeHost）与处理逻辑不变。
// 父级每次打开换一个 key，草稿从 host / mode 重新初始化；密码、私钥、口令在关闭时清空（手册 §六）。
import { useEffect, useRef, useState } from 'react'
import { Upload } from 'lucide-react'
import { createHost, probeHost, testHostConnection, updateHost } from '../../api/hosts'
import type { HostAsset, HostCredential, HostSystemInfo } from '../../api/hosts'
import { CdsButton, ConfirmationDialog, SegmentedControl } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Input, PasswordInput } from '../../components/ui/input'
import { NumberInput } from '../../components/ui/number-input'
import { Select } from '../../components/ui/select'
import { Textarea } from '../../components/ui/textarea'
import { useMessage } from '../../components/ui/use-message'
import { HostField } from '../../components/hosts/HostField'
import { buildHostFormDraft, buildHostSavePayload, canInheritHostSecret } from '../../lib/hostClone'
import type { HostModalMode } from '../../lib/hostClone'

const MONO_FONT = "'JetBrains Mono Variable', monospace"

export function HostFormDialog({
  open,
  mode,
  host,
  creds,
  onClose,
  onChanged,
}: {
  open: boolean
  mode: HostModalMode
  host?: HostAsset
  creds: HostCredential[]
  onClose: () => void
  onChanged: () => void
}) {
  const message = useMessage()
  const hostKeyInputRef = useRef<HTMLInputElement | null>(null)
  const hostIpInputRef = useRef<HTMLInputElement | null>(null)

  const editingHost = mode === 'edit' && host ? host : null
  const cloningHost = mode === 'clone' && host ? host : null
  const [draft] = useState(() => buildHostFormDraft(mode, host, creds))

  const [hName, setHName] = useState<string>(draft.name)
  const [hIp, setHIp] = useState<string>(draft.ip)
  const [hPort, setHPort] = useState<number>(draft.port)
  const [hGroup, setHGroup] = useState<string>(draft.group)
  const [hTags, setHTags] = useState<string>(draft.tags)
  const [hClusterName, setHClusterName] = useState<string>(draft.clusterName ?? '')
  const [hSensitivity, setHSensitivity] = useState<'standard' | 'control_plane'>(draft.sensitivity ?? 'standard')
  const [hReadonlyCredId, setHReadonlyCredId] = useState<string>(draft.readonlyCredentialId ?? '')
  const [hDesc, setHDesc] = useState<string>(draft.description)
  const [hAuthMode, setHAuthMode] = useState<'credential' | 'inline'>(draft.authMode)
  const [hCredId, setHCredId] = useState<string>(draft.credentialId)
  const [hUsername, setHUsername] = useState<string>(draft.username)
  const [hAuthType, setHAuthType] = useState<'password' | 'private_key'>(draft.authType)
  const [hPassword, setHPassword] = useState<string>('')
  const [hPrivateKey, setHPrivateKey] = useState<string>('')
  const [hPassphrase, setHPassphrase] = useState<string>('')
  const [testingConn, setTestingConn] = useState<boolean>(false)
  const [savingHost, setSavingHost] = useState<boolean>(false)
  const [testResult, setTestResult] = useState<{ latency_ms: number; system_info: HostSystemInfo } | null>(null)

  // 复制新增：打开后把焦点放到 IP 输入框（原 openHostModal 里的 setTimeout 60ms）
  useEffect(() => {
    if (mode !== 'clone') return
    const timer = window.setTimeout(() => hostIpInputRef.current?.focus(), 60)
    return () => window.clearTimeout(timer)
  }, [mode])

  // 关闭时清空密码 / 私钥 / 口令，不让它们留在已关闭弹窗的 state 里
  const close = () => {
    setHPassword('')
    setHPrivateKey('')
    setHPassphrase('')
    onClose()
  }

  const handleLoadPemFile = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    e.target.value = ''
    if (!file) return
    const reader = new FileReader()
    reader.onload = () => {
      if (typeof reader.result === 'string') {
        setHPrivateKey(reader.result)
        message.success(`已读取私钥文件 ${file.name}`)
      }
    }
    reader.readAsText(file)
  }

  const handleTestHostConnection = async () => {
    if (!hIp.trim()) {
      message.warning('请先填写主机 IP 地址')
      return
    }
    setTestingConn(true)
    setTestResult(null)
    try {
      const res = await testHostConnection({
        host_id: editingHost?.id ?? cloningHost?.id,
        ip: hIp.trim(),
        port: hPort || 22,
        auth_mode: hAuthMode,
        credential_id: hAuthMode === 'credential' ? hCredId : undefined,
        username: hAuthMode === 'inline' ? hUsername.trim() : undefined,
        auth_type: hAuthMode === 'inline' ? hAuthType : undefined,
        password: hAuthMode === 'inline' ? hPassword : undefined,
        private_key: hAuthMode === 'inline' ? hPrivateKey : undefined,
        passphrase: hAuthMode === 'inline' ? hPassphrase : undefined,
      })
      setTestResult(res)
      if (!hName.trim() && res.system_info?.hostname) {
        setHName(res.system_info.hostname)
      }
      message.success(`SSH 握手与探测成功 (${res.latency_ms} ms)`)
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setTestingConn(false)
    }
  }

  const handleSaveHost = async (keepOpenForNextClone = false) => {
    if (savingHost) return
    if (!hIp.trim()) {
      message.warning('主机 IP 不能为空')
      return
    }
    const payload = buildHostSavePayload({
      name: hName,
      ip: hIp,
      port: hPort,
      group: hGroup,
      tags: hTags,
      description: hDesc,
      clusterName: hClusterName,
      sensitivity: hSensitivity,
      readonlyCredentialId: hReadonlyCredId,
      authMode: hAuthMode,
      credentialId: hCredId,
      username: hUsername,
      authType: hAuthType,
      password: hPassword,
      privateKey: hPrivateKey,
      passphrase: hPassphrase,
      editingHostId: editingHost?.id,
      cloningHostId: cloningHost?.id,
    })
    setSavingHost(true)
    try {
      if (editingHost) {
        await updateHost(editingHost.id, payload)
        message.success('已更新主机配置')
      } else {
        const created = await createHost(payload)
        message.success(keepOpenForNextClone === true ? '已添加主机，可继续输入下一台 IP' : '已添加主机，正在后台探测系统指纹…')
        void probeHost(created.id).then(() => onChanged()).catch(() => onChanged())
      }
      if (keepOpenForNextClone === true && !editingHost) {
        setHIp('')
        setHName('')
        setTestResult(null)
        onChanged()
        window.setTimeout(() => hostIpInputRef.current?.focus(), 60)
        return
      }
      close()
      onChanged()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSavingHost(false)
    }
  }

  const secretHint = (kind: '密码' | '私钥') =>
    editingHost
      ? `（留空保持原${kind}不变）`
      : canInheritHostSecret(editingHost, cloningHost, hAuthMode)
        ? `（留空沿用源主机${kind}）`
        : '*'

  return (
    <ConfirmationDialog
      open={open}
      onClose={close}
      onConfirm={() => handleSaveHost(false)}
      title={
        editingHost
          ? `编辑主机 · ${editingHost.name}`
          : cloningHost
            ? `复制新增主机 · 继承 ${cloningHost.name} (${cloningHost.ip})`
            : '新增纳管主机'
      }
      description={
        cloningHost
          ? '已沿用源主机的端口、分组、标签与 SSH 认证配置；只需填写新 IP（密码/私钥留空即安全继承源主机凭据）'
          : '支持关联凭据库或配置单机独立 SSH 凭据；保存前可点击「测试 SSH 连通性」实时验证并采集系统指纹'
      }
      confirmLabel={editingHost ? '保存修改' : '确认添加'}
      confirmLoading={savingHost}
      size="lg"
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
        <div style={{ display: 'flex', gap: 10 }}>
          <HostField label="主机名称（留空默认取 IP 或探测到的 Hostname）" style={{ flex: 2 }}>
            <Input placeholder="如：node-prod-01" value={hName} onChange={(e) => setHName(e.target.value)} />
          </HostField>
          <HostField label="IP 地址 / 域名 *" style={{ flex: 2 }}>
            <Input
              ref={hostIpInputRef}
              placeholder="如：10.0.0.11"
              value={hIp}
              onChange={(e) => setHIp(e.target.value)}
              style={{ fontFamily: MONO_FONT }}
            />
          </HostField>
          <HostField label="SSH 端口" style={{ width: 100 }}>
            <NumberInput min={1} max={65535} value={hPort} onChange={(v) => setHPort(Number(v) || 22)} />
          </HostField>
        </div>

        <div style={{ display: 'flex', gap: 10 }}>
          <HostField label="所属分组" style={{ flex: 1 }}>
            <Input placeholder="K8s 节点 / 中间件宿主 / 生产环境" value={hGroup} onChange={(e) => setHGroup(e.target.value)} />
          </HostField>
          <HostField label="标签（多个用英文逗号分隔）" style={{ flex: 1 }}>
            <Input placeholder="master, etcd, gpu" value={hTags} onChange={(e) => setHTags(e.target.value)} />
          </HostField>
        </div>

        <div style={{ display: 'flex', gap: 10 }}>
          <HostField label="所属 K8s 集群（可选，用于主机作用域授权）" style={{ flex: 1 }}>
            <Input placeholder="如：prod / c1" value={hClusterName} onChange={(e) => setHClusterName(e.target.value)} />
          </HostField>
          <HostField label="敏感等级" style={{ flex: 1 }}>
            <Select<'standard' | 'control_plane'>
              aria-label="主机敏感等级"
              value={hSensitivity}
              onValueChange={(v) => v && setHSensitivity(v)}
              options={[
                { value: 'standard', label: '常规主机 (standard)' },
                { value: 'control_plane', label: '控制面节点 (control_plane)' },
              ]}
            />
          </HostField>
          <HostField label="Tier 0 只读诊断凭据（可选）" style={{ flex: 1 }}>
            <Select
              allowClear
              aria-label="只读诊断凭据"
              placeholder="默认沿用主凭据"
              value={hReadonlyCredId || null}
              onValueChange={(v) => setHReadonlyCredId(v ?? '')}
              options={creds.map((c) => ({
                value: c.id,
                label: `${c.name} (${c.username})`,
              }))}
            />
          </HostField>
        </div>

        <div>
          <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)', display: 'block', marginBottom: 6 }}>SSH 认证凭据来源</span>
          <SegmentedControl<'credential' | 'inline'>
            size="sm"
            value={hAuthMode}
            onChange={(m) => setHAuthMode(m)}
            options={[
              { value: 'credential', label: '引用托管凭据库（推荐）' },
              { value: 'inline', label: '单机独立账号密码 / 私钥' },
            ]}
          />
        </div>

        {hAuthMode === 'credential' ? (
          <HostField label="选择托管凭据">
            <Select
              placeholder="请选择已创建的托管凭据"
              value={hCredId || null}
              onValueChange={(v) => setHCredId(v ?? '')}
              options={creds.map((c) => ({
                value: c.id,
                label: `${c.name} (${c.username} · ${c.auth_type === 'private_key' ? 'SSH 私钥' : '密码'})`,
              }))}
            />
          </HostField>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            <div style={{ display: 'flex', gap: 10 }}>
              <HostField label="SSH 用户名" style={{ flex: 1 }}>
                <Input value={hUsername} onChange={(e) => setHUsername(e.target.value)} placeholder="root" />
              </HostField>
              <HostField label="认证类型" style={{ flex: 1 }}>
                <Select<'password' | 'private_key'>
                  value={hAuthType}
                  onValueChange={(v) => v && setHAuthType(v)}
                  options={[
                    { value: 'password', label: '密码认证 (Password)' },
                    { value: 'private_key', label: 'SSH 私钥认证 (PEM)' },
                  ]}
                />
              </HostField>
            </div>
            {hAuthType === 'password' ? (
              <HostField label={`SSH 登录密码 ${secretHint('密码')}`}>
                <PasswordInput
                  value={hPassword}
                  onChange={(e) => setHPassword(e.target.value)}
                  autoComplete="new-password"
                  placeholder="输入远程主机登录密码（AES-256-GCM 加密存储）"
                />
              </HostField>
            ) : (
              <>
                <HostField
                  label={`SSH 私钥内容 (PEM) ${secretHint('私钥')}`}
                  extra={
                    <>
                      <input
                        ref={hostKeyInputRef}
                        type="file"
                        accept=".pem,.key,.pub,*/*"
                        aria-label="选择私钥文件"
                        tabIndex={-1}
                        style={{ display: 'none' }}
                        onChange={handleLoadPemFile}
                      />
                      <CdsButton
                        size="xs"
                        variant="link"
                        icon={<Upload size={14} aria-hidden="true" />}
                        onClick={() => hostKeyInputRef.current?.click()}
                      >
                        从本地上传 .pem / id_rsa 文件
                      </CdsButton>
                    </>
                  }
                >
                  <Textarea
                    rows={4}
                    value={hPrivateKey}
                    onChange={(e) => setHPrivateKey(e.target.value)}
                    spellCheck={false}
                    autoComplete="off"
                    placeholder="-----BEGIN OPENSSH PRIVATE KEY----- ..."
                    style={{ fontFamily: MONO_FONT, fontSize: 11 }}
                  />
                </HostField>
                <HostField label="私钥口令 Passphrase（可选）">
                  <PasswordInput
                    value={hPassphrase}
                    onChange={(e) => setHPassphrase(e.target.value)}
                    autoComplete="new-password"
                    placeholder="若私钥无加密口令请留空"
                  />
                </HostField>
              </>
            )}
          </div>
        )}

        <HostField label="备注说明（可选）">
          <Input placeholder="如：ClickHouse 与对象存储所在宿主机" value={hDesc} onChange={(e) => setHDesc(e.target.value)} />
        </HostField>

        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: 8 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
            <CdsButton size="sm" variant="secondary" loading={testingConn} onClick={() => void handleTestHostConnection()}>
              测试 SSH 连通性并探测系统
            </CdsButton>
            {cloningHost && !editingHost && (
              <CdsButton size="sm" variant="secondary" loading={savingHost} onClick={() => void handleSaveHost(true)}>
                保存并继续复制
              </CdsButton>
            )}
          </div>
          {testResult && (
            <Badge tone="success">
              连通成功 ({testResult.latency_ms}ms) · {testResult.system_info.os_name || 'Linux'}{' '}
              {testResult.system_info.cpu_cores ? `· ${testResult.system_info.cpu_cores}C` : ''}
            </Badge>
          )}
        </div>
      </div>
    </ConfirmationDialog>
  )
}
