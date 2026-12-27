import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import './heavy-module-stubs.ts'
import { cleanupDom, click, flush, mount, q, qa } from './harness.tsx'
import { ArtifactPreviewHeader, type ArtifactPreviewHeaderProps } from '../../src/components/ai/ArtifactPreviewHeader.tsx'

afterEach(cleanupDom)

const noop = () => {}
const props: ArtifactPreviewHeaderProps = {
  filePath: 'reports/diagnosis.md',
  isLiveStreamingCurrent: true,
  liveLineCount: 126,
  showModeToggle: true,
  mode: 'preview',
  editing: false,
  editTab: 'edit',
  savingEdit: false,
  canEdit: false,
  fullscreen: false,
  onModeChange: noop,
  onEditTabChange: noop,
  onStartEdit: noop,
  onSaveEdit: noop,
  onCancelEdit: noop,
  onBack: noop,
  onDownload: noop,
  onRefresh: noop,
  onCopyPath: noop,
  onToggleFullscreen: noop,
  onClose: noop,
}

test('预览顶栏按栏宽收起辅助文字，保留返回、文件名、写入详情和源码切换', async () => {
  const changes: string[] = []
  await mount(<ArtifactPreviewHeader {...props} onModeChange={(mode) => changes.push(mode)} />)
  const bar = q('[data-cds="ArtifactPreviewHeader"]')
  assert.ok(bar?.classList.contains('@container'))
  assert.equal(q('span[title="reports/diagnosis.md"]')?.textContent, 'diagnosis.md')
  assert.ok(q('button[aria-label="返回态势"]'))
  assert.ok(q('[title="写入中 · 126 行"]'))
  assert.ok(q('button[aria-label="下载文件"]:disabled'))
  await click(qa('[role="tab"]')[1])
  assert.deepEqual(changes, ['source'])
})

test('更多操作菜单提供加宽和还原，分别触发分栏控制回调', async () => {
  const widths: boolean[] = []
  for (const expanded of [false, true]) {
    const m = await mount(
      <ArtifactPreviewHeader
        {...props}
        expanded={expanded}
        onToggleExpand={() => widths.push(!expanded)}
      />,
    )
    await click(q('button[aria-label="更多操作"]'))
    await flush(30)
    const label = expanded ? '还原' : '加宽'
    const item = qa('[data-slot="dropdown-menu-item"]').find((el) => el.textContent === label)
    assert.ok(item)
    await click(item)
    m.unmount()
  }
  assert.deepEqual(widths, [true, false])
})
