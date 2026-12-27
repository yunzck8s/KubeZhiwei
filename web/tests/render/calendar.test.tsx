import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, flush, mount, qa } from './harness.tsx'
import { Calendar } from '../../src/components/ui/calendar.tsx'

// 日志页任务发现：日期格与上 / 下月按钮没有 data-slot，拿不到 zhiwei-tw.css 的 button[data-slot] 基础重置，
// 无 preflight 下显示成浏览器原生的灰底白边（亮暗都有）。happy-dom 不加载 CSS，所以断言重置的锚点 data-slot，
// 重置规则本身由 N8 契约测试（cdsTokensContract）钉住。

afterEach(() => cleanupDom())

test('Calendar: every day cell and both month-nav buttons carry data-slot (so the base button reset applies)', async () => {
  const m = await mount(<Calendar mode="range" defaultMonth={new Date(2026, 11, 1)} />)
  await flush()
  const days = qa('[role="gridcell"] button, td button')
  assert.ok(days.length >= 28, `day buttons rendered, got ${days.length}`)
  for (const b of days) assert.equal(b.getAttribute('data-slot'), 'calendar-day-button')
  const nav = qa('button[data-slot="calendar-nav-button"]')
  assert.equal(nav.length, 2, 'previous + next month buttons')
  assert.equal(qa('button:not([data-slot])').length, 0, 'no bare <button> is left in the calendar')
  m.unmount()
})

test('Calendar: a day button stays a button type (never submits a surrounding form) and keeps its selection state', async () => {
  const m = await mount(<Calendar mode="single" defaultMonth={new Date(2026, 11, 1)} selected={new Date(2026, 11, 10)} />)
  await flush()
  const days = qa('td button')
  assert.ok(days.every((b) => b.getAttribute('type') === 'button'))
  assert.ok(days.some((b) => b.getAttribute('aria-selected') === 'true' || b.closest('[aria-selected="true"]')), 'the selected day is marked')
  m.unmount()
})
