import { useMemo, useState } from 'react'
import { ChevronDown, ExternalLink, FolderOpen, LayoutGrid, RotateCw, Search, Star } from 'lucide-react'
import type {
  GrafanaDashboardSummary,
  GrafanaFolderItem,
  GrafanaStatus,
  GrafanaVarOption,
  NormalizedDashboard,
  NormalizedVariable,
} from '../../api/grafana'
import { CdsButton, Card, Mono, SegmentedControl } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Combobox } from '../../components/ui/combobox'
import { DateRangePicker } from '../../components/ui/date-range-picker'
import { Input } from '../../components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '../../components/ui/popover'
import { Select } from '../../components/ui/select'
import { SimpleTooltip } from '../../components/ui/tooltip'
import {
  ALL_VAR_SENTINEL,
  GRAFANA_RANGE_PRESETS,
  GRAFANA_REFRESH_OPTIONS,
} from './grafanaModel'
import type { GrafanaRangePreset, GrafanaRefreshInterval } from './grafanaModel'

const SCENE_LABELS: Record<string, string> = {
  cluster: '集群',
  node: '节点',
  pod: 'Pod',
  namespace: '命名空间',
}

export interface GrafanaToolbarProps {
  status: GrafanaStatus | null
  folders: GrafanaFolderItem[]
  dashboards: GrafanaDashboardSummary[]
  activeUid: string
  activeDashboard: NormalizedDashboard | null
  favoriteUids: string[]
  viewMode: 'dashboard' | 'catalog'
  rangePreset: GrafanaRangePreset
  customRangeMs: [number, number] | null
  refreshSec: GrafanaRefreshInterval
  refreshing: boolean
  externalUrl: string
  variables: NormalizedVariable[]
  varOptionsMap: Record<string, GrafanaVarOption[]>
  varValues: Record<string, string[]>
  varLoadingMap: Record<string, boolean>
  onSelectDashboard: (uid: string) => void
  onToggleFavorite: (uid: string) => void
  onToggleViewMode: (next: 'dashboard' | 'catalog') => void
  onChangeRangePreset: (preset: Exclude<GrafanaRangePreset, 'custom'>) => void
  onChangeCustomRange: (rangeMs: [number, number] | null) => void
  onChangeRefreshSec: (sec: GrafanaRefreshInterval) => void
  onManualRefresh: () => void
  onChangeVariable: (name: string, nextValues: string[]) => void
}

export function GrafanaToolbar({
  status,
  folders,
  dashboards,
  activeUid,
  activeDashboard,
  favoriteUids,
  viewMode,
  rangePreset,
  customRangeMs,
  refreshSec,
  refreshing,
  externalUrl,
  variables,
  varOptionsMap,
  varValues,
  varLoadingMap,
  onSelectDashboard,
  onToggleFavorite,
  onToggleViewMode,
  onChangeRangePreset,
  onChangeCustomRange,
  onChangeRefreshSec,
  onManualRefresh,
  onChangeVariable,
}: GrafanaToolbarProps) {
  const [pickerOpen, setPickerOpen] = useState(false)
  const [pickerSearch, setPickerSearch] = useState('')
  const [pickerFolder, setPickerFolder] = useState<string>('__all__')

  const favSet = useMemo(() => new Set(favoriteUids), [favoriteUids])
  const activeSummary = useMemo(
    () => dashboards.find((d) => d.uid === activeUid) ?? null,
    [dashboards, activeUid],
  )

  const filteredDashboards = useMemo(() => {
    const q = pickerSearch.trim().toLowerCase()
    return dashboards.filter((d) => {
      if (pickerFolder !== '__all__' && d.folderUid !== pickerFolder) return false
      if (!q) return true
      return (
        d.title.toLowerCase().includes(q) ||
        d.folderTitle.toLowerCase().includes(q) ||
        d.uid.toLowerCase().includes(q) ||
        (d.tags ?? []).some((t) => t.toLowerCase().includes(q))
      )
    })
  }, [dashboards, pickerFolder, pickerSearch])

  const pinnedInPicker = useMemo(
    () => filteredDashboards.filter((d) => favSet.has(d.uid)),
    [filteredDashboards, favSet],
  )
  const othersInPicker = useMemo(
    () => filteredDashboards.filter((d) => !favSet.has(d.uid)),
    [filteredDashboards, favSet],
  )

  const visibleVariables = useMemo(
    () => variables.filter((v) => v.hide !== 2 && v.type !== 'constant'),
    [variables],
  )

  const displayTitle = activeDashboard?.title || activeSummary?.title || '选择监控大盘'
  const displayFolder = activeDashboard?.folderTitle || activeSummary?.folderTitle || ''
  const isCurrentFav = Boolean(activeUid && favSet.has(activeUid))

  const pickerContent = (
    <div style={{ width: 420, maxWidth: 'calc(100vw - 48px)' }}>
      <Input
        allowClear
        size="sm"
        prefix={<Search size="1em" aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />}
        placeholder="搜索大盘名称、目录、标签或 UID…"
        aria-label="搜索监控大盘"
        value={pickerSearch}
        onChange={(e) => setPickerSearch(e.target.value)}
        onClear={() => setPickerSearch('')}
        className="mb-2.5"
      />

      {folders.length > 1 && (
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 6,
            flexWrap: 'wrap',
            marginBottom: 10,
          }}
        >
          <FolderPill
            active={pickerFolder === '__all__'}
            label="全部"
            count={dashboards.length}
            onClick={() => setPickerFolder('__all__')}
          />
          {folders.map((f) => (
            <FolderPill
              key={f.uid}
              active={pickerFolder === f.uid}
              label={f.title}
              count={f.count}
              onClick={() => setPickerFolder(f.uid)}
            />
          ))}
        </div>
      )}

      <div
        className="cds-scroll-mask-y"
        style={{
          maxHeight: 340,
          overflowY: 'auto',
          display: 'flex',
          flexDirection: 'column',
          gap: 2,
        }}
      >
        {filteredDashboards.length === 0 ? (
          <div
            style={{
              padding: '24px 12px',
              textAlign: 'center',
              fontSize: 12,
              color: 'var(--cds-text-tertiary)',
            }}
          >
            未找到匹配的监控大盘
          </div>
        ) : (
          <>
            {pinnedInPicker.length > 0 && (
              <>
                <div
                  style={{
                    fontSize: 11,
                    fontWeight: 600,
                    color: 'var(--cds-text-tertiary)',
                    padding: '4px 8px 2px',
                  }}
                >
                  常用收藏
                </div>
                {pinnedInPicker.map((d) => (
                  <PickerRow
                    key={`fav-${d.uid}`}
                    item={d}
                    active={d.uid === activeUid && viewMode === 'dashboard'}
                    starred
                    onSelect={() => {
                      setPickerOpen(false)
                      onSelectDashboard(d.uid)
                    }}
                    onToggleStar={() => onToggleFavorite(d.uid)}
                  />
                ))}
                {othersInPicker.length > 0 && (
                  <div
                    style={{
                      height: 1,
                      background: 'var(--cds-border-subtle)',
                      margin: '6px 4px',
                    }}
                  />
                )}
              </>
            )}
            {othersInPicker.map((d) => (
              <PickerRow
                key={d.uid}
                item={d}
                active={d.uid === activeUid && viewMode === 'dashboard'}
                starred={favSet.has(d.uid)}
                onSelect={() => {
                  setPickerOpen(false)
                  onSelectDashboard(d.uid)
                }}
                onToggleStar={() => onToggleFavorite(d.uid)}
              />
            ))}
          </>
        )}
      </div>
    </div>
  )

  return (
    <Card style={{ padding: '12px 16px', marginBottom: 14 }}>
      {/* 第一层：大盘快速切换器 + 目录入口 + 时间窗 + 自动刷新 + 原站深链 */}
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 12,
          flexWrap: 'wrap',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0, flexWrap: 'wrap' }}>
          <Popover open={pickerOpen} onOpenChange={setPickerOpen}>
            <PopoverTrigger
              render={
            <button
              type="button"
              className="cds-btn-squish"
              style={{
                display: 'inline-flex',
                alignItems: 'center',
                gap: 8,
                height: 32,
                padding: '0 12px',
                borderRadius: 8,
                border: 'none',
                background: 'var(--cds-surface-3)',
                color: 'var(--cds-text-primary)',
                cursor: 'pointer',
                maxWidth: 420,
                minWidth: 0,
              }}
            />
              }
            >
              {displayFolder && (
                <span
                  style={{
                    fontSize: 12,
                    color: 'var(--cds-text-tertiary)',
                    whiteSpace: 'nowrap',
                    flexShrink: 0,
                  }}
                >
                  {displayFolder} /
                </span>
              )}
              <span
                style={{
                  fontSize: 13,
                  fontWeight: 600,
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                }}
              >
                {displayTitle}
              </span>
              <ChevronDown size={11} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)', flexShrink: 0 }} />
            </PopoverTrigger>
            <PopoverContent align="start" className="w-auto p-2.5">
              {pickerContent}
            </PopoverContent>
          </Popover>

          {activeUid && viewMode === 'dashboard' && (
            <SimpleTooltip title={isCurrentFav ? '取消收藏此大盘' : '收藏并置顶此大盘'}>
              <CdsButton
                variant="ghost"
                size="icon"
                aria-label={isCurrentFav ? '取消收藏此大盘' : '收藏并置顶此大盘'}
                icon={
                  isCurrentFav ? (
                    <Star size={14} aria-hidden="true" fill="currentColor" style={{ color: 'var(--cds-warning)' }} />
                  ) : (
                    <Star size={14} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />
                  )
                }
                onClick={() => onToggleFavorite(activeUid)}
              />
            </SimpleTooltip>
          )}

          <CdsButton
            size="sm"
            variant={viewMode === 'catalog' ? 'primary' : 'secondary'}
            icon={<LayoutGrid size="1em" aria-hidden="true" />}
            onClick={() => onToggleViewMode(viewMode === 'catalog' ? 'dashboard' : 'catalog')}
          >
            全部目录
            <span className="tabular-nums" style={{ marginLeft: 4, opacity: 0.78 }}>
              ({dashboards.length})
            </span>
          </CdsButton>

          {status?.version && (
            <Badge size="sm">
              <Mono style={{ fontSize: 11 }}>Grafana v{status.version}</Mono>
            </Badge>
          )}
        </div>

        {/* 右侧时间窗与刷新控制 */}
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
          {viewMode === 'dashboard' && (
            <>
              <SegmentedControl<GrafanaRangePreset>
                size="sm"
                value={rangePreset}
                onChange={(next) => {
                  if (next !== 'custom') {
                    onChangeRangePreset(next)
                  }
                }}
                options={
                  rangePreset === 'custom'
                    ? [
                        ...GRAFANA_RANGE_PRESETS.map((p) => ({
                          value: p.value as GrafanaRangePreset,
                          label: p.label,
                        })),
                        { value: 'custom', label: '自定义' },
                      ]
                    : GRAFANA_RANGE_PRESETS.map((p) => ({
                        value: p.value as GrafanaRangePreset,
                        label: p.label,
                      }))
                }
              />

              <DateRangePicker
                size="sm"
                showTime
                format="MM-DD HH:mm"
                placeholder="开始时间 ~ 结束时间"
                aria-label="自定义时间范围"
                value={
                  customRangeMs
                    ? { from: new Date(customRangeMs[0]), to: new Date(customRangeMs[1]) }
                    : undefined
                }
                className="w-[236px]"
                onChange={(range) => {
                  if (range.from && range.to) {
                    onChangeCustomRange([range.from.getTime(), range.to.getTime()])
                  } else {
                    onChangeCustomRange(null)
                  }
                }}
              />

              <div style={{ minWidth: 116 }}>
                <Select<GrafanaRefreshInterval>
                  size="sm"
                  aria-label="自动刷新间隔"
                  value={refreshSec}
                  onValueChange={(next) => {
                    if (next !== null) onChangeRefreshSec(next)
                  }}
                  options={GRAFANA_REFRESH_OPTIONS}
                  popupMatchWidth={false}
                />
              </div>
            </>
          )}

          <SimpleTooltip title="立即刷新数据">
            <CdsButton
              size="icon"
              aria-label="刷新监控大盘"
              icon={<RotateCw size="1em" aria-hidden="true" className={refreshing ? 'animate-spin motion-reduce:animate-none' : undefined} />}
              onClick={onManualRefresh}
            />
          </SimpleTooltip>

          {externalUrl && (
            <SimpleTooltip title={`在原站打开 (${externalUrl})`}>
              <CdsButton
                size="sm"
                icon={<ExternalLink size="1em" aria-hidden="true" />}
                onClick={() => window.open(externalUrl, '_blank', 'noopener,noreferrer')}
              >
                原站打开
              </CdsButton>
            </SimpleTooltip>
          )}
        </div>
      </div>

      {/* 第二层：动态 $variable 模板变量筛选栏（无可见变量或处于目录模式时自动折叠零占高） */}
      {viewMode === 'dashboard' && visibleVariables.length > 0 && (
        <div
          style={{
            marginTop: 10,
            paddingTop: 10,
            borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            display: 'flex',
            alignItems: 'center',
            gap: 10,
            flexWrap: 'wrap',
          }}
        >
          {visibleVariables.map((v) => (
            <VariableControl
              key={v.name}
              variable={v}
              options={varOptionsMap[v.name] ?? v.options ?? []}
              selected={varValues[v.name] ?? []}
              loading={Boolean(varLoadingMap[v.name])}
              onChange={(vals) => onChangeVariable(v.name, vals)}
            />
          ))}
        </div>
      )}
    </Card>
  )
}

function FolderPill({
  active,
  label,
  count,
  onClick,
}: {
  active: boolean
  label: string
  count: number
  onClick: () => void
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      style={{
        display: 'inline-flex',
        alignItems: 'center',
        gap: 4,
        height: 24,
        padding: '0 8px',
        borderRadius: 6,
        border: 'none',
        fontSize: 12,
        fontWeight: active ? 600 : 400,
        background: active ? 'var(--cds-tint-interact)' : 'var(--cds-alpha-1)',
        color: active ? 'var(--cds-interact-text)' : 'var(--cds-text-secondary)',
        cursor: 'pointer',
      }}
    >
      <FolderOpen size={11} aria-hidden="true" />
      <span>{label}</span>
      <span className="tabular-nums" style={{ fontSize: 11, opacity: 0.72 }}>
        {count}
      </span>
    </button>
  )
}

export function PickerRow({
  item,
  active,
  starred,
  onSelect,
  onToggleStar,
}: {
  item: GrafanaDashboardSummary
  active: boolean
  starred: boolean
  onSelect: () => void
  onToggleStar: () => void
}) {
  return (
    <div
      onClick={onSelect}
      style={{
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'space-between',
        gap: 8,
        padding: '7px 8px',
        borderRadius: 7,
        background: active ? 'var(--cds-tint-interact)' : 'transparent',
        color: active ? 'var(--cds-interact-text)' : 'var(--cds-text-primary)',
        cursor: 'pointer',
      }}
    >
      <button
        type="button"
        onClick={(e) => {
          e.stopPropagation()
          onSelect()
        }}
        aria-current={active ? 'true' : undefined}
        style={{
          minWidth: 0,
          flex: 1,
          border: 'none',
          background: 'transparent',
          padding: 0,
          color: 'inherit',
          cursor: 'pointer',
          textAlign: 'left',
        }}
      >
        <span
          style={{
            display: 'block',
            fontSize: 13,
            fontWeight: active ? 600 : 500,
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
          }}
        >
          {item.title}
        </span>
        <span
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 6,
            fontSize: 11,
            color: 'var(--cds-text-tertiary)',
            marginTop: 2,
          }}
        >
          <span>{item.folderTitle || 'General'}</span>
          {(item.sceneHints ?? []).slice(0, 2).map((hint) => (
            <span
              key={hint}
              style={{
                padding: '0 5px',
                borderRadius: 4,
                background: 'var(--cds-alpha-1)',
                color: 'var(--cds-text-secondary)',
              }}
            >
              {SCENE_LABELS[hint] ?? hint}
            </span>
          ))}
        </span>
      </button>

      <button
        type="button"
        aria-label={starred ? `取消收藏 ${item.title}` : `收藏 ${item.title}`}
        onClick={(e) => {
          e.stopPropagation()
          onToggleStar()
        }}
        style={{
          border: 'none',
          background: 'transparent',
          padding: 4,
          cursor: 'pointer',
          color: starred ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)',
          flexShrink: 0,
        }}
      >
        <Star size={13} aria-hidden="true" fill={starred ? 'currentColor' : 'none'} />
      </button>
    </div>
  )
}

function VariableControl({
  variable,
  options,
  selected,
  loading,
  onChange,
}: {
  variable: NormalizedVariable
  options: GrafanaVarOption[]
  selected: string[]
  loading: boolean
  onChange: (next: string[]) => void
}) {
  const [textDraft, setTextDraft] = useState(() => selected[0] ?? '')
  const [prevPropSelected, setPrevPropSelected] = useState(selected)
  if (prevPropSelected !== selected) {
    setPrevPropSelected(selected)
    setTextDraft(selected[0] ?? '')
  }

  const labelText = variable.label || variable.name
  const showLabel = variable.hide !== 1

  const selectOptions = useMemo(() => {
    const list: { label: string; value: string }[] = []
    const seen = new Set<string>()
    if (variable.includeAll) {
      seen.add(ALL_VAR_SENTINEL)
      list.push({ label: 'All', value: ALL_VAR_SENTINEL })
    }
    for (const opt of options) {
      if (seen.has(opt.value)) continue
      seen.add(opt.value)
      list.push({
        label: opt.value === ALL_VAR_SENTINEL ? 'All' : opt.text || opt.value,
        value: opt.value,
      })
    }
    for (const cur of selected) {
      if (cur && !seen.has(cur)) {
        seen.add(cur)
        list.push({ label: cur === ALL_VAR_SENTINEL ? 'All' : cur, value: cur })
      }
    }
    return list
  }, [options, selected, variable.includeAll])

  if (variable.type === 'textbox') {
    return (
      <div style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
        {showLabel && (
          <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 500 }}>
            {labelText}
          </span>
        )}
        <Input
          size="sm"
          value={textDraft}
          placeholder={labelText}
          aria-label={labelText}
          className="w-[150px]"
          onChange={(e) => setTextDraft(e.target.value)}
          onPressEnter={() => onChange(textDraft ? [textDraft] : [])}
          onBlur={() => {
            if ((selected[0] ?? '') !== textDraft) {
              onChange(textDraft ? [textDraft] : [])
            }
          }}
        />
      </div>
    )
  }

  if (variable.multi) {
    return (
      <div style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
        {showLabel && (
          <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 500 }}>
            {labelText}
          </span>
        )}
        <div style={{ width: 200 }}>
          <Combobox
            multiple
            size="sm"
            loading={loading}
            maxTagCount={2}
            placeholder={labelText}
            aria-label={labelText}
            value={selected}
            options={selectOptions}
            onValueChange={(picked) => {
              const nextVals = picked.map(String)
              if (nextVals.length === 0) {
                onChange(variable.includeAll ? [ALL_VAR_SENTINEL] : selectOptions[0] ? [selectOptions[0].value] : [])
                return
              }
              const hadAll = selected.includes(ALL_VAR_SENTINEL)
              const hasAllNow = nextVals.includes(ALL_VAR_SENTINEL)
              if (!hadAll && hasAllNow) {
                // 新点选了 All -> 清空其余具体项，仅保留 All
                onChange([ALL_VAR_SENTINEL])
                return
              }
              if (hadAll && nextVals.length > 1) {
                // 原本为 All 时点选了具体项 -> 自动摘除 All
                onChange(nextVals.filter((v) => v !== ALL_VAR_SENTINEL))
                return
              }
              onChange(nextVals)
            }}
          />
        </div>
      </div>
    )
  }

  return (
    <div style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
      {showLabel && (
        <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 500 }}>
          {labelText}
        </span>
      )}
      <div style={{ width: 150 }}>
        <Combobox
          size="sm"
          loading={loading}
          placeholder={labelText}
          aria-label={labelText}
          value={selected[0] ?? null}
          options={selectOptions}
          onValueChange={(val) => {
            if (val !== null) onChange([String(val)])
          }}
        />
      </div>
    </div>
  )
}
