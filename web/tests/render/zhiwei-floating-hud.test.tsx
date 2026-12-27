// 统一右侧检视台（ZhiweiInspectorPanel / ZhiweiFloatingHud）、Todo 瑞士遥测时间轴（TurnTodoStrip）、
// 回合产物条（TurnArtifactBar）、ArtifactPanel 新顶栏/二进制交付卡与 SplitWorkbench 动态比例同步测试。
import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { useState } from 'react'
import './heavy-module-stubs.ts'
import { act, cleanupDom, click, flush, key, mount, q, qa } from './harness.tsx'
import type { PanelData } from '../../src/components/ai/PanelSections.tsx'
import type { ZhiweiChatMessage } from '../../src/stores/useZhiweiStore.ts'
import {
  resolveFloatingHudMode,
  type ClassifiedOutputFile,
  type HudUserPref,
} from '../../src/features/zhiwei/zhiweiHudModel.ts'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})

const { ZhiweiFloatingHud } = await import('../../src/features/zhiwei/ZhiweiFloatingHud.tsx')
const { ZhiweiInspectorPanel } = await import('../../src/features/zhiwei/ZhiweiInspectorPanel.tsx')
const { TurnTodoStrip } = await import('../../src/components/ai/TurnTodoStrip.tsx')
const { TurnArtifactBar } = await import('../../src/features/zhiwei/TurnArtifactBar.tsx')
const { ZhiweiHeader } = await import('../../src/features/zhiwei/ZhiweiHeader.tsx')
const { ZhiweiThread } = await import('../../src/features/zhiwei/ZhiweiThread.tsx')
const { ArtifactPanel } = await import('../../src/components/ai/ArtifactPanel.tsx')

const realFetch = globalThis.fetch

beforeEach(() => {
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    if (url.includes('/api/agent/files/read')) {
      if (url.includes('report.docx')) {
        return new Response(
          JSON.stringify({ name: 'report.docx', size: 18432, text: '', truncated: false, binary: true }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      return new Response(
        JSON.stringify({ name: 'manual.md', size: 120, text: '# Manual\n\nContent', truncated: false, binary: false }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    }
    return new Response(JSON.stringify({ msg: 'ok', data: {} }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })
  }) as typeof fetch
})

afterEach(() => {
  cleanupDom()
  globalThis.fetch = realFetch
})

function makeOutput(overrides: Partial<ClassifiedOutputFile> = {}): ClassifiedOutputFile {
  return {
    path: 'reports/summary.html',
    size: 2048,
    mtime: 1700000001000,
    mtimeMs: 1700000001000,
    streaming: false,
    isLatest: true,
    turnChange: 'created',
    isDeliverable: true,
    canAutoPopPreview: true,
    autoPopPriority: 100,
    category: 'html',
    typeBadge: 'HTML',
    versionKey: '1700000001000:2048:disk',
    unread: true,
    ...overrides,
  }
}

function makePanelData(overrides: Partial<PanelData> = {}): PanelData {
  return {
    todos: [
      { content: '检查 Pod OOM 事件', status: 'completed', activeForm: '正在检查 Pod OOM 事件' },
      { content: '汇总排查报告', status: 'in_progress', activeForm: '正在汇总排查报告' },
    ],
    timeline: [
      { id: 't1', name: 'mcp__kubea__get_pods', input: { namespace: 'prod' }, status: 'running' },
    ],
    streaming: true,
    outputs: [{ path: 'reports/summary.html', size: 2048, mtime: 1700000001000, isLatest: true }],
    connectors: [{ id: 'k8s', label: 'Kubernetes 集群', iconKind: 'k8s', count: 2 }],
    refs: [{ path: 'logs/pod.log', kind: '读取', clickable: true }],
    ...overrides,
  }
}

test('子代理逐项展示状态，结束后不再展示正在执行的工具', async (t) => {
  const { LiveSubagentGrid } = await import('../../src/features/zhiwei/LiveSubagentGrid.tsx')
  const base = { name: 'k8s-inspector', startedAt: Date.now(), last_tool_name: 'mcp__kubea__get_events' }
  const m = await mount(<LiveSubagentGrid subagents={{
    a: { ...base, id: 'a', status: 'running' },
    b: { ...base, id: 'b', status: 'done', summary: '已核实节点' },
    c: { ...base, id: 'c', status: 'error' },
    d: { ...base, id: 'd', status: 'error', raw_status: 'stopped' },
  }} />)
  t.after(() => m.unmount())
  assert.deepEqual(qa('[data-cds="SubagentStatus"]').map(e => e.textContent), ['运行中', '已完成', '失败', '已停止'])
  assert.ok(document.body.textContent?.includes('已核实节点'))
})

test('HUD-1: 方案 B 顶栏胶囊与底部运行态条联动速查浮层，固定到右侧停靠为统一检视台', async () => {
  const outputs = [makeOutput({ path: 'reports/summary.html', unread: true })]
  const panelData = makePanelData()
  const { resolveLiveFocusSummary } = await import('../../src/features/zhiwei/zhiweiHudModel.ts')
  const { ZhiweiLiveRunStrip } = await import('../../src/features/zhiwei/ZhiweiStatusPreview.tsx')
  const summary = resolveLiveFocusSummary({
    streaming: true,
    todos: panelData.todos,
    subagents: {},
    timeline: panelData.timeline,
    liveWrite: null,
    outputs,
  })

  function Harness() {
    const [userPref, setUserPref] = useState<HudUserPref>('auto')
    const hud = resolveFloatingHudMode({
      stageWidth: 1200,
      isCompactViewport: false,
      splitSessionActive: false,
      hasSelectedArtifact: false,
      hasInspectorData: true,
      userPref,
    })
    const preview = {
      summary, streaming: true, todos: panelData.todos, subagents: {}, outputs, connectors: panelData.connectors,
      canDock: hud.canDock, isCompactViewport: false, stageWidth: 1200, splitSessionActive: false,
      onOpenInspector: () => setUserPref('expanded'), onSelectArtifact: () => {},
    }
    return (
      <div>
        <ZhiweiHeader
          sessionId="sess-1"
          preview={preview}
          modelLocked={false}
          pinnedModel={null}
          providers={[]}
          showSidebarOpenBtn={false}
          hudMode={hud.mode}
          hasCapsuleSignal
          hasUnseenContent={userPref !== 'expanded'}
          splitActive={false}
          canSplit={false}
          onOpenSidebar={() => {}}
          onNewSession={() => {}}
          onOpenSchedules={() => {}}
          onToggleRight={() => setUserPref((p) => (p === 'expanded' ? 'pill' : 'expanded'))}
        />
        {hud.mode === 'floating-pill' && (
          <ZhiweiLiveRunStrip {...preview} />
        )}
        <ZhiweiFloatingHud
          mode={hud.mode}
          streaming
          todos={panelData.todos}
          subagents={{}}
          outputs={outputs}
          panelData={panelData}
          liveWrite={null}
          onClose={() => setUserPref('auto')}
          onSelectArtifact={() => {}}
          onDownloadArtifact={() => {}}
        />
      </div>
    )
  }

  const m = await mount(<Harness />)
  assert.ok(q('[data-cds="ZhiweiLiveRunStrip"]'))
  const pinFromStrip = async () => {
    await click(q('[data-cds="ZhiweiLiveRunStripTrigger"]'))
    await flush(20)
    const preview = q('[data-cds="ZhiweiStatusPreview"]')
    assert.ok(preview, '点击运行态条展开速查浮层')
    assert.match(preview.textContent ?? '', /汇总排查报告/)
    assert.match(preview.textContent ?? '', /Kubernetes 集群/)
    await click(qa('button').find((b) => b.textContent?.includes('固定到右侧')) ?? null)
    await flush(20)
  }
  await pinFromStrip()
  const panel = q('[data-cds="ZhiweiFloatingHud"][data-inspector-panel="true"]')
  assert.ok(panel, '固定到右侧后渲染统一检视台')
  assert.ok(!q('[data-cds="ZhiweiLiveRunStrip"]'), '停靠后隐藏底部运行态条')
  const headerCap = q('[data-cds="ZhiweiHeaderCapsule"]') as HTMLButtonElement
  assert.equal(headerCap.getAttribute('data-docked'), 'true')
  assert.equal(headerCap.getAttribute('aria-pressed'), 'true')
  assert.ok(!q('[data-cds="HeaderUnreadBadge"]'), '停靠态不显示未看圆点')

  // 点击单一收起按钮退回未停靠态并恢复底部运行态条
  await click(q('button[aria-label="收起右侧面板"]'))
  assert.ok(!q('[data-cds="ZhiweiFloatingHud"]'))
  assert.ok(q('[data-cds="ZhiweiLiveRunStrip"]'), '收起后恢复底部运行态条')
  assert.equal(headerCap.getAttribute('data-docked'), 'false')
  assert.ok(q('[data-cds="HeaderUnreadBadge"]'), '收起态未看时显示圆点')

  // 底部运行态条「固定到右侧」重新展开为检视台
  await pinFromStrip()
  assert.ok(q('[data-cds="ZhiweiFloatingHud"][data-inspector-panel="true"]'), '固定后恢复检视台')
  assert.ok(!q('[data-cds="ZhiweiLiveRunStrip"]'))
  m.unmount()
})

test('HUD-2: 窄舞台/分栏运行态条展示 pillHintPath 快速预览按钮，抽屉态支持 Escape 收起', async () => {
  const selected: string[] = []
  let expandedCount = 0
  let collapsedCount = 0
  const panelData = makePanelData({ streaming: false })
  const outputs = [makeOutput({ path: 'reports/otel-trace.html', unread: true })]
  const { resolveLiveFocusSummary } = await import('../../src/features/zhiwei/zhiweiHudModel.ts')
  const { ZhiweiLiveRunStrip } = await import('../../src/features/zhiwei/ZhiweiStatusPreview.tsx')
  const summary = resolveLiveFocusSummary({
    streaming: false,
    todos: panelData.todos,
    subagents: {},
    timeline: panelData.timeline,
    liveWrite: null,
    outputs,
  })

  const hud = resolveFloatingHudMode({
    stageWidth: 880,
    isCompactViewport: false,
    splitSessionActive: true,
    hasSelectedArtifact: false,
    hasInspectorData: true,
    userPref: 'auto',
  })
  assert.equal(hud.mode, 'floating-pill')

  const m = await mount(
    <ZhiweiLiveRunStrip
      summary={summary}
      streaming={false}
      todos={panelData.todos}
      subagents={{}}
      outputs={outputs}
      connectors={panelData.connectors}
      canDock={hud.canDock}
      isCompactViewport={false}
      stageWidth={880}
      splitSessionActive
      pillHintPath="reports/otel-trace.html"
      onOpenInspector={() => { expandedCount++ }}
      onSelectArtifact={(p) => selected.push(p)}
    />,
  )

  const strip = q('[data-cds="ZhiweiLiveRunStrip"]') as HTMLElement
  assert.ok(strip)
  assert.ok(strip.textContent?.includes('新产物'))
  const previewBtn = q('button[title="预览 otel-trace.html"]') as HTMLButtonElement
  assert.ok(previewBtn, '存在快速预览按钮')
  assert.equal(previewBtn.textContent?.trim(), '预览')
  await click(previewBtn)
  assert.deepEqual(selected, ['reports/otel-trace.html'])
  assert.equal(expandedCount, 0, '快速预览不误触展开检视台')
  m.unmount()
  cleanupDom()

  // 窄舞台手动展开后的抽屉响应 Escape 收起
  const { ArtifactsSplitPaneResizer } = await import('../../src/components/ai/ArtifactsSplitPaneResizer.tsx')
  const mOverlay = await mount(
    <ArtifactsSplitPaneResizer
      rightOpen
      drawerWidth="min(340px, 92vw)"
      onRightOpenChange={(open) => { if (!open) collapsedCount++ }}
      leftPane={<div />}
      rightPane={
        <ZhiweiFloatingHud
          mode="floating-card"
          streaming={false}
          todos={panelData.todos}
          subagents={{}}
          outputs={outputs}
          panelData={panelData}
          liveWrite={null}
          onClose={() => { collapsedCount++ }}
          onSelectArtifact={() => {}}
          onDownloadArtifact={() => {}}
        />
      }
    />,
  )
  assert.ok(q('[role="dialog"] [data-inspector-panel]'))
  assert.equal(document.activeElement?.getAttribute('role'), 'dialog')
  assert.equal((q('[data-cds="SplitWorkbench"]') as HTMLElement).inert, true)
  await key(window as unknown as Document, 'Escape')
  assert.equal(collapsedCount, 1, 'Escape 触发收起')
  mOverlay.unmount()
})

test('HUD-3: 双 Tab Automatic Activation 键盘导航、产物语义双行卡（复制路径/下载/折叠前4项）与 TurnArtifactBar', async () => {
  const outputs: ClassifiedOutputFile[] = [
    makeOutput({ path: 'reports/diag.html', turnChange: 'created', unread: true, typeBadge: 'HTML' }),
    makeOutput({
      path: 'notes/rca.md',
      turnChange: 'updated',
      unread: false,
      category: 'markdown',
      typeBadge: 'MD',
      isLatest: false,
    }),
    makeOutput({ path: 'hist/1.md', turnChange: 'existing', unread: false, category: 'markdown', typeBadge: 'MD', isLatest: false }),
    makeOutput({ path: 'hist/2.md', turnChange: 'existing', unread: false, category: 'markdown', typeBadge: 'MD', isLatest: false }),
    makeOutput({ path: 'hist/3.md', turnChange: 'existing', unread: false, category: 'markdown', typeBadge: 'MD', isLatest: false }),
    makeOutput({ path: 'hist/4.md', turnChange: 'existing', unread: false, category: 'markdown', typeBadge: 'MD', isLatest: false }),
    makeOutput({ path: 'hist/5.md', turnChange: 'existing', unread: false, category: 'markdown', typeBadge: 'MD', isLatest: false }),
  ]
  const panelData = makePanelData({ streaming: false, todos: [] })
  const opened: string[] = []
  const downloaded: string[] = []

  const m = await mount(
    <div>
      <ZhiweiInspectorPanel
        streaming={false}
        todos={[]}
        subagents={{}}
        outputs={outputs}
        panelData={panelData}
        liveWrite={null}
        onClose={() => {}}
        onSelectArtifact={(p) => opened.push(p)}
        onDownloadArtifact={(p) => downloaded.push(p)}
      />
      <TurnArtifactBar
        items={outputs.slice(0, 2)}
        onOpenArtifact={(p) => opened.push(`bar:${p}`)}
        onDownloadArtifact={(p) => downloaded.push(`bar:${p}`)}
      />
    </div>,
  )

  // 验证 WAI-ARIA Automatic Activation 双 Tab 键盘导航
  const tablist = q('[role="tablist"]')
  assert.ok(tablist, '存在 role="tablist"')
  const tabs = qa('[role="tab"]') as HTMLButtonElement[]
  assert.equal(tabs.length, 2, '仅含态势与产物两个 Tab')
  const [situationTab, artifactsTab] = tabs
  assert.equal(situationTab.getAttribute('aria-selected'), 'true')
  assert.equal(situationTab.getAttribute('tabindex'), '0')
  assert.equal(artifactsTab.getAttribute('aria-selected'), 'false')
  assert.equal(artifactsTab.getAttribute('tabindex'), '-1')
  assert.ok(artifactsTab.querySelector('[data-cds="TabUnreadDot"]'), '存在未读产物时在产物 Tab 展示 clay 圆点')

  // 态势 Tab 底部展示本轮产出快捷锚点条与折叠上下文条
  const callout = q('[data-cds="SituationDeliverableCallout"]')
  assert.ok(callout, '态势 Tab 底部渲染本轮产出快捷锚点条')
  assert.ok(callout.textContent?.includes('本轮已生成 2 项产物'))

  const contextBar = q('[data-cds="InspectorContextBar"]')
  assert.ok(contextBar, '渲染底部折叠上下文条')
  assert.ok(contextBar.textContent?.includes('1 连接器 · 1 引用'))

  // ArrowRight 立即激活产物 Tab 并转移焦点；Home 切回态势；End 切到产物
  situationTab.focus()
  await key(situationTab, 'ArrowRight')
  assert.equal(artifactsTab.getAttribute('aria-selected'), 'true')
  assert.equal(artifactsTab.getAttribute('tabindex'), '0')
  assert.equal(document.activeElement, artifactsTab)

  await key(artifactsTab, 'Home')
  assert.equal(situationTab.getAttribute('aria-selected'), 'true')
  assert.equal(document.activeElement, situationTab)

  await key(situationTab, 'End')
  assert.equal(artifactsTab.getAttribute('aria-selected'), 'true')
  assert.equal(document.activeElement, artifactsTab)

  // 验证产物 Tab 双分组与语义双行卡片
  const cards = qa('[data-cds="InspectorArtifactCard"]')
  assert.equal(cards.length, 7, '包含 2 个本轮交付与 5 个历史产物 DOM（第 5 个在 collapse 内）')
  const createdCard = q('[data-cds="InspectorArtifactCard"][data-turn-change="created"]') as HTMLElement
  assert.equal(createdCard.getAttribute('data-turn-deliverable'), 'true')
  assert.ok(createdCard.textContent?.includes('新建'))
  assert.equal(createdCard.textContent?.includes('最新'), false, '不渲染冗余「最新」标签')
  assert.ok(createdCard.querySelector('[data-cds="ArtifactUnreadDot"]'), '未读卡片显示 clay 圆点')
  assert.ok(createdCard.querySelector('button[aria-label="复制路径 diag.html"]'), '提供复制路径按钮')
  assert.ok(createdCard.querySelector('button[aria-label="下载 diag.html"]'), '提供下载按钮')
  assert.equal(createdCard.querySelector('button[aria-label="预览 diag.html"]'), null, '不渲染多余眼睛预览按钮')

  // 点击下载不冒泡触发预览；点击卡片主体触发预览
  await click(createdCard.querySelector('button[aria-label="下载 diag.html"]')!)
  assert.deepEqual(downloaded, ['reports/diag.html'])
  assert.deepEqual(opened, [])
  await click(createdCard.querySelector('button[title*="点击预览 reports/diag.html"]')!)
  assert.deepEqual(opened, ['reports/diag.html'])

  const updatedCard = q('[data-cds="InspectorArtifactCard"][data-turn-change="updated"]') as HTMLElement
  assert.ok(updatedCard.textContent?.includes('更新'))

  // 历史产物默认前 4 项可见，其余 1 项在 collapse 内可展开
  const expandHistBtn = qa('button').find((b) => b.textContent?.includes('展开其余 1 项历史产物'))
  assert.ok(expandHistBtn)
  await click(expandHistBtn)
  assert.ok(qa('button').some((b) => b.textContent?.includes('收起历史产物')))

  // TurnArtifactBar 交互
  const bar = q('[data-cds="TurnArtifactBar"]') as HTMLElement
  assert.ok(bar)
  assert.ok(bar.textContent?.includes('本轮产物'))
  await click(bar.querySelector('button[title="预览 reports/diag.html"]')!)
  await click(bar.querySelector('button[aria-label="下载 diag.html"]')!)
  assert.deepEqual(opened, ['reports/diag.html', 'bar:reports/diag.html'])
  assert.deepEqual(downloaded, ['reports/diag.html', 'bar:reports/diag.html'])
  m.unmount()
})

test('HUD-4: ArtifactPanel 单行顶栏（返回态势）、非抢占提示条、无吸底条与二进制交付卡', async () => {
  const accepted: string[] = []
  let dismissed = 0
  let returnedToSituation = 0
  const panelData = makePanelData()

  const m = await mount(
    <ArtifactPanel
      sessionId="sess-1"
      filePath="notes/manual.md"
      docked
      onSelectFile={() => {}}
      onOpenSituation={() => {
        returnedToSituation++
      }}
      refreshNonce={0}
      onClose={() => {}}
      panel={panelData}
      classifiedOutputs={[makeOutput({ path: 'notes/manual.md', unread: false })]}
      pendingSwitchNotice={{ path: 'reports/new-chart.html', label: 'new-chart.html' }}
      onAcceptPendingSwitch={(p) => accepted.push(p)}
      onDismissPendingSwitch={() => {
        dismissed++
      }}
    />,
  )
  await flush(30)

  assert.ok(q('[data-cds="ArtifactPreviewHeader"]'), '渲染单行 44px ArtifactPreviewHeader')

  const notice = q('[data-cds="PendingSwitchNotice"]') as HTMLElement
  assert.ok(notice, '展示非抢占新产物提示条')
  assert.ok(notice.textContent?.includes('已生成新产物 new-chart.html'))

  const switchBtn = qa('button').find((b) => b.textContent?.trim() === '切换预览')
  assert.ok(switchBtn)
  await click(switchBtn)
  assert.deepEqual(accepted, ['reports/new-chart.html'])

  await click(q('button[aria-label="关闭新产物切换提示"]'))
  assert.equal(dismissed, 1)

  // 预览打开时不渲染吸底进度条；顶栏「返回态势」切回检视台态势页
  assert.ok(!q('[data-cds="ArtifactLiveFooter"]'), '预览打开时不渲染吸底进度条')
  assert.ok(!document.body.textContent?.includes('实时进度与子代理'))
  await click(q('[data-cds="ArtifactPreviewHeader"] button[aria-label="返回态势"]'))
  assert.equal(returnedToSituation, 1)
  m.unmount()
  cleanupDom()

  // Office / 二进制文件渲染居中 ArtifactBinaryFallback 交付摘要卡
  const mBin = await mount(
    <ArtifactPanel
      sessionId="sess-1"
      filePath="exports/report.docx"
      docked
      onSelectFile={() => {}}
      refreshNonce={0}
      onClose={() => {}}
      panel={makePanelData({ streaming: false, todos: [] })}
      classifiedOutputs={[
        makeOutput({
          path: 'exports/report.docx',
          size: 18432,
          category: 'office',
          typeBadge: 'DOCX',
          canAutoPopPreview: false,
          autoPopPriority: 0,
        }),
      ]}
    />,
  )
  await flush(40)
  const fallback = q('[data-cds="ArtifactBinaryFallback"]')
  assert.ok(fallback, '二进制产物渲染居中 ArtifactBinaryFallback 交付摘要卡')
  assert.ok(fallback.textContent?.includes('report.docx'))
  assert.ok(fallback.textContent?.includes('下载到本地打开'))
  mBin.unmount()
})

test('HUD-5: ZhiweiThread 为匹配回合渲染 TurnArtifactBar 并透传点击与下载', async () => {
  const opened: string[] = []
  const downloaded: string[] = []
  const msgs: ZhiweiChatMessage[] = [
    { role: 'user', text: '生成一份排查报告' },
    {
      role: 'assistant',
      text: '已完成报告生成。',
      segs: ['已完成报告生成。'],
      tools: [
        {
          id: 'w-1',
          name: 'Write',
          input: { file_path: 'reports/out.md' },
          status: 'done',
        },
      ],
      confirms: [],
      streaming: false,
    },
  ]
  const classified = [
    makeOutput({
      path: 'reports/out.md',
      category: 'markdown',
      typeBadge: 'MD',
      turnChange: 'created',
      unread: true,
    }),
  ]

  const m = await mount(
    <ZhiweiThread
      sessionId="sess-1"
      messages={msgs}
      streaming={false}
      subagents={{}}
      maxTurnsPaused={null}
      quotaAlert={null}
      proposedExperiences={[]}
      providers={[]}
      providerId=""
      switchFor={null}
      switchPid=""
      classifiedOutputs={classified}
      turnDeliverablesByMsgIdx={{ 1: ['reports/out.md'] }}
      onEditResend={() => {}}
      onSendPrompt={() => {}}
      onStop={() => {}}
      onOpenArtifact={(p) => opened.push(p)}
      onDownloadArtifact={(p) => downloaded.push(p)}
      onNavigate={() => {}}
      onMarkConfirmStale={() => {}}
      onConfirmDecided={() => {}}
      onChangeSwitchPid={() => {}}
      onStartSwitch={() => {}}
      onConfirmSwitch={() => {}}
      onCancelSwitch={() => {}}
      onContinueMaxTurns={() => {}}
      onSummarizeNow={() => {}}
      onExperiencePublished={() => {}}
      onOpenMemoryPanel={() => {}}
      onOpenModelPicker={() => {}}
      onOpenModelsPanel={() => {}}
    />,
  )
  await flush(30)

  const bar = q('[data-cds="TurnArtifactBar"]')
  assert.ok(bar, 'ZhiweiThread 内渲染 TurnArtifactBar')
  await click(bar.querySelector('button[title="预览 reports/out.md"]')!)
  await click(bar.querySelector('button[aria-label="下载 out.md"]')!)
  assert.deepEqual(opened, ['reports/out.md'])
  assert.deepEqual(downloaded, ['reports/out.md'])
  m.unmount()
})

test('HUD-6: TurnProcessGroup 默认折叠与 1s 自动收口，SourceStack 折叠并支持 K8s 深链跳转，遥测合并至 MessageActionBar', async () => {
  const navigated: string[] = []
  const baseAssistant: ZhiweiChatMessage = {
    role: 'assistant',
    text: '已完成定位。',
    segs: ['正在定位 Pod。', '已完成定位。'],
    durationMs: 98000,
    tools: [
      {
        id: 't-1',
        name: 'mcp__kubea__get_pods',
        input: { namespace: 'default', deployment: 'order-service' },
        status: 'done',
      },
      {
        id: 't-2',
        name: 'mcp__kubea__query_logs',
        input: { namespace: 'default', pod: 'order-service-7d88b44c4f-j7558' },
        status: 'done',
      },
      {
        id: 'w-2',
        name: 'Write',
        input: { file_path: 'reports/pf-rca.md' },
        status: 'done',
      },
    ],
    blocks: [
      { kind: 'thinking', id: 'th-1', text: '先检查 Pod 状态和日志。', live: false },
      { kind: 'text', id: 'tx-1', text: '正在定位 Pod。' },
      { kind: 'tool_group', id: 'tg-1', toolIds: ['t-1', 't-2', 'w-2'] },
      { kind: 'text', id: 'tx-2', text: '已完成定位。' },
    ],
    confirms: [],
    streaming: false,
  }
  const makeProps = (streaming: boolean) => ({
    sessionId: 'sess-rail',
    messages: [{ role: 'user' as const, text: '排查 order-service 错误' }, { ...baseAssistant, streaming }],
    streaming,
    subagents: {},
    maxTurnsPaused: null,
    quotaAlert: null,
    proposedExperiences: [],
    providers: [],
    providerId: '',
    switchFor: null,
    switchPid: '',
    onEditResend: () => {},
    onSendPrompt: () => {},
    onStop: () => {},
    onOpenArtifact: () => {},
    onNavigate: (href: string) => navigated.push(href),
    onMarkConfirmStale: () => {},
    onConfirmDecided: () => {},
    onChangeSwitchPid: () => {},
    onStartSwitch: () => {},
    onConfirmSwitch: () => {},
    onCancelSwitch: () => {},
    onContinueMaxTurns: () => {},
    onSummarizeNow: () => {},
    onExperiencePublished: () => {},
    onOpenMemoryPanel: () => {},
    onOpenModelPicker: () => {},
    onOpenModelsPanel: () => {},
  })

  // 1. 历史完成态默认折叠（结论位于导轨外，点击可展开）
  const m = await mount(<ZhiweiThread {...makeProps(false)} />)
  await flush(30)

  const group = q('[data-cds="TurnProcessGroup"]')
  assert.ok(group, '存在统一的排查过程分组容器')
  const toggleBtn = group.querySelector('.zw-turn-process-toggle') as HTMLButtonElement
  assert.ok(toggleBtn, '存在单行摘要折叠按钮')
  assert.equal(toggleBtn.getAttribute('aria-expanded'), 'false', '已完成回合默认收起过程轨')
  assert.equal(group.querySelector('.cds-grid-collapse')?.getAttribute('data-open'), 'false')
  await click(toggleBtn)
  assert.equal(toggleBtn.getAttribute('aria-expanded'), 'true', '点击摘要按钮可展开过程轨')

  const rail = group.querySelector('.zw-turn-process-rail')
  assert.ok(rail, '存在连续左侧导轨')
  assert.ok(rail.querySelectorAll('.zw-turn-step[data-process="true"]').length >= 2, '过程步骤位于统一导轨内')
  assert.equal(rail.querySelector('.zw-turn-step[data-conclusion="true"]'), null, '结论不位于过程导轨内')
  assert.ok(q('.zw-turn-step[data-conclusion="true"]'), '结论分段渲染于导轨外')

  // 2. SourceStack 默认收起为「溯源 N 项」，展开后 K8s 证据可深链跳转且保留 middleEllipsis/title
  const sourceStack = q('[data-cds="SourceStack"]')
  assert.ok(sourceStack, '渲染 SourceStack')
  const sourceToggle = sourceStack.querySelector('button[aria-expanded]') as HTMLButtonElement
  assert.equal(sourceToggle.getAttribute('aria-expanded'), 'false')
  assert.ok(sourceToggle.textContent?.includes('溯源 3 项'))
  await click(sourceToggle)
  assert.equal(sourceToggle.getAttribute('aria-expanded'), 'true')

  const podBtn = Array.from(sourceStack.querySelectorAll('button')).find((el) =>
    el.getAttribute('title') === 'default/order-service-7d88b44c4f-j7558',
  )
  assert.ok(podBtn, 'Pod 日志溯源标签为可点击深链按钮且 title 保留完整 namespace/name')
  assert.ok(podBtn.textContent?.includes('j7558'), 'middleEllipsis 保留 Pod 后缀以便区分')
  assert.equal(podBtn.textContent?.includes('default/'), false, 'chip 文本去掉冗长 namespace 前缀')
  await click(podBtn)
  assert.deepEqual(navigated, ['/logs?namespace=default&pod=order-service-7d88b44c4f-j7558'])

  // 3. 遥测合并进 MessageActionBar，无独立 MainSubagentMetricsBar
  const actionBar = q('[data-cds="MessageActionBar"]')
  assert.ok(actionBar, '渲染 MessageActionBar')
  assert.ok(actionBar.querySelector('[data-cds="MessageMetricsFooter"]'), '紧凑遥测触发器位于 MessageActionBar 内')
  assert.equal(q('[data-cds="MainSubagentMetricsBar"]'), null, '不再渲染独立 MainSubagentMetricsBar')
  m.unmount()
  cleanupDom()

  // 4. 流式期间正文留在过程轨内不误显「结论与建议」，转完成态后提升至结论区并在 1000ms 后自动收口
  const mStream = await mount(<ZhiweiThread {...makeProps(true)} />)
  await flush(30)
  const streamToggle = q('[data-cds="TurnProcessGroup"] .zw-turn-process-toggle') as HTMLButtonElement
  assert.equal(streamToggle.getAttribute('aria-expanded'), 'true', '流式期间保持展开')
  assert.equal(q('.zw-turn-answer-head'), null, '流式期间不显示结论与建议标题')
  assert.equal(q('.zw-turn-step[data-conclusion="true"]'), null, '流式期间不将正文标为结论')
  const streamRail = q('[data-cds="TurnProcessGroup"] .zw-turn-process-rail')
  assert.ok(streamRail?.textContent?.includes('已完成定位。'), '流式期间末尾正文留在过程导轨内')
  await act(async () => mStream.root.render(<ZhiweiThread {...makeProps(false)} />))
  await flush(80)
  assert.ok(q('.zw-turn-answer-head')?.textContent?.includes('结论与建议'), '完成后显示结论与建议标题')
  assert.ok(q('.zw-turn-step[data-conclusion="true"]')?.textContent?.includes('已完成定位。'), '完成后正文提升至结论区')
  assert.equal(
    q('[data-cds="TurnProcessGroup"] .zw-turn-process-rail .zw-turn-step[data-conclusion="true"]'),
    null,
    '完成后结论位于过程导轨外',
  )
  assert.equal(streamToggle.getAttribute('aria-expanded'), 'true', '刚结束尚未满 1000ms 时仍展开')
  assert.ok(streamToggle.textContent?.includes('自动收起'))
  await flush(1100)
  assert.equal(streamToggle.getAttribute('aria-expanded'), 'false', '1000ms 后自动收起')
  mStream.unmount()
  cleanupDom()

  // 通过事件处理器生成消息，避免手工构造的 blocks、segs 和流式状态互相矛盾。
  const { emptyBuffers, flushSessionDeltaBuffer, processZhiweiSseEvent } = await import('../../src/features/zhiwei/zhiweiStreamProcessor.ts')
  const { useZhiweiStore } = await import('../../src/stores/useZhiweiStore.ts')
  const sid = 'hud-6-events'
  const runtime = () => useZhiweiStore.getState().sessionsById[sid]
  const buf = emptyBuffers()
  const noop = () => {}
  const deps = {
    buffersMap: new Map([[sid, buf]]), getBuf: () => buf, scheduleFlush: () => flushSessionDeltaBuffer(sid, buf),
    onLoadSessions: noop, onUpdateSessionTitle: noop, onEffortNote: noop, onBumpArtifactNonce: noop,
  }
  const emit = (event: string, data: Parameters<typeof processZhiweiSseEvent>[2] = {}) =>
    processZhiweiSseEvent({ current: sid }, event, data, Date.now(), deps)
  const tool = (id: string, failed = false) => {
    emit('tool_call_start', { id, name: 'mcp__kubea__query_logs', input: {} })
    emit('tool_call_result', { tool_use_id: id, is_error: failed })
  }
  const view = () => {
    const { messages, streaming, quotaAlert, maxTurnsPaused } = runtime()
    return <ZhiweiThread {...makeProps(streaming)} sessionId={sid} messages={messages}
      quotaAlert={quotaAlert} maxTurnsPaused={maxTurnsPaused} />
  }
  const start = (turnId: string, failed = false) => {
    emit('turn_start', { turn_id: turnId, message: '排查日志' })
    tool('mt-1', failed)
    emit('message_delta', { text: '接下来我再查看日志。' })
  }
  const assertProcessOnly = () => {
    assert.equal(q('.zw-turn-answer-head'), null)
    assert.equal(q('.zw-turn-step[data-conclusion="true"]'), null)
    assert.ok(q('.zw-turn-process-rail')?.textContent?.includes('接下来我再查看日志'))
  }
  start('recovered', true)
  const multi = await mount(view())
  const refresh = async () => act(async () => multi.root.render(view()))
  assertProcessOnly()
  tool('mt-2')
  await refresh()
  assertProcessOnly()
  emit('message_delta', { text: '最终根因：revision 已被压缩。' })
  await refresh()
  assertProcessOnly()
  emit('done')
  await refresh()
  assert.ok(q('.zw-turn-answer-head')?.textContent?.includes('结论与建议'))
  assert.ok(q('[data-conclusion="true"]')?.textContent?.includes('最终根因'))
  assert.equal(q('.zw-turn-process-rail')?.textContent?.includes('最终根因'), false)
  const recovered = q('.zw-turn-process-toggle')!
  assert.ok(recovered.textContent?.includes('已完成排查'), '单次工具失败不等于回合中断')
  assert.equal(runtime().messages.at(-1)?.tools[0].status, 'error')
  await flush(1100)
  assert.equal(recovered.getAttribute('aria-expanded'), 'false')
  multi.unmount()

  for (const terminal of ['error', 'quota_exhausted', 'max_turns_paused', 'stopped']) {
    useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => ({ ...prev, messages: [] }))
    start(terminal)
    const interrupted = await mount(view())
    const toggle = q('.zw-turn-process-toggle')!
    await click(toggle)
    assert.equal(toggle.getAttribute('aria-expanded'), 'false')
    emit(terminal, { message: '中断', max_turns: 10 })
    await act(async () => interrupted.root.render(view()))
    assertProcessOnly()
    assert.equal(toggle.getAttribute('aria-expanded'), 'true', terminal)
    assert.equal(q('.zw-turn-process-group .cds-grid-collapse')?.getAttribute('data-open'), 'true')
    assert.doesNotMatch(toggle.textContent ?? '', /已完成排查|自动收起/)
    interrupted.unmount()
  }
})

test('HUD-7: SplitWorkbench 支持 APG 键盘调节及 storageKey 动态切换无卸载同步', async () => {
  const { SplitWorkbench } = await import('../../src/components/cds/SplitWorkbench.tsx')
  localStorage.removeItem('test_inspector_ratio')
  localStorage.removeItem('test_preview_ratio')
  localStorage.setItem('test_preview_ratio', '0.4800')
  let openState = true
  let leftMounts = 0

  function LeftProbe() {
    useState(() => {
      leftMounts++
      return leftMounts
    })
    return <div data-left-probe="true">Left</div>
  }

  function DynamicSplitHarness() {
    const [mode, setMode] = useState<'inspector' | 'preview'>('inspector')
    return (
      <div>
        <button type="button" data-switch-mode onClick={() => setMode((v) => (v === 'inspector' ? 'preview' : 'inspector'))}>
          switch
        </button>
        <SplitWorkbench
          storageKey={mode === 'inspector' ? 'test_inspector_ratio' : 'test_preview_ratio'}
          defaultRightRatio={mode === 'inspector' ? 0.26 : 0.44}
          rightOpen
          onRightOpenChange={(next) => {
            openState = next
          }}
          leftPane={<LeftProbe />}
          rightPane={<div>Right</div>}
        />
      </div>
    )
  }

  const m = await mount(<DynamicSplitHarness />)
  await flush(20)
  const sep = q('[role="separator"]') as HTMLElement
  const inspectorEl = q('[data-cds="SplitInspector"]') as HTMLElement
  assert.ok(sep)
  assert.ok(inspectorEl)
  assert.equal(inspectorEl.style.flexShrink, '0', 'SplitInspector 必须锁定 flexShrink: 0 避免被 flex 挤压')
  assert.equal(inspectorEl.style.minWidth, '280px', 'SplitInspector 尊重 minRightWidth=280px')
  assert.equal(sep.getAttribute('tabindex'), '0')
  assert.equal(sep.getAttribute('aria-valuenow'), '26')
  assert.equal(sep.getAttribute('aria-valuemin'), '20')
  assert.equal(sep.getAttribute('aria-valuemax'), '72')
  await key(sep, 'ArrowLeft')
  assert.equal(sep.getAttribute('aria-valuenow'), '30')

  await key(sep, 'ArrowRight')
  assert.equal(sep.getAttribute('aria-valuenow'), '26')
  assert.equal(localStorage.getItem('test_inspector_ratio'), '0.2600')
  await key(sep, 'ArrowLeft')
  assert.equal(sep.getAttribute('aria-valuenow'), '30')

  // 切换 storageKey -> 同步加载 test_preview_ratio (48%) 且不卸载 leftPane
  await click(q('button[data-switch-mode]'))
  assert.equal(sep.getAttribute('aria-valuenow'), '48')
  assert.equal(leftMounts, 1, '切换 storageKey 不卸载 leftPane')

  // 切回 test_inspector_ratio -> 恢复先前按键持久化的 30%
  await click(q('button[data-switch-mode]'))
  assert.equal(sep.getAttribute('aria-valuenow'), '30')
  assert.equal(leftMounts, 1)

  // 拖拽中切换 storageKey：保持用户实时拖拽值不被覆盖，拖拽结束后再加载新 storageKey 的比例
  const wb = q('[data-cds="SplitWorkbench"]') as HTMLElement
  wb.getBoundingClientRect = () =>
    ({ left: 0, top: 0, right: 1000, bottom: 800, width: 1000, height: 800, x: 0, y: 0, toJSON: () => ({}) }) as DOMRect
  ;(sep as HTMLElement & { setPointerCapture: (id: number) => void }).setPointerCapture = () => {}
  ;(sep as HTMLElement & { releasePointerCapture: (id: number) => void }).releasePointerCapture = () => {}

  const PointerCtor = typeof PointerEvent !== 'undefined' ? PointerEvent : MouseEvent
  await act(async () => {
    sep.dispatchEvent(new PointerCtor('pointerdown', { bubbles: true, button: 0, clientX: 700, clientY: 200 }))
  })
  await act(async () => {
    sep.dispatchEvent(new PointerCtor('pointermove', { bubbles: true, button: 0, clientX: 650, clientY: 200 }))
  })
  assert.equal(sep.getAttribute('aria-valuenow'), '35', '拖拽中更新至 35%')

  // 拖拽进行中后台切换 storageKey -> 不得覆盖用户正在拖拽的 35%
  await click(q('button[data-switch-mode]'))
  assert.equal(sep.getAttribute('aria-valuenow'), '35', '拖拽进行中切换 storageKey 暂缓覆盖比例')

  // 释放指针后：旧 key 持久化 35%，随后加载新 key (test_preview_ratio) 的 48%
  await act(async () => {
    sep.dispatchEvent(new PointerCtor('pointerup', { bubbles: true, button: 0, clientX: 650, clientY: 200 }))
  })
  assert.equal(localStorage.getItem('test_inspector_ratio'), '0.3500')
  assert.equal(sep.getAttribute('aria-valuenow'), '48', '拖拽结束后加载新 storageKey 对应比例')
  assert.equal(leftMounts, 1, '全过程不卸载 leftPane')

  await key(sep, 'Enter')
  assert.equal(openState, false)
  m.unmount()
  localStorage.removeItem('test_inspector_ratio')
  localStorage.removeItem('test_preview_ratio')

  // 回归防护：ZhiweiWorkspace 必须将 stageAreaRef 挂在 ArtifactsSplitPaneResizer 外层，
  // 防止打开停靠右栏压缩 leftPane 触发 ResizeObserver -> stageWidth < 1040 的振荡反馈环。
  const wsSrc = readFileSync(
    new URL('../../src/features/zhiwei/ZhiweiWorkspace.tsx', import.meta.url),
    'utf8',
  )
  const refIdx = wsSrc.indexOf('ref={stageAreaRef}')
  const resizerIdx = wsSrc.indexOf('<ArtifactsSplitPaneResizer')
  assert.ok(refIdx !== -1 && resizerIdx !== -1 && refIdx < resizerIdx, 'stageAreaRef 必须位于 ArtifactsSplitPaneResizer 外层容器上')
  assert.ok(
    !wsSrc.slice(resizerIdx).includes('ref={stageAreaRef}'),
    'stageAreaRef 不得挂在 ArtifactsSplitPaneResizer 内部的 leftPane 上',
  )
})

test('HUD-8: TurnTodoStrip 瑞士遥测时间轴四态、无删除线、实时工具副文、推断标签与超7步自动折叠', async () => {
  // 1. 流式三态：completed（无 line-through）+ active 焦点卡 + activeToolLabel + pending 空心编号圆
  const m1 = await mount(
    <TurnTodoStrip
      todos={[
        { content: '拉取 Pod 异常事件', status: 'completed' },
        { content: '分析 OOM 日志', status: 'in_progress', activeForm: '正在分析 OOM 日志' },
        { content: '输出处置建议', status: 'pending' },
      ]}
      todoSource="legacy_task"
      streaming
      open
      completedCount={1}
      activeToolLabel="查询 prod 命名空间 Pod 日志"
      onToggleOpen={() => {}}
    />,
  )

  const strip1 = q('[data-cds="TurnTodoStrip"]') as HTMLElement
  assert.ok(strip1)
  assert.ok(strip1.textContent?.includes('正在推进诊断步骤'))
  assert.ok(strip1.textContent?.includes('推断'), 'legacy_task 显示推断徽标')
  assert.equal(strip1.innerHTML.includes('line-through'), false, '完成态严禁使用删除线')
  assert.ok(q('[data-todo-step="completed"]'))
  assert.ok(q('[data-todo-step="active"]')?.textContent?.includes('正在分析 OOM 日志'))
  assert.equal(q('[data-cds="TurnTodoActiveTool"]')?.textContent, '查询 prod 命名空间 Pod 日志')
  assert.ok(q('[data-todo-step="pending"]')?.textContent?.includes('3'))
  m1.unmount()
  cleanupDom()

  // 2. 中断态（in_progress && !streaming）：任务已暂停 + 警告点 + 未完成角标
  const m2 = await mount(
    <TurnTodoStrip
      todos={[
        { content: '检查节点水位', status: 'completed' },
        { content: '采集内存转储', status: 'in_progress' },
      ]}
      todoSource="todo_write"
      streaming={false}
      open
      completedCount={1}
      onToggleOpen={() => {}}
    />,
  )
  const strip2 = q('[data-cds="TurnTodoStrip"]') as HTMLElement
  assert.ok(strip2.textContent?.includes('任务已暂停'))
  assert.equal(strip2.textContent?.includes('推断'), false, 'todo_write 不显示推断徽标')
  const interrupted = q('[data-todo-step="interrupted"]') as HTMLElement
  assert.ok(interrupted)
  assert.ok(interrupted.textContent?.includes('未完成'))
  assert.ok(interrupted.querySelector('[data-cds="StatusDot"][data-kind="warning"]'))
  m2.unmount()
  cleanupDom()

  // 3. 长列表自动折叠（>7 项且 >=4 项已完成）：折叠最早完成步骤为「已完成前 N 步」，保留至少 1 项近期完成 + 进行中 + 待办
  const longTodos = [
    { content: '步骤 1', status: 'completed' as const },
    { content: '步骤 2', status: 'completed' as const },
    { content: '步骤 3', status: 'completed' as const },
    { content: '步骤 4', status: 'completed' as const },
    { content: '步骤 5', status: 'completed' as const },
    { content: '步骤 6', status: 'in_progress' as const, activeForm: '正在执行步骤 6' },
    { content: '步骤 7', status: 'pending' as const },
    { content: '步骤 8', status: 'pending' as const },
  ]
  const m3 = await mount(
    <TurnTodoStrip
      todos={longTodos}
      todoSource="todo_write"
      streaming
      open
      completedCount={5}
      onToggleOpen={() => {}}
    />,
  )
  const foldedRow = q('[data-cds="TurnTodoFoldedRow"]') as HTMLElement
  assert.ok(foldedRow, '超过 7 步且完成 >= 4 步时自动折叠最早已完成项')
  assert.ok(foldedRow.textContent?.includes('已完成前 4 步'))
  // 步骤 5（最近完成）+ 6 + 7 + 8 均可见，共 4 行可见步骤
  assert.equal(qa('[data-todo-step]').length, 4)
  assert.ok(document.body.textContent?.includes('步骤 5'))

  // 点击展开后全部 8 步可见，并可再次收起
  await click(foldedRow.querySelector('button')!)
  assert.equal(qa('[data-todo-step]').length, 8)
  const collapseBtn = qa('button').find((b) => b.textContent?.includes('收起已完成的前 4 步'))
  assert.ok(collapseBtn)
  await click(collapseBtn)
  assert.equal(qa('[data-todo-step]').length, 4)
  m3.unmount()
})
