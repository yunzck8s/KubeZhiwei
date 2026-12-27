// 新增 / 编辑托管凭据弹窗。来自 595661a 的 views/Hosts.tsx 第 134-143 行（状态）、第 440-497 行（打开与保存）与第 1609-1722 行（弹窗 JSX）：
// antd 表单控件换成 shadcn，createHostCredential / updateHostCredential 请求体不变。
// 父级每次打开换一个 key，草稿从 cred 重新初始化；密码、私钥、口令在关闭时清空（手册 §六）。
import { useRef, useState } from 'react'
import { Upload } from 'lucide-react'
import { createHostCredential, updateHostCredential } from '../../api/hosts'
import type { HostCredential } from '../../api/hosts'
import { CdsButton, ConfirmationDialog, SegmentedControl } from '../../components/ui'
import { Input, PasswordInput } from '../../components/ui/input'
import { Textarea } from '../../components/ui/textarea'
import { useMessage } from '../../components/ui/use-message'
import { HostField } from '../../components/hosts/HostField'

const MONO_FONT = "'JetBrains Mono Variable', monospace"

export function CredentialDialog({
  open,
  cred,
  onClose,
  onChanged,
}: {
  open: boolean
  cred: HostCredential | null
  onClose: () => void
  onChanged: () => void
}) {
  const message = useMessage()
  const credKeyInputRef = useRef<HTMLInputElement | null>(null)
  const [cName, setCName] = useState<string>(cred?.name ?? '')
  const [cUsername, setCUsername] = useState<string>(cred ? cred.username || 'root' : 'root')
  const [cAuthType, setCAuthType] = useState<'password' | 'private_key'>(cred ? cred.auth_type || 'password' : 'password')
  const [cPassword, setCPassword] = useState<string>('')
  const [cPrivateKey, setCPrivateKey] = useState<string>('')
  const [cPassphrase, setCPassphrase] = useState<string>('')
  const [cDesc, setCDesc] = useState<string>(cred?.description ?? '')

  const close = () => {
    setCPassword('')
    setCPrivateKey('')
    setCPassphrase('')
    onClose()
  }

  const handleLoadPemFile = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    e.target.value = ''
    if (!file) return
    const reader = new FileReader()
    reader.onload = () => {
      if (typeof reader.result === 'string') {
        setCPrivateKey(reader.result)
        message.success(`已读取私钥文件 ${file.name}`)
      }
    }
    reader.readAsText(file)
  }

  const handleSaveCred = async () => {
    if (!cName.trim()) {
      message.warning('凭据名称不能为空')
      return
    }
    try {
      if (cred) {
        await updateHostCredential(cred.id, {
          name: cName.trim(),
          username: cUsername.trim() || 'root',
          auth_type: cAuthType,
          password: cPassword || undefined,
          private_key: cPrivateKey || undefined,
          passphrase: cPassphrase || undefined,
          description: cDesc.trim(),
        })
        message.success('已更新托管凭据')
      } else {
        await createHostCredential({
          name: cName.trim(),
          username: cUsername.trim() || 'root',
          auth_type: cAuthType,
          password: cPassword,
          private_key: cPrivateKey,
          passphrase: cPassphrase,
          description: cDesc.trim(),
        })
        message.success('已创建加密托管凭据')
      }
      close()
      onChanged()
    } catch (e) {
      message.error((e as Error).message)
    }
  }

  return (
    <ConfirmationDialog
      open={open}
      onClose={close}
      onConfirm={handleSaveCred}
      title={cred ? `编辑托管凭据 · ${cred.name}` : '新建 SSH 托管凭据'}
      description="密码与私钥均采用 AES-256-GCM 加密后持久化，API 与 AI 工具全程不返回任何明文"
      confirmLabel={cred ? '保存更新' : '创建凭据'}
      size="md"
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
        <div style={{ display: 'flex', gap: 10 }}>
          <HostField label="凭据名称 *" style={{ flex: 2 }}>
            <Input placeholder="如：K8s 生产节点统一 root 凭据" value={cName} onChange={(e) => setCName(e.target.value)} />
          </HostField>
          <HostField label="SSH 用户名 *" style={{ flex: 1 }}>
            <Input placeholder="root" value={cUsername} onChange={(e) => setCUsername(e.target.value)} />
          </HostField>
        </div>

        <div>
          <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)', display: 'block', marginBottom: 6 }}>认证方式</span>
          <SegmentedControl<'password' | 'private_key'>
            size="sm"
            value={cAuthType}
            onChange={(t) => setCAuthType(t)}
            options={[
              { value: 'password', label: 'SSH 密码认证 (Password)' },
              { value: 'private_key', label: 'SSH 私钥认证 (PEM / OpenSSH)' },
            ]}
          />
        </div>

        {cAuthType === 'password' ? (
          <HostField label={`SSH 密码 ${cred ? '（留空保持原密码不变）' : '*'}`}>
            <PasswordInput
              placeholder="输入 SSH 登录密码"
              autoComplete="new-password"
              value={cPassword}
              onChange={(e) => setCPassword(e.target.value)}
            />
          </HostField>
        ) : (
          <>
            <HostField
              label={`SSH 私钥 (PEM) ${cred ? '（留空保持原私钥不变）' : '*'}`}
              extra={
                <>
                  <input
                    ref={credKeyInputRef}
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
                    onClick={() => credKeyInputRef.current?.click()}
                  >
                    从本地上传 .pem / id_rsa 文件
                  </CdsButton>
                </>
              }
            >
              <Textarea
                rows={5}
                placeholder="-----BEGIN OPENSSH PRIVATE KEY----- ..."
                value={cPrivateKey}
                onChange={(e) => setCPrivateKey(e.target.value)}
                spellCheck={false}
                autoComplete="off"
                style={{ fontFamily: MONO_FONT, fontSize: 11 }}
              />
            </HostField>
            <HostField label="私钥口令 Passphrase（可选）">
              <PasswordInput
                placeholder="若私钥无口令保护请留空"
                autoComplete="new-password"
                value={cPassphrase}
                onChange={(e) => setCPassphrase(e.target.value)}
              />
            </HostField>
          </>
        )}

        <HostField label="用途备注（可选）">
          <Input placeholder="如：适用于 192.168.1.0/24 网段全部宿主机" value={cDesc} onChange={(e) => setCDesc(e.target.value)} />
        </HostField>
      </div>
    </ConfirmationDialog>
  )
}
