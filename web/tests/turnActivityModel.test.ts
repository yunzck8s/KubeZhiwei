import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  appendTextToBlocks,
  appendThinkingToBlocks,
  appendToolIdToBlocks,
  buildHistoryChatMessages,
} from '../src/lib/sessionListModel.ts'
import type { AssistantBlock } from '../src/lib/sessionListModel.ts'
import {
  projectTurnSegments,
  summarizeActivityTools,
} from '../src/lib/turnActivityModel.ts'
import type {
  ActivityConfirmInput,
  ActivityToolInput,
} from '../src/lib/turnActivityModel.ts'

describe('turnActivityModel.projectTurnSegments', () => {
  it('returns empty array for empty or whitespace-only blocks', () => {
    assert.deepEqual(projectTurnSegments([]), [])
    assert.deepEqual(
      projectTurnSegments([
        { id: 't0', kind: 'thinking', text: '   \n  ', live: false },
        { id: 'x0', kind: 'text', text: '  ' },
      ]),
      [],
    )
  })

  it('emits thinking_only when pending non-text blocks have no tool_group', () => {
    const blocks: AssistantBlock[] = [
      { id: 'think-0', kind: 'thinking', text: '分析用户意图', durationMs: 800, live: false },
      { id: 'think-empty', kind: 'thinking', text: '   ', live: false },
      { id: 'text-1', kind: 'text', text: '这是结论。' },
      { id: 'think-2', kind: 'thinking', text: '补充思考', thinkingSince: 1000, live: true },
    ]
    const segs = projectTurnSegments(blocks)
    assert.equal(segs.length, 3)
    assert.equal(segs[0].kind, 'thinking_only')
    if (segs[0].kind === 'thinking_only') {
      assert.equal(segs[0].blocks.length, 1)
      assert.equal(segs[0].blocks[0].id, 'think-0')
    }
    assert.equal(segs[1].kind, 'prose')
    if (segs[1].kind === 'prose') {
      assert.equal(segs[1].text, '这是结论。')
    }
    assert.equal(segs[2].kind, 'thinking_only')
    if (segs[2].kind === 'thinking_only') {
      assert.equal(segs[2].blocks[0].live, true)
    }
  })

  it('merges pending tool_groups and intermediate thinking blocks into one activity_group per prose gap', () => {
    const blocks: AssistantBlock[] = [
      { id: 'think-0', kind: 'thinking', text: '先检查 Pod 状态', durationMs: 1200, live: false },
      { id: 'tools-1', kind: 'tool_group', toolIds: ['t1', 't2'] },
      { id: 'txt-blank', kind: 'text', text: '   ' },
      { id: 'tools-2', kind: 'tool_group', toolIds: ['t2', 't3'] },
      { id: 'think-3', kind: 'thinking', text: '再看日志', durationMs: 600, live: false },
      { id: 'tools-4', kind: 'tool_group', toolIds: ['t4'] },
      { id: 'text-5', kind: 'text', text: '阶段一排查完成。' },
      { id: 'tools-6', kind: 'tool_group', toolIds: ['t5'] },
      { id: 'think-7', kind: 'thinking', text: '正在整理最终方案', thinkingSince: 5000, durationMs: 200, live: true },
      { id: 'text-8', kind: 'text', text: '最终建议如下。' },
    ]

    const segs = projectTurnSegments(blocks)
    assert.equal(segs.length, 4)

    const act1 = segs[0]
    assert.equal(act1.kind, 'activity_group')
    if (act1.kind === 'activity_group') {
      assert.deepEqual(act1.toolIds, ['t1', 't2', 't3', 't4'])
      assert.equal(act1.hasLiveThinking, false)
      assert.equal(act1.liveThinkingSince, undefined)
      assert.equal(act1.thinkingDurationMs, 1800)
      assert.deepEqual(
        act1.steps.map((s) => ({ kind: s.kind, toolIds: s.toolIds, text: s.text })),
        [
          { kind: 'thinking', toolIds: undefined, text: '先检查 Pod 状态' },
          // 相邻 tool_group 合并，同时保留中间 thinking 在时间线中的位置
          { kind: 'tool_group', toolIds: ['t1', 't2', 't3'], text: undefined },
          { kind: 'thinking', toolIds: undefined, text: '再看日志' },
          { kind: 'tool_group', toolIds: ['t4'], text: undefined },
        ],
      )
    }

    assert.equal(segs[1].kind, 'prose')
    const act2 = segs[2]
    assert.equal(act2.kind, 'activity_group')
    if (act2.kind === 'activity_group') {
      assert.deepEqual(act2.toolIds, ['t5'])
      assert.equal(act2.hasLiveThinking, true)
      assert.equal(act2.liveThinkingSince, 5000)
      assert.equal(act2.thinkingDurationMs, 200)
    }
    assert.equal(segs[3].kind, 'prose')
  })

  it('保留 Pi 历史中止原因，包括只有状态的最后一步，兼容旧版已完成消息', () => {
    const reply = { role: 'assistant' as const, turn_id: 'A', text: '正在分析', tools: [] }
    const partial = buildHistoryChatMessages([{ ...reply, stop_reason: 'aborted' }], () => false)
    assert.equal(partial[0].interruption, 'stopped')
    const failed = buildHistoryChatMessages([reply, { ...reply, text: '', stop_reason: 'error' }], () => false)
    assert.equal(failed.length, 1)
    assert.equal(failed[0].interruption, 'error')
    assert.equal(buildHistoryChatMessages([reply], () => false)[0].interruption, undefined)
  })

  it('produces identical segment structure for live streaming blocks and history buildHistoryChatMessages blocks', () => {
    // 1. Live streaming sequence
    let liveBlocks: AssistantBlock[] = []
    liveBlocks = appendThinkingToBlocks(liveBlocks, 'step 1 think', 1000)
    liveBlocks = appendToolIdToBlocks(liveBlocks, 'tool-a', 1500)
    liveBlocks = appendThinkingToBlocks(liveBlocks, 'step 2 think', 2000)
    liveBlocks = appendToolIdToBlocks(liveBlocks, 'tool-b', 2500)
    liveBlocks = appendTextToBlocks(liveBlocks, 'First answer.', 3000)
    liveBlocks = appendToolIdToBlocks(liveBlocks, 'tool-c', 3500)
    liveBlocks = appendTextToBlocks(liveBlocks, 'Second answer.', 4000)

    // 2. Equivalent history messages (each step emits thinking -> text -> tools)
    const historyTurns = buildHistoryChatMessages(
      [
        {
          role: 'assistant',
          text: '',
          thinking: 'step 1 think',
          tools: [{ id: 'tool-a', name: 'Read', input: { file_path: 'a.ts' } }],
        },
        {
          role: 'assistant',
          text: '',
          thinking: 'step 2 think',
          tools: [{ id: 'tool-b', name: 'Grep', input: { pattern: 'foo' } }],
        },
        {
          role: 'assistant',
          text: 'First answer.',
          tools: [{ id: 'tool-c', name: 'Bash', input: { command: 'ls' } }],
        },
        {
          role: 'assistant',
          text: 'Second answer.',
          tools: [],
        },
      ],
      () => false,
    )

    assert.equal(historyTurns.length, 1)
    const liveSegs = projectTurnSegments(liveBlocks)
    const histSegs = projectTurnSegments(historyTurns[0].blocks ?? [])

    const normalizeShape = (segs: ReturnType<typeof projectTurnSegments>) =>
      segs.map((s) =>
        s.kind === 'prose'
          ? { kind: s.kind, text: s.text }
          : s.kind === 'thinking_only'
            ? { kind: s.kind, texts: s.blocks.map((b) => b.text) }
            : {
                kind: s.kind,
                toolIds: s.toolIds,
                steps: s.steps.map((st) => ({ kind: st.kind, toolIds: st.toolIds, text: st.text })),
              },
      )

    assert.deepEqual(normalizeShape(liveSegs), normalizeShape(histSegs))
  })
})

describe('turnActivityModel.summarizeActivityTools', () => {
  it('counts top-level tools + confirms only and handles pre-filtered lists safely', () => {
    const tools: ActivityToolInput[] = [
      { id: 'ag-1', name: 'Agent', status: 'done' },
      { id: 'child-1', name: 'Read', input: { file_path: 'a.md' }, status: 'running', parentId: 'ag-1' },
      { id: 'child-2', name: 'Grep', status: 'error', parentId: 'ag-1' },
      { id: 'top-1', name: 'Read', input: { file_path: 'b.md' }, status: 'done' },
      // 已裁剪掉父工具时保留（不误丢孤立切片）
      { id: 'orphan-top', name: 'Bash', status: 'error', parentId: 'external-parent' },
    ]
    const confirms: ActivityConfirmInput[] = [
      { tool_use_id: 'cf-1', name: 'mcp__kubea__k8s_rollout_restart', status: 'pending' },
      { tool_use_id: 'cf-2', name: 'mcp__kubea__remediate_delete_pod', status: 'running' },
      { tool_use_id: 'cf-3', name: 'mcp__kubea__k8s_scale_workload', status: 'timeout' },
    ]

    const res = summarizeActivityTools(tools, confirms, true)
    assert.equal(res.totalCalls, 6)
    assert.equal(res.runningCount, 1)
    assert.equal(res.errorCount, 1)
    assert.equal(res.deniedCount, 1)
    assert.equal(res.pendingConfirmCount, 1)
    assert.equal(res.headlinePrefix, '已调用')
    assert.deepEqual(
      res.categories.map((c) => ({ key: c.key, count: c.count, label: c.label })),
      [
        { key: 'cluster_write', count: 3, label: '执行 3 项集群操作' },
        { key: 'command', count: 1, label: '执行 1 条命令' },
        { key: 'file_read', count: 1, label: '读取 1 个文件' },
      ],
    )
    assert.equal(res.hasOverflowCategories, true)
    assert.equal(res.detailText, '执行 3 项集群操作、执行 1 条命令、读取 1 个文件等')
  })

  it('classifies all buckets, MCP prefixes, logs vs events labels, and deduplicates file paths', () => {
    const tools: ActivityToolInput[] = [
      // file_write (deduped)
      { id: 'w1', name: 'Write', input: { file_path: '/app/workspaces/s1/out/report.md' }, status: 'done' },
      { id: 'w2', name: 'Edit', input: { file_path: './out/report.md' }, status: 'done' },
      { id: 'w3', name: 'NotebookEdit', input: { notebook_path: 'nb.ipynb' }, status: 'done' },
      // cluster_write
      { id: 'cw1', name: 'mcp__kubea__send_wecom_notification', status: 'done' },
      { id: 'cw2', name: 'mcp__kubernetes__deployments_scale', status: 'done' },
      { id: 'cw3', name: 'mcp__k8s__rollout_restart', status: 'done' },
      // command
      { id: 'cmd1', name: 'Bash', status: 'done' },
      { id: 'cmd2', name: 'mcp__kubea__host_exec', status: 'done' },
      { id: 'cmd3', name: 'mcp__kubernetes__pods_exec', status: 'done' },
      // metrics
      { id: 'm1', name: 'mcp__kubea__query_metrics', status: 'done' },
      { id: 'm2', name: 'mcp__vm__query_range', status: 'done' },
      { id: 'm3', name: 'mcp__kubea__get_inspection_snapshot', status: 'done' },
      // other (omitted from named categories, counted in totalCalls)
      { id: 'o1', name: 'TodoWrite', status: 'done' },
      { id: 'o2', name: 'mcp__grafana__list_dashboards', status: 'done' },
    ]

    const res = summarizeActivityTools(tools, [], false)
    assert.equal(res.totalCalls, 14)
    assert.equal(res.headlinePrefix, '调用了')
    assert.deepEqual(res.modifiedFiles, ['out/report.md', 'nb.ipynb'])
    assert.deepEqual(
      res.categories.map((c) => c.key),
      ['cluster_write', 'file_write', 'command'],
    )
    assert.equal(res.hasOverflowCategories, true)
    assert.equal(res.detailText, '执行 3 项集群操作、修改 2 个文件、执行 3 条命令等')
  })

  it('falls back to call count for file_write when paths are absent or outside workspace', () => {
    const tools: ActivityToolInput[] = [
      { id: 'w1', name: 'Write', input: { file_path: '/etc/hosts' }, status: 'done' },
      { id: 'w2', name: 'MultiEdit', input: {}, status: 'done' },
    ]
    const res = summarizeActivityTools(tools, [], false)
    assert.deepEqual(res.modifiedFiles, [])
    assert.equal(res.categories[0].key, 'file_write')
    assert.equal(res.categories[0].count, 2)
    assert.equal(res.detailText, '修改 2 个文件')
  })

  it('distinguishes pure logs, pure events/alerts, and mixed logs_events labels', () => {
    const logsOnly = summarizeActivityTools(
      [
        { id: '1', name: 'mcp__kubea__query_logs', status: 'done' },
        { id: '2', name: 'mcp__kubernetes__pods_log', status: 'done' },
        { id: '3', name: 'mcp__kubea__get_pod_logs_k8s', status: 'done' },
      ],
      [],
      false,
    )
    assert.equal(logsOnly.detailText, '查看 3 次日志')

    const eventsOnly = summarizeActivityTools(
      [
        { id: '1', name: 'mcp__kubea__get_events', status: 'done' },
        { id: '2', name: 'mcp__kubea__list_active_alerts', status: 'done' },
        { id: '3', name: 'mcp__kubea__list_oom_dumps', status: 'done' },
        { id: '4', name: 'mcp__k8s__events_list', status: 'done' },
      ],
      [],
      false,
    )
    assert.equal(eventsOnly.detailText, '排查 4 处事件/告警')

    const mixed = summarizeActivityTools(
      [
        { id: '1', name: 'mcp__kubea__query_logs', status: 'done' },
        { id: '2', name: 'mcp__kubea__get_alert_context', status: 'done' },
      ],
      [],
      true,
    )
    assert.equal(mixed.detailText, '排查 2 处日志/事件')
  })

  it('sorts unpinned buckets by count desc then priority asc and pins cluster_write/file_write first', () => {
    const tools: ActivityToolInput[] = [
      // skill (prio 11): 1
      { id: 's1', name: 'Skill', status: 'done' },
      // web (prio 10): 3
      { id: 'w1', name: 'WebSearch', status: 'done' },
      { id: 'w2', name: 'WebFetch', status: 'done' },
      { id: 'w3', name: 'WebFetch', status: 'done' },
      // resource_inspect (prio 6): 3
      { id: 'r1', name: 'mcp__kubea__get_pod_detail', status: 'done' },
      { id: 'r2', name: 'mcp__kubernetes__pods_list', status: 'done' },
      { id: 'r3', name: 'ToolSearch', status: 'done' },
      // search (prio 8): 2
      { id: 'g1', name: 'Grep', status: 'done' },
      { id: 'g2', name: 'Glob', status: 'done' },
      // file_write (prio 2, pinned): 1
      { id: 'fw1', name: 'Edit', input: { file_path: 'src/app.ts' }, status: 'done' },
      // file_read (prio 7): 4 (deduped from 5)
      { id: 'fr1', name: 'Read', input: { file_path: 'a.ts' }, status: 'done' },
      { id: 'fr2', name: 'Read', input: { file_path: './a.ts' }, status: 'done' },
      { id: 'fr3', name: 'NotebookRead', input: { notebook_path: 'n.ipynb' }, status: 'done' },
      { id: 'fr4', name: 'mcp__kubea__host_file_read', input: { path: '/etc/my.cnf' }, status: 'done' },
      { id: 'fr5', name: 'Read', input: { file_path: 'b.ts' }, status: 'done' },
      // subagent (prio 9): 1
      { id: 'sub1', name: 'Task', status: 'done' },
    ]

    const res = summarizeActivityTools(tools, [], false)
    // file_write pinned first (1), then top unpinned: file_read(4), resource_inspect(3, prio 6 beats web prio 10)
    assert.deepEqual(
      res.categories.map((c) => ({ key: c.key, count: c.count })),
      [
        { key: 'file_write', count: 1 },
        { key: 'file_read', count: 4 },
        { key: 'resource_inspect', count: 3 },
      ],
    )
    assert.equal(res.hasOverflowCategories, true)
    assert.equal(res.detailText, '修改 1 个文件、读取 4 个文件、检查 3 项资源等')
  })

  it('omits other-only tools from categories without setting overflow', () => {
    const res = summarizeActivityTools(
      [
        { id: '1', name: 'AskUserQuestion', status: 'done' },
        { id: '2', name: 'CustomTool', status: 'done' },
      ],
      [],
      false,
    )
    assert.equal(res.totalCalls, 2)
    assert.deepEqual(res.categories, [])
    assert.equal(res.hasOverflowCategories, false)
    assert.equal(res.detailText, '')
  })
})
