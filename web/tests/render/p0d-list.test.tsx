// R4-P0d 第 11-12 条：StatusFilterPills 焦点环、ListPager 直接用原语传出的页码。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, click, flush, mount, q, qa } from './harness.tsx'
import { StatusFilterPills } from '../../src/components/list.tsx'
import { ListPager } from '../../src/components/resource/resourceParts.tsx'

afterEach(() => cleanupDom())

// ───────── B11 StatusFilterPills 不能再用内联 box-shadow（压掉全局焦点环） ─────────
test('P0d-11: StatusFilterPills buttons carry no inline box-shadow; the active inner shadow comes from a class so :focus-visible can draw the ring', async () => {
  const m = await mount(
    <StatusFilterPills
      items={[
        { key: 'all', label: '全部', count: 3 },
        { key: 'ok', label: '就绪', count: 2, tone: 'ok' },
      ]}
      value="ok"
      onChange={() => {}}
    />,
  )
  const [all, ok] = qa('[role="group"] button') as HTMLButtonElement[]
  assert.equal(all.style.boxShadow, '', 'inline box-shadow would beat the global :focus-visible ring')
  assert.equal(ok.style.boxShadow, '')
  assert.equal(all.dataset.active, 'false')
  assert.equal(ok.dataset.active, 'true')
  assert.match(ok.className, /data-\[active=true\]:\[box-shadow:var\(--cds-pill-active-shadow\)\]/)
  m.unmount()
})

// ───────── B12 ListPager 直接用原语传出的页码 ─────────
test('P0d-12: ListPager passes the page computed by Pagination (3rd page of 8 -> 15/page lands on page 2) and does not recompute it', async () => {
  const calls: string[] = []
  const m = await mount(
    <ListPager
      page={3}
      pageSize={8}
      total={100}
      onPage={(p) => calls.push(`page:${p}`)}
      onPageSize={(s) => calls.push(`size:${s}`)}
    />,
  )
  await flush()
  await click(q('[data-slot="select-trigger"]'))
  await flush(30)
  const opt = qa('[data-slot="select-item"]').find((e) => /15/.test(e.textContent ?? ''))
  assert.ok(opt, '15/page option')
  await click(opt!)
  await flush(30)
  assert.deepEqual(calls, ['size:15', 'page:2'])
  m.unmount()
})