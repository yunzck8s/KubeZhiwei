// 事件 —— 集群事件流独立页。数据源 /api/k8s/events（后端按最近发生时间倒序，limit 截断），
// 类型 / 涉及对象 / 时间范围均为前端过滤，前端切片分页。
import { useMemo, useState } from 'react'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { useDebouncedValue } from '../hooks/useDebouncedValue'
import { getEvents } from '../api/k8s'
import type { EventItem } from '../api/types'
import { ListCard, ResourceToolbar } from '../components/list'
import { EmptyState, ErrorState, Mono, SegmentedControl } from '../components/ui'
import { Badge as Tag } from '../components/ui/badge'
import { DataTable } from '../components/ui/data-table'
import type { DataColumn } from '../components/ui/data-table-model'
import { Pagination } from '../components/ui/pagination'
import { SimpleTooltip } from '../components/ui/tooltip'
import { formatDateTime } from '../lib/format'

const EVENT_LIMIT = 500 // 单次拉取上限（后端默认 50，这里取大页面做前端过滤）

const TYPE_OPTIONS = [
  { v: '', label: '全部' },
  { v: 'Normal', label: 'Normal' },
  { v: 'Warning', label: 'Warning' },
]

type RangeKey = '' | '1h' | '6h' | '24h'
const RANGE_MS: Record<Exclude<RangeKey, ''>, number> = { '1h': 3600_000, '6h': 6 * 3600_000, '24h': 24 * 3600_000 }
const RANGE_OPTIONS: { v: RangeKey; label: string }[] = [
  { v: '', label: '全部' },
  { v: '1h', label: '最近 1 小时' },
  { v: '6h', label: '最近 6 小时' },
  { v: '24h', label: '最近 24 小时' },
]

/** 段选组（小标签 + SegmentedControl） */
function Seg<T extends string>({
  label,
  value,
  options,
  onChange,
}: {
  label: string
  value: T
  options: { v: T; label: string }[]
  onChange: (v: T) => void
}) {
  return (
    <div className="flex items-center gap-2">
      <span className="text-footnote font-semibold text-[var(--cds-text-tertiary)]">{label}</span>
      <SegmentedControl<T> options={options.map((o) => ({ value: o.v, label: o.label }))} value={value} onChange={(v) => onChange(v)} />
    </div>
  )
}

/** 涉及对象 "Kind/Name" 拆分（Name 为空时后端只给 Kind） */
function splitObject(obj: string): { kind: string; name: string } {
  const i = obj.indexOf('/')
  return i > 0 ? { kind: obj.slice(0, i), name: obj.slice(i + 1) } : { kind: '', name: obj }
}

/** 展开态 key：事件无唯一 id，用 命名空间+对象+Reason+时间 组合（重复行天然同 key，展开态共享可接受） */
const rowKey = (e: EventItem) => `${e.namespace}|${e.object}|${e.reason}|${e.lastTimestamp}`

export function Events() {
  const { cluster, namespace, refreshToken } = useApp()
  const [typeFilter, setTypeFilter] = useState('')
  const [range, setRange] = useState<RangeKey>('')
  const [keyword, setKeyword] = useState('')
  const debounced = useDebouncedValue(keyword)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(15)
  const [expanded, setExpanded] = useState<Set<string>>(new Set())

  // 集群 / 命名空间变化时：清空筛选并回到第 1 页；手动刷新保留当前搜索词、类型/时间筛选与展开分组
  const envKey = `${cluster}/${namespace}`
  const [prevEnvKey, setPrevEnvKey] = useState(envKey)
  if (prevEnvKey !== envKey) {
    setPrevEnvKey(envKey)
    setTypeFilter('')
    setRange('')
    setKeyword('')
    setPage(1)
    setExpanded(new Set())
  }

  // fetchedAt：取数时刻（Promise 回调内取 Date.now()，避免渲染期非纯调用），作为时间范围过滤的窗口锚点
  const events = useApi(
    () => getEvents({ cluster, namespace }, EVENT_LIMIT).then((d) => ({ ...d, fetchedAt: Date.now() })),
    [cluster, namespace, refreshToken],
    { resetKey: `${cluster}/${namespace}` },
  )
  const items = useMemo(() => (events.data?.items ?? []) as EventItem[], [events.data])

  const filtered = useMemo(() => {
    const kw = debounced.trim().toLowerCase()
    const fetchedAt = events.data?.fetchedAt ?? 0
    const minTs = range && fetchedAt ? fetchedAt - RANGE_MS[range] : 0
    return items.filter((e) => {
      if (typeFilter && e.type !== typeFilter) return false
      if (kw && !e.object.toLowerCase().includes(kw)) return false
      if (minTs > 0) {
        const t = Date.parse(e.lastTimestamp)
        if (Number.isNaN(t) || t < minTs) return false
      }
      return true
    })
  }, [items, events.data, typeFilter, debounced, range])

  const pageCount = Math.max(1, Math.ceil(filtered.length / pageSize))
  const cur = Math.min(page, pageCount)
  const paged = filtered.slice((cur - 1) * pageSize, cur * pageSize)

  const hasFilter = !!(typeFilter || debounced.trim() || range)

  function toggleExpand(key: string) {
    setExpanded((prev) => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  const columns: DataColumn<EventItem>[] = [
    {
      key: 'lastTimestamp',
      title: '时间',
      width: 180,
      render: (_, e) => (
        <span className="whitespace-nowrap text-footnote text-[var(--cds-text-tertiary)]">
          <Mono>{formatDateTime(e.lastTimestamp)}</Mono>
        </span>
      ),
    },
    {
      key: 'type',
      title: '类型',
      width: 90,
      render: (_, e) => <Tag tone={e.type === 'Warning' ? 'warning' : 'success'}>{e.type || '—'}</Tag>,
    },
    {
      key: 'reason',
      title: 'Reason',
      render: (_, e) => (
        <span className="inline-flex items-center gap-2">
          <span className="font-semibold">{e.reason || '—'}</span>
          <Tag className="tabular-nums">×{e.count}</Tag>
        </span>
      ),
    },
    {
      key: 'object',
      title: '涉及对象',
      render: (_, e) => {
        const obj = splitObject(e.object)
        return (
          <SimpleTooltip title={e.object}>
            <span className="inline-block max-w-[320px] truncate align-bottom text-footnote font-medium">
              <Mono>
                {obj.kind && <span className="font-semibold text-[var(--cds-text-tertiary)]">{obj.kind} / </span>}
                <span className="text-[var(--cds-info)]">{obj.name || '—'}</span>
              </Mono>
            </span>
          </SimpleTooltip>
        )
      },
    },
    {
      key: 'namespace',
      title: '命名空间',
      className: 'cds-col-optional',
      render: (_, e) => (
        <span className="whitespace-nowrap text-footnote text-[var(--cds-text-tertiary)]">
          <Mono>{e.namespace || '—'}</Mono>
        </span>
      ),
    },
    {
      // 消息：默认单行截断，悬停看全文，点击（或聚焦后 Enter / 空格）展开 / 收起
      key: 'message',
      title: '消息',
      render: (_, e) => {
        const key = rowKey(e)
        const open = expanded.has(key)
        return (
          <SimpleTooltip title={e.message}>
            <div
              role="button"
              tabIndex={0}
              aria-expanded={open}
              onClick={() => toggleExpand(key)}
              onKeyDown={(ev) => {
                if (ev.key === 'Enter' || ev.key === ' ') {
                  ev.preventDefault()
                  toggleExpand(key)
                }
              }}
              className={`cursor-pointer text-footnote leading-[1.6] text-[var(--cds-text-tertiary)] ${
                open ? 'whitespace-pre-wrap break-all' : 'max-w-[420px] truncate'
              }`}
            >
              {e.message}
            </div>
          </SimpleTooltip>
        )
      },
    },
  ]

  const isInitialLoading = events.loading && !events.data

  return (
    <div className="cds-page-enter">
      {/* 筛选区（一体式工具栏）：搜索在左正对「涉及对象」列，类型 / 时间为段选（全部前端过滤） */}
      <ListCard>
        <ResourceToolbar
          title="事件"
          search={keyword}
          onSearchChange={(v) => { setKeyword(v); setPage(1) }}
          searchPlaceholder="搜索涉及对象…"
          extraLeft={
            <>
              <Seg label="类型" value={typeFilter} options={TYPE_OPTIONS} onChange={(v) => { setTypeFilter(v); setPage(1) }} />
              <Seg label="时间" value={range} options={RANGE_OPTIONS} onChange={(v) => { setRange(v); setPage(1) }} />
            </>
          }
          onRefresh={events.retry}
          refreshing={events.loading}
        />

        {events.error && !events.data ? (
          <ErrorState
            message={events.error}
            retry={events.retry}
            retryingInSec={events.retryingInSec}
            retryAttempt={events.retryAttempt}
          />
        ) : !isInitialLoading && filtered.length === 0 ? (
          <EmptyState
            variant={hasFilter ? 'search' : 'alerts'}
            title={hasFilter ? '没有匹配的事件' : '暂无事件'}
            hint={hasFilter ? '可尝试放宽类型 / 时间范围或更换关键字。' : undefined}
          />
        ) : (
          <DataTable<EventItem>
            columns={columns}
            data={paged}
            pagination={false}
            isInitialLoading={isInitialLoading}
          />
        )}
        {!isInitialLoading && !(events.error && !events.data) && filtered.length > 0 && (
          <div className="flex justify-end px-5 py-3" style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
            <Pagination
              current={cur}
              pageSize={pageSize}
              total={filtered.length}
              showSizeChanger
              pageSizeOptions={[15, 30, 50]}
              showTotal={(t) => `共 ${t} 条`}
              // 改每页条数后的页码由 Pagination 原语算好后作为 p 传出（停在原来那一页第一条所在的页）
              onChange={(p, ps) => {
                if (ps !== pageSize) setPageSize(ps)
                setPage(p)
              }}
            />
          </div>
        )}
      </ListCard>
    </div>
  )
}
