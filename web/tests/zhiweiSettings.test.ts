import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import type { AiProvider, ShareCandidateUser } from '../src/api/ai.ts'
import {
  buildWeightedTokensFormula,
  computeQuotaPercent,
  estimateTokenCost,
  estimateWeightedTokens,
  filterShareCandidates,
  formatCompactTokenCount,
  formatCurrencyAmount,
  formatQuotaModeLabel,
  formatQuotaPeriodLabel,
  formatQuotaResetText,
  formatQuotaValue,
  formatShareModeLabel,
  formatQuotaDenyReason,
  getRecommendedQuotaSpec,
  isExperienceAdmin,
  isPlatformPolicyAdmin,
  normalizeProviderQuotaStatus,
  normalizeShareAnalytics,
  normalizeShareMode,
  redactProviderSecretsForViewer,
  resolveReferenceModelPrice,
} from '../src/features/zhiwei/settings/quotaUtils.ts'

describe('zhiwei settings: template recommended quota mode & pricing', () => {
  it('maps each vendor template to the expected recommended quota mode and period', () => {
    assert.deepEqual(
      { mode: getRecommendedQuotaSpec('bailian-token-plan').quota_mode, period: getRecommendedQuotaSpec('bailian-token-plan').default_period },
      { mode: 'weighted_tokens', period: 'monthly' },
    )
    for (const subTpl of ['bailian-coding-plan', 'kimi-coding', 'glm-coding', 'minimax-coding']) {
      const rec = getRecommendedQuotaSpec(subTpl)
      assert.equal(rec.quota_mode, 'turns', `${subTpl} should recommend turns`)
      assert.equal(rec.default_period, 'rolling_5h', `${subTpl} should recommend rolling_5h`)
    }
    const ollama = getRecommendedQuotaSpec('ollama')
    assert.equal(ollama.quota_mode, 'unlimited')
    assert.equal(ollama.default_period, 'total')

    for (const paygTpl of ['bailian-payg', 'deepseek', 'kimi-platform', 'glm-platform', 'minimax-platform', 'custom']) {
      const rec = getRecommendedQuotaSpec(paygTpl)
      assert.equal(rec.quota_mode, 'cost', `${paygTpl} should recommend cost`)
      assert.equal(rec.default_period, 'monthly', `${paygTpl} should recommend monthly`)
    }
  })

  it('resolves custom pricing overrides before builtin catalog and estimates token cost accurately', () => {
    const builtin = resolveReferenceModelPrice('bailian-payg', 'qwen3.8-max')
    assert.equal(builtin.source, 'builtin')
    assert.equal(builtin.currency, 'CNY')
    assert.equal(builtin.input_per_1m, 4.0)
    assert.equal(builtin.output_per_1m, 16.0)

    const overridden = resolveReferenceModelPrice('bailian-payg', 'qwen3.8-max', {
      'qwen3.8-max': { currency: 'USD', input_per_1m: 1.5, cache_write_per_1m: 2, cache_read_per_1m: 0.15, output_per_1m: 6 },
    })
    assert.equal(overridden.source, 'custom')
    assert.equal(overridden.currency, 'USD')
    assert.equal(overridden.input_per_1m, 1.5)

    // 1M input ($1.5) + 500K output ($3.0) = $4.5
    const cost = estimateTokenCost(overridden, 1_000_000, 0, 0, 500_000)
    assert.equal(Math.round(cost * 1000) / 1000, 4.5)
  })
})

describe('zhiwei settings: quota formatting, weighted formula & reset timestamps', () => {
  it('formats quota values across cost, weighted_tokens, turns, and unlimited', () => {
    assert.equal(formatCurrencyAmount(12.345, 'CNY'), '¥12.35')
    assert.equal(formatCurrencyAmount(0.0042, 'USD'), '$0.0042')
    assert.equal(formatCompactTokenCount(1_250_000), '1.25M')
    assert.equal(formatCompactTokenCount(45_200), '45.2K')

    assert.equal(formatQuotaValue('cost', 18.5, 'USD'), '$18.50')
    assert.equal(formatQuotaValue('weighted_tokens', 2_000_000), '2M wt')
    assert.equal(formatQuotaValue('turns', 60), '60 轮')
    assert.equal(formatQuotaValue('unlimited', 0), '不限额')
    assert.equal(computeQuotaPercent(25, 100), 25)
    assert.equal(computeQuotaPercent(150, 100), 100)
    assert.equal(computeQuotaPercent(10, 0), 0)
  })

  it('computes weighted tokens and renders formula string', () => {
    assert.equal(buildWeightedTokensFormula(), 'In×1 + CacheW×1.25 + CacheR×0.1 + Out×4')
    assert.equal(buildWeightedTokensFormula(6), 'In×1 + CacheW×1.25 + CacheR×0.1 + Out×6')
    // 1000*1 + 400*1.25 + 1000*0.1 + 200*5 = 1000 + 500 + 100 + 1000 = 2600
    assert.equal(estimateWeightedTokens(1000, 400, 1000, 200, 5), 2600)
  })

  it('formats period labels and reset countdowns deterministically', () => {
    assert.equal(formatQuotaModeLabel('weighted_tokens'), '加权 Token')
    assert.equal(formatQuotaPeriodLabel('rolling_5h'), '5h 滑窗')
    assert.equal(formatQuotaPeriodLabel('daily'), '按日')
    assert.equal(formatQuotaPeriodLabel('monthly'), '按月')

    assert.equal(formatQuotaResetText('total', null), '累计总量（不自动重置）')
    assert.equal(formatQuotaResetText('rolling_5h', ''), '5h 滚动窗口实时释放')

    const now = Date.UTC(2026, 11, 9, 10, 0, 0)
    const inTwoHours = new Date(now + (2 * 60 + 15) * 60_000).toISOString()
    const countdown = formatQuotaResetText('rolling_5h', inTwoHours, now)
    assert.equal(countdown.startsWith('2h 15m 后重置'), true)

    const past = new Date(now - 60_000).toISOString()
    assert.equal(formatQuotaResetText('daily', past, now).startsWith('即将重置'), true)
  })
})

describe('zhiwei settings: sharing candidate filter, secret redaction & analytics normalization', () => {
  it('normalizes share modes and filters share candidates by keyword & exclusions', () => {
    assert.equal(normalizeShareMode('specific_users'), 'specific_users')
    assert.equal(normalizeShareMode('selected_users'), 'specific_users')
    assert.equal(normalizeShareMode('all_users'), 'all_users')
    assert.equal(normalizeShareMode(undefined), 'private')

    const candidates: ShareCandidateUser[] = [
      { user_id: 'u-1', username: 'alice', display_name: 'Alice Chen', email: 'alice@kubea.io' },
      { user_id: 'u-2', username: 'bob', display_name: 'Bob Wang', email: 'bob@kubea.io' },
      { id: 'u-3', user_id: '', username: 'carol', display_name: 'Carol Liu' },
    ]
    const excluded = new Set(['u-1'])
    const filtered = filterShareCandidates(candidates, 'bob', excluded)
    assert.equal(filtered.length, 1)
    assert.equal(filtered[0].username, 'bob')

    const allExceptExcluded = filterShareCandidates(candidates, '', excluded)
    assert.deepEqual(
      allExceptExcluded.map((c) => c.username),
      ['bob', 'carol'],
    )
  })

  it('redacts secrets for non-owner viewers and normalizes Go/TS quota & analytics shapes', () => {
    const rawProvider: AiProvider & { my_quota_status?: unknown } = {
      id: 'p-1',
      name: 'Shared DeepSeek',
      template: 'deepseek',
      base_url: 'https://secret-gateway.internal/v1',
      auth_style: 'api_key',
      api_key: 'sk-****9999',
      models: [{ id: 'deepseek-v4-pro', label: 'DeepSeek V4 Pro', context_window: 128000, effort_levels: ['high'] }],
      enabled: true,
      created_at: '',
      updated_at: '',
      ownership: 'shared',
      my_quota_status: {
        allowed: true,
        quota_mode: 'cost',
        currency: 'CNY',
        limit: 100,
        used: 20,
        remaining: 80,
        period: 'monthly',
      },
    }

    const safe = redactProviderSecretsForViewer(rawProvider)
    assert.equal(safe.api_key, '')
    assert.equal(safe.base_url, '')
    const quota = normalizeProviderQuotaStatus(rawProvider)
    assert.equal(quota?.limit, 100)
    assert.equal(quota?.remaining, 80)

    const normalized = normalizeShareAnalytics({
      provider_id: 'p-1',
      pool: { quota_mode: 'cost', quota_limit: 500, currency: 'CNY', period: 'monthly', enabled: true },
      total: { cost_amount: 42.5, cost_currency: 'CNY', weighted_tokens: 12000, turn_count: 8, step_count: 24 },
      users: [
        {
          user_id: 'u-bob',
          user_name: 'Bob',
          quota_mode: 'cost',
          currency: 'CNY',
          period: 'monthly',
          quota_limit: 100,
          enabled: true,
          input_tokens: 1000,
          cache_read_tokens: 200,
          cache_write_tokens: 100,
          output_tokens: 500,
          weighted_tokens: 12000,
          cost_amount: 42.5,
          cost_currency: 'CNY',
          turn_count: 8,
          step_count: 24,
          used: 42.5,
          remaining: 57.5,
        },
      ],
    })
    assert.equal(normalized.total_cost, 42.5)
    assert.equal(normalized.total_turns, 8)
    assert.equal(normalized.pool_limit, 500)
    assert.equal(normalized.users[0].display_name, 'Bob')
    assert.equal(normalized.users[0].turns, 8)
  })

  it('evaluates platform policy and experience publish permissions cleanly', () => {
    assert.equal(isPlatformPolicyAdmin([], true), true)
    assert.equal(isPlatformPolicyAdmin(['agent.chat'], false), false)
    assert.equal(isPlatformPolicyAdmin(['agent.settings.write'], false), true)
    assert.equal(isPlatformPolicyAdmin(['agent.settings.manage'], false), true)
    assert.equal(isPlatformPolicyAdmin(['agent.skill.manage'], false), true)

    assert.equal(isExperienceAdmin([], true), true)
    assert.equal(isExperienceAdmin(['*'], false), true)
    assert.equal(isExperienceAdmin(['agent.*'], false), true)
    assert.equal(isExperienceAdmin(['agent.settings.manage'], false), true)
    assert.equal(isExperienceAdmin(['agent.settings.write'], false), false)
    assert.equal(isExperienceAdmin(['agent.skill.manage'], false), false)
  })

  it('translates quota deny reasons and formats platform vs personal share modes', () => {
    assert.equal(formatQuotaDenyReason('provider_private', 'platform'), '仅后台任务可用（未开放人工对话）')
    assert.equal(formatQuotaDenyReason('provider_private', 'personal'), '未共享的私有模型')
    assert.equal(formatQuotaDenyReason('pool_quota_exceeded'), '共享总配额池已耗尽')
    assert.equal(formatQuotaDenyReason('user_quota_exceeded'), '个人分配额度已耗尽')
    assert.equal(formatQuotaDenyReason('not_shared_with_user'), '未获授权使用此模型')

    assert.equal(normalizeShareMode(undefined, 'platform'), 'all_users')
    assert.equal(normalizeShareMode(undefined, 'personal'), 'private')
    assert.equal(formatShareModeLabel('private', 'platform'), '仅后台任务')
    assert.equal(formatShareModeLabel('specific_users', 'platform'), '指定成员对话')
    assert.equal(formatShareModeLabel('private', 'personal'), '仅自己可用')
    assert.equal(formatQuotaPeriodLabel(''), '累计总量')

    const withLivePool = normalizeShareAnalytics({
      provider_id: 'p-1',
      period: 'daily',
      pool: { quota_mode: 'cost', quota_limit: 500, currency: 'CNY', period: 'monthly', enabled: true },
      pool_used: 180,
      pool_limit: 500,
      pool_period: 'monthly',
      pool_quota_mode: 'cost',
      pool_currency: 'CNY',
      total_cost: 12,
      cost_currency: 'CNY',
      users: [],
    })
    assert.equal(withLivePool.pool_used, 180)
    assert.equal(withLivePool.pool_limit, 500)
    assert.equal(withLivePool.pool_period, 'monthly')
    assert.equal(withLivePool.total_cost, 12)
  })
})
