import test from 'node:test'
import assert from 'node:assert/strict'
import { createTable, getCoreRowModel, getFilteredRowModel, getPaginationRowModel, getSortedRowModel } from '@tanstack/table-core'
import { zodResolver } from '@hookform/resolvers/zod'
import { z } from 'zod'

import { clampNumber, decimalsOf, formatNumberText, parseNumberText, stepNumber } from '../src/components/ui/number-input-model.ts'
import {
  createRemoteSearch,
  creatableOption,
  defaultFilterOption,
  filterOptions,
  resolveSelected,
  splitTokens,
  toggleValue,
  type SelectOption,
} from '../src/components/ui/combobox-model.ts'
import { createMessage } from '../src/components/ui/use-message.ts'
import { errorMessageOf, shouldBlockEnterSubmit } from '../src/components/ui/form-model.ts'
import {
  defaultPresets,
  endOfDay,
  formatRange,
  fromTuple,
  normalizeRange,
  parseTime,
  startOfDay,
  toDate,
  withTime,
} from '../src/components/ui/date-range-model.ts'
import { clampPage, pageAfterSizeChange, pageItems, pageRange, totalPagesOf, totalText } from '../src/components/ui/pagination-model.ts'
import {
  defaultCompare,
  fixedColumnsMissingWidth,
  getByPath,
  nextSortOrder,
  rowIdOf,
  selectionState,
  skeletonRowIds,
  stickyOffsets,
  toColumnDefs,
  togglePageSelection,
  type DataColumn,
} from '../src/components/ui/data-table-model.ts'

// ───────── NumberInput ─────────
test('NumberInput model: clamp, precision, parser/formatter and stepping without float drift', () => {
  assert.equal(clampNumber(15, 0, 10), 10)
  assert.equal(clampNumber(-1, 0, 10), 0)
  assert.equal(decimalsOf(0.25), 2)
  assert.equal(parseNumberText('1,234.567', { precision: 2 }), 1234.57)
  assert.equal(parseNumberText('', {}), null)
  assert.equal(parseNumberText('abc', {}), null)
  assert.equal(parseNumberText('999', { min: 1, max: 100 }), 100)
  assert.equal(parseNumberText('50%', {}, (t) => Number(t.replace('%', ''))), 50)
  assert.equal(formatNumberText(3, { precision: 2 }), '3.00')
  assert.equal(formatNumberText(null, {}), '')
  assert.equal(formatNumberText(5, {}, (v) => `${v}ms`), '5ms')
  // 0.1 + 0.2 之类的浮点误差必须被消除
  assert.equal(stepNumber(0.1, 1, { step: 0.2 }), 0.3)
  assert.equal(stepNumber(0.3, -1, { step: 0.1 }), 0.2)
  assert.equal(stepNumber(null, 1, { step: 1, min: 5 }), 6)
  assert.equal(stepNumber(9, 1, { step: 5, max: 10 }), 10)
  assert.equal(stepNumber(1, 1, { step: 1 }, 10), 11)
})

// ───────── Combobox ─────────
const OPTS: SelectOption<string>[] = [
  { value: 'a', label: 'Alpha', keywords: 'first' },
  { value: 'b', label: '贝塔' },
  { value: 'c', label: 'Gamma', disabled: true },
]

test('Combobox model: filtering, toggling, selected resolution and creatable option', () => {
  assert.deepEqual(filterOptions(OPTS, 'ALP').map((o) => o.value), ['a'])
  assert.deepEqual(filterOptions(OPTS, 'first').map((o) => o.value), ['a'])
  assert.deepEqual(filterOptions(OPTS, '贝').map((o) => o.value), ['b'])
  assert.equal(filterOptions(OPTS, '  ').length, 3)
  assert.equal(defaultFilterOption('c', OPTS[2]), true)
  assert.deepEqual(toggleValue(['a'], 'b'), ['a', 'b'])
  assert.deepEqual(toggleValue(['a', 'b'], 'a'), ['b'])
  // 远程结果里没有已选项时，从缓存取标签；缓存也没有则回退为 String(value)
  const cache = new Map<string, SelectOption<string>>([['x', { value: 'x', label: 'Xray' }]])
  assert.deepEqual(resolveSelected(['a', 'x', 'zz'], OPTS, cache).map((o) => o.label), ['Alpha', 'Xray', 'zz'])
  assert.equal(creatableOption('new', OPTS)?.value, 'new')
  assert.equal(creatableOption('a', OPTS), null)
  assert.equal(creatableOption('Alpha', OPTS), null)
  assert.equal(creatableOption('  ', OPTS), null)
})

test('Combobox remote search: debounces, aborts the previous request and drops stale responses', async () => {
  const calls: string[] = []
  const results: string[] = []
  const signals: AbortSignal[] = []
  const slow = new Map<string, () => void>()
  const search = createRemoteSearch<string>({
    debounceMs: 10,
    fetch: (q, signal) => {
      calls.push(q)
      signals.push(signal)
      // 'a' 响应很慢；其余立即返回。即使 fetch 忽略 signal，过期结果也不得回写
      return q === 'a' ? new Promise<string>((r) => slow.set(q, () => r('R-a'))) : Promise.resolve(`R-${q}`)
    },
    onResult: (r) => results.push(r),
  })
  search.search('a')
  search.search('ab') // 防抖内被合并：'a' 根本不发请求
  await new Promise((r) => setTimeout(r, 40))
  assert.deepEqual(calls, ['ab'])
  assert.deepEqual(results, ['R-ab'])

  search.search('a')
  await new Promise((r) => setTimeout(r, 30))
  search.search('abc')
  await new Promise((r) => setTimeout(r, 40))
  assert.equal(signals[1].aborted, true, 'previous in-flight request must be aborted')
  slow.get('a')?.()
  await new Promise((r) => setTimeout(r, 10))
  assert.deepEqual(results, ['R-ab', 'R-abc'], 'stale response R-a must be dropped')

  search.search('zzz')
  search.cancel()
  await new Promise((r) => setTimeout(r, 30))
  assert.deepEqual(calls.at(-1), 'abc', 'cancel() must clear a pending debounced request')
})

test('Combobox remote search: minChars skips short queries and errors are reported only for the latest request', async () => {
  const errors: string[] = []
  const calls: string[] = []
  const s = createRemoteSearch<string>({
    debounceMs: 5,
    minChars: 2,
    fetch: (q) => {
      calls.push(q)
      return Promise.reject(new Error(`boom-${q}`))
    },
    onResult: () => {},
    onError: (e) => errors.push((e as Error).message),
  })
  s.search('a')
  await new Promise((r) => setTimeout(r, 20))
  assert.deepEqual(calls, [])
  s.search('ab')
  await new Promise((r) => setTimeout(r, 20))
  assert.deepEqual(errors, ['boom-ab'])
})

// ───────── Form ─────────
test('Form model: zodResolver maps schema errors to field errors; IME Enter must not submit', async () => {
  const schema = z.object({
    name: z.string().min(1, '请输入名称'),
    replicas: z.number().min(1, '至少 1 个副本').max(10, '至多 10 个副本'),
    nested: z.object({ host: z.string().min(1, '请输入主机') }),
  })
  const resolver = zodResolver(schema as never) as unknown as (v: unknown, c: unknown, o: unknown) => Promise<{ values: unknown; errors: Record<string, unknown> }>
  const bad = await resolver({ name: '', replicas: 99, nested: { host: '' } }, undefined, { fields: {}, shouldUseNativeValidation: false })
  assert.equal(errorMessageOf(bad.errors.name), '请输入名称')
  assert.equal(errorMessageOf(bad.errors.replicas), '至多 10 个副本')
  assert.equal(errorMessageOf(bad.errors.nested), '请输入主机', 'nested errors resolve to the first message')
  const ok = await resolver({ name: 'x', replicas: 2, nested: { host: 'h' } }, undefined, { fields: {}, shouldUseNativeValidation: false })
  assert.deepEqual(Object.keys(ok.errors), [])
  assert.equal(errorMessageOf(undefined), undefined)

  assert.equal(shouldBlockEnterSubmit({ key: 'Enter', keyCode: 229 }), true)
  assert.equal(shouldBlockEnterSubmit({ key: 'Enter', keyCode: 13, nativeEvent: { isComposing: true } }), true)
  assert.equal(shouldBlockEnterSubmit({ key: 'Enter', keyCode: 13, nativeEvent: { isComposing: false } }), false)
  assert.equal(shouldBlockEnterSubmit({ key: 'a', keyCode: 229 }), false)
})

// ───────── DateRangePicker ─────────
test('DateRangePicker model: dayjs-like interop, formatting, time merge, normalization and presets', () => {
  const d = new Date(2026, 11, 10, 8, 5, 3)
  assert.equal(toDate({ toDate: () => d })?.getTime(), d.getTime())
  assert.equal(toDate(d.getTime())?.getTime(), d.getTime())
  assert.equal(toDate(new Date('nope')), undefined)
  assert.equal(toDate(null), undefined)
  assert.deepEqual(fromTuple(null), {})
  assert.equal(formatRange({ from: d, to: new Date(2026, 11, 12) }), '2026-12-10 ~ 2026-12-12')
  assert.equal(formatRange({ from: d }, 'YYYY-MM-DD HH:mm:ss'), '2026-12-10 08:05:03 ~ ')
  assert.equal(formatRange({}), '')
  assert.deepEqual(parseTime('9:30'), [9, 30, 0])
  assert.equal(parseTime('24:00'), null)
  assert.equal(parseTime('x'), null)
  const t = withTime(d, '23:59:58')
  assert.equal(`${t.getHours()}:${t.getMinutes()}:${t.getSeconds()}`, '23:59:58')
  assert.equal(withTime(d, 'bad'), d)
  const later = new Date(2026, 11, 20)
  const n = normalizeRange({ from: later, to: d })
  assert.equal(n.from, d)
  assert.equal(n.to, later)
  assert.equal(endOfDay(d).getHours(), 23)
  assert.equal(startOfDay(d).getHours(), 0)
  const presets = defaultPresets(() => new Date(2026, 11, 10, 15, 0, 0))
  const seven = presets.find((p) => p.label === '最近 7 天')!.range()
  assert.equal(formatRange(seven), '2026-12-04 ~ 2026-12-10')
  assert.equal(formatRange(presets.find((p) => p.label === '本月')!.range()), '2026-12-01 ~ 2026-12-31')
  assert.equal(formatRange(presets.find((p) => p.label === '今天')!.range()), '2026-12-10 ~ 2026-12-10')
})

// ───────── Pagination ─────────
test('Pagination model: page items, clamping and size change', () => {
  assert.deepEqual(pageItems(1, 5), [1, 2, 3, 4, 5])
  assert.deepEqual(pageItems(1, 20), [1, 2, 3, 4, 5, 'ellipsis-right', 20])
  assert.deepEqual(pageItems(10, 20), [1, 'ellipsis-left', 9, 10, 11, 'ellipsis-right', 20])
  assert.deepEqual(pageItems(20, 20), [1, 'ellipsis-left', 16, 17, 18, 19, 20])
  assert.equal(totalPagesOf(0, 20), 1)
  assert.equal(totalPagesOf(41, 20), 3)
  assert.equal(clampPage(9, 41, 20), 3)
  assert.equal(clampPage(0, 41, 20), 1)
  assert.deepEqual(pageRange(3, 20, 41), [41, 41])
  assert.equal(totalText(41, [41, 41]), '第 41-41 条，共 41 条')
  assert.equal(totalText(0, [0, 0]), '共 0 条')
  assert.equal(pageAfterSizeChange(3, 20, 50, 100), 1)
  assert.equal(pageAfterSizeChange(3, 20, 10, 100), 5)
  // 迁自 lib/clientPaging 的旧三参用例 (current, oldSize, newSize) → 现在多一个 total（取足够大，不触发夹取）
  assert.equal(pageAfterSizeChange(1, 8, 30, 200), 1)
  assert.equal(pageAfterSizeChange(3, 8, 15, 200), 2) // 第 17 条在 15/页的第 2 页
  assert.equal(pageAfterSizeChange(2, 15, 8, 200), 2) // 第 16 条在 8/页的第 2 页
  assert.equal(pageAfterSizeChange(4, 8, 30, 200), 1)
  assert.equal(pageAfterSizeChange(5, 8, 15, 200), 3)
  // 旧 clientPaging 的非法尺寸用例 (3,0,8)→1、(3,8,0)→1 的四参写法（P0e D-10）
  assert.equal(pageAfterSizeChange(3, 0, 8, 200), 1)
  assert.equal(pageAfterSizeChange(3, 8, 0, 200), 1)
  assert.equal(pageAfterSizeChange(3, 8, -5, 200), 1)
})

// ───────── DataTable ─────────
interface Row {
  id: string
  name: string
  cpu: number | null
  tags: { env: string }
}
const ROWS: Row[] = [
  { id: 'r1', name: 'pod-10', cpu: 30, tags: { env: 'prod' } },
  { id: 'r2', name: 'pod-2', cpu: null, tags: { env: 'dev' } },
  { id: 'r3', name: 'pod-1', cpu: 90, tags: { env: 'prod' } },
  { id: 'r4', name: 'pod-3', cpu: 10, tags: { env: 'dev' } },
]
const COLS: DataColumn<Row>[] = [
  { key: 'name', title: '名称', dataIndex: 'name', sorter: true, fixed: 'left', width: 120 },
  { key: 'cpu', title: 'CPU', dataIndex: 'cpu', sorter: (a, b) => (a.cpu ?? -1) - (b.cpu ?? -1), width: 80 },
  {
    key: 'env',
    title: '环境',
    dataIndex: ['tags', 'env'],
    filters: [{ text: '生产', value: 'prod' }],
    onFilter: (v, r) => r.tags.env === v,
    fixed: 'right',
    width: 90,
  },
]

function makeTable(state: { sorting?: { id: string; desc: boolean }[]; columnFilters?: { id: string; value: unknown }[]; pageIndex?: number; pageSize?: number }) {
  const table = createTable<Row>({
    data: ROWS,
    columns: toColumnDefs(COLS),
    getRowId: (r: Row, i: number) => rowIdOf('id', r, i),
    state: { sorting: state.sorting ?? [], columnFilters: state.columnFilters ?? [], pagination: { pageIndex: state.pageIndex ?? 0, pageSize: state.pageSize ?? 20 }, columnPinning: {}, columnVisibility: {}, columnOrder: {}, rowSelection: {}, expanded: {}, grouping: [], globalFilter: undefined, columnSizing: {}, columnSizingInfo: {} as never, rowPinning: {} } as never,
    onStateChange: () => {},
    renderFallbackValue: null,
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: getSortedRowModel(),
    getFilteredRowModel: getFilteredRowModel(),
    getPaginationRowModel: getPaginationRowModel(),
  } as never)
  return table
}

test('DataTable model: rowKey, nested dataIndex, default and custom sorters, filters and client pagination', () => {
  assert.equal(rowIdOf('id', ROWS[0], 0), 'r1')
  assert.equal(rowIdOf((r: Row) => `k-${r.name}`, ROWS[0], 0), 'k-pod-10')
  assert.equal(rowIdOf(undefined, ROWS[0], 7), '7')
  assert.equal(getByPath(ROWS[0], ['tags', 'env']), 'prod')
  assert.equal(getByPath(ROWS[0], 'tags.env'), 'prod')
  assert.equal(getByPath(null, 'a.b'), undefined)
  assert.ok(defaultCompare('pod-2', 'pod-10') < 0, 'numeric-aware string compare')
  assert.ok(defaultCompare(null, 1) > 0, 'null sorts last in ascending')

  const asc = makeTable({ sorting: [{ id: 'name', desc: false }] }).getRowModel().rows.map((r) => r.id)
  assert.deepEqual(asc, ['r3', 'r2', 'r4', 'r1'])
  const desc = makeTable({ sorting: [{ id: 'cpu', desc: true }] }).getRowModel().rows.map((r) => r.id)
  assert.deepEqual(desc, ['r3', 'r1', 'r4', 'r2'])
  const filtered = makeTable({ columnFilters: [{ id: 'env', value: ['prod'] }] }).getRowModel().rows.map((r) => r.id)
  assert.deepEqual(filtered, ['r1', 'r3'])
  const page2 = makeTable({ pageIndex: 1, pageSize: 3 }).getRowModel().rows.map((r) => r.id)
  assert.deepEqual(page2, ['r4'])
})

test('DataTable model: sort cycle, sticky offsets, selection helpers and header-persistent skeleton ids', () => {
  assert.equal(nextSortOrder(null), 'ascend')
  assert.equal(nextSortOrder('ascend'), 'descend')
  assert.equal(nextSortOrder('descend'), null)
  assert.equal(nextSortOrder(null, ['descend']), 'descend')
  assert.equal(nextSortOrder('descend', ['descend']), null)

  const off = stickyOffsets(COLS)
  assert.deepEqual(off.get('name'), { left: 0, edge: true })
  assert.deepEqual(off.get('env'), { right: 0, edge: true })
  assert.equal(off.has('cpu'), false)
  const two = stickyOffsets([
    { key: 'a', title: 'a', fixed: 'left', width: 50 },
    { key: 'b', title: 'b', fixed: 'left', width: 70 },
    { key: 'y', title: 'y', fixed: 'right', width: 40 },
    { key: 'z', title: 'z', fixed: 'right', width: 60 },
  ] as DataColumn<Row>[])
  assert.equal(two.get('b')?.left, 50)
  assert.equal(two.get('y')?.right, 60)
  assert.equal(two.get('z')?.right, 0)
  // 最靠近滚动区的固定列（左侧最后一个 / 右侧第一个）可以不写 width；其余缺 width 的会让后面的偏移错位（P0d 第 8 条）
  assert.deepEqual(fixedColumnsMissingWidth([{ key: 'q', title: 'q', fixed: 'left' }] as DataColumn<Row>[]), [])
  assert.deepEqual(fixedColumnsMissingWidth([{ key: 'q', title: 'q', fixed: 'right' }] as DataColumn<Row>[]), [])
  assert.deepEqual(
    fixedColumnsMissingWidth([
      { key: 'a', title: 'a', fixed: 'left' },
      { key: 'b', title: 'b', fixed: 'left', width: 70 },
      { key: 'y', title: 'y', fixed: 'right', width: 40 },
      { key: 'z', title: 'z', fixed: 'right' },
    ] as DataColumn<Row>[]),
    ['a', 'z'],
    'a 在 b 前面、z 在 y 右边：它们的宽度决定别人的偏移，必须写',
  )

  assert.deepEqual(skeletonRowIds(3), ['__skeleton_0', '__skeleton_1', '__skeleton_2'])
  assert.deepEqual(skeletonRowIds(-1), [])
  assert.equal(selectionState(['a', 'b'], new Set(['a'])), 'some')
  assert.equal(selectionState(['a', 'b'], new Set(['a', 'b'])), 'all')
  assert.equal(selectionState([], new Set(['a'])), 'none')
  assert.deepEqual(togglePageSelection(['a', 'b'], ['x', 'a'], true).toSorted(), ['a', 'b', 'x'])
  assert.deepEqual(togglePageSelection(['a', 'b'], ['x', 'a'], false), ['x'])
})

// ───────── Combobox tags: tokenSeparators ─────────
test('Combobox tags: splitTokens trims, drops empties and duplicates, keeps order', () => {
  assert.deepEqual(splitTokens('a, b ,,c a', [',', ' ']), ['a', 'b', 'c'])
  assert.deepEqual(splitTokens('x;y', [';']), ['x', 'y'])
  assert.deepEqual(splitTokens('  one  ', []), ['one'])
  assert.deepEqual(splitTokens('   ', []), [])
  assert.deepEqual(splitTokens('', [',']), [])
})

// ───────── useMessage 兼容层（mock toast） ─────────
interface Call {
  type: string
  content: unknown
  opts: { id?: string | number; duration?: number; onAutoClose?: () => void; onDismiss?: () => void } | undefined
}
function mockToast() {
  const calls: Call[] = []
  const dismissed: Array<string | number | undefined> = []
  const fn = (type: string) => (content: unknown, opts?: Call['opts']) => {
    calls.push({ type, content, opts })
    return opts?.id ?? `id-${calls.length}`
  }
  return {
    calls,
    dismissed,
    toast: {
      success: fn('success'),
      error: fn('error'),
      warning: fn('warning'),
      info: fn('info'),
      loading: fn('loading'),
      dismiss: (id?: string | number) => dismissed.push(id),
    },
  }
}

test('useMessage compat: key updates in place, seconds convert to ms, 0 means persistent', () => {
  const m = mockToast()
  const message = createMessage(m.toast)
  message.loading({ content: '发布中', key: 'pub' })
  message.success({ content: '完成', key: 'pub', duration: 2 })
  assert.equal(m.calls[0].type, 'loading')
  assert.equal(m.calls[0].opts?.id, 'pub')
  assert.equal(m.calls[0].opts?.duration, Infinity, 'loading is persistent by default')
  assert.equal(m.calls[1].type, 'success')
  assert.equal(m.calls[1].opts?.id, 'pub', 'same key → same toast id (in-place update)')
  assert.equal(m.calls[1].opts?.duration, 2000)
  message.error('x')
  assert.equal(m.calls[2].opts?.duration, undefined, 'no duration → Toaster default (3000ms)')
  message.warning('w', 0)
  assert.equal(m.calls[3].opts?.duration, Infinity)
  message.info('i', 5)
  assert.equal(m.calls[4].opts?.duration, 5000)
})

test('useMessage compat: onClose via 3rd positional arg or config fires through both close paths; destroy/close dismiss', () => {
  const m = mockToast()
  const message = createMessage(m.toast)
  let closed = 0
  message.success('ok', 3, () => closed++)
  const opts = m.calls[0].opts!
  assert.equal(opts.duration, 3000)
  assert.equal(typeof opts.onAutoClose, 'function')
  assert.equal(opts.onAutoClose, opts.onDismiss, 'same callback for auto close and manual dismiss (sonner fires only one of them)')
  opts.onAutoClose!()
  assert.equal(closed, 1)
  message.success({ content: 'c', onClose: () => closed++ })
  m.calls[1].opts!.onDismiss!()
  assert.equal(closed, 2)
  const hide = message.info('bye')
  hide()
  assert.deepEqual(m.dismissed, ['id-3'])
  message.destroy('k')
  message.destroy()
  assert.deepEqual(m.dismissed.slice(1), ['k', undefined])
  message.open({ type: 'error', content: 'e', key: 'e1' })
  assert.equal(m.calls.at(-1)!.type, 'error')
})

// ───────── R2.5 回归与边界（审查 S24） ─────────
test('NumberInput: no rounding without an explicit precision (B5), strict default parser, NaN-safe stepping', () => {
  assert.equal(parseNumberText('0.5', {}), 0.5)
  assert.equal(parseNumberText('12.34', { min: 0, max: 100 }), 12.34)
  assert.equal(parseNumberText('0.5', { step: 1 }), 0.5, 'step alone must not round')
  assert.equal(parseNumberText('12.345', { precision: 2 }), 12.35)
  assert.equal(parseNumberText('-', {}), null)
  assert.equal(parseNumberText('.', {}), null)
  assert.equal(parseNumberText('1,5', {}), null, 'European decimal comma is not a thousands separator')
  assert.equal(parseNumberText('1 2', {}), null)
  assert.equal(parseNumberText('0x10', {}), null)
  assert.equal(parseNumberText('1e3', {}), null)
  assert.equal(parseNumberText('1,234', {}), 1234)
  assert.equal(stepNumber(Number.NaN, 1, { step: 1 }), 1)
  assert.equal(formatNumberText(5, { precision: 500 }), (5).toFixed(100), 'precision is clamped instead of throwing RangeError')
})

test('errorMessageOf: survives RHF errors that carry a DOM ref / cycles', () => {
  const ref: Record<string, unknown> = { name: 'x' }
  ref.self = ref
  const err = { type: 'required', ref, nested: { message: '必填' } }
  assert.equal(errorMessageOf(err), '必填')
  const cyc: Record<string, unknown> = {}
  cyc.again = cyc
  assert.equal(errorMessageOf(cyc), undefined)
})

test('errorMessageOf: useFieldArray array-level error lives on .root.message; own message wins, root.* other keys stay skipped', () => {
  // RHF 的数组整体错误：数组对象上挂 root（行错误是下标项）
  const arrayErr = Object.assign([undefined, { name: { message: '行内错误' } }], { root: { type: 'too_small', message: '至少一项' } })
  assert.equal(errorMessageOf(arrayErr), '至少一项', 'root.message is the array-level error and comes before row errors')
  assert.equal(errorMessageOf({ root: { message: '整体' } }), '整体')
  assert.equal(errorMessageOf({ message: '自身', root: { message: '整体' } }), '自身', "the field's own message wins")
  assert.equal(errorMessageOf({ root: { type: 'x' } }), undefined, 'root without a message is ignored')
  assert.equal(errorMessageOf({ root: { serverError: { message: '服务端' } } }), undefined, 'only root.message is read, not deeper root keys')
  assert.equal(errorMessageOf(Object.assign([{ name: { message: '行内错误' } }], { root: { type: 'x' } })), '行内错误', 'row errors still surface when root has no message')
})

test('createRemoteSearch: minChars goes idle, synchronous fetch throws are reported as errors', async () => {
  const log: string[] = []
  const s = createRemoteSearch<string>({
    debounceMs: 5,
    minChars: 2,
    fetch: (q) => {
      if (q === 'boom') throw new Error('sync')
      return Promise.resolve(q)
    },
    onStart: () => log.push('start'),
    onIdle: () => log.push('idle'),
    onResult: (r) => log.push(`result:${r}`),
    onError: (e) => log.push(`error:${(e as Error).message}`),
  })
  s.search('a')
  s.search('')
  await new Promise((r) => setTimeout(r, 20))
  assert.deepEqual(log, ['idle', 'idle'])
  s.search('boom')
  await new Promise((r) => setTimeout(r, 20))
  assert.deepEqual(log.slice(2), ['start', 'error:sync'])
})

test('DateRange model: ISO strings, dayjs tokens and end-of-day milliseconds', () => {
  assert.equal(toDate('2026-01-01T00:00:00')?.getFullYear(), 2026)
  assert.equal(toDate('not a date'), undefined)
  const d = new Date(2026, 0, 5, 15, 4, 9, 7)
  assert.equal(formatRange({ from: d }, 'YY/M/D h:m:s A'), '26/1/5 3:4:9 PM ~ ')
  assert.equal(formatRange({ from: d }, 'YYYY-MM-DD HH:mm:ss.SSS'), '2026-01-05 15:04:09.007 ~ ')
  assert.equal(endOfDay(d).getMilliseconds(), 999)
})

test('DataTable model: descending sort puts null first (TanStack inverts), and sortDirections trims the cycle', () => {
  assert.ok(defaultCompare(null, 1) > 0)
  assert.equal(nextSortOrder(null, ['descend']), 'descend')
  assert.equal(nextSortOrder('descend', ['descend']), null)
  const sorted = makeTable({ sorting: [{ id: 'cpu', desc: true }] }).getRowModel().rows.map((r) => r.id)
  assert.deepEqual(sorted, ['r3', 'r1', 'r4', 'r2'], 'custom sorter treats null as -1, so it stays last in desc order')
  const total = makeTable({ columnFilters: [{ id: 'env', value: ['prod'] }] }).getPrePaginationRowModel().rows.length
  assert.equal(total, 2, 'pagination total must follow the filtered row count (S8)')
})

test('ESLint known limits (documented): constant-passed className and split cn() arguments are NOT caught', async () => {
  const { ESLint } = await import('eslint')
  const eslint = new ESLint({ cwd: new URL('..', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1') })
  const lint = async (code: string) =>
    (await eslint.lintText(code, { filePath: `${new URL('..', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')}src/views/__probe__.tsx` }))[0].messages.filter((m) => m.ruleId === 'no-restricted-syntax')
  // 这些写法需要类型/数据流分析才能拦住；DESIGN §4.2 把它们登记为已知限制，这里固化「当前放行」的事实，避免被误认为已拦住
  assert.equal((await lint("const cls = 'font-bold'\nexport const a = <div className={cls} />\n")).length, 0)
  assert.equal((await lint("export const a = <div className={cn('bg-[var(--cds-surface-2)]', 'text-[#fff]')} />\n")).length, 0)
  // 这些在 R2.5 补上了
  assert.ok((await lint('export const a = <div className="font-bold!" />\n')).length > 0)
  assert.ok((await lint('export const a = <div className="font-[750]" />\n')).length > 0, 'any arbitrary 7xx/8xx/9xx weight is rejected')
  assert.ok((await lint('export const a = <div className="font-[700]" />\n')).length > 0)
  assert.ok((await lint("export const a = <div className={twMerge('font-black')} />\n")).length > 0)
  assert.ok((await lint('export const a = <Foo labelClassName="font-extrabold" />\n')).length > 0)
  assert.ok((await lint('export const a = <Foo classNames={{ root: "font-bold" }} />\n')).length > 0)
  assert.ok((await lint('export const a = <SearchInput onKeyDown={(e) => { if (e.key === "Enter") go() }} />\n')).length > 0, 'SearchInput Enter without IME guard')
  assert.ok((await lint('export const a = <ComboboxPrimitive.Input onKeyDown={(e) => { if (e.key === "Enter") go() }} />\n')).length > 0, 'member-expression Input without IME guard')
  assert.ok((await lint('export const a = <InputGroupButton><X /></InputGroupButton>\n')).length === 0, 'children form of InputGroupButton without size="icon" is not an icon button')
  assert.ok((await lint('export const a = <InputGroupButton />\n')).length > 0)
  assert.equal((await lint('export const a = <Button size="icon" aria-labelledby="x"><X /></Button>\n')).length, 0, 'aria-labelledby is a valid accessible name (was a false positive)')
})

test('NumberInput parser (suggestion 1): thousands grouping must be well-formed', () => {
  assert.equal(parseNumberText('1,234', {}), 1234)
  assert.equal(parseNumberText('-1,234,567.5', {}), -1234567.5)
  assert.equal(parseNumberText(',123', {}), null, 'a leading comma is not a thousands separator')
  assert.equal(parseNumberText('0,500', {}), null, 'a group may not start with 0')
  assert.equal(parseNumberText('12,34', {}), null)
  assert.equal(parseNumberText('1,2345', {}), null)
})

test('DateRange model (suggestion 4): end-of-range time uses the same 999ms as endOfDay', () => {
  const day = new Date(2026, 0, 5)
  assert.equal(withTime(day, '23:59:59', true).getMilliseconds(), 999)
  assert.equal(withTime(day, '23:59:59').getMilliseconds(), 0, 'start side keeps 0ms')
  assert.equal(withTime(day, '12:30:10', true).getMilliseconds(), 0, 'only :59 seconds are treated as end of minute')
})
