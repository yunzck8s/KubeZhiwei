// 日志探索器顶部工具栏（Saved Views + Datadog 风格 Chips/DSL 输入框 + AI NLQ + 时间窗 + Live Tail）
import { useEffect, useMemo, useRef, useState, type CSSProperties } from 'react'
import { CircleAlert, CircleX, Clock, Search, X } from 'lucide-react'
import type { LogTimePreset } from '../../api/logsTypes'
import { CdsButton, StatusDot, WriteOnly } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { DateRangePicker } from '../../components/ui/date-range-picker'
import { formatDate, toDate } from '../../components/ui/date-range-model'
import { Popover, PopoverContent, PopoverTrigger } from '../../components/ui/popover'
import { Textarea } from '../../components/ui/textarea'
import { SimpleTooltip } from '../../components/ui/tooltip'
import {
  canonicalizeFacetKey, getDslAutocompleteSuggestions, parseLogQueryDsl, serializeChipsAndText,
  type DslAutocompleteSuggestion, type DslFieldMeta, type DslFieldValueMeta, type LogFilterChip,
} from '../../lib/logQueryDsl'

export interface LogTopBarProps {
  leftExtra?: React.ReactNode
  query: string
  onQueryChange: (q: string) => void
  onSubmit: (qOverride?: string) => void
  rangePreset: LogTimePreset
  customStart?: string
  customEnd?: string
  onRangeChange: (preset: LogTimePreset, start?: string, end?: string) => void
  loading?: boolean
  liveTail: boolean
  onToggleLiveTail: () => void
  aiAvailable?: boolean
  nlqLoading?: boolean
  onAskAi: (prompt: string) => Promise<void>
  knownFields?: DslFieldMeta[]
  fieldValuesCache?: Record<string, DslFieldValueMeta[]>
  fieldCacheScopeKey?: string
  onRequestFieldValues?: (field: string, search?: string) => void
}

const TIME_PRESETS: ReadonlyArray<{ value: Exclude<LogTimePreset, 'custom'>; label: string }> = [
  { value: '15m', label: '最近 15 分钟' }, { value: '30m', label: '最近 30 分钟' },
  { value: '1h', label: '最近 1 小时' }, { value: '6h', label: '最近 6 小时' },
  { value: '24h', label: '最近 24 小时' }, { value: '7d', label: '最近 7 天' },
]
const AI_PROMPT_EXAMPLES = [
  '下载 demo-crm 今天的错误日志，格式 txt',
  '最近 1 小时报错最多的服务和异常 Pod',
  '总结最近 1 小时包含 timeout 或 502 的网关错误日志',
  '实时追踪包含 OOM 或 CrashLoopBackOff 的异常日志',
]
const ICON_BTN_RESET: CSSProperties = { border: 'none', background: 'transparent', padding: 0, cursor: 'pointer', display: 'inline-flex', alignItems: 'center' }
const ASK_AI_BTN_STYLE: CSSProperties = {
  display: 'inline-flex', alignItems: 'center', gap: 4, height: 24, padding: '0 8px',
  borderRadius: 'var(--radius-md)', border: 'none', background: 'var(--cds-tint-brand)', color: 'var(--cds-clay)',
  boxShadow: 'inset 0 0 0 1px var(--cds-clay-border)', fontSize: 11, fontWeight: 500, flexShrink: 0,
}

function SparkleIcon() {
  return (
    <svg width={12} height={12} viewBox="0 0 16 16" aria-hidden="true" style={{ flexShrink: 0 }}>
      <path d="M8 1.2 9.7 6.3 14.8 8 9.7 9.7 8 14.8 6.3 9.7 1.2 8 6.3 6.3 Z" fill="currentColor" />
    </svg>
  )
}

function detectActiveFieldContext(
  input: string,
  cursorPos: number,
): { key: string; search: string } | null {
  const pos = Math.max(0, Math.min(cursorPos, input.length))
  let tokenStart = pos
  while (tokenStart > 0 && !/[\s(]/.test(input[tokenStart - 1])) tokenStart -= 1
  const prefix = input.slice(tokenStart, pos)
  const groupMatch = input.slice(0, pos).match(/(?:^|\s)-?([@A-Za-z0-9_.-]+):\(([^)]*)$/)
  const colonMatch = prefix.match(/^-?([@A-Za-z0-9_.-]+):(.*)$/)
  const rawKey = colonMatch?.[1] ?? groupMatch?.[1]
  if (!rawKey) return null
  const km = canonicalizeFacetKey(rawKey)
  if (!km.isKnown) return null
  const rawValTail = colonMatch
    ? colonMatch[2]
    : (groupMatch?.[2].split(/(?:\s+OR\s+|\s+)/i).pop() ?? '')
  const search = rawValTail.replace(/^["']+/, '')
  return { key: km.key, search }
}

/** 自定义时段的起止（ISO 串）→ Date 元组；任一端缺失或非法返回 null */
function parseCustomRange(customStart?: string, customEnd?: string): [Date, Date] | null {
  const s = toDate(customStart)
  const e = toDate(customEnd)
  return s && e ? [s, e] : null
}

function formatRangeLabel(preset: LogTimePreset, customStart?: string, customEnd?: string): string {
  if (preset !== 'custom') return TIME_PRESETS.find((p) => p.value === preset)?.label ?? preset
  const r = parseCustomRange(customStart, customEnd)
  return r ? `${formatDate(r[0], 'MM-DD HH:mm')} ~ ${formatDate(r[1], 'MM-DD HH:mm')}` : '自定义时间'
}

export function LogTopBar({
  leftExtra, query, onQueryChange, onSubmit, rangePreset, customStart, customEnd, onRangeChange,
  loading = false, liveTail, onToggleLiveTail, aiAvailable = true, nlqLoading = false, onAskAi,
  knownFields = [], fieldValuesCache = {}, fieldCacheScopeKey, onRequestFieldValues,
}: LogTopBarProps) {
  const composerRef = useRef<HTMLDivElement | null>(null)
  const inputRef = useRef<HTMLInputElement | null>(null)
  const requestedFieldsRef = useRef<Set<string>>(new Set())
  const requestedSearchesRef = useRef<Set<string>>(new Set())

  const [prevQueryProp, setPrevQueryProp] = useState(query)
  const [lastEmittedQuery, setLastEmittedQuery] = useState(query)
  const [chips, setChips] = useState<LogFilterChip[]>(() => parseLogQueryDsl(query).chips)
  const [draftText, setDraftText] = useState<string>(() => parseLogQueryDsl(query).freeQueryText)

  if (query !== prevQueryProp) {
    setPrevQueryProp(query)
    if (query !== lastEmittedQuery) {
      const parsed = parseLogQueryDsl(query)
      setChips(parsed.chips)
      setDraftText(parsed.freeQueryText)
      setLastEmittedQuery(query)
    }
  }

  const [cursorPos, setCursorPos] = useState(0)
  const [acOpen, setAcOpen] = useState(false)
  const [activeAcIdx, setActiveAcIdx] = useState(-1)
  const [aiPopoverOpen, setAiPopoverOpen] = useState(false)
  const [aiPrompt, setAiPrompt] = useState('')
  const [rangeOpen, setRangeOpen] = useState(false)
  const [customDraft, setCustomDraft] = useState<[Date, Date] | null>(() => parseCustomRange(customStart, customEnd))

  const fullQuery = useMemo(() => serializeChipsAndText(chips, draftText), [chips, draftText])
  const diagnostics = useMemo(() => parseLogQueryDsl(fullQuery).errors, [fullQuery])
  const suggestions = useMemo(
    () => (acOpen ? getDslAutocompleteSuggestions(draftText, cursorPos, knownFields, fieldValuesCache) : []),
    [acOpen, draftText, cursorPos, knownFields, fieldValuesCache],
  )
  const activeFieldCtx = useMemo(
    () => (acOpen ? detectActiveFieldContext(draftText, cursorPos) : null),
    [acOpen, draftText, cursorPos],
  )

  useEffect(() => {
    requestedFieldsRef.current.clear()
    requestedSearchesRef.current.clear()
  }, [fieldCacheScopeKey])

  useEffect(() => {
    if (!activeFieldCtx || !onRequestFieldValues) return
    const { key, search } = activeFieldCtx
    if (!fieldValuesCache[key] && !requestedFieldsRef.current.has(key)) {
      requestedFieldsRef.current.add(key)
      onRequestFieldValues(key)
    }
    const trimmedSearch = search.trim()
    if (!trimmedSearch) return
    const sig = `${key}\0${trimmedSearch.toLowerCase()}`
    if (requestedSearchesRef.current.has(sig)) return
    const timer = setTimeout(() => {
      if (requestedSearchesRef.current.has(sig)) return
      requestedSearchesRef.current.add(sig)
      onRequestFieldValues(key, trimmedSearch)
    }, 200)
    return () => clearTimeout(timer)
  }, [activeFieldCtx, fieldValuesCache, onRequestFieldValues])

  useEffect(() => {
    const onOutside = (e: MouseEvent) => {
      if (composerRef.current && !composerRef.current.contains(e.target as Node)) setAcOpen(false)
    }
    document.addEventListener('mousedown', onOutside)
    return () => document.removeEventListener('mousedown', onOutside)
  }, [])

  const emitDraftChange = (nextDraft: string, nextChips: LogFilterChip[] = chips) => {
    const nextQuery = serializeChipsAndText(nextChips, nextDraft)
    setChips(nextChips)
    setDraftText(nextDraft)
    setLastEmittedQuery(nextQuery)
    onQueryChange(nextQuery)
  }

  const commitAndSubmit = (overrideDraft?: string, overrideChips?: LogFilterChip[]) => {
    const combined = serializeChipsAndText(overrideChips ?? chips, overrideDraft ?? draftText)
    const parsed = parseLogQueryDsl(combined)
    const normalized = serializeChipsAndText(parsed.chips, parsed.freeTerms)
    setChips(parsed.chips)
    setDraftText(parsed.freeQueryText)
    setLastEmittedQuery(normalized)
    setAcOpen(false)
    setActiveAcIdx(-1)
    onQueryChange(normalized)
    onSubmit(normalized)
  }

  const handleRemoveChip = (chip: LogFilterChip) => {
    const nextChips = chips.filter((c) => c.id !== chip.id)
    const nextQuery = serializeChipsAndText(nextChips, draftText)
    setChips(nextChips)
    setLastEmittedQuery(nextQuery)
    onQueryChange(nextQuery)
    onSubmit(nextQuery)
    inputRef.current?.focus()
  }

  const handleClearAll = () => {
    setChips([])
    setDraftText('')
    setLastEmittedQuery('')
    setAcOpen(false)
    setActiveAcIdx(-1)
    onQueryChange('')
    onSubmit('')
    inputRef.current?.focus()
  }

  const applySuggestion = (sug: DslAutocompleteSuggestion) => {
    const nextDraft = draftText.slice(0, sug.replaceStart) + sug.insertText + draftText.slice(sug.replaceEnd)
    const nextCursor = sug.replaceStart + sug.insertText.length
    if (sug.kind === 'value') {
      const candidate = parseLogQueryDsl(nextDraft)
      if (candidate.errors.length === 0 && candidate.chips.length > 0) {
        const merged = serializeChipsAndText([...chips, ...candidate.chips], candidate.freeTerms)
        const reparsed = parseLogQueryDsl(merged)
        setChips(reparsed.chips)
        setDraftText(reparsed.freeQueryText)
        setLastEmittedQuery(merged)
        setCursorPos(reparsed.freeQueryText.length)
        setActiveAcIdx(-1)
        onQueryChange(merged)
        requestAnimationFrame(() => inputRef.current?.focus())
        return
      }
    }
    emitDraftChange(nextDraft)
    setCursorPos(nextCursor)
    setActiveAcIdx(-1)
    if (sug.kind === 'key') {
      const km = canonicalizeFacetKey(sug.insertText.replace(/^-/, '').replace(/:$/, ''))
      if (km.isKnown && onRequestFieldValues && !fieldValuesCache[km.key] && !requestedFieldsRef.current.has(km.key)) {
        requestedFieldsRef.current.add(km.key)
        onRequestFieldValues(km.key)
      }
    }
    requestAnimationFrame(() => {
      const el = inputRef.current
      if (el) { el.focus(); el.setSelectionRange(nextCursor, nextCursor) }
    })
  }

  const submitAiPrompt = async () => {
    const trimmed = aiPrompt.trim()
    if (!trimmed || nlqLoading) return
    await onAskAi(trimmed)
    setAiPopoverOpen(false)
    setAiPrompt('')
  }

  const rangePopoverContent = (
    <div style={{ width: 280, display: 'flex', flexDirection: 'column', gap: 10 }}>
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(2, minmax(0, 1fr))', gap: 6 }}>
        {TIME_PRESETS.map((p) => (
          <CdsButton
            key={p.value}
            variant={rangePreset === p.value ? 'tinted' : 'secondary'}
            size="xs"
            style={{ width: '100%' }}
            onClick={() => { onRangeChange(p.value); setRangeOpen(false) }}
          >
            {p.label}
          </CdsButton>
        ))}
      </div>
      <div style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)', paddingTop: 8, display: 'flex', flexDirection: 'column', gap: 6 }}>
        <div style={{ fontSize: 11, fontWeight: 600, color: 'var(--cds-text-muted)' }}>自定义精确时段</div>
        <DateRangePicker
          size="sm"
          showTime
          format="MM-DD HH:mm"
          placeholder="开始时间 ~ 结束时间"
          aria-label="自定义精确时段"
          className="w-full"
          value={customDraft ? { from: customDraft[0], to: customDraft[1] } : undefined}
          onChange={(r) => setCustomDraft(r.from && r.to ? [r.from, r.to] : null)}
        />
        <CdsButton
          variant="tinted"
          size="xs"
          disabled={!customDraft}
          onClick={() => {
            if (!customDraft) return
            onRangeChange('custom', customDraft[0].toISOString(), customDraft[1].toISOString())
            setRangeOpen(false)
          }}
        >
          应用自定义时间
        </CdsButton>
      </div>
    </div>
  )

  const aiPopoverContent = (
    <div style={{ width: 340, maxWidth: '90vw', display: 'flex', flexDirection: 'column', gap: 8 }}>
      <div style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12, fontWeight: 600, color: 'var(--cds-clay)' }}>
        <SparkleIcon />
        <span>自然语言转日志查询 (AI NLQ)</span>
      </div>
      <Textarea
        rows={2}
        aria-label="自然语言查询描述"
        placeholder="用中文描述查询、导出、摘要或实时追踪需求，如：下载某命名空间今天的错误日志，格式 txt"
        value={aiPrompt}
        onChange={(e) => setAiPrompt(e.target.value)}
        onPressEnter={(e) => {
          if (!e.shiftKey) { e.preventDefault(); void submitAiPrompt() }
        }}
      />
      <div style={{ display: 'flex', flexWrap: 'wrap', gap: 4 }}>
        {AI_PROMPT_EXAMPLES.map((ex) => (
          <Badge key={ex} size="sm" onClick={() => setAiPrompt(ex)}>
            <span className="truncate">{ex}</span>
          </Badge>
        ))}
      </div>
      <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 6 }}>
        <CdsButton variant="secondary" size="xs" onClick={() => setAiPopoverOpen(false)}>取消</CdsButton>
        <CdsButton variant="brand" size="xs" loading={nlqLoading} disabled={!aiPrompt.trim()} onClick={() => void submitAiPrompt()}>
          翻译并查询
        </CdsButton>
      </div>
    </div>
  )

  return (
    <div className="logs-topbar" data-cds="Card">
      <div className="logs-topbar-row">
        {leftExtra}
        <div
          ref={composerRef}
          data-cds-composite-input=""
          className="cds-composite-input logs-dsl-composer"
          style={{ flex: '1 1 360px', minWidth: 260 }}
          onClick={(e) => { if (e.target === e.currentTarget) inputRef.current?.focus() }}
        >
          <Search size={14} aria-hidden="true" style={{ color: 'var(--cds-text-muted)', flexShrink: 0 }} />
          {chips.map((chip) => (
            <span key={chip.id} className="logs-dsl-chip" data-negated={chip.negated ? 'true' : undefined} title={`${chip.negated ? '-' : ''}${chip.key}:${chip.value}`}>
              <span>{chip.negated ? '-' : ''}{chip.key}:</span>
              <span className="logs-dsl-chip-val">{chip.value}</span>
              <button
                type="button"
                aria-label={`移除过滤条件 ${chip.key}:${chip.value}`}
                onClick={(e) => { e.stopPropagation(); handleRemoveChip(chip) }}
                style={{ ...ICON_BTN_RESET, marginLeft: 2, color: 'inherit', opacity: 0.78 }}
              >
                <X size={12} aria-hidden="true" />
              </button>
            </span>
          ))}

          <input
            ref={inputRef}
            className="logs-dsl-input"
            aria-label="日志 DSL 查询输入框"
            placeholder={chips.length === 0 ? '输入过滤条件如 status:error service:api 或搜索关键词…' : '继续追加条件或关键词…'}
            value={draftText}
            onFocus={(e) => { setCursorPos(e.currentTarget.selectionStart ?? draftText.length); setAcOpen(true) }}
            onClick={(e) => { setCursorPos(e.currentTarget.selectionStart ?? draftText.length); setAcOpen(true) }}
            onChange={(e) => {
              const nextVal = e.target.value
              emitDraftChange(nextVal)
              setCursorPos(e.target.selectionStart ?? nextVal.length)
              setAcOpen(true)
              setActiveAcIdx(-1)
            }}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing || e.keyCode === 229) return
              if (e.key === 'ArrowDown' && acOpen && suggestions.length > 0) {
                e.preventDefault()
                setActiveAcIdx((idx) => (idx + 1) % suggestions.length)
              } else if (e.key === 'ArrowUp' && acOpen && suggestions.length > 0) {
                e.preventDefault()
                setActiveAcIdx((idx) => (idx <= 0 ? suggestions.length - 1 : idx - 1))
              } else if (e.key === 'Tab' && acOpen && suggestions.length > 0) {
                e.preventDefault()
                const target = suggestions[activeAcIdx >= 0 ? activeAcIdx : 0]
                if (target) applySuggestion(target)
              } else if (e.key === 'Escape') {
                setAcOpen(false)
                setActiveAcIdx(-1)
              } else if (e.key === 'Backspace' && e.currentTarget.selectionStart === 0 && e.currentTarget.selectionEnd === 0 && chips.length > 0) {
                e.preventDefault()
                emitDraftChange(draftText, chips.slice(0, -1))
              } else if (e.key === 'Enter') {
                e.preventDefault()
                if (acOpen && activeAcIdx >= 0 && suggestions[activeAcIdx]) applySuggestion(suggestions[activeAcIdx])
                else commitAndSubmit()
              }
            }}
          />

          {diagnostics.length > 0 && (
            <SimpleTooltip title={diagnostics.join('；')}>
              <span role="img" aria-label="查询语法提示" style={{ display: 'inline-flex', color: 'var(--cds-warning)' }}>
                <CircleAlert size={14} aria-hidden="true" />
              </span>
            </SimpleTooltip>
          )}
          {(chips.length > 0 || draftText.length > 0) && (
            <button
              type="button"
              aria-label="清空全部查询条件"
              onClick={(e) => { e.stopPropagation(); handleClearAll() }}
              style={{ ...ICON_BTN_RESET, padding: 2, color: 'var(--cds-text-muted)' }}
            >
              <CircleX size={14} aria-hidden="true" />
            </button>
          )}

          <WriteOnly>
            <Popover
              open={aiPopoverOpen}
              onOpenChange={(open) => { if (aiAvailable || !open) setAiPopoverOpen(open) }}
            >
              <SimpleTooltip title={aiAvailable ? '自然语言生成日志查询条件' : '当前集群暂未启用 AI NLQ 服务'}>
                <span style={{ display: 'inline-flex' }}>
                  <PopoverTrigger
                    render={
                      <button
                        type="button"
                        disabled={!aiAvailable}
                        onClick={(e) => e.stopPropagation()}
                        style={{ ...ASK_AI_BTN_STYLE, cursor: aiAvailable ? 'pointer' : 'not-allowed', opacity: aiAvailable ? 1 : 0.5 }}
                      />
                    }
                  >
                    <SparkleIcon />
                    <span>{nlqLoading ? '翻译中…' : 'Ask AI'}</span>
                  </PopoverTrigger>
                </span>
              </SimpleTooltip>
              <PopoverContent align="end">{aiPopoverContent}</PopoverContent>
            </Popover>
          </WriteOnly>

          {acOpen && suggestions.length > 0 && (
            <div
              className="logs-autocomplete-popover"
              role="listbox"
              aria-label="查询语法补全建议"
              onMouseLeave={() => setActiveAcIdx(-1)}
            >
              {suggestions.map((sug, idx) => (
                <button
                  key={`${sug.kind}-${sug.label}-${idx}`}
                  type="button"
                  role="option"
                  aria-selected={idx === activeAcIdx}
                  className="logs-autocomplete-item"
                  data-active={idx === activeAcIdx ? 'true' : undefined}
                  onMouseEnter={() => setActiveAcIdx(idx)}
                  onMouseDown={(e) => { e.preventDefault(); applySuggestion(sug) }}
                >
                  <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
                    <Badge size="sm">
                      {sug.kind === 'key' ? '字段' : sug.kind === 'value' ? '值' : '逻辑'}
                    </Badge>
                    <span style={{ fontFamily: 'var(--font-anthropic-mono)', fontWeight: 500, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                      {sug.label}
                    </span>
                  </span>
                  <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-muted)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', maxWidth: 260 }}>
                    {sug.hits !== undefined ? `${sug.hits.toLocaleString()} hits` : sug.description}
                  </span>
                </button>
              ))}
            </div>
          )}
        </div>

        <Popover
          open={rangeOpen}
          onOpenChange={(open) => {
            setRangeOpen(open)
            if (open) {
              const r = parseCustomRange(customStart, customEnd)
              if (r) setCustomDraft(r)
            }
          }}
        >
          <PopoverTrigger
            render={
              <CdsButton icon={<Clock size={14} aria-hidden="true" />} className="tabular-nums">
                {formatRangeLabel(rangePreset, customStart, customEnd)}
              </CdsButton>
            }
          />
          <PopoverContent align="end">{rangePopoverContent}</PopoverContent>
        </Popover>

        <CdsButton
          variant={liveTail ? 'tinted' : 'secondary'}
          icon={<StatusDot kind={liveTail ? 'running' : 'muted'} pulse={liveTail} />}
          onClick={onToggleLiveTail}
        >
          Live Tail
        </CdsButton>

        <CdsButton variant="primary" icon={<Search size={14} aria-hidden="true" />} loading={loading} onClick={() => commitAndSubmit()}>
          查询
        </CdsButton>
      </div>
    </div>
  )
}
