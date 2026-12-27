// 产物面板的文件类型常量与纯函数（零 React / DOM 依赖）
export const MONO = 'var(--cds-font-mono)' // taste-skill-ignore: code editor and file path

export const HTML_EXT = /\.html?$/i
export const MD_EXT = /\.(md|markdown)$/i
export const IMG_EXT = /\.(png|jpe?g|gif|webp|svg)$/i
export const PDF_EXT = /\.pdf$/i
export const MERMAID_EXT = /\.(mmd|mermaid)$/i
export const OFFICE_EXT = /\.(docx?|xlsx?|pptx?)$/i
export const ARCHIVE_EXT = /\.(zip|tar|gz|tgz|xz|bz2|7z|rar)$/i

export type ArtifactSemanticKind =
  | 'html'
  | 'markdown'
  | 'pdf'
  | 'mermaid'
  | 'image'
  | 'office'
  | 'code'

export const LANG_BY_EXT: Record<string, string> = {
  js: 'javascript',
  mjs: 'javascript',
  cjs: 'javascript',
  jsx: 'javascript',
  ts: 'typescript',
  mts: 'typescript',
  cts: 'typescript',
  tsx: 'typescript',
  css: 'css',
  html: 'xml',
  htm: 'xml',
  xml: 'xml',
  json: 'json',
  a2ui: 'json',
  ipynb: 'json',
  yaml: 'yaml',
  yml: 'yaml',
  go: 'go',
  py: 'python',
  sh: 'bash',
  bash: 'bash',
  sql: 'sql',
  md: 'markdown',
  markdown: 'markdown',
}

export function langOf(path: string): string {
  const base = path.split('/').pop() ?? ''
  if (/^dockerfile$/i.test(base)) return 'dockerfile'
  const ext = base.includes('.') ? (base.split('.').pop() ?? '').toLowerCase() : ''
  return LANG_BY_EXT[ext] ?? 'plaintext'
}

export const baseName = (p: string) => p.split('/').pop() ?? p

export function getArtifactSemanticKind(path: string): ArtifactSemanticKind {
  if (HTML_EXT.test(path)) return 'html'
  if (PDF_EXT.test(path)) return 'pdf'
  if (MD_EXT.test(path)) return 'markdown'
  if (MERMAID_EXT.test(path)) return 'mermaid'
  if (IMG_EXT.test(path)) return 'image'
  if (OFFICE_EXT.test(path)) return 'office'
  return 'code'
}

export function getArtifactIconTone(kind: ArtifactSemanticKind): { bg: string; color: string } {
  switch (kind) {
    case 'html':
    case 'markdown':
    case 'pdf':
      return { bg: 'var(--cds-tint-interact)', color: 'var(--cds-interact-text)' }
    case 'mermaid':
    case 'image':
      return { bg: 'var(--cds-tint-brand)', color: 'var(--cds-clay)' }
    case 'office':
      return { bg: 'var(--cds-tint-success)', color: 'var(--cds-success)' }
    case 'code':
    default:
      return { bg: 'var(--cds-surface-3)', color: 'var(--cds-text-secondary)' }
  }
}

export function getArtifactDisplayLabel(path: string): string {
  const name = baseName(path).toLowerCase()
  const dotIdx = name.lastIndexOf('.')
  const ext = dotIdx > 0 && dotIdx < name.length - 1 ? name.slice(dotIdx + 1) : ''
  switch (ext) {
    case 'doc':
    case 'docx':
      return 'Word 文档'
    case 'xls':
    case 'xlsx':
      return 'Excel 表格'
    case 'ppt':
    case 'pptx':
      return 'PowerPoint 演示文稿'
    case 'pdf':
      return 'PDF 文档'
    case 'html':
    case 'htm':
      return 'HTML 页面'
    case 'md':
    case 'markdown':
      return 'Markdown 文档'
    case 'mmd':
    case 'mermaid':
      return 'Mermaid 图表'
    case 'png':
    case 'jpg':
    case 'jpeg':
    case 'gif':
    case 'webp':
    case 'svg':
      return '图像文件'
    case 'zip':
    case 'tar':
    case 'gz':
    case 'tgz':
    case 'xz':
    case 'bz2':
    case '7z':
    case 'rar':
      return '压缩归档'
    default:
      return ext ? `${ext.toUpperCase()} 文件` : '二进制文件'
  }
}

export function normalizeArtifactMtimeIso(mtime?: string | number): string | null {
  if (typeof mtime === 'number') {
    if (!Number.isFinite(mtime) || mtime <= 0) return null
    const d = new Date(mtime < 1e12 ? mtime * 1000 : mtime)
    return Number.isNaN(d.getTime()) ? null : d.toISOString()
  }
  if (typeof mtime === 'string' && mtime.trim()) {
    return mtime
  }
  return null
}
