// AI Harness 多协议枚举与运行中插话 / 排队追问 API。
import { authHeaders, redirectOnUnauthorized } from './auth.ts'
import { ApiError } from './client.ts'

export type AgentApiProtocol =
  | 'anthropic-messages'
  | 'openai-completions'
  | 'openai-responses'
  | 'google-generative-ai'

export type AgentHarnessEngine = 'claude' | 'pi'

export type SteerMode = 'steer' | 'follow_up'

export type AgentCostStatus =
  | 'none'
  | 'priced'
  | 'free'
  | 'unpriced'
  | 'incomplete'
  | 'write_failed'

export interface ChatCostEventFields {
  cost_version?: number
  priced?: boolean
  write_failed?: boolean
  cost_status?: AgentCostStatus | string
  cost_incomplete?: boolean
  unpriced_steps?: number
  write_failed_steps?: number
  costs_by_currency?: Record<string, number>
  main_cost_usd?: number
  subagent_cost_usd?: number
  cost_fx_rate_usd_cny?: number
}

export interface PrepareSecretChangeRequest {
  session_id: string
  turn_id: string
  tool_use_id: string
  cluster?: string
  namespace: string
  name: string
  keys: string[]
  format_hint?: string
  create_if_missing?: boolean
  reason?: string
}

export interface CommitSecretChangeRequest {
  turn_id: string
  values: Record<string, string>
  delete_keys?: string[]
}

export interface QueueUpdateEventData {
  steering: string[]
  follow_up: string[]
}

export interface SteerChatRequest {
  session_id: string
  turn_id?: string
  message: string
  mode: SteerMode
}

export class SteerChatError extends ApiError {
  constructor(message: string, status: number, code?: string) {
    super(message, status, code)
    this.name = 'SteerChatError'
  }
}

export function isTurnMismatchError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false
  const e = err as { code?: string }
  return e.code === 'turn_mismatch'
}

export function isTurnIdRequiredError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false
  const e = err as { code?: string }
  return e.code === 'turn_id_required'
}

export function isSteerUnavailableError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false
  const e = err as { code?: string }
  return e.code === 'steer_unavailable'
}

export function isHarnessUnsupportedError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false
  const e = err as { status?: number; code?: string }
  return e.code === 'harness_unsupported' || (e.status === 409 && !e.code)
}

/**
 * 在运行中回合向 Pi 会话发送插话纠偏（steer）或排队追问（follow_up）。
 * 保留 HTTP 409 状态码与 error/code 字段（如 harness_unsupported），便于调用方在不丢草稿的前提下提示用户。
 */
export async function steerChat(body: SteerChatRequest): Promise<void> {
  const resp = await fetch('/api/agent/chat/steer', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json', ...authHeaders() },
    body: JSON.stringify(body),
  })
  if (resp.ok) return

  redirectOnUnauthorized(resp.status)
  let message = `请求失败 (${resp.status})`
  let code: string | undefined
  try {
    const raw = (await resp.json()) as {
      msg?: unknown
      error?: unknown
      code?: unknown
      data?: { error?: unknown; code?: unknown }
    }
    if (typeof raw?.error === 'string' && raw.error) code = raw.error
    else if (typeof raw?.code === 'string' && raw.code) code = raw.code
    else if (typeof raw?.data?.error === 'string' && raw.data.error) code = raw.data.error
    else if (typeof raw?.data?.code === 'string' && raw.data.code) code = raw.data.code
    if (typeof raw?.msg === 'string' && raw.msg.trim()) message = raw.msg.trim()
    else if (code === 'turn_mismatch') message = '目标回合已切换或结束，草稿已保留'
    else if (code === 'steer_unavailable') message = '当前回合暂不可插话或排队追问'
    else if (code === 'harness_unsupported') message = '当前会话引擎不支持运行中插话或排队追问'
  } catch {
    /* 非 JSON 错误体 */
  }
  throw new SteerChatError(message, resp.status, code)
}
