import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { resolveAssistantStreamingState } from '../src/lib/streamingState.ts'

describe('resolveAssistantStreamingState', () => {
  it('covers idle, thinking, pending confirm, tool/subagent execution, post-tool synthesis, and prose output', () => {
    assert.deepEqual(
      resolveAssistantStreamingState({ tools: [], turnStartedAt: 1000 }),
      { key: 'connecting', label: '正在准备诊断环境…', since: 1000 },
    )

    assert.deepEqual(
      resolveAssistantStreamingState({
        tools: [],
        thinking: '先看下事件',
        isThinkingLive: true,
        turnStartedAt: 1000,
        thinkingSince: 1200,
      }),
      { key: 'thinking', label: '深度思考分析中…', since: 1200 },
    )

    assert.deepEqual(
      resolveAssistantStreamingState({
        tools: [],
        confirms: [{ tool_use_id: 'cf-1', name: 'delete_pod', status: 'pending', startedAt: 1500 }],
        turnStartedAt: 1000,
      }),
      { key: 'confirm-wait:cf-1', label: '等待操作授权确认…', since: 1500 },
    )

    assert.deepEqual(
      resolveAssistantStreamingState({
        tools: [],
        confirms: [{ tool_use_id: 'cf-q', name: 'AskUserQuestion', status: 'pending', startedAt: 1550 }],
        turnStartedAt: 1000,
      }),
      { key: 'confirm-wait:cf-q', label: '等待补充信息与选择…', since: 1550 },
    )

    assert.deepEqual(
      resolveAssistantStreamingState({
        tools: [],
        confirms: [{ tool_use_id: 'cf-p', name: 'ExitPlanMode', status: 'pending', startedAt: 1600 }],
        turnStartedAt: 1000,
      }),
      { key: 'confirm-wait:cf-p', label: '等待确认执行方案…', since: 1600 },
    )

    assert.deepEqual(
      resolveAssistantStreamingState({
        tools: [{ id: 't-1', name: 'list_pods', status: 'running', startedAt: 1800 }],
        turnStartedAt: 1000,
      }),
      { key: 'tool:t-1', label: '正在采集集群诊断证据…', since: 1800 },
    )

    assert.deepEqual(
      resolveAssistantStreamingState({
        tools: [{ id: 't-sub', name: 'grep', status: 'running', parentId: 'agent-1', startedAt: 1900 }],
        turnStartedAt: 1000,
      }),
      { key: 'sub:t-sub', label: '子代理协同排查中…', since: 1900 },
    )

    assert.deepEqual(
      resolveAssistantStreamingState({
        tools: [{ id: 't-1', name: 'list_pods', status: 'done', startedAt: 1800 }],
        turnStartedAt: 1000,
      }),
      { key: 'post-tools:1', label: '正在汇总证据并推理…', since: 1000 },
    )

    assert.deepEqual(
      resolveAssistantStreamingState({
        tools: [{ id: 't-1', name: 'list_pods', status: 'done' }],
        bodyText: '结论如下：',
        writingSince: 2400,
        turnStartedAt: 1000,
      }),
      { key: 'writing', label: '正在整理分析…', since: 2400 },
    )

    assert.deepEqual(
      resolveAssistantStreamingState({
        tools: [],
        bodyText: '你好！',
        writingSince: 1400,
        turnStartedAt: 1000,
      }),
      { key: 'writing', label: '正在生成回复…', since: 1400 },
    )
  })
})

it('前台派工期间标明等待子代理，主代理仍有其他查询时不误报', () => {
  const agent = { id: 'a', status: 'running' as const, name: 'Agent', startedAt: 1200 }
  const child = { ...agent, id: 'c', name: 'logs', parentId: 'a' }
  assert.deepEqual(resolveAssistantStreamingState({ tools: [agent, child] }), {
    key: 'delegated:a', label: '主代理正在等待子代理结果…', since: 1200,
  })
  const query = { ...agent, id: 'b', name: 'list_pods' }
  assert.notEqual(resolveAssistantStreamingState({ tools: [query, agent] }).key, 'delegated:a')
})
