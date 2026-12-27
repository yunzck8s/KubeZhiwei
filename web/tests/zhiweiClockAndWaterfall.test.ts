import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'

import {
  getZhiweiClockActiveBucketCount,
  subscribeZhiweiClock,
} from '../src/lib/zhiweiClock.ts'
import {
  computeGanttBar,
  foldConsecutiveReadOnlyTools,
  isReadOnlyToolName,
} from '../src/components/ai/subagentWaterfallModel.ts'
import type { WaterfallToolEntry } from '../src/components/ai/subagentWaterfallModel.ts'
import {
  applyComposerTriggerReplacement,
  buildClusterMentionOptions,
  detectComposerTrigger,
} from '../src/components/ai/composerTriggers.ts'

const webRoot = join(import.meta.dirname, '..')
const readWeb = (rel: string) => readFileSync(join(webRoot, rel), 'utf8')

describe('zhiweiClock shared visibility-aware timer', () => {
  it('allocates at most one interval per bucket and tears down cleanly when idle', () => {
    const base = getZhiweiClockActiveBucketCount()
    const u1 = subscribeZhiweiClock(500, () => {})
    const u2 = subscribeZhiweiClock(500, () => {})
    assert.equal(getZhiweiClockActiveBucketCount(), base + 1)
    u1()
    assert.equal(getZhiweiClockActiveBucketCount(), base + 1)
    u2()
    assert.equal(getZhiweiClockActiveBucketCount(), base)
  })

  it('unifies all 4 legacy isolated setInterval callers onto useZhiweiClock', () => {
    for (const rel of [
      'src/features/zhiwei/ZhiweiFloatingHud.tsx',
      'src/features/zhiwei/LiveSubagentGrid.tsx',
      'src/components/ai/TurnProcessTimeline.tsx',
      'src/components/ai/ThinkingAccordion.tsx',
    ]) {
      const code = readWeb(rel)
      assert.doesNotMatch(code, /\bsetInterval\(/, `${rel} must not allocate an isolated setInterval`)
      assert.match(code, /useZhiweiClock\(/, `${rel} must subscribe to shared zhiweiClock`)
    }
  })
})

describe('SubagentTraceWaterfall folding and Gantt layout', () => {
  it('classifies read-only tool names accurately', () => {
    assert.equal(isReadOnlyToolName('mcp__kubea__get_pod_logs'), true)
    assert.equal(isReadOnlyToolName('list_deployments'), true)
    assert.equal(isReadOnlyToolName('describe_node'), true)
    assert.equal(isReadOnlyToolName('mcp__kubea__restart_deployment'), false)
    assert.equal(isReadOnlyToolName('delete_pod'), false)
  })

  it('auto-folds >=3 consecutive read-only calls of the same name and status', () => {
    const makeTool = (id: string, name: string, status: WaterfallToolEntry['status'] = 'done'): WaterfallToolEntry => ({
      id,
      name,
      status,
    })
    const folded = foldConsecutiveReadOnlyTools([
      makeTool('1', 'get_pod'),
      makeTool('2', 'get_pod'),
      makeTool('3', 'get_pod'),
      makeTool('4', 'restart_deployment'),
      makeTool('5', 'list_events'),
      makeTool('6', 'list_events'),
    ])
    assert.equal(folded.length, 4)
    assert.equal(folded[0].kind, 'group')
    if (folded[0].kind === 'group') {
      assert.equal(folded[0].tools.length, 3)
      assert.equal(folded[0].name, 'get_pod')
    }
    assert.equal(folded[1].kind, 'single')
    assert.equal(folded[2].kind, 'single')
    assert.equal(folded[3].kind, 'single')
  })

  it('computes relative Gantt bar positions and flags slow (>5s) calls', () => {
    const fast = computeGanttBar(1000, 2200, undefined, 1000, 10_000, 5000)
    assert.equal(fast.leftPct, 0)
    assert.equal(fast.widthPct, 12)
    assert.equal(fast.durationMs, 1200)
    assert.equal(fast.isSlow, false)

    const slow = computeGanttBar(3000, 9500, undefined, 1000, 10_000, 5000)
    assert.equal(slow.leftPct, 20)
    assert.equal(slow.widthPct, 65)
    assert.equal(slow.durationMs, 6500)
    assert.equal(slow.isSlow, true)
  })
})

describe('composerTriggers and cluster # mention', () => {
  it('detects /, @, #, and ! triggers and applies replacement cleanly', () => {
    const slash = detectComposerTrigger('/hel', 4)
    assert.deepEqual(slash, { kind: '/', query: 'hel', start: 0, end: 4 })

    const hash = detectComposerTrigger('检查 #pro', 7)
    assert.deepEqual(hash, { kind: '#', query: 'pro', start: 3, end: 7 })
    if (hash) {
      const rep = applyComposerTriggerReplacement('检查 #pro', hash, '#prod-bj ')
      assert.equal(rep.nextValue, '检查 #prod-bj ')
      assert.equal(rep.nextCursor, 12)
    }

    const opts = buildClusterMentionOptions(
      [
        { name: 'c1', label: 'C1 测试集群' },
        { name: 'prod-bj', label: '江北生产集群', env: 'prod' },
      ],
      'prod',
    )
    assert.equal(opts.length, 1)
    assert.equal(opts[0].insertText, '#prod-bj ')
  })
})

describe('Phase 4 HITL safety, SteerQueue isolation & anti-hijack invariants', () => {
  it('enforces ReadonlyDisabled + HoldButton on high-risk actions and forbids single-key A bypass', () => {
    const card = readWeb('src/components/ai/McpToolDecisionCard.tsx')
    const bar = readWeb('src/components/ai/McpDecisionActionBar.tsx')
    assert.match(card, /<ReadonlyDisabled[\s\S]*?perm=\{readonlyGuard\.perm\}[\s\S]*?targetCluster \|\| undefined/)
    assert.doesNotMatch(card, /<ReadonlyDisabled[^>]*readonly=/)
    assert.match(bar, /if \(isHighRisk\) \{[\s\S]*?e\.preventDefault\(\)/)
    assert.match(bar, /useReadonly\(\)/)
    assert.match(bar, /effectiveReadonly = Boolean\(ctxReadonly \|\| readOnly\)/)
    assert.doesNotMatch(bar, /ignoreReadonly/)
    assert.match(bar, /<HoldButton[\s\S]*?durationMs=\{2000\}/)
  })

  it('keeps SteerQueueDock honest with data-cds-bare-input and user/readonly isolation', () => {
    const dock = readWeb('src/components/ai/SteerQueueDock.tsx')
    const hook = readWeb('src/features/zhiwei/useStagedSteerQueue.ts')
    assert.match(dock, /data-cds="ComposerPendingQueues"/)
    assert.match(dock, /条待处理/)
    assert.match(dock, /data-cds-bare-input=""/)
    assert.match(hook, /prevUser !== userId/)
    assert.match(hook, /if \(readOnly && bySession\[sessionId\]\?\.length\)/)
  })

  it('preserves ArtifactPanel anti-hijack banner copy and single persistent Composer mount slot', () => {
    const panel = readWeb('src/components/ai/ArtifactPanel.tsx')
    const ws = readWeb('src/features/zhiwei/ZhiweiWorkspace.tsx')
    assert.match(panel, /已生成新产物 \{pendingSwitchNotice\.label\}/)
    assert.match(ws, /<LayoutGroup id="zhiwei-stage">/)
    assert.match(ws, /layout=\{stageTransitioning \? 'position' : false\}/)
    assert.doesNotMatch(ws, /draftsById/)
    assert.match(ws, /<Toaster[\s\S]*?id="ai"[\s\S]*?top: 100/)
  })
})
