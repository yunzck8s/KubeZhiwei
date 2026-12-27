// 统一 API 客户端。后端响应约定：{ "msg": string, "data": any }
// 所有请求走同源（dev 由 Vite proxy 转发到 :19090，生产由 Go 同服务托管）。
// 认证：统一注入 Authorization: Bearer <token>（auth.ts），401 由 redirectOnUnauthorized 兜底跳登录页。

import { authHeaders, redirectOnUnauthorized } from './auth.ts'
import { envelopeError } from './envelope.ts'

export interface ApiEnvelope<T> {
  msg: string
  data: T
}

export class ApiError extends Error {
  status: number
  code?: string
  constructor(message: string, status: number, code?: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    if (code) this.code = code
  }
}

const BASE = '/api/k8s'

function buildQuery(params?: Record<string, string | number | undefined | null>): string {
  if (!params) return ''
  const usp = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== null && v !== '') usp.append(k, String(v))
  }
  const s = usp.toString()
  return s ? `?${s}` : ''
}

async function parse<T>(resp: Response): Promise<T> {
  let body: unknown = null
  const text = await resp.text()
  if (text) {
    try {
      body = JSON.parse(text)
    } catch {
      body = text
    }
  }
  if (!resp.ok) {
    redirectOnUnauthorized(resp.status)
    const rawMsg =
      body && typeof body === 'object' && 'msg' in body
        ? String((body as ApiEnvelope<unknown>).msg).trim()
        : ''
    let msg = rawMsg || `请求失败 (${resp.status})`
    if (resp.status === 403) {
      if (!rawMsg) {
        msg = '权限不足 (403)：当前账号缺少执行此操作的权限，请联系管理员分配对应角色'
      } else if (!rawMsg.includes('403')) {
        msg = `权限不足 (403)：${rawMsg}`
      }
    }
    const rawCode =
      body && typeof body === 'object'
        ? (typeof (body as { error?: unknown }).error === 'string' && (body as { error: string }).error.trim()) ||
          (typeof (body as { code?: unknown }).code === 'string' && (body as { code: string }).code.trim()) ||
          ''
        : ''
    throw new ApiError(msg, resp.status, rawCode || undefined)
  }
  // 业务码失败仍是 HTTP 200。这里抛错，不触发 401 跳转。
  const failed = envelopeError(body)
  if (failed) throw new ApiError(failed.msg, failed.code)
  // 解包 { msg, data } 信封；若后端直接返回裸数据则原样返回
  if (body && typeof body === 'object' && 'data' in body) {
    return (body as ApiEnvelope<T>).data
  }
  return body as T
}

export async function apiGet<T>(
  path: string,
  params?: Record<string, string | number | undefined | null>,
): Promise<T> {
  return rawGet<T>(`${BASE}${path}`, params)
}

export async function apiSend<T>(
  method: 'POST' | 'PUT' | 'DELETE',
  path: string,
  bodyObj?: unknown,
  params?: Record<string, string | number | undefined | null>,
): Promise<T> {
  return rawSend<T>(method, `${BASE}${path}`, bodyObj, params)
}

// 绝对路径版本，供 /api/k8s 前缀之外的端点使用（如 /api/alerts/*）
export async function rawGetWithHeaders<T>(
  fullPath: string,
  params?: Record<string, string | number | undefined | null>,
): Promise<{ data: T; headers: Headers }> {
  const resp = await fetch(`${fullPath}${buildQuery(params)}`, {
    headers: { Accept: 'application/json', ...authHeaders() },
  })
  const data = await parse<T>(resp)
  return { data, headers: resp.headers }
}

export async function rawGet<T>(
  fullPath: string,
  params?: Record<string, string | number | undefined | null>,
): Promise<T> {
  const { data } = await rawGetWithHeaders<T>(fullPath, params)
  return data
}

export async function rawSend<T>(
  method: 'POST' | 'PUT' | 'DELETE',
  fullPath: string,
  bodyObj?: unknown,
  params?: Record<string, string | number | undefined | null>,
): Promise<T> {
  const resp = await fetch(`${fullPath}${buildQuery(params)}`, {
    method,
    headers: { 'Content-Type': 'application/json', Accept: 'application/json', ...authHeaders() },
    body: bodyObj !== undefined ? JSON.stringify(bodyObj) : undefined,
  })
  return parse<T>(resp)
}
