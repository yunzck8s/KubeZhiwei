import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'

// R4-P0b：表格行高两档（DESIGN §3「表格行高（两档）」）。行高数值只能在浏览器里量（见交接 / 手册），这里钉住写法：
// 令牌在三处都定义（:root、舒适、紧凑），DataTable 的所有 body 单元格用同一档令牌，页面不得覆盖。
const root = new URL('..', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
const read = (p: string) => readFileSync(`${root}/${p}`, 'utf8')
const tokens = read('src/styles/tokens.css')
const dataTable = read('src/components/ui/data-table.tsx')

function blockAfter(marker: string): string {
  const start = tokens.indexOf(marker)
  assert.ok(start >= 0, `${marker} not found in tokens.css`)
  return tokens.slice(start, tokens.indexOf('\n}', start))
}
const px = (block: string, name: string): number => {
  const m = new RegExp(`${name}:\\s*(\\d+)px;`).exec(block)
  assert.ok(m, `${name} missing`)
  return Number(m[1])
}

test('table padding tokens: defined for :root, comfortable and compact; compact is tighter; small is tighter than middle', () => {
  const blocks = {
    root: blockAfter(':root {'),
    comfortable: blockAfter('[data-density="comfortable"] {'),
    compact: blockAfter('[data-density="compact"] {'),
  }
  const v = Object.fromEntries(Object.entries(blocks).map(([k, b]) => [k, { md: px(b, '--cds-table-pad-y'), sm: px(b, '--cds-table-pad-y-sm') }]))
  assert.deepEqual(v.root, v.comfortable, ':root and the explicit comfortable block must agree')
  assert.deepEqual(v.comfortable, { md: 12, sm: 8 })
  assert.deepEqual(v.compact, { md: 8, sm: 6 })
  for (const d of ['comfortable', 'compact'] as const) assert.ok(v[d].sm < v[d].md, `${d}: small must be tighter than middle`)
})

test('DataTable: every body cell (data / expand / select) takes its padding from the tier tokens; controls sit in a 1lh box', () => {
  assert.match(dataTable, /size === 'small' \? 'py-\[var\(--cds-table-pad-y-sm\)\]' : 'py-\[var\(--cds-table-pad-y\)\]'/)
  assert.doesNotMatch(dataTable, /'py-1' : 'py-2'/, 'the old fixed 4px / 8px tiers must be gone')
  assert.match(dataTable, /<TableCell className=\{cn\('w-8 px-1', pad\)\}>/, 'expand cell')
  assert.match(dataTable, /<TableCell className=\{cn\('w-10', pad, selSticky\(false\)\.className\)\}/, 'select cell')
  assert.equal(dataTable.match(/<div className="flex h-\[1lh\] items-center">/g)?.length, 3, 'expand button, checkbox and skeleton line are each wrapped in a 1lh box')
  assert.match(dataTable, /className=\{cn\(pad, CELL_BADGE_FIT, c\.ellipsis/, 'data cells')
})

test('pages do not override table cell padding (single source: DataTable + tokens)', () => {
  // 页面（views/**）里不得出现覆盖单元格内边距的写法：[&_td]:py-*、!py-*、列 className 里的 py-*。
  // shortcut: 内联 style 的 padding 与 onCell 返回的样式不在扫描范围（无法判断是不是落在表格单元格上），靠审查；出现过再补。
  const offenders: string[] = []
  const dir = `${root}/src/views`
  const walk = (d: string): string[] =>
    readdirSync(d, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(`${d}/${e.name}`) : /\.tsx$/.test(e.name) ? [`${d}/${e.name}`] : []))
  for (const f of walk(dir)) {
    const src = readFileSync(f, 'utf8')
    if (/\[&_t[dh]\]:!?p[xytblr]?-|cds-table-pad-y\s*:/.test(src)) offenders.push(f.replace(root, ''))
    // 审查 B-11：用 DataTable 的页面里，还不能有 !py-* / !pt-* / !pb-*，也不能给列写竖向内边距的 className（cn(pad, …, c.className) 会让它赢过令牌）
    if (/ui\/data-table['"`]/.test(src) && (/!p[ytb]-/.test(src) || /className:\s*['"`][^'"`]*\bp[ytb]-\d/.test(src))) offenders.push(f.replace(root, ''))
  }
  assert.deepEqual(offenders, [])
})

// tailwind-merge 把「border-b」与「border-[length:…]」当成同一组（边框宽度），只留后者，于是每一行四边都画 1px 线
// （表格左右多出竖线、列表项变成方框）。只画下 / 上边线要写成 border-b-[length:…] / border-t-[length:…]。
test('components/ui/*.tsx draw only the bottom / top / side hairline (no border-b + border-[length:] pair that merges into four sides)', () => {
  // R4-P0c-A（P0b 审查 Y3 / B-1）：扫描范围从 table / list 扩到整个 components/ui，tabs / collapsible / date-range-picker 与表头 [&_tr] 一并钉住
  const dir = `${root}/src/components/ui`
  const files = readdirSync(dir).filter((n) => n.endsWith('.tsx'))
  assert.ok(files.length > 20, 'scanned the whole ui directory')
  for (const n of files) {
    const src = read(`src/components/ui/${n}`)
    assert.doesNotMatch(src, /border-[btlr] border-\[length:/, `ui/${n}: use border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border-subtle)]`)
    assert.doesNotMatch(src, /\[&_tr\]:border-b(?![\w-])/, `ui/${n}: the header row line must be a single-side hairline too`)
  }
  assert.match(read('src/components/ui/table.tsx'), /group\/row border-b-\[length:var\(--cds-ring-hairline\)\] border-b-\[var\(--cds-border-subtle\)\]/)
  assert.match(read('src/components/ui/list.tsx'), /border-b-\[length:var\(--cds-ring-hairline\)\] border-b-\[var\(--cds-border-subtle\)\]/)
})

// Y2 / B-7（R4-P0c-A）：带操作列 / 状态角标的行与纯文本行等高；骨架行与虚拟行不再写死 40px。
// 数值在浏览器里量（画廊页 4 种组合：45 / 37 / 35 / 31，见交接）；这里钉住写法。
test('RowActions renders the bare trigger; DataTable cells fit Badge / ⋮ / Mono / copy trigger into one text line; skeleton / virtual rows follow the tier', () => {
  const list = read('src/components/list.tsx')
  assert.doesNotMatch(list, /<span className="inline-flex h-\[1lh\] items-center align-top">\s*<DropdownMenu>/, 'RowActions itself must not clip the trigger into a 1lh box (it is also used in cards / toolbars)')
  assert.match(list, /data-row-actions="trigger"/, 'the trigger is marked so DataTable cells can fit it')
  assert.match(dataTable, /CELL_BADGE_FIT = '[^\n]*\[&_\[data-row-actions\]\]:align-top \[&_\[data-row-actions\]\]:my-\[calc\(/, 'DataTable cells pull the 24px ⋮ trigger back to one text line')
  assert.match(dataTable, /const CELL_BADGE_FIT = '\[&_\[data-slot=badge\]\]:align-top \[&_\[data-slot=badge\]\]:my-\[calc\(/)
  assert.match(dataTable, /CELL_BADGE_FIT = '[^\n]*\[&_\.tabular-nums\]:align-top[^\n]*\[&_\.cds-copy-trigger\]:h-\[1lh\] \[&_\.cds-copy-trigger\]:align-top'/, 'Mono and the copy trigger must not push the row to 46 / 37 (R4-B1a Y3)')
  assert.match(dataTable, /className=\{cn\(pad, CELL_BADGE_FIT,/, 'data cells apply it')
  assert.doesNotMatch(dataTable, /rowHeight\s*=\s*\d+/, 'no hard-coded default row height')
  assert.doesNotMatch(dataTable, /<TableRow key=\{id\}[^>]*style=\{\{ height/, 'skeleton rows take their height from the cell tokens')
  assert.match(dataTable, /ref: virtualizer\.measureElement/, 'virtual rows are measured when no fixed rowHeight is given')
})
