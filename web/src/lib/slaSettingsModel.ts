import type { MonitorSLASettings, ServiceRouteMapping } from '../api/monitor.ts'

export const DEFAULT_WS_PATHS = ['/ws', '*/ws/*', '*/websocket*', '/socket.io/*'] as const
export const DEFAULT_LATENCY_EXEMPT_PATHS = ['*oss*', '*upload*', '*download*', '*export*'] as const

export type SlaPresetId = 'strict' | 'balanced' | 'relaxed'
export type SlaPresetDetectResult = SlaPresetId | 'custom'

export interface SlaSettingsDraft {
  alertEnabled: boolean
  checkIntervalSeconds: number | null
  evalWindowMinutes: number | null
  longWindowMinutes: number | null
  yesterdayPadMinutes: number | null
  minRequests: number | null
  longWindowMinRequests: number | null
  sustainCycles: number | null
  resolveCycles: number | null
  opsReleaseLookbackHours: number | null

  error5xxEnabled: boolean
  error5xxRateP2Pct: number | null
  error5xxRateP1Pct: number | null
  error5xxMinCount: number | null

  latencyEnabled: boolean
  latencyIncreaseP2Pct: number | null
  latencyIncreaseP1Pct: number | null
  latencyMinP95Ms: number | null
  latencyMinDeltaMs: number | null
  latencyP1FloorMs: number | null
  latencyExemptPaths: string[]

  slowCancelEnabled: boolean
  slowCancelRateP3Pct: number | null
  slowCancelMinSeconds: number | null
  slowCancelMinCount: number | null

  client4xxEnabled: boolean
  client4xxRateP3Pct: number | null
  client4xxMinCount: number | null
  client4xxIgnore404: boolean

  ignoreWebSocket: boolean
  websocketPaths: string[]
  ignoredPaths: string[]
  serviceMappings: ServiceRouteMapping[]
}

export type SlaPresetPatch = Pick<
  SlaSettingsDraft,
  | 'evalWindowMinutes'
  | 'longWindowMinutes'
  | 'yesterdayPadMinutes'
  | 'minRequests'
  | 'longWindowMinRequests'
  | 'sustainCycles'
  | 'resolveCycles'
  | 'error5xxRateP2Pct'
  | 'error5xxRateP1Pct'
  | 'error5xxMinCount'
  | 'latencyIncreaseP2Pct'
  | 'latencyIncreaseP1Pct'
  | 'latencyMinP95Ms'
  | 'latencyMinDeltaMs'
  | 'latencyP1FloorMs'
  | 'slowCancelRateP3Pct'
  | 'slowCancelMinSeconds'
  | 'slowCancelMinCount'
  | 'client4xxRateP3Pct'
  | 'client4xxMinCount'
  | 'client4xxIgnore404'
>

export interface SlaPresetDefinition {
  id: SlaPresetId
  label: string
  description: string
  patch: SlaPresetPatch
}

export const SLA_PRESETS: readonly SlaPresetDefinition[] = [
  {
    id: 'strict',
    label: '严格',
    description: '低延迟容忍与快速触发，适合高可用核心交易链路',
    patch: {
      evalWindowMinutes: 3,
      longWindowMinutes: 30,
      yesterdayPadMinutes: 10,
      minRequests: 10,
      longWindowMinRequests: 50,
      sustainCycles: 2,
      resolveCycles: 3,
      error5xxRateP2Pct: 0.5,
      error5xxRateP1Pct: 2,
      error5xxMinCount: 3,
      latencyIncreaseP2Pct: 50,
      latencyIncreaseP1Pct: 100,
      latencyMinP95Ms: 1000,
      latencyMinDeltaMs: 500,
      latencyP1FloorMs: 3000,
      slowCancelRateP3Pct: 1,
      slowCancelMinSeconds: 2,
      slowCancelMinCount: 3,
      client4xxRateP3Pct: 5,
      client4xxMinCount: 5,
      client4xxIgnore404: true,
    },
  },
  {
    id: 'balanced',
    label: '均衡·推荐',
    description: '兼顾灵敏度与抗抖动，推荐绝大多数生产服务使用',
    patch: {
      evalWindowMinutes: 10,
      longWindowMinutes: 60,
      yesterdayPadMinutes: 15,
      minRequests: 50,
      longWindowMinRequests: 100,
      sustainCycles: 5,
      resolveCycles: 5,
      error5xxRateP2Pct: 1,
      error5xxRateP1Pct: 5,
      error5xxMinCount: 5,
      latencyIncreaseP2Pct: 100,
      latencyIncreaseP1Pct: 200,
      latencyMinP95Ms: 3000,
      latencyMinDeltaMs: 2000,
      latencyP1FloorMs: 10000,
      slowCancelRateP3Pct: 3,
      slowCancelMinSeconds: 3,
      slowCancelMinCount: 5,
      client4xxRateP3Pct: 10,
      client4xxMinCount: 10,
      client4xxIgnore404: true,
    },
  },
  {
    id: 'relaxed',
    label: '宽松',
    description: '较高样本与阈值门槛，减少低流量或长尾毛刺误报',
    patch: {
      evalWindowMinutes: 15,
      longWindowMinutes: 120,
      yesterdayPadMinutes: 20,
      minRequests: 100,
      longWindowMinRequests: 200,
      sustainCycles: 6,
      resolveCycles: 6,
      error5xxRateP2Pct: 2,
      error5xxRateP1Pct: 10,
      error5xxMinCount: 10,
      latencyIncreaseP2Pct: 150,
      latencyIncreaseP1Pct: 300,
      latencyMinP95Ms: 4000,
      latencyMinDeltaMs: 3000,
      latencyP1FloorMs: 15000,
      slowCancelRateP3Pct: 5,
      slowCancelMinSeconds: 5,
      slowCancelMinCount: 10,
      client4xxRateP3Pct: 20,
      client4xxMinCount: 20,
      client4xxIgnore404: true,
    },
  },
] as const

function ratioToPct(ratio: number | undefined, fallbackRatio: number): number {
  const valid = typeof ratio === 'number' && Number.isFinite(ratio) && ratio > 0 ? ratio : fallbackRatio
  return Number((valid * 100).toFixed(4))
}

function pctToRatio(pct: number): number {
  return Number((pct / 100).toFixed(6))
}

function positiveOr(value: number | undefined, fallback: number): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : fallback
}

export function settingsToDraft(cfg: MonitorSLASettings): SlaSettingsDraft {
  return {
    alertEnabled: cfg.alert_enabled ?? true,
    checkIntervalSeconds: positiveOr(cfg.check_interval_seconds, 60),
    evalWindowMinutes: positiveOr(cfg.eval_window_minutes ?? cfg.short_window_minutes, 10),
    longWindowMinutes: positiveOr(cfg.long_window_minutes, 60),
    yesterdayPadMinutes: cfg.yesterday_pad_minutes ?? 15,
    minRequests: positiveOr(cfg.min_requests ?? cfg.short_window_min_requests, 50),
    longWindowMinRequests: positiveOr(cfg.long_window_min_requests, 100),
    sustainCycles: positiveOr(cfg.sustain_cycles, 5),
    resolveCycles: positiveOr(cfg.resolve_cycles, 5),
    opsReleaseLookbackHours: positiveOr(cfg.ops_release_lookback_hours, 24),

    error5xxEnabled: cfg.error_5xx_enabled ?? true,
    error5xxRateP2Pct: ratioToPct(cfg.error_5xx_rate_p2 ?? cfg.interface_p95_error_rate_p2, 0.01),
    error5xxRateP1Pct: ratioToPct(cfg.error_5xx_rate_p1 ?? cfg.interface_p95_error_rate_p1, 0.05),
    error5xxMinCount: positiveOr(cfg.error_5xx_min_count, 5),

    latencyEnabled: cfg.latency_enabled ?? true,
    latencyIncreaseP2Pct: ratioToPct(cfg.latency_increase_p2, 1.0),
    latencyIncreaseP1Pct: ratioToPct(cfg.latency_increase_p1 ?? cfg.interface_p95_fluctuation_p1, 2.0),
    latencyMinP95Ms: cfg.latency_min_p95_ms ?? 3000,
    latencyMinDeltaMs: cfg.latency_min_delta_ms ?? cfg.fluctuation_min_delta_ms ?? 2000,
    latencyP1FloorMs: cfg.latency_p1_floor_ms ?? 10000,
    latencyExemptPaths: cfg.latency_exempt_paths
      ? [...cfg.latency_exempt_paths]
      : [...DEFAULT_LATENCY_EXEMPT_PATHS],

    slowCancelEnabled: cfg.slow_cancel_enabled ?? true,
    slowCancelRateP3Pct: ratioToPct(cfg.slow_cancel_rate_p3, 0.03),
    slowCancelMinSeconds: positiveOr(cfg.slow_cancel_min_seconds, 3),
    slowCancelMinCount: positiveOr(cfg.slow_cancel_min_count, 5),

    client4xxEnabled: cfg.client_4xx_enabled ?? true,
    client4xxRateP3Pct: ratioToPct(cfg.client_4xx_rate_p3, 0.10),
    client4xxMinCount: positiveOr(cfg.client_4xx_min_count, 10),
    client4xxIgnore404: cfg.client_4xx_ignore_404 ?? true,

    ignoreWebSocket: cfg.ignore_websocket ?? true,
    websocketPaths: cfg.websocket_paths ? [...cfg.websocket_paths] : [...DEFAULT_WS_PATHS],
    ignoredPaths: cfg.ignored_paths ? [...cfg.ignored_paths] : [],
    serviceMappings: (cfg.service_mappings ?? []).map((m) => ({ ...m })),
  }
}

export function applyPresetToDraft(draft: SlaSettingsDraft, presetId: SlaPresetId): SlaSettingsDraft {
  const preset = SLA_PRESETS.find((p) => p.id === presetId)
  if (!preset) return draft
  return {
    ...draft,
    ...preset.patch,
  }
}

export function detectActivePreset(draft: SlaSettingsDraft): SlaPresetDetectResult {
  for (const preset of SLA_PRESETS) {
    const keys = Object.keys(preset.patch) as (keyof SlaPresetPatch)[]
    const matched = keys.every((k) => draft[k] === preset.patch[k])
    if (matched) return preset.id
  }
  return 'custom'
}

function checkBounds(
  val: number | null,
  label: string,
  min: number,
  max: number,
  exclusiveMin = false,
): string | null {
  if (val == null || !Number.isFinite(val)) {
    return `请填写「${label}」`
  }
  if (exclusiveMin ? val <= min : val < min) {
    return `「${label}」必须${exclusiveMin ? '大于' : '不小于'} ${min}`
  }
  if (val > max) {
    return `「${label}」不能超过 ${max}`
  }
  return null
}

function normalizePatterns(paths: string[]): string[] {
  const out: string[] = []
  const seen = new Set<string>()
  for (const raw of paths) {
    const trimmed = raw.trim()
    if (!trimmed) continue
    const key = trimmed.toLowerCase()
    if (seen.has(key)) continue
    seen.add(key)
    out.push(trimmed)
  }
  return out
}

export interface SlaDraftError {
  error: string
  /** 出错的草稿字段（表单把错误显示在该字段下面） */
  field: keyof SlaSettingsDraft
}

/** 校验草稿，只返回第一个错误（与保存时 toast 的行为一致）；通过返回 null */
export function validateSlaDraft(draft: SlaSettingsDraft): SlaDraftError | null {
  const checks: [keyof SlaSettingsDraft, string | null][] = [
    ['checkIntervalSeconds', checkBounds(draft.checkIntervalSeconds, '巡检周期', 10, 600)],
    ['evalWindowMinutes', checkBounds(draft.evalWindowMinutes, '评估短窗口', 1, 30)],
    ['longWindowMinutes', checkBounds(draft.longWindowMinutes, '基线长窗口', 5, 1440)],
    ['yesterdayPadMinutes', checkBounds(draft.yesterdayPadMinutes, '昨日同时段容差', 0, 30)],
    ['minRequests', checkBounds(draft.minRequests, '短窗最小请求数', 1, 1000000)],
    ['longWindowMinRequests', checkBounds(draft.longWindowMinRequests, '长窗最小请求数', 1, 10000000)],
    ['sustainCycles', checkBounds(draft.sustainCycles, '连续触发轮数', 1, 20)],
    ['resolveCycles', checkBounds(draft.resolveCycles, '连续恢复确认轮数', 1, 20)],
    ['opsReleaseLookbackHours', checkBounds(draft.opsReleaseLookbackHours, '发布变更回溯窗口', 1, 168)],

    ['error5xxRateP2Pct', checkBounds(draft.error5xxRateP2Pct, '5xx P2 警告阈值', 0, 100, true)],
    ['error5xxRateP1Pct', checkBounds(draft.error5xxRateP1Pct, '5xx P1 严重阈值', 0, 100, true)],
    ['error5xxMinCount', checkBounds(draft.error5xxMinCount, '5xx 最小失败次数', 1, 100000)],

    ['latencyIncreaseP2Pct', checkBounds(draft.latencyIncreaseP2Pct, 'P95 延迟 P2 涨幅阈值', 10, 1000)],
    ['latencyIncreaseP1Pct', checkBounds(draft.latencyIncreaseP1Pct, 'P95 延迟 P1 涨幅阈值', 10, 2000)],
    ['latencyMinP95Ms', checkBounds(draft.latencyMinP95Ms, 'P95 最低触发门槛', 100, 60000)],
    ['latencyMinDeltaMs', checkBounds(draft.latencyMinDeltaMs, 'P95 最小绝对增量', 0, 60000)],
    ['latencyP1FloorMs', checkBounds(draft.latencyP1FloorMs, 'P95 P1 绝对耗时底线', 0, 120000)],

    ['slowCancelRateP3Pct', checkBounds(draft.slowCancelRateP3Pct, '499 慢取消比例阈值', 0, 100, true)],
    ['slowCancelMinSeconds', checkBounds(draft.slowCancelMinSeconds, '499 慢请求最小耗时', 0.5, 120)],
    ['slowCancelMinCount', checkBounds(draft.slowCancelMinCount, '499 最小取消次数', 1, 100000)],

    ['client4xxRateP3Pct', checkBounds(draft.client4xxRateP3Pct, '4xx 错误率阈值', 0, 100, true)],
    ['client4xxMinCount', checkBounds(draft.client4xxMinCount, '4xx 最小失败次数', 1, 100000)],
  ]

  const firstErr = checks.find(([, e]) => e !== null)
  if (firstErr) {
    return { error: firstErr[1] as string, field: firstErr[0] }
  }

  const evalWin = Math.round(draft.evalWindowMinutes!)
  const longWin = Math.round(draft.longWindowMinutes!)
  if (longWin < evalWin * 2) {
    return { error: `基线长窗口（${longWin}m）必须至少为评估短窗口（${evalWin}m）的 2 倍`, field: 'longWindowMinutes' }
  }

  if (draft.error5xxRateP1Pct! < draft.error5xxRateP2Pct!) {
    return { error: '5xx 严重告警阈值 (P1) 不能低于警告阈值 (P2)', field: 'error5xxRateP1Pct' }
  }

  if (draft.latencyIncreaseP1Pct! < draft.latencyIncreaseP2Pct!) {
    return { error: 'P95 延迟严重涨幅阈值 (P1) 不能低于警告涨幅阈值 (P2)', field: 'latencyIncreaseP1Pct' }
  }

  for (const [field, label, list] of [
    ['websocketPaths', 'WebSocket 过滤路径', draft.websocketPaths],
    ['ignoredPaths', '自定义忽略路径', draft.ignoredPaths],
    ['latencyExemptPaths', '延迟告警豁免路径', draft.latencyExemptPaths],
  ] as const) {
    for (const raw of list) {
      const trimmed = raw.trim()
      if (trimmed && /^\*+$/.test(trimmed)) {
        return { error: `${label}中的 "${trimmed}" 不能仅包含通配符 *`, field }
      }
    }
  }

  return null
}

export function validateAndBuildSettings(
  draft: SlaSettingsDraft,
  base: MonitorSLASettings,
): { settings?: MonitorSLASettings; error?: string; field?: keyof SlaSettingsDraft } {
  const invalid = validateSlaDraft(draft)
  if (invalid) return invalid

  const evalWin = Math.round(draft.evalWindowMinutes!)
  const longWin = Math.round(draft.longWindowMinutes!)
  const cleanedMappings = draft.serviceMappings
    .map((m) => ({
      path_prefix: m.path_prefix.trim(),
      service: m.service.trim(),
      deployment: m.deployment?.trim() || undefined,
    }))
    .filter((m) => m.path_prefix && m.service)

  const minReq = Math.round(draft.minRequests!)
  const minDeltaMs = Math.round(draft.latencyMinDeltaMs!)
  const errP2 = pctToRatio(draft.error5xxRateP2Pct!)
  const errP1 = pctToRatio(draft.error5xxRateP1Pct!)
  const latP2 = pctToRatio(draft.latencyIncreaseP2Pct!)
  const latP1 = pctToRatio(draft.latencyIncreaseP1Pct!)

  return {
    settings: {
      ...base,
      rule_schema_version: 2,
      alert_enabled: draft.alertEnabled,
      check_interval_seconds: Math.round(draft.checkIntervalSeconds!),
      eval_window_minutes: evalWin,
      short_window_minutes: evalWin,
      long_window_minutes: longWin,
      yesterday_pad_minutes: Math.round(draft.yesterdayPadMinutes!),
      min_requests: minReq,
      short_window_min_requests: minReq,
      long_window_min_requests: Math.round(draft.longWindowMinRequests!),
      fluctuation_min_delta_ms: minDeltaMs,
      sustain_cycles: Math.round(draft.sustainCycles!),
      resolve_cycles: Math.round(draft.resolveCycles!),
      ops_release_lookback_hours: Math.round(draft.opsReleaseLookbackHours!),

      error_5xx_enabled: draft.error5xxEnabled,
      error_5xx_rate_p2: errP2,
      error_5xx_rate_p1: errP1,
      error_5xx_min_count: Math.round(draft.error5xxMinCount!),

      latency_enabled: draft.latencyEnabled,
      latency_increase_p2: latP2,
      latency_increase_p1: latP1,
      latency_min_p95_ms: Math.round(draft.latencyMinP95Ms!),
      latency_min_delta_ms: minDeltaMs,
      latency_p1_floor_ms: Math.round(draft.latencyP1FloorMs!),
      latency_exempt_paths: normalizePatterns(draft.latencyExemptPaths),

      slow_cancel_enabled: draft.slowCancelEnabled,
      slow_cancel_rate_p3: pctToRatio(draft.slowCancelRateP3Pct!),
      slow_cancel_min_seconds: Number(draft.slowCancelMinSeconds!.toFixed(2)),
      slow_cancel_min_count: Math.round(draft.slowCancelMinCount!),

      client_4xx_enabled: draft.client4xxEnabled,
      client_4xx_rate_p3: pctToRatio(draft.client4xxRateP3Pct!),
      client_4xx_min_count: Math.round(draft.client4xxMinCount!),
      client_4xx_ignore_404: draft.client4xxIgnore404,

      // Sync legacy v1 fields for compatibility
      interface_p99_error_rate_p3: base.interface_p99_error_rate_p3 ?? errP2,
      interface_p95_error_rate_p2: errP2,
      interface_p95_error_rate_p1: errP1,
      interface_p95_fluctuation_p1: latP1,
      service_p99_error_rate_p1: base.service_p99_error_rate_p1 ?? errP1,
      service_p95_fluctuation_p1: base.service_p95_fluctuation_p1 ?? latP2,

      ignore_websocket: draft.ignoreWebSocket,
      websocket_paths: normalizePatterns(draft.websocketPaths),
      ignored_paths: normalizePatterns(draft.ignoredPaths),
      service_mappings: cleanedMappings,
    },
  }
}

export function formatErrorRateHint(pct: number | null): string {
  if (pct == null || !Number.isFinite(pct) || pct <= 0) {
    return '请输入大于 0 的比例阈值'
  }
  for (const base of [100, 1000, 10000, 100000]) {
    const count = (pct / 100) * base
    const rounded = Math.round(count)
    if (rounded >= 1 && Math.abs(count - rounded) < 1e-6) {
      return `= 每 ${base} 次请求失败超 ${rounded} 次时告警`
    }
  }
  const fallbackBase = pct >= 1 ? 100 : 1000
  const fallbackCount = Number(((pct / 100) * fallbackBase).toFixed(2))
  return `= 每 ${fallbackBase} 次请求失败超 ${fallbackCount} 次时告警`
}

export function formatLatencyGainHint(pct: number | null): string {
  if (pct == null || !Number.isFinite(pct) || pct <= 0) {
    return '请输入大于 0 的涨幅阈值'
  }
  const multiplier = 1 + pct / 100
  const formatted =
    Math.abs(multiplier * 10 - Math.round(multiplier * 10)) < 1e-6
      ? multiplier.toFixed(1)
      : String(Number(multiplier.toFixed(2)))
  return `= P95 耗时涨至基线 ${formatted} 倍时告警`
}
