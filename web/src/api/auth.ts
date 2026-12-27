// 登录态存取、单次短效票据换取与 401 处理。
// token 由 POST /api/login 签发，存 localStorage；WS / EventSource / 浏览器下载改用 POST /api/auth/ticket 换取 30s 单次 ?ticket=。

const TOKEN_KEY = 'kubea-token'
const ROLE_KEY = 'kubea-role'

export const getToken = (): string => localStorage.getItem(TOKEN_KEY) ?? ''

export const setToken = (token: string) => localStorage.setItem(TOKEN_KEY, token)

export const clearToken = () => {
  localStorage.removeItem(TOKEN_KEY)
  localStorage.removeItem(ROLE_KEY)
}

/** 登录角色：admin | readonly（只读账号的写操作由后端返回 403） */
export const setRole = (role: string) => localStorage.setItem(ROLE_KEY, role)

export const isReadonly = (): boolean => localStorage.getItem(ROLE_KEY) === 'readonly'

/** 带认证头的请求头对象（无 token 时为空对象） */
export const authHeaders = (): Record<string, string> => {
  const t = getToken()
  return t ? { Authorization: `Bearer ${t}` } : {}
}

function extractUrlPathname(url: string): string {
  try {
    const base = typeof window !== 'undefined' && window.location?.origin ? window.location.origin : 'http://localhost'
    return new URL(url, base).pathname
  } catch {
    return url.split('?')[0] ?? url
  }
}

/**
 * 为无法自定义 Authorization 头的入口（WS / EventSource / iframe / 下载链接）换取 30s 单次有效票据 `?ticket=`。
 * 若测试环境未挂载票据接口（如 404/网络不可用），则优雅回退为原 URL。
 */
export async function withAuthTicket(url: string): Promise<string> {
  if (!getToken() || typeof fetch !== 'function') return url
  const path = extractUrlPathname(url)
  try {
    const resp = await fetch('/api/auth/ticket', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json', ...authHeaders() },
      body: JSON.stringify({ path }),
    })
    if (resp.status === 401) {
      redirectOnUnauthorized(401)
      return url
    }
    if (!resp.ok) {
      if (resp.status === 403) {
        const body = (await resp.json().catch(() => null)) as { msg?: string } | null
        const msg = body?.msg?.trim()
        throw new Error(msg ? `权限不足 (403)：${msg}` : '权限不足 (403)：当前账号无权获取访问票据')
      }
      return url
    }
    const body = (await resp.json().catch(() => null)) as { ticket?: string; data?: { ticket?: string } } | null
    const ticket = body?.data?.ticket ?? body?.ticket ?? ''
    if (!ticket) return url
    return url + (url.includes('?') ? '&' : '?') + 'ticket=' + encodeURIComponent(ticket)
  } catch (err) {
    if (err instanceof Error && err.message.includes('(403)')) throw err
    return url
  }
}

/** 401 统一处理：清登录态并跳转登录页（在登录页本身不跳，避免循环） */
export function redirectOnUnauthorized(status: number): void {
  if (status !== 401) return
  clearToken()
  // 用 BASE_URL 拼接，保持与 vite base 一致
  if (!window.location.pathname.endsWith('/login')) {
    window.location.assign(import.meta.env.BASE_URL + 'login')
  }
}
