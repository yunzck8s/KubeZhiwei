export const ALLOWED_KUBEA_NAV_PREFIXES = [
  '/overview',
  '/nodes',
  '/workloads',
  '/services',
  '/storage',
  '/config',
  '/helm',
  '/crds',
  '/apm',
  '/grafana',
  '/nginx-analytics',
  '/alerts',
  '/events',
  '/sla',
  '/logs',
  '/hosts',
  '/diagnosis',
  '/ai-assistant',
  '/backup',
] as const

function hasControlOrBackslash(text: string): boolean {
  for (let i = 0; i < text.length; i += 1) {
    const code = text.charCodeAt(i)
    if (code < 0x20 || code === 0x7f || code === 0x5c) return true
  }
  return false
}

/** 站内安全深链白名单校验：仅放行 KubeZhiwei 控制台已知前缀路径，拦截外链、协议注入与路径穿越。 */
export function sanitizeKubeaNavTarget(rawUrl: string): string | null {
  if (typeof rawUrl !== 'string') return null
  const trimmed = rawUrl.trim()
  if (!trimmed) return null
  if (hasControlOrBackslash(trimmed)) return null
  if (!trimmed.startsWith('/') || trimmed.startsWith('//')) return null

  const lower = trimmed.toLowerCase()
  if (
    lower.includes('http:') ||
    lower.includes('https:') ||
    lower.includes('javascript:') ||
    lower.includes('data:') ||
    trimmed.includes('..')
  ) {
    return null
  }

  const pathname = trimmed.split(/[?#]/, 1)[0]
  if (pathname.includes('//')) return null

  let decodedPathname: string
  try {
    decodedPathname = decodeURIComponent(pathname)
  } catch {
    return null
  }
  const decodedLower = decodedPathname.toLowerCase()
  if (
    decodedPathname.includes('..') ||
    decodedPathname.includes('//') ||
    decodedPathname.includes('\\') ||
    decodedLower.includes('http:') ||
    decodedLower.includes('https:') ||
    decodedLower.includes('javascript:') ||
    decodedLower.includes('data:')
  ) {
    return null
  }

  const hasAllowedPrefix = ALLOWED_KUBEA_NAV_PREFIXES.some(
    (prefix) => pathname === prefix || pathname.startsWith(`${prefix}/`),
  )
  if (!hasAllowedPrefix) return null

  try {
    const parsed = new URL(trimmed, 'https://kubea.local')
    if (parsed.origin !== 'https://kubea.local') return null
    const parsedAllowed = ALLOWED_KUBEA_NAV_PREFIXES.some(
      (prefix) => parsed.pathname === prefix || parsed.pathname.startsWith(`${prefix}/`),
    )
    if (!parsedAllowed) return null
  } catch {
    return null
  }

  return trimmed
}
