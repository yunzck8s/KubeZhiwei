// IAM 权限矩阵组件：按平台 / 集群 / 命名空间作用域与业务分组展示权限字典，支持只读字典浏览与交互式勾选授权。
// 遵循 CDS 2.0 单闭合边框原则（Surface 3 分组底衬 + 发丝分割线，无嵌套闭合 border）。
import { useMemo, useState } from 'react'
import { Search } from 'lucide-react'
import { SCOPE_META } from '../../api/iam'
import type { PermissionMeta, ScopeLevel } from '../../api/iam'
import { isPermissionAllowedForRoleScope, permissionAllowsScope } from '../../lib/iamBindingModel'
import { CdsButton, EmptyState, Mono, SegmentedControl } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { Checkbox } from '../../components/ui/checkbox'
import { Input } from '../../components/ui/input'
import { Switch } from '../../components/ui/switch'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { SkeletonBlock } from '../../components/cds/StatusIndicators'
import { scopeTone } from './iamTone'

export interface PermissionMatrixProps {
  permissions: PermissionMeta[]
  selectedCodes: string[]
  onChange?: (nextCodes: string[]) => void
  /** 角色作用域限制：platform 仅平台，namespace 仅命名空间，cluster 包含集群与命名空间，all 展示全部 */
  scopeLevel?: ScopeLevel | 'all'
  readOnly?: boolean
  /** 权限字典纯浏览模式：不渲染勾选框与已选计数 */
  catalogMode?: boolean
  loading?: boolean
}

export function PermissionMatrix({
  permissions,
  selectedCodes,
  onChange,
  scopeLevel = 'all',
  readOnly = false,
  catalogMode = false,
  loading = false,
}: PermissionMatrixProps) {
  const [keyword, setKeyword] = useState('')
  const [subScopeFilter, setSubScopeFilter] = useState<'all' | ScopeLevel>('all')
  const [onlySelected, setOnlySelected] = useState(false)

  // 当外层角色作用域切换时重置子作用域过滤
  const [prevScope, setPrevScope] = useState(scopeLevel)
  if (prevScope !== scopeLevel) {
    setPrevScope(scopeLevel)
    setSubScopeFilter('all')
  }

  const safePerms = useMemo(() => permissions ?? [], [permissions])
  const selectedSet = useMemo(() => new Set(selectedCodes ?? []), [selectedCodes])

  const scopeEligible = useMemo(
    () => safePerms.filter((p) => isPermissionAllowedForRoleScope(p, scopeLevel)),
    [safePerms, scopeLevel],
  )

  const filtered = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    return scopeEligible.filter((p) => {
      if (subScopeFilter !== 'all' && !permissionAllowsScope(p, subScopeFilter)) return false
      if (!catalogMode && onlySelected && !selectedSet.has(p.code)) return false
      if (!q) return true
      return (
        p.name.toLowerCase().includes(q) ||
        p.code.toLowerCase().includes(q) ||
        p.group.toLowerCase().includes(q) ||
        (p.description ?? '').toLowerCase().includes(q)
      )
    })
  }, [catalogMode, keyword, onlySelected, scopeEligible, selectedSet, subScopeFilter])

  const grouped = useMemo(() => {
    const map = new Map<string, PermissionMeta[]>()
    for (const p of filtered) {
      const g = p.group || '其他权限'
      const arr = map.get(g)
      if (arr) {
        arr.push(p)
      } else {
        map.set(g, [p])
      }
    }
    return Array.from(map.entries()).map(([group, items]) => ({ group, items }))
  }, [filtered])

  const interactive = !readOnly && !catalogMode && Boolean(onChange)

  const toggleCode = (code: string) => {
    if (!interactive || !onChange) return
    const next = new Set(selectedSet)
    if (next.has(code)) {
      next.delete(code)
    } else {
      next.add(code)
    }
    onChange(Array.from(next))
  }

  const toggleGroup = (items: PermissionMeta[]) => {
    if (!interactive || !onChange) return
    const allChecked = items.every((it) => selectedSet.has(it.code))
    const next = new Set(selectedSet)
    for (const it of items) {
      if (allChecked) {
        next.delete(it.code)
      } else {
        next.add(it.code)
      }
    }
    onChange(Array.from(next))
  }

  const selectVisible = () => {
    if (!interactive || !onChange) return
    const next = new Set(selectedSet)
    for (const it of filtered) next.add(it.code)
    onChange(Array.from(next))
  }

  const clearVisible = () => {
    if (!interactive || !onChange) return
    const visibleSet = new Set(filtered.map((it) => it.code))
    onChange(Array.from(selectedSet).filter((c) => !visibleSet.has(c)))
  }

  const subScopeOptions = useMemo(() => {
    if (scopeLevel === 'platform' || scopeLevel === 'namespace') return null
    if (scopeLevel === 'cluster') {
      return [
        { value: 'all' as const, label: '全部' },
        { value: 'cluster' as const, label: '集群级' },
        { value: 'namespace' as const, label: '命名空间级' },
      ]
    }
    return [
      { value: 'all' as const, label: '全部' },
      { value: 'platform' as const, label: '平台级' },
      { value: 'cluster' as const, label: '集群级' },
      { value: 'namespace' as const, label: '命名空间级' },
    ]
  }, [scopeLevel])

  const selectedInScopeCount = useMemo(
    () => scopeEligible.filter((p) => selectedSet.has(p.code)).length,
    [scopeEligible, selectedSet],
  )

  if (loading && safePerms.length === 0) {
    return <SkeletonBlock rows={6} label="加载权限字典…" />
  }

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2.5">
        <div className="flex min-w-0 flex-[1_1_260px] flex-wrap items-center gap-2">
          <Input
            allowClear
            aria-label="搜索权限"
            prefix={<Search size={14} aria-hidden="true" className="text-[var(--cds-text-tertiary)]" />}
            placeholder="搜索权限名称 / 编码 / 说明…"
            value={keyword}
            onValueChange={setKeyword}
            onClear={() => setKeyword('')}
            className="w-60 max-w-full"
          />
          {subScopeOptions && (
            <SegmentedControl<'all' | ScopeLevel>
              size="sm"
              value={subScopeFilter}
              onChange={setSubScopeFilter}
              options={subScopeOptions}
            />
          )}
          {!catalogMode && (
            <div className="flex items-center gap-1.5 text-footnote text-[var(--cds-text-secondary)]">
              <Switch size="sm" aria-label="仅看已选" checked={onlySelected} onCheckedChange={setOnlySelected} />
              <span>仅看已选</span>
            </div>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {!catalogMode && (
            <span className="text-footnote tabular-nums text-[var(--cds-text-tertiary)]">
              已选 <strong className="font-semibold text-[var(--cds-text-primary)]">{selectedInScopeCount}</strong> /{' '}
              {scopeEligible.length} 项
            </span>
          )}
          {interactive && (
            <>
              <CdsButton size="xs" variant="tinted" onClick={selectVisible} disabled={filtered.length === 0}>
                全选可见
              </CdsButton>
              <CdsButton size="xs" variant="ghost" onClick={clearVisible} disabled={filtered.length === 0}>
                清空可见
              </CdsButton>
            </>
          )}
        </div>
      </div>

      {grouped.length === 0 ? (
        <EmptyState
          variant="search"
          title="没有匹配的权限项"
          hint={onlySelected ? '当前尚未选中任何权限，可关闭「仅看已选」后勾选授权。' : '尝试调整搜索词或作用域筛选。'}
        />
      ) : (
        <div className="flex flex-col gap-2.5">
          {grouped.map(({ group, items }) => {
            const checkedInGroup = items.filter((it) => selectedSet.has(it.code)).length
            const allChecked = checkedInGroup === items.length && items.length > 0
            const indeterminate = checkedInGroup > 0 && checkedInGroup < items.length
            return (
              <div key={group} className="overflow-hidden rounded-cds bg-[var(--cds-surface-3)]">
                <div className="flex items-center justify-between gap-2 px-3.5 py-[9px]" style={{ borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
                  <div className="flex items-center gap-2">
                    {interactive && (
                      <Checkbox
                        checked={allChecked}
                        indeterminate={indeterminate}
                        onCheckedChange={() => toggleGroup(items)}
                        aria-label={`全选分组 ${group}`}
                      />
                    )}
                    <span className="text-body font-semibold text-[var(--cds-text-primary)]">{group}</span>
                  </div>
                  <span className="text-footnote tabular-nums text-[var(--cds-text-tertiary)]">
                    {catalogMode ? `${items.length} 项` : `${checkedInGroup} / ${items.length}`}
                  </span>
                </div>

                <div className="grid grid-cols-[repeat(auto-fill,minmax(230px,1fr))] gap-2 p-3">
                  {items.map((perm) => {
                    const checked = selectedSet.has(perm.code)
                    const scopeLabel = (SCOPE_META[perm.scope_level] ?? { label: perm.scope_level }).label
                    const lit = !catalogMode && checked
                    return (
                      <div
                        key={perm.code}
                        onClick={interactive ? () => toggleCode(perm.code) : undefined}
                        className={`flex min-w-0 items-start gap-2 rounded-cds-sm px-2.5 py-[9px] transition-[background,box-shadow] duration-[120ms] ease-in-out ${
                          lit
                            ? 'bg-[var(--cds-tint-interact)] shadow-[inset_0_0_0_var(--cds-ring-hairline)_color-mix(in_srgb,var(--cds-interact)_48%,transparent)]'
                            : 'bg-[var(--cds-surface-2)]'
                        } ${interactive ? 'cursor-pointer' : 'cursor-default'}`}
                      >
                        {!catalogMode && (
                          <Checkbox
                            checked={checked}
                            disabled={!interactive || undefined}
                            onClick={(e) => e.stopPropagation()}
                            onCheckedChange={() => toggleCode(perm.code)}
                            className="mt-px"
                            aria-label={perm.name}
                          />
                        )}
                        <div className="min-w-0 flex-1">
                          <div className="flex items-center justify-between gap-1.5">
                            <span
                              className={`truncate text-footnote font-medium ${
                                lit ? 'text-[var(--cds-interact-text)]' : 'text-[var(--cds-text-primary)]'
                              }`}
                            >
                              {perm.name}
                            </span>
                            <Tag size="sm" tone={scopeTone(perm.scope_level)} className="shrink-0">
                              {scopeLabel}
                            </Tag>
                          </div>
                          <Mono className="mt-0.5 block truncate text-caption text-[var(--cds-text-tertiary)]">
                            {perm.code}
                          </Mono>
                          {perm.description && (
                            <SimpleTooltip title={perm.description}>
                              <div className="mt-[3px] line-clamp-2 text-caption leading-[1.4] text-[var(--cds-text-muted)]">
                                {perm.description}
                              </div>
                            </SimpleTooltip>
                          )}
                        </div>
                      </div>
                    )
                  })}
                </div>
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}
