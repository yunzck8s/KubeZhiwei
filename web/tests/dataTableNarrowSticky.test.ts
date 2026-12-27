import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'

// R5 / E3：DataTable 固定列在 ≤767px 回到文档流（原 antd 规则 global.css「≤767px：固定列回到文档流」的等价物）。
// 源码文本测试：position 与阴影走类名，max-md 变体直接覆盖，不靠 !important。
// 实测证据见 r5-prep-handover.md（375 / 767 / 768 三个宽度的前后对照）。

const read = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8')
const dataTable = read('../src/components/ui/data-table.tsx')

test('DataTable sticky cells carry position and shadow as classes, with a max-md release to document flow', () => {
  const m = dataTable.match(/const STICKY_CELL = '([^']+)'/)
  assert.ok(m, 'STICKY_CELL constant must exist in data-table.tsx')
  const cls = m[1].split(/\s+/)
  assert.ok(cls.includes('sticky'), 'base position is sticky')
  assert.ok(cls.includes('max-md:static'), '≤767px releases the fixed column back to document flow (antd parity)')
  assert.ok(cls.includes('max-md:[box-shadow:none]'), '≤767px drops the edge shadow too (antd parity)')
  assert.ok(cls.includes('[box-shadow:var(--cds-sticky-shadow,none)]'), 'wide-screen shadow comes from the --cds-sticky-shadow variable')
})

test('DataTable: header, body and selection cells all get STICKY_CELL through stickyBg', () => {
  assert.match(dataTable, /const stickyBg = \(header: boolean\) =>\s*cn\(\s*STICKY_CELL,/, 'stickyBg must include STICKY_CELL')
  // 表头 / 数据格 / 选择列都经 stickyStyle().className 或 selSticky().className 取类名，不另起炉灶
  assert.match(dataTable, /className: stickyBg\(header\)/, 'stickyStyle returns stickyBg')
  assert.match(dataTable, /selSticky = \(header: boolean\)[\s\S]{0,200}className: stickyBg\(header\)/, 'selSticky returns stickyBg')
})

test('DataTable: no inline position / boxShadow on sticky cells (inline style would beat the max-md class)', () => {
  assert.doesNotMatch(dataTable, /position:\s*'sticky'/, "no inline position: 'sticky'")
  assert.doesNotMatch(dataTable, /boxShadow:\s*shadow/, 'no inline boxShadow for the edge shadow')
  assert.match(dataTable, /'--cds-sticky-shadow':\s*shadow/, 'the shadow value is passed as a CSS variable')
})

test('DataTable: the narrow-screen rule adds no !important', () => {
  assert.doesNotMatch(dataTable, /!important/, 'no !important in data-table.tsx')
})

test('max-md is 768px: no custom --breakpoint-md that would move the 767px threshold', () => {
  const cssDir = new URL('../src/styles/', import.meta.url)
  for (const f of readdirSync(cssDir).filter((n) => n.endsWith('.css'))) {
    assert.doesNotMatch(readFileSync(new URL(f, cssDir), 'utf8'), /--breakpoint-md\s*:/, `${f} must not redefine --breakpoint-md`)
  }
})
