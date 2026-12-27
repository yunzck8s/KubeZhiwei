import { useMemo, useState } from 'react'
import { ChevronDown } from 'lucide-react'
import type { MatchedAlertSummary, Silence } from '../../api/alerts'
import { isReadonly } from '../../api/auth'
import { useOptionalApp } from '../../context/AppContext'
import { useOptionalAuth } from '../../context/AuthContext'
import { ResourceToolbar } from '../../components/list'
import type { StatusPillItem } from '../../components/list'
import { ListPager } from '../../components/resource/resourceParts'
import { CdsButton, EmptyState, ErrorState, Mono, useCdsConfirm } from '../../components/ui'
import { Badge as Tag, TAG_COLOR_TO_TONE } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { paginateClient } from '../../lib/clientPaging'
import {
  extractAlertEntity,
  fmtShortTime,
  fmtTime,
  matcherStr,
  matcherOp,
  sevOfSeverity,
  sinceCn,
  untilCn,
} from './alertModel'
import type { SilenceStatusFilter } from './alertModel'
import {
  formatServiceScopesSummary,
  normalizeServiceScopes,
  parseServiceMatchers,
  serviceScopeNeeds,
} from './serviceSilenceModel'

function silenceScope(s: Silence): string[] {
  const seed = parseServiceMatchers(s.matchers.map((m) => ({ name: m.name, op: matcherOp(m), value: m.value })))
  if (!seed) return s.matchers.map(matcherStr)
  const scopes = normalizeServiceScopes(seed.scopes)
  const { needApp, needWorkload } = serviceScopeNeeds(scopes)
  const tags = [`服务静默 · ${seed.cluster || (seed.legacy ? '无集群标签' : '默认集群')} · ${formatServiceScopesSummary(scopes)}`]
  if (needApp && seed.application) tags.push(`应用 · ${seed.application}`)
  if (needWorkload && (seed.namespace || seed.deployment)) {
    tags.push(`${seed.namespace}/${seed.deployment}`)
  } else if (!needWorkload && seed.namespace) {
    tags.push(`命名空间 · ${seed.namespace}`)
  }
  return tags
}

export interface SilencesPanelProps {
  items: Silence[]
  loading: boolean
  hasLoadedOnce: boolean
  error: string | null
  retryingInSec: number
  retryAttempt: number
  onRetry: () => void
  statusFilter: SilenceStatusFilter
  onStatusFilterChange: (next: SilenceStatusFilter) => void
  searchQuery: string
  onSearchChange: (q: string) => void
  onEditSilence: (s: Silence) => void
  onReopenSilence: (s: Silence) => void
  onDeleteSilence: (s: Silence) => Promise<void>
  deletingId: string | null
  onJumpToMatchedAlert?: (m: MatchedAlertSummary) => void
}

const STATUS_META: Record<
  Silence['status'],
  { label: string; tagColor: keyof typeof TAG_COLOR_TO_TONE; rank: number }
> = {
  active: { label: '生效中', tagColor: 'success', rank: 0 },
  pending: { label: '待生效', tagColor: 'processing', rank: 1 },
  expired: { label: '已过期', tagColor: 'default', rank: 2 },
}

/** 展开后的「当前被该规则静默拦截的活动告警」列表（来自原 expandable.expandedRowRender） */
function MatchedAlertsBlock({
  matched,
  onJump,
}: {
  matched: MatchedAlertSummary[]
  onJump?: (m: MatchedAlertSummary) => void
}) {
  return (
    <div style={{ background: 'var(--cds-surface-3)', borderRadius: 8, padding: '10px 14px' }}>
      <div
        className="tabular-nums"
        style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginBottom: 8 }}
      >
        当前被该规则静默拦截的活动告警（{matched.length} 条）
      </div>
      <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
        {matched.map((m) => {
          const sev = sevOfSeverity(m.severity)
          const ent = extractAlertEntity(m.labels, m.annotations)
          return (
            <div
              key={m.fingerprint}
              onClick={() => onJump?.(m)}
              className={onJump ? 'cds-hover-ghost' : undefined}
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 12,
                padding: '6px 8px',
                borderRadius: 6,
                cursor: onJump ? 'pointer' : 'default',
              }}
            >
              <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0, flex: 1 }}>
                <Tag tone={TAG_COLOR_TO_TONE[sev.tag]}>{sev.label}</Tag>
                <span style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-text-primary)', flexShrink: 0 }}>
                  {ent.scope ? `${ent.scope}/` : ''}
                  {ent.service}
                </span>
                <span className="line-clamp-1" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                  {m.alertname}
                  {m.summary ? ` · ${m.summary}` : ''}
                </span>
              </div>
              <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', flexShrink: 0 }}>
                持续 {sinceCn(m.starts_at)}
              </span>
            </div>
          )
        })}
      </div>
    </div>
  )
}

export function SilencesPanel({
  items,
  loading,
  hasLoadedOnce,
  error,
  retryingInSec,
  retryAttempt,
  onRetry,
  statusFilter,
  onStatusFilterChange,
  searchQuery,
  onSearchChange,
  onEditSilence,
  onReopenSilence,
  onDeleteSilence,
  deletingId,
  onJumpToMatchedAlert,
}: SilencesPanelProps) {
  const confirm = useCdsConfirm()
  const auth = useOptionalAuth()
  const app = useOptionalApp()
  const readonly = auth?.me
    ? !auth.canAccess('alert.write', { cluster: app?.cluster, scopeLevel: 'cluster' })
    : isReadonly()
  const [expandedIds, setExpandedIds] = useState<string[]>([])
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(15)
  // 状态筛选或搜索变化回第 1 页（越界由 paginateClient 夹取）
  const filterKey = `${statusFilter}\u0000${searchQuery}`
  const [prevFilterKey, setPrevFilterKey] = useState(filterKey)
  if (prevFilterKey !== filterKey) {
    setPrevFilterKey(filterKey)
    setPage(1)
  }

  const isInitialLoading = loading && !hasLoadedOnce

  const statusCounts = useMemo(() => {
    let active = 0
    let pending = 0
    let expired = 0
    for (const s of items) {
      if (s.status === 'active') active++
      else if (s.status === 'pending') pending++
      else expired++
    }
    return { total: items.length, active, pending, expired }
  }, [items])

  const filtered = useMemo(() => {
    const q = searchQuery.trim().toLowerCase()
    return items
      .filter((s) => {
        if (statusFilter !== 'all' && s.status !== statusFilter) return false
        if (q) {
          const hay = [s.id, s.comment, s.created_by, ...silenceScope(s)]
            .filter(Boolean)
            .join(' ')
            .toLowerCase()
          if (!hay.includes(q)) return false
        }
        return true
      })
      .sort((a, b) => {
        const rDiff = STATUS_META[a.status].rank - STATUS_META[b.status].rank
        if (rDiff !== 0) return rDiff
        return new Date(b.created_at).getTime() - new Date(a.created_at).getTime()
      })
  }, [items, searchQuery, statusFilter])

  const paged = paginateClient(filtered, page, pageSize)
  if (!loading && paged.page !== page) setPage(paged.page)

  const statusPills: StatusPillItem[] = [
    { key: 'all', label: '全部', count: statusCounts.total },
    {
      key: 'active',
      label: '生效中',
      count: statusCounts.active,
      tone: statusCounts.active > 0 ? 'ok' : undefined,
    },
    {
      key: 'pending',
      label: '待生效',
      count: statusCounts.pending,
      tone: statusCounts.pending > 0 ? 'info' : undefined,
    },
    { key: 'expired', label: '已过期', count: statusCounts.expired, tone: 'muted' },
  ]

  const toggleExpanded = (id: string) => {
    setExpandedIds((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]))
  }

  const handleConfirmDelete = (s: Silence) => {
    const isExpire = s.status !== 'expired'
    confirm({
      title: isExpire ? '立即解除该静默规则？' : '删除已过期的静默记录？',
      description: isExpire
        ? `解除「${silenceScope(s).join('，')}」后，仍命中其他静默规则的告警将继续保持静默。`
        : '删除后该历史静默记录将从列表中移除。',
      confirmLabel: isExpire ? '立即解除' : '删除记录',
      variant: 'danger',
      onConfirm: () => onDeleteSilence(s),
    })
  }

  const actionsColumn: DataColumn<Silence> = {
    key: 'actions',
    title: '操作',
    width: 152,
    align: 'right',
    render: (_, s) => (
      <div
        onClick={(e) => e.stopPropagation()}
        style={{ display: 'inline-flex', alignItems: 'center', justifyContent: 'flex-end', gap: 6 }}
      >
        {s.status !== 'expired' ? (
          <>
            <CdsButton size="xs" variant="secondary" onClick={() => onEditSilence(s)}>
              编辑 / 延时
            </CdsButton>
            <CdsButton size="xs" variant="danger" loading={deletingId === s.id} onClick={() => handleConfirmDelete(s)}>
              解除
            </CdsButton>
          </>
        ) : (
          <>
            <CdsButton size="xs" variant="secondary" onClick={() => onReopenSilence(s)}>
              重开
            </CdsButton>
            <CdsButton size="xs" variant="ghost" loading={deletingId === s.id} onClick={() => handleConfirmDelete(s)}>
              删除
            </CdsButton>
          </>
        )}
      </div>
    ),
  }

  const columns: DataColumn<Silence>[] = [
    {
      key: 'status',
      title: '状态与命中',
      width: 164,
      render: (_, s) => {
        const meta = STATUS_META[s.status]
        const matchedList = s.matched_alerts ?? []
        const canExpand = matchedList.length > 0
        const expanded = expandedIds.includes(s.id)
        return (
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
            <Tag tone={TAG_COLOR_TO_TONE[meta.tagColor]}>{meta.label}</Tag>
            {s.status !== 'expired' && (
              <SimpleTooltip title={canExpand ? '点击展开当前命中的活动告警' : undefined}>
                <button
                  type="button"
                  disabled={!canExpand}
                  aria-expanded={canExpand ? expanded : undefined}
                  onClick={(e) => {
                    e.stopPropagation()
                    if (canExpand) toggleExpanded(s.id)
                  }}
                  className="tabular-nums"
                  style={{
                    display: 'inline-flex',
                    alignItems: 'center',
                    gap: 4,
                    height: 22,
                    padding: '0 7px',
                    borderRadius: 6,
                    border: 'none',
                    background: s.matched_count > 0 ? 'var(--cds-surface-3)' : 'transparent',
                    color: s.matched_count > 0 ? 'var(--cds-text-primary)' : 'var(--cds-text-tertiary)',
                    fontSize: 13,
                    fontFamily: 'inherit',
                    cursor: canExpand ? 'pointer' : 'default',
                  }}
                >
                  <span>拦截 {s.matched_count}</span>
                  {canExpand && (
                    <ChevronDown
                      size={10}
                      aria-hidden="true"
                      style={{
                        transform: expanded ? 'rotate(180deg)' : 'none',
                        transition: 'transform 140ms var(--cds-ease-swift)',
                      }}
                    />
                  )}
                </button>
              </SimpleTooltip>
            )}
          </div>
        )
      },
    },
    {
      key: 'matchers',
      title: '静默原因与匹配标签',
      minWidth: 280,
      render: (_, s) => {
        const matched = s.matched_alerts ?? []
        return (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 6, minWidth: 0 }}>
            <div style={{ display: 'flex', alignItems: 'baseline', gap: 8, flexWrap: 'wrap' }}>
              <span
                style={{
                  fontSize: 14,
                  fontWeight: 500,
                  color: s.status === 'expired' ? 'var(--cds-text-secondary)' : 'var(--cds-text-primary)',
                }}
              >
                {s.comment || '未填写静默原因'}
              </span>
              <span style={{ fontSize: 13, color: 'var(--cds-text-tertiary)' }}>创建人：{s.created_by || 'admin'}</span>
            </div>
            <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
              {silenceScope(s).map((label, idx) => (
                <span
                  key={`${label}_${idx}`}
                  style={{
                    maxWidth: '100%',
                    overflowWrap: 'anywhere',
                    display: 'inline-flex',
                    alignItems: 'center',
                    height: 24,
                    padding: '0 8px',
                    borderRadius: 5,
                    background: 'var(--cds-surface-3)',
                    color: 'var(--cds-text-secondary)',
                    fontSize: 13,
                  }}
                >
                  <Mono style={{ fontSize: 13 }}>{label}</Mono>
                </span>
              ))}
            </div>
            {expandedIds.includes(s.id) && matched.length > 0 && (
              <MatchedAlertsBlock matched={matched} onJump={onJumpToMatchedAlert} />
            )}
          </div>
        )
      },
    },
    {
      key: 'window',
      title: '生效窗口',
      width: 196,
      align: 'right',
      className: 'cds-col-optional',
      render: (_, s) => (
        <SimpleTooltip title={`${fmtTime(s.starts_at)} 至 ${fmtTime(s.ends_at)}`}>
          <div className="tabular-nums" style={{ textAlign: 'right' }}>
            <div
              style={{
                fontSize: 13,
                fontWeight: 500,
                color: s.status === 'active' ? 'var(--cds-text-primary)' : 'var(--cds-text-secondary)',
              }}
            >
              {s.status === 'active'
                ? `剩余 ${untilCn(s.ends_at)}`
                : s.status === 'pending'
                  ? `${untilCn(s.starts_at)} 后生效`
                  : '已到期'}
            </div>
            <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: 2 }}>
              {fmtShortTime(s.starts_at)} - {fmtShortTime(s.ends_at)}
            </div>
          </div>
        </SimpleTooltip>
      ),
    },
    ...(readonly ? [] : [actionsColumn]),
  ]

  const emptyFiltered = searchQuery.trim() || statusFilter !== 'all'

  return (
    <div>
      <ResourceToolbar
        search={searchQuery}
        onSearchChange={onSearchChange}
        searchPlaceholder="搜索匹配标签、静默备注或创建人…"
        searchWidth={248}
        statusPills={statusPills}
        statusValue={statusFilter}
        onStatusChange={(v) => onStatusFilterChange(v as SilenceStatusFilter)}
      />

      {error && !hasLoadedOnce ? (
        <div style={{ padding: '0 16px 16px' }}>
          <ErrorState message={error} retry={onRetry} retryingInSec={retryingInSec} retryAttempt={retryAttempt} />
        </div>
      ) : !isInitialLoading && filtered.length === 0 ? (
        <EmptyState
          variant={emptyFiltered ? 'search' : 'alerts'}
          title={emptyFiltered ? '没有匹配筛选条件的静默规则' : '暂无静默规则'}
          hint="可在变更维护窗口前新建静默规则，也可以在活动告警行一键静默单个实例或整组服务"
        />
      ) : (
        <DataTable<Silence>
          columns={columns}
          data={paged.items}
          rowKey="id"
          pagination={false}
          tableLayout="fixed"
          isInitialLoading={isInitialLoading}
          skeletonRows={5}
          scroll={{ x: 164 + 280 + 196 + (readonly ? 0 : 152) }}
        />
      )}
      {!isInitialLoading && !(error && !hasLoadedOnce) && (
        <ListPager page={paged.page} pageSize={pageSize} total={paged.total} onPage={setPage} onPageSize={setPageSize} />
      )}
    </div>
  )
}
