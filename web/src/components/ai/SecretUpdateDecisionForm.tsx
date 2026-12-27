// Secret 带外（OOB）安全填报表单 (SecretUpdateDecisionForm) - CDS 2.0
// 明文密码/证书仅经 /api/agent/k8s/secret-changes/:ticketId/commit 直写集群并换取一次性 ticket_id，
// 提交成功瞬间立即从 React 内存清空明文，绝不经过大模型上下文、Sidecar 或审计日志。
import { useEffect, useMemo, useRef, useState } from 'react'
import { Plus, Trash2 } from 'lucide-react'
import {
  commitSecretChange,
  prepareSecretChange,
  type PrepareSecretChangeResponse,
} from '../../api/ai'
import { isSystemProtectedNamespace } from '../../lib/remediation'
import { CdsButton, Spinner, StatusDot } from '../ui'
import { Input, PasswordInput } from '../ui/input'
import { Textarea } from '../ui/textarea'

const MONO = 'var(--cds-font-mono)'
const VALID_SECRET_KEY_RE = /^[-._a-zA-Z0-9]+$/

interface SecretFieldRow {
  id: string
  key: string
  value: string
  multiline: boolean
  fromRequest: boolean
}

export interface SecretUpdateDecisionFormProps {
  sessionId: string
  turnId?: string
  toolUseId: string
  input: unknown
  disabled?: boolean
  onCommitted: (ticketId: string) => Promise<void> | void
  onDeny?: () => void
}

function asRecord(v: unknown): Record<string, unknown> {
  return v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : {}
}

function readStr(rec: Record<string, unknown>, key: string): string {
  const val = rec[key]
  return typeof val === 'string' ? val.trim() : ''
}

function readStrArray(rec: Record<string, unknown>, key: string): string[] {
  const val = rec[key]
  if (!Array.isArray(val)) return []
  const out: string[] = []
  for (const item of val) {
    if (typeof item === 'string' && item.trim() && !out.includes(item.trim())) {
      out.push(item.trim())
    }
  }
  return out
}

function isLikelyMultilineKey(key: string, formatHint: string): boolean {
  if (/^(multiline|aws_ini|ini|yaml|yml|json|pem|cert|properties|toml|xml)$/i.test(formatHint.trim())) {
    return true
  }
  return /\.(pem|crt|cer|key|yaml|yml|json|conf|ini|properties|toml|xml)$/i.test(key.trim())
}

export function SecretUpdateDecisionForm({
  sessionId,
  turnId,
  toolUseId,
  input,
  disabled = false,
  onCommitted,
}: SecretUpdateDecisionFormProps) {
  const parsed = useMemo(() => {
    const rec = asRecord(input)
    return {
      cluster: readStr(rec, 'cluster'),
      namespace: readStr(rec, 'namespace'),
      name: readStr(rec, 'name'),
      keys: readStrArray(rec, 'keys'),
      formatHint: readStr(rec, 'format_hint'),
      createIfMissing: rec.create_if_missing === true,
      reason: readStr(rec, 'reason'),
    }
  }, [input])

  const rowIdSeq = useRef(0)
  const nextRowId = () => `secret-row-${++rowIdSeq.current}`

  const normalizedTurnId = (turnId ?? '').trim()
  const missingTargetError =
    !sessionId || !toolUseId || !normalizedTurnId || !parsed.namespace || !parsed.name
      ? !normalizedTurnId
        ? '缺少目标回合标识（turn_id），无法创建安全填报凭证。'
        : '缺少 namespace 或 Secret 名称，无法创建安全填报凭证。'
      : null

  const [prepLoading, setPrepLoading] = useState(!missingTargetError)
  const [prepError, setPrepError] = useState<string | null>(missingTargetError)
  const [retrySeq, setRetrySeq] = useState(0)
  const [ticket, setTicket] = useState<PrepareSecretChangeResponse | null>(null)
  const [rows, setRows] = useState<SecretFieldRow[]>([])
  const [deleteKeys, setDeleteKeys] = useState<string[]>([])
  const [newKeyName, setNewKeyName] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const [submitError, setSubmitError] = useState<string | null>(null)
  const [committedTicketId, setCommittedTicketId] = useState<string | null>(null)

  useEffect(() => {
    return () => {
      setRows([])
    }
  }, [])

  useEffect(() => {
    if (missingTargetError) return
    let cancelled = false

    prepareSecretChange({
      session_id: sessionId,
      turn_id: normalizedTurnId,
      tool_use_id: toolUseId,
      ...(parsed.cluster ? { cluster: parsed.cluster } : {}),
      namespace: parsed.namespace,
      name: parsed.name,
      keys: parsed.keys,
      ...(parsed.formatHint ? { format_hint: parsed.formatHint } : {}),
      create_if_missing: parsed.createIfMissing,
      ...(parsed.reason ? { reason: parsed.reason } : {}),
    })
      .then((res) => {
        if (cancelled) return
        setTicket(res)
        setPrepError(null)
        setSubmitError(null)
        setCommittedTicketId(null)
        setDeleteKeys([])
        const seedKeys = res.requested_keys?.length ? res.requested_keys : parsed.keys
        const hint = res.format_hint || parsed.formatHint
        if (seedKeys.length > 0) {
          setRows(
            seedKeys.map((k) => ({
              id: nextRowId(),
              key: k,
              value: '',
              multiline: isLikelyMultilineKey(k, hint),
              fromRequest: true,
            })),
          )
        } else {
          setRows([
            {
              id: nextRowId(),
              key: '',
              value: '',
              multiline: isLikelyMultilineKey('', hint),
              fromRequest: false,
            },
          ])
        }
      })
      .catch((e: Error) => {
        if (!cancelled) setPrepError(e.message)
      })
      .finally(() => {
        if (!cancelled) setPrepLoading(false)
      })

    return () => {
      cancelled = true
    }
  }, [missingTargetError, normalizedTurnId, sessionId, toolUseId, parsed, retrySeq])

  const addKeyRow = (presetKey = '') => {
    const k = presetKey.trim()
    if (k && rows.some((r) => r.key.trim() === k)) {
      setNewKeyName('')
      return
    }
    const hint = ticket?.format_hint || parsed.formatHint
    setRows((prev) => [
      ...prev,
      {
        id: nextRowId(),
        key: k,
        value: '',
        multiline: isLikelyMultilineKey(k, hint),
        fromRequest: false,
      },
    ])
    if (k) {
      setDeleteKeys((prev) => prev.filter((d) => d !== k))
      setNewKeyName('')
    }
  }

  const toggleDeleteExistingKey = (keyName: string) => {
    setDeleteKeys((prev) =>
      prev.includes(keyName) ? prev.filter((k) => k !== keyName) : [...prev, keyName],
    )
    setRows((prev) => prev.filter((r) => r.key.trim() !== keyName))
  }

  const handleCommitAndConfirm = async () => {
    if (submitting || disabled || !normalizedTurnId) return
    setSubmitError(null)

    if (committedTicketId) {
      setSubmitting(true)
      try {
        await onCommitted(committedTicketId)
      } catch (e) {
        setSubmitError((e as Error).message)
      } finally {
        setSubmitting(false)
      }
      return
    }

    if (!ticket) return
    const values: Record<string, string> = {}
    for (const row of rows) {
      const k = row.key.trim()
      if (!k && !row.value) continue
      if (!k) {
        setSubmitError('存在未填写键名的值条目，请补充键名或移除该行。')
        return
      }
      if (!VALID_SECRET_KEY_RE.test(k)) {
        setSubmitError(`键名「${k}」格式无效，仅允许字母、数字、点、短横线与下划线。`)
        return
      }
      if (row.value.length === 0) continue
      if (deleteKeys.includes(k)) {
        setSubmitError(`键名「${k}」同时处于写入与删除列表，请二选一。`)
        return
      }
      values[k] = row.value
    }

    const updateCount = Object.keys(values).length
    if (updateCount === 0 && deleteKeys.length === 0) {
      setSubmitError('请至少为 1 个键填写明文值，或勾选要删除的现有键。')
      return
    }

    setSubmitting(true)
    try {
      const res = await commitSecretChange(ticket.ticket_id, {
        turn_id: normalizedTurnId,
        values,
        ...(deleteKeys.length > 0 ? { delete_keys: deleteKeys } : {}),
      })
      // 提交成功后立即擦除 React 状态中的 Secret 明文，再把仅含 ticket_id 的回执交回对话确认流
      for (const k of Object.keys(values)) values[k] = ''
      setRows([])
      setDeleteKeys([])
      setCommittedTicketId(res.ticket_id)
      await onCommitted(res.ticket_id)
    } catch (e) {
      setSubmitError((e as Error).message)
    } finally {
      setSubmitting(false)
    }
  }

  if (prepLoading) {
    return (
      <div style={{ padding: '0 14px 12px' }}>
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 8,
            padding: '10px 12px',
            borderRadius: 8,
            background: 'var(--cds-surface-3)',
            fontSize: 12,
            color: 'var(--cds-text-secondary)',
          }}
        >
          <Spinner size={12} />
          <span>正在创建 Secret 带外（OOB）安全填报凭证…</span>
        </div>
      </div>
    )
  }

  if (prepError || !ticket) {
    return (
      <div style={{ padding: '0 14px 12px', display: 'flex', flexDirection: 'column', gap: 8 }}>
        <div
          role="alert"
          style={{
            display: 'flex',
            alignItems: 'flex-start',
            justifyContent: 'space-between',
            gap: 8,
            padding: '9px 11px',
            borderRadius: 8,
            background: 'var(--cds-tint-error)',
            borderLeft: '3px solid var(--cds-error)',
            fontSize: 12,
            lineHeight: 1.5,
          }}
        >
          <div style={{ display: 'flex', alignItems: 'flex-start', gap: 8, minWidth: 0 }}>
            <StatusDot kind="error" style={{ marginTop: 4 }} />
            <span style={{ color: 'var(--cds-error)' }}>
              无法准备 Secret 安全填报凭证：{prepError || '未知错误'}
            </span>
          </div>
          <CdsButton
            size="xs"
            variant="secondary"
            disabled={disabled || Boolean(missingTargetError)}
            onClick={() => {
              setPrepLoading(true)
              setPrepError(null)
              setRetrySeq((s) => s + 1)
            }}
            style={{ flexShrink: 0 }}
          >
            重试
          </CdsButton>
        </div>
      </div>
    )
  }

  const isSystemNs = ticket.system_namespace || isSystemProtectedNamespace(ticket.namespace)
  const ttlMinutes = Math.max(1, Math.round(ticket.expires_in_seconds / 60))

  return (
    <div style={{ padding: '0 14px 12px', display: 'flex', flexDirection: 'column', gap: 10 }}>
      {/* 零 LLM 泄露安全通道提示 */}
      <div
        style={{
          display: 'flex',
          alignItems: 'flex-start',
          gap: 8,
          padding: '8px 10px',
          borderRadius: 8,
          background: 'var(--cds-tint-info)',
          borderLeft: '3px solid var(--cds-info)',
          fontSize: 12,
          lineHeight: 1.5,
          color: 'var(--cds-text-primary)',
        }}
      >
        <StatusDot kind="ready" style={{ marginTop: 4 }} />
        <div style={{ flex: 1, minWidth: 0 }}>
          <div style={{ fontWeight: 'var(--cds-wght-semibold, 580)', color: 'var(--cds-info)' }}>
            Secret 安全盲填通道（零模型泄露）
          </div>
          <div style={{ color: 'var(--cds-text-secondary)', marginTop: 2 }}>
            明文凭据将直写 K8s Secret 并立即从前端内存擦除，绝不进入大模型上下文、Sidecar 或审计日志；Agent 仅收到一次性凭证回执与 SHA-256 摘要。
          </div>
        </div>
      </div>

      {/* 系统命名空间红框警告 */}
      {isSystemNs && (
        <div
          role="alert"
          style={{
            display: 'flex',
            alignItems: 'flex-start',
            gap: 8,
            padding: '8px 10px',
            borderRadius: 8,
            background: 'var(--cds-tint-error)',
            borderLeft: '3px solid var(--cds-error)',
            fontSize: 12,
            lineHeight: 1.5,
          }}
        >
          <StatusDot kind="error" style={{ marginTop: 4 }} />
          <div style={{ flex: 1, minWidth: 0 }}>
            <div style={{ fontWeight: 'var(--cds-wght-semibold, 580)', color: 'var(--cds-error)' }}>
              系统命名空间高危警告（{ticket.namespace}/{ticket.name}）
            </div>
            {ticket.risk_reasons.length > 0 && (
              <ul style={{ margin: '3px 0 0', paddingLeft: 16, color: 'var(--cds-text-primary)' }}>
                {ticket.risk_reasons.map((r) => (
                  <li key={r}>{r}</li>
                ))}
              </ul>
            )}
          </div>
        </div>
      )}

      {/* Helm / ArgoCD / Flux 托管漂移提示 */}
      {ticket.managed_by && (
        <div
          style={{
            display: 'flex',
            alignItems: 'flex-start',
            gap: 8,
            padding: '8px 10px',
            borderRadius: 8,
            background: 'var(--cds-tint-warning)',
            borderLeft: '3px solid var(--cds-warning)',
            fontSize: 12,
            lineHeight: 1.5,
          }}
        >
          <StatusDot kind="warning" style={{ marginTop: 4 }} />
          <div style={{ minWidth: 0 }}>
            <div style={{ fontWeight: 'var(--cds-wght-semibold, 580)', color: 'var(--cds-warning)' }}>
              托管漂移提示（{ticket.managed_by.tool}
              {ticket.managed_by.release ? ` · ${ticket.managed_by.release}` : ''}）
            </div>
            <div style={{ color: 'var(--cds-text-primary)', marginTop: 2 }}>
              {ticket.managed_by.warning}
            </div>
          </div>
        </div>
      )}

      {/* 目标 Secret 元数据胶囊 */}
      <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 6 }}>
        {ticket.cluster && (
          <span
            style={{
              padding: '2px 8px',
              borderRadius: 6,
              background: 'var(--cds-surface-3)',
              fontSize: 12,
              color: 'var(--cds-text-secondary)',
            }}
          >
            集群 <span style={{ fontFamily: MONO, color: 'var(--cds-text-primary)' }}>{ticket.cluster}</span>
          </span>
        )}
        <span
          style={{
            padding: '2px 8px',
            borderRadius: 6,
            background: 'var(--cds-surface-3)',
            fontSize: 12,
            color: 'var(--cds-text-secondary)',
          }}
        >
          目标{' '}
          <span style={{ fontFamily: MONO, color: 'var(--cds-text-primary)' }}>
            {ticket.namespace}/{ticket.name}
          </span>
        </span>
        <span
          style={{
            padding: '2px 8px',
            borderRadius: 6,
            background: 'var(--cds-surface-3)',
            fontSize: 12,
            color: 'var(--cds-text-secondary)',
          }}
        >
          {ticket.exists ? `已有 Secret (${ticket.secret_type || 'Opaque'})` : '将新建 Secret'}
        </span>
        <span
          className="tabular-nums"
          style={{
            padding: '2px 8px',
            borderRadius: 6,
            background: 'var(--cds-surface-3)',
            fontSize: 12,
            color: 'var(--cds-text-tertiary)',
          }}
        >
          凭证有效期 {ttlMinutes} 分钟
        </span>
      </div>

      {/* 不可变 Secret 阻断 */}
      {ticket.immutable ? (
        <div
          role="alert"
          style={{
            display: 'flex',
            alignItems: 'flex-start',
            gap: 8,
            padding: '9px 11px',
            borderRadius: 8,
            background: 'var(--cds-tint-error)',
            borderLeft: '3px solid var(--cds-error)',
            fontSize: 12,
            lineHeight: 1.5,
            color: 'var(--cds-error)',
          }}
        >
          <StatusDot kind="error" style={{ marginTop: 4 }} />
          <span>
            该 Secret 已设置 immutable: true（不可变），Kubernetes 禁止修改现有键值。请点击下方「拒绝」取消本次更新。
          </span>
        </div>
      ) : committedTicketId ? (
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 8,
            padding: '9px 11px',
            borderRadius: 8,
            background: 'var(--cds-tint-success)',
            borderLeft: '3px solid var(--cds-success)',
            fontSize: 12,
          }}
        >
          <span style={{ color: 'var(--cds-success)', fontWeight: 500 }}>
            Secret 已写入集群且前端明文已清除，点击右侧按钮完成会话确认回执。
          </span>
          <CdsButton
            size="sm"
            variant="primary"
            loading={submitting}
            disabled={disabled || !normalizedTurnId}
            onClick={() => void handleCommitAndConfirm()}
          >
            重试确认回执
          </CdsButton>
        </div>
      ) : (
        <>
          {/* 已有键名元数据（可一键加入修改或标记删除） */}
          {ticket.existing_keys && ticket.existing_keys.length > 0 && (
            <div
              style={{
                padding: '8px 10px',
                borderRadius: 8,
                background: 'var(--cds-surface-3)',
                display: 'flex',
                flexDirection: 'column',
                gap: 6,
              }}
            >
              <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', fontWeight: 500 }}>
                现有键名（仅元数据，点击可加入更新或标记删除）：
              </div>
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>
                {ticket.existing_keys.map((ek) => {
                  const markedDel = deleteKeys.includes(ek)
                  const inRows = rows.some((r) => r.key.trim() === ek)
                  return (
                    <div
                      key={ek}
                      style={{
                        display: 'inline-flex',
                        alignItems: 'center',
                        gap: 4,
                        padding: '2px 7px',
                        borderRadius: 6,
                        background: markedDel ? 'var(--cds-tint-error)' : 'var(--cds-surface-2)',
                        fontSize: 12,
                      }}
                    >
                      <button
                        type="button"
                        disabled={disabled || submitting}
                        onClick={() => addKeyRow(ek)}
                        style={{
                          border: 'none',
                          background: 'transparent',
                          padding: 0,
                          fontFamily: MONO,
                          fontSize: 12,
                          color: markedDel
                            ? 'var(--cds-error)'
                            : inRows
                              ? 'var(--cds-interact-text)'
                              : 'var(--cds-text-primary)',
                          textDecoration: markedDel ? 'line-through' : 'none',
                          cursor: 'pointer',
                        }}
                        title="点击添加到下方编辑区覆盖此键"
                      >
                        {ek}
                      </button>
                      <button
                        type="button"
                        disabled={disabled || submitting}
                        onClick={() => toggleDeleteExistingKey(ek)}
                        style={{
                          border: 'none',
                          background: 'transparent',
                          padding: '0 2px',
                          fontSize: 11,
                          color: markedDel ? 'var(--cds-error)' : 'var(--cds-text-tertiary)',
                          cursor: 'pointer',
                        }}
                        title={markedDel ? '撤销删除标记' : '标记删除此键'}
                      >
                        {markedDel ? '撤销删除' : '删除'}
                      </button>
                    </div>
                  )
                })}
              </div>
            </div>
          )}

          {/* 键值录入区（Surface 3 分行，无外层闭合边框） */}
          <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
            {rows.map((row, idx) => (
              <div
                key={row.id}
                style={{
                  padding: '8px 10px',
                  borderRadius: 8,
                  background: 'var(--cds-surface-3)',
                  display: 'flex',
                  flexDirection: 'column',
                  gap: 6,
                }}
              >
                <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                  <Input
                    size="small"
                    aria-label={`键名 ${idx + 1}`}
                    value={row.key}
                    disabled={disabled || submitting || row.fromRequest}
                    placeholder="Secret 键名（如 DB_PASSWORD / tls.key）"
                    onValueChange={(val) => {
                      setRows((prev) => prev.map((r) => (r.id === row.id ? { ...r, key: val } : r)))
                    }}
                    style={{ flex: 1, minWidth: 0, fontFamily: MONO, fontSize: 12 }}
                  />
                  <CdsButton
                    size="xs"
                    variant="ghost"
                    disabled={disabled || submitting}
                    onClick={() =>
                      setRows((prev) =>
                        prev.map((r) => (r.id === row.id ? { ...r, multiline: !r.multiline } : r)),
                      )
                    }
                    style={{ fontSize: 11, flexShrink: 0 }}
                  >
                    {row.multiline ? '单行掩码' : '多行文本'}
                  </CdsButton>
                  <CdsButton
                    size="xs"
                    variant="ghost"
                    aria-label={`移除键 ${row.key || '条目'}`}
                    disabled={disabled || submitting}
                    icon={<Trash2 size={12} />}
                    onClick={() => setRows((prev) => prev.filter((r) => r.id !== row.id))}
                    style={{ color: 'var(--cds-text-tertiary)', flexShrink: 0 }}
                  />
                </div>
                {row.multiline ? (
                  <Textarea
                    rows={3}
                    aria-label={row.key.trim() ? `${row.key.trim()} 的值` : `第 ${idx + 1} 行的值`}
                    value={row.value}
                    disabled={disabled || submitting}
                    placeholder="输入多行密钥 / 证书 / 配置内容（留空则不修改该键）"
                    autoComplete="off"
                    spellCheck={false}
                    onChange={(e) => {
                      const val = e.target.value
                      setRows((prev) => prev.map((r) => (r.id === row.id ? { ...r, value: val } : r)))
                    }}
                    style={{ fontFamily: MONO, fontSize: 12 }}
                  />
                ) : (
                  <PasswordInput
                    size="small"
                    aria-label={row.key.trim() ? `${row.key.trim()} 的值` : `第 ${idx + 1} 行的值`}
                    value={row.value}
                    disabled={disabled || submitting}
                    placeholder="输入 Secret 明文值（留空则不修改该键）"
                    autoComplete="new-password"
                    spellCheck={false}
                    onValueChange={(val) => {
                      setRows((prev) => prev.map((r) => (r.id === row.id ? { ...r, value: val } : r)))
                    }}
                    style={{ fontFamily: MONO, fontSize: 12 }}
                  />
                )}
              </div>
            ))}
          </div>

          {/* 新增自定义键 */}
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Input
              size="small"
              aria-label="新增 Secret 键名"
              value={newKeyName}
              disabled={disabled || submitting}
              placeholder="新增键名（按 Enter 添加）"
              onValueChange={(v) => setNewKeyName(v)}
              onKeyDown={(e) => {
                if (e.nativeEvent.isComposing || e.keyCode === 229) return
                if (e.key === 'Enter') {
                  e.preventDefault()
                  addKeyRow(newKeyName)
                }
              }}
              style={{ flex: 1, minWidth: 0, fontFamily: MONO, fontSize: 12 }}
            />
            <CdsButton
              size="sm"
              variant="secondary"
              disabled={disabled || submitting}
              icon={<Plus size={11} />}
              onClick={() => addKeyRow(newKeyName)}
              style={{ flexShrink: 0, fontSize: 12 }}
            >
              添加键
            </CdsButton>
          </div>

          {submitError && (
            <div
              role="alert"
              style={{
                padding: '7px 10px',
                borderRadius: 8,
                background: 'var(--cds-tint-error)',
                borderLeft: '3px solid var(--cds-error)',
                fontSize: 12,
                color: 'var(--cds-error)',
              }}
            >
              {submitError}
            </div>
          )}

          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: 8,
              flexWrap: 'wrap',
              paddingTop: 2,
            }}
          >
            <span style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
              留空的键不会提交或覆盖原值
            </span>
            <CdsButton
              size="sm"
              variant="primary"
              loading={submitting}
              disabled={disabled || !normalizedTurnId}
              onClick={() => void handleCommitAndConfirm()}
              style={{ fontSize: 13, boxShadow: 'none' }}
            >
              安全写入 Secret 并批准
            </CdsButton>
          </div>
        </>
      )}
    </div>
  )
}
