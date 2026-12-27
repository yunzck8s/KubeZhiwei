import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import type { AiModel, AiTemplate } from '../src/api/ai.ts'
import { EFFORT_LABEL, effortLabel } from '../src/lib/effortLevels.ts'
import {
  PROVIDER_LOGO_OPTIONS,
  buildInitialEditableModels,
  canEditProviderBaseUrl,
  canFetchProviderModels,
  contextWindowSuffix,
  contextWindowToInputText,
  formatContextWindow,
  formatProviderBadgeLabel,
  groupTemplatesByVendor,
  isSubscriptionTemplate,
  parseContextWindow,
  resolveProviderLogo,
} from '../src/lib/providerTemplates.ts'

const SAMPLE_TEMPLATES: AiTemplate[] = [
  {
    template: 'bailian-token-plan',
    vendor: 'bailian',
    vendor_name: '阿里云百炼',
    vendor_summary: '通义千问与主流模型全家桶',
    plan_name: 'Token Plan',
    default_logo: 'bailian',
    editable_base_url: false,
    can_fetch_models: false,
    name: '阿里云百炼（Token Plan）',
    base_url: 'https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic',
    auth_style: 'auth_token',
    models: [],
    doc: '使用百炼 Token Plan 专属密钥。',
  },
  {
    template: 'bailian-payg',
    vendor: 'bailian',
    vendor_name: '阿里云百炼',
    vendor_summary: '通义千问与主流模型全家桶',
    plan_name: '按量计费',
    default_logo: 'bailian',
    editable_base_url: true,
    can_fetch_models: true,
    name: '阿里云百炼（按量计费）',
    base_url: 'https://dashscope.aliyuncs.com/apps/anthropic',
    auth_style: 'auth_token',
    models: [],
    doc: '使用百炼通用密钥。',
  },
  {
    template: 'bailian-coding-plan',
    vendor: 'bailian',
    vendor_name: '阿里云百炼',
    vendor_summary: '通义千问与主流模型全家桶',
    plan_name: 'Coding Plan',
    default_logo: 'bailian',
    editable_base_url: false,
    can_fetch_models: false,
    name: '阿里云百炼（Coding Plan）',
    base_url: 'https://coding.dashscope.aliyuncs.com/apps/anthropic',
    auth_style: 'auth_token',
    models: [],
    doc: '使用百炼 Coding Plan 专属密钥。',
  },
  {
    template: 'kimi-coding',
    vendor: 'kimi',
    vendor_name: 'Kimi',
    vendor_summary: '月之暗面长上下文与编程模型',
    plan_name: '会员订阅',
    default_logo: 'kimi',
    editable_base_url: false,
    can_fetch_models: false,
    name: 'Kimi（会员订阅）',
    base_url: 'https://api.kimi.com/coding/',
    auth_style: 'api_key',
    models: [],
    doc: '会员订阅。',
  },
  {
    template: 'kimi-platform',
    vendor: 'kimi',
    vendor_name: 'Kimi',
    vendor_summary: '月之暗面长上下文与编程模型',
    plan_name: '按量计费',
    default_logo: 'kimi',
    editable_base_url: false,
    can_fetch_models: true,
    name: 'Kimi（开放平台按量）',
    base_url: 'https://api.moonshot.cn/anthropic',
    auth_style: 'auth_token',
    models: [],
    doc: '按量计费。',
  },
  {
    template: 'glm-coding',
    vendor: 'glm',
    vendor_name: '智谱 GLM',
    vendor_summary: '智谱清言旗舰推理与编程模型',
    plan_name: '订阅套餐',
    default_logo: 'glm',
    editable_base_url: false,
    can_fetch_models: false,
    name: '智谱 GLM（订阅套餐）',
    base_url: 'https://open.bigmodel.cn/api/anthropic',
    auth_style: 'auth_token',
    models: [],
    doc: '智谱订阅。',
  },
  {
    template: 'glm-platform',
    vendor: 'glm',
    vendor_name: '智谱 GLM',
    vendor_summary: '智谱清言旗舰推理与编程模型',
    plan_name: '按量计费',
    default_logo: 'glm',
    editable_base_url: false,
    can_fetch_models: true,
    name: '智谱 GLM（开放平台按量）',
    base_url: 'https://open.bigmodel.cn/api/anthropic',
    auth_style: 'auth_token',
    models: [],
    doc: '智谱按量。',
  },
  {
    template: 'deepseek',
    vendor: 'deepseek',
    vendor_name: 'DeepSeek',
    vendor_summary: '深度求索高性价比推理模型',
    plan_name: '按量计费',
    default_logo: 'deepseek',
    editable_base_url: false,
    can_fetch_models: true,
    name: 'DeepSeek（官方按量）',
    base_url: 'https://api.deepseek.com/anthropic',
    auth_style: 'api_key',
    models: [],
    doc: 'DeepSeek。',
  },
  {
    template: 'minimax-coding',
    vendor: 'minimax',
    vendor_name: 'MiniMax',
    vendor_summary: 'MiniMax 旗舰推理与编程模型',
    plan_name: '订阅套餐',
    default_logo: 'minimax',
    editable_base_url: true,
    can_fetch_models: true,
    name: 'MiniMax（M Plan 订阅）',
    base_url: 'https://api.minimaxi.com/anthropic',
    auth_style: 'auth_token',
    models: [],
    doc: 'MiniMax M Plan 订阅。',
  },
  {
    template: 'minimax-platform',
    vendor: 'minimax',
    vendor_name: 'MiniMax',
    vendor_summary: 'MiniMax 旗舰推理与编程模型',
    plan_name: '按量计费',
    default_logo: 'minimax',
    editable_base_url: true,
    can_fetch_models: true,
    name: 'MiniMax（开放平台按量）',
    base_url: 'https://api.minimaxi.com/anthropic',
    auth_style: 'auth_token',
    models: [],
    doc: 'MiniMax 按量计费。',
  },
  {
    template: 'ollama',
    vendor: 'ollama',
    vendor_name: 'Ollama',
    vendor_summary: '本地或内网自建开源模型服务',
    plan_name: '本地自建',
    default_logo: 'ollama',
    editable_base_url: true,
    can_fetch_models: true,
    name: 'Ollama（本地自建）',
    base_url: 'http://localhost:11434',
    auth_style: 'auth_token',
    models: [],
    doc: 'Ollama。',
  },
  {
    template: 'custom',
    vendor: 'custom',
    vendor_name: '自定义',
    vendor_summary: '接入任意兼容接口或模型网关',
    plan_name: '自定义',
    default_logo: 'none',
    editable_base_url: true,
    can_fetch_models: true,
    name: '自定义供应商',
    base_url: '',
    auth_style: 'api_key',
    models: [],
    doc: '自定义。',
  },
]

describe('providerTemplates: 二级供应商分组与能力映射', () => {
  it('将 12 个平铺模板聚合成 7 张顶级供应商卡片且保持方案顺序', () => {
    const groups = groupTemplatesByVendor(SAMPLE_TEMPLATES)
    assert.equal(groups.length, 7)
    assert.deepEqual(
      groups.map((g) => [g.vendor, g.plans.length, g.defaultLogo]),
      [
        ['bailian', 3, 'bailian'],
        ['kimi', 2, 'kimi'],
        ['glm', 2, 'glm'],
        ['deepseek', 1, 'deepseek'],
        ['minimax', 2, 'minimax'],
        ['ollama', 1, 'ollama'],
        ['custom', 1, null],
      ],
    )
    assert.deepEqual(
      groups[0].plans.map((p) => p.plan_name),
      ['Token Plan', '按量计费', 'Coding Plan'],
    )
    assert.deepEqual(
      groups[4].plans.map((p) => p.plan_name),
      ['订阅套餐', '按量计费'],
    )
  })

  it('兼容旧版后端未返回 vendor 字段时的兜底聚合与方案徽标中文化', () => {
    const legacy: AiTemplate[] = [
      { template: 'kimi-coding', name: 'Kimi Code', base_url: 'https://api.kimi.com/coding/', auth_style: 'api_key', models: [], doc: 'd' },
      { template: 'kimi-platform', name: 'Kimi API', base_url: 'https://api.moonshot.cn/anthropic', auth_style: 'auth_token', models: [], doc: 'd' },
      { template: 'minimax-coding', name: 'MiniMax Coding', base_url: 'https://api.minimaxi.com/anthropic', auth_style: 'auth_token', models: [], doc: 'd' },
      { template: 'minimax-platform', name: 'MiniMax Platform', base_url: 'https://api.minimaxi.com/anthropic', auth_style: 'auth_token', models: [], doc: 'd' },
      { template: 'custom', name: '自定义', base_url: '', auth_style: 'api_key', models: [], doc: 'd' },
    ]
    const groups = groupTemplatesByVendor(legacy)
    assert.equal(groups.length, 3)
    assert.equal(groups[0].vendorName, 'Kimi')
    assert.equal(groups[0].plans.length, 2)
    assert.equal(groups[1].vendorName, 'MiniMax')
    assert.equal(groups[1].plans.length, 2)
    assert.equal(groups[1].defaultLogo, 'minimax')
    assert.equal(groups[2].defaultLogo, null)

    assert.equal(formatProviderBadgeLabel('bailian-token-plan', SAMPLE_TEMPLATES), '百炼 · Token Plan')
    assert.equal(formatProviderBadgeLabel('bailian-payg', SAMPLE_TEMPLATES), '百炼 · 按量计费')
    assert.equal(formatProviderBadgeLabel('kimi-coding', SAMPLE_TEMPLATES), 'Kimi · 会员订阅')
    assert.equal(formatProviderBadgeLabel('glm-platform', SAMPLE_TEMPLATES), '智谱 · 按量计费')
    assert.equal(formatProviderBadgeLabel('minimax-coding', SAMPLE_TEMPLATES), 'MiniMax · 订阅套餐')
    assert.equal(formatProviderBadgeLabel('minimax-platform', SAMPLE_TEMPLATES), 'MiniMax · 按量计费')
    assert.equal(formatProviderBadgeLabel('custom', SAMPLE_TEMPLATES), '自定义')
  })

  it('正确判定订阅制套餐、接口地址可编辑性与模型列表拉取能力', () => {
    assert.equal(isSubscriptionTemplate('bailian-token-plan'), true)
    assert.equal(isSubscriptionTemplate('bailian-coding-plan'), true)
    assert.equal(isSubscriptionTemplate('kimi-coding'), true)
    assert.equal(isSubscriptionTemplate('glm-coding'), true)
    assert.equal(isSubscriptionTemplate('minimax-coding'), true)
    assert.equal(isSubscriptionTemplate('bailian-payg'), false)
    assert.equal(isSubscriptionTemplate('glm-platform'), false)
    assert.equal(isSubscriptionTemplate('minimax-platform'), false)

    assert.equal(canEditProviderBaseUrl(SAMPLE_TEMPLATES[0], 'bailian-token-plan'), false)
    assert.equal(canEditProviderBaseUrl(SAMPLE_TEMPLATES[1], 'bailian-payg'), true)
    assert.equal(canEditProviderBaseUrl(undefined, 'minimax-coding'), true)
    assert.equal(canEditProviderBaseUrl(undefined, 'minimax-platform'), true)
    assert.equal(canFetchProviderModels(SAMPLE_TEMPLATES[0], 'bailian-token-plan'), false)
    assert.equal(canFetchProviderModels(SAMPLE_TEMPLATES[1], 'bailian-payg'), true)
    assert.equal(canFetchProviderModels(SAMPLE_TEMPLATES[6], 'glm-platform'), true)
    assert.equal(canFetchProviderModels(undefined, 'minimax-coding'), true)
    assert.equal(canFetchProviderModels(undefined, 'minimax-platform'), true)
  })
})

describe('providerTemplates: 品牌图标优先级与默认模型勾选', () => {
  it('包含 12 款可选品牌图标且严格遵守 Q4 顺序与 显式图标 > none 空图标 > 模板默认 优先级', () => {
    assert.deepEqual(
      PROVIDER_LOGO_OPTIONS.map((o) => o.key),
      [
        'claude',
        'openai',
        'bailian',
        'deepseek',
        'kimi',
        'glm',
        'minimax',
        'doubao',
        'siliconflow',
        'openrouter',
        'ollama',
        'gateway',
      ],
    )
    assert.equal(resolveProviderLogo(null), null)
    assert.equal(resolveProviderLogo({ template: 'custom' }), null)
    assert.equal(resolveProviderLogo({ template: 'custom', logo: 'none' }), null)
    assert.equal(resolveProviderLogo({ template: 'custom', logo: 'claude' }), 'claude')
    assert.equal(resolveProviderLogo({ template: 'bailian-payg' }), 'bailian')
    assert.equal(resolveProviderLogo({ template: 'bailian-payg', logo: 'none' }), null)
    assert.equal(resolveProviderLogo({ template: 'glm-platform' }), 'glm')
    assert.equal(resolveProviderLogo({ template: 'minimax-coding' }), 'minimax')
    assert.equal(resolveProviderLogo({ template: 'minimax-platform' }), 'minimax')
  })

  it('新建模式按 default_disabled 过滤团队版模型勾选状态，编辑模式保留已存模型并追加模板未启用模型供按需开启', () => {
    const templateModels: AiModel[] = [
      { id: 'auto', label: 'Auto 智能路由', context_window: 983616, effort_levels: ['low', 'high', 'max'] },
      { id: 'qwen3.6-plus', label: 'Qwen3.6 Plus', context_window: 983616, effort_levels: ['low', 'high', 'max'], note: '仅团队版', default_disabled: true },
      { id: 'kimi-k2.5', label: 'Kimi K2.5', context_window: 262144, effort_levels: ['low', 'high'], note: '仅团队版', default_disabled: true },
    ]
    const created = buildInitialEditableModels(templateModels, false)
    assert.equal(created[0].checked, true)
    assert.equal(created[1].checked, false)
    assert.equal(created[2].checked, false)
    assert.equal(created[0].context_window, '983616')

    // 模拟已保存的个人版供应商（仅含 auto），打开编辑时仍可看到未启用的仅团队版模型并一键勾选
    const savedModels: AiModel[] = [
      { id: 'auto', label: 'Auto 自定义名', context_window: 983616, effort_levels: ['low', 'high', 'max'] },
    ]
    const edited = buildInitialEditableModels(savedModels, true, templateModels)
    assert.equal(edited.length, 3)
    assert.equal(edited[0].label, 'Auto 自定义名')
    assert.equal(edited[0].checked, true)
    assert.equal(edited[1].id, 'qwen3.6-plus')
    assert.equal(edited[1].checked, false)
    assert.equal(edited[1].note, '仅团队版')
    assert.equal(edited[2].id, 'kimi-k2.5')
    assert.equal(edited[2].checked, false)
  })
})

describe('providerTemplates & effortLevels: 上下文窗口格式化与纯中文思考档位', () => {
  it('将 983616 / 1000000 / 1048576 统一展示为 1M，且无损保留输入往返精度', () => {
    assert.equal(formatContextWindow(983616), '1M')
    assert.equal(formatContextWindow(1_000_000), '1M')
    assert.equal(formatContextWindow(1_048_576), '1M')
    assert.equal(formatContextWindow(262144), '256K')
    assert.equal(formatContextWindow(204800), '200K')
    assert.equal(formatContextWindow(202752), '198K')
    assert.equal(formatContextWindow(196608), '192K')
    assert.equal(formatContextWindow(200000), '200K')

    assert.equal(contextWindowToInputText(983616), '983616')
    assert.equal(parseContextWindow(contextWindowToInputText(983616)), 983616)
    assert.equal(contextWindowToInputText(202752), '198K')
    assert.equal(parseContextWindow('198K'), 202752)
    assert.equal(parseContextWindow('1M'), 1_048_576)
  })

  it('contextWindowSuffix 窗口未知（0 / 负数 / NaN）时为空串，已知时带「 · 」前缀', () => {
    assert.equal(contextWindowSuffix(0), '')
    assert.equal(contextWindowSuffix(-1), '')
    assert.equal(contextWindowSuffix(Number.NaN), '')
    assert.equal(contextWindowSuffix(262144), ' · 256K')
  })

  it('调用点必须经 contextWindowSuffix 拼「 · 窗口」，不得直接拼 formatContextWindow（窗口为 0 时会出现「· 0」）', () => {
    const files = [
      '../src/features/zhiwei/settings/SubagentPreferenceCard.tsx',
      '../src/views/AiSettings.tsx',
      '../src/views/ai-settings/ProviderModelList.tsx',
    ]
    for (const f of files) {
      const src = readFileSync(new URL(f, import.meta.url), 'utf8')
      assert.match(src, /contextWindowSuffix\(/, `${f} 应使用 contextWindowSuffix`)
      assert.doesNotMatch(src, /·\s*\$\{formatContextWindow\(/, `${f} 不得再直接拼「· \${formatContextWindow(」`)
      assert.doesNotMatch(src, /·\s*\{formatContextWindow\(/, `${f} 不得在 JSX 里直接拼「· {formatContextWindow(」`)
    }
  })

  it('AiSettings 模型详情行：窗口未知时整段「· 窗口 上下文」不渲染（不出现「0 上下文」）', () => {
    const src = readFileSync(new URL('../src/views/AiSettings.tsx', import.meta.url), 'utf8')
    assert.match(src, /model\.context_window > 0 &&[\s\S]{0,200}formatContextWindow\(model\.context_window\)\} 上下文/)
  })

  it('思考强度标签全部为纯中文 低 / 中 / 高 / 极高', () => {
    assert.deepEqual(EFFORT_LABEL, { low: '低', medium: '中', high: '高', max: '极高' })
    assert.equal(effortLabel('low'), '低')
    assert.equal(effortLabel('medium'), '中')
    assert.equal(effortLabel('high'), '高')
    assert.equal(effortLabel('max'), '极高')
  })
})
