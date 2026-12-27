// 统一日志查询 DSL 解析、Chips 双向序列化、旧版 /logs 深链转换与上下文自动补全
import type { LogTimePreset, LogViewMode } from '../api/logsTypes.ts'
import type { KeywordExprNode } from '../api/types.ts'
import { parseKeywordFormula } from './keywordExpr.ts'

export interface LogFilterChip { id: string; key: string; value: string; negated: boolean; isAttr: boolean; raw: string }
export interface ParsedLogQuery {
  raw: string; chips: LogFilterChip[]; freeTerms: string[]; freeQueryText: string
  canonicalFacets: Record<string, string[]>; excludedFacets: Record<string, string[]>; errors: string[]
}
export interface LegacyParamsConversion {
  query: string; range: LogTimePreset; start: string; end: string; limit: number
  inlineContextSize: 0 | 3 | 5 | 10; viewMode: LogViewMode
  columns: string[]; hasDeepLink: boolean
}
export interface DslFieldMeta { name: string; label?: string; kind?: string; hits?: number }
export interface DslFieldValueMeta { value: string; hits?: number }
export interface DslAutocompleteSuggestion {
  kind: 'key' | 'value' | 'operator'; label: string; insertText: string
  replaceStart: number; replaceEnd: number; description?: string; hits?: number
}

export const CANONICAL_FACET_KEYS = [
  'source', 'status', 'service', 'ns', 'pod', 'container',
  'host', 'stream', 'trace_id',
] as const

export const FACET_KEY_META: ReadonlyArray<{ key: string; description: string; staticValues?: readonly string[] }> = [
  { key: 'status', description: '日志状态 (error / warn / info / debug / ok)', staticValues: ['error', 'warn', 'info', 'debug', 'ok'] },
  { key: 'service', description: '微服务名称' },
  { key: 'source', description: '日志来源 (kubernetes)', staticValues: ['kubernetes'] },
  { key: 'ns', description: 'Kubernetes 命名空间' },
  { key: 'pod', description: 'Pod 名称' },
  { key: 'container', description: '容器名称' },
  { key: 'host', description: '宿主机 / K8s 节点' },
  { key: 'stream', description: '容器标准输出流 (stdout / stderr)', staticValues: ['stdout', 'stderr'] },
  { key: 'trace_id', description: '分布式链路 Trace ID' },
]

const KEY_ALIAS_MAP: Record<string, string> = {
  source: 'source', status: 'status', level: 'status', service: 'service', app: 'service',
  host: 'host', node: 'host', ns: 'ns', namespace: 'ns', pod: 'pod', container: 'container',
  stream: 'stream', trace_id: 'trace_id', traceid: 'trace_id',
}
const SOURCE_ALIASES: Record<string, string> = { k8s: 'kubernetes', kubernetes: 'kubernetes' }
const STATUS_ALIASES: Record<string, string> = {
  warning: 'warn', warn: 'warn', err: 'error', error: 'error', fatal: 'error', panic: 'error', trace: 'debug', debug: 'debug', info: 'info', ok: 'ok',
}
const VALID_PRESETS = new Set<LogTimePreset>(['15m', '30m', '1h', '6h', '24h', '7d', 'custom'])
const VALID_VIEW_MODES = new Set<LogViewMode>(['list', 'patterns', 'analytics'])

export function canonicalizeFacetKey(rawKey: string): { key: string; isAttr: boolean; isKnown: boolean } {
  const trimmed = rawKey.trim()
  if (trimmed.startsWith('@')) return { key: trimmed, isAttr: true, isKnown: trimmed.length > 1 }
  const canonical = KEY_ALIAS_MAP[trimmed.toLowerCase()]
  return canonical ? { key: canonical, isAttr: false, isKnown: true } : { key: trimmed, isAttr: false, isKnown: false }
}

export function canonicalizeFacetValue(canonicalKey: string, rawValue: string): string {
  const val = rawValue.trim(), lower = val.toLowerCase()
  if (canonicalKey === 'source') return SOURCE_ALIASES[lower] ?? val
  if (canonicalKey === 'status') return STATUS_ALIASES[lower] ?? val
  return val
}

const escapeQuoted = (val: string) => val.replace(/\\/g, '\\\\').replace(/"/g, '\\"')
const isOpWord = (v: string) => { const u = v.toUpperCase(); return u === 'AND' || u === 'OR' || u === 'NOT' }
const formatFacetValue = (v: string) => (!v ? '""' : (/[\s()"'\\]/.test(v) || v.startsWith('-') || isOpWord(v)) ? `"${escapeQuoted(v)}"` : v)
export const formatFreeTextTerm = (v: string) => (!v ? '""' : (/[\s()"'\\:]/.test(v) || /^[/@-]/.test(v) || isOpWord(v)) ? `"${escapeQuoted(v)}"` : v)

function makeChip(key: string, value: string, negated: boolean, isAttr: boolean, raw: string, occurrence = 0): LogFilterChip {
  const base = `${negated ? '-' : ''}${key}:${value}`
  return { id: occurrence > 0 ? `${base}#${occurrence}` : base, key, value, negated, isAttr, raw }
}

function readQuotedSegment(input: string, start: number): { value: string; end: number; closed: boolean } {
  const quote = input[start]
  let i = start + 1, out = ''
  while (i < input.length) {
    const ch = input[i]
    if (ch === '\\' && i + 1 < input.length && (input[i + 1] === quote || input[i + 1] === '\\')) { out += input[i + 1]; i += 2; continue }
    if (ch === quote) return { value: out, end: i + 1, closed: true }
    out += ch; i += 1
  }
  return { value: out, end: i, closed: false }
}

function readBalancedParenGroup(input: string, start: number): { raw: string; end: number; closed: boolean } {
  let depth = 0, i = start, quote: string | null = null
  while (i < input.length) {
    const ch = input[i]
    if (quote) { if (ch === '\\') { i += 2; continue } if (ch === quote) quote = null }
    else if (ch === '"' || ch === "'") quote = ch
    else if (ch === '(') depth += 1
    else if (ch === ')') { depth -= 1; if (depth === 0) return { raw: input.slice(start, i + 1), end: i + 1, closed: true } }
    i += 1
  }
  return { raw: input.slice(start, i), end: i, closed: false }
}

function readRegexOrBareToken(input: string, start: number): { raw: string; end: number } {
  if (input[start] === '/') {
    let i = start + 1, inClass = false
    while (i < input.length) {
      const ch = input[i]
      if (ch === '\\' && i + 1 < input.length) { i += 2; continue }
      if (ch === '[' && !inClass) inClass = true
      else if (ch === ']' && inClass) inClass = false
      else if (ch === '/' && !inClass) {
        i += 1
        if (input[i] === 'i') i += 1
        if (i >= input.length || /[\s)]/.test(input[i])) return { raw: input.slice(start, i), end: i }
        break
      } else if (/\s/.test(ch)) break
      i += 1
    }
  }
  let end = start
  while (end < input.length && !/[\s()]/.test(input[end])) end += 1
  return { raw: input.slice(start, end), end }
}

function tryReadFacetAt(input: string, start: number, negatedPrefix: boolean) {
  let i = start, hasMinus = false
  if (!negatedPrefix && input[i] === '-') { hasMinus = true; i += 1 }
  const keyStart = i
  if (input[i] === '@') { i += 1; while (i < input.length && /[A-Za-z0-9_.-]/.test(input[i])) i += 1; if (i === keyStart + 1) return null }
  else { while (i < input.length && /[A-Za-z0-9_]/.test(input[i])) i += 1; if (i === keyStart) return null }
  if (input[i] !== ':') return null
  const rawKey = input.slice(keyStart, i), km = canonicalizeFacetKey(rawKey), valStart = i + 1
  if (!km.isKnown || valStart >= input.length || /[\s)]/.test(input[valStart])) return null
  const negated = negatedPrefix || hasMinus
  const build = (vals: string[], raw: string) => vals.map((v) => makeChip(km.key, canonicalizeFacetValue(km.key, v), negated, km.isAttr, raw))

  if (input[valStart] === '(') {
    let cur = valStart + 1, closed = false, unclosedQuote = false
    const values: string[] = []
    while (cur < input.length) {
      while (cur < input.length && /[\s,]/.test(input[cur])) cur += 1
      if (cur >= input.length) break
      if (input[cur] === ')') { closed = true; cur += 1; break }
      if (input[cur] === '"' || input[cur] === "'") {
        const q = readQuotedSegment(input, cur); cur = q.end
        if (q.value) values.push(q.value)
        if (!q.closed) { unclosedQuote = true; break }
        continue
      }
      const ws = cur
      while (cur < input.length && !/[\s),]/.test(input[cur])) cur += 1
      const w = input.slice(ws, cur)
      if (w && w !== 'OR' && w !== 'or' && w !== '||') values.push(w)
    }
    const raw = input.slice(start, cur)
    const err = unclosedQuote ? `属性过滤 ${rawKey}:(...) 引号未闭合`
      : values.length === 0 ? (closed ? `属性过滤 ${rawKey}:() 不能为空` : `属性过滤 ${rawKey}:( 缺少闭合括号`)
        : closed ? undefined : `属性过滤 ${rawKey}:( 缺少闭合括号`
    return { chips: build(values, raw), raw, end: cur, error: err }
  }
  if (input[valStart] === '"' || input[valStart] === "'") {
    const q = readQuotedSegment(input, valStart), raw = input.slice(start, q.end), cv = canonicalizeFacetValue(km.key, q.value)
    return { chips: cv ? build([cv], raw) : [], raw, end: q.end, error: q.closed ? undefined : `属性过滤 ${rawKey} 引号未闭合` }
  }
  let end = valStart
  while (end < input.length && !/[\s()]/.test(input[end])) end += 1
  const raw = input.slice(start, end), cv = canonicalizeFacetValue(km.key, input.slice(valStart, end))
  return { chips: cv ? build([cv], raw) : [], raw, end }
}

type SegmentItem = { kind: 'chip'; chips: LogFilterChip[]; raw: string } | { kind: 'op'; op: 'AND' | 'OR' } | { kind: 'free'; text: string }

function readNonFacetSegment(raw: string, start: number, prefixEnd: number, errors: string[]): { item: SegmentItem; end: number } {
  if (raw[start] === '-' && (raw[start + 1] === '"' || raw[start + 1] === "'")) {
    const qs = readQuotedSegment(raw, start + 1); if (!qs.closed) errors.push('排除短语引号未闭合')
    return { item: { kind: 'free', text: raw.slice(prefixEnd, qs.end) }, end: qs.end }
  }
  if ((raw[start] === '-' && raw[start + 1] === '(') || raw[start] === '(') {
    const grp = readBalancedParenGroup(raw, raw[start] === '-' ? start + 1 : start); if (!grp.closed) errors.push('括号 `(` 未闭合')
    return { item: { kind: 'free', text: raw.slice(prefixEnd, grp.end) }, end: grp.end }
  }
  if (raw[start] === '"' || raw[start] === "'") {
    const qs = readQuotedSegment(raw, start); if (!qs.closed) errors.push('引号未闭合')
    return { item: { kind: 'free', text: raw.slice(prefixEnd, qs.end) }, end: qs.end }
  }
  const tok = readRegexOrBareToken(raw, start)
  return { item: { kind: 'free', text: raw.slice(prefixEnd, tok.end) }, end: tok.end }
}

export function parseLogQueryDsl(q: string): ParsedLogQuery {
  const raw = q ?? '', errors: string[] = [], items: SegmentItem[] = []
  for (let i = 0, n = raw.length; i < n;) {
    while (i < n && /\s/.test(raw[i])) i += 1
    if (i >= n) break
    if (raw.startsWith('NOT', i) && (i + 3 === n || /\s/.test(raw[i + 3]))) {
      let after = i + 3; while (after < n && /\s/.test(raw[after])) after += 1
      if (after >= n) { items.push({ kind: 'free', text: 'NOT' }); break }
      const facet = tryReadFacetAt(raw, after, true)
      if (facet) {
        if (facet.error) errors.push(facet.error)
        items.push({ kind: 'chip', chips: facet.chips, raw: raw.slice(i, facet.end) }); i = facet.end; continue
      }
      const seg = readNonFacetSegment(raw, after, i, errors); items.push(seg.item); i = seg.end; continue
    }
    const facet = tryReadFacetAt(raw, i, false)
    if (facet) {
      if (facet.error) errors.push(facet.error)
      items.push(facet.chips.length > 0 ? { kind: 'chip', chips: facet.chips, raw: facet.raw } : { kind: 'free', text: facet.raw })
      i = facet.end; continue
    }
    if (raw[i] === ')') { errors.push('多余的右括号 `)`'); items.push({ kind: 'free', text: ')' }); i += 1; continue }
    if (raw[i] === '-' || raw[i] === '(' || raw[i] === '"' || raw[i] === "'") {
      const seg = readNonFacetSegment(raw, i, i, errors); items.push(seg.item); i = seg.end; continue
    }
    const tok = readRegexOrBareToken(raw, i)
    if (tok.raw === 'AND' || tok.raw === '&&') items.push({ kind: 'op', op: 'AND' })
    else if (tok.raw === 'OR' || tok.raw === '||') items.push({ kind: 'op', op: 'OR' })
    else if (tok.raw) items.push({ kind: 'free', text: tok.raw })
    i = tok.end
  }

  // 同 Key 顶层 OR 归并为多值芯片；跨 Key / 混合 OR 保留原表达式
  const resolved: SegmentItem[] = []
  for (let idx = 0; idx < items.length;) {
    const next = items[idx + 1]
    if (next?.kind === 'op' && next.op === 'OR') {
      const chain: SegmentItem[] = [items[idx]]; let cursor = idx + 1
      while (cursor + 1 < items.length && items[cursor].kind === 'op' && (items[cursor] as { kind: 'op'; op: 'AND' | 'OR' }).op === 'OR') {
        chain.push(items[cursor + 1]); cursor += 2
      }
      const samePosKey = chain.every((c) => c.kind === 'chip' && c.chips.every((ch) => !ch.negated)) &&
        new Set(chain.flatMap((c) => (c.kind === 'chip' ? c.chips.map((ch) => ch.key) : []))).size === 1
      if (samePosKey) resolved.push({ kind: 'chip', chips: chain.flatMap((c) => (c.kind === 'chip' ? c.chips : [])), raw: '' })
      else chain.forEach((it, k) => { if (k > 0) resolved.push({ kind: 'op', op: 'OR' }); resolved.push(it.kind === 'chip' ? { kind: 'free', text: it.raw } : it) })
      idx = cursor; continue
    }
    resolved.push(items[idx]); idx += 1
  }

  const rawChips: LogFilterChip[] = [], freeItems: Array<{ kind: 'free'; text: string } | { kind: 'op'; op: 'AND' | 'OR' }> = []
  for (const item of resolved) {
    if (item.kind === 'chip') rawChips.push(...item.chips)
    else if (item.kind === 'op') { if (freeItems[freeItems.length - 1]?.kind === 'free') freeItems.push(item) }
    else freeItems.push(item)
  }
  while (freeItems[freeItems.length - 1]?.kind === 'op') freeItems.pop()

  const freeTerms = freeItems.map((it) => (it.kind === 'free' ? it.text : it.op)), seenCounts = new Map<string, number>()
  const chips: LogFilterChip[] = [], canonicalFacets: Record<string, string[]> = {}, excludedFacets: Record<string, string[]> = {}
  for (const ch of rawChips) {
    const sig = `${ch.negated ? '-' : ''}${ch.key}:${ch.value}`, count = seenCounts.get(sig) ?? 0
    seenCounts.set(sig, count + 1)
    chips.push(makeChip(ch.key, ch.value, ch.negated, ch.isAttr, ch.raw, count))
    const map = ch.negated ? excludedFacets : canonicalFacets
    if (!map[ch.key]) map[ch.key] = []
    if (!map[ch.key].includes(ch.value)) map[ch.key].push(ch.value)
  }
  return { raw, chips, freeTerms, freeQueryText: freeTerms.join(' '), canonicalFacets, excludedFacets, errors }
}

export function serializeChipsAndText(chips: readonly LogFilterChip[], freeTextOrTerms?: string | readonly string[]): string {
  const parts: string[] = [], posByKey = new Map<string, string[]>(), seenNeg = new Set<string>()
  const tokens: Array<{ type: 'pos'; key: string } | { type: 'neg'; key: string; value: string }> = []
  for (const chip of chips) {
    if (!chip.key || !chip.value) continue
    if (chip.negated) {
      const sig = `${chip.key}\0${chip.value}`
      if (!seenNeg.has(sig)) { seenNeg.add(sig); tokens.push({ type: 'neg', key: chip.key, value: chip.value }) }
      continue
    }
    let list = posByKey.get(chip.key)
    if (!list) { list = []; posByKey.set(chip.key, list); tokens.push({ type: 'pos', key: chip.key }) }
    if (!list.includes(chip.value)) list.push(chip.value)
  }
  for (const tok of tokens) {
    if (tok.type === 'neg') parts.push(`-${tok.key}:${formatFacetValue(tok.value)}`)
    else {
      const vals = posByKey.get(tok.key) ?? []
      parts.push(vals.length === 1 ? `${tok.key}:${formatFacetValue(vals[0])}` : `${tok.key}:(${vals.map(formatFacetValue).join(' OR ')})`)
    }
  }
  const freeStr = Array.isArray(freeTextOrTerms) ? freeTextOrTerms.join(' ').trim() : (typeof freeTextOrTerms === 'string' ? freeTextOrTerms.trim() : '')
  if (freeStr) parts.push(freeStr)
  return parts.join(' ')
}

const mutateFacetChips = (q: string, fn: (chips: LogFilterChip[]) => LogFilterChip[]) => {
  const parsed = parseLogQueryDsl(q)
  return serializeChipsAndText(fn(parsed.chips), parsed.freeTerms)
}

export const removeChipFromQuery = (q: string, chip: Pick<LogFilterChip, 'id' | 'key' | 'value' | 'negated'> | string): string =>
  mutateFacetChips(q, (chips) =>
    chips.filter((c) => (typeof chip === 'string' ? c.id !== chip : !(chip.id && c.id === chip.id) && !(c.key === chip.key && c.value === chip.value && c.negated === chip.negated))),
  )

function updateFacetChip(q: string, rawKey: string, rawVal: string, mode: 'toggle' | 'only' | 'exclude' | 'attrNeg' | 'attrPos'): string {
  const isAttrMode = mode === 'attrNeg' || mode === 'attrPos'
  const km = isAttrMode
    ? { key: rawKey.trim().startsWith('@') ? rawKey.trim() : `@${rawKey.trim()}`, isAttr: true }
    : canonicalizeFacetKey(rawKey)
  const val = isAttrMode ? rawVal.trim() : canonicalizeFacetValue(km.key, rawVal)
  if (!val || km.key === '@') return q.trim()
  return mutateFacetChips(q, (chips) => {
    if (mode === 'toggle') {
      const hasPos = chips.some((c) => !c.negated && c.key === km.key && c.value === val)
      const rest = chips.filter((c) => !(c.key === km.key && c.value === val))
      return hasPos ? rest : [...rest, makeChip(km.key, val, false, km.isAttr, `${km.key}:${formatFacetValue(val)}`)]
    }
    if (mode === 'only') {
      return [...chips.filter((c) => !(c.key === km.key && (!c.negated || c.value === val))), makeChip(km.key, val, false, km.isAttr, `${km.key}:${formatFacetValue(val)}`)]
    }
    const neg = mode === 'exclude' || mode === 'attrNeg'
    return [...chips.filter((c) => !(c.key === km.key && c.value === val)), makeChip(km.key, val, neg, km.isAttr, `${neg ? '-' : ''}${km.key}:${formatFacetValue(val)}`)]
  })
}

export const toggleFacetValue = (q: string, key: string, value: string): string => updateFacetChip(q, key, value, 'toggle')
export const onlyFacetValue = (q: string, key: string, value: string): string => updateFacetChip(q, key, value, 'only')
export const excludeFacetValue = (q: string, key: string, value: string): string => updateFacetChip(q, key, value, 'exclude')
export const addAttrChip = (q: string, attrKey: string, attrVal: string, negated = false): string =>
  updateFacetChip(q, attrKey, attrVal, negated ? 'attrNeg' : 'attrPos')

function escapeRegexSlashes(pattern: string): string {
  let out = ''
  for (let i = 0; i < pattern.length; i += 1) {
    if (pattern[i] === '\\' && i + 1 < pattern.length) { out += pattern[i] + pattern[i + 1]; i += 1; continue }
    out += pattern[i] === '/' ? '\\/' : pattern[i]
  }
  return out
}

type AnyKeywordNode = KeywordExprNode | { type: 'group'; op?: 'and' | 'or'; id?: string; children: AnyKeywordNode[] }

function compileExprNode(node: AnyKeywordNode | null | undefined, parentOp?: 'and' | 'or'): string {
  if (!node) return ''
  if (node.type === 'term') {
    if (node.enabled === false || !node.value) return ''
    if (node.matchMode === 'regex') return `/${escapeRegexSlashes(node.value)}/${node.caseSensitive ? '' : 'i'}`
    if (node.matchMode === 'phrase') return `"${escapeQuoted(node.value)}"`
    return formatFreeTextTerm(node.value)
  }
  const op: 'and' | 'or' = node.type === 'group' ? (node.op === 'or' ? 'or' : 'and') : node.type
  const parts = (node.children ?? []).map((c) => compileExprNode(c, op)).filter(Boolean)
  if (parts.length <= 1) return parts[0] ?? ''
  const body = parts.join(op === 'or' ? ' OR ' : ' AND ')
  return op === 'or' || (parentOp && parentOp !== op) ? `(${body})` : body
}

export const keywordExprToDsl = (node: KeywordExprNode | null | undefined): string => compileExprNode(node)

function parseExcludesFromParams(sp: URLSearchParams): string[] {
  const rawExcl = sp.get('excl')
  if (rawExcl) {
    try {
      const parsed = JSON.parse(rawExcl)
      if (Array.isArray(parsed)) return parsed.filter((x): x is string => typeof x === 'string' && x.trim().length > 0).map((x) => x.trim())
    } catch { return rawExcl.split(',').map((s) => s.trim()).filter(Boolean) }
  }
  const single = sp.get('exclude')?.trim()
  return single ? [single] : []
}

export function legacyParamsToUnifiedQuery(searchParams: URLSearchParams): LegacyParamsConversion {
  const tab = (searchParams.get('tab') ?? '').trim().toLowerCase()
  const rawRange = (searchParams.get('range') ?? '').trim() as LogTimePreset
  const start = (searchParams.get('start') ?? '').trim(), end = (searchParams.get('end') ?? '').trim()
  const limitNum = Number(searchParams.get('limit'))
  const limit = Number.isFinite(limitNum) && limitNum > 0 ? Math.min(1000, Math.floor(limitNum)) : 200
  const ctxRaw = searchParams.get('ctx')
  const inlineContextSize: 0 | 3 | 5 | 10 = ctxRaw === '3' ? 3 : ctxRaw === '5' ? 5 : ctxRaw === '10' ? 10 : 0
  const rawView = (searchParams.get('view') ?? '').trim() as LogViewMode
  const viewMode: LogViewMode = VALID_VIEW_MODES.has(rawView) ? rawView : 'list'
  const columns = (searchParams.get('cols') ?? '').split(',').map((s) => s.trim()).filter(Boolean)
  const range: LogTimePreset = VALID_PRESETS.has(rawRange) ? rawRange : (start || end) ? 'custom' : '15m'

  if (searchParams.has('q')) {
    const query = (searchParams.get('q') ?? '').trim()
    const hasDeepLink = Boolean(query || start || end || rawRange || searchParams.has('view') || columns.length > 0)
    return { query, range, start, end, limit, inlineContextSize, viewMode, columns, hasDeepLink }
  }

  const chips: LogFilterChip[] = []
  const pushChip = (k: string, v: string) => { const t = v.trim(); if (t) chips.push(makeChip(k, canonicalizeFacetValue(k, t), false, false, `${k}:${formatFacetValue(t)}`)) }
  if (tab === 'k8s') pushChip('source', 'kubernetes')
  pushChip('ns', searchParams.get('namespace') ?? searchParams.get('ns') ?? '')
  pushChip('service', searchParams.get('app') ?? '')
  for (const k of ['pod', 'container', 'host']) pushChip(k, searchParams.get(k) ?? '')

  const rawExpr = searchParams.get('qexpr')?.trim() ?? '', rawFormula = searchParams.get('qf')?.trim() ?? ''
  let keywordCompiled = ''
  if (searchParams.get('qmode') === 'formula' && rawFormula) {
    const pf = parseKeywordFormula(rawFormula); keywordCompiled = pf.expr ? keywordExprToDsl(pf.expr) : rawFormula
  } else if (rawExpr) {
    try { keywordCompiled = keywordExprToDsl(JSON.parse(rawExpr) as KeywordExprNode) } catch { /* ignore invalid JSON */ }
  }
  if (!keywordCompiled && rawFormula) { const pf = parseKeywordFormula(rawFormula); keywordCompiled = pf.expr ? keywordExprToDsl(pf.expr) : rawFormula }
  if (!keywordCompiled) { const kw = (searchParams.get('keyword') ?? searchParams.get('kw') ?? '').trim(); if (kw) keywordCompiled = formatFreeTextTerm(kw) }

  const freeParts = [...(keywordCompiled ? [keywordCompiled] : []), ...parseExcludesFromParams(searchParams).map((ex) => `-${formatFreeTextTerm(ex)}`)]
  const query = serializeChipsAndText(chips, freeParts)
  const hasDeepLink = Boolean(query || tab === 'k8s' || start || end || rawRange || searchParams.has('view'))
  return { query, range, start, end, limit, inlineContextSize, viewMode, columns, hasDeepLink }
}

export function getDslAutocompleteSuggestions(
  input: string, cursorPos: number, knownFields: readonly (string | DslFieldMeta)[] = [],
  fieldValuesCache: Record<string, readonly (string | DslFieldValueMeta)[]> = {},
): DslAutocompleteSuggestion[] {
  const pos = Math.max(0, Math.min(cursorPos, input.length))
  let tokenStart = pos, tokenEnd = pos
  while (tokenStart > 0 && !/[\s(]/.test(input[tokenStart - 1])) tokenStart -= 1
  while (tokenEnd < input.length && !/[\s)]/.test(input[tokenEnd])) tokenEnd += 1

  const prefix = input.slice(tokenStart, pos)
  const groupMatch = input.slice(0, pos).match(/(?:^|\s)(-?)([@A-Za-z0-9_.-]+):\(([^)]*)$/)
  const colonMatch = prefix.match(/^(-?)([@A-Za-z0-9_.-]+):(.*)$/)
  if (colonMatch || groupMatch) {
    const negPrefix = colonMatch ? colonMatch[1] : groupMatch![1], rawKey = colonMatch ? colonMatch[2] : groupMatch![2]
    const rawValTail = colonMatch ? colonMatch[3] : (groupMatch![3].split(/(?:\s+OR\s+|\s+)/i).pop() ?? '')
    const replaceStart = colonMatch ? tokenStart : pos - rawValTail.length, replaceEnd = colonMatch ? tokenEnd : pos
    const km = canonicalizeFacetKey(rawKey), searchVal = rawValTail.replace(/^["']/, '').toLowerCase()
    const valueMap = new Map<string, { value: string; hits?: number }>()
    for (const v of FACET_KEY_META.find((m) => m.key === km.key)?.staticValues ?? []) valueMap.set(v, { value: v })
    for (const ck of [km.key, rawKey, km.key.replace(/^@/, '')]) {
      for (const item of fieldValuesCache[ck] ?? []) {
        const val = typeof item === 'string' ? item : item.value, hits = typeof item === 'string' ? undefined : item.hits
        if (val && !valueMap.has(val)) valueMap.set(val, { value: val, hits })
      }
    }
    return Array.from(valueMap.values())
      .filter((it) => !searchVal || it.value.toLowerCase().includes(searchVal))
      .toSorted((a, b) => (a.value.toLowerCase().startsWith(searchVal) ? 0 : 1) - (b.value.toLowerCase().startsWith(searchVal) ? 0 : 1) || (b.hits ?? 0) - (a.hits ?? 0) || a.value.localeCompare(b.value))
      .slice(0, 15)
      .map((it) => ({
        kind: 'value' as const, label: it.value, replaceStart, replaceEnd, hits: it.hits,
        insertText: colonMatch ? `${negPrefix}${km.key}:${formatFacetValue(it.value)} ` : formatFacetValue(it.value),
      }))
  }

  const negPrefix = prefix.startsWith('-') ? '-' : '', barePrefix = (negPrefix ? prefix.slice(1) : prefix).toLowerCase()
  const suggestions: DslAutocompleteSuggestion[] = [], seenKeys = new Set<string>()
  if (!barePrefix.startsWith('@')) {
    for (const m of FACET_KEY_META) {
      if (!barePrefix || m.key.startsWith(barePrefix)) {
        seenKeys.add(m.key)
        suggestions.push({ kind: 'key', label: `${m.key}:`, insertText: `${negPrefix}${m.key}:`, replaceStart: tokenStart, replaceEnd: tokenEnd, description: m.description })
      }
    }
  }
  for (const f of knownFields) {
    const name = typeof f === 'string' ? f : f.name; if (!name) continue
    const km = canonicalizeFacetKey(name); if (km.isKnown && !km.isAttr) continue
    const attrKey = name.startsWith('@') ? name : `@${name}`
    if (!seenKeys.has(attrKey) && (!barePrefix || attrKey.toLowerCase().includes(barePrefix))) {
      seenKeys.add(attrKey)
      suggestions.push({ kind: 'key', label: `${attrKey}:`, insertText: `${negPrefix}${attrKey}:`, replaceStart: tokenStart, replaceEnd: tokenEnd, description: typeof f === 'string' ? undefined : f.label, hits: typeof f === 'string' ? undefined : f.hits })
    }
  }
  if (!barePrefix || barePrefix === '@') {
    suggestions.push({ kind: 'key', label: '@', insertText: `${negPrefix}@`, replaceStart: tokenStart, replaceEnd: tokenEnd, description: '按结构化扩展字段过滤 (如 @http.status:500)' })
  }
  if (!negPrefix && barePrefix && !barePrefix.startsWith('@')) {
    for (const op of ['AND', 'OR', 'NOT'] as const) {
      if (op.toLowerCase().startsWith(barePrefix)) suggestions.push({ kind: 'operator', label: op, insertText: `${op} `, replaceStart: tokenStart, replaceEnd: tokenEnd, description: op === 'NOT' ? '排除条件' : `布尔运算符 ${op}` })
    }
  }
  return suggestions.slice(0, 15)
}
