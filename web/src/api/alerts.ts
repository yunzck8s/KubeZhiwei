// 告警中心端点封装。映射 controller/alert_center.go 与 controller/alert_silence.go 注册的路由。
import { authHeaders, redirectOnUnauthorized } from './auth'
import { rawGet, rawSend } from './client'
import type {
  RemediationAction,
  RemediationRiskTier,
  RemediationStatus,
  RemediationSummary,
  RemediationVerification,
} from '../lib/remediation'

export type {
  RemediationAction,
  RemediationRiskTier,
  RemediationStatus,
  RemediationSummary,
  RemediationVerification,
}

export interface SilencedByInfo {
  id: string
  created_by: string
  comment: string
  ends_at: string
}

// GET /api/alerts/active
export interface ActiveAlert {
  fingerprint: string
  labels: Record<string, string>
  annotations: Record<string, string>
  status: 'firing' | 'silenced' | 'inhibited'
  starts_at: string
  last_notified: string
  notified: boolean
  silenced_by?: SilencedByInfo
  inhibited_by?: string[]
}

// GET /api/alerts/silences
export interface SilenceMatcher {
  name: string
  value: string
  is_regex: boolean
  is_equal: boolean
}

export type ServiceSilenceScope = 'sla_interface' | 'sla_service' | 'app_metrics' | 'workload'

export interface ServiceSilenceTargetOption {
  application: string
  namespace: string
  deployment: string
  sources?: string[]
  active_alert_count?: number
  active_scopes?: ServiceSilenceScope[]
}

export interface MatchedAlertSummary {
  fingerprint: string
  alertname: string
  severity: string
  starts_at: string
  labels: Record<string, string>
  annotations?: Record<string, string>
  summary?: string
}

export interface Silence {
  id: string
  matchers: SilenceMatcher[]
  starts_at: string
  ends_at: string
  created_by: string
  comment: string
  created_at: string
  status: 'pending' | 'active' | 'expired'
  matched_count: number
  matched_alerts?: MatchedAlertSummary[]
}

export const getActiveAlerts = (cluster?: string) =>
  rawGet<{ items: ActiveAlert[]; total: number }>('/api/alerts/active', { cluster })

// POST /api/alerts/resolve —— 手动恢复一条触发中告警（resolved 推送丢失时的运维兜底；不发渠道通知）
export const resolveAlert = (fingerprint: string) =>
  rawSend<null>('POST', '/api/alerts/resolve', { fingerprint })

// POST /api/alerts/resolve —— 手动批量恢复触发中告警
export const resolveAlerts = (fingerprints: string[]) =>
  rawSend<{ resolved: number; not_found: number; total: number }>('POST', '/api/alerts/resolve', { fingerprints })

export const getSilences = () =>
  rawGet<{ items: Silence[]; total: number }>('/api/alerts/silences')

export const getSilenceServiceTargets = (cluster?: string) =>
  rawGet<{ cluster: string; items: ServiceSilenceTargetOption[] }>(
    '/api/alerts/silences/service-targets',
    cluster ? { cluster } : undefined,
  )

export const createSilence = (body: {
  id?: string
  matchers: SilenceMatcher[]
  duration?: string
  starts_at?: string
  ends_at?: string
  created_by?: string
  comment?: string
}) => rawSend<{ id: string }>('POST', '/api/alerts/silences', body)

export const updateSilence = (
  id: string,
  body: {
    matchers: SilenceMatcher[]
    duration?: string
    starts_at?: string
    ends_at?: string
    created_by?: string
    comment?: string
  },
) => rawSend<{ id: string }>('PUT', `/api/alerts/silences/${encodeURIComponent(id)}`, body)

export const previewSilence = (matchers: SilenceMatcher[]) =>
  rawSend<{ matched_count: number; items: MatchedAlertSummary[] }>('POST', '/api/alerts/silences/preview', { matchers })

export const deleteSilence = (id: string) =>
  rawSend<null>('DELETE', `/api/alerts/silences/${encodeURIComponent(id)}`)

// ===== AI 分诊报告（controller/alert_report.go）=====
export type AlertReportStatus = 'running' | 'done' | 'failed'

// GET /api/alerts/reports
export interface AlertReportSummary {
  id: string
  fingerprint: string
  alertname: string
  severity: string
  labels: Record<string, string>
  annotations: Record<string, string>
  starts_at: string
  status: AlertReportStatus
  session_id: string
  provider_name: string
  model: string
  effort: string
  // running 状态的报告还没有以下字段（Go 侧 omitempty），故为可选
  input_tokens?: number
  output_tokens?: number
  cost_usd: number
  error: string
  created_at: string
  finished_at: string
  /** 同名告警发生次数（含首发；同名冷却窗内被挡的触发在此累加） */
  occurrences: number
  /** 最近一次发生时间 */
  last_occur_at?: string
  /** 告警恢复时间；空 = 仍 firing 或未收到 resolved */
  resolved_at?: string
  /** 「深入追问」跟进记录条数（摘要仅计数，正文在详情） */
  follow_up_count?: number
  /** 受控自愈最新动作摘要（含惰性过期态） */
  remediation_summary?: RemediationSummary
}

// 「深入追问」一轮的结论
export interface AlertReportFollowUp {
  ts: string
  text: string
}

// GET /api/alerts/reports/:id（含报告全文与跟进记录）
export interface AlertReport extends AlertReportSummary {
  report_md: string
  follow_ups?: AlertReportFollowUp[]
  remediation_actions?: RemediationAction[]
}

export const getAlertReports = (params?: { status?: string; limit?: number }) =>
  rawGet<{ items: AlertReportSummary[]; total: number; retention_hours: number; max_keep: number }>('/api/alerts/reports', {
    status: params?.status,
    limit: params?.limit,
  })

export const getAlertReport = (id: string) =>
  rawGet<AlertReport>(`/api/alerts/reports/${encodeURIComponent(id)}`)

// 按告警定位分诊报告：无报告时 data 为 null
export const lookupAlertReport = (fingerprint: string, startsAt: string) =>
  rawGet<AlertReport | null>('/api/alerts/reports/lookup', { fingerprint, starts_at: startsAt })

// 触发手动分析 / 重新分析；返回 running 状态的报告
export const createAlertReport = (body: {
  fingerprint: string
  labels: Record<string, string>
  annotations: Record<string, string>
  starts_at: string
}) => rawSend<AlertReport>('POST', '/api/alerts/reports', body)

// POST /api/alerts/reports/:id/push —— 推送报告到指定渠道的全部地址（url 已掩码）；
// 无地址时 200 且 results 为空（msg=「该渠道未配置任何地址」）
export interface AlertReportPushResult {
  url: string
  ok: boolean
  error?: string
}

export const pushAlertReport = (id: string, channel: 'wechat' | 'dingtalk' | 'feishu') =>
  rawSend<{ results: AlertReportPushResult[] }>('POST', `/api/alerts/reports/${encodeURIComponent(id)}/push`, { channel })

// DELETE /api/alerts/reports/:id —— 删除单条；400 msg 含原因（不存在或「报告正在分析中，不能删除」）
export const deleteAlertReport = (id: string) =>
  rawSend<null>('DELETE', `/api/alerts/reports/${encodeURIComponent(id)}`)

// DELETE /api/alerts/reports?status=failed|done —— 按状态批量清理；不传 status = 删除全部非 running
export const deleteAlertReports = (status?: 'failed' | 'done') =>
  rawSend<{ removed: number }>('DELETE', '/api/alerts/reports', undefined, { status })

// POST /api/alerts/reports/:id/actions/:actionId/approve —— 管理员批准并执行待批自愈动作（含 45s 复核）
export const approveRemediationAction = (reportId: string, actionId: string) =>
  rawSend<{ report: AlertReport; action: RemediationAction }>(
    'POST',
    `/api/alerts/reports/${encodeURIComponent(reportId)}/actions/${encodeURIComponent(actionId)}/approve`,
  )

// POST /api/alerts/reports/:id/actions/:actionId/reject —— 管理员拒绝待批自愈动作
export const rejectRemediationAction = (reportId: string, actionId: string, reason?: string) =>
  rawSend<{ report: AlertReport; action: RemediationAction }>(
    'POST',
    `/api/alerts/reports/${encodeURIComponent(reportId)}/actions/${encodeURIComponent(actionId)}/reject`,
    reason ? { reason } : {},
  )

/** 从 Content-Disposition 响应头安全提取下载文件名（优先 filename*=UTF-8''...，其次 filename="..."） */
export function parseContentDispositionFilename(header: string | null, fallback: string): string {
  if (!header) return fallback
  const starMatch = header.match(/filename\*\s*=\s*utf-8''([^;]+)/i)
  if (starMatch?.[1]) {
    const raw = starMatch[1].trim().replace(/^["']|["']$/g, '')
    try {
      const decoded = decodeURIComponent(raw).trim()
      if (decoded) return decoded
    } catch {
      // 非法百分号编码时安全回退
    }
  }
  const quotedMatch = header.match(/filename\s*=\s*"([^"]+)"/i)
  if (quotedMatch?.[1]) {
    const name = quotedMatch[1].trim()
    if (name) return name
  }
  const plainMatch = header.match(/filename\s*=\s*([^;\s"]+)/i)
  if (plainMatch?.[1]) {
    const name = plainMatch[1].trim()
    if (name) return name
  }
  return fallback
}

// GET /api/alerts/reports/:id/pdf —— 导出完整 A4 PDF 根因报告（含深入追问记录）；read 权限即可访问
export async function downloadAlertReportPDF(id: string, fallbackName?: string): Promise<void> {
  const resp = await fetch(`/api/alerts/reports/${encodeURIComponent(id)}/pdf`, {
    headers: { ...authHeaders() },
  })
  if (!resp.ok) {
    redirectOnUnauthorized(resp.status)
    let msg = ''
    try {
      const text = await resp.text()
      if (text) {
        try {
          const j = JSON.parse(text) as { msg?: unknown }
          if (j && typeof j.msg === 'string' && j.msg.trim()) {
            msg = j.msg.trim()
          }
        } catch {
          msg = text.trim()
        }
      }
    } catch {
      /* 非可读响应体 */
    }
    throw new Error(msg || `导出 PDF 失败 (${resp.status})`)
  }
  const blob = await resp.blob()
  const filename = parseContentDispositionFilename(
    resp.headers.get('Content-Disposition'),
    fallbackName || `alert-report-${id}.pdf`,
  )
  const url = URL.createObjectURL(blob)
  try {
    const a = document.createElement('a')
    a.href = url
    a.download = filename
    document.body.appendChild(a)
    a.click()
    a.remove()
  } finally {
    setTimeout(() => URL.revokeObjectURL(url), 1000)
  }
}
