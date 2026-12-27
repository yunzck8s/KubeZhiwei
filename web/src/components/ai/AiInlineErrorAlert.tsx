// 单框错误提示与跨 Provider 容灾切换条 (AiInlineErrorAlert) · Open Claude UI (CDS 2.0)
import type { AiProvider } from '../../api/ai'
import { CdsButton } from '../ui'
import { Select } from '../ui/select'
import { ProviderLogo } from './ProviderLogo'
import { formatQuotaDenyReason } from '../../features/zhiwei/settings/quotaUtils'

const ERROR_CODE_LABEL: Record<string, string> = {
  bff_error: '调用失败',
  provider_unavailable: '模型服务不可用',
  provider_auth_failed: '模型密钥鉴权失败',
  stream_error: '流式输出异常',
  output_truncated: '模型输出不完整',
  sidecar_error: '执行侧车异常',
  quota_exhausted: '可用额度已耗尽',
  timeout: '请求超时',
  legacy_session_readonly: '旧版只读会话',
  session_storage_failed: '会话存储失败',
  pi_disabled: 'Pi 引擎已紧急禁用',
  protocol_unsupported: '协议不支持',
  history_read_failed: '历史记录读取失败',
}

export function AiInlineErrorAlert({
  error,
  providers,
  providerId,
  switching,
  switchPid,
  onChangeSwitchPid,
  onStartSwitch,
  onConfirmSwitch,
  onCancelSwitch,
}: {
  error: { code: string; message: string }
  providers: AiProvider[]
  providerId: string
  switching: boolean
  switchPid: string
  onChangeSwitchPid: (pid: string) => void
  onStartSwitch: () => void
  onConfirmSwitch: () => void
  onCancelSwitch: () => void
}) {
  return (
    <div
      data-cds="AiInlineAlert"
      role="alert"
      style={{
        marginTop: 10,
        padding: '10px 14px',
        borderRadius: 8,
        background: 'var(--cds-tint-error)',
        borderLeft: '3px solid var(--cds-error)',
        display: 'flex',
        flexDirection: 'column',
        gap: 8,
      }}
    >
      <div style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-error)', lineHeight: 1.5 }}>
        {ERROR_CODE_LABEL[error.code] ?? (formatQuotaDenyReason(error.code) || '请求失败')}：
        {formatQuotaDenyReason(error.message) || error.message}
      </div>
      {(error.code === 'provider_unavailable' || error.code === 'provider_auth_failed') &&
        providers.length > 1 && (
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
            {switching ? (
              <>
                <div style={{ minWidth: 160 }}>
                  <Select
                    size="sm"
                    value={switchPid}
                    onValueChange={(v) => v !== null && onChangeSwitchPid(v)}
                    aria-label="切换到的供应商"
                    options={providers
                      .filter((p) => p.id !== providerId)
                      .map((p) => ({ value: p.id, label: p.name, icon: <ProviderLogo provider={p} size={14} /> }))}
                  />
                </div>
                <CdsButton
                  size="xs"
                  variant="primary"
                  style={{ fontSize: 12, boxShadow: 'none' }}
                  onClick={onConfirmSwitch}
                >
                  重发
                </CdsButton>
                <CdsButton size="xs" variant="secondary" style={{ fontSize: 12 }} onClick={onCancelSwitch}>
                  取消
                </CdsButton>
              </>
            ) : (
              <CdsButton size="xs" variant="secondary" style={{ fontSize: 12 }} onClick={onStartSwitch}>
                切换到其它供应商继续
              </CdsButton>
            )}
          </div>
        )}
    </div>
  )
}
