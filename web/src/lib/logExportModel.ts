// 纯函数：知微台完整日志导出（export_logs）清单解析与下载路径构造（零 React/DOM/fetch 依赖）。
import type { LogExportFormat, LogExportParams } from '../api/logsTypes.ts'

export type LogExportSource = 'unified' | 'k8s_pod'
export type LogExportDownloadMode = 'artifact' | 'live_export'

export interface ParsedLogExportResult {
  source: LogExportSource | string
  download_mode: LogExportDownloadMode
  ref_id?: string
  live_export_params?: LogExportParams
  filename: string
  format: LogExportFormat | string
  rows: number
  bytes: number
  truncated: boolean
  truncate_reason?: string
  sha256?: string
  expires_at?: string
  warnings: string[]
  hint?: string
}

export function buildAgentLogExportDownloadPath(sessionId: string, refId: string): string {
  return `/api/agent/sessions/${encodeURIComponent(sessionId)}/log-exports/${encodeURIComponent(refId)}/download`
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  if (bytes < 1024) return `${Math.round(bytes)} B`
  const kib = bytes / 1024
  if (kib < 1024) return `${kib.toFixed(kib >= 100 ? 0 : 1)} KiB`
  const mib = kib / 1024
  if (mib < 1024) return `${mib.toFixed(mib >= 100 ? 0 : 1)} MiB`
  return `${(mib / 1024).toFixed(2)} GiB`
}

function asObject(raw: unknown): Record<string, unknown> | null {
  if (!raw) return null
  if (typeof raw === 'object' && !Array.isArray(raw)) {
    return raw as Record<string, unknown>
  }
  if (typeof raw === 'string') {
    const trimmed = raw.trim()
    if (!trimmed) return null
    try {
      const parsed = JSON.parse(trimmed) as unknown
      if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
        return parsed as Record<string, unknown>
      }
    } catch {
      const start = trimmed.indexOf('{')
      const end = trimmed.lastIndexOf('}')
      if (start >= 0 && end > start) {
        try {
          const parsed = JSON.parse(trimmed.slice(start, end + 1)) as unknown
          if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
            return parsed as Record<string, unknown>
          }
        } catch {
          return null
        }
      }
    }
  }
  return null
}

function toFiniteNumber(v: unknown): number {
  if (typeof v === 'number' && Number.isFinite(v)) return v
  if (typeof v === 'string' && v.trim()) {
    const n = Number(v.trim())
    if (Number.isFinite(n)) return n
  }
  return 0
}

function toStringOrUndefined(v: unknown): string | undefined {
  if (typeof v !== 'string') return undefined
  const t = v.trim()
  return t || undefined
}

function parseLiveExportParams(raw: unknown): LogExportParams | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined
  const rec = raw as Record<string, unknown>
  const out: LogExportParams = {}
  if (typeof rec.cluster === 'string' && rec.cluster.trim()) out.cluster = rec.cluster.trim()
  if (typeof rec.q === 'string' && rec.q.trim()) out.q = rec.q.trim()
  else if (typeof rec.query === 'string' && rec.query.trim()) out.q = rec.query.trim()
  if (typeof rec.start === 'string' && rec.start.trim()) out.start = rec.start.trim()
  if (typeof rec.end === 'string' && rec.end.trim()) out.end = rec.end.trim()
  if (typeof rec.format === 'string' && rec.format.trim()) out.format = rec.format.trim() as LogExportFormat
  if (rec.order === 'asc' || rec.order === 'desc') out.order = rec.order
  const limit = toFiniteNumber(rec.limit)
  if (limit > 0) out.limit = limit
  if (Array.isArray(rec.fields)) {
    const fields = rec.fields.filter((f): f is string => typeof f === 'string' && f.trim().length > 0)
    if (fields.length > 0) out.fields = fields
  }
  if (typeof rec.filename === 'string' && rec.filename.trim()) out.filename = rec.filename.trim()
  return out
}

export function parseLogExportToolResult(raw: unknown): ParsedLogExportResult | null {
  const rec = asObject(raw)
  if (!rec) return null
  const payload =
    asObject(rec.download_mode ? rec : rec.result) ??
    asObject(rec.data) ??
    rec

  const rawMode = toStringOrUndefined(payload.download_mode)
  const refId = toStringOrUndefined(payload.ref_id)
  const liveParams = parseLiveExportParams(payload.live_export_params)
  const downloadMode: LogExportDownloadMode | null =
    rawMode === 'live_export'
      ? 'live_export'
      : rawMode === 'artifact'
        ? 'artifact'
        : refId
          ? 'artifact'
          : liveParams
            ? 'live_export'
            : null

  if (!downloadMode) return null
  if (downloadMode === 'artifact' && !refId) return null
  if (downloadMode === 'live_export' && !liveParams) return null

  const format = toStringOrUndefined(payload.format) ?? liveParams?.format ?? 'log'
  const filename = toStringOrUndefined(payload.filename) ?? liveParams?.filename ?? `logs-export.${format}`
  const source = toStringOrUndefined(payload.source) ?? 'unified'
  const warnings = Array.isArray(payload.warnings)
    ? payload.warnings.filter((w): w is string => typeof w === 'string' && w.trim().length > 0)
    : []

  return {
    source,
    download_mode: downloadMode,
    ...(refId ? { ref_id: refId } : {}),
    ...(liveParams ? { live_export_params: liveParams } : {}),
    filename,
    format,
    rows: toFiniteNumber(payload.rows),
    bytes: toFiniteNumber(payload.bytes),
    truncated: payload.truncated === true,
    ...(toStringOrUndefined(payload.truncate_reason) ? { truncate_reason: toStringOrUndefined(payload.truncate_reason) } : {}),
    ...(toStringOrUndefined(payload.sha256) ? { sha256: toStringOrUndefined(payload.sha256) } : {}),
    ...(toStringOrUndefined(payload.expires_at) ? { expires_at: toStringOrUndefined(payload.expires_at) } : {}),
    warnings,
    ...(toStringOrUndefined(payload.hint) ? { hint: toStringOrUndefined(payload.hint) } : {}),
  }
}

export interface LogExportToolLike {
  id?: string
  name?: string
  preview?: string
  status?: string
}

export function extractLogExportsFromTools(
  tools: ReadonlyArray<LogExportToolLike>,
): Array<{ key: string; item: ParsedLogExportResult }> {
  const out: Array<{ key: string; item: ParsedLogExportResult }> = []
  const seen = new Set<string>()
  for (const t of tools) {
    const short = (t.name ?? '').replace(/^mcp__(kubea|kubernetes|k8s|vm)__/, '')
    if (short !== 'export_logs') continue
    if (t.status === 'error' || t.status === 'denied' || t.status === 'running') continue
    const parsed = parseLogExportToolResult(t.preview)
    if (!parsed) continue
    const dedupeKey =
      parsed.download_mode === 'artifact'
        ? `artifact:${parsed.ref_id}`
        : `live:${parsed.filename}:${parsed.live_export_params?.q ?? ''}:${parsed.live_export_params?.start ?? ''}:${parsed.live_export_params?.end ?? ''}`
    if (seen.has(dedupeKey)) continue
    seen.add(dedupeKey)
    out.push({ key: t.id ? `${t.id}:${dedupeKey}` : dedupeKey, item: parsed })
  }
  return out
}
