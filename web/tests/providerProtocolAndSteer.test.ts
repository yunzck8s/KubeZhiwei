import test from 'node:test'
import assert from 'node:assert/strict'

import type { AiProvider, AiTemplate } from '../src/api/ai.ts'
import { buildProviderRequest, buildProviderSchema, type ModalEditableModel } from '../src/lib/providerForm.ts'
import {
  AGENT_API_PROTOCOL_OPTIONS,
  defaultProtocolForTemplate,
  canEditProviderBaseUrl,
  canFetchProviderModels,
  isOpenAICompatPreset,
  isOpenAIProtocol,
  OPENAI_COMPAT_PRESET_IDS,
  OPENAI_COMPAT_QUICK_PRESETS,
} from '../src/lib/providerTemplates.ts'
import {
  applySessionLifecycleEventState,
  createInitialZhiweiState,
  NEW_SESSION_ID,
} from '../src/stores/useZhiweiStore.ts'

const modelRow = (p: Partial<ModalEditableModel> = {}): ModalEditableModel => ({
  id: 'qwen-max',
  label: 'Qwen Max',
  context_window: '128K',
  effort_levels: ['low', 'medium', 'high'],
  checked: true,
  ...p,
})

test('provider protocol：支持 4 种协议并拒绝未知协议', () => {
  assert.deepEqual(
    AGENT_API_PROTOCOL_OPTIONS.map((o) => o.value),
    ['anthropic-messages', 'openai-completions', 'openai-responses', 'google-generative-ai'],
  )
  const schema = buildProviderSchema({ requireApiKey: true, showBaseUrl: true })
  const base = { name: 'test', apiKey: 'sk-1', baseUrl: 'https://api.example.com/v1', authStyle: 'api_key', models: [modelRow()] }
  for (const proto of ['anthropic-messages', 'openai-completions', 'openai-responses', 'google-generative-ai'] as const) {
    assert.equal(schema.safeParse({ ...base, apiProtocol: proto }).success, true)
  }
  const bad = schema.safeParse({ ...base, apiProtocol: 'azure-openai' })
  assert.equal(bad.success, false)
})

test('provider protocol：Phase 2 OpenAI 兼容预设不含 Azure 且默认 openai-completions', () => {
  assert.deepEqual([...OPENAI_COMPAT_PRESET_IDS], ['custom', 'vllm', 'oneapi', 'qwen-openai', 'deepseek-openai'])
  for (const id of OPENAI_COMPAT_QUICK_PRESETS.map((p) => p.id)) {
    assert.ok(!/azure/i.test(id))
  }
  for (const id of ['vllm', 'oneapi', 'qwen-openai', 'deepseek-openai']) {
    assert.equal(isOpenAICompatPreset(id), true)
    assert.equal(defaultProtocolForTemplate(undefined, id), 'openai-completions')
    assert.equal(canEditProviderBaseUrl(undefined, id), true)
    assert.equal(canFetchProviderModels(undefined, id), true)
  }
  assert.equal(isOpenAICompatPreset('azure-openai'), false)
  assert.equal(defaultProtocolForTemplate(undefined, 'custom'), 'anthropic-messages')
  const tplOverride: AiTemplate = {
    template: 'custom',
    name: 'Custom',
    base_url: 'https://example.com/v1',
    auth_style: 'auth_token',
    api_protocol: 'openai-responses',
    models: [],
    doc: '',
  }
  assert.equal(defaultProtocolForTemplate(tplOverride, 'custom'), 'openai-responses')
})

test('provider protocol：OpenAI 协议强制锁定 auth_style 为 auth_token (Bearer)', () => {
  assert.equal(isOpenAIProtocol('openai-completions'), true)
  assert.equal(isOpenAIProtocol('openai-responses'), true)
  assert.equal(isOpenAIProtocol('anthropic-messages'), false)
  assert.equal(isOpenAIProtocol('google-generative-ai'), false)

  const createReq = buildProviderRequest(
    {
      name: 'vLLM',
      apiKey: 'sk-vllm',
      baseUrl: 'http://localhost:8000/v1',
      authStyle: 'api_key', // 即使表单残留 x-api-key 也会被锁定覆盖为 Bearer
      apiProtocol: 'openai-completions',
      models: [modelRow()],
    },
    {
      scope: 'platform',
      template: 'vllm',
      isCustom: false,
      showBaseUrl: true,
      logo: 'gateway',
      shareMode: 'all_users',
      modelPricing: {},
    },
  )
  assert.equal(createReq.kind, 'create')
  if (createReq.kind === 'create') {
    assert.equal(createReq.body.api_protocol, 'openai-completions')
    assert.equal(createReq.body.auth_style, 'auth_token')
  }

  const existing: AiProvider = {
    id: 'p1',
    name: 'Old',
    template: 'custom',
    base_url: 'https://old.example.com',
    auth_style: 'api_key',
    api_protocol: 'anthropic-messages',
    api_key: 'sk-***',
    models: [],
    enabled: true,
    created_at: '',
    updated_at: '',
  }
  const updateReq = buildProviderRequest(
    {
      name: 'New',
      apiKey: '',
      baseUrl: 'https://api.openai.com/v1',
      authStyle: 'api_key',
      apiProtocol: 'openai-responses',
      models: [modelRow()],
    },
    {
      editing: existing,
      scope: 'platform',
      template: 'custom',
      isCustom: true,
      showBaseUrl: true,
      logo: 'openai',
      shareMode: 'all_users',
      modelPricing: {},
    },
  )
  assert.equal(updateReq.kind, 'update')
  if (updateReq.kind === 'update') {
    assert.equal(updateReq.body.api_protocol, 'openai-responses')
    assert.equal(updateReq.body.auth_style, 'auth_token')
  }
})

test('queue_update 生命周期：整体替换 steering/follow_up 并在 turn_start/done/stopped/error 清空', () => {
  let state = createInitialZhiweiState('alice', null, 1000)
  const sid = 'sess-q'
  state = applySessionLifecycleEventState(state, sid, 'queue_update', {
    steering: ['先检查 DNS', 123 as unknown as string],
    follow_up: ['总结根因'],
  }, 1001)
  assert.deepEqual(state.sessionsById[sid].steerQueue, ['先检查 DNS'])
  assert.deepEqual(state.sessionsById[sid].followUpQueue, ['总结根因'])

  // 整体替换（不是追加）
  state = applySessionLifecycleEventState(state, sid, 'queue_update', {
    steering: [],
    follow_up: ['输出 YAML 补丁'],
  }, 1002)
  assert.deepEqual(state.sessionsById[sid].steerQueue, [])
  assert.deepEqual(state.sessionsById[sid].followUpQueue, ['输出 YAML 补丁'])

  for (const resetEv of ['turn_start', 'done', 'stopped', 'error'] as const) {
    state = applySessionLifecycleEventState(state, sid, 'queue_update', {
      steering: ['s'],
      follow_up: ['f'],
    }, 1003)
    assert.equal(state.sessionsById[sid].steerQueue.length, 1)
    assert.equal(state.sessionsById[sid].followUpQueue.length, 1)
    state = applySessionLifecycleEventState(state, sid, resetEv, {}, 1004)
    assert.deepEqual(state.sessionsById[sid].steerQueue, [], `${resetEv} 应清空 steerQueue`)
    assert.deepEqual(state.sessionsById[sid].followUpQueue, [], `${resetEv} 应清空 followUpQueue`)
  }
  const fresh = createInitialZhiweiState('bob', null, 3000)
  assert.deepEqual(fresh.sessionsById[NEW_SESSION_ID].steerQueue, [])
  assert.deepEqual(fresh.sessionsById[NEW_SESSION_ID].followUpQueue, [])
})
