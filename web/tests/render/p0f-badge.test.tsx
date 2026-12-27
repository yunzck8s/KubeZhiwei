// R4-P0f E 组：Badge neutral 在 .cds-subcard 里的底色。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, mount, qa } from './harness.tsx'
import { Badge } from '../../src/components/ui/badge.tsx'

afterEach(() => cleanupDom())

test('P0f-E1: neutral Badge switches to surface-4 inside .cds-subcard; other tones are untouched', async () => {
  const m = await mount(
    <div>
      <Badge tone="neutral">灰</Badge>
      <Badge>默认</Badge>
      <Badge tone="info">蓝</Badge>
      <Badge tone="error">红</Badge>
    </div>,
  )
  const [neutral, dflt, info, error] = qa('[data-slot="badge"]') as HTMLElement[]
  const rule = '[.cds-subcard_&]:bg-[var(--cds-surface-4)]'
  assert.ok(neutral.className.includes(rule), neutral.className)
  assert.ok(dflt.className.includes(rule), 'default tone is neutral')
  assert.ok(neutral.className.includes('bg-[var(--cds-surface-3)]'), 'outside a subcard the base colour is unchanged')
  assert.ok(!info.className.includes('surface-4') && !error.className.includes('surface-4'))
  m.unmount()
})

test('FIX-INT: Badge 关闭钮默认叫「移除」，传 closeLabel 后带上名称；没传 onClose 不渲染关闭钮', async () => {
  const m = await mount(
    <div>
      <Badge onClose={() => {}}>默认</Badge>
      <Badge onClose={() => {}} closeLabel="移除 ops-tool">
        ops-tool
      </Badge>
      <Badge closeLabel="移除 x">无关闭</Badge>
    </div>,
  )
  assert.deepEqual(
    qa('button[data-slot="badge-close"]').map((b) => b.getAttribute('aria-label')),
    ['移除', '移除 ops-tool'],
  )
  m.unmount()
})
