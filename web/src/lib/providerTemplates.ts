// 供应商模板二级聚合、品牌图标解析、默认模型勾选与上下文窗口格式化纯函数（供组件与 node:test 共用）。
import type { AgentApiProtocol, AiModel, AiTemplate } from '../api/ai.ts'

export const AGENT_API_PROTOCOLS: readonly AgentApiProtocol[] = [
  'anthropic-messages',
  'openai-completions',
  'openai-responses',
  'google-generative-ai',
] as const

export const AGENT_API_PROTOCOL_OPTIONS: readonly { value: AgentApiProtocol; label: string }[] = [
  { value: 'anthropic-messages', label: 'Anthropic Messages' },
  { value: 'openai-completions', label: 'OpenAI Completions' },
  { value: 'openai-responses', label: 'OpenAI Responses' },
  { value: 'google-generative-ai', label: 'Google Generative AI' },
] as const

export const OPENAI_COMPAT_PRESET_IDS = ['custom', 'vllm', 'oneapi', 'qwen-openai', 'deepseek-openai'] as const

const OPENAI_COMPAT_PRESET_SET = new Set<string>(OPENAI_COMPAT_PRESET_IDS)

export function isOpenAIProtocol(protocol?: AgentApiProtocol | string | null): boolean {
  return protocol === 'openai-completions' || protocol === 'openai-responses'
}

export function isOpenAICompatPreset(templateId?: string | null): boolean {
  return Boolean(templateId && OPENAI_COMPAT_PRESET_SET.has(templateId))
}

export function defaultProtocolForTemplate(tpl: AiTemplate | undefined, templateId: string): AgentApiProtocol {
  if (tpl?.api_protocol && (AGENT_API_PROTOCOLS as readonly string[]).includes(tpl.api_protocol)) {
    return tpl.api_protocol
  }
  if (templateId === 'vllm' || templateId === 'oneapi' || templateId === 'qwen-openai' || templateId === 'deepseek-openai') {
    return 'openai-completions'
  }
  return 'anthropic-messages'
}

export function resolveEffectiveAuthStyle(protocol: AgentApiProtocol | undefined, authStyle: string): string {
  return isOpenAIProtocol(protocol) ? 'auth_token' : authStyle || 'api_key'
}

export interface OpenAICompatQuickPreset {
  id: 'custom' | 'vllm' | 'oneapi' | 'qwen-openai' | 'deepseek-openai'
  label: string
  baseUrl: string
  logo: ProviderLogoKey | 'none'
  modelId: string
  modelLabel: string
  contextWindow: string
}

export const OPENAI_COMPAT_QUICK_PRESETS: readonly OpenAICompatQuickPreset[] = [
  { id: 'vllm', label: 'vLLM', baseUrl: 'http://localhost:8000/v1', logo: 'gateway', modelId: '', modelLabel: '', contextWindow: '128K' },
  { id: 'oneapi', label: 'OneAPI', baseUrl: 'https://oneapi.example.com/v1', logo: 'gateway', modelId: '', modelLabel: '', contextWindow: '128K' },
  { id: 'qwen-openai', label: 'Qwen OpenAI', baseUrl: 'https://dashscope.aliyuncs.com/compatible-mode/v1', logo: 'bailian', modelId: 'qwen-max', modelLabel: 'Qwen Max', contextWindow: '128K' },
  { id: 'deepseek-openai', label: 'DeepSeek OpenAI', baseUrl: 'https://api.deepseek.com/v1', logo: 'deepseek', modelId: 'deepseek-chat', modelLabel: 'DeepSeek Chat', contextWindow: '128K' },
] as const

export type ProviderLogoKey =
  | 'bailian'
  | 'kimi'
  | 'deepseek'
  | 'glm'
  | 'ollama'
  | 'claude'
  | 'openai'
  | 'minimax'
  | 'doubao'
  | 'siliconflow'
  | 'openrouter'
  | 'gateway'

export const PROVIDER_LOGO_OPTIONS: readonly { key: ProviderLogoKey; label: string }[] = [
  { key: 'claude', label: 'Claude' },
  { key: 'openai', label: 'OpenAI' },
  { key: 'bailian', label: '阿里云百炼 / 千问' },
  { key: 'deepseek', label: 'DeepSeek' },
  { key: 'kimi', label: 'Kimi' },
  { key: 'glm', label: '智谱 GLM' },
  { key: 'minimax', label: 'MiniMax' },
  { key: 'doubao', label: '豆包 / 火山方舟' },
  { key: 'siliconflow', label: '硅基流动' },
  { key: 'openrouter', label: 'OpenRouter' },
  { key: 'ollama', label: 'Ollama' },
  { key: 'gateway', label: '通用网关' },
] as const

const VALID_LOGO_KEYS = new Set<string>(PROVIDER_LOGO_OPTIONS.map((o) => o.key))

const TEMPLATE_DEFAULT_LOGO: Record<string, ProviderLogoKey> = {
  'bailian-token-plan': 'bailian',
  'bailian-payg': 'bailian',
  'bailian-coding-plan': 'bailian',
  'kimi-coding': 'kimi',
  'kimi-platform': 'kimi',
  deepseek: 'deepseek',
  'deepseek-openai': 'deepseek',
  'qwen-openai': 'bailian',
  vllm: 'gateway',
  oneapi: 'gateway',
  'glm-coding': 'glm',
  'glm-platform': 'glm',
  'minimax-coding': 'minimax',
  'minimax-platform': 'minimax',
  ollama: 'ollama',
}

/**
 * 解析供应商最终展示图标：
 * 1. logo === 'none' 显式无图标 → null
 * 2. 显式合法 logo 标识 → 对应图标
 * 3. 按 template 匹配内置品牌图标（custom 默认返回 null）
 */
export function resolveProviderLogo(
  provider: { logo?: string; template?: string } | null | undefined,
): ProviderLogoKey | null {
  if (!provider) return null
  if (provider.logo === 'none') return null
  if (provider.logo && VALID_LOGO_KEYS.has(provider.logo)) {
    return provider.logo as ProviderLogoKey
  }
  if (provider.template && TEMPLATE_DEFAULT_LOGO[provider.template]) {
    return TEMPLATE_DEFAULT_LOGO[provider.template]
  }
  return null
}

const SUBSCRIPTION_TEMPLATES = new Set<string>([
  'bailian-token-plan',
  'bailian-coding-plan',
  'kimi-coding',
  'glm-coding',
  'minimax-coding',
])

export function isSubscriptionTemplate(template?: string | null): boolean {
  return Boolean(template && SUBSCRIPTION_TEMPLATES.has(template))
}

export interface VendorGroup {
  vendor: string
  vendorName: string
  vendorSummary: string
  defaultLogo: ProviderLogoKey | null
  plans: AiTemplate[]
}

const FALLBACK_VENDOR_META: Record<
  string,
  { vendor: string; vendorName: string; vendorSummary: string; planName: string; defaultLogo: ProviderLogoKey | null }
> = {
  'bailian-token-plan': {
    vendor: 'bailian',
    vendorName: '阿里云百炼',
    vendorSummary: '通义千问与主流模型全家桶',
    planName: 'Token Plan',
    defaultLogo: 'bailian',
  },
  'bailian-payg': {
    vendor: 'bailian',
    vendorName: '阿里云百炼',
    vendorSummary: '通义千问与主流模型全家桶',
    planName: '按量计费',
    defaultLogo: 'bailian',
  },
  'bailian-coding-plan': {
    vendor: 'bailian',
    vendorName: '阿里云百炼',
    vendorSummary: '通义千问与主流模型全家桶',
    planName: 'Coding Plan',
    defaultLogo: 'bailian',
  },
  'kimi-coding': {
    vendor: 'kimi',
    vendorName: 'Kimi',
    vendorSummary: '月之暗面长上下文与编程模型',
    planName: '会员订阅',
    defaultLogo: 'kimi',
  },
  'kimi-platform': {
    vendor: 'kimi',
    vendorName: 'Kimi',
    vendorSummary: '月之暗面长上下文与编程模型',
    planName: '按量计费',
    defaultLogo: 'kimi',
  },
  'glm-coding': {
    vendor: 'glm',
    vendorName: '智谱 GLM',
    vendorSummary: '智谱清言旗舰推理与编程模型',
    planName: '订阅套餐',
    defaultLogo: 'glm',
  },
  'glm-platform': {
    vendor: 'glm',
    vendorName: '智谱 GLM',
    vendorSummary: '智谱清言旗舰推理与编程模型',
    planName: '按量计费',
    defaultLogo: 'glm',
  },
  deepseek: {
    vendor: 'deepseek',
    vendorName: 'DeepSeek',
    vendorSummary: '深度求索高性价比推理模型',
    planName: '按量计费',
    defaultLogo: 'deepseek',
  },
  'deepseek-openai': {
    vendor: 'deepseek',
    vendorName: 'DeepSeek',
    vendorSummary: '深度求索高性价比推理模型',
    planName: 'OpenAI 兼容',
    defaultLogo: 'deepseek',
  },
  'qwen-openai': {
    vendor: 'bailian',
    vendorName: '阿里云百炼',
    vendorSummary: '通义千问与主流模型全家桶',
    planName: 'OpenAI 兼容',
    defaultLogo: 'bailian',
  },
  vllm: {
    vendor: 'vllm',
    vendorName: 'vLLM',
    vendorSummary: '私有化高吞吐 OpenAI 兼容推理服务',
    planName: 'OpenAI 兼容',
    defaultLogo: 'gateway',
  },
  oneapi: {
    vendor: 'oneapi',
    vendorName: 'OneAPI',
    vendorSummary: '统一聚合多模型 OpenAI 兼容网关',
    planName: 'OpenAI 兼容',
    defaultLogo: 'gateway',
  },
  'minimax-coding': {
    vendor: 'minimax',
    vendorName: 'MiniMax',
    vendorSummary: 'MiniMax 旗舰推理与编程模型',
    planName: '订阅套餐',
    defaultLogo: 'minimax',
  },
  'minimax-platform': {
    vendor: 'minimax',
    vendorName: 'MiniMax',
    vendorSummary: 'MiniMax 旗舰推理与编程模型',
    planName: '按量计费',
    defaultLogo: 'minimax',
  },
  ollama: {
    vendor: 'ollama',
    vendorName: 'Ollama',
    vendorSummary: '本地或内网自建开源模型服务',
    planName: '本地自建',
    defaultLogo: 'ollama',
  },
  custom: {
    vendor: 'custom',
    vendorName: '自定义',
    vendorSummary: '接入任意兼容接口或模型网关',
    planName: '自定义',
    defaultLogo: null,
  },
}

export function resolvePlanName(tpl: AiTemplate): string {
  return tpl.plan_name || FALLBACK_VENDOR_META[tpl.template]?.planName || tpl.name
}

/** 按 vendor 将平铺模板聚合为二级结构，保持后端返回的供应商先后顺序 */
export function groupTemplatesByVendor(templates: readonly AiTemplate[]): VendorGroup[] {
  const groups = new Map<string, VendorGroup>()
  for (const tpl of templates) {
    const fb = FALLBACK_VENDOR_META[tpl.template]
    const vendor = tpl.vendor || fb?.vendor || tpl.template
    const existing = groups.get(vendor)
    if (existing) {
      existing.plans.push(tpl)
      continue
    }
    const rawLogo = tpl.default_logo ?? fb?.defaultLogo ?? undefined
    const defaultLogo = rawLogo && rawLogo !== 'none' && VALID_LOGO_KEYS.has(rawLogo) ? (rawLogo as ProviderLogoKey) : null
    groups.set(vendor, {
      vendor,
      vendorName: tpl.vendor_name || fb?.vendorName || tpl.name,
      vendorSummary: tpl.vendor_summary || fb?.vendorSummary || tpl.doc,
      defaultLogo,
      plans: [tpl],
    })
  }
  return Array.from(groups.values())
}

/** 供应商列表卡片的中文方案标签（消除英文 template slug，仅保留百炼 Token Plan / Coding Plan 专有名） */
export function formatProviderBadgeLabel(templateId: string, templates?: readonly AiTemplate[]): string {
  const matched = templates?.find((t) => t.template === templateId)
  const fb = FALLBACK_VENDOR_META[templateId]
  const vendor = matched?.vendor || fb?.vendor || templateId
  const vendorName = matched?.vendor_name || fb?.vendorName || templateId
  const planName = matched?.plan_name || fb?.planName || ''
  if (vendor === 'custom' || templateId === 'custom') return '自定义'
  if (!planName || planName === vendorName) return vendorName
  const shortVendor = vendor === 'bailian' ? '百炼' : vendor === 'glm' ? '智谱' : vendorName
  return `${shortVendor} · ${planName}`
}

export function canEditProviderBaseUrl(tpl: AiTemplate | undefined, templateId: string): boolean {
  if (tpl?.editable_base_url !== undefined) return tpl.editable_base_url
  return (
    templateId === 'custom' ||
    templateId === 'vllm' ||
    templateId === 'oneapi' ||
    templateId === 'qwen-openai' ||
    templateId === 'deepseek-openai' ||
    templateId === 'ollama' ||
    templateId === 'bailian-payg' ||
    templateId === 'minimax-coding' ||
    templateId === 'minimax-platform'
  )
}

export function canFetchProviderModels(tpl: AiTemplate | undefined, templateId: string): boolean {
  if (tpl?.can_fetch_models !== undefined) return tpl.can_fetch_models
  return (
    templateId === 'custom' ||
    templateId === 'vllm' ||
    templateId === 'oneapi' ||
    templateId === 'qwen-openai' ||
    templateId === 'deepseek-openai' ||
    templateId === 'ollama' ||
    templateId === 'deepseek' ||
    templateId === 'kimi-platform' ||
    templateId === 'bailian-payg' ||
    templateId === 'glm-platform' ||
    templateId === 'minimax-coding' ||
    templateId === 'minimax-platform'
  )
}

export interface EditableModel extends Omit<AiModel, 'context_window'> {
  checked: boolean
  /** 原始输入文本（支持 131072 / 256K / 1M 写法），提交时 parseContextWindow 归一为数字 */
  context_window: string
}

/**
 * 初始化弹窗内模型列表：
 * - 新建模式：尊重 default_disabled（如百炼 Token Plan 团队版独享模型默认不勾选）；
 * - 编辑模式：已保存模型全部勾选，并将模板中尚未启用的预置模型（如升级团队版后需开启的模型）以未勾选状态追加在末尾供一键勾选。
 */
export function buildInitialEditableModels(
  models: readonly AiModel[],
  isEditing: boolean,
  templateModels?: readonly AiModel[],
): EditableModel[] {
  const initial: EditableModel[] = models.map((m) => ({
    ...m,
    context_window: contextWindowToInputText(m.context_window),
    checked: isEditing ? true : !m.default_disabled,
  }))
  if (isEditing && templateModels && templateModels.length > 0) {
    const savedIds = new Set(models.map((m) => m.id))
    for (const tm of templateModels) {
      if (!savedIds.has(tm.id)) {
        initial.push({
          ...tm,
          context_window: contextWindowToInputText(tm.context_window),
          checked: false,
        })
      }
    }
  }
  return initial
}

/**
 * 统一格式化上下文窗口展示文案：
 * - 兼容 983616（百炼 1M 安全水位）/ 1000000 / 1048576 统一展示为 1M，消除 961K / 977K / 1000K 割裂；
 * - 兼容二进制 KiB（262144 → 256K、202752 → 198K、196608 → 192K）与十进制整千（200000 → 200K）。
 */
export function formatContextWindow(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return '0'
  if (n % (1024 * 1024) === 0) return `${n / (1024 * 1024)}M`
  if (n % 1_000_000 === 0) return `${n / 1_000_000}M`
  if (n >= 950_000 && n <= 1_060_000) return '1M'
  if (n >= 1_000_000) return `${parseFloat((n / 1_000_000).toFixed(1))}M`
  if (n >= 1000 && n % 1000 === 0 && n % 1024 !== 0) return `${n / 1000}K`
  if (n >= 1024) return `${Math.round(n / 1024)}K`
  return String(Math.round(n))
}

/** 行内追加的上下文窗口后缀：窗口未知（≤0 / 非有限）时返回空串，避免出现「· 0」 */
export function contextWindowSuffix(n: number): string {
  return Number.isFinite(n) && n > 0 ? ` · ${formatContextWindow(n)}` : ''
}

/** 上下文输入解析：接受 131072 / 256K / 1M（K=1024，M=1024K，容忍空格与千分位），非法返回 null */
export function parseContextWindow(s: string): number | null {
  const t = s.trim().toLowerCase().replace(/[\s,，_]/g, '')
  const m = /^(\d+(?:\.\d+)?)(k|m)?$/.exec(t)
  if (!m) return null
  const v = Math.round(parseFloat(m[1]) * (m[2] === 'k' ? 1024 : m[2] === 'm' ? 1024 * 1024 : 1))
  return v > 0 ? v : null
}

/** 已有值转输入文本：能整除 1024K / 1024 才无损缩写，否则保留精确整数（如 983616 / 1000000） */
export function contextWindowToInputText(n: number): string {
  if (n > 0 && n % (1024 * 1024) === 0) return `${n / (1024 * 1024)}M`
  if (n > 0 && n % 1024 === 0) return `${n / 1024}K`
  return String(n)
}
