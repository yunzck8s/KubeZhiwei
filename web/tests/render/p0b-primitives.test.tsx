import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, click, flush, mount, q, qa } from './harness.tsx'
import { DataTable } from '../../src/components/ui/data-table.tsx'
import { CountBadge } from '../../src/components/ui/badge.tsx'
import { Timeline } from '../../src/components/ui/timeline.tsx'
import { List, ListItem } from '../../src/components/ui/list.tsx'

// R4-P0b 新增 / 扩展的原语：CountBadge（size / color / title / offset）、Timeline、List、DataTable 行高两档。

afterEach(() => cleanupDom())
// ───────── CountBadge ─────────
test('R4-P0b CountBadge: size / color / title / offset', async () => {
  const m = await mount(
    <div>
      <CountBadge count={7} size="small" offset={[-6, 0]} title="7 项">
        <span>tab</span>
      </CountBadge>
      <CountBadge count={3} color="rgb(1, 2, 3)">
        <span>tab2</span>
      </CountBadge>
      <CountBadge count={0} showZero size="small" color="red" />
      <CountBadge count={5} offset={[4, 2]}>
        <span>tab3</span>
      </CountBadge>
    </div>,
  )
  await flush()
  const marks = qa('[data-slot="count-badge"]') as HTMLElement[]
  assert.equal(marks.length, 4)
  const [small, colored, inlineZero, shifted] = marks
  assert.equal(small.getAttribute('title'), '7 项')
  assert.match(small.getAttribute('style') ?? '', /height:\s*16px/)
  assert.match(small.getAttribute('style') ?? '', /min-width:\s*16px/)
  assert.match(small.getAttribute('style') ?? '', /translate:\s*calc\(50% \+ -6px\) calc\(-50% \+ 0px\)/, 'offset adds to the default 50% / -50% corner')
  assert.doesNotMatch(small.getAttribute('class') ?? '', /h-\[var\(--cds-h-control-nested\)\]/, 'small replaces the default height')
  assert.match(colored.getAttribute('style') ?? '', /background:\s*rgb\(1, 2, 3\)/)
  assert.doesNotMatch(colored.getAttribute('style') ?? '', /height/, 'default size keeps the class height')
  assert.equal(inlineZero.textContent, '0', 'showZero renders 0 inline (no children)')
  assert.match(inlineZero.getAttribute('style') ?? '', /background:\s*red/)
  assert.doesNotMatch(inlineZero.getAttribute('class') ?? '', /absolute/, 'no children: inline, not positioned')
  assert.match(shifted.getAttribute('style') ?? '', /translate:\s*calc\(50% \+ 4px\) calc\(-50% \+ 2px\)/)
  m.unmount()
})

// 审查 B-5 / B-6：红点不随 size 变大；带 title 的红点能被读屏读到，不带的仍对读屏隐藏
test('R4-P0b CountBadge dot: size="small" does not grow the dot; a titled dot is an img with a label, an untitled one is aria-hidden', async () => {
  const m = await mount(
    <div>
      <CountBadge dot size="small" title="有未读">
        <span>a</span>
      </CountBadge>
      <CountBadge dot>
        <span>b</span>
      </CountBadge>
    </div>,
  )
  await flush()
  const [titled, plain] = qa('[data-slot="count-badge"]') as HTMLElement[]
  assert.doesNotMatch(titled.getAttribute('style') ?? '', /height|min-width/, 'dot keeps its 6px class size')
  assert.equal(titled.getAttribute('role'), 'img')
  assert.equal(titled.getAttribute('aria-label'), '有未读')
  assert.equal(titled.getAttribute('aria-hidden'), null)
  assert.equal(plain.getAttribute('aria-hidden'), 'true')
  assert.equal(plain.getAttribute('role'), null)
  m.unmount()
})

// ───────── Timeline / List ─────────
test('R4-P0b Timeline: one item per entry, dot color, custom dot, connector on all but the last', async () => {
  const m = await mount(
    <Timeline
      items={[
        { color: 'rgb(9, 9, 9)', children: <b>第一条</b> },
        { dot: <i data-testid="custom-dot" />, children: <b>第二条</b> },
        { children: <b>第三条</b> },
      ]}
    />,
  )
  await flush()
  const items = qa('[data-slot="timeline-item"]')
  assert.equal(items.length, 3)
  assert.deepEqual(items.map((li) => li.querySelector('[data-slot="timeline-content"]')?.textContent), ['第一条', '第二条', '第三条'])
  assert.equal(qa('[data-slot="timeline-line"]').length, 2, 'no connector under the last item')
  assert.match((items[0].querySelector('[data-slot="timeline-dot"]') as HTMLElement).getAttribute('style') ?? '', /background:\s*rgb\(9, 9, 9\)/)
  assert.ok(items[1].querySelector('[data-testid="custom-dot"]'), 'custom dot replaces the default one')
  assert.match((items[2].querySelector('[data-slot="timeline-dot"]') as HTMLElement).getAttribute('style') ?? '', /var\(--cds-interact\)/, 'default color')
  assert.equal(q('ol[data-slot="timeline"]')?.tagName, 'OL')
  m.unmount()
})

test('R4-P0b List: renders items with actions, falls back to emptyText', async () => {
  const fired: string[] = []
  const m = await mount(
    <div>
      <List
        dataSource={['a', 'b']}
        rowKey={(x) => x}
        renderItem={(x) => (
          <ListItem actions={x === 'a' ? <button type="button" onClick={() => fired.push(x)}>删除</button> : undefined}>
            <span>项 {x}</span>
          </ListItem>
        )}
      />
      <div data-testid="empty">
        <List dataSource={[]} renderItem={() => null} emptyText="暂无通知地址" />
      </div>
    </div>,
  )
  await flush()
  const lis = qa('ul[data-slot="list"] > li[data-slot="list-item"]')
  assert.deepEqual(lis.map((li) => li.textContent), ['项 a删除', '项 b'])
  assert.equal(qa('[data-slot="list-item-actions"]').length, 1, 'actions only where given')
  await click(lis[0].querySelector('button'))
  assert.deepEqual(fired, ['a'])
  assert.equal(q('[data-testid="empty"] [data-slot="list-empty"]')?.textContent, '暂无通知地址')
  assert.equal(q('[data-testid="empty"] ul'), null, 'no <ul> for an empty list')
  m.unmount()
})

// ───────── DataTable 行高两档 ─────────
test('R4-P0b DataTable: data / expand / select cells share one vertical padding tier, controls sit in a 1lh box (rows keep one height)', async () => {
  const data = [{ id: 'a', v: '1' }, { id: 'b', v: '2' }]
  const cols = [{ key: 'v', title: '值', dataIndex: 'v' }]
  for (const [size, token] of [['middle', '--cds-table-pad-y'], ['small', '--cds-table-pad-y-sm']] as const) {
    const m = await mount(
      <DataTable<{ id: string; v: string }>
        size={size}
        rowKey="id"
        data={data}
        columns={cols}
        pagination={false}
        rowSelection={{ selectedRowKeys: [], onChange: () => {} }}
        expandable={{ expandedRowRender: () => <i /> }}
      />,
    )
    await flush()
    const bodyRows = qa('tbody tr')
    assert.equal(bodyRows.length, 2)
    for (const tr of bodyRows) {
      const cells = [...tr.children]
      assert.equal(cells.length, 3, 'expand + select + data')
      for (const td of cells) assert.ok(td.className.split(/\s+/).includes(`py-[var(${token})]`), `${size}: every body cell uses ${token} (got "${td.className}")`)
      assert.ok(cells[0].querySelector('.h-\\[1lh\\] > [data-slot="data-table-expand"]'), 'expand button is inside the 1lh box')
      assert.ok(cells[1].querySelector('.h-\\[1lh\\] [role="checkbox"], .h-\\[1lh\\] button'), 'checkbox is inside the 1lh box')
    }
    m.unmount()
    cleanupDom()
  }
})

// R4-B1a 合并 Y3：Mono（等宽字体行内元素）与复制触发器不再把行撑到 46 / 37（浏览器实测 45 / 35，见交接）；jsdom 量不了布局，钉住数据格上的类
test('R4-B1a DataTable data cells top-align Mono and pin the copy trigger to one text line', async () => {
  const m = await mount(
    <DataTable<{ id: string; v: string }>
      rowKey="id"
      data={[{ id: 'a', v: '1' }]}
      columns={[{ key: 'v', title: '值', dataIndex: 'v' }]}
      pagination={false}
    />,
  )
  await flush()
  const td = q('tbody tr td')
  assert.ok(td, 'data cell rendered')
  const cls = td.className.split(/\s+/)
  for (const c of ['[&_.tabular-nums]:align-top', '[&_.cds-copy-trigger]:h-[1lh]', '[&_.cds-copy-trigger]:align-top']) assert.ok(cls.includes(c), `data cell has ${c} (got "${td.className}")`)
  m.unmount()
  cleanupDom()
})
