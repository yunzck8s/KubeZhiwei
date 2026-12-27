// AI 定时巡检任务与运行记录 API（契约见 /api/agent/schedules*）。
import { rawGet, rawSend } from './client'
import { withAuthTicket } from './auth'
import type {
  AgentSchedulePayload,
  AgentScheduleRun,
  AgentScheduleRunSummary,
  AgentScheduleView,
  CronPreviewResult,
  ScheduleHealthLevel,
  ScheduleNotifyMode,
  ScheduleRunStatus,
  ScheduleTriggerKind,
  ScheduleWeComStatus,
  WeComTargetView,
} from '../lib/scheduleModel'

export type {
  AgentSchedulePayload,
  AgentScheduleRun,
  AgentScheduleRunSummary,
  AgentScheduleView,
  CronPreviewResult,
  ScheduleHealthLevel,
  ScheduleNotifyMode,
  ScheduleRunStatus,
  ScheduleTriggerKind,
  ScheduleWeComStatus,
  WeComTargetView,
}

export const listAgentSchedules = () =>
  rawGet<{ schedules: AgentScheduleView[]; wecom_targets: WeComTargetView[] }>('/api/agent/schedules')

export const createAgentSchedule = (body: AgentSchedulePayload) =>
  rawSend<AgentScheduleView>('POST', '/api/agent/schedules', body)

export const updateAgentSchedule = (id: string, body: AgentSchedulePayload) =>
  rawSend<AgentScheduleView>('PUT', `/api/agent/schedules/${encodeURIComponent(id)}`, body)

export const deleteAgentSchedule = (id: string) =>
  rawSend<{ deleted: boolean }>('DELETE', `/api/agent/schedules/${encodeURIComponent(id)}`)

export const toggleAgentSchedule = (id: string, enabled: boolean) =>
  rawSend<AgentScheduleView>('POST', `/api/agent/schedules/${encodeURIComponent(id)}/toggle`, { enabled })

export const runAgentScheduleNow = (id: string) =>
  rawSend<AgentScheduleRun>('POST', `/api/agent/schedules/${encodeURIComponent(id)}/run`)

export const resetBuiltinSchedule = (id: string) =>
  rawSend<AgentScheduleView>('POST', `/api/agent/schedules/${encodeURIComponent(id)}/reset`)

export const previewScheduleCron = (body: { cron: string; timezone?: string; count?: number }) =>
  rawSend<CronPreviewResult>('POST', '/api/agent/schedules/preview-cron', body)

export const listAgentScheduleRuns = (params?: { schedule_id?: string; status?: string; limit?: number }) =>
  rawGet<{ runs: AgentScheduleRun[] }>('/api/agent/schedules/runs', {
    schedule_id: params?.schedule_id,
    status: params?.status,
    limit: params?.limit ?? 50,
  })

export const cancelAgentScheduleRun = (runId: string) =>
  rawSend<AgentScheduleRun>('POST', `/api/agent/schedules/runs/${encodeURIComponent(runId)}/cancel`)

export const pushAgentScheduleRunWeCom = (runId: string, targets?: string[]) =>
  rawSend<{ run: AgentScheduleRun; sent: number; failed: number; detail: string }>(
    'POST',
    `/api/agent/schedules/runs/${encodeURIComponent(runId)}/push`,
    targets && targets.length > 0 ? { targets } : {},
  )

export const agentScheduleReportUrl = (runId: string, download = false): Promise<string> =>
  withAuthTicket(`/api/agent/schedules/runs/${encodeURIComponent(runId)}/report${download ? '?download=1' : ''}`)
