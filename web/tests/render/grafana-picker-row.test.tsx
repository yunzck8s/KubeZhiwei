// RV-2 S4：大盘选择器的行里，「选择」按钮内部不能有块级 <div>（button 只允许 phrasing content）；标题与来源两行仍上下排。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, click, mount, qa } from './harness.tsx'
import { PickerRow } from '../../src/views/grafana/GrafanaToolbar.tsx'
import type { GrafanaDashboardSummary } from '../../src/api/grafana.ts'

afterEach(() => cleanupDom())

const item = { uid: 'u1', title: 'Node Exporter 全景', folderTitle: '基础设施', sceneHints: ['node'] } as unknown as GrafanaDashboardSummary

test('S4：选择按钮内没有 div；点标题只选中一次，点星标只切换收藏', async () => {
  let selected = 0
  let starred = 0
  await mount(<PickerRow item={item} active={false} starred={false} onSelect={() => selected++} onToggleStar={() => starred++} />)
  const [pick, star] = qa('button') as HTMLButtonElement[]
  assert.equal(pick.querySelectorAll('div').length, 0, '按钮里不能放块级 div')
  assert.match(pick.textContent ?? '', /Node Exporter 全景/)
  assert.match(pick.textContent ?? '', /基础设施/)
  assert.equal((pick.firstElementChild as HTMLElement).style.display, 'block', '标题仍独占一行')
  await click(pick)
  assert.equal(selected, 1)
  await click(star)
  assert.equal(starred, 1)
  assert.equal(selected, 1)
})
