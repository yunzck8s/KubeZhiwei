import type { KeywordExprNode, KeywordMatchMode } from '../api/types'

export interface KeywordTermItem {
  id: string
  value: string
  matchMode: KeywordMatchMode
  caseSensitive: boolean
  enabled: boolean
}

export interface KeywordStage {
  id: string
  terms: KeywordTermItem[]
  draft: string
}

export interface KeywordQueryState {
  mode: 'visual' | 'formula'
  stages: KeywordStage[]
  formula: string
  excludes: string[]
  excludeDraft: string
}

export interface HighlightMatcher {
  id: string
  stageIndex: number
  regex: RegExp
}

export interface KeywordHistoryEntry {
  id: string
  scope: 'k8s'
  summary: string
  mode: 'visual' | 'formula'
  formula: string
  expr: KeywordExprNode | null
  excludes: string[]
  savedAt: number
}

const HISTORY_STORAGE_KEY = 'kubea_logs_query_history_v1'
const MAX_HISTORY_ITEMS = 15

let idSeq = 0
export function makeKeywordId(prefix = 'kw'): string {
  idSeq += 1
  return `${prefix}_${Date.now().toString(36)}_${idSeq.toString(36)}`
}

export function createTermItem(
  value: string,
  opts?: Partial<Omit<KeywordTermItem, 'id' | 'value'>>,
): KeywordTermItem {
  return {
    id: makeKeywordId('term'),
    value,
    matchMode: opts?.matchMode ?? 'contains',
    caseSensitive: opts?.caseSensitive ?? false,
    enabled: opts?.enabled ?? true,
  }
}

export function createEmptyStage(terms: KeywordTermItem[] = [], draft = ''): KeywordStage {
  return {
    id: makeKeywordId('stg'),
    terms,
    draft,
  }
}

export function createInitialKeywordState(): KeywordQueryState {
  return {
    mode: 'visual',
    stages: [createEmptyStage()],
    formula: '',
    excludes: [],
    excludeDraft: '',
  }
}

// Check RE2 compatibility so users get instant inline diagnostics before hitting Go backend.
export function validateRegexRE2(pattern: string): string | null {
  if (!pattern) return '正则表达式不能为空'
  if (/\(\?[=!<]/.test(pattern)) {
    return '日志引擎使用 RE2 正则，不支持前瞻/后顾断言 (?= / ?! / ?<= / ?<!)'
  }
  if (/\\[1-9]/.test(pattern)) {
    return '日志引擎使用 RE2 正则，不支持反向引用 (\\1..)'
  }
  const jsSource = stripLeadingInlineFlags(pattern).pattern
  try {
    new RegExp(jsSource)
    return null
  } catch (err) {
    return err instanceof Error ? `正则语法错误: ${err.message}` : '正则语法错误'
  }
}

function stripLeadingInlineFlags(pattern: string): { pattern: string; forceIgnoreCase?: boolean } {
  const m = pattern.match(/^\(\?([i-]+)\)/)
  if (!m) return { pattern }
  const flagSpec = m[1]
  const rest = pattern.slice(m[0].length)
  if (flagSpec.includes('-i')) return { pattern: rest, forceIgnoreCase: false }
  if (flagSpec.includes('i')) return { pattern: rest, forceIgnoreCase: true }
  return { pattern: rest }
}

/**
 * Commit any non-empty draft strings inside stages and excludeDraft into chips,
 * returning an updated state if anything changed.
 */
export function commitKeywordDrafts(state: KeywordQueryState): KeywordQueryState {
  let mutated = false
  const nextStages = state.stages.map((stg) => {
    const trimmed = stg.draft.trim()
    if (!trimmed) return stg
    mutated = true
    return {
      ...stg,
      terms: [...stg.terms, parseQuickTokenToTerm(trimmed)],
      draft: '',
    }
  })
  let nextExcludes = state.excludes
  const exDraft = state.excludeDraft.trim()
  if (exDraft) {
    mutated = true
    if (!nextExcludes.includes(exDraft)) {
      nextExcludes = [...nextExcludes, exDraft]
    }
  }
  if (!mutated) return state
  return {
    ...state,
    stages: nextStages,
    excludes: nextExcludes,
    excludeDraft: '',
  }
}

function unescapeQuoted(val: string): string {
  return val.replace(/\\(["'\\])/g, '$1')
}

function hasUnescapedTrailingSlash(s: string, slashIdx: number): boolean {
  if (s[slashIdx] !== '/') return false
  let backslashes = 0
  for (let k = slashIdx - 1; k >= 1 && s[k] === '\\'; k--) {
    backslashes += 1
  }
  return backslashes % 2 === 0
}

function unescapeRegexSlashes(raw: string): string {
  let out = ''
  for (let i = 0; i < raw.length; i++) {
    if (raw[i] === '\\' && i + 1 < raw.length) {
      if (raw[i + 1] === '/') {
        out += '/'
        i += 1
        continue
      }
      out += raw[i] + raw[i + 1]
      i += 1
      continue
    }
    out += raw[i]
  }
  return out
}

function escapeRegexSlashes(pattern: string): string {
  let out = ''
  for (let i = 0; i < pattern.length; i++) {
    if (pattern[i] === '\\' && i + 1 < pattern.length) {
      out += pattern[i] + pattern[i + 1]
      i += 1
      continue
    }
    if (pattern[i] === '/') {
      out += '\\/'
      continue
    }
    out += pattern[i]
  }
  return out
}

/**
 * Parse quick-entry shorthand in visual chip input:
 * - `/pattern/i` or `/pattern/` -> regex mode
 * - `cs:~"..."` / `~"..."c` / `~"..."` -> contains mode
 * - `cs:"..."` / `"exact phrase"c` / `"exact phrase"` -> phrase mode
 * - `cs:word` -> case-sensitive contains mode
 * - plain text -> contains mode (case-insensitive by default)
 */
export function parseQuickTokenToTerm(raw: string): KeywordTermItem {
  const s = raw.trim()
  if (s.length >= 2 && s.startsWith('/')) {
    if (s.endsWith('/i') && s.length >= 4 && hasUnescapedTrailingSlash(s, s.length - 2)) {
      return createTermItem(unescapeRegexSlashes(s.slice(1, -2)), {
        matchMode: 'regex',
        caseSensitive: false,
      })
    }
    if (s.endsWith('/') && s.length >= 3 && hasUnescapedTrailingSlash(s, s.length - 1)) {
      return createTermItem(unescapeRegexSlashes(s.slice(1, -1)), {
        matchMode: 'regex',
        caseSensitive: true,
      })
    }
  }
  if (
    s.length >= 6 &&
    s.startsWith('cs:~') &&
    ((s[4] === '"' && s.endsWith('"')) || (s[4] === "'" && s.endsWith("'")))
  ) {
    return createTermItem(unescapeQuoted(s.slice(5, -1)), {
      matchMode: 'contains',
      caseSensitive: true,
    })
  }
  if (
    s.length >= 4 &&
    s.startsWith('~') &&
    ((s[1] === '"' && s.endsWith('"c')) || (s[1] === "'" && s.endsWith("'c")))
  ) {
    return createTermItem(unescapeQuoted(s.slice(2, -2)), {
      matchMode: 'contains',
      caseSensitive: true,
    })
  }
  if (
    s.length >= 3 &&
    s.startsWith('~') &&
    ((s[1] === '"' && s.endsWith('"')) || (s[1] === "'" && s.endsWith("'")))
  ) {
    return createTermItem(unescapeQuoted(s.slice(2, -1)), {
      matchMode: 'contains',
      caseSensitive: false,
    })
  }
  if (
    s.length >= 3 &&
    ((s.startsWith('"') && s.endsWith('"c')) || (s.startsWith("'") && s.endsWith("'c")))
  ) {
    return createTermItem(unescapeQuoted(s.slice(1, -2)), {
      matchMode: 'phrase',
      caseSensitive: true,
    })
  }
  if (
    s.length >= 2 &&
    ((s.startsWith('"') && s.endsWith('"')) || (s.startsWith("'") && s.endsWith("'")))
  ) {
    return createTermItem(unescapeQuoted(s.slice(1, -1)), {
      matchMode: 'phrase',
      caseSensitive: false,
    })
  }
  if (s.startsWith('cs:') && s.length > 3) {
    const rest = s.slice(3)
    if (
      rest.length >= 2 &&
      ((rest.startsWith('"') && rest.endsWith('"')) ||
        (rest.startsWith("'") && rest.endsWith("'")))
    ) {
      return createTermItem(unescapeQuoted(rest.slice(1, -1)), {
        matchMode: 'phrase',
        caseSensitive: true,
      })
    }
    return createTermItem(rest, { matchMode: 'contains', caseSensitive: true })
  }
  return createTermItem(s, { matchMode: 'contains', caseSensitive: false })
}

export function stagesToExpr(stages: KeywordStage[], includeDrafts = true): KeywordExprNode | null {
  const andChildren: KeywordExprNode[] = []

  for (const stg of stages) {
    const items: KeywordTermItem[] = [...stg.terms]
    if (includeDrafts && stg.draft.trim()) {
      items.push(parseQuickTokenToTerm(stg.draft.trim()))
    }
    const termNodes: KeywordExprNode[] = items
      .filter((t) => t.value.trim().length > 0 && t.enabled !== false)
      .map((t) => ({
        type: 'term' as const,
        id: t.id,
        value: t.value,
        matchMode: t.matchMode,
        caseSensitive: t.caseSensitive,
        enabled: true,
      }))

    if (termNodes.length === 1) {
      andChildren.push(termNodes[0])
    } else if (termNodes.length > 1) {
      andChildren.push({
        type: 'or',
        id: stg.id,
        children: termNodes,
      })
    }
  }

  if (andChildren.length === 0) return null
  if (andChildren.length === 1) return andChildren[0]
  return {
    type: 'and',
    children: andChildren,
  }
}

export function resolveEffectiveExcludes(state: KeywordQueryState): string[] {
  const set = new Set<string>()
  for (const item of state.excludes) {
    const v = item.trim()
    if (v) set.add(v)
  }
  const draft = state.excludeDraft.trim()
  if (draft) set.add(draft)
  return Array.from(set)
}

export function resolveEffectiveQuery(state: KeywordQueryState): {
  expr: KeywordExprNode | null
  excludes: string[]
  error: string | null
} {
  const excludes = resolveEffectiveExcludes(state)
  if (state.mode === 'formula') {
    const trimmed = state.formula.trim()
    if (!trimmed) return { expr: null, excludes, error: null }
    const parsed = parseKeywordFormula(trimmed)
    return { expr: parsed.expr, excludes, error: parsed.error }
  }

  // Validate regex terms in visual stages
  for (let i = 0; i < state.stages.length; i++) {
    const stg = state.stages[i]
    for (const t of stg.terms) {
      if (!t.enabled) continue
      if (t.matchMode === 'regex') {
        const err = validateRegexRE2(t.value)
        if (err) return { expr: null, excludes, error: `第 ${i + 1} 级「${t.value}」${err}` }
      }
    }
    if (stg.draft.trim()) {
      const quick = parseQuickTokenToTerm(stg.draft.trim())
      if (quick.matchMode === 'regex') {
        const err = validateRegexRE2(quick.value)
        if (err) return { expr: null, excludes, error: `第 ${i + 1} 级输入「${quick.value}」${err}` }
      }
    }
  }

  return {
    expr: stagesToExpr(state.stages, true),
    excludes,
    error: null,
  }
}

function nodeToTermItem(node: Extract<KeywordExprNode, { type: 'term' }>): KeywordTermItem {
  return {
    id: node.id || makeKeywordId('term'),
    value: node.value,
    matchMode: node.matchMode ?? 'contains',
    caseSensitive: Boolean(node.caseSensitive),
    enabled: node.enabled !== false,
  }
}

/**
 * Convert an AST into visual AND-of-OR stages.
 * If the AST is already CNF (term, OR of terms, or AND of (term | OR of terms)), `lossless` is true.
 * Otherwise distributes nested OR-over-AND into CNF up to 8 stages so visual mode still works.
 */
export function exprToStages(expr: KeywordExprNode | null): {
  stages: KeywordStage[]
  lossless: boolean
  tooComplex?: boolean
} {
  if (!expr) {
    return { stages: [createEmptyStage()], lossless: true }
  }
  if (expr.type === 'term') {
    return { stages: [createEmptyStage([nodeToTermItem(expr)])], lossless: true }
  }
  if (expr.type === 'or' && expr.children.every((c) => c.type === 'term')) {
    return {
      stages: [
        createEmptyStage(
          expr.children.map((c) => nodeToTermItem(c as Extract<KeywordExprNode, { type: 'term' }>)),
        ),
      ],
      lossless: true,
    }
  }
  if (
    expr.type === 'and' &&
    expr.children.every(
      (c) => c.type === 'term' || (c.type === 'or' && c.children.every((gc) => gc.type === 'term')),
    )
  ) {
    const stages = expr.children.map((c) => {
      if (c.type === 'term') return createEmptyStage([nodeToTermItem(c)])
      return createEmptyStage(
        c.children.map((gc) => nodeToTermItem(gc as Extract<KeywordExprNode, { type: 'term' }>)),
      )
    })
    return { stages: stages.length > 0 ? stages : [createEmptyStage()], lossless: true }
  }

  // Non-CNF nested tree: attempt bounded CNF distribution (up to 8 clauses)
  const distributed = distributeToCNFClauses(expr, 8)
  if (distributed) {
    const stages = distributed.map((clause) => createEmptyStage(clause.map(nodeToTermItem)))
    return { stages: stages.length > 0 ? stages : [createEmptyStage()], lossless: false }
  }

  return { stages: [createEmptyStage()], lossless: false, tooComplex: true }
}

type TermNode = Extract<KeywordExprNode, { type: 'term' }>

function distributeToCNFClauses(node: KeywordExprNode, maxClauses: number): TermNode[][] | null {
  if (node.type === 'term') {
    if (node.enabled === false || !node.value) return []
    return [[node]]
  }
  if (node.type === 'and') {
    const out: TermNode[][] = []
    for (const child of node.children) {
      const sub = distributeToCNFClauses(child, maxClauses)
      if (!sub) return null
      out.push(...sub)
      if (out.length > maxClauses) return null
    }
    return out
  }
  // node.type === 'or'
  let acc: TermNode[][] | null = null
  for (const child of node.children) {
    const sub = distributeToCNFClauses(child, maxClauses)
    if (!sub) return null
    if (sub.length === 0) continue
    if (acc === null) {
      acc = sub
      continue
    }
    if (acc.length * sub.length > maxClauses) return null
    const next: TermNode[][] = []
    for (const left of acc) {
      for (const right of sub) {
        next.push([...left, ...right])
      }
    }
    acc = next
  }
  return acc ?? []
}

// ===== Formula Formatter & Recursive-Descent Parser =====

function escapeQuoted(val: string): string {
  return val.replace(/\\/g, '\\\\').replace(/"/g, '\\"')
}

function isSimpleBareWord(val: string): boolean {
  if (!val) return false
  const upper = val.toUpperCase()
  if (upper === 'AND' || upper === 'OR' || upper === 'NOT') return false
  if (/[\s()"'|&/~]/.test(val)) return false
  if (val.startsWith('cs:')) return false
  return true
}

function formatTermToken(node: TermNode): string {
  const mode = node.matchMode ?? 'contains'
  const cs = Boolean(node.caseSensitive)
  if (mode === 'regex') {
    const escaped = escapeRegexSlashes(node.value)
    return cs ? `/${escaped}/` : `/${escaped}/i`
  }
  if (mode === 'phrase') {
    return cs ? `"${escapeQuoted(node.value)}"c` : `"${escapeQuoted(node.value)}"`
  }
  // contains
  if (cs) {
    return isSimpleBareWord(node.value) ? `cs:${node.value}` : `cs:~"${escapeQuoted(node.value)}"`
  }
  return isSimpleBareWord(node.value) ? node.value : `~"${escapeQuoted(node.value)}"`
}

export function formatKeywordFormula(expr: KeywordExprNode | null, parentOp?: 'and' | 'or'): string {
  if (!expr) return ''
  if (expr.type === 'term') {
    if (expr.enabled === false || !expr.value) return ''
    return formatTermToken(expr)
  }
  const joiner = expr.type === 'and' ? ' AND ' : ' OR '
  const parts = expr.children
    .map((c) => formatKeywordFormula(c, expr.type))
    .filter((s) => s.length > 0)
  if (parts.length === 0) return ''
  if (parts.length === 1) return parts[0]
  const body = parts.join(joiner)
  if (parentOp && parentOp !== expr.type) {
    return `(${body})`
  }
  return body
}

export function summarizeKeywordQuery(expr: KeywordExprNode | null, excludes: string[]): string {
  const formula = formatKeywordFormula(expr)
  if (formula && excludes.length > 0) {
    return `${formula}  NOT (${excludes.join(', ')})`
  }
  if (formula) return formula
  if (excludes.length > 0) return `NOT (${excludes.join(', ')})`
  return '全部日志'
}

type Token =
  | { kind: 'lparen' }
  | { kind: 'rparen' }
  | { kind: 'and' }
  | { kind: 'or' }
  | { kind: 'term'; term: TermNode }

function tokenizeFormula(input: string): { tokens: Token[]; error: string | null } {
  const tokens: Token[] = []
  let i = 0
  const n = input.length

  const readQuoted = (quoteChar: string): { value: string; closed: boolean } => {
    i += 1 // skip opening quote
    let out = ''
    while (i < n) {
      const ch = input[i]
      if (ch === '\\' && i + 1 < n) {
        const next = input[i + 1]
        if (next === quoteChar || next === '\\') {
          out += next
          i += 2
          continue
        }
      }
      if (ch === quoteChar) {
        i += 1
        return { value: out, closed: true }
      }
      out += ch
      i += 1
    }
    return { value: out, closed: false }
  }

  while (i < n) {
    const ch = input[i]
    if (/\s/.test(ch)) {
      i += 1
      continue
    }
    if (ch === '(') {
      tokens.push({ kind: 'lparen' })
      i += 1
      continue
    }
    if (ch === ')') {
      tokens.push({ kind: 'rparen' })
      i += 1
      continue
    }
    if (ch === '&') {
      if (input[i + 1] === '&') i += 2
      else i += 1
      tokens.push({ kind: 'and' })
      continue
    }
    if (ch === '|') {
      if (input[i + 1] === '|') i += 2
      else i += 1
      tokens.push({ kind: 'or' })
      continue
    }

    // Regex literal: /pattern/ or /pattern/i
    if (ch === '/') {
      i += 1
      let pat = ''
      let closed = false
      let inCharClass = false
      while (i < n) {
        if (input[i] === '\\' && i + 1 < n) {
          if (input[i + 1] === '/') {
            pat += '/'
            i += 2
            continue
          }
          pat += input[i] + input[i + 1]
          i += 2
          continue
        }
        if (input[i] === '[' && !inCharClass) {
          inCharClass = true
          pat += '['
          i += 1
          continue
        }
        if (input[i] === ']' && inCharClass) {
          inCharClass = false
          pat += ']'
          i += 1
          continue
        }
        if (input[i] === '/' && !inCharClass) {
          closed = true
          i += 1
          break
        }
        pat += input[i]
        i += 1
      }
      if (!closed) {
        return { tokens: [], error: '正则字面量缺少闭合斜杠 `/`' }
      }
      if (!pat) {
        return { tokens: [], error: '正则表达式内容不能为空' }
      }
      let caseSensitive = true
      if (input[i] === 'i') {
        caseSensitive = false
        i += 1
      }
      if (i < n && !/[\s()&|]/.test(input[i])) {
        return {
          tokens: [],
          error: `正则字面量末尾存在不支持的修饰符或紧邻字符 \`${input[i]}\`（仅支持 \`/pattern/\` 或 \`/pattern/i\`，包含 \`/\` 的普通词请加引号如 \`~"..."\`）`,
        }
      }
      const err = validateRegexRE2(pat)
      if (err) return { tokens: [], error: err }
      tokens.push({
        kind: 'term',
        term: {
          type: 'term',
          id: makeKeywordId('term'),
          value: pat,
          matchMode: 'regex',
          caseSensitive,
          enabled: true,
        },
      })
      continue
    }

    // Tilde-quoted substring: ~"foo bar" or ~"foo bar"c
    if (ch === '~' && (input[i + 1] === '"' || input[i + 1] === "'")) {
      const q = input[i + 1]
      i += 1
      const { value, closed } = readQuoted(q)
      if (!closed) return { tokens: [], error: '引号未闭合' }
      let cs = false
      if (input[i] === 'c' && (i + 1 >= n || /[\s()&|]/.test(input[i + 1]))) {
        cs = true
        i += 1
      }
      if (i < n && !/[\s()&|]/.test(input[i])) {
        return { tokens: [], error: `引号词项末尾存在紧邻字符 \`${input[i]}\`，请用空格分隔` }
      }
      if (!value) return { tokens: [], error: '空关键词项无效' }
      tokens.push({
        kind: 'term',
        term: {
          type: 'term',
          id: makeKeywordId('term'),
          value,
          matchMode: 'contains',
          caseSensitive: cs,
          enabled: true,
        },
      })
      continue
    }

    // Quoted phrase: "exact phrase" or "exact phrase"c
    if (ch === '"' || ch === "'") {
      const { value, closed } = readQuoted(ch)
      if (!closed) return { tokens: [], error: `引号 ${ch} 未闭合` }
      let cs = false
      if (input[i] === 'c' && (i + 1 >= n || /[\s()&|]/.test(input[i + 1]))) {
        cs = true
        i += 1
      }
      if (i < n && !/[\s()&|]/.test(input[i])) {
        return { tokens: [], error: `短语末尾存在紧邻字符 \`${input[i]}\`（区分大小写请用 \`"..."c\` 并以空格分隔后续词）` }
      }
      if (!value) return { tokens: [], error: '空短语无效' }
      tokens.push({
        kind: 'term',
        term: {
          type: 'term',
          id: makeKeywordId('term'),
          value,
          matchMode: 'phrase',
          caseSensitive: cs,
          enabled: true,
        },
      })
      continue
    }

    // Case-sensitive prefix: cs:~"..." or cs:"..." or cs:word
    if (input.slice(i, i + 3) === 'cs:') {
      i += 3
      if (input[i] === '~' && (input[i + 1] === '"' || input[i + 1] === "'")) {
        const q = input[i + 1]
        i += 1
        const { value, closed } = readQuoted(q)
        if (!closed) return { tokens: [], error: 'cs:~ 引号未闭合' }
        if (!value) return { tokens: [], error: 'cs: 后缺少关键词' }
        tokens.push({
          kind: 'term',
          term: {
            type: 'term',
            id: makeKeywordId('term'),
            value,
            matchMode: 'contains',
            caseSensitive: true,
            enabled: true,
          },
        })
        continue
      }
      if (input[i] === '"' || input[i] === "'") {
        const q = input[i]
        const { value, closed } = readQuoted(q)
        if (!closed) return { tokens: [], error: 'cs: 引号未闭合' }
        if (!value) return { tokens: [], error: 'cs: 后缺少关键词' }
        tokens.push({
          kind: 'term',
          term: {
            type: 'term',
            id: makeKeywordId('term'),
            value,
            matchMode: 'phrase',
            caseSensitive: true,
            enabled: true,
          },
        })
        continue
      }
      let word = ''
      while (i < n && !/[\s()&|]/.test(input[i])) {
        word += input[i]
        i += 1
      }
      if (!word) return { tokens: [], error: 'cs: 后缺少关键词' }
      tokens.push({
        kind: 'term',
        term: {
          type: 'term',
          id: makeKeywordId('term'),
          value: word,
          matchMode: 'contains',
          caseSensitive: true,
          enabled: true,
        },
      })
      continue
    }

    // Bare word or AND / OR keyword
    let word = ''
    while (i < n && !/[\s()&|]/.test(input[i])) {
      word += input[i]
      i += 1
    }
    const upper = word.toUpperCase()
    if (upper === 'AND') {
      tokens.push({ kind: 'and' })
    } else if (upper === 'OR') {
      tokens.push({ kind: 'or' })
    } else {
      tokens.push({
        kind: 'term',
        term: {
          type: 'term',
          id: makeKeywordId('term'),
          value: word,
          matchMode: 'contains',
          caseSensitive: false,
          enabled: true,
        },
      })
    }
  }

  return { tokens, error: null }
}

/**
 * Recursive-descent parser:
 * Expr    := OrExpr
 * OrExpr  := AndExpr ( 'OR' AndExpr )*
 * AndExpr := Primary ( ['AND'] Primary )*   // adjacent terms implicitly AND
 * Primary := TERM | '(' Expr ')'
 */
export function parseKeywordFormula(formula: string): {
  expr: KeywordExprNode | null
  error: string | null
} {
  const trimmed = formula.trim()
  if (!trimmed) return { expr: null, error: null }

  const { tokens, error: lexErr } = tokenizeFormula(trimmed)
  if (lexErr) return { expr: null, error: lexErr }
  if (tokens.length === 0) return { expr: null, error: null }

  let pos = 0
  let parseErr: string | null = null

  const peek = (): Token | undefined => tokens[pos]
  const consume = (): Token | undefined => {
    const t = tokens[pos]
    pos += 1
    return t
  }

  const parsePrimary = (depth: number): KeywordExprNode | null => {
    if (depth > 16) {
      parseErr = '括号嵌套层级超过上限（最多 16 层）'
      return null
    }
    const tok = peek()
    if (!tok) {
      parseErr = '表达式不完整，缺少关键词或右操作数'
      return null
    }
    if (tok.kind === 'lparen') {
      consume()
      if (peek()?.kind === 'rparen') {
        parseErr = '空括号 `()` 无效'
        return null
      }
      const inner = parseOr(depth + 1)
      if (!inner) return null
      if (peek()?.kind !== 'rparen') {
        parseErr = '缺少闭合右括号 `)`'
        return null
      }
      consume()
      return inner
    }
    if (tok.kind === 'term') {
      consume()
      return tok.term
    }
    if (tok.kind === 'rparen') {
      parseErr = '多余的右括号 `)`'
      return null
    }
    parseErr = `运算符「${tok.kind.toUpperCase()}」前缺少关键词`
    return null
  }

  const parseAnd = (depth: number): KeywordExprNode | null => {
    const first = parsePrimary(depth)
    if (!first) return null
    const children: KeywordExprNode[] = [first]
    while (!parseErr) {
      const next = peek()
      if (!next || next.kind === 'rparen' || next.kind === 'or') break
      if (next.kind === 'and') {
        consume()
        const rhs = parsePrimary(depth)
        if (!rhs) return null
        if (rhs.type === 'and') children.push(...rhs.children)
        else children.push(rhs)
      } else if (next.kind === 'term' || next.kind === 'lparen') {
        // Implicit AND between space-separated terms/groups
        const rhs = parsePrimary(depth)
        if (!rhs) return null
        if (rhs.type === 'and') children.push(...rhs.children)
        else children.push(rhs)
      } else {
        break
      }
    }
    return children.length === 1 ? children[0] : { type: 'and', children }
  }

  const parseOr = (depth: number): KeywordExprNode | null => {
    const first = parseAnd(depth)
    if (!first) return null
    const children: KeywordExprNode[] = [first]
    while (!parseErr && peek()?.kind === 'or') {
      consume()
      const rhs = parseAnd(depth)
      if (!rhs) return null
      if (rhs.type === 'or') children.push(...rhs.children)
      else children.push(rhs)
    }
    return children.length === 1 ? children[0] : { type: 'or', children }
  }

  const ast = parseOr(1)
  if (parseErr) return { expr: null, error: parseErr }
  if (pos < tokens.length) {
    const extra = tokens[pos]
    return {
      expr: null,
      error: extra.kind === 'rparen' ? '多余的右括号 `)`' : '表达式末尾存在无法解析的内容',
    }
  }
  return { expr: ast, error: null }
}

// ===== Highlight Matchers Extraction =====

function escapeRegExpLiteral(str: string): string {
  return str.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

function isASCIIWordChar(ch: string): boolean {
  return /^[0-9A-Za-z_]$/.test(ch)
}

function compileTermToHighlightRegex(term: TermNode): RegExp | null {
  if (term.enabled === false || !term.value) return null
  const mode = term.matchMode ?? 'contains'
  const cs = Boolean(term.caseSensitive)

  try {
    if (mode === 'regex') {
      const stripped = stripLeadingInlineFlags(term.value)
      const ignoreCase =
        stripped.forceIgnoreCase !== undefined ? stripped.forceIgnoreCase : !cs
      return new RegExp(stripped.pattern, ignoreCase ? 'gi' : 'g')
    }
    const escaped = escapeRegExpLiteral(term.value)
    if (mode === 'phrase') {
      const first = term.value[0] ?? ''
      const last = term.value[term.value.length - 1] ?? ''
      const prefix = isASCIIWordChar(first) ? '\\b' : ''
      const suffix = isASCIIWordChar(last) ? '\\b' : ''
      return new RegExp(`${prefix}${escaped}${suffix}`, cs ? 'g' : 'gi')
    }
    return new RegExp(escaped, cs ? 'g' : 'gi')
  } catch {
    return null
  }
}

export function extractHighlightMatchers(expr: KeywordExprNode | null): HighlightMatcher[] {
  if (!expr) return []
  const out: HighlightMatcher[] = []

  const collect = (node: KeywordExprNode, stageIdx: number) => {
    if (node.type === 'term') {
      const regex = compileTermToHighlightRegex(node)
      if (regex) {
        out.push({
          id: node.id || `${stageIdx}_${out.length}`,
          stageIndex: stageIdx,
          regex,
        })
      }
      return
    }
    for (const child of node.children) {
      collect(child, stageIdx)
    }
  }

  if (expr.type === 'and') {
    expr.children.forEach((child, idx) => collect(child, idx))
  } else {
    collect(expr, 0)
  }
  return out
}

// ===== URL Deep-Link & LocalStorage Recent History =====

export function decodeKeywordStateFromSearchParams(sp: URLSearchParams): KeywordQueryState {
  let excludes: string[] = []
  const rawExcl = sp.get('excl')
  if (rawExcl) {
    try {
      const parsed = JSON.parse(rawExcl)
      if (Array.isArray(parsed)) {
        excludes = parsed.filter((x): x is string => typeof x === 'string' && x.trim().length > 0)
      }
    } catch {
      excludes = rawExcl
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean)
    }
  } else {
    const legacyExcl = sp.get('exclude')?.trim()
    if (legacyExcl) excludes = [legacyExcl]
  }

  const rawExpr = sp.get('qexpr')
  const qmode = sp.get('qmode')
  const rawFormula = sp.get('qf')

  if (qmode === 'formula' && rawFormula) {
    return {
      mode: 'formula',
      stages: [createEmptyStage()],
      formula: rawFormula,
      excludes,
      excludeDraft: '',
    }
  }

  if (rawExpr) {
    try {
      const parsed = JSON.parse(rawExpr) as KeywordExprNode
      const { stages, lossless } = exprToStages(parsed)
      const formula = formatKeywordFormula(parsed)
      if (!lossless && formula) {
        return {
          mode: 'formula',
          stages,
          formula,
          excludes,
          excludeDraft: '',
        }
      }
      return {
        mode: 'visual',
        stages,
        formula,
        excludes,
        excludeDraft: '',
      }
    } catch {
      // ignore malformed URL expr
    }
  }

  const legacyKw = (sp.get('keyword') || sp.get('kw') || '').trim()
  if (legacyKw) {
    const stage = createEmptyStage([createTermItem(legacyKw)])
    return {
      mode: 'visual',
      stages: [stage],
      formula: legacyKw,
      excludes,
      excludeDraft: '',
    }
  }

  return {
    mode: 'visual',
    stages: [createEmptyStage()],
    formula: '',
    excludes,
    excludeDraft: '',
  }
}

export function encodeKeywordStateToParams(
  state: KeywordQueryState,
  target: URLSearchParams,
): void {
  const { expr, excludes } = resolveEffectiveQuery(state)
  target.delete('keyword')
  target.delete('kw')
  target.delete('exclude')
  target.delete('qexpr')
  target.delete('qmode')
  target.delete('qf')
  target.delete('excl')

  if (state.mode === 'formula' && state.formula.trim()) {
    target.set('qmode', 'formula')
    target.set('qf', state.formula.trim())
  }
  if (expr) {
    target.set('qexpr', JSON.stringify(expr))
  }
  if (excludes.length > 0) {
    target.set('excl', JSON.stringify(excludes))
  }
}

export function loadKeywordHistory(scope?: 'k8s'): KeywordHistoryEntry[] {
  try {
    const raw = localStorage.getItem(HISTORY_STORAGE_KEY)
    if (!raw) return []
    const parsed = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    const valid = parsed.filter(
      (item): item is KeywordHistoryEntry =>
        item &&
        typeof item === 'object' &&
        typeof item.id === 'string' &&
        item.scope === 'k8s',
    )
    return scope ? valid.filter((x) => x.scope === scope) : valid
  } catch {
    return []
  }
}

export function saveKeywordHistory(
  scope: 'k8s',
  state: KeywordQueryState,
): KeywordHistoryEntry[] {
  const { expr, excludes, error } = resolveEffectiveQuery(state)
  if (error || (!expr && excludes.length === 0)) {
    return loadKeywordHistory(scope)
  }

  const summary = summarizeKeywordQuery(expr, excludes)
  const formula = state.mode === 'formula' ? state.formula.trim() : formatKeywordFormula(expr)
  const sig = `${scope}::${JSON.stringify(expr)}::${JSON.stringify(excludes)}`

  const all = loadKeywordHistory()
  const filtered = all.filter(
    (item) => `${item.scope}::${JSON.stringify(item.expr)}::${JSON.stringify(item.excludes)}` !== sig,
  )

  const entry: KeywordHistoryEntry = {
    id: makeKeywordId('hist'),
    scope,
    summary,
    mode: state.mode,
    formula,
    expr,
    excludes,
    savedAt: Date.now(),
  }

  const next = [entry, ...filtered].slice(0, MAX_HISTORY_ITEMS)
  try {
    localStorage.setItem(HISTORY_STORAGE_KEY, JSON.stringify(next))
  } catch {
    // ignore storage quota errors
  }
  return next.filter((x) => x.scope === scope)
}

export function clearKeywordHistory(scope?: 'k8s'): void {
  try {
    if (!scope) {
      localStorage.removeItem(HISTORY_STORAGE_KEY)
      return
    }
    const rest = loadKeywordHistory().filter((x) => x.scope !== scope)
    localStorage.setItem(HISTORY_STORAGE_KEY, JSON.stringify(rest))
  } catch {
    // ignore
  }
}

// ===== RFC3339Nano 纳秒级精确时间比较器（避免 Date.parse 截断亚毫秒精度） =====

const RFC3339_NANO_RE =
  /^(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2})(?:\.(\d{1,9})\d*)?(Z|[+-]\d{2}:\d{2})$/i

export function parseRfc3339NanoNs(ts: string): bigint | null {
  if (!ts) return null
  const trimmed = ts.trim()
  const m = RFC3339_NANO_RE.exec(trimmed)
  if (!m) {
    const ms = Date.parse(trimmed)
    return Number.isNaN(ms) ? null : BigInt(ms) * 1_000_000n
  }
  const secMs = Date.parse(`${m[1].replace(' ', 'T')}${m[3]}`)
  if (Number.isNaN(secMs)) return null
  const fracPadded = (m[2] ?? '').padEnd(9, '0').slice(0, 9)
  return BigInt(secMs) * 1_000_000n + BigInt(fracPadded)
}

export function compareRfc3339Nano(a: string, b: string): number {
  if (a === b) return 0
  const nsA = parseRfc3339NanoNs(a)
  const nsB = parseRfc3339NanoNs(b)
  if (nsA === null && nsB === null) return 0
  if (nsA === null) return -1
  if (nsB === null) return 1
  return nsA < nsB ? -1 : nsA > nsB ? 1 : 0
}

