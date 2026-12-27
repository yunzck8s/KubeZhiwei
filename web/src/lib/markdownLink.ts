import { sanitizeKubeaNavTarget } from './navSanitize.ts'
import { normalizeWorkspacePath } from './aiInspectorModel.ts'

export type MarkdownLinkAction =
  | { kind: 'external'; href: string }
  | { kind: 'artifact'; path: string }
  | { kind: 'navigate'; href: string }
  | { kind: 'hash'; hash: string }
  | { kind: 'blocked' }
  | { kind: 'noop' }

const SCHEME_RE = /^([a-zA-Z][a-zA-Z0-9+.-]*):/
const FILE_EXT_RE = /\.[a-zA-Z0-9]{1,8}$/

function safeDecodePath(raw: string): string {
  try {
    return decodeURIComponent(raw)
  } catch {
    return raw
  }
}

function stripArtifactSchemes(raw: string): string {
  let s = raw.trim()
  if (/^sandbox:/i.test(s)) {
    s = s.replace(/^sandbox:/i, '')
  } else if (/^file:\/\//i.test(s)) {
    s = s.replace(/^file:\/\//i, '')
    if (/^localhost\//i.test(s)) {
      s = s.slice('localhost'.length)
    }
  }
  return s
}

function baseNameOf(path: string): string {
  const norm = path.replace(/\\/g, '/')
  const idx = norm.lastIndexOf('/')
  return idx >= 0 ? norm.slice(idx + 1) : norm
}

function toRelativeArtifactCandidate(raw: string): string {
  const pathOnly = safeDecodePath(raw.split(/[?#]/, 1)[0] ?? '').trim().replace(/\\/g, '/')
  if (!pathOnly) return ''
  const wsNorm = normalizeWorkspacePath(pathOnly)
  if (wsNorm) return wsNorm
  if (pathOnly.startsWith('/') && !pathOnly.startsWith('//')) {
    return normalizeWorkspacePath(pathOnly.replace(/^\/+/, ''))
  }
  return ''
}

function matchKnownWorkspaceFile(
  candidate: string,
  knownWorkspaceFiles: readonly string[],
): string | null {
  if (!candidate || knownWorkspaceFiles.length === 0) return null
  const normalizedKnown = knownWorkspaceFiles
    .map((f) => normalizeWorkspacePath(f))
    .filter(Boolean)

  for (const kf of normalizedKnown) {
    if (kf === candidate) return kf
  }
  const candBase = baseNameOf(candidate)
  if (candBase) {
    for (const kf of normalizedKnown) {
      if (baseNameOf(kf) === candBase) return kf
    }
  }
  return null
}

/**
 * 识别 Markdown 链接语义：
 * - 外链（http/https/mailto/tel）→ 新标签页打开
 * - 会话工作区产物（相对路径、URL 编码中文文件名、/workspaces/<id>/...、sandbox:/file:// 协议前缀或已知产物匹配）→ 在右侧产物面板内预览
 * - 站内白名单路由（/hosts、/alerts 等）→ SPA 路由跳转
 * - 危险协议（javascript:/data:/vbscript:）或无法解析的相对路径 → 阻止跳回首页 /overview
 */
export function classifyMarkdownHref(
  rawHref: string | undefined | null,
  opts?: {
    knownWorkspaceFiles?: readonly string[]
    hasArtifactHandler?: boolean
  },
): MarkdownLinkAction {
  const trimmed = (rawHref ?? '').trim()
  if (!trimmed) return { kind: 'noop' }

  if (trimmed.startsWith('#')) {
    return { kind: 'hash', hash: trimmed }
  }

  const withoutPrefix = stripArtifactSchemes(trimmed)
  const hadArtifactPrefix = withoutPrefix !== trimmed

  const isWindowsDrive = /^[a-zA-Z]:[/\\]/.test(withoutPrefix)
  if (!isWindowsDrive) {
    const schemeMatch = SCHEME_RE.exec(withoutPrefix)
    if (schemeMatch) {
      if (!hadArtifactPrefix) {
        const scheme = schemeMatch[1].toLowerCase()
        if (scheme === 'http' || scheme === 'https' || scheme === 'mailto' || scheme === 'tel') {
          return { kind: 'external', href: trimmed }
        }
      }
      return { kind: 'blocked' }
    }
  }

  const candidate = toRelativeArtifactCandidate(withoutPrefix)
  const known = opts?.knownWorkspaceFiles ?? []

  const matched = matchKnownWorkspaceFile(candidate, known)
  if (matched) {
    return { kind: 'artifact', path: matched }
  }

  // 若是显式站内路由（如 /alerts、/workloads/pod/ns/name），按站内路由跳转（排除 /workspaces/...）
  const isWorkspaceAbs = /(?:^|\/)workspaces\/[^/]+\//.test(withoutPrefix)
  if (!hadArtifactPrefix && !isWorkspaceAbs && trimmed.startsWith('/')) {
    const navHref = sanitizeKubeaNavTarget(trimmed)
    if (navHref) {
      return { kind: 'navigate', href: navHref }
    }
  }

  if (opts?.hasArtifactHandler && candidate) {
    const isLeadingSlashRouteLike = withoutPrefix.startsWith('/') && !isWorkspaceAbs
    if (!isLeadingSlashRouteLike || FILE_EXT_RE.test(baseNameOf(candidate))) {
      return { kind: 'artifact', path: candidate }
    }
  }

  return { kind: 'noop' }
}
