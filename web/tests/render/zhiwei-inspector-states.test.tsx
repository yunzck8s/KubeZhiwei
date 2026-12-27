import assert from 'node:assert/strict'
import test, { afterEach } from 'node:test'
import './heavy-module-stubs.ts'
import { cleanupDom, click, key, mount, q, qa } from './harness.tsx'
import type { PanelData } from '../../src/components/ai/PanelSections.tsx'
import { ZhiweiInspectorPanel } from '../../src/features/zhiwei/ZhiweiInspectorPanel.tsx'
import { classifyTurnOutputs } from '../../src/features/zhiwei/zhiweiHudModel.ts'

afterEach(cleanupDom)

function panel(...statuses: PanelData['todos'][number]['status'][]): PanelData {
  return {
    streaming: false,
    todos: statuses.map((status, i) => ({ status, content: `步骤 ${i + 1}` })),
    timeline: [],
    outputs: [],
    connectors: [],
    refs: [{ path: 'trace.log', kind: '读取', clickable: true }],
  }
}

const mixed = panel(
  'pending', 'completed', 'completed', 'pending', 'completed', 'completed', 'pending', 'pending',
)

function inspector(data: PanelData) {
  return (
    <ZhiweiInspectorPanel
      panelData={data}
      streaming={data.streaming}
      todos={data.todos}
      subagents={{ a: { id: 'a', name: '子代理', startedAt: 0, status: 'done' } }}
      outputs={classifyTurnOutputs({
        outputs: Array.from({ length: 5 }, (_, i) => ({ path: `file${i + 1}.md` })),
        baseline: null,
        currentTurnWritePaths: new Set(),
        seenVersions: {},
      })}
      liveWrite={null}
      onClose={() => {}}
      onSelectArtifact={() => {}}
      onDownloadArtifact={() => {}}
    />
  )
}

test('乱序完成时仅折叠已完成项，不能暗示待办的第一步已经完成', async () => {
  await mount(inspector(mixed))
  const fold = q('[data-cds="TurnTodoFoldedRow"] button')
  assert.ok(fold)
  assert.doesNotMatch(fold.textContent!, /前/)
  assert.match(fold.textContent!, /3 步/)
  assert.match(q('[data-todo-step="pending"]')!.textContent!, /步骤 1/)
  assert.equal(qa('[data-todo-step="completed"]').length, 1)
  ;(fold as HTMLButtonElement).focus()
  await click(fold)
  assert.equal(document.activeElement, fold)
  assert.equal(qa('[data-todo-step]').length, 8)
  assert.doesNotMatch(q('[data-cds="TurnTodoStrip"]')!.textContent!, /前 3 步/)
})

test('收起时隔离时间轴、子代理、引用和历史产物，展开后恢复交互', async () => {
  await mount(inspector(mixed))
  const todo = q('[data-cds="TurnTodoStrip"] > button')!
  await click(todo)
  for (const scope of ['TurnTodoStrip', 'ZhiweiHudSubagentLanes', 'InspectorContextBar']) {
    const el = q(`[data-cds="${scope}"]`)!
    const area = el.querySelector('.cds-grid-collapse')!
    assert.equal(area.hasAttribute('inert'), true, scope)
    await click(el.querySelector('button[aria-expanded]'))
    assert.equal(area.hasAttribute('inert'), false, scope)
  }
  await key(qa('[role="tab"]')[0], 'ArrowRight')
  const history = q('section[aria-label="历史产物"]')!
  const fifth = history.querySelector('[aria-label="下载 file5.md"]')!
  assert.ok(fifth.closest('[inert]'))
  await click(history.querySelector('button[aria-expanded]'))
  assert.equal(fifth.closest('[inert]'), null)
  await click(history.querySelector('button[aria-expanded]'))
  assert.ok(fifth.closest('[inert]'))
})

test('Tab 顺序从选中页签直达可聚焦的内容区，产物与子代理使用浅色卡片悬停样式', async () => {
  await mount(inspector(mixed))
  assert.ok(q('[data-cds="ZhiweiHudSubagentLanes"] .cds-card-interactive'))
  for (const tab of qa('[role="tab"]')) {
    await click(tab)
    const items = qa('button, [tabindex]').filter(
      (el) => (el as HTMLElement).tabIndex >= 0 && !el.closest('[hidden], [inert]'),
    )
    assert.equal(items[items.indexOf(tab) + 1]?.id, tab.getAttribute('aria-controls'))
  }
  assert.ok(q('[data-cds="InspectorArtifactCard"].cds-card-interactive'))
})
