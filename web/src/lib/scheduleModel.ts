// AI 定时巡检任务领域模型与纯函数工具（零 React/DOM 依赖，可直接由 node --test 执行）。
import { z } from 'zod'

export type ScheduleNotifyMode = 'auto_report' | 'agent_tool' | 'off'
export type ScheduleTriggerKind = 'cron' | 'manual'
export type ScheduleRunStatus = 'running' | 'succeeded' | 'failed' | 'canceled'
export type ScheduleHealthLevel = 'healthy' | 'warning' | 'critical' | 'unknown'
export type ScheduleWeComStatus = 'skipped' | 'sent' | 'partial' | 'failed'

export interface WeComTargetView {
  id: string
  remark: string
  source: 'config' | 'custom'
  masked_url: string
}

export interface AgentScheduleRunSummary {
  id: string
  trigger: ScheduleTriggerKind
  status: ScheduleRunStatus
  health_level: ScheduleHealthLevel
  session_id: string
  has_html_report: boolean
  wecom_status: ScheduleWeComStatus
  wecom_detail: string
  started_at: string
  finished_at: string
  duration_ms: number
  error: string
}

export interface AgentScheduleView {
  id: string
  name: string
  description: string
  builtin: boolean
  enabled: boolean
  cron: string
  timezone: string
  prompt: string
  provider_id: string
  model_id: string
  effort: string
  generate_html_report: boolean
  notify_mode: ScheduleNotifyMode
  wecom_targets: string[]
  allow_wecom_tool: boolean
  max_turns: number
  timeout_minutes: number
  created_at: string
  updated_at: string
  next_run_at: string
  running: boolean
  active_run_id: string
  last_run: AgentScheduleRunSummary | null
}

export interface AgentScheduleRun {
  id: string
  schedule_id: string
  schedule_name: string
  trigger: ScheduleTriggerKind
  status: ScheduleRunStatus
  health_level: ScheduleHealthLevel
  session_id: string
  report_file: string
  has_html_report: boolean
  summary_markdown: string
  wecom_status: ScheduleWeComStatus
  wecom_detail: string
  provider_name: string
  model_id: string
  input_tokens: number
  output_tokens: number
  cost_usd: number
  error: string
  started_at: string
  finished_at: string
  duration_ms: number
}

export interface AgentSchedulePayload {
  name: string
  description?: string
  enabled?: boolean
  cron: string
  timezone?: string
  prompt: string
  provider_id?: string
  model_id?: string
  effort?: string
  generate_html_report?: boolean
  notify_mode?: ScheduleNotifyMode
  wecom_targets?: string[]
  allow_wecom_tool?: boolean
  max_turns?: number
  timeout_minutes?: number
}

export interface CronPreviewResult {
  valid: boolean
  timezone: string
  next_runs: string[]
}

export type CadencePreset = 'hourly' | 'daily' | 'weekdays' | 'weekly' | 'custom'

export interface ScheduleCadenceConfig {
  preset: CadencePreset
  minute: number
  hour: number
  weekday: number
  customCron: string
}

export interface CronValidationResult {
  valid: boolean
  error?: string
  fields?: [string, string, string, string, string]
}

export type ScheduleStatusDotKind = 'ready' | 'running' | 'warning' | 'error' | 'muted' | 'unknown'

export interface ScheduleStatusMeta {
  label: string
  dotKind: ScheduleStatusDotKind
  color: string
  bgTint: string
}

export type ScheduleStatusFilter = 'all' | 'running' | 'enabled' | 'disabled'

export const COMMON_TIMEZONES: ReadonlyArray<{ value: string; label: string }> = [
  { value: 'Asia/Shanghai', label: 'Asia/Shanghai (中国标准时间 UTC+8)' },
  { value: 'UTC', label: 'UTC (协调世界时)' },
  { value: 'Asia/Tokyo', label: 'Asia/Tokyo (日本标准时间 UTC+9)' },
  { value: 'Asia/Singapore', label: 'Asia/Singapore (新加坡时间 UTC+8)' },
  { value: 'America/New_York', label: 'America/New_York (美东时间)' },
  { value: 'America/Los_Angeles', label: 'America/Los_Angeles (美西时间)' },
  { value: 'Europe/London', label: 'Europe/London (伦敦时间)' },
]

export const CADENCE_PRESET_OPTIONS: ReadonlyArray<{ value: CadencePreset; label: string }> = [
  { value: 'hourly', label: '每小时' },
  { value: 'daily', label: '每天' },
  { value: 'weekdays', label: '工作日' },
  { value: 'weekly', label: '每周' },
  { value: 'custom', label: '自定义' },
]

export const WEEKDAY_OPTIONS: ReadonlyArray<{ value: number; label: string }> = [
  { value: 1, label: '周一' },
  { value: 2, label: '周二' },
  { value: 3, label: '周三' },
  { value: 4, label: '周四' },
  { value: 5, label: '周五' },
  { value: 6, label: '周六' },
  { value: 0, label: '周日' },
]

const WEEKDAY_LABEL_MAP: Record<number, string> = {
  0: '周日',
  1: '周一',
  2: '周二',
  3: '周三',
  4: '周四',
  5: '周五',
  6: '周六',
  7: '周日',
}

const pad2 = (n: number): string => String(Math.trunc(n)).padStart(2, '0')

function clampInt(val: number, min: number, max: number, fallback: number): number {
  if (!Number.isFinite(val)) return fallback
  const n = Math.trunc(val)
  if (n < min) return min
  if (n > max) return max
  return n
}

function parseStrictInt(raw: string, min: number, max: number): number | null {
  if (!/^\d+$/.test(raw)) return null
  const n = Number(raw)
  if (!Number.isInteger(n) || n < min || n > max) return null
  return n
}

function stripCronTzPrefix(raw: string): { ok: boolean; fieldsRaw: string[]; error?: string } {
  const trimmed = raw.trim()
  if (!trimmed) return { ok: false, fieldsRaw: [], error: '请输入 Cron 表达式' }
  const tokens = trimmed.split(/\s+/)
  if (tokens[0]?.startsWith('CRON_TZ=')) {
    const tz = tokens[0].slice('CRON_TZ='.length).trim()
    if (!tz) return { ok: false, fieldsRaw: [], error: 'CRON_TZ 前缀缺少时区名' }
    return { ok: true, fieldsRaw: tokens.slice(1) }
  }
  return { ok: true, fieldsRaw: tokens }
}

const CRON_FIELD_SPECS: ReadonlyArray<{ name: string; min: number; max: number }> = [
  { name: '分钟', min: 0, max: 59 },
  { name: '小时', min: 0, max: 23 },
  { name: '日期', min: 1, max: 31 },
  { name: '月份', min: 1, max: 12 },
  { name: '星期', min: 0, max: 7 },
]

function validateCronField(field: string, min: number, max: number, label: string): string | null {
  if (!field) return `${label}字段不能为空`
  const segments = field.split(',')
  for (const seg of segments) {
    if (!seg) return `${label}字段包含空逗号项`
    const slashParts = seg.split('/')
    if (slashParts.length > 2) return `${label}字段步长语法无效`
    const rangePart = slashParts[0]
    if (slashParts.length === 2) {
      const step = parseStrictInt(slashParts[1], 1, max)
      if (step === null || step <= 0) return `${label}字段步长必须为正整数（1-${max}）`
    }
    if (rangePart === '*') continue
    const dashParts = rangePart.split('-')
    if (dashParts.length === 1) {
      if (parseStrictInt(dashParts[0], min, max) === null) {
        return `${label}字段值无效（允许 ${min}-${max}）`
      }
      continue
    }
    if (dashParts.length === 2) {
      const a = parseStrictInt(dashParts[0], min, max)
      const b = parseStrictInt(dashParts[1], min, max)
      if (a === null || b === null) return `${label}范围值无效（允许 ${min}-${max}）`
      if (a > b) return `${label}范围起始值不能大于结束值`
      continue
    }
    return `${label}字段格式无效`
  }
  return null
}

export function validateCronExpr(expr: string): CronValidationResult {
  const parsed = stripCronTzPrefix(expr)
  if (!parsed.ok) return { valid: false, error: parsed.error }
  if (parsed.fieldsRaw.length !== 5) {
    return { valid: false, error: '需为标准 5 段 Cron（分 时 日 月 周），如 0 9 * * *' }
  }
  for (let i = 0; i < 5; i++) {
    const spec = CRON_FIELD_SPECS[i]
    const err = validateCronField(parsed.fieldsRaw[i], spec.min, spec.max, spec.name)
    if (err) return { valid: false, error: err }
  }
  return {
    valid: true,
    fields: parsed.fieldsRaw as [string, string, string, string, string],
  }
}

export function cadenceToCron(cfg: ScheduleCadenceConfig): string {
  const m = clampInt(cfg.minute, 0, 59, 0)
  const h = clampInt(cfg.hour, 0, 23, 9)
  const rawWd = clampInt(cfg.weekday, 0, 7, 1)
  const wd = rawWd === 7 ? 0 : rawWd
  switch (cfg.preset) {
    case 'hourly':
      return `${m} * * * *`
    case 'daily':
      return `${m} ${h} * * *`
    case 'weekdays':
      return `${m} ${h} * * 1-5`
    case 'weekly':
      return `${m} ${h} * * ${wd}`
    case 'custom':
    default:
      return cfg.customCron.trim()
  }
}

export function cronToCadence(cron: string): ScheduleCadenceConfig {
  const trimmed = cron.trim()
  const parsed = stripCronTzPrefix(trimmed)
  if (!parsed.ok || parsed.fieldsRaw.length !== 5) {
    return { preset: 'custom', minute: 0, hour: 9, weekday: 1, customCron: trimmed }
  }
  const [minF, hourF, domF, monF, dowF] = parsed.fieldsRaw
  const cleanFive = parsed.fieldsRaw.join(' ')
  if (domF === '*' && monF === '*') {
    const m = parseStrictInt(minF, 0, 59)
    if (m !== null && hourF === '*' && dowF === '*') {
      return { preset: 'hourly', minute: m, hour: 9, weekday: 1, customCron: cleanFive }
    }
    const h = parseStrictInt(hourF, 0, 23)
    if (m !== null && h !== null) {
      if (dowF === '*') {
        return { preset: 'daily', minute: m, hour: h, weekday: 1, customCron: cleanFive }
      }
      if (dowF === '1-5') {
        return { preset: 'weekdays', minute: m, hour: h, weekday: 1, customCron: cleanFive }
      }
      const wd = parseStrictInt(dowF, 0, 7)
      if (wd !== null) {
        return {
          preset: 'weekly',
          minute: m,
          hour: h,
          weekday: wd === 7 ? 0 : wd,
          customCron: cleanFive,
        }
      }
    }
  }
  return { preset: 'custom', minute: 0, hour: 9, weekday: 1, customCron: trimmed }
}

export function describeCronCn(cron: string): string {
  const v = validateCronExpr(cron)
  if (!v.valid || !v.fields) return v.error ?? 'Cron 表达式无效'

  const cadence = cronToCadence(cron)
  switch (cadence.preset) {
    case 'hourly':
      return cadence.minute === 0 ? '每小时整点执行' : `每小时第 ${pad2(cadence.minute)} 分执行`
    case 'daily':
      return `每天 ${pad2(cadence.hour)}:${pad2(cadence.minute)} 执行`
    case 'weekdays':
      return `工作日（周一至周五）${pad2(cadence.hour)}:${pad2(cadence.minute)} 执行`
    case 'weekly':
      return `每${WEEKDAY_LABEL_MAP[cadence.weekday] ?? '周'} ${pad2(cadence.hour)}:${pad2(cadence.minute)} 执行`
    case 'custom': {
      const [minF, hourF, domF, monF, dowF] = v.fields
      if (minF.startsWith('*/') && hourF === '*' && domF === '*' && monF === '*' && dowF === '*') {
        return `每隔 ${minF.slice(2)} 分钟执行`
      }
      if (hourF.startsWith('*/') && domF === '*' && monF === '*' && dowF === '*') {
        const m = parseStrictInt(minF, 0, 59)
        if (m !== null) {
          return m === 0 ? `每隔 ${hourF.slice(2)} 小时整点执行` : `每隔 ${hourF.slice(2)} 小时第 ${pad2(m)} 分执行`
        }
      }
      const domNum = parseStrictInt(domF, 1, 31)
      const hNum = parseStrictInt(hourF, 0, 23)
      const mNum = parseStrictInt(minF, 0, 59)
      if (domNum !== null && monF === '*' && dowF === '*' && hNum !== null && mNum !== null) {
        return `每月 ${domNum} 日 ${pad2(hNum)}:${pad2(mNum)} 执行`
      }
      return `自定义周期（${v.fields.join(' ')}）`
    }
  }
}

export function getScheduleRunStatusMeta(status: ScheduleRunStatus | string): ScheduleStatusMeta {
  switch (status) {
    case 'running':
      return { label: '运行中', dotKind: 'running', color: 'var(--cds-info)', bgTint: 'var(--cds-tint-info)' }
    case 'succeeded':
      return { label: '已完成', dotKind: 'ready', color: 'var(--cds-success)', bgTint: 'var(--cds-tint-success)' }
    case 'failed':
      return { label: '执行失败', dotKind: 'error', color: 'var(--cds-error)', bgTint: 'var(--cds-tint-error)' }
    case 'canceled':
      return { label: '已取消', dotKind: 'muted', color: 'var(--cds-text-tertiary)', bgTint: 'var(--cds-alpha-1)' }
    default:
      return { label: status || '未知', dotKind: 'unknown', color: 'var(--cds-text-muted)', bgTint: 'var(--cds-alpha-1)' }
  }
}

export function getScheduleHealthMeta(level: ScheduleHealthLevel | string): ScheduleStatusMeta {
  switch (level) {
    case 'healthy':
      return { label: '健康', dotKind: 'ready', color: 'var(--cds-success)', bgTint: 'var(--cds-tint-success)' }
    case 'warning':
      return { label: '需关注', dotKind: 'warning', color: 'var(--cds-warning)', bgTint: 'var(--cds-tint-warning)' }
    case 'critical':
      return { label: '异常', dotKind: 'error', color: 'var(--cds-error)', bgTint: 'var(--cds-tint-error)' }
    case 'unknown':
    default:
      return { label: '未评级', dotKind: 'unknown', color: 'var(--cds-text-muted)', bgTint: 'var(--cds-alpha-1)' }
  }
}

export function getWeComStatusMeta(status: ScheduleWeComStatus | string): ScheduleStatusMeta {
  switch (status) {
    case 'sent':
      return { label: '企微已送达', dotKind: 'ready', color: 'var(--cds-success)', bgTint: 'var(--cds-tint-success)' }
    case 'partial':
      return { label: '部分群失败', dotKind: 'warning', color: 'var(--cds-warning)', bgTint: 'var(--cds-tint-warning)' }
    case 'failed':
      return { label: '企微推送失败', dotKind: 'error', color: 'var(--cds-error)', bgTint: 'var(--cds-tint-error)' }
    case 'skipped':
    default:
      return { label: '未推送企微', dotKind: 'muted', color: 'var(--cds-text-tertiary)', bgTint: 'var(--cds-alpha-1)' }
  }
}

export function getNotifyModeLabel(mode: ScheduleNotifyMode | string): string {
  switch (mode) {
    case 'auto_report':
      return '自动推送企微报告'
    case 'agent_tool':
      return 'Agent 按需发送'
    case 'off':
      return '仅控制台留存'
    default:
      return mode || '未知'
  }
}

export function formatDurationMs(ms?: number | null): string {
  if (ms === undefined || ms === null || !Number.isFinite(ms) || ms < 0) return '—'
  if (ms < 1000) return `${Math.round(ms)}ms`
  const sec = Math.floor(ms / 1000)
  if (sec < 60) return `${(ms / 1000).toFixed(ms < 10_000 ? 1 : 0)}s`
  const m = Math.floor(sec / 60)
  const s = sec % 60
  if (m < 60) return `${m}m${pad2(s)}s`
  const h = Math.floor(m / 60)
  return `${h}h${pad2(m % 60)}m`
}

export function isZeroTimestamp(iso?: string | null): boolean {
  if (!iso) return true
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) || d.getUTCFullYear() < 2000
}

export function formatScheduleTimestamp(iso?: string | null, timeZone?: string): string {
  if (isZeroTimestamp(iso)) return '—'
  const d = new Date(iso!)
  if (timeZone) {
    try {
      const parts = new Intl.DateTimeFormat('zh-CN', {
        timeZone,
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        hour12: false,
      }).formatToParts(d)
      const get = (t: string) => parts.find((p) => p.type === t)?.value ?? ''
      const yr = get('year')
      const mo = get('month')
      const da = get('day')
      const hr = get('hour') === '24' ? '00' : get('hour')
      const mi = get('minute')
      if (yr && mo && da && hr && mi) return `${yr}-${mo}-${da} ${hr}:${mi}`
    } catch {
      // ignore invalid IANA zone and fallback to local time
    }
  }
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`
}

export function countScheduleStatuses(schedules: AgentScheduleView[]): Record<ScheduleStatusFilter, number> {
  let running = 0
  let enabled = 0
  let disabled = 0
  for (const s of schedules) {
    if (s.running) running++
    if (s.enabled) enabled++
    else disabled++
  }
  return { all: schedules.length, running, enabled, disabled }
}

export function filterSchedules(
  schedules: AgentScheduleView[],
  statusFilter: ScheduleStatusFilter,
  keyword: string,
): AgentScheduleView[] {
  const q = keyword.trim().toLowerCase()
  return schedules.filter((s) => {
    if (statusFilter === 'running' && !s.running) return false
    if (statusFilter === 'enabled' && !s.enabled) return false
    if (statusFilter === 'disabled' && s.enabled) return false
    if (!q) return true
    return (
      s.name.toLowerCase().includes(q) ||
      s.description.toLowerCase().includes(q) ||
      s.prompt.toLowerCase().includes(q) ||
      s.cron.toLowerCase().includes(q)
    )
  })
}

export function sortSchedules(schedules: AgentScheduleView[]): AgentScheduleView[] {
  return schedules.toSorted((a, b) => {
    if (a.running !== b.running) return a.running ? -1 : 1
    if (a.builtin !== b.builtin) return a.builtin ? -1 : 1
    if (a.enabled !== b.enabled) return a.enabled ? -1 : 1
    return a.name.localeCompare(b.name, 'zh-CN')
  })
}

export function summarizeScheduleCounts(schedules: AgentScheduleView[]): {
  running: number
  enabled: number
  total: number
} {
  let running = 0
  let enabled = 0
  for (const s of schedules) {
    if (s.running) running++
    if (s.enabled) enabled++
  }
  return { running, enabled, total: schedules.length }
}

export function describeDeliveryTargetSummary(
  schedule: Pick<AgentScheduleView, 'notify_mode' | 'wecom_targets' | 'allow_wecom_tool'>,
  targets: WeComTargetView[],
): string {
  if (schedule.notify_mode === 'off') {
    return '仅控制台留存（不推送企微）'
  }
  const modePrefix =
    schedule.notify_mode === 'agent_tool'
      ? 'Agent 按需 · '
      : schedule.allow_wecom_tool
        ? '自动报告 + Agent 按需 · '
        : ''
  const selected = schedule.wecom_targets ?? []
  if (selected.length === 0) {
    return targets.length > 0 ? `${modePrefix}全部企微群 (${targets.length} 个)` : `${modePrefix}未配置企微群`
  }
  const byId = new Map(targets.map((t) => [t.id, t.remark || t.id]))
  const labels = selected.map((id) => byId.get(id) ?? id)
  if (labels.length <= 2) return `${modePrefix}${labels.join('、')}`
  return `${modePrefix}${labels.slice(0, 2).join('、')} 等 ${labels.length} 个群`
}

// ───────── 新建/编辑表单（react-hook-form + zod）─────────
// 规则与文案沿用迁移前 handleSubmit 的逐条 if：名称 → Cron → Prompt；迁移前只在弹窗底部横幅里报第一条，现在每条挂到对应字段下。

export const MSG_SCHEDULE_NAME_REQUIRED = '请输入定时任务名称'
export const MSG_SCHEDULE_PROMPT_REQUIRED = '请输入定时巡检 Prompt 指令'
export const MSG_SCHEDULE_CRON_INVALID = 'Cron 表达式无效'

export interface ScheduleFormValues {
  name: string
  description: string
  enabled: boolean
  cadence: ScheduleCadenceConfig
  timezone: string
  prompt: string
  generateHtmlReport: boolean
  notifyMode: ScheduleNotifyMode
  wecomTargets: string[]
  allowWecomTool: boolean
  providerId: string
  modelId: string
  effort: string
  maxTurns: number
  timeoutMinutes: number
}

export const scheduleFormSchema = z.object({
  name: z.string().refine((v) => v.trim() !== '', MSG_SCHEDULE_NAME_REQUIRED),
  description: z.string(),
  enabled: z.boolean(),
  cadence: z.custom<ScheduleCadenceConfig>().superRefine((c, ctx) => {
    const v = validateCronExpr(cadenceToCron(c))
    if (!v.valid) ctx.addIssue({ code: 'custom', message: v.error ?? MSG_SCHEDULE_CRON_INVALID })
  }),
  timezone: z.string(),
  prompt: z.string().refine((v) => v.trim() !== '', MSG_SCHEDULE_PROMPT_REQUIRED),
  generateHtmlReport: z.boolean(),
  notifyMode: z.enum(['auto_report', 'agent_tool', 'off']),
  wecomTargets: z.array(z.string()),
  allowWecomTool: z.boolean(),
  providerId: z.string(),
  modelId: z.string(),
  effort: z.string(),
  maxTurns: z.number(),
  timeoutMinutes: z.number(),
})

/** 编辑 / 恢复内置默认时用已有任务填表；新建（null）时给默认值。 */
export function scheduleFormValuesOf(s: AgentScheduleView | null): ScheduleFormValues {
  return {
    name: s?.name ?? '',
    description: s?.description ?? '',
    enabled: s ? s.enabled : true,
    cadence: cronToCadence(s?.cron ?? '0 9 * * *'),
    timezone: s?.timezone || 'Asia/Shanghai',
    prompt: s?.prompt ?? '',
    generateHtmlReport: s ? s.generate_html_report : true,
    notifyMode: s?.notify_mode ?? 'auto_report',
    wecomTargets: s?.wecom_targets ?? [],
    allowWecomTool: s?.allow_wecom_tool ?? false,
    providerId: s?.provider_id ?? '',
    modelId: s?.model_id ?? '',
    effort: s?.effort ?? '',
    maxTurns: s?.max_turns || 50,
    timeoutMinutes: s?.timeout_minutes || 10,
  }
}

/** 提交体：字段顺序与取值规则同迁移前 handleSubmit（请求体逐字对照过）。 */
export function buildSchedulePayload(v: ScheduleFormValues): AgentSchedulePayload {
  return {
    name: v.name.trim(),
    description: v.description.trim(),
    enabled: v.enabled,
    cron: cadenceToCron(v.cadence),
    timezone: v.timezone || 'Asia/Shanghai',
    prompt: v.prompt.trim(),
    provider_id: v.providerId,
    model_id: v.providerId ? v.modelId : '',
    effort: v.providerId ? v.effort : '',
    generate_html_report: v.generateHtmlReport,
    notify_mode: v.notifyMode,
    wecom_targets: v.wecomTargets,
    allow_wecom_tool: v.notifyMode === 'agent_tool' ? true : v.notifyMode === 'off' ? false : v.allowWecomTool,
    max_turns: v.maxTurns || 50,
    timeout_minutes: v.timeoutMinutes || 10,
  }
}
