import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, click, flush, key, mount, q, qa } from './harness.tsx'
import { RowActions, type RowAction } from '../../src/components/list.tsx'
import { ConfirmationDialog } from '../../src/components/cds/ConfirmationDialog.tsx'
import { ProgressBar, EmptyState, Badge } from '../../src/components/ui/index.tsx'
import { ReadonlyContext } from '../../src/components/ui/readonly-context.ts'

afterEach(() => {
  cleanupDom()
  localStorage.removeItem('kubea-role')
})

const isDisabled = (el: Element | null) =>
  Boolean(el && (el.hasAttribute('disabled') || el.getAttribute('aria-disabled') === 'true' || el.hasAttribute('data-disabled')))

function items(fired: string[]): RowAction[] {
  return [
    { key: 'detail', label: '详情', onClick: () => fired.push('detail') },
    { key: 'logs', label: '日志', disabled: true, tooltip: '没有日志', onClick: () => fired.push('logs') },
    'divider',
    { key: 'copy-group', label: '复制', children: [{ key: 'external', label: '复制名称', onClick: () => fired.push('copy') }] },
    { type: 'group', key: 'grp', label: '运维', children: [{ key: 'restart', label: '重启', onClick: () => fired.push('restart') }] },
    'divider',
    { key: 'delete', label: '删除', danger: true, onClick: () => fired.push('delete') },
  ]
}

// ───────── RowActions：菜单渲染 / 点击不冒泡到行 / 禁用项 ─────────
test('R3b RowActions: opens a Base UI menu, item click fires once and does not bubble to the row', async () => {
  const fired: string[] = []
  const row: string[] = []
  const m = await mount(
    <div onClick={() => row.push('row')}>
      <RowActions items={items(fired)} />
    </div>,
  )
  const trigger = q('[aria-label="更多操作"]')
  assert.ok(trigger, 'trigger must carry aria-label')
  await click(trigger)
  await flush(30)
  assert.equal(row.length, 0, 'opening the menu must not click the row')
  const menuItems = qa('[data-slot="dropdown-menu-item"]')
  // detail / logs / restart / delete（子菜单项在二级菜单里，未展开时不渲染）
  assert.equal(menuItems.length, 4)
  assert.ok(qa('[data-slot="dropdown-menu-label"]').some((el) => el.textContent === '运维'), 'group label rendered')
  assert.ok(q('[data-slot="dropdown-menu-sub-trigger"]'), 'submenu trigger rendered')
  assert.ok(isDisabled(menuItems[1]), 'disabled leaf is disabled')
  assert.equal(menuItems[3].getAttribute('data-variant'), 'danger')
  await click(menuItems[0])
  await flush(30)
  assert.deepEqual(fired, ['detail'])
  assert.equal(row.length, 0, 'item click must not bubble to the row (React portal events follow the component tree)')
  m.unmount()
})

// ───────── RowActions：只读口径 ─────────
test('R3b RowActions: readonly account only sees whitelisted read actions; ReadonlyDisabled subtree locks the trigger', async () => {
  localStorage.setItem('kubea-role', 'readonly')
  const fired: string[] = []
  const m = await mount(<RowActions items={items(fired)} />)
  await click(q('[aria-label="更多操作"]'))
  await flush(30)
  const labels = qa('[data-slot="dropdown-menu-item"]').map((el) => el.textContent)
  assert.deepEqual(labels, ['详情', '日志'], 'write actions (restart / delete) are filtered out, read actions (detail / logs) stay')
  assert.equal(q('[data-slot="dropdown-menu-sub-trigger"]'), null, 'copy-group has no perm and is not whitelisted → hidden')
  m.unmount()
  cleanupDom()

  localStorage.removeItem('kubea-role')
  const m2 = await mount(
    <ReadonlyContext.Provider value>
      <RowActions items={items(fired)} />
    </ReadonlyContext.Provider>,
  )
  assert.ok(isDisabled(q('[aria-label="更多操作"]')), 'inside <ReadonlyDisabled> the trigger is locked, like the antd Button was')
  m2.unmount()
})

// ───────── ConfirmationDialog ─────────
test('R3b ConfirmationDialog: cancel / confirm wiring, Esc closes once and is swallowed (does not reach document)', async () => {
  const calls: string[] = []
  let docEsc = 0
  const onDocKey = (e: KeyboardEvent) => {
    if (e.key === 'Escape') docEsc += 1
  }
  document.addEventListener('keydown', onDocKey)
  const m = await mount(
    <ConfirmationDialog open title="删除" description="不可恢复" onClose={() => calls.push('close')} onConfirm={() => void calls.push('confirm')} confirmLabel="删除" variant="danger">
      内容
    </ConfirmationDialog>,
  )
  await flush(30)
  const panel = q('[data-cds="ConfirmationDialog"]')
  assert.ok(panel, 'popup carries data-cds="ConfirmationDialog" (global.css selectors anchor on it)')
  assert.equal(panel!.getAttribute('role'), 'dialog')
  assert.equal(panel!.getAttribute('data-cds-popup'), '')
  const buttons = qa('[data-cds="ConfirmationDialog"] button')
  assert.deepEqual(buttons.map((b) => b.textContent), ['取消', '删除'])
  await click(buttons[0])
  await click(buttons[1])
  assert.deepEqual(calls, ['close', 'confirm'])
  calls.length = 0
  await key(document, 'Escape')
  await flush(20)
  assert.deepEqual(calls, ['close'], 'Esc closes exactly once (window capture handler; Base UI escape-key is ignored)')
  assert.equal(docEsc, 0, 'stopPropagation: an underlying antd Drawer / Base UI Sheet never sees this Esc')
  document.removeEventListener('keydown', onDocKey)
  m.unmount()
})

test('R3b ConfirmationDialog: busy blocks Esc; readonly locks confirm but not cancel', async () => {
  const calls: string[] = []
  const m = await mount(
    <ReadonlyContext.Provider value>
      <ConfirmationDialog open title="回滚" confirmLoading onClose={() => calls.push('close')} onConfirm={() => void calls.push('confirm')} />
    </ReadonlyContext.Provider>,
  )
  await flush(30)
  await key(document, 'Escape')
  await flush(20)
  assert.deepEqual(calls, [], 'busy dialog ignores Esc')
  m.unmount()
  cleanupDom()

  const m2 = await mount(
    <ReadonlyContext.Provider value>
      <ConfirmationDialog open title="回滚" onClose={() => calls.push('close')} onConfirm={() => void calls.push('confirm')} />
    </ReadonlyContext.Provider>,
  )
  await flush(30)
  const [cancel, confirm] = qa('[data-cds="ConfirmationDialog"] button')
  assert.ok(!isDisabled(cancel), 'cancel carries ignoreReadonly')
  assert.ok(isDisabled(confirm), 'confirm stays locked under readonly')
  m2.unmount()
})

// ───────── ui/index.tsx：Progress / EmptyState / Badge ─────────
test('R3b ui/index: ProgressBar clamps and scales, EmptyState and status Badge render without antd', async () => {
  const m = await mount(
    <div>
      <ProgressBar pct={150} color="red" height={6} />
      <ProgressBar pct={-5} />
      <EmptyState title="暂无数据" hint="稍后再试" pending />
      <Badge status="Running">运行中</Badge>
      <Badge status="CrashLoopBackOff">异常</Badge>
    </div>,
  )
  await flush()
  const bars = qa('[role="progressbar"]')
  assert.equal(bars.length, 2)
  assert.equal(bars[0].getAttribute('aria-valuenow'), '100')
  assert.equal(bars[1].getAttribute('aria-valuenow'), '0')
  assert.match(document.body.textContent ?? '', /后端接口待提供/)
  const tones = qa('[data-slot="badge"]').map((b) => b.getAttribute('data-tone'))
  assert.deepEqual(tones, ['warning', 'success', 'error'], 'pending tag, then Running → success, CrashLoopBackOff → error')
  m.unmount()
})
