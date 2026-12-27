import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Plus, Search, Star } from 'lucide-react'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { useDebouncedValue } from '../hooks/useDebouncedValue'
import { getCrds } from '../api/k8s'
import type { CrdSummary } from '../api/types'
import {
  CRD_ECOSYSTEM_LABELS,
  CRD_ECOSYSTEM_ORDER,
  resolveCrdSummaryBrand,
  type CrdEcosystem,
} from '../lib/crdBrand'
import { toCrdFavoriteItem, useCrdFavorites } from '../lib/crdFavorites'
import { CrdBrandLogo } from '../components/CrdBrandLogo'
import {
  Card,
  CdsButton,
  CdsKpiCard,
  EmptyState,
  ErrorState,
  Mono,
  PageHeader,
  SegmentedControl,
  SkeletonSweep,
  WriteOnly,
} from '../components/ui'
import { Badge } from '../components/ui/badge'
import { Checkbox } from '../components/ui/checkbox'
import { Input } from '../components/ui/input'
import { SimpleTooltip } from '../components/ui/tooltip'

type CatalogMode = 'active' | 'all' | 'starred'
type ScopeFilter = 'all' | 'Namespaced' | 'Cluster'

const SEARCH_PLACEHOLDER = '搜索 Kind / API Group / 简称 / 生态（如 vmrule、cilium、certificate）'

export function CustomResources() {
  const { cluster, namespace, refreshToken } = useApp()
  const navigate = useNavigate()
  const { favorites, isFavorite, toggleFavorite } = useCrdFavorites()

  const [mode, setMode] = useState<CatalogMode>('active')
  const [scopeFilter, setScopeFilter] = useState<ScopeFilter>('all')
  const [countInCurrentNs, setCountInCurrentNs] = useState(false)
  const [keyword, setKeyword] = useState('')

  const envKey = `${cluster}/${namespace}`
  const [prevEnv, setPrevEnv] = useState(envKey)
  if (prevEnv !== envKey) {
    setPrevEnv(envKey)
    setKeyword('')
  }

  const debouncedKw = useDebouncedValue(keyword, 180)

  const countNs = countInCurrentNs ? namespace : ''
  const resetKey = `${cluster}/${countNs || '_all'}`

  const crdsState = useApi(
    () => getCrds(cluster, countNs),
    [cluster, countNs, refreshToken],
    { resetKey },
  )

  const allCrds = useMemo(() => crdsState.data ?? [], [crdsState.data])
  const hasAnyInstances = useMemo(() => allCrds.some((c) => c.instance_count > 0), [allCrds])

  // 当集群中全部 CRD 实例数均为空时，避免「仅看有实例」默认选项卡造成空屏误解
  const effectiveMode: CatalogMode = mode === 'active' && !crdsState.loading && allCrds.length > 0 && !hasAnyInstances
    ? 'all'
    : mode

  const filteredCrds = useMemo(() => {
    const q = debouncedKw.trim().toLowerCase()
    return allCrds.filter((c) => {
      if (effectiveMode === 'active' && c.instance_count <= 0) return false
      if (effectiveMode === 'starred' && !isFavorite(c.name)) return false
      if (scopeFilter !== 'all' && c.scope !== scopeFilter) return false
      if (!q) return true
      const meta = resolveCrdSummaryBrand(c)
      const hay = [
        c.name,
        c.kind,
        c.plural,
        c.group,
        meta.brandLabel,
        meta.ecosystemLabel,
        ...(c.short_names ?? []),
      ]
        .join(' ')
        .toLowerCase()
      return hay.includes(q)
    })
  }, [allCrds, debouncedKw, effectiveMode, scopeFilter, isFavorite])

  const grouped = useMemo(() => {
    const bucket = new Map<CrdEcosystem, CrdSummary[]>()
    for (const eco of CRD_ECOSYSTEM_ORDER) bucket.set(eco, [])
    for (const c of filteredCrds) {
      const meta = resolveCrdSummaryBrand(c)
      const list = bucket.get(meta.ecosystem) ?? bucket.get('custom')!
      list.push(c)
    }
    return CRD_ECOSYSTEM_ORDER.map((eco) => ({
      ecosystem: eco,
      label: CRD_ECOSYSTEM_LABELS[eco],
      items: bucket.get(eco) ?? [],
    })).filter((g) => g.items.length > 0)
  }, [filteredCrds])

  const stats = useMemo(() => {
    const activeCount = allCrds.filter((c) => c.instance_count > 0).length
    const totalInstances = allCrds.reduce((sum, c) => sum + Math.max(0, c.instance_count || 0), 0)
    return {
      totalCrds: allCrds.length,
      activeCount,
      totalInstances,
      starredCount: favorites.length,
    }
  }, [allCrds, favorites.length])

  const isInitialLoading = crdsState.loading && !crdsState.data

  return (
    <div className="cds-page-enter">
      <PageHeader
        title="自定义资源 (CRD)"
        meta={<span className="tabular-nums">共 {stats.totalCrds} 个扩展定义</span>}
        right={
          <WriteOnly>
            <CdsButton variant="primary" icon={<Plus size={14} aria-hidden="true" />} onClick={() => navigate('/resources/create')}>
              通用 YAML 创建
            </CdsButton>
          </WriteOnly>
        }
      />

      <div className="mb-3.5 grid gap-3" style={{ gridTemplateColumns: 'repeat(auto-fit, minmax(170px, 1fr))' }}>
        <CdsKpiCard label="已注册 CRD 定义" value={isInitialLoading ? '—' : stats.totalCrds} />
        <CdsKpiCard label="包含实例的 CRD" value={isInitialLoading ? '—' : stats.activeCount} accentColor="var(--cds-info)" />
        <CdsKpiCard
          label={countInCurrentNs && namespace ? `实例总数 (${namespace})` : '全集群 CR 实例数'}
          value={isInitialLoading ? '—' : stats.totalInstances}
          accentColor="var(--cds-success)"
        />
        <CdsKpiCard label="已固定到侧栏" value={stats.starredCount} />
      </div>

      <Card style={{ marginBottom: 16 }}>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-2.5">
            <SegmentedControl<CatalogMode>
              value={effectiveMode}
              onChange={(v) => setMode(v)}
              options={[
                { value: 'active', label: `仅看有实例 (${stats.activeCount})` },
                { value: 'all', label: `全部定义 (${stats.totalCrds})` },
                { value: 'starred', label: `★ 已收藏 (${stats.starredCount})` },
              ]}
            />
            <SegmentedControl<ScopeFilter>
              value={scopeFilter}
              onChange={(v) => setScopeFilter(v)}
              options={[
                { value: 'all', label: '全部作用域' },
                { value: 'Namespaced', label: 'Namespaced' },
                { value: 'Cluster', label: 'Cluster' },
              ]}
            />
            {namespace && (
              <label className="inline-flex cursor-pointer items-center gap-2 text-body">
                <Checkbox checked={countInCurrentNs} onCheckedChange={setCountInCurrentNs} />
                <span>仅统计当前命名空间 ({namespace})</span>
              </label>
            )}
          </div>

          <div className="max-w-full" style={{ width: 320 }}>
            <Input
              allowClear
              prefix={<Search size={14} aria-hidden="true" />}
              value={keyword}
              onValueChange={setKeyword}
              onClear={() => setKeyword('')}
              placeholder={SEARCH_PLACEHOLDER}
              aria-label={SEARCH_PLACEHOLDER}
            />
          </div>
        </div>
      </Card>

      {crdsState.error && !crdsState.data ? (
        <ErrorState
          message={crdsState.error}
          retry={crdsState.retry}
          retryingInSec={crdsState.retryingInSec}
          retryAttempt={crdsState.retryAttempt}
        />
      ) : isInitialLoading ? (
        <div className="grid gap-3" style={{ gridTemplateColumns: 'repeat(auto-fill, minmax(310px, 1fr))' }}>
          {Array.from({ length: 6 }, (_, idx) => (
            <Card key={idx}>
              <div className="flex items-center gap-3">
                <SkeletonSweep style={{ width: 34, height: 34, borderRadius: 8, flexShrink: 0 }} />
                <div style={{ flex: 1, minWidth: 0 }}>
                  <SkeletonSweep style={{ width: '58%', height: 14, borderRadius: 4, marginBottom: 8 }} />
                  <SkeletonSweep style={{ width: '82%', height: 12, borderRadius: 4 }} />
                </div>
              </div>
            </Card>
          ))}
        </div>
      ) : grouped.length === 0 ? (
        <Card>
          <EmptyState
            title={effectiveMode === 'starred' ? '尚未收藏任何自定义资源' : '没有匹配的自定义资源定义'}
            hint={
              effectiveMode === 'starred'
                ? '可在「全部定义」或「仅看有实例」中点击 CRD 卡片右上角 ★ 图标将其固定到左侧导航栏。'
                : '请尝试切换为「全部定义」或清空关键词过滤条件。'
            }
            action={
              effectiveMode !== 'all' && (
                <CdsButton variant="secondary" onClick={() => setMode('all')}>查看全部 CRD 定义</CdsButton>
              )
            }
          />
        </Card>
      ) : (
        <div className="flex flex-col gap-[18px]">
          {grouped.map((sec) => (
            <section key={sec.ecosystem}>
              <div className="mb-2.5 flex items-center gap-2">
                <span className="font-semibold text-[var(--cds-text-primary)]" style={{ fontSize: 13, letterSpacing: '-0.01em' }}>
                  {sec.label}
                </span>
                <Badge className="tabular-nums">{sec.items.length}</Badge>
              </div>

              <div className="grid gap-3" style={{ gridTemplateColumns: 'repeat(auto-fill, minmax(310px, 1fr))' }}>
                {sec.items.map((c) => {
                  const brand = resolveCrdSummaryBrand(c)
                  const starred = isFavorite(c.name)
                  const countRestricted = !c.authorized || c.instance_count < 0

                  return (
                    <Card
                      key={c.name}
                      pad="14px 16px"
                      onClick={() => navigate(`/crds/${encodeURIComponent(c.name)}`)}
                      style={{
                        display: 'flex',
                        flexDirection: 'column',
                        gap: 10,
                        minWidth: 0,
                      }}
                    >
                      <div className="flex items-start justify-between gap-2.5">
                        <div className="flex min-w-0 flex-1 items-center gap-2.5">
                          <CrdBrandLogo
                            group={c.group}
                            kind={c.kind}
                            categories={c.categories}
                            brandKey={c.brand_key}
                            ecosystem={c.ecosystem}
                            size={34}
                          />
                          <div style={{ minWidth: 0, flex: 1 }}>
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span
                                className="font-semibold text-[var(--cds-text-primary)]"
                                style={{ fontSize: 14, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}
                              >
                                {c.kind}
                              </span>
                              <Badge size="sm">{c.storage_version}</Badge>
                            </div>
                            <div
                              className="text-[var(--cds-text-tertiary)]"
                              style={{ marginTop: 2, fontSize: 12, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}
                              title={c.name}
                            >
                              <Mono style={{ fontSize: 12 }}>{c.group || 'core'}</Mono>
                            </div>
                          </div>
                        </div>

                        <div className="flex shrink-0 items-center gap-1.5">
                          <SimpleTooltip
                            title={
                              countRestricted
                                ? '当前集群凭据无该资源 list 权限'
                                : countInCurrentNs && namespace
                                  ? `${namespace} 中的实例数`
                                  : '全集群实例数'
                            }
                          >
                            <span
                              className="tabular-nums"
                              style={{
                                fontSize: 12,
                                fontWeight: 600,
                                padding: '2px 8px',
                                borderRadius: 999,
                                background: !countRestricted && c.instance_count > 0 ? brand.bgTintVar : 'var(--cds-alpha-2)',
                                color: !countRestricted && c.instance_count > 0 ? brand.accentVar : 'var(--cds-text-muted)',
                              }}
                            >
                              {countRestricted ? '无权限' : c.instance_count}
                            </span>
                          </SimpleTooltip>

                          <SimpleTooltip title={starred ? '取消固定到侧栏' : '固定到侧栏「扩展资源」'}>
                            <CdsButton
                              variant="ghost"
                              size="xs"
                              aria-label={starred ? `取消收藏 ${c.kind}` : `收藏 ${c.kind}`}
                              style={{ width: 'var(--cds-h-control--xs, 24px)', paddingInline: 0 }}
                              icon={
                                <Star
                                  size={14}
                                  aria-hidden="true"
                                  fill={starred ? 'var(--cds-warning)' : 'none'}
                                  style={{ color: starred ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)' }}
                                />
                              }
                              onClick={(e) => {
                                e.stopPropagation()
                                toggleFavorite(toCrdFavoriteItem(c))
                              }}
                            />
                          </SimpleTooltip>
                        </div>
                      </div>

                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <Badge tone={c.scope === 'Cluster' ? 'interact' : 'neutral'}>
                            {c.scope === 'Cluster' ? 'Cluster 全局' : 'Namespaced'}
                          </Badge>
                          <Badge>{brand.brandLabel}</Badge>
                          {(c.short_names ?? []).slice(0, 2).map((sn) => (
                            <Mono key={sn} style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>
                              {sn}
                            </Mono>
                          ))}
                        </div>

                        <WriteOnly>
                          {c.authorized && (
                            <CdsButton
                              variant="link"
                              size="xs"
                              style={{ padding: 0, height: 22 }}
                              onClick={(e) => {
                                e.stopPropagation()
                                navigate(`/crds/${encodeURIComponent(c.name)}/create`)
                              }}
                            >
                              + 新建
                            </CdsButton>
                          )}
                        </WriteOnly>
                      </div>
                    </Card>
                  )
                })}
              </div>
            </section>
          ))}
        </div>
      )}
    </div>
  )
}
