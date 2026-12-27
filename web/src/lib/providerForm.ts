// 供应商添加/编辑弹层（ProviderModal）的校验模型（zod）与请求体构造（纯函数，供组件与 node:test 共用）。
// 规则与提示文字沿用迁移前 ProviderModal.submit() 的逐条 if，顺序一一对应：
//   密钥（仅新增）→ 接口地址（仅显示时）→ 至少勾选一个模型 → 模型标识非空 → 标识不重复 → 上下文窗口格式。
// 迁移前只在顶部 Alert 里报第一条，现在每条挂到对应字段上（模型清单的整体错误挂在 models 本身）。
import { z } from 'zod'
import type {
  AgentApiProtocol,
  AiModel,
  AiProvider,
  ModelPricingOverride,
  ProviderOwnerScope,
  ProviderPayload,
  ProviderShareMode,
} from '../api/ai.ts'
import { AGENT_API_PROTOCOLS, parseContextWindow, resolveEffectiveAuthStyle, type EditableModel } from './providerTemplates.ts'

export interface ModalEditableModel extends EditableModel {
  manual?: boolean
}

export interface ProviderFormValues {
  name: string
  apiKey: string
  baseUrl: string
  authStyle: string
  apiProtocol?: AgentApiProtocol
  models: ModalEditableModel[]
}

export const MSG_API_KEY_REQUIRED = '请填写接口密钥'
export const MSG_BASE_URL_REQUIRED = '请填写接口地址'
export const MSG_BASE_URL_PLACEHOLDER = '接口地址包含未替换的占位符，请填写真实地址'
export const MSG_NO_MODEL_CHECKED = '至少勾选一个启用模型'
export const MSG_MODEL_ID_EMPTY = '模型标识不能为空'
export const MSG_CONTEXT_WINDOW_INVALID = '上下文窗口格式无效，示例：131072 / 256K / 1M'
export const msgDuplicateModelId = (id: string) => `存在重复的模型标识：${id}`

export function buildProviderSchema(opts: { requireApiKey: boolean; showBaseUrl: boolean }) {
  return z.object({
    name: z.string(),
    apiKey: z.string().refine((v) => !opts.requireApiKey || v.trim() !== '', MSG_API_KEY_REQUIRED),
    baseUrl: z.string().superRefine((v, ctx) => {
      if (!opts.showBaseUrl) return
      if (!v.trim()) ctx.addIssue({ code: 'custom', message: MSG_BASE_URL_REQUIRED })
      else if (/[{}]/.test(v)) ctx.addIssue({ code: 'custom', message: MSG_BASE_URL_PLACEHOLDER })
    }),
    authStyle: z.string(),
    apiProtocol: z.enum(AGENT_API_PROTOCOLS).optional(),
    models: z.array(z.custom<ModalEditableModel>()).superRefine((rows, ctx) => {
      const chosen = rows.map((m, i) => ({ m, i })).filter(({ m }) => m.checked)
      if (chosen.length === 0) ctx.addIssue({ code: 'custom', message: MSG_NO_MODEL_CHECKED })
      const seen = new Set<string>()
      for (const { m, i } of chosen) {
        const id = m.id.trim()
        if (!id) ctx.addIssue({ code: 'custom', path: [i, 'id'], message: MSG_MODEL_ID_EMPTY })
        else if (seen.has(id)) ctx.addIssue({ code: 'custom', path: [i, 'id'], message: msgDuplicateModelId(id) })
        else seen.add(id)
        if (parseContextWindow(m.context_window) === null) {
          ctx.addIssue({ code: 'custom', path: [i, 'context_window'], message: MSG_CONTEXT_WINDOW_INVALID })
        }
      }
    }),
  })
}

export interface ProviderSubmitContext {
  editing?: AiProvider
  scope: ProviderOwnerScope
  template: string
  isCustom: boolean
  showBaseUrl: boolean
  logo: string
  /** 当前模板的 default_logo（新增且 logo 为空时的回退） */
  templateDefaultLogo?: string
  shareMode: ProviderShareMode
  modelPricing: Record<string, ModelPricingOverride>
}

export type ProviderRequest =
  | { kind: 'update'; id: string; body: Partial<AiProvider> & { api_key: string } }
  | { kind: 'create'; body: ProviderPayload }

/** 校验通过后的值 → 接口请求。字段与迁移前 submit() 逐字段相同。 */
export function buildProviderRequest(values: ProviderFormValues, ctx: ProviderSubmitContext): ProviderRequest {
  const { editing, scope, template, isCustom, showBaseUrl, logo, shareMode, modelPricing } = ctx
  const chosen = values.models.filter((m) => m.checked)
  const cleanModels: AiModel[] = chosen.map(({ id, label, context_window, effort_levels, note }) => ({
    id: id.trim(),
    label: label.trim() || id.trim(),
    context_window: parseContextWindow(context_window) ?? 0,
    effort_levels,
    ...(note ? { note } : {}),
  }))
  const apiKey = values.apiKey.trim()
  const baseUrl = values.baseUrl.trim()
  const cleanedPricing = Object.keys(modelPricing).length > 0 ? modelPricing : undefined
  const apiProtocol = values.apiProtocol
  const resolvedAuthStyle = apiProtocol
    ? resolveEffectiveAuthStyle(apiProtocol, values.authStyle)
    : values.authStyle
  if (editing) {
    return {
      kind: 'update',
      id: editing.id,
      body: {
        ...editing,
        name: values.name.trim() || editing.name,
        logo: isCustom ? logo || 'none' : editing.logo,
        api_key: apiKey, // 空 = 保持不变
        base_url: showBaseUrl ? baseUrl : editing.base_url,
        auth_style: isCustom || apiProtocol ? resolvedAuthStyle : editing.auth_style,
        ...(apiProtocol ? { api_protocol: apiProtocol } : {}),
        owner_scope: (editing.owner_scope as ProviderOwnerScope | undefined) ?? scope,
        models: cleanModels,
        model_pricing: cleanedPricing ?? {},
      },
    }
  }
  const resolvedLogo = isCustom ? logo || 'none' : logo || ctx.templateDefaultLogo
  return {
    kind: 'create',
    body: {
      template,
      name: values.name.trim() || undefined,
      logo: resolvedLogo,
      api_key: apiKey,
      owner_scope: scope,
      share_mode: shareMode,
      models: cleanModels,
      ...(showBaseUrl ? { base_url: baseUrl } : {}),
      ...(isCustom || apiProtocol ? { auth_style: resolvedAuthStyle } : {}),
      ...(apiProtocol ? { api_protocol: apiProtocol } : {}),
      ...(cleanedPricing ? { model_pricing: cleanedPricing } : {}),
    },
  }
}
