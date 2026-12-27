import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import type { AgentRunSummary, AiModel, AiProvider, AiSession } from '../src/api/ai.ts'
import {
  bucketSessionsByDate,
  computeMainSubagentSummary,
  countAvailableModels,
  countTurnSubagents,
  rebuildTurnSubagents,
  resolveInspectorSubagents,
  countQuotaConstrainedProviders,
  formatModelPriceHint,
  formatQuotaSummary,
  formatSubagentElapsed,
  getSubagentRoleMeta,
  groupProvidersByOwnership,
  groupSessionsForMissionRail,
  hasConclusionMarker,
  isProviderQuotaConstrained,
  isRecommendedModel,
  parseWorkbenchUrlParams,
  withoutDraftCommands,
  resolveTurnStructure,
} from '../src/features/zhiwei/workbenchModel.ts'

function makeSession(overrides: Partial<AiSession> = {}): AiSession {
  return {
    id: 's-1',
    sdk_session_id: 'sdk-1',
    title: '排查 Pod OOM',
    provider_id: 'p-1',
    provider_name: 'DeepSeek',
    model_id: 'deepseek-chat',
    effort: 'medium',
    created_at: '2026-12-09T01:00:00Z',
    updated_at: '2026-12-09T02:00:00Z',
    total_input_tokens: 100,
    total_output_tokens: 50,
    total_cost_usd: 0.01,
    ...overrides,
  }
}

function makeProvider(overrides: Partial<AiProvider> = {}): AiProvider {
  return {
    id: 'p-1',
    name: 'My DeepSeek',
    template: 'deepseek',
    base_url: 'https://api.deepseek.com',
    auth_style: 'bearer',
    api_key: 'sk-****1234',
    enabled: true,
    created_at: '2026-12-09T00:00:00Z',
    updated_at: '2026-12-09T00:00:00Z',
    ownership: 'mine',
    models: [
      {
        id: 'deepseek-chat',
        label: 'DeepSeek V3',
        context_window: 128000,
        effort_levels: ['low', 'medium', 'high'],
        note: '默认推荐',
      },
    ],
    ...overrides,
  }
}

describe('zhiweiWorkbench URL params & session grouping', () => {
  it('parses both session_id and session query params along with alert context', () => {
    const u1 = parseWorkbenchUrlParams(new URLSearchParams('session_id=sess-99&cluster=prod-1'))
    assert.equal(u1.sessionId, 'sess-99')
    assert.equal(u1.cluster, 'prod-1')
    assert.equal(u1.skipAutoClaim, false)

    const u2 = parseWorkbenchUrlParams(
      new URLSearchParams('new=1&prompt=%E6%8E%92%E6%9F%A5&alert=HighErrorRate&namespace=orders'),
    )
    assert.equal(u2.isNew, true)
    assert.equal(u2.prompt, '排查')
    assert.equal(u2.alertContext, 'HighErrorRate')
    assert.equal(u2.namespace, 'orders')
    assert.equal(u2.skipAutoClaim, true)

    const u3 = parseWorkbenchUrlParams(new URLSearchParams('session=sess-legacy&view=schedules'))
    assert.equal(u3.sessionId, 'sess-legacy')
    assert.equal(u3.view, 'schedules')
    assert.equal(u3.skipAutoClaim, true)
  })

  it('consumes new and prompt once without losing view or diagnosis context', () => {
    const source = new URLSearchParams('new=1&prompt=test&view=memory&cluster=c1&namespace=orders&alert=HighErrorRate')
    const next = withoutDraftCommands(source)
    assert.equal(next.toString(), 'view=memory&cluster=c1&namespace=orders&alert=HighErrorRate')
    assert.equal(source.get('prompt'), 'test')
    next.set('view', 'models')
    const switched = parseWorkbenchUrlParams(next)
    assert.equal(switched.view, 'models')
    assert.equal(switched.isNew, false)
    assert.equal(switched.prompt, '')
  })

  it('groups sessions into running, pinned, mine, and system buckets with search filtering', () => {
    const sessions: AiSession[] = [
      makeSession({ id: 's-mine-1', title: '订单服务超时', updated_at: '2026-12-09T05:00:00Z' }),
      makeSession({ id: 's-pinned', title: '核心网关排查', updated_at: '2026-12-09T03:00:00Z' }),
      makeSession({ id: 's-inv', title: '告警分诊：PodCrash', kind: 'investigate', updated_at: '2026-12-09T04:00:00Z' }),
      makeSession({ id: 's-sched', title: '每日巡检', kind: 'schedule', updated_at: '2026-12-09T02:00:00Z' }),
      makeSession({ id: 's-legacy', title: '智能巡检解读：旧', kind: 'inspection' }),
    ]
    const activeRuns: Record<string, AgentRunSummary> = {
      's-mine-1': {
        session_id: 's-mine-1',
        title: '订单服务超时',
        status: 'running',
        started_at: '2026-12-09T05:00:00Z',
        pending_confirms: 0,
      },
      's-remote-bg': {
        session_id: 's-remote-bg',
        title: '后台实时新回合',
        status: 'waiting_confirm',
        started_at: '2026-12-09T06:00:00Z',
        pending_confirms: 1,
      },
    }

    const grouped = groupSessionsForMissionRail(sessions, {
      activeRuns,
      pinnedIds: ['s-pinned'],
      query: '',
    })
    assert.deepEqual(
      grouped.running.map((s) => s.id),
      ['s-remote-bg', 's-mine-1'],
    )
    assert.deepEqual(
      grouped.pinned.map((s) => s.id),
      ['s-pinned'],
    )
    assert.deepEqual(grouped.mine.map((s) => s.id), [])
    assert.deepEqual(
      grouped.system.map((s) => s.id),
      ['s-inv', 's-sched'],
    )

    const filtered = groupSessionsForMissionRail(sessions, {
      activeRuns: {},
      pinnedIds: ['s-pinned'],
      query: '网关',
    })
    assert.deepEqual(
      filtered.pinned.map((s) => s.id),
      ['s-pinned'],
    )
    assert.equal(filtered.system.length, 0)
  })
})

describe('zhiweiWorkbench provider grouping, quota formatting, and subagent/metrics helpers', () => {
  it('groups enabled providers by ownership (mine, shared, platform) and formats quota/price', () => {
    const providers: AiProvider[] = [
      makeProvider({
        id: 'p-plat',
        name: '平台 GLM',
        owner_scope: 'platform',
        ownership: 'platform',
        my_quota: {
          allowed: true,
          quota_mode: 'turns',
          limit: 50,
          used: 12,
          remaining: 38,
          period: 'rolling_5h',
        },
      }),
      makeProvider({
        id: 'p-shared',
        name: '团队百炼',
        ownership: 'shared',
        owner_name: 'Alice',
        model_pricing: {
          'deepseek-chat': { input_per_1m: 2, output_per_1m: 8, currency: 'CNY' },
        },
        my_quota: {
          allowed: false,
          quota_mode: 'cost',
          currency: 'CNY',
          limit: 100,
          used: 100,
          remaining: 0,
          period: 'monthly',
          reset_at: '2026-12-31T16:00:00Z',
        },
      }),
      makeProvider({ id: 'p-mine', name: '我的 DeepSeek', ownership: 'mine' }),
      makeProvider({ id: 'p-disabled', name: 'Disabled', enabled: false }),
    ]

    const groups = groupProvidersByOwnership(providers)
    assert.deepEqual(
      groups.map((g) => g.ownership),
      ['mine', 'shared', 'platform'],
    )
    assert.equal(groups[0].label, '我的模型')
    assert.equal(groups[1].label, '共享给我')
    assert.equal(groups[2].label, '平台提供')

    const searchAlice = groupProvidersByOwnership(providers, 'alice')
    assert.equal(searchAlice.length, 1)
    assert.equal(searchAlice[0].providers[0].provider.id, 'p-shared')

    assert.equal(formatModelPriceHint(providers[1], 'deepseek-chat'), '入 ¥2/出 ¥8 /1M')
    assert.equal(isRecommendedModel(providers[0].models[0]), true)

    const qCost = formatQuotaSummary(providers[1].my_quota)
    assert.equal(qCost?.modeLabel, '按量费用')
    assert.equal(qCost?.periodLabel, '每月')
    assert.equal(qCost?.exhausted, true)
    assert.equal(qCost?.pct, 100)

    const qTurns = formatQuotaSummary(providers[0].my_quota)
    assert.equal(qTurns?.modeLabel, '周期轮次')
    assert.equal(qTurns?.periodLabel, '5h 滑窗')
    assert.equal(qTurns?.compactLabel, '余 38 轮')
  })

  it('formats subagent roles, elapsed durations, and main vs subagent breakdown', () => {
    assert.equal(getSubagentRoleMeta('k8s-inspector').label, '集群资源探查员')
    assert.equal(getSubagentRoleMeta('obs-investigator').label, '日志指标分析员')
    assert.equal(getSubagentRoleMeta('host-explorer').label, '宿主机探查员')

    assert.equal(
      formatSubagentElapsed({
        id: 't1',
        name: 'k8s-inspector',
        status: 'done',
        elapsed_ms: 4200,
        startedAt: 1000,
        endedAt: 5200,
      }),
      '4.2s',
    )

    const summary = computeMainSubagentSummary({
      main: {
        steps: 4,
        input_tokens: 1200,
        output_tokens: 300,
        cache_read_tokens: 200,
        cache_write_tokens: 100,
        costs_by_currency: { CNY: 0.05 },
      },
      subagent: {
        steps: 6,
        input_tokens: 900,
        output_tokens: 200,
        cache_read_tokens: 0,
        cache_write_tokens: 0,
        costs_by_currency: { CNY: 0.02 },
      },
    })
    assert.equal(summary.mainSteps, 4)
    assert.equal(summary.mainTokens, 1800)
    assert.deepEqual(summary.mainCostsByCurrency, { CNY: 0.05 })
    assert.equal(summary.subSteps, 6)
    assert.equal(summary.subTokens, 1100)
    assert.deepEqual(summary.subCostsByCurrency, { CNY: 0.02 })
    assert.equal(summary.hasSubagent, true)
  })
})

describe('zhiweiWorkbench settings panels & controller wiring contract', () => {
  it('mounts ModelsAndQuotaPanel and MemoryAndExperiencePanel inside ZhiweiWorkspace with reloadProviders', () => {
    const webRoot = resolve(import.meta.dirname, '..')
    const ctrlSrc = readFileSync(resolve(webRoot, 'src/features/zhiwei/useZhiweiChatController.ts'), 'utf8')
    const wsSrc = readFileSync(resolve(webRoot, 'src/features/zhiwei/ZhiweiWorkspace.tsx'), 'utf8')
    const viewSrc = readFileSync(resolve(webRoot, 'src/views/AiAssistant.tsx'), 'utf8')

    assert.ok(ctrlSrc.includes('reloadProviders'), 'controller must expose reloadProviders')
    assert.ok(ctrlSrc.includes('retryProviders()'), 'reloadProviders must refresh providersQ')
    assert.ok(
      wsSrc.includes("from './settings'") &&
        wsSrc.includes('ModelsAndQuotaPanel') &&
        wsSrc.includes('MemoryAndExperiencePanel'),
      'ZhiweiWorkspace must import ModelsAndQuotaPanel and MemoryAndExperiencePanel from ./settings',
    )
    assert.ok(
      wsSrc.includes('<ModelsAndQuotaPanel onProvidersChanged={ctrl.reloadProviders}'),
      'ZhiweiWorkspace must pass ctrl.reloadProviders to ModelsAndQuotaPanel',
    )
    assert.ok(
      wsSrc.includes('<MemoryAndExperiencePanel') && wsSrc.includes("openMemorySection('experiences')"),
      'ZhiweiWorkspace must mount MemoryAndExperiencePanel and switch to experiences tab from ExperienceProposalCard',
    )
    assert.ok(wsSrc.includes('modelsPanel ??') && wsSrc.includes('memoryPanel ??'), 'ZhiweiWorkspace must preserve prop overrides')
    assert.ok(viewSrc.includes('<ZhiweiWorkspace'), 'AiAssistant must mount ZhiweiWorkspace')
  })

  it('aligns ProviderShareMode, AiSettings save payload, subagent_fallback UI, globalQuotaAlert, and preference merging contracts', () => {
    const webRoot = resolve(import.meta.dirname, '..')
    const aiApiSrc = readFileSync(resolve(webRoot, 'src/api/ai.ts'), 'utf8')
    const aiSettingsSrc = readFileSync(resolve(webRoot, 'src/views/AiSettings.tsx'), 'utf8')
    const procSrc = readFileSync(resolve(webRoot, 'src/features/zhiwei/zhiweiStreamProcessor.ts'), 'utf8')
    const gridSrc = readFileSync(resolve(webRoot, 'src/features/zhiwei/LiveSubagentGrid.tsx'), 'utf8')
    const ctrlSrc = readFileSync(resolve(webRoot, 'src/features/zhiwei/useZhiweiChatController.ts'), 'utf8')
    const wsSrc = readFileSync(resolve(webRoot, 'src/features/zhiwei/ZhiweiWorkspace.tsx'), 'utf8')

    assert.match(aiApiSrc, /export type ProviderShareMode = 'private' \| 'all_users' \| 'specific_users'/)
    const saveSettingsMatch = aiSettingsSrc.match(/putAiSettings\(\{[\s\S]*?\}\)/)
    assert.ok(saveSettingsMatch, 'AiSettings.tsx must call putAiSettings')
    assert.doesNotMatch(saveSettingsMatch[0], /\bchat_default\b/, 'AiSettings.tsx saveSettings must not send chat_default')

    assert.match(procSrc, /case 'subagent_fallback':/)
    assert.ok(gridSrc.includes('子代理模型已自动回退为主模型'), 'LiveSubagentGrid must render subagent fallback notice')
    assert.ok(ctrlSrc.includes('mergeUserAiPreferencesPayload'), 'controller must merge stickyPref on partial preference update')
    assert.ok(wsSrc.includes('globalQuotaAlert') && wsSrc.includes('QuotaExhaustedBanner'), 'ZhiweiWorkspace must wire globalQuotaAlert to QuotaExhaustedBanner')
  })
})

describe('bucketSessionsByDate', () => {
  it('uses stable ASCII keys and places invalid timestamps in older', () => {
    const now = new Date('2026-12-09T12:00:00').getTime()
    const buckets = bucketSessionsByDate(
      [
        makeSession({ id: 'a', updated_at: '2026-12-09T08:00:00', created_at: '2026-12-09T08:00:00' }),
        makeSession({ id: 'b', updated_at: '2026-12-08T08:00:00', created_at: '2026-12-08T08:00:00' }),
        makeSession({ id: 'c', updated_at: 'not-a-date', created_at: 'not-a-date' }),
      ],
      now,
    )
    assert.deepEqual(buckets.map((b) => b.key), ['today', 'yesterday', 'older'])
    for (const b of buckets) assert.match(b.key, /^[a-z0-9]+$/)
    assert.deepEqual(buckets[2].items.map((s) => s.id), ['c'])
  })

  it('prefers updated_at_sort_key when present', () => {
    const now = new Date('2026-12-09T12:00:00').getTime()
    const [bucket] = bucketSessionsByDate(
      [makeSession({ updated_at_sort_key: '2026-12-09T09:00:00', updated_at: '2025-01-01T00:00:00' })],
      now,
    )
    assert.equal(bucket.key, 'today')
  })
})

describe('PR#2 回归：回合结构与模型统计口径', () => {
  const webRoot = resolve(import.meta.dirname, '..')
  const model = (id: string) => ({ id, label: id, context_window: 128000, effort_levels: [] }) as unknown as AiModel
  const quota = (over: Record<string, unknown>) => over as unknown as AiProvider['my_quota']

  it('resolveTurnStructure：完成态工具后正文为结论，流式或错误中断时不提前标记', () => {
    const segs = [
      { kind: 'thinking_only' as const },
      { kind: 'activity_group' as const, renderable: true },
      { kind: 'prose' as const },
    ]
    assert.deepEqual(resolveTurnStructure(segs), { hasProcess: true, conclusionIndex: 2 })
    assert.deepEqual(resolveTurnStructure(segs, { streaming: false }), { hasProcess: true, conclusionIndex: 2 })
    assert.deepEqual(resolveTurnStructure(segs, { streaming: true }), { hasProcess: true, conclusionIndex: -1 })
    assert.deepEqual(resolveTurnStructure(segs, { interrupted: true }), { hasProcess: true, conclusionIndex: -1 })
    assert.deepEqual(resolveTurnStructure(segs, { streaming: true, interrupted: true }), { hasProcess: true, conclusionIndex: -1 })
  })

  it('resolveTurnStructure：工具分段在正文之后、无工具、或空分段时无结论/无过程标签', () => {
    assert.equal(
      resolveTurnStructure([{ kind: 'prose' }, { kind: 'activity_group', renderable: true }]).conclusionIndex,
      -1,
    )
    assert.deepEqual(resolveTurnStructure([{ kind: 'prose' }]), { hasProcess: false, conclusionIndex: -1 })
    assert.deepEqual(
      resolveTurnStructure([{ kind: 'activity_group', renderable: false }, { kind: 'prose' }]),
      { hasProcess: false, conclusionIndex: -1 },
    )
  })

  it('ZhiweiThread 向 resolveTurnStructure 透传流式与回合错误中断状态，且跳过空 activity_group', () => {
    const src = readFileSync(resolve(webRoot, 'src/features/zhiwei/ZhiweiThread.tsx'), 'utf8')
    assert.ok(src.includes('resolveTurnStructure('))
    assert.match(src, /const interruption = hasVisibleTurnError \? 'error' : processInterruption \?\? m\.interruption/)
    assert.match(src, /resolveTurnStructure\([\s\S]*?streaming:\s*isStreamingMsg[\s\S]*?interrupted:\s*Boolean\(interruption\)/)
    assert.ok(src.includes("seg.kind === 'activity_group' && !isRenderableGroup(seg)"))
  })

  it('countAvailableModels 兼容 my_quota_status，且忽略停用/被额度禁用的供应商', () => {
    const ps = [
      makeProvider({ id: 'a', models: [model('m1'), model('m2')] }),
      makeProvider({ id: 'b', models: [model('m3')], enabled: false }),
      makeProvider({ id: 'c', models: [model('m4')], my_quota: quota({ allowed: false, quota_mode: 'fixed' }) }),
      {
        ...makeProvider({ id: 'd', models: [model('m5')] }),
        my_quota: undefined,
        my_quota_status: { allowed: false, quota_mode: 'fixed' },
      } as unknown as AiProvider,
    ]
    assert.equal(countAvailableModels(ps), 2)
  })

  it('受限额约束与卡片额度块共用 isProviderQuotaConstrained', () => {
    const unlimitedWithPool = makeProvider({ my_quota: quota({ quota_mode: 'unlimited', pool_limit: 100 }) })
    const fixed = makeProvider({ id: 'f', my_quota: quota({ quota_mode: 'fixed' }) })
    const none = makeProvider({ id: 'n', my_quota: undefined })
    assert.equal(isProviderQuotaConstrained(unlimitedWithPool), false)
    assert.equal(isProviderQuotaConstrained(fixed), true)
    assert.equal(isProviderQuotaConstrained(none), false)
    assert.equal(countQuotaConstrainedProviders([unlimitedWithPool, fixed, none, { ...fixed, id: 'g', enabled: false }]), 1)
  })
})

describe('知微输入框不含子代理入口', () => {
  const webRoot = resolve(import.meta.dirname, '..')
  it('ZhiweiComposer / ZhiweiWorkspace / controller 不再有子代理快捷切换', () => {
    const composer = readFileSync(resolve(webRoot, 'src/features/zhiwei/ZhiweiComposer.tsx'), 'utf8')
    const ws = readFileSync(resolve(webRoot, 'src/features/zhiwei/ZhiweiWorkspace.tsx'), 'utf8')
    const ctrl = readFileSync(resolve(webRoot, 'src/features/zhiwei/useZhiweiChatController.ts'), 'utf8')
    assert.doesNotMatch(composer, /SubagentQuickPopover|onChangeSubagent|PinnedSubagentRef/)
    assert.doesNotMatch(ws, /onChangeSubagent|selectedSubagent/)
    assert.doesNotMatch(ctrl, /handleChangeSubagent|selectedSubagent/)
  })

  it('子代理配置仍在设置页 SubagentPreferenceCard，发送请求仍带 pinnedSubagent', () => {
    const panel = readFileSync(resolve(webRoot, 'src/features/zhiwei/settings/ModelsAndQuotaPanel.tsx'), 'utf8')
    const ctrl = readFileSync(resolve(webRoot, 'src/features/zhiwei/useZhiweiChatController.ts'), 'utf8')
    assert.match(panel, /<SubagentPreferenceCard\b/)
    assert.match(ctrl, /const subagentCfg = rt\.pinnedSubagent/)
    assert.match(ctrl, /subagent_enabled: subagentCfg\.enabled/)
  })
})

describe('2026-12-24 流式结论提前落位与子代理计数', () => {
  const tools = { kind: 'activity_group' as const, renderable: true }
  const marked = { kind: 'prose' as const, conclusionMarker: true }
  const plain = { kind: 'prose' as const }

  it('hasConclusionMarker 只认首个非空行开头的【结论】，允许 Markdown 前缀', () => {
    assert.equal(hasConclusionMarker('\n\n【结论】根因是内存限额过低'), true)
    assert.equal(hasConclusionMarker('**【结论】** 已确认'), true)
    assert.equal(hasConclusionMarker('### 【结论】'), true)
    assert.equal(hasConclusionMarker('先查看告警。\n【结论】稍后给出'), false)
    assert.equal(hasConclusionMarker('最终根因：节点磁盘压力'), false)
  })

  it('流式期间末段【结论】正文在工具之后、无运行中工具与待审批时提前落位', () => {
    assert.equal(resolveTurnStructure([tools, marked], { streaming: true }).conclusionIndex, 1)
    assert.equal(resolveTurnStructure([tools, plain], { streaming: true }).conclusionIndex, -1, '无标记保持 12-23 行为')
    assert.equal(resolveTurnStructure([tools, marked], { streaming: true, hasRunningTool: true }).conclusionIndex, -1)
    assert.equal(resolveTurnStructure([tools, marked], { streaming: true, hasPendingConfirm: true }).conclusionIndex, -1)
    assert.equal(resolveTurnStructure([tools, marked], { streaming: true, interrupted: true }).conclusionIndex, -1)
    for (const turnPart of ['process', 'pending'] as const) {
      assert.equal(resolveTurnStructure([tools, marked], { streaming: true, turnPart }).conclusionIndex, -1)
    }
    assert.equal(
      resolveTurnStructure([tools, marked, { kind: 'thinking_only' }], { streaming: true }).conclusionIndex,
      -1,
      '标记正文之后又开始思考时不提前落位',
    )
    assert.equal(resolveTurnStructure([marked], { streaming: true }).conclusionIndex, -1, '无工具回合不标结论')
  })

  it('【结论】→新工具→回退→完成：回退后本回合不再提前落位，完成时只标末段一次', () => {
    const rolledBack = [tools, marked, tools, marked]
    assert.equal(resolveTurnStructure([tools, marked, tools], { streaming: true }).conclusionIndex, -1)
    assert.equal(resolveTurnStructure(rolledBack, { streaming: true }).conclusionIndex, -1)
    assert.deepEqual(resolveTurnStructure(rolledBack, { streaming: false }), { hasProcess: true, conclusionIndex: 3 })
  })

  it('countTurnSubagents：Agent 按 tasks 计数，Task 计 1，直播条目取较大值', () => {
    const agent = { id: 'call-1', name: 'Agent', input: { tasks: [{ id: 'a' }, { id: 'b' }, { id: 'c' }] } }
    assert.equal(countTurnSubagents([agent], {}), 3, '历史回合 subagents={} 也显示 3')
    assert.equal(countTurnSubagents([{ id: 'x', name: 'Agent', input: { tasks: [] } }], {}), 1)
    assert.equal(countTurnSubagents([{ id: 'y', name: 'mcp__kubea__Task', input: null }], {}), 1)
    assert.equal(countTurnSubagents([{ id: 'r', name: 'Read', input: {} }], {}), 0)
    const live = {
      s1: { tool_use_id: 'call-1' }, s2: { tool_use_id: 'call-1' }, s3: { tool_use_id: 'call-1' },
      s4: { tool_use_id: 'call-1' }, other: { tool_use_id: 'older-turn' },
    }
    assert.equal(countTurnSubagents([agent], live), 4, '续接派发的直播条目多于输入时取直播数')
  })
})

describe('R4 右侧子代理按持久化 Agent/Task 调用重建', () => {
  const agent = (status: 'running' | 'done' | 'error' | 'denied') => ({
    id: 'call-1', name: 'Agent', status,
    input: { tasks: [{ id: 'k8s', description: '核查 kube-system' }, { id: 'biz', subagent_type: 'k8s-inspector' }] },
  })

  it('每个 tasks[] 元素一条，名称取 description，状态取工具结果，没有结果记 unknown', () => {
    const done = rebuildTurnSubagents([agent('done'), { id: 'c2', name: 'mcp__kubea__Task', input: { description: '复核' }, status: 'error' }])
    assert.deepEqual(done.map((s) => [s.description, s.status, s.raw_status, s.restored]), [
      ['核查 kube-system', 'done', undefined, true],
      ['k8s-inspector', 'done', undefined, true],
      ['复核', 'error', undefined, true],
    ])
    assert.deepEqual(rebuildTurnSubagents([agent('running')]).map((s) => [s.status, s.raw_status]), [['done', 'unknown'], ['done', 'unknown']])
    assert.equal(rebuildTurnSubagents([agent('denied')])[0].status, 'error')
    assert.equal(rebuildTurnSubagents([agent('done')]).length, countTurnSubagents([agent('done')], {}), '与过程摘要同一口径')
  })

  it('有直播条目时只用直播；没有时取最近一轮（按 turnId 合并同轮追问）', () => {
    const live = { s1: { id: 's1', name: 'x', status: 'done' as const, startedAt: 1, tool_use_id: 'call-1' } }
    const msgs = [
      { role: 'assistant' as const, text: '', turnId: 'old', confirms: [], tools: [{ ...agent('done'), id: 'old-call' }] },
      { role: 'user' as const, text: 'q', tools: [], confirms: [] },
      { role: 'assistant' as const, text: '', turnId: 't2', confirms: [], tools: [agent('done')] },
      { role: 'assistant' as const, text: '追问答复', turnId: 't2', confirms: [], tools: [] },
    ]
    assert.equal(resolveInspectorSubagents(live, msgs, false), live)
    const rebuilt = Object.values(resolveInspectorSubagents({}, msgs, false))
    assert.equal(rebuilt.length, 2)
    assert.ok(rebuilt.every((s) => s.tool_use_id === 'call-1'), '只取最近一轮')
    assert.deepEqual(resolveInspectorSubagents({}, [msgs[1]], false), {})
  })
})

describe('R4b 流式期间只用直播子代理，parentId 口径一致', () => {
  const three = {
    id: 'call-3', name: 'Agent', status: 'running' as const,
    input: { tasks: [{ id: 'a' }, { id: 'b' }, { id: 'c' }] },
  }
  const msgs = [{ role: 'assistant' as const, text: '', turnId: 't', confirms: [], tools: [three] }]

  it('streaming:true 时直播只有 1 条也直接返回直播数据，不按 3 个 tasks 重建', () => {
    const live = { s1: { id: 's1', name: 'a', status: 'running' as const, startedAt: 1, tool_use_id: 'call-3' } }
    assert.equal(resolveInspectorSubagents(live, msgs, true), live)
    assert.deepEqual(resolveInspectorSubagents({}, msgs, true), {}, '直播条目还没到时也不重建')
    assert.equal(Object.keys(resolveInspectorSubagents({}, msgs, false)).length, 3)
  })

  it('子代理内部的 Agent/Task 子工具（带 parentId）摘要与右侧都不计', () => {
    const tools = [{ ...three, status: 'done' as const }, { id: 'nested', name: 'Task', input: {}, status: 'denied' as const, parentId: 'call-3' }]
    assert.equal(countTurnSubagents(tools, {}), 3)
    const rebuilt = resolveInspectorSubagents({}, [{ ...msgs[0], tools }], false)
    assert.equal(Object.keys(rebuilt).length, countTurnSubagents(tools, {}))
  })
})