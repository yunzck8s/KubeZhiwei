import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  HUD_LAYOUT,
  canDockInspector,
  classifyArtifactType,
  classifyTurnOutputs,
  collectTurnArtifactsForMessage,
  computeHistoricalTurnWriteSets,
  deriveInspectorSignals,
  diffChangedDeliverables,
  parseArtifactMtimeMs,
  pickAutoPopDeliverable,
  resolveFloatingHudMode,
  resolveLiveFocusSummary,
  shouldAutoDockInspector,
  snapshotWorkspaceBaseline,
} from '../src/features/zhiwei/zhiweiHudModel.ts'
import type { ClassifiedOutputFile } from '../src/features/zhiwei/zhiweiHudModel.ts'
import {
  NEW_SESSION_ID,
  applySessionLifecycleEventState,
  createInitialZhiweiState,
} from '../src/stores/useZhiweiStore.ts'
import type { ZhiweiChatMessage } from '../src/stores/useZhiweiStore.ts'

function makeMsg(overrides: Partial<ZhiweiChatMessage> = {}): ZhiweiChatMessage {
  return {
    role: 'assistant',
    text: '',
    tools: [],
    confirms: [],
    ...overrides,
  }
}

describe('zhiweiHudModel: parseArtifactMtimeMs & classifyArtifactType', () => {
  it('normalizes seconds, milliseconds, ISO strings, and invalid mtime values', () => {
    assert.equal(parseArtifactMtimeMs(1700000000), 1700000000000)
    assert.equal(parseArtifactMtimeMs(1700000000123), 1700000000123)
    assert.equal(parseArtifactMtimeMs('2026-12-16T08:00:00Z'), Date.parse('2026-12-16T08:00:00Z'))
    assert.equal(parseArtifactMtimeMs(0), 0)
    assert.equal(parseArtifactMtimeMs(-5), 0)
    assert.equal(parseArtifactMtimeMs(Number.NaN), 0)
    assert.equal(parseArtifactMtimeMs('not-a-date'), 0)
    assert.equal(parseArtifactMtimeMs(undefined), 0)
  })

  it('classifies deliverables, priorities, office docs, code, and other files accurately', () => {
    assert.deepEqual(classifyArtifactType('out/report.html'), {
      category: 'html',
      typeBadge: 'HTML',
      isDeliverable: true,
      canAutoPopPreview: true,
      autoPopPriority: 100,
    })
    assert.deepEqual(classifyArtifactType('card.a2ui.json'), {
      category: 'code',
      typeBadge: 'JSON',
      isDeliverable: false,
      canAutoPopPreview: false,
      autoPopPriority: 0,
    })
    assert.deepEqual(classifyArtifactType('panel.a2ui'), {
      category: 'other',
      typeBadge: 'A2UI',
      isDeliverable: false,
      canAutoPopPreview: false,
      autoPopPriority: 0,
    })
    assert.deepEqual(classifyArtifactType('audit.PDF'), {
      category: 'pdf',
      typeBadge: 'PDF',
      isDeliverable: true,
      canAutoPopPreview: true,
      autoPopPriority: 90,
    })
    assert.deepEqual(classifyArtifactType('summary.markdown'), {
      category: 'markdown',
      typeBadge: 'MD',
      isDeliverable: true,
      canAutoPopPreview: true,
      autoPopPriority: 80,
    })
    assert.deepEqual(classifyArtifactType('topo.mmd'), {
      category: 'mermaid',
      typeBadge: 'MMD',
      isDeliverable: true,
      canAutoPopPreview: true,
      autoPopPriority: 75,
    })
    assert.deepEqual(classifyArtifactType('chart.png'), {
      category: 'image',
      typeBadge: 'IMG',
      isDeliverable: true,
      canAutoPopPreview: true,
      autoPopPriority: 70,
    })
    assert.deepEqual(classifyArtifactType('report.docx'), {
      category: 'office',
      typeBadge: 'DOCX',
      isDeliverable: true,
      canAutoPopPreview: false,
      autoPopPriority: 0,
    })
    assert.deepEqual(classifyArtifactType('scripts/analyze.py'), {
      category: 'code',
      typeBadge: 'PY',
      isDeliverable: false,
      canAutoPopPreview: false,
      autoPopPriority: 0,
    })
    assert.deepEqual(classifyArtifactType('Makefile'), {
      category: 'other',
      typeBadge: 'FILE',
      isDeliverable: false,
      canAutoPopPreview: false,
      autoPopPriority: 0,
    })
  })
})

describe('zhiweiHudModel: snapshotWorkspaceBaseline & classifyTurnOutputs', () => {
  it('snapshots normalized workspace files while skipping dirs, uploads, and external paths', () => {
    const baseline = snapshotWorkspaceBaseline([
      { name: 'reports', dir: true, size: 0, mtime: 1000 },
      { name: './reports/old.md', size: 120, mtime: 1700000000 },
      { name: '/workspaces/sess-1/uploads/attach.png', size: 999, mtime: 1700000000 },
      { name: '/etc/hosts', size: 50, mtime: 1700000000 },
      { name: '../secret.txt', size: 10, mtime: 1700000000 },
    ])
    assert.deepEqual(baseline, {
      'reports/old.md': { size: 120, mtimeMs: 1700000000000 },
    })
  })

  it('classifies live turn changes, unread state, and sorts streaming -> turnChange -> deliverable -> mtimeMs', () => {
    const baseline = {
      'old.md': { size: 100, mtimeMs: 1700000001000 },
      'edited.md': { size: 100, mtimeMs: 1700000001000 },
    }
    const firstPass = classifyTurnOutputs({
      outputs: [
        { path: 'old.md', size: 100, mtime: 1700000001000, isLatest: false },
        { path: 'helper.py', size: 50, mtime: 1700000003000, isLatest: false },
        { path: 'edited.md', size: 140, mtime: 1700000002000, isLatest: true },
        { path: 'created.html', size: 200, mtime: 1700000001500, isLatest: true },
        { path: 'live.md', streaming: true, mtime: 1700000000500, isLatest: true },
      ],
      baseline,
      currentTurnWritePaths: new Set(['helper.py', 'created.html']),
      seenVersions: {},
    })

    assert.deepEqual(
      firstPass.map((x) => ({ path: x.path, turnChange: x.turnChange, unread: x.unread })),
      [
        { path: 'live.md', turnChange: 'created', unread: true },
        { path: 'edited.md', turnChange: 'updated', unread: true },
        { path: 'created.html', turnChange: 'created', unread: true },
        { path: 'helper.py', turnChange: 'created', unread: true },
        { path: 'old.md', turnChange: 'existing', unread: false },
      ],
    )

    // Marking created.html seen clears its unread flag until versionKey changes
    const createdItem = firstPass.find((x) => x.path === 'created.html')!
    const afterSeen = classifyTurnOutputs({
      outputs: [{ path: 'created.html', size: 200, mtime: 1700000001500, isLatest: true }],
      baseline,
      currentTurnWritePaths: new Set(['created.html']),
      seenVersions: { 'created.html': createdItem.versionKey },
    })
    assert.equal(afterSeen[0].unread, false)

    // Updating created.html size produces a new versionKey and unread=true again
    const afterUpdate = classifyTurnOutputs({
      outputs: [{ path: 'created.html', size: 260, mtime: 1700000001500, isLatest: true }],
      baseline,
      currentTurnWritePaths: new Set(['created.html']),
      seenVersions: { 'created.html': createdItem.versionKey },
    })
    assert.equal(afterUpdate[0].unread, true)
  })

  it('classifies historical loaded session (baseline=null) with unread always false', () => {
    const out = classifyTurnOutputs({
      outputs: [
        { path: 'turn1.md', size: 100, mtime: 1000 },
        { path: 'turn1_updated_in_turn2.md', size: 200, mtime: 2000 },
        { path: 'turn2_new.html', size: 300, mtime: 3000 },
      ],
      baseline: null,
      currentTurnWritePaths: new Set(),
      seenVersions: {},
      latestTurnPaths: new Set(['turn1_updated_in_turn2.md', 'turn2_new.html']),
      firstWriteInLatestTurnPaths: new Set(['turn2_new.html']),
    })

    const byPath = Object.fromEntries(out.map((x) => [x.path, x]))
    assert.equal(byPath['turn2_new.html'].turnChange, 'created')
    assert.equal(byPath['turn1_updated_in_turn2.md'].turnChange, 'updated')
    assert.equal(byPath['turn1.md'].turnChange, 'existing')
    assert.equal(out.every((x) => x.unread === false), true)
  })
})

describe('zhiweiHudModel: pickAutoPopDeliverable & resolveFloatingHudMode', () => {
  const sampleClassified: ClassifiedOutputFile[] = [
    {
      path: 'notes.md',
      mtimeMs: 5000,
      isLatest: true,
      turnChange: 'created',
      isDeliverable: true,
      canAutoPopPreview: true,
      autoPopPriority: 80,
      category: 'markdown',
      typeBadge: 'MD',
      versionKey: '5000:100:disk',
      unread: true,
    },
    {
      path: 'dashboard.html',
      mtimeMs: 4000,
      isLatest: true,
      turnChange: 'created',
      isDeliverable: true,
      canAutoPopPreview: true,
      autoPopPriority: 100,
      category: 'html',
      typeBadge: 'HTML',
      versionKey: '4000:200:disk',
      unread: true,
    },
    {
      path: 'report.docx',
      mtimeMs: 6000,
      isLatest: true,
      turnChange: 'created',
      isDeliverable: true,
      canAutoPopPreview: false,
      autoPopPriority: 0,
      category: 'office',
      typeBadge: 'DOCX',
      versionKey: '6000:300:disk',
      unread: true,
    },
  ]

  it('keeps a manual selection when its own version changes alongside a new file', () => {
    const decision = pickAutoPopDeliverable({
      outputs: sampleClassified,
      stageWidth: 1200,
      isCompactViewport: false,
      splitSessionActive: false,
      selectedArtifactPath: 'dashboard.html',
      selectedByUser: true,
      currentTurnSeq: 2,
      dismissedAutoPopTurnSeq: null,
      alreadyAutoPoppedKeys: new Set(),
    })
    assert.deepEqual(decision, { action: 'notify-tab', path: 'notes.md', versionKey: '5000:100:disk' })
  })

  it('does not reopen a closed manual preview on disk refresh or suppress other files', () => {
    const options = {
      stageWidth: 1200,
      isCompactViewport: false,
      splitSessionActive: false,
      selectedArtifactPath: null,
      selectedByUser: false,
      currentTurnSeq: 2,
      dismissedAutoPopTurnSeq: null,
      alreadyAutoPoppedKeys: new Set(['2:dashboard.html']),
    }
    const refreshed = { ...sampleClassified[1], versionKey: '6000:210:disk' }
    assert.equal(pickAutoPopDeliverable({ ...options, outputs: [refreshed] }).action, 'none')
    assert.deepEqual(pickAutoPopDeliverable({ ...options, outputs: [refreshed, sampleClassified[0]] }), {
      action: 'open', path: 'notes.md', versionKey: '5000:100:disk', reason: 'new-deliverable',
    })
    assert.equal(pickAutoPopDeliverable({ ...options, currentTurnSeq: 3, outputs: [refreshed] }).action, 'open')
  })

  it('picks highest priority deliverable, respects dedupe, dismissal, manual selection, and narrow viewport', () => {
    // Wide desktop auto-opens highest priority (HTML 100 > MD 80; office ignored)
    assert.deepEqual(
      pickAutoPopDeliverable({
        outputs: sampleClassified,
        stageWidth: 1200,
        isCompactViewport: false,
        splitSessionActive: false,
        selectedArtifactPath: null,
        selectedByUser: false,
        currentTurnSeq: 1,
        dismissedAutoPopTurnSeq: null,
        alreadyAutoPoppedKeys: new Set(),
      }),
      {
        action: 'open',
        path: 'dashboard.html',
        versionKey: '4000:200:disk',
        reason: 'new-deliverable',
      },
    )

    // Dedupe key skips dashboard.html and falls back to notes.md; streaming sets streaming-deliverable
    assert.deepEqual(
      pickAutoPopDeliverable({
        outputs: [{ ...sampleClassified[0], streaming: true }, sampleClassified[1]],
        stageWidth: 1200,
        isCompactViewport: false,
        splitSessionActive: false,
        selectedArtifactPath: null,
        selectedByUser: false,
        currentTurnSeq: 1,
        dismissedAutoPopTurnSeq: null,
        alreadyAutoPoppedKeys: new Set(['1:dashboard.html']),
      }),
      {
        action: 'open',
        path: 'notes.md',
        versionKey: '5000:100:disk',
        reason: 'streaming-deliverable',
      },
    )

    // User manually viewing another file -> notify-tab (no focus hijack!)
    assert.deepEqual(
      pickAutoPopDeliverable({
        outputs: sampleClassified,
        stageWidth: 1200,
        isCompactViewport: false,
        splitSessionActive: false,
        selectedArtifactPath: 'other.md',
        selectedByUser: true,
        currentTurnSeq: 1,
        dismissedAutoPopTurnSeq: null,
        alreadyAutoPoppedKeys: new Set(),
      }),
      {
        action: 'notify-tab',
        path: 'dashboard.html',
        versionKey: '4000:200:disk',
      },
    )

    // Narrow stage or split session -> pill-hint
    assert.deepEqual(
      pickAutoPopDeliverable({
        outputs: sampleClassified,
        stageWidth: 960,
        isCompactViewport: false,
        splitSessionActive: false,
        selectedArtifactPath: null,
        selectedByUser: false,
        currentTurnSeq: 1,
        dismissedAutoPopTurnSeq: null,
        alreadyAutoPoppedKeys: new Set(),
      }),
      {
        action: 'pill-hint',
        path: 'dashboard.html',
        versionKey: '4000:200:disk',
      },
    )

    // Dismissed in current turn -> none
    assert.deepEqual(
      pickAutoPopDeliverable({
        outputs: sampleClassified,
        stageWidth: 1200,
        isCompactViewport: false,
        splitSessionActive: false,
        selectedArtifactPath: null,
        selectedByUser: false,
        currentTurnSeq: 2,
        dismissedAutoPopTurnSeq: 2,
        alreadyAutoPoppedKeys: new Set(),
      }),
      { action: 'none' },
    )
  })

  it('resolves all 4 HUD display modes across desktop, narrow/split, empty, and artifact-stage', () => {
    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 1280,
        isCompactViewport: false,
        splitSessionActive: false,
        hasSelectedArtifact: true,
        hasInspectorData: false,
        userPref: 'hidden',
      }),
      { mode: 'artifact-stage', canDock: true, dockedCard: false, pillPopoverAllowed: false, toggleActive: true },
    )

    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 1280,
        isCompactViewport: false,
        splitSessionActive: false,
        hasSelectedArtifact: false,
        hasInspectorData: true,
        userPref: 'hidden',
      }),
      { mode: 'hidden', canDock: true, dockedCard: false, pillPopoverAllowed: false, toggleActive: false },
    )

    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 1280,
        isCompactViewport: false,
        splitSessionActive: false,
        hasSelectedArtifact: false,
        hasInspectorData: false,
        userPref: 'auto',
      }),
      { mode: 'hidden', canDock: true, dockedCard: false, pillPopoverAllowed: false, toggleActive: false },
    )

    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 1280,
        isCompactViewport: false,
        splitSessionActive: false,
        hasSelectedArtifact: false,
        hasInspectorData: true,
        userPref: 'auto',
      }),
      { mode: 'floating-pill', canDock: true, dockedCard: false, pillPopoverAllowed: true, toggleActive: false },
    )

    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 1280,
        isCompactViewport: false,
        splitSessionActive: false,
        hasSelectedArtifact: false,
        hasInspectorData: true,
        userPref: 'expanded',
      }),
      { mode: 'floating-card', canDock: true, dockedCard: true, pillPopoverAllowed: false, toggleActive: true },
    )

    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 980,
        isCompactViewport: false,
        splitSessionActive: false,
        hasSelectedArtifact: false,
        hasInspectorData: true,
        userPref: 'auto',
      }),
      { mode: 'floating-pill', canDock: false, dockedCard: false, pillPopoverAllowed: true, toggleActive: false },
    )

    // 非紧凑窄舞台（如 1008px）：expanded 偏好不强弹抽屉，仅在 drawerOpen=true 时进抽屉
    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 980,
        isCompactViewport: false,
        splitSessionActive: true,
        hasSelectedArtifact: false,
        hasInspectorData: true,
        userPref: 'expanded',
      }),
      { mode: 'floating-pill', canDock: false, dockedCard: false, pillPopoverAllowed: true, toggleActive: false },
    )

    // Split-session overlay threshold: < 1440 uses drawer overlay when drawerOpen=true; >= 1440 docks into SplitWorkbench
    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 1439,
        isCompactViewport: false,
        splitSessionActive: true,
        hasSelectedArtifact: false,
        hasInspectorData: true,
        drawerOpen: true,
        userPref: 'expanded',
      }),
      { mode: 'floating-card', canDock: false, dockedCard: false, pillPopoverAllowed: false, toggleActive: true },
    )

    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 1440,
        isCompactViewport: false,
        splitSessionActive: true,
        hasSelectedArtifact: false,
        hasInspectorData: true,
        userPref: 'expanded',
      }),
      { mode: 'floating-card', canDock: true, dockedCard: true, pillPopoverAllowed: false, toggleActive: true },
    )

    // Compact viewport never docks even with wide stageWidth
    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 1500,
        isCompactViewport: true,
        splitSessionActive: false,
        hasSelectedArtifact: false,
        hasInspectorData: true,
        drawerOpen: true,
        userPref: 'expanded',
      }),
      { mode: 'floating-card', canDock: false, dockedCard: false, pillPopoverAllowed: false, toggleActive: true },
    )

    // Passive connectors/refs only (hasInspectorData=true, hasLivePillSignal=false) stay hidden in auto mode
    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 1280,
        isCompactViewport: false,
        splitSessionActive: false,
        hasSelectedArtifact: false,
        hasInspectorData: true,
        hasLivePillSignal: false,
        userPref: 'auto',
      }),
      { mode: 'hidden', canDock: true, dockedCard: false, pillPopoverAllowed: false, toggleActive: false },
    )

    // Explicit user expansion still opens floating-card even with passive-only inspector data
    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 1280,
        isCompactViewport: false,
        splitSessionActive: false,
        hasSelectedArtifact: false,
        hasInspectorData: true,
        hasLivePillSignal: false,
        userPref: 'expanded',
      }),
      { mode: 'floating-card', canDock: true, dockedCard: true, pillPopoverAllowed: false, toggleActive: true },
    )

    // Explicit pill preference or active live signal shows floating-pill
    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 1280,
        isCompactViewport: false,
        splitSessionActive: false,
        hasSelectedArtifact: false,
        hasInspectorData: true,
        hasLivePillSignal: false,
        userPref: 'pill',
      }),
      { mode: 'floating-pill', canDock: true, dockedCard: false, pillPopoverAllowed: true, toggleActive: false },
    )

    assert.deepEqual(
      resolveFloatingHudMode({
        stageWidth: 1280,
        isCompactViewport: false,
        splitSessionActive: false,
        hasSelectedArtifact: false,
        hasInspectorData: true,
        hasLivePillSignal: true,
        userPref: 'auto',
      }),
      { mode: 'floating-pill', canDock: true, dockedCard: false, pillPopoverAllowed: true, toggleActive: false },
    )
  })
})

describe('zhiweiHudModel: resolveLiveFocusSummary & collectTurnArtifactsForMessage', () => {
  it('未完成步骤停止流式输出后，胶囊显示暂停状态', () => {
    for (const status of ['in_progress', 'pending'] as const) {
      const summary = resolveLiveFocusSummary({
        streaming: false, todos: [{ content: '检查', status }],
        subagents: {}, timeline: [], liveWrite: null, outputs: [],
      })
      assert.equal(summary.statusKind, 'warning')
      assert.match(summary.headline, /暂停/)
    }
  })

  it('computes live focus summary across streaming write, tool, todo, and settled states', () => {
    const writing = resolveLiveFocusSummary({
      streaming: true,
      todos: [
        { content: '收集日志', status: 'completed' },
        { content: '生成报告', status: 'in_progress', activeForm: '正在生成 HTML 报告' },
      ],
      subagents: {
        s1: { id: 's1', name: 'k8s', status: 'running', startedAt: 1 },
      },
      timeline: [],
      liveWrite: { path: 'out/report.html', toolName: 'Write', streaming: true },
      outputs: [],
    })
    assert.equal(writing.headline, '正在写入 report.html')
    assert.equal(writing.statusKind, 'streaming')
    assert.equal(writing.completedTodos, 1)
    assert.equal(writing.totalTodos, 2)
    assert.equal(writing.progressPct, 50)
    assert.equal(writing.runningSubagents, 1)
    assert.equal(writing.badgeText, '1/2')

    const toolRunning = resolveLiveFocusSummary({
      streaming: true,
      todos: [],
      subagents: {},
      timeline: [{ id: 't1', name: 'mcp__kubea__query_logs', input: { pod: 'order-0' }, status: 'running' }],
      liveWrite: null,
      outputs: [],
      describeToolLabel: (name) => `自定义:${name}`,
    })
    assert.equal(toolRunning.headline, '自定义:mcp__kubea__query_logs')
    assert.equal(toolRunning.badgeText, '进行中')

    const settled = resolveLiveFocusSummary({
      streaming: false,
      todos: [{ content: '完成排查', status: 'completed' }],
      subagents: {},
      timeline: [{ id: 't1', name: 'Write', input: {}, status: 'done' }],
      liveWrite: null,
      outputs: [
        {
          path: 'out/summary.md',
          mtimeMs: 2000,
          isLatest: true,
          turnChange: 'created',
          isDeliverable: true,
          canAutoPopPreview: true,
          autoPopPriority: 80,
          category: 'markdown',
          typeBadge: 'MD',
          versionKey: '2000:10:disk',
          unread: true,
        },
      ],
    })
    assert.equal(settled.statusKind, 'ready')
    assert.equal(settled.headline, '已生成 summary.md')
    assert.equal(settled.unreadCount, 1)
    assert.equal(settled.turnOutputCount, 1)
  })

  it('collects per-turn deliverables from tools, turnDeliverablesByMsgIdx, and last-turn outputs', () => {
    const outputs: ClassifiedOutputFile[] = [
      {
        path: 'turn1.md',
        mtimeMs: 1000,
        isLatest: false,
        turnChange: 'existing',
        isDeliverable: true,
        canAutoPopPreview: true,
        autoPopPriority: 80,
        category: 'markdown',
        typeBadge: 'MD',
        versionKey: '1000:1:disk',
        unread: false,
      },
      {
        path: 'turn2.pdf',
        mtimeMs: 2000,
        isLatest: true,
        turnChange: 'created',
        isDeliverable: true,
        canAutoPopPreview: true,
        autoPopPriority: 90,
        category: 'pdf',
        typeBadge: 'PDF',
        versionKey: '2000:2:disk',
        unread: true,
      },
      {
        path: 'helper.py',
        mtimeMs: 2000,
        isLatest: false,
        turnChange: 'created',
        isDeliverable: false,
        canAutoPopPreview: false,
        autoPopPriority: 0,
        category: 'code',
        typeBadge: 'PY',
        versionKey: '2000:3:disk',
        unread: true,
      },
    ]

    const msg1 = makeMsg({
      role: 'assistant',
      tools: [{ id: 'w1', name: 'Write', input: { file_path: 'turn1.md' }, status: 'done' }],
    })
    const msg2 = makeMsg({
      role: 'assistant',
      tools: [{ id: 'w2', name: 'Write', input: { file_path: 'helper.py' }, status: 'done' }],
    })

    assert.deepEqual(
      collectTurnArtifactsForMessage({
        msg: msg1,
        msgIndex: 1,
        isLastAssistant: false,
        classifiedOutputs: outputs,
      }).map((x) => x.path),
      ['turn1.md'],
    )
    assert.deepEqual(
      collectTurnArtifactsForMessage({
        msg: msg2,
        msgIndex: 3,
        isLastAssistant: true,
        classifiedOutputs: outputs,
        turnDeliverablesByMsgIdx: { 3: ['turn2.pdf'] },
      }).map((x) => x.path),
      ['turn2.pdf'],
    )
  })
})

describe('zhiweiHudModel: diffChangedDeliverables, historical write sets, and store turnSeq', () => {
  it('diffs disk entries against baseline and computes historical latest/first write sets', () => {
    const changed = diffChangedDeliverables(
      [
        { name: 'unchanged.md', size: 10, mtime: 1000 },
        { name: 'updated.html', size: 25, mtime: 1000 },
        { name: 'created.pdf', size: 100, mtime: 2000 },
        { name: 'script.py', size: 50, mtime: 2000 },
        { name: 'uploads/img.png', size: 80, mtime: 2000 },
      ],
      {
        'unchanged.md': { size: 10, mtimeMs: 1000000 },
        'updated.html': { size: 20, mtimeMs: 1000000 },
      },
      [],
    )
    assert.deepEqual(changed, ['updated.html', 'created.pdf'])

    const hist = computeHistoricalTurnWriteSets([
      makeMsg({ role: 'user', text: 'turn 1' }),
      makeMsg({
        role: 'assistant',
        tools: [{ id: '1', name: 'Write', input: { file_path: 'shared.md' }, status: 'done' }],
      }),
      makeMsg({ role: 'user', text: 'turn 2' }),
      makeMsg({
        role: 'assistant',
        tools: [
          { id: '2', name: 'Edit', input: { file_path: 'shared.md' }, status: 'done' },
          { id: '3', name: 'Write', input: { file_path: 'brand-new.html' }, status: 'done' },
        ],
      }),
    ])
    assert.deepEqual([...hist.latestTurnPaths], ['shared.md', 'brand-new.html'])
    assert.deepEqual([...hist.firstWriteInLatestTurnPaths], ['brand-new.html'])
  })

  it('increments turnSeq and clears turnWritePaths on non-local turn_start only', () => {
    let state = createInitialZhiweiState('alice', null, 1000)
    state = {
      ...state,
      sessionsById: {
        ...state.sessionsById,
        [NEW_SESSION_ID]: {
          ...state.sessionsById[NEW_SESSION_ID],
          turnSeq: 1,
          turnBaselineFiles: { 'a.md': { size: 10, mtimeMs: 1000 } },
          turnWritePaths: ['a.md'],
        },
      },
    }

    // Locally started turn_start does NOT double-increment turnSeq or wipe baseline/writePaths
    state = applySessionLifecycleEventState(state, NEW_SESSION_ID, 'turn_start', {}, 2000, {
      locallyStarted: true,
    })
    assert.equal(state.sessionsById[NEW_SESSION_ID].turnSeq, 1)
    assert.deepEqual(state.sessionsById[NEW_SESSION_ID].turnWritePaths, ['a.md'])
    assert.ok(state.sessionsById[NEW_SESSION_ID].turnBaselineFiles !== null)

    // External/reattached turn_start increments turnSeq and clears turnWritePaths & stale baseline
    state = applySessionLifecycleEventState(state, NEW_SESSION_ID, 'turn_start', {}, 3000)
    assert.equal(state.sessionsById[NEW_SESSION_ID].turnSeq, 2)
    assert.deepEqual(state.sessionsById[NEW_SESSION_ID].turnWritePaths, [])
    assert.equal(state.sessionsById[NEW_SESSION_ID].turnBaselineFiles, null)
  })
})

describe('2026-12-24 右侧三态：信号推导与自动停靠', () => {
  const out = (over: Partial<ClassifiedOutputFile>): ClassifiedOutputFile => ({
    path: 'report.md', mtimeMs: 1, isLatest: true, turnChange: 'existing', isDeliverable: true,
    canAutoPopPreview: true, autoPopPriority: 80, category: 'markdown', typeBadge: 'MD', versionKey: 'v', unread: false,
    ...over,
  })
  const base = {
    todos: [], subagents: {}, outputs: [], liveWrite: null, connectorCount: 0, refCount: 0,
  }

  it('回合结束后状态卡与角标仍按本轮内容显示，连接器只计入检视台数据', () => {
    const done = { id: 'a', name: 'k8s-inspector', status: 'done' as const, startedAt: 1 }
    const s = deriveInspectorSignals({
      ...base,
      todos: [{ content: '查告警', status: 'completed' }, { content: '汇总', status: 'completed' }],
      subagents: { a: done, b: { ...done, id: 'b' }, c: { ...done, id: 'c' } },
      connectorCount: 5,
    })
    assert.equal(s.statusCardSignal, true)
    assert.equal(s.substantiveSignal, true)
    assert.equal(s.badgeCount, 2, 'Todo 总数优先')
    assert.equal(deriveInspectorSignals({ ...base, subagents: { a: done } }).badgeCount, 1)
    assert.equal(deriveInspectorSignals({ ...base, outputs: [out({}), out({ path: 'b.md' })] }).badgeCount, 2)

    const passive = deriveInspectorSignals({ ...base, connectorCount: 5, outputs: [out({})] })
    assert.equal(passive.statusCardSignal, false, '只有历史产物与连接器时不显示状态卡')
    assert.equal(passive.hasInspectorData, true)
    assert.equal(deriveInspectorSignals({ ...base, todos: [{ content: '单步', status: 'in_progress' }] }).substantiveSignal, false)
    assert.equal(deriveInspectorSignals({ ...base, outputs: [out({ turnChange: 'created' })] }).substantiveSignal, false, '可预览交付物交给产物自动弹出')
    assert.equal(
      deriveInspectorSignals({ ...base, outputs: [out({ path: 'r.docx', turnChange: 'created', canAutoPopPreview: false })] }).substantiveSignal,
      true,
    )
  })

  it('自动停靠只在直播回合、宽舞台、未收起且本轮未自动出现过时触发', () => {
    const ok = {
      liveTurn: true, streaming: true, substantiveSignal: true, persistedPref: 'auto' as const, stageWidth: 1280,
      isCompactViewport: false, splitSessionActive: false, rightPaneOpen: false,
      currentTurnSeq: 3, dismissedTurnSeq: null, autoShownTurnSeq: null,
    }
    assert.equal(shouldAutoDockInspector(ok), true)
    assert.equal(shouldAutoDockInspector({ ...ok, stageWidth: 1279 }), false, '1040–1280 只显示状态卡')
    assert.equal(shouldAutoDockInspector({ ...ok, splitSessionActive: true, stageWidth: 1439 }), false)
    assert.equal(shouldAutoDockInspector({ ...ok, splitSessionActive: true, stageWidth: 1440 }), true)
    assert.equal(shouldAutoDockInspector({ ...ok, isCompactViewport: true, stageWidth: 1600 }), false)
    assert.equal(shouldAutoDockInspector({ ...ok, liveTurn: false }), false, '历史会话与重连回放不自动停靠')
    assert.equal(shouldAutoDockInspector({ ...ok, streaming: false }), false, '回合结束后放宽舞台不再自动停靠')
    assert.equal(shouldAutoDockInspector({ ...ok, persistedPref: 'collapsed' }), false)
    assert.equal(shouldAutoDockInspector({ ...ok, dismissedTurnSeq: 3 }), false, '本轮已收起或关闭预览')
    assert.equal(shouldAutoDockInspector({ ...ok, autoShownTurnSeq: 3 }), false, '本轮产物已自动弹出或已停靠')
    assert.equal(shouldAutoDockInspector({ ...ok, dismissedTurnSeq: 2, autoShownTurnSeq: 2 }), true, '新一轮重新获得机会')
    assert.equal(shouldAutoDockInspector({ ...ok, rightPaneOpen: true }), false)
    assert.equal(shouldAutoDockInspector({ ...ok, substantiveSignal: false }), false)
  })

  it('待审批状态优先作为 warning 焦点摘要，liveStripSignal 仅在活跃回合为真', () => {
    assert.equal(canDockInspector({ stageWidth: HUD_LAYOUT.DOCK_MIN_WIDTH - 1, isCompactViewport: false, splitSessionActive: false }), false)
    assert.equal(canDockInspector({ stageWidth: HUD_LAYOUT.DOCK_MIN_WIDTH, isCompactViewport: false, splitSessionActive: false }), true)
    assert.equal(canDockInspector({ stageWidth: 1439, isCompactViewport: false, splitSessionActive: true }), false)
    assert.equal(canDockInspector({ stageWidth: 1440, isCompactViewport: false, splitSessionActive: true }), true)
    assert.equal(canDockInspector({ stageWidth: 1600, isCompactViewport: true, splitSessionActive: false }), false)

    const approval = resolveLiveFocusSummary({
      streaming: true,
      pendingConfirmCount: 1,
      pendingConfirmLabel: 'rollout restart deploy/payment-api',
      todos: [{ content: '查根因', status: 'in_progress' }],
      subagents: {},
      timeline: [],
      liveWrite: null,
      outputs: [],
    })
    assert.equal(approval.statusKind, 'warning')
    assert.equal(approval.headline, '等待审批：rollout restart deploy/payment-api')

    assert.equal(deriveInspectorSignals({ ...base, streaming: true }).liveStripSignal, true)
    assert.equal(deriveInspectorSignals({ ...base, pendingConfirmCount: 1 }).liveStripSignal, true)
    assert.equal(deriveInspectorSignals({ ...base, todos: [{ content: '已完成', status: 'completed' }] }).liveStripSignal, false)
    assert.equal(deriveInspectorSignals({ ...base, todos: [{ content: '已完成', status: 'completed' }] }).statusCardSignal, true)
  })

  it('<1024 状态卡不出浮层，点击直接打开抽屉', () => {
    const opts = {
      stageWidth: 900, isCompactViewport: true, splitSessionActive: false, hasSelectedArtifact: false,
      hasInspectorData: true, hasLivePillSignal: true, userPref: 'auto' as const,
    }
    assert.equal(resolveFloatingHudMode(opts).pillPopoverAllowed, false)
    assert.equal(resolveFloatingHudMode({ ...opts, isCompactViewport: false }).pillPopoverAllowed, true)
  })

  it('三态偏好下 expanded 与 collapsed 均不重复触发自动停靠', () => {
    const ok = {
      liveTurn: true, streaming: true, substantiveSignal: true, persistedPref: 'auto' as const, stageWidth: 1280,
      isCompactViewport: false, splitSessionActive: false, rightPaneOpen: false,
      currentTurnSeq: 3, dismissedTurnSeq: null, autoShownTurnSeq: null,
    }
    assert.equal(shouldAutoDockInspector({ ...ok, persistedPref: 'expanded' }), false)
    assert.equal(shouldAutoDockInspector({ ...ok, persistedPref: 'collapsed' }), false)
  })
})