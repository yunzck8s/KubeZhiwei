import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import type { AiModel, AiProvider, AiSession, AiSessionMessage, Effort } from '../src/api/ai.ts'
import {
  appendTextToBlocks,
  appendThinkingToBlocks,
  appendToolIdToBlocks,
  buildFallbackBlocksFromMessage,
  buildHistoryChatMessages,
  computeSessionUsageMetrics,
  filterProviderModels,
  formatAssistantTurnMetrics,
  resolveProviderAndModelSelection,
  settleTurnEnd,
} from '../src/lib/sessionListModel.ts'
import { EFFORTS, sortEfforts } from '../src/lib/effortLevels.ts'
import { normalizeUiPermissionMode, PERMISSION_MODES } from '../src/lib/permissionModes.ts'
import type { ChatTurnMsg } from '../src/lib/sessionListModel.ts'

const makeModel = (id: string, label: string, efforts: Effort[] = ['low', 'medium', 'high', 'max']): AiModel => ({
  id,
  label,
  context_window: 200_000,
  effort_levels: efforts,
})

const makeProvider = (overrides: Partial<AiProvider> = {}): AiProvider => ({
  id: 'p1',
  name: 'Claude 官方',
  template: 'custom',
  base_url: 'https://api.anthropic.com',
  auth_style: 'x-api-key',
  api_key: 'sk-****1234',
  models: [makeModel('claude-sonnet-4-6', 'Claude Sonnet 4.6', ['low', 'high', 'max'])],
  enabled: true,
  created_at: '2026-12-01T00:00:00Z',
  updated_at: '2026-12-01T00:00:00Z',
  ...overrides,
})

const effortsOf = (m?: AiModel): Effort[] =>
  m && m.effort_levels && m.effort_levels.length > 0 ? m.effort_levels : ['low', 'high', 'max']

describe('Issue #8a: atomic cross-provider model selection & flat searchable filter', () => {
  it('atomically switches provider, model, and validates effort against target model without stale closure', () => {
    const pA = makeProvider({
      id: 'anthropic',
      name: 'Claude',
      models: [makeModel('claude-opus-4-6', 'Opus 4.6', ['low', 'high', 'max'])],
    })
    const pB = makeProvider({
      id: 'bailian',
      name: '阿里云百炼',
      template: 'bailian-coding-plan',
      models: [
        makeModel('qwen3-max', 'Qwen3 Max', ['low', 'high', 'max']),
        makeModel('qwen3-coder-plus', 'Qwen3 Coder Plus', ['low', 'high']),
      ],
    })

    // 从 Claude Opus (max) 直接跨供应商切到 Bailian qwen3-coder-plus (仅支持 low/high)
    const resolved = resolveProviderAndModelSelection(
      [pA, pB],
      'bailian',
      'qwen3-coder-plus',
      'max',
      effortsOf,
    )
    assert.deepEqual(resolved, {
      providerId: 'bailian',
      modelId: 'qwen3-coder-plus',
      effort: 'low',
    })

    // 会话加载恢复显式 preferredEffort 时优先尊重合法档位
    const restored = resolveProviderAndModelSelection(
      [pA, pB],
      'bailian',
      'qwen3-coder-plus',
      'low',
      effortsOf,
      'high',
    )
    assert.deepEqual(restored, {
      providerId: 'bailian',
      modelId: 'qwen3-coder-plus',
      effort: 'high',
    })

    // 目标模型不存在时回退该供应商首个模型并校验 effort
    const fallbackModel = resolveProviderAndModelSelection(
      [pA, pB],
      'bailian',
      'non-existent',
      'max',
      effortsOf,
    )
    assert.deepEqual(fallbackModel, {
      providerId: 'bailian',
      modelId: 'qwen3-max',
      effort: 'max',
    })
  })

  it('filters enabled providers and models across provider name, model label, id, and note', () => {
    const providers = [
      makeProvider({
        id: 'p-bailian',
        name: '阿里云百炼 Coding Plan',
        template: 'bailian-coding-plan',
        models: [
          { id: 'qwen3.5-plus', label: 'Qwen 3.5 Plus', context_window: 1_000_000, effort_levels: ['low', 'high'] },
          { id: 'glm-5', label: 'GLM-5', context_window: 202_752, effort_levels: ['low', 'high'], note: '推理旗舰' },
        ],
      }),
      makeProvider({
        id: 'p-disabled',
        name: 'Disabled Provider',
        enabled: false,
        models: [makeModel('secret-model', 'Secret Model')],
      }),
    ]

    assert.equal(filterProviderModels(providers, '').length, 1)
    assert.equal(filterProviderModels(providers, 'glm')[0].models.map((m) => m.id).join(','), 'glm-5')
    assert.equal(filterProviderModels(providers, '推理旗舰')[0].models.map((m) => m.id).join(','), 'glm-5')
    assert.equal(filterProviderModels(providers, '百炼')[0].models.length, 2)
    assert.equal(filterProviderModels(providers, 'Secret').length, 0)
  })
})

describe('Issue #8b: accurate context meter, cache tokens & reload persistence', () => {
  it('restores last_context_usage and last_context_tokens on reload even before paginated list includes session', () => {
    const sessionFromDetail: AiSession = {
      id: 'sess-reload-1',
      sdk_session_id: 'sdk-1',
      title: 'OOM 排查',
      provider_id: 'p1',
      provider_name: 'Claude',
      model_id: 'claude-sonnet-4-6',
      effort: 'high',
      created_at: '2026-12-07T00:00:00Z',
      updated_at: '2026-12-07T01:00:00Z',
      total_input_tokens: 45_000,
      total_output_tokens: 3_200,
      total_cost_usd: 0.12,
      last_context_tokens: 31_120,
      last_context_window: 200_000,
      last_context_usage: {
        input_tokens: 1_200,
        cache_read_input_tokens: 28_000,
        cache_creation_input_tokens: 1_500,
        output_tokens: 420,
        total_context_tokens: 31_120,
        context_window: 200_000,
        auto_compact_threshold: 167_000,
        percentage: 15.6,
        source: 'sdk_context_usage',
        categories: [
          { name: 'System', tokens: 4_200 },
          { name: 'Messages', tokens: 26_920 },
        ],
      },
    }

    const metrics = computeSessionUsageMetrics([], 'sess-reload-1', [], sessionFromDetail)
    assert.equal(metrics.contextTokens, 31_120)
    assert.equal(metrics.contextWindow, 200_000)
    assert.equal(metrics.autoCompactThreshold, 167_000)
    assert.equal(metrics.contextPercentage, 15.6)
    assert.equal(metrics.contextSource, 'sdk_context_usage')
    assert.equal(metrics.contextCategories?.length, 2)
    assert.equal(metrics.inputTokens, 45_000)
    assert.equal(metrics.outputTokens, 3_200)
  })

  it('prefers live mid-turn context_usage over session snapshot and falls back to last assistant step usage', () => {
    const liveMetrics = computeSessionUsageMetrics(
      [
        {
          usage: {
            input_tokens: 2000,
            cache_read_input_tokens: 12_000,
            cache_creation_input_tokens: 800,
            output_tokens: 500,
          },
          contextUsage: {
            input_tokens: 1800,
            cache_read_input_tokens: 20_000,
            cache_creation_input_tokens: 1000,
            output_tokens: 600,
            total_context_tokens: 23_400,
            context_window: 1_000_000,
            percentage: 2.3,
            source: 'stream_usage',
          },
        },
      ],
      's1',
      [],
      {
        id: 's1',
        total_input_tokens: 100,
        total_output_tokens: 50,
        last_context_tokens: 1000,
        last_context_window: 200_000,
        last_context_usage: null,
      },
    )
    assert.equal(liveMetrics.contextTokens, 23_400)
    assert.equal(liveMetrics.contextWindow, 1_000_000)
    assert.equal(liveMetrics.cacheReadTokens, 12_000)
    assert.equal(liveMetrics.cacheWriteTokens, 800)

    // 无 last_context_usage/last_context_tokens 时回落最后一条助手消息 usage（含 cache read/write）
    const msgFallback = computeSessionUsageMetrics(
      [
        {
          usage: {
            input_tokens: 500,
            cache_read_input_tokens: 9_000,
            cache_creation_input_tokens: 1_000,
            output_tokens: 250,
          },
        },
      ],
      's2',
      [],
      null,
    )
    assert.equal(msgFallback.contextTokens, 10_750)
  })
})

describe('Issue #8c: chronological interleaved blocks & history reconstruction', () => {
  it('preserves thinking -> text -> tool_group -> thinking -> text order and settles live thinking blocks', () => {
    let blocks = appendThinkingToBlocks([], '先检查 Pod 状态', 1000)
    blocks = appendTextToBlocks(blocks, '我先查看异常 Pod。', 1500)
    assert.equal(blocks[0].kind, 'thinking')
    assert.equal(blocks[0].live, false)
    assert.equal(blocks[0].durationMs, 500)
    assert.equal(blocks[1].kind, 'text')

    blocks = appendToolIdToBlocks(blocks, 'tool-1', 1600)
    blocks = appendToolIdToBlocks(blocks, 'tool-2', 1700)
    // 连续工具调用聚合在同一 tool_group，且重复 ID 不重复插入
    blocks = appendToolIdToBlocks(blocks, 'tool-2', 1750)
    assert.equal(blocks.length, 3)
    assert.deepEqual(blocks[2], { id: 'tools-2', kind: 'tool_group', toolIds: ['tool-1', 'tool-2'] })

    blocks = appendThinkingToBlocks(blocks, '发现 CrashLoopBackOff，接着看日志', 2000)
    blocks = appendToolIdToBlocks(blocks, 'tool-3', 2600)
    blocks = appendTextToBlocks(blocks, '根因为 OOMKilled。', 3200)

    assert.deepEqual(
      blocks.map((b) => b.kind),
      ['thinking', 'text', 'tool_group', 'thinking', 'tool_group', 'text'],
    )
    assert.equal(blocks[3].kind, 'thinking')
    assert.equal(blocks[3].live, false)
    assert.equal(blocks[3].durationMs, 600)

    // settleTurnEnd 应同时收口遗留的 live thinking block
    const liveMsg: ChatTurnMsg = {
      role: 'assistant',
      text: '部分内容',
      tools: [{ id: 't-run', name: 'Bash', input: {}, status: 'running' }],
      confirms: [],
      streaming: true,
      thinkingSince: 4000,
      blocks: appendThinkingToBlocks([], '进行中思考', 4000),
    }
    const settled = settleTurnEnd(liveMsg, 4800)
    assert.equal(settled.streaming, false)
    assert.equal(settled.thinkingSince, undefined)
    assert.equal(settled.thinkingDurationMs, 800)
    assert.equal(settled.blocks?.[0].kind, 'thinking')
    if (settled.blocks?.[0].kind === 'thinking') {
      assert.equal(settled.blocks[0].live, false)
      assert.equal(settled.blocks[0].durationMs, 800)
    }
    assert.equal(settled.tools[0].status, 'error')
  })

  it('reconstructs chronological interleaved blocks and cumulative/last-step usage from GET /session/:id/messages', () => {
    const raw: AiSessionMessage[] = [
      { role: 'user', text: '排查 coredns 异常', tools: [] },
      {
        role: 'assistant',
        thinking: '先列出 kube-system Pod',
        text: '我先查看 kube-system 下的 Pod 状态。',
        tools: [
          { id: 't1', name: 'mcp__kubea__list_pods', input: { namespace: 'kube-system' } },
          { id: 'todo1', name: 'TodoWrite', input: { todos: [] } },
        ],
        usage: {
          input_tokens: 800,
          cache_read_input_tokens: 4000,
          cache_creation_input_tokens: 200,
          output_tokens: 120,
        },
      },
      {
        role: 'user',
        text: '',
        tools: [],
        results: [{ tool_use_id: 't1', preview: 'coredns-1 CrashLoopBackOff' }],
      },
      {
        role: 'assistant',
        thinking: '查看容器日志定位退出码',
        text: '发现 coredns 处于 CrashLoopBackOff，根因为 OOMKilled。',
        tools: [],
        usage: {
          input_tokens: 900,
          cache_read_input_tokens: 5200,
          cache_creation_input_tokens: 100,
          output_tokens: 280,
        },
      },
    ]

    const built = buildHistoryChatMessages(raw, (n) => n === 'TodoWrite')
    assert.equal(built.length, 2)
    const assistant = built[1]
    assert.equal(assistant.role, 'assistant')
    assert.equal(assistant.tools.length, 1)
    assert.equal(assistant.tools[0].status, 'done')
    assert.deepEqual(
      assistant.blocks?.map((b) => b.kind),
      ['thinking', 'text', 'tool_group', 'thinking', 'text'],
    )
    assert.deepEqual(assistant.usage, {
      input_tokens: 1700,
      cache_read_input_tokens: 9200,
      cache_creation_input_tokens: 300,
      output_tokens: 400,
    })
    assert.equal(assistant.lastStepUsage?.output_tokens, 280)

    // 兜底构造块结构对无 blocks 历史数据可用
    const fb = buildFallbackBlocksFromMessage({
      tools: [{ id: 't1', parentId: null }],
      confirms: [],
      thinking: '思考内容',
      text: '正文结论',
    })
    assert.deepEqual(
      fb.map((b) => b.kind),
      ['tool_group', 'thinking', 'text'],
    )
  })
})

describe('Issue #8d: always-visible output speed & token metrics formatting', () => {
  it('formats speed, output tokens, TTFT, and duration for both tool and pure-text replies', () => {
    const res = formatAssistantTurnMetrics({
      tokensPerSec: 58.4,
      usage: {
        input_tokens: 1_200,
        cache_read_input_tokens: 28_000,
        cache_creation_input_tokens: 1_500,
        output_tokens: 1_240,
      },
      ttftMs: 800,
      durationMs: 21_200,
      durationApiMs: 18_500,
      decodeDurationMs: 21_233,
      costUSD: 0.0234,
      meta: 'claude-sonnet-4-6 · 高',
    })
    assert.equal(res.summaryText, '⚡ 58.4 tok/s · 输出 1,240 tok · 首字 0.8s · 耗时 21.2s')
    assert.ok(res.tooltipRows.some((r) => r.label === '缓存读取' && r.value === '28,000'))
    assert.ok(res.tooltipRows.some((r) => r.label === '缓存写入' && r.value === '1,500'))
    assert.ok(res.tooltipRows.some((r) => r.label === '模型配置' && r.value === 'claude-sonnet-4-6 · 高'))

    // 无 tokens_per_sec 时按 decodeDurationMs + output_tokens 自动计算
    const derived = formatAssistantTurnMetrics({
      usage: { output_tokens: 600 },
      decodeDurationMs: 10_000,
      durationMs: 12_000,
    })
    assert.equal(derived.summaryText, '⚡ 60.0 tok/s · 输出 600 tok · 耗时 12.0s')

    // 历史消息仅有 usage 时仍展示输出 Token
    const historyOnlyUsage = formatAssistantTurnMetrics({
      usage: { input_tokens: 500, output_tokens: 320 },
    })
    assert.equal(historyOnlyUsage.summaryText, '输出 320 tok')
  })

  it('enforces UI component contracts for #8a-#8d', () => {
    const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')

    const aiCss = readFileSync(join(srcRoot, 'styles', 'ai.css'), 'utf8')
    const composerCss = readFileSync(join(srcRoot, 'styles', 'ai-composer.css'), 'utf8')
    // 模型胶囊样式唯一收口于 ai-composer.css，ai.css 不得再有覆盖规则
    assert.doesNotMatch(aiCss, /\.cds-model-switcher-trigger/)
    assert.match(composerCss, /\.cds-model-switcher-trigger:hover:not\(:disabled\):not\(:focus-visible\)/)
    assert.match(composerCss, /\.cds-model-switcher-trigger\[data-open="true"\]:not\(:focus-visible\)/)
    assert.match(composerCss, /\.cds-model-switcher-trigger\[data-popup-open\]:not\(:focus-visible\)/)
    assert.equal(composerCss.match(/^\.cds-picker-chevron \{/gm)?.length, 1)

    const popoverTsx = readFileSync(join(srcRoot, 'components', 'ai', 'ModelSwitcherPopover.tsx'), 'utf8')
    assert.match(popoverTsx, /isSubscriptionTemplate/)
    assert.match(popoverTsx, /formatContextWindow/)
    assert.match(popoverTsx, /from 'cmdk'/)
    assert.doesNotMatch(popoverTsx, /SegmentedControl/)

    const timelineTsx = readFileSync(join(srcRoot, 'components', 'ai', 'TurnProcessTimeline.tsx'), 'utf8')
    assert.match(timelineTsx, /cache_read_input_tokens/)
    assert.match(timelineTsx, /cache_creation_input_tokens/)
    assert.match(timelineTsx, /summarizeActivityTools/)
    assert.match(timelineTsx, /RollingNumber/)
    assert.match(timelineTsx, /ShimmerText/)
    assert.match(timelineTsx, /const open = manual \?\? false/)
    assert.match(timelineTsx, /<ThinkingAccordion[\s\S]*?\bcompact\b/)

    const interleavedTsx = readFileSync(join(srcRoot, 'components', 'ai', 'InterleavedTurnStream.tsx'), 'utf8')
    assert.match(interleavedTsx, /projectTurnSegments/)

    const thinkingTsx = readFileSync(join(srcRoot, 'components', 'ai', 'ThinkingAccordion.tsx'), 'utf8')
    assert.match(thinkingTsx, /ThinkingCompactPreview/)
    assert.match(thinkingTsx, /WebkitLineClamp:\s*2/)
    assert.match(thinkingTsx, /<ShimmerText active=\{isThinkingLive\}>/)
    assert.match(thinkingTsx, /compact\?: boolean/)

    const composerTsx = readFileSync(join(srcRoot, 'components', 'ai', 'ChatComposer.tsx'), 'utf8')
    assert.match(composerTsx, /<BorderBeam\b[\s\S]*?size="line"/)
    assert.match(composerTsx, /effortPulseNonce/)
    // R4-AI-C：Sender（@ant-design/x）换成 ui/textarea 自写输入框；IME 守卫与 inputElement 访问器仍在
    assert.doesNotMatch(composerTsx, /@ant-design\//)
    assert.doesNotMatch(composerTsx, /<Sender\b/)
    assert.match(composerTsx, /from '\.\.\/ui\/textarea'/)
    assert.match(composerTsx, /<Textarea\b[\s\S]*?autoSize=\{\{ minRows: 2, maxRows: 6 \}\}/)
    assert.match(composerTsx, /composing\.current \|\| e\.nativeEvent\.isComposing \|\| e\.keyCode === 229/)
    assert.match(composerTsx, /querySelector\('textarea'\)/)
    assert.match(composerTsx, /@base-ui\/react\/menu/)

    const motionPrimitivesTsx = readFileSync(join(srcRoot, 'components', 'ai', 'AiMotionPrimitives.tsx'), 'utf8')
    assert.match(motionPrimitivesTsx, /export function RollingNumber\b/)
    assert.match(motionPrimitivesTsx, /export function ShimmerText\b/)
    assert.doesNotMatch(motionPrimitivesTsx, /export function ComposerBorderTrail\b/)

    const effortSwitcherTsx = readFileSync(join(srcRoot, 'components', 'ai', 'EffortQuickSwitcher.tsx'), 'utf8')
    assert.match(effortSwitcherTsx, /export function EffortQuickSwitcher\b/)
    assert.match(effortSwitcherTsx, /@base-ui\/react\/slider/)
    assert.match(effortSwitcherTsx, /@base-ui\/react\/popover/)
    assert.match(effortSwitcherTsx, /from 'lucide-react'/)
    assert.match(effortSwitcherTsx, /\bBrain\b/)
    assert.match(effortSwitcherTsx, /\bZap\b/)
    assert.match(effortSwitcherTsx, /cds-effort-trigger-icon[\s\S]*isMax\s*\?[\s\S]*<Zap[\s\S]*:\s*\([\s\S]*<Brain/)
    assert.doesNotMatch(effortSwitcherTsx, /EffortEnergyArcIcon/)
    assert.doesNotMatch(effortSwitcherTsx, /cds-effort-pill-burst/)
    assert.match(effortSwitcherTsx, /<Slider\.Indicator[\s\S]*?<EffortParticleCanvas/)
    assert.match(effortSwitcherTsx, /\buseSpring\b/)
    assert.match(effortSwitcherTsx, /\buseVelocity\b/)
    assert.match(effortSwitcherTsx, /\bAnimatePresence\b/)
    assert.match(effortSwitcherTsx, /\bcomputeSwitchPhysics\b/)
    assert.match(effortSwitcherTsx, /springCenterMV=\{springCenterMV\}/)
    assert.match(effortSwitcherTsx, /collisionAvoidance/)
    assert.match(effortSwitcherTsx, /side = 'top'/)
    assert.match(effortSwitcherTsx, /cds-effort-popover/)
    assert.match(effortSwitcherTsx, /cds-effort-slider-track/)

    const aiMotionCss = readFileSync(join(srcRoot, 'styles', 'ai-motion.css'), 'utf8')
    assert.match(aiMotionCss, /\.cds-effort-trigger\s*\{[\s\S]*?justify-content:\s*center;[\s\S]*?min-width:\s*64px;/)
    assert.match(aiMotionCss, /\.cds-effort-trigger-icon\s*\{[\s\S]*?width:\s*14px;/)

    const permissionPickerTsx = readFileSync(join(srcRoot, 'components', 'ai', 'PermissionPicker.tsx'), 'utf8')
    assert.match(permissionPickerTsx, /export function PermissionPicker\b/)
    assert.match(permissionPickerTsx, /canBypassPermissions/)
    assert.match(permissionPickerTsx, /collisionAvoidance/)
    assert.match(permissionPickerTsx, /side = 'top'/)
    assert.equal(PERMISSION_MODES.length, 4)
    assert.deepEqual(
      PERMISSION_MODES.map((m) => m.label),
      ['计划模式', '请求批准', '帮我批准', '完全访问权限'],
    )
    for (const m of PERMISSION_MODES) {
      assert.ok(m.desc.length <= 16, `permission mode ${m.v} desc too long (${m.desc.length} chars)`)
    }

    const contextBadgeTsx = readFileSync(join(srcRoot, 'components', 'ai', 'ContextUsageBadge.tsx'), 'utf8')
    assert.match(contextBadgeTsx, /@base-ui\/react\/popover/)
    assert.match(contextBadgeTsx, /openOnHover/)
    assert.match(contextBadgeTsx, /collisionAvoidance/)
    assert.match(contextBadgeTsx, /side = 'top'/)

    const bubblesTsx = readFileSync(join(srcRoot, 'components', 'ai', 'ChatMessageBubbles.tsx'), 'utf8')
    assert.match(bubblesTsx, /MessageMetricsFooter/)

    const assistantTsx = readFileSync(join(srcRoot, 'views', 'AiAssistant.tsx'), 'utf8')
    assert.match(assistantTsx, /<ZhiweiWorkspace\b/)

    const zhiweiComposerTsx = readFileSync(join(srcRoot, 'features', 'zhiwei', 'ZhiweiComposer.tsx'), 'utf8')
    assert.doesNotMatch(zhiweiComposerTsx, /variant="header"/)
    assert.equal(zhiweiComposerTsx.match(/<ZhiweiModelPicker\b/g)?.length ?? 0, 1)
    assert.match(zhiweiComposerTsx, /<ZhiweiModelPicker[\s\S]*enableHotkey/)
    assert.equal(zhiweiComposerTsx.match(/<ContextUsageBadge\b/g)?.length ?? 0, 1)
    assert.match(zhiweiComposerTsx, /popoverSide/)
    assert.match(zhiweiComposerTsx, /<ContextUsageBadge[\s\S]*<PermissionPicker/)
    assert.match(zhiweiComposerTsx, /<EffortQuickSwitcher\b/)
    assert.match(zhiweiComposerTsx, /effortPulseNonce/)

    const threadTsx = readFileSync(join(srcRoot, 'features', 'zhiwei', 'ZhiweiThread.tsx'), 'utf8')
    assert.match(threadTsx, /TurnProcessTimeline/)
    assert.match(threadTsx, /ThinkingAccordion/)
    assert.match(threadTsx, /StreamdownMessage/)

    const ctrlTsx = readFileSync(join(srcRoot, 'features', 'zhiwei', 'useZhiweiChatController.ts'), 'utf8')
    assert.match(ctrlTsx, /handlePickModel/)
    assert.match(ctrlTsx, /handlePickEffort/)
    assert.match(ctrlTsx, /effortPulseNonce/)

    const procTs = readFileSync(join(srcRoot, 'features', 'zhiwei', 'zhiweiStreamProcessor.ts'), 'utf8')
    assert.match(procTs, /case 'context_usage':/)
    assert.match(
      procTs,
      /case 'message_delta':[\s\S]*?if\s*\(b\.think\)\s*flushSessionDeltaBuffer[\s\S]*?b\.delta\s*\+=[\s\S]*?settleThinking\(/,
    )
    assert.match(
      procTs,
      /case 'thinking_delta':[\s\S]*?if\s*\(b\.delta\)\s*flushSessionDeltaBuffer[\s\S]*?b\.think\s*\+=/,
    )
  })

  it('orders 4-tier effort stops canonically and normalizes legacy/non-superadmin permission modes', () => {
    assert.deepEqual(EFFORTS, ['low', 'medium', 'high', 'max'])
    assert.deepEqual(sortEfforts(['max', 'low', 'medium', 'low']), ['low', 'medium', 'max'])
    assert.deepEqual(sortEfforts([]), ['low', 'medium', 'high', 'max'])

    assert.equal(normalizeUiPermissionMode('default', true), 'default')
    assert.equal(normalizeUiPermissionMode('plan', true), 'plan')
    assert.equal(normalizeUiPermissionMode('plan', false), 'plan')
    assert.equal(normalizeUiPermissionMode('acceptEdits', true), 'auto')
    assert.equal(normalizeUiPermissionMode('dontAsk', true), 'auto')
    assert.equal(normalizeUiPermissionMode('auto', true), 'auto')
    assert.equal(normalizeUiPermissionMode('bypassPermissions', true), 'bypassPermissions')
    assert.equal(normalizeUiPermissionMode('bypassPermissions', false), 'auto')
    assert.equal(normalizeUiPermissionMode('unknown_legacy', true), 'auto')
  })
})
