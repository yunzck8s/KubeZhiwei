import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import {
  COMMON_TIMEZONES,
  MSG_SCHEDULE_NAME_REQUIRED,
  MSG_SCHEDULE_PROMPT_REQUIRED,
  buildSchedulePayload,
  cadenceToCron,
  countScheduleStatuses,
  cronToCadence,
  describeCronCn,
  describeDeliveryTargetSummary,
  filterSchedules,
  formatDurationMs,
  formatScheduleTimestamp,
  getNotifyModeLabel,
  getScheduleHealthMeta,
  getScheduleRunStatusMeta,
  getWeComStatusMeta,
  isZeroTimestamp,
  scheduleFormSchema,
  scheduleFormValuesOf,
  sortSchedules,
  summarizeScheduleCounts,
  validateCronExpr,
} from '../src/lib/scheduleModel.ts'
import type { AgentScheduleView, WeComTargetView } from '../src/lib/scheduleModel.ts'
import {
  buildSessionTooltip,
  classifyAiSessions,
  elapsedCn,
  filterVisibleAiSessions,
  formatSessionDisplayTitle,
  shortAgeCn,
  timeBucketOf,
} from '../src/lib/sessionListModel.ts'
import type { AiSession } from '../src/api/ai.ts'

function makeSchedule(overrides: Partial<AgentScheduleView> = {}): AgentScheduleView {
  return {
    id: 'sched-1',
    name: '测试巡检任务',
    description: '集群健康检查',
    builtin: false,
    enabled: true,
    cron: '0 9 * * *',
    timezone: 'Asia/Shanghai',
    prompt: '检查集群状态',
    provider_id: '',
    model_id: '',
    effort: '',
    generate_html_report: true,
    notify_mode: 'auto_report',
    wecom_targets: [],
    allow_wecom_tool: false,
    max_turns: 16,
    timeout_minutes: 10,
    created_at: '2026-11-20T09:00:00Z',
    updated_at: '2026-11-20T09:00:00Z',
    next_run_at: '2026-11-24T01:00:00Z',
    running: false,
    active_run_id: '',
    last_run: null,
    ...overrides,
  }
}

function makeSession(overrides: Partial<AiSession> = {}): AiSession {
  return {
    id: 'sess-1',
    sdk_session_id: 'sdk-1',
    title: '普通排查会话',
    provider_id: 'p1',
    provider_name: 'DeepSeek',
    model_id: 'deepseek-chat',
    effort: 'high',
    created_at: '2026-11-23T01:00:00Z',
    updated_at: '2026-11-23T02:00:00Z',
    total_input_tokens: 1200,
    total_output_tokens: 300,
    total_cost_usd: 0.01,
    ...overrides,
  }
}

describe('scheduleModel cron & cadence helpers', () => {
  it('converts between structured cadence presets and 5-field cron expressions bidirectionally', () => {
    const hourlyCron = cadenceToCron({
      preset: 'hourly',
      minute: 15,
      hour: 9,
      weekday: 1,
      customCron: '',
    })
    assert.equal(hourlyCron, '15 * * * *')
    assert.deepEqual(cronToCadence(hourlyCron), {
      preset: 'hourly',
      minute: 15,
      hour: 9,
      weekday: 1,
      customCron: '15 * * * *',
    })

    const dailyCron = cadenceToCron({
      preset: 'daily',
      minute: 30,
      hour: 8,
      weekday: 1,
      customCron: '',
    })
    assert.equal(dailyCron, '30 8 * * *')
    assert.equal(cronToCadence(dailyCron).preset, 'daily')
    assert.equal(cronToCadence(dailyCron).hour, 8)
    assert.equal(cronToCadence(dailyCron).minute, 30)

    const weekdaysCron = cadenceToCron({
      preset: 'weekdays',
      minute: 5,
      hour: 18,
      weekday: 1,
      customCron: '',
    })
    assert.equal(weekdaysCron, '5 18 * * 1-5')
    assert.equal(cronToCadence(weekdaysCron).preset, 'weekdays')

    const weeklyCron = cadenceToCron({
      preset: 'weekly',
      minute: 0,
      hour: 10,
      weekday: 7,
      customCron: '',
    })
    assert.equal(weeklyCron, '0 10 * * 0')
    assert.equal(cronToCadence('0 10 * * 7').preset, 'weekly')
    assert.equal(cronToCadence('0 10 * * 7').weekday, 0)

    const custom = cronToCadence('*/15 * * * *')
    assert.equal(custom.preset, 'custom')
    assert.equal(custom.customCron, '*/15 * * * *')
    assert.equal(cadenceToCron(custom), '*/15 * * * *')
  })

  it('validates standard 5-field cron expressions and rejects malformed inputs', () => {
    assert.equal(validateCronExpr('0 9 * * *').valid, true)
    assert.equal(validateCronExpr('*/5 * * * *').valid, true)
    assert.equal(validateCronExpr('0 9,18 * * 1-5').valid, true)
    assert.equal(validateCronExpr('0 8 1-15/2 * 0-7').valid, true)
    assert.equal(validateCronExpr('CRON_TZ=Asia/Shanghai 30 7 * * 1-5').valid, true)

    assert.equal(validateCronExpr('').valid, false)
    assert.equal(validateCronExpr('0 9 * *').valid, false)
    assert.equal(validateCronExpr('0 0 9 * * *').valid, false)
    assert.equal(validateCronExpr('60 9 * * *').valid, false)
    assert.equal(validateCronExpr('0 24 * * *').valid, false)
    assert.equal(validateCronExpr('0 9 0 * *').valid, false)
    assert.equal(validateCronExpr('0 9 * 13 *').valid, false)
    assert.equal(validateCronExpr('0 9 * * 8').valid, false)
    assert.equal(validateCronExpr('10-5 9 * * *').valid, false)
    assert.equal(validateCronExpr('*/0 * * * *').valid, false)
    assert.equal(validateCronExpr('1,,2 * * * *').valid, false)
    assert.equal(validateCronExpr('CRON_TZ= 0 9 * * *').valid, false)
  })

  it('produces readable Chinese descriptions for presets and common custom expressions', () => {
    assert.equal(describeCronCn('0 * * * *'), '每小时整点执行')
    assert.equal(describeCronCn('15 * * * *'), '每小时第 15 分执行')
    assert.equal(describeCronCn('0 9 * * *'), '每天 09:00 执行')
    assert.equal(describeCronCn('30 8 * * 1-5'), '工作日（周一至周五）08:30 执行')
    assert.equal(describeCronCn('0 10 * * 0'), '每周日 10:00 执行')
    assert.equal(describeCronCn('0 10 * * 7'), '每周日 10:00 执行')
    assert.equal(describeCronCn('*/15 * * * *'), '每隔 15 分钟执行')
    assert.equal(describeCronCn('0 */4 * * *'), '每隔 4 小时整点执行')
    assert.equal(describeCronCn('0 2 1 * *'), '每月 1 日 02:00 执行')
    assert.match(describeCronCn('invalid'), /需为标准 5 段 Cron/)
  })

  it('exposes COMMON_TIMEZONES, metadata helpers, and timestamp/duration formatters', () => {
    assert.ok(COMMON_TIMEZONES.some((z) => z.value === 'Asia/Shanghai'))
    assert.ok(COMMON_TIMEZONES.some((z) => z.value === 'UTC'))

    assert.equal(getScheduleRunStatusMeta('running').dotKind, 'running')
    assert.equal(getScheduleRunStatusMeta('succeeded').dotKind, 'ready')
    assert.equal(getScheduleRunStatusMeta('failed').dotKind, 'error')
    assert.equal(getScheduleRunStatusMeta('canceled').dotKind, 'muted')

    assert.equal(getScheduleHealthMeta('healthy').label, '健康')
    assert.equal(getScheduleHealthMeta('warning').dotKind, 'warning')
    assert.equal(getScheduleHealthMeta('critical').dotKind, 'error')
    assert.equal(getScheduleHealthMeta('unknown').dotKind, 'unknown')

    assert.equal(getWeComStatusMeta('sent').dotKind, 'ready')
    assert.equal(getWeComStatusMeta('partial').dotKind, 'warning')
    assert.equal(getWeComStatusMeta('failed').dotKind, 'error')
    assert.equal(getWeComStatusMeta('skipped').dotKind, 'muted')

    assert.equal(getNotifyModeLabel('auto_report'), '自动推送企微报告')
    assert.equal(getNotifyModeLabel('agent_tool'), 'Agent 按需发送')
    assert.equal(getNotifyModeLabel('off'), '仅控制台留存')

    assert.equal(formatDurationMs(450), '450ms')
    assert.equal(formatDurationMs(2300), '2.3s')
    assert.equal(formatDurationMs(125_000), '2m05s')
    assert.equal(formatDurationMs(null), '—')

    assert.equal(isZeroTimestamp(''), true)
    assert.equal(isZeroTimestamp('0001-01-01T00:00:00Z'), true)
    assert.equal(formatScheduleTimestamp('0001-01-01T00:00:00Z'), '—')
    assert.match(formatScheduleTimestamp('2026-11-23T01:30:00Z', 'Asia/Shanghai'), /^2026-11-23 09:30$/)
  })

  it('filters, counts, sorts non-mutatingly, and formats WeCom delivery summaries', () => {
    const list: AgentScheduleView[] = [
      makeSchedule({ id: 's-disabled', name: '停用任务', enabled: false, builtin: false, running: false }),
      makeSchedule({ id: 's-builtin', name: '集群与业务定时巡检', enabled: true, builtin: true, running: false }),
      makeSchedule({ id: 's-running', name: '日志异常扫描', enabled: true, builtin: false, running: true }),
    ]

    assert.deepEqual(countScheduleStatuses(list), {
      all: 3,
      running: 1,
      enabled: 2,
      disabled: 1,
    })
    assert.deepEqual(summarizeScheduleCounts(list), {
      running: 1,
      enabled: 2,
      total: 3,
    })
    assert.deepEqual(
      filterSchedules(list, 'running', '').map((s) => s.id),
      ['s-running'],
    )
    assert.deepEqual(
      filterSchedules(list, 'all', '日志').map((s) => s.id),
      ['s-running'],
    )

    const sorted = sortSchedules(list)
    assert.deepEqual(
      sorted.map((s) => s.id),
      ['s-running', 's-builtin', 's-disabled'],
    )
    assert.equal(list[0].id, 's-disabled')

    const targets: WeComTargetView[] = [
      { id: 'cfg-wechat-1', remark: '值班运维群', source: 'config', masked_url: 'https://qyapi.../key=***1' },
      { id: 'custom-1', remark: '告警群', source: 'custom', masked_url: 'https://qyapi.../key=***2' },
    ]
    assert.equal(
      describeDeliveryTargetSummary(makeSchedule({ notify_mode: 'auto_report', wecom_targets: [] }), targets),
      '全部企微群 (2 个)',
    )
    assert.equal(
      describeDeliveryTargetSummary(
        makeSchedule({ notify_mode: 'auto_report', wecom_targets: ['custom-1'] }),
        targets,
      ),
      '告警群',
    )
    assert.equal(
      describeDeliveryTargetSummary(makeSchedule({ notify_mode: 'off', allow_wecom_tool: false }), targets),
      '仅控制台留存（不推送企微）',
    )
    assert.equal(
      describeDeliveryTargetSummary(makeSchedule({ notify_mode: 'off', allow_wecom_tool: true }), targets),
      '仅控制台留存（不推送企微）',
    )
    assert.equal(
      describeDeliveryTargetSummary(
        makeSchedule({ notify_mode: 'auto_report', allow_wecom_tool: true, wecom_targets: ['custom-1'] }),
        targets,
      ),
      '自动报告 + Agent 按需 · 告警群',
    )
    assert.equal(
      describeDeliveryTargetSummary(
        makeSchedule({ notify_mode: 'agent_tool', wecom_targets: [] }),
        targets,
      ),
      'Agent 按需 · 全部企微群 (2 个)',
    )
  })
})

describe('sessionListModel classification & formatting', () => {
  it('classifies human, investigate, and schedule sessions while hiding legacy inspection sessions', () => {
    const sessions: AiSession[] = [
      makeSession({ id: 'h1', title: 'Pod CrashLoop 分析', title_source: 'ai' }),
      makeSession({ id: 'h2', title: '节点磁盘排查', title_source: '' }),
      makeSession({ id: 'i1', kind: 'investigate', title: '告警分诊：HighCPU' }),
      makeSession({ id: 'i2', title: '告警分诊：存量告警' }),
      makeSession({ id: 'sc1', kind: 'schedule', title: '定时巡检：集群健康' }),
      makeSession({ id: 'leg1', kind: 'inspection', title: '智能巡检解读：旧版' }),
    ]

    const classified = classifyAiSessions(sessions)
    assert.equal(classified.humanCount, 2)
    assert.equal(classified.investigateCount, 2)
    assert.equal(classified.scheduleCount, 1)
    assert.equal(classified.pendingTitleCount, 1)

    assert.deepEqual(
      filterVisibleAiSessions(sessions, 'human', '').map((s) => s.id),
      ['h1', 'h2'],
    )
    assert.deepEqual(
      filterVisibleAiSessions(sessions, 'investigate', '').map((s) => s.id),
      ['i1', 'i2'],
    )
    assert.deepEqual(
      filterVisibleAiSessions(sessions, 'schedule', '').map((s) => s.id),
      ['sc1'],
    )
    assert.deepEqual(
      filterVisibleAiSessions(sessions, 'human', 'sc1').map((s) => s.id),
      ['h1', 'h2', 'sc1'],
    )
  })

  it('formats session titles, relative ages, elapsed timers, buckets, and tooltips', () => {
    const now = new Date('2026-11-23T10:00:00Z').getTime()
    const inv = makeSession({ kind: 'investigate', title: '告警分诊：coredns OOM\n[已上传附件至工作区：a.txt]' })
    assert.equal(formatSessionDisplayTitle(inv), 'coredns OOM')

    assert.equal(shortAgeCn('2026-11-23T09:59:30Z', now), '刚刚')
    assert.equal(shortAgeCn('2026-11-23T09:45:00Z', now), '15m')
    assert.equal(elapsedCn('2026-11-23T09:58:55Z', now), '1m05s')
    assert.equal(timeBucketOf('2026-11-23T08:00:00Z', now), 'today')
    assert.equal(timeBucketOf('2026-11-20T08:00:00Z', now), 'week')
    assert.equal(timeBucketOf('2026-11-01T08:00:00Z', now), 'older')

    const tip = buildSessionTooltip(inv, 'coredns OOM', now)
    assert.match(tip, /coredns OOM/)
    assert.match(tip, /1\.5k tok/)
  })

  it('keeps frontend schedule contracts consistent across ai.ts and iframe sandbox', () => {
    const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
    const aiTs = readFileSync(join(srcRoot, 'api', 'ai.ts'), 'utf8')
    assert.match(aiTs, /export\s+const\s+isScheduleSession\s*=/)

    const previewModalTsx = readFileSync(
      join(srcRoot, 'components', 'ai', 'schedules', 'ScheduleReportPreviewModal.tsx'),
      'utf8',
    )
    assert.match(
      previewModalTsx,
      /sandbox="allow-scripts allow-forms allow-popups allow-modals"/,
    )
    assert.doesNotMatch(previewModalTsx, /allow-same-origin/)
  })
})

describe('schedule form schema and payload', () => {
  const issues = (values: ReturnType<typeof scheduleFormValuesOf>) => {
    const r = scheduleFormSchema.safeParse(values)
    return r.success ? [] : r.error.issues.map((i) => ({ path: i.path.join('.'), message: i.message }))
  }

  it('reports name and prompt errors under their own fields, with the pre-migration wording', () => {
    assert.deepEqual(issues(scheduleFormValuesOf(null)), [
      { path: 'name', message: MSG_SCHEDULE_NAME_REQUIRED },
      { path: 'prompt', message: MSG_SCHEDULE_PROMPT_REQUIRED },
    ])
    assert.equal(MSG_SCHEDULE_NAME_REQUIRED, '请输入定时任务名称')
    assert.equal(MSG_SCHEDULE_PROMPT_REQUIRED, '请输入定时巡检 Prompt 指令')
    // 只有空白也算没填
    assert.equal(issues({ ...scheduleFormValuesOf(null), name: '  ', prompt: '\n' }).length, 2)
  })

  it('rejects an invalid custom cron on the cadence field with the validateCronExpr message', () => {
    const base = { ...scheduleFormValuesOf(null), name: 'a', prompt: 'b' }
    const bad = { ...base, cadence: { ...base.cadence, preset: 'custom' as const, customCron: '* * * * * *' } }
    const found = issues(bad)
    assert.equal(found.length, 1)
    assert.equal(found[0].path, 'cadence')
    assert.equal(found[0].message, validateCronExpr('* * * * * *').error)
    assert.deepEqual(issues(base), [])
  })

  it('builds the same request body as the pre-migration handleSubmit', () => {
    const v = {
      ...scheduleFormValuesOf(null),
      name: '  巡检A  ',
      description: ' 说明 ',
      prompt: '  检查  ',
    }
    assert.deepEqual(buildSchedulePayload(v), {
      name: '巡检A',
      description: '说明',
      enabled: true,
      cron: '0 9 * * *',
      timezone: 'Asia/Shanghai',
      prompt: '检查',
      provider_id: '',
      model_id: '',
      effort: '',
      generate_html_report: true,
      notify_mode: 'auto_report',
      wecom_targets: [],
      allow_wecom_tool: false,
      max_turns: 50,
      timeout_minutes: 10,
    })
    // 键顺序即 JSON 字段顺序，逐字对照请求体依赖它
    assert.deepEqual(Object.keys(buildSchedulePayload(v)), [
      'name', 'description', 'enabled', 'cron', 'timezone', 'prompt', 'provider_id', 'model_id', 'effort',
      'generate_html_report', 'notify_mode', 'wecom_targets', 'allow_wecom_tool', 'max_turns', 'timeout_minutes',
    ])
  })

  it('drops model and effort without a provider, and forces allow_wecom_tool by notify mode', () => {
    const v = { ...scheduleFormValuesOf(null), modelId: 'm', effort: 'high', allowWecomTool: true }
    const none = buildSchedulePayload(v)
    assert.equal(none.model_id, '')
    assert.equal(none.effort, '')
    assert.equal(none.allow_wecom_tool, true)
    assert.equal(buildSchedulePayload({ ...v, providerId: 'p' }).model_id, 'm')
    assert.equal(buildSchedulePayload({ ...v, notifyMode: 'off' }).allow_wecom_tool, false)
    assert.equal(buildSchedulePayload({ ...v, notifyMode: 'agent_tool', allowWecomTool: false }).allow_wecom_tool, true)
    assert.equal(buildSchedulePayload({ ...v, maxTurns: 0, timeoutMinutes: 0 }).max_turns, 50)
  })

  it('fills the form from an existing schedule', () => {
    const s = makeSchedule({ cron: '30 18 * * 5', timezone: '', max_turns: 0, wecom_targets: ['a'] })
    const v = scheduleFormValuesOf(s)
    assert.equal(v.timezone, 'Asia/Shanghai')
    assert.equal(v.maxTurns, 50)
    assert.equal(cadenceToCron(v.cadence), '30 18 * * 5')
    assert.deepEqual(v.wecomTargets, ['a'])
  })
})
