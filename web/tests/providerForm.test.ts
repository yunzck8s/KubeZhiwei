import test from 'node:test'
import assert from 'node:assert/strict'

import type { AiModel, AiProvider, ProviderOwnerScope, ProviderShareMode } from '../src/api/ai.ts'
import {
  buildProviderRequest,
  buildProviderSchema,
  type ModalEditableModel,
  type ProviderFormValues,
  type ProviderRequest,
  type ProviderSubmitContext,
} from '../src/lib/providerForm.ts'
import { parseContextWindow } from '../src/lib/providerTemplates.ts'

// R4-AI-0：ProviderModal 迁到 react-hook-form + zod。下面的 legacySubmit 是迁移前 ProviderModal.submit() 的逐字拷贝
// （把 setError / 接口调用换成返回值），用来证明新的校验规则与请求体和迁移前逐字段相同。
function legacySubmit(
  s: { apiKey: string; baseUrl: string; name: string; authStyle: string; models: ModalEditableModel[] },
  c: ProviderSubmitContext,
): { error: string } | { request: ProviderRequest } {
  const { editing, scope, template, isCustom, showBaseUrl, logo, shareMode, modelPricing } = c
  const { apiKey, baseUrl, name, authStyle, models } = s
  const chosen = models.filter((m) => m.checked)
  if (!editing && !apiKey.trim()) return { error: '请填写接口密钥' }
  if (showBaseUrl && !baseUrl.trim()) return { error: '请填写接口地址' }
  if (showBaseUrl && /[{}]/.test(baseUrl)) return { error: '接口地址包含未替换的占位符，请填写真实地址' }
  if (chosen.length === 0) return { error: '至少勾选一个启用模型' }
  if (chosen.some((m) => !m.id.trim())) return { error: '模型标识不能为空' }
  const seenIds = new Set<string>()
  for (const m of chosen) {
    const mid = m.id.trim()
    if (seenIds.has(mid)) return { error: `存在重复的模型标识：${mid}` }
    seenIds.add(mid)
  }
  if (chosen.some((m) => parseContextWindow(m.context_window) === null)) {
    return { error: '上下文窗口格式无效，示例：131072 / 256K / 1M' }
  }
  const cleanModels: AiModel[] = chosen.map(({ id, label, context_window, effort_levels, note }) => ({
    id: id.trim(),
    label: label.trim() || id.trim(),
    context_window: parseContextWindow(context_window) ?? 0,
    effort_levels,
    ...(note ? { note } : {}),
  }))
  const resolvedLogo = isCustom ? logo || 'none' : logo || c.templateDefaultLogo
  const cleanedPricing = Object.keys(modelPricing).length > 0 ? modelPricing : undefined
  if (editing) {
    return {
      request: {
        kind: 'update',
        id: editing.id,
        body: {
          ...editing,
          name: name.trim() || editing.name,
          logo: isCustom ? logo || 'none' : editing.logo,
          api_key: apiKey.trim(),
          base_url: showBaseUrl ? baseUrl.trim() : editing.base_url,
          auth_style: isCustom ? authStyle : editing.auth_style,
          owner_scope: (editing.owner_scope as ProviderOwnerScope | undefined) ?? scope,
          models: cleanModels,
          model_pricing: cleanedPricing ?? {},
        },
      },
    }
  }
  return {
    request: {
      kind: 'create',
      body: {
        template,
        name: name.trim() || undefined,
        logo: resolvedLogo,
        api_key: apiKey.trim(),
        owner_scope: scope,
        share_mode: shareMode,
        models: cleanModels,
        ...(showBaseUrl ? { base_url: baseUrl.trim() } : {}),
        ...(isCustom ? { auth_style: authStyle } : {}),
        ...(cleanedPricing ? { model_pricing: cleanedPricing } : {}),
      },
    },
  }
}

const row = (p: Partial<ModalEditableModel> = {}): ModalEditableModel => ({
  id: 'claude-sonnet-4-5',
  label: 'Claude Sonnet 4.5',
  context_window: '200K',
  effort_levels: ['low', 'high'],
  checked: true,
  ...p,
})
const editing: AiProvider = {
  id: 'p1',
  name: '旧名称',
  template: 'custom',
  logo: 'claude',
  base_url: 'https://old.example.com',
  auth_style: 'api_key',
  api_key: 'sk-****',
  models: [],
  enabled: true,
  created_at: '',
  updated_at: '',
  owner_scope: 'platform',
}
const baseCtx: ProviderSubmitContext = {
  scope: 'platform',
  template: 'anthropic',
  isCustom: false,
  showBaseUrl: false,
  logo: '',
  templateDefaultLogo: 'claude',
  shareMode: 'all_users' as ProviderShareMode,
  modelPricing: {},
}
const baseState = { apiKey: 'sk-1', baseUrl: 'https://api.example.com/anthropic', name: '', authStyle: 'api_key', models: [row()] }

const cases: { name: string; state: typeof baseState; ctx: ProviderSubmitContext }[] = [
  { name: '新增：合法', state: baseState, ctx: baseCtx },
  { name: '新增：名称与密钥带空白、模型含 note', state: { ...baseState, name: '  我的供应商 ', apiKey: '  sk-1 ', models: [row({ note: '仅团队版', label: '  ' })] }, ctx: baseCtx },
  { name: '新增：自定义 + 接口地址 + 价格覆写', state: baseState, ctx: { ...baseCtx, template: 'custom', isCustom: true, showBaseUrl: true, logo: '', modelPricing: { '*': { currency: 'USD', input_per_1m: 1 } } } },
  { name: '新增：未勾选的模型不提交', state: { ...baseState, models: [row(), row({ id: 'x', checked: false })] }, ctx: baseCtx },
  { name: '编辑：保持密钥不变（空）', state: { ...baseState, apiKey: '', name: '' }, ctx: { ...baseCtx, editing } },
  { name: '编辑：自定义改地址与鉴权', state: { ...baseState, apiKey: 'k', baseUrl: ' https://new.example.com ', authStyle: 'auth_token', name: '新名' }, ctx: { ...baseCtx, editing, isCustom: true, showBaseUrl: true, logo: 'none' } },
  { name: '错误：新增缺密钥', state: { ...baseState, apiKey: '  ' }, ctx: baseCtx },
  { name: '错误：缺接口地址', state: { ...baseState, baseUrl: ' ' }, ctx: { ...baseCtx, showBaseUrl: true } },
  { name: '错误：地址含占位符', state: { ...baseState, baseUrl: 'https://{host}/x' }, ctx: { ...baseCtx, showBaseUrl: true } },
  { name: '错误：编辑时显示接口地址且地址为空', state: { ...baseState, apiKey: '', baseUrl: '' }, ctx: { ...baseCtx, editing, isCustom: true, showBaseUrl: true } },
  {
    name: '编辑：provider 没有 owner_scope 时回退到弹窗 scope，并带价格覆写',
    state: { ...baseState, apiKey: '' },
    ctx: { ...baseCtx, scope: 'personal', editing: { ...editing, owner_scope: undefined }, modelPricing: { '*': { currency: 'CNY', input_per_1m: 2 } } },
  },
  { name: '新增：logo 与模板默认 logo 都为空时 logo 为 undefined', state: baseState, ctx: { ...baseCtx, logo: '', templateDefaultLogo: undefined } },
  { name: '不显示地址时不校验地址', state: { ...baseState, baseUrl: '' }, ctx: baseCtx },
  { name: '错误：没有勾选模型', state: { ...baseState, models: [row({ checked: false })] }, ctx: baseCtx },
  { name: '错误：模型标识为空', state: { ...baseState, models: [row({ id: '  ' })] }, ctx: baseCtx },
  { name: '错误：标识重复（trim 后）', state: { ...baseState, models: [row(), row({ id: ' claude-sonnet-4-5 ' })] }, ctx: baseCtx },
  { name: '错误：上下文窗口非法', state: { ...baseState, models: [row({ context_window: 'abc' })] }, ctx: baseCtx },
  { name: '错误：上下文窗口为空', state: { ...baseState, models: [row({ context_window: '' })] }, ctx: baseCtx },
  { name: '未勾选的模型不参与校验', state: { ...baseState, models: [row(), row({ id: '', context_window: 'bad', checked: false })] }, ctx: baseCtx },
]

for (const c of cases) {
  test(`providerForm 新旧一致：${c.name}`, () => {
    const legacy = legacySubmit(c.state, c.ctx)
    const schema = buildProviderSchema({ requireApiKey: !c.ctx.editing, showBaseUrl: c.ctx.showBaseUrl })
    const parsed = schema.safeParse(c.state)
    if ('error' in legacy) {
      assert.equal(parsed.success, false, '旧版报错时新版也必须报错')
      assert.ok(
        !parsed.success && parsed.error.issues.some((i) => i.message === legacy.error),
        `新版应包含旧版的第一条错误「${legacy.error}」`,
      )
    } else {
      assert.equal(parsed.success, true)
      const values: ProviderFormValues = c.state
      assert.deepEqual(buildProviderRequest(values, c.ctx), legacy.request)
    }
  })
}

test('providerForm：错误挂在对应字段上', () => {
  const schema = buildProviderSchema({ requireApiKey: true, showBaseUrl: true })
  const r = schema.safeParse({
    ...baseState,
    apiKey: '',
    baseUrl: '',
    models: [row({ id: 'a', context_window: 'x' }), row({ id: '' }), row({ id: 'a' })],
  })
  assert.equal(r.success, false)
  const at = (p: string) => (r.success ? undefined : r.error.issues.find((i) => i.path.join('.') === p)?.message)
  assert.equal(at('apiKey'), '请填写接口密钥')
  assert.equal(at('baseUrl'), '请填写接口地址')
  assert.equal(at('models.0.context_window'), '上下文窗口格式无效，示例：131072 / 256K / 1M')
  assert.equal(at('models.1.id'), '模型标识不能为空')
  assert.equal(at('models.2.id'), '存在重复的模型标识：a')
})

test('providerForm：没有勾选模型的错误挂在 models 整体上', () => {
  const schema = buildProviderSchema({ requireApiKey: false, showBaseUrl: false })
  const r = schema.safeParse({ ...baseState, models: [] })
  assert.equal(r.success, false)
  assert.ok(!r.success && r.error.issues.some((i) => i.path.join('.') === 'models' && i.message === '至少勾选一个启用模型'))
})
