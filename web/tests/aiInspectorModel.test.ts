import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  applyToolCallResultToMessage,
  applyTurnStartToMessages,
  collectEditedPaths,
  collectSessionConnectors,
  computeInspectorVisibility,
  isDeniedToolPreview,
  normalizeWorkspacePath,
  restoreSessionTodos,
  settleConfirmInMessage,
  sortAndAnnotateOutputFiles,
} from '../src/lib/aiInspectorModel.ts'
import type { PendingConfirmEntry, SettledToolEntry } from '../src/lib/aiInspectorModel.ts'

describe('aiInspectorModel', () => {
  it('merges user-scoped Write paths with relative previews without collapsing distinct reports', () => {
    const root = '/app/data/workspaces/users/admin/sess-123'
    const report = 'TST-1-巡检报告-20261217.md'
    const paths = [report, `${root}/${report}`, `${root}/archive/${report}`]
    assert.deepEqual(
      collectEditedPaths(paths.map((file_path) => ({ name: 'Write', input: { file_path } }))),
      [report, `archive/${report}`],
    )
    assert.equal(normalizeWorkspacePath(`${root}/../other/report.md`), '')
    assert.equal(normalizeWorkspacePath(root), '')
    assert.equal(normalizeWorkspacePath('/workspaces/users/../other/report.md'), '')
  })

  it('keeps relative directories named workspaces intact across repeated normalization', () => {
    for (const rel of ['workspaces/a/file.md', 'out/workspaces/users/u/w/file.md']) {
      assert.equal(normalizeWorkspacePath(`/workspaces/users/u/w/${rel}`), rel)
      assert.equal(normalizeWorkspacePath(rel), rel)
    }
  })

  it('normalizes workspace paths and rejects external absolute paths', () => {
    assert.equal(normalizeWorkspacePath('./reports/oom.md'), 'reports/oom.md')
    assert.equal(normalizeWorkspacePath('/app/workspaces/sess-123/out/summary.md'), 'out/summary.md')
    assert.equal(normalizeWorkspacePath('/etc/my.cnf'), '')
    assert.equal(normalizeWorkspacePath('../../claude/plans/x.md'), '')
    assert.equal(normalizeWorkspacePath('a/../../b.md'), '')
    assert.equal(normalizeWorkspacePath('sub/../report.md'), 'report.md')
    assert.equal(normalizeWorkspacePath('C:\\Windows\\System32\\drivers\\etc\\hosts'), '')
    assert.deepEqual(
      collectEditedPaths([
        { name: 'Write', input: { file_path: '/workspaces/s1/plan.md' } },
        { name: 'Edit', input: { file_path: './plan.md' } },
        { name: 'Read', input: { file_path: '/workspaces/s1/ignored.md' } },
        { name: 'Write', input: { file_path: '/etc/hosts' } },
      ]),
      ['plan.md'],
    )
  })

  it('aggregates and deduplicates session connectors in first-seen order while skipping file/todo tools', () => {
    const items = collectSessionConnectors(
      [
        'TodoWrite',
        'Read',
        'Write',
        'WebSearch',
        'WebFetch',
        'mcp__kubernetes__pods_list',
        'mcp__kubea__query_logs',
        'mcp__kubea__get_pod_metrics',
        'mcp__vm__query_range',
        'mcp__kubea__list_active_alerts',
        'mcp__kubea__get_pod_detail',
        'mcp__kubea__probe_host',
        'Bash',
        'mcp__grafana__list_dashboards',
      ],
      ['oom-diagnose'],
    )

    assert.deepEqual(
      items.map((x) => ({ id: x.id, label: x.label, count: x.count })),
      [
        { id: 'skills', label: '诊断技能手册', count: 1 },
        { id: 'web_search', label: '联网搜索', count: 2 },
        { id: 'kubernetes', label: 'Kubernetes 集群', count: 1 },
        { id: 'logs', label: '日志检索', count: 1 },
        { id: 'metrics', label: '指标与 SLO 监控', count: 2 },
        { id: 'alerts', label: '告警中心', count: 1 },
        { id: 'kubea_diag', label: 'KubeZhiwei 运维诊断', count: 1 },
        { id: 'host_probe', label: '远程主机探针', count: 1 },
        { id: 'bash', label: '工作区终端', count: 1 },
        { id: 'mcp:grafana', label: 'grafana', count: 1 },
      ],
    )
  })

  it('hides empty inspector by default on desktop, supports manual toggle, and switches to split pane on file preview', () => {
    // 1. 空会话默认不挂右侧空框
    assert.deepEqual(
      computeInspectorVisibility({
        isCompactViewport: false,
        hasArtifactPreview: false,
        hasInspectorData: false,
        rightPaneOpen: true,
        manualEmptyOpen: false,
      }),
      { desktopRailOpen: false, splitPaneRightOpen: false, toggleActive: false },
    )

    // 2. 空会话手动点击开关时展开检视列
    assert.deepEqual(
      computeInspectorVisibility({
        isCompactViewport: false,
        hasArtifactPreview: false,
        hasInspectorData: false,
        rightPaneOpen: true,
        manualEmptyOpen: true,
      }),
      { desktopRailOpen: true, splitPaneRightOpen: false, toggleActive: true },
    )

    // 3. 有进度/上下文数据时桌面端默认自动展示右侧分卡列
    assert.deepEqual(
      computeInspectorVisibility({
        isCompactViewport: false,
        hasArtifactPreview: false,
        hasInspectorData: true,
        rightPaneOpen: true,
        manualEmptyOpen: false,
      }),
      { desktopRailOpen: true, splitPaneRightOpen: false, toggleActive: true },
    )

    // 4. 选中单个产物文件预览时切入弹性分栏，收起概览列
    assert.deepEqual(
      computeInspectorVisibility({
        isCompactViewport: false,
        hasArtifactPreview: true,
        hasInspectorData: true,
        rightPaneOpen: true,
        manualEmptyOpen: false,
      }),
      { desktopRailOpen: false, splitPaneRightOpen: true, toggleActive: true },
    )

    // 5. 窄屏视口统一走抽屉
    assert.deepEqual(
      computeInspectorVisibility({
        isCompactViewport: true,
        hasArtifactPreview: false,
        hasInspectorData: true,
        rightPaneOpen: true,
        manualEmptyOpen: false,
      }),
      { desktopRailOpen: false, splitPaneRightOpen: true, toggleActive: true },
    )
  })

  it('overwrites previous turn todos on new user turn and finalizes completed turns when model omits TaskUpdate', () => {
    const history = [
      { role: 'user' as const, text: '先帮我清理 155 磁盘空间' },
      {
        role: 'assistant' as const,
        text: '',
        tools: [
          { id: 'tc-1', name: 'TaskCreate', input: { subject: '探测 155 节点磁盘占用概况' } },
          { id: 'tc-2', name: 'TaskCreate', input: { subject: '执行安全清理操作' } },
          { id: 'he-1', name: 'host_exec', input: { host: '10.0.0.11', command: 'df -h' } },
        ],
      },
      {
        role: 'user' as const,
        text: '',
        results: [
          { tool_use_id: 'tc-1', preview: 'Task #1 created successfully' },
          { tool_use_id: 'tc-2', preview: 'Task #2 created successfully' },
          { tool_use_id: 'he-1', preview: '/dev/sda3 55%' },
        ],
      },
      { role: 'assistant' as const, text: '第一轮清理完成。' },
      // 第二轮用户提问：应当覆盖第一轮的 2 项任务，仅展示本轮新建的 4 项任务
      {
        role: 'user' as const,
        text: '把容器日志轮转配置起来，限制每个容器最多100M，保留3个文件',
      },
      {
        role: 'assistant' as const,
        text: '',
        tools: [
          { id: 'tc-3', name: 'TaskCreate', input: { subject: '检查当前 Docker daemon.json 配置' } },
          { id: 'tc-4', name: 'TaskCreate', input: { subject: '配置容器日志轮转策略（100m × 3）' } },
          { id: 'tc-5', name: 'TaskCreate', input: { subject: '重载并重启 Docker 服务' } },
          { id: 'tc-6', name: 'TaskCreate', input: { subject: '验证日志轮转策略已生效' } },
          { id: 'he-2', name: 'host_exec', input: { host: '10.0.0.11', command: 'cat /etc/docker/daemon.json' } },
        ],
      },
      {
        role: 'user' as const,
        text: '',
        results: [
          { tool_use_id: 'tc-3', preview: 'Task #3 created successfully' },
          { tool_use_id: 'tc-4', preview: 'Task #4 created successfully' },
          { tool_use_id: 'tc-5', preview: 'Task #5 created successfully' },
          { tool_use_id: 'tc-6', preview: 'Task #6 created successfully' },
          { tool_use_id: 'he-2', preview: '{}' },
        ],
      },
      {
        role: 'assistant' as const,
        text: '日志轮转配置已完成并验证生效。',
        tools: [
          { id: 'he-3', name: 'host_exec', input: { host: '10.0.0.11', command: 'systemctl reload docker' } },
        ],
      },
    ]

    // 已完成的历史回合：仅返回第二轮 4 项任务，且全部自动收口为 completed
    assert.deepEqual(restoreSessionTodos(history), [
      { content: '检查当前 Docker daemon.json 配置', status: 'completed' },
      { content: '配置容器日志轮转策略（100m × 3）', status: 'completed' },
      { content: '重载并重启 Docker 服务', status: 'completed' },
      { content: '验证日志轮转策略已生效', status: 'completed' },
    ])

    // 流式进行中（isStreaming: true）：经过两轮真实工具执行后，第 1 项自动完成、第 2 项处于 in_progress，其余保持 pending
    assert.deepEqual(restoreSessionTodos(history, { isStreaming: true }), [
      { content: '检查当前 Docker daemon.json 配置', status: 'completed' },
      { content: '配置容器日志轮转策略（100m × 3）', status: 'in_progress' },
      { content: '重载并重启 Docker 服务', status: 'pending' },
      { content: '验证日志轮转策略已生效', status: 'pending' },
    ])

    // 若后续第三轮只是简单问答且未创建新任务，则清空进度列表返回 []
    assert.deepEqual(
      restoreSessionTodos([
        ...history,
        { role: 'user', text: '好的谢谢' },
        { role: 'assistant', text: '不客气，有问题随时找我。' },
      ]),
      [],
    )
  })

  it('supports 3-way TaskUpdate ID matching (CLI #N, turn-local 1..K, sessionSeq) and preserves pending on immediate abort', () => {
    const multiTurnWithUpdates = [
      { role: 'user' as const, text: '第一轮任务' },
      {
        role: 'assistant' as const,
        tools: [
          { id: 't1', name: 'TaskCreate', input: { subject: '旧任务 1' } },
          { id: 't2', name: 'TaskCreate', input: { subject: '旧任务 2' } },
        ],
      },
      { role: 'user' as const, text: '第二轮任务' },
      {
        role: 'assistant' as const,
        tools: [
          { id: 't3', name: 'TaskCreate', input: { subject: '步骤 A' } },
          { id: 't4', name: 'TaskCreate', input: { subject: '步骤 B' } },
          { id: 't5', name: 'TaskCreate', input: { subject: '多余步骤 C' } },
          // 用轮内序号 "1" 更新步骤 A
          { id: 'u1', name: 'TaskUpdate', input: { taskId: '1', status: 'completed' } },
          // 用带 # 的跨轮累计序号 "#4" 更新步骤 B 的标题与状态
          {
            id: 'u2',
            name: 'TaskUpdate',
            input: { taskId: '#4', status: 'in_progress', subject: '步骤 B（已校准）', activeForm: '正在校准 B' },
          },
          // 用轮内序号 "3" 删除多余步骤 C
          { id: 'u3', name: 'TaskUpdate', input: { taskId: '3', status: 'deleted' } },
        ],
      },
    ]

    assert.deepEqual(restoreSessionTodos(multiTurnWithUpdates, { isStreaming: true }), [
      { content: '步骤 A', status: 'completed' },
      { content: '步骤 B（已校准）', status: 'in_progress', activeForm: '正在校准 B' },
    ])

    // 刚创建完任务即被中断（无任何真实工具调用、无显式推进、无结论正文）：不应误标为 completed
    const abortedAfterCreate = [
      { role: 'user' as const, text: '帮我巡检集群' },
      {
        role: 'assistant' as const,
        text: '',
        tools: [{ id: 'a1', name: 'TaskCreate', input: { subject: '检查节点状态' } }],
      },
    ]
    assert.deepEqual(restoreSessionTodos(abortedAfterCreate), [
      { content: '检查节点状态', status: 'pending' },
    ])
  })

  it('preserves todos across tool_result carriers with system reminder text, keeps last task in_progress across >K tool rounds, and avoids false completion when confirmation is denied', () => {
    // 1. tool_result 载体消息即使附带 <system-reminder> 文本也不应误判为新用户提问而清空本轮进度；
    //    且当真实工具轮数 (>2) 多于任务数 (2) 时，流式期间最后一项应保持 in_progress 直至回合收尾
    const moreToolsThanTasks = [
      { role: 'user' as const, text: '检查并清理日志' },
      {
        role: 'assistant' as const,
        tools: [
          { id: 'c1', name: 'TaskCreate', input: { subject: '统计日志目录大小' } },
          { id: 'c2', name: 'TaskCreate', input: { subject: '归档并截断超大日志' } },
          { id: 'h1', name: 'host_exec', input: { command: 'du -sh /var/log' } },
        ],
      },
      {
        role: 'user' as const,
        text: '<system-reminder>注意遵循最小变更原则</system-reminder>',
        results: [
          { tool_use_id: 'c1', preview: 'Task #1 created' },
          { tool_use_id: 'c2', preview: 'Task #2 created' },
          { tool_use_id: 'h1', preview: '12G /var/log' },
        ],
      },
      {
        role: 'assistant' as const,
        tools: [{ id: 'h2', name: 'host_exec', input: { command: 'ls -lh /var/log' } }],
      },
      {
        role: 'user' as const,
        text: '',
        results: [{ tool_use_id: 'h2', preview: 'syslog 8G' }],
      },
      {
        role: 'assistant' as const,
        tools: [{ id: 'h3', name: 'host_exec', input: { command: 'truncate -s 0 /var/log/syslog' } }],
      },
    ]
    assert.deepEqual(restoreSessionTodos(moreToolsThanTasks, { isStreaming: true }), [
      { content: '统计日志目录大小', status: 'completed' },
      { content: '归档并截断超大日志', status: 'in_progress' },
    ])

    // 2. 当第 2 步审批被用户拒绝且回合结束时：第 1 步保持 completed，第 2 步（synthetic in_progress）退回 pending，第 3 步保持 pending
    const deniedMidTurn = [
      { role: 'user' as const, text: '配置日志轮转并重启 Docker' },
      {
        role: 'assistant' as const,
        tools: [
          { id: 'tc1', name: 'TaskCreate', input: { subject: '读取现有 daemon.json' } },
          { id: 'tc2', name: 'TaskCreate', input: { subject: '写入日志轮转配置' } },
          { id: 'tc3', name: 'TaskCreate', input: { subject: '重启 Docker 服务' } },
          { id: 'r1', name: 'host_exec', input: { command: 'cat /etc/docker/daemon.json' } },
        ],
      },
      {
        role: 'user' as const,
        text: '',
        results: [
          { tool_use_id: 'tc1', preview: 'Task #1 created' },
          { tool_use_id: 'tc2', preview: 'Task #2 created' },
          { tool_use_id: 'tc3', preview: 'Task #3 created' },
          { tool_use_id: 'r1', preview: '{}' },
        ],
      },
      {
        role: 'assistant' as const,
        tools: [{ id: 'r2', name: 'host_exec', input: { command: 'tee /etc/docker/daemon.json' } }],
      },
      {
        role: 'user' as const,
        text: '',
        results: [
          {
            tool_use_id: 'r2',
            is_error: true,
            preview: '用户拒绝了该操作（原因：暂不修改生产配置），请勿重试同一命令，改为向用户说明或询问下一步。',
          },
        ],
      },
      {
        role: 'assistant' as const,
        text: '好的，已按您的决定取消写入配置与后续重启操作。',
      },
    ]
    assert.deepEqual(restoreSessionTodos(deniedMidTurn), [
      { content: '读取现有 daemon.json', status: 'completed' },
      { content: '写入日志轮转配置', status: 'pending' },
      { content: '重启 Docker 服务', status: 'pending' },
    ])
  })

  it('collapses resolved confirm cards into tools timeline and preserves denied status across subsequent tool_call_result', () => {
    const initialMsg: { tools: SettledToolEntry[]; confirms: PendingConfirmEntry[] } = {
      tools: [],
      confirms: [
        {
          tool_use_id: 'tu-allow',
          name: 'mcp__kubea__host_exec',
          input: { host: '10.0.0.11', command: 'cat /etc/docker/daemon.json' },
          status: 'pending',
          startedAt: 1000,
        },
        {
          tool_use_id: 'tu-deny',
          name: 'mcp__kubea__host_exec',
          input: { host: '10.0.0.11', command: 'systemctl restart docker' },
          status: 'pending',
          startedAt: 1000,
        },
      ],
    }

    // 1. 批准首张卡片：从 confirms 移除并入 tools（status: running）
    const afterAllow = settleConfirmInMessage(initialMsg, 'tu-allow', 'allow', 2000)
    assert.equal(afterAllow.confirms.length, 1)
    assert.equal(afterAllow.confirms[0].tool_use_id, 'tu-deny')
    assert.equal(afterAllow.tools.length, 1)
    assert.equal(afterAllow.tools[0].id, 'tu-allow')
    assert.equal(afterAllow.tools[0].status, 'running')

    // 2. 首张工具执行完成：tools 中状态转为 done
    const afterAllowResult = applyToolCallResultToMessage(afterAllow, {
      tool_use_id: 'tu-allow',
      is_error: false,
      preview: '{"log-driver":"json-file"}',
    })
    assert.equal(afterAllowResult.tools[0].status, 'done')
    assert.equal(afterAllowResult.tools[0].preview, '{"log-driver":"json-file"}')

    // 3. 拒绝第二张卡片：从 confirms 移除并入 tools（status: denied），且后续收到 SDK is_error:true 的拒绝回执时不被覆盖为 error
    const afterDeny = settleConfirmInMessage(
      afterAllowResult,
      'tu-deny',
      'deny',
      3000,
      '业务高峰期禁止重启',
    )
    assert.equal(afterDeny.confirms.length, 0)
    assert.equal(afterDeny.tools.length, 2)
    assert.equal(afterDeny.tools[1].status, 'denied')
    assert.equal(afterDeny.tools[1].deniedReason, '已人工拒绝：业务高峰期禁止重启')

    const afterDenyResult = applyToolCallResultToMessage(afterDeny, {
      tool_use_id: 'tu-deny',
      is_error: true,
      preview: '用户拒绝了该操作（原因：业务高峰期禁止重启），请勿重试同一命令，改为向用户说明或询问下一步。',
    })
    assert.equal(afterDenyResult.tools[1].status, 'denied')
    assert.equal(afterDenyResult.tools[1].deniedReason, '已人工拒绝：业务高峰期禁止重启')
    assert.match(afterDenyResult.tools[1].preview ?? '', /用户拒绝了该操作/)
  })

  it('deduplicates trailing turn on attachTo turn_start replay within the 10-minute retention window', () => {
    const loadedFromTranscript = [
      { role: 'user' as const, text: '第一轮问题' },
      { role: 'assistant' as const, text: '第一轮回答' },
      { role: 'user' as const, text: '把容器日志轮转配置起来' },
      { role: 'assistant' as const, text: '已配置完成' },
    ]

    const afterReplayStart = applyTurnStartToMessages(
      loadedFromTranscript,
      '把容器日志轮转配置起来',
      5000,
      (text) => ({ role: 'user' as const, text }),
      () => ({ role: 'assistant' as const, text: '' }),
    )

    assert.equal(afterReplayStart.length, 4)
    assert.deepEqual(afterReplayStart, [
      { role: 'user', text: '第一轮问题' },
      { role: 'assistant', text: '第一轮回答' },
      { role: 'user', text: '把容器日志轮转配置起来' },
      { role: 'assistant', text: '' },
    ])
  })

  it('merges AskUserQuestion answers into settled tool input, omits interactive tools from connectors, and detects skip denials', () => {
    const qInput = {
      questions: [{ question: '目标集群？', header: '集群', multiSelect: false, options: [] }],
    }
    const qMsg: { tools: SettledToolEntry[]; confirms: PendingConfirmEntry[] } = {
      tools: [],
      confirms: [
        {
          tool_use_id: 'tu-ask-1',
          name: 'AskUserQuestion',
          input: qInput,
          status: 'pending',
          startedAt: 1000,
        },
      ],
    }

    const settled = settleConfirmInMessage(qMsg, 'tu-ask-1', 'allow', 2000, undefined, {
      '目标集群？': 'TST-1',
    })
    assert.equal(settled.confirms.length, 0)
    assert.equal(settled.tools.length, 1)
    assert.deepEqual(settled.tools[0].input, {
      ...qInput,
      answers: { '目标集群？': 'TST-1' },
    })

    const connectors = collectSessionConnectors(['AskUserQuestion', 'EnterPlanMode', 'mcp__kubea__get_events'])
    assert.deepEqual(connectors, [{ id: 'kubea_diag', label: 'KubeZhiwei 运维诊断', iconKind: 'diag', count: 1 }])

    assert.equal(isDeniedToolPreview('用户跳过了该提问'), true)
    assert.equal(isDeniedToolPreview('当前处于免打扰模式（dontAsk），无法发起交互式提问或方案确认'), true)
  })

  it('sorts output artifacts newest-first with streaming pinned and annotates latest deliverables', () => {
    const sorted = sortAndAnnotateOutputFiles(
      [
        { path: 'report-old.md', mtime: '2026-11-27T14:26:00+08:00' },
        { path: 'render_report_pdf.py', mtime: '2026-11-27T14:27:00+08:00' },
        { path: 'inspection.html', mtime: '2026-11-27T14:28:10+08:00' },
        { path: 'legacy-card.a2ui.json', mtime: '2026-11-27T14:28:20+08:00' },
        { path: 'report-latest.pdf', mtime: '2026-11-27T14:28:30+08:00' },
        { path: 'draft-live.md', mtime: '2026-11-27T14:25:00+08:00', streaming: true },
      ],
      new Set(['report-latest.pdf']),
    )

    assert.deepEqual(
      sorted.map((x) => ({ path: x.path, isLatest: x.isLatest })),
      [
        { path: 'draft-live.md', isLatest: true },
        { path: 'report-latest.pdf', isLatest: true },
        { path: 'legacy-card.a2ui.json', isLatest: false },
        { path: 'inspection.html', isLatest: true },
        { path: 'render_report_pdf.py', isLatest: false },
        { path: 'report-old.md', isLatest: false },
      ],
    )
  })
})


