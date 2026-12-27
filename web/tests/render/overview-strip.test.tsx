import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { MotionGlobalConfig } from 'motion/react'
import { MemoryRouter } from 'react-router-dom'
import { act, cleanupDom, flush, mount, q } from './harness.tsx'
import { SituationStrip } from '../../src/views/overview/SituationStrip.tsx'
import type { OverviewSummary } from '../../src/api/types.ts'

// R4-APM-INT（S-1）：态势带的 SimpleTooltip 包着 roving 格子。键盘聚焦到带 error 的格子会弹出原因（Base UI Trigger 聚焦即开），
// 没有 error 的格子不弹。迁移前 antd Tooltip 聚焦不弹，这是迁移后新增的 a11y 行为，用本用例锁住。
MotionGlobalConfig.skipAnimations = true

afterEach(() => {
  cleanupDom()
})

const at = '2026-12-11T00:00:00Z'
const summary: OverviewSummary = {
  meta: { data: { cluster: 'c', k8s_version: 'v1' }, at },
  // 第 1 格（firing 告警）取数失败，带 error；其余三格正常
  alerts: { data: null, at, error: 'alertmanager: connection refused' },
  sla: { data: { availability: 99.99, error_budget_remaining: 80, burn_rate: 0.1, latency_p95: 10, total_requests: 100 }, at },
  backup: { data: { last_success_at: at, failed_recent: 0, paused_schedules: 0, total_schedules: 1 }, at },
  oom: { data: { running: true, oom_found: 0, triggered: 0 }, at },
}

async function cells() {
  const m = await mount(
    <MemoryRouter>
      <SituationStrip summary={summary} />
    </MemoryRouter>,
  )
  await flush(40)
  const grid = m.container.firstElementChild as HTMLElement
  return Array.from(grid.children) as HTMLElement[]
}

async function focus(el: HTMLElement) {
  await act(async () => {
    el.focus()
  })
  await flush(120)
}

test('态势带：键盘聚焦到带 error 的格子会弹出原因，文字是 error 原文', async () => {
  const c = await cells()
  assert.equal(c.length, 4)
  assert.equal(q('[data-slot="tooltip-content"]'), null, '未聚焦时没有提示')
  await focus(c[0])
  const tip = q('[data-slot="tooltip-content"]')
  assert.ok(tip, '聚焦带 error 的格子应出现 tooltip-content')
  assert.equal(tip!.textContent, 'alertmanager: connection refused')
})

test('态势带：聚焦没有 error 的格子不弹提示', async () => {
  const c = await cells()
  await focus(c[1])
  assert.equal(q('[data-slot="tooltip-content"]'), null)
})
