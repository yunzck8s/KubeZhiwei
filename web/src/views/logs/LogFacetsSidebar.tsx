// 日志探索器左侧可折叠 Facets 维度筛选栏（多值勾选 / Only / 排除 / 占比条 / 精确度提示）
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { ChevronDown, ChevronRight, Filter, Minus, PanelLeftClose, PanelLeftOpen, Search } from 'lucide-react'
import type { UnifiedFacetGroup, UnifiedFacetValue } from '../../api/logsTypes'
import { CdsButton, SkeletonBlock, StatusDot, type StatusDotKind } from '../../components/ui'
import { Checkbox } from '../../components/ui/checkbox'
import { Input } from '../../components/ui/input'
import { SimpleTooltip } from '../../components/ui/tooltip'
import {
  canonicalizeFacetKey,
  canonicalizeFacetValue,
  parseLogQueryDsl,
} from '../../lib/logQueryDsl'
import { mergeFacetGroupValues } from './logExplorerModel'

const EXPANDABLE_FACET_KEYS = new Set(['service', 'pod', 'namespace', 'container', 'host'])
const ALWAYS_SEARCHABLE_FACET_KEYS = ['service', 'pod'] as const
const NON_REMOTE_SEARCH_KEYS = new Set(['status', 'source'])
const DEFAULT_FACET_LABELS: Record<string, string> = {
  service: 'Service',
  pod: 'Pod',
  namespace: 'Namespace',
  container: 'Container',
  host: 'Host',
}

export interface LogFacetsSidebarProps {
  facets: UnifiedFacetGroup[]
  accuracy: string
  sampleSize: number
  loading?: boolean
  collapsed: boolean
  onToggleCollapse: () => void
  query: string
  resetKey?: string
  onToggleFacet: (key: string, value: string) => void
  onOnlyFacet: (key: string, value: string) => void
  onExcludeFacet: (key: string, value: string) => void
  onSearchFacetValues?: (search: string, fields: string[]) => Promise<Record<string, UnifiedFacetValue[]>>
  onLoadMoreFacet?: (groupKey: string) => Promise<UnifiedFacetValue[]>
}

function statusKindForValue(val: string): StatusDotKind {
  const lower = val.toLowerCase()
  if (lower === 'error') return 'error'
  if (lower === 'warn') return 'warning'
  if (lower === 'ok') return 'ready'
  if (lower === 'debug') return 'muted'
  return 'running'
}

export function LogFacetsSidebar({
  facets,
  accuracy,
  sampleSize,
  loading = false,
  collapsed,
  onToggleCollapse,
  query,
  resetKey,
  onToggleFacet,
  onOnlyFacet,
  onExcludeFacet,
  onSearchFacetValues,
  onLoadMoreFacet,
}: LogFacetsSidebarProps) {
  const [filterText, setFilterText] = useState('')
  const [collapsedGroups, setCollapsedGroups] = useState<Record<string, boolean>>({})
  const [expandedByGroup, setExpandedByGroup] = useState<Record<string, UnifiedFacetValue[]>>({})
  const [expandingGroups, setExpandingGroups] = useState<Record<string, boolean>>({})
  const [remoteMatches, setRemoteMatches] = useState<Record<string, UnifiedFacetValue[]>>({})
  const [remoteSearching, setRemoteSearching] = useState(false)
  const [prevResetKey, setPrevResetKey] = useState(resetKey)
  const searchSeqRef = useRef(0)
  const expandSeqRef = useRef(0)

  if (prevResetKey !== resetKey) {
    setPrevResetKey(resetKey)
    setExpandedByGroup({})
    setExpandingGroups({})
    setRemoteMatches({})
    setRemoteSearching(false)
  }

  useLayoutEffect(() => {
    searchSeqRef.current += 1
    expandSeqRef.current += 1
  }, [resetKey])

  const parsed = useMemo(() => parseLogQueryDsl(query), [query])

  const searchableFieldsKey = useMemo(() => {
    const fields = new Set<string>(ALWAYS_SEARCHABLE_FACET_KEYS)
    for (const g of facets) {
      if (NON_REMOTE_SEARCH_KEYS.has(g.key)) continue
      if (g.values.length >= 10) fields.add(g.key)
    }
    return Array.from(fields).sort().join('\0')
  }, [facets])

  useEffect(() => {
    const trimmed = filterText.trim()
    if (!trimmed || !onSearchFacetValues) return
    const fields = searchableFieldsKey ? searchableFieldsKey.split('\0') : []
    if (fields.length === 0) return
    const seq = ++searchSeqRef.current
    const timer = setTimeout(() => {
      if (seq !== searchSeqRef.current) return
      setRemoteSearching(true)
      void onSearchFacetValues(trimmed, fields)
        .then((res) => {
          if (seq !== searchSeqRef.current) return
          setRemoteMatches(res ?? {})
          setRemoteSearching(false)
        })
        .catch(() => {
          if (seq !== searchSeqRef.current) return
          setRemoteSearching(false)
        })
    }, 250)
    return () => clearTimeout(timer)
  }, [filterText, onSearchFacetValues, resetKey, searchableFieldsKey])

  const handleFilterChange = (next: string) => {
    setFilterText(next)
    if (!next.trim()) {
      searchSeqRef.current += 1
      setRemoteMatches({})
      setRemoteSearching(false)
    } else if (onSearchFacetValues) {
      setRemoteSearching(true)
    }
  }

  const handleLoadMore = async (groupKey: string) => {
    if (!onLoadMoreFacet || expandingGroups[groupKey]) return
    const seq = expandSeqRef.current
    setExpandingGroups((prev) => ({ ...prev, [groupKey]: true }))
    try {
      const more = await onLoadMoreFacet(groupKey)
      if (seq !== expandSeqRef.current) return
      const baseValues = facets.find((g) => g.key === groupKey)?.values ?? []
      setExpandedByGroup((prev) => ({
        ...prev,
        [groupKey]: mergeFacetGroupValues(baseValues, more ?? []),
      }))
    } catch {
      // 保持原状允许重试
    } finally {
      if (seq === expandSeqRef.current) {
        setExpandingGroups((prev) => {
          if (!prev[groupKey]) return prev
          const next = { ...prev }
          delete next[groupKey]
          return next
        })
      }
    }
  }

  const mergedFacets = useMemo(() => {
    const seen = new Set<string>()
    const result: UnifiedFacetGroup[] = []
    for (const g of facets) {
      let values = g.values
      const expanded = expandedByGroup[g.key]
      if (expanded && expanded.length > 0) {
        values = mergeFacetGroupValues(values, expanded)
      }
      const remote = remoteMatches[g.key]
      if (remote && remote.length > 0) {
        values = mergeFacetGroupValues(values, remote)
      }
      seen.add(g.key)
      result.push({ ...g, values })
    }
    for (const [key, remote] of Object.entries(remoteMatches)) {
      if (!seen.has(key) && remote.length > 0) {
        seen.add(key)
        result.push({
          key,
          label: DEFAULT_FACET_LABELS[key] ?? key,
          values: mergeFacetGroupValues([], remote),
        })
      }
    }
    return result
  }, [facets, expandedByGroup, remoteMatches])

  const filteredFacets = useMemo(() => {
    const q = filterText.trim().toLowerCase()
    if (!q) return mergedFacets
    return mergedFacets
      .map((g) => {
        const groupMatches =
          g.label.toLowerCase().includes(q) || g.key.toLowerCase().includes(q)
        const matchingValues = groupMatches
          ? g.values
          : g.values.filter((v) => v.value.toLowerCase().includes(q))
        return { ...g, values: matchingValues }
      })
      .filter((g) => g.values.length > 0)
  }, [mergedFacets, filterText])

  if (collapsed) {
    return (
      <aside
        aria-label="维度筛选侧栏（已收起）"
        className="logs-facets-rail-collapsed"
      >
        <SimpleTooltip title="展开维度筛选栏" side="right">
          <CdsButton
            variant="ghost"
            size="xs"
            aria-label="展开维度筛选栏"
            icon={<PanelLeftOpen size={14} aria-hidden="true" />}
            onClick={onToggleCollapse}
            style={{ width: 'var(--cds-h-control--xs)', paddingInline: 0 }}
          />
        </SimpleTooltip>
        <span className="logs-facets-collapsed-label">
          维度筛选
        </span>
      </aside>
    )
  }

  const isSampled = accuracy === 'sampled'
  const isExact = accuracy === 'exact'

  return (
    <aside className="logs-facets-rail" data-cds="Card" aria-label="日志维度筛选">
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 6,
          padding: '0 2px',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
          <Filter size={12} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />
          <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-primary)' }}>
            维度筛选
          </span>
          {(isSampled || isExact) && (
            <SimpleTooltip
              title={
                isSampled
                  ? `基于最近 ${sampleSize.toLocaleString()} 条样本统计估算`
                  : '基于全量命中日志精确聚合'
              }
            >
              <span
                className="tabular-nums"
                style={{
                  fontSize: 11,
                  padding: '1px 6px',
                  borderRadius: 'var(--radius-sm)',
                  background: isSampled ? 'var(--cds-tint-warning)' : 'var(--cds-tint-success)',
                  color: isSampled ? 'var(--cds-warning)' : 'var(--cds-success)',
                  fontWeight: 500,
                  whiteSpace: 'nowrap',
                }}
              >
                {isSampled ? `抽样 ${sampleSize.toLocaleString()} 条` : '精确'}
              </span>
            </SimpleTooltip>
          )}
        </div>

        <SimpleTooltip title="收起维度筛选栏">
          <CdsButton
            variant="ghost"
            size="xs"
            aria-label="收起维度筛选栏"
            icon={<PanelLeftClose size={14} aria-hidden="true" />}
            onClick={onToggleCollapse}
            style={{ width: 'var(--cds-h-control--xs)', paddingInline: 0 }}
          />
        </SimpleTooltip>
      </div>

      <Input
        size="sm"
        allowClear
        aria-label="过滤维度或取值"
        prefix={<Search size={12} aria-hidden="true" style={{ color: 'var(--cds-text-muted)' }} />}
        placeholder="Search facets..."
        value={filterText}
        onChange={(e) => handleFilterChange(e.target.value)}
        onClear={() => handleFilterChange('')}
      />

      {loading && facets.length === 0 ? (
        <div style={{ padding: '6px 4px' }}>
          <SkeletonBlock rows={6} />
        </div>
      ) : filteredFacets.length === 0 ? (
        <div
          style={{
            padding: '24px 8px',
            textAlign: 'center',
            fontSize: 12,
            color: 'var(--cds-text-muted)',
          }}
        >
          {filterText.trim()
            ? (remoteSearching ? '正在检索服务端维度…' : '未匹配到筛选维度')
            : '当前查询暂无可用维度分布'}
        </div>
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
          {filteredFacets.map((group) => {
            const isGroupCollapsed = Boolean(collapsedGroups[group.key])
            const km = canonicalizeFacetKey(group.key)
            const maxCount = group.values.reduce((m, item) => (item.count > m ? item.count : m), 1)

            return (
              <div key={group.key} className="logs-facet-group">
                <button
                  type="button"
                  className="logs-facet-group-head"
                  aria-expanded={!isGroupCollapsed}
                  onClick={() =>
                    setCollapsedGroups((prev) => ({
                      ...prev,
                      [group.key]: !prev[group.key],
                    }))
                  }
                >
                  <span style={{ display: 'inline-flex', alignItems: 'center', gap: 5, minWidth: 0 }}>
                    {isGroupCollapsed ? (
                      <ChevronRight size={12} aria-hidden="true" style={{ color: 'var(--cds-text-muted)' }} />
                    ) : (
                      <ChevronDown size={12} aria-hidden="true" style={{ color: 'var(--cds-text-muted)' }} />
                    )}
                    <span
                      style={{
                        overflow: 'hidden',
                        textOverflow: 'ellipsis',
                        whiteSpace: 'nowrap',
                      }}
                    >
                      {group.label || group.key}
                    </span>
                  </span>
                  <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>
                    {group.values.length}
                  </span>
                </button>

                {!isGroupCollapsed && (
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 2, marginTop: 2 }}>
                    {group.values.map((item) => {
                      const canonVal = canonicalizeFacetValue(km.key, item.value)
                      const isActive = parsed.canonicalFacets[km.key]?.includes(canonVal) ?? false
                      const isExcluded = parsed.excludedFacets[km.key]?.includes(canonVal) ?? false
                      const pct = Math.max(4, Math.min(100, Math.round((item.count / maxCount) * 100)))

                      return (
                        <div
                          key={item.value}
                          className="logs-facet-item"
                          data-active={isActive ? 'true' : undefined}
                          data-excluded={isExcluded ? 'true' : undefined}
                        >
                          <button
                            type="button"
                            onClick={() => onToggleFacet(group.key, item.value)}
                            title={`${item.value} (${item.count.toLocaleString()})`}
                            style={{
                              flex: 1,
                              minWidth: 0,
                              display: 'flex',
                              flexDirection: 'column',
                              gap: 3,
                              border: 'none',
                              background: 'transparent',
                              padding: 0,
                              color: 'inherit',
                              textAlign: 'left',
                              cursor: 'pointer',
                            }}
                          >
                            <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0, minHeight: 'var(--cds-h-control-nested)' }}>
                              <Checkbox
                                checked={isActive}
                                indeterminate={isExcluded}
                                tabIndex={-1}
                                aria-hidden="true"
                                style={{ pointerEvents: 'none', transform: 'scale(0.88)' }}
                              />
                              {km.key === 'status' && (
                                <StatusDot kind={statusKindForValue(canonVal)} pulse={false} />
                              )}
                              <span
                                style={{
                                  flex: 1,
                                  minWidth: 0,
                                  overflow: 'hidden',
                                  textOverflow: 'ellipsis',
                                  whiteSpace: 'nowrap',
                                  fontFamily: 'var(--font-anthropic-mono)',
                                  fontSize: 12,
                                }}
                              >
                                {item.value}
                              </span>
                            </div>

                            <div
                              aria-hidden="true"
                              style={{
                                width: '100%',
                                height: 2,
                                borderRadius: 1,
                                background: 'var(--cds-alpha-2)',
                                overflow: 'hidden',
                              }}
                            >
                              <div
                                style={{
                                  width: `${pct}%`,
                                  height: '100%',
                                  background: isExcluded ? 'var(--cds-error)' : 'var(--cds-interact)',
                                  opacity: isActive || isExcluded ? 0.85 : 0.45,
                                }}
                              />
                            </div>
                          </button>

                          <span className="logs-facet-count">{item.count.toLocaleString()}</span>

                          <div className="logs-facet-actions">
                            <button
                              type="button"
                              aria-label={`仅看 ${group.key}:${item.value}`}
                              title="仅看此值 (Only)"
                              onClick={(e) => {
                                e.stopPropagation()
                                onOnlyFacet(group.key, item.value)
                              }}
                              style={{
                                border: 'none',
                                borderRadius: 'var(--radius-sm)',
                                padding: '1px 5px',
                                background: 'var(--cds-tint-interact)',
                                color: 'var(--cds-interact-text)',
                                fontSize: 11,
                                fontWeight: 500,
                                cursor: 'pointer',
                              }}
                            >
                              Only
                            </button>
                            <button
                              type="button"
                              aria-label={`排除 ${group.key}:${item.value}`}
                              title="排除此值"
                              onClick={(e) => {
                                e.stopPropagation()
                                onExcludeFacet(group.key, item.value)
                              }}
                              style={{
                                border: 'none',
                                borderRadius: 'var(--radius-sm)',
                                padding: '1px 5px',
                                background: 'var(--cds-tint-error)',
                                color: 'var(--cds-error)',
                                fontSize: 11,
                                fontWeight: 600,
                                cursor: 'pointer',
                                display: 'inline-flex',
                                alignItems: 'center',
                              }}
                            >
                              <Minus size={12} aria-hidden="true" />
                            </button>
                          </div>
                        </div>
                      )
                    })}
                    {(EXPANDABLE_FACET_KEYS.has(group.key) || group.key.startsWith('@')) &&
                      !filterText.trim() &&
                      !expandedByGroup[group.key] &&
                      group.values.length >= 10 &&
                      Boolean(onLoadMoreFacet) && (
                        <button
                          type="button"
                          disabled={Boolean(expandingGroups[group.key])}
                          onClick={() => void handleLoadMore(group.key)}
                          style={{
                            marginTop: 2,
                            padding: '2px 4px',
                            border: 'none',
                            background: 'transparent',
                            color: 'var(--cds-interact-text)',
                            fontSize: 11,
                            fontWeight: 500,
                            textAlign: 'left',
                            cursor: expandingGroups[group.key] ? 'wait' : 'pointer',
                            opacity: expandingGroups[group.key] ? 0.7 : 1,
                          }}
                        >
                          {expandingGroups[group.key] ? '加载中…' : '展开更多…'}
                        </button>
                      )}
                  </div>
                )}
              </div>
            )
          })}
        </div>
      )}
    </aside>
  )
}
