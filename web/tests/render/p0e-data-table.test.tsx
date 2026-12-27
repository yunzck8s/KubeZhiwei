// R4-P0e B 组：DataTable 整个表头单元格可点击排序（键盘可达、aria-sort 正确）；受控展开 expandedRowKeys / onExpandedRowsChange / showExpandColumn。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { act, cleanupDom, click, flush, mount, q, qa } from './harness.tsx'
import { DataTable, type DataTableChange } from '../../src/components/ui/data-table.tsx'
import type { DataColumn } from '../../src/components/ui/data-table-model.ts'

afterEach(() => cleanupDom())

interface Row {
  id: string
  name: string
  n: number
}
const DATA: Row[] = [
  { id: 'a', name: 'alpha', n: 2 },
  { id: 'b', name: 'beta', n: 1 },
]
const COLS: DataColumn<Row>[] = [
  { key: 'name', title: '名称', dataIndex: 'name', sorter: true },
  { key: 'n', title: '数量', dataIndex: 'n', sorter: true, filters: [{ text: '大于 1', value: 1 }], onFilter: (v, r) => r.n > Number(v) },
  { key: 'id', title: '编号', dataIndex: 'id' },
]

const th = (i: number) => qa('thead th')[i] as HTMLElement
const bodyNames = () => qa('tbody tr').map((r) => r.querySelector('td')?.textContent ?? '')

// ───────── B4 表头整格可点击排序 ─────────
test('P0e-4a: clicking the blank part of the header cell (the th itself) sorts once; aria-sort follows', async () => {
  const changes: DataTableChange[] = []
  await mount(<DataTable columns={COLS} data={DATA} rowKey="id" pagination={false} onChange={(c) => changes.push(c)} />)
  assert.equal(th(0).getAttribute('aria-sort'), 'none')
  await click(th(0)) // th 本身，不是里面的按钮
  assert.equal(changes.length, 1, 'one onChange per click (no double firing through the inner button)')
  assert.deepEqual(changes[0].sorter, { key: 'name', order: 'ascend' })
  assert.equal(th(0).getAttribute('aria-sort'), 'ascending')
  assert.deepEqual(bodyNames(), ['alpha', 'beta'])
  await click(th(0).querySelector('div')) // 按钮外的 flex 容器空白
  assert.equal(changes.length, 2)
  assert.equal(th(0).getAttribute('aria-sort'), 'descending')
  assert.deepEqual(bodyNames(), ['beta', 'alpha'])
})

test('P0e-4b: the inner sort button is the keyboard target: a real <button>, focusable, one click = one sort', async () => {
  const changes: DataTableChange[] = []
  await mount(<DataTable columns={COLS} data={DATA} rowKey="id" pagination={false} onChange={(c) => changes.push(c)} />)
  const btn = th(0).querySelector('[data-slot="data-table-sort"]') as HTMLButtonElement
  assert.equal(btn.tagName, 'BUTTON')
  assert.notEqual(btn.getAttribute('tabindex'), '-1')
  await act(async () => btn.click()) // Enter / Space 在按钮上最终就是这一个 click
  assert.equal(changes.length, 1)
  assert.equal(th(0).getAttribute('aria-sort'), 'ascending')
})

test('P0e-4c: non-sortable header cells do nothing; the filter trigger and its popover do not sort', async () => {
  const changes: DataTableChange[] = []
  const m = await mount(<DataTable columns={COLS} data={DATA} rowKey="id" pagination={false} onChange={(c) => changes.push(c)} />)
  try {
    await click(th(2))
    assert.equal(changes.length, 0, 'non-sortable column')
    assert.equal(th(2).className.includes('cursor-pointer'), false)
    assert.equal(th(0).className.includes('cursor-pointer'), true)
    const trigger = th(1).querySelector('[data-slot="popover-trigger"]') as HTMLElement
    await click(trigger)
    await flush(30)
    assert.equal(changes.length, 0, 'opening the filter popover does not sort')
    const box = q('[role="checkbox"]') ?? q('[data-slot="checkbox"]')
    assert.ok(box, 'filter option rendered in the portal')
    await click(box)
    await flush(10)
    assert.ok(changes.length >= 1, 'the filter change is emitted')
    assert.ok(changes.every((c) => c.sorter === null), 'a click inside the portaled popover (React bubbles it to the th) never sorts')
    assert.equal(th(1).getAttribute('aria-sort'), 'none')
  } finally {
    m.unmount() // 带 Portal 的用例要自己卸载，否则下一个用例清 body 时 React 会 removeChild 报错；断言失败也要卸（P0f-H，p0e S5）
  }
})

// ───────── B5 受控展开 ─────────
function mountExpand(opts: { controlled?: string[]; showExpandColumn?: boolean; selection?: boolean }) {
  const seen: string[][] = []
  function H() {
    const [keys, setKeys] = useState<string[]>(opts.controlled ?? [])
    return (
      <DataTable
        columns={COLS}
        data={DATA}
        rowKey="id"
        pagination={false}
        rowSelection={opts.selection ? { selectedRowKeys: [], onChange: () => {} } : undefined}
        expandable={{
          expandedRowRender: (r) => <div data-detail={r.id}>详情 {r.name}</div>,
          ...(opts.controlled
            ? { expandedRowKeys: keys, onExpandedRowsChange: (k: string[]) => { seen.push(k); setKeys(k) } }
            : { onExpandedRowsChange: (k: string[]) => { seen.push(k) } }),
          showExpandColumn: opts.showExpandColumn,
        }}
      />
    )
  }
  return { seen, mounted: mount(<H />) }
}

test('P0e-5a: expandedRowKeys controls which detail rows show; toggling reports the new key list', async () => {
  const { seen, mounted } = mountExpand({ controlled: ['a'] })
  await mounted
  assert.ok(q('[data-detail="a"]'))
  assert.equal(q('[data-detail="b"]'), null)
  const buttons = qa('[data-slot="data-table-expand"]')
  await click(buttons[1]) // 展开 b
  assert.deepEqual(seen, [['a', 'b']])
  assert.ok(q('[data-detail="b"]'))
  await click(qa('[data-slot="data-table-expand"]')[0]) // 收起 a
  assert.deepEqual(seen.at(-1), ['b'])
  assert.equal(q('[data-detail="a"]'), null)
})

test('P0e-5b: a controlled table does not expand by itself when the parent ignores the change', async () => {
  const seen: string[][] = []
  await mount(
    <DataTable
      columns={COLS}
      data={DATA}
      rowKey="id"
      pagination={false}
      expandable={{ expandedRowRender: (r) => <div data-detail={r.id} />, expandedRowKeys: [], onExpandedRowsChange: (k) => seen.push(k) }}
    />,
  )
  await click(qa('[data-slot="data-table-expand"]')[0])
  assert.deepEqual(seen, [['a']])
  assert.equal(q('[data-detail="a"]'), null, 'parent keeps keys = [] so nothing opens')
})

test('P0e-5c: uncontrolled expand still works and also notifies', async () => {
  const { seen, mounted } = mountExpand({})
  await mounted
  await click(qa('[data-slot="data-table-expand"]')[0])
  assert.ok(q('[data-detail="a"]'))
  assert.deepEqual(seen, [['a']])
})

test('P0e-5d: showExpandColumn={false} hides the expand column; the detail row spans every real column (and the selection column)', async () => {
  let { mounted } = mountExpand({ controlled: ['a'], showExpandColumn: false })
  await mounted
  assert.equal(qa('[data-slot="data-table-expand"]').length, 0)
  assert.equal(qa('thead th').length, COLS.length)
  let detailCell = q('[data-detail="a"]')!.closest('td')!
  assert.equal(detailCell.getAttribute('colspan'), String(COLS.length))
  cleanupDom()

  ;({ mounted } = mountExpand({ controlled: ['a'], showExpandColumn: false, selection: true }))
  await mounted
  assert.equal(qa('thead th').length, COLS.length + 1)
  detailCell = q('[data-detail="a"]')!.closest('td')!
  assert.equal(detailCell.getAttribute('colspan'), String(COLS.length + 1))
  cleanupDom()

  ;({ mounted } = mountExpand({ controlled: ['a'] }))
  await mounted
  assert.equal(qa('thead th').length, COLS.length + 1, 'default keeps the expand column')
  assert.equal(q('[data-detail="a"]')!.closest('td')!.getAttribute('colspan'), String(COLS.length + 1))
})
