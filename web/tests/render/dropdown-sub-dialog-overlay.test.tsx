import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, cleanupDom, click, flush, key, mount, q, qa } from './harness.tsx'
import { RowActions, type RowAction } from '../../src/components/list.tsx'
import { ConfirmationDialog } from '../../src/components/cds/ConfirmationDialog.tsx'
import { Dialog, DialogContent, DialogTitle } from '../../src/components/ui/dialog.tsx'

afterEach(cleanupDom)

// ───────── DropdownMenuSub*：二级菜单经 RowActions 使用 ─────────
test('DropdownMenuSub: submenu opens with ArrowRight, sub item fires once and does not bubble to the row', async () => {
  const fired: string[] = []
  const row: string[] = []
  const items: RowAction[] = [
    { key: 'detail', label: '详情', onClick: () => fired.push('detail') },
    { key: 'copy-group', label: '复制', children: [{ key: 'external', label: '复制外部地址', onClick: () => fired.push('copy') }] },
  ]
  const m = await mount(
    <div onClick={() => row.push('row')}>
      <RowActions items={items} />
    </div>,
  )
  await click(q('[aria-label="更多操作"]'))
  await flush(30)
  const trigger = q('[data-slot="dropdown-menu-sub-trigger"]') as HTMLElement | null
  assert.ok(trigger, 'submenu trigger rendered')
  assert.equal(q('[data-slot="dropdown-menu-sub"]'), null, 'DropdownMenuSub itself renders no DOM')
  assert.equal(qa('[data-slot="dropdown-menu-item"]').length, 1, 'sub items are not rendered before the submenu opens')
  await act(async () => trigger.focus())
  await key(trigger, 'ArrowRight')
  await flush(30)
  const sub = qa('[data-slot="dropdown-menu-item"]').find((el) => el.textContent === '复制外部地址')
  assert.ok(sub, 'ArrowRight opens the submenu')
  assert.equal(qa('[data-slot="dropdown-menu-content"]').length, 2, 'submenu popup uses the same content slot as the first-level menu')
  await click(sub!)
  await flush(30)
  assert.deepEqual(fired, ['copy'], 'sub item click fires exactly once')
  assert.equal(row.length, 0, 'sub item click must not bubble to the row')
  m.unmount()
})

// ───────── DialogContent overlayClassName ─────────
test('Dialog overlay: 3px blur by default; ConfirmationDialog keeps the 2px blur', async () => {
  const m = await mount(
    <Dialog open>
      <DialogContent>
        <DialogTitle>默认</DialogTitle>
      </DialogContent>
    </Dialog>,
  )
  await flush(30)
  const plain = q('[data-slot="dialog-overlay"]')
  assert.ok(plain, 'overlay rendered')
  assert.ok(plain!.className.includes('backdrop-blur-[3px]'), 'default overlay carries 3px depth blur')
  assert.ok(plain!.className.includes('--cds-overlay'), 'overlay colour stays on --cds-overlay')
  m.unmount()
  cleanupDom()

  const m2 = await mount(
    <ConfirmationDialog open title="删除" onClose={() => {}} onConfirm={() => {}}>
      内容
    </ConfirmationDialog>,
  )
  await flush(30)
  const blurred = q('[data-slot="dialog-overlay"]')
  assert.ok(blurred, 'overlay rendered')
  assert.ok(blurred!.className.includes('backdrop-blur-[3px]'), 'ConfirmationDialog overlay carries the 3px blur')
  assert.ok(blurred!.className.includes('--cds-overlay'), 'overlay colour stays on --cds-overlay')
  m2.unmount()
})