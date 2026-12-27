import { useState } from 'react'
import { approveRemediationAction, getAlertReport, rejectRemediationAction } from '../../api/alerts'
import type { AlertReport, RemediationAction } from '../../api/alerts'
import { CdsButton, Mono, WriteOnly, useCdsConfirm } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { useMessage } from '../../components/ui/use-message'
import {
  remediationActionStatusLabel,
  remediationActionTone,
  remediationToolLabel,
} from '../../lib/remediation'
import { fmtTime } from './alertModel'

export interface RemediationActionCardProps {
  reportId: string
  cluster?: string
  actions: RemediationAction[]
  onUpdated: (nextReport: AlertReport) => void
}

export function RemediationActionCard({
  reportId,
  cluster,
  actions,
  onUpdated,
}: RemediationActionCardProps) {
  const message = useMessage()
  const confirm = useCdsConfirm()
  const [busyId, setBusyId] = useState<string | null>(null)

  if (!actions || actions.length === 0) return null

  const handleApprove = (act: RemediationAction) => {
    confirm({
      title: `批准并执行「${remediationToolLabel(act.tool)}」？`,
      description: `目标 ${act.namespace}/${act.target_kind}/${act.target_name}：${act.summary}。提交后将执行变更并等待最多 45 秒就绪复核。`,
      confirmLabel: '批准并执行',
      cancelLabel: '取消',
      onConfirm: async () => {
        setBusyId(act.id)
        try {
          const res = await approveRemediationAction(reportId, act.id)
          if (res?.action?.verification?.passed) {
            message.success('自愈动作已执行且 45s 就绪复核通过')
          } else {
            message.warning('自愈动作已执行，请关注 45s 复核详情')
          }
          if (res?.report) onUpdated(res.report)
        } catch (e) {
          message.error((e as Error).message)
          try {
            const latest = await getAlertReport(reportId)
            if (latest) onUpdated(latest)
          } catch {
            // 保留原始失败提示
          }
        } finally {
          setBusyId(null)
        }
      },
    })
  }

  const handleReject = (act: RemediationAction) => {
    confirm({
      title: `拒绝「${remediationToolLabel(act.tool)}」？`,
      description: `目标 ${act.namespace}/${act.target_kind}/${act.target_name} 的拟定自愈动作将标记为已拒绝，不再执行。`,
      confirmLabel: '确认拒绝',
      cancelLabel: '取消',
      variant: 'danger',
      onConfirm: async () => {
        setBusyId(act.id)
        try {
          const res = await rejectRemediationAction(reportId, act.id)
          message.success('已拒绝该自愈预案')
          if (res?.report) onUpdated(res.report)
        } catch (e) {
          message.error((e as Error).message)
          try {
            const latest = await getAlertReport(reportId)
            if (latest) onUpdated(latest)
          } catch {
            // 保留原始失败提示
          }
        } finally {
          setBusyId(null)
        }
      },
    })
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 10, marginBottom: 16 }}>
      {actions.map((act) => {
        const tone = remediationActionTone(act.status)
        const pending = act.status === 'pending_approval'
        const isBusy = busyId === act.id
        return (
          <div
            key={act.id}
            style={{
              background: 'var(--cds-surface-3)',
              borderRadius: 8,
              borderLeft: `3px solid ${tone.accent}`,
              padding: '12px 14px',
            }}
          >
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 8,
                flexWrap: 'wrap',
              }}
            >
              <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
                <Tag tone={act.risk_tier === 'L2' ? 'warning' : 'info'}>{act.risk_tier}</Tag>
                <span
                  style={{
                    fontSize: 13,
                    fontWeight: 'var(--cds-wght-semibold)',
                    color: 'var(--cds-text-primary)',
                  }}
                >
                  {remediationToolLabel(act.tool)}
                </span>
                <span
                  style={{
                    fontSize: 11,
                    fontWeight: 'var(--cds-wght-semibold)',
                    padding: '2px 8px',
                    borderRadius: 999,
                    background: tone.badgeBg,
                    color: tone.badgeColor,
                  }}
                >
                  {remediationActionStatusLabel(act)}
                </span>
              </div>
              <span
                className="tabular-nums"
                style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}
              >
                {fmtTime(act.decided_at || act.created_at)}
              </span>
            </div>

            <div
              style={{
                marginTop: 8,
                fontSize: 12,
                color: 'var(--cds-text-secondary)',
                display: 'flex',
                alignItems: 'center',
                gap: 8,
                flexWrap: 'wrap',
              }}
            >
              <Mono>
                {act.namespace}/{act.target_kind}/{act.target_name}
              </Mono>
              {act.owner_workload && (
                <span style={{ color: 'var(--cds-text-tertiary)' }}>
                  所属负载：<Mono>{act.owner_workload}</Mono>
                </span>
              )}
            </div>

            {(typeof act.from_replicas === 'number' ||
              typeof act.to_replicas === 'number' ||
              act.from_image ||
              act.to_image ||
              act.target_revision) && (
              <div
                style={{
                  marginTop: 8,
                  padding: '6px 10px',
                  borderRadius: 6,
                  background: 'var(--cds-surface-4)',
                  fontSize: 12,
                  color: 'var(--cds-text-secondary)',
                  display: 'flex',
                  flexDirection: 'column',
                  gap: 4,
                }}
              >
                {typeof act.from_replicas === 'number' && typeof act.to_replicas === 'number' && (
                  <div className="tabular-nums">
                    副本变更：{act.from_replicas} → {act.to_replicas}
                  </div>
                )}
                {act.target_revision && act.target_revision > 0 && (
                  <div className="tabular-nums">目标修订版本号：#{act.target_revision}</div>
                )}
                {(act.from_image || act.to_image) && (
                  <div style={{ wordBreak: 'break-all' }}>
                    镜像变更：<Mono>{act.from_image || '-'}</Mono> → <Mono>{act.to_image || '-'}</Mono>
                  </div>
                )}
              </div>
            )}

            <div
              style={{
                marginTop: 8,
                fontSize: 12,
                color: 'var(--cds-text-secondary)',
                lineHeight: 1.55,
              }}
            >
              依据：{act.reason || act.summary}
            </div>

            {act.degraded_reason && (
              <div
                style={{
                  marginTop: 8,
                  padding: '6px 10px',
                  borderRadius: 6,
                  background: 'var(--cds-tint-warning)',
                  color: 'var(--cds-warning)',
                  fontSize: 12,
                  lineHeight: 1.5,
                }}
              >
                保护降级原因：{act.degraded_reason}
              </div>
            )}

            {act.error && (
              <div
                style={{
                  marginTop: 8,
                  padding: '6px 10px',
                  borderRadius: 6,
                  background: 'var(--cds-tint-error)',
                  color: 'var(--cds-error)',
                  fontSize: 12,
                  lineHeight: 1.5,
                }}
              >
                执行异常：{act.error}
              </div>
            )}

            {act.verification && (
              <div
                style={{
                  marginTop: 8,
                  padding: '6px 10px',
                  borderRadius: 6,
                  background: act.verification.passed
                    ? 'var(--cds-tint-success)'
                    : 'var(--cds-tint-error)',
                  color: act.verification.passed ? 'var(--cds-success)' : 'var(--cds-error)',
                  fontSize: 12,
                  lineHeight: 1.5,
                }}
              >
                {act.verification.passed ? '45s 就绪复核通过' : '45s 就绪复核未通过'}
                ：{act.verification.detail}
                {act.verification.duration_ms > 0 && (
                  <span className="tabular-nums" style={{ marginLeft: 6, opacity: 0.85 }}>
                    ({(act.verification.duration_ms / 1000).toFixed(1)}s)
                  </span>
                )}
              </div>
            )}

            {act.reject_reason && (
              <div
                style={{
                  marginTop: 6,
                  fontSize: 12,
                  color: 'var(--cds-text-tertiary)',
                }}
              >
                拒绝理由：{act.reject_reason}
              </div>
            )}

            {pending && (
              <div
                style={{
                  marginTop: 10,
                  paddingTop: 10,
                  borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'space-between',
                  gap: 8,
                  flexWrap: 'wrap',
                }}
              >
                <span
                  className="tabular-nums"
                  style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}
                >
                  {act.expires_at ? `有效期至 ${fmtTime(act.expires_at)}（告警恢复即失效）` : '等待人工确认'}
                </span>
                {/* 后端批准 / 拒绝都要 alert.remediate.approve（集群级，rbac_routes.go:438-439），只有 alert.write 的账号不显示入口 */}
                <WriteOnly perm="alert.remediate.approve" cluster={cluster} scopeLevel="cluster">
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                    <CdsButton
                      size="sm"
                      variant="secondary"
                      disabled={busyId !== null}
                      onClick={() => handleReject(act)}
                    >
                      拒绝
                    </CdsButton>
                    <CdsButton
                      size="sm"
                      variant="primary"
                      loading={isBusy}
                      disabled={busyId !== null && !isBusy}
                      onClick={() => handleApprove(act)}
                    >
                      {isBusy ? '执行与复核中…' : '批准并执行'}
                    </CdsButton>
                  </div>
                </WriteOnly>
              </div>
            )}
          </div>
        )
      })}
    </div>
  )
}
