// 方案 B：顶栏 3 态胶囊（3 级标题让位样式）、··· 工具菜单与输入框上方单行运行态条渲染验收。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import './heavy-module-stubs.ts'
import { cleanupDom, click, flush, mount, q, qa } from './harness.tsx'
import { resolveLiveFocusSummary } from '../../src/features/zhiwei/zhiweiHudModel.ts'
import type { ClassifiedOutputFile } from '../../src/features/zhiwei/zhiweiHudModel.ts'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})

const { ZhiweiHeader } = await import('../../src/features/zhiwei/ZhiweiHeader.tsx')
const { ZhiweiHeaderCapsule, ZhiweiLiveRunStrip } = await import('../../src/features/zhiwei/ZhiweiStatusPreview.tsx')

afterEach(cleanupDom)

const output: ClassifiedOutputFile = {
  path: 'hello.md', size: 6, mtime: 1700000001000, mtimeMs: 1700000001000, streaming: false, isLatest: true,
  turnChange: 'created', isDeliverable: true, canAutoPopPreview: true, autoPopPriority: 90, category: 'markdown',
  typeBadge: 'MD', versionKey: '1700000001000:6:disk', unread: true,
}

test('zhiwei-chat.css 定义方案 B 顶栏胶囊、3 级让位规则与底部运行态条，并清理旧悬浮状态卡规则', () => {
  const css = readFileSync(new URL('../../src/styles/zhiwei-chat.css', import.meta.url), 'utf8')
  assert.match(css, /\.zw-header-capsule\s*\{/)
  assert.match(css, /\.zw-live-strip\s*\{/)
  for (const rule of css.matchAll(/\.zw-(?:header-capsule|live-strip)[^{]*\{([^}]*)\}/g)) {
    assert.doesNotMatch(rule[1], /transition(?:-property)?\s*:[^;]*(?:color|shadow|all)\b/)
  }
  const preview = readFileSync(new URL('../../src/features/zhiwei/ZhiweiStatusPreview.tsx', import.meta.url), 'utf8')
  assert.doesNotMatch(preview, /\btransition-(?:colors|shadow|all)\b/)
  assert.match(css, /\[data-cds='ZhiweiHeader'\]\[data-lvl='1'\]\s+\.zw-cap-extra/)
  assert.match(css, /\[data-cds='ZhiweiHeader'\]\[data-lvl='2'\]\s+\.zw-cap-head/)
  assert.doesNotMatch(css, /\.zw-floating-pill\s*\{/)
  assert.doesNotMatch(css, /\.zw-status-card-extras\s*\{/)
})

test('ZhiweiHeader 收敛次要工具至 ··· 菜单，并在停靠前后切换顶栏胶囊形态', async () => {
  const summary = resolveLiveFocusSummary({
    streaming: true,
    todos: [{ content: '拉取日志', status: 'completed' }, { content: '定位 OOM', status: 'in_progress' }],
    subagents: { a: { id: 'a', name: 'log-probe', status: 'running', startedAt: 1 } },
    timeline: [],
    liveWrite: null,
    outputs: [output],
  })
  const commonProps = {
    sessionId: 'sess-b1',
    session: { id: 'sess-b1', title: 'payment-api 在 prod 频繁 OOM 的根因排查', sdk_session_id: 'pi:1' },
    cluster: 'prod-cluster',
    modelLocked: false,
    pinnedModel: null,
    providers: [],
    showSidebarOpenBtn: false,
    hasCapsuleSignal: true,
    preview: {
      streaming: true,
      canDock: true,
      isCompactViewport: false,
      stageWidth: 1400,
      splitSessionActive: false,
      summary,
      todos: [{ content: '拉取日志', status: 'completed' as const }, { content: '定位 OOM', status: 'in_progress' as const }],
      subagents: { a: { id: 'a', name: 'log-probe', status: 'running' as const, startedAt: 1 } },
      outputs: [output],
      connectors: [{ id: 'k8s', label: 'Kubernetes 集群', iconKind: 'k8s' as const, count: 2 }],
      onOpenInspector: () => {},
      onSelectArtifact: () => {},
    },
    splitActive: true,
    canSplit: true,
    activeWatchCount: 2,
    onOpenSidebar: () => {},
    onNewSession: () => {},
    onOpenSchedules: () => {},
    onToggleSplit: () => {},
    onToggleRight: () => {},
    onOpenShortcuts: () => {},
  }

  const m = await mount(<ZhiweiHeader {...commonProps} hasUnseenContent hudMode="floating-pill" />)
  const titleHeading = q('h1')!
  assert.doesNotMatch(titleHeading.className, /max-w-\[360px\]/, '释放标题硬宽度上限')

  const cap = q('[data-cds="ZhiweiHeaderCapsule"]')!
  assert.equal(cap.getAttribute('data-docked'), 'false')
  assert.ok(cap.querySelector('.zw-cap-head'), '未停靠态显示标题')
  assert.ok(cap.querySelector('.zw-cap-extra'), '未停靠态显示次要计数')
  assert.match(cap.textContent ?? '', /1\/2/)
  assert.match(cap.textContent ?? '', /1 个子代理运行中/)
  assert.match(cap.textContent ?? '', /1 个新产物/)
  assert.equal(cap.querySelectorAll('[data-cds="HeaderUnreadBadge"]').length, 1, '未读产物与未看态不重复渲染两个圆点')

  // 展开 ··· 更多工具菜单，确认收敛了 5 项次要工具
  await click(q('[data-cds="ZhiweiMoreToolsTrigger"]'))
  await flush(20)
  const items = qa('[role="menuitem"]').map((el) => el.textContent ?? '')
  assert.ok(items.some((t) => t.includes('会话分支树')))
  assert.ok(items.some((t) => t.includes('工作区检查点')))
  assert.ok(items.some((t) => t.includes('有界盯盘') && t.includes('2')))
  assert.ok(items.some((t) => t.includes('关闭双栏对照')))
  assert.ok(items.some((t) => t.includes('快捷键速览')))
  m.unmount()
  cleanupDom()

  // 停靠态隐藏标题与次要计数，保留进度与高亮
  await mount(<ZhiweiHeader {...commonProps} hudMode="floating-card" />)
  const dockedCap = q('[data-cds="ZhiweiHeaderCapsule"]')!
  assert.equal(dockedCap.getAttribute('data-docked'), 'true')
  assert.equal(dockedCap.getAttribute('aria-pressed'), 'true')
  assert.ok(!dockedCap.querySelector('.zw-cap-head'), '停靠态隐藏标题')
  assert.ok(!dockedCap.querySelector('.zw-cap-extra'), '停靠态隐藏次要计数')
  assert.match(dockedCap.textContent ?? '', /1\/2/)
})

test('窄舞台无信号图标使用速查浮层，选取历史产物后关闭浮层', async () => {
  const picked: string[] = []
  const outputs = [{ ...output, turnChange: 'existing' as const, unread: false }]
  const summary = resolveLiveFocusSummary({
    streaming: false, todos: [], subagents: {}, timeline: [], liveWrite: null, outputs,
  })
  await mount(
    <ZhiweiHeaderCapsule
      hasSignal={false}
      hasUnseenContent={false}
      rightDocked={false}
      onToggleRight={() => assert.fail('窄舞台不得切换停靠')}
      preview={{
        summary, streaming: false, todos: [], subagents: {}, outputs, connectors: [],
        canDock: false, isCompactViewport: false, stageWidth: 1008, splitSessionActive: false,
        onOpenInspector: () => assert.fail('窄舞台不得直接打开抽屉'),
        onSelectArtifact: (path) => picked.push(path),
      }}
    />,
  )
  const trigger = q('[data-cds="ZhiweiHeaderCapsule"]')!
  await click(trigger)
  await flush(20)
  assert.equal(trigger.getAttribute('aria-expanded'), 'true')
  await click(q('[data-cds="ZhiweiStatusPreview"] button[title="预览 hello.md"]'))
  await flush(20)
  assert.deepEqual(picked, ['hello.md'])
  assert.equal(trigger.getAttribute('aria-expanded'), 'false')
})

test('ZhiweiLiveRunStrip 点击向上展开共用速查浮层并支持窄舞台提示与快速预览', async () => {
  const picked: string[] = []
  let pinned = 0
  const summary = resolveLiveFocusSummary({
    streaming: true,
    todos: [{ content: '拉取日志', status: 'completed' }, { content: '写报告', status: 'in_progress' }],
    subagents: {},
    timeline: [],
    liveWrite: null,
    outputs: [output],
  })
  const m = await mount(
    <ZhiweiLiveRunStrip
      summary={summary}
      streaming
      todos={[{ content: '拉取日志', status: 'completed' }, { content: '写报告', status: 'in_progress' }]}
      subagents={{}}
      outputs={[output]}
      connectors={[]}
      canDock={false}
      isCompactViewport={false}
      stageWidth={1008}
      splitSessionActive={false}
      pillHintPath="hello.md"
      onOpenInspector={() => { pinned++ }}
      onSelectArtifact={(p) => picked.push(p)}
    />,
  )
  await click(q('button[title="预览 hello.md"]'))
  assert.deepEqual(picked, ['hello.md'])
  assert.equal(pinned, 0)

  await click(q('[data-cds="ZhiweiLiveRunStripTrigger"]'))
  await flush(20)
  const preview = q('[data-cds="ZhiweiStatusPreview"]')!
  assert.match(preview.textContent ?? '', /舞台 1008px，不足 1040px，以浮层查看/)
  assert.match(preview.textContent ?? '', /hello\.md/)
  m.unmount()
})
